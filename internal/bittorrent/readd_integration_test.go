package bittorrent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
	"github.com/datahearth/streamline/internal/testutil/nettest"
)

// announceTracker is an HTTP tracker that hands every caller one peer and
// keeps the event of each announce it was sent, in order.
type announceTracker struct {
	url   string
	peers []byte
	// stopped is closed to let the answers to `stopped` announces out. While
	// it is open the tracker is still answering a removal.
	stopped chan struct{}

	mu     sync.Mutex
	events []string
}

// trackerInterval is the half hour a real tracker asks for. A client that
// waits for its next regular announce is not back within any spec's timeout.
const trackerInterval = 1800

// newAnnounceTracker serves on a routable address of this host, since the
// engine refuses a tracker on loopback, and answers with the peer at
// 127.0.0.1:peerPort. The spec is skipped on a host with no such address.
func newAnnounceTracker(peerPort int) *announceTracker {
	GinkgoHelper()
	ip, err := nettest.AdvertiseIP()
	if errors.Is(err, nettest.ErrNoRoutableAddress) {
		Skip(
			"the engine only announces to a non-loopback address, and this host has none",
		)
	}
	Expect(err).NotTo(HaveOccurred())
	ln, err := net.Listen("tcp4", net.JoinHostPort(ip.String(), "0"))
	Expect(err).NotTo(HaveOccurred())

	//nolint:gosec // a listener's port fits uint16
	peers := binary.BigEndian.AppendUint16([]byte{127, 0, 0, 1}, uint16(peerPort))
	tr := &announceTracker{
		url:     "http://" + ln.Addr().String() + "/announce",
		peers:   peers,
		stopped: make(chan struct{}),
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(tr.announce),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		defer GinkgoRecover()
		Expect(srv.Serve(ln)).To(MatchError(http.ErrServerClosed))
	}()
	DeferCleanup(srv.Close)
	DeferCleanup(tr.release)
	return tr
}

// release lets every held `stopped` answer out, and those to come.
func (tr *announceTracker) release() {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	select {
	case <-tr.stopped:
	default:
		close(tr.stopped)
	}
}

func (tr *announceTracker) announce(w http.ResponseWriter, r *http.Request) {
	event := r.URL.Query().Get("event")
	tr.mu.Lock()
	tr.events = append(tr.events, event)
	tr.mu.Unlock()
	if event == "stopped" {
		select {
		case <-tr.stopped:
		case <-r.Context().Done():
			return
		}
	}
	body, err := bencode.Marshal(map[string]any{
		"interval": trackerInterval,
		"peers":    tr.peers,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func (tr *announceTracker) seen() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.events)
}

func (tr *announceTracker) count(event string) int {
	n := 0
	for _, e := range tr.seen() {
		if e == event {
			n++
		}
	}
	return n
}

// A grab right after a removal re-adds the info hash the client just dropped:
// a rejected hold searched again, a torrent removed by hand whose title goes
// back to wanted, a series deleted and added back. The tracker is the only
// place the peers come from, so the new torrent has to announce `started`
// like any other; left to the dropped torrent's announce schedule it asks
// nobody and sits at fetching (a magnet) or stalled (a .torrent) with no peer.
var _ = Describe(
	"Engine re-adding a removed torrent",
	Label("integration", "bittorrent"),
	func() {
		var (
			ctx     context.Context
			engine  *Engine
			dlDir   string
			tracker *announceTracker
			source  func(magnet bool) download.TorrentSource
		)

		BeforeEach(func() {
			ctx = context.Background()
			tmp := GinkgoT().TempDir()
			seedDir := filepath.Join(tmp, "seed")
			dlDir = filepath.Join(tmp, "dl")
			Expect(os.MkdirAll(seedDir, 0o755)).To(Succeed())
			Expect(os.MkdirAll(dlDir, 0o755)).To(Succeed())

			entClient := dbtest.SetupTestDB(ctx)
			DeferCleanup(entClient.Close)

			torrentBytes, seederPort := newSeeder(seedDir)
			tracker = newAnnounceTracker(seederPort)
			engine, _ = newEngine(ctx, dlDir, db.New(entClient))

			mi, err := metainfo.Load(bytes.NewReader(torrentBytes))
			Expect(err).NotTo(HaveOccurred())
			source = func(magnet bool) download.TorrentSource {
				GinkgoHelper()
				if magnet {
					return download.TorrentSource{
						Magnet: "magnet:?xt=urn:btih:" +
							mi.HashInfoBytes().HexString() +
							"&tr=" + url.QueryEscape(tracker.url),
					}
				}
				mi.Announce = tracker.url
				var buf bytes.Buffer
				Expect(mi.Write(&buf)).To(Succeed())
				return download.TorrentSource{Bytes: buf.Bytes()}
			}
		})

		seeding := func(hash string) {
			GinkgoHelper()
			Eventually(func() download.TorrentStatus {
				t, err := engine.GetTorrent(ctx, hash)
				Expect(err).NotTo(HaveOccurred())
				return t.Status
			}).WithTimeout(30 * time.Second).WithPolling(100 * time.Millisecond).
				Should(Equal(download.StatusSeeding))
		}

		// answered is whether the tracker has answered the removal's `stopped`
		// by the time the hash is added again. A slow tracker has not when a
		// feed scan grabs the title straight back.
		DescribeTable("announces to its tracker again and downloads",
			func(magnet, answered bool) {
				if answered {
					tracker.release()
				}
				src := source(magnet)
				hash, err := engine.AddTorrent(ctx, src)
				Expect(err).NotTo(HaveOccurred())
				seeding(hash)

				Expect(engine.RemoveTorrent(ctx, hash, true)).To(Succeed())
				payload := filepath.Join(dlDir, "payload.bin")
				Expect(payload).NotTo(BeAnExistingFile())
				// The removal's own announce, counted as the tracker receives
				// it: from here the client has an announce history for a hash
				// it no longer holds.
				Eventually(tracker.count).WithArguments("stopped").
					WithTimeout(10 * time.Second).Should(Equal(1))

				again, err := engine.AddTorrent(ctx, src)
				Expect(err).NotTo(HaveOccurred())
				Expect(again).To(Equal(hash))
				// One announce per tracker and hash runs at a time, so a
				// `started` behind an unanswered `stopped` waits for it.
				tracker.release()

				Eventually(tracker.count).WithArguments("started").
					WithTimeout(10*time.Second).
					Should(Equal(2), func() string {
						return fmt.Sprintf("announces seen: %q", tracker.seen())
					})
				seeding(hash)
				got, err := os.ReadFile(payload)
				Expect(err).NotTo(HaveOccurred())
				Expect(got).To(HaveLen(2 << 20))
			},
			Entry("from a magnet", true, true),
			Entry("from a .torrent", false, true),
			Entry("while the tracker is still answering the removal", true, false),
		)
	},
)
