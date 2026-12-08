package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/utils/httputil"
	"github.com/datahearth/streamline/internal/utils/random"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"
)

const (
	defaultSessionTTL = 168 * time.Hour
	unknownUserAgent  = "unknown"
	defaultLandingURL = "/"
)

// registerWebAuthRoutes wires the JSON auth endpoints and the OIDC redirect
// dance. The SPA owns all login/register UI; this layer just shuffles
// credentials and cookies.
//
// Every POST here mints or drops a session cookie, so each one goes through
// csrfGuard (see csrf.go) — SameSite=Lax alone does not stop a cross-site
// request from getting a *fresh* cookie set.
func (h *Handler) registerWebAuthRoutes(r chi.Router) {
	r.Get("/auth/config", h.authConfig)
	r.Get("/auth/invite/{token}", h.authInvite)
	r.With(csrfGuard).Post("/auth/login", h.authLogin)
	r.With(csrfGuard).Post("/auth/register", h.authRegister)
	r.With(csrfGuard).Post("/auth/logout", h.authLogout)
	r.Get("/auth/oidc/{id}/start", h.oidcStart)
	r.Get("/auth/oidc/{id}/callback", h.oidcCallback)
}

type authConfigResponse struct {
	RegistrationMode string         `json:"registration_mode"`
	Providers        []providerInfo `json:"providers"`
	ReadOnly         bool           `json:"read_only"`
}

// providerInfo is one sign-in button: Label is its text, ID the
// /auth/oidc/<id>/start path segment.
type providerInfo struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

func (h *Handler) authConfig(w http.ResponseWriter, r *http.Request) {
	cfg := config.Get()
	body := authConfigResponse{
		RegistrationMode: cfg.Auth.RegistrationMode,
		Providers:        make([]providerInfo, 0, len(cfg.Auth.OIDC)),
		ReadOnly:         cfg.ReadOnly,
	}
	// Only the providers /start can serve: one whose discovery failed has no
	// button, since its /start answers 404.
	if h.oidc != nil {
		for _, p := range cfg.Auth.OIDC {
			if _, ok := h.oidc.Get(p.ProviderID()); ok {
				body.Providers = append(
					body.Providers,
					providerInfo{ID: p.ProviderID(), Label: p.ButtonLabel()},
				)
			}
		}
	}
	writeJSON(w, r, http.StatusOK, body)
}

type invitePrefillResponse struct {
	Email       string `json:"email,omitempty"`
	EmailLocked bool   `json:"email_locked"`
}

func (h *Handler) authInvite(w http.ResponseWriter, r *http.Request) {
	tok := chi.URLParam(r, "token")
	inv, err := h.auth.LookupInviteForPrefill(r.Context(), tok)
	if err != nil {
		writeError(
			w,
			r,
			http.StatusBadRequest,
			"Invite invalid or expired",
			"invite_invalid",
		)
		return
	}
	body := invitePrefillResponse{}
	if inv.Email != "" {
		body.Email = inv.Email
		body.EmailLocked = true
	}
	writeJSON(w, r, http.StatusOK, body)
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (h *Handler) authLogin(w http.ResponseWriter, r *http.Request) {
	if !h.allowAttempt(w, r) {
		return
	}
	var body loginRequest
	if err := decodeJSON(r, &body); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	tok, err := h.auth.Login(r.Context(), email, body.Password, sessionMeta(r))
	if err != nil {
		// One answer for every rejection. Naming a lockout would say the
		// account exists — nothing can lock an address nobody registered —
		// so the caller learns that from a message meant to be helpful.
		writeError(
			w,
			r,
			http.StatusUnauthorized,
			"Invalid credentials",
			"invalid_credentials",
		)
		return
	}
	auth.SetSession(w, r, tok, h.sessionTTL())
	h.refundAttempt(r)
	w.WriteHeader(http.StatusNoContent)
}

type registerRequest struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	Confirm     string `json:"confirm"`
	DisplayName string `json:"display_name"`
	Token       string `json:"token"`
}

