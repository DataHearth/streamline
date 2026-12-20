package download

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/otelx"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// RunSelectionPass resolves every download_record still parked at
// selection_state=pending (spec §4.5) — a magnet grab whose keep-set
// couldn't be computed at grab time because the file list wasn't known yet.
// One bad record must not starve the rest, so per-record failures are
// logged and the loop continues; only the initial list query fails the
// whole pass.
// by jobs.FileSelection, which paces itself on it; nothing in this package
// reads it, which is all unparam can see.
//
//nolint:unparam // the count is consumed through download.SelectionResolver
func (d *download) RunSelectionPass(ctx context.Context) (int, error) {
	ctx, span := tracer.Start(ctx, "download.run_selection_pass")
	defer span.End()

	records, err := d.db.ListPendingSelectionRecords(ctx)
	if err != nil {
		return 0, otelx.RecordSpanError(
			span, fmt.Errorf("list pending selection records: %w", err),
		)
	}
	span.SetAttributes(attribute.Int("records.count", len(records)))

	for _, rec := range records {
		if err := d.resolvePendingSelection(ctx, rec); err != nil {
			slog.WarnContext(ctx, "file selection: resolve record failed",
				"record.id", rec.ID, "hash", rec.TorrentHash, "error", err)
		}
	}
	return len(records), nil
}

// resolvePendingSelection resolves one pending record: metadata not yet
// known is a no-op (unless the grace window expired), a zero-match keep-set
// drops the release (spec §6 rule 1), and a partial or full match applies or
// confirms the selection exactly like Flow A's post-add confirmation. An album
// or a pack record takes its keep-set from its albums, any other from its
// episodes.
func (d *download) resolvePendingSelection(
	ctx context.Context, rec *ent.DownloadRecord,
) error {
	ctx, span := tracer.Start(ctx, "download.resolve_selection",
		trace.WithAttributes(
			attribute.Int64("download_record.id", int64(rec.ID)),
		),
	)
	defer span.End()

	dc, ok := config.FindDownloadClient(rec.DownloadClientName)
	if !ok {
		return otelx.RecordSpanError(span, fmt.Errorf(
			"download client %q not found", rec.DownloadClientName,
		))
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}

	clientFiles, err := client.ListFiles(ctx, rec.TorrentHash)
	switch {
	case errors.Is(err, ErrNotSupported):
		// This client can never report a per-file list at all — terminal,
		// same as an unsupported SetWantedFiles confirmation below.
		return d.finalizePending(
			ctx, span, client, rec, downloadrecord.SelectionStateUnsupported,
		)
	case err != nil:
		if time.Since(rec.CreateTime) <=
			config.Get().Download.SelectionGraceDuration() {
			// Could be transient (a client briefly unreachable) or permanent
			// (a removed hash, a dead host) — indistinguishable this tick, so
			// retry until the grace window says otherwise.
			return otelx.RecordSpanError(span, fmt.Errorf("list files: %w", err))
		}
		// Grace expired with ListFiles still erroring: give up exactly like
		// an empty listing past the deadline, rather than stranding the
		// record at pending forever on a hash the client will never resolve.
		return d.finalizePending(
			ctx, span, client, rec, downloadrecord.SelectionStateSkipped,
		)
	}

	if len(clientFiles) == 0 {
		if time.Since(rec.CreateTime) <=
			config.Get().Download.SelectionGraceDuration() {
			// Metadata not yet resolved (e.g. a magnet still fetching peers)
			// — try again next tick.
			return nil
		}
		// Give up rather than hang forever on a magnet whose metadata never
		// arrives: download the whole torrent instead.
		return d.finalizePending(
			ctx, span, client, rec, downloadrecord.SelectionStateSkipped,
		)
	}

	files := make([]metaFile, len(clientFiles))
	for i, f := range clientFiles {
		files[i] = metaFile{Index: f.Index, Path: f.Path, Size: f.Size}
	}
	switch {
	case rec.Edges.Album != nil:
		return d.resolvePendingAlbum(ctx, span, client, rec, files)
	case rec.Edges.Artist != nil:
		return d.resolvePendingPack(ctx, span, client, rec, files)
	}

	show, err := d.showForRecord(ctx, rec)
	if err != nil {
		return otelx.RecordSpanError(span, fmt.Errorf("resolve show: %w", err))
	}
	wanted := db.RecordEpisodeIDs(rec)
	keep, keptBytes, matched := computeKeepSet(files, show, wanted)

	if matched == 0 {
		// Nothing in this torrent serves any wanted episode, and nothing in
		// it ever will — the importer runs the same matcher over the same
		// basenames, so downloading the rest buys nothing (spec §6 rule 1).
		reason := fmt.Sprintf(
			"no files in this release matched wanted episodes %s",
			strings.Join(episodeLabels(show, wanted), ", "),
		)
		if err := d.failPending(ctx, span, rec, reason); err != nil {
			return err
		}
		if anchor := rec.Edges.AnchorEpisode; anchor != nil {
			if ierr := d.db.IncrementEpisodeGrabFailures(
				ctx, anchor.ID,
			); ierr != nil {
				slog.WarnContext(ctx,
					"file selection: bump episode grab_failures failed",
					"episode.id", anchor.ID, "error", ierr)
			}
		}
		if err := d.removeDropped(ctx, span, client, rec); err != nil {
			return err
		}
		slog.WarnContext(ctx, "file selection: dropped zero-match magnet",
			"record.id", rec.ID, "hash", rec.TorrentHash,
			"episodes", wanted, "files", clientFiles)
		return nil
	}

	videoTotal := countVideoCandidates(files)
	if len(keep) == len(files) || matched == videoTotal {
		// Every candidate serves a wanted episode: not selective, take it
		// whole.
		return d.finalizePending(
			ctx, span, client, rec, downloadrecord.SelectionStateSkipped,
		)
	}
	return d.applyPendingKeep(
		ctx, span, client, rec, &pendingSelection{files: keep, bytes: keptBytes},
	)
}

