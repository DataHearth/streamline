package movie

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/metadatachange"
	entmovie "github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	mockdownload "github.com/datahearth/streamline/internal/download/mocks"
	"github.com/datahearth/streamline/internal/library"
	msmocks "github.com/datahearth/streamline/internal/mediaserver/mocks"
	"github.com/datahearth/streamline/internal/metadata"
	mockmeta "github.com/datahearth/streamline/internal/metadata/mocks"
	mockposters "github.com/datahearth/streamline/internal/posters/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("MovieService unit", Label("unit", "movies"), func() {
	var (
		ctx          context.Context
		storeMock    *dbmocks.MockStore_Expecter
		metaMock     *mockmeta.MockProvider_Expecter
		fetchMock    *mockposters.MockManager_Expecter
		downloadMock *mockdownload.MockDownloader_Expecter
		msMock       *msmocks.MockRefresher_Expecter
		posters      *mockposters.MockManager
		svc          *Service
	)

	BeforeEach(func() {
		ctx = context.Background()
		store := dbmocks.NewMockStore(GinkgoT())
		storeMock = store.EXPECT()
		meta := mockmeta.NewMockProvider(GinkgoT())
		metaMock = meta.EXPECT()
		posters = mockposters.NewMockManager(GinkgoT())
		fetchMock = posters.EXPECT()
		dl := mockdownload.NewMockDownloader(GinkgoT())
		downloadMock = dl.EXPECT()
		ms := msmocks.NewMockRefresher(GinkgoT())
		msMock = ms.EXPECT()
		svc = stopAfterSpec(NewService(store, meta, posters, dl, ms))
		// Cast enrichment runs after every add and metadata update and is
		// exercised on its own in people_test.go; here it is background noise
		// with nothing to enrich.
		storeMock.PeopleNeedingDetails(
			mock.Anything, mock.Anything, mock.Anything,
		).Return(nil, nil).Maybe()
		configtest.Setup(map[string]any{
			"metadata": map[string]any{"tmdb_region": ""},
		})
		// A delete that keeps the files has no torrent to remove.
		downloadMock.RemoveTitleTorrents(mock.Anything, []db.TorrentRef(nil)).
			Return().Maybe()
	})

	// The refresh runs on its own goroutine, so a spec waits on the returned
	// channel rather than racing the mock's end-of-spec assertion.
	expectRefresh := func(root string) chan struct{} {
		done := make(chan struct{})
		msMock.RefreshAll(mock.Anything, "movie", root, mock.Anything).
			Run(func(context.Context, string, string, ...string) { close(done) }).
			Return(nil).Once()
		return done
	}

	Describe("Add", func() {
		Context("when no quality profile is configured", func() {
			It("returns ErrNoQualityProfile", func() {
				configtest.Setup(map[string]any{
					"quality_profiles":               []any{},
					"movie_quality_default_profile":  "",
					"series_quality_default_profile": "",
				})

				_, _, err := svc.Add(ctx, 1, "")
				Expect(err).To(MatchError(ErrNoQualityProfile))
			})
		})

		Context("with an explicit profile name", func() {
			It("surfaces metadata provider errors", func() {
				metaErr := errors.New("tmdb unreachable")
				metaMock.GetMovie(mock.Anything, uint32(42)).
					Return(nil, metaErr).Once()

				_, _, err := svc.Add(ctx, 42, "default")
				Expect(err).To(MatchError(ContainSubstring("fetch tmdb metadata")))
				Expect(err).To(MatchError(metaErr))
			})

			It("returns an already-exists error on constraint violation", func() {
				metaMock.GetMovie(mock.Anything, uint32(157336)).
					Return(&metadata.MovieDetails{
						TMDBID: 157336, Title: "Interstellar", Year: 2014,
					}, nil).Once()
				storeMock.CreateMovie(mock.Anything, mock.AnythingOfType("db.CreateMovieParams")).
					Return(nil, &ent.ConstraintError{}).
					Once()

				_, _, err := svc.Add(ctx, 157336, "default")
				Expect(err).To(MatchError(ContainSubstring("already exists")))
			})

			It("wraps generic create errors", func() {
				metaMock.GetMovie(mock.Anything, uint32(1)).
					Return(&metadata.MovieDetails{
						TMDBID: 1, Title: "X",
					}, nil).Once()
				createErr := errors.New("insert blew up")
				storeMock.CreateMovie(mock.Anything, mock.AnythingOfType("db.CreateMovieParams")).
					Return(nil, createErr).
					Once()

				_, _, err := svc.Add(ctx, 1, "default")
				Expect(err).To(MatchError(ContainSubstring("create movie")))
				Expect(err).To(MatchError(createErr))
			})

			It("dispatches poster fetch when TMDB returns a poster path", func() {
				metaMock.GetMovie(mock.Anything, uint32(157336)).
					Return(&metadata.MovieDetails{
						TMDBID: 157336, Title: "Interstellar", Year: 2014,
						PosterPath: "/abc.jpg",
					}, nil).Once()
				storeMock.CreateMovie(mock.Anything, mock.MatchedBy(func(p db.CreateMovieParams) bool {
					return p.TmdbID == 157336 &&
						p.Title == "Interstellar" &&
						p.Year == 2014 &&
						p.QualityProfile == "default" &&
						p.Status == entmovie.StatusWanted
				})).
					Return(&ent.Movie{ID: 11, Title: "Interstellar", TmdbID: 157336}, nil).
					Once()

				done := make(chan struct{})
				fetchMock.Follow(mock.Anything, "movies", uint32(11),
					"https://image.tmdb.org/t/p/w780/abc.jpg").
					RunAndReturn(func(_ context.Context, _ string, _ uint32, _ string) error {
						close(done)
						return nil
					}).
					Once()

				m, posterPath, err := svc.Add(ctx, 157336, "default")
				Expect(err).NotTo(HaveOccurred())
				Expect(m.ID).To(Equal(uint32(11)))
				Expect(posterPath).To(Equal("/abc.jpg"))
				Eventually(done).Should(BeClosed())
			})

			It(
				"logs but does not fail Add when poster fetch returns an error",
				func() {
					metaMock.GetMovie(mock.Anything, uint32(157336)).
						Return(&metadata.MovieDetails{
							TMDBID: 157336, Title: "Interstellar", Year: 2014,
							PosterPath: "/abc.jpg",
						}, nil).Once()
					storeMock.CreateMovie(mock.Anything, mock.AnythingOfType("db.CreateMovieParams")).
						Return(&ent.Movie{ID: 11, Title: "Interstellar", TmdbID: 157336}, nil).
						Once()

					done := make(chan struct{})
					fetchMock.Follow(mock.Anything, "movies", uint32(11),
						"https://image.tmdb.org/t/p/w780/abc.jpg").
						RunAndReturn(func(_ context.Context, _ string, _ uint32, _ string) error {
							close(done)
							return errors.New("network blew up")
						}).
						Once()

					_, _, err := svc.Add(ctx, 157336, "default")
					Expect(err).NotTo(HaveOccurred())
					Eventually(done).Should(BeClosed())
				},
			)

			It("skips poster fetch when TMDB has no poster path", func() {
				metaMock.GetMovie(mock.Anything, uint32(2)).
					Return(&metadata.MovieDetails{
						TMDBID: 2, Title: "NoArt",
					}, nil).Once()
				storeMock.CreateMovie(mock.Anything, mock.AnythingOfType("db.CreateMovieParams")).
					Return(&ent.Movie{ID: 3, Title: "NoArt"}, nil).
					Once()

				_, posterPath, err := svc.Add(ctx, 2, "default")
				Expect(err).NotTo(HaveOccurred())
				Expect(posterPath).To(BeEmpty())
			})
		})
	})

	Describe("FilterList", func() {
		It("defaults page=1 limit=20 when zero", func() {
			storeMock.FilterMovies(mock.Anything, mock.MatchedBy(func(p db.FilterMoviesParams) bool {
				return p.Offset == 0 && p.Limit == 20
			})).
				Return([]*ent.Movie{}, 0, nil).
				Once()
			storeMock.MovieFileSummaries(mock.Anything, []uint32{}).
				Return(nil, nil).Once()

			_, _, _, err := svc.FilterList(ctx, FilterParams{})
			Expect(err).NotTo(HaveOccurred())
		})

		It("computes offset from page+limit and forwards filters", func() {
			storeMock.FilterMovies(mock.Anything, mock.MatchedBy(func(p db.FilterMoviesParams) bool {
				return p.Offset == 4 && p.Limit == 2 &&
					p.Status == entmovie.StatusWanted &&
					p.Query == "inter" && p.Sort == "title" && p.Order == "asc"
			})).
				Return([]*ent.Movie{{ID: 1}}, 5, nil).
				Once()
			storeMock.MovieFileSummaries(mock.Anything, []uint32{1}).
				Return(map[uint32]db.MovieFileSummary{
					1: {FileCount: 2, SizeBytes: 900, PrimaryPath: "/lib/a.mkv"},
				}, nil).Once()

			items, summaries, total, err := svc.FilterList(ctx, FilterParams{
				Status: string(entmovie.StatusWanted),
				Query:  "inter", Sort: "title", Order: "asc",
				Page: 3, Limit: 2,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(items).To(HaveLen(1))
			Expect(total).To(Equal(uint32(5)))
			// The rollup is fetched for the page's ids, not eager-loaded.
			Expect(summaries).To(HaveKeyWithValue(uint32(1),
				db.MovieFileSummary{
					FileCount: 2, SizeBytes: 900, PrimaryPath: "/lib/a.mkv",
				}))
		})

		It("wraps file-summary errors", func() {
			storeMock.FilterMovies(mock.Anything, mock.AnythingOfType("db.FilterMoviesParams")).
				Return([]*ent.Movie{{ID: 1}}, 1, nil).
				Once()
			sumErr := errors.New("rollup blew up")
			storeMock.MovieFileSummaries(mock.Anything, []uint32{1}).
				Return(nil, sumErr).Once()

			_, _, _, err := svc.FilterList(ctx, FilterParams{Page: 1, Limit: 10})
			Expect(err).To(MatchError(ContainSubstring("movie file summaries")))
			Expect(err).To(MatchError(sumErr))
		})

		It("wraps filter errors", func() {
			filterErr := errors.New("filter blew up")
			storeMock.FilterMovies(mock.Anything, mock.AnythingOfType("db.FilterMoviesParams")).
				Return(nil, 0, filterErr).
				Once()

			_, _, _, err := svc.FilterList(ctx, FilterParams{Page: 1, Limit: 10})
			Expect(err).To(MatchError(ContainSubstring("filter movies")))
			Expect(err).To(MatchError(filterErr))
		})
	})

	Describe("Get", func() {
		It("returns the movie when found", func() {
			storeMock.FindMovieByID(mock.Anything, uint32(7)).
				Return(&ent.Movie{ID: 7, Title: "Solo"}, nil).Once()

			m, err := svc.Get(ctx, 7)
			Expect(err).NotTo(HaveOccurred())
			Expect(m.ID).To(Equal(uint32(7)))
		})

		It("maps NotFound to a domain not-found error", func() {
			storeMock.FindMovieByID(mock.Anything, uint32(99)).
				Return(nil, &ent.NotFoundError{}).Once()

			_, err := svc.Get(ctx, 99)
			Expect(err).To(MatchError(ContainSubstring("movie 99 not found")))
		})

		It("wraps generic store errors", func() {
			storeErr := errors.New("query fail")
			storeMock.FindMovieByID(mock.Anything, uint32(1)).
				Return(nil, storeErr).Once()

			_, err := svc.Get(ctx, 1)
			Expect(err).To(MatchError(ContainSubstring("get movie")))
			Expect(err).To(MatchError(storeErr))
		})
	})

	Describe("GetByTMDBID", func() {
		It("returns the movie when one matches the tmdb id", func() {
			storeMock.FindMovieByTMDBID(mock.Anything, uint32(157336)).
				Return(&ent.Movie{ID: 1, TmdbID: 157336}, nil).Once()

			m, err := svc.GetByTMDBID(ctx, 157336)
			Expect(err).NotTo(HaveOccurred())
			Expect(m).NotTo(BeNil())
			Expect(m.TmdbID).To(Equal(uint32(157336)))
		})

		It("returns (nil, nil) when no row matches", func() {
			storeMock.FindMovieByTMDBID(mock.Anything, uint32(99999)).
				Return(nil, &ent.NotFoundError{}).Once()

			m, err := svc.GetByTMDBID(ctx, 99999)
			Expect(err).NotTo(HaveOccurred())
			Expect(m).To(BeNil())
		})

		It("wraps generic store errors", func() {
			storeMock.FindMovieByTMDBID(mock.Anything, uint32(1)).
				Return(nil, errors.New("query fail")).Once()

			_, err := svc.GetByTMDBID(ctx, 1)
			Expect(err).To(MatchError(ContainSubstring("get movie by tmdb_id")))
		})
	})

	Describe("Counts", func() {
		It("aggregates total + per-status counts", func() {
			storeMock.MovieFacetCounts(mock.Anything, mock.Anything).
				Return(db.MovieFacets{
					Total:       10,
					StatusTotal: 10,
					ByStatus: map[entmovie.Status]int{
						entmovie.StatusWanted:      4,
						entmovie.StatusDownloading: 2,
						entmovie.StatusAvailable:   3,
						entmovie.StatusFailed:      1,
					},
				}, nil).Once()
			storeMock.MovieCreateTimesSince(mock.Anything, mock.Anything).
				Return([]time.Time{}, nil).Once()

			c, err := svc.Counts(ctx, FilterParams{})
			Expect(err).NotTo(HaveOccurred())
			Expect(c.Total).To(Equal(10))
			Expect(c.Wanted).To(Equal(4))
			Expect(c.Downloading).To(Equal(2))
			Expect(c.Available).To(Equal(3))
			Expect(c.Failed).To(Equal(1))
			// No recent additions → the whole window is the flat baseline (= total).
			Expect(c.Trend).To(HaveLen(trendDays))
			Expect(c.Trend).To(HaveEach(10))
			Expect(c.Trend[trendDays-1]).To(Equal(c.Total))
		})

		It("passes the list's filters to the facet query", func() {
			on := false
			var got db.FilterMoviesParams
			storeMock.MovieFacetCounts(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.FilterMoviesParams) { got = p }).
				Return(db.MovieFacets{}, nil).Once()
			storeMock.MovieCreateTimesSince(mock.Anything, mock.Anything).
				Return([]time.Time{}, nil).Once()

			_, err := svc.Counts(ctx, FilterParams{
				Status:    "wanted",
				Query:     "  dune  ",
				Monitored: &on,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Status).To(Equal(entmovie.StatusWanted))
			Expect(got.Query).To(Equal("dune"))
			Expect(got.Monitored).To(HaveValue(BeFalse()))
		})

		It("buckets recent additions into a rising trend ending at total", func() {
			storeMock.MovieFacetCounts(mock.Anything, mock.Anything).
				Return(db.MovieFacets{
					Total:       3,
					StatusTotal: 3,
					ByStatus: map[entmovie.Status]int{
						entmovie.StatusWanted:      1,
						entmovie.StatusDownloading: 1,
						entmovie.StatusAvailable:   1,
					},
				}, nil).Once()
			// Two added today, one yesterday; no prior baseline.
			now := time.Now().UTC()
			storeMock.MovieCreateTimesSince(mock.Anything, mock.Anything).
				Return([]time.Time{
					now.Add(-24 * time.Hour),
					now,
					now,
				}, nil).Once()

			c, err := svc.Counts(ctx, FilterParams{})
			Expect(err).NotTo(HaveOccurred())
			Expect(c.Trend).To(HaveLen(trendDays))
			Expect(c.Trend[0]).To(Equal(0))           // baseline empty
			Expect(c.Trend[trendDays-1]).To(Equal(3)) // ends at total
			Expect(
				c.Trend[trendDays-2],
			).To(Equal(1))
			// yesterday's single add
			Expect(
				sort.IntsAreSorted(c.Trend),
			).To(BeTrue())
			// monotonic non-decreasing
		})

		It("reports a status with no rows as zero rather than missing", func() {
			storeMock.MovieFacetCounts(mock.Anything, mock.Anything).
				Return(db.MovieFacets{
					Total:       7,
					StatusTotal: 7,
					ByStatus: map[entmovie.Status]int{
						entmovie.StatusAvailable: 7,
					},
				}, nil).Once()
			storeMock.MovieCreateTimesSince(mock.Anything, mock.Anything).
				Return([]time.Time{}, nil).Once()

			c, err := svc.Counts(ctx, FilterParams{})
			Expect(err).NotTo(HaveOccurred())
			Expect(c.Total).To(Equal(7))
			Expect(c.Wanted).To(BeZero())
			Expect(c.Downloading).To(BeZero())
			Expect(c.Failed).To(BeZero())
		})

		It("wraps count errors", func() {
			storeMock.MovieFacetCounts(mock.Anything, mock.Anything).
				Return(db.MovieFacets{}, errors.New("boom")).Once()
			_, err := svc.Counts(ctx, FilterParams{})
			Expect(err).To(MatchError(ContainSubstring("count movies by facet")))
		})
	})

	Describe("Update", func() {
		It("returns the updated movie on success", func() {
			status := entmovie.StatusAvailable
			storeMock.UpdateMovie(mock.Anything, uint32(7),
				mock.MatchedBy(func(p db.UpdateMovieParams) bool {
					return p.Status != nil && *p.Status == entmovie.StatusAvailable
				})).Return(&ent.Movie{ID: 7, Status: entmovie.StatusAvailable}, nil).Once()

			m, err := svc.Update(ctx, 7, UpdateParams{Status: &status})
			Expect(err).NotTo(HaveOccurred())
			Expect(m.Status).To(Equal(entmovie.StatusAvailable))
		})

		It("maps NotFound to a domain not-found error", func() {
			storeMock.UpdateMovie(mock.Anything, uint32(99),
				mock.AnythingOfType("db.UpdateMovieParams")).
				Return(nil, &ent.NotFoundError{}).Once()

			_, err := svc.Update(ctx, 99, UpdateParams{})
			Expect(err).To(MatchError(ContainSubstring("movie 99 not found")))
		})

		It("rejects a profile change when none resolves", func() {
			configtest.Setup(map[string]any{
				"quality_profiles":               []any{},
				"movie_quality_default_profile":  "",
				"series_quality_default_profile": "",
			})
			qp := "gone"

			_, err := svc.Update(ctx, 7, UpdateParams{QualityProfile: &qp})
			Expect(err).To(MatchError(ErrNoQualityProfile))
		})

		It("wraps generic update errors", func() {
			updateErr := errors.New("update blew up")
			storeMock.UpdateMovie(mock.Anything, uint32(1),
				mock.AnythingOfType("db.UpdateMovieParams")).
				Return(nil, updateErr).Once()

			_, err := svc.Update(ctx, 1, UpdateParams{})
			Expect(err).To(MatchError(ContainSubstring("update movie")))
			Expect(err).To(MatchError(updateErr))
		})
	})

	Describe("AnnotateTMDBResults", func() {
		It("returns nil for empty input without querying", func() {
			out, err := svc.AnnotateTMDBResults(ctx, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(BeNil())
		})

		It("flags rows whose tmdb_id matches an existing movie", func() {
			input := []metadata.MovieResult{
				{TMDBID: 1, Title: "A"},
				{TMDBID: 2, Title: "B"},
				{TMDBID: 3, Title: "C"},
			}
			storeMock.FindMoviesByTMDBIDs(mock.Anything,
				mock.MatchedBy(func(ids []uint32) bool {
					return len(ids) == 3 &&
						ids[0] == 1 && ids[1] == 2 && ids[2] == 3
				})).Return([]*ent.Movie{
				{ID: 11, TmdbID: 2},
			}, nil).Once()

			out, err := svc.AnnotateTMDBResults(ctx, input)
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(HaveLen(3))
			Expect(out[0].AlreadyAdded).To(BeFalse())
			Expect(out[1].AlreadyAdded).To(BeTrue())
			Expect(out[2].AlreadyAdded).To(BeFalse())
		})

		It("wraps store errors", func() {
			storeErr := errors.New("lookup blew up")
			storeMock.FindMoviesByTMDBIDs(mock.Anything, mock.Anything).
				Return(nil, storeErr).Once()

			_, err := svc.AnnotateTMDBResults(ctx,
				[]metadata.MovieResult{{TMDBID: 1}})
			Expect(err).To(MatchError(ContainSubstring("find movies by tmdb ids")))
			Expect(err).To(MatchError(storeErr))
		})
	})

	Describe("Delete", func() {
		It("calls store delete and evicts the cached poster", func() {
			storeMock.DeleteMovie(mock.Anything, uint32(7)).Return(nil).Once()
			fetchMock.Remove("movies", uint32(7)).Return(nil).Once()

			Expect(svc.Delete(ctx, 7, DeleteOptions{})).To(Succeed())
		})

		It("rescans the media servers when it deletes the files", func() {
			root := config.Get().Library.MoviePath
			downloadMock.TitleTorrents(mock.Anything, db.TitleMovie, uint32(7)).
				Return(nil).Once()
			storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(7)).
				Return([]*ent.MediaFile{{ID: 1, Path: filepath.Join(root, "gone.mkv")}}, nil).
				Once()
			storeMock.DeleteMovie(mock.Anything, uint32(7)).Return(nil).Once()
			fetchMock.Remove("movies", uint32(7)).Return(nil).Once()
			refreshed := expectRefresh(root)

			Expect(
				svc.Delete(ctx, 7, DeleteOptions{DeleteFiles: true}),
			).To(Succeed())
			Eventually(refreshed).Should(BeClosed())
		})

		// Files gone with the row still there is the one state a delete must
		// not leave: the missing-file pass would download the movie again.
		It("deletes the row when the caller hangs up as the files go", func() {
			root := config.Get().Library.MoviePath
			file := filepath.Join(root, "Doomed (2019)", "Doomed.mkv")
			Expect(os.MkdirAll(filepath.Dir(file), 0o755)).To(Succeed())
			Expect(os.WriteFile(file, []byte("x"), 0o600)).To(Succeed())
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			downloadMock.TitleTorrents(mock.Anything, db.TitleMovie, uint32(7)).
				Return(nil).Once()
			storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(7)).
				Run(func(context.Context, uint32) { cancel() }).
				Return([]*ent.MediaFile{{ID: 1, Path: file}}, nil).Once()
			storeMock.DeleteMovie(
				mock.MatchedBy(
					func(c context.Context) bool { return c.Err() == nil },
				),
				uint32(7),
			).Return(nil).Once()
			fetchMock.Remove("movies", uint32(7)).Return(nil).Once()
			refreshed := expectRefresh(root)

			Expect(
				svc.Delete(ctx, 7, DeleteOptions{DeleteFiles: true}),
			).To(Succeed())
			Expect(file).NotTo(BeAnExistingFile())
			Eventually(refreshed).Should(BeClosed())
		})

		// The records name no movie once the row is gone, so the torrents are
		// read first; and a removal started before the delete would leave a
		// movie whose delete then failed without its torrents.
		It("lists the torrents before the delete and removes them after", func() {
			torrents := []db.TorrentRef{{Client: "qb", Hash: "H"}}
			listed := downloadMock.TitleTorrents(
				mock.Anything, db.TitleMovie, uint32(7),
			).Return(torrents).Once()
			storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(7)).
				Return(nil, nil).Once()
			deleted := storeMock.DeleteMovie(mock.Anything, uint32(7)).
				Return(nil).Once().NotBefore(listed)
			fetchMock.Remove("movies", uint32(7)).Return(nil).Once()
			downloadMock.RemoveTitleTorrents(mock.Anything, torrents).
				Return().Once().NotBefore(deleted)

			Expect(
				svc.Delete(ctx, 7, DeleteOptions{DeleteFiles: true}),
			).To(Succeed())
		})

		It("leaves the torrents alone when the delete fails", func() {
			downloadMock.TitleTorrents(mock.Anything, db.TitleMovie, uint32(7)).
				Return([]db.TorrentRef{{Client: "qb", Hash: "H"}}).Once()
			storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(7)).
				Return(nil, nil).Once()
			storeMock.DeleteMovie(mock.Anything, uint32(7)).
				Return(errors.New("locked")).Once()

			Expect(
				svc.Delete(ctx, 7, DeleteOptions{DeleteFiles: true}),
			).To(MatchError(ContainSubstring("locked")))
		})

		It("maps NotFound to a domain not-found error", func() {
			storeMock.DeleteMovie(mock.Anything, uint32(99)).
				Return(&ent.NotFoundError{}).Once()

			err := svc.Delete(ctx, 99, DeleteOptions{})
			Expect(err).To(MatchError(ContainSubstring("movie 99 not found")))
		})

		It("wraps generic delete errors", func() {
			deleteErr := errors.New("delete blew up")
			storeMock.DeleteMovie(mock.Anything, uint32(1)).Return(deleteErr).Once()

			err := svc.Delete(ctx, 1, DeleteOptions{})
			Expect(err).To(MatchError(ContainSubstring("delete movie")))
			Expect(err).To(MatchError(deleteErr))
		})
	})

	Describe("RefreshStale", func() {
		BeforeEach(func() {
			// Region empty → refreshOne skips the digital-release lookup,
			// so existing GetMovie+UpdateMovieMetadata-only assertions stay
			// valid without needing additional FetchReleaseInfo mocks.
			configtest.Setup(map[string]any{
				"metadata": map[string]any{"tmdb_region": ""},
			})
		})
		It("noops when no stale movies exist", func() {
			storeMock.PeopleWithPhotos(mock.Anything, db.CastOwnerMovie).
				Return(nil, nil).
				Once()
			storeMock.ListMoviesStaleSince(mock.Anything, mock.AnythingOfType("time.Time")).
				Return(nil, nil).
				Once()
			Expect(svc.RefreshStale(ctx)).To(Succeed())
		})

		It("updates title/year/overview via UpdateMovieMetadata", func() {
			storeMock.PeopleWithPhotos(mock.Anything, db.CastOwnerMovie).
				Return(nil, nil).
				Once()
			old := &ent.Movie{ID: 1, TmdbID: 42, Title: "Old", Year: 2023}
			storeMock.ListMoviesStaleSince(mock.Anything, mock.AnythingOfType("time.Time")).
				Return([]*ent.Movie{old}, nil).
				Once()
			metaMock.GetMovie(mock.Anything, uint32(42)).
				Return(&metadata.MovieDetails{
					TMDBID:        42,
					Title:         "New",
					OriginalTitle: "Nouveau",
					Year:          2024,
					Overview:      "fresh",
				}, nil).
				Once()
			storeMock.ClearChange(mock.Anything, db.ChangeOwner{Type: db.ChangeOwnerMovie, ID: 1}, metadatachange.KindMovieRemoved).
				Return(nil).
				Once()
			storeMock.UpdateMovieMetadata(
				mock.Anything, uint32(1), db.UpdateMovieMetadataParams{
					Title:         "New",
					OriginalTitle: "Nouveau",
					Overview:      "fresh",
					Year:          2024,
				},
			).Return(nil).Once()
			Expect(svc.RefreshStale(ctx)).To(Succeed())
		})

		It("skips a movie on provider error and continues with the rest", func() {
			storeMock.PeopleWithPhotos(mock.Anything, db.CastOwnerMovie).
				Return(nil, nil).
				Once()
			m1 := &ent.Movie{ID: 1, TmdbID: 1, Title: "A"}
			m2 := &ent.Movie{ID: 2, TmdbID: 2, Title: "B"}
			storeMock.ListMoviesStaleSince(mock.Anything, mock.AnythingOfType("time.Time")).
				Return([]*ent.Movie{m1, m2}, nil).
				Once()
			metaMock.GetMovie(mock.Anything, uint32(1)).
				Return(nil, errors.New("tmdb 404")).Once()
			metaMock.GetMovie(mock.Anything, uint32(2)).
				Return(&metadata.MovieDetails{
					TMDBID:        2,
					Title:         "B",
					OriginalTitle: "B",
					Year:          2024,
				}, nil).
				Once()
			storeMock.ClearChange(mock.Anything, db.ChangeOwner{Type: db.ChangeOwnerMovie, ID: 2}, metadatachange.KindMovieRemoved).
				Return(nil).
				Once()
			storeMock.UpdateMovieMetadata(
				mock.Anything, uint32(2), db.UpdateMovieMetadataParams{
					Title:         "B",
					OriginalTitle: "B",
					Year:          2024,
				},
			).Return(nil).Once()
			Expect(svc.RefreshStale(ctx)).To(Succeed())
		})

		It(
			"records a movie TMDB no longer knows instead of failing every day",
			func() {
				storeMock.PeopleWithPhotos(mock.Anything, db.CastOwnerMovie).
					Return(nil, nil).
					Once()
				storeMock.ListMoviesStaleSince(mock.Anything, mock.AnythingOfType("time.Time")).
					Return([]*ent.Movie{{ID: 3, TmdbID: 9}}, nil).
					Once()
				metaMock.GetMovie(mock.Anything, uint32(9)).
					Return(nil, metadata.ErrNotFound).Once()
				storeMock.ReportChange(mock.Anything, db.ChangeOwner{Type: db.ChangeOwnerMovie, ID: 3},
					metadatachange.KindMovieRemoved, "", map[string]any(nil)).
					Return(nil).
					Once()
				Expect(svc.RefreshStale(ctx)).To(Succeed())
			},
		)

		It("returns the DB error when ListMoviesStaleSince fails", func() {
			storeMock.ListMoviesStaleSince(mock.Anything, mock.AnythingOfType("time.Time")).
				Return(nil, errors.New("db down")).
				Once()
			err := svc.RefreshStale(ctx)
			Expect(err).To(MatchError(ContainSubstring("db down")))
		})
	})

	Describe("Reidentify", func() {
		It("rejects a zero tmdb id before touching the store", func() {
			_, err := svc.Reidentify(ctx, 7, 0)
			Expect(err).To(MatchError(ErrInvalidTMDBID))
		})

		It("rejects re-identifying onto the id the row already has", func() {
			storeMock.FindMovieByID(mock.Anything, uint32(7)).
				Return(&ent.Movie{ID: 7, TmdbID: 603}, nil).Once()

			_, err := svc.Reidentify(ctx, 7, 603)
			Expect(err).To(MatchError(ErrSameTMDBID))
		})

		It("refuses when the target title is already in the library", func() {
			storeMock.FindMovieByID(mock.Anything, uint32(7)).
				Return(&ent.Movie{ID: 7, TmdbID: 603}, nil).Once()
			storeMock.FindMovieByTMDBID(mock.Anything, uint32(604)).
				Return(&ent.Movie{ID: 40, TmdbID: 604}, nil).Once()

			_, err := svc.Reidentify(ctx, 7, 604)
			Expect(err).To(MatchError(ErrMovieExists))
		})

		It("swaps the id and refreshes metadata from the new title", func() {
			storeMock.FindMovieByID(mock.Anything, uint32(7)).
				Return(&ent.Movie{ID: 7, TmdbID: 603, Title: "The Matrix"}, nil).
				Once()
			storeMock.FindMovieByTMDBID(mock.Anything, uint32(604)).
				Return(nil, &ent.NotFoundError{}).Once()
			storeMock.SetMovieTMDBID(mock.Anything, uint32(7), uint32(604)).
				Return(nil).Once()
			// Proves the refresh reads the *new* id, not the one the row was
			// loaded with — the whole point of the swap.
			metaMock.GetMovie(mock.Anything, uint32(604)).
				Return(&metadata.MovieDetails{
					TMDBID:        604,
					Title:         "The Matrix Reloaded",
					OriginalTitle: "The Matrix Reloaded",
					Year:          2003,
				}, nil).Once()
			storeMock.ClearChange(mock.Anything, db.ChangeOwner{Type: db.ChangeOwnerMovie, ID: 7}, metadatachange.KindMovieRemoved).
				Return(nil).
				Once()
			storeMock.UpdateMovieMetadata(
				mock.Anything, uint32(7), db.UpdateMovieMetadataParams{
					Title:         "The Matrix Reloaded",
					OriginalTitle: "The Matrix Reloaded",
					Year:          2003,
				},
			).Return(nil).Once()
			storeMock.FindMovieByID(mock.Anything, uint32(7)).
				Return(&ent.Movie{
					ID: 7, TmdbID: 604, Title: "The Matrix Reloaded", Year: 2003,
				}, nil).Once()

			m, err := svc.Reidentify(ctx, 7, 604)
			Expect(err).ToNot(HaveOccurred())
			Expect(m.TmdbID).To(Equal(uint32(604)))
			Expect(m.Title).To(Equal("The Matrix Reloaded"))
		})

		It(
			"surfaces a failed refresh rather than leaving the row half-repaired",
			func() {
				storeMock.FindMovieByID(mock.Anything, uint32(7)).
					Return(&ent.Movie{ID: 7, TmdbID: 603}, nil).Once()
				storeMock.FindMovieByTMDBID(mock.Anything, uint32(604)).
					Return(nil, &ent.NotFoundError{}).Once()
				storeMock.SetMovieTMDBID(mock.Anything, uint32(7), uint32(604)).
					Return(nil).Once()
				metaMock.GetMovie(mock.Anything, uint32(604)).
					Return(nil, errors.New("tmdb down")).Once()

				_, err := svc.Reidentify(ctx, 7, 604)
				Expect(
					err,
				).To(MatchError(ContainSubstring("refresh after re-identify")))
			},
		)
	})

	Describe("RefreshOne", func() {
		It("maps NotFound to ErrMovieNotFound", func() {
			storeMock.FindMovieByID(mock.Anything, uint32(99)).
				Return(nil, &ent.NotFoundError{}).Once()

			_, err := svc.RefreshOne(ctx, 99)
			Expect(err).To(MatchError(ErrMovieNotFound))
			Expect(err).To(MatchError(ContainSubstring("movie 99")))
		})

		It("wraps generic store errors without the not-found sentinel", func() {
			storeErr := errors.New("query fail")
			storeMock.FindMovieByID(mock.Anything, uint32(1)).
				Return(nil, storeErr).Once()

			_, err := svc.RefreshOne(ctx, 1)
			Expect(err).To(MatchError(ContainSubstring("get movie")))
			Expect(err).To(MatchError(storeErr))
			Expect(err).NotTo(MatchError(ErrMovieNotFound))
		})

		It("returns the reloaded row after refreshing metadata", func() {
			storeMock.FindMovieByID(mock.Anything, uint32(7)).
				Return(&ent.Movie{ID: 7, TmdbID: 42, Title: "Old", Year: 2023}, nil).
				Once()
			metaMock.GetMovie(mock.Anything, uint32(42)).
				Return(&metadata.MovieDetails{
					TMDBID:        42,
					Title:         "New",
					OriginalTitle: "Nouveau",
					Year:          2024,
				}, nil).
				Once()
			storeMock.ClearChange(mock.Anything, db.ChangeOwner{Type: db.ChangeOwnerMovie, ID: 7}, metadatachange.KindMovieRemoved).
				Return(nil).
				Once()
			storeMock.UpdateMovieMetadata(
				mock.Anything, uint32(7), db.UpdateMovieMetadataParams{
					Title:         "New",
					OriginalTitle: "Nouveau",
					Year:          2024,
				},
			).Return(nil).Once()
			storeMock.FindMovieByID(mock.Anything, uint32(7)).
				Return(&ent.Movie{ID: 7, TmdbID: 42, Title: "New", Year: 2024}, nil).
				Once()

			m, err := svc.RefreshOne(ctx, 7)
			Expect(err).NotTo(HaveOccurred())
			Expect(m).NotTo(BeNil())
			Expect(m.Title).To(Equal("New"))
		})
	})

	Describe("DeleteFile", func() {
		underMovieRoot := func(name string) string {
			return filepath.Join(config.Get().Library.MoviePath, name)
		}

		It("refuses a file outside the library root and keeps its row", func() {
			storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(3)).
				Return([]*ent.MediaFile{{ID: 7, Path: "/elsewhere/escaped.mkv"}}, nil).
				Once()

			err := svc.DeleteFile(ctx, 3, 7, DeleteFileOptions{})
			Expect(err).To(MatchError(library.ErrOutsideRoot))
		})

		It(
			"deletes the file, reverts the movie, and removes the torrent when asked",
			func() {
				storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(3)).
					Return([]*ent.MediaFile{
						{ID: 7, Path: underMovieRoot("does-not-exist.mkv")},
					}, nil).
					Once()
				storeMock.DeleteMediaFileAndRevertMovie(mock.Anything, uint32(7), uint32(3)).
					Return(nil).
					Once()
				storeMock.LatestImportedRecordForMovie(mock.Anything, uint32(3)).
					Return(&ent.DownloadRecord{TorrentHash: "H", DownloadClientName: "qb"}, nil).
					Once()
				downloadMock.RemoveTorrent(mock.Anything, "qb", "H", false).
					Return(nil).
					Once()
				refreshed := expectRefresh(config.Get().Library.MoviePath)

				err := svc.DeleteFile(
					ctx,
					3,
					7,
					DeleteFileOptions{RemoveTorrent: true},
				)
				Expect(err).ToNot(HaveOccurred())
				Eventually(refreshed).Should(BeClosed())
			},
		)

		It("skips torrent removal when not requested", func() {
			storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(3)).
				Return([]*ent.MediaFile{
					{ID: 7, Path: underMovieRoot("does-not-exist.mkv")},
				}, nil).
				Once()
			storeMock.DeleteMediaFileAndRevertMovie(mock.Anything, uint32(7), uint32(3)).
				Return(nil).
				Once()
			refreshed := expectRefresh(config.Get().Library.MoviePath)

			err := svc.DeleteFile(ctx, 3, 7, DeleteFileOptions{RemoveTorrent: false})
			Expect(err).ToNot(HaveOccurred())
			Eventually(refreshed).Should(BeClosed())
		})

		It("refuses a file id that is another title's and deletes nothing", func() {
			storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(3)).
				Return([]*ent.MediaFile{{ID: 7, Path: underMovieRoot("own.mkv")}}, nil).
				Once()

			err := svc.DeleteFile(ctx, 3, 9, DeleteFileOptions{RemoveTorrent: true})
			Expect(err).To(MatchError(ErrMediaFileNotFound))
		})

		It("keeps the row of a file that could not be removed", func() {
			// A folder with something in it: os.Remove refuses it.
			stuck := underMovieRoot("stuck.mkv")
			Expect(os.MkdirAll(filepath.Join(stuck, "inside"), 0o750)).To(Succeed())
			storeMock.ListMediaFilesByMovieID(mock.Anything, uint32(3)).
				Return([]*ent.MediaFile{{ID: 7, Path: stuck}}, nil).
				Once()

			Expect(svc.DeleteFile(ctx, 3, 7, DeleteFileOptions{})).NotTo(Succeed())
		})
	})
})
