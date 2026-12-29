// Package importer runs the post-download pipeline: find media file, apply
// naming template, transfer to library, update DB, refresh media servers.
// Fed by internal/jobs/download_monitor (event-fast path) and by the
// import_scan scheduler job (restart-safe path).
package importer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/ffmpeg"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/roothealth"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/mediaserver"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/quality"
	"github.com/datahearth/streamline/internal/quality/qualityctx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

var tracer = otel.Tracer("github.com/datahearth/streamline/internal/importer")

// Enqueuer is the consumer-facing queue surface. download_monitor accepts it
// so it can be driven by a fake in tests without pulling in the full Worker.
type Enqueuer interface {
	Enqueue(recordID uint32)
}

// TrackPlanner reads a held album's files for someone choosing their tracks.
type TrackPlanner interface {
	AlbumTrackPlan(ctx context.Context, recordID uint32) (TrackPlan, error)
	PackFolderPlan(ctx context.Context, recordID uint32) (FolderPlan, error)
}

// Deps is worker wiring. User-facing knobs (max attempts, keep seeding,
// allowed roots, movie library path) are read via config.Get() inside
// runImport.
type Deps struct {
	DB          db.Store
	Library     *library.ImportService
	Download    download.Downloader
	MediaServer mediaserver.Refresher
	Prober      ffmpeg.Prober
	// Covers is optional: without it an imported album gets no cover resolved.
	Covers music.CoverResolver
	// Albums is optional: without it an album added as a stub is not hydrated
	// before its download is matched to tracks.
	Albums music.AlbumHydrator
	// Tagger is optional: without it an imported album's files keep the tags
	// they came with until the music-tag-sync job reaches them.
	Tagger music.AlbumTagger
}

const (
	consumers  = 2
	channelCap = 100
)

type Worker struct {
	db     db.Store
	lib    *library.ImportService
	dl     download.Downloader
	ms     mediaserver.Refresher
	probe  ffmpeg.Prober
	covers music.CoverResolver
	albums music.AlbumHydrator
	tagger music.AlbumTagger

	ch   chan uint32
	stop chan struct{}

	mu       sync.Mutex
	inFlight map[uint32]struct{}

	// requeue holds IDs enqueued while their own import was still in flight.
	// An import publishes its outcome — a hold, a failure — to the DB and only
	// unwinds to the inFlight delete afterwards, so a caller that reacts to
	// that outcome by flipping the record back to importing and enqueueing it
	// lands in the gap. Dropping it as a duplicate strands the record until
	// the import_scan tick, which is a minute away by default.
	requeue map[uint32]struct{}

	// entityLocks holds one *sync.Mutex per import target. Queue dedup is by
	// download-record ID, but two records can target one movie or show, and a
	// destination path is derived from the target alone — concurrent consumers
	// would race on it. Entries are never evicted: the key space is the
	// library's, and deleting a mutex another goroutine is about to lock
	// would let two consumers race on one path again.
	entityLocks sync.Map
}

func NewWorker(d Deps) *Worker {
	return &Worker{
		db:       d.DB,
		lib:      d.Library,
		dl:       d.Download,
		ms:       d.MediaServer,
		probe:    d.Prober,
		covers:   d.Covers,
		albums:   d.Albums,
		tagger:   d.Tagger,
		ch:       make(chan uint32, channelCap),
		stop:     make(chan struct{}),
		inFlight: make(map[uint32]struct{}),
		requeue:  make(map[uint32]struct{}),
	}
}

// Start spawns consumer goroutines reading from the queue. Blocks until ctx
// is canceled and every consumer has finished its current import. Safe to
// call once per app lifetime.
//
// w.ch is deliberately never closed: scheduler jobs holding this worker as an
// importer.Enqueuer keep calling Enqueue after ctx is canceled, and a send on
// a closed channel would panic them. Consumers terminate on ctx.Done instead;
// w.stop turns those late enqueues into no-ops.
func (w *Worker) Start(ctx context.Context) {
	w.registerQueueGauges(ctx)
	var wg sync.WaitGroup
	for range consumers {
		wg.Go(func() { w.consume(ctx) })
	}
	<-ctx.Done()
	close(w.stop)
	wg.Wait()
}

// Enqueue pushes a record ID into the import queue. Non-blocking: when the
// queue is full the ID is dropped (import_scan will pick it up on the next
// tick). Dedupe: an ID already in-flight is coalesced into a single requeue
// that the consumer issues once the running import finishes. After shutdown
// every enqueue is dropped — nothing is left to consume the queue.
func (w *Worker) Enqueue(recordID uint32) {
	select {
	case <-w.stop:
		slog.DebugContext(
			context.Background(),
			"importer stopped, dropping enqueue",
			"record.id", recordID,
		)
		return
	default:
	}

	if w.coalesce(recordID) {
		return
	}
	select {
	case w.ch <- recordID:
	default:
		dropped.Add(context.Background(), 1)
		slog.WarnContext(
			context.Background(),
			"importer queue full, dropping enqueue",
			"record.id", recordID,
		)
	}
}

// Scan re-enqueues all DownloadRecords sitting at status=importing. Used by
// the scheduler as a safety net after a restart or a dropped enqueue.
func (w *Worker) Scan(ctx context.Context) error {
	records, err := w.db.ListImportingDownloadRecords(ctx)
	if err != nil {
		return err
	}
	for _, r := range records {
		w.Enqueue(r.ID)
	}
	return nil
}

// Reverifier checks a held download again.
type Reverifier interface {
	Reverify(ctx context.Context, rec *ent.DownloadRecord) error
}

// Reverify sends a held record back to the importer with its reasons cleared
// and verification on, so the re-run imports what passes today's checks and
// holds the rest again. It refuses what a re-run would wave through rather
// than check: a hold only ffprobe can confirm while there is no ffprobe, and a
// payload that is gone, whose import would end failed rather than held. rec is
// moved only while it is still the hold that was read.
func (w *Worker) Reverify(ctx context.Context, rec *ent.DownloadRecord) error {
	if err := w.reverify(ctx, rec); err != nil {
		return err
	}
	w.Enqueue(rec.ID)
	return nil
}

// reverify is Reverify without the enqueue.
func (w *Worker) reverify(ctx context.Context, rec *ent.DownloadRecord) error {
	if needsProbe(rec.HoldReasons) && !w.probing() {
		return ErrProbeUnavailable
	}
	if rec.SavePath == "" {
		return ErrPayloadGone
	}
	if _, err := os.Stat(rec.SavePath); err != nil {
		return ErrPayloadGone
	}
	if err := w.probeAudioHolds(ctx, rec.HoldReasons); err != nil {
		return err
	}
	// The record goes back through importing, but no download completed.
	moved, err := w.db.ReverifyHeldDownloadRecord(
		events.SuppressDownloadStatus(ctx), rec.ID, rec.HeldBuild, rec.HoldReasons)
	if err != nil {
		return err
	}
	if !moved {
		return ErrNotHeld
	}
	return nil
}

// coalesce reports whether recordID is being imported, marking it for one
// requeue once that import finishes if it is.
func (w *Worker) coalesce(recordID uint32) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, inFlight := w.inFlight[recordID]
	if inFlight {
		w.requeue[recordID] = struct{}{}
	}
	return inFlight
}

