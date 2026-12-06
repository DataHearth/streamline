package movie

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	entdownloadrecord "github.com/datahearth/streamline/ent/downloadrecord"
	entmovie "github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/internal/db"
	mockdownload "github.com/datahearth/streamline/internal/download/mocks"
	mockimagecache "github.com/datahearth/streamline/internal/imagecache/mocks"
	"github.com/datahearth/streamline/internal/metadata"
	mockmeta "github.com/datahearth/streamline/internal/metadata/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/imagecachetest"
)

var _ = Describe("MovieService end-to-end", Label("integration", "movies"), func() {
	var (
		ctx     context.Context
		client  *ent.Client
		store   *db.DB
		meta    *mockmeta.MockProvider
		posters *mockimagecache.MockStore
		images  *mockimagecache.MockManager
		svc     *Service
	)

	const profileName = "HD"

	BeforeEach(func() {
		ctx = context.Background()
		var err error
		client, err = db.Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { client.Close() })
		store = db.New(client)

		meta = mockmeta.NewMockProvider(GinkgoT())
		images, posters = imagecachetest.NewMocks(GinkgoT())
		svc = NewService(store, meta, images, nil, nil)
		configtest.Setup(map[string]any{
			"metadata": map[string]any{"tmdb_region": ""},
			"quality_profiles": []map[string]any{{
				"name": profileName, "preferred_resolution": "1080p",
				"min_resolution": "720p",
			}},
			"movie_quality_default_profile":  profileName,
			"series_quality_default_profile": profileName,
		})
	})

	Describe("Add", func() {
		It(
			"persists the movie row, resolves the default profile, and dispatches poster fetch",
			func() {
				meta.EXPECT().GetMovie(mock.Anything, uint32(157336)).
					Return(&metadata.MovieDetails{
						TMDBID:        157336,
						Title:         "Interstellar",
						OriginalTitle: "Interstellar",
						Year:          2014,
						Overview:      "A team travels through a wormhole.",
						PosterPath:    "/abc.jpg",
					}, nil).Once()

				done := make(chan struct{})
				posters.EXPECT().
					Follow(mock.Anything, "movies", mock.AnythingOfType("uint32"),
						"https://image.tmdb.org/t/p/w780/abc.jpg").
					RunAndReturn(func(_ context.Context, _ string, _ uint32, _ string) error {
						close(done)
						return nil
					}).
					Once()

				m, posterPath, err := svc.Add(ctx, 157336, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(m.Title).To(Equal("Interstellar"))
				Expect(m.Year).To(Equal(uint16(2014)))
				Expect(m.Status).To(Equal(entmovie.StatusWanted))
				Expect(posterPath).To(Equal("/abc.jpg"))

				persisted, err := store.FindMovieByID(ctx, m.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(persisted.TmdbID).To(Equal(uint32(157336)))

				Eventually(done).Should(BeClosed())
			},
		)

		It("returns the digital release date it just stored", func() {
			configtest.Setup(
				map[string]any{"metadata": map[string]any{"tmdb_region": "FR"}},
			)
			drd := time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)
			meta.EXPECT().GetMovie(mock.Anything, uint32(1165369)).
				Return(&metadata.MovieDetails{
					TMDBID:        1165369,
					Title:         "La Bataille de Gaulle",
					OriginalTitle: "La Bataille de Gaulle",
					Year:          2026,
				}, nil).Once()
			meta.EXPECT().
				FetchReleaseInfo(mock.Anything, uint32(1165369), "FR").
				Return(metadata.ReleaseInfo{Digital: &drd}, nil).Once()

			m, _, err := svc.Add(ctx, 1165369, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(m.DigitalReleaseDate).NotTo(BeNil())
			Expect(m.DigitalReleaseDate.UTC()).To(Equal(drd))
		})

		It("returns ErrNoQualityProfile when no profile exists", func() {
			configtest.Setup(map[string]any{
				"quality_profiles":               []any{},
				"movie_quality_default_profile":  "",
				"series_quality_default_profile": "",
			})
			_, _, err := svc.Add(ctx, 1, "")
			Expect(err).To(MatchError(ErrNoQualityProfile))
		})

		It("rejects a duplicate add for the same TMDB id", func() {
			meta.EXPECT().GetMovie(mock.Anything, uint32(157336)).
				Return(&metadata.MovieDetails{
					TMDBID:        157336,
					Title:         "Interstellar",
					OriginalTitle: "Interstellar",
					Year:          2014,
				}, nil).Twice()

			_, _, err := svc.Add(ctx, 157336, profileName)
			Expect(err).NotTo(HaveOccurred())

			_, _, err = svc.Add(ctx, 157336, profileName)
			Expect(err).To(MatchError(ContainSubstring("already exists")))
		})

		It(
			"under concurrent adds for the same TMDB id, persists only one row",
			func() {
				const concurrency = 4
				meta.EXPECT().GetMovie(mock.Anything, uint32(99)).
					Return(&metadata.MovieDetails{
						TMDBID:        99,
						Title:         "Solo",
						OriginalTitle: "Solo",
						Year:          2018,
					}, nil).Times(concurrency)

				start := make(chan struct{})
				var wg sync.WaitGroup
				errs := make([]error, concurrency)
				for i := range concurrency {
					wg.Go(func() {
						<-start
						_, _, err := svc.Add(ctx, 99, profileName)
						errs[i] = err
					})
				}
				close(start)
				wg.Wait()

				var success, failure int
				for _, err := range errs {
					if err == nil {
						success++
						continue
					}
					if errors.Is(err, ErrNoQualityProfile) {
						Fail("unexpected ErrNoQualityProfile under concurrent add")
					}
					failure++
				}
				Expect(success).To(Equal(1))
				Expect(failure).To(Equal(concurrency - 1))

				rows, err := store.FindMoviesByTMDBIDs(ctx, []uint32{99})
				Expect(err).NotTo(HaveOccurred())
				Expect(rows).To(HaveLen(1))
			},
		)
	})

	Describe("FilterList against real schema", func() {
		seed := func(title string, tmdbID uint32, status entmovie.Status) {
			GinkgoHelper()
			_, err := store.CreateMovie(ctx, db.CreateMovieParams{
				Title: title, OriginalTitle: title, TmdbID: tmdbID, Status: status,
				QualityProfile: profileName,
			})
			Expect(err).NotTo(HaveOccurred())
		}

		BeforeEach(func() {
			seed("Alpha", 1, entmovie.StatusWanted)
			seed("Beta", 2, entmovie.StatusWanted)
			seed("Charlie", 3, entmovie.StatusWanted)
			seed("Delta", 4, entmovie.StatusAvailable)
		})

		It("filters by status, sorts by title asc, paginates", func() {
			items, _, total, err := svc.FilterList(ctx, FilterParams{
				Status: string(entmovie.StatusWanted),
				Sort:   "title", Order: "asc",
				Page: 1, Limit: 2,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(total).To(Equal(uint32(3)))
			Expect(items).To(HaveLen(2))
			Expect(items[0].Title).To(Equal("Alpha"))
			Expect(items[1].Title).To(Equal("Beta"))
		})

		It("defaults page=1 limit=20 when zero", func() {
			items, _, total, err := svc.FilterList(ctx, FilterParams{})
			Expect(err).NotTo(HaveOccurred())
			Expect(total).To(Equal(uint32(4)))
			Expect(items).To(HaveLen(4))
		})

		It("returns the second page when paged", func() {
			items, _, total, err := svc.FilterList(ctx, FilterParams{
				Status: string(entmovie.StatusWanted),
				Sort:   "title", Order: "asc",
				Page: 2, Limit: 2,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(total).To(Equal(uint32(3)))
			Expect(items).To(HaveLen(1))
			Expect(items[0].Title).To(Equal("Charlie"))
		})
	})

	Describe("Counts against real schema", func() {
		It("aggregates counts across statuses", func() {
			_, err := store.CreateMovie(ctx, db.CreateMovieParams{
				Title:          "A",
				OriginalTitle:  "A",
				TmdbID:         1,
				Status:         entmovie.StatusWanted,
				QualityProfile: profileName,
			})
			Expect(err).NotTo(HaveOccurred())
			_, err = store.CreateMovie(ctx, db.CreateMovieParams{
				Title:          "B",
				OriginalTitle:  "B",
				TmdbID:         2,
				Status:         entmovie.StatusDownloading,
				QualityProfile: profileName,
			})
			Expect(err).NotTo(HaveOccurred())
			_, err = store.CreateMovie(ctx, db.CreateMovieParams{
				Title:          "C",
				OriginalTitle:  "C",
				TmdbID:         3,
				Status:         entmovie.StatusAvailable,
				QualityProfile: profileName,
			})
			Expect(err).NotTo(HaveOccurred())
			_, err = store.CreateMovie(ctx, db.CreateMovieParams{
				Title:          "D",
				OriginalTitle:  "D",
				TmdbID:         4,
				Status:         entmovie.StatusFailed,
				QualityProfile: profileName,
			})
			Expect(err).NotTo(HaveOccurred())

			c, err := svc.Counts(ctx, FilterParams{})
			Expect(err).NotTo(HaveOccurred())
			Expect(c.Total).To(Equal(4))
			Expect(c.Wanted).To(Equal(1))
			Expect(c.Downloading).To(Equal(1))
			Expect(c.Available).To(Equal(1))
			Expect(c.Failed).To(Equal(1))
			// All four were just created → the trend rises to the total today.
			Expect(c.Trend).To(HaveLen(trendDays))
			Expect(c.Trend[trendDays-1]).To(Equal(4))
			Expect(sort.IntsAreSorted(c.Trend)).To(BeTrue())
		})
	})

	Describe("RefreshStale", func() {
		BeforeEach(func() {
			configtest.Setup(map[string]any{
				"metadata": map[string]any{
					"tmdb_api_key": "test-key",
					"language":     "en",
					"tmdb_region":  "US",
				},
			})
		})

		It("refreshes metadata and persists the digital release date", func() {
			m, err := store.CreateMovie(ctx, db.CreateMovieParams{
				Title: "Old Title", OriginalTitle: "Old Title",
				Year: 2020, TmdbID: 555,
				Status: entmovie.StatusWanted, QualityProfile: profileName,
			})
			Expect(err).NotTo(HaveOccurred())

			// Force the row past the refresh cutoff window so RefreshStale
			// considers it.
			past := time.Now().Add(-48 * time.Hour)
			_, err = client.Movie.UpdateOneID(m.ID).
				SetUpdateTime(past).Save(ctx)
			Expect(err).NotTo(HaveOccurred())

			drd := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)
			meta.EXPECT().GetMovie(mock.Anything, uint32(555)).
				Return(&metadata.MovieDetails{
					TMDBID:        555,
					Title:         "New Title",
					OriginalTitle: "New Title",
					Year:          2020,
				}, nil).Once()
			meta.EXPECT().
				FetchReleaseInfo(mock.Anything, uint32(555), "US").
				Return(metadata.ReleaseInfo{Digital: &drd}, nil).Once()

			Expect(svc.RefreshStale(ctx)).To(Succeed())

			refreshed, err := store.FindMovieByID(ctx, m.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(refreshed.Title).To(Equal("New Title"))
			Expect(refreshed.DigitalReleaseDate).NotTo(BeNil())
			Expect(refreshed.DigitalReleaseDate.UTC()).To(Equal(drd))
		})

		It(
			"leaves digital_release_date untouched when the TMDB lookup errors",
			func() {
				m, err := store.CreateMovie(ctx, db.CreateMovieParams{
					Title: "Stable", OriginalTitle: "Stable",
					Year: 2021, TmdbID: 777,
					Status: entmovie.StatusWanted, QualityProfile: profileName,
				})
				Expect(err).NotTo(HaveOccurred())
				past := time.Now().Add(-48 * time.Hour)
				_, err = client.Movie.UpdateOneID(m.ID).
					SetUpdateTime(past).Save(ctx)
				Expect(err).NotTo(HaveOccurred())

				meta.EXPECT().GetMovie(mock.Anything, uint32(777)).
					Return(&metadata.MovieDetails{
						TMDBID:        777,
						Title:         "Stable",
						OriginalTitle: "Stable",
						Year:          2021,
					}, nil).Once()
				meta.EXPECT().
					FetchReleaseInfo(mock.Anything, uint32(777), "US").
					Return(metadata.ReleaseInfo{}, errors.New("boom")).Once()

				Expect(svc.RefreshStale(ctx)).To(Succeed())

				refreshed, err := store.FindMovieByID(ctx, m.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(refreshed.DigitalReleaseDate).To(BeNil())
			},
		)
	})

	Describe("Delete against real schema", func() {
		It(
			"cascades to the movie's media files and keeps its download records",
			func() {
				m, err := store.CreateMovie(ctx, db.CreateMovieParams{
					Title: "Doomed", OriginalTitle: "Doomed", Year: 2019,
					TmdbID: 4242, Status: entmovie.StatusAvailable,
					QualityProfile: profileName,
				})
				Expect(err).NotTo(HaveOccurred())

				// Under the library root: RemoveMediaFile refuses a path outside it.
				root := GinkgoT().TempDir()
				configtest.Setup(map[string]any{
					"library": map[string]any{"movie_path": root},
				})
				file := filepath.Join(root, "Doomed (2019)", "Doomed.mkv")
				Expect(os.MkdirAll(filepath.Dir(file), 0o755)).To(Succeed())
				Expect(os.WriteFile(file, []byte("payload"), 0o644)).To(Succeed())
				_, err = store.CreateMediaFile(ctx, db.CreateMediaFileParams{
					MovieID: m.ID, Path: file, Size: 7,
				})
				Expect(err).NotTo(HaveOccurred())
				rec, err := store.CreateDownloadRecord(
					ctx,
					db.CreateDownloadRecordParams{
						Title: "Doomed.2019.1080p", MovieID: m.ID, Size: 7,
						Status:      entdownloadrecord.StatusCompleted,
						TorrentHash: "H", DownloadClientName: "qb",
					},
				)
				Expect(err).NotTo(HaveOccurred())

				images.EXPECT().Remove("movies", m.ID).Return(nil).Once()
				// The listing is read from the real store; what it finds is what
				// the removal is handed once the movie is gone.
				dl := mockdownload.NewMockDownloader(GinkgoT())
				svc.download = dl
				torrents := []db.TorrentRef{{Client: "qb", Hash: "H"}}
				dl.EXPECT().TitleTorrents(mock.Anything, db.TitleMovie, m.ID).
					RunAndReturn(func(
						ctx context.Context, kind db.TitleKind, id uint32,
					) []db.TorrentRef {
						refs, err := store.TitleTorrents(ctx, kind, id)
						Expect(err).NotTo(HaveOccurred())
						return refs
					}).Once()
				dl.EXPECT().
					RemoveTitleTorrents(mock.Anything, torrents).
					Return().
					Once()

				Expect(svc.Delete(ctx, m.ID, DeleteOptions{DeleteFiles: true})).
					To(Succeed())

				_, err = store.FindMovieByID(ctx, m.ID)
				Expect(ent.IsNotFound(err)).To(BeTrue())
				Expect(file).NotTo(BeAnExistingFile())
				Expect(client.MediaFile.Query().Count(ctx)).To(Equal(0))
				// The record stays, filed under no movie: its hash is what keeps
				// the torrent out of the adoption pass.
				kept := client.DownloadRecord.GetX(ctx, rec.ID)
				Expect(kept.Status).To(Equal(entdownloadrecord.StatusCompleted))
				Expect(kept.QueryMovie().Exist(ctx)).To(BeFalse())
			},
		)
	})

	Describe("AnnotateTMDBResults against real schema", func() {
		It("flags rows whose tmdb_id matches an existing movie", func() {
			_, err := store.CreateMovie(ctx, db.CreateMovieParams{
				Title: "Existing", OriginalTitle: "Existing",
				TmdbID: 200, Status: entmovie.StatusWanted,
				QualityProfile: profileName,
			})
			Expect(err).NotTo(HaveOccurred())

			out, err := svc.AnnotateTMDBResults(ctx, []metadata.MovieResult{
				{TMDBID: 100, Title: "New"},
				{TMDBID: 200, Title: "Existing"},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(HaveLen(2))
			Expect(out[0].AlreadyAdded).To(BeFalse())
			Expect(out[1].AlreadyAdded).To(BeTrue())
		})
	})
})
