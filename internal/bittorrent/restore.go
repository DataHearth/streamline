package bittorrent

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/download"
)

// StatusRestoring is the status of a torrent listed from its session row
// while boot re-adds the sessions: the engine holds it, and nothing live is
// known about it yet. Only the torrent list reports it, never the download
// client surface, whose lookups wait for the restore instead.
const StatusRestoring download.TorrentStatus = "restoring"

// RestoreProgress counts the persisted sessions the boot restore has settled
// (re-added, or skipped as unrestorable) out of those it started with.
type RestoreProgress struct {
	Done  int
	Total int
}

// restoredSession is what a session row says about a torrent the client may
// not hold yet. It leaves out the row's source, which is most of its size.
type restoredSession struct {
	hash        string
	name        string
	seedStopped bool
	completed   bool
	uploaded    int64
	addedAt     time.Time
}

// restoreState is the boot restore as the torrent list sees it. Nothing adds
// or removes a torrent while the restore runs (both wait on it), so the rows
// read at boot stay the whole list until it ends.
type restoreState struct {
	done  atomic.Int64
	total int

	mu       sync.Mutex
	sessions []restoredSession
}

func (r *restoreState) begin(sessions []*ent.TorrentSession) {
	rows := make([]restoredSession, 0, len(sessions))
	for _, s := range sessions {
		rows = append(rows, restoredSession{
			hash:        s.InfoHash,
			name:        s.Name,
			seedStopped: s.SeedStopped,
			completed:   s.CompletedAt != nil,
			uploaded:    s.Uploaded,
			addedAt:     s.CreateTime,
		})
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.total = len(sessions)
	r.sessions = rows
}

// end releases the rows: the client is the list from here on.
func (r *restoreState) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions = nil
}

func (r *restoreState) rows() []restoredSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions
}

// isRestoring reports whether boot is still re-adding sessions, without
// waiting on it.
func (e *Engine) isRestoring() bool {
	if e.restoring == nil {
		return false
	}
	select {
	case <-e.restoring:
		return false
	default:
		return true
	}
}

// finishRestore opens the engine to the calls waiting on the restore and
// hands the list back to the client.
func (e *Engine) finishRestore() {
	close(e.restoring)
	e.restored.end()
}

func (e *Engine) RestoreProgress() (RestoreProgress, bool) {
	if !e.isRestoring() {
		return RestoreProgress{}, false
	}
	e.restored.mu.Lock()
	total := e.restored.total
	e.restored.mu.Unlock()
	return RestoreProgress{
		Done:  int(e.restored.done.Load()),
		Total: total,
	}, true
}

// restoringViews lists every persisted session as a restoring torrent, from
// the rows read at boot and the download records, never from the client. A
// session row does not keep the torrent's size, so size, ratio and the live
// figures stay zero, and progress is all or nothing on whether the row was
// ever completed. A magnet that never resolved has no name and is listed by
// its hash.
func (e *Engine) restoringViews(
	ctx context.Context,
	rows []restoredSession,
) []TorrentView {
	hashes := make([]string, 0, len(rows))
	for _, r := range rows {
		hashes = append(hashes, r.hash)
	}
	tracked := e.trackedRecords(ctx, hashes)
	out := make([]TorrentView, 0, len(rows))
	for _, r := range rows {
		rec, isTracked := tracked[r.hash]
		v := TorrentView{
			Hash:           r.hash,
			Name:           r.name,
			Status:         StatusRestoring,
			Uploaded:       r.uploaded,
			SavePath:       e.downloadDir,
			AddedAt:        r.addedAt,
			SeedingStopped: r.seedStopped,
			Tracked:        isTracked,
			ReleaseTitle:   rec.Title,
			Record:         rec,
		}
		if v.Name == "" {
			v.Name = r.hash
		}
		if r.completed {
			v.Progress = 1
		}
		out = append(out, v)
	}
	sortViews(out)
	return out
}
