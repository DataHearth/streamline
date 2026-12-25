package bittorrent

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	antorrent "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
	"github.com/datahearth/streamline/internal/testutil/nettest"
)

// newPackSeeder seeds a two-file torrent, pack/a.bin and pack/b.bin, each
// four whole pieces, so skipping one file leaves pieces no wanted file spans.
func newPackSeeder(dir string) ([]byte, int, *antorrent.Torrent) {
	GinkgoHelper()
	const fileSize, pieceLen = 1 << 20, 256 << 10
	pack := filepath.Join(dir, "pack")
	Expect(os.MkdirAll(pack, 0o755)).To(Succeed())
	for n, name := range []string{"a.bin", "b.bin"} {
		content := make([]byte, fileSize)
		for i := range content {
			content[i] = byte((i + n*7) % 251)
		}
		Expect(os.WriteFile(filepath.Join(pack, name), content, 0o644)).
			To(Succeed())
	}
	info := metainfo.Info{PieceLength: pieceLen}
	Expect(info.BuildFromFilePath(pack)).To(Succeed())
	ib, err := bencode.Marshal(info)
	Expect(err).NotTo(HaveOccurred())
	mi := metainfo.MetaInfo{InfoBytes: ib}
	var buf bytes.Buffer
	Expect(mi.Write(&buf)).To(Succeed())

	cc := antorrent.NewDefaultClientConfig()
	cc.DataDir = dir
	cc.Seed = true
	cc.NoDHT = true
	cc.DisableTrackers = true
	cc.DisablePEX = true
	cc.NoDefaultPortForwarding = true
	cc.ListenPort = 0
	cc.DisableIPv6 = !nettest.IPv6()
	cc.Slogger = engineSlogger()
	seeder, err := antorrent.NewClient(cc)
	Expect(err).NotTo(HaveOccurred())
	var st *antorrent.Torrent
	DeferCleanup(func() { closeSeeder(seeder, st) })
	st, err = seeder.AddTorrent(&mi)
	Expect(err).NotTo(HaveOccurred())
	<-st.GotInfo()
	return buf.Bytes(), seeder.LocalPort(), st
}