// enqueueWait is Enqueue for a burst: it waits for room in the queue rather
// than drop the record, until ctx ends. A record it gives up on is still
// importing, and the import scan picks it up.
func (w *Worker) enqueueWait(ctx context.Context, recordID uint32) error {
	select {
	case <-w.stop:
		return nil
	default:
	}
	if w.coalesce(recordID) {
		return nil
	}
	select {
	case w.ch <- recordID:
		return nil
	case <-w.stop:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// probeAudioHolds probes each file a tier or bitrate hold names. Both checks
// pass a file the probe fails on, so a re-run would import what the hold was
// about unchecked: such a hold stays until the file reads again. A file that
// is not there is a payload that is gone, not one ffprobe cannot read.
func (w *Worker) probeAudioHolds(
	ctx context.Context,
	reasons []schema.HoldReason,
) error {
	for _, r := range reasons {
		if (r.Check != "tier" && r.Check != "bitrate") || r.File == "" {
			continue
		}
		if _, err := os.Stat(r.File); errors.Is(err, fs.ErrNotExist) {
			return ErrPayloadGone
		}
		if _, err := w.probe.ProbeAudio(ctx, r.File); err != nil {
			return fmt.Errorf(
				"%w: %s: %w",
				ErrProbeFailed,
				filepath.Base(r.File),
				err,
			)
		}
	}
	return nil
}

// sameHold reports whether a and b hold for the same reasons, in any order.
func sameHold(a, b []schema.HoldReason) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[schema.HoldReason]int, len(a))
	for _, r := range a {
		seen[r]++
	}
	for _, r := range b {
		if seen[r] == 0 {
			return false
		}
		seen[r]--
	}
	return true
}

// ReverifyAfterUpgrade re-verifies every record another build held, so a
// fixed check releases what it wrongly held without a person resolving each
// one. Holds a re-run cannot change are left: a location hold is the download
// monitor's, and an always_ask hold asks again. So is a record Reverify
// refuses, and a record whose title holds a file now: a replacing one because
// the person chose to replace what the title held then, so the re-run waits
// for them to check it again, and a movie or single-episode one that replaces
// nothing because its import could only end failed. An empty build re-runs
// nothing. It stops when ctx ends.
func (w *Worker) ReverifyAfterUpgrade(ctx context.Context, build string) error {
	if build == "" {
		return nil
	}
	recs, err := w.db.ListHeldRecordsFromOtherBuilds(ctx, build)
	if err != nil {
		return err
	}
	var n int
	for _, r := range recs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !reverifiable(r.HoldReasons) {
			slog.DebugContext(ctx, "held import left held after upgrade",
				"download_record.id", r.ID,
				"reason", "no check a re-run can change")
			continue
		}
		if r.ReplaceMode != downloadrecord.ReplaceModeNone {
			has, err := w.db.RecordTargetHasFile(ctx, r.ID, r.BookKind)
			if err != nil {
				return err
			}
			if has {
				slog.InfoContext(ctx, "held import left held after upgrade",
					"download_record.id", r.ID,
					"reason", "it replaces a file the title holds")
				continue
			}
		} else {
			full, err := w.slotTaken(ctx, r)
			if err != nil {
				return err
			}
			if full {
				slog.InfoContext(ctx, "held import left held after upgrade",
					"download_record.id", r.ID,
					"reason", "its title holds a file it does not replace")
				continue
			}
		}
		// Waits for room in the queue: a pass over more holds than it takes
		// would otherwise drop the rest until the next import scan.
		err := w.reverify(ctx, r)
		if err == nil {
			err = w.enqueueWait(ctx, r.ID)
		}
		switch {
		case err == nil:
			n++
		case errors.Is(err, ErrProbeUnavailable),
			errors.Is(err, ErrProbeFailed),
			errors.Is(err, ErrPayloadGone),
			errors.Is(err, ErrNotHeld):
			slog.InfoContext(ctx, "held import left held after upgrade",
				"download_record.id", r.ID, "reason", err)
		default:
			return err
		}
	}
	if n > 0 {
		slog.InfoContext(ctx, "held imports sent back for verification",
			"count", n, "build", build)
	}
	return nil
}

// slotTaken reports whether rec imports into the one file slot of a movie or
// of a single episode and that slot holds a present file, which fails an
// import that replaces nothing. A season pack fills the episodes that hold no
// file beside those that do, so it never reports one.
func (w *Worker) slotTaken(
	ctx context.Context,
	rec *ent.DownloadRecord,
) (bool, error) {
	switch {
	case rec.Edges.Movie != nil:
		files, err := w.db.ListMediaFilesByMovieID(ctx, rec.Edges.Movie.ID)
		if err != nil {
			return false, fmt.Errorf("list movie files: %w", err)
		}
		return len(db.PresentFiles(files)) > 0, nil
	case rec.Edges.AnchorEpisode != nil:
		// A payload that cannot be read is Reverify's to refuse.
		files, _, err := w.episodeFiles(ctx, rec)
		if err != nil || len(files) > 1 {
			return false, nil
		}
		mf, err := w.db.FindMediaFileByEpisodeID(ctx, rec.Edges.AnchorEpisode.ID)
		if ent.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("find episode file: %w", err)
		}
		return mf.MissingSince == nil, nil
	}
	return false, nil
}

// episodeFiles lists the video files of rec's own torrent under its save
// path, with the filter that kept them. More than one is a season pack; one or
// none, or a save path that is a file (which lists nothing), is a single
// episode.
func (w *Worker) episodeFiles(
	ctx context.Context,
	rec *ent.DownloadRecord,
) ([]string, library.SourceFilter, error) {
	info, err := os.Stat(rec.SavePath)
	if err != nil {
		return nil, nil, fmt.Errorf("stat save path: %w", err)
	}
	if !info.IsDir() {
		return nil, nil, nil
	}
	keep := w.sourceFilter(ctx, rec)
	files, err := library.ListVideoFilesRecursive(rec.SavePath)
	if err != nil {
		return nil, nil, fmt.Errorf("list pack files: %w", err)
	}
	return keep.Filter(files), keep, nil
}

// reverifiable reports whether running the checks again can change a hold.
func reverifiable(reasons []schema.HoldReason) bool {
	return slices.ContainsFunc(reasons, func(r schema.HoldReason) bool {
		return r.Check != schema.HoldCheckLocation && r.Check != "always_ask"
	})
}

// probeChecks are the checks only a probe can make: without one each of them
// passes.
var probeChecks = []string{
	"corrupt", "resolution", "duration", "codec", "tier", "bitrate",
}

func needsProbe(reasons []schema.HoldReason) bool {
	return slices.ContainsFunc(reasons, func(r schema.HoldReason) bool {
		return slices.Contains(probeChecks, r.Check)
	})
}

// probing reports whether probeSource would run a probe.
func (w *Worker) probing() bool {
	return config.Get().FFmpeg.Enabled && w.probe != nil && w.probe.Available()
}

func (w *Worker) consume(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-w.ch:
			w.mu.Lock()
			if _, dup := w.inFlight[id]; dup {
				w.mu.Unlock()
				continue
			}
			w.inFlight[id] = struct{}{}
			w.mu.Unlock()

			err := w.runImport(ctx, id)
			w.handleOutcome(ctx, id, err)

			w.mu.Lock()
			delete(w.inFlight, id)
			_, again := w.requeue[id]
			delete(w.requeue, id)
			w.mu.Unlock()
			if again {
				w.Enqueue(id)
			}
		}
	}
}

