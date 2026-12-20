package bittorrent

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	g "github.com/anacrolix/generics"
	antorrent "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.etcd.io/bbolt"

	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
	"github.com/datahearth/streamline/internal/testutil/nettest"
)

const seasonName = "Show.S01"

// newSeasonSeeder seeds a folder of episodes whose lengths are not multiples
// of pieceLen, so each one shares its last piece with the next. No byte of
// the content is zero.
func newSeasonSeeder(dir string, sizes []int, pieceLen int64) ([]byte, int) {
	GinkgoHelper()
	root := filepath.Join(dir, seasonName)
	Expect(os.MkdirAll(root, 0o755)).To(Succeed())
	for i, size := range sizes {
		content := make([]byte, size)
		_, err := rand.NewChaCha8([32]byte{byte(i + 1)}).Read(content)
		Expect(err).NotTo(HaveOccurred())
		for j := range content {
			content[j] |= 1
		}
		Expect(os.WriteFile(
			filepath.Join(root, episodeName(i)), content, 0o644,
		)).To(Succeed())
	}
	info := metainfo.Info{PieceLength: pieceLen}
	Expect(info.BuildFromFilePath(root)).To(Succeed())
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
	return buf.Bytes(), seeder.LocalPort()
}

func episodeName(i int) string {
	return fmt.Sprintf("Show.S01E%02d.mkv", i+1)
}

var _ = Describe("Engine storage", Label("integration", "bittorrent"), func() {
	It("keeps a finished file whose shared piece the completion store lost", func() {
		ctx := context.Background()
		tmp := GinkgoT().TempDir()
		seedDir := filepath.Join(tmp, "seed")
		dlDir := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(seedDir, 0o755)).To(Succeed())
		entClient := dbtest.SetupTestDB(ctx)
		DeferCleanup(entClient.Close)
		store := db.New(entClient)

		const pieceLen = 256 << 10
		first := 4*pieceLen + 4321
		tb, port := newSeasonSeeder(seedDir, []int{first, 4 * pieceLen}, pieceLen)
		engine, stop := newEngine(ctx, dlDir, store)
		hash, err := engine.AddTorrent(ctx, download.TorrentSource{Bytes: tb})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(store.DeleteTorrentSessionByHash(ctx, hash)).To(Succeed())
		})
		connectToSeeder(engine, hash, port)
		Eventually(func() float64 {
			t, terr := engine.torrent(hash)
			Expect(terr).NotTo(HaveOccurred())
			return verifiedShare(t)
		}).WithTimeout(60 * time.Second).WithPolling(10 * time.Millisecond).
			Should(BeNumerically("==", 1))
		stop()

		// What a process killed mid-season leaves behind: E01 promoted off its
		// .part name, E02 still downloading, and the completion of the piece
		// they share never written — anacrolix persists a piece's false at
		// once but buffers its true until a checkpoint.
		dl := filepath.Join(dlDir, seasonName)
		Expect(os.Rename(
			filepath.Join(dl, episodeName(1)),
			filepath.Join(dl, episodeName(1)+".part"),
		)).To(Succeed())
		Expect(
			os.Chmod(filepath.Join(dl, episodeName(1)+".part"), 0o644),
		).To(Succeed())
		mi, err := metainfo.Load(bytes.NewReader(tb))
		Expect(err).NotTo(HaveOccurred())
		info, err := mi.UnmarshalInfo()
		Expect(err).NotTo(HaveOccurred())
		pc, err := storage.NewBoltPieceCompletion(sessionDir(dlDir))
		Expect(err).NotTo(HaveOccurred())
		for p := first / pieceLen; p < info.NumPieces(); p++ {
			Expect(pc.Set(
				metainfo.PieceKey{InfoHash: mi.HashInfoBytes(), Index: p},
				g.Some(false),
			)).To(Succeed())
		}
		Expect(pc.Close()).To(Succeed())

		engine, _ = newEngine(ctx, dlDir, store)
		connectToSeeder(engine, hash, port)
		Eventually(func() float64 {
			t, terr := engine.torrent(hash)
			Expect(terr).NotTo(HaveOccurred())
			return verifiedShare(t)
		}).WithTimeout(60 * time.Second).WithPolling(10 * time.Millisecond).
			Should(BeNumerically("==", 1))

		for i := range 2 {
			want, err := os.ReadFile(
				filepath.Join(seedDir, seasonName, episodeName(i)),
			)
			Expect(err).NotTo(HaveOccurred())
			got, err := os.ReadFile(filepath.Join(dl, episodeName(i)))
			Expect(err).NotTo(HaveOccurred())
			Expect(bytes.Equal(got, want)).To(BeTrue(),
				"%s: %d of %d bytes are zero",
				episodeName(i), bytes.Count(got, []byte{0}), len(got))
		}
	})
})

var _ = Describe("settledCompletion", Label("unit", "bittorrent"), func() {
	It("saves new marks and commits nothing for marks the store holds", func() {
		dlDir := GinkgoT().TempDir()
		dir := sessionDir(dlDir)
		held := metainfo.PieceKey{Index: 1}
		fresh := metainfo.PieceKey{Index: 2}
		boot := func(marks ...metainfo.PieceKey) {
			GinkgoHelper()
			bolt, err := storage.NewBoltPieceCompletion(dir)
			Expect(err).NotTo(HaveOccurred())
			pc := settledCompletion{bolt}
			for _, k := range marks {
				Expect(pc.Set(k, g.Some(true))).To(Succeed())
			}
			Expect(pc.Close()).To(Succeed())
		}
		lastTx := func() int {
			GinkgoHelper()
			db, err := bbolt.Open(PieceCompletionPath(dlDir), 0o600, nil)
			Expect(err).NotTo(HaveOccurred())
			defer func() { Expect(db.Close()).To(Succeed()) }()
			tx, err := db.Begin(false)
			Expect(err).NotTo(HaveOccurred())
			defer func() { Expect(tx.Rollback()).To(Succeed()) }()
			return tx.ID()
		}

		boot(held)
		saved := lastTx()
		boot(held)
		Expect(lastTx()).To(Equal(saved))

		boot(held, fresh)
		bolt, err := storage.NewBoltPieceCompletion(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(bolt.Close)
		c, err := bolt.Get(fresh)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Ok && c.Complete).To(BeTrue())
	})
})

