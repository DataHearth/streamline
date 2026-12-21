package bittorrent

import (
	"context"

	antorrent "github.com/anacrolix/torrent"

	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/observability"
)

// OnCompleted sets fn to be called with a torrent's hash the moment every
// piece of its wanted files is verified: a download, or a widened selection,
// finishing. A torrent already complete when the engine starts watching it is
// not reported. fn runs on the watcher's goroutine and must not block.
func (e *Engine) OnCompleted(fn func(hash string)) {
	e.completed.Store(&fn)
}

// OnFilesKnown sets fn to be called with a torrent's hash when one added
// with its file selection pending learns its files: a magnet's metadata
// arriving. fn runs on the engine's goroutine and must not block.
func (e *Engine) OnFilesKnown(fn func(hash string)) {
	e.filesKnown.Store(&fn)
}

// watchCompletion follows t's piece states until it holds its wanted data,
// then calls the OnCompleted hook and stops, so only a torrent with something
// left to fetch holds a watcher. One runs per torrent at a time; a selection
// widened after it stopped starts the next.
func (e *Engine) watchCompletion(t *antorrent.Torrent, hash string) {
	claimed := false
	wake := make(chan struct{}, 1)
	e.setState(hash, func(s *torrentState) {
		claimed = !s.watching
		if claimed {
			s.watching = true
			s.wake = wake
		}
	})
	if !claimed {
		return
	}
	e.wg.Go(func() {
		ctx := context.Background()
		defer observability.RecoverPanic(ctx, "watch torrent completion", nil)
		defer e.endWatch(hash)
		// Subscribed before the first look, so a piece verified in between
		// is still an event.
		sub := t.SubscribePieceStateChanges()
		defer sub.Close()
		fetched := false
		for {
			if finished(e.status(t, hash)) {
				if fn := e.completed.Load(); fetched && fn != nil {
					(*fn)(hash)
				}
				return
			}
			fetched = true
			select {
			case <-sub.Values:
			case <-wake:
			case <-t.Closed():
				return
			case <-e.stop:
				return
			}
			// One look per burst: a piece changes state several times on its
			// way to verified, and status walks every file and piece run.
			for drained := false; !drained; {
				select {
				case <-sub.Values:
				default:
					drained = true
				}
			}
		}
	})
}

func finished(s download.TorrentStatus) bool {
	return s == download.StatusSeeding || s == download.StatusCompleted
}

// wakeWatcher has hash's watcher read its status again, if one runs.
func (e *Engine) wakeWatcher(hash string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if st, ok := e.state[hash]; ok && st.watching {
		select {
		case st.wake <- struct{}{}:
		default:
		}
	}
}

// endWatch clears the watcher's mark without creating state for a torrent
// forget already dropped.
func (e *Engine) endWatch(hash string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if st, ok := e.state[hash]; ok {
		st.watching = false
		st.wake = nil
	}
}
