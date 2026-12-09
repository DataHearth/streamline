package music

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/metadata"
)

var _ = Describe("background work", Label("unit", "music"), func() {
	It(
		"cancels what it started, waits for it and starts nothing after stop",
		func() {
			b := &background{}
			var ended, late atomic.Bool
			release := make(chan struct{})
			b.start(context.Background(), func(ctx context.Context) {
				<-ctx.Done()
				<-release
				ended.Store(true)
			})
			stopped := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				b.stop()
				close(stopped)
			}()
			Consistently(stopped, 50*time.Millisecond).ShouldNot(BeClosed())
			close(release)
			Eventually(stopped).Should(BeClosed())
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
		release  chan struct{}
		freed    sync.Once
		returned atomic.Bool
	)

	BeforeEach(func() {
		e = newEnv(true)
		entered = make(chan struct{})
		release = make(chan struct{})
		freed = sync.Once{}
		returned.Store(false)
	})

	free := func() { freed.Do(func() { close(release) }) }

	// Frees a call a failed spec left held, before the suite-level AfterEach
	// waits for it.
	AfterEach(free)

	// block answers a mock call by holding it until its context ends and the
	// spec frees it.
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
			defer GinkgoRecover()
			e.svc.StopBackground()
			close(stopped)
		}()
		Consistently(stopped, 50*time.Millisecond).ShouldNot(BeClosed())
		free()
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

	It("stops the album tag write", func() {
		root := GinkgoT().TempDir()
		e.setConfig(map[string]any{"library": map[string]any{
			"music_path": root,
			"music_tags": map[string]any{
				"mode":      config.MusicTagsImport,
				"embed_art": true,
			},
		}})
		_, albums := e.seedArtist("Nirvana", albumSeed{
			mbid: "rg-1", title: "Nevermind", tracks: []string{"Lithium"},
		})
		tr := albums[0].QueryTracks().FirstX(e.ctx)
		e.addFile(tr, filepath.Join(root, "01.flac"), "lossless")
		e.dl.EXPECT().SeedingTorrents(mock.Anything).
			Return(download.NewSeedingSet(true, nil, nil)).Maybe()
		e.posters.EXPECT().
			Fetch(mock.Anything, "albums", albums[0].ID, metadata.CoverArtURL("rg-1")).
			RunAndReturn(func(ctx context.Context, _ string, _ uint32, _ string) error {
				return block(ctx)
			}).
			Once()

		_, err := e.svc.ApplyAlbumTags(e.ctx, albums[0].ID)
		Expect(err).NotTo(HaveOccurred())

		stopsIt()
	})

	DescribeTable("stops search now",
		func(search func(a *ent.Artist, al *ent.Album) error) {
			a, albums := e.seedArtist("Nirvana", albumSeed{
				mbid:      "rg-1",
				title:     "Nevermind",
				monitored: true,
				tracks:    []string{"Lithium"},
			})
			e.idx.EXPECT().
				SearchAlbum(mock.Anything, "Nirvana", "Nevermind", mock.Anything).
				RunAndReturn(func(
					ctx context.Context, _, _ string, _ uint16,
				) ([]indexer.SearchResult, error) {
					return nil, block(ctx)
				}).
				Once()

			Expect(search(a, albums[0])).To(Succeed())

			stopsIt()
		},
		Entry("of an album", func(_ *ent.Artist, al *ent.Album) error {
			return e.svc.SearchAlbumNow(e.ctx, al.ID)
		}),
		Entry("of an artist", func(a *ent.Artist, _ *ent.Album) error {
			return e.svc.SearchArtistNow(e.ctx, a.ID)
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
