package oauth

import (
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/datahearth/streamline/ent/apikey"
)

const (
	formContentType = "application/x-www-form-urlencoded"
	// maxTokenForm is far over any token request: this is the one endpoint
	// here anyone can post to.
	maxTokenForm = 64 << 10
)

// protectedResource is the RFC 9728 document of /mcp.
type protectedResource struct {
	Resource               string   `json:"resource"`
	AuthorizationServers   []string `json:"authorization_servers"`
	ScopesSupported        []string `json:"scopes_supported"`
	BearerMethodsSupported []string `json:"bearer_methods_supported"`
}

// serverMetadata is the RFC 8414 document of the issuer.
type serverMetadata struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	ResponseTypes         []string `json:"response_types_supported"`
	GrantTypes            []string `json:"grant_types_supported"`
	Scopes                []string `json:"scopes_supported"`
	TokenAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
	ChallengeMethods      []string `json:"code_challenge_methods_supported"`
	ClientIDDocuments     bool     `json:"client_id_metadata_document_supported"`
	IssuerInResponse      bool     `json:"authorization_response_iss_parameter_supported"`
}

// Routes serves the discovery documents and the token endpoint at their full
// paths, and 404 for anything else.
func (s *Service) Routes() http.Handler {
	scopes := []string{string(apikey.ScopeRead), string(apikey.ScopeFull)}
	resource := document(protectedResource{
		Resource:               s.resource(),
		AuthorizationServers:   []string{s.issuer},
		ScopesSupported:        scopes,
		BearerMethodsSupported: []string{"header"},
	})

	r := chi.NewRouter()
	r.Get("/.well-known/oauth-protected-resource", resource)
	r.Get("/.well-known/oauth-protected-resource"+resourcePath, resource)
	r.Get("/.well-known/oauth-authorization-server", document(serverMetadata{
		Issuer:                s.issuer,
		AuthorizationEndpoint: s.issuer + "/oauth/authorize",
		TokenEndpoint:         s.issuer + "/oauth/token",
		ResponseTypes:         []string{responseTypeCode},
		GrantTypes:            []string{grantAuthorizationCode, grantRefreshToken},
		Scopes:                slices.Concat(scopes, []string{"offline_access"}),
		TokenAuthMethods:      []string{authMethodNone},
		ChallengeMethods:      []string{challengeS256},
		ClientIDDocuments:     true,
		IssuerInResponse:      true,
	}))
	r.Post("/oauth/token", s.token)
	return r
}

func document(body any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, body)
	}
}

func (s *Service) token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")

	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != formContentType {
		writeTokenError(w, r, http.StatusBadRequest, codeInvalidRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTokenForm)
	if err := r.ParseForm(); err != nil {
		writeTokenError(w, r, http.StatusBadRequest, codeInvalidRequest)
		return
	}

	tokens, err := s.Exchange(r.Context(), r.PostForm)
	var refused *TokenError
	switch {
	case errors.As(err, &refused):
		slog.InfoContext(r.Context(), "token request refused",
			"oauth.error", refused.Code, "reason", refused.reason)
		writeTokenError(w, r, http.StatusBadRequest, refused.Code)
	case err != nil:
		slog.ErrorContext(r.Context(), "token request failed", "error", err)
		writeTokenError(w, r, http.StatusInternalServerError, "server_error")
	default:
		writeJSON(w, r, http.StatusOK, tokens)
	}
}

func writeTokenError(
	w http.ResponseWriter,
	r *http.Request,
	status int,
	code string,
) {
	writeJSON(w, r, status, map[string]string{"error": code})
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.WarnContext(r.Context(), "oauth response write failed", "error", err)
	}
}
