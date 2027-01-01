package music

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

const (
	// sweepBatch is how many albums each leg of the sweep queues per run.
	sweepBatch = 20

	// maxRateLimitPause bounds how long the worker stands down after
	// MusicBrainz says to back off.
	maxRateLimitPause = 5 * time.Minute

	// unavailablePause is how long the worker stands down after MusicBrainz
	// could not answer.
	unavailablePause = time.Minute

	hydrationOK     = "ok"
	hydrationLight  = "light"
	hydrationFailed = "failed"
)

var hydrations = otelx.Must(meter.Int64Counter(
	"streamline.music.hydrations",
	metric.WithDescription("Album hydrations by outcome"),
))

// hydrateItem is one album waiting for its tracks, with what orders it within
// its artist's queue.
type hydrateItem struct {
	albumID   uint32
	monitored bool
	date      *time.Time
}

// hydrator is the in-memory queue behind the hydration worker: one FIFO per
// artist, served round-robin so a prolific artist does not hold every other
// artist's tracks for an hour.
type hydrator struct {
	mu      sync.Mutex
	queues  map[uint32][]hydrateItem
	order   []uint32
	next    int
	queued  map[uint32]uint32 // album id -> artist id, queued or in flight
	running bool
}

// newer orders monitored albums first, then newest first.
func (a hydrateItem) newer(b hydrateItem) int {
	if a.monitored != b.monitored {
		if a.monitored {
			return -1
		}
		return 1
	}
	switch {
	case a.date == nil && b.date != nil:
		return 1
	case a.date != nil && b.date == nil:
		return -1
	case a.date != nil && b.date != nil:
		if c := b.date.Compare(*a.date); c != 0 {
			return c
		}
	}
	return cmp.Compare(a.albumID, b.albumID)
}

// add queues the items not already queued and reports whether the worker has
// to be started.
func (h *hydrator) add(artistID uint32, items []hydrateItem) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.queues == nil {
		h.queues = map[uint32][]hydrateItem{}
		h.queued = map[uint32]uint32{}
	}
	added := false
	for _, it := range items {
		if _, dup := h.queued[it.albumID]; dup {
			continue
		}
		h.queued[it.albumID] = artistID
		h.queues[artistID] = append(h.queues[artistID], it)
		added = true
	}
	if !added {
		return false
	}
	slices.SortStableFunc(h.queues[artistID], hydrateItem.newer)
	if !slices.Contains(h.order, artistID) {
		h.order = append(h.order, artistID)
	}
	if h.running {
		return false
	}
	h.running = true
	return true
}

// pop takes the next album, one artist at a time in turn. It leaves running
// set when the queue is empty: the worker still has to refill before it may
// stop, and clearing the flag here would let an add start a second worker.
func (h *hydrator) pop() (hydrateItem, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(h.order) > 0 {
		if h.next >= len(h.order) {
			h.next = 0
		}
		artistID := h.order[h.next]
		q := h.queues[artistID]
		if len(q) == 0 {
			h.order = slices.Delete(h.order, h.next, h.next+1)
			delete(h.queues, artistID)
			continue
		}
		it := q[0]
		h.queues[artistID] = q[1:]
		h.next++
		return it, true
	}
	return hydrateItem{}, false
}

// stop clears running when nothing is queued, under the lock add checks, so an
// add can never be stranded behind a worker that has just decided to exit.
func (h *hydrator) stop() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, q := range h.queues {
		if len(q) > 0 {
			return false
		}
	}
	h.running = false
	return true
}

func (h *hydrator) done(albumID uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.queued, albumID)
}

// remove drops an album from the queue, for a caller about to hydrate it
// itself.
func (h *hydrator) remove(albumID uint32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	artistID, ok := h.queued[albumID]
	if !ok {
		return
	}
	delete(h.queued, albumID)
	h.queues[artistID] = slices.DeleteFunc(
		h.queues[artistID],
		func(it hydrateItem) bool { return it.albumID == albumID },
	)
}

// reset forgets everything queued and marks the worker stopped, for a worker
// that ended with albums still queued (its context ended, it panicked) or
// never started: leaving them marked as queued would keep them out of every
// later queue, and leaving running set would keep every later add from
// starting a worker.
func (h *hydrator) reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.queues, h.queued, h.order, h.next, h.running = nil, nil, nil, 0, false
}

