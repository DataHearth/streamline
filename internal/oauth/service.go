package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	"github.com/datahearth/streamline/ent/oauthgrant"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/otelx"
)

const (
	accessTTL     = time.Hour
	refreshTTL    = 30 * 24 * time.Hour
	accessPrefix  = "sla_"
	refreshPrefix = "slr_"
	tokenBytes    = 32
	// familySeparator is no base64url character.
	familySeparator = "."

	maxAppsPerUser = 20
	touchInterval  = 5 * time.Minute

	grantAuthorizationCode = "authorization_code"
	grantRefreshToken      = "refresh_token"
	responseTypeCode       = "code"
	challengeS256          = "S256"

	codeInvalidRequest          = "invalid_request"
	codeInvalidGrant            = "invalid_grant"
	codeInvalidTarget           = "invalid_target"
	codeUnsupportedGrantType    = "unsupported_grant_type"
	codeUnsupportedResponseType = "unsupported_response_type"
	codeAccessDenied            = "access_denied"
)

var (
	// ErrInvalidRedirect is a redirect_uri the client's document does not
	// list. It is shown to the user: sending it back there is the attack.
	ErrInvalidRedirect = errors.New("oauth: redirect uri is not the client's")
	// ErrQuota is a consent past maxAppsPerUser.
	ErrQuota = errors.New("oauth: connected app quota exceeded")
	// ErrWritesOff is a consent to write while mcp.writes is off.
	ErrWritesOff = errors.New("oauth: assistants may not write on this server")
	// ErrInvalidToken is an access token that is unknown or expired.
	ErrInvalidToken = errors.New("oauth: invalid access token")
	// ErrGrantNotFound is a connected app that does not exist or is another
	// user's.
	ErrGrantNotFound = errors.New("oauth: connected app not found")

	meter        = otel.Meter("github.com/datahearth/streamline/internal/oauth")
	tokenCounter = otelx.Must(meter.Int64Counter(
		"streamline.oauth.tokens",
		metric.WithDescription("Token endpoint exchanges by grant type + outcome"),
	))
)

func init() {
	tokenCounter.Add(context.Background(), 0)
}

// RedirectError is an authorization request the client got wrong, which the
// client is told about: URI is its own redirect, carrying the error.
type RedirectError struct{ URI, code string }

func (e *RedirectError) Error() string {
	return "oauth: authorization request refused: " + e.code
}

// TokenError is a refused token request. Code is what the client is answered;
// the reason stays in the logs.
type TokenError struct{ Code, reason string }

func (e *TokenError) Error() string {
	return "oauth: " + e.Code + ": " + e.reason
}

func invalidGrant(reason string) error {
	return &TokenError{Code: codeInvalidGrant, reason: reason}
}

// AuthorizeRequest holds the parameters a client sends the user's browser to
// the authorization endpoint with.
type AuthorizeRequest struct {
	ClientID            string
	RedirectURI         string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
	// Scope is never refused and decides nothing: a client asks for all there
	// is, and the user chooses on the consent screen.
	Scope        string
	Resource     string
	ResponseType string
}

// ConsentInfo is what the user is shown before deciding.
type ConsentInfo struct {
	Client       Client
	RedirectHost string
	LoopbackOnly bool
}

// TokenResponse is the token endpoint's answer (RFC 6749, section 5.1).
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// GrantPurger drops the connected apps whose connection has long expired.
type GrantPurger interface {
	Purge(ctx context.Context, before time.Time) (int, error)
}

// Service is the authorization server.
type Service struct {
	store   db.Store
	clients *ClientResolver
	// issuer is fixed at construction, like the routes it is served under.
	issuer string
	codes  codeStore

	// exchangeMu is held for a whole token exchange, database included: a
	// refresh is a read, a decision and a write, and two of one token must not
	// interleave.
	exchangeMu sync.Mutex
	rotations  rotationMemory
}

// NewService returns the authorization server for the current Issuer.
func NewService(store db.Store, clients *ClientResolver) *Service {
	issuer, _ := Issuer()
	return &Service{
		store:     store,
		clients:   clients,
		issuer:    issuer,
		codes:     codeStore{pending: make(map[string]authorizationCode)},
		rotations: rotationMemory{recent: make(map[string]rotation)},
	}
}

func (s *Service) resource() string { return s.issuer + resourcePath }

