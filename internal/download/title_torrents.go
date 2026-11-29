package download

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

// TitleTorrents lists the torrents streamline holds for a title, for
// RemoveTitleTorrents once the title is deleted: the records name no title
// after that. A failed read lists none, which leaves the torrents in their
// client and still tracked.
func (d *download) TitleTorrents(
	ctx context.Context,
	kind db.TitleKind,
	id uint32,
) []db.TorrentRef {
	torrents, err := d.db.TitleTorrents(ctx, kind, id)
	if err != nil {
		slog.WarnContext(ctx,
			"listing a title's torrents failed; they stay in their client",
			"title.kind", kind, "title.id", id, "error", err)
	}
	return torrents
}

// RemoveTitleTorrents removes, with their data, the torrents of a title that
// was deleted with its files, and returns at once. The library's files are
// gone by then, so the data under the download folder is all a hardlink or
// copy import leaves on disk, and with its torrent removed nothing in
// streamline would point at it.
//
// The removal runs apart from the request that asked for it: a client that
// is slow or down answers each call only after its timeout, and a request cut
// short in the middle would leave the title half deleted. The title's records
// stay whatever happens here (db.SettleOwnerlessRecords), so a torrent a
// client did not let go is still tracked, listed on the Torrents page and
// within reach of the seed reaper and the rotation.
func (d *download) RemoveTitleTorrents(
	ctx context.Context,
	torrents []db.TorrentRef,
) {
	if len(torrents) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	go func() {
		defer observability.RecoverPanic(
			ctx, "removing a deleted title's torrents", nil,
		)
		d.removeTitleTorrents(ctx, torrents)
	}()
}

func (d *download) removeTitleTorrents(
	ctx context.Context,
	torrents []db.TorrentRef,
) {
	ctx, span := tracer.Start(ctx, "download.remove_title_torrents",
		trace.WithAttributes(attribute.Int("torrents.count", len(torrents))))
	defer span.End()

	hashes := make([]string, 0, len(torrents))
	for _, t := range torrents {
		hashes = append(hashes, t.Hash)
	}
	// Read after the delete: what still names a title then is another title's
	// torrent as well (an album handed to a co-artist, a pack two titles came
	// from), and that title's files are still wanted.
	owned, err := d.db.OwnedTorrentHashes(ctx, hashes)
	if err != nil {
		slog.WarnContext(ctx, "a deleted title's torrents were left in place",
			"torrents", len(torrents), "error", otelx.RecordSpanError(span, err))
		return
	}
	byClient := map[string][]string{}
	for _, t := range torrents {
		if _, ok := owned[t.Hash]; !ok {
			byClient[t.Client] = append(byClient[t.Client], t.Hash)
		}
	}
	var (
		removed int
		errs    []error
	)
	for name, hashes := range byClient {
		n, err := d.removeFromClient(ctx, name, hashes)
		removed += n
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			slog.WarnContext(ctx,
				"a deleted title's torrents were left in their client",
				"client", name, "torrents.left", len(hashes)-n, "error", err)
		}
	}
	span.SetAttributes(attribute.Int("torrents.removed", removed))
	_ = otelx.RecordSpanError(span, errors.Join(errs...))
	if removed > 0 {
		slog.InfoContext(ctx,
			"removed a deleted title's torrents and their data",
			"count", removed)
	}
}

// removeFromClient removes hashes with their data from one client and returns
// how many are gone from it. It gives up on the client at its first failure:
// one that cannot be reached would cost a timeout per torrent. A disabled or
// removed client is not asked at all, and a torrent it no longer holds is gone
// already.
func (d *download) removeFromClient(
	ctx context.Context,
	name string,
	hashes []string,
) (int, error) {
	dc, ok := config.FindDownloadClient(name)
	if !ok || !dc.Enabled {
		return 0, nil
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return 0, err
	}
	for i, hash := range hashes {
		err := client.RemoveTorrent(ctx, hash, true)
		if err != nil && !errors.Is(err, ErrTorrentNotFound) {
			return i, fmt.Errorf("remove torrent %s: %w", hash, err)
		}
	}
	return len(hashes), nil
}

// SettleOwnerlessRecords dismisses the records still in flight for a title
// that is gone. A title delete settles its own; this is for the rows a
// cascade removes (an episode the provider stopped listing, a merged album),
// on the monitor tick.
func (d *download) SettleOwnerlessRecords(ctx context.Context) error {
	n, err := d.db.SettleOwnerlessRecords(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		slog.InfoContext(ctx,
			"dismissed download records whose title is gone", "count", n)
	}
	return nil
}
