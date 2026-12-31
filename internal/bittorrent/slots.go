package bittorrent

import (
	"cmp"
	"context"
	"slices"
	"time"

	antorrent "github.com/anacrolix/torrent"

	"github.com/datahearth/streamline/internal/observability"
)

// slotInterval is how often the download slots are handed out again when
// nothing asked for it sooner (kickSlots).
const slotInterval = 5 * time.Second

// slotIdleAfter is how long a started torrent may receive nothing before it
// stops counting against the cap. Without it a few releases nobody seeds would
// hold every slot, and nothing behind them would ever start.
const slotIdleAfter = time.Minute

// assignSlotsLoop runs assignSlots every slotInterval, and at once on a kick.
func (e *Engine) assignSlotsLoop() {
	tick := time.NewTicker(slotInterval)
	defer tick.Stop()
	for {
		select {
		case <-e.stop:
			return
		case <-tick.C:
		case <-e.slotKick:
		}
		func() {
			defer observability.RecoverPanic(
				context.Background(), "assign download slots", nil,
			)
			e.assignSlots(time.Now())
		}()
	}
}

func (e *Engine) kickSlots() {
	select {
	case e.slotKick <- struct{}{}:
	default:
	}
}

// slotTorrent is a torrent with wanted data missing, as assignSlots sees it.
type slotTorrent struct {
	t       *antorrent.Torrent
	hash    string
	addedAt time.Time
	since   time.Time
}

// assignSlots lets at most downloadCap torrents fetch data and holds the
// others back, first added first started. A started torrent keeps its slot
// until it has its wanted data, is paused, or goes idle (slotIdleAfter). An
// idle one stays started, so it can still find a peer, and is queued again if
// it wakes up while every slot is taken.
func (e *Engine) assignSlots(now time.Time) {
	e.slotMu.Lock()
	defer e.slotMu.Unlock()
	var active, queued []slotTorrent
	for _, t := range e.client.Torrents() {
		hash := t.InfoHash().HexString()
		st := e.getState(hash)
		if st.paused || !st.prioritized || t.Info() == nil {
			continue
		}
		if wantedMissing(t) == 0 {
			if st.queued {
				e.setQueued(t, hash, false, now)
			}
			continue
		}
		c := slotTorrent{t: t, hash: hash, addedAt: st.addedAt}
		if st.queued {
			queued = append(queued, c)
			continue
		}
		var idle bool
		if c.since, idle = e.slotActivity(t, hash, now); !idle {
			active = append(active, c)
		}
	}
	slices.SortFunc(active, func(a, b slotTorrent) int {
		return cmp.Or(a.since.Compare(b.since), cmp.Compare(a.hash, b.hash))
	})
	slices.SortFunc(queued, func(a, b slotTorrent) int {
		return cmp.Or(a.addedAt.Compare(b.addedAt), cmp.Compare(a.hash, b.hash))
	})
	limit := e.downloadCap()
	for _, c := range active[min(limit, len(active)):] {
		e.setQueued(c.t, c.hash, true, now)
	}
	free := max(limit-len(active), 0)
	for _, c := range queued[:min(free, len(queued))] {
		e.setQueued(c.t, c.hash, false, now)
	}
}

// slotActivity notes what a started torrent has received and reports since
// when it has held its slot, and whether it has gone idle. One that receives
// data again after going idle holds a slot from now.
func (e *Engine) slotActivity(
	t *antorrent.Torrent, hash string, now time.Time,
) (since time.Time, idle bool) {
	stats := t.Stats()
	received := stats.BytesReadData.Int64()
	e.mu.Lock()
	defer e.mu.Unlock()
	st, ok := e.state[hash]
	if !ok {
		return now, true
	}
	wasIdle := now.Sub(st.slotActiveAt) > slotIdleAfter
	if received != st.slotReceived {
		st.slotReceived, st.slotActiveAt = received, now
		if wasIdle {
			st.slotSince = now
		}
	}
	return st.slotSince, now.Sub(st.slotActiveAt) > slotIdleAfter
}

// setQueued holds t's data download back, or starts it. slotMu must be held.
func (e *Engine) setQueued(
	t *antorrent.Torrent, hash string, queued bool, now time.Time,
) {
	e.mu.Lock()
	st, ok := e.state[hash]
	if ok {
		st.queued = queued
		st.slotSince, st.slotActiveAt = now, now
	}
	e.mu.Unlock()
	if !ok {
		return
	}
	if queued {
		t.DisallowDataDownload()
	} else {
		t.AllowDataDownload()
	}
}

// enqueue sends t to the queue when it has wanted data to fetch, and lets it
// go otherwise. A paused torrent is left alone. slotMu must be held.
func (e *Engine) enqueue(t *antorrent.Torrent, hash string) {
	if e.getState(hash).paused {
		return
	}
	wants := t.Info() != nil && wantedMissing(t) > 0
	e.setQueued(t, hash, wants, time.Now())
	if wants {
		e.kickSlots()
	}
}

// selectFiles applies a file selection. One that gives work to a torrent that
// had none sends it to the queue, held back before its files are asked for so
// that it cannot fetch anything first.
func (e *Engine) selectFiles(t *antorrent.Torrent, mode string, wanted []int) {
	e.slotMu.Lock()
	defer e.slotMu.Unlock()
	hash := t.InfoHash().HexString()
	idle := !e.getState(hash).queued && wantedMissing(t) == 0
	if idle {
		t.DisallowDataDownload()
	}
	e.prioritize(t, mode, wanted)
	if idle {
		e.enqueue(t, hash)
	}
}

// downloadCap is how many torrents may fetch data at once. As in torrentCap, a
// bare Engine{} gets the default.
func (e *Engine) downloadCap() int {
	return orDefault(e.maxActiveDownloads, defaultMaxActiveDownloads)
}
