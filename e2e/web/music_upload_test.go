package web

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	entalbum "github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediafile"
	enttrack "github.com/datahearth/streamline/ent/track"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Music upload", Label("e2e"), func() {
	// None of the files is named after the track, so only the tags can match
	// them: a TagLib the worker cannot run fails here, where the sheet itself
	// would quietly go by the names.
	It("reads the tags of every audio format and sends the track chosen", func() {
		ctx := context.Background()
		now := time.Now()
		artist := app.DB.Artist.Create().
			SetMbid("e2e-nirvana").SetName("Nirvana").SetDetailsFetchedAt(now).
			SaveX(ctx)
		album := app.DB.Album.Create().
			SetMbid("e2e-nevermind").SetTitle("Nevermind").SetArtist(artist).
			SetMonitored(false).SetMetadataFetchedAt(now).
			SetGenres([]string{}).SetAliases([]string{}).
			SaveX(ctx)
		track := app.DB.Track.Create().
			SetTitle("Smells Like Teen Spirit").SetPosition(1).SetAlbum(album).
			SaveX(ctx)
		DeferCleanup(func() {
			app.DB.DownloadRecord.Delete().
				Where(downloadrecord.HasAlbumWith(entalbum.ID(album.ID))).
				ExecX(context.Background())
			app.DB.MediaFile.Delete().
				Where(mediafile.HasTrackWith(enttrack.ID(track.ID))).
				ExecX(context.Background())
			app.DB.Track.DeleteOne(track).ExecX(context.Background())
			app.DB.Album.DeleteOne(album).ExecX(context.Background())
			app.DB.Artist.DeleteOne(artist).ExecX(context.Background())
		})

		files, err := filepath.Glob(
			"../../internal/library/audiotags/testdata/tagged.*",
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(files).To(HaveLen(5))

		page := newSessionPage(fmt.Sprintf("/music/%d?tab=discography", artist.ID))
		// The first one is the artist's, in the hero.
		page.MustElementX(`(//button[contains(., "Upload files")])[2]`).MustClick()
		sheet := page.MustElement("div[role=dialog]")
		sheet.MustElement("input[type=file]:not([webkitdirectory])").
			MustSetFiles(files...)

		Eventually(sheet.MustText).WithTimeout(10 * time.Second).
			Should(ContainSubstring("Album complete"))
		Expect(sheet.MustText()).NotTo(Or(
			ContainSubstring("could not read the files' tags"),
			ContainSubstring("No track of this album matches it"),
		))

		// One file is on the album's only track; each of the others asks.
		doubts := sheet.MustElements("[data-upload-doubt]")
		Expect(doubts).To(HaveLen(4))
		Expect(doubts[0].MustText()).To(ContainSubstring("Track 01 already has"))

		doubts[0].MustElement("[aria-haspopup=listbox]").MustClick()
		page.MustElementR("[role=option]", "Smells Like Teen Spirit").MustClick()
		sheet.MustElementR("button", "Confirm and send 1 file").MustClick()

		Eventually(func(g Gomega) {
			rec, err := app.DB.DownloadRecord.Query().
				Where(downloadrecord.HasAlbumWith(entalbum.ID(album.ID))).
				Only(ctx)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(rec.TrackAssignments).To(HaveLen(1))
			g.Expect(slices.Collect(maps.Values(rec.TrackAssignments))).
				To(ConsistOf(track.ID))
		}).WithTimeout(10 * time.Second).Should(Succeed())
	})
})
