package music

import (
	"context"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/internal/metadata"
)

var _ = Describe("background work", Label("unit", "music"), func() {
	It(
		"cancels what it started, waits for it and starts nothing after stop",
		func() {
			b := &background{}
			var ended, late atomic.Bool
			b.start(context.Background(), func(ctx context.Context) {
				<-ctx.Done()
				ended.Store(true)
			})
			b.stop()
			Expect(ended.Load()).To(BeTrue())
			b.start(context.Background(), func(context.Context) { late.Store(true) })
			b.stop()
			Expect(late.Load()).To(BeFalse())
		},
	)
})

var _ = Describe("StopBackground", Label("unit", "integration", "music"), func() {
	var (
		e        *env
		entered  chan struct{}
		returned atomic.Bool
	)

	BeforeEach(func() {
		e = newEnv(true)
		entered = make(chan struct{})
		returned.Store(false)
	})

	// block answers a mock call by holding it until its context ends.
	block := func(ctx context.Context) error {
		close(entered)
		<-ctx.Done()
		returned.Store(true)
		return ctx.Err()
	}

	// stopsIt checks that StopBackground cancels the call block holds and
	// returns only once it has.
	stopsIt := func() {
		GinkgoHelper()
		Eventually(entered).Should(BeClosed())
		stopped := make(chan struct{})
		go func() {
			defer GinkgoRecover()
			e.svc.StopBackground()
			close(stopped)
		}()
		Eventually(stopped).Should(BeClosed())
		Expect(returned.Load()).To(BeTrue())
	}

	It("stops the hydration worker", func() {
		a, albums := e.seedArtist(
			"Nirvana",
			albumSeed{mbid: "rg-1", title: "Nevermind"},
		)
		e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
			RunAndReturn(func(
				ctx context.Context, _ string,
			) (*metadata.ReleaseGroupDetails, error) {
				return nil, block(ctx)
			}).Once()

		e.svc.enqueueHydration(a.ID, hydrateItem{albumID: albums[0].ID})

		stopsIt()
	})

	DescribeTable("stops the cover resolution",
		func(resolve func(ctx context.Context, albumIDs ...uint32)) {
			_, albums := e.seedArtist(
				"Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"},
			)
			e.posters.EXPECT().
				Fetch(mock.Anything, "albums", albums[0].ID, metadata.CoverArtURL("rg-1")).
				RunAndReturn(func(ctx context.Context, _ string, _ uint32, _ string) error {
					return block(ctx)
				}).
				Once()

			resolve(e.ctx, albums[0].ID)

			stopsIt()
		},
		Entry("of an add or an adoption", func(ctx context.Context, ids ...uint32) {
			e.svc.ResolveCoversInBackground(ctx, ids...)
		}),
		Entry("of a refresh", func(ctx context.Context, ids ...uint32) {
			e.svc.refreshCoversInBackground(ctx, ids...)
		}),
	)

	It("stops the artist overview and photo step", func() {
		a, err := e.store.CreateArtist(e.ctx, newArtistParams())
		Expect(err).NotTo(HaveOccurred())
		e.cacheArt(a.ID)
		e.overviews.EXPECT().Overviews(mock.Anything, "Q11649", mock.Anything).
			RunAndReturn(func(
				ctx context.Context, _ string, _ []string,
			) (map[string]metadata.Overview, error) {
				return nil, block(ctx)
			}).Once()

		e.svc.fillDetailsInBackground(e.ctx, a.ID, false)

		stopsIt()
	})
})
