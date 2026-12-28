package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/utils/httputil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var apiRejections = otelx.Must(
	otel.Meter("github.com/datahearth/streamline/internal/server/middleware").
		Int64Counter(
			"streamline.auth.api_rejections",
			metric.WithDescription(
				"Rejected /api/v1 authentication attempts by method + reason",
			),
		),
)

// Authenticator is the minimum surface the middleware needs from the auth
// service. Defined here (consumer side) so unit tests can mock it without
// depending on the full Manager.
type Authenticator interface {
	ValidateAPIKey(ctx context.Context, key string) (*ent.ApiKey, error)
	ValidateToken(token string) (*auth.Claims, error)
	ValidateSession(ctx context.Context, jti string) error
	TouchSessionAsync(jti string)
}

// NewAuth returns the HTTP authentication middleware. Mode and
// trusted-network settings come from the config singleton (auth.mode,
// auth.trusted_networks, auth.trusted_role). excludePaths bypass auth
// entirely (e.g. "/health"); paths ending in "/" match as prefix.
//
// apiLimiter meters /api/v1 credential failures per client address; nil turns
// that off (tests, and any caller that has not wired one).
//
// selfAuth names paths that authenticate themselves, like excludePaths but
// decided at request time (an extension mount that checks its own
// credentials); nil means none.
//
// A /api/v1/ request carrying a Delegated is decided before all of that, as an
// API key of that user and scope would be.
//
// In "disabled" mode a request with no credential is let through as an admin
// with no account, under the same refusals as the trusted-network grant.
// In "trusted-network" mode requests from trusted CIDRs are assigned the
// configured role; others must authenticate. In "full" mode requests under
// /api/v1/ must carry a valid Bearer token, X-API-Key header, or — for
// requests a browser proves are same-origin (see sameOriginAPIRequest) — a
// valid streamline_session cookie (401 on failure). All other paths must carry
// a valid streamline_session cookie (302 redirect to /login on failure).
func NewAuth(
	svc Authenticator,
	apiLimiter auth.Limiter,
	excludePaths []string,
	selfAuth func(path string) bool,
) func(http.Handler) http.Handler {
	cfg := config.Get()
	mode := cfg.Auth.Mode
	trustedRole := cfg.Auth.TrustedRole

	var trustedNets []*net.IPNet
	for _, cidr := range cfg.Auth.TrustedNetworks {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err == nil {
			trustedNets = append(trustedNets, ipNet)
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// First, so that neither an exclusion nor the trusted-network grant
			// can answer for an account whose own limits apply.
			if d, ok := delegatedFrom(r.Context()); ok &&
				strings.HasPrefix(r.URL.Path, "/api/v1/") {
				serveKeyHolder(next, w, r, d, "delegated")
				return
			}

			for _, p := range excludePaths {
				if r.URL.Path == p ||
					(strings.HasSuffix(p, "/") && strings.HasPrefix(r.URL.Path, p)) {
					next.ServeHTTP(w, r)
					return
				}
			}

			if selfAuth != nil && selfAuth(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}

			// The grant rides on the client's address alone, which a browser on
			// the trusted network carries into any page it visits: a cross-site
			// form post would otherwise execute with trusted_role, and a
			// DNS-rebound page — same-origin in the browser's eyes, so it passes
			// the cross-site check and can read responses too — would drive the
			// API outright. Refused requests fall through to ordinary
			// authentication, so a real credential still works from anywhere.
			//
			// A request that presents a credential is never given the grant:
			// the grant is a role with no account behind it, and it would
			// otherwise outrank the login of someone on the trusted network,
			// who could then never act as themselves.
			//
			// `disabled` is the same grant with every address trusted and the
			// admin role: no login, and the same refusals, since a page opened
			// in the developer's browser is as hostile there as anywhere.
			granted, role := mode == "disabled", string(entuser.RoleAdmin)
			if mode == "trusted-network" {
				granted, role = isTrusted(r, trustedNets), trustedRole
			}
			if granted && !presentsCredential(r) &&
				unrebindableHost(r.Host) &&
				(safeMethod(r.Method) || !httputil.CrossSiteRequest(r)) {
				ctx := auth.ContextWithClaims(r.Context(), &auth.Claims{Role: role})
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			if strings.HasPrefix(r.URL.Path, "/api/v1/") {
				authenticateAPI(svc, apiLimiter, next, w, r)
				return
			}
			authenticateWeb(svc, next, w, r)
		})
	}
}

