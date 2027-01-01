package rss

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/rss/mocks"
)

// The held-download dialog's "Search for a replacement" promises the rejected
// release is not grabbed again. These run the real resolve path
// (FailHeldDownloadRecord) and then the next automatic search against it.
var _ = Describe("rejected releases", Label("integration", "rss"), func() {
	const (
		bad  = "Fight.Club.1999.1080p.BluRay.x264-BAD"
		good = "Fight.Club.1999.1080p.WEB-DL.x264-GOOD"
	)

	var (
		ctx      context.Context
		dbClient *ent.Client
		store    *db.DB
	)

	BeforeEach(func() {
		ctx = context.Background()
		var err error
		dbClient, err = db.Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { dbClient.Close() })
		store = db.New(dbClient)
	})

	reject := func(p db.CreateDownloadRecordParams) {
		GinkgoHelper()
		p.Status = downloadrecord.StatusImporting
		rec, err := store.CreateDownloadRecord(ctx, p)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.HoldDownloadRecord(ctx, rec.ID, []schema.HoldReason{{
			File: "/dl/f.mkv", Check: "codec", Expected: "hevc", Actual: "h264",
		}})).To(Succeed())
		Expect(store.FailHeldDownloadRecord(
			ctx,
			rec.ID,
			downloadrecord.RejectedReasonHeld,
			"rejected by user (re-grab)",
			true,
		)).To(Succeed())
	}

	// The rejected release is the one a search would pick: it outscores the
	// other on seeders alone.
	results := func(badHash string) []indexer.SearchResult {
		return []indexer.SearchResult{
			{
				Title:    bad,
				InfoHash: badHash,
				Download: "magnet:bad",
				Size:     1000,
				Seeders:  500,
			},
			{
				Title:    good,
				InfoHash: "good",
				Download: "magnet:good",
				Size:     1000,
				Seeders:  10,
			},
		}
	}
	titled := func(title string) any {
		return mock.MatchedBy(func(r indexer.SearchResult) bool {
			return r.Title == title
		})
	}

	Describe("the movie missing search", func() {
		var (
			m        *ent.Movie
			indexerM *mocks.MockIndexerSearcher
			dlM      *mocks.MockDownloader
		)

		BeforeEach(func() {
			var err error
			m, err = dbClient.Movie.Create().
				SetTitle("Fight Club").SetOriginalTitle("Fight Club").
				SetYear(1999).SetTmdbID(550).
				SetStatus(movie.StatusDownloading).
				Save(ctx)
			Expect(err).NotTo(HaveOccurred())
			reject(db.CreateDownloadRecordParams{
				Title: bad, Size: 1000, TorrentHash: "bad", MovieID: m.ID,
				DownloadClientName: "qbit",
			})
			indexerM = mocks.NewMockIndexerSearcher(GinkgoT())
			dlM = mocks.NewMockDownloader(GinkgoT())
		})

		It("grabs the next-best release instead of the rejected one", func() {
			indexerM.EXPECT().
				SearchMovie(mock.Anything, mock.Anything, mock.Anything, uint32(550), mock.Anything).
				Return(results("BAD"), nil)
			dlM.EXPECT().Grab(mock.Anything, titled(good), m.ID).
				Return(&ent.DownloadRecord{}, nil)

			Expect(newTestSearcher(dbClient, indexerM, dlM).Run(ctx)).To(Succeed())
		})

		It("matches a result that carries no hash by its title", func() {
			indexerM.EXPECT().
				SearchMovie(mock.Anything, mock.Anything, mock.Anything, uint32(550), mock.Anything).
				Return(results(""), nil)
			dlM.EXPECT().Grab(mock.Anything, titled(good), m.ID).
				Return(&ent.DownloadRecord{}, nil)

			Expect(newTestSearcher(dbClient, indexerM, dlM).Run(ctx)).To(Succeed())
		})

		It("grabs nothing when the rejected release is the only one", func() {
			indexerM.EXPECT().
				SearchMovie(mock.Anything, mock.Anything, mock.Anything, uint32(550), mock.Anything).
				Return(results("bad")[:1], nil)

			err := newTestSearcher(dbClient, indexerM, dlM).
				SearchOne(ctx, m)
			Expect(err).To(MatchError(ErrNoEligibleRelease))
		})
	})

	Describe("what may replace a stalled download", func() {
		titles := func(rs []indexer.SearchResult) (out []string) {
			for _, r := range rs {
				out = append(out, r.Title)
			}
			return out
		}
		record := func(id uint32) *ent.DownloadRecord {
			GinkgoHelper()
			rec, err := store.FindStallableRecord(ctx, id)
			Expect(err).NotTo(HaveOccurred())
			return rec
		}

		It("is a movie's accepted releases, without the blocked ones", func() {
			m := dbClient.Movie.Create().SetTitle("Fight Club").
				SetOriginalTitle("Fight Club").SetYear(1999).SetTmdbID(550).
				SaveX(ctx)
			reject(db.CreateDownloadRecordParams{
				Title: bad, Size: 1000, TorrentHash: "bad", MovieID: m.ID,
			})
			live, err := store.CreateDownloadRecord(
				ctx,
				db.CreateDownloadRecordParams{
					Title: "Stalled", TorrentHash: "x", MovieID: m.ID,
					Status: downloadrecord.StatusDownloading,
				},
			)
			Expect(err).NotTo(HaveOccurred())
			indexerM := mocks.NewMockIndexerSearcher(GinkgoT())
			other := indexer.SearchResult{
				Title: "Fight.Club.2012.1080p.WEB-DL.x264-REMAKE", Seeders: 9,
			}
			indexerM.EXPECT().
				SearchMovie(mock.Anything, mock.Anything, mock.Anything, uint32(550), mock.Anything).
				Return(append(results("bad"), other), nil).Once()

			got, err := newTestSearcher(dbClient, indexerM, nil).
				ReplacementReleases(ctx, record(live.ID))
			Expect(err).NotTo(HaveOccurred())
			Expect(titles(got)).To(Equal([]string{good}))
		})

		It("is only what would replace the file of a movie that has one", func() {
			m := dbClient.Movie.Create().SetTitle("Fight Club").
				SetOriginalTitle("Fight Club").SetYear(1999).SetTmdbID(550).
				SaveX(ctx)
			dbClient.MediaFile.Create().SetMovie(m).SetPath("/m/f.mkv").SetSize(1).
				SetQuality("1080p").
				SetFormat("mkv").ExecX(ctx)
			live, err := store.CreateDownloadRecord(
				ctx,
				db.CreateDownloadRecordParams{
					Title: "Upgrade", TorrentHash: "x", MovieID: m.ID,
					Status: downloadrecord.StatusDownloading,
				},
			)
			Expect(err).NotTo(HaveOccurred())
			indexerM := mocks.NewMockIndexerSearcher(GinkgoT())
			indexerM.EXPECT().
				SearchMovie(mock.Anything, mock.Anything, mock.Anything, uint32(550), mock.Anything).
				Return(results("good"), nil).Once()

			got, err := newTestSearcher(dbClient, indexerM, nil).
				ReplacementReleases(ctx, record(live.ID))
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(BeEmpty())
		})

		Describe("for a series", func() {
			var (
				ids      []uint32
				indexerM *mocks.MockTVIndexerSearcher
			)

			BeforeEach(func() {
				show, err := store.CreateTVShow(ctx, db.CreateTVShowParams{
					Title: "Show", Year: 2024, TvdbID: 4242,
					Seasons: []db.SeasonSeed{{Number: 1, Episodes: []db.EpisodeSeed{
						{Number: 1, Title: "A"}, {Number: 2, Title: "B"},
					}}},
				})
				Expect(err).NotTo(HaveOccurred())
				ids = make([]uint32, 0, 2)
				for _, e := range show.Edges.Seasons[0].Edges.Episodes {
					ids = append(ids, e.ID)
				}
				indexerM = mocks.NewMockTVIndexerSearcher(GinkgoT())
			})

			stalled := func(scope downloadrecord.Scope) *ent.DownloadRecord {
				GinkgoHelper()
				rec, err := store.CreateDownloadRecord(
					ctx,
					db.CreateDownloadRecordParams{
						Title: "Stalled", TorrentHash: "x", EpisodeID: ids[1],
						EpisodeIDs: ids, Scope: scope,
						Status: downloadrecord.StatusDownloading,
					},
				)
				Expect(err).NotTo(HaveOccurred())
				return record(rec.ID)
			}

			It("is packs of the same season for a season pack", func() {
				const pack = "Show.S01.1080p.WEB-DL.x264-GOOD"
				indexerM.EXPECT().SearchSeason(
					mock.Anything, mock.Anything, mock.Anything, uint32(4242),
					mock.Anything, uint16(1),
				).Return([]indexer.SearchResult{{Title: pack, Seeders: 1}}, nil).Once()

				got, err := NewEpisodeMissingSearcher(store, indexerM, nil).
					ReplacementReleases(ctx, stalled(downloadrecord.ScopeSeason))
				Expect(err).NotTo(HaveOccurred())
				Expect(titles(got)).To(Equal([]string{pack}))
			})

			It("is releases of the same episode for an episode", func() {
				const ep = "Show.S01E02.1080p.WEB-DL.x264-GOOD"
				indexerM.EXPECT().SearchEpisode(
					mock.Anything, mock.Anything, mock.Anything, uint32(4242),
					mock.Anything, uint16(1), uint16(2), mock.Anything,
				).Return([]indexer.SearchResult{{Title: ep, Seeders: 1}}, 0, nil).Once()

				got, err := NewEpisodeMissingSearcher(store, indexerM, nil).
					ReplacementReleases(ctx, stalled(downloadrecord.ScopeEpisode))
				Expect(err).NotTo(HaveOccurred())
				Expect(titles(got)).To(Equal([]string{ep}))
			})

			It("does not list a whole-series pack at all", func() {
				rec, err := store.CreateDownloadRecord(
					ctx,
					db.CreateDownloadRecordParams{
						Title: "Pack", TorrentHash: "y", EpisodeID: ids[0],
						Scope:  downloadrecord.ScopeSeries,
						Status: downloadrecord.StatusDownloading,
					},
				)
				Expect(err).NotTo(HaveOccurred())
				_, err = store.FindStallableRecord(ctx, rec.ID)
				Expect(ent.IsNotFound(err)).To(BeTrue())
			})
		})
	})

	Describe("the episode missing search", func() {
		const (
			badEp  = "Show.S01E01.1080p.WEB-DL.x264-BAD"
			goodEp = "Show.S01E01.1080p.WEB-DL.x264-GOOD"
		)

		It("grabs the next-best release instead of the rejected one", func() {
			aired := time.Now().AddDate(0, -1, 0)
			show, err := store.CreateTVShow(ctx, db.CreateTVShowParams{
				Title: "Show", Year: 2024, TvdbID: 4242,
				Seasons: []db.SeasonSeed{{
					Number: 1,
					Episodes: []db.EpisodeSeed{{
						Number: 1, Title: "Pilot", AirDate: &aired,
					}},
				}},
			})
			Expect(err).NotTo(HaveOccurred())
			epID := show.Edges.Seasons[0].Edges.Episodes[0].ID
			reject(db.CreateDownloadRecordParams{
				Title: badEp, Size: 1000, TorrentHash: "bad", EpisodeID: epID,
				DownloadClientName: "qbit",
			})

			indexerM := mocks.NewMockTVIndexerSearcher(GinkgoT())
			dlM := mocks.NewMockEpisodeGrabber(GinkgoT())
			indexerM.EXPECT().
				SearchEpisode(
					mock.Anything, mock.Anything, mock.Anything, uint32(4242),
					mock.Anything, uint16(1), uint16(1), mock.Anything,
				).
				Return([]indexer.SearchResult{
					{
						Title:    badEp,
						InfoHash: "bad",
						Download: "magnet:bad",
						Size:     1000,
						Seeders:  500,
					},
					{
						Title:    goodEp,
						InfoHash: "good",
						Download: "magnet:good",
						Size:     1000,
						Seeders:  10,
					},
				}, 0, nil)
			dlM.EXPECT().
				GrabEpisode(mock.Anything, titled(goodEp), epID, []uint32{epID}).
				Return(&ent.DownloadRecord{}, nil)

			Expect(NewEpisodeMissingSearcher(store, indexerM, dlM).Run(ctx)).
				To(Succeed())
		})
	})
})
