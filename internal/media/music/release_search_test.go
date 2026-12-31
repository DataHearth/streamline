package music

import (
	"context"
	"errors"
	"fmt"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/internal/metadata"
)

var _ = Describe("AlbumsByGenre", Label("unit", "music"), func() {
	var e *env

	BeforeEach(func() {
		e = newEnv(false)
	})

	albums := func(mbids ...string) []metadata.ReleaseGroupSearchResult {
		out := make([]metadata.ReleaseGroupSearchResult, len(mbids))
		for i, id := range mbids {
			out[i] = metadata.ReleaseGroupSearchResult{MBID: id, Title: id}
		}
		return out
	}

	It("answers the genre's albums in listener order, remembered", func() {
		e.popular.EXPECT().PopularReleaseGroups(mock.Anything, "Ambient").
			Return([]metadata.PopularReleaseGroup{
				{MBID: "rg-1", Listeners: 9},
				{MBID: "rg-2", Listeners: 5},
				{MBID: "rg-3", Listeners: 1},
			}, nil).Once()
		e.provider.EXPECT().
			StudioAlbumsOfGenre(
				mock.Anything, "Ambient", []string{"rg-1", "rg-2", "rg-3"},
			).
			Return(albums("rg-3", "rg-1"), nil).Once()

		Expect(e.svc.AlbumsByGenre(e.ctx, "Ambient")).
			To(Equal(albums("rg-1", "rg-3")))
		Expect(e.svc.AlbumsByGenre(e.ctx, " ambient ")).
			To(Equal(albums("rg-1", "rg-3")))
	})

	It("looks up the hundred most listened", func() {
		popular := make([]metadata.PopularReleaseGroup, metadata.GenreAlbumsMax+1)
		for i := range popular {
			popular[i].MBID = fmt.Sprintf("rg-%d", i)
		}
		e.popular.EXPECT().PopularReleaseGroups(mock.Anything, "ambient").
			Return(popular, nil)
		var asked []string
		e.provider.EXPECT().
			StudioAlbumsOfGenre(mock.Anything, "ambient", mock.Anything).
			RunAndReturn(func(
				_ context.Context, _ string, mbids []string,
			) ([]metadata.ReleaseGroupSearchResult, error) {
				asked = mbids
				return nil, nil
			})

		Expect(e.svc.AlbumsByGenre(e.ctx, "ambient")).To(BeEmpty())

		Expect(asked).To(HaveLen(100))
		Expect(asked[99]).To(Equal("rg-99"))
	})

	It("forgets a failure, and draws once when only MusicBrainz fails", func() {
		down := errors.New("down")
		e.popular.EXPECT().PopularReleaseGroups(mock.Anything, "ambient").
			Return(nil, down).Once()
		_, err := e.svc.AlbumsByGenre(e.ctx, "ambient")
		Expect(err).To(MatchError(down))

		e.popular.EXPECT().PopularReleaseGroups(mock.Anything, "ambient").
			Return([]metadata.PopularReleaseGroup{{MBID: "rg-1"}}, nil).Once()
		e.provider.EXPECT().
			StudioAlbumsOfGenre(mock.Anything, "ambient", []string{"rg-1"}).
			Return(nil, down).Once()
		_, err = e.svc.AlbumsByGenre(e.ctx, "ambient")
		Expect(err).To(MatchError(down))

		e.provider.EXPECT().
			StudioAlbumsOfGenre(mock.Anything, "ambient", []string{"rg-1"}).
			Return(albums("rg-1"), nil).Once()
		Expect(e.svc.AlbumsByGenre(e.ctx, "ambient")).To(Equal(albums("rg-1")))
	})

	It("finishes the load its caller has left, for whoever waits on it", func() {
		ctx, leave := context.WithCancel(e.ctx)
		started, left := make(chan struct{}), make(chan struct{})
		e.popular.EXPECT().PopularReleaseGroups(mock.Anything, "ambient").
			RunAndReturn(func(
				ctx context.Context, _ string,
			) ([]metadata.PopularReleaseGroup, error) {
				close(started)
				<-left
				return []metadata.PopularReleaseGroup{{MBID: "rg-1"}}, ctx.Err()
			}).Once()
		e.provider.EXPECT().
			StudioAlbumsOfGenre(mock.Anything, "ambient", []string{"rg-1"}).
			Return(albums("rg-1"), nil).Once()

		var wg sync.WaitGroup
		wg.Go(func() {
			defer GinkgoRecover()
			_, err := e.svc.AlbumsByGenre(ctx, "ambient")
			Expect(err).NotTo(HaveOccurred())
		})
		<-started
		wg.Go(func() {
			defer GinkgoRecover()
			Expect(e.svc.AlbumsByGenre(e.ctx, "ambient")).
				To(Equal(albums("rg-1")))
		})
		leave()
		close(left)
		wg.Wait()
	})

	It("is off without a popularity provider", func() {
		Expect(e.svc.GenreSearch()).To(BeTrue())
		e.svc.popular = nil
		Expect(e.svc.GenreSearch()).To(BeFalse())
		_, err := e.svc.AlbumsByGenre(e.ctx, "ambient")
		Expect(err).To(MatchError(ErrGenreSearchOff))
	})

	It("never shares an answer with a text search of the same words", func() {
		e.provider.EXPECT().SearchReleaseGroupsFreeText(mock.Anything, "jazz").
			Return(albums("rg-text"), nil).Once()
		e.popular.EXPECT().PopularReleaseGroups(mock.Anything, "jazz").
			Return([]metadata.PopularReleaseGroup{{MBID: "rg-genre"}}, nil).Once()
		e.provider.EXPECT().
			StudioAlbumsOfGenre(mock.Anything, "jazz", []string{"rg-genre"}).
			Return(albums("rg-genre"), nil).Once()

		_, err := e.svc.SearchReleaseGroups(e.ctx, "jazz")
		Expect(err).NotTo(HaveOccurred())

		Expect(e.svc.AlbumsByGenre(e.ctx, "jazz")).To(Equal(albums("rg-genre")))
	})
})
