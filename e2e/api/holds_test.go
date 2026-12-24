package api

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediaevent"
	entmovie "github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/events"
)

var _ = Describe("REST API held downloads", Label("e2e"), func() {
	// always_ask is the one hold reason that needs no probe, which is what lets
	// this flow run whether or not the runner has ffprobe.
	alwaysAsk := func(on bool) {
		GinkgoHelper()
		resp := patch("/api/v1/config/library", adminAuth, map[string]any{
			"probe": map[string]any{"always_ask": on},
		})
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
	}

	// The source below is a sparse file, not media, so a runner that *does*
	// have ffprobe probes it, fails, and holds for `corrupt` — which is
	// reported alone, displacing the always_ask reason this spec asserts on.
	// The importer reads ffmpeg.enabled per import, so turning it off here
	// pins the outcome instead of leaving it to what the runner happens to
	// have installed (the devshell ships ffmpeg for the transcode e2e).
	ffmpegEnabled := func(on bool) {
		GinkgoHelper()
		resp := patch("/api/v1/config/ffmpeg", adminAuth, map[string]any{
			"enabled": on,
		})
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
	}

	queueStatus := func(id uint32) (string, []string) {
		GinkgoHelper()
		resp := get("/api/v1/activity/queue", adminAuth)
		defer resp.Body.Close()
		var queue struct {
			Items []struct {
				Id          uint32 `json:"id"`
				Status      string `json:"status"`
				HoldReasons []struct {
					Check string `json:"check"`
				} `json:"hold_reasons"`
			} `json:"items"`
		}
		decode(resp, &queue)
		for _, it := range queue.Items {
			if it.Id != id {
				continue
			}
			checks := make([]string, 0, len(it.HoldReasons))
			for _, r := range it.HoldReasons {
				checks = append(checks, r.Check)
			}
			return it.Status, checks
		}
		return "", nil
	}

	It("holds an import for review and imports it on resolve", func() {
		alwaysAsk(true)
		DeferCleanup(func() { alwaysAsk(false) })
		ffmpegEnabled(false)
		DeferCleanup(func() { ffmpegEnabled(true) })

		ctx := context.Background()
		movie, err := app.Store.CreateMovie(ctx, db.CreateMovieParams{
			Title: "Held Flick", OriginalTitle: "Held Flick", Year: 2024,
			TmdbID: 770001, Status: entmovie.StatusWanted,
		})
		Expect(err).NotTo(HaveOccurred())
		// The movie's download record outlives it, so it is removed by name.
		DeferCleanup(func() {
			Expect(app.Store.DeleteMovie(ctx, movie.ID, nil)).To(Succeed())
			app.DB.DownloadRecord.Delete().
				Where(downloadrecord.TitleEQ("Held.Flick.2024.1080p-GRP")).
				ExecX(ctx)
		})

		// Sparse, but over library.MinMediaSize — the importer skips anything
		// smaller as a sample rather than a release.
		src := filepath.Join(downloadDir, "Held.Flick.2024.1080p.mkv")
		f, err := os.Create(src)
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Truncate(60 << 20)).To(Succeed())
		Expect(f.Close()).To(Succeed())
		DeferCleanup(os.Remove, src)

		rec, err := app.Store.CreateDownloadRecord(
			ctx,
			db.CreateDownloadRecordParams{
				Title: "Held.Flick.2024.1080p-GRP", Size: 1024,
				Status: downloadrecord.StatusImporting, MovieID: movie.ID,
				SavePath: src,
			},
		)
		Expect(err).NotTo(HaveOccurred())

		app.Importer.Enqueue(rec.ID)
		Eventually(func() []string {
			_, checks := queueStatus(rec.ID)
			return checks
		}, 10*time.Second, 500*time.Millisecond).To(ContainElement("always_ask"))
		status, _ := queueStatus(rec.ID)
		Expect(status).To(Equal("held"))

		resolved := post(
			fmt.Sprintf("/api/v1/downloads/%d/resolve", rec.ID),
			adminAuth, map[string]any{"action": "import"},
		)
		defer resolved.Body.Close()
		Expect(resolved.StatusCode).To(Equal(http.StatusNoContent))

		Eventually(func() string {
			resp := get(fmt.Sprintf("/api/v1/movies/%d", movie.ID), adminAuth)
			defer resp.Body.Close()
			var detail struct {
				Status     string `json:"status"`
				MediaFiles []struct {
					Path string `json:"path"`
				} `json:"media_files"`
			}
			decode(resp, &detail)
			if len(detail.MediaFiles) == 0 {
				return ""
			}
			return detail.Status
		}, 10*time.Second, 500*time.Millisecond).To(Equal("available"))
	})

	It(
		"checks a held import again on reverify: held while it fails, imported once it passes",
		func() {
			alwaysAsk(true)
			DeferCleanup(func() { alwaysAsk(false) })
			ffmpegEnabled(false)
			DeferCleanup(func() { ffmpegEnabled(true) })

			ctx := context.Background()
			movie, err := app.Store.CreateMovie(ctx, db.CreateMovieParams{
				Title:         "Rechecked Flick",
				OriginalTitle: "Rechecked Flick",
				Year:          2024,
				TmdbID:        770003,
				Status:        entmovie.StatusWanted,
			})
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(func() {
				Expect(app.Store.DeleteMovie(ctx, movie.ID, nil)).To(Succeed())
				app.DB.DownloadRecord.Delete().
					Where(downloadrecord.TitleEQ("Rechecked.Flick.2024.1080p-GRP")).
					ExecX(ctx)
			})

			src := filepath.Join(downloadDir, "Rechecked.Flick.2024.1080p.mkv")
			f, err := os.Create(src)
			Expect(err).NotTo(HaveOccurred())
			Expect(f.Truncate(60 << 20)).To(Succeed())
			Expect(f.Close()).To(Succeed())
			DeferCleanup(os.Remove, src)

			rec, err := app.Store.CreateDownloadRecord(
				ctx,
				db.CreateDownloadRecordParams{
					Title: "Rechecked.Flick.2024.1080p-GRP", Size: 1024,
					Status: downloadrecord.StatusImporting, MovieID: movie.ID,
					SavePath: src,
				},
			)
			Expect(err).NotTo(HaveOccurred())

			// Read from the database, not the queue: GET /activity/queue serves a
			// snapshot up to two seconds old, which still shows the hold a
			// re-verify has just lifted.
			heldNow := func() bool {
				got, err := app.DB.DownloadRecord.Get(ctx, rec.ID)
				Expect(err).NotTo(HaveOccurred())
				return got.Status == downloadrecord.StatusHeld &&
					len(got.HoldReasons) == 1 &&
					got.HoldReasons[0].Check == "always_ask"
			}
			heldEvents := func() int {
				return app.DB.MediaEvent.Query().
					Where(
						mediaevent.TypeEQ(mediaevent.Type(events.TypeImportHeld)),
						mediaevent.HasMovieWith(entmovie.ID(movie.ID)),
					).
					CountX(ctx)
			}
			reverify := func() {
				GinkgoHelper()
				resp := post(
					fmt.Sprintf("/api/v1/downloads/%d/resolve", rec.ID),
					adminAuth, map[string]any{"action": "reverify"},
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
			}

			app.Importer.Enqueue(rec.ID)
			Eventually(heldNow, 10*time.Second, 200*time.Millisecond).To(BeTrue())
			// The event row is written just after the status: wait for it, then
			// make sure no second one follows.
			Eventually(heldEvents).Should(Equal(1))

			By("holding it again while the check still applies")
			// The resolve writes importing before it answers, so held here is
			// the re-run's own hold.
			reverify()
			Eventually(heldNow, 10*time.Second, 200*time.Millisecond).To(BeTrue())
			Consistently(heldEvents, time.Second, 100*time.Millisecond).
				Should(Equal(1), "the same hold is filed once")

			By("importing it once the check passes")
			alwaysAsk(false)
			reverify()
			Eventually(func() string {
				resp := get(fmt.Sprintf("/api/v1/movies/%d", movie.ID), adminAuth)
				defer resp.Body.Close()
				var detail struct {
					Status     string `json:"status"`
					MediaFiles []struct {
						Path string `json:"path"`
					} `json:"media_files"`
				}
				decode(resp, &detail)
				if len(detail.MediaFiles) == 0 {
					return ""
				}
				return detail.Status
			}, 10*time.Second, 500*time.Millisecond).To(Equal("available"))
		},
	)

	It("409s a resolve for a record that is not held", func() {
		ctx := context.Background()
		movie, err := app.Store.CreateMovie(ctx, db.CreateMovieParams{
			Title: "Plain Flick", OriginalTitle: "Plain Flick", Year: 2024,
			TmdbID: 770002, Status: entmovie.StatusWanted,
		})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			Expect(app.Store.DeleteMovie(ctx, movie.ID, nil)).To(Succeed())
			app.DB.DownloadRecord.Delete().
				Where(downloadrecord.TitleEQ("Plain.Flick")).ExecX(ctx)
		})
		rec, err := app.Store.CreateDownloadRecord(
			ctx,
			db.CreateDownloadRecordParams{
				Title: "Plain.Flick", Size: 1,
				Status: downloadrecord.StatusCompleted, MovieID: movie.ID,
			},
		)
		Expect(err).NotTo(HaveOccurred())

		resp := post(
			fmt.Sprintf("/api/v1/downloads/%d/resolve", rec.ID),
			adminAuth, map[string]any{"action": "import"},
		)
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusConflict))
	})
})
