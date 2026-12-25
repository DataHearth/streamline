package download

import (
	"context"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library/roothealth"
)

const (
	// maxIdleStep caps what one monitor tick adds to a record's idle time: a
	// process that was stopped, or a machine that slept, saw nothing of the
	// time between.
	maxIdleStep = 2 * time.Minute
	// idleSaveEvery is how often a growing idle time is written to the
	// record, which is what a restart loses at most.
	idleSaveEvery = 5 * time.Minute
	// stalledAfter is the idle time past which the queue shows a download as
	// stalled, whatever its client calls it.
	stalledAfter = 10 * time.Minute
	// recheckedDrop is how far below its highest value a torrent's byte count
	// falls before the fall is a recheck that found data missing, rather than
	// one piece failing its hash, and the count starts again from there.
	recheckedDrop = 64 << 20
)

// idleState is what the monitor knows of one downloading record's progress.
type idleState struct {
	highest int64 // most bytes the client ever reported
	size    int64 // the torrent's size at the last observation
	idle    time.Duration
	running bool // the last observation found the client trying to download
	// settled is false from a halt until the second reading after it: a count
	// below the highest is then what a recheck left on disk.
	settled bool

	seenAt time.Time
	// steadySince starts the current stretch of observations with no gap over
	// maxIdleStep and no halt in it.
	steadySince time.Time

	savedAt   time.Time
	savedIdle time.Duration
}

// idleTracker measures how long each downloading record has gone without
// receiving anything, from what its client reports on each monitor tick. The
// time a client spends not trying (paused, queued, checking, unreachable) is
// not idle time.
type idleTracker struct {
	mu sync.Mutex
	m  map[uint32]*idleState
	// lastData is when each download client last delivered data to any record,
	// kept past the end of the download that received it.
	lastData map[string]time.Time
}

// observe folds one client reading into rec's state and reports the values to
// save when they are due. frozen stops the clock for a reason the client does
// not know of.
func (t *idleTracker) observe(
	rec *ent.DownloadRecord,
	torrent *Torrent,
	frozen bool,
	now time.Time,
) (highest int64, idle time.Duration, save bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.m[rec.ID]
	if s == nil {
		saved := time.Duration(rec.IdleSeconds) * time.Second
		s = &idleState{
			highest: rec.ProgressBytes, size: torrent.Size,
			idle: saved, savedIdle: saved, savedAt: now,
		}
		if t.m == nil {
			t.m = map[uint32]*idleState{}
		}
		t.m[rec.ID] = s
	}
	running := !torrent.Halted && !frozen
	gap := now.Sub(s.seenAt)
	if !running || !s.running || gap > maxIdleStep {
		s.steadySince = now
	}
	switch {
	case !running:
		// The count of a torrent being checked climbs back from nothing, which
		// is neither progress nor a loss.
		s.settled = false
	case torrent.Done > s.highest,
		// A magnet's size is 0 until its metadata arrives, which is as much a
		// sign of life as a piece.
		s.running && s.size <= 0 && torrent.Size > 0:
		s.highest, s.idle = max(torrent.Done, s.highest), 0
		if t.lastData == nil {
			t.lastData = map[string]time.Time{}
		}
		t.lastData[rec.DownloadClientName] = now
	case s.running:
		if torrent.Done < s.highest && (!s.settled || torrent.Size != s.size ||
			s.highest-torrent.Done > recheckedDrop) {
			s.highest = torrent.Done
		}
		s.settled = true
		s.idle += min(gap, maxIdleStep)
	}
	s.size, s.seenAt, s.running = torrent.Size, now, running

	resumed := s.idle == 0 && s.savedIdle > 0
	if resumed || s.idle != s.savedIdle && now.Sub(s.savedAt) >= idleSaveEvery {
		s.savedAt, s.savedIdle = now, s.idle
		return s.highest, s.idle, true
	}
	return 0, 0, false
}

// interrupt records that rec's client could not be read: the time until the
// next reading counts for nothing.
func (t *idleTracker) interrupt(id uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.m[id]; s != nil {
		s.running = false
	}
}