// Inspect checks an authorization request and says who is asking.
// ErrInvalidClient and ErrInvalidRedirect are for the user to see; anything
// else wrong is a *RedirectError for the client.
func (s *Service) Inspect(
	ctx context.Context,
	req AuthorizeRequest,
) (ConsentInfo, error) {
	ctx, span := tracer.Start(ctx, "oauth.inspect")
	defer span.End()

	client, err := s.check(ctx, req)
	if err != nil {
		return ConsentInfo{}, otelx.RecordSpanError(span, err)
	}
	redirect, err := url.Parse(req.RedirectURI)
	if err != nil {
		return ConsentInfo{}, otelx.RecordSpanError(
			span, fmt.Errorf("%w: %w", ErrInvalidRedirect, err),
		)
	}
	return ConsentInfo{
		Client:       client,
		RedirectHost: redirect.Hostname(),
		LoopbackOnly: client.LoopbackOnly(),
	}, nil
}

// check settles who asks and where they are answered first: until both are
// known, an error has nowhere safe to be sent.
func (s *Service) check(ctx context.Context, req AuthorizeRequest) (Client, error) {
	client, err := s.clients.Resolve(ctx, req.ClientID)
	if err != nil {
		return Client{}, err
	}
	if !client.AllowsRedirect(req.RedirectURI) {
		return Client{}, ErrInvalidRedirect
	}
	switch {
	case req.ResponseType == "":
		return Client{}, s.redirectError(req, codeInvalidRequest)
	case req.ResponseType != responseTypeCode:
		return Client{}, s.redirectError(req, codeUnsupportedResponseType)
	case req.CodeChallengeMethod != challengeS256,
		!validChallenge(req.CodeChallenge):
		return Client{}, s.redirectError(req, codeInvalidRequest)
	case !s.isResource(req.Resource):
		return Client{}, s.redirectError(req, codeInvalidTarget)
	}
	return client, nil
}

// isResource accepts a request naming no resource: there is only one to mean.
func (s *Service) isResource(resource string) bool {
	return resource == "" || resource == s.resource()
}

func (s *Service) redirectError(req AuthorizeRequest, code string) error {
	return &RedirectError{
		URI:  s.redirect(req, url.Values{"error": {code}}),
		code: code,
	}
}

// redirect adds the answer to the client's redirect, whose own query stays as
// written.
func (s *Service) redirect(req AuthorizeRequest, answer url.Values) string {
	answer.Set("iss", s.issuer)
	if req.State != "" {
		answer.Set("state", req.State)
	}
	base, query, _ := strings.Cut(req.RedirectURI, "?")
	if query != "" {
		query += "&"
	}
	return base + "?" + query + answer.Encode()
}

// Decide records what the user answered to the consent screen and returns
// where to send their browser. jti is the session they answered from, and
// scope their choice, not the client's.
func (s *Service) Decide(
	ctx context.Context,
	userID uint32,
	jti string,
	req AuthorizeRequest,
	approve bool,
	scope apikey.Scope,
) (string, error) {
	ctx, span := tracer.Start(ctx, "oauth.decide", trace.WithAttributes(
		semconv.UserID(fmt.Sprint(userID)),
		attribute.Bool("oauth.approved", approve),
	))
	defer span.End()

	// Before check, whose fetch lasts as long as the app's server likes: a
	// password changed during it must not become the one the code is bound to.
	owner, err := s.store.FindUserByID(ctx, userID)
	if err != nil {
		return "", otelx.RecordSpanError(span, fmt.Errorf("find user: %w", err))
	}
	client, err := s.check(ctx, req)
	if err != nil {
		return "", otelx.RecordSpanError(span, err)
	}
	if !approve {
		return s.redirect(req, url.Values{"error": {codeAccessDenied}}), nil
	}
	if err := apikey.ScopeValidator(scope); err != nil {
		return "", otelx.RecordSpanError(span, fmt.Errorf("oauth: %w", err))
	}
	if scope == apikey.ScopeFull && !config.Get().MCP.Writes {
		return "", otelx.RecordSpanError(span, ErrWritesOff)
	}
	if err := s.checkQuota(ctx, userID, client.ID); err != nil {
		return "", otelx.RecordSpanError(span, err)
	}
	code := randomToken("")
	s.codes.put(hashToken(code), authorizationCode{
		userID:       userID,
		jti:          jti,
		passwordHash: owner.PasswordHash,
		client:       client,
		redirectURI:  req.RedirectURI,
		challenge:    req.CodeChallenge,
		scope:        scope,
		issuedAt:     time.Now(),
	})
	return s.redirect(req, url.Values{"code": {code}}), nil
}