// enqueueHydration queues albums for the background worker and starts it when
// idle. The worker outlives every request, so it runs on a context of its own:
// one that carried the first requester's identity would stamp every log line
// of the worker, for as long as it lives, with that user.
func (s *Service) enqueueHydration(artistID uint32, items ...hydrateItem) {
	if len(items) == 0 || !s.hydrate.add(artistID, items) {
		return
	}
	started := s.background.Start(
		metadata.Background(context.Background()),
		func(bg context.Context) {
			defer observability.RecoverPanic(bg, "music.hydrate", nil)
			s.hydrationWorker(bg)
		},
	)
	if !started {
		s.hydrate.reset()
	}
}

// hydrationWorker drains the queue one album at a time, then refills it from
// the albums still waiting in the database (restart recovery) until nothing
// new turns up or ctx ends. An album that failed in this run is not retried
// in it; one that succeeded leaves the lists on its own (see
// refillHydration).
//
// It leaves the queue marked as having no worker on every way out. With
// nothing queued, stop has done it, under the lock an add checks, and an add
// may have started the next worker since: the queue is that worker's. On any
// other way out (ctx ended, a panic) the worker resets the queue itself.
func (s *Service) hydrationWorker(ctx context.Context) {
	drained := false
	defer func() {
		if !drained {
			s.hydrate.reset()
		}
	}()
	failed := map[uint32]struct{}{}
	for ctx.Err() == nil {
		it, ok := s.hydrate.pop()
		if !ok {
			if s.refillHydration(ctx, failed) || !s.hydrate.stop() {
				continue
			}
			drained = true
			return
		}
		_, err := s.hydrateAlbum(ctx, it.albumID, hydrateRefresh)
		s.hydrate.done(it.albumID)
		var limited *metadata.RateLimitedError
		switch {
		case errors.As(err, &limited):
			pause := min(limited.RetryAfter, maxRateLimitPause)
			slog.WarnContext(ctx, "music hydration backing off",
				"retry_after", pause.Round(time.Second))
			if serr := sleep(ctx, pause); serr != nil {
				return
			}
			// Not a failure of the album's: it goes back on the queue,
			// which a refill would not do.
			s.requeue(ctx, it)
		case errors.Is(err, metadata.ErrUnavailable):
			// An outage is not the album's failure either, and without a
			// pause the worker would fail the whole queue against it.
			slog.WarnContext(ctx, "music hydration waiting for musicbrainz",
				"retry_after", unavailablePause)
			if serr := sleep(ctx, unavailablePause); serr != nil {
				return
			}
			s.requeue(ctx, it)
		case err != nil:
			failed[it.albumID] = struct{}{}
		}
	}
}

func (s *Service) requeue(ctx context.Context, it hydrateItem) {
	a, err := s.db.FindAlbumByID(ctx, it.albumID)
	if err != nil || a.Edges.Artist == nil {
		return
	}
	s.hydrate.add(a.Edges.Artist.ID, []hydrateItem{it})
}

// detailsRetry is how long an album whose credits layout a refetch could not
// bring up to date waits before it is listed for the details backfill again.
const detailsRetry = 24 * time.Hour