func (h *Handler) authRegister(w http.ResponseWriter, r *http.Request) {
	if !h.allowAttempt(w, r) {
		return
	}
	var body registerRequest
	if err := decodeJSON(r, &body); err != nil {
		writeDecodeError(w, r, err)
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if len(body.Password) < 8 {
		writeError(
			w,
			r,
			http.StatusBadRequest,
			"Password must be at least 8 characters",
			"weak_password",
		)
		return
	}
	if body.Password != body.Confirm {
		writeError(
			w,
			r,
			http.StatusBadRequest,
			"Passwords do not match",
			"password_mismatch",
		)
		return
	}

	cfg := config.Get()
	mode := cfg.Auth.RegistrationMode

	switch mode {
	case "disabled":
		writeError(
			w,
			r,
			http.StatusForbidden,
			"Registration is disabled",
			"registration_disabled",
		)
	case "open":
		var (
			tok string
			err error
		)
		if body.Token != "" {
			_, tok, err = h.auth.RegisterWithInvite(
				r.Context(),
				body.Token,
				email,
				body.Password,
				body.DisplayName,
				sessionMeta(r),
			)
		} else {
			_, tok, err = h.auth.RegisterOpen(
				r.Context(),
				email,
				body.Password,
				body.DisplayName,
				cfg.Auth.DefaultRole,
				sessionMeta(r),
			)
		}
		if err != nil {
			slog.WarnContext(
				r.Context(),
				"register failed",
				"mode",
				"open",
				"error",
				err,
			)
			writeError(
				w,
				r,
				http.StatusBadRequest,
				userFacingRegisterError(err),
				"register_failed",
			)
			return
		}
		auth.SetSession(w, r, tok, h.sessionTTL())
		w.WriteHeader(http.StatusNoContent)
	case "invite":
		if body.Token == "" {
			writeError(
				w,
				r,
				http.StatusForbidden,
				"Invite required",
				"invite_required",
			)
			return
		}
		if email == "" {
			writeError(
				w,
				r,
				http.StatusBadRequest,
				"Email is required",
				"email_required",
			)
			return
		}
		_, tok, regErr := h.auth.RegisterWithInvite(
			r.Context(),
			body.Token,
			email,
			body.Password,
			body.DisplayName,
			sessionMeta(r),
		)
		if regErr != nil {
			slog.WarnContext(
				r.Context(),
				"register failed",
				"mode",
				"invite",
				"error",
				regErr,
			)
			writeError(
				w,
				r,
				http.StatusBadRequest,
				userFacingRegisterError(regErr),
				"register_failed",
			)
			return
		}
		auth.SetSession(w, r, tok, h.sessionTTL())
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(
			w,
			r,
			http.StatusForbidden,
			"Registration is disabled",
			"registration_disabled",
		)
	}
}

func (h *Handler) authLogout(w http.ResponseWriter, r *http.Request) {
	if claims := auth.ClaimsFromContext(
		r.Context(),
	); claims != nil &&
		claims.JTI != "" {
		if err := h.auth.RevokeSession(r.Context(), claims.JTI); err != nil {
			slog.WarnContext(r.Context(), "revoke session on logout failed",
				"session.id_hash", auth.JTILogValue(claims.JTI), "error", err)
		}
	}
	auth.ClearSession(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) sessionTTL() time.Duration {
	cfg := config.Get()
	if cfg == nil {
		return defaultSessionTTL
	}
	d, err := time.ParseDuration(cfg.Auth.SessionTTL)
	if err != nil {
		return defaultSessionTTL
	}
	return d
}

func (h *Handler) allowAttempt(w http.ResponseWriter, r *http.Request) bool {
	if h.limiter == nil {
		return true
	}
	ok, wait := h.limiter.Allow(httputil.ClientIPString(r))
	if ok {
		return true
	}
	w.Header().Set("Retry-After", httputil.RetryAfterSeconds(wait))
	writeError(
		w,
		r,
		http.StatusTooManyRequests,
		"Too many attempts. Try again later.",
		"too_many_attempts",
	)
	return false
}

// refundAttempt hands back the attempt allowAttempt charged, for a caller that
// went on to authenticate. The charge has to happen first — checking without
// recording would let an unauthenticated caller spend a bcrypt per request —
// so the ceiling only measures guessing if success is returned here.
//
// Registration deliberately does not refund: an accepted registration is
// exactly the thing worth rate-limiting on an instance in `open` mode.
func (h *Handler) refundAttempt(r *http.Request) {
	if h.limiter == nil {
		return
	}
	h.limiter.Refund(httputil.ClientIPString(r))
}

// userFacingRegisterError maps a service error to a message safe for display.
// Internal details are logged separately by the caller.
//
// Everything except a bad invite collapses into one line, so the *reason* a
// registration failed never reaches the caller and the sign-in pointer stays
// useful to whoever actually owns the address.
//
// Known open, and this function cannot close it: registration still tells a
// prober whether an address is taken. authRegister answers 400 with this
// message for an address that exists and 204 with a session cookie for one
// that does not, so the status line alone settles it in one request — the
// wording never had to. Closing it takes answering 204 either way and moving
// the outcome to a mail the address's owner receives; nothing here sends mail,
// so a uniform 204 would just swallow real signup failures. Timing and the
// rate limiter are not part of the leak: RegisterOpen hashes the password
// before it inserts, so both outcomes pay for that bcrypt and land within
// noise of each other (measured over HTTP: taken p50 46.63ms, free 46.85ms),
// and allowAttempt charges the limiter before the outcome is known.
func userFacingRegisterError(err error) string {
	if errors.Is(err, auth.ErrInviteInvalid) {
		return "Invite invalid or expired"
	}
	return "Registration failed. If you already have an account, sign in instead."
}

func sessionMeta(r *http.Request) auth.SessionMeta {
	ua := r.Header.Get("User-Agent")
	if ua == "" {
		ua = unknownUserAgent
	}
	return auth.SessionMeta{
		IP:        httputil.ClientIPString(r),
		UserAgent: ua,
	}
}

func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// writeDecodeError separates a body middleware.BodyLimit cut short from a body
// that was merely malformed. Only a chunked or under-declared request reaches
// here as too-large; a declared over-limit Content-Length never gets to the
// handler at all.
func writeDecodeError(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeError(
			w,
			r,
			http.StatusRequestEntityTooLarge,
			"Request body too large",
			"body_too_large",
		)
		return
	}
	writeError(w, r, http.StatusBadRequest, "Invalid request body", "bad_request")
}

const (
	oidcStateCookie    = "_oidc_state"
	oidcNonceCookie    = "_oidc_nonce"
	oidcVerifierCookie = "_oidc_pkce_verifier"
	oidcNextCookie     = "_oidc_next"
)

// sanitizeNext accepts an in-app return-to path and returns a value safe to
// hand to http.Redirect. Only a rooted, single-slash path survives, and never
// an /auth/* one, so a stale next=/auth/oidc/<id>/start can't re-launch the
// SSO flow after login.
//
// A backslash is rejected outright rather than escaped: browsers fold "\" into
// "/" inside a Location value, so "/\evil.com" reads as rooted here and lands
// as protocol-relative //evil.com. Both the prefix checks and the returned
// value work off the parsed URL, so an encoded attempt at the same trick
// ("/%2f%2fevil.com") is caught on the decoded path and re-emitted encoded.
// url.Parse rejects the control characters browsers strip from a URL, which
// would otherwise collapse "/<TAB>/evil.com" the same way.
func sanitizeNext(n string) string {
	if strings.ContainsRune(n, '\\') {
		return defaultLandingURL
	}
	u, err := url.Parse(n)
	if err != nil || u.Scheme != "" || u.Opaque != "" || u.Host != "" ||
		u.User != nil {
		return defaultLandingURL
	}
	if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") ||
		strings.HasPrefix(u.Path, "/auth/") {
		return defaultLandingURL
	}
	next := u.EscapedPath()
	if u.RawQuery != "" {
		next += "?" + u.RawQuery
	}
	return next
}

// oidcRedirectURI builds the OIDC callback URL from the host the request
// arrived on (proxy X-Forwarded-* headers, else r.Host) rather than a single
// configured public URL, so the flow works across every domain streamline is
// exposed on. The callback lands back on the same host, so /start and
// /callback recompute the identical string OAuth requires. The IdP only honors
// registered redirect_uris, so a spoofed Host simply fails there.
// The X-Forwarded-* headers are believed only from a configured reverse proxy
// (server.trusted_proxies); off one they are attacker-supplied, and while the
// IdP's exact-match registration blocks the obvious abuse, a forged pair still
// steers /start and /callback at a host the operator never configured. Scheme
// detection is httputil.ServedOverTLS, shared with the session cookie and HSTS,
// so a proxy reporting https by any of its spellings yields an https callback.
func oidcRedirectURI(r *http.Request, id string) string {
	return httputil.RequestOrigin(r) + "/auth/oidc/" + id + "/callback"
}

func (h *Handler) oidcStart(w http.ResponseWriter, r *http.Request) {
	if h.oidc == nil {
		http.NotFound(w, r)
		return
	}
	prv, ok := h.oidc.Get(chi.URLParam(r, "id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	next := sanitizeNext(r.URL.Query().Get("next"))
	state := random.Must(32)
	nonce := random.Must(32)
	verifier := random.Must(64)

	auth.SetTransientCookie(w, r, oidcStateCookie, state)
	auth.SetTransientCookie(w, r, oidcNonceCookie, nonce)
	auth.SetTransientCookie(w, r, oidcVerifierCookie, verifier)
	auth.SetTransientCookie(w, r, oidcNextCookie, next)

	url := prv.OAuth2.AuthCodeURL(state,
		oidc.Nonce(nonce),
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("redirect_uri", oidcRedirectURI(r, prv.ID)),
	)
	//nolint:gosec // url is AuthCodeURL for a provider h.oidc.Get validated
	// above, so the id interpolated into redirect_uri can only be a
	// configured one — and the IdP only honors registered redirect_uris
	http.Redirect(w, r, url, http.StatusFound)
}

func (h *Handler) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if h.oidc == nil {
		http.NotFound(w, r)
		return
	}
	if !h.allowAttempt(w, r) {
		return
	}

	prv, ok := h.oidc.Get(chi.URLParam(r, "id"))
	if !ok {
		http.NotFound(w, r)
		return
	}

	cookies := auth.ReadTransientCookies(r,
		oidcStateCookie, oidcNonceCookie, oidcVerifierCookie, oidcNextCookie)

	clearAll := func() {
		auth.ClearTransientCookies(w, r,
			oidcStateCookie, oidcNonceCookie, oidcVerifierCookie, oidcNextCookie)
	}

	if cookies[oidcStateCookie] == "" {
		clearAll()
		oidcFail(w, r, "oidc_state_missing")
		return
	}
	if cookies[oidcStateCookie] != r.URL.Query().Get("state") {
		clearAll()
		oidcFail(w, r, "oidc_state_mismatch")
		return
	}

	tok, err := prv.OAuth2.Exchange(r.Context(), r.URL.Query().Get("code"),
		oauth2.VerifierOption(cookies[oidcVerifierCookie]),
		oauth2.SetAuthURLParam("redirect_uri", oidcRedirectURI(r, prv.ID)))
	if err != nil {
		slog.WarnContext(
			r.Context(),
			"oidc exchange failed",
			"err",
			err,
			"provider",
			prv.ID,
		)
		clearAll()
		oidcFail(w, r, "oidc_provider_error")
		return
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || raw == "" {
		clearAll()
		oidcFail(w, r, "oidc_provider_error")
		return
	}
	idTok, err := prv.Verifier.Verify(r.Context(), raw)
	if err != nil {
		slog.WarnContext(
			r.Context(),
			"oidc id_token verify failed",
			"err",
			err,
			"provider",
			prv.ID,
		)
		clearAll()
		oidcFail(w, r, "oidc_provider_error")
		return
	}
	if idTok.Nonce != cookies[oidcNonceCookie] {
		clearAll()
		oidcFail(w, r, "oidc_nonce_mismatch")
		return
	}

	var claims struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
	}
	if err := idTok.Claims(&claims); err != nil {
		clearAll()
		oidcFail(w, r, "oidc_provider_error")
		return
	}
	// Raw claims drive optional claim-based role mapping (auth.oidc[].role_claim).
	var rawClaims map[string]any
	if err := idTok.Claims(&rawClaims); err != nil {
		clearAll()
		oidcFail(w, r, "oidc_provider_error")
		return
	}

	_, sessTok, err := h.auth.LoginOIDC(
		r.Context(),
		prv.ID,
		claims.Sub,
		claims.Email,
		claims.Name,
		claims.EmailVerified,
		rawClaims,
		sessionMeta(r),
	)
	if err != nil {
		code := oidcRefusalCode(err)
		if code == "" {
			slog.ErrorContext(r.Context(), "oidc login failed",
				"err", err, "provider", prv.ID)
			code = "oidc_provider_error"
		}
		clearAll()
		oidcFail(w, r, code)
		return
	}

	clearAll()
	auth.SetSession(w, r, sessTok, h.sessionTTL())
	h.refundAttempt(r)
	//nolint:gosec // sanitizeNext rejects scheme/host/userinfo/backslash and
	// // or /auth/ prefixes; covered by its specs in auth_test.go
	http.Redirect(w, r, sanitizeNext(cookies[oidcNextCookie]), http.StatusFound)
}

// oidcRefusalCode is the /login error code of a login the service refused by
// policy, which is each sentinel's own text, or "" for any other failure. The
// service logs a refusal itself, with the account and the reason, so only a
// failure is logged here.
func oidcRefusalCode(err error) string {
	for _, refusal := range []error{
		auth.ErrOIDCEmailUnverified,
		auth.ErrOIDCRegDisabled,
		auth.ErrOIDCNoInvite,
		auth.ErrOIDCLinkNotAllowed,
		auth.ErrOIDCPasswordOnly,
	} {
		if errors.Is(err, refusal) {
			return refusal.Error()
		}
	}
	return ""
}

// oidcFail redirects back to the SPA login route with an error code. The SPA
// reads ?error= and renders the matching user-facing message.
func oidcFail(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, "/login?error="+code, http.StatusFound)
}