// resolvePendingAlbum narrows an album magnet to its wanted tracks' files, or
// takes it whole when albumKeepSet cannot narrow it. The album is reloaded
// because the keep-set needs its tracks and their files, which the pending
// list does not carry.
func (d *download) resolvePendingAlbum(
	ctx context.Context,
	span trace.Span,
	client Client,
	rec *ent.DownloadRecord,
	files []metaFile,
) error {
	alb, err := d.db.FindAlbumByID(ctx, rec.Edges.Album.ID)
	if err != nil {
		return otelx.RecordSpanError(span, fmt.Errorf("load album: %w", err))
	}
	sel := albumKeepSet(files, alb, rec.ReplaceMode)
	if sel == nil {
		return d.finalizePending(
			ctx, span, client, rec, downloadrecord.SelectionStateSkipped,
		)
	}
	return d.applyPendingKeep(ctx, span, client, rec, sel)
}

// resolvePendingPack narrows a discography magnet to its linked albums'
// folders. A pack no folder of which matches a linked album that still wants
// a track is dropped: the pack import matches folders the same way, so it
// would place nothing. Unlike an episode drop, no grab_failures is bumped: the
// miss belongs to the release, not to any one of the albums it links.
func (d *download) resolvePendingPack(
	ctx context.Context,
	span trace.Span,
	client Client,
	rec *ent.DownloadRecord,
	files []metaFile,
) error {
	albums := make([]*ent.Album, 0, len(rec.Edges.Albums))
	for _, linked := range rec.Edges.Albums {
		alb, err := d.db.FindAlbumByID(ctx, linked.ID)
		if err != nil {
			return otelx.RecordSpanError(
				span, fmt.Errorf("load pack album %d: %w", linked.ID, err),
			)
		}
		albums = append(albums, alb)
	}
	sel, matched := packKeepSet(files, albums, rec.ReplaceMode)
	switch {
	case matched == 0:
		err := d.failPending(ctx, span, rec,
			"no folder of this release matched the albums it was grabbed for")
		if err != nil {
			return err
		}
		if err := d.removeDropped(ctx, span, client, rec); err != nil {
			return err
		}
		slog.WarnContext(ctx,
			"file selection: dropped a pack magnet that matched no linked album",
			"record.id", rec.ID, "hash", rec.TorrentHash, "files", len(files))
		return nil
	case sel == nil:
		return d.finalizePending(
			ctx, span, client, rec, downloadrecord.SelectionStateSkipped,
		)
	}
	return d.applyPendingKeep(ctx, span, client, rec, sel)
}

// failPending is the DB half of dropping a pending record whose torrent serves
// nothing it was grabbed for.
//
// The DB writes land first, RemoveTorrent last: they're the cheap, reversible
// half. A RemoveTorrent that runs first and then fails to write would strand
// the record at pending with no torrent left behind it —
// ListPendingSelectionRecords filters on selection_state alone, so a pending
// record with a dead hash would re-enter this pass every tick until the 14-day
// failed-record retention, erroring against a hash that no longer exists.
// Flipping selection_state to skipped here (alongside the fail) is what takes
// it out of that query for good, whether or not RemoveTorrent still succeeds.
func (d *download) failPending(
	ctx context.Context,
	span trace.Span,
	rec *ent.DownloadRecord,
	reason string,
) error {
	if err := d.db.SetDownloadRecordSelection(
		ctx, rec.ID, downloadrecord.SelectionStateSkipped, nil, 0,
	); err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("mark selection skipped: %w", err),
		)
	}
	if err := d.db.FailDownloadRecord(ctx, rec.ID, reason); err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("fail download record: %w", err),
		)
	}
	return nil
}