// checkQuota refuses a new app at the cap. One already connected takes no new
// place, unless its connection expired and stopped counting.
func (s *Service) checkQuota(
	ctx context.Context,
	userID uint32,
	clientID string,
) error {
	n, err := s.store.CountOAuthGrantsByUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("count connected apps: %w", err)
	}
	if n < maxAppsPerUser {
		return nil
	}
	grants, err := s.store.ListOAuthGrantsByUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("list connected apps: %w", err)
	}
	if slices.ContainsFunc(grants, func(g *ent.OAuthGrant) bool {
		return g.ClientID == clientID && time.Now().Before(g.RefreshExpiresAt)
	}) {
		return nil
	}
	return ErrQuota
}

// Exchange answers the token endpoint. A refusal is a *TokenError; anything
// else is a failure of the server's own.
func (s *Service) Exchange(
	ctx context.Context,
	form url.Values,
) (TokenResponse, error) {
	grantType := form.Get("grant_type")
	label := grantType
	if label != grantAuthorizationCode && label != grantRefreshToken {
		label = "other"
	}
	ctx, span := tracer.Start(ctx, "oauth.exchange", trace.WithAttributes(
		attribute.String("oauth.grant_type", label),
	))
	defer span.End()

	tokens, err := s.exchange(ctx, grantType, form)
	outcome := "success"
	var refused *TokenError
	switch {
	case errors.As(err, &refused):
		outcome = refused.Code
	case err != nil:
		outcome = "error"
	}
	tokenCounter.Add(ctx, 1, metric.WithAttributes(
		attribute.String("grant_type", label),
		attribute.String("outcome", outcome),
	))
	if err != nil {
		return TokenResponse{}, otelx.RecordSpanError(span, err)
	}
	return tokens, nil
}

func (s *Service) exchange(
	ctx context.Context,
	grantType string,
	form url.Values,
) (TokenResponse, error) {
	var credential string
	switch grantType {
	case grantAuthorizationCode:
		credential = form.Get("code")
	case grantRefreshToken:
		credential = form.Get("refresh_token")
	case "":
		return TokenResponse{}, &TokenError{codeInvalidRequest, "no grant_type"}
	default:
		return TokenResponse{}, &TokenError{
			codeUnsupportedGrantType, "unsupported grant_type",
		}
	}
	clientID := form.Get("client_id")
	if credential == "" || clientID == "" {
		return TokenResponse{}, &TokenError{
			codeInvalidRequest, "no client_id, or nothing to exchange",
		}
	}
	if !s.isResource(form.Get("resource")) {
		return TokenResponse{}, &TokenError{
			codeInvalidTarget, "another resource",
		}
	}

	// A client that hangs up halfway must not cost it the connection: the write
	// could land with nobody left to remember the tokens it stored.
	ctx = context.WithoutCancel(ctx)
	s.exchangeMu.Lock()
	defer s.exchangeMu.Unlock()
	if grantType == grantRefreshToken {
		return s.refresh(ctx, credential, clientID)
	}
	return s.redeem(ctx, credential, clientID, form)
}

// redeem exchanges an authorization code for a grant's first tokens.
func (s *Service) redeem(
	ctx context.Context,
	code, clientID string,
	form url.Values,
) (TokenResponse, error) {
	c, ok := s.codes.take(hashToken(code))
	switch {
	case !ok:
		return TokenResponse{}, invalidGrant("unknown, used or expired code")
	case c.client.ID != clientID:
		return TokenResponse{}, invalidGrant("code of another client")
	case c.redirectURI != form.Get("redirect_uri"):
		return TokenResponse{}, invalidGrant("code sent to another redirect")
	case !c.verifies(form.Get("code_verifier")):
		return TokenResponse{}, invalidGrant("wrong code_verifier")
	}

	live, err := s.sessionLive(ctx, c.jti)
	if err != nil {
		return TokenResponse{}, err
	}
	if !live {
		return TokenResponse{}, invalidGrant("session ended since the consent")
	}
	err = s.checkQuota(ctx, c.userID, clientID)
	if errors.Is(err, ErrQuota) {
		return TokenResponse{}, invalidGrant("too many connected apps")
	}
	if err != nil {
		return TokenResponse{}, err
	}

	now := time.Now()
	family := randomToken(refreshPrefix)
	tokens := newTokens(string(c.scope), family)
	_, err = s.store.UpsertOAuthGrant(ctx, db.UpsertOAuthGrantParams{
		OwnerID:           c.userID,
		OwnerPasswordHash: c.passwordHash,
		ClientID:          c.client.ID,
		ClientName:        c.client.Name,
		ClientHost:        c.client.Host,
		Scope:             oauthgrant.Scope(c.scope),
		AccessTokenHash:   hashToken(tokens.AccessToken),
		AccessExpiresAt:   now.Add(accessTTL),
		RefreshTokenHash:  hashToken(tokens.RefreshToken),
		RefreshFamilyHash: hashToken(family),
		RefreshExpiresAt:  now.Add(refreshTTL),
	})
	if errors.Is(err, db.ErrOAuthOwnerChanged) {
		return TokenResponse{}, invalidGrant(err.Error())
	}
	if err != nil {
		return TokenResponse{}, fmt.Errorf("store grant: %w", err)
	}
	slog.InfoContext(ctx, "app connected",
		"oauth.client_host", c.client.Host,
		"oauth.scope", string(c.scope),
		"target.user.id", c.userID)
	return tokens, nil
}

