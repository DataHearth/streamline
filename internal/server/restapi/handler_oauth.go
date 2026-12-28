package restapi

import (
	"context"
	"errors"
	"log/slog"

	"github.com/datahearth/streamline/ent/apikey"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/oauth"
)

// GetOAuthConsent says who asks for access to the caller's account, or where
// to send the browser when the app must be told its request is wrong.
func (s *Server) GetOAuthConsent(
	ctx context.Context,
	req GetOAuthConsentRequestObject,
) (GetOAuthConsentResponseObject, error) {
	if s.oauth == nil {
		return GetOAuthConsent404JSONResponse{
			NotFoundJSONResponse: errOAuthDisabled(),
		}, nil
	}
	if !signedIn(ctx) {
		return GetOAuthConsent401JSONResponse{
			UnauthorizedJSONResponse: errLoginRequired(),
		}, nil
	}
	out := OAuthConsent{ServerWrites: config.Get().MCP.Writes}
	info, err := s.oauth.Inspect(ctx, oauth.AuthorizeRequest{
		ClientID:            deref(req.Params.ClientId),
		RedirectURI:         deref(req.Params.RedirectUri),
		State:               deref(req.Params.State),
		CodeChallenge:       deref(req.Params.CodeChallenge),
		CodeChallengeMethod: deref(req.Params.CodeChallengeMethod),
		Scope:               deref(req.Params.Scope),
		Resource:            deref(req.Params.Resource),
		ResponseType:        deref(req.Params.ResponseType),
	})
	if err != nil {
		if to, ok := clientRedirect(ctx, err); ok {
			out.RedirectTo = &to
			return GetOAuthConsent200JSONResponse(out), nil
		}
		if refused, ok := consentRefused(ctx, err); ok {
			return GetOAuthConsent422JSONResponse{
				UnprocessableEntityJSONResponse: refused,
			}, nil
		}
		return nil, err
	}
	out.ClientName = info.Client.Name
	out.ClientHost = info.Client.Host
	out.RedirectHost = info.RedirectHost
	out.LoopbackOnly = info.LoopbackOnly
	return GetOAuthConsent200JSONResponse(out), nil
}

// DecideOAuthConsent connects the app to the caller's account, or tells it the
// caller refused.
func (s *Server) DecideOAuthConsent(
	ctx context.Context,
	req DecideOAuthConsentRequestObject,
) (DecideOAuthConsentResponseObject, error) {
	if s.oauth == nil {
		return DecideOAuthConsent404JSONResponse{
			NotFoundJSONResponse: errOAuthDisabled(),
		}, nil
	}
	if !signedIn(ctx) {
		return DecideOAuthConsent401JSONResponse{
			UnauthorizedJSONResponse: errLoginRequired(),
		}, nil
	}
	scope := apikey.Scope(derefOr(req.Body.Scope))
	if req.Body.Approve && apikey.ScopeValidator(scope) != nil {
		return DecideOAuthConsent422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(
				"scope must be read or full",
			),
		}, nil
	}
	claims := auth.ClaimsFromContext(ctx)
	to, err := s.oauth.Decide(
		ctx,
		claims.UserID,
		claims.JTI,
		oauth.AuthorizeRequest{
			ClientID:            req.Body.ClientId,
			RedirectURI:         req.Body.RedirectUri,
			State:               deref(req.Body.State),
			CodeChallenge:       deref(req.Body.CodeChallenge),
			CodeChallengeMethod: deref(req.Body.CodeChallengeMethod),
			Resource:            deref(req.Body.Resource),
			ResponseType:        deref(req.Body.ResponseType),
		},
		req.Body.Approve,
		scope,
	)
	if err != nil {
		if to, ok := clientRedirect(ctx, err); ok {
			return DecideOAuthConsent200JSONResponse{RedirectTo: to}, nil
		}
		if refused, ok := consentRefused(ctx, err); ok {
			return DecideOAuthConsent422JSONResponse{
				UnprocessableEntityJSONResponse: refused,
			}, nil
		}
		return nil, err
	}
	return DecideOAuthConsent200JSONResponse{RedirectTo: to}, nil
}