// refillHydration queues up to sweepBatch albums still waiting for their
// tracks, minus the ones that failed this run, and reports whether it found
// any. A success leaves the lists by itself: it stamps the album's tracks and
// genres, and its fetch time is now, which the details backfill's retry
// cutoff excludes for detailsRetry — so the rows a refill reads stay bounded
// by the failures, not by everything the run fetched.
func (s *Service) refillHydration(
	ctx context.Context,
	failed map[uint32]struct{},
) bool {
	fresh := func(rows []*ent.Album) []*ent.Album {
		return slices.DeleteFunc(rows, func(a *ent.Album) bool {
			_, bad := failed[a.ID]
			return bad || a.Edges.Artist == nil
		})
	}
	rows, err := s.db.ListAlbumsAwaitingHydration(ctx, sweepBatch+len(failed))
	if err != nil {
		slog.WarnContext(ctx, "music hydration refill failed", "error", err)
		return false
	}
	rows = fresh(rows)
	if len(rows) == 0 {
		// Nothing new waits for its tracks: backfill the release data of
		// albums holding files fetched before the tag writer read it
		// (genres, edition date, the current credits layout). Background
		// class, so a lookup never queues behind it.
		more, err := s.db.ListAlbumsAwaitingDetails(
			ctx, time.Now().Add(-detailsRetry), sweepBatch+len(failed),
		)
		if err != nil {
			slog.WarnContext(ctx, "music details refill failed", "error", err)
		}
		rows = fresh(more)
	}
	found := false
	for _, a := range rows {
		s.hydrate.add(a.Edges.Artist.ID, []hydrateItem{{
			albumID: a.ID, monitored: a.Monitored, date: a.ReleaseDate,
		}})
		found = true
	}
	return found
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// AlbumHydrator is what the album importer and the adoption path call before
// they match files to tracks: an album added as a stub has none.
type AlbumHydrator interface {
	// HydrateAlbum fetches the album's tracks when it has not been fetched,
	// synchronously and at interactive priority. An album whose tracks are
	// stored but whose genres and edition date predate them is fetched too,
	// best effort: that failing is logged, never returned, since the caller
	// has the tracks it needs. Otherwise it is a no-op.
	HydrateAlbum(ctx context.Context, albumID uint32) error
	// PrefetchEditions lists the album's editions in the background, so that
	// AlbumEditions and SetAlbumEdition answer without waiting for them.
	PrefetchEditions(ctx context.Context, albumID uint32)
}

var _ AlbumHydrator = (*Service)(nil)

func (s *Service) HydrateAlbum(ctx context.Context, albumID uint32) error {
	s.hydrate.remove(albumID)
	detailsOnly, err := s.hydrateAlbum(ctx, albumID, hydrateIfStale)
	if err != nil && detailsOnly {
		slog.WarnContext(ctx, "album details backfill failed, kept the stored album",
			"album.id", albumID, "error", err)
		return nil
	}
	return err
}

type hydrateMode uint8

const (
	// hydrateIfStale fetches an album with no tracks yet, or one whose
	// stored details predate what the tag writer reads.
	hydrateIfStale hydrateMode = iota
	// hydrateRefresh fetches every time. An album holding files is fetched
	// on the edition it follows, and whatever would change what its files
	// are matched against is recorded for an admin instead of written.
	hydrateRefresh
	// hydrateFollow writes what MusicBrainz has now, files or not: a person
	// chose the edition, or chose to follow MusicBrainz.
	hydrateFollow
)

// hydrateAlbum fetches an album's release data and stores it, as mode says.
// detailsOnly reports an album that already had its tracks.
func (s *Service) hydrateAlbum(
	ctx context.Context,
	albumID uint32,
	mode hydrateMode,
) (detailsOnly bool, _ error) {
	a, err := s.db.FindAlbumByID(ctx, albumID)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	detailsOnly = a.MetadataFetchedAt != nil
	if mode == hydrateIfStale && detailsOnly && !DetailsStale(a) {
		return false, nil
	}
	ctx, span := tracer.Start(ctx, "music.hydrate_album",
		trace.WithAttributes(attribute.Int64("album.id", int64(albumID))))
	defer span.End()

	held := mode != hydrateFollow && detailsOnly && countFiles(a) > 0
	edition := a.EditionMbid
	if held {
		edition = cmpOr(edition, a.ReleaseMbid)
	}
	d, err := s.releaseGroup(ctx, a.Mbid, edition)
	switch {
	case errors.Is(err, metadata.ErrNotFound) && detailsOnly:
		// MusicBrainz no longer has the release group: keep what is stored
		// and record that there are no genres, or the backfill would ask for
		// it forever.
		d = storedDetails(a)
		if held {
			err = s.reportAlbumGone(ctx, a)
		} else if gone, ferr := s.followMovedAlbum(ctx, a); gone || ferr != nil {
			return detailsOnly, otelx.RecordSpanError(span, ferr)
		} else {
			err = nil
		}
	case errors.Is(err, metadata.ErrNotFound):
		// Stamp it, or the sweep would ask for it forever.
		d, err = &metadata.ReleaseGroupDetails{}, nil
	case err != nil:
	case !held && d.MBID != "" && d.MBID != a.Mbid:
		// The album holds no files, so nothing is asked: it takes the group
		// MusicBrainz files it under, or leaves when the library already
		// uses that group's album.
		gone, ferr := s.followMergedAlbum(ctx, a, d.MBID)
		if gone || ferr != nil {
			return detailsOnly, otelx.RecordSpanError(span, ferr)
		}
	case held:
		var apply bool
		apply, err = s.reviewAlbum(ctx, a, d)
		if !apply {
			d = keptDetails(a, d.Editions)
		}
	}
	if err != nil {
		hydrations.Add(ctx, 1, outcomeAttr(hydrationFailed))
		span.SetAttributes(attribute.String("outcome", hydrationFailed))
		return detailsOnly, otelx.RecordSpanError(
			span,
			fmt.Errorf("hydrate album %d: %w", albumID, err),
		)
	}

	params, err := s.hydrationParams(ctx, a, d)
	if err != nil {
		hydrations.Add(ctx, 1, outcomeAttr(hydrationFailed))
		return detailsOnly, otelx.RecordSpanError(span, err)
	}
	if err := s.db.SetAlbumHydration(ctx, albumID, params, time.Now()); err != nil {
		hydrations.Add(ctx, 1, outcomeAttr(hydrationFailed))
		span.SetAttributes(attribute.String("outcome", hydrationFailed))
		return detailsOnly, otelx.RecordSpanError(
			span,
			fmt.Errorf("store album %d: %w", albumID, err),
		)
	}
	if err := s.settleChanges(ctx, a, d, held, mode); err != nil {
		return detailsOnly, otelx.RecordSpanError(span, err)
	}
	s.tagsChanged(ctx, albumID)
	outcome := hydrationOK
	if !d.CreditsComplete {
		outcome = hydrationLight
	}
	hydrations.Add(ctx, 1, outcomeAttr(outcome))
	span.SetAttributes(
		attribute.String("outcome", outcome),
		attribute.Int("tracks", len(params.Tracks)),
	)
	if a.MetadataFetchedAt == nil && mode != hydrateIfStale {
		if full, err := s.db.FindAlbumByID(ctx, albumID); err == nil {
			s.resolveCover(ctx, full)
		}
	}
	return detailsOnly, nil
}

// settleChanges brings the album's pending changes in line with what was
// just written: an album without files has nothing to decide, and one that
// followed MusicBrainz has nothing left about its edition, but may hold files
// of tracks the release no longer lists.
func (s *Service) settleChanges(
	ctx context.Context,
	a *ent.Album,
	d *metadata.ReleaseGroupDetails,
	held bool,
	mode hydrateMode,
) error {
	switch {
	case mode == hydrateFollow:
		if err := s.db.ClearChange(
			ctx,
			albumOwner(a.ID),
			albumKinds...); err != nil {
			return err
		}
	case !held:
		return s.db.ClearChange(ctx, albumOwner(a.ID), albumKinds...)
	}
	if len(d.Tracks) == 0 || countFiles(a) == 0 {
		return nil
	}
	return s.reviewTracks(ctx, a.ID, d)
}

func (s *Service) releaseGroup(
	ctx context.Context,
	mbid, edition string,
) (*metadata.ReleaseGroupDetails, error) {
	if edition != "" {
		return s.metadata.GetReleaseGroupEdition(ctx, mbid, edition)
	}
	return s.metadata.GetReleaseGroup(ctx, mbid)
}

// AlbumEdition is a release a person can make the album follow. TrackIDs
// holds, for each track of its list, the album's track of that song, which
// would take that place with whatever file it holds, 0 for a song the album
// does not have.
type AlbumEdition struct {
	metadata.ReleaseEdition
	TrackIDs []uint32
}

// AlbumEditions lists the releases a person can make the album follow, none
// when MusicBrainz no longer knows the album. The tracks are paired by the
// rule that following the release applies, so what a person compares is what
// they get.
func (s *Service) AlbumEditions(
	ctx context.Context,
	albumID uint32,
) (*ent.Album, []AlbumEdition, error) {
	a, editions, err := s.listEditions(ctx, albumID)
	if err != nil {
		return nil, nil, err
	}
	out := make([]AlbumEdition, len(editions))
	for i, e := range editions {
		seeds := make([]db.TrackSeed, len(e.TrackList))
		for j, t := range e.TrackList {
			seeds[j] = db.TrackSeed{
				MBID: t.MBID, ReleaseTrackMBID: t.ReleaseTrackMBID,
				Title: t.Title, Disc: t.Disc, Position: t.Position,
			}
		}
		rows, _ := db.MatchStoredTracks(a.Edges.Tracks, seeds)
		out[i] = AlbumEdition{ReleaseEdition: e, TrackIDs: make([]uint32, len(rows))}
		for j, row := range rows {
			// Following also reuses the row of an empty track for another song at
			// its place, which is no track of the album's that a person knows.
			if row != nil && (len(row.Edges.MediaFiles) > 0 ||
				row.Mbid == e.TrackList[j].MBID ||
				library.TrackTitleIs(row, e.TrackList[j].Title)) {
				out[i].TrackIDs[j] = row.ID
			}
		}
	}
	return a, out, nil
}

func (s *Service) listEditions(
	ctx context.Context,
	albumID uint32,
) (*ent.Album, []metadata.ReleaseEdition, error) {
	a, err := s.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return nil, nil, err
	}
	editions, err := s.editions.do(
		a.Mbid,
		func() ([]metadata.ReleaseEdition, error) {
			// Every caller waiting on this album gets this load's outcome, so
			// the first one leaving must not cancel it.
			return s.metadata.ReleaseGroupEditions(
				context.WithoutCancel(ctx), a.Mbid,
			)
		},
	)
	if err != nil && !errors.Is(err, metadata.ErrNotFound) {
		return nil, nil, err
	}
	return a, editions, nil
}