// lockEntity blocks until this import owns key and returns its release func.
// It must be held across both the "already has a file" precondition read and
// the transfer, or the read is stale by the time the file lands. Exactly one
// key is taken per import — a second acquisition would be a deadlock.
func (w *Worker) lockEntity(key string) func() {
	v, _ := w.entityLocks.LoadOrStore(key, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// recordRoots names the library roots a record imports into.
func recordRoots(rec *ent.DownloadRecord) []db.LibraryRoot {
	switch {
	case rec.Edges.Movie != nil:
		return []db.LibraryRoot{db.RootMovies}
	case rec.Edges.AnchorEpisode != nil:
		return []db.LibraryRoot{db.RootSeries}
	case rec.Edges.Book != nil:
		switch rec.BookKind {
		case downloadrecord.BookKindEbook:
			return []db.LibraryRoot{db.RootEbooks}
		case downloadrecord.BookKindAudiobook:
			return []db.LibraryRoot{db.RootAudiobooks}
		}
		return []db.LibraryRoot{db.RootEbooks, db.RootAudiobooks}
	case rec.Edges.Album != nil, rec.Edges.Artist != nil,
		len(rec.Edges.Albums) > 0, rec.Edges.Track != nil:
		return []db.LibraryRoot{db.RootMusic}
	}
	return nil
}

func (w *Worker) runImport(ctx context.Context, recordID uint32) error {
	ctx, span := tracer.Start(ctx, "importer.run",
		trace.WithAttributes(attribute.Int64("download_record.id", int64(recordID))),
	)
	defer span.End()
	// Every event the import records — the imported row above all, which the
	// media file hook writes without seeing the record — names the record, so
	// a title's history links to the download that filled it.
	ctx = events.WithDownloadRecord(ctx, recordID)

	rec, err := w.db.FindImportingDownloadRecordByID(ctx, recordID)
	if err != nil {
		if ent.IsNotFound(err) {
			return errNotImporting
		}
		return otelx.RecordSpanError(
			span,
			fmt.Errorf("find importing record: %w", err),
		)
	}
	// Here rather than in Scan: the monitor and the upload handlers enqueue
	// records directly. library/import.go creates missing folders, so an import
	// now could land on the disk under an empty mountpoint.
	if err := roothealth.Require(ctx, recordRoots(rec)...); err != nil {
		if offline, ok := errors.AsType[*roothealth.OfflineError](err); ok {
			span.SetAttributes(
				attribute.String("import.waiting_on", string(offline.Root)),
			)
			return errRootOffline
		}
		return otelx.RecordSpanError(span, err)
	}
	libCfg := config.Get().Library
	span.SetAttributes(
		attribute.Int("import.attempt", int(rec.ImportAttempts)+1),
		attribute.String("save_path", rec.SavePath),
	)

	if len(libCfg.AllowedDownloadRoots) > 0 {
		allowed := false
		for _, root := range libCfg.AllowedDownloadRoots {
			if library.PathUnderRoot(rec.SavePath, root) {
				allowed = true
				break
			}
		}
		if !allowed {
			return otelx.RecordSpanError(span, ErrPathNotAllowed)
		}
	}

	if rec.Uploaded {
		libCfg.ImportMode = "copy"
		libCfg.KeepTorrentSeeding = false
	}

	switch {
	case rec.Edges.Movie != nil:
		return w.importMovieRecord(ctx, span, rec, libCfg)
	case rec.Edges.AnchorEpisode != nil:
		return w.importEpisodeRecord(ctx, span, rec, libCfg)
	case rec.Edges.Book != nil:
		return w.importBookRecord(ctx, span, rec, libCfg)
	case rec.Edges.Album != nil:
		return w.importAlbumRecord(ctx, span, rec, libCfg)
	case rec.Edges.Artist != nil:
		return w.importPackRecord(ctx, span, rec, libCfg)
	default:
		return otelx.RecordSpanError(
			span,
			fmt.Errorf(
				"record %d has no movie, episode, album, artist or book", recordID),
		)
	}
}

// probeSource best-effort-probes a source media file before transfer. A nil
// info with a nil error means probing is off or unavailable — never a bad
// file, which is what tells verification to stay out of the way.
func (w *Worker) probeSource(
	ctx context.Context,
	path string,
) (*ffmpeg.Info, error) {
	if !w.probing() {
		return nil, nil
	}
	info, err := w.probe.Probe(ctx, path)
	if err != nil {
		slog.WarnContext(ctx, "media probe failed", "file", path, "error", err)
		return nil, err
	}
	return info, nil
}

// releaseGroup returns the file's own group, else the release title's: a
// pack's files are often named by their episode title alone.
func releaseGroup(parsed library.ParseResult, releaseTitle string) string {
	if parsed.Group != "" {
		return parsed.Group
	}
	return library.Parse(releaseTitle).Group
}

// verdict verifies one probed source file against what the release claimed and
// what the profile allows, returning the reasons to hold it. always_ask adds
// its own reason only when nothing else objected — it needs no probe, so it
// holds even with ffmpeg off.
func (w *Worker) verdict(
	media config.Media,
	file string,
	releaseTitle string,
	info *ffmpeg.Info,
	probeErr error,
	runtimeMinutes uint16,
	qualityProfile string,
) []schema.HoldReason {
	cfg := config.Get()
	var allowedCodecs []string
	if profile, ok := config.ResolveQualityProfile(media, qualityProfile); ok {
		allowedCodecs = profile.AllowedCodecs
	}
	parsed := library.Parse(filepath.Base(file))
	if parsed.Resolution == "" {
		// A generically named payload ("movie.mkv") carries no claim of its
		// own, so the check would silently pass. The release title the grab
		// was made against always states one.
		parsed.Resolution = library.Parse(releaseTitle).Resolution
	}
	reasons := verifyFile(
		file,
		parsed,
		info,
		probeErr,
		uint32(runtimeMinutes),
		allowedCodecs,
		cfg.Library.Probe.MinDurationRatio,
	)
	if len(reasons) == 0 {
		reasons = alwaysAsk(file)
	}
	return reasons
}

// alwaysAsk holds an import that passed every check when
// library.probe.always_ask is on. Every vertical calls it last, so it is the
// only reason when it holds.
func alwaysAsk(file string) []schema.HoldReason {
	if !config.Get().Library.Probe.AlwaysAsk {
		return nil
	}
	return []schema.HoldReason{{
		File:     file,
		Check:    "always_ask",
		Expected: "manual approval",
	}}
}

// hold stops the import and parks the record for a user decision. A hold is an
// outcome, not a failure: it returns errHeld, which handleOutcome counts as
// neither a success nor an attempt.
func (w *Worker) hold(
	ctx context.Context,
	span trace.Span,
	rec *ent.DownloadRecord,
	reasons []schema.HoldReason,
) error {
	// A re-verified record held again for the same reasons is the hold the
	// feed already shows.
	if len(rec.ReverifiedReasons) > 0 && sameHold(rec.ReverifiedReasons, reasons) {
		ctx = events.SuppressDownloadStatus(ctx)
	}
	if err := w.db.HoldDownloadRecord(ctx, rec.ID, reasons); err != nil {
		return otelx.RecordSpanError(span, fmt.Errorf("hold record: %w", err))
	}
	recordOutcome(ctx, "held")
	slog.InfoContext(ctx, "import held for review",
		"download_record.id", rec.ID,
		"reasons", len(reasons),
		"check", reasons[0].Check)
	return errHeld
}

func (w *Worker) importMovieRecord(
	ctx context.Context,
	span trace.Span,
	rec *ent.DownloadRecord,
	libCfg config.LibraryConfig,
) error {
	m := rec.Edges.Movie
	span.SetAttributes(attribute.Int64("movie.id", int64(m.ID)))
	defer w.lockEntity(fmt.Sprintf("movie:%d", m.ID))()

	// A movie holds at most one media file: a grab arriving while one exists
	// either replaces it (record flagged via the manual-search toggle) or
	// fails terminally before any transfer happens.
	existing, err := w.db.ListMediaFilesByMovieID(ctx, m.ID)
	if err != nil {
		return otelx.RecordSpanError(span, fmt.Errorf("list movie files: %w", err))
	}
	if len(db.PresentFiles(existing)) > 0 &&
		rec.ReplaceMode == downloadrecord.ReplaceModeNone {
		return otelx.RecordSpanError(span, ErrMovieHasFile)
	}
	// Before the source: a move stopped after its transfer has no source
	// left, and its leftover is what the operator needs named.
	restorable, err := asidesInTheWay(
		existing, rec.ReplaceMode != downloadrecord.ReplaceModeNone)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}

	var probeInfo *ffmpeg.Info
	var probeErr error
	src, srcErr := library.ResolveMediaFile(rec.SavePath, w.sourceFilter(ctx, rec))
	if err := restoreAsides(ctx, restorable, srcErr == nil); err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if srcErr == nil {
		probeInfo, probeErr = w.probeSource(ctx, src)
	}
	// Verified before the existing file is replaced, mirroring the season-pack
	// path: a hold that ran after the replace would already have destroyed the
	// only copy on disk while the new release sits unimported. For the same
	// reason an unresolvable source fails here, as the counted failure the
	// import call would have reported, rather than after the replace: the
	// release's content decides srcErr, and a release with no usable media
	// must not cost the library the file it was meant to upgrade.
	if srcErr != nil {
		return otelx.RecordSpanError(span, srcErr)
	}
	if !rec.VerificationBypassed {
		reasons := w.verdict(
			config.MediaMovie,
			src,
			rec.Title,
			probeInfo,
			probeErr,
			m.Runtime,
			m.QualityProfile,
		)
		if len(reasons) > 0 {
			return w.hold(ctx, span, rec, reasons)
		}
	}
	aside, err := setAside(ctx, existing)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	imported, err := w.lib.ImportMovie(ctx, src, m)
	if err != nil {
		putBack(ctx, aside)
		return otelx.RecordSpanError(span, err)
	}
	// Detached from ctx: a shutdown must not abort the record of a transfer
	// that already finished.
	if err := w.db.RecordImportSuccess(
		context.WithoutCancel(ctx),
		db.RecordImportSuccessParams{
			RecordID: rec.ID,
			MovieID:  m.ID,
			QueueTranscode: config.TranscodeEligible(
				config.MediaMovie,
				m.QualityProfile,
			),
			File: db.MediaFileRow{
				Path:         imported.Path,
				Size:         imported.Size,
				Quality:      imported.Parsed.Resolution,
				Format:       imported.Parsed.Extension,
				ReleaseGroup: releaseGroup(imported.Parsed, rec.Title),
				Parsed:       &imported.Parsed,
				Probe:        probeInfo,
			},
			ReplacedFileIDs: mediaFileIDs(existing),
		},
	); err != nil {
		err = fmt.Errorf("record import success: %w", err)
		if undoErr := undoReplace(ctx, src, imported, aside); undoErr != nil {
			err = fmt.Errorf("%w; %w", undoErr, err)
		}
		return otelx.RecordSpanError(span, err)
	}
	dropAside(ctx, aside)
	slog.InfoContext(ctx, "imported file",
		"media_file.path", imported.Path,
		"movie.id", m.ID,
		"movie.tmdb_id", m.TmdbID,
	)

	w.markRequestsAvailable(ctx, "movie", m.TmdbID)
	w.refreshMediaServers(ctx, "movie", libCfg.MoviePath,
		append(mediaFilePaths(existing), imported.Path)...)
	w.cleanupTorrent(ctx, rec, libCfg)
	return nil
}

// unlessGone drops the not-found from deleting a replaced row: the drift check
// removes a missing file's row when its wait ends, and that can land between
// this import listing the row and replacing it. The file is in place by then,
// so failing would burn an attempt on an import that worked.
func unlessGone(err error) error {
	if ent.IsNotFound(err) {
		return nil
	}
	return err
}

// linkCount and linksReported are library.LinksOf and library.LinksReported
// everywhere but in the specs, which run on one platform and stand in for
// one that reports no link count.
var (
	linkCount     = library.LinksOf
	linksReported = library.LinksReported
)

// replacedSuffix names an existing library file set aside while the release
// replacing it is placed.
const replacedSuffix = ".streamline-replaced"

// ErrReplaceNotUndone is a replace whose record failed and whose new file
// could not be proven safe to take back out of the library. Terminal: the
// files are left for the operator, and the reason names where they are.
var ErrReplaceNotUndone = errors.New("replace not undone")

// ErrAsideExists is an import that found a file already set aside beside a
// tracked path, as an attempt stopped before its record leaves it, and could
// not prove it the tracked original (tracksLeftover). Terminal: only the
// operator can tell whether it is the original to rename back.
var ErrAsideExists = errors.New(
	"a file set aside by an earlier replace is in the way",
)

// setAside renames each existing file out of the way beside itself and
// returns the paths it moved. The replacement is placed before anything is
// deleted: removing first cost the library its only copy whenever the new
// import then failed — a release whose content was not what it claimed, a
// destination the template refused, a cross-device transfer error. Renaming
// rather than leaving the file where it is frees the destination when old and
// new render to the same path. Same directory, so the rename is atomic; a
// file already gone has nothing to protect and is skipped. A file an earlier
// attempt left set aside stops it (leftoverAside). A failed rename puts back
// what had moved.
func setAside(ctx context.Context, files []*ent.MediaFile) ([]string, error) {
	var moved []string
	for _, mf := range files {
		if err := leftoverAside(mf.Path); err != nil {
			putBack(ctx, moved)
			return nil, err
		}
		err := os.Rename(mf.Path, mf.Path+replacedSuffix)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			putBack(ctx, moved)
			return nil, fmt.Errorf("set aside %s: %w", mf.Path, err)
		}
		moved = append(moved, mf.Path)
	}
	return moved, nil
}