func (s *Service) sessionLive(ctx context.Context, jti string) (bool, error) {
	session, err := s.store.FindSessionByJTI(ctx, jti)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("find session: %w", err)
	}
	return session.RevokedAt == nil && time.Now().Before(session.ExpiresAt), nil
}

// Authenticate returns the grant an access token belongs to, its owner loaded.
// ErrInvalidToken when it is unknown or expired; any other error is a store
// failure and says nothing about the token.
func (s *Service) Authenticate(
	ctx context.Context,
	accessToken string,
) (*ent.OAuthGrant, error) {
	ctx, span := tracer.Start(ctx, "oauth.authenticate")
	defer span.End()

	g, err := s.store.FindOAuthGrantByAccessHash(ctx, hashToken(accessToken))
	if ent.IsNotFound(err) {
		return nil, otelx.RecordSpanError(span, ErrInvalidToken)
	}
	if err != nil {
		return nil, otelx.RecordSpanError(
			span, fmt.Errorf("find grant by access token: %w", err),
		)
	}
	now := time.Now()
	if !now.Before(g.AccessExpiresAt) {
		return nil, otelx.RecordSpanError(span, ErrInvalidToken)
	}
	if g.LastUsedAt == nil || now.Sub(*g.LastUsedAt) >= touchInterval {
		if err := s.store.TouchOAuthGrant(ctx, g.ID, now); err != nil {
			slog.WarnContext(ctx, "failed to record connected app usage",
				"oauth.client_host", g.ClientHost, "error", err)
		}
	}
	return g, nil
}

// List returns the user's connected apps, newest first.
func (s *Service) List(
	ctx context.Context,
	userID uint32,
) ([]*ent.OAuthGrant, error) {
	ctx, span := tracer.Start(ctx, "oauth.list", trace.WithAttributes(
		semconv.UserID(fmt.Sprint(userID)),
	))
	defer span.End()

	grants, err := s.store.ListOAuthGrantsByUser(ctx, userID)
	if err != nil {
		return nil, otelx.RecordSpanError(
			span, fmt.Errorf("list connected apps: %w", err),
		)
	}
	return grants, nil
}

// Revoke disconnects one of the user's apps, its tokens with it.
func (s *Service) Revoke(ctx context.Context, userID, id uint32) error {
	ctx, span := tracer.Start(ctx, "oauth.revoke", trace.WithAttributes(
		semconv.UserID(fmt.Sprint(userID)),
	))
	defer span.End()

	n, err := s.store.DeleteOAuthGrant(ctx, userID, id)
	if err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("revoke connected app: %w", err),
		)
	}
	if n == 0 {
		return otelx.RecordSpanError(span, ErrGrantNotFound)
	}
	return nil
}

// Purge drops the grants whose refresh token expired before the cutoff.
func (s *Service) Purge(ctx context.Context, before time.Time) (int, error) {
	ctx, span := tracer.Start(ctx, "oauth.purge")
	defer span.End()

	n, err := s.store.PurgeOAuthGrants(ctx, before)
	if err != nil {
		return 0, otelx.RecordSpanError(
			span, fmt.Errorf("purge connected apps: %w", err),
		)
	}
	return n, nil
}

// newTokens makes a pair whose refresh token starts with its family, which all
// those of one consent share: only who held one of them can name it.
func newTokens(scope, family string) TokenResponse {
	return TokenResponse{
		AccessToken:  randomToken(accessPrefix),
		TokenType:    "Bearer",
		ExpiresIn:    int(accessTTL.Seconds()),
		RefreshToken: randomToken(family + familySeparator),
		Scope:        scope,
	}
}

func randomToken(prefix string) string {
	b := make([]byte, tokenBytes)
	rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