func (s *Service) PrefetchEditions(ctx context.Context, albumID uint32) {
	s.background.Start(
		metadata.Background(context.WithoutCancel(ctx)),
		func(bg context.Context) {
			defer observability.RecoverPanic(bg, "music.prefetch_editions", nil)
			// One at a time, queued before the shared call: a person opening
			// an album asks at once.
			s.prefetching.Lock()
			defer s.prefetching.Unlock()
			if _, _, err := s.listEditions(bg, albumID); err != nil {
				slog.WarnContext(bg, "listing an album's editions ahead failed",
					"album.id", albumID, "error", err)
			}
		},
	)
}

// refreshHeldEditions lists the editions of every album a download is held
// for, so that they stay at hand until it is resolved.
func (s *Service) refreshHeldEditions(ctx context.Context) {
	s.background.Start(
		metadata.Background(context.WithoutCancel(ctx)),
		func(bg context.Context) {
			defer observability.RecoverPanic(bg, "music.held_editions", nil)
			albums, err := s.db.ListHeldAlbums(bg, heldEditionsLimit)
			if err != nil {
				slog.WarnContext(bg, "listing the held albums failed", "error", err)
				return
			}
			for _, a := range albums {
				editions, err := s.metadata.ReleaseGroupEditions(bg, a.Mbid)
				if err == nil {
					s.editions.put(a.Mbid, editions)
					continue
				}
				slog.WarnContext(bg, "listing a held album's editions failed",
					"album.id", a.ID, "error", err)
				if errors.Is(err, metadata.ErrRateLimited) || bg.Err() != nil {
					return
				}
			}
		},
	)
}

