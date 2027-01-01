package music

import (
	"context"
	"errors"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/musiccredit"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/metadata"
)

var _ = Describe("hydrator queue", Label("unit", "music"), func() {
	var h *hydrator

	BeforeEach(func() {
		h = &hydrator{}
	})

	item := func(id uint32, monitored bool, days int) hydrateItem {
		d := time.Now().Add(time.Duration(days) * 24 * time.Hour)
		return hydrateItem{albumID: id, monitored: monitored, date: &d}
	}

	It("asks for the worker once and not again while it runs", func() {
		Expect(h.add(1, []hydrateItem{item(1, true, 0)})).To(BeTrue())
		Expect(h.add(1, []hydrateItem{item(2, true, 0)})).To(BeFalse())
	})

	It("queues an album only once", func() {
		h.add(1, []hydrateItem{item(1, true, 0)})
		h.add(1, []hydrateItem{item(1, true, 0)})
		first, ok := h.pop()
		Expect(ok).To(BeTrue())
		Expect(first.albumID).To(Equal(uint32(1)))
		_, ok = h.pop()
		Expect(ok).To(BeFalse())
	})

	It("serves monitored albums first and newest first within an artist", func() {
		h.add(1, []hydrateItem{
			item(1, false, -1), item(2, true, -30), item(3, true, -10),
		})
		var got []uint32
		for {
			it, ok := h.pop()
			if !ok {
				break
			}
			got = append(got, it.albumID)
		}
		Expect(got).To(Equal([]uint32{3, 2, 1}))
	})

	It("takes one album from each artist in turn", func() {
		h.add(
			1,
			[]hydrateItem{
				item(11, true, -1),
				item(12, true, -2),
				item(13, true, -3),
			},
		)
		h.add(2, []hydrateItem{item(21, true, -1), item(22, true, -2)})
		var got []uint32
		for {
			it, ok := h.pop()
			if !ok {
				break
			}
			got = append(got, it.albumID)
		}
		Expect(got).To(Equal([]uint32{11, 21, 12, 22, 13}))
	})

	It("stops the worker under the lock when nothing is left", func() {
		h.add(1, []hydrateItem{item(1, true, 0)})
		_, ok := h.pop()
		Expect(ok).To(BeTrue())
		_, ok = h.pop()
		Expect(ok).To(BeFalse())
		h.done(1)
		Expect(h.add(1, []hydrateItem{item(3, true, 0)})).To(BeFalse(),
			"the worker is still running until it stops")
		_, ok = h.pop()
		Expect(ok).To(BeTrue())
		Expect(h.stop()).To(BeTrue())
		Expect(h.add(1, []hydrateItem{item(2, true, 0)})).To(BeTrue(),
			"a later add has to start the worker again")
	})

	It("drops a queued album when someone hydrates it themselves", func() {
		h.add(1, []hydrateItem{item(1, true, 0), item(2, true, -1)})
		h.remove(1)
		it, ok := h.pop()
		Expect(ok).To(BeTrue())
		Expect(it.albumID).To(Equal(uint32(2)))
	})

	It("forgets everything on reset, so a dead worker blocks nobody", func() {
		h.add(1, []hydrateItem{item(1, true, 0)})
		h.reset()
		Expect(h.add(1, []hydrateItem{item(1, true, 0)})).To(BeTrue())
	})
})

