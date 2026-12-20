package tvshow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/metadatachange"
	enttvshow "github.com/datahearth/streamline/ent/tvshow"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/download"
	mockdownload "github.com/datahearth/streamline/internal/download/mocks"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	msmocks "github.com/datahearth/streamline/internal/mediaserver/mocks"
	"github.com/datahearth/streamline/internal/metadata"
	mockmeta "github.com/datahearth/streamline/internal/metadata/mocks"
	mockposters "github.com/datahearth/streamline/internal/posters/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"
)

var _ = Describe("TVShow service", Label("unit", "series"), func() {
	show7 := db.ChangeOwner{Type: db.ChangeOwnerTVShow, ID: 7}
	var (
		ctx     context.Context
		storeMk *dbmocks.MockStore_Expecter
		metaMk  *mockmeta.MockTVProvider_Expecter
		postMk  *mockposters.MockManager_Expecter
		dlMk    *mockdownload.MockDownloader_Expecter
		msMk    *msmocks.MockRefresher_Expecter
		svc     *Service
	)

	BeforeEach(func() {
		ctx = context.Background()
		store := dbmocks.NewMockStore(GinkgoT())
		storeMk = store.EXPECT()
		meta := mockmeta.NewMockTVProvider(GinkgoT())
		metaMk = meta.EXPECT()
		post := mockposters.NewMockManager(GinkgoT())
		postMk = post.EXPECT()
		dl := mockdownload.NewMockDownloader(GinkgoT())
		dlMk = dl.EXPECT()
		ms := msmocks.NewMockRefresher(GinkgoT())
		msMk = ms.EXPECT()
		svc = stopAfterSpec(NewService(store, meta, post, dl, ms))
		// Cast enrichment runs after every add and metadata update and is
		// exercised on its own in people_test.go; here it is background noise
		// with nothing to enrich.
		storeMk.PeopleNeedingDetails(
			mock.Anything, mock.Anything, mock.Anything,
		).Return(nil, nil).Maybe()
		configtest.Setup(map[string]any{})
		// A delete that keeps the files has no torrent to remove.
		dlMk.RemoveTitleTorrents(mock.Anything, []db.TorrentRef(nil)).
			Return().Maybe()
	})

	// See the movie suite: the refresh runs on its own goroutine.
	expectRefresh := func(root string) chan struct{} {
		done := make(chan struct{})
		msMk.RefreshAll(mock.Anything, "series", root, mock.Anything).
			Run(func(context.Context, string, string, ...string) { close(done) }).
			Return(nil).Once()
		return done
	}

	It("fetches TVDB metadata and creates the show with a poster fetch", func() {
		air := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
		metaMk.GetSeries(mock.Anything, uint32(123)).Return(&metadata.TVDetails{
			TVDBID:     123,
			Title:      "The Black Sea",
			Year:       2023,
			Network:    "Halcyon",
			PosterPath: "/p.jpg",
			Status:     "continuing",
			Type:       metadata.SeriesStandard,
			Genres:     []string{"Drama"},
			Seasons:    []metadata.SeasonInfo{{Number: 1}},
			Episodes: []metadata.EpisodeInfo{
				{SeasonNumber: 1, Number: 1, Title: "Pilot", AirDate: &air},
			},
		}, nil).Once()
		metaMk.GetSeriesCredits(mock.Anything, uint32(123)).
			Return([]metadata.CastMember{{Name: "Ana Vidal", Character: "Iris"}}, nil).
			Once()

		storeMk.CreateTVShow(mock.Anything, mock.MatchedBy(func(p db.CreateTVShowParams) bool {
			return p.TvdbID == 123 && p.Title == "The Black Sea" &&
				len(p.Seasons) == 1 &&
				len(p.Seasons[0].Episodes) == 1 &&
				len(p.Cast) == 1 && p.Cast[0].Name == "Ana Vidal"
		})).
			Return(&ent.TVShow{ID: 7, Title: "The Black Sea", TvdbID: 123}, nil).
			Once()

		done := make(chan struct{})
		postMk.Follow(mock.Anything, "tvshows", uint32(7), "https://artworks.thetvdb.com/p.jpg").
			RunAndReturn(func(_ context.Context, _ string, _ uint32, _ string) error { close(done); return nil }).
			Once()

		show, err := svc.Add(ctx, 123, "", "")
		Expect(err).NotTo(HaveOccurred())
		Expect(show.ID).To(Equal(uint32(7)))
		Eventually(done).Should(BeClosed())
	})

	Describe("Add with a monitoring preset", func() {
		// Seeded with the show, in the one transaction that creates it: no
		// Update follows, so the store mock would refuse a second write.
		type flags map[string]bool
		var past, future time.Time

		add := func(preset string, specials bool) (flags, map[uint16]bool) {
			GinkgoHelper()
			configtest.Setup(map[string]any{
				"library": map[string]any{"monitor_specials": specials},
			})
			metaMk.GetSeries(mock.Anything, uint32(123)).Return(&metadata.TVDetails{
				TVDBID: 123, Title: "The Black Sea",
				Status: "continuing",
				Type:   metadata.SeriesStandard,
				// Out of order, as a provider may list them.
				Seasons: []metadata.SeasonInfo{
					{Number: 2}, {Number: 0}, {Number: 1}, {Number: 3},
				},
				Episodes: []metadata.EpisodeInfo{
					{SeasonNumber: 0, Number: 1, Title: "Special", AirDate: &past},
					{SeasonNumber: 1, Number: 2, Title: "Second", AirDate: &past},
					{SeasonNumber: 1, Number: 1, Title: "Pilot", AirDate: &past},
					{SeasonNumber: 2, Number: 1, Title: "Next", AirDate: &future},
					{SeasonNumber: 2, Number: 2},
				},
			}, nil).Once()
			metaMk.GetSeriesCredits(mock.Anything, uint32(123)).
				Return(nil, nil).Once()
			var got db.CreateTVShowParams
			storeMk.CreateTVShow(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.CreateTVShowParams) { got = p }).
				Return(&ent.TVShow{ID: 7, TvdbID: 123}, nil).Once()

			_, err := svc.Add(ctx, 123, "", preset)
			Expect(err).NotTo(HaveOccurred())

			episodes, seasons := flags{}, map[uint16]bool{}
			for _, se := range got.Seasons {
				seasons[se.Number] = !se.Unmonitored
				for _, e := range se.Episodes {
					Expect(e.Monitored).NotTo(BeNil())
					episodes[fmt.Sprintf("S%dE%d", se.Number, e.Number)] = *e.Monitored
				}
			}
			return episodes, seasons
		}

		BeforeEach(func() {
			past = time.Now().Add(-48 * time.Hour)
			future = time.Now().Add(48 * time.Hour)
		})

		DescribeTable("seeds the flags the preset asks for",
			func(
				preset string,
				specials bool,
				wantEpisodes flags,
				wantSeasons map[uint16]bool,
			) {
				episodes, seasons := add(preset, specials)
				Expect(episodes).To(Equal(wantEpisodes))
				Expect(seasons).To(Equal(wantSeasons))
			},
			Entry("future: unaired and undated only, no special", "future", false,
				flags{
					"S0E1": false, "S1E1": false, "S1E2": false,
					"S2E1": true, "S2E2": true,
				},
				map[uint16]bool{0: false, 1: false, 2: true, 3: false}),
			Entry("pilot: S01E01, wherever the provider lists it", "pilot", false,
				flags{
					"S0E1": false, "S1E1": true, "S1E2": false,
					"S2E1": false, "S2E2": false,
				},
				map[uint16]bool{0: false, 1: true, 2: false, 3: false}),
			Entry("none", "none", true,
				flags{
					"S0E1": false, "S1E1": false, "S1E2": false,
					"S2E1": false, "S2E2": false,
				},
				map[uint16]bool{0: false, 1: false, 2: false, 3: false}),
			Entry("existing: a new show holds no file", "existing", true,
				flags{
					"S0E1": false, "S1E1": false, "S1E2": false,
					"S2E1": false, "S2E2": false,
				},
				map[uint16]bool{0: false, 1: false, 2: false, 3: false}),
			Entry("all: every episode but the specials", "all", false,
				flags{
					"S0E1": false, "S1E1": true, "S1E2": true,
					"S2E1": true, "S2E2": true,
				},
				map[uint16]bool{0: false, 1: true, 2: true, 3: false}),
			Entry("missing with specials monitored", "missing", true,
				flags{
					"S0E1": true, "S1E1": true, "S1E2": true,
					"S2E1": true, "S2E2": true,
				},
				map[uint16]bool{0: true, 1: true, 2: true, 3: false}),
		)

		It("leaves the seeds to their defaults without a preset", func() {
			metaMk.GetSeries(mock.Anything, uint32(123)).Return(&metadata.TVDetails{
				TVDBID: 123, Title: "The Black Sea",
				Status:  "continuing",
				Type:    metadata.SeriesStandard,
				Seasons: []metadata.SeasonInfo{{Number: 0}, {Number: 1}},
				Episodes: []metadata.EpisodeInfo{
					{SeasonNumber: 1, Number: 1, Title: "Pilot", AirDate: &past},
				},
			}, nil).Once()
			metaMk.GetSeriesCredits(mock.Anything, uint32(123)).
				Return(nil, nil).Once()
			storeMk.CreateTVShow(mock.Anything, mock.MatchedBy(
				func(p db.CreateTVShowParams) bool {
					return p.Seasons[0].Unmonitored && !p.Seasons[1].Unmonitored &&
						p.Seasons[1].Episodes[0].Monitored == nil
				},
			)).Return(&ent.TVShow{ID: 7, TvdbID: 123}, nil).Once()

			_, err := svc.Add(ctx, 123, "", "")
			Expect(err).NotTo(HaveOccurred())
		})
	})

	It("adds the show anyway when the cast fetch fails", func() {
		metaMk.GetSeries(mock.Anything, uint32(123)).Return(&metadata.TVDetails{
			TVDBID: 123, Title: "The Black Sea",
			Status: "continuing",
			Type:   metadata.SeriesStandard,
		}, nil).Once()
		metaMk.GetSeriesCredits(mock.Anything, uint32(123)).
			Return(nil, errors.New("tvdb down")).
			Once()
		storeMk.CreateTVShow(mock.Anything, mock.MatchedBy(
			func(p db.CreateTVShowParams) bool { return len(p.Cast) == 0 },
		)).
			Return(&ent.TVShow{ID: 7, TvdbID: 123}, nil).
			Once()

		show, err := svc.Add(ctx, 123, "", "")
		Expect(err).NotTo(HaveOccurred())
		Expect(show.ID).To(Equal(uint32(7)))
	})

	It("RefreshStale only visits shows past the refresh interval", func() {
		storeMk.ListTVShowsStaleSince(
			mock.Anything,
			mock.AnythingOfType("time.Time"),
		).
			RunAndReturn(func(_ context.Context, cutoff time.Time) ([]*ent.TVShow, error) {
				Expect(cutoff).To(BeTemporally(
					"~", time.Now().Add(-metadataMinRefreshInterval), time.Minute,
				))
				return nil, nil
			}).
			Once()
		storeMk.EpisodesNeedingCredits(mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		storeMk.PeopleWithPhotos(mock.Anything, db.CastOwnerSeries, db.CastOwnerEpisode).
			Return(nil, nil).
			Once()

		Expect(svc.RefreshStale(ctx)).To(Succeed())
	})

	It("RefreshStale reads each episode's credits and caches people photos", func() {
		storeMk.ListTVShowsStaleSince(mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		storeMk.EpisodesNeedingCredits(mock.Anything, mock.Anything).
			Return([]db.EpisodeCreditsRef{{ID: 5, TVDBID: 50}}, nil).
			Once()
		guests := []metadata.CastMember{{TVDBID: 9, Name: "Guest", Character: "Cop"}}
		metaMk.GetEpisodeCredits(mock.Anything, uint32(50)).
			Return(guests, nil).
			Once()
		storeMk.ReplaceEpisodeCredits(mock.Anything, uint32(5), guests).
			Return(nil).
			Once()
		storeMk.PeopleWithPhotos(mock.Anything, db.CastOwnerSeries, db.CastOwnerEpisode).
			Return([]db.Person{{ID: 3, ProfileURL: "https://artworks.thetvdb.com/p.jpg"}}, nil).
			Once()
		postMk.Fetch(mock.Anything, "people", uint32(3), "https://artworks.thetvdb.com/p.jpg").
			Return(nil).
			Once()

		Expect(svc.RefreshStale(ctx)).To(Succeed())
	})

	It("RefreshStale leaves a failed episode's credits for the next tick", func() {
		storeMk.ListTVShowsStaleSince(mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		storeMk.EpisodesNeedingCredits(mock.Anything, mock.Anything).
			Return([]db.EpisodeCreditsRef{{ID: 5, TVDBID: 50}}, nil).
			Once()
		metaMk.GetEpisodeCredits(mock.Anything, uint32(50)).
			Return(nil, errors.New("tvdb down")).
			Once()
		storeMk.PeopleWithPhotos(mock.Anything, mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		// No ReplaceEpisodeCredits: the episode stays unstamped.

		Expect(svc.RefreshStale(ctx)).To(Succeed())
	})

	It("RefreshStale stops at a TVDB rate limit", func() {
		storeMk.ListTVShowsStaleSince(mock.Anything, mock.Anything).
			Return([]*ent.TVShow{{ID: 1, TvdbID: 11}, {ID: 2, TvdbID: 22}}, nil).
			Once()
		storeMk.FindTVShowByID(mock.Anything, uint32(1)).
			Return(&ent.TVShow{ID: 1, TvdbID: 11}, nil).
			Once()
		metaMk.GetSeries(mock.Anything, uint32(11)).
			Return(nil, &metadata.RateLimitedError{RetryAfter: time.Minute}).
			Once()
		// The mocks fail the spec on any call for show 2.
		storeMk.EpisodesNeedingCredits(mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		storeMk.PeopleWithPhotos(mock.Anything, db.CastOwnerSeries, db.CastOwnerEpisode).
			Return(nil, nil).
			Once()

		Expect(svc.RefreshStale(ctx)).To(Succeed())
	})

	DescribeTable(
		"seedSeasons leaves specials unmonitored unless opted in",
		func(monitorSpecials, wantSpecialsMonitored bool) {
			configtest.Setup(
				map[string]any{"library.monitor_specials": monitorSpecials},
			)

			seasons := seedSeasons(&metadata.TVDetails{
				Seasons: []metadata.SeasonInfo{{Number: 0}, {Number: 1}},
			})

			Expect(seasons[0].Number).To(Equal(uint16(0)))
			Expect(seasons[0].Unmonitored).To(Equal(!wantSpecialsMonitored))
			Expect(seasons[1].Unmonitored).To(BeFalse())
		},
		Entry("off by default", false, false),
		Entry("opted in", true, true),
	)

	It("Add rejects the show when no quality profile resolves", func() {
		configtest.Setup(map[string]any{
			"quality_profiles":               []any{},
			"movie_quality_default_profile":  "",
			"series_quality_default_profile": "",
		})

		_, err := svc.Add(ctx, 123, "", "")
		Expect(err).To(MatchError(ErrNoQualityProfile))
	})

	It("Update rejects a profile change when none resolves", func() {
		configtest.Setup(map[string]any{
			"quality_profiles":               []any{},
			"movie_quality_default_profile":  "",
			"series_quality_default_profile": "",
		})
		qp := "gone"

		_, err := svc.Update(ctx, 7, UpdateParams{QualityProfile: &qp})
		Expect(err).To(MatchError(ErrNoQualityProfile))
	})

	It("List returns total and a page", func() {
		storeMk.CountTVShows(mock.Anything).Return(3, nil).Once()
		storeMk.ListTVShows(mock.Anything, uint32(0), uint32(20)).
			Return([]*ent.TVShow{{ID: 1}, {ID: 2}, {ID: 3}}, nil).Once()
		items, total, err := svc.List(ctx, 1, 20)
		Expect(err).NotTo(HaveOccurred())
		Expect(total).To(Equal(uint32(3)))
		Expect(items).To(HaveLen(3))
	})

	It(
		"Counts passes the list's filters through and adds the episode tallies",
		func() {
			mon := true
			var got db.FilterTVShowsParams
			storeMk.TVShowFacetCounts(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.FilterTVShowsParams) { got = p }).
				Return(db.TVShowFacets{
					Total:          9,
					StatusTotal:    5,
					Continuing:     1,
					Ended:          1,
					Missing:        4,
					Downloading:    1,
					TypeTotal:      6,
					Anime:          2,
					MonitoredTotal: 7,
					Monitored:      1,
					Unmonitored:    6,
				}, nil).Once()
			storeMk.CountWantedEpisodes(mock.Anything).Return(2, nil).Once()
			storeMk.CountDownloadingEpisodes(mock.Anything).Return(3, nil).Once()

			c, err := svc.Counts(ctx, FilterParams{
				Status:    "missing",
				Type:      "anime",
				Query:     "  cowboy  ",
				Monitored: &mon,
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(got.Status).To(Equal("missing"))
			Expect(got.Type).To(Equal("anime"))
			Expect(got.Query).To(Equal("cowboy"))
			Expect(got.Monitored).To(HaveValue(BeTrue()))
			Expect(got.Now).NotTo(BeZero())

			// Each facet keeps its own "all": they differ as soon as more than one
			// facet is filtered, and reading one from another strands the filter.
			Expect(c.Total).To(Equal(9))
			Expect(c.StatusTotal).To(Equal(5))
			Expect(c.TypeTotal).To(Equal(6))
			Expect(c.MonitoredTotal).To(Equal(7))
			Expect(c.Continuing).To(Equal(1))
			Expect(c.Missing).To(Equal(4))
			Expect(c.Anime).To(Equal(2))
			Expect(c.Unmonitored).To(Equal(6))
			// Both episode tallies stay library-wide, so no filter reaches them.
			Expect(c.WantedEpisodes).To(Equal(2))
			Expect(c.DownloadingEpisodes).To(Equal(3))
		},
	)

	It("Update toggles show monitored and cascades to the tree", func() {
		t := true
		storeMk.CascadeShowMonitored(mock.Anything, uint32(7), true).
			Return(12, nil).Once()
		storeMk.UpdateTVShow(mock.Anything, uint32(7), mock.MatchedBy(func(p db.UpdateTVShowParams) bool {
			return p.Monitored != nil && *p.Monitored
		})).
			Return(&ent.TVShow{ID: 7}, nil).
			Once()
		_, err := svc.Update(ctx, 7, UpdateParams{Monitored: &t})
		Expect(err).NotTo(HaveOccurred())
	})

	It("Update overrides the series type", func() {
		anime := "anime"
		storeMk.UpdateTVShow(mock.Anything, uint32(7), mock.MatchedBy(func(p db.UpdateTVShowParams) bool {
			return p.Type != nil && *p.Type == enttvshow.TypeAnime
		})).
			Return(&ent.TVShow{ID: 7}, nil).
			Once()
		_, err := svc.Update(ctx, 7, UpdateParams{Type: &anime})
		Expect(err).NotTo(HaveOccurred())
	})

	It("Update rejects an unknown series type", func() {
		bogus := "cartoon"
		_, err := svc.Update(ctx, 7, UpdateParams{Type: &bogus})
		Expect(err).To(MatchError(ErrInvalidSeriesType))
	})

	It("Update applies the 'all' monitoring preset to seasons and episodes", func() {
		show := withWantedEpisodes(2)
		storeMk.FindTVShowByID(mock.Anything, uint32(1)).Return(show, nil).Twice()
		// One statement per bucket rather than one per row: a 250-episode show
		// would cost ~270 autocommits on the single SQLite connection.
		storeMk.SetEpisodesMonitored(mock.Anything, []uint32{1, 2}, true).
			Return(nil).Once()
		storeMk.SetEpisodesMonitored(mock.Anything, []uint32(nil), false).
			Return(nil).Once()
		storeMk.SetSeasonsMonitored(mock.Anything, []uint32{1}, true).
			Return(nil).Once()
		storeMk.SetSeasonsMonitored(mock.Anything, []uint32(nil), false).
			Return(nil).Once()
		_, err := svc.Update(ctx, 1, UpdateParams{Preset: "all"})
		Expect(err).NotTo(HaveOccurred())
	})

	// "All" is what the add dialog sends unless told otherwise, so it must not
	// be what turns the specials on for someone who never asked for them.
	DescribeTable(
		"Update's 'all' preset leaves the specials to library.monitor_specials",
		func(monitorSpecials bool, on, off, seasonsOn, seasonsOff []uint32) {
			configtest.Setup(map[string]any{
				"library": map[string]any{"monitor_specials": monitorSpecials},
			})
			show := &ent.TVShow{ID: 1, Edges: ent.TVShowEdges{Seasons: []*ent.Season{
				{ID: 10, Number: 0, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
					{ID: 100, Number: 1},
				}}},
				{ID: 11, Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
					{ID: 101, Number: 1},
				}}},
			}}}
			storeMk.FindTVShowByID(mock.Anything, uint32(1)).
				Return(show, nil).
				Twice()
			storeMk.SetEpisodesMonitored(mock.Anything, on, true).Return(nil).Once()
			storeMk.SetEpisodesMonitored(mock.Anything, off, false).
				Return(nil).
				Once()
			storeMk.SetSeasonsMonitored(mock.Anything, seasonsOn, true).
				Return(nil).
				Once()
			storeMk.SetSeasonsMonitored(mock.Anything, seasonsOff, false).
				Return(nil).
				Once()

			_, err := svc.Update(ctx, 1, UpdateParams{Preset: "all"})
			Expect(err).NotTo(HaveOccurred())
		},
		Entry("off, the default: the special and season 0 stay unmonitored", false,
			[]uint32{101}, []uint32{100}, []uint32{11}, []uint32{10}),
		Entry("on: the special is monitored with the rest", true,
			[]uint32{100, 101}, []uint32(nil), []uint32{10, 11}, []uint32(nil)),
	)

	It("Update's 'pilot' preset monitors S01E01, not the first special", func() {
		show := &ent.TVShow{ID: 1, Edges: ent.TVShowEdges{Seasons: []*ent.Season{
			{ID: 10, Number: 0, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
				{ID: 100, Number: 1},
			}}},
			{ID: 11, Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
				{ID: 101, Number: 1},
				{ID: 102, Number: 2},
			}}},
		}}}
		storeMk.FindTVShowByID(mock.Anything, uint32(1)).Return(show, nil).Twice()
		// The pilot (101) is the only monitored episode: the special (100) and
		// the second regular episode (102) are both off, and season 0 with it.
		storeMk.SetEpisodesMonitored(mock.Anything, []uint32{101}, true).
			Return(nil).Once()
		storeMk.SetEpisodesMonitored(mock.Anything, []uint32{100, 102}, false).
			Return(nil).Once()
		storeMk.SetSeasonsMonitored(mock.Anything, []uint32{11}, true).
			Return(nil).Once()
		storeMk.SetSeasonsMonitored(mock.Anything, []uint32{10}, false).
			Return(nil).Once()

		_, err := svc.Update(ctx, 1, UpdateParams{Preset: "pilot"})
		Expect(err).NotTo(HaveOccurred())
	})

	It("SetSeasonMonitored cascades to the season's episodes", func() {
		storeMk.CascadeSeasonMonitored(mock.Anything, uint32(3), false).
			Return(db.SeasonCascade{ShowID: 9, Number: 2, Episodes: 8}, nil).
			Once()
		Expect(svc.SetSeasonMonitored(ctx, 3, false)).To(Succeed())
	})

	It("Delete removes the show and evicts the cached poster", func() {
		storeMk.DeleteTVShow(mock.Anything, uint32(7)).Return(nil).Once()
		postMk.Remove("tvshows", uint32(7)).Return(nil).Once()
		Expect(svc.Delete(ctx, 7, DeleteOptions{})).To(Succeed())
	})

	It("Delete rescans the media servers when it deletes the files", func() {
		root := config.Get().Library.SeriesPath
		show := &ent.TVShow{ID: 7}
		show.Edges.Seasons = []*ent.Season{{Edges: ent.SeasonEdges{
			Episodes: []*ent.Episode{{Edges: ent.EpisodeEdges{
				MediaFiles: []*ent.MediaFile{
					{ID: 1, Path: filepath.Join(root, "gone.mkv")},
				},
			}}},
		}}}
		dlMk.TitleTorrents(mock.Anything, db.TitleSeries, uint32(7)).
			Return(nil).Once()
		storeMk.FindTVShowByID(mock.Anything, uint32(7)).Return(show, nil).Once()
		storeMk.DeleteTVShow(mock.Anything, uint32(7)).Return(nil).Once()
		postMk.Remove("tvshows", uint32(7)).Return(nil).Once()
		refreshed := expectRefresh(root)

		Expect(svc.Delete(ctx, 7, DeleteOptions{DeleteFiles: true})).To(Succeed())
		Eventually(refreshed).Should(BeClosed())
	})

	// Files gone with the rows still there is the one state a delete must not
	// leave: the missing-file pass would download the show again.
	It("Delete removes the rows when the caller hangs up as the files go", func() {
		root := config.Get().Library.SeriesPath
		file := filepath.Join(root, "Show", "Season 01", "S01E01.mkv")
		Expect(os.MkdirAll(filepath.Dir(file), 0o755)).To(Succeed())
		Expect(os.WriteFile(file, []byte("x"), 0o600)).To(Succeed())
		show := &ent.TVShow{ID: 7}
		show.Edges.Seasons = []*ent.Season{{Edges: ent.SeasonEdges{
			Episodes: []*ent.Episode{{Edges: ent.EpisodeEdges{
				MediaFiles: []*ent.MediaFile{{ID: 1, Path: file}},
			}}},
		}}}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		dlMk.TitleTorrents(mock.Anything, db.TitleSeries, uint32(7)).
			Return(nil).Once()
		storeMk.FindTVShowByID(mock.Anything, uint32(7)).
			Run(func(context.Context, uint32) { cancel() }).
			Return(show, nil).Once()
		storeMk.DeleteTVShow(
			mock.MatchedBy(func(c context.Context) bool { return c.Err() == nil }),
			uint32(7),
		).Return(nil).Once()
		postMk.Remove("tvshows", uint32(7)).Return(nil).Once()
		refreshed := expectRefresh(root)

		Expect(svc.Delete(ctx, 7, DeleteOptions{DeleteFiles: true})).To(Succeed())
		Expect(file).NotTo(BeAnExistingFile())
		Eventually(refreshed).Should(BeClosed())
	})

	// The records name no episode once the show is gone, so the torrents are
	// read first; and the removal waits for the delete, which a request cut
	// short by a slow client would otherwise never reach.
	It("Delete lists the torrents before the delete and removes them after", func() {
		torrents := []db.TorrentRef{
			{Client: "qb", Hash: "PACK"}, {Client: "qb", Hash: "E3"},
		}
		listed := dlMk.TitleTorrents(mock.Anything, db.TitleSeries, uint32(7)).
			Return(torrents).Once()
		storeMk.FindTVShowByID(mock.Anything, uint32(7)).
			Return(&ent.TVShow{ID: 7}, nil).Once()
		deleted := storeMk.DeleteTVShow(mock.Anything, uint32(7)).
			Return(nil).Once().NotBefore(listed)
		postMk.Remove("tvshows", uint32(7)).Return(nil).Once()
		dlMk.RemoveTitleTorrents(mock.Anything, torrents).
			Return().Once().NotBefore(deleted)

		Expect(svc.Delete(ctx, 7, DeleteOptions{DeleteFiles: true})).To(Succeed())
	})

	It("Delete leaves the torrents alone when the delete fails", func() {
		dlMk.TitleTorrents(mock.Anything, db.TitleSeries, uint32(7)).
			Return([]db.TorrentRef{{Client: "qb", Hash: "PACK"}}).Once()
		storeMk.FindTVShowByID(mock.Anything, uint32(7)).
			Return(&ent.TVShow{ID: 7}, nil).Once()
		storeMk.DeleteTVShow(mock.Anything, uint32(7)).
			Return(errors.New("locked")).Once()

		Expect(svc.Delete(ctx, 7, DeleteOptions{DeleteFiles: true})).
			To(MatchError(ContainSubstring("locked")))
	})

	It("RefreshOne re-pulls metadata and stamps refreshed_at", func() {
		storeMk.FindTVShowByID(mock.Anything, uint32(7)).
			Return(&ent.TVShow{ID: 7, TvdbID: 123}, nil).Twice()
		metaMk.GetSeries(mock.Anything, uint32(123)).
			Return(&metadata.TVDetails{TVDBID: 123, Title: "X"}, nil).
			Once()
		metaMk.GetSeriesCredits(mock.Anything, uint32(123)).Return(nil, nil).Once()
		storeMk.UpdateTVShowMetadata(mock.Anything, uint32(7), mock.Anything).
			Return(nil).
			Once()
		storeMk.ClearChange(mock.Anything, show7, metadatachange.KindSeriesRemoved).
			Return(nil).Once()
		storeMk.ReconcileEpisodes(mock.Anything, uint32(7), mock.Anything, true).
			Return(nil, nil).
			Once()
		storeMk.ClearChange(mock.Anything, show7, metadatachange.KindEpisodesUnlisted).
			Return(nil).
			Once()
		storeMk.SetTVShowRefreshedAt(mock.Anything, uint32(7), mock.Anything).
			Return(nil).
			Once()
		_, err := svc.RefreshOne(ctx, 7)
		Expect(err).NotTo(HaveOccurred())
	})

	It(
		"RefreshOne records episodes holding files the provider no longer lists",
		func() {
			storeMk.FindTVShowByID(mock.Anything, uint32(7)).
				Return(&ent.TVShow{ID: 7, TvdbID: 123}, nil).Twice()
			metaMk.GetSeries(mock.Anything, uint32(123)).
				Return(&metadata.TVDetails{TVDBID: 123, Title: "X"}, nil).
				Once()
			metaMk.GetSeriesCredits(mock.Anything, uint32(123)).
				Return(nil, nil).
				Once()
			storeMk.UpdateTVShowMetadata(mock.Anything, uint32(7), mock.Anything).
				Return(nil).
				Once()
			storeMk.ClearChange(mock.Anything, show7, metadatachange.KindSeriesRemoved).
				Return(nil).
				Once()
			storeMk.ReconcileEpisodes(mock.Anything, uint32(7), mock.Anything, true).
				Return([]db.UnlistedEpisode{
					{
						ID:             9,
						Season:         1,
						Number:         9,
						Title:          "Nine",
						SeasonUnlisted: true,
					},
				}, nil).
				Once()
			storeMk.ReportChange(mock.Anything, show7, metadatachange.KindEpisodesUnlisted, "9",
				mock.MatchedBy(func(p map[string]any) bool {
					items, _ := p["items"].([]map[string]any)
					return len(items) == 1 && items[0]["label"] == "S01E09" &&
						slices.Equal(p["seasons"].([]uint16), []uint16{1})
				})).
				Return(nil).
				Once()
			storeMk.SetTVShowRefreshedAt(mock.Anything, uint32(7), mock.Anything).
				Return(nil).
				Once()

			_, err := svc.RefreshOne(ctx, 7)
			Expect(err).NotTo(HaveOccurred())
		},
	)

	It("RefreshOne records a series TVDB deleted and changes nothing", func() {
		storeMk.FindTVShowByID(mock.Anything, uint32(7)).
			Return(&ent.TVShow{ID: 7, TvdbID: 123}, nil).Once()
		metaMk.GetSeries(mock.Anything, uint32(123)).
			Return(nil, metadata.ErrNotFound).Once()
		storeMk.ReportChange(mock.Anything, show7, metadatachange.KindSeriesRemoved, "",
			map[string]any(nil)).
			Return(nil).
			Once()

		_, err := svc.RefreshOne(ctx, 7)
		Expect(err).NotTo(HaveOccurred())
	})

	Describe("DeriveSeasonViews", func() {
		now := time.Now()
		aired := now.Add(-24 * time.Hour)

		It("counts a monitored, aired, file-less episode as missing", func() {
			show := &ent.TVShow{
				Monitored: true,
				Edges: ent.TVShowEdges{Seasons: []*ent.Season{
					{Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{ID: 1, Number: 1, AirDate: aired, Monitored: true},
					}}},
				}},
			}

			v := DeriveSeasonViews(show, now)[0]
			Expect(v.Missing).To(Equal(1))
			Expect(v.Total).To(Equal(1))
		})

		It("counts a monitored, dateless episode as unaired", func() {
			show := &ent.TVShow{
				Monitored: true,
				Edges: ent.TVShowEdges{Seasons: []*ent.Season{
					{Number: 2, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{ID: 1, Number: 1, Title: "TBA", Monitored: true},
					}}},
				}},
			}

			v := DeriveSeasonViews(show, now)[0]
			Expect(v.Unaired).To(Equal(1))
			Expect(v.Missing).To(BeZero())
			Expect(v.Total).To(Equal(1))
		})

		It("leaves a file-less unmonitored episode out of every count", func() {
			show := &ent.TVShow{
				Monitored: true,
				Edges: ent.TVShowEdges{Seasons: []*ent.Season{
					{Number: 0, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{ID: 1, Number: 1, AirDate: aired},
						{ID: 2, Number: 2, AirDate: now.Add(24 * time.Hour)},
						{ID: 3, Number: 3},
					}}},
				}},
			}

			v := DeriveSeasonViews(show, now)[0]
			Expect(v.Missing).To(BeZero())
			Expect(v.Available).To(BeZero())
			Expect(v.Unaired).To(BeZero())
			Expect(v.Total).To(BeZero())
		})

		It("counts a downloaded unmonitored episode as available", func() {
			show := &ent.TVShow{
				Monitored: true,
				Edges: ent.TVShowEdges{Seasons: []*ent.Season{
					{Number: 0, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{ID: 1, Number: 1, AirDate: aired, Edges: ent.EpisodeEdges{
							MediaFiles: []*ent.MediaFile{{ID: 1}},
						}},
						{ID: 2, Number: 2, AirDate: aired},
					}}},
				}},
			}

			v := DeriveSeasonViews(show, now)[0]
			Expect(v.Available).To(Equal(1))
			Expect(v.Total).To(Equal(1))
			Expect(v.Missing).To(BeZero())
		})

		It(
			"keeps a season whole when monitored and unmonitored files mix",
			func() {
				show := &ent.TVShow{
					Monitored: true,
					Edges: ent.TVShowEdges{Seasons: []*ent.Season{
						{Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
							{
								ID: 1, Number: 1, AirDate: aired, Monitored: true,
								Edges: ent.EpisodeEdges{
									MediaFiles: []*ent.MediaFile{{ID: 1}},
								},
							},
							{
								ID:      2,
								Number:  2,
								AirDate: aired,
								Edges: ent.EpisodeEdges{
									MediaFiles: []*ent.MediaFile{{ID: 2}},
								},
							},
							{ID: 3, Number: 3, AirDate: aired},
						}}},
					}},
				}

				v := DeriveSeasonViews(show, now)[0]
				Expect(v.Available).To(Equal(2))
				Expect(v.Total).To(Equal(2))
				Expect(v.Missing).To(BeZero())
			},
		)

		// The show's flag gates its episodes' own, matching db.monitoredEpisode:
		// unmonitoring a show never writes through to the episode rows, so a page
		// reading those alone would count gaps the list has stopped counting.
		It("drops a monitored episode whose show is not monitored", func() {
			show := &ent.TVShow{Edges: ent.TVShowEdges{Seasons: []*ent.Season{
				{Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
					{ID: 1, Number: 1, AirDate: aired, Monitored: true},
				}}},
			}}}

			v := DeriveSeasonViews(show, now)[0]
			Expect(v.Missing).To(BeZero())
			Expect(v.Total).To(BeZero())
		})

		It("keeps a file it already holds under an unmonitored show", func() {
			show := &ent.TVShow{Edges: ent.TVShowEdges{Seasons: []*ent.Season{
				{Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
					{
						ID: 1, Number: 1, AirDate: aired, Monitored: true,
						Edges: ent.EpisodeEdges{
							MediaFiles: []*ent.MediaFile{{ID: 1}},
						},
					},
				}}},
			}}}

			v := DeriveSeasonViews(show, now)[0]
			Expect(v.Available).To(Equal(1))
			Expect(v.Total).To(Equal(1))
		})
	})

	// The filter, sort and page all resolve in SQL now; what the service still
	// owns is defaulting the page window. The predicates themselves are covered
	// against a real database in the db suite (FilterTVShows).
	Describe("FilterList", func() {
		It("defaults page and limit and forwards the rest verbatim", func() {
			storeMk.FilterTVShows(mock.Anything, mock.MatchedBy(
				func(p db.FilterTVShowsParams) bool {
					return p.Status == "missing" && p.Offset == 0 && p.Limit == 20
				},
			)).Return([]*ent.TVShow{{ID: 1}}, map[uint32]db.EpisodeCounts{
				1: {Total: 3, Have: 1, Wanted: 2},
			}, uint32(1), nil).Once()

			items, counts, total, err := svc.FilterList(
				ctx, FilterParams{Status: "missing"},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(total).To(Equal(uint32(1)))
			Expect(items).To(HaveLen(1))
			Expect(counts[1].Wanted).To(Equal(uint32(2)))
		})

		It("turns page 3 into the matching offset", func() {
			storeMk.FilterTVShows(mock.Anything, mock.MatchedBy(
				func(p db.FilterTVShowsParams) bool {
					return p.Offset == 20 && p.Limit == 10
				},
			)).Return(nil, nil, uint32(0), nil).Once()

			_, _, _, err := svc.FilterList(ctx, FilterParams{Page: 3, Limit: 10})
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("DeleteEpisodeFile", func() {
		underSeriesRoot := func(name string) string {
			return filepath.Join(config.Get().Library.SeriesPath, name)
		}

		// showOf returns show 3 holding the given episodes in its first season.
		showOf := func(episodeIDs ...uint32) *ent.TVShow {
			se := &ent.Season{Number: 1}
			for _, id := range episodeIDs {
				se.Edges.Episodes = append(se.Edges.Episodes, &ent.Episode{ID: id})
			}
			return &ent.TVShow{
				ID:    3,
				Edges: ent.TVShowEdges{Seasons: []*ent.Season{se}},
			}
		}

		BeforeEach(func() {
			storeMk.FindTVShowByID(mock.Anything, uint32(3)).
				Return(showOf(9), nil).Maybe()
		})

		It("refuses an episode of another series before touching any file", func() {
			storeMk.FindTVShowByID(mock.Anything, uint32(5)).
				Return(&ent.TVShow{ID: 5, Edges: ent.TVShowEdges{Seasons: []*ent.Season{
					{
						Number: 1,
						Edges:  ent.SeasonEdges{Episodes: []*ent.Episode{{ID: 10}}},
					},
				}}}, nil).
				Once()

			err := svc.DeleteEpisodeFile(
				ctx,
				5,
				9,
				DeleteFileOptions{RemoveTorrent: true},
			)
			Expect(err).To(MatchError(ErrEpisodeNotFound))
		})

		It("refuses an unknown series before touching any file", func() {
			storeMk.FindTVShowByID(mock.Anything, uint32(7)).
				Return(nil, &ent.NotFoundError{}).Once()

			err := svc.DeleteEpisodeFile(ctx, 7, 9, DeleteFileOptions{})
			Expect(err).To(MatchError(ContainSubstring("not found")))
		})

		It("refuses a file outside the library root and keeps its row", func() {
			storeMk.FindMediaFileByEpisodeID(mock.Anything, uint32(9)).
				Return(&ent.MediaFile{ID: 4, Path: "/elsewhere/escaped.mkv"}, nil).
				Once()

			err := svc.DeleteEpisodeFile(ctx, 3, 9, DeleteFileOptions{})
			Expect(err).To(MatchError(library.ErrOutsideRoot))
		})

		It(
			"deletes the file, reverts the episode, removes the torrent when asked",
			func() {
				storeMk.FindMediaFileByEpisodeID(mock.Anything, uint32(9)).
					Return(&ent.MediaFile{ID: 4, Path: underSeriesRoot("does-not-exist.mkv")}, nil).
					Once()
				storeMk.DeleteMediaFileAndRevertEpisode(mock.Anything, uint32(4), uint32(9)).
					Return(nil).
					Once()
				storeMk.LatestImportedRecordForEpisode(mock.Anything, uint32(9)).
					Return(&ent.DownloadRecord{TorrentHash: "H", DownloadClientName: "qb"}, nil).
					Once()
				dlMk.RemoveTorrent(mock.Anything, "qb", "H", false).
					Return(nil).
					Once()
				refreshed := expectRefresh(config.Get().Library.SeriesPath)

				err := svc.DeleteEpisodeFile(
					ctx,
					3,
					9,
					DeleteFileOptions{RemoveTorrent: true},
				)
				Expect(err).NotTo(HaveOccurred())
				Eventually(refreshed).Should(BeClosed())
			},
		)

		It("skips torrent removal when not requested", func() {
			storeMk.FindMediaFileByEpisodeID(mock.Anything, uint32(9)).
				Return(&ent.MediaFile{ID: 4, Path: underSeriesRoot("does-not-exist.mkv")}, nil).
				Once()
			storeMk.DeleteMediaFileAndRevertEpisode(mock.Anything, uint32(4), uint32(9)).
				Return(nil).
				Once()
			refreshed := expectRefresh(config.Get().Library.SeriesPath)

			err := svc.DeleteEpisodeFile(
				ctx,
				3,
				9,
				DeleteFileOptions{RemoveTorrent: false},
			)
			Expect(err).NotTo(HaveOccurred())
			Eventually(refreshed).Should(BeClosed())
		})

		It("errors when the episode has no media file", func() {
			storeMk.FindMediaFileByEpisodeID(mock.Anything, uint32(9)).
				Return(nil, &ent.NotFoundError{}).Once()

			err := svc.DeleteEpisodeFile(ctx, 3, 9, DeleteFileOptions{})
			Expect(err).To(MatchError(ContainSubstring("no media file")))
		})
	})

	Describe("GrabSeasonRelease", func() {
		It("grabs against the first episode and marks wanted, aired ones", func() {
			past := time.Now().Add(-24 * time.Hour)
			future := time.Now().Add(720 * time.Hour)
			show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
				Seasons: []*ent.Season{{
					Number: 1,
					Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{
							ID:      10,
							Number:  1,
							Status:  episode.StatusWanted,
							AirDate: past,
						},
						{
							ID:      11,
							Number:  2,
							Status:  episode.StatusAvailable,
							AirDate: past,
						},
						{
							ID:      12,
							Number:  3,
							Status:  episode.StatusWanted,
							AirDate: future,
						},
					}},
				}},
			}}
			storeMk.FindTVShowByID(mock.Anything, uint32(3)).Return(show, nil).Once()
			// Anchored on the first wanted episode; the wanted set carries only
			// the wanted+aired one (11 is available, 12 hasn't aired).
			dlMk.GrabEpisode(scopedCtx(downloadrecord.ScopeSeason),
				mock.AnythingOfType("indexer.SearchResult"), uint32(10),
				[]uint32{10}).
				Return(&ent.DownloadRecord{ID: 1}, nil).Once()
			// Only the wanted+aired episode flips; available and future ones don't.
			storeMk.SetEpisodeStatus(mock.Anything, uint32(10), episode.StatusDownloading).
				Return(nil).
				Once()

			err := svc.GrabSeasonRelease(ctx, 3, 1,
				indexer.SearchResult{Title: "BB S01", Download: "magnet:x"}, false)
			Expect(err).NotTo(HaveOccurred())
		})

		It("keeps an episode missing from disk in the selection, unmarked", func() {
			past := time.Now().Add(-24 * time.Hour)
			show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
				Seasons: []*ent.Season{{
					Number: 1,
					Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{
							ID:      10,
							Number:  1,
							Status:  episode.StatusAvailable,
							AirDate: past,
							Edges: ent.EpisodeEdges{MediaFiles: []*ent.MediaFile{
								{ID: 1, MissingSince: new(time.Now())},
							}},
						},
						{
							ID:      11,
							Number:  2,
							Status:  episode.StatusWanted,
							AirDate: past,
						},
					}},
				}},
			}}
			storeMk.FindTVShowByID(mock.Anything, uint32(3)).Return(show, nil).Once()
			dlMk.GrabEpisode(mock.Anything,
				mock.AnythingOfType("indexer.SearchResult"), uint32(10),
				[]uint32{10, 11}).
				Return(&ent.DownloadRecord{ID: 1}, nil).Once()
			// Available keeps its status: the title has not gone back to wanted.
			storeMk.SetEpisodeStatus(mock.Anything, uint32(11), episode.StatusDownloading).
				Return(nil).
				Once()

			err := svc.GrabSeasonRelease(ctx, 3, 1,
				indexer.SearchResult{Title: "BB S01", Download: "magnet:x"}, false)
			Expect(err).NotTo(HaveOccurred())
		})

		// The anchor is always one of the record's episodes, and the file
		// selection keeps every episode the record links: anchored on an
		// episode already on disk, the pack re-downloads it.
		It("anchors on the first wanted episode, not one already held", func() {
			past := time.Now().Add(-24 * time.Hour)
			show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
				Seasons: []*ent.Season{{
					Number: 1,
					Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{
							ID:      10,
							Number:  1,
							Status:  episode.StatusAvailable,
							AirDate: past,
						},
						{
							ID:      11,
							Number:  2,
							Status:  episode.StatusWanted,
							AirDate: past,
						},
					}},
				}},
			}}
			storeMk.FindTVShowByID(mock.Anything, uint32(3)).Return(show, nil).Once()
			dlMk.GrabEpisode(mock.Anything,
				mock.AnythingOfType("indexer.SearchResult"), uint32(11),
				[]uint32{11}).
				Return(&ent.DownloadRecord{ID: 2}, nil).Once()
			storeMk.SetEpisodeStatus(mock.Anything, uint32(11), episode.StatusDownloading).
				Return(nil).
				Once()

			err := svc.GrabSeasonRelease(ctx, 3, 1,
				indexer.SearchResult{Title: "BB S01", Download: "magnet:x"}, false)
			Expect(err).NotTo(HaveOccurred())
		})

		It("flags the record for replacement when requested", func() {
			past := time.Now().Add(-24 * time.Hour)
			show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
				Seasons: []*ent.Season{{
					Number: 1,
					Edges: ent.SeasonEdges{Episodes: []*ent.Episode{{
						ID:      10,
						Number:  1,
						Status:  episode.StatusWanted,
						AirDate: past,
					}}},
				}},
			}}
			storeMk.FindTVShowByID(mock.Anything, uint32(3)).Return(show, nil).Once()
			// replaceExisting: the wanted set is every episode in the pack,
			// regardless of status.
			dlMk.GrabEpisode(mock.Anything,
				mock.AnythingOfType("indexer.SearchResult"), uint32(10),
				[]uint32{10}).
				Return(&ent.DownloadRecord{ID: 7}, nil).Once()
			storeMk.SetDownloadRecordReplaceMode(
				mock.Anything, uint32(7), downloadrecord.ReplaceModeAll,
			).Return(nil).Once()
			storeMk.SetEpisodeStatus(mock.Anything, uint32(10), episode.StatusDownloading).
				Return(nil).
				Once()

			err := svc.GrabSeasonRelease(ctx, 3, 1,
				indexer.SearchResult{Title: "BB S01", Download: "magnet:x"}, true)
			Expect(err).NotTo(HaveOccurred())
		})

		It(
			"replaceExisting: wanted set carries the unaired episode too, but only the aired one is marked",
			func() {
				past := time.Now().Add(-24 * time.Hour)
				future := time.Now().Add(720 * time.Hour)
				show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
					Seasons: []*ent.Season{{
						Number: 1,
						Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
							{
								ID:      10,
								Number:  1,
								Status:  episode.StatusWanted,
								AirDate: past,
							},
							{
								ID:      11,
								Number:  2,
								Status:  episode.StatusWanted,
								AirDate: future,
							},
						}},
					}},
				}}
				storeMk.FindTVShowByID(mock.Anything, uint32(3)).
					Return(show, nil).
					Once()
				// The GrabEpisode wanted-set is the whole replace target (both
				// episodes) — replaceExisting is about the selective-download
				// keep-set — but the pack can't contain the unaired episode, so
				// only the aired one is ever marked downloading.
				dlMk.GrabEpisode(mock.Anything,
					mock.AnythingOfType("indexer.SearchResult"), uint32(10),
					[]uint32{10, 11}).
					Return(&ent.DownloadRecord{ID: 8}, nil).Once()
				storeMk.SetDownloadRecordReplaceMode(
					mock.Anything, uint32(8), downloadrecord.ReplaceModeAll,
				).Return(nil).Once()
				storeMk.SetEpisodeStatus(mock.Anything, uint32(10), episode.StatusDownloading).
					Return(nil).
					Once()

				err := svc.GrabSeasonRelease(
					ctx,
					3,
					1,
					indexer.SearchResult{
						Title:    "BB S01",
						Download: "magnet:x",
					},
					true,
				)
				Expect(err).NotTo(HaveOccurred())
			},
		)

		It("errors when the season has no episodes", func() {
			show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
				Seasons: []*ent.Season{{Number: 1, Edges: ent.SeasonEdges{
					Episodes: []*ent.Episode{{ID: 10}},
				}}},
			}}
			storeMk.FindTVShowByID(mock.Anything, uint32(3)).Return(show, nil).Once()

			err := svc.GrabSeasonRelease(ctx, 3, 5,
				indexer.SearchResult{Title: "x", Download: "y"}, false)
			Expect(err).To(MatchError(ContainSubstring("no episodes")))
		})
	})

	Describe("GrabSeriesRelease", func() {
		It(
			"grabs against the first episode and marks every wanted, aired one",
			func() {
				past := time.Now().Add(-24 * time.Hour)
				show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
					Seasons: []*ent.Season{
						{Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
							{
								ID:      10,
								Number:  1,
								Status:  episode.StatusWanted,
								AirDate: past,
							},
						}}},
						{Number: 2, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
							{
								ID:      20,
								Number:  1,
								Status:  episode.StatusWanted,
								AirDate: past,
							},
						}}},
					},
				}}
				storeMk.FindTVShowByID(mock.Anything, uint32(3)).
					Return(show, nil).
					Once()
				// Both episodes are wanted+aired, across both seasons.
				dlMk.GrabEpisode(scopedCtx(downloadrecord.ScopeSeries),
					mock.AnythingOfType("indexer.SearchResult"), uint32(10),
					[]uint32{10, 20}).
					Return(&ent.DownloadRecord{ID: 1}, nil).Once()
				storeMk.SetEpisodeStatus(mock.Anything, uint32(10), episode.StatusDownloading).
					Return(nil).
					Once()
				storeMk.SetEpisodeStatus(mock.Anything, uint32(20), episode.StatusDownloading).
					Return(nil).
					Once()

				err := svc.GrabSeriesRelease(ctx, 3,
					indexer.SearchResult{Title: "BB Complete", Download: "magnet:y"},
					false)
				Expect(err).NotTo(HaveOccurred())
			},
		)

		It(
			"files the pack under a numbered season when a special is wanted too",
			func() {
				past := time.Now().Add(-24 * time.Hour)
				wanted := func(id uint32) *ent.Episode {
					return &ent.Episode{
						ID:      id,
						Number:  1,
						Status:  episode.StatusWanted,
						AirDate: past,
					}
				}
				season := func(number uint16, id uint32) *ent.Season {
					return &ent.Season{Number: number, Edges: ent.SeasonEdges{
						Episodes: []*ent.Episode{wanted(id)},
					}}
				}
				// The seasons arrive in number order, the specials first.
				show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
					Seasons: []*ent.Season{
						season(0, 5),
						season(1, 10),
						season(2, 20),
					},
				}}
				storeMk.FindTVShowByID(mock.Anything, uint32(3)).
					Return(show, nil).
					Once()
				dlMk.GrabEpisode(scopedCtx(downloadrecord.ScopeSeries),
					mock.AnythingOfType("indexer.SearchResult"), uint32(10),
					[]uint32{10, 20, 5}).
					Return(&ent.DownloadRecord{ID: 1}, nil).Once()
				for _, id := range []uint32{5, 10, 20} {
					storeMk.SetEpisodeStatus(mock.Anything, id, episode.StatusDownloading).
						Return(nil).
						Once()
				}

				err := svc.GrabSeriesRelease(
					ctx,
					3,
					indexer.SearchResult{
						Title:    "BB INTEGRALE",
						Download: "magnet:y",
					},
					false,
				)
				Expect(err).NotTo(HaveOccurred())
			},
		)

		It("files the pack under a special when nothing else is wanted", func() {
			past := time.Now().Add(-24 * time.Hour)
			show := &ent.TVShow{ID: 3, Edges: ent.TVShowEdges{
				Seasons: []*ent.Season{
					{Number: 0, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{
							ID:      5,
							Number:  1,
							Status:  episode.StatusWanted,
							AirDate: past,
						},
					}}},
					{Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
						{
							ID:      10,
							Number:  1,
							Status:  episode.StatusAvailable,
							AirDate: past,
						},
					}}},
				},
			}}
			storeMk.FindTVShowByID(mock.Anything, uint32(3)).
				Return(show, nil).
				Once()
			dlMk.GrabEpisode(scopedCtx(downloadrecord.ScopeSeries),
				mock.AnythingOfType("indexer.SearchResult"), uint32(5),
				[]uint32{5}).
				Return(&ent.DownloadRecord{ID: 1}, nil).Once()
			storeMk.SetEpisodeStatus(mock.Anything, uint32(5), episode.StatusDownloading).
				Return(nil).
				Once()

			err := svc.GrabSeriesRelease(ctx, 3,
				indexer.SearchResult{Title: "BB INTEGRALE", Download: "magnet:y"},
				false)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("Reidentify", func() {
		newShow := func() *metadata.TVDetails {
			return &metadata.TVDetails{
				TVDBID: 999, Title: "Right Show", Year: 2019,
				Status:  "continuing",
				Type:    metadata.SeriesStandard,
				Seasons: []metadata.SeasonInfo{{Number: 1, Name: "Season 1"}},
				Episodes: []metadata.EpisodeInfo{
					{SeasonNumber: 1, Number: 1, Title: "One"},
					{SeasonNumber: 1, Number: 2, Title: "Two"},
				},
			}
		}

		It("rejects a zero tvdb id before touching the store", func() {
			_, _, err := svc.Reidentify(ctx, 5, 0)
			Expect(err).To(MatchError(ErrInvalidTVDBID))
		})

		It("refuses when the target show is already in the library", func() {
			storeMk.FindTVShowByID(mock.Anything, uint32(5)).
				Return(&ent.TVShow{ID: 5, TvdbID: 111}, nil).Once()
			storeMk.FindTVShowByTVDBID(mock.Anything, uint32(999)).
				Return(&ent.TVShow{ID: 8, TvdbID: 999}, nil).Once()

			_, _, err := svc.Reidentify(ctx, 5, 999)
			Expect(err).To(MatchError(ErrSeriesExists))
		})

		It("leaves the series untouched when the TVDB fetch fails", func() {
			storeMk.FindTVShowByID(mock.Anything, uint32(5)).
				Return(&ent.TVShow{ID: 5, TvdbID: 111}, nil).Once()
			storeMk.FindTVShowByTVDBID(mock.Anything, uint32(999)).
				Return(nil, nil).Once()
			metaMk.GetSeries(mock.Anything, uint32(999)).
				Return(nil, errors.New("tvdb down")).Once()

			// No detach, no id write: the mock would fail the spec on any.
			_, _, err := svc.Reidentify(ctx, 5, 999)
			Expect(err).To(MatchError(ContainSubstring("tvdb get series")))
		})

		It(
			"puts the files back and keeps the old id when the episode tree cannot be replaced",
			func() {
				storeMk.FindTVShowByID(mock.Anything, uint32(5)).
					Return(&ent.TVShow{ID: 5, TvdbID: 111, Title: "Wrong Show"}, nil).
					Once()
				storeMk.FindTVShowByTVDBID(mock.Anything, uint32(999)).
					Return(nil, nil).Once()
				metaMk.GetSeries(mock.Anything, uint32(999)).
					Return(newShow(), nil).
					Once()
				metaMk.GetSeriesCredits(mock.Anything, uint32(999)).
					Return(nil, nil).
					Once()
				storeMk.UpdateTVShowMetadata(mock.Anything, uint32(5),
					mock.AnythingOfType("db.UpdateTVShowMetadataParams")).
					Return(nil).Once()
				storeMk.UpdateTVShow(mock.Anything, uint32(5),
					mock.AnythingOfType("db.UpdateTVShowParams")).
					Return(&ent.TVShow{ID: 5}, nil).Once()
				storeMk.DetachEpisodeMediaFiles(mock.Anything, uint32(5)).
					Return([]*ent.MediaFile{
						{
							ID:   1,
							Path: "/tv/Wrong/S01E01.mkv",
							Edges: ent.MediaFileEdges{
								Episode: &ent.Episode{ID: 11, Number: 1},
							},
						},
					}, nil).Once()
				storeMk.ReconcileEpisodes(mock.Anything, uint32(5),
					mock.AnythingOfType("[]db.SeasonSeed"), false).
					Return(nil, errors.New("database is locked")).Once()
				// Back on the episode it came off. No SetTVShowTVDBID: the series
				// still answers to 111, so the same re-identify can be asked again.
				storeMk.AttachMediaFileToEpisode(mock.Anything, uint32(1), uint32(11)).
					Return(nil).
					Once()

				_, _, err := svc.Reidentify(ctx, 5, 999)
				Expect(err).To(MatchError(ContainSubstring("database is locked")))
			},
		)

		It(
			"detaches files before reconciling, then re-attaches them by S/E",
			func() {
				storeMk.FindTVShowByID(mock.Anything, uint32(5)).
					Return(&ent.TVShow{ID: 5, TvdbID: 111, Title: "Wrong Show"}, nil).
					Once()
				storeMk.FindTVShowByTVDBID(mock.Anything, uint32(999)).
					Return(nil, nil).Once()
				metaMk.GetSeries(mock.Anything, uint32(999)).
					Return(newShow(), nil).
					Once()

				s1 := &ent.Season{ID: 70, Number: 1}
				detached := []*ent.MediaFile{
					{ID: 1, Path: "/tv/Wrong/S01E01.mkv", Edges: ent.MediaFileEdges{
						Episode: &ent.Episode{
							ID:     11,
							Number: 1,
							Edges:  ent.EpisodeEdges{Season: s1},
						},
					}},
					{ID: 2, Path: "/tv/Wrong/S01E09.mkv", Edges: ent.MediaFileEdges{
						Episode: &ent.Episode{
							ID:     19,
							Number: 9,
							Edges:  ent.EpisodeEdges{Season: s1},
						},
					}},
				}
				storeMk.DetachEpisodeMediaFiles(mock.Anything, uint32(5)).
					Return(detached, nil).Once()
				storeMk.SetTVShowTVDBID(mock.Anything, uint32(5), uint32(999)).
					Return(nil).Once()
				metaMk.GetSeriesCredits(mock.Anything, uint32(999)).
					Return(nil, nil).
					Once()
				storeMk.UpdateTVShowMetadata(
					mock.Anything,
					uint32(5),
					mock.AnythingOfType("db.UpdateTVShowMetadataParams"),
				).Return(nil).Once()
				storeMk.UpdateTVShow(
					mock.Anything,
					uint32(5),
					mock.AnythingOfType("db.UpdateTVShowParams"),
				).Return(&ent.TVShow{ID: 5}, nil).Once()
				storeMk.ReconcileEpisodes(
					mock.Anything,
					uint32(5),
					mock.AnythingOfType("[]db.SeasonSeed"),
					false,
				).Return(nil, nil).Once()

				// The rebuilt tree: S01E01 and S01E02 exist, E09 does not.
				rebuilt := &ent.TVShow{
					ID: 5, TvdbID: 999, Title: "Right Show",
					Edges: ent.TVShowEdges{Seasons: []*ent.Season{{
						ID: 90, Number: 1,
						Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
							{ID: 901, Number: 1},
							{ID: 902, Number: 2},
						}},
					}}},
				}
				storeMk.FindTVShowByID(mock.Anything, uint32(5)).
					Return(rebuilt, nil).
					Once()
				storeMk.AttachMediaFileToEpisode(mock.Anything, uint32(1), uint32(901)).
					Return(nil).
					Once()
				storeMk.SetEpisodeStatus(mock.Anything, uint32(901), episode.StatusAvailable).
					Return(nil).
					Once()
				// E09 has no counterpart: the row goes, the file does not.
				storeMk.DeleteMediaFile(mock.Anything, uint32(2)).Return(nil).Once()
				storeMk.SetTVShowRefreshedAt(
					mock.Anything, uint32(5), mock.AnythingOfType("time.Time"),
				).Return(nil).Once()
				storeMk.FindTVShowByID(mock.Anything, uint32(5)).
					Return(rebuilt, nil).
					Once()
				storeMk.ClearChange(mock.Anything, db.ChangeOwner{Type: db.ChangeOwnerTVShow, ID: 5},
					metadatachange.KindSeriesRemoved, metadatachange.KindEpisodesUnlisted).
					Return(nil).
					Once()

				show, unmatched, err := svc.Reidentify(ctx, 5, 999)
				Expect(err).ToNot(HaveOccurred())
				Expect(show.Title).To(Equal("Right Show"))
				Expect(unmatched).To(ConsistOf("/tv/Wrong/S01E09.mkv"))
			},
		)
	})
})

// withWantedEpisodes builds a show with a single season carrying n episodes.
func withWantedEpisodes(n int) *ent.TVShow {
	GinkgoHelper()
	eps := make([]*ent.Episode, 0, n)
	for i := range n {
		eps = append(eps, &ent.Episode{ID: uint32(i + 1)})
	}
	season := &ent.Season{ID: 1, Number: 1, Edges: ent.SeasonEdges{Episodes: eps}}
	return &ent.TVShow{ID: 1, Edges: ent.TVShowEdges{Seasons: []*ent.Season{season}}}
}

// scopedCtx matches a context marked with the scope a TV grab is for.
func scopedCtx(scope downloadrecord.Scope) any {
	return mock.MatchedBy(func(ctx context.Context) bool {
		return download.ScopeOf(ctx) == scope
	})
}