// SetAlbumEdition makes the album follow a release, empty for the canonical
// one, and fetches its tracks now. A failed fetch leaves the album as it was.
func (s *Service) SetAlbumEdition(
	ctx context.Context,
	albumID uint32,
	releaseMBID string,
) error {
	a, editions, err := s.listEditions(ctx, albumID)
	if err != nil {
		return err
	}
	if releaseMBID != "" &&
		!slices.ContainsFunc(editions, func(e metadata.ReleaseEdition) bool {
			return e.MBID == releaseMBID
		}) {
		return ErrEditionNotFound
	}
	if err := s.db.SetAlbumEdition(ctx, albumID, releaseMBID); err != nil {
		return err
	}
	s.hydrate.remove(albumID)
	if _, err := s.hydrateAlbum(ctx, albumID, hydrateFollow); err != nil {
		if restore := s.db.SetAlbumEdition(
			ctx,
			albumID,
			a.EditionMbid,
		); restore != nil {
			slog.WarnContext(ctx, "restoring an album's edition failed",
				"album.id", albumID, "error", restore)
		}
		return err
	}
	return nil
}

// FollowEditionHolding makes an album nobody follows yet, one unmonitored, with
// no edition chosen and no file, follow the first of its editions that holds
// the recording, the official ones first, and fetches its tracks. It reports
// false, changing nothing, for any other album or when no edition holds it:
// an album someone wants or chose keeps its edition.
func (s *Service) FollowEditionHolding(
	ctx context.Context,
	albumID uint32,
	recordingMBID string,
) (bool, error) {
	a, err := s.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return false, err
	}
	if a.Monitored || a.EditionMbid != "" || countFiles(a) > 0 {
		return false, nil
	}
	holding, err := s.metadata.RecordingReleases(ctx, recordingMBID)
	if err != nil {
		return false, err
	}
	editions, err := s.metadata.ReleaseGroupEditions(ctx, a.Mbid)
	if err != nil {
		return false, err
	}
	slices.SortStableFunc(editions, func(x, y metadata.ReleaseEdition) int {
		switch {
		case x.Official == y.Official:
			return 0
		case x.Official:
			return -1
		default:
			return 1
		}
	})
	for _, e := range editions {
		if slices.Contains(holding, e.MBID) {
			return true, s.SetAlbumEdition(ctx, albumID, e.MBID)
		}
	}
	return false, nil
}