// signedIn reports whether the caller holds a session on an account of their
// own. An API key has no JTI and the trusted-network grant no account:
// neither is a person who can hand out access.
func signedIn(ctx context.Context) bool {
	claims := auth.ClaimsFromContext(ctx)
	return claims != nil && claims.UserID != 0 && claims.JTI != ""
}

// clientRedirect is where to send the browser when err is for the app to
// hear, not the user.
func clientRedirect(ctx context.Context, err error) (string, bool) {
	redirect, ok := errors.AsType[*oauth.RedirectError](err)
	if !ok {
		return "", false
	}
	slog.InfoContext(ctx, "app sent back over a wrong authorization request",
		"error", err)
	return redirect.URI, true
}

// consentRefused is the 422 of a consent refused for a reason the user can
// read. Why a client document was not usable stays in the log: the answer
// would otherwise tell a caller what the server can reach.
func consentRefused(
	ctx context.Context,
	err error,
) (UnprocessableEntityJSONResponse, bool) {
	var code, message string
	switch {
	case ctx.Err() != nil:
		return UnprocessableEntityJSONResponse{}, false
	case errors.Is(err, oauth.ErrInvalidClient):
		code, message = codeInvalidClient, "this app could not be identified"
	case errors.Is(err, oauth.ErrInvalidRedirect):
		code = codeInvalidRedirect
		message = "this app asked for an answer at an address that is not its own"
	case errors.Is(err, oauth.ErrQuota):
		code = codeConnectedAppQuota
		message = "too many connected apps; disconnect one first"
	case errors.Is(err, oauth.ErrWritesOff):
		code = codeAssistantWritesOff
		message = "this server does not let assistants make changes"
	default:
		return UnprocessableEntityJSONResponse{}, false
	}
	slog.InfoContext(ctx, "app connection refused", "reason", code, "error", err)
	return UnprocessableEntityJSONResponse{Message: message, Code: &code}, true
}

// ListMyConnectedApps returns the apps connected to the caller's account.
func (s *Server) ListMyConnectedApps(
	ctx context.Context,
	_ ListMyConnectedAppsRequestObject,
) (ListMyConnectedAppsResponseObject, error) {
	claims := auth.ClaimsFromContext(ctx)
	if claims == nil || claims.UserID == 0 {
		return ListMyConnectedApps401JSONResponse{
			UnauthorizedJSONResponse: unauthorizedResp("unauthorized"),
		}, nil
	}
	apps, err := s.connectedApps(ctx, claims.UserID)
	if err != nil {
		return nil, err
	}
	return ListMyConnectedApps200JSONResponse(apps), nil
}

// connectedApps lists the apps connected to an account, none while OAuth is
// off and no app's tokens are accepted.
func (s *Server) connectedApps(
	ctx context.Context,
	userID uint32,
) ([]ConnectedApp, error) {
	if s.oauth == nil {
		return []ConnectedApp{}, nil
	}
	grants, err := s.oauth.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]ConnectedApp, 0, len(grants))
	for _, g := range grants {
		out = append(out, toAPIConnectedApp(g))
	}
	return out, nil
}

// RevokeMyConnectedApp disconnects one of the caller's apps. Foreign/missing
// IDs surface 404 — callers must not leak ownership information.
func (s *Server) RevokeMyConnectedApp(
	ctx context.Context,
	req RevokeMyConnectedAppRequestObject,
) (RevokeMyConnectedAppResponseObject, error) {
	claims := auth.ClaimsFromContext(ctx)
	if claims == nil || claims.UserID == 0 {
		return RevokeMyConnectedApp401JSONResponse{
			UnauthorizedJSONResponse: unauthorizedResp("unauthorized"),
		}, nil
	}
	if s.oauth == nil {
		return RevokeMyConnectedApp404JSONResponse{
			NotFoundJSONResponse: errOAuthDisabled(),
		}, nil
	}
	if err := s.oauth.Revoke(ctx, claims.UserID, req.Id); err != nil {
		if errors.Is(err, oauth.ErrGrantNotFound) {
			return RevokeMyConnectedApp404JSONResponse{
				NotFoundJSONResponse: notFoundResp("not found"),
			}, nil
		}
		return nil, err
	}
	return RevokeMyConnectedApp204Response{}, nil
}