var _ = Describe("Redundant seeders", Label("integration", "bittorrent"), func() {
	var (
		ctx          context.Context
		store        db.Store
		dlDir        string
		seedDir      string
		sweepEvery   time.Duration
		engine       *Engine
		torrentBytes []byte
		seederPort   int
		seeder       *antorrent.Torrent
	)

	activePeers := func(hash string) int {
		t, err := engine.torrent(hash)
		Expect(err).NotTo(HaveOccurred())
		return t.Stats().ActivePeers
	}
	status := func(hash string) download.TorrentStatus {
		t, err := engine.GetTorrent(ctx, hash)
		Expect(err).NotTo(HaveOccurred())
		return t.Status
	}
	// addSkipping adds the pack wanting only its first file and downloads
	// that from the seeder.
	addSkipping := func() string {
		GinkgoHelper()
		hash, err := engine.AddTorrent(ctx, download.TorrentSource{
			Bytes: torrentBytes, WantedFiles: []int{0},
		})
		Expect(err).NotTo(HaveOccurred())
		connectToSeeder(engine, hash, seederPort)
		Eventually(status).WithArguments(hash).
			WithTimeout(60 * time.Second).WithPolling(100 * time.Millisecond).
			Should(Equal(download.StatusSeeding))
		return hash
	}

	BeforeEach(func() {
		ctx = context.Background()
		tmp := GinkgoT().TempDir()
		seedDir = filepath.Join(tmp, "seed")
		dlDir = filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(seedDir, 0o755)).To(Succeed())
		Expect(os.MkdirAll(dlDir, 0o755)).To(Succeed())

		entClient := dbtest.SetupTestDB(ctx)
		DeferCleanup(entClient.Close)
		store = db.New(entClient)

		// The engine's own ticker must not race the passes most of these specs
		// run by hand.
		sweepEvery = time.Hour
		torrentBytes, seederPort, seeder = newPackSeeder(seedDir)
	})

	JustBeforeEach(func() {
		// Restored after the engine is closed: cleanups run last in, first
		// out, and the engine reads the interval once, as it starts.
		interval := seederSweepInterval
		seederSweepInterval = sweepEvery
		DeferCleanup(func() { seederSweepInterval = interval })
		engine, _ = newEngine(ctx, dlDir, store)
	})

	Context("on the engine's own schedule", func() {
		BeforeEach(func() { sweepEvery = 50 * time.Millisecond })

		It("closes the seeder without being asked", func() {
			hash := addSkipping()
			Eventually(activePeers).WithArguments(hash).
				WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).
				Should(BeZero())
		})
	})

	It("closes a seeder once every wanted file is held, skipped files or not",
		func() {
			hash := addSkipping()

			// anacrolix's own mutually-complete drop needs every piece, and
			// the skipped file's are missing: the seeder stays connected.
			Consistently(activePeers).WithArguments(hash).
				WithTimeout(time.Second).WithPolling(100 * time.Millisecond).
				Should(Equal(1))

			Expect(engine.dropSeedersOnce(ctx)).To(Equal(1))
			Eventually(activePeers).WithArguments(hash).
				WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).
				Should(BeZero())
		})

	It("keeps a seeder while a wanted file is incomplete", func() {
		hash := addSkipping()
		Expect(engine.dropSeedersOnce(ctx)).To(Equal(1))
		Eventually(activePeers).WithArguments(hash).
			WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).
			Should(BeZero())

		// The skipped file is wanted again: the torrent is a download once
		// more, a pass leaves its peers alone, and the seeder it reconnects to
		// stays until the file is in. The closed seeder is forgotten first, so
		// it comes back only when this spec dials it, after the pass.
		engine.takeClosedSeeders(hash)
		Expect(engine.SetWantedFiles(ctx, hash, []int{0, 1})).To(Succeed())
		t, err := engine.torrent(hash)
		Expect(err).NotTo(HaveOccurred())
		Expect(holdsWantedData(t)).To(BeFalse())
		Expect(engine.dropSeedersOnce(ctx)).To(BeZero())

		connectToSeeder(engine, hash, seederPort)
		Eventually(func() int64 { return t.BytesMissing() }).
			WithTimeout(60 * time.Second).WithPolling(100 * time.Millisecond).
			Should(BeZero())
		Eventually(status).WithArguments(hash).
			WithTimeout(60 * time.Second).WithPolling(100 * time.Millisecond).
			Should(Equal(download.StatusSeeding))
	})

	It("dials the seeders it closed again once a widened selection wants data",
		func() {
			hash := addSkipping()
			Expect(engine.dropSeedersOnce(ctx)).To(Equal(1))
			Eventually(activePeers).WithArguments(hash).
				WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).
				Should(BeZero())

			// No tracker, DHT or PEX here: the closed seeder is the only peer
			// the torrent can learn of, so the data comes only if it is dialed
			// again.
			Expect(engine.SetWantedFiles(ctx, hash, []int{0, 1})).To(Succeed())
			t, err := engine.torrent(hash)
			Expect(err).NotTo(HaveOccurred())
			Eventually(func() int64 { return t.BytesMissing() }).
				WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).
				Should(BeZero())
		})

	It("dials a seeder that had dialed in back on the port it listens on",
		func() {
			hash, err := engine.AddTorrent(ctx, download.TorrentSource{
				Bytes: torrentBytes, WantedFiles: []int{0},
			})
			Expect(err).NotTo(HaveOccurred())
			t, err := engine.torrent(hash)
			Expect(err).NotTo(HaveOccurred())
			Eventually(pieceCheckSettled).WithArguments(t).
				WithTimeout(30 * time.Second).WithPolling(2 * time.Millisecond).
				Should(BeTrue())
			seeder.AddPeers([]antorrent.PeerInfo{{
				Addr: &net.TCPAddr{
					IP: net.IPv4(127, 0, 0, 1), Port: engine.client.LocalPort(),
				},
			}})
			Eventually(status).WithArguments(hash).
				WithTimeout(60 * time.Second).WithPolling(100 * time.Millisecond).
				Should(Equal(download.StatusSeeding))
			conns := t.PeerConns()
			Expect(conns).To(HaveLen(1))
			Expect(conns[0].Discovery).
				To(Equal(antorrent.PeerSource(antorrent.PeerSourceIncoming)))

			Expect(engine.dropSeedersOnce(ctx)).To(Equal(1))
			Eventually(activePeers).WithArguments(hash).
				WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).
				Should(BeZero())

			// The connection came from the seeder's ephemeral port: only the
			// listen port its handshake named reaches it.
			Expect(engine.SetWantedFiles(ctx, hash, []int{0, 1})).To(Succeed())
			Eventually(func() int64 { return t.BytesMissing() }).
				WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).
				Should(BeZero())
		})

	It("reports a download and a widened selection finishing as they finish",
		func() {
			completed := make(chan string, 4)
			engine.OnCompleted(func(hash string) { completed <- hash })

			hash := addSkipping()
			Eventually(completed).WithTimeout(10 * time.Second).
				Should(Receive(Equal(hash)))

			Expect(engine.SetWantedFiles(ctx, hash, []int{0, 1})).To(Succeed())
			Eventually(completed).WithTimeout(10 * time.Second).
				Should(Receive(Equal(hash)))
			t, err := engine.torrent(hash)
			Expect(err).NotTo(HaveOccurred())
			Expect(t.BytesMissing()).To(BeZero())
			Consistently(completed).WithTimeout(500 * time.Millisecond).
				ShouldNot(Receive())
		})

	It("tells when a magnet held for its file selection learns its files",
		func() {
			known := make(chan string, 4)
			engine.OnFilesKnown(func(hash string) { known <- hash })
			mi, err := metainfo.Load(bytes.NewReader(torrentBytes))
			Expect(err).NotTo(HaveOccurred())

			hash, err := engine.AddTorrent(ctx, download.TorrentSource{
				Magnet:    "magnet:?xt=urn:btih:" + mi.HashInfoBytes().HexString(),
				Selective: true,
			})
			Expect(err).NotTo(HaveOccurred())
			Consistently(known).WithTimeout(200 * time.Millisecond).
				ShouldNot(Receive())
			connectToSeeder(engine, hash, seederPort)

			Eventually(known).WithTimeout(30 * time.Second).
				Should(Receive(Equal(hash)))
		})

	It("says nothing when a magnet taken whole learns its files", func() {
		known := make(chan string, 4)
		engine.OnFilesKnown(func(hash string) { known <- hash })
		mi, err := metainfo.Load(bytes.NewReader(torrentBytes))
		Expect(err).NotTo(HaveOccurred())

		hash, err := engine.AddTorrent(ctx, download.TorrentSource{
			Magnet: "magnet:?xt=urn:btih:" + mi.HashInfoBytes().HexString(),
		})
		Expect(err).NotTo(HaveOccurred())
		connectToSeeder(engine, hash, seederPort)
		t, err := engine.torrent(hash)
		Expect(err).NotTo(HaveOccurred())
		Eventually(t.GotInfo()).WithTimeout(30 * time.Second).Should(BeClosed())

		Consistently(known).WithTimeout(300 * time.Millisecond).
			ShouldNot(Receive())
	})

	It("reports a torrent that finished while paused once it is resumed",
		func() {
			// The pack's files sit finished on disk, so the torrent completes
			// as soon as its metadata arrives, which is after the pause.
			pack := filepath.Join(dlDir, "pack")
			Expect(os.MkdirAll(pack, 0o755)).To(Succeed())
			for _, name := range []string{"a.bin", "b.bin"} {
				data, err := os.ReadFile(filepath.Join(seedDir, "pack", name))
				Expect(err).NotTo(HaveOccurred())
				Expect(os.WriteFile(filepath.Join(pack, name), data, 0o644)).
					To(Succeed())
			}
			completed := make(chan string, 4)
			engine.OnCompleted(func(hash string) { completed <- hash })

			mi, err := metainfo.Load(bytes.NewReader(torrentBytes))
			Expect(err).NotTo(HaveOccurred())
			hash, err := engine.AddTorrent(ctx, download.TorrentSource{
				Magnet: "magnet:?xt=urn:btih:" + mi.HashInfoBytes().HexString(),
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(engine.PauseTorrent(ctx, hash)).To(Succeed())
			connectToSeeder(engine, hash, seederPort)
			t, err := engine.torrent(hash)
			Expect(err).NotTo(HaveOccurred())
			Eventually(t.GotInfo()).WithTimeout(30 * time.Second).Should(BeClosed())
			Eventually(func() bool { return wantedVerified(t) }).
				WithTimeout(10 * time.Second).WithPolling(50 * time.Millisecond).
				Should(BeTrue())
			Expect(status(hash)).To(Equal(download.StatusPaused))
			Consistently(completed).WithTimeout(300 * time.Millisecond).
				ShouldNot(Receive())

			Expect(engine.ResumeTorrent(ctx, hash)).To(Succeed())
			Eventually(completed).WithTimeout(2 * time.Second).
				Should(Receive(Equal(hash)))
		})

	It("leaves a selective grab still waiting for its keep-set alone", func() {
		mi, err := metainfo.Load(bytes.NewReader(torrentBytes))
		Expect(err).NotTo(HaveOccurred())
		hash, err := engine.AddTorrent(ctx, download.TorrentSource{
			Magnet:    "magnet:?xt=urn:btih:" + mi.HashInfoBytes().HexString(),
			Selective: true,
		})
		Expect(err).NotTo(HaveOccurred())
		connectToSeeder(engine, hash, seederPort)
		t, err := engine.torrent(hash)
		Expect(err).NotTo(HaveOccurred())
		Eventually(t.GotInfo()).WithTimeout(30 * time.Second).Should(BeClosed())
		Eventually(activePeers).WithArguments(hash).
			WithTimeout(30 * time.Second).WithPolling(50 * time.Millisecond).
			Should(Equal(1))

		Expect(engine.dropSeedersOnce(ctx)).To(BeZero())
		Expect(activePeers(hash)).To(Equal(1))
	})
})

