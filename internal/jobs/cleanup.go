package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/scheduler"
)

// Cleanup returns a JobFunc that purges old download records, torrents no
// record tracks and events past their retention. Each purge runs whatever the
// others did, and the run reports every failure: the record purge refuses to
// run while a download client cannot be listed, which is no reason for the
// events table to grow until that client is back or its entry removed.
func Cleanup(c download.Cleaner) scheduler.JobFunc {
	return func(ctx context.Context) error {
		return errors.Join(
			c.PurgeOldRecords(ctx),
			c.PurgeOrphanedTorrents(ctx),
			purgeEvents(ctx),
		)
	}
}

func purgeEvents(ctx context.Context) error {
	retention, err := time.ParseDuration(config.Get().Events.Retention)
	if err != nil {
		return fmt.Errorf("events.retention: %w", err)
	}
	n, err := events.PurgeOldEvents(ctx, retention)
	if err != nil {
		return fmt.Errorf("purge old events: %w", err)
	}
	if n > 0 {
		slog.InfoContext(ctx, "cleanup: purged old events", "count", n)
	}
	return nil
}