// presentsCredential reports whether the request carries something ordinary
// authentication would judge: an API key, a bearer token or the session
// cookie, valid or not.
func presentsCredential(r *http.Request) bool {
	if r.Header.Get("X-API-Key") != "" || extractBearer(r) != "" {
		return true
	}
	_, err := r.Cookie(auth.SessionCookie)
	return err == nil
}

func authenticateAPI(
	svc Authenticator,
	limiter auth.Limiter,
	next http.Handler,
	w http.ResponseWriter,
	r *http.Request,
) {
	ctx := r.Context()
	if apiKey := r.Header.Get("X-API-Key"); apiKey != "" {
		ak, err := svc.ValidateAPIKey(ctx, apiKey)
		if err != nil {
			rejectedAuth(ctx, "invalid api key", "api_key")
			rejectAPI(limiter, w, r, "invalid API key")
			return
		}
		serveKeyHolder(next, w, r, Delegated{
			User: ak.Edges.Owner, Scope: ak.Scope, Key: ak,
		}, "api_key")
		return
	}
	if tok := extractBearer(r); tok != "" {
		claims, err := svc.ValidateToken(tok)
		if err != nil {
			rejectedAuth(ctx, "invalid bearer token", "bearer")
			rejectAPI(limiter, w, r, "invalid token")
			return
		}
		if err := svc.ValidateSession(ctx, claims.JTI); err != nil {
			if !sessionRejected(err) {
				rejectUnavailable(ctx, w, err)
				return
			}
			rejectedAuth(ctx, "session invalid", "bearer")
			rejectAPI(limiter, w, r, "unauthorized")
			return
		}
		svc.TouchSessionAsync(claims.JTI)
		ctx := auth.ContextWithClaims(ctx, claims)
		next.ServeHTTP(w, r.WithContext(ctx))
		return
	}
	// Same-origin browser SPA: accept the session cookie on /api/v1 when the
	// request is confirmed same-origin. SameSite=Lax on the cookie already
	// blocks cross-origin POSTs; this adds a second layer that also blocks
	// cross-origin GET-via-fetch.
	//
	// Sec-Fetch-Site cannot be the only signal. Fetch Metadata is appended
	// only for potentially-trustworthy URLs, so a browser on a plain-http LAN
	// address — the default self-hosted shape — sends none of it, and gating
	// on it alone 401s every SPA call there. Origin and (for GET/HEAD only)
	// Referer are the fallbacks — see sameOriginAPIRequest.
	if sameOriginAPIRequest(r) {
		if c, err := r.Cookie(auth.SessionCookie); err == nil {
			claims, err := svc.ValidateToken(c.Value)
			if err == nil {
				switch err := svc.ValidateSession(ctx, claims.JTI); {
				case err == nil:
					svc.TouchSessionAsync(claims.JTI)
					ctx := auth.ContextWithClaims(ctx, claims)
					next.ServeHTTP(w, r.WithContext(ctx))
					return
				case !sessionRejected(err):
					rejectUnavailable(ctx, w, err)
					return
				}
			}
		}
	}
	rejectedAuth(ctx, "no credentials", "none")
	rejectAPI(limiter, w, r, "unauthorized")
}

