package web

import (
	"context"
	"fmt"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	entmovie "github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/internal/db"
)

var _ = Describe(
	"A title's status links to its download",
	Label("e2e"),
	Ordered,
	func() {
		var movieID, showID, oldest uint32

		BeforeAll(func() {
			ctx := context.Background()
			var last uint32
			record := func(p db.CreateDownloadRecordParams) {
				GinkgoHelper()
				p.Size = 1 << 30
				if p.Status == "" {
					p.Status = downloadrecord.StatusDownloading
				}
				rec, err := app.Store.CreateDownloadRecord(ctx, p)
				Expect(err).NotTo(HaveOccurred())
				last = rec.ID
			}

			movie, err := app.Store.CreateMovie(ctx, db.CreateMovieParams{
				Title: "Pointed Flick", OriginalTitle: "Pointed Flick", Year: 2024,
				TmdbID: 881001, Status: entmovie.StatusDownloading,
			})
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(
				func() { Expect(app.Store.DeleteMovie(ctx, movie.ID, nil)).To(Succeed()) },
			)
			movieID = movie.ID
			// One more than a history page holds, the oldest first.
			for i := range 51 {
				record(db.CreateDownloadRecordParams{
					Title:   fmt.Sprintf("Pointed.Flick.2024.720p-GRP%02d", i),
					MovieID: movie.ID, Status: downloadrecord.StatusFailed,
				})
				if i == 0 {
					oldest = last
				}
			}
			record(db.CreateDownloadRecordParams{
				Title: "Pointed.Flick.2024.1080p-GRP", MovieID: movie.ID,
			})

			// An episode with no air date reads as unaired, whatever its status.
			aired := time.Now().AddDate(0, -1, 0)
			episodes := []db.EpisodeSeed{
				{Number: 1, Title: "One", AirDate: &aired},
				{Number: 2, Title: "Two", AirDate: &aired},
			}
			show, err := app.Store.CreateTVShow(ctx, db.CreateTVShowParams{
				Title: "Pointed Show", Year: 2024, TvdbID: 881002,
				Seasons: []db.SeasonSeed{
					{Number: 1, Episodes: episodes}, {Number: 2, Episodes: episodes},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(
				func() { Expect(app.Store.DeleteTVShow(ctx, show.ID, nil)).To(Succeed()) },
			)
			showID = show.ID
			for _, season := range show.Edges.Seasons {
				var ids []uint32
				for _, ep := range season.Edges.Episodes {
					ids = append(ids, ep.ID)
					Expect(
						app.Store.SetEpisodeStatus(
							ctx,
							ep.ID,
							episode.StatusDownloading,
						),
					).
						To(Succeed())
					if season.Number == 1 {
						record(db.CreateDownloadRecordParams{
							Title: fmt.Sprintf(
								"Pointed.Show.S01E%02d.1080p-GRP",
								ep.Number,
							),
							EpisodeID: ep.ID,
							Scope:     downloadrecord.ScopeEpisode,
						})
					}
				}
				if season.Number == 2 {
					record(db.CreateDownloadRecordParams{
						Title:      "Pointed.Show.S02.1080p-GRP",
						EpisodeID:  ids[0],
						EpisodeIDs: ids,
						Scope:      downloadrecord.ScopeSeason,
					})
				}
			}

			// The server answers the queue from a two-second snapshot.
			Eventually(func() []uint32 {
				var queue struct {
					Items []struct {
						ID uint32 `json:"id"`
					} `json:"items"`
				}
				Expect(apiDo(http.MethodGet, "/api/v1/activity/queue", nil, &queue)).
					To(Equal(http.StatusOK))
				ids := make([]uint32, 0, len(queue.Items))
				for _, it := range queue.Items {
					ids = append(ids, it.ID)
				}
				return ids
			}).WithTimeout(5 * time.Second).Should(ContainElement(last))
		})

		const link = `a[href^="/activity?"]`
		const openRow = `tr[aria-expanded=true]`

		It("opens a movie's download", func() {
			page := newSessionPage(fmt.Sprintf("/movies/%d", movieID))
			visibleElement(page, link).MustClick()
			Expect(
				visibleElement(page, openRow).MustText(),
			).To(ContainSubstring("Pointed Flick"))
		})

		It("opens the season pack from an episode it covers", func() {
			page := newSessionPage(
				fmt.Sprintf("/series/%d?tab=episodes&season=2", showID),
			)
			visibleElement(page, `tbody tr:nth-child(2) `+link).MustClick()
			Expect(
				visibleElement(page, openRow).MustText(),
			).To(ContainSubstring("Season 02"))
		})

		It(
			"searches the queue for a season's downloads when it has several",
			func() {
				page := newSessionPage(
					fmt.Sprintf("/series/%d?tab=episodes&season=1", showID),
				)
				// The first link is the season's count, above the episodes.
				count := visibleElement(page, link)
				Expect(count.MustText()).To(ContainSubstring("2 downloading"))
				count.MustClick()
				Eventually(func() int {
					return len(visibleElements(page, `tbody tr[aria-expanded]`))
				}).WithTimeout(5 * time.Second).Should(Equal(2))
				Expect(visibleElements(page, openRow)).To(BeEmpty())
			},
		)

		It("opens an event's download from the title's history", func() {
			page := newSessionPage(fmt.Sprintf("/movies/%d?tab=history", movieID))
			event := `li:nth-child(2) a[title="Open download"]`
			visibleElement(page, event).MustClick()
			Expect(
				visibleElement(page, openRow).MustText(),
			).To(ContainSubstring("GRP50"))
			expectPath(page, fmt.Sprintf("download=%d", oldest+50))
			Expect(page.MustInfo().URL).To(ContainSubstring("view=history"))
		})

		It("opens a download further back than the loaded history", func() {
			page := newSessionPage(fmt.Sprintf("/activity?download=%d", oldest))
			Expect(
				visibleElement(page, openRow).MustText(),
			).To(ContainSubstring("GRP00"))
		})

		It("says so when the download is gone", func() {
			page := newSessionPage("/activity?download=999999")
			expectToast(page, "That download is gone.")
			expectPath(page, "/activity")
		})
	},
)