// DetailsStale reports a hydrated album whose release data predates what the
// tag writer and the title matching read: genres never fetched, aliases
// never fetched for a monitored album, or credits stored under an older
// layout. ListAlbumsAwaitingDetails is its query twin, which also lists an
// album missing its edition's formats: those only name the edition on screen,
// so an import never waits for them.
func DetailsStale(a *ent.Album) bool {
	return a.Genres == nil || (a.Aliases == nil && a.Monitored) ||
		(a.CreditsFetchedAt != nil && a.CreditsVersion < library.MusicCreditsVersion)
}

// storedDetails is the album-level part of a release call rebuilt from what
// the album already holds, with no genres, for a release group MusicBrainz no
// longer knows: storing it changes nothing but the genres marker.
func storedDetails(a *ent.Album) *metadata.ReleaseGroupDetails {
	var media []string
	if a.Media != "" {
		media = strings.Split(a.Media, ",")
	}
	stored := metadata.ReleaseEdition{
		MBID:           a.ReleaseMbid,
		Country:        cmpOr(a.EditionCountry, a.Country),
		Disambiguation: a.EditionDisambiguation,
	}
	if a.EditionFormats != nil {
		stored.Formats = splitList(*a.EditionFormats)
	}
	return &metadata.ReleaseGroupDetails{
		OriginalDate:  a.OriginalDate,
		ReleaseMBID:   a.ReleaseMbid,
		Barcode:       a.Barcode,
		Label:         a.Label,
		CatalogNumber: a.CatalogNumber,
		Country:       a.Country,
		EditionDate:   a.EditionDate,
		Genres:        []string{},
		Aliases:       a.Aliases,
		Media:         media,
		Editions:      []metadata.ReleaseEdition{stored},
	}
}

func outcomeAttr(outcome string) metric.AddOption {
	return metric.WithAttributes(attribute.String("outcome", outcome))
}

// hydrationParams turns a release call into what the database stores. A
// performer is a guest when they are not the album's artist, not one of its
// members and appear on at most half of the recordings that credit any
// performer: MusicBrainz has no guest flag, so this is a heuristic.
func (s *Service) hydrationParams(
	ctx context.Context,
	a *ent.Album,
	d *metadata.ReleaseGroupDetails,
) (db.HydrationParams, error) {
	p := db.HydrationParams{
		ReleaseMBID:     d.ReleaseMBID,
		OriginalDate:    d.OriginalDate,
		EditionDate:     d.EditionDate,
		Genres:          d.Genres,
		Aliases:         d.Aliases,
		Barcode:         d.Barcode,
		Label:           d.Label,
		CatalogNumber:   d.CatalogNumber,
		Country:         d.Country,
		Media:           d.Media,
		Studio:          d.Studio,
		CreditsComplete: d.CreditsComplete,
	}
	if e, ok := d.Followed(); ok {
		p.EditionFormats = e.Formats
		p.EditionCountry = e.Country
		p.EditionDisambiguation = e.Disambiguation
	}
	for _, t := range d.Tracks {
		p.Tracks = append(p.Tracks, db.TrackSeed{
			MBID: t.MBID, ReleaseTrackMBID: t.ReleaseTrackMBID,
			Title: t.Title, Aliases: t.Aliases, Disc: t.Disc, Position: t.Position,
			Duration: t.Duration, Bonus: t.Bonus,
			Artists:      personSeeds(t.Artists),
			ArtistCredit: t.ArtistCredit,
			Featuring:    personSeeds(t.Featuring),
			Writers:      creditSeeds(t.Writers),
			Credits:      creditSeeds(t.Credits),
			Performers:   performerSeeds(t.Performers),
		})
	}
	if !d.CreditsComplete {
		return p, nil
	}
	for _, c := range d.Credits {
		p.Credits = append(p.Credits, db.MusicCreditSeed{
			Name: c.Name, MBID: c.MBID,
			Role: c.Role,
		})
	}
	var artistMBID string
	members := map[string]struct{}{}
	if a.Edges.Artist != nil {
		artistMBID = a.Edges.Artist.Mbid
		mbids, err := s.db.ArtistMemberMBIDs(ctx, a.Edges.Artist.ID)
		if err != nil {
			return p, fmt.Errorf("list members: %w", err)
		}
		for _, m := range mbids {
			members[m] = struct{}{}
		}
	}
	for _, pf := range d.Performers {
		_, member := members[pf.MBID]
		guest := pf.MBID != artistMBID && !member &&
			pf.Recordings*2 <= d.PerformerRecordings
		p.Performers = append(p.Performers, db.PerformerSeed{
			Name: pf.Name, MBID: pf.MBID,
			Instruments: pf.Instruments,
			Guest:       guest,
		})
	}
	return p, nil
}