var _ = Describe("Album hydration", Label("unit", "integration", "music"), func() {
	var e *env

	BeforeEach(func() {
		e = newEnv(false)
		e.posters.EXPECT().
			Fetch(mock.Anything, "albums", mock.Anything, mock.Anything).
			Return(nil).
			Maybe()
	})

	Describe("SetAlbumEdition", func() {
		var albumID uint32

		BeforeEach(func() {
			_, albums := e.seedArtist("Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind", monitored: true})
			albumID = albums[0].ID
			e.provider.EXPECT().ReleaseGroupEditions(mock.Anything, "rg-1").
				Return([]metadata.ReleaseEdition{{MBID: "rel-2"}}, nil).Once()
		})

		It("stores the choice and fetches that edition's tracks", func() {
			e.provider.EXPECT().
				GetReleaseGroupEdition(mock.Anything, "rg-1", "rel-2").
				Return(hydrated("rg-1", "Drain You"), nil).
				Once()

			Expect(e.svc.SetAlbumEdition(e.ctx, albumID, "rel-2")).To(Succeed())

			a := e.client.Album.GetX(e.ctx, albumID)
			Expect(a.EditionMbid).To(Equal("rel-2"))
			Expect(a.MetadataFetchedAt).NotTo(BeNil())
		})

		It("refuses a release of another album", func() {
			Expect(e.svc.SetAlbumEdition(e.ctx, albumID, "rel-9")).
				To(MatchError(ErrEditionNotFound))
			Expect(e.client.Album.GetX(e.ctx, albumID).EditionMbid).To(BeEmpty())
		})

		It("leaves the album as it was when the fetch fails", func() {
			boom := errors.New("musicbrainz down")
			e.provider.EXPECT().
				GetReleaseGroupEdition(mock.Anything, "rg-1", "rel-2").
				Return(nil, boom).
				Once()

			Expect(
				e.svc.SetAlbumEdition(e.ctx, albumID, "rel-2"),
			).To(MatchError(boom))

			Expect(e.client.Album.GetX(e.ctx, albumID).EditionMbid).To(BeEmpty())
		})

		It("goes back to the automatic pick with an empty choice", func() {
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(hydrated("rg-1", "Drain You"), nil).Once()

			Expect(e.svc.SetAlbumEdition(e.ctx, albumID, "")).To(Succeed())
		})
	})

	Describe("AlbumEditions", func() {
		It("pairs each track with the one that would take its place", func() {
			_, albums := e.seedArtist("Nirvana", albumSeed{
				mbid: "rg-1", title: "Nevermind", tracks: []string{"Breed", "Polly"},
			})
			stored := tracksOf(e, albums[0].ID)
			e.addFile(stored[1], "/music/polly.flac", "lossless")
			e.provider.EXPECT().ReleaseGroupEditions(mock.Anything, "rg-1").
				Return([]metadata.ReleaseEdition{{
					MBID: "rel-2",
					TrackList: []metadata.EditionTrack{
						{MBID: "rec-Polly", Title: "Polly", Disc: 1, Position: 1},
						{MBID: "rec-new", Title: "Stay Away", Disc: 1, Position: 2},
						{MBID: "rg-1-tBreed", Title: "Breed", Disc: 1, Position: 3},
					},
				}}, nil).Once()

			_, editions, err := e.svc.AlbumEditions(e.ctx, albums[0].ID)

			Expect(err).NotTo(HaveOccurred())
			Expect(editions).To(HaveLen(1))
			Expect(editions[0].TrackIDs).
				To(Equal([]uint32{stored[1].ID, 0, stored[0].ID}))
		})

		It(
			"asks MusicBrainz once for the prefetch, the list and the choice",
			func() {
				_, albums := e.seedArtist("Nirvana",
					albumSeed{mbid: "rg-1", title: "Nevermind"})
				e.provider.EXPECT().ReleaseGroupEditions(mock.Anything, "rg-1").
					Return([]metadata.ReleaseEdition{{MBID: "rel-2"}}, nil).Once()
				e.provider.EXPECT().
					GetReleaseGroupEdition(mock.Anything, "rg-1", "rel-2").
					Return(hydrated("rg-1", "Drain You"), nil).
					Once()

				e.svc.PrefetchEditions(e.ctx, albums[0].ID)
				_, editions, err := e.svc.AlbumEditions(e.ctx, albums[0].ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(editions).To(HaveLen(1))
				Expect(
					e.svc.SetAlbumEdition(e.ctx, albums[0].ID, "rel-2"),
				).To(Succeed())
			},
		)

		It("lists a held album again at startup, and no other", func() {
			_, albums := e.seedArtist(
				"Nirvana",
				albumSeed{
					mbid:   "rg-1",
					title:  "Nevermind",
					tracks: []string{"Breed"},
				},
				albumSeed{mbid: "rg-2", title: "Bleach", tracks: []string{"Blew"}},
			)
			e.client.DownloadRecord.Create().SetTitle("t").
				SetStatus(downloadrecord.StatusHeld).
				SetAlbumID(albums[0].ID).ExecX(e.ctx)
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, mock.Anything).
				Return(nil, metadata.ErrNotFound).Maybe()
			e.provider.EXPECT().ReleaseGroupEditions(mock.Anything, "rg-1").
				Return([]metadata.ReleaseEdition{{MBID: "rel-2"}}, nil).Once()

			e.svc.ResumeHydration(e.ctx)

			Eventually(func() bool {
				_, ok := e.svc.editions.get("rg-1")
				return ok
			}).Should(BeTrue())
			_, editions, err := e.svc.AlbumEditions(e.ctx, albums[0].ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(editions).To(HaveLen(1))
		})

		It("asks again after a failure", func() {
			_, albums := e.seedArtist("Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"})
			boom := errors.New("musicbrainz down")
			e.provider.EXPECT().ReleaseGroupEditions(mock.Anything, "rg-1").
				Return(nil, boom).Once()
			_, _, err := e.svc.AlbumEditions(e.ctx, albums[0].ID)
			Expect(err).To(MatchError(boom))

			e.provider.EXPECT().ReleaseGroupEditions(mock.Anything, "rg-1").
				Return([]metadata.ReleaseEdition{{MBID: "rel-2"}}, nil).Once()
			_, editions, err := e.svc.AlbumEditions(e.ctx, albums[0].ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(editions).To(HaveLen(1))
		})

		It("is empty for a group MusicBrainz no longer has", func() {
			_, albums := e.seedArtist("Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"})
			e.provider.EXPECT().ReleaseGroupEditions(mock.Anything, "rg-1").
				Return(nil, metadata.ErrNotFound).Once()

			_, editions, err := e.svc.AlbumEditions(e.ctx, albums[0].ID)

			Expect(err).NotTo(HaveOccurred())
			Expect(editions).To(BeEmpty())
		})
	})

	Describe("EditionSettingsChanged", func() {
		digital := config.MusicEditionsConfig{Formats: []string{"digital"}}

		It("pins albums holding files and fetches the others again", func() {
			_, albums := e.seedArtist(
				"Motörhead",
				albumSeed{mbid: "held", title: "Hammered", tracks: []string{"A"}},
				albumSeed{mbid: "bare", title: "Sacrifice", tracks: []string{"A"}},
				albumSeed{mbid: "picked", title: "Iron Fist", tracks: []string{"A"}},
			)
			for _, a := range albums {
				e.client.Album.UpdateOneID(a.ID).SetReleaseMbid("rel-" + a.Mbid).
					SetCreditsFetchedAt(time.Now()).ExecX(e.ctx)
			}
			e.client.Album.UpdateOneID(albums[2].ID).
				SetEditionMbid("rel-x").
				ExecX(e.ctx)
			e.addFile(
				albums[0].QueryTracks().OnlyX(e.ctx),
				"/music/M/H/01.flac",
				"lossless",
			)
			// Once: the mock fails the spec unless the worker fetched it.
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "bare").
				Return(hydrated("bare", "A"), nil).Once()
			// The worker's idle refill may backfill the details of the
			// album holding files, on the release it now follows.
			e.provider.EXPECT().
				GetReleaseGroupEdition(mock.Anything, "held", "rel-held").
				Return(hydrated("held", "A"), nil).Maybe()

			e.svc.EditionSettingsChanged(
				e.ctx,
				config.MusicEditionsConfig{},
				digital,
			)
			Eventually(e.idle).Should(BeTrue())

			Expect(e.client.Album.GetX(e.ctx, albums[0].ID).EditionMbid).
				To(Equal("rel-held"))
			Expect(
				e.client.Album.GetX(e.ctx, albums[1].ID).EditionMbid,
			).To(BeEmpty())
			Expect(e.client.Album.GetX(e.ctx, albums[2].ID).EditionMbid).
				To(Equal("rel-x"))
		})

		It("does nothing when neither list moved", func() {
			_, albums := e.seedArtist(
				"Motörhead",
				albumSeed{mbid: "bare", title: "Sacrifice", tracks: []string{"A"}},
			)
			e.client.Album.UpdateOneID(albums[0].ID).SetReleaseMbid("rel-bare").
				SetCreditsFetchedAt(time.Now()).ExecX(e.ctx)

			e.svc.EditionSettingsChanged(e.ctx, digital, digital)
			// An empty lyrics preference is the uncensored default.
			e.svc.EditionSettingsChanged(
				e.ctx,
				digital,
				config.MusicEditionsConfig{
					Formats: digital.Formats,
					Lyrics:  config.MusicEditionLyricsUncensored,
				},
			)

			Expect(e.idle()).To(BeTrue())
		})

		It("fetches the albums again when only the lyrics moved", func() {
			_, albums := e.seedArtist(
				"Limp Bizkit",
				albumSeed{
					mbid:   "bare",
					title:  "Chocolate Starfish",
					tracks: []string{"A"},
				},
			)
			e.client.Album.UpdateOneID(albums[0].ID).SetReleaseMbid("rel-bare").
				SetCreditsFetchedAt(time.Now()).ExecX(e.ctx)
			// Once: the mock fails the spec unless the worker fetched it.
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "bare").
				Return(hydrated("bare", "A"), nil).Once()

			e.svc.EditionSettingsChanged(
				e.ctx,
				digital,
				config.MusicEditionsConfig{
					Formats: digital.Formats,
					Lyrics:  config.MusicEditionLyricsAny,
				},
			)
			Eventually(e.idle).Should(BeTrue())
		})
	})

	Describe("HydrateAlbum", func() {
		It("fetches the album's release once and stores it", func() {
			_, albums := e.seedArtist("Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind", monitored: true})
			d := hydrated("rg-1", "Drain You", "Lithium")
			d.Country, d.CatalogNumber, d.Media = "US", "DGCD-24425", []string{
				"cd",
				"vinyl",
			}
			d.Tracks[0].Featuring = []metadata.PersonInfo{
				{Name: "Guest", MBID: "g-1"},
			}
			d.Tracks[1].Bonus = true
			e.provider.EXPECT().
				GetReleaseGroup(mock.Anything, "rg-1").
				Return(d, nil).
				Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())
			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())

			got := e.client.Album.GetX(e.ctx, albums[0].ID)
			Expect(got.MetadataFetchedAt).NotTo(BeNil())
			Expect(got.CreditsFetchedAt).NotTo(BeNil())
			Expect(got.Label).To(Equal("DGC"))
			Expect(got.Country).To(Equal("US"))
			Expect(got.CatalogNumber).To(Equal("DGCD-24425"))
			Expect(got.Media).To(Equal("cd,vinyl"))
			Expect(got.Barcode).To(Equal("0720642442524"))
			tracks := got.QueryTracks().AllX(e.ctx)
			Expect(tracks).To(HaveLen(2))
			Expect(tracks[1].Bonus).To(BeTrue())
			Expect(e.client.MusicCredit.Query().
				Where(musiccredit.KindEQ(musiccredit.KindFeaturing)).
				CountX(e.ctx)).To(Equal(1))
		})

		It("leaves the credits unfetched after the light fallback", func() {
			_, albums := e.seedArtist(
				"Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"},
			)
			d := hydrated("rg-1", "A")
			d.CreditsComplete = false
			e.provider.EXPECT().
				GetReleaseGroup(mock.Anything, "rg-1").
				Return(d, nil).
				Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())
			got := e.client.Album.GetX(e.ctx, albums[0].ID)
			Expect(got.MetadataFetchedAt).NotTo(BeNil())
			Expect(got.CreditsFetchedAt).To(BeNil())
		})

		It("leaves the album unhydrated and reports the failure", func() {
			_, albums := e.seedArtist(
				"Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"},
			)
			boom := errors.New("musicbrainz down")
			e.provider.EXPECT().
				GetReleaseGroup(mock.Anything, "rg-1").
				Return(nil, boom).
				Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(MatchError(boom))
			Expect(
				e.client.Album.GetX(e.ctx, albums[0].ID).MetadataFetchedAt,
			).To(BeNil())
		})

		It("stamps an album MusicBrainz no longer has", func() {
			_, albums := e.seedArtist(
				"Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"},
			)
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(nil, metadata.ErrNotFound).Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())
			Expect(
				e.client.Album.GetX(e.ctx, albums[0].ID).MetadataFetchedAt,
			).NotTo(BeNil())
		})

		It("ignores an album that is gone", func() {
			Expect(e.svc.HydrateAlbum(e.ctx, 999)).To(Succeed())
		})

		It("stores both dates as MusicBrainz wrote them, and the genres", func() {
			_, albums := e.seedArtist("Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"})
			d := hydrated("rg-1", "Lithium")
			d.OriginalDate, d.EditionDate = "1991-09", "2011-09-26"
			d.Genres = []string{"Grunge", "Alternative Rock"}
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(d, nil).Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())

			got := e.client.Album.GetX(e.ctx, albums[0].ID)
			Expect(got.OriginalDate).To(Equal("1991-09"))
			Expect(got.EditionDate).To(Equal("2011-09-26"))
			Expect(got.Genres).To(Equal([]string{"Grunge", "Alternative Rock"}))
		})

		It("stores what names the followed release", func() {
			_, albums := e.seedArtist("Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"},
				albumSeed{mbid: "rg-2", title: "Bleach"})
			d := hydrated("rg-1", "Lithium")
			d.Editions = []metadata.ReleaseEdition{
				{MBID: "rel-other", Country: "US", Formats: []string{"Vinyl"}},
				{
					MBID: "rel-rg-1", Country: "XW", Disambiguation: "explicit",
					Formats: []string{"Digital Media"},
				},
			}
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(d, nil).Once()
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-2").
				Return(hydrated("rg-2", "Blew"), nil).Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())
			Expect(e.svc.HydrateAlbum(e.ctx, albums[1].ID)).To(Succeed())

			got := e.client.Album.GetX(e.ctx, albums[0].ID)
			Expect(got.EditionFormats).To(HaveValue(Equal("Digital Media")))
			Expect(got.EditionCountry).To(Equal("XW"))
			Expect(got.EditionDisambiguation).To(Equal("explicit"))
			Expect(e.client.Album.GetX(e.ctx, albums[1].ID).EditionFormats).
				To(HaveValue(BeEmpty()), "unknown, and not asked for again")
		})

		It("stores the album's aliases, an empty list when it has none", func() {
			_, albums := e.seedArtist("IC3PEAK",
				albumSeed{mbid: "rg-1", title: "Сказка"},
				albumSeed{mbid: "rg-2", title: "Kiss of Death"})
			d := hydrated("rg-1", "Смерти больше нет")
			d.Aliases = []string{"Fairytale", "Skazka"}
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(d, nil).Once()
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-2").
				Return(hydrated("rg-2", "Dead Moon"), nil).Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())
			Expect(e.svc.HydrateAlbum(e.ctx, albums[1].ID)).To(Succeed())

			Expect(e.client.Album.GetX(e.ctx, albums[0].ID).Aliases).
				To(Equal([]string{"Fairytale", "Skazka"}))
			got := e.client.Album.GetX(e.ctx, albums[1].ID).Aliases
			Expect(got).NotTo(BeNil())
			Expect(got).To(BeEmpty())
		})

		It("records an empty genre list rather than none", func() {
			_, albums := e.seedArtist("Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"})
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(hydrated("rg-1", "Lithium"), nil).Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())

			got := e.client.Album.GetX(e.ctx, albums[0].ID)
			Expect(got.Genres).NotTo(BeNil())
			Expect(got.Genres).To(BeEmpty())
		})

		Describe("an album hydrated before genres were fetched", func() {
			var alb *ent.Album

			BeforeEach(func() {
				_, albums := e.seedArtist(
					"Nirvana",
					albumSeed{
						mbid:   "rg-1",
						title:  "Nevermind",
						tracks: []string{"Lithium"},
					},
				)
				alb = albums[0]
				e.client.Album.UpdateOneID(alb.ID).
					SetLabel("DGC").SetCountry("US").SetMedia("cd,vinyl").
					ClearGenres().ExecX(e.ctx)
			})

			It("fetches them when someone needs the album", func() {
				d := hydrated("rg-1", "Lithium")
				d.Genres = []string{"Grunge"}
				e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
					Return(d, nil).Once()

				Expect(e.svc.HydrateAlbum(e.ctx, alb.ID)).To(Succeed())
				Expect(e.svc.HydrateAlbum(e.ctx, alb.ID)).To(Succeed())

				Expect(e.client.Album.GetX(e.ctx, alb.ID).Genres).
					To(Equal([]string{"Grunge"}))
			})

			It("keeps the album and reports nothing when the fetch fails", func() {
				e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
					Return(nil, errors.New("musicbrainz down")).Once()

				Expect(e.svc.HydrateAlbum(e.ctx, alb.ID)).To(Succeed())

				got := e.client.Album.GetX(e.ctx, alb.ID)
				Expect(got.Genres).To(BeNil())
				Expect(got.Label).To(Equal("DGC"))
				Expect(got.QueryTracks().CountX(e.ctx)).To(Equal(1))
			})

			It("keeps what it holds when MusicBrainz no longer has it", func() {
				e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
					Return(nil, metadata.ErrNotFound).Once()

				Expect(e.svc.HydrateAlbum(e.ctx, alb.ID)).To(Succeed())

				got := e.client.Album.GetX(e.ctx, alb.ID)
				Expect(got.Genres).NotTo(BeNil())
				Expect(got.Genres).To(BeEmpty())
				Expect(got.Label).To(Equal("DGC"))
				Expect(got.Country).To(Equal("US"))
				Expect(got.Media).To(Equal("cd,vinyl"))
				Expect(got.QueryTracks().CountX(e.ctx)).To(Equal(1))
			})
		})

		It("marks as guests only the performers nobody expects", func() {
			a, albums := e.seedArtist(
				"Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"},
			)
			e.client.ArtistMember.Create().SetName("Dave").SetMbid("m-dave").
				SetOrdinal(0).SetArtistID(a.ID).ExecX(e.ctx)
			d := hydrated("rg-1", "A", "B", "C", "D")
			d.PerformerRecordings = 4
			person := func(name, mbid string, n int) metadata.PerformerInfo {
				return metadata.PerformerInfo{
					Name: name, MBID: mbid,
					Instruments: []string{"guitar"}, Recordings: n,
				}
			}
			d.Performers = []metadata.PerformerInfo{
				person("Nirvana", "mbid-Nirvana", 1),
				person("Dave", "m-dave", 1),
				person("Regular", "p-reg", 3),
				person("Guest", "p-guest", 1),
				person("Half", "p-half", 2),
			}
			e.provider.EXPECT().
				GetReleaseGroup(mock.Anything, "rg-1").
				Return(d, nil).
				Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())
			guests := map[string]bool{}
			for _, c := range e.client.MusicCredit.Query().
				Where(musiccredit.KindEQ(musiccredit.KindPerformer)).AllX(e.ctx) {
				guests[c.Name] = c.Guest
			}
			Expect(guests).To(Equal(map[string]bool{
				"Nirvana": false, "Dave": false, "Regular": false,
				"Guest": true, "Half": true,
			}))
		})

		It("takes the album out of the background queue first", func() {
			a, albums := e.seedArtist(
				"Nirvana",
				albumSeed{mbid: "rg-1", title: "Nevermind"},
			)
			e.svc.hydrate.add(a.ID, []hydrateItem{{albumID: albums[0].ID}})
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(hydrated("rg-1", "A"), nil).Once()

			Expect(e.svc.HydrateAlbum(e.ctx, albums[0].ID)).To(Succeed())
			_, ok := e.svc.hydrate.pop()
			Expect(ok).To(BeFalse())
		})
	})

	Describe("the worker", func() {
		bg := func() context.Context { return metadata.Background(e.ctx) }

		It("hydrates one album from each artist in turn", func() {
			a1, albums1 := e.seedArtist("Alpha",
				albumSeed{mbid: "a1", title: "A1", monitored: true},
				albumSeed{mbid: "a2", title: "A2", monitored: true})
			a2, albums2 := e.seedArtist("Beta",
				albumSeed{mbid: "b1", title: "B1", monitored: true},
				albumSeed{mbid: "b2", title: "B2", monitored: true})
			var (
				mu    sync.Mutex
				order []string
			)
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, mock.Anything).
				RunAndReturn(func(_ context.Context, mbid string) (*metadata.ReleaseGroupDetails, error) {
					mu.Lock()
					defer mu.Unlock()
					order = append(order, mbid)
					return hydrated(mbid, "T"), nil
				}).
				Times(4)
			e.svc.hydrate.add(a1.ID, []hydrateItem{
				{
					albumID:   albums1[0].ID,
					monitored: true,
				},
				{albumID: albums1[1].ID, monitored: true},
			})
			e.svc.hydrate.add(a2.ID, []hydrateItem{
				{
					albumID:   albums2[0].ID,
					monitored: true,
				},
				{albumID: albums2[1].ID, monitored: true},
			})

			e.svc.hydrationWorker(bg())

			Expect(order).To(Equal([]string{"a1", "b1", "a2", "b2"}))
			Expect(e.idle()).To(BeTrue())
		})

		It("finds the albums a previous run left behind", func() {
			_, albums := e.seedArtist("Alpha", albumSeed{mbid: "a1", title: "A1"})
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "a1").
				Return(hydrated("a1", "T"), nil).Once()

			e.svc.hydrationWorker(bg())

			Expect(
				e.client.Album.GetX(e.ctx, albums[0].ID).MetadataFetchedAt,
			).NotTo(BeNil())
		})

		It("does not retry a failed album within the run", func() {
			_, albums := e.seedArtist("Alpha", albumSeed{mbid: "a1", title: "A1"})
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "a1").
				Return(nil, errors.New("503")).Once()

			e.svc.hydrationWorker(bg())

			Expect(
				e.client.Album.GetX(e.ctx, albums[0].ID).MetadataFetchedAt,
			).To(BeNil())
			Expect(e.idle()).To(BeTrue())
		})

		It("stands down for the Retry-After and tries the album again", func() {
			a, albums := e.seedArtist("Alpha", albumSeed{mbid: "a1", title: "A1"})
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "a1").
				Return(nil, &metadata.RateLimitedError{RetryAfter: 20 * time.Millisecond}).
				Once()
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "a1").
				Return(hydrated("a1", "T"), nil).Once()
			e.svc.hydrate.add(a.ID, []hydrateItem{{albumID: albums[0].ID}})

			e.svc.hydrationWorker(bg())

			Expect(
				e.client.Album.GetX(e.ctx, albums[0].ID).MetadataFetchedAt,
			).NotTo(BeNil())
		})

		It("resolves the album's cover once its tracks are in", func() {
			a, albums := e.seedArtist("Alpha", albumSeed{mbid: "a1", title: "A1"})
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "a1").
				Return(hydrated("a1", "T"), nil).Once()
			e.svc.hydrate.add(a.ID, []hydrateItem{{albumID: albums[0].ID}})

			e.svc.hydrationWorker(bg())

			e.posters.AssertCalled(GinkgoT(), "Fetch", mock.Anything, "albums",
				albums[0].ID, metadata.CoverArtURL("a1"))
		})
	})

	Describe("the sweep", func() {
		It("backfills the genres of albums holding files, and only those", func() {
			e.setConfig(nil)
			_, albums := e.seedArtist(
				"Alpha",
				albumSeed{mbid: "held", title: "Held", tracks: []string{"A"}},
				albumSeed{mbid: "bare", title: "Bare", tracks: []string{"A"}},
			)
			for _, a := range albums {
				e.client.Album.UpdateOneID(a.ID).
					SetCreditsFetchedAt(time.Now()).ClearGenres().ExecX(e.ctx)
			}
			t := albums[0].QueryTracks().OnlyX(e.ctx)
			e.addFile(t, "/music/Alpha/Held/01.flac", "lossless")
			d := hydrated("held", "A")
			d.Genres = []string{"Rock"}
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "held").
				Return(d, nil).Once()

			e.svc.sweepHydration(e.ctx)
			Eventually(e.idle).Should(BeTrue())

			Expect(e.client.Album.GetX(e.ctx, albums[0].ID).Genres).
				To(Equal([]string{"Rock"}))
			Expect(e.client.Album.GetX(e.ctx, albums[1].ID).Genres).To(BeNil())
		})

		Describe(
			"an album holding files whose credits predate the current layout",
			func() {
				var alb *ent.Album

				BeforeEach(func() {
					e.setConfig(nil)
					_, albums := e.seedArtist(
						"Alpha",
						albumSeed{mbid: "old", title: "Old", tracks: []string{"A"}},
					)
					alb = albums[0]
					e.client.Album.UpdateOneID(alb.ID).
						SetMetadataFetchedAt(time.Now().Add(-2 * detailsRetry)).
						SetCreditsFetchedAt(time.Now()).SetGenres([]string{}).
						SetCreditsVersion(0).ExecX(e.ctx)
					e.addFile(
						alb.QueryTracks().OnlyX(e.ctx),
						"/music/Alpha/Old/01.flac",
						"lossless",
					)
				})

				It(
					"fetches it again in the background and stamps the current layout",
					func() {
						d := hydrated("old", "A")
						d.Tracks[0].Writers = []metadata.CreditInfo{
							{
								Name: "W",
								Role: "composer",
							},
						}
						e.provider.EXPECT().GetReleaseGroup(mock.Anything, "old").
							Return(d, nil).Once()

						e.svc.sweepHydration(e.ctx)
						Eventually(e.idle).Should(BeTrue())

						Expect(e.client.Album.GetX(e.ctx, alb.ID).CreditsVersion).
							To(Equal(library.MusicCreditsVersion))
						Expect(e.client.MusicCredit.Query().OnlyX(e.ctx).Role).
							To(Equal(musiccredit.RoleComposer))
					},
				)

				It(
					"asks once, not on every pass, when only the light call answers",
					func() {
						d := hydrated("old", "A")
						d.CreditsComplete = false
						e.provider.EXPECT().GetReleaseGroup(mock.Anything, "old").
							Return(d, nil).Once()

						e.svc.sweepHydration(e.ctx)
						Eventually(e.idle).Should(BeTrue())
						// The next sweep, and the worker's next run, leave it
						// alone until its retry is due.
						e.svc.sweepHydration(e.ctx)
						Eventually(e.idle).Should(BeTrue())
						e.svc.hydrationWorker(metadata.Background(e.ctx))

						Expect(
							e.client.Album.GetX(e.ctx, alb.ID).CreditsVersion,
						).To(BeZero())
					},
				)

				It("fetches it when someone needs the album", func() {
					e.provider.EXPECT().GetReleaseGroup(mock.Anything, "old").
						Return(hydrated("old", "A"), nil).Once()

					Expect(e.svc.HydrateAlbum(e.ctx, alb.ID)).To(Succeed())
					Expect(e.svc.HydrateAlbum(e.ctx, alb.ID)).To(Succeed())
				})
			},
		)

		It(
			"queues unfinished albums, credit-less ones and old trackless ones",
			func() {
				e.setConfig(nil)
				_, albums := e.seedArtist(
					"Alpha",
					albumSeed{mbid: "stub", title: "Stub", monitored: true},
					albumSeed{
						mbid:   "nocredits",
						title:  "NoCredits",
						tracks: []string{"A"},
					},
					albumSeed{mbid: "empty", title: "Empty"},
					albumSeed{mbid: "done", title: "Done", tracks: []string{"A"}},
				)
				e.client.Album.UpdateOneID(albums[1].ID).
					SetMetadataFetchedAt(time.Now().Add(-time.Hour)).ExecX(e.ctx)
				e.client.Album.UpdateOneID(albums[2].ID).
					SetMetadataFetchedAt(time.Now().Add(-10 * 24 * time.Hour)).
					ExecX(e.ctx)
				e.client.Album.UpdateOneID(albums[3].ID).
					SetMetadataFetchedAt(time.Now()).
					SetCreditsFetchedAt(time.Now()).ExecX(e.ctx)
				for _, m := range []string{"stub", "nocredits", "empty"} {
					e.provider.EXPECT().GetReleaseGroup(mock.Anything, m).
						Return(hydrated(m, "T"), nil).Once()
				}

				e.svc.sweepHydration(e.ctx)
				Eventually(e.idle).Should(BeTrue())

				Expect(
					e.client.Album.Query().
						Where(album.CreditsFetchedAtNotNil()).
						CountX(e.ctx),
				).
					To(Equal(4))
			},
		)
	})
})
