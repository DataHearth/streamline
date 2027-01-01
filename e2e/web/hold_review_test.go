package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	entalbum "github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/schema"
	enttrack "github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/internal/library/audiotags"
)

var _ = Describe("Held download", Label("e2e"), func() {
	ctx := context.Background()

	It("places an album's files on its own page and keeps them until sent", func() {
		now := time.Now()
		artist := app.DB.Artist.Create().
			SetMbid("e2e-helloween").SetName("Helloween").
			SetDetailsFetchedAt(now).SaveX(ctx)
		album := app.DB.Album.Create().
			SetMbid("e2e-keeper").SetTitle("Keeper").SetArtist(artist).
			SetMonitored(true).SetMetadataFetchedAt(now).
			SetGenres([]string{}).SetAliases([]string{}).SaveX(ctx)
		titles := []string{"Eagle Fly Free", "March of Time", "I Want Out"}
		tracks := make([]*ent.Track, 0, len(titles))
		for i, title := range titles {
			tracks = append(tracks, app.DB.Track.Create().
				SetTitle(title).SetPosition(uint16(i+1)).SetAlbum(album).SaveX(ctx))
		}

		dir := GinkgoT().TempDir()
		seed := func(name, title string) string {
			raw, err := os.ReadFile(
				"../../internal/library/audiotags/testdata/tagged.flac",
			)
			Expect(err).NotTo(HaveOccurred())
			path := filepath.Join(dir, name)
			Expect(os.WriteFile(path, raw, 0o600)).To(Succeed())
			Expect(audiotags.Write(path, audiotags.Tags{
				audiotags.KeyTitle: {title},
				audiotags.KeyAlbum: {"Keeper"},
			}, audiotags.Policy{})).To(Succeed())
			return path
		}
		eagle := seed("a.flac", "Eagle Fly Free")
		march := seed("b.flac", "Savage")
		seed("c.flac", "Livin Aint No Crime")
		seed("d.flac", "Dont Run for Cover")
		rec := app.DB.DownloadRecord.Create().
			SetTitle("Helloween - Keeper [FLAC]").SetSavePath(dir).
			SetAlbum(album).SetStatus(downloadrecord.StatusHeld).
			SetHoldReasons([]schema.HoldReason{{
				File: filepath.Join(dir, "b.flac"), Check: "track",
			}}).SaveX(ctx)
		DeferCleanup(func() {
			app.DB.DownloadRecord.DeleteOne(rec).ExecX(ctx)
			app.DB.MediaFile.Delete().
				Where(mediafile.HasTrackWith(
					enttrack.HasAlbumWith(entalbum.ID(album.ID)),
				)).ExecX(ctx)
			app.DB.Track.Delete().
				Where(enttrack.HasAlbumWith(entalbum.ID(album.ID))).ExecX(ctx)
			app.DB.Album.DeleteOne(album).ExecX(ctx)
			app.DB.Artist.DeleteOne(artist).ExecX(ctx)
		})

		page := newSessionPage("/activity")
		page.MustElementR("tr button", "Resolve").MustClick()
		own := fmt.Sprintf("/activity/held/%d", rec.ID)
		path := func() string {
			return page.MustEval(`() => window.location.pathname`).Str()
		}
		Eventually(path).Should(Equal(own))

		slot := func(i int) string {
			return fmt.Sprintf(`[data-hold-slot="%d"]`, tracks[i].ID)
		}
		page.MustElement(slot(0) + `[data-state="sure"]`)
		page.MustElement(slot(1) + `[data-state="empty"]`)

		By("choosing a track's file on a phone")
		page.MustSetViewport(390, 844, 1, true)
		choose := func(file string) {
			page.MustElement(slot(1) + ` button[aria-haspopup]`).MustClick()
			page.MustElementR("[role=dialog]", "Which file for March of Time").
				MustElementR("button", file).MustClick()
		}
		choose("b.flac")
		page.MustElementR(slot(1), "b.flac")
		choose("No file")
		page.MustElement(slot(1) + `[data-state="empty"]`)
		page.MustSetViewport(1440, 900, 1, false)

		page.MustElement(`[data-hold-aside="b.flac"] button`).MustClick()
		page.MustElement(slot(1)).MustElementR("button", "Place here").MustClick()
		Eventually(page.MustElement(slot(1)).MustText).
			Should(ContainSubstring("b.flac"))

		By("asking before Back loses the choice")
		page.MustEval(`() => window.history.back()`)
		page.MustElementR("div[role=dialog]", "Leave without importing").
			MustElementR("button", "Keep checking").MustClick()
		Expect(path()).To(Equal(own))
		Expect(page.MustElement(slot(1)).MustText()).
			To(ContainSubstring("b.flac"))

		page.MustElementR("button", "Import 2 files").MustClick()
		Eventually(path).Should(Equal("/activity"))
		got := app.DB.DownloadRecord.GetX(ctx, rec.ID)
		Expect(got.Status).NotTo(Equal(downloadrecord.StatusHeld))
		Expect(got.TrackAssignments).To(Equal(map[string]uint32{
			eagle: tracks[0].ID, march: tracks[1].ID,
		}))
	})

	It("settles a movie in a window, refusing it for good", func() {
		movie := seedMovie()
		file := "/dl/Movie.2160p/movie.mkv"
		rec := app.DB.DownloadRecord.Create().
			SetTitle("Movie.2160p").SetSavePath("/dl/Movie.2160p").
			SetMovieID(movie).SetStatus(downloadrecord.StatusHeld).
			SetHoldReasons([]schema.HoldReason{{
				File: file, Check: "resolution",
				Expected: "2160p", Actual: "1080p",
			}}).SaveX(ctx)
		DeferCleanup(func() { app.DB.DownloadRecord.DeleteOne(rec).ExecX(ctx) })

		page := newSessionPage("/activity")
		page.MustElementR("tr button", "Resolve").MustClick()
		window := page.MustElementR("div[role=dialog]", "Check before importing")
		Expect(window.MustText()).To(And(
			ContainSubstring("1 difference from the announced release"),
			ContainSubstring("movie.mkv"),
			ContainSubstring("2160p announced, 1080p"),
			ContainSubstring("Import anyway"),
		))

		window.MustElementR("button", "Refuse").MustClick()
		refuse := page.MustElementR("div[role=dialog]", "Refuse this download")
		refuse.MustElementR("label", "Leave it there").MustClick()
		refuse.MustElementR("button", "^\\s*Delete").MustClick()

		Eventually(func(g Gomega) {
			got := app.DB.DownloadRecord.GetX(ctx, rec.ID)
			g.Expect(got.Rejected).To(BeTrue())
			g.Expect(got.Status).To(Equal(downloadrecord.StatusFailed))
		}).WithTimeout(5 * time.Second).Should(Succeed())
	})
})