// serveKeyHolder passes on a request made with a credential narrower than a
// session, as the account d names, unless keyRefusal refuses it.
func serveKeyHolder(
	next http.Handler,
	w http.ResponseWriter,
	r *http.Request,
	d Delegated,
	method string,
) {
	ctx := r.Context()
	if reason, message := keyRefusal(r, d.Scope); reason != "" {
		rejectedAuth(ctx, reason, method)
		// Not metered: the credential is valid, this is authorization.
		http.Error(w, message, http.StatusForbidden)
		return
	}
	claims := &auth.Claims{
		UserID:      d.User.ID,
		Email:       d.User.Email,
		DisplayName: d.User.DisplayName,
		Role:        string(d.User.Role),
	}
	if d.Key != nil {
		claims.APIKeyID, claims.APIKeyName = d.Key.ID, d.Key.Name
	}
	next.ServeHTTP(w, r.WithContext(auth.ContextWithClaims(ctx, claims)))
}

// keyRefusal is every rule that holds a key to less than its owner's session:
// why the request is refused, for the log, and what the caller is told, both
// empty when it is allowed. A new rule goes here and nowhere else, since API
// keys and delegated requests share it.
//
// The scope is the credential's, not its owner's: checked here, before the
// request reaches the RBAC table, so no role widens it.
func keyRefusal(
	r *http.Request,
	scope apikey.Scope,
) (reason, message string) {
	const needsSession = "this action requires session authentication"
	switch {
	case sessionOnly(r):
		return "session-only route via api key", needsSession
	case scope != apikey.ScopeFull && !readMethod(r.Method):
		return "write via read-only api key", "this API key is read-only"
	case identityMutationForAPIKey(r):
		return "identity mutation via api key", needsSession
	}
	return "", ""
}

// rejectedAuth logs and counts one API authentication rejection.
//
// This middleware sees every /api/v1 request, so it is where a spike in
// invalid API keys (a leaked key being tried, a key rollout that went wrong)
// or in rejected bearer tokens actually shows. Logged individually and never
// aggregated, the signal would be unstructured log lines an operator has to
// build a metric out of after the fact.
func rejectedAuth(ctx context.Context, reason, method string) {
	slog.InfoContext(ctx, "api auth rejected",
		"reason", reason, "auth.method", method)
	apiRejections.Add(ctx, 1, metric.WithAttributes(
		attribute.String("auth.method", method),
		attribute.String("reason", reason),
	))
}

// identityPrefixes lists the /api/v1 subtrees where an API key may read but
// never write: the endpoints managing credentials, sessions, invites, and
// users. A leaked key could otherwise mint replacement credentials or reshape
// accounts, outliving its own revocation. Reads stay open — GET /auth/me is
// how a client identifies its key, and list responses carry no raw secrets.
var identityPrefixes = []string{
	"/api/v1/auth/me",
	"/api/v1/auth/password",
	"/api/v1/auth/invites",
	// jwt/rotate re-issues a bearer token to the caller, so a key reaching it
	// would bootstrap the very session credential this list denies it.
	"/api/v1/auth/jwt",
	// Mints per-user extension credentials and hands back the plaintext
	// secret in the response.
	"/api/v1/account",
	// Consenting issues a 30-day token to an app.
	"/api/v1/oauth",
	"/api/v1/users",
	// Registration mode and the OIDC providers decide who can get an account
	// at all: a key opening registration, or re-pointing a provider, mints
	// accounts that outlive the key's revocation just as a created user would.
	"/api/v1/config/auth",
	"/api/v1/config/oidc",
}

func identityMutationForAPIKey(r *http.Request) bool {
	if readMethod(r.Method) {
		return false
	}
	if isExtensionIdentity(path.Clean(r.URL.Path)) {
		return true
	}
	for _, p := range identityPrefixes {
		if r.URL.Path == p || strings.HasPrefix(r.URL.Path, p+"/") {
			return true
		}
	}
	return false
}

// sessionOnly matches what no API key reaches, reads included: a database
// backup holds every account's hashes and the indexers' login cookies, so a
// read key downloading one would hold more than any role grants it. Matched on
// the cleaned path, so no other spelling gets past it.
func sessionOnly(r *http.Request) bool {
	p := path.Clean(r.URL.Path)
	return p == "/api/v1/backups" || strings.HasPrefix(p, "/api/v1/backups/")
}