var _ = Describe("pruneCompletion", Label("unit", "bittorrent"), func() {
	It("forgets the pieces of torrents without a session", func() {
		dlDir := GinkgoT().TempDir()
		live := metainfo.PieceKey{InfoHash: metainfo.Hash{1}, Index: 3}
		gone := metainfo.PieceKey{InfoHash: metainfo.Hash{2}, Index: 3}
		bolt, err := storage.NewBoltPieceCompletion(sessionDir(dlDir))
		Expect(err).NotTo(HaveOccurred())
		Expect(bolt.Set(live, g.Some(true))).To(Succeed())
		Expect(bolt.Set(gone, g.Some(true))).To(Succeed())
		Expect(bolt.Close()).To(Succeed())

		Expect(pruneCompletion(
			PieceCompletionPath(dlDir),
			map[string]bool{live.InfoHash.HexString(): true},
		)).To(Succeed())

		bolt, err = storage.NewBoltPieceCompletion(sessionDir(dlDir))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(bolt.Close)
		c, err := bolt.Get(live)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Ok && c.Complete).To(BeTrue())
		c, err = bolt.Get(gone)
		Expect(err).NotTo(HaveOccurred())
		Expect(c.Ok).To(BeFalse())
	})
})

// checkpointRecorder is a completion store that records what it is asked to
// checkpoint.
type checkpointRecorder struct {
	mu     sync.Mutex
	marks  map[metainfo.PieceKey]g.Option[bool]
	chunks [][]metainfo.PieceKey
}

func (r *checkpointRecorder) Get(k metainfo.PieceKey) (storage.Completion, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.marks[k]
	return storage.Completion{Ok: ok && v.Ok, Complete: v.Value}, nil
}

func (r *checkpointRecorder) Set(k metainfo.PieceKey, c g.Option[bool]) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.marks[k] = c
	return nil
}

func (r *checkpointRecorder) Checkpoint(keys []metainfo.PieceKey) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.chunks = append(r.chunks, slices.Clone(keys))
	return nil
}

func (r *checkpointRecorder) Persistent() bool { return true }

func (r *checkpointRecorder) Close() error { return nil }

var _ = Describe("drainingStorage settling", Label("unit", "bittorrent"), func() {
	It(
		"saves the pieces of finished files, in order and in chunks, when a torrent opens",
		func() {
			const pieceLen = 16 << 10
			base := GinkgoT().TempDir()
			// a.bin ends inside piece settleChunk+1, which b.bin (absent) shares,
			// so pieces 0..settleChunk are finished and the rest are not.
			aLen := int64(settleChunk+1)*pieceLen + 100
			bLen := int64(2 * pieceLen)
			Expect(os.MkdirAll(filepath.Join(base, "Pack"), 0o750)).To(Succeed())
			f, err := os.Create(filepath.Join(base, "Pack", "a.bin"))
			Expect(err).NotTo(HaveOccurred())
			Expect(f.Truncate(aLen)).To(Succeed())
			Expect(f.Close()).To(Succeed())
			total := (aLen + bLen + pieceLen - 1) / pieceLen
			info := &metainfo.Info{
				Name:        "Pack",
				PieceLength: pieceLen,
				Pieces:      make([]byte, 20*total),
				Files: []metainfo.FileInfo{
					{Path: []string{"a.bin"}, Length: aLen},
					{Path: []string{"b.bin"}, Length: bLen},
				},
			}
			ih := metainfo.Hash{7}
			rec := &checkpointRecorder{marks: map[metainfo.PieceKey]g.Option[bool]{}}
			st, _ := newContentStorage(base, rec)

			_, err = st.OpenTorrent(context.Background(), info, ih)
			Expect(err).NotTo(HaveOccurred())
			st.settling.Wait()

			rec.mu.Lock()
			chunks := rec.chunks
			rec.mu.Unlock()
			Expect(chunks).To(HaveLen(2))
			Expect(chunks[0]).To(HaveLen(settleChunk))
			var got []int
			for _, c := range chunks {
				for _, k := range c {
					Expect(k.InfoHash).To(Equal(ih))
					got = append(got, k.Index)
				}
			}
			want := make([]int, settleChunk+1)
			for i := range want {
				want[i] = i
			}
			Expect(got).To(Equal(want))
			Expect(st.Close()).To(Succeed())
		},
	)

	It("writes nothing once the storage has closed", func() {
		rec := &checkpointRecorder{marks: map[metainfo.PieceKey]g.Option[bool]{}}
		st, _ := newContentStorage(GinkgoT().TempDir(), rec)
		Expect(st.Close()).To(Succeed())

		st.settling.Add(1)
		st.settleFinishedFiles(
			context.Background(),
			metainfo.Hash{7},
			[]metainfo.PieceKey{{Index: 0}},
		)

		Expect(rec.chunks).To(BeEmpty())
	})
})
