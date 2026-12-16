package book

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/mailer"
	mailmocks "github.com/datahearth/streamline/internal/mailer/mocks"
	"github.com/datahearth/streamline/internal/metadata"
)

var _ = Describe("StopBackground", Label("unit", "integration", "books"), func() {
	var (
		f        *fixture
		entered  chan struct{}
		release  chan struct{}
		freed    sync.Once
		returned atomic.Bool
	)

	BeforeEach(func() {
		f = newFixture()
		entered = make(chan struct{})
		release = make(chan struct{})
		freed = sync.Once{}
		returned.Store(false)
	})

	free := func() { freed.Do(func() { close(release) }) }

	// Frees a call a failed spec left held, before the suite-level AfterEach
	// waits for it.
	AfterEach(free)

	// block answers a call by holding it until its context ends and the spec
	// frees it.
	block := func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		<-release
		returned.Store(true)
		return ctx.Err()
	}

	// stopsIt checks that StopBackground cancels the call block holds and
	// returns only once that call has.
	stopsIt := func() {
		GinkgoHelper()
		Eventually(entered).Should(BeClosed())
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			defer GinkgoRecover()
			f.svc.StopBackground()
		}()
		Consistently(stopped, 50*time.Millisecond).ShouldNot(BeClosed())
		free()
		Eventually(stopped).Should(BeClosed())
		Expect(returned.Load()).To(BeTrue())
	}

	It("stops the cover and author photo fetch", func() {
		f.posters.hold = block

		f.svc.fetchArtInBackground(
			f.ctx,
			artJob{bookID: 1, cover: "https://img/b1.jpg"},
		)

		stopsIt()
	})

	It("stops the series hydration worker", func() {
		_, _, err := f.store.CreateSeries(f.ctx, dbSeriesWithStubs())
		Expect(err).NotTo(HaveOccurred())
		f.meta.EXPECT().GetBooksFresh(anyCtx, ids(1001, 1002)).
			RunAndReturn(func(
				ctx context.Context, _ []uint32,
			) ([]*metadata.BookRecord, error) {
				return nil, block(ctx)
			}).Once()

		f.svc.HydrateSeriesInBackground(f.ctx)

		stopsIt()
		Expect(f.svc.hydrating.Load()).To(BeFalse())
	})

	It("is not left hydrating when hydration is asked for after the stop", func() {
		_, _, err := f.store.CreateSeries(f.ctx, dbSeriesWithStubs())
		Expect(err).NotTo(HaveOccurred())
		f.svc.StopBackground()

		f.svc.HydrateSeriesInBackground(f.ctx)

		Expect(f.svc.hydrating.Load()).To(BeFalse())
	})

	It("stops search now of a book", func() {
		b := f.addBook(1, "Elantris", "both")
		f.idx.EXPECT().
			SearchBook(anyCtx, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(
				ctx context.Context, _, _ string, _ uint16, _ mediafile.BookKind,
			) ([]indexer.SearchResult, error) {
				return nil, block(ctx)
			}).Once()

		queued, err := f.svc.SearchNowBook(f.ctx, b.ID, "ebook")
		Expect(err).NotTo(HaveOccurred())
		Expect(queued).To(Equal(uint32(1)))

		stopsIt()
	})

	It("stops search now of a series", func() {
		f.meta.EXPECT().GetSeries(anyCtx, uint32(50)).
			Return(seriesRecord("One Piece", 1), nil).Once()
		f.meta.EXPECT().GetBooks(anyCtx, ids(1001)).
			Return([]*metadata.BookRecord{volumeRec(1001)}, nil).Once()
		s, err := f.svc.AddSeries(
			f.ctx,
			AddSeriesParams{HardcoverID: 50, QualityProfile: "comics"},
		)
		Expect(err).NotTo(HaveOccurred())
		f.idx.EXPECT().
			SearchBook(anyCtx, mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			RunAndReturn(func(
				ctx context.Context, _, _ string, _ uint16, _ mediafile.BookKind,
			) ([]indexer.SearchResult, error) {
				return nil, block(ctx)
			}).Once()

		queued, err := f.svc.SearchNowSeries(f.ctx, s.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(queued).To(Equal(uint32(1)))

		stopsIt()
	})

	It("stops the emails of a series send", func() {
		sender := mailmocks.NewMockSender(GinkgoT())
		f.svc.mail = sender
		userID := f.client.User.Create().
			SetEmail("reader@example.com").
			SetDeviceEmail("me@kindle.com").
			SaveX(f.ctx).ID
		now, pos := time.Now(), 1.0
		s, _, err := f.store.CreateSeries(f.ctx, db.CreateSeriesParams{
			HardcoverID: 50, Title: "One Piece", Kind: "manga",
			Monitor: "none", RefreshedAt: now,
			Volumes: []db.BookSeed{{
				HardcoverID: 1001, Title: "Vol 1", Kind: "manga",
				SeriesPosition: &pos, RefreshedAt: &now,
			}},
		})
		Expect(err).NotTo(HaveOccurred())
		f.client.MediaFile.Create().
			SetPath(writeFile(f.dir, "v1.epub", 10)).SetSize(10).
			SetQuality("EPUB").SetFormat("x").
			SetBookID(f.reloadSeries(s.ID).Edges.Volumes[0].ID).
			SetBookKind(mediafile.BookKindEbook).SaveX(f.ctx)
		sender.EXPECT().
			Send(mock.Anything, "me@kindle.com", mock.Anything, mock.Anything).
			RunAndReturn(func(
				ctx context.Context, _, _ string, _ []mailer.Attachment,
			) error {
				return block(ctx)
			}).Once()

		plan, err := f.svc.SendSeries(f.ctx, userID, s.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Emails).To(Equal(1))

		stopsIt()
	})
})
