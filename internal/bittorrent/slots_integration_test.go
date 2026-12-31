package bittorrent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

var _ = Describe(
	"Engine download slots",
	Label("integration", "bittorrent"),
	func() {
		var (
			ctx   context.Context
			store db.Store
			dlDir string
		)

		BeforeEach(func() {
			ctx = context.Background()
			dlDir = GinkgoT().TempDir()
			entClient := dbtest.SetupTestDB(ctx)
			DeferCleanup(entClient.Close)
			store = db.New(entClient)
		})

		start := func(slots int) (*Engine, func()) {
			GinkgoHelper()
			return newEngineWith(ctx, store, map[string]any{
				"download_dir": dlDir, "max_active_downloads": slots,
			})
		}
		// add hands the engine a torrent nobody seeds.
		add := func(e *Engine, name string) string {
			GinkgoHelper()
			path := filepath.Join(GinkgoT().TempDir(), name)
			Expect(os.WriteFile(path, []byte(name), 0o644)).To(Succeed())
			info := metainfo.Info{PieceLength: 256 << 10}
			Expect(info.BuildFromFilePath(path)).To(Succeed())
			ib, err := bencode.Marshal(info)
			Expect(err).NotTo(HaveOccurred())
			var buf bytes.Buffer
			mi := metainfo.MetaInfo{InfoBytes: ib}
			Expect(mi.Write(&buf)).To(Succeed())
			hash, err := e.AddTorrent(
				ctx,
				download.TorrentSource{Bytes: buf.Bytes()},
			)
			Expect(err).NotTo(HaveOccurred())
			return hash
		}
		started := func(e *Engine, hash string) func() bool {
			return func() bool {
				GinkgoHelper()
				t, err := e.GetTorrent(ctx, hash)
				Expect(err).NotTo(HaveOccurred())
				return !t.Halted
			}
		}
		// staysQueued outlasts a pass, kicked here rather than waited for.
		staysQueued := func(e *Engine, hash string) {
			GinkgoHelper()
			Eventually(
				func() bool { return e.getState(hash).queued },
			).Should(BeTrue())
			e.kickSlots()
			Consistently(started(e, hash)).
				WithTimeout(300 * time.Millisecond).Should(BeFalse())
		}

		It("queues a torrent past the cap until one ahead of it is paused", func() {
			e, _ := start(2)
			first, second := add(e, "a.bin"), add(e, "b.bin")
			Eventually(started(e, first)).Should(BeTrue())
			Eventually(started(e, second)).Should(BeTrue())

			third := add(e, "c.bin")
			staysQueued(e, third)
			t, err := e.GetTorrent(ctx, third)
			Expect(err).NotTo(HaveOccurred())
			Expect(t.Status).To(Equal(download.StatusQueued))

			Expect(e.PauseTorrent(ctx, first)).To(Succeed())
			Eventually(
				started(e, third),
			).WithTimeout(10 * time.Second).
				Should(BeTrue())

			By("queueing the paused one when it is resumed")
			Expect(e.ResumeTorrent(ctx, first)).To(Succeed())
			staysQueued(e, first)
		})

		It(
			"fetches nothing while queued, and a seeding torrent holds no slot",
			func() {
				e, _ := start(1)
				blocker := add(e, "a.bin")
				Eventually(started(e, blocker)).Should(BeTrue())

				b, port := newSeeder(GinkgoT().TempDir())
				hash, err := e.AddTorrent(ctx, download.TorrentSource{Bytes: b})
				Expect(err).NotTo(HaveOccurred())
				staysQueued(e, hash)
				connectToSeeder(e, hash, port)
				done := func() int64 {
					GinkgoHelper()
					t, err := e.GetTorrent(ctx, hash)
					Expect(err).NotTo(HaveOccurred())
					return t.Done
				}
				Consistently(done).WithTimeout(time.Second).Should(BeZero())

				Expect(e.PauseTorrent(ctx, blocker)).To(Succeed())
				Eventually(func() download.TorrentStatus {
					t, err := e.GetTorrent(ctx, hash)
					Expect(err).NotTo(HaveOccurred())
					return t.Status
				}).WithTimeout(30 * time.Second).Should(Equal(download.StatusSeeding))

				Expect(e.ResumeTorrent(ctx, blocker)).To(Succeed())
				Eventually(
					started(e, blocker),
				).WithTimeout(10 * time.Second).
					Should(BeTrue())
			},
		)

		It("applies the cap again after a restart", func() {
			e, stop := start(1)
			first := add(e, "a.bin")
			Eventually(started(e, first)).Should(BeTrue())
			second := add(e, "b.bin")
			staysQueued(e, second)
			stop()

			e, _ = start(1)
			Eventually(func() int {
				n := 0
				for _, h := range []string{first, second} {
					if started(e, h)() {
						n++
					}
				}
				return n
			}).WithTimeout(10 * time.Second).Should(Equal(1))
			Consistently(func() bool {
				return started(e, first)() && started(e, second)()
			}).WithTimeout(300 * time.Millisecond).Should(BeFalse())
		})

		It("passes over a torrent that receives nothing until it wakes up", func() {
			e, _ := start(1)
			dead := add(e, "a.bin")
			Eventually(started(e, dead)).Should(BeTrue())
			next := add(e, "b.bin")
			staysQueued(e, next)

			e.setState(dead, func(st *torrentState) {
				st.slotActiveAt = time.Now().Add(-2 * slotIdleAfter)
			})
			e.kickSlots()
			Eventually(started(e, next)).Should(BeTrue())
			Expect(started(e, dead)()).To(BeTrue())

			By("queueing it when data comes back with the slot taken")
			e.setState(dead, func(st *torrentState) { st.slotReceived-- })
			e.kickSlots()
			staysQueued(e, dead)
			Expect(started(e, next)()).To(BeTrue())
		})
	},
)
