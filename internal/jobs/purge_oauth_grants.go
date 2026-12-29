package jobs

import (
	"context"
	"log/slog"
	"time"

	"github.com/datahearth/streamline/internal/oauth"
	"github.com/datahearth/streamline/internal/scheduler"
)

// OAuthGrantPurgeGrace is how long a connected app is kept past the expiry of
// its refresh token, so that the account page does not lose it without a
// trace.
const OAuthGrantPurgeGrace = 7 * 24 * time.Hour

// PurgeOAuthGrants returns a scheduler JobFunc that deletes the connected apps
// whose refresh token expired more than OAuthGrantPurgeGrace ago. Intended to
// run hourly.
func PurgeOAuthGrants(p oauth.GrantPurger) scheduler.JobFunc {
	return func(ctx context.Context) error {
		n, err := p.Purge(ctx, time.Now().Add(-OAuthGrantPurgeGrace))
		if err != nil {
			return err
		}
		if n > 0 {
			slog.InfoContext(ctx, "purged expired connected apps", "count", n)
		}
		return nil
	}
}