// removeDropped removes a dropped record's torrent and its files; it runs
// after failPending.
func (d *download) removeDropped(
	ctx context.Context,
	span trace.Span,
	client Client,
	rec *ent.DownloadRecord,
) error {
	if err := client.RemoveTorrent(ctx, rec.TorrentHash, true); err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("remove torrent: %w", err),
		)
	}
	countSelection(ctx, "dropped")
	return nil
}

// applyPendingKeep hands a resolved keep-set to the client and records the
// outcome, exactly like Flow A's post-add confirmation, then resumes the
// torrent.
func (d *download) applyPendingKeep(
	ctx context.Context,
	span trace.Span,
	client Client,
	rec *ent.DownloadRecord,
	sel *pendingSelection,
) error {
	switch serr := client.SetWantedFiles(ctx, rec.TorrentHash, sel.files); {
	case errors.Is(serr, ErrNotSupported):
		if err := d.db.SetDownloadRecordSelection(
			ctx, rec.ID, downloadrecord.SelectionStateUnsupported, nil, 0,
		); err != nil {
			return otelx.RecordSpanError(
				span, fmt.Errorf("mark selection unsupported: %w", err),
			)
		}
		countSelection(ctx, "unsupported")
	case serr != nil:
		return otelx.RecordSpanError(
			span, fmt.Errorf("set wanted files: %w", serr),
		)
	default:
		if err := d.db.SetDownloadRecordSelection(
			ctx, rec.ID, downloadrecord.SelectionStateApplied, sel.files, sel.bytes,
		); err != nil {
			return otelx.RecordSpanError(
				span, fmt.Errorf("mark selection applied: %w", err),
			)
		}
		countSelection(ctx, "applied")
	}
	// Starts a qB torrent stopped at metadata; no-op for an already-running
	// builtin/Transmission torrent.
	if err := client.ResumeTorrent(ctx, rec.TorrentHash); err != nil {
		slog.WarnContext(ctx, "file selection: resume torrent failed",
			"record.id", rec.ID, "hash", rec.TorrentHash, "error", err)
	}
	return nil
}

// finalizePending marks rec's selection at a terminal (non-pending) state and
// resumes the torrent — the shared shape of every "give up on this record"
// arm: grace expired on an empty or a persistently-erroring file listing, and
// a client whose ListFiles reports it can never support selection at all.
// Landing the DB write before the client call is what keeps the record out
// of the next ListPendingSelectionRecords pass even when ResumeTorrent fails.
func (d *download) finalizePending(
	ctx context.Context,
	span trace.Span,
	client Client,
	rec *ent.DownloadRecord,
	state downloadrecord.SelectionState,
) error {
	if err := d.db.SetDownloadRecordSelection(
		ctx, rec.ID, state, nil, 0,
	); err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("mark selection %s: %w", state, err),
		)
	}
	countSelection(ctx, string(state))
	if err := client.ResumeTorrent(ctx, rec.TorrentHash); err != nil {
		slog.WarnContext(ctx, "file selection: resume torrent failed",
			"record.id", rec.ID, "hash", rec.TorrentHash, "error", err)
	}
	return nil
}

// countSelection records how one deferred selection resolved. A sustained rate
// of `dropped` or `skipped` points at something real — a client whose
// ListFiles never resolves, or a parser regression against real releases —
// which otherwise surfaces only when a user reports a stuck magnet.
func countSelection(ctx context.Context, outcome string) {
	selectionCounter.Add(ctx, 1, metric.WithAttributes(
		attribute.String("outcome", outcome),
	))
}

// episodeLabels renders ids as SxxExx against show's already-fetched season
// tree, in ids order. failure_reason is read by a human in the queue, and a
// list of episode row ids names nothing they can act on. An id the tree
// doesn't hold (a provider reconcile dropped it between grab and this pass)
// falls back to its number so the reason is never silently short.
func episodeLabels(show *ent.TVShow, ids []uint32) []string {
	labels := make(map[uint32]string)
	for _, se := range show.Edges.Seasons {
		for _, ep := range se.Edges.Episodes {
			labels[ep.ID] = fmt.Sprintf("S%02dE%02d", se.Number, ep.Number)
		}
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		if l, ok := labels[id]; ok {
			out[i] = l
			continue
		}
		out[i] = strconv.FormatUint(uint64(id), 10)
	}
	return out
}

// showForRecord resolves the TV show tree for rec's anchor episode, preferring
// the eager-loaded edge ListPendingSelectionRecords already carries so the
// common case needs no extra query.
func (d *download) showForRecord(
	ctx context.Context, rec *ent.DownloadRecord,
) (*ent.TVShow, error) {
	if ep := rec.Edges.AnchorEpisode; ep != nil &&
		ep.Edges.Season != nil && ep.Edges.Season.Edges.TvShow != nil {
		return ep.Edges.Season.Edges.TvShow, nil
	}
	if rec.Edges.AnchorEpisode == nil {
		return nil, fmt.Errorf("download record %d has no episode", rec.ID)
	}
	return d.db.TVShowForEpisode(ctx, rec.Edges.AnchorEpisode.ID)
}