// leftoverAside reports, as ErrAsideExists, a file already at path's
// set-aside name: an earlier attempt that stopped before its record left it
// there. It is the original to rename back, or a superseded one beside the
// recorded current file, and nothing here moves or deletes it.
func leftoverAside(path string) error {
	aside := path + replacedSuffix
	if _, err := os.Lstat(aside); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("check %s: %w", aside, err)
	}
	state := "its original path is free"
	if _, err := os.Lstat(path); err == nil {
		state = "its original path holds another file"
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check %s: %w", path, err)
	}
	return fmt.Errorf(
		"%w: %s, %s; compare it with the tracked file before renaming it back",
		ErrAsideExists, aside, state)
}

// asidesInTheWay is leftoverAside for each of files, a movie's or a single
// episode's rows read under the entity lock. With replaces, the record
// replacing whatever file the title holds, a leftover that is provably the
// file its row tracks (tracksLeftover) is no error: its row is returned for
// restoreAsides. A record that replaces nothing gets every leftover as an
// error, since a file put back under it would be present beside a row the
// drift check may have marked missing, and the import would then take it for
// a gap to fill and delete it.
func asidesInTheWay(
	files []*ent.MediaFile,
	replaces bool,
) ([]*ent.MediaFile, error) {
	var restorable []*ent.MediaFile
	var errs []error
	for _, mf := range files {
		err := leftoverAside(mf.Path)
		switch {
		case err == nil:
		case replaces && errors.Is(err, ErrAsideExists) && tracksLeftover(mf):
			restorable = append(restorable, mf)
		default:
			errs = append(errs, err)
		}
	}
	return restorable, errors.Join(errs...)
}