// get is rec's idle time, the saved one before the first reading of this
// process.
func (t *idleTracker) get(rec *ent.DownloadRecord) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.m[rec.ID]; s != nil {
		return s.idle
	}
	return time.Duration(rec.IdleSeconds) * time.Second
}

// ready is rec's idle time and whether it was watched closely enough, and
// lately enough, to act on.
func (t *idleTracker) ready(id uint32, now time.Time) (time.Duration, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.m[id]
	if s == nil {
		return 0, false
	}
	return s.idle, s.running && now.Sub(s.seenAt) <= maxIdleStep &&
		now.Sub(s.steadySince) >= steadyBeforeActing
}

// steadyAt is when id will have been watched closely enough to act on, going by
// what was seen so far.
func (t *idleTracker) steadyAt(id uint32, now time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.m[id]; s != nil {
		return s.steadySince.Add(steadyBeforeActing)
	}
	return now.Add(steadyBeforeActing)
}

// reset starts id's idle time again.
func (t *idleTracker) reset(id uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.m[id]; s != nil {
		s.idle = 0
	}
}

// forget forgets id.
func (t *idleTracker) forget(id uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, id)
}

// receivedAny reports whether rec ever received data.
func (t *idleTracker) receivedAny(rec *ent.DownloadRecord) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.m[rec.ID]
	return rec.ProgressBytes > 0 || s != nil && s.highest > 0
}

// deliveredSince reports whether client delivered data to any download after
// at, as far as this process saw.
func (t *idleTracker) deliveredSince(client string, at time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastData[client].After(at)
}

// ahead reports whether torrent shows data the monitor has not seen yet: the
// same two signs of life observe goes by.
func (t *idleTracker) ahead(id uint32, torrent *Torrent) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.m[id]
	return s == nil || torrent.Done > s.highest ||
		s.size <= 0 && torrent.Size > 0
}

// keep forgets every record not in ids.
func (t *idleTracker) keep(ids map[uint32]struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.m {
		if _, ok := ids[id]; !ok {
			delete(t.m, id)
		}
	}
}

// trackIdle feeds one reading of a download in flight to the tracker and
// saves what is due.
func (d *download) trackIdle(
	ctx context.Context,
	rec *ent.DownloadRecord,
	torrent *Torrent,
	offline func(db.LibraryRoot) bool,
) {
	highest, idle, save := d.idle.observe(
		rec, torrent, offline(recordRoot(rec)), time.Now(),
	)
	if !save {
		return
	}
	seconds := uint32(
		min(idle/time.Second, math.MaxUint32),
	) // #nosec G115 -- clamped
	if err := d.db.SetDownloadRecordIdle(ctx, rec.ID, highest, seconds); err != nil {
		slog.WarnContext(ctx, "save a download's idle time failed",
			"record.id", rec.ID, "error", err)
	}
}

// offlineRoots answers whether a library root is offline, asking once per
// root. A root that cannot be checked reads as offline: the clock stops rather
// than runs on a guess.
func offlineRoots(ctx context.Context) func(db.LibraryRoot) bool {
	var mu sync.Mutex
	known := map[db.LibraryRoot]bool{}
	return func(root db.LibraryRoot) bool {
		mu.Lock()
		defer mu.Unlock()
		off, ok := known[root]
		if !ok {
			status, err := roothealth.Offline(ctx, root)
			off = status != nil || err != nil
			known[root] = off
		}
		return off
	}
}

// recordRoot is the library root rec's files end up under. The record's owner
// edges must be loaded.
func recordRoot(rec *ent.DownloadRecord) db.LibraryRoot {
	switch {
	case rec.Edges.Movie != nil:
		return db.RootMovies
	case rec.Edges.AnchorEpisode != nil:
		return db.RootSeries
	case rec.BookKind == downloadrecord.BookKind(mediafile.BookKindAudiobook):
		return db.RootAudiobooks
	case rec.BookKind != "":
		return db.RootEbooks
	default:
		return db.RootMusic
	}
}