var _ = Describe("redialInfo", Label("unit", "bittorrent"), func() {
	remote := netip.MustParseAddrPort("10.0.0.2:51234")

	It("dials a peer it dialed on the address it dialed", func() {
		pc := &antorrent.PeerConn{
			RemoteAddr: remote,
			Discovery:  antorrent.PeerSourceTracker,
		}
		pi, ok := redialInfo(pc)
		Expect(ok).To(BeTrue())
		Expect(pi.Addr.String()).To(Equal("10.0.0.2:51234"))
	})

	It("dials a peer that dialed in on the listen port it announced", func() {
		pc := &antorrent.PeerConn{
			RemoteAddr: remote,
			Discovery:  antorrent.PeerSourceIncoming,
		}
		pc.PeerListenPort = 6881
		pi, ok := redialInfo(pc)
		Expect(ok).To(BeTrue())
		Expect(pi.Addr.String()).To(Equal("10.0.0.2:6881"))
	})

	It("forgets a peer that dialed in without a listen port", func() {
		pc := &antorrent.PeerConn{
			RemoteAddr: remote,
			Discovery:  antorrent.PeerSourceIncoming,
		}
		_, ok := redialInfo(pc)
		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("nextLook", Label("unit", "bittorrent"), func() {
	It("ends the watch once the subscription is closed, mid-burst too", func() {
		values := make(chan int, 2)
		values <- 1
		values <- 2
		close(values)
		done := make(chan bool, 1)
		go func() { done <- nextLook(values, nil, nil, nil) }()
		Eventually(done).WithTimeout(time.Second).Should(Receive(BeFalse()))
	})

	It("reads a whole burst as one look", func() {
		values := make(chan int, 3)
		values <- 1
		values <- 2
		values <- 3
		Expect(nextLook(values, nil, nil, nil)).To(BeTrue())
		Expect(values).To(BeEmpty())
	})

	It("looks again when woken, and ends when the torrent closes", func() {
		wake := make(chan struct{}, 1)
		wake <- struct{}{}
		Expect(nextLook(make(chan int), wake, nil, nil)).To(BeTrue())
		closed := make(chan struct{})
		close(closed)
		Expect(nextLook(make(chan int), nil, closed, nil)).To(BeFalse())
	})
})