// isExtensionIdentity matches everything under /api/v1/extensions but an
// extension's own /api subtree: installing or approving an extension grants
// code a slice of the database, and the account cards an extension serves
// hold per-user credentials, so both are identity subtrees like
// /api/v1/account.
func isExtensionIdentity(p string) bool {
	rest, ok := strings.CutPrefix(p, "/api/v1/extensions")
	if !ok || rest != "" && rest[0] != '/' {
		return false
	}
	_, after, _ := strings.Cut(rest[min(1, len(rest)):], "/")
	return after != "api" && !strings.HasPrefix(after, "api/")
}

// readMethod reports whether m is one a read-only credential may use. Narrower
// than safeMethod: OPTIONS is a CORS preflight, never something an API key
// itself needs, so a read key is held to GET and HEAD.
func readMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead
}

// sessionRejected reports whether a ValidateSession error is a verdict about
// the session — missing, revoked, expired — rather than the query having
// failed. The distinction matters because every authenticated request runs
// this: read as a verdict, one stretch of write congestion on the single
// SQLite connection signs every user out and sends them to /login, and the
// re-login storm lands on the same connection.
func sessionRejected(err error) bool {
	return errors.Is(err, auth.ErrSessionNotFound) ||
		errors.Is(err, auth.ErrSessionRevoked) ||
		errors.Is(err, auth.ErrSessionExpired)
}

// rejectUnavailable answers a session lookup that failed for reasons the
// credential is not responsible for. Not metered: nothing about the request
// was wrong.
func rejectUnavailable(
	ctx context.Context,
	w http.ResponseWriter,
	err error,
) {
	slog.ErrorContext(ctx, "session lookup failed, refusing to treat it as a "+
		"rejected credential", "error", err)
	http.Error(w, "service unavailable", http.StatusServiceUnavailable)
}

// rejectAPI answers an /api/v1 request that failed to authenticate, and meters
// the failure per client address so credential guessing against the API costs
// the same as guessing against /auth/login.
//
// Only failures are charged, so a caller holding a working key is never metered
// and needs no exemption: a bulk consumer, an e2e run and the SPA's own polling
// all pass through untouched. That is also what makes the ceiling generous
// enough to be safe — an expired session fires every query on the page at once,
// and each of those 401s is charged, so a limit as tight as login's five would
// turn one stale tab into a throttled address.
//
// Charging here rather than on the way in is what buys that, and it costs the
// credential check itself: a request that is already over budget has had its key
// hashed and looked up before this refuses it. That is affordable precisely
// because nothing on the API path is bcrypt — ValidateAPIKey is a sha256 and one
// indexed row, ValidateToken an HMAC verify — which is the whole reason
// /auth/login could not be metered this way and needed the charge-then-refund
// dance instead.
//
// A refused request never reaches the handler. It does not bound work by an
// *authenticated* caller: anyone holding a valid key can still make requests as
// fast as the server answers them, which is the same trust the API's RBAC
// already extends. Metering that too is a per-user quota, not this.
func rejectAPI(
	limiter auth.Limiter,
	w http.ResponseWriter,
	r *http.Request,
	msg string,
) {
	if limiter == nil {
		http.Error(w, msg, http.StatusUnauthorized)
		return
	}
	if ok, wait := limiter.Allow(httputil.ClientIPString(r)); !ok {
		w.Header().Set("Retry-After", httputil.RetryAfterSeconds(wait))
		http.Error(
			w,
			"too many failed attempts",
			http.StatusTooManyRequests,
		)
		return
	}
	http.Error(w, msg, http.StatusUnauthorized)
}

