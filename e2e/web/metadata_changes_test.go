package web

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	entalbum "github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/metadatachange"
)

var _ = Describe("Metadata changes", Label("e2e"), func() {
	ctx := context.Background()

	var (
		artist *ent.Artist
		album  *ent.Album
	)

	BeforeEach(func() {
		now := time.Now()
		artist = app.DB.Artist.Create().
			SetMbid("e2e-changes-artist").SetName("Gamma Ray").
			SetDetailsFetchedAt(now).SaveX(ctx)
		seed := func(mbid, title string) *ent.Album {
			return app.DB.Album.Create().
				SetMbid(mbid).SetTitle(title).SetArtist(artist).
				SetMonitored(true).SetMetadataFetchedAt(now).
				SetGenres([]string{}).SetAliases([]string{}).SaveX(ctx)
		}
		album = seed("e2e-changes-album", "Land of the Free")
		seed("e2e-changes-other", "Somewhere Out in Space")
		DeferCleanup(func() {
			app.DB.MetadataChange.Delete().
				Where(metadatachange.HasAlbumWith(entalbum.ID(album.ID))).
				ExecX(ctx)
			app.DB.Album.Delete().
				Where(entalbum.MbidHasPrefix("e2e-changes-")).ExecX(ctx)
			app.DB.Artist.DeleteOne(artist).ExecX(ctx)
		})
	})

	report := func(kind metadatachange.Kind) {
		GinkgoHelper()
		app.DB.MetadataChange.Create().
			SetKind(kind).SetAlbum(album).SetFingerprint("e2e").
			SetPayload(map[string]any{"files": 1}).SaveX(ctx)
	}

	It("opens the album's page to pick another edition", func() {
		report(metadatachange.KindEditionMerged)

		page := newSessionPage("/metadata-changes")
		page.MustElementR("button", "Pick another edition").MustClick()

		Eventually(func() string {
			return page.MustEval(
				`() => window.location.pathname + window.location.search`,
			).Str()
		}).Should(Equal(
			fmt.Sprintf("/music/%d?release=%d", artist.ID, album.ID),
		))
		page.MustElementR("h1", "Gamma Ray")
	})

	It("asks about the edition on the album's card", func() {
		app.DB.Album.UpdateOne(album).
			SetReleaseMbid("e2e-changes-release").SetEditionDate("2018-04-06").
			SetEditionFormats("Digital Media").SetEditionCountry("CA").
			ExecX(ctx)
		app.DB.Track.Create().
			SetAlbum(album).SetDisc(1).SetPosition(1).
			SetTitle("Rebellion in Dreamland").SaveX(ctx)
		report(metadatachange.KindEditionMerged)

		page := newSessionPage(
			fmt.Sprintf("/music/%d?release=%d", artist.ID, album.ID),
		)
		page.MustElementR("p", "2018 digital edition")
		question := visibleElement(page, "[data-edition-question]")
		question.MustElementR("button", "Compare").MustClick()
		// What the album already stores of its edition needs no provider.
		dialog := page.MustElementR("div[role=dialog]", "Digital 2018")
		dialog.MustElementR("li", "Rebellion in Dreamland")
		dialog.MustElementR("button", "Cancel").MustClick()

		question.MustElementR("button", "Keep as is").MustClick()
		Eventually(func() metadatachange.State {
			return app.DB.MetadataChange.Query().
				Where(metadatachange.HasAlbumWith(entalbum.ID(album.ID))).
				OnlyX(ctx).State
		}).Should(Equal(metadatachange.StateKept))
	})

	It("closes a removed album's panel and stays on its artist's page", func() {
		report(metadatachange.KindAlbumRemoved)

		page := newSessionPage(
			fmt.Sprintf("/music/%d?release=%d", artist.ID, album.ID),
		)
		page.MustElementR("button", "Remove from library").MustClick()
		page.MustElementR("div[role=dialog]", "Land of the Free").
			MustElementR("button", "Delete").MustClick()

		Eventually(func() bool {
			return app.DB.Album.Query().Where(entalbum.ID(album.ID)).ExistX(ctx)
		}).Should(BeFalse())
		Eventually(func() string {
			return page.MustEval(
				`() => window.location.pathname + window.location.search`,
			).Str()
		}).Should(Equal(fmt.Sprintf("/music/%d", artist.ID)))
		page.MustElementR("h1", "Gamma Ray")
	})
})
