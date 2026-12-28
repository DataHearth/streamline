package middleware

import (
	"context"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
)

// Delegated is the account a request to /api/v1 acts for and what it may do,
// once the account's credential has been checked: by this middleware for an API
// key, by the handler that dispatches the request in-process otherwise.
type Delegated struct {
	User *ent.User
	// Scope is what the request may do. It can be narrower than the
	// credential's own, never wider.
	Scope apikey.Scope
	// Key is the API key behind the credential, nil when there is none.
	Key *ent.ApiKey
}

type delegatedKey struct{}

// ContextWithDelegated marks a request built inside this process. Only Go code
// holding the context can set it: no header, cookie or path of a request from
// the network reaches it.
func ContextWithDelegated(ctx context.Context, d Delegated) context.Context {
	return context.WithValue(ctx, delegatedKey{}, d)
}

func IsDelegated(ctx context.Context) bool {
	_, ok := delegatedFrom(ctx)
	return ok
}

func delegatedFrom(ctx context.Context) (Delegated, bool) {
	d, ok := ctx.Value(delegatedKey{}).(Delegated)
	return d, ok
}