func authenticateWeb(
	svc Authenticator,
	next http.Handler,
	w http.ResponseWriter,
	r *http.Request,
) {
	c, err := r.Cookie(auth.SessionCookie)
	if err != nil {
		redirectToLogin(w, r)
		return
	}
	// A cookie that no longer signs anyone in is expired on the way out: kept,
	// it would go on being presented, and on a trusted network a presented
	// credential is judged in place of the network's grant.
	claims, err := svc.ValidateToken(c.Value)
	if err != nil {
		auth.ClearSession(w, r)
		redirectToLogin(w, r)
		return
	}
	if err := svc.ValidateSession(r.Context(), claims.JTI); err != nil {
		if !sessionRejected(err) {
			rejectUnavailable(r.Context(), w, err)
			return
		}
		auth.ClearSession(w, r)
		redirectToLogin(w, r)
		return
	}
	svc.TouchSessionAsync(claims.JTI)
	ctx := auth.ContextWithClaims(r.Context(), claims)
	next.ServeHTTP(w, r.WithContext(ctx))
}

func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Path
	if r.URL.RawQuery != "" {
		raw += "?" + r.URL.RawQuery
	}
	next, ok := httputil.SafeNextPath(raw)
	if !ok {
		next = "/"
	}
	http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusFound)
}

func extractBearer(r *http.Request) string {
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Bearer ") {
		return strings.TrimPrefix(a, "Bearer ")
	}
	return ""
}

func isTrusted(r *http.Request, nets []*net.IPNet) bool {
	ip := httputil.ClientIP(r)
	if ip == nil {
		return false
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// sameOriginAPIRequest reports whether a cookie-authenticated /api/v1 request
// demonstrably came from this site.
//
// Sec-Fetch-Site settles it where the browser sends it, but Fetch Metadata is
// only appended for potentially-trustworthy URLs, so a plain-http LAN install
// never sees it. Origin covers most of that tier — browsers attach it to
// cross-origin requests on any scheme, and scripts cannot set it — but not the
// case that matters here: Fetch omits Origin on a same-origin GET, so on plain
// http the SPA's every read arrives with neither header and Origin alone
// refuses the deployment shape this project ships by default.
//
// Referer closes that hole for GET and HEAD only. Under the Referrer-Policy
// this app sends ("same-origin", see security_headers.go) a same-origin GET
// carries it and a cross-origin one does not, so a missing Referer is still a
// refusal. That asymmetry is exactly why the fallback stays off state-changing
// methods, where an attacker's page does send a Referer of its own: there the
// absence of all three headers remains a refusal, and a machine client belongs
// on Bearer or X-API-Key rather than on a cookie.
func sameOriginAPIRequest(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin":
		return true
	case "":
		// Fall through to Origin below.
	default:
		// cross-site, same-site and none are all refused outright — a present
		// header is authoritative, so Origin must not be able to override it.
		return false
	}

	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		return len(origins) == 1 && hostMatchesRequest(r, origins[0])
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	referers := r.Header.Values("Referer")
	return len(referers) == 1 && hostMatchesRequest(r, referers[0])
}

func hostMatchesRequest(r *http.Request, rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// privateNameSuffixes are DNS suffixes no one can register publicly.
var privateNameSuffixes = []string{
	".lan", ".local", ".home.arpa", ".internal", ".localdomain", ".localhost",
}

// unrebindableHost reports whether host is a name an attacker cannot point at
// this server by DNS rebinding. Rebinding needs a domain the attacker controls
// resolving, for a moment, to a trusted-network address; the browser then
// sends that domain as Host. So what is trusted is what nobody else can own:
// an IP literal, localhost, a single-label LAN name, a reserved private
// suffix, or the operator's own public_url host.
func unrebindableHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	switch {
	case host == "":
		return false
	case net.ParseIP(host) != nil, host == "localhost", !strings.Contains(host, "."):
		return true
	}
	for _, suffix := range privateNameSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	pub, err := url.Parse(config.PublicURL())
	return err == nil && strings.EqualFold(pub.Hostname(), host)
}