func personSeeds(in []metadata.PersonInfo) []db.PersonSeed {
	out := make([]db.PersonSeed, len(in))
	for i, p := range in {
		out[i] = db.PersonSeed{Name: p.Name, MBID: p.MBID}
	}
	return out
}

func creditSeeds(in []metadata.CreditInfo) []db.MusicCreditSeed {
	out := make([]db.MusicCreditSeed, len(in))
	for i, c := range in {
		out[i] = db.MusicCreditSeed{
			Name: c.Name, MBID: c.MBID,
			Role: c.Role,
		}
	}
	return out
}

// performerSeeds are a track's performers; the guest flag is the album's
// call, made over all its tracks.
func performerSeeds(in []metadata.PerformerInfo) []db.PerformerSeed {
	out := make([]db.PerformerSeed, len(in))
	for i, p := range in {
		out[i] = db.PerformerSeed{
			Name: p.Name, MBID: p.MBID,
			Instruments: p.Instruments,
		}
	}
	return out
}

// ResumeHydration queues the albums left unfinished by a previous run and
// lists the editions of the held ones again, so a restart does not wait for
// the next metadata refresh to carry on. It returns at once.
func (s *Service) ResumeHydration(ctx context.Context) {
	s.sweepHydration(ctx)
	s.refreshHeldEditions(ctx)
}

// sweepHydration queues the albums the database says are unfinished: those
// whose tracks never arrived (restart recovery), those with tracks whose heavy
// release call never succeeded, and a few that came back trackless long ago.
func (s *Service) sweepHydration(ctx context.Context) {
	now := time.Now()
	legs := []struct {
		name string
		list func() ([]*ent.Album, error)
	}{
		{"awaiting", func() ([]*ent.Album, error) {
			return s.db.ListAlbumsAwaitingHydration(ctx, sweepBatch)
		}},
		{"credits", func() ([]*ent.Album, error) {
			return s.db.ListAlbumsAwaitingCredits(ctx, sweepBatch)
		}},
		{"details", func() ([]*ent.Album, error) {
			return s.db.ListAlbumsAwaitingDetails(
				ctx, now.Add(-detailsRetry), sweepBatch,
			)
		}},
		{"trackless", func() ([]*ent.Album, error) {
			return s.db.ListAlbumsTrackless(
				ctx, now.Add(-tracklessStale), now.Add(tracklessHorizon),
				tracklessPerRun,
			)
		}},
	}
	for _, leg := range legs {
		rows, err := leg.list()
		if err != nil {
			slog.WarnContext(ctx, "music hydration sweep failed",
				"leg", leg.name, "error", err)
			continue
		}
		byArtist := map[uint32][]hydrateItem{}
		for _, a := range rows {
			if a.Edges.Artist == nil {
				continue
			}
			byArtist[a.Edges.Artist.ID] = append(
				byArtist[a.Edges.Artist.ID],
				hydrateItem{
					albumID:   a.ID,
					monitored: a.Monitored,
					date:      a.ReleaseDate,
				},
			)
		}
		for artistID, items := range byArtist {
			s.enqueueHydration(artistID, items...)
		}
	}
}