// tracksLeftover reports whether the file at mf's set-aside name is the one
// mf tracks, renamed there by a replace that stopped before its transfer or
// its record ended: a regular file of the size the row records, with nothing
// at the row's own path. A path that holds a file says nothing either way,
// even one of the row's size: a recorded replacement beside a superseded
// original looks the same as an untracked newcomer of the original's size
// beside the tracked original, which a refused undo leaves.
func tracksLeftover(mf *ent.MediaFile) bool {
	aside, err := os.Lstat(mf.Path + replacedSuffix)
	if err != nil || !aside.Mode().IsRegular() ||
		mf.Size <= 0 || aside.Size() != mf.Size {
		return false
	}
	_, err = os.Lstat(mf.Path)
	return errors.Is(err, fs.ErrNotExist)
}

// restoreAsides renames each of files' leftovers back to the path its row
// tracks, so the replace starts from the library as the stopped attempt found
// it: a hold or a failed transfer then leaves the original in place, and a
// success sets it aside again and drops it. Only with a source to import
// (sourceFound): without one the stopped attempt may have moved the release
// into the library already, and the leftover is reported instead. A leftover
// that stopped matching since asidesInTheWay is reported too, and nothing is
// ever renamed over a file.
func restoreAsides(
	ctx context.Context,
	files []*ent.MediaFile,
	sourceFound bool,
) error {
	var errs []error
	for _, mf := range files {
		if !sourceFound || !tracksLeftover(mf) {
			if err := leftoverAside(mf.Path); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if err := os.Rename(mf.Path+replacedSuffix, mf.Path); err != nil {
			errs = append(errs, fmt.Errorf("put back %s: %w", mf.Path, err))
			continue
		}
		slog.WarnContext(ctx,
			"replace: put back the original an earlier attempt left set aside",
			"path", mf.Path, "set_aside_as", mf.Path+replacedSuffix,
			"media_file.id", mf.ID)
	}
	return errors.Join(errs...)
}

// putBack restores files setAside moved, after the replacement failed. A
// file at the original path is never overwritten: it is a new release the
// undo could not take out, or the source reached through another path, and a
// file left set aside is only one rename from back.
func putBack(ctx context.Context, moved []string) {
	for _, p := range moved {
		if _, err := os.Lstat(p); err == nil {
			slog.ErrorContext(
				ctx,
				"a library file set aside for a replacement stays aside: another file holds its path",
				"path",
				p,
				"set_aside_as",
				p+replacedSuffix,
			)
			continue
		}
		if err := os.Rename(p+replacedSuffix, p); err != nil {
			slog.ErrorContext(ctx,
				"a library file set aside for a replacement could not be put back",
				"path", p, "set_aside_as", p+replacedSuffix, "error", err)
		}
	}
}

// undoReplace backs out a replacement whose record failed, so the retry finds
// the release where the import found it: the placed file leaves the library,
// then the set-aside files return. A placed file that cannot be proven safe
// to take out stays, and so does a set-aside file at its path; the
// ErrReplaceNotUndone returned then names where both are.
func undoReplace(
	ctx context.Context,
	src string,
	imported library.ImportedFile,
	aside []string,
) error {
	err := unplace(ctx, src, imported)
	putBack(ctx, aside)
	if err == nil {
		return nil
	}
	var still []string
	for _, p := range aside {
		if _, statErr := os.Lstat(p + replacedSuffix); statErr == nil {
			still = append(still, p+replacedSuffix)
		}
	}
	slog.ErrorContext(ctx,
		"an imported file whose record failed was left in the library",
		"path", imported.Path, "source", src, "set_aside", still, "error", err)
	return fmt.Errorf("%w: %s (source %s): %w",
		ErrReplaceNotUndone, leftWhere(imported.Path, still), src, err)
}

// leftWhere says where an undo left the files, the originals first: the
// stored failure reason is cut at 256 bytes, and a path beside another is
// named by its base.
func leftWhere(placed string, aside []string) string {
	if len(aside) == 0 {
		return "the new file is at " + placed
	}
	where := "the original is at " + strings.Join(aside, ", ")
	switch {
	case len(aside) == 1 && aside[0] == placed+replacedSuffix:
		return where + ", the new file at its path"
	case filepath.Dir(aside[0]) == filepath.Dir(placed):
		return where + ", the new file beside it as " + filepath.Base(placed)
	default:
		return where + ", the new file at " + placed
	}
}

// unplace takes the file an import placed back out of the library, decided by
// the transfer that put it there: a moved file goes back to its source while
// nothing else is there, a hardlink is removed while the source is still the
// same file under another link, and a copy while the source is another file
// of the same size. Nothing transferred, nothing to take out.
func unplace(ctx context.Context, src string, imported library.ImportedFile) error {
	if imported.Transfer == "" {
		return nil
	}
	placed, err := os.Stat(imported.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	source, err := os.Stat(src)
	if imported.Transfer == "move" {
		if err == nil {
			return errors.New("another file is at the source")
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return library.MoveFile(ctx, imported.Path, src)
	}
	if err != nil {
		return err
	}
	switch imported.Transfer {
	case "hardlink":
		if !os.SameFile(source, placed) {
			return errors.New("the source is no longer the placed file")
		}
		if filepath.Clean(src) == filepath.Clean(imported.Path) {
			return errors.New("the source is the placed file")
		}
		// os.Link made the second name and the inode is still the source's;
		// where the platform counts links, that name must still be there.
		if linksReported && linkCount(placed) < 2 {
			return errors.New("the placed file has no other link")
		}
	case "copy":
		if os.SameFile(source, placed) {
			return errors.New("the source is the placed file")
		}
		if source.Size() != placed.Size() {
			return errors.New("the source no longer matches the placed file")
		}
	default:
		return fmt.Errorf("unknown transfer %q", imported.Transfer)
	}
	return os.Remove(imported.Path)
}

// dropAside deletes files setAside moved, once the replacement is recorded.
func dropAside(ctx context.Context, moved []string) {
	for _, p := range moved {
		if err := os.Remove(p + replacedSuffix); err != nil &&
			!errors.Is(err, fs.ErrNotExist) {
			slog.WarnContext(ctx, "replace: remove the replaced file failed",
				"path", p+replacedSuffix, "error", err)
		}
	}
}

// joinPackErrs joins the errors of a season pack's files for classify. A
// leftover in the way is terminal, but beside a failure a retry may get past
// (a rename refused for another episode, a transfer that failed) it is
// carried as text only: the record keeps retrying, and its reason still names
// the leftover. Any other terminal error among them stays terminal.
func joinPackErrs(errs []error) error {
	var blocked, passing []error
	for _, err := range errs {
		if errors.Is(err, ErrAsideExists) {
			blocked = append(blocked, err)
		} else {
			passing = append(passing, err)
		}
	}
	if len(blocked) == 0 || len(passing) == 0 {
		return errors.Join(errs...)
	}
	return fmt.Errorf("%w; %s",
		errors.Join(passing...), errors.Join(blocked...).Error())
}

// packFile is one pack member resolved against the library: which episode it
// belongs to, what is already there, and whether this import will take it.
type packFile struct {
	path       string
	size       int64
	season     uint16
	episode    *ent.Episode
	existing   *ent.MediaFile
	info       *ffmpeg.Info
	probeErr   error
	willImport bool
	// imported marks a file an earlier attempt of this record placed
	// (holdsPackFile): the import neither takes it nor counts it as declined.
	imported bool
}

// holdsPackFile reports whether the episode's file is the pack file itself,
// placed by an earlier attempt of this record whose later file failed. The
// retry must not take it again: under a replace mode that would set aside and
// replace the file the record just imported, a transcode of it included.
//
// A hardlink import is the source's own inode. A copy is told by its size,
// the row's or the one it had before a transcode, on a row created since the
// record was: an older file of that size is the one the grab was made to
// replace. A moved file leaves no source, so it is never in the plan.
func holdsPackFile(pf packFile, rec *ent.DownloadRecord) bool {
	mf := pf.existing
	if mf == nil || mf.MissingSince != nil {
		return false
	}
	if src, err := os.Stat(pf.path); err == nil {
		if placed, err := os.Stat(mf.Path); err == nil && os.SameFile(src, placed) {
			return true
		}
	}
	if pf.size <= 0 || mf.CreateTime.Before(rec.CreateTime) {
		return false
	}
	return mf.Size == pf.size || mf.SizeBefore == pf.size
}

// packRemainder reports whether the one file under a record's save path is
// what an earlier attempt of a season pack left to import: the record links
// several episodes and the file names one of them that is not its anchor. A
// move takes each imported file out of the folder, so a pack retried after a
// failure can be down to one file, which the single-episode import would file
// under the anchor whatever episode it is.
func packRemainder(
	files []string,
	rec *ent.DownloadRecord,
	show *ent.TVShow,
) bool {
	if len(files) != 1 || len(rec.Edges.Episodes) < 2 {
		return false
	}
	_, ep := library.MatchFileEpisode(filepath.Base(files[0]), show, nil)
	if ep == nil || ep.ID == rec.Edges.AnchorEpisode.ID {
		return false
	}
	return slices.Contains(db.RecordEpisodeIDs(rec), ep.ID)
}

// takesPackFile reports whether this import replaces or fills the episode the
// file belongs to. An episode with no file is always taken — the pack is
// filling a gap. Under ReplaceModeUpgrades each episode is compared against
// its own file, which is what lets one pack fill holes and upgrade what it
// beats without touching anything it doesn't.
//
// A pack member's basename ("Show.S01E01.1080p.mkv") carries none of the
// release-level markers (remux, HDR, multi-audio, dubbed, source, group) that
// the scanner scored against the pack's own release title — so the incoming
// context is built the way w.verdict falls back to the release title for the
// resolution claim: keep whatever the basename states, fill whatever it
// doesn't from recordTitle. Without this, a member named plainly under a
// release titled ...REMUX... scores 200 at the scanner and 0 here, and the
// importer silently declines every episode the scanner just selected.
func takesPackFile(
	pf packFile,
	mode downloadrecord.ReplaceMode,
	profile quality.Profile,
	hasProfile bool,
	recordTitle string,
) bool {
	if pf.existing == nil || pf.existing.MissingSince != nil {
		return true
	}
	switch mode {
	case downloadrecord.ReplaceModeAll:
		return true
	case downloadrecord.ReplaceModeUpgrades:
		if !hasProfile {
			return false
		}
		existing := qualityctx.ContextFromRow(pf.existing)
		// The probe wins over the filename when there is one — the same
		// degrade path an ffmpeg-disabled install takes everywhere else. A nil
		// info is the ffmpeg-off case and leaves every stream field unknown,
		// which drops those formats from both sides rather than scoring the
		// incoming file as having none of them.
		return qualityctx.Replaces(profile, existing, qualityctx.ContextFromPackFile(
			filepath.Base(pf.path), pf.size, pf.info, recordTitle,
		))
	default:
		return false
	}
}

// importEpisodeRecord links a completed TV download to its episode(s). A
// single-episode record imports the one file; a season-pack record (a
// directory of multiple video files) matches each file to an episode and
// imports the matches, leaving unmatched episodes wanted.
func (w *Worker) importEpisodeRecord(
	ctx context.Context,
	span trace.Span,
	rec *ent.DownloadRecord,
	libCfg config.LibraryConfig,
) error {
	ep := rec.Edges.AnchorEpisode
	season := ep.Edges.Season
	if season == nil || season.Edges.TvShow == nil {
		return otelx.RecordSpanError(
			span,
			fmt.Errorf("episode %d missing season/show context", ep.ID),
		)
	}
	show := season.Edges.TvShow
	span.SetAttributes(
		attribute.Int64("tvshow.id", int64(show.ID)),
		attribute.Int64("episode.id", int64(ep.ID)),
	)
	// Keyed by the show, not the episode: a season-pack record imports into
	// every episode of the show, so an episode key would let a pack run
	// alongside a single-episode record aimed at one of its files.
	defer w.lockEntity(fmt.Sprintf("tvshow:%d", show.ID))()

	// Single file (or a dir resolving to exactly one file) → import directly to
	// the record's own episode. Otherwise treat it as a season pack, as is the
	// one file a pack's earlier attempt left behind (packRemainder).
	files, keep, err := w.episodeFiles(ctx, rec)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if len(files) <= 1 && !packRemainder(files, rec, show) {
		return w.importSingleEpisode(
			ctx, span, rec, show, season.Number, ep, keep, libCfg,
		)
	}

	profile, hasProfile := config.ResolveScoredProfile(
		config.MediaSeries,
		show.QualityProfile,
	)
	// A release taken for one special names its file by the special's title
	// more often than by a number. A pack of several goes by number alone.
	var special *ent.Episode
	if ids := db.RecordEpisodeIDs(rec); len(ids) == 1 {
		special = library.SpecialOf(show, ids[0])
	}
	plan := make([]packFile, 0, len(files))
	for _, f := range files {
		pf := packFile{path: f}
		pf.season, pf.episode = library.MatchFileEpisode(
			filepath.Base(f), show, special,
		)
		if pf.episode == nil {
			slog.WarnContext(ctx, "season pack file matched no episode",
				"file", filepath.Base(f), "tvshow.id", show.ID)
			continue
		}
		mf, err := w.db.FindMediaFileByEpisodeID(ctx, pf.episode.ID)
		if err != nil && !ent.IsNotFound(err) {
			slog.WarnContext(ctx, "season pack: media file lookup failed",
				"episode.id", pf.episode.ID, "error", err)
			continue
		}
		pf.existing = mf
		if st, sErr := os.Stat(f); sErr == nil {
			pf.size = st.Size()
		} else {
			slog.WarnContext(ctx, "season pack: stat failed",
				"file", filepath.Base(f), "error", sErr)
		}
		if pf.imported = holdsPackFile(pf, rec); pf.imported {
			plan = append(plan, pf)
			continue
		}
		pf.info, pf.probeErr = w.probeSource(ctx, f)
		pf.willImport = takesPackFile(
			pf,
			rec.ReplaceMode,
			profile,
			hasProfile,
			rec.Title,
		)
		plan = append(plan, pf)
	}

	// Verified before anything moves, and scoped to what will move: a corrupt
	// file belonging to an episode this import was never going to touch is not
	// this record's problem.
	var reasons []schema.HoldReason
	if !rec.VerificationBypassed {
		for _, pf := range plan {
			if !pf.willImport {
				continue
			}
			reasons = append(reasons, w.verdict(
				config.MediaSeries, pf.path, rec.Title, pf.info, pf.probeErr,
				show.Runtime, show.QualityProfile,
			)...)
		}
	}
	if len(reasons) > 0 {
		return w.hold(ctx, span, rec, reasons)
	}

	matched, skippedExisting, alreadyImported := 0, 0, 0
	// A file that fails does not stop the others: its error is kept, the rest
	// of the plan imports, and the joined errors fail the import afterwards.
	// The record stays importing throughout (KeepRecord), so handleOutcome
	// counts the attempt and the next one takes only what is still missing;
	// neither the record's completion nor the torrent's removal happens while
	// a planned file is outside the library.
	var failed []error
	touched := map[uint16]struct{}{}
	var changed []string
	// One imported event stands for the whole pack, recorded below. Without
	// this the per-file create hook wrote an activity row per episode, so a
	// full-season grab read as twenty-odd unrelated imports.
	ctx = events.SuppressImported(ctx)
files:
	for _, pf := range plan {
		if pf.imported {
			alreadyImported++
			continue
		}
		if !pf.willImport {
			skippedExisting++
			slog.InfoContext(ctx, "season pack: leaving episode's file in place",
				"episode.id", pf.episode.ID, "file", filepath.Base(pf.path))
			continue
		}
		var replaced []*ent.MediaFile
		if pf.existing != nil {
			replaced = []*ent.MediaFile{pf.existing}
		}
		aside, err := setAside(ctx, replaced)
		if err != nil {
			slog.WarnContext(ctx, "season pack replace: set existing aside failed",
				"episode.id", pf.episode.ID, "error", err)
			failed = append(failed, err)
			continue
		}
		imported, err := w.lib.ImportEpisode(
			ctx,
			pf.path,
			show,
			pf.season,
			pf.episode,
		)
		if err != nil {
			putBack(ctx, aside)
			slog.WarnContext(ctx, "season pack file import failed",
				"file", filepath.Base(pf.path), "error", err)
			failed = append(
				failed,
				fmt.Errorf("%s: %w", filepath.Base(pf.path), err),
			)
			if ctx.Err() != nil {
				break files
			}
			continue
		}
		// Detached from ctx: a shutdown must not abort the record of a
		// transfer that already finished.
		if err := w.db.RecordEpisodeImportSuccess(
			context.WithoutCancel(ctx),
			db.RecordEpisodeImportSuccessParams{
				RecordID:  rec.ID,
				EpisodeID: pf.episode.ID,
				QueueTranscode: config.TranscodeEligible(
					config.MediaSeries,
					show.QualityProfile,
				),
				File: db.MediaFileRow{
					Path:         imported.Path,
					Size:         imported.Size,
					Quality:      imported.Parsed.Resolution,
					Format:       imported.Parsed.Extension,
					ReleaseGroup: releaseGroup(imported.Parsed, rec.Title),
					Parsed:       &imported.Parsed,
					Probe:        pf.info,
				},
				ReplacedFileIDs: mediaFileIDs(replaced),
				KeepRecord:      true,
			},
		); err != nil {
			err = fmt.Errorf("record episode import success: %w", err)
			if undoErr := undoReplace(
				ctx,
				pf.path,
				imported,
				aside,
			); undoErr != nil {
				err = fmt.Errorf("%w; %w", undoErr, err)
			}
			// A store that refused one write is not asked for the next file's.
			failed = append(failed, err)
			break files
		}
		dropAside(ctx, aside)
		touched[pf.season] = struct{}{}
		changed = append(changed, imported.Path)
		changed = append(changed, mediaFilePaths(replaced)...)
		matched++
	}

	// What this run placed is in the library whatever became of the rest, so
	// its event, requests and media-server refresh do not wait for a retry.
	if matched > 0 {
		slog.InfoContext(ctx, "imported season pack",
			"tvshow.id", show.ID, "matched", matched, "files", len(files),
			"failed", len(failed))

		seasons := make([]uint16, 0, len(touched))
		for n := range touched {
			seasons = append(seasons, n)
		}
		slices.Sort(seasons)
		if err := events.Record(
			ctx, nil, events.TypeImported, events.ScopeSeries, show.ID,
			map[string]any{
				"seasons":       seasons,
				"episodes":      matched,
				"release_title": rec.Title,
				"source":        "pack",
			},
		); err != nil {
			slog.WarnContext(ctx, "season pack: record imported event failed",
				"tvshow.id", show.ID, "error", err)
		}

		w.markRequestsAvailable(ctx, "tvshow", show.TvdbID)
		w.refreshMediaServers(ctx, "series", libCfg.SeriesPath, changed...)
	}

	if failure := joinPackErrs(failed); failure != nil {
		if matched == 0 {
			return otelx.RecordSpanError(
				span,
				fmt.Errorf("%w; season pack imported no episode", failure),
			)
		}
		return otelx.RecordSpanError(
			span,
			fmt.Errorf("%w; season pack imported %d episodes", failure, matched),
		)
	}
	if matched == 0 && alreadyImported == 0 {
		if skippedExisting > 0 {
			return otelx.RecordSpanError(span, ErrEpisodeHasFile)
		}
		return otelx.RecordSpanError(
			span,
			fmt.Errorf("season pack matched no episodes"),
		)
	}
	// Detached from ctx: every planned file is in the library, and a shutdown
	// must not leave their record importing.
	if err := w.db.CompleteSeasonPackRecord(
		context.WithoutCancel(ctx),
		rec.ID,
	); err != nil {
		return otelx.RecordSpanError(
			span,
			fmt.Errorf("complete season pack record: %w", err),
		)
	}
	w.cleanupTorrent(ctx, rec, libCfg)
	return nil
}

func (w *Worker) importSingleEpisode(
	ctx context.Context,
	span trace.Span,
	rec *ent.DownloadRecord,
	show *ent.TVShow,
	seasonNumber uint16,
	ep *ent.Episode,
	keep library.SourceFilter,
	libCfg config.LibraryConfig,
) error {
	// An episode holds at most one media file: a grab arriving while one
	// exists either replaces it (record flagged via the manual-search toggle)
	// or fails terminally before any transfer happens.
	mf, err := w.db.FindMediaFileByEpisodeID(ctx, ep.ID)
	if err != nil && !ent.IsNotFound(err) {
		return otelx.RecordSpanError(span, fmt.Errorf("find episode file: %w", err))
	}
	if mf != nil && mf.MissingSince == nil &&
		rec.ReplaceMode == downloadrecord.ReplaceModeNone {
		return otelx.RecordSpanError(span, ErrEpisodeHasFile)
	}
	var restorable []*ent.MediaFile
	if mf != nil {
		restorable, err = asidesInTheWay(
			[]*ent.MediaFile{mf},
			rec.ReplaceMode != downloadrecord.ReplaceModeNone,
		)
		if err != nil {
			return otelx.RecordSpanError(span, err)
		}
	}

	var probeInfo *ffmpeg.Info
	var probeErr error
	src, srcErr := library.ResolveEpisodeFile(rec.SavePath, keep)
	if err := restoreAsides(ctx, restorable, srcErr == nil); err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if srcErr == nil {
		probeInfo, probeErr = w.probeSource(ctx, src)
	}
	// Verified before the existing file is replaced, mirroring the season-pack
	// path: a hold that ran after the replace would already have destroyed the
	// only copy on disk while the new release sits unimported. For the same
	// reason an unresolvable source fails here, as the counted failure the
	// import call would have reported, rather than after the replace: the
	// release's content decides srcErr, and a release with no usable media
	// must not cost the library the file it was meant to upgrade.
	if srcErr != nil {
		return otelx.RecordSpanError(span, srcErr)
	}
	if !rec.VerificationBypassed {
		reasons := w.verdict(
			config.MediaSeries,
			src,
			rec.Title,
			probeInfo,
			probeErr,
			show.Runtime,
			show.QualityProfile,
		)
		if len(reasons) > 0 {
			return w.hold(ctx, span, rec, reasons)
		}
	}
	var replaced []*ent.MediaFile
	if mf != nil {
		replaced = []*ent.MediaFile{mf}
	}
	aside, err := setAside(ctx, replaced)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	imported, err := w.lib.ImportEpisode(ctx, src, show, seasonNumber, ep)
	if err != nil {
		putBack(ctx, aside)
		return otelx.RecordSpanError(span, err)
	}
	// Detached from ctx: a shutdown must not abort the record of a transfer
	// that already finished.
	if err := w.db.RecordEpisodeImportSuccess(
		context.WithoutCancel(ctx),
		db.RecordEpisodeImportSuccessParams{
			RecordID:  rec.ID,
			EpisodeID: ep.ID,
			QueueTranscode: config.TranscodeEligible(
				config.MediaSeries,
				show.QualityProfile,
			),
			File: db.MediaFileRow{
				Path:         imported.Path,
				Size:         imported.Size,
				Quality:      imported.Parsed.Resolution,
				Format:       imported.Parsed.Extension,
				ReleaseGroup: releaseGroup(imported.Parsed, rec.Title),
				Parsed:       &imported.Parsed,
				Probe:        probeInfo,
			},
			ReplacedFileIDs: mediaFileIDs(replaced),
		},
	); err != nil {
		err = fmt.Errorf("record episode import success: %w", err)
		if undoErr := undoReplace(ctx, src, imported, aside); undoErr != nil {
			err = fmt.Errorf("%w; %w", undoErr, err)
		}
		return otelx.RecordSpanError(span, err)
	}
	dropAside(ctx, aside)
	slog.InfoContext(ctx, "imported episode file",
		"media_file.path", imported.Path,
		"tvshow.id", show.ID, "episode.id", ep.ID)

	w.markRequestsAvailable(ctx, "tvshow", show.TvdbID)
	w.refreshMediaServers(ctx, "series", libCfg.SeriesPath,
		append(mediaFilePaths(replaced), imported.Path)...)
	w.cleanupTorrent(ctx, rec, libCfg)
	return nil
}

// refreshMediaServers asks the media servers to rescan the folders of paths,
// the files an import placed and the ones it replaced: a replaced file can
// sit in another folder when the naming template moved since.
func (w *Worker) refreshMediaServers(
	ctx context.Context,
	kind, libraryPath string,
	paths ...string,
) {
	if w.ms == nil {
		return
	}
	if err := w.ms.RefreshAll(ctx, kind, libraryPath, paths...); err != nil {
		slog.WarnContext(ctx, "media server refresh reported errors", "error", err)
	}
}

// mediaFileIDs lists the ids of files.
func mediaFileIDs(files []*ent.MediaFile) []uint32 {
	ids := make([]uint32, 0, len(files))
	for _, mf := range files {
		ids = append(ids, mf.ID)
	}
	return ids
}

// mediaFilePaths lists the paths of files.
func mediaFilePaths(files []*ent.MediaFile) []string {
	out := make([]string, 0, len(files))
	for _, mf := range files {
		out = append(out, mf.Path)
	}
	return out
}

// markRequestsAvailable best-effort flips any approved requests for this media
// to available once it imports. Failures are logged, never fatal to the import.
func (w *Worker) markRequestsAvailable(
	ctx context.Context,
	mediaType string,
	mediaID uint32,
) {
	if err := w.db.MarkRequestsAvailable(ctx, mediaType, mediaID); err != nil {
		slog.WarnContext(ctx, "mark requests available failed",
			"media.type", mediaType, "media.id", mediaID, "error", err)
	}
}

// markRequestsAvailableByMBID is markRequestsAvailable for the MusicBrainz-keyed
// request types. An artist request flips on the artist's first imported album,
// not when the discography is complete: a request has no notion of "all of it".
func (w *Worker) markRequestsAvailableByMBID(
	ctx context.Context,
	mediaType, mbid string,
) {
	if err := w.db.MarkRequestsAvailableByMBID(ctx, mediaType, mbid); err != nil {
		slog.WarnContext(ctx, "mark requests available failed",
			"media.type", mediaType, "media.mbid", mbid, "error", err)
	}
}

func (w *Worker) cleanupTorrent(
	ctx context.Context,
	rec *ent.DownloadRecord,
	libCfg config.LibraryConfig,
) {
	if rec.Uploaded {
		if err := os.RemoveAll(rec.SavePath); err != nil {
			slog.WarnContext(ctx, "remove upload staging failed",
				"path", rec.SavePath, "error", err)
		}
		return
	}
	if rec.DownloadClientName == "" {
		return
	}
	// A moved torrent has nothing left to seed from — its payload is now the
	// library file and the client fails its next recheck — so it goes
	// regardless of keep_torrent_seeding, and whatever it still holds goes
	// with it: files the import did not take cannot be seeded either.
	moved := libCfg.ImportMode == "move"
	if libCfg.KeepTorrentSeeding && !moved {
		return
	}
	if err := w.dl.RemoveTorrent(
		ctx,
		rec.DownloadClientName,
		rec.TorrentHash,
		moved,
	); err != nil {
		slog.WarnContext(ctx, "remove torrent failed",
			"hash", rec.TorrentHash, "error", err)
	}
}

func (w *Worker) handleOutcome(ctx context.Context, recordID uint32, runErr error) {
	if runErr == nil {
		recordOutcome(ctx, "succeeded")
		return
	}
	if errors.Is(runErr, context.Canceled) ||
		errors.Is(runErr, context.DeadlineExceeded) ||
		errors.Is(runErr, errRootOffline) ||
		errors.Is(runErr, errHeld) ||
		errors.Is(runErr, errNotImporting) {
		return
	}

	rec, err := w.db.FindImportingDownloadRecordByID(ctx, recordID)
	if err != nil {
		if ent.IsNotFound(err) {
			// The record left importing during the run (resolved, cancelled
			// or deleted meanwhile): nothing retries this failure, and this
			// line is its only trace.
			slog.ErrorContext(ctx,
				"import failed after its record left importing; it is not retried",
				"download_record.id", recordID, "error", runErr)
			return
		}
		slog.ErrorContext(ctx, "importer outcome lookup failed", "error", err)
		return
	}
	attempts := rec.ImportAttempts + 1
	isTerminal := classify(runErr) == terminal ||
		attempts >= config.Get().Library.ImportMaxAttempts

	params := db.RecordImportFailureParams{
		RecordID: rec.ID,
		Terminal: isTerminal,
		Attempts: attempts,
		Requeue:  rec.Uploaded,
	}
	if rec.Edges.Movie != nil {
		params.MovieID = rec.Edges.Movie.ID
	}
	if rec.Edges.AnchorEpisode != nil {
		params.EpisodeID = rec.Edges.AnchorEpisode.ID
	}
	if rec.Edges.Album != nil {
		params.AlbumID = rec.Edges.Album.ID
	}
	for _, a := range rec.Edges.Albums {
		params.PackAlbumIDs = append(params.PackAlbumIDs, a.ID)
	}
	if rec.Edges.Book != nil {
		params.BookID = rec.Edges.Book.ID
		params.BookKind = mediafile.BookKind(rec.BookKind)
	}
	if isTerminal {
		params.Reason = strings.TrimSpace(runErr.Error())
		if len(params.Reason) > 256 {
			params.Reason = params.Reason[:256]
		}
	}
	if err := w.db.RecordImportFailure(ctx, params); err != nil {
		slog.ErrorContext(ctx, "record import failure write failed", "error", err)
		return
	}
	if isTerminal {
		recordOutcome(ctx, "terminal")
	} else {
		recordOutcome(ctx, "failed")
	}
	//nolint:sloglint // LogAttrs takes slog.Attr by API design
	slog.LogAttrs(ctx, slog.LevelWarn, "import failed",
		slog.Int("record.id", int(rec.ID)),
		slog.Int("attempts", int(attempts)),
		slog.Bool("terminal", isTerminal),
		slog.String("error", runErr.Error()))
}
