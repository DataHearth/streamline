package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/buildinfo"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/oauth"
	"github.com/datahearth/streamline/internal/utils/httputil"
)

// accessTokenPrefix marks an access token issued for /mcp. Anything else is
// taken for an API key.
const accessTokenPrefix = "sla_"

// httpCallKey holds the context of the HTTP call a request came in on, whose
// values the SDK keeps and whose cancellation it does not.
type httpCallKey struct{}

// APIKeyValidator checks an API key. auth.ErrInvalidAPIKey is a verdict on the
// key, any other error a failure of the store.
type APIKeyValidator interface {
	ValidateAPIKey(ctx context.Context, key string) (*ent.ApiKey, error)
}

// handler authenticates every request itself, in front of the SDK, which reads
// neither X-API-Key nor tells a failing store from a bad token.
type handler struct {
	keys      APIKeyValidator
	grants    *oauth.Service
	limiter   auth.Limiter
	challenge string
	next      http.Handler
}

// NewHandler serves /mcp. root is the router its tools call the API through.
// grants is nil while OAuth is off, which leaves API keys. limiter meters
// invalid API keys per client address, nil meters nothing.
func NewHandler(
	root http.Handler,
	keys APIKeyValidator,
	grants *oauth.Service,
	limiter auth.Limiter,
) http.Handler {
	return newHandler(root, keys, grants, limiter, tools)
}

func newHandler(
	root http.Handler,
	keys APIKeyValidator,
	grants *oauth.Service,
	limiter auth.Limiter,
	defs []toolDef,
) http.Handler {
	version := buildinfo.Version
	if version == "" {
		version = "dev"
	}
	server := newServer(
		&mcp.Implementation{
			Name: "streamline", Title: "Streamline", Version: version,
		},
		Dispatcher{Root: root},
		defs,
	)
	stream := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{
			// The current protocol revision is served statelessly only.
			Stateless:    true,
			JSONResponse: true,
			Logger:       slog.Default(),
			// It refuses a public Host on a loopback connection, which is every
			// request behind a reverse proxy on this machine. What it guards
			// against is a rebound page, and that has no credential to send.
			DisableLocalhostProtection: true,
		},
	)

	challenge := "Bearer"
	if issuer, on := oauth.Issuer(); on && grants != nil {
		challenge = fmt.Sprintf(
			"Bearer resource_metadata=%q",
			issuer+"/.well-known/oauth-protected-resource/mcp",
		)
	}
	return &handler{
		keys:      keys,
		grants:    grants,
		limiter:   limiter,
		challenge: challenge,
		next: mcpauth.RequireBearerToken(
			verifyCaller,
			&mcpauth.RequireBearerTokenOptions{AllowMissingExpiration: true},
		)(stream),
	}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token := credential(r)
	if token == "" {
		h.unauthorized(w)
		return
	}
	c, err := h.authenticate(ctx, token)
	switch {
	case errors.Is(err, oauth.ErrInvalidToken):
		// Not metered: hosted assistants call for all their users from a few
		// shared addresses, and every connection's token expires hourly.
		slog.InfoContext(ctx, "assistant refused, its access token is not valid")
		h.unauthorized(w)
		return
	case errors.Is(err, auth.ErrInvalidAPIKey):
		slog.InfoContext(ctx, "assistant refused, its API key is not valid")
		if h.limiter != nil {
			ok, wait := h.limiter.Allow(httputil.ClientIPString(r))
			if !ok {
				w.Header().Set("Retry-After", httputil.RetryAfterSeconds(wait))
				http.Error(
					w, "too many failed attempts", http.StatusTooManyRequests,
				)
				return
			}
		}
		h.unauthorized(w)
		return
	case err != nil:
		slog.ErrorContext(ctx, "assistant credential lookup failed", "error", err)
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}

	ctx = auth.ContextWithClaims(ctx, c.delegated().Claims())
	ctx = context.WithValue(ctx, callerKey{}, c)
	ctx = context.WithValue(ctx, httpCallKey{}, r.Context())
	r = r.Clone(ctx)
	// The SDK wants a bearer token and keeps the headers for the tools: the
	// real credential stops here.
	r.Header.Del("X-API-Key")
	r.Header.Del("Cookie")
	r.Header.Set("Authorization", "Bearer verified")
	h.next.ServeHTTP(w, r)
}

func (h *handler) unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", h.challenge)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// authenticate settles who calls and what this call may do. Both are read
// again on every request, so a switch, a role or a revoked connection counts
// from the next one.
func (h *handler) authenticate(ctx context.Context, token string) (Caller, error) {
	var (
		c       Caller
		granted apikey.Scope
	)
	if strings.HasPrefix(token, accessTokenPrefix) {
		if h.grants == nil {
			return Caller{}, oauth.ErrInvalidToken
		}
		g, err := h.grants.Authenticate(ctx, token)
		if err != nil {
			return Caller{}, err
		}
		c.User, granted = g.Edges.Owner, apikey.Scope(g.Scope)
	} else {
		k, err := h.keys.ValidateAPIKey(ctx, token)
		if err != nil {
			return Caller{}, err
		}
		c.User, c.Key, granted = k.Edges.Owner, k, k.Scope
	}
	c.Scope, c.Block = effectiveScope(
		granted, config.Get().MCP.Writes, c.User.AssistantWrites,
	)
	return c, nil
}

// credential reads an API key or an access token from either header a client
// may use, X-API-Key first as on /api/v1.
func credential(r *http.Request) string {
	if key := r.Header.Get("X-API-Key"); key != "" {
		return key
	}
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}
