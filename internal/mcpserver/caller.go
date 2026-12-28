// Package mcpserver serves /mcp: a user's AI assistant acts there as that
// user, each tool composing requests to Streamline's own API.
package mcpserver

import (
	"context"
	"net/http"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	"github.com/datahearth/streamline/internal/server/middleware"
)

// WriteBlock names what keeps a call from writing, empty when nothing does.
type WriteBlock string

const (
	blockServer     WriteBlock = "server"
	blockUser       WriteBlock = "user"
	blockConnection WriteBlock = "connection"
)

// callerExtra is the TokenInfo.Extra entry holding the Caller.
const callerExtra = "caller"

type callerKey struct{}

// Caller is who a request to /mcp acts for.
type Caller struct {
	User *ent.User
	// Key is the API key it came with, nil for a connected app.
	Key *ent.ApiKey
	// Scope is what this call may do, which can be less than what the
	// connection was granted: Block then says why.
	Scope apikey.Scope
	Block WriteBlock
}

func (c Caller) delegated() middleware.Delegated {
	return middleware.Delegated{User: c.User, Scope: c.Scope, Key: c.Key}
}

// effectiveScope is the only place that decides whether a call may write: the
// server, the user and the connection must all allow it. The block names the
// first that does not, in that order, since a connection granted more would
// still be held by the other two.
func effectiveScope(
	granted apikey.Scope,
	serverWrites, userWrites bool,
) (apikey.Scope, WriteBlock) {
	switch {
	case !serverWrites:
		return apikey.ScopeRead, blockServer
	case !userWrites:
		return apikey.ScopeRead, blockUser
	case granted != apikey.ScopeFull:
		return apikey.ScopeRead, blockConnection
	}
	return apikey.ScopeFull, ""
}

// verifyCaller hands the SDK the caller this package authenticated.
func verifyCaller(
	ctx context.Context,
	_ string,
	_ *http.Request,
) (*mcpauth.TokenInfo, error) {
	c, ok := ctx.Value(callerKey{}).(Caller)
	if !ok {
		return nil, mcpauth.ErrInvalidToken
	}
	return &mcpauth.TokenInfo{Extra: map[string]any{callerExtra: c}}, nil
}

func callerFrom(req mcp.Request) Caller {
	return req.GetExtra().TokenInfo.Extra[callerExtra].(Caller)
}
