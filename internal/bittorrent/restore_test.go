package bittorrent

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
)

var _ = Describe(
	"the torrent list while boot restores",
	Label("unit", "bittorrent"),
	func() {
		const (
			older = "1111111111111111111111111111111111111111"
			newer = "2222222222222222222222222222222222222222"
		)
		added := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
		completed := added.Add(time.Hour)

		var (
			store    *dbmocks.MockStore
			e        *Engine
			sessions []*ent.TorrentSession
		)

		BeforeEach(func() {
			store = dbmocks.NewMockStore(GinkgoT())
			e = &Engine{
				client:      newTestClient(GinkgoT().TempDir()),
				store:       store,
				downloadDir: "/downloads",
				state:       map[string]*torrentState{},
				refusals:    map[string]string{},
				restoring:   make(chan struct{}),
				stop:        make(chan struct{}),
			}
			// Neither source parses, so the restore settles each row without the
			// client: all it does is ask the store to drop the row, which is
			// where the specs hold it.
			sessions = []*ent.TorrentSession{
				{
					InfoHash: newer, SourceMagnet: "not a magnet",
					CreateTime: added.Add(time.Minute),
				},
				{
					InfoHash: older, Name: "Omens", SourceMagnet: "not a magnet",
					CreateTime: added, CompletedAt: &completed, Uploaded: 4096,
					SeedStopped: true,
				},
			}
			e.restored.begin(sessions)
		})

		It("answers from the session rows without waiting on the restore", func() {
			held := make(chan struct{})
			reached := make(chan struct{})
			store.EXPECT().DeleteTorrentSessionByHash(mock.Anything, newer).
				RunAndReturn(func(context.Context, string) error {
					close(reached)
					<-held
					return nil
				}).Once()
			store.EXPECT().DeleteTorrentSessionByHash(mock.Anything, older).
				Return(nil).Once()
			store.EXPECT().
				DownloadRecordsByHash(mock.Anything, []string{newer, older}).
				Return(map[string]db.TorrentRecord{
					older: {Title: "Lamb Of God - Omens", AlbumID: 7},
				}, nil)

			restored := make(chan bool, 1)
			go func() {
				defer GinkgoRecover()
				restored <- e.restore(context.Background(), sessions)
			}()
			Eventually(reached).Should(BeClosed())

			progress, ok := e.RestoreProgress()
			Expect(ok).To(BeTrue())
			Expect(progress).To(Equal(RestoreProgress{Done: 0, Total: 2}))

			answered := make(chan []TorrentView, 1)
			go func() {
				defer GinkgoRecover()
				answered <- e.ListViews(context.Background())
			}()
			var views []TorrentView
			Eventually(answered).Should(Receive(&views))
			Expect(views).To(HaveLen(2))
			Expect(views[0]).To(Equal(TorrentView{
				Hash:           older,
				Name:           "Omens",
				Status:         StatusRestoring,
				Progress:       1,
				Uploaded:       4096,
				SavePath:       "/downloads",
				AddedAt:        added,
				SeedingStopped: true,
				Tracked:        true,
				ReleaseTitle:   "Lamb Of God - Omens",
				Record: db.TorrentRecord{
					Title:   "Lamb Of God - Omens",
					AlbumID: 7,
				},
			}))
			// A magnet that never resolved has no name to show.
			Expect(views[1].Name).To(Equal(newer))
			Expect(views[1].Status).To(Equal(StatusRestoring))
			Expect(views[1].Progress).To(BeZero())
			Expect(views[1].Tracked).To(BeFalse())

			close(held)
			Eventually(restored).Should(Receive(BeTrue()))
			progress, ok = e.RestoreProgress()
			Expect(ok).To(BeTrue())
			Expect(progress).To(Equal(RestoreProgress{Done: 2, Total: 2}))
		})

		It("lists what the client holds once the restore has ended", func() {
			store.EXPECT().DownloadRecordsByHash(mock.Anything, []string{}).
				Return(map[string]db.TorrentRecord{}, nil).Once()

			e.finishRestore()

			_, ok := e.RestoreProgress()
			Expect(ok).To(BeFalse())
			Expect(e.ListViews(context.Background())).To(BeEmpty())
		})

		It("reports no restore on an engine that had nothing to wait for", func() {
			e.restoring = nil
			_, ok := e.RestoreProgress()
			Expect(ok).To(BeFalse())
		})
	},
)
