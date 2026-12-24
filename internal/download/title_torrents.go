package download

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/otelx"
)

// RemoveOwedTorrents removes, with their data, the torrents of titles that
// were deleted with their files. The library's files go apart from this, so
// the data under the download folder is all a hardlink or copy import leaves
// on disk, and with its torrent removed nothing in streamline would point at
// it.
//
// What is owed is a row the title's delete transaction wrote, and each goes
// once its torrent is settled, so a client that is down or a process that
// dies in the middle leaves the rest for the next pass. The title's records
// stay whatever happens here (db.SettleOwnerlessRecords), so a torrent a
// client did not let go is still tracked, listed on the Torrents page and
// within reach of the seed reaper and the rotation.
//
// A client's failure is logged and is no error; an error is a list that could
// not be read.
func (d *download) RemoveOwedTorrents(ctx context.Context) error {
	rows, err := d.db.ListTitleTorrentRemovals(ctx)
	if err != nil || len(rows) == 0 {
		return err
	}
	ctx, span := tracer.Start(ctx, "download.remove_owed_torrents",
		trace.WithAttributes(attribute.Int("torrents.count", len(rows))))
	defer span.End()

	hashes := make([]string, 0, len(rows))
	for _, r := range rows {
		hashes = append(hashes, r.Hash)
	}
	// What still names a title is another title's torrent as well (an album
	// handed to a co-artist, a pack two titles came from, the same title added
	// again), and that title's files are still wanted.
	owned, err := d.db.OwnedTorrentHashes(ctx, hashes)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	byClient := map[string][]*ent.TitleTorrentRemoval{}
	for _, r := range rows {
		if _, ok := owned[r.Hash]; ok {
			slog.InfoContext(ctx,
				"a deleted title's torrent was kept: another title needs it",
				"client", r.Client, "hash", r.Hash)
			d.settleTorrentRemoval(ctx, r)
			continue
		}
		byClient[r.Client] = append(byClient[r.Client], r)
	}
	var (
		removed int
		errs    []error
	)
	for name, owed := range byClient {
		n, err := d.removeFromClient(ctx, name, owed)
		removed += n
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			slog.WarnContext(ctx,
				"a deleted title's torrents are still in their client, will retry",
				"client", name, "torrents.left", len(owed)-n, "error", err)
		}
	}
	span.SetAttributes(attribute.Int("torrents.removed", removed))
	_ = otelx.RecordSpanError(span, errors.Join(errs...))
	if removed > 0 {
		slog.InfoContext(ctx,
			"removed deleted titles' torrents and their data",
			"count", removed)
	}
	return nil
}

// settleTorrentRemoval drops a row nothing is owed for any more. One that
// cannot be dropped is settled again by the next pass, which finds its torrent
// gone.
func (d *download) settleTorrentRemoval(
	ctx context.Context,
	r *ent.TitleTorrentRemoval,
) {
	if err := d.db.DeleteTitleTorrentRemoval(ctx, r.ID); err != nil {
		slog.WarnContext(ctx, "could not clear a settled torrent removal",
			"client", r.Client, "hash", r.Hash, "error", err)
	}
}

// removeFromClient removes the torrents owed with their data from one client
// and returns how many are gone from it. It gives up on the client at its
// first failure: one that cannot be reached would cost a timeout per torrent.
// A disabled or removed client is not asked and nothing stays owed to it: its
// torrents are the operator's from then on. A torrent it no longer holds is
// gone already.
func (d *download) removeFromClient(
	ctx context.Context,
	name string,
	owed []*ent.TitleTorrentRemoval,
) (int, error) {
	dc, ok := config.FindDownloadClient(name)
	if !ok || !dc.Enabled {
		slog.WarnContext(
			ctx,
			"a deleted title's torrents stay in a client that is disabled or removed",
			"client",
			name,
			"torrents.left",
			len(owed),
		)
		for _, r := range owed {
			d.settleTorrentRemoval(ctx, r)
		}
		return 0, nil
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return 0, err
	}
	for i, r := range owed {
		err := client.RemoveTorrent(ctx, r.Hash, true)
		if err != nil && !errors.Is(err, ErrTorrentNotFound) {
			return i, fmt.Errorf("remove torrent %s: %w", r.Hash, err)
		}
		d.settleTorrentRemoval(ctx, r)
	}
	return len(owed), nil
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
