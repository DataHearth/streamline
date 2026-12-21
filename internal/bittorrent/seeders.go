package bittorrent

import (
	"context"
	"log/slog"
	"math"
	"net/netip"
	"slices"
	"time"

	antorrent "github.com/anacrolix/torrent"

	"github.com/datahearth/streamline/internal/observability"
)

// seederSweepInterval is how often the engine closes connections to seeders
// it has no use for. A var so the specs can stretch it past their own length
// and drive the sweep by hand.
var seederSweepInterval = 10 * time.Second

// dropRedundantSeeders runs dropSeedersOnce every seederSweepInterval.
//
// anacrolix drops a mutually complete peer by itself
// (ClientConfig.DropMutuallyCompletePeers), but only on a torrent holding
// every piece. One with skipped files never does — under
// download.selective_files that is most season packs — and it announces as a
// leecher for as long as it lives, so trackers keep handing it seeders and
// handing it to them. Each such connection can move no byte either way and
// holds one of the EstablishedConnsPerTorrent places a leecher could take.
// This is libtorrent's close_redundant_connections for a finished torrent.
func (e *Engine) dropRedundantSeeders() {
	tick := time.NewTicker(seederSweepInterval)
	defer tick.Stop()
	for {
		select {
		case <-e.stop:
			return
		case <-tick.C:
		}
		func() {
			ctx := context.Background()
			defer observability.RecoverPanic(ctx, "drop redundant seeders", nil)
			e.dropSeedersOnce(ctx)
		}()
	}
}

// dropSeedersOnce closes every connection to a peer holding all pieces, on
// each torrent that holds every piece of its wanted files, and returns how
// many it closed. Leechers stay: seeding goes on.
//
// A torrent that wants data again — a file re-enabled, a selection widened —
// fails holdsWantedData from the next pass on, but anacrolix has no peer left
// to ask: it takes a peer out of its pool when it dials or accepts it and puts
// none back on close, and it announces again only on the tracker's interval,
// a minute at least. So each closed seeder's dial address is kept on the
// torrent's state for SetWantedFiles to hand back (takeClosedSeeders).
func (e *Engine) dropSeedersOnce(ctx context.Context) int {
	var dropped int
	for _, t := range e.client.Torrents() {
		if !holdsWantedData(t) {
			continue
		}
		n := t.NumPieces()
		if n <= 0 {
			continue
		}
		pieces := uint64(n)
		var closed []antorrent.PeerInfo
		for _, pc := range t.PeerConns() {
			if pc.PeerPieces().GetCardinality() < pieces {
				continue
			}
			if err := pc.Close(); err != nil {
				slog.DebugContext(ctx, "closing a redundant seeder failed",
					"info_hash", t.InfoHash().HexString(), "error", err)
				continue
			}
			dropped++
			if pi, ok := redialInfo(pc); ok {
				closed = append(closed, pi)
			}
		}
		e.rememberSeeders(t.InfoHash().HexString(), closed)
	}
	if dropped > 0 {
		seederDrops.Add(ctx, int64(dropped))
	}
	return dropped
}

// holdsWantedData reports whether the torrent has every piece of its wanted
// files hash-verified, so a seeder has nothing left to give it. A torrent with
// no wanted file at all — a selective grab still waiting for its keep-set —
// is about to want data, not done with it.
func holdsWantedData(t *antorrent.Torrent) bool {
	if t.Info() == nil {
		return false
	}
	return wantedBytes(t) > 0 && wantedVerified(t)
}

// maxClosedSeeders bounds what a torrent remembers of the seeders it closed;
// the newest are kept.
const maxClosedSeeders = 50

// redialInfo is the address a closed peer can be dialed back on. A peer that
// dialed in came from an ephemeral port: it is dialable only on the listen
// port its extended handshake named, and not at all without one.
func redialInfo(pc *antorrent.PeerConn) (antorrent.PeerInfo, bool) {
	pi := antorrent.PeerInfo{Addr: pc.RemoteAddr, Source: pc.Discovery}
	if pc.Discovery != antorrent.PeerSourceIncoming {
		return pi, true
	}
	if pc.PeerListenPort <= 0 || pc.PeerListenPort > math.MaxUint16 {
		return antorrent.PeerInfo{}, false
	}
	ap, err := netip.ParseAddrPort(pc.RemoteAddr.String())
	if err != nil {
		return antorrent.PeerInfo{}, false
	}
	pi.Addr = netip.AddrPortFrom(ap.Addr(), uint16(pc.PeerListenPort))
	pi.Source = antorrent.PeerSourceDirect
	return pi, true
}

func (e *Engine) rememberSeeders(hash string, closed []antorrent.PeerInfo) {
	if len(closed) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	st, ok := e.state[hash]
	if !ok {
		return
	}
	merged := slices.DeleteFunc(st.closedSeeders, func(old antorrent.PeerInfo) bool {
		return slices.ContainsFunc(closed, func(p antorrent.PeerInfo) bool {
			return p.Addr.String() == old.Addr.String()
		})
	})
	merged = append(merged, closed...)
	if len(merged) > maxClosedSeeders {
		merged = merged[len(merged)-maxClosedSeeders:]
	}
	st.closedSeeders = merged
}

func (e *Engine) takeClosedSeeders(hash string) []antorrent.PeerInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, ok := e.state[hash]
	if !ok {
		return nil
	}
	peers := st.closedSeeders
	st.closedSeeders = nil
	return peers
}
