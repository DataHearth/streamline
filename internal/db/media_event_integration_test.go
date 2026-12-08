package db

import (
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/mediaevent"
)

var _ = Describe("Store.RecentActivity", Label("integration", "db"), func() {
	var (
		ctx    context.Context
		client *ent.Client
		store  *DB
	)

	BeforeEach(func() {
		ctx = context.Background()
		var err error
		client, err = Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { client.Close() })
		store = New(client)
	})

	createMovie := func(title string, tmdbID uint32) uint32 {
		GinkgoHelper()
		m := client.Movie.Create().
			SetTitle(title).SetOriginalTitle(title).SetYear(2024).SetTmdbID(tmdbID).
			SaveX(ctx)
		return m.ID
	}

	createEvent := func(movieID uint32, t mediaevent.Type, ago time.Duration) {
		GinkgoHelper()
		client.MediaEvent.Create().
			SetMovieID(movieID).
			SetType(t).
			SetCreateTime(time.Now().Add(-ago)).
			SaveX(ctx)
	}

	It("returns events newest-first with movie eager-loaded", func() {
		mid := createMovie("Fight Club", 550)
		createEvent(mid, "grabbed", 2*time.Minute)
		createEvent(mid, "imported", 1*time.Minute)

		res, err := store.RecentActivity(ctx, ActivityFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(2))
		Expect(res.Events[0].Type).To(Equal(mediaevent.Type("imported")))
		Expect(res.Events[0].Edges.Movie).NotTo(BeNil())
		Expect(res.Events[0].Edges.Movie.Title).To(Equal("Fight Club"))
		Expect(res.NextCursor).To(BeEmpty())
	})

	It("filters by type", func() {
		mid := createMovie("Inception", 27205)
		createEvent(mid, "grabbed", 3*time.Minute)
		createEvent(mid, "drift_detected", 2*time.Minute)
		createEvent(mid, "imported", 1*time.Minute)

		res, err := store.RecentActivity(ctx, ActivityFilter{
			Types: []mediaevent.Type{"drift_detected"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(1))
		Expect(res.Events[0].Type).To(Equal(mediaevent.Type("drift_detected")))
	})

	It("filters by movie id", func() {
		mid1 := createMovie("A", 100)
		mid2 := createMovie("B", 200)
		createEvent(mid1, "imported", 1*time.Minute)
		createEvent(mid2, "imported", 1*time.Minute)

		filter := mid1
		res, err := store.RecentActivity(ctx, ActivityFilter{MovieID: &filter})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(1))
		Expect(res.Events[0].Edges.Movie.ID).To(Equal(mid1))
	})

	newShow := func(title string, tvdbID uint32) (*ent.TVShow, *ent.Episode) {
		GinkgoHelper()
		show := client.TVShow.Create().
			SetTitle(title).
			SetOriginalTitle(title).
			SetYear(2024).
			SetTvdbID(tvdbID).
			SaveX(ctx)
		season := client.Season.Create().SetNumber(1).SetTvShow(show).SaveX(ctx)
		ep := client.Episode.Create().SetNumber(1).SetSeason(season).SaveX(ctx)
		return show, ep
	}

	It("matches a series' own rows and its episodes', and no other series'", func() {
		show, ep := newShow("Severance", 371980)
		other, otherEp := newShow("Andor", 393189)
		client.MediaEvent.Create().SetType("searched").SetTvShow(show).SaveX(ctx)
		client.MediaEvent.Create().SetType("imported").SetEpisode(ep).SaveX(ctx)
		client.MediaEvent.Create().SetType("searched").SetTvShow(other).SaveX(ctx)
		client.MediaEvent.Create().SetType("imported").SetEpisode(otherEp).SaveX(ctx)

		res, err := store.RecentActivity(ctx, ActivityFilter{SeriesID: &show.ID})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(2))
		for _, e := range res.Events {
			if e.Edges.Episode != nil {
				Expect(e.Edges.Episode.ID).To(Equal(ep.ID))
				Expect(
					e.Edges.Episode.Edges.Season.Edges.TvShow.ID,
				).To(Equal(show.ID),
					"an episode row names its show")
			} else {
				Expect(e.Edges.TvShow.ID).To(Equal(show.ID))
			}
		}
	})

	It("fills the history roots from the owner when a row is created", func() {
		show, ep := newShow("Severance", 371980)
		series := client.BookSeries.Create().
			SetHardcoverID(9).SetTitle("Astérix").SaveX(ctx)
		vol := client.Book.Create().
			SetHardcoverID(1).SetTitle("Astérix le Gaulois").
			SetSeries(series).SaveX(ctx)
		alone := client.Book.Create().
			SetHardcoverID(2).SetTitle("Exhalation").SaveX(ctx)

		onShow := client.MediaEvent.Create().
			SetType("searched").
			SetTvShow(show).
			SaveX(ctx)
		onEp := client.MediaEvent.Create().
			SetType("imported").
			SetEpisode(ep).
			SaveX(ctx)
		onSeries := client.MediaEvent.Create().
			SetType("added").
			SetBookSeries(series).
			SaveX(ctx)
		onVol := client.MediaEvent.Create().
			SetType("imported").
			SetBook(vol).
			SaveX(ctx)
		onAlone := client.MediaEvent.Create().
			SetType("imported").
			SetBook(alone).
			SaveX(ctx)

		Expect(onShow.SeriesRoot).To(HaveValue(Equal(show.ID)))
		Expect(onEp.SeriesRoot).To(HaveValue(Equal(show.ID)))
		Expect(onSeries.BookSeriesRoot).To(HaveValue(Equal(series.ID)))
		Expect(onVol.BookSeriesRoot).To(HaveValue(Equal(series.ID)))
		Expect(
			onAlone.BookSeriesRoot,
		).To(BeNil(), "a book outside any series has no root")
		Expect(onAlone.SeriesRoot).To(BeNil())
	})

	Context("an artist's history", func() {
		var (
			gojira, guest *ent.Artist
			magma, split  *ent.Album
			filler        uint32
		)
		at := func(ago time.Duration) time.Time { return time.Now().Add(-ago) }

		BeforeEach(func() {
			gojira = client.Artist.Create().
				SetMbid("a1").
				SetName("Gojira").
				SaveX(ctx)
			guest = client.Artist.Create().SetMbid("a2").SetName("Guest").SaveX(ctx)
			magma = client.Album.Create().
				SetMbid("rg1").SetTitle("Magma").SetArtist(gojira).SaveX(ctx)
			split = client.Album.Create().SetMbid("rg2").SetTitle("Split").
				SetArtist(guest).AddCoArtists(gojira).SaveX(ctx)
			filler = createMovie("Filler", 1)
			artistWindow, artistIndexCap = 3, 3
			DeferCleanup(func() { artistWindow, artistIndexCap = 1000, 1000 })
		})

		ids := func(res *ActivityResult) []uint32 {
			out := make([]uint32, 0, len(res.Events))
			for _, e := range res.Events {
				out = append(out, e.ID)
			}
			return out
		}

		It("finds an active artist's rows among the newest ones", func() {
			older := client.MediaEvent.Create().SetType("grabbed").SetArtist(gojira).
				SetCreateTime(at(10 * time.Minute)).SaveX(ctx)
			createEvent(filler, "grabbed", 5*time.Minute)
			own := client.MediaEvent.Create().SetType("grabbed").SetAlbum(magma).
				SetCreateTime(at(2 * time.Minute)).SaveX(ctx)
			shared := client.MediaEvent.Create().SetType("imported").SetAlbum(split).
				SetCreateTime(at(time.Minute)).SaveX(ctx)

			page := func(cursor string) *ActivityResult {
				GinkgoHelper()
				res, err := store.RecentActivity(ctx, ActivityFilter{
					ArtistID: &gojira.ID, Limit: 1, Cursor: cursor,
				})
				Expect(err).NotTo(HaveOccurred())
				return res
			}
			// The three newest rows hold both pages of the first two reads; the
			// last read is left with fewer rows than the window.
			res := page("")
			Expect(ids(res)).To(Equal([]uint32{shared.ID}))
			res = page(res.NextCursor)
			Expect(ids(res)).To(Equal([]uint32{own.ID}))
			res = page(res.NextCursor)
			Expect(ids(res)).To(Equal([]uint32{older.ID}))
			Expect(res.NextCursor).To(BeEmpty())
		})

		It("reads the rows of an artist the newest ones leave out", func() {
			first := client.MediaEvent.Create().SetType("grabbed").SetArtist(gojira).
				SetCreateTime(at(30 * time.Minute)).SaveX(ctx)
			second := client.MediaEvent.Create().SetType("imported").SetAlbum(split).
				SetCreateTime(at(20 * time.Minute)).SaveX(ctx)
			client.MediaEvent.Create().SetType("imported").SetArtist(guest).
				SetCreateTime(at(15 * time.Minute)).SaveX(ctx)
			for i := range 5 {
				createEvent(filler, "searched", time.Duration(5-i)*time.Minute)
			}

			res, err := store.RecentActivity(
				ctx,
				ActivityFilter{ArtistID: &gojira.ID},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ids(res)).To(Equal([]uint32{second.ID, first.ID}))
			Expect(
				res.Events[0].Edges.Album,
			).NotTo(BeNil(), "rows come with their edges")
			Expect(res.Events[0].Edges.Album.Edges.Artist.ID).To(Equal(guest.ID))

			res, err = store.RecentActivity(ctx, ActivityFilter{
				ArtistID: &gojira.ID, Types: []mediaevent.Type{"grabbed"},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(ids(res)).To(Equal([]uint32{first.ID}))
		})

		It(
			"walks the whole feed for an artist with more rows than the indexes take",
			func() {
				var want []uint32
				for i := range 4 {
					e := client.MediaEvent.Create().
						SetType("grabbed").
						SetAlbum(magma).
						SetCreateTime(at(time.Duration(40-i) * time.Minute)).
						SaveX(ctx)
					want = append([]uint32{e.ID}, want...)
				}
				for i := range 5 {
					createEvent(filler, "searched", time.Duration(5-i)*time.Minute)
				}

				res, err := store.RecentActivity(
					ctx,
					ActivityFilter{ArtistID: &gojira.ID},
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(ids(res)).To(Equal(want))
			},
		)

		It("walks on below the window past rows that share its oldest time", func() {
			artistIndexCap = 1
			tie := at(10 * time.Minute)
			var want []uint32
			for range 3 {
				e := client.MediaEvent.Create().SetType("grabbed").SetAlbum(magma).
					SetCreateTime(tie).SaveX(ctx)
				want = append([]uint32{e.ID}, want...)
			}
			for i := range 2 {
				createEvent(filler, "searched", time.Duration(5-i)*time.Minute)
			}

			res, err := store.RecentActivity(
				ctx,
				ActivityFilter{ArtistID: &gojira.ID},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(ids(res)).To(Equal(want),
				"the window ends inside the tie; the rows below it are not lost")
		})

		It("repeats no row when events are written between its statements", func() {
			artistWindow, artistIndexCap = 5, 3
			var albumRows []uint32
			// Oldest to newest: five of the artist's rows, a filler, one more
			// of the artist's, two fillers.
			for i, own := range []bool{true, true, true, true, true, false, true, false, false} {
				when := at(time.Duration(20-i) * time.Minute)
				if !own {
					createEvent(
						filler,
						"searched",
						20*time.Minute-time.Duration(i)*time.Minute,
					)
					continue
				}
				e := client.MediaEvent.Create().SetType("grabbed").SetAlbum(magma).
					SetCreateTime(when).SaveX(ctx)
				albumRows = append([]uint32{e.ID}, albumRows...)
			}
			queries := 0
			client.MediaEvent.Intercept(
				ent.InterceptFunc(func(next ent.Querier) ent.Querier {
					return ent.QuerierFunc(
						func(qctx context.Context, q ent.Query) (ent.Value, error) {
							queries++
							if queries == 2 {
								createEvent(filler, "searched", 0)
								createEvent(filler, "searched", 0)
							}
							return next.Query(qctx, q)
						},
					)
				}),
			)

			res, err := store.RecentActivity(
				ctx,
				ActivityFilter{ArtistID: &gojira.ID, Limit: 3},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(
				queries,
			).To(BeNumerically(">=", 2), "the write lands between statements")
			Expect(ids(res)).To(Equal(albumRows[:3]))
		})

		It("answers nothing for an artist with no rows", func() {
			for i := range 5 {
				createEvent(filler, "searched", time.Duration(5-i)*time.Minute)
			}
			res, err := store.RecentActivity(
				ctx,
				ActivityFilter{ArtistID: &guest.ID},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(res.Events).To(BeEmpty())
		})
	})

	It("matches the events of an album the artist is co-credited on", func() {
		owner := client.Artist.Create().SetMbid("a1").SetName("311").SaveX(ctx)
		guest := client.Artist.Create().
			SetMbid("a2").
			SetName("The Offspring").
			SaveX(ctx)
		split := client.Album.Create().SetMbid("rg1").SetTitle("Self Esteem / Down").
			SetArtist(owner).AddCoArtists(guest).SaveX(ctx)
		client.MediaEvent.Create().SetType("imported").SetAlbum(split).SaveX(ctx)

		res, err := store.RecentActivity(ctx, ActivityFilter{ArtistID: &guest.ID})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(1))
	})

	It("matches an artist's own rows and its albums'", func() {
		gojira := client.Artist.Create().SetMbid("a1").SetName("Gojira").SaveX(ctx)
		other := client.Artist.Create().SetMbid("a2").SetName("Other").SaveX(ctx)
		magma := client.Album.Create().
			SetMbid("rg1").SetTitle("Magma").SetArtist(gojira).SaveX(ctx)
		elsewhere := client.Album.Create().
			SetMbid("rg2").SetTitle("Else").SetArtist(other).SaveX(ctx)
		client.MediaEvent.Create().SetType("grabbed").SetArtist(gojira).SaveX(ctx)
		client.MediaEvent.Create().SetType("imported").SetAlbum(magma).SaveX(ctx)
		client.MediaEvent.Create().SetType("imported").SetAlbum(elsewhere).SaveX(ctx)

		res, err := store.RecentActivity(ctx, ActivityFilter{ArtistID: &gojira.ID})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(2))
		var album *ent.Album
		for _, e := range res.Events {
			if e.Edges.Album != nil {
				album = e.Edges.Album
			}
		}
		Expect(album).NotTo(BeNil())
		Expect(album.Edges.Artist).NotTo(BeNil(),
			"the row names the artist beside the album")
		Expect(album.Edges.Artist.Name).To(Equal("Gojira"))
	})

	It("matches a book, and a series with its volumes", func() {
		series := client.BookSeries.Create().
			SetHardcoverID(9).SetTitle("Astérix").SaveX(ctx)
		vol := client.Book.Create().
			SetHardcoverID(1).SetTitle("Astérix le Gaulois").
			SetSeries(series).SaveX(ctx)
		alone := client.Book.Create().
			SetHardcoverID(2).SetTitle("Exhalation").SaveX(ctx)
		client.MediaEvent.Create().SetType("added").SetBookSeries(series).SaveX(ctx)
		client.MediaEvent.Create().SetType("imported").SetBook(vol).SaveX(ctx)
		client.MediaEvent.Create().SetType("imported").SetBook(alone).SaveX(ctx)

		res, err := store.RecentActivity(
			ctx,
			ActivityFilter{BookSeriesID: &series.ID},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(2))

		res, err = store.RecentActivity(ctx, ActivityFilter{BookID: &alone.ID})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(1))
		Expect(res.Events[0].Edges.Book.ID).To(Equal(alone.ID))

		res, err = store.RecentActivity(ctx, ActivityFilter{BookID: &vol.ID})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Events).To(HaveLen(1))
		Expect(res.Events[0].Edges.Book.Edges.Series).NotTo(BeNil(),
			"a volume's row names its series")
	})

	It("pages stably with cursors", func() {
		mid := createMovie("Z", 999)
		for i := range 5 {
			createEvent(mid, "grabbed", time.Duration(5-i)*time.Minute)
		}

		page1, err := store.RecentActivity(ctx, ActivityFilter{Limit: 2})
		Expect(err).NotTo(HaveOccurred())
		Expect(page1.Events).To(HaveLen(2))
		Expect(page1.NextCursor).NotTo(BeEmpty())

		page2, err := store.RecentActivity(
			ctx,
			ActivityFilter{Limit: 2, Cursor: page1.NextCursor},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(page2.Events).To(HaveLen(2))

		ids := func(rs []*ent.MediaEvent) []uint32 {
			out := make([]uint32, 0, len(rs))
			for _, r := range rs {
				out = append(out, r.ID)
			}
			return out
		}
		Expect(ids(page2.Events)).NotTo(ContainElements(ids(page1.Events)))
	})
})
