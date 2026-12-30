package db

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	entartist "github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/metadatachange"
	"github.com/datahearth/streamline/ent/musiccredit"
	"github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/internal/library"
)

var _ = Describe("Music persistence", Label("integration", "db"), func() {
	var (
		ctx    context.Context
		client *ent.Client
		store  *DB
		now    time.Time
	)

	BeforeEach(func() {
		ctx = context.Background()
		now = time.Now()
		var err error
		client, err = Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { client.Close() })
		store = New(client)
	})

	day := func(d int) *time.Time {
		t := now.Add(time.Duration(d) * 24 * time.Hour)
		return &t
	}

	// seed adds Nirvana with a hydrated Nevermind (released) and a stub In Utero.
	seed := func() *ent.Artist {
		GinkgoHelper()
		early := time.Date(1991, 9, 24, 0, 0, 0, 0, time.UTC)
		late := time.Date(1993, 9, 21, 0, 0, 0, 0, time.UTC)
		a, err := store.CreateArtist(ctx, CreateArtistParams{
			MBID: "a-1", Name: "Nirvana", SortName: "Nirvana", Genre: "Grunge",
			Monitor: entartist.MonitorAll, Type: "group", Since: 1987,
			Members: []MemberSeed{
				{
					Name: "Kurt Cobain",
					MBID: "m-1",
					Instruments: []string{
						"guitar",
						"vocals",
					},
					FromYear: 1987,
					ToYear:   1994,
				},
			},
			Albums: []AlbumSeed{
				{
					MBID:        "rg-2",
					Title:       "In Utero",
					Type:        "album",
					ReleaseDate: &late,
					Monitored:   true,
				},
				{
					MBID:        "rg-1",
					Title:       "Nevermind",
					Type:        "album",
					ReleaseDate: &early,
					Monitored:   true,
				},
			},
		})
		Expect(err).NotTo(HaveOccurred())
		hydrateAlbum(
			ctx,
			store,
			"rg-1",
			TrackSeed{MBID: "t-2", Title: "In Bloom", Disc: 1, Position: 2},
			TrackSeed{
				MBID:     "t-1",
				Title:    "Smells Like Teen Spirit",
				Disc:     1,
				Position: 1,
			},
		)
		return a
	}

	albumByMBID := func(mbid string) *ent.Album {
		GinkgoHelper()
		return client.Album.Query().Where(album.MbidEQ(mbid)).OnlyX(ctx)
	}

	Describe("CreateArtist", func() {
		It(
			"creates the artist with its members and one stub per release group",
			func() {
				a := seed()
				Expect(a.Type).To(Equal(entartist.TypeGroup))
				Expect(a.Since).To(Equal(uint16(1987)))
				Expect(a.Monitor).To(Equal(entartist.MonitorAll))
				Expect(a.Edges.Members).To(HaveLen(1))
				Expect(a.Edges.Members[0].Instruments).To(Equal("guitar,vocals"))
				Expect(a.Edges.Albums).To(HaveLen(2))
				Expect(albumByMBID("rg-2").MetadataFetchedAt).To(BeNil())
			},
		)

		It("defaults the monitor policy to all", func() {
			a, err := store.CreateArtist(
				ctx,
				CreateArtistParams{MBID: "a-9", Name: "X"},
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(a.Monitor).To(Equal(entartist.MonitorAll))
		})

		It("links an existing release group instead of inserting it", func() {
			a := seed()
			rg1 := albumByMBID("rg-1")
			client.Album.UpdateOneID(rg1.ID).
				SetStatus(album.StatusAvailable).SetMonitored(false).ExecX(ctx)

			b, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-2", Name: "Guest Band",
				Albums: []AlbumSeed{
					{
						MBID:      "rg-1",
						Title:     "Nevermind",
						Type:      "album",
						Monitored: true,
					},
					{
						MBID:      "rg-9",
						Title:     "Own Record",
						Type:      "album",
						Monitored: true,
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())

			got := client.Album.Query().Where(album.IDEQ(rg1.ID)).
				WithArtist().WithCoArtists().OnlyX(ctx)
			Expect(got.Edges.Artist.ID).To(Equal(a.ID))
			Expect(got.Edges.CoArtists).To(HaveLen(1))
			Expect(got.Edges.CoArtists[0].ID).To(Equal(b.ID))
			Expect(got.Status).To(Equal(album.StatusAvailable))
			Expect(got.Monitored).To(BeFalse())
			Expect(
				albumByMBID("rg-9").QueryArtist().OnlyIDX(ctx),
			).To(Equal(b.ID))
		})

		It("hands a shared album to a co-artist as the artist is deleted", func() {
			a := seed()
			mk := func(mbid string) *ent.Artist {
				GinkgoHelper()
				x, err := store.CreateArtist(ctx, CreateArtistParams{
					MBID: mbid, Name: mbid,
					Albums: []AlbumSeed{{MBID: "rg-1", Title: "Nevermind"}},
				})
				Expect(err).NotTo(HaveOccurred())
				return x
			}
			b, c := mk("a-b"), mk("a-c")

			moved, err := store.DeleteArtist(ctx, a.ID, nil)
			Expect(err).NotTo(HaveOccurred())
			rg1 := albumByMBID("rg-1")
			Expect(moved).To(Equal([]uint32{rg1.ID}))
			Expect(rg1.QueryArtist().OnlyIDX(ctx)).To(Equal(b.ID))
			Expect(rg1.QueryCoArtists().IDsX(ctx)).To(Equal([]uint32{c.ID}))
			Expect(client.Album.Query().Where(album.MbidEQ("rg-2")).ExistX(ctx)).
				To(BeFalse(), "an unshared album goes with its artist")
			Expect(client.Artist.Query().Where(entartist.IDEQ(a.ID)).ExistX(ctx)).
				To(BeFalse())
		})

		It("logs a shared album's link only once the add commits", func() {
			seed()
			var logs strings.Builder
			GinkgoWriter.TeeTo(&logs)
			DeferCleanup(GinkgoWriter.ClearTeeWriters)

			_, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-2", Name: "Guest",
				Albums: []AlbumSeed{
					{MBID: "rg-1", Title: "Nevermind"},
					{MBID: "rg-x", Title: "Broken", Type: "not-a-type"},
				},
			})
			Expect(err).To(HaveOccurred())
			Expect(logs.String()).NotTo(ContainSubstring("listed shared album"))

			_, err = store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-2", Name: "Guest",
				Albums: []AlbumSeed{{MBID: "rg-1", Title: "Nevermind"}},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(logs.String()).To(ContainSubstring("listed shared album"))
		})

		It("orders the albums newest first and the tracks by position", func() {
			a, err := store.FindArtistByID(ctx, seed().ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(a.Edges.Albums[0].Mbid).To(Equal("rg-2"))
			tracks := a.Edges.Albums[1].Edges.Tracks
			Expect(tracks[0].Title).To(Equal("Smells Like Teen Spirit"))
			Expect(tracks[1].Title).To(Equal("In Bloom"))
		})
	})

	Describe("SetAlbumStatus", func() {
		It("moves only from the listed statuses and reports whether it did", func() {
			a := seed()
			id := a.Edges.Albums[0].ID
			Expect(client.Album.GetX(ctx, id).Status).To(Equal(album.StatusWanted))

			moved, err := store.SetAlbumStatus(ctx, id,
				[]album.Status{album.StatusPaused, album.StatusSkipped},
				album.StatusDownloading)
			Expect(err).NotTo(HaveOccurred())
			Expect(moved).To(BeFalse())

			moved, err = store.SetAlbumStatus(ctx, id,
				[]album.Status{album.StatusPaused, album.StatusWanted},
				album.StatusDownloading)
			Expect(err).NotTo(HaveOccurred())
			Expect(moved).To(BeTrue())
			Expect(client.Album.GetX(ctx, id).Status).
				To(Equal(album.StatusDownloading))
		})
	})

	It("loads an album with its tracks ordered by disc and position", func() {
		seed()
		row, err := store.FindAlbumByID(ctx, albumByMBID("rg-1").ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(row.Edges.Tracks).To(HaveLen(2))
		Expect(row.Edges.Tracks[0].Title).To(Equal("Smells Like Teen Spirit"))
		Expect(row.Edges.Artist).NotTo(BeNil())
	})

	It("reports an unknown album id as not found", func() {
		_, err := store.FindAlbumByID(ctx, 999)
		Expect(ent.IsNotFound(err)).To(BeTrue())
	})

	It("loads a track with its album and artist", func() {
		seed()
		tr := client.Track.Query().Where(track.MbidEQ("t-1")).OnlyX(ctx)
		got, err := store.FindTrackByID(ctx, tr.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Edges.Album.Edges.Artist.Name).To(Equal("Nirvana"))
	})

	It("sets the artist's quality profile", func() {
		a := seed()
		Expect(store.SetArtistQualityProfile(ctx, a.ID, "lossless")).To(Succeed())
		Expect(client.Artist.GetX(ctx, a.ID).QualityProfile).To(Equal("lossless"))
	})

	It("returns nil, nil for an unknown mbid", func() {
		row, err := store.FindArtistByMBID(ctx, "nope")
		Expect(err).NotTo(HaveOccurred())
		Expect(row).To(BeNil())
	})

	It("maps the library artists among the given mbids to their ids", func() {
		a := seed()
		got, err := store.ArtistIDsByMBID(ctx, []string{"a-1", "nope"})
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(map[string]uint32{"a-1": a.ID}))
		empty, err := store.ArtistIDsByMBID(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(empty).To(BeEmpty())
	})

	It("maps the library albums among the given mbids to their ids", func() {
		a := seed()
		Expect(a.Edges.Albums).NotTo(BeEmpty())
		held := a.Edges.Albums[0]
		got, err := store.AlbumIDsByMBID(ctx, []string{held.Mbid, "nope"})
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(map[string]uint32{held.Mbid: held.ID}))
		empty, err := store.AlbumIDsByMBID(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(empty).To(BeEmpty())
	})

	Describe("SetArtistMonitor", func() {
		var a *ent.Artist

		BeforeEach(func() {
			var err error
			a, err = store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-1", Name: "X",
				Albums: []AlbumSeed{
					{
						MBID:        "past",
						Title:       "Past",
						ReleaseDate: day(-30),
						Monitored:   true,
					},
					{
						MBID:        "soon",
						Title:       "Soon",
						ReleaseDate: day(30),
						Monitored:   false,
					},
					{MBID: "undated", Title: "Undated", Monitored: false},
					{
						MBID:        "single",
						Title:       "Single",
						Type:        "single",
						ReleaseDate: day(30),
						Monitored:   true,
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())
		})

		types := []string{"album", "ep"}

		monitored := func() map[string]bool {
			out := map[string]bool{}
			for _, al := range client.Album.Query().AllX(ctx) {
				out[al.Mbid] = al.Monitored
			}
			return out
		}

		DescribeTable("applies the policy to the existing albums",
			func(policy entartist.Monitor, want map[string]bool) {
				Expect(
					store.SetArtistMonitor(ctx, a.ID, policy, types, now),
				).Error().To(Succeed())
				Expect(monitored()).To(Equal(want))
				Expect(client.Artist.GetX(ctx, a.ID).Monitor).To(Equal(policy))
			},
			Entry(
				"all, only the listed types",
				entartist.MonitorAll,
				map[string]bool{
					"past":    true,
					"soon":    true,
					"undated": true,
					"single":  false,
				},
			),
			Entry(
				"none",
				entartist.MonitorNone,
				map[string]bool{
					"past":    false,
					"soon":    false,
					"undated": false,
					"single":  false,
				},
			),
			Entry(
				"future, only the listed types",
				entartist.MonitorFuture,
				map[string]bool{
					"past":    false,
					"soon":    true,
					"undated": true,
					"single":  false,
				},
			),
			Entry(
				"manual leaves the flags alone",
				entartist.MonitorManual,
				map[string]bool{
					"past":    true,
					"soon":    false,
					"undated": false,
					"single":  true,
				},
			),
		)

		It("moves to all keeping every album whose flag was set by hand", func() {
			Expect(
				store.SetArtistMonitor(
					ctx,
					a.ID,
					entartist.MonitorManual,
					types,
					now,
				),
			).Error().To(Succeed())
			albums := map[string]uint32{}
			for _, al := range client.Album.Query().AllX(ctx) {
				albums[al.Mbid] = al.ID
			}
			Expect(
				store.SetAlbumMonitored(ctx, albums["single"], true),
			).To(Succeed())
			Expect(store.SetAlbumMonitored(ctx, albums["soon"], false)).To(Succeed())

			Expect(
				store.MonitorArtistAll(ctx, a.ID, types, now),
			).Error().
				To(Succeed())

			Expect(monitored()).To(Equal(map[string]bool{
				"past":    true,
				"soon":    false,
				"undated": true,
				"single":  true,
			}))
			Expect(client.Artist.GetX(ctx, a.ID).Monitor).
				To(Equal(entartist.MonitorAll))
			Expect(
				client.Album.GetX(ctx, albums["single"]).MonitorPinned,
			).To(BeTrue())
		})

		It("monitors nothing under all when no type is listed", func() {
			Expect(
				store.SetArtistMonitor(ctx, a.ID, entartist.MonitorAll, nil, now),
			).Error().To(Succeed())
			Expect(monitored()).To(HaveEach(BeFalse()))
		})

		It(
			"re-applies every all and future artist's policy, and only theirs",
			func() {
				_, err := store.CreateArtist(ctx, CreateArtistParams{
					MBID: "a-2", Name: "Y", Monitor: entartist.MonitorManual,
					Albums: []AlbumSeed{
						{
							MBID:      "m-single",
							Title:     "S",
							Type:      "single",
							Monitored: true,
						},
					},
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(
					store.SetArtistMonitor(
						ctx,
						a.ID,
						entartist.MonitorAll,
						types,
						now,
					),
				).Error().To(Succeed())

				on, off, err := store.ReapplyMonitorPolicies(
					ctx, []string{"album", "single"}, now,
				)
				Expect(err).NotTo(HaveOccurred())
				Expect([]int{on, off}).To(Equal([]int{1, 0}))
				Expect(monitored()).To(HaveKeyWithValue("single", true))

				on, off, err = store.ReapplyMonitorPolicies(ctx, []string{"ep"}, now)
				Expect(err).NotTo(HaveOccurred())
				Expect([]int{on, off}).To(Equal([]int{0, 4}))
				Expect(monitored()).To(Equal(map[string]bool{
					"past": false, "soon": false, "undated": false, "single": false,
					"m-single": true,
				}))
			},
		)

		It(
			"leaves an album set by hand to the catch-up, until the policy changes",
			func() {
				Expect(
					store.SetArtistMonitor(
						ctx,
						a.ID,
						entartist.MonitorAll,
						types,
						now,
					),
				).Error().To(Succeed())
				Expect(store.SetAlbumMonitored(ctx, albumByMBID("past").ID, false)).
					To(Succeed())
				Expect(store.SetAlbumMonitored(ctx, albumByMBID("single").ID, true)).
					To(Succeed())

				on, off, err := store.ReapplyMonitorPolicies(ctx, types, now)
				Expect(err).NotTo(HaveOccurred())
				Expect([]int{on, off}).To(Equal([]int{0, 0}))
				Expect(monitored()).To(Equal(map[string]bool{
					"past": false, "soon": true, "undated": true, "single": true,
				}))

				Expect(
					store.SetArtistMonitor(
						ctx,
						a.ID,
						entartist.MonitorAll,
						types,
						now,
					),
				).Error().To(Succeed())
				Expect(monitored()).To(Equal(map[string]bool{
					"past": true, "soon": true, "undated": true, "single": false,
				}))
				Expect(
					client.Album.Query().
						Where(album.MonitorPinned(true)).
						CountX(ctx),
				).
					To(BeZero())
			},
		)

		It("leaves the status of an album whose tracks are all monitored", func() {
			client.Album.Update().Where(album.MbidEQ("past")).
				SetStatus(album.StatusAvailable).ExecX(ctx)
			Expect(
				store.SetArtistMonitor(ctx, a.ID, entartist.MonitorNone, types, now),
			).Error().To(Succeed())
			Expect(albumByMBID("past").Status).To(Equal(album.StatusAvailable))
		})

		It("monitors every track again under any policy but manual", func() {
			hydrateAlbum(ctx, store, "past",
				TrackSeed{MBID: "t-1", Title: "One", Disc: 1, Position: 1},
				TrackSeed{MBID: "t-2", Title: "Two", Disc: 1, Position: 2},
			)
			t1 := client.Track.Query().Where(track.MbidEQ("t-1")).OnlyX(ctx)
			t2 := client.Track.Query().Where(track.MbidEQ("t-2")).OnlyX(ctx)
			client.MediaFile.Create().SetPath("/m/1.flac").SetSize(10).
				SetTrackID(t1.ID).ExecX(ctx)
			client.Track.UpdateOneID(t2.ID).SetMonitored(false).ExecX(ctx)
			client.Album.Update().Where(album.MbidEQ("past")).
				SetStatus(album.StatusAvailable).ExecX(ctx)

			Expect(
				store.SetArtistMonitor(
					ctx,
					a.ID,
					entartist.MonitorManual,
					types,
					now,
				),
			).Error().To(Succeed())
			Expect(client.Track.GetX(ctx, t2.ID).Monitored).To(BeFalse())
			Expect(albumByMBID("past").Status).To(Equal(album.StatusAvailable))

			Expect(
				store.SetArtistMonitor(ctx, a.ID, entartist.MonitorAll, types, now),
			).Error().To(Succeed())
			Expect(client.Track.GetX(ctx, t2.ID).Monitored).To(BeTrue())
			Expect(albumByMBID("past").Status).To(Equal(album.StatusWanted))
		})
	})

	Describe("SetTrackMonitored", func() {
		var (
			al     *ent.Album
			tracks []*ent.Track
		)

		seedTracks := func(monitored bool) {
			GinkgoHelper()
			_, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-1", Name: "X",
				Albums: []AlbumSeed{{MBID: "rg", Title: "R", Monitored: monitored}},
			})
			Expect(err).NotTo(HaveOccurred())
			hydrateAlbum(ctx, store, "rg",
				TrackSeed{MBID: "t-1", Title: "One", Disc: 1, Position: 1},
				TrackSeed{MBID: "t-2", Title: "Two", Disc: 1, Position: 2},
				TrackSeed{MBID: "t-3", Title: "Three", Disc: 1, Position: 3},
			)
			al = albumByMBID("rg")
			tracks = client.Track.Query().
				Where(track.HasAlbumWith(album.ID(al.ID))).
				Order(ent.Asc(track.FieldPosition)).
				AllX(ctx)
		}

		flags := func() []bool {
			GinkgoHelper()
			rows := client.Track.Query().
				Where(track.HasAlbumWith(album.ID(al.ID))).
				Order(ent.Asc(track.FieldPosition)).
				AllX(ctx)
			out := make([]bool, len(rows))
			for i, t := range rows {
				out[i] = t.Monitored
			}
			return out
		}

		giveFiles := func(ts ...*ent.Track) {
			GinkgoHelper()
			for _, t := range ts {
				client.MediaFile.Create().
					SetPath(fmt.Sprintf("/m/%d.flac", t.ID)).SetSize(10).
					SetTrackID(t.ID).ExecX(ctx)
			}
		}

		It(
			"settles the album as a track without a file is cut and monitored again",
			func() {
				seedTracks(true)
				giveFiles(tracks[0], tracks[1])

				Expect(
					store.SetTrackMonitored(ctx, tracks[2].ID, false),
				).To(Succeed())
				got := client.Album.GetX(ctx, al.ID)
				Expect(got.Status).To(Equal(album.StatusAvailable))
				Expect(got.MonitorPinned).To(BeTrue())
				Expect(flags()).To(Equal([]bool{true, true, false}))

				Expect(
					store.SetTrackMonitored(ctx, tracks[2].ID, true),
				).To(Succeed())
				Expect(
					client.Album.GetX(ctx, al.ID).Status,
				).To(Equal(album.StatusWanted))
				Expect(flags()).To(Equal([]bool{true, true, true}))
			},
		)

		It("monitors an unmonitored album with only the track picked", func() {
			seedTracks(false)

			By("picking a track of the unmonitored album")
			Expect(store.SetTrackMonitored(ctx, tracks[1].ID, true)).To(Succeed())
			got := client.Album.GetX(ctx, al.ID)
			Expect(got.Monitored).To(BeTrue())
			Expect(got.TracksPicked).To(BeTrue())
			Expect(flags()).To(Equal([]bool{false, true, false}))

			By("cutting the last monitored track")
			Expect(store.SetTrackMonitored(ctx, tracks[1].ID, false)).To(Succeed())
			Expect(client.Album.GetX(ctx, al.ID).Monitored).To(BeFalse())
			Expect(flags()).To(Equal([]bool{false, true, false}))

			By("monitoring the whole album")
			Expect(store.SetAlbumMonitored(ctx, al.ID, true)).To(Succeed())
			Expect(flags()).To(Equal([]bool{true, true, true}))
			Expect(client.Album.GetX(ctx, al.ID).TracksPicked).To(BeFalse())
		})

		It("leaves a downloading album's status alone", func() {
			seedTracks(true)
			giveFiles(tracks[0], tracks[1])
			client.Album.UpdateOneID(al.ID).
				SetStatus(album.StatusDownloading).ExecX(ctx)

			Expect(store.SetTrackMonitored(ctx, tracks[2].ID, false)).To(Succeed())
			Expect(client.Album.GetX(ctx, al.ID).Status).
				To(Equal(album.StatusDownloading))
		})

		It("reports an unknown track as not found", func() {
			Expect(ent.IsNotFound(store.SetTrackMonitored(ctx, 999, true))).
				To(BeTrue())
		})
	})

	Describe("DeleteAlbumTracks", func() {
		It(
			"unmonitors the album, monitors every track and returns it to wanted when the only monitored one goes",
			func() {
				_, err := store.CreateArtist(ctx, CreateArtistParams{
					MBID: "a-1", Name: "X",
					Albums: []AlbumSeed{{MBID: "rg", Title: "R", Monitored: true}},
				})
				Expect(err).NotTo(HaveOccurred())
				hydrateAlbum(ctx, store, "rg",
					TrackSeed{MBID: "t-1", Title: "One", Disc: 1, Position: 1},
					TrackSeed{MBID: "t-2", Title: "Two", Disc: 1, Position: 2},
					TrackSeed{MBID: "t-3", Title: "Three", Disc: 1, Position: 3},
				)
				al := albumByMBID("rg")
				t2 := client.Track.Query().Where(track.MbidEQ("t-2")).OnlyX(ctx)
				client.Track.Update().
					Where(track.HasAlbumWith(album.ID(al.ID)), track.IDNEQ(t2.ID)).
					SetMonitored(false).
					ExecX(ctx)
				client.Album.UpdateOneID(al.ID).
					SetTracksPicked(true).SetStatus(album.StatusAvailable).
					ExecX(ctx)

				Expect(
					store.DeleteAlbumTracks(ctx, al.ID, []uint32{t2.ID}),
				).To(Succeed())

				got := client.Album.GetX(ctx, al.ID)
				Expect(got.Monitored).To(BeFalse())
				Expect(got.TracksPicked).To(BeFalse())
				Expect(got.Status).To(Equal(album.StatusWanted))
				left := client.Track.Query().
					Where(track.HasAlbumWith(album.ID(al.ID))).
					AllX(ctx)
				Expect(left).To(HaveLen(2))
				for _, t := range left {
					Expect(t.Monitored).To(BeTrue(), t.Title)
				}
			},
		)
	})

	Describe("RefreshArtist", func() {
		It("refreshes known albums, creates new ones and returns their ids", func() {
			a := seed()
			rg1 := albumByMBID("rg-1")
			Expect(store.SetAlbumMonitored(ctx, rg1.ID, false)).To(Succeed())
			client.Album.UpdateOneID(rg1.ID).
				SetStatus(album.StatusAvailable).ExecX(ctx)

			_, err := store.RefreshArtist(ctx, a.ID, RefreshArtistParams{
				Name: "Nirvana", Type: "group", Origin: "Aberdeen, United States",
				Since: 1987, Genre: "Rock", DeezerID: 415, WikidataID: "Q11649",
				RefreshedAt: now,
				Members: []MemberSeed{
					{Name: "Dave Grohl", MBID: "m-2"},
					{Name: "Krist Novoselic", MBID: "m-3"},
				},
				Albums: []AlbumSeed{
					{
						MBID:      "rg-1",
						Title:     "Nevermind (Remaster)",
						Type:      "album",
						Monitored: true,
					},
					{MBID: "rg-3", Title: "Bleach", Type: "album", Monitored: true},
					{
						MBID:      "rg-4",
						Title:     "Incesticide",
						Type:      "album",
						Monitored: false,
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(
				client.Album.Query().
					Where(album.HasArtistWith(entartist.IDEQ(a.ID))).
					CountX(ctx),
			).
				To(Equal(3))

			got := client.Album.GetX(ctx, rg1.ID)
			Expect(got.Title).To(Equal("Nevermind (Remaster)"))
			Expect(got.Monitored).To(BeFalse(), "a known album keeps its flag")
			Expect(got.Status).To(Equal(album.StatusAvailable))
			Expect(albumByMBID("rg-3").Monitored).To(BeTrue())
			Expect(albumByMBID("rg-4").Monitored).To(BeFalse())

			row := client.Artist.GetX(ctx, a.ID)
			Expect(row.LastRefreshedAt).NotTo(BeNil())
			Expect(row.Genre).To(Equal("Rock"))
			Expect(row.DeezerID).To(Equal(uint32(415)))
			Expect(row.WikidataID).To(Equal("Q11649"))
			Expect(row.Origin).To(Equal("Aberdeen, United States"))

			members := row.QueryMembers().AllX(ctx)
			Expect(members).To(HaveLen(2))
			Expect(members[0].Name).To(Equal("Dave Grohl"))
		})

		It("refreshes twice without duplicating the link", func() {
			seed()
			b, err := store.CreateArtist(
				ctx,
				CreateArtistParams{MBID: "a-2", Name: "Guest Band"},
			)
			Expect(err).NotTo(HaveOccurred())
			params := RefreshArtistParams{
				Name: "Guest Band", RefreshedAt: now,
				Albums: []AlbumSeed{
					{
						MBID:      "rg-1",
						Title:     "Nevermind",
						Type:      "album",
						Monitored: true,
					},
				},
			}
			for range 2 {
				_, err := store.RefreshArtist(ctx, b.ID, params)
				Expect(err).NotTo(HaveOccurred())
				Expect(
					client.Album.Query().
						Where(album.HasArtistWith(entartist.IDEQ(b.ID))).
						CountX(ctx),
				).
					To(BeZero())
			}
			Expect(albumByMBID("rg-1").QueryCoArtists().IDsX(ctx)).
				To(Equal([]uint32{b.ID}))
			Expect(albumByMBID("rg-1").Title).To(Equal("Nevermind"))
		})

		It(
			"deletes an unlisted album nothing was done with and unmonitors a used one",
			func() {
				a := seed()
				client.Album.Create().SetMbid("bootleg").SetTitle("Super Punk").
					SetArtistID(a.ID).SetMonitored(true).ExecX(ctx)
				tr := client.Track.Create().SetTitle("Time to Relax").SetPosition(1).
					SetAlbumID(albumByMBID("rg-2").ID).SaveX(ctx)
				client.MediaFile.Create().SetPath("/m/1.flac").SetSize(10).
					SetTrackID(tr.ID).ExecX(ctx)
				gone := albumByMBID("bootleg").ID
				client.MediaEvent.Create().SetType("searched").SetAlbumID(gone).
					ExecX(ctx)

				removed, err := store.RefreshArtist(
					ctx,
					a.ID,
					RefreshArtistParams{
						Name:        "Nirvana",
						RefreshedAt: now,
						Albums: []AlbumSeed{
							{MBID: "rg-1", Title: "Nevermind", Type: "album"},
						},
					},
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(removed).To(Equal([]uint32{gone}))
				Expect(
					client.Album.Query().Where(album.MbidEQ("bootleg")).ExistX(ctx),
				).
					To(BeFalse())
				Expect(albumByMBID("rg-2").Monitored).To(BeFalse(), "holds a file")
				Expect(albumByMBID("rg-1").Monitored).To(BeTrue(), "still listed")
			},
		)

		It("prunes nothing on an empty listing", func() {
			a := seed()
			removed, err := store.RefreshArtist(ctx, a.ID, RefreshArtistParams{
				Name: "Nirvana", RefreshedAt: now,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(removed).To(BeEmpty())
			Expect(albumByMBID("rg-2").Monitored).To(BeTrue())
		})

		It("clears the type when MusicBrainz states none", func() {
			a := seed()
			_, err := store.RefreshArtist(ctx, a.ID, RefreshArtistParams{
				Name: "Nirvana", RefreshedAt: now,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(client.Artist.GetX(ctx, a.ID).Type).To(BeEmpty())
		})
	})

	Describe("SetArtistDetails", func() {
		It("writes the overviews that are present and stamps the step", func() {
			a := seed()
			Expect(store.SetArtistDetails(ctx, a.ID, ArtistDetailsParams{
				Overview: "English", OverviewSource: "https://en/x",
			}, now)).To(Succeed())
			row := client.Artist.GetX(ctx, a.ID)
			Expect(row.Overview).To(Equal("English"))
			Expect(row.OverviewSource).To(Equal("https://en/x"))
			Expect(row.OverviewFr).To(BeEmpty())
			Expect(row.DetailsFetchedAt).NotTo(BeNil())

			Expect(store.SetArtistDetails(ctx, a.ID, ArtistDetailsParams{
				OverviewFR: "Francais", OverviewSourceFR: "https://fr/x",
			}, now)).To(Succeed())
			row = client.Artist.GetX(ctx, a.ID)
			Expect(
				row.Overview,
			).To(Equal("English"), "an empty locale keeps what it had")
			Expect(row.OverviewFr).To(Equal("Francais"))
		})
	})

	Describe("SetAlbumHydration", func() {
		var rg2 *ent.Album

		BeforeEach(func() {
			seed()
			rg2 = albumByMBID("rg-2")
		})

		heavy := func() HydrationParams {
			return HydrationParams{
				ReleaseMBID: "rel-1", Barcode: "0720642442524",
				Label: "DGC", CatalogNumber: "DGCD-24425", Country: "US",
				Media: []string{"cd", "vinyl"}, Studio: "Sound City",
				CreditsComplete: true,
				Tracks: []TrackSeed{
					{
						MBID:      "r-1",
						Title:     "Serve the Servants",
						Disc:      1,
						Position:  1,
						Duration:  217,
						Bonus:     true,
						Featuring: []PersonSeed{{Name: "A Guest", MBID: "g-1"}},
						Writers: []MusicCreditSeed{
							{Name: "Kurt Cobain", MBID: "m-1", Role: "composer"},
						},
						Credits: []MusicCreditSeed{
							{Name: "Andy Wallace", Role: "mix"},
						},
						Performers: []PerformerSeed{{
							Name: "Kurt Cobain", MBID: "m-1",
							Instruments: []string{"guitar", "lead vocals"},
						}},
					},
					{
						MBID:     "r-2",
						Title:    "Scentless Apprentice",
						Disc:     1,
						Position: 2,
						Artists:  []PersonSeed{{Name: "Nirvana", MBID: "a-1"}},
					},
				},
				Credits: []MusicCreditSeed{
					{
						Name: "Steve Albini", MBID: "p-1",
						Role: "producer",
					},
					{Name: "Bob Weston", Role: "mastering"},
				},
				Performers: []PerformerSeed{{
					Name: "Pat Smear", MBID: "p-2",
					Instruments: []string{"guitar"}, Guest: true,
				}},
			}
		}

		It("loads only featuring credits per track for a discography", func() {
			Expect(store.SetAlbumHydration(ctx, rg2.ID, heavy(), now)).To(Succeed())

			owner := rg2.QueryArtist().OnlyX(ctx)
			row, err := store.FindArtistByID(ctx, owner.ID)
			Expect(err).NotTo(HaveOccurred())
			var inDiscography *ent.Album
			for _, a := range row.Edges.Albums {
				if a.ID == rg2.ID {
					inDiscography = a
				}
			}
			Expect(inDiscography).NotTo(BeNil())
			Expect(inDiscography.Edges.Credits).NotTo(BeEmpty())
			Expect(inDiscography.Edges.Tracks).To(HaveLen(2))
			first := inDiscography.Edges.Tracks[0].Edges.Credits
			Expect(first).To(HaveLen(1))
			Expect(first[0].Kind).To(Equal(musiccredit.KindFeaturing))
			Expect(inDiscography.Edges.Tracks[1].Edges.Credits).To(BeEmpty())

			full, err := store.FindAlbumByID(ctx, rg2.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(len(full.Edges.Tracks[0].Edges.Credits)).To(BeNumerically(">", 1))
			Expect(full.Edges.Tracks[1].Edges.Credits).NotTo(BeEmpty())
		})

		It(
			"loads each track's artists and writers for a discography's credits",
			func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())

				owner := rg2.QueryArtist().OnlyX(ctx)
				row, err := store.FindArtistTrackCredits(ctx, owner.ID)
				Expect(err).NotTo(HaveOccurred())
				var kinds []musiccredit.Kind
				for _, a := range row.Edges.Albums {
					Expect(
						a.Edges.Credits,
					).To(BeEmpty(), "an album's own credits are the detail's")
					for _, t := range a.Edges.Tracks {
						Expect(t.Edges.MediaFiles).To(BeEmpty())
						for _, c := range t.Edges.Credits {
							kinds = append(kinds, c.Kind)
						}
					}
				}
				Expect(
					kinds,
				).To(ConsistOf(musiccredit.KindWriter, musiccredit.KindArtist))
			},
		)

		It("stores the album facts, tracks and every credit in one go", func() {
			Expect(store.SetAlbumHydration(ctx, rg2.ID, heavy(), now)).To(Succeed())
			got, err := store.FindAlbumByID(ctx, rg2.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Label).To(Equal("DGC"))
			Expect(got.CatalogNumber).To(Equal("DGCD-24425"))
			Expect(got.Country).To(Equal("US"))
			Expect(got.Media).To(Equal("cd,vinyl"))
			Expect(got.Studio).To(Equal("Sound City"))
			Expect(got.Barcode).To(Equal("0720642442524"))
			Expect(got.ReleaseMbid).To(Equal("rel-1"))
			Expect(got.MetadataFetchedAt).NotTo(BeNil())
			Expect(got.CreditsFetchedAt).NotTo(BeNil())
			Expect(got.CreditsVersion).To(Equal(library.MusicCreditsVersion))
			Expect(got.Edges.Tracks).To(HaveLen(2))

			first := got.Edges.Tracks[0]
			Expect(first.Bonus).To(BeTrue())
			Expect(first.Duration).To(Equal(uint32(217)))
			byKind := map[musiccredit.Kind]*ent.MusicCredit{}
			for _, c := range first.Edges.Credits {
				byKind[c.Kind] = c
			}
			Expect(byKind).To(HaveLen(4))
			Expect(
				byKind[musiccredit.KindWriter].Role,
			).To(Equal(musiccredit.RoleComposer))
			Expect(
				byKind[musiccredit.KindCredit].Role,
			).To(Equal(musiccredit.RoleMix))
			Expect(byKind[musiccredit.KindPerformer].Instruments).
				To(Equal("guitar,lead vocals"))

			Expect(got.Edges.Credits).To(HaveLen(3))
			perf := client.MusicCredit.Query().Where(
				musiccredit.KindEQ(musiccredit.KindPerformer),
				musiccredit.HasAlbum(),
			).OnlyX(ctx)
			Expect(perf.Guest).To(BeTrue())
			Expect(perf.Instruments).To(Equal("guitar"))
		})

		It("updates tracks in place so a track keeps its file", func() {
			Expect(store.SetAlbumHydration(ctx, rg2.ID, heavy(), now)).To(Succeed())
			tr := client.Track.Query().Where(track.MbidEQ("r-1")).OnlyX(ctx)
			client.MediaFile.Create().SetPath("/m/1.flac").SetSize(10).
				SetTrackID(tr.ID).ExecX(ctx)

			p := heavy()
			p.Tracks[0].Title = "Serve the Servants (2013)"
			Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())

			again := client.Track.Query().Where(track.MbidEQ("r-1")).OnlyX(ctx)
			Expect(again.ID).To(Equal(tr.ID))
			Expect(again.Title).To(Equal("Serve the Servants (2013)"))
			Expect(again.QueryMediaFiles().CountX(ctx)).To(Equal(1))
			Expect(
				client.Track.Query().Where(track.HasAlbumWith(album.IDEQ(rg2.ID))).
					CountX(ctx),
			).To(Equal(2))
		})

		It(
			"drops a track the release no longer lists unless it holds a file",
			func() {
				p := heavy()
				p.Tracks = append(
					p.Tracks,
					TrackSeed{MBID: "r-3", Title: "Bonus", Disc: 1, Position: 3},
					TrackSeed{
						MBID:     "r-4",
						Title:    "Bonus Held",
						Disc:     1,
						Position: 4,
					},
				)
				Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())
				held := client.Track.Query().Where(track.MbidEQ("r-4")).OnlyX(ctx)
				client.MediaFile.Create().SetPath("/m/4.flac").SetSize(10).
					SetTrackID(held.ID).ExecX(ctx)

				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())
				left := client.Track.Query().
					Where(track.HasAlbumWith(album.IDEQ(rg2.ID))).
					Order(ent.Asc(track.FieldPosition)).
					AllX(ctx)
				Expect(left).To(HaveLen(3))
				Expect(left[2].ID).To(Equal(held.ID))
			},
		)

		Context("with tracks cut", func() {
			byMBID := func(mbid string) *ent.Track {
				GinkgoHelper()
				return client.Track.Query().Where(
					track.MbidEQ(mbid),
					track.HasAlbumWith(album.IDEQ(rg2.ID)),
				).OnlyX(ctx)
			}
			cut := func(mbid string) {
				GinkgoHelper()
				client.Track.UpdateOne(byMBID(mbid)).SetMonitored(false).ExecX(ctx)
			}
			withBonus := func() HydrationParams {
				p := heavy()
				p.Tracks = append(p.Tracks, TrackSeed{
					MBID: "r-3", Title: "Bonus", Disc: 1, Position: 3,
				})
				return p
			}

			BeforeEach(func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())
				client.Album.UpdateOneID(rg2.ID).SetMonitored(true).ExecX(ctx)
			})

			It("keeps a recognized track cut", func() {
				cut("r-1")
				p := heavy()
				p.Tracks[0].Title = "Serve the Servants (2013)"

				Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())

				Expect(byMBID("r-1").Monitored).To(BeFalse())
				Expect(byMBID("r-2").Monitored).To(BeTrue())
			})

			It("monitors a new track", func() {
				cut("r-1")

				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, withBonus(), now),
				).To(Succeed())

				Expect(byMBID("r-3").Monitored).To(BeTrue())
				Expect(byMBID("r-1").Monitored).To(BeFalse())
			})

			It(
				"leaves a new track cut when the album was picked by a track",
				func() {
					cut("r-1")
					client.Album.UpdateOneID(rg2.ID).
						SetTracksPicked(true).
						ExecX(ctx)

					Expect(
						store.SetAlbumHydration(ctx, rg2.ID, withBonus(), now),
					).To(Succeed())

					Expect(byMBID("r-3").Monitored).To(BeFalse())
					Expect(byMBID("r-2").Monitored).To(BeTrue())
				},
			)

			It(
				"unmonitors the album and monitors every track when an edition drops the only monitored one",
				func() {
					cut("r-1")
					client.Album.UpdateOneID(rg2.ID).SetTracksPicked(true).ExecX(ctx)
					p := heavy()
					p.Tracks = []TrackSeed{
						p.Tracks[0],
						{MBID: "r-3", Title: "Bonus", Disc: 1, Position: 3},
					}

					Expect(
						store.SetAlbumHydration(ctx, rg2.ID, p, now),
					).To(Succeed())

					got := client.Album.GetX(ctx, rg2.ID)
					Expect(got.Monitored).To(BeFalse())
					Expect(got.TracksPicked).To(BeFalse())
					left := client.Track.Query().
						Where(track.HasAlbumWith(album.IDEQ(rg2.ID))).
						AllX(ctx)
					Expect(left).To(HaveLen(2))
					for _, t := range left {
						Expect(t.Monitored).To(BeTrue(), t.Title)
					}
				},
			)
		})

		Context("when the new track list completes the album", func() {
			// Two tracks of the heavy listing plus a bonus one: the files are
			// of the standard edition, so only the first two hold one.
			pressing := func() HydrationParams {
				p := heavy()
				p.Tracks = append(p.Tracks, TrackSeed{
					MBID: "r-3", Title: "Bonus", Disc: 1, Position: 3,
				})
				return p
			}
			holdListed := func() {
				GinkgoHelper()
				for i, mbid := range []string{"r-1", "r-2"} {
					tr := client.Track.Query().Where(
						track.MbidEQ(mbid),
						track.HasAlbumWith(album.IDEQ(rg2.ID)),
					).OnlyX(ctx)
					client.MediaFile.Create().
						SetPath(fmt.Sprintf("/m/%d.flac", i)).SetSize(10).
						SetTrackID(tr.ID).ExecX(ctx)
				}
			}

			It("moves a failed album to available and clears the reason", func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, pressing(), now),
				).To(Succeed())
				holdListed()
				client.Album.UpdateOneID(rg2.ID).
					SetStatus(album.StatusFailed).
					SetFailureReason("every track this release matched already holds a file").
					ExecX(ctx)

				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())

				got := client.Album.GetX(ctx, rg2.ID)
				Expect(got.Status).To(Equal(album.StatusAvailable))
				Expect(got.FailureReason).To(BeEmpty())
			})

			It("moves a wanted album to available", func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, pressing(), now),
				).To(Succeed())
				holdListed()
				client.Album.UpdateOneID(rg2.ID).
					SetStatus(album.StatusWanted).ExecX(ctx)

				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())

				Expect(client.Album.GetX(ctx, rg2.ID).Status).
					To(Equal(album.StatusAvailable))
			})

			It("leaves an album in flight to its record", func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, pressing(), now),
				).To(Succeed())
				holdListed()
				client.Album.UpdateOneID(rg2.ID).
					SetStatus(album.StatusDownloading).ExecX(ctx)

				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())

				Expect(client.Album.GetX(ctx, rg2.ID).Status).
					To(Equal(album.StatusDownloading))
			})

			It("keeps a failed album that is still missing a track", func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())
				holdListed()
				client.Album.UpdateOneID(rg2.ID).
					SetStatus(album.StatusFailed).SetFailureReason("boom").
					ExecX(ctx)

				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, pressing(), now),
				).To(Succeed())

				got := client.Album.GetX(ctx, rg2.ID)
				Expect(got.Status).To(Equal(album.StatusFailed))
				Expect(got.FailureReason).To(Equal("boom"))
			})

			It("returns an available album to wanted when a track is added", func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())
				holdListed()
				client.Album.UpdateOneID(rg2.ID).
					SetStatus(album.StatusAvailable).ExecX(ctx)

				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, pressing(), now),
				).To(Succeed())

				Expect(client.Album.GetX(ctx, rg2.ID).Status).
					To(Equal(album.StatusWanted))
			})

			It(
				"keeps an available album whose added track is not monitored",
				func() {
					Expect(
						store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
					).To(Succeed())
					holdListed()
					client.Album.UpdateOneID(rg2.ID).
						SetStatus(album.StatusAvailable).SetTracksPicked(true).
						ExecX(ctx)

					Expect(
						store.SetAlbumHydration(ctx, rg2.ID, pressing(), now),
					).To(Succeed())

					Expect(client.Album.GetX(ctx, rg2.ID).Status).
						To(Equal(album.StatusAvailable))
				},
			)
		})

		Context("when a re-pick lays the album out differently", func() {
			albumTracks := func() []*ent.Track {
				GinkgoHelper()
				return client.Track.Query().
					Where(track.HasAlbumWith(album.IDEQ(rg2.ID))).
					Order(ent.Asc(track.FieldDisc), ent.Asc(track.FieldPosition)).
					AllX(ctx)
			}
			holdFile := func(mbid, path string) *ent.Track {
				GinkgoHelper()
				row := client.Track.Query().Where(
					track.MbidEQ(mbid),
					track.HasAlbumWith(album.IDEQ(rg2.ID)),
				).FirstX(ctx)
				client.MediaFile.Create().SetPath(path).SetSize(10).
					SetTrackID(row.ID).ExecX(ctx)
				return row
			}
			hydrate := func(tracks ...TrackSeed) {
				GinkgoHelper()
				p := heavy()
				p.Tracks = tracks
				Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())
			}
			serve := TrackSeed{
				MBID:     "r-1",
				Title:    "Serve the Servants",
				Disc:     1,
				Position: 1,
			}

			It("moves a held file's track to the recording's new position", func() {
				hydrate(
					serve,
					TrackSeed{MBID: "r-2", Title: "Scentless", Disc: 2, Position: 1},
				)
				held := holdFile("r-2", "/m/2.flac")

				hydrate(
					serve,
					TrackSeed{MBID: "r-2", Title: "Scentless", Disc: 1, Position: 2},
				)

				rows := albumTracks()
				Expect(rows).To(HaveLen(2))
				Expect(rows[1].ID).To(Equal(held.ID))
				Expect(rows[1].Disc).To(Equal(uint8(1)))
				Expect(rows[1].Position).To(Equal(uint16(2)))
			})

			It("folds the empty twin an earlier re-pick left behind", func() {
				hydrate(
					TrackSeed{MBID: "r-2", Title: "Scentless", Disc: 1, Position: 2},
					TrackSeed{MBID: "r-2", Title: "Scentless", Disc: 2, Position: 1},
				)
				held := client.Track.Query().
					Where(track.MbidEQ("r-2"), track.DiscEQ(2)).OnlyX(ctx)
				client.MediaFile.Create().SetPath("/m/2.flac").SetSize(10).
					SetTrackID(held.ID).ExecX(ctx)

				hydrate(
					serve,
					TrackSeed{MBID: "r-2", Title: "Scentless", Disc: 1, Position: 2},
				)

				rows := albumTracks()
				Expect(rows).To(HaveLen(2))
				Expect(rows[1].ID).To(Equal(held.ID))
				Expect(rows[1].Disc).To(Equal(uint8(1)))
			})

			It("gives a recording listed twice one row per listing", func() {
				first := TrackSeed{
					MBID:     "r-2",
					Title:    "Reprise",
					Disc:     1,
					Position: 1,
				}
				second := TrackSeed{
					MBID:     "r-2",
					Title:    "Reprise",
					Disc:     1,
					Position: 2,
				}
				hydrate(first, second)
				before := albumTracks()
				client.MediaFile.Create().SetPath("/m/1.flac").SetSize(10).
					SetTrackID(before[0].ID).ExecX(ctx)
				client.MediaFile.Create().SetPath("/m/2.flac").SetSize(10).
					SetTrackID(before[1].ID).ExecX(ctx)

				hydrate(first, second)

				rows := albumTracks()
				Expect(rows).To(HaveLen(2))
				Expect(rows[0].ID).To(Equal(before[0].ID))
				Expect(rows[1].ID).To(Equal(before[1].ID))
			})

			It("never hands a held file to another song at its position", func() {
				hydrate(serve)
				held := holdFile("r-1", "/m/1.flac")

				hydrate(
					TrackSeed{
						MBID:     "r-9",
						Title:    "Another Song",
						Disc:     1,
						Position: 1,
					},
				)

				got := client.Track.GetX(ctx, held.ID)
				Expect(got.Mbid).To(Equal("r-1"))
				Expect(got.Title).To(Equal("Serve the Servants"))
				Expect(client.Track.Query().Where(
					track.MbidEQ("r-9"),
					track.Not(track.HasMediaFiles()),
				).CountX(ctx)).To(Equal(1))
			})

			It("keeps a held file through a recording merge", func() {
				hydrate(serve)
				held := holdFile("r-1", "/m/1.flac")

				hydrate(
					TrackSeed{
						MBID:     "r-merged",
						Title:    "Serve The Servants",
						Disc:     1,
						Position: 1,
					},
				)

				rows := albumTracks()
				Expect(rows).To(HaveLen(1))
				Expect(rows[0].ID).To(Equal(held.ID))
				Expect(rows[0].Mbid).To(Equal("r-merged"))
			})

			It(
				"keeps a held file at its position over an empty row of the listed recording",
				func() {
					hydrate(
						TrackSeed{
							MBID:     "r-old",
							Title:    "A.06",
							Disc:     4,
							Position: 1,
						},
						TrackSeed{
							MBID:     "r-new",
							Title:    "A.06",
							Disc:     2,
							Position: 1,
						},
					)
					held := holdFile("r-old", "/m/a06.flac")

					hydrate(
						TrackSeed{
							MBID:     "r-new",
							Title:    "A.06",
							Disc:     4,
							Position: 1,
						},
					)

					rows := albumTracks()
					Expect(rows).To(HaveLen(1))
					Expect(rows[0].ID).To(Equal(held.ID))
					Expect(rows[0].Mbid).To(Equal("r-new"))
					Expect(rows[0].Disc).To(Equal(uint8(4)))
				},
			)

			It(
				"folds the empty twin of the listed recording at a held file's position",
				func() {
					hydrate(
						TrackSeed{
							MBID:     "r-old",
							Title:    "A.06",
							Disc:     4,
							Position: 1,
						},
						TrackSeed{
							MBID:     "r-new",
							Title:    "A.06",
							Disc:     4,
							Position: 1,
						},
					)
					held := holdFile("r-old", "/m/a06.flac")

					hydrate(
						TrackSeed{
							MBID:     "r-new",
							Title:    "A.06",
							Disc:     4,
							Position: 1,
						},
					)

					rows := albumTracks()
					Expect(rows).To(HaveLen(1))
					Expect(rows[0].ID).To(Equal(held.ID))
					Expect(rows[0].Mbid).To(Equal("r-new"))
				},
			)

			It(
				"moves held files to their titles when the edition shifts them under other recordings",
				func() {
					hydrate(
						TrackSeed{
							MBID:     "r-8",
							Title:    "Red Light‐Green Light",
							Disc:     1,
							Position: 8,
						},
						TrackSeed{
							MBID:     "r-9",
							Title:    "The Only One",
							Disc:     1,
							Position: 9,
						},
						TrackSeed{
							MBID:     "r-10",
							Title:    "Lonely World",
							Disc:     1,
							Position: 10,
						},
					)
					kept := holdFile("r-8", "/m/08.flac")
					one := holdFile("r-9", "/m/09.flac")
					lonely := holdFile("r-10", "/m/10.flac")

					// Take It Home at 9; the songs after it on other recordings.
					hydrate(
						TrackSeed{
							MBID:     "r-8",
							Title:    "Red Light‐Green Light",
							Disc:     1,
							Position: 8,
						},
						TrackSeed{
							MBID:     "d-9",
							Title:    "Take It Home",
							Disc:     1,
							Position: 9,
						},
						TrackSeed{
							MBID:     "d-10",
							Title:    "The Only One",
							Disc:     1,
							Position: 10,
						},
						TrackSeed{
							MBID:     "d-11",
							Title:    "Lonely World",
							Disc:     1,
							Position: 11,
						},
					)

					rows := albumTracks()
					Expect(rows).To(HaveLen(4))
					Expect(rows[0].ID).To(Equal(kept.ID))
					Expect(rows[1].Title).To(Equal("Take It Home"))
					Expect(rows[1].QueryMediaFiles().ExistX(ctx)).To(BeFalse())
					Expect(rows[2].ID).To(Equal(one.ID))
					Expect(rows[2].Mbid).To(Equal("d-10"))
					Expect(rows[2].Position).To(Equal(uint16(10)))
					Expect(rows[3].ID).To(Equal(lonely.ID))
					Expect(rows[3].Position).To(Equal(uint16(11)))
				},
			)

			It(
				"keeps a held file at its position when the edition drops a guest from the title",
				func() {
					hydrate(
						TrackSeed{
							MBID:     "r-old",
							Title:    "One Step Closer (feat. Jonathan Davis) (Live Projekt Revolution 2004)",
							Disc:     5,
							Position: 10,
						},
					)
					held := holdFile("r-old", "/m/closer.flac")

					hydrate(
						TrackSeed{
							MBID:     "r-new",
							Title:    "One Step Closer (live Projekt Revolution 2004)",
							Disc:     5,
							Position: 10,
						},
					)

					rows := albumTracks()
					Expect(rows).To(HaveLen(1))
					Expect(rows[0].ID).To(Equal(held.ID))
					Expect(rows[0].Mbid).To(Equal("r-new"))
				},
			)

			It(
				"keeps a held file at its position under a title another release gives it",
				func() {
					hydrate(serve)
					held := holdFile("r-1", "/m/1.flac")
					client.Track.UpdateOneID(held.ID).
						SetTitle("Сервис").
						SetAliases([]string{"Serve the Servants"}).
						ExecX(ctx)

					hydrate(
						TrackSeed{
							MBID:     "r-merged",
							Title:    "Serve the Servants",
							Disc:     1,
							Position: 1,
						},
					)

					rows := albumTracks()
					Expect(rows).To(HaveLen(1))
					Expect(rows[0].ID).To(Equal(held.ID))
				},
			)

			It("reuses an empty row at a position another song takes", func() {
				hydrate(serve)
				empty := albumTracks()[0]

				hydrate(
					TrackSeed{
						MBID:     "r-9",
						Title:    "Another Song",
						Disc:     1,
						Position: 1,
					},
				)

				rows := albumTracks()
				Expect(rows).To(HaveLen(1))
				Expect(rows[0].ID).To(Equal(empty.ID))
				Expect(rows[0].Mbid).To(Equal("r-9"))
			})
		})

		It("keeps every stored track when the release lists none", func() {
			Expect(store.SetAlbumHydration(ctx, rg2.ID, heavy(), now)).To(Succeed())
			p := heavy()
			p.Tracks = nil
			Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())
			Expect(
				client.Track.Query().Where(track.HasAlbumWith(album.IDEQ(rg2.ID))).
					CountX(ctx),
			).To(Equal(2))
		})

		It(
			"replaces credits on a repeat heavy call instead of stacking them",
			func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())
				Expect(client.MusicCredit.Query().Where(
					musiccredit.HasAlbumWith(album.IDEQ(rg2.ID)),
				).CountX(ctx)).To(Equal(3))
				Expect(client.MusicCredit.Query().Where(
					musiccredit.KindEQ(musiccredit.KindWriter),
				).CountX(ctx)).To(Equal(1))
			},
		)

		It("stores each track's artists", func() {
			p := heavy()
			p.Tracks[0].Artists = []PersonSeed{{Name: "311", MBID: "a-311"}}
			p.Tracks[0].ArtistCredit = "311"
			Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())
			Expect(
				client.Track.Query().
					Where(track.MbidEQ("r-1")).
					OnlyX(ctx).
					ArtistCredit,
			).To(Equal("311"))
			rows := client.MusicCredit.Query().Where(
				musiccredit.KindEQ(musiccredit.KindArtist),
				musiccredit.HasTrackWith(track.MbidEQ("r-1")),
			).AllX(ctx)
			Expect(rows).To(HaveLen(1))
			Expect(rows[0].Name).To(Equal("311"))
			Expect(rows[0].Mbid).To(Equal("a-311"))

			p.Tracks[0].Artists = nil
			p.CreditsComplete = false
			Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())
			Expect(client.MusicCredit.Query().Where(
				musiccredit.KindEQ(musiccredit.KindArtist),
				musiccredit.HasTrackWith(track.MbidEQ("r-1")),
			).CountX(ctx)).To(BeZero(), "the light call carries artists too")
		})

		It("keeps stored credits when only the light fallback succeeded", func() {
			Expect(store.SetAlbumHydration(ctx, rg2.ID, heavy(), now)).To(Succeed())
			light := heavy()
			light.CreditsComplete = false
			light.Credits, light.Performers, light.Studio = nil, nil, ""
			light.Tracks[0].Writers = nil
			light.Tracks[0].Featuring = nil
			Expect(store.SetAlbumHydration(ctx, rg2.ID, light, now)).To(Succeed())

			got := client.Album.GetX(ctx, rg2.ID)
			Expect(got.Studio).To(Equal("Sound City"))
			Expect(client.MusicCredit.Query().Where(
				musiccredit.HasAlbumWith(album.IDEQ(rg2.ID)),
			).CountX(ctx)).To(Equal(3))
			Expect(client.MusicCredit.Query().Where(
				musiccredit.KindEQ(musiccredit.KindWriter),
			).CountX(ctx)).To(Equal(1))
			Expect(client.MusicCredit.Query().Where(
				musiccredit.KindEQ(musiccredit.KindFeaturing),
			).CountX(ctx)).To(BeZero(), "featuring comes from the light call too")
			Expect(client.MusicCredit.Query().Where(
				musiccredit.HasTrack(),
				musiccredit.KindIn(musiccredit.KindCredit, musiccredit.KindPerformer),
			).
				CountX(ctx)).To(Equal(2))
		})

		It(
			"backfills the albums holding files whose details predate the tag writer",
			func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())
				tr := client.Track.Query().Where(track.MbidEQ("r-1")).OnlyX(ctx)
				client.MediaFile.Create().SetPath("/m/1.flac").SetSize(10).
					SetTrackID(tr.ID).ExecX(ctx)
				waiting := func() []uint32 {
					rows, err := store.ListAlbumsAwaitingDetails(
						ctx, now.Add(time.Minute), 10)
					Expect(err).NotTo(HaveOccurred())
					ids := make([]uint32, len(rows))
					for i, a := range rows {
						ids[i] = a.ID
					}
					return ids
				}
				Expect(waiting()).To(BeEmpty())

				client.Album.UpdateOneID(rg2.ID).SetCreditsVersion(0).ExecX(ctx)
				Expect(waiting()).To(ConsistOf(rg2.ID))

				client.Album.UpdateOneID(rg2.ID).ClearCreditsFetchedAt().ExecX(ctx)
				Expect(
					waiting(),
				).To(BeEmpty(), "a heavy call that never succeeded is the credits sweep's")
			},
		)

		It(
			"lists a held album whose tracks carry no artists, however large, once its retry is due",
			func() {
				p := heavy()
				p.Tracks[1].Artists = nil
				Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())
				tr := client.Track.Query().Where(track.MbidEQ("r-1")).OnlyX(ctx)
				client.MediaFile.Create().SetPath("/m/1.flac").SetSize(10).
					SetTrackID(tr.ID).ExecX(ctx)
				creates := make([]*ent.TrackCreate, MaxCreditsTracks)
				for i := range creates {
					creates[i] = client.Track.Create().SetTitle(fmt.Sprint(i)).
						SetPosition(uint16(i + 3)).SetAlbumID(rg2.ID)
				}
				client.Track.CreateBulk(creates...).ExecX(ctx)
				list := func(retryBefore time.Time) []*ent.Album {
					GinkgoHelper()
					rows, err := store.ListAlbumsAwaitingDetails(
						ctx,
						retryBefore,
						10,
					)
					Expect(err).NotTo(HaveOccurred())
					return rows
				}

				Expect(list(now.Add(-time.Hour))).To(BeEmpty())
				Expect(list(now.Add(time.Minute))).To(HaveLen(1))

				p.Tracks[1].Artists = []PersonSeed{{Name: "Nirvana", MBID: "a-1"}}
				Expect(store.SetAlbumHydration(ctx, rg2.ID, p, now)).To(Succeed())
				Expect(list(now.Add(time.Minute))).To(BeEmpty())
			},
		)

		It("lists a held album whose edition has no formats stored", func() {
			Expect(store.SetAlbumHydration(ctx, rg2.ID, heavy(), now)).To(Succeed())
			client.Album.UpdateOneID(rg2.ID).ClearEditionFormats().ExecX(ctx)
			list := func() []*ent.Album {
				GinkgoHelper()
				rows, err := store.ListAlbumsAwaitingDetails(
					ctx, now.Add(time.Minute), 10)
				Expect(err).NotTo(HaveOccurred())
				return rows
			}
			Expect(list()).To(BeEmpty(), "an album holding nothing waits its turn")

			tr := client.Track.Query().Where(track.MbidEQ("r-1")).OnlyX(ctx)
			client.MediaFile.Create().SetPath("/m/1.flac").SetSize(10).
				SetTrackID(tr.ID).ExecX(ctx)
			Expect(list()).To(HaveLen(1))
		})

		It("backfills a monitored album's aliases, files or not", func() {
			Expect(store.SetAlbumHydration(ctx, rg2.ID, heavy(), now)).To(Succeed())
			list := func() []*ent.Album {
				rows, err := store.ListAlbumsAwaitingDetails(
					ctx, now.Add(time.Minute), 10)
				Expect(err).NotTo(HaveOccurred())
				return rows
			}
			Expect(list()).To(BeEmpty(), "hydration wrote a list")

			client.Album.UpdateOneID(rg2.ID).ClearAliases().ExecX(ctx)
			Expect(list()).To(HaveLen(1))

			client.Album.UpdateOneID(rg2.ID).SetMonitored(false).ExecX(ctx)
			Expect(list()).To(BeEmpty())
		})

		It(
			"does not list an outdated credits layout again until its retry is due, nor one too large for the heavy call",
			func() {
				Expect(
					store.SetAlbumHydration(ctx, rg2.ID, heavy(), now),
				).To(Succeed())
				tr := client.Track.Query().Where(track.MbidEQ("r-1")).OnlyX(ctx)
				client.MediaFile.Create().SetPath("/m/1.flac").SetSize(10).
					SetTrackID(tr.ID).ExecX(ctx)
				client.Album.UpdateOneID(rg2.ID).SetCreditsVersion(0).ExecX(ctx)
				list := func(retryBefore time.Time) []*ent.Album {
					rows, err := store.ListAlbumsAwaitingDetails(
						ctx,
						retryBefore,
						10,
					)
					Expect(err).NotTo(HaveOccurred())
					return rows
				}

				// Fetched at now: a refetch that fell back to the light call
				// leaves the version, and must not head the list again at once.
				Expect(list(now.Add(-time.Hour))).To(BeEmpty())
				Expect(list(now.Add(time.Minute))).To(HaveLen(1))

				creates := make([]*ent.TrackCreate, MaxCreditsTracks)
				for i := range creates {
					creates[i] = client.Track.Create().SetTitle(fmt.Sprint(i)).
						SetPosition(uint16(i + 2)).SetAlbumID(rg2.ID)
				}
				client.Track.CreateBulk(creates...).ExecX(ctx)
				Expect(list(now.Add(time.Minute))).To(BeEmpty(),
					"a release the heavy call cannot carry never moves its version")

				client.Album.UpdateOneID(rg2.ID).ClearGenres().ExecX(ctx)
				Expect(list(now.Add(-time.Hour))).To(HaveLen(1),
					"missing genres come from the release-group call, whatever the size")
			},
		)

		It("leaves credits_fetched_at empty after a light call", func() {
			light := HydrationParams{
				Tracks: []TrackSeed{{MBID: "r-1", Title: "T", Disc: 1, Position: 1}},
			}
			Expect(store.SetAlbumHydration(ctx, rg2.ID, light, now)).To(Succeed())
			got := client.Album.GetX(ctx, rg2.ID)
			Expect(got.MetadataFetchedAt).NotTo(BeNil())
			Expect(got.CreditsFetchedAt).To(BeNil())
		})

		It("stamps an album that came back with no tracks", func() {
			Expect(store.SetAlbumHydration(ctx, rg2.ID, HydrationParams{}, now)).
				To(Succeed())
			Expect(client.Album.GetX(ctx, rg2.ID).MetadataFetchedAt).NotTo(BeNil())
		})

		It("never touches status or monitored", func() {
			client.Album.UpdateOneID(rg2.ID).SetMonitored(false).
				SetStatus(album.StatusPaused).ExecX(ctx)
			Expect(store.SetAlbumHydration(ctx, rg2.ID, heavy(), now)).To(Succeed())
			got := client.Album.GetX(ctx, rg2.ID)
			Expect(got.Monitored).To(BeFalse())
			Expect(got.Status).To(Equal(album.StatusPaused))
		})
	})

	Describe("the artist list", func() {
		BeforeEach(func() {
			a := seed()
			Expect(a).NotTo(BeNil())
			_, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-2", Name: "Björk", SortName: "Bjork", Genre: "Electronic",
				Monitor: entartist.MonitorNone,
				Albums: []AlbumSeed{
					{MBID: "b-1", Title: "Homogénic", ReleaseDate: day(-400)},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			_, err = store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-3", Name: "Zebra", SortName: "Zebra",
				Albums: []AlbumSeed{
					{
						MBID:        "z-1",
						Title:       "Coming",
						ReleaseDate: day(60),
						Monitored:   true,
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			client.Album.Update().Where(album.MbidEQ("rg-1")).
				SetStatus(album.StatusAvailable).ExecX(ctx)
			client.Album.Update().Where(album.MbidEQ("rg-2")).
				SetStatus(album.StatusDownloading).ExecX(ctx)
		})

		names := func(p ListArtistsParams) []string {
			GinkgoHelper()
			p.Now = now
			if p.Limit == 0 {
				p.Limit = 50
			}
			rows, _, err := store.ListArtists(ctx, p)
			Expect(err).NotTo(HaveOccurred())
			out := make([]string, len(rows))
			for i, r := range rows {
				out[i] = r.Name
			}
			return out
		}

		Context("with an album Zebra is also credited on", func() {
			var zebra *ent.Artist

			BeforeEach(func() {
				zebra = client.Artist.Query().
					Where(entartist.MbidEQ("a-3")).OnlyX(ctx)
				_, err := store.RefreshArtist(ctx, zebra.ID, RefreshArtistParams{
					Name: "Zebra", SortName: "Zebra", RefreshedAt: now,
					Albums: []AlbumSeed{
						{MBID: "rg-2", Title: "In Utero", Type: "album"},
						{MBID: "z-1", Title: "Coming", Type: "album"},
					},
				})
				Expect(err).NotTo(HaveOccurred())
			})

			It("lists a co-album under the co-artist", func() {
				Expect(names(ListArtistsParams{Query: "utero", Sort: "name"})).
					To(Equal([]string{"Nirvana", "Zebra"}))
				row, err := store.FindArtistByID(ctx, zebra.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(row.Edges.CoAlbums).To(HaveLen(1))
				Expect(ArtistAlbums(row)).To(HaveLen(2))
			})

			It("rolls a co-album into the co-artist's status", func() {
				Expect(
					names(ListArtistsParams{Status: "downloading", Sort: "name"}),
				).
					To(Equal([]string{"Nirvana", "Zebra"}))
			})
		})

		It(
			"sorts by the displayed name, not sort_name, and flips with order",
			func() {
				client.Artist.Update().Where(entartist.NameEQ("Zebra")).
					SetSortName("Aardvark, Zebra").ExecX(ctx)
				Expect(names(ListArtistsParams{Sort: "name"})).
					To(Equal([]string{"Björk", "Nirvana", "Zebra"}))
				Expect(names(ListArtistsParams{Sort: "name", Order: "desc"})).
					To(Equal([]string{"Zebra", "Nirvana", "Björk"}))
			},
		)

		It("files anything that does not start with A–Z first, under #", func() {
			client.Artist.Update().Where(entartist.NameEQ("Zebra")).
				SetName("'Til Zebra").ExecX(ctx)
			client.Artist.Update().Where(entartist.NameEQ("Nirvana")).
				SetName("Élan").ExecX(ctx)
			Expect(names(ListArtistsParams{Sort: "name"})).
				To(Equal([]string{"'Til Zebra", "Björk", "Élan"}))
			c, err := store.ArtistCounts(ctx, ListArtistsParams{Now: time.Now()})
			Expect(err).NotTo(HaveOccurred())
			Expect(c.Letters).To(Equal(map[string]uint32{"#": 1, "B": 1, "E": 1}))
		})

		It(
			"counts each genre with the other filters applied, and filters on one",
			func() {
				client.Artist.Update().
					Where(entartist.NameEQ("Zebra")).
					SetGenre("Rock").
					ExecX(ctx)
				client.Artist.Update().
					Where(entartist.NameEQ("Nirvana")).
					SetGenre("Rock").
					ExecX(ctx)
				client.Artist.Update().
					Where(entartist.NameEQ("Björk")).
					SetGenre("Art pop").
					ExecX(ctx)
				c, err := store.ArtistCounts(
					ctx,
					ListArtistsParams{Genre: "Rock", Now: time.Now()},
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(c.Genres).To(Equal([]GenreCount{{"Rock", 2}, {"Art pop", 1}}))
				Expect(c.Letters).To(Equal(map[string]uint32{"N": 1, "Z": 1}))
				Expect(names(ListArtistsParams{Genre: "Rock", Sort: "name"})).
					To(Equal([]string{"Nirvana", "Zebra"}))
			},
		)

		It("sorts by recently added by default, newest first", func() {
			Expect(names(ListArtistsParams{})).
				To(Equal([]string{"Zebra", "Björk", "Nirvana"}))
			Expect(names(ListArtistsParams{Sort: "recent", Order: "asc"})).
				To(Equal([]string{"Nirvana", "Björk", "Zebra"}))
		})

		It("pages", func() {
			Expect(names(ListArtistsParams{Sort: "name", Limit: 1, Offset: 1})).
				To(Equal([]string{"Nirvana"}))
		})

		It(
			"filters on the status rollup, upcoming albums not counting as wanted",
			func() {
				Expect(
					names(ListArtistsParams{Status: "downloading", Sort: "name"}),
				).
					To(Equal([]string{"Nirvana"}))
				Expect(names(ListArtistsParams{Status: "wanted", Sort: "name"})).
					To(BeEmpty())
				Expect(names(ListArtistsParams{Status: "available", Sort: "name"})).
					To(Equal([]string{"Björk", "Zebra"}))
			},
		)

		It(
			"lists an artist with both a wanted and a downloading album under each",
			func() {
				nirvana := client.Artist.Query().
					Where(entartist.NameEQ("Nirvana")).
					OnlyX(ctx)
				client.Album.Create().
					SetArtist(nirvana).
					SetMbid("rg-wanted").
					SetTitle("In Utero").
					SetType(album.TypeAlbum).
					SetMonitored(true).
					SetStatus(album.StatusWanted).
					ExecX(ctx)
				Expect(
					names(ListArtistsParams{Status: "downloading", Sort: "name"}),
				).
					To(Equal([]string{"Nirvana"}))
				Expect(names(ListArtistsParams{Status: "wanted", Sort: "name"})).
					To(Equal([]string{"Nirvana"}))
				Expect(names(ListArtistsParams{Status: "available", Sort: "name"})).
					To(Equal([]string{"Björk", "Zebra"}))
			},
		)

		It("counts a monitored, released, wanted album as wanted", func() {
			client.Album.Update().Where(album.MbidEQ("rg-2")).
				SetStatus(album.StatusWanted).ExecX(ctx)
			Expect(
				names(ListArtistsParams{Status: "wanted"}),
			).To(Equal([]string{"Nirvana"}))
		})

		It("counts a monitored, released, failed album as wanted", func() {
			client.Album.Update().Where(album.MbidEQ("rg-2")).
				SetStatus(album.StatusFailed).ExecX(ctx)
			Expect(
				names(ListArtistsParams{Status: "wanted"}),
			).To(Equal([]string{"Nirvana"}))
		})

		It("filters on monitoring: not none is monitored", func() {
			Expect(names(ListArtistsParams{Monitored: "unmonitored"})).
				To(Equal([]string{"Björk"}))
			Expect(names(ListArtistsParams{Monitored: "monitored", Sort: "name"})).
				To(Equal([]string{"Nirvana", "Zebra"}))
		})

		It(
			"searches name, sort name, genre and album titles, folding accents",
			func() {
				Expect(
					names(ListArtistsParams{Query: "bjork"}),
				).To(Equal([]string{"Björk"}))
				Expect(
					names(ListArtistsParams{Query: "electronic"}),
				).To(Equal([]string{"Björk"}))
				Expect(
					names(ListArtistsParams{Query: "homogenic"}),
				).To(Equal([]string{"Björk"}))
				Expect(
					names(ListArtistsParams{Query: "nevermind"}),
				).To(Equal([]string{"Nirvana"}))
				Expect(names(ListArtistsParams{Query: "nothing here"})).To(BeEmpty())
			},
		)

		It("searches an artist's aliases and those of its albums", func() {
			_, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "r-gen", Name: "星野源", SortName: "Hoshino, Gen",
				Aliases: []string{"Gen Hoshino"},
				Albums:  []AlbumSeed{{MBID: "r-gen-1", Title: "ばかのうた"}},
			})
			Expect(err).NotTo(HaveOccurred())
			client.Album.Update().Where(album.MbidEQ("r-gen-1")).
				SetAliases([]string{"Baka no Uta"}).ExecX(ctx)

			Expect(
				names(ListArtistsParams{Query: "gen hoshino"}),
			).To(Equal([]string{"星野源"}))
			Expect(
				names(ListArtistsParams{Query: "baka no uta"}),
			).To(Equal([]string{"星野源"}))
		})

		It(
			"ranks a query's hits by name match ahead of newer album-only ones",
			func() {
				for _, a := range []CreateArtistParams{
					{MBID: "r-1", Name: "Ze", SortName: "Ze"},
					{MBID: "r-2", Name: "Blaze Foley", SortName: "Foley, Blaze"},
					{
						MBID: "r-3", Name: "Other", SortName: "Other",
						Albums: []AlbumSeed{{MBID: "r-3-1", Title: "Zealot"}},
					},
				} {
					_, err := store.CreateArtist(ctx, a)
					Expect(err).NotTo(HaveOccurred())
				}
				Expect(names(ListArtistsParams{Query: "ze"})).
					To(Equal([]string{"Ze", "Zebra", "Blaze Foley", "Other"}))
				Expect(names(ListArtistsParams{Query: "ze", Sort: "recent"})).
					To(Equal([]string{"Other", "Blaze Foley", "Ze", "Zebra"}))
			},
		)

		It("counts what the filters match, unless asked not to", func() {
			rows, total, err := store.ListArtists(ctx,
				ListArtistsParams{Monitored: "monitored", Limit: 1, Now: now})
			Expect(err).NotTo(HaveOccurred())
			Expect(rows).To(HaveLen(1))
			Expect(total).To(Equal(uint32(2)))

			rows, total, err = store.ListArtists(ctx, ListArtistsParams{
				Monitored: "monitored", Limit: 1, Now: now, NoTotal: true,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(rows).To(HaveLen(1))
			Expect(total).To(BeZero())
		})

		It("loads each artist's albums as tiles", func() {
			rows, _, err := store.ListArtists(ctx,
				ListArtistsParams{Query: "nirvana", Limit: 10, Now: now})
			Expect(err).NotTo(HaveOccurred())
			Expect(rows[0].Edges.Albums).To(HaveLen(2))
			Expect(rows[0].Edges.Albums[0].Edges.Tracks).To(BeEmpty())
		})

		Describe("ArtistCounts", func() {
			It("tallies each facet against the other facet's filter", func() {
				c, err := store.ArtistCounts(ctx, ListArtistsParams{Now: now})
				Expect(err).NotTo(HaveOccurred())
				Expect(c).To(Equal(ArtistCounts{
					Total: 3, StatusTotal: 3,
					Wanted: 0, Downloading: 1, Available: 2,
					MonitoredTotal: 3, Monitored: 2, Unmonitored: 1,
					Albums:  4,
					Letters: map[string]uint32{"B": 1, "N": 1, "Z": 1},
					Genres:  []GenreCount{{"Electronic", 1}, {"Grunge", 1}},
				}))
			})

			It("leaves its own facet out and applies the other", func() {
				c, err := store.ArtistCounts(
					ctx,
					ListArtistsParams{
						Monitored: "monitored",
						Status:    "available",
						Now:       now,
					},
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(c.Total).To(Equal(uint32(3)))
				Expect(c.StatusTotal).To(Equal(uint32(2)))
				Expect(c.Downloading).To(Equal(uint32(1)))
				Expect(c.Available).To(Equal(uint32(1)))
				Expect(c.MonitoredTotal).To(Equal(uint32(2)))
				Expect(c.Monitored).To(Equal(uint32(1)))
				Expect(c.Unmonitored).To(Equal(uint32(1)))
			})

			It("narrows every tally by the query", func() {
				c, err := store.ArtistCounts(ctx,
					ListArtistsParams{Query: "bjork", Now: now})
				Expect(err).NotTo(HaveOccurred())
				Expect(c.Total).To(Equal(uint32(3)))
				Expect(c.StatusTotal).To(Equal(uint32(1)))
				Expect(c.Unmonitored).To(Equal(uint32(1)))
				Expect(c.Monitored).To(BeZero())
			})
		})
	})

	Describe("ListArtists tiles", func() {
		It(
			"names every artist of a shared album, on each page that lists it",
			func() {
				owner := seed()
				guest, err := store.CreateArtist(ctx, CreateArtistParams{
					MBID: "a-2", Name: "Guest",
					Albums: []AlbumSeed{{MBID: "rg-1", Title: "Nevermind"}},
				})
				Expect(err).NotTo(HaveOccurred())

				for _, only := range []string{"Nirvana", "Guest"} {
					rows, _, err := store.ListArtists(ctx, ListArtistsParams{
						Query: only, Limit: 10, Now: now,
					})
					Expect(err).NotTo(HaveOccurred())
					i := slices.IndexFunc(
						rows,
						func(r *ent.Artist) bool { return r.Name == only },
					)
					Expect(i).NotTo(Equal(-1))
					for _, a := range ArtistAlbums(rows[i]) {
						if a.Mbid != "rg-1" {
							Expect(a.Edges.CoArtists).To(BeEmpty())
							continue
						}
						Expect(a.Edges.Artist.ID).To(Equal(owner.ID))
						Expect(a.Edges.Artist.Name).To(Equal("Nirvana"))
						Expect(a.Edges.Artist.Mbid).To(Equal("a-1"))
						Expect(a.Edges.CoArtists).To(HaveLen(1))
						Expect(a.Edges.CoArtists[0].ID).To(Equal(guest.ID))
					}
				}
			},
		)
	})

	Describe("AlbumRollups", func() {
		It("tallies a co-album for a co-artist whose owner is not asked", func() {
			seed()
			rg1 := albumByMBID("rg-1")
			guest, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-2", Name: "Guest",
				Albums: []AlbumSeed{{MBID: "rg-1", Title: "Nevermind"}},
			})
			Expect(err).NotTo(HaveOccurred())

			got, err := store.AlbumRollups(ctx, []uint32{guest.ID})
			Expect(err).NotTo(HaveOccurred())
			Expect(got[rg1.ID].TrackCount).To(Equal(uint32(2)))
		})

		It(
			"tallies tracks, tracks with a file, bytes and runtime per album",
			func() {
				a := seed()
				rg1 := albumByMBID("rg-1")
				Expect(store.SetAlbumHydration(ctx, rg1.ID, HydrationParams{
					Tracks: []TrackSeed{
						{
							MBID:     "t-1",
							Title:    "A",
							Disc:     1,
							Position: 1,
							Duration: 100,
						},
						{
							MBID:     "t-2",
							Title:    "B",
							Disc:     1,
							Position: 2,
							Duration: 50,
						},
					},
				}, now)).To(Succeed())
				one := client.Track.Query().Where(track.MbidEQ("t-1")).OnlyX(ctx)
				client.MediaFile.Create().SetPath("/m/1.flac").SetSize(1000).
					SetTrackID(one.ID).ExecX(ctx)
				client.MediaFile.Create().SetPath("/m/1.mp3").SetSize(500).
					SetTrackID(one.ID).ExecX(ctx)

				got, err := store.AlbumRollups(ctx, []uint32{a.ID})
				Expect(err).NotTo(HaveOccurred())
				Expect(got[rg1.ID]).To(Equal(AlbumRollup{
					TrackCount: 2, TracksHave: 1, TracksMissing: 1,
					Size: 1500, Duration: 150,
				}))
				Expect(
					got,
				).NotTo(HaveKey(albumByMBID("rg-2").ID), "no tracks, no row")
			},
		)

		It("leaves a cut track without a file out of the missing ones", func() {
			a := seed()
			rg1 := albumByMBID("rg-1")
			hydrateAlbum(ctx, store, "rg-1",
				TrackSeed{MBID: "t-1", Title: "A", Disc: 1, Position: 1},
				TrackSeed{MBID: "t-2", Title: "B", Disc: 1, Position: 2},
				TrackSeed{MBID: "t-3", Title: "C", Disc: 1, Position: 3},
			)
			one := client.Track.Query().Where(track.MbidEQ("t-1")).OnlyX(ctx)
			client.MediaFile.Create().SetPath("/m/1.flac").SetSize(1000).
				SetTrackID(one.ID).ExecX(ctx)
			client.Track.Update().Where(track.MbidEQ("t-2")).
				SetMonitored(false).ExecX(ctx)

			got, err := store.AlbumRollups(ctx, []uint32{a.ID})
			Expect(err).NotTo(HaveOccurred())
			Expect(got[rg1.ID].TrackCount).To(Equal(uint32(3)))
			Expect(got[rg1.ID].TracksHave).To(Equal(uint32(1)))
			Expect(got[rg1.ID].TracksMissing).To(Equal(uint32(1)))
		})

		It("is empty for no artists", func() {
			got, err := store.AlbumRollups(ctx, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(BeEmpty())
		})
	})

	Describe("IsAlbumMonitoredByMBID", func() {
		It("is false for a monitored album with a cut track", func() {
			seed()
			ok, err := store.IsAlbumMonitoredByMBID(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeTrue())

			client.Track.Update().Where(track.MbidEQ("t-2")).
				SetMonitored(false).ExecX(ctx)
			ok, err = store.IsAlbumMonitoredByMBID(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(BeFalse())
		})
	})

	Describe("HydratingArtists", func() {
		It("flags an artist with an album still waiting for its tracks", func() {
			a := seed()
			got, err := store.HydratingArtists(ctx, []uint32{a.ID}, now)
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(map[uint32]bool{a.ID: true}))
		})

		It("flags tracks whose credits are missing, only for a while", func() {
			a := seed()
			client.Album.Update().Where(album.MbidEQ("rg-2")).
				SetMetadataFetchedAt(now).ExecX(ctx)
			client.Track.Create().SetTitle("T").SetPosition(1).
				SetAlbumID(albumByMBID("rg-2").ID).ExecX(ctx)
			client.Album.Update().Where(album.MbidEQ("rg-1")).
				SetCreditsFetchedAt(now).ExecX(ctx)

			got, err := store.HydratingArtists(ctx, []uint32{a.ID}, now)
			Expect(err).NotTo(HaveOccurred())
			Expect(got[a.ID]).To(BeTrue())

			got, err = store.HydratingArtists(
				ctx,
				[]uint32{a.ID},
				now.Add(2*time.Hour),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(got[a.ID]).To(BeFalse())
		})

		It("flags a co-artist while a shared album waits for its tracks", func() {
			seed()
			guest, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-2", Name: "Guest",
				Albums: []AlbumSeed{{MBID: "rg-2", Title: "In Utero"}},
			})
			Expect(err).NotTo(HaveOccurred())
			got, err := store.HydratingArtists(ctx, []uint32{guest.ID}, now)
			Expect(err).NotTo(HaveOccurred())
			Expect(got[guest.ID]).To(BeTrue())
		})

		It("does not flag an artist whose albums are all done", func() {
			a := seed()
			client.Album.Update().SetMetadataFetchedAt(now).
				SetCreditsFetchedAt(now).ExecX(ctx)
			got, err := store.HydratingArtists(ctx, []uint32{a.ID}, now)
			Expect(err).NotTo(HaveOccurred())
			Expect(got[a.ID]).To(BeFalse())
		})
	})

	Describe("the edition pick", func() {
		// mk adds an album under a, hydrated unless fetched is false,
		// following edition (empty for the pick) and holding a file when
		// file is "present" or "missing".
		mk := func(
			a *ent.Artist,
			mbid, edition, file string,
			fetched bool,
			status album.Status,
		) *ent.Album {
			GinkgoHelper()
			c := client.Album.Create().SetMbid(mbid).SetTitle(mbid).
				SetArtistID(a.ID).SetReleaseMbid("r-" + mbid).
				SetEditionMbid(edition).SetStatus(status)
			if fetched {
				c.SetMetadataFetchedAt(now)
			}
			alb := c.SaveX(ctx)
			if file != "" {
				tr := client.Track.Create().SetTitle("t").SetPosition(1).
					SetAlbumID(alb.ID).SaveX(ctx)
				f := client.MediaFile.Create().SetPath("/m/" + mbid + ".flac").
					SetSize(10).SetTrackID(tr.ID)
				if file == "missing" {
					f.SetMissingSince(now)
				}
				f.ExecX(ctx)
			}
			return alb
		}

		It("pins each album holding files to the release it follows", func() {
			a := seed()
			held := mk(a, "held", "", "present", true, album.StatusAvailable)
			chosen := mk(a, "chosen", "e-1", "present", true, album.StatusAvailable)
			gone := mk(a, "gone", "", "missing", true, album.StatusAvailable)
			asked := mk(a, "asked", "", "present", true, album.StatusAvailable)
			Expect(store.ReportChange(ctx, ChangeOwner{ChangeOwnerAlbum, asked.ID},
				metadatachange.KindEditionPreferred, "r-new", map[string]any{})).
				To(Succeed())
			empty := mk(a, "empty", "", "", true, album.StatusWanted)

			n, err := store.PinHeldAlbumEditions(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(Equal(1))
			edition := func(alb *ent.Album) string {
				GinkgoHelper()
				return albumByMBID(alb.Mbid).EditionMbid
			}
			Expect(edition(held)).To(Equal("r-held"))
			Expect(edition(chosen)).To(Equal("e-1"))
			Expect(edition(gone)).To(BeEmpty())
			Expect(edition(asked)).To(BeEmpty())
			Expect(edition(empty)).To(BeEmpty())
		})

		It("lists the hydrated albums without files that follow the pick", func() {
			a := seed()
			mk(a, "held", "", "present", true, album.StatusAvailable)
			mk(a, "gone", "", "missing", true, album.StatusWanted)
			mk(a, "wanted", "", "", true, album.StatusWanted)
			mk(a, "failed", "", "", true, album.StatusFailed)
			mk(a, "chosen", "e-1", "", true, album.StatusWanted)
			mk(a, "busy", "", "", true, album.StatusDownloading)
			mk(a, "paused", "", "", true, album.StatusPaused)
			mk(a, "stub", "", "", false, album.StatusWanted)

			rows, err := store.ListAlbumsFollowingPick(ctx)
			Expect(err).NotTo(HaveOccurred())
			mbids := make([]string, 0, len(rows))
			for _, r := range rows {
				Expect(r.Edges.Artist).NotTo(BeNil())
				mbids = append(mbids, r.Mbid)
			}
			// rg-1 is the seed's hydrated album, which holds no file.
			Expect(mbids).To(ConsistOf("gone", "wanted", "failed", "rg-1"))
		})
	})

	Describe("the hydration sweep lists", func() {
		It("lists albums awaiting tracks, monitored and newest first", func() {
			seed()
			a2, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-2", Name: "Other",
				Albums: []AlbumSeed{
					{MBID: "o-1", Title: "Quiet", ReleaseDate: day(-5)},
					{
						MBID:        "o-2",
						Title:       "Loud",
						ReleaseDate: day(-1),
						Monitored:   true,
					},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(a2).NotTo(BeNil())
			rows, err := store.ListAlbumsAwaitingHydration(ctx, 10)
			Expect(err).NotTo(HaveOccurred())
			mbids := make([]string, len(rows))
			for i, r := range rows {
				mbids[i] = r.Mbid
			}
			Expect(mbids).To(Equal([]string{"o-2", "rg-2", "o-1"}))
			Expect(rows[0].Edges.Artist).NotTo(BeNil())

			limited, err := store.ListAlbumsAwaitingHydration(ctx, 1)
			Expect(err).NotTo(HaveOccurred())
			Expect(limited).To(HaveLen(1))
		})

		It(
			"lists hydrated albums with tracks and no credits, small ones only",
			func() {
				seed()
				client.Album.Update().Where(album.MbidEQ("rg-2")).
					SetMetadataFetchedAt(now).ExecX(ctx)
				big := albumByMBID("rg-2")
				creates := make([]*ent.TrackCreate, MaxCreditsTracks+1)
				for i := range creates {
					creates[i] = client.Track.Create().SetTitle(fmt.Sprint(i)).
						SetPosition(uint16(i + 1)).SetAlbumID(big.ID)
				}
				client.Track.CreateBulk(creates...).ExecX(ctx)

				rows, err := store.ListAlbumsAwaitingCredits(ctx, 10)
				Expect(err).NotTo(HaveOccurred())
				Expect(rows).To(HaveLen(1))
				Expect(rows[0].Mbid).To(Equal("rg-1"))
			},
		)

		It("lists stale, trackless albums that are out or near release", func() {
			seed()
			old := now.Add(-10 * 24 * time.Hour)
			client.Album.Update().Where(album.MbidEQ("rg-2")).
				SetMetadataFetchedAt(old).ExecX(ctx)
			rows, err := store.ListAlbumsTrackless(ctx,
				now.Add(-7*24*time.Hour), now.Add(90*24*time.Hour), 5)
			Expect(err).NotTo(HaveOccurred())
			Expect(rows).To(HaveLen(1))
			Expect(rows[0].Mbid).To(Equal("rg-2"))

			client.Album.Update().Where(album.MbidEQ("rg-2")).
				SetReleaseDate(*day(200)).ExecX(ctx)
			rows, err = store.ListAlbumsTrackless(ctx,
				now.Add(-7*24*time.Hour), now.Add(90*24*time.Hour), 5)
			Expect(err).NotTo(HaveOccurred())
			Expect(rows).To(BeEmpty())
		})
	})

	Describe("backlog search", func() {
		var (
			a                               *ent.Artist
			cutoff                          time.Time
			eligible, capped, cooled, inFly *ent.Album
			unmon, hasFile                  *ent.Album
			unreleased, unhydrated, inPack  *ent.Album
		)

		BeforeEach(func() {
			cutoff = time.Now().Add(-time.Hour)
			var err error
			a, err = store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-2", Name: "Pixies",
				Albums: []AlbumSeed{
					{MBID: "e", Title: "Eligible", Monitored: true},
					{MBID: "c", Title: "Capped", Monitored: true},
					{MBID: "k", Title: "Cooled", Monitored: true},
					{MBID: "f", Title: "InFlight", Monitored: true},
					{MBID: "u", Title: "Unmonitored", Monitored: true},
					{MBID: "h", Title: "Available", Monitored: true},
					{
						MBID:        "future",
						Title:       "Unreleased",
						ReleaseDate: day(30),
						Monitored:   true,
					},
					{MBID: "stub", Title: "Unhydrated", Monitored: true},
					{MBID: "p", Title: "InPack", Monitored: true},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			client.Album.Update().Where(album.MbidNEQ("stub")).
				SetMetadataFetchedAt(now).ExecX(ctx)
			byMBID := func(m string) *ent.Album { return albumByMBID(m) }
			eligible, capped, cooled = byMBID("e"), byMBID("c"), byMBID("k")
			inFly, unmon, hasFile = byMBID("f"), byMBID("u"), byMBID("h")
			unreleased, unhydrated, inPack = byMBID(
				"future",
			), byMBID(
				"stub",
			), byMBID(
				"p",
			)
			client.Album.UpdateOneID(capped.ID).SetGrabFailures(3).ExecX(ctx)
			client.Album.UpdateOneID(cooled.ID).
				SetLastSearchAt(time.Now()).
				ExecX(ctx)
			client.Album.UpdateOneID(unmon.ID).SetMonitored(false).ExecX(ctx)
			client.Album.UpdateOneID(hasFile.ID).
				SetStatus(album.StatusAvailable).ExecX(ctx)
			client.DownloadRecord.Create().SetTitle("x").
				SetStatus("downloading").SetAlbumID(inFly.ID).SaveX(ctx)
			client.DownloadRecord.Create().SetTitle("pack").
				SetStatus("downloading").SetArtistID(a.ID).AddAlbumIDs(inPack.ID).
				SaveX(ctx)
		})

		ids := func(rows []*ent.Album) []uint32 {
			out := make([]uint32, len(rows))
			for i, r := range rows {
				out[i] = r.ID
			}
			return out
		}

		It(
			"lists only wanted, monitored, released, hydrated, under-cap, out-of-cooldown albums with no in-flight record",
			func() {
				rows, err := store.ListEligibleAlbumsForSync(ctx, 3, cutoff)
				Expect(err).NotTo(HaveOccurred())
				Expect(ids(rows)).To(Equal([]uint32{eligible.ID}))
				Expect(rows[0].Edges.Artist).NotTo(BeNil())
				Expect(
					ids(rows),
				).NotTo(ContainElements(unreleased.ID, unhydrated.ID, inPack.ID))
			},
		)

		It("orders never-searched first, then oldest search, then id", func() {
			old := client.Album.UpdateOneID(cooled.ID).
				SetLastSearchAt(time.Now().Add(-5 * time.Hour))
			old.ExecX(ctx)
			client.Album.UpdateOneID(eligible.ID).
				SetLastSearchAt(time.Now().Add(-3 * time.Hour)).ExecX(ctx)
			client.Album.UpdateOneID(capped.ID).SetGrabFailures(0).ExecX(ctx)

			rows, err := store.ListEligibleAlbumsForSync(ctx, 3, cutoff)
			Expect(err).NotTo(HaveOccurred())
			Expect(ids(rows)).To(Equal([]uint32{capped.ID, cooled.ID, eligible.ID}))
		})

		It("counts a finished record as no longer in flight", func() {
			client.DownloadRecord.Update().
				Where(downloadrecord.HasAlbumWith(album.IDEQ(inFly.ID))).
				SetStatus("completed").ExecX(ctx)
			client.DownloadRecord.Update().
				Where(downloadrecord.HasArtistWith(entartist.IDEQ(a.ID))).
				SetStatus("completed").ExecX(ctx)
			rows, err := store.ListEligibleAlbumsForSync(ctx, 3, cutoff)
			Expect(err).NotTo(HaveOccurred())
			Expect(ids(rows)).To(ConsistOf(eligible.ID, inFly.ID, inPack.ID))
		})

		It("stamps the search time and moves the failure counter", func() {
			when := time.Now().Truncate(time.Second)
			Expect(store.SetAlbumLastSearchAt(ctx, eligible.ID, when)).To(Succeed())
			Expect(client.Album.GetX(ctx, eligible.ID).LastSearchAt).
				To(HaveValue(BeTemporally("~", when, time.Second)))

			Expect(store.IncrementAlbumGrabFailures(ctx, eligible.ID)).To(Succeed())
			Expect(store.IncrementAlbumGrabFailures(ctx, eligible.ID)).To(Succeed())
			Expect(client.Album.GetX(ctx, eligible.ID).GrabFailures).
				To(Equal(uint8(2)))
			Expect(store.ResetAlbumGrabFailures(ctx, eligible.ID)).To(Succeed())
			Expect(client.Album.GetX(ctx, eligible.ID).GrabFailures).
				To(BeZero())
		})

		It("lists the artist's albums a search-now pass may work", func() {
			rows, err := store.ListArtistAlbumsForSearch(ctx, a.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(ids(rows)).To(ConsistOf(
				eligible.ID, capped.ID, cooled.ID, inFly.ID, inPack.ID,
			))
		})

		It(
			"lists the albums a discography pack may cover: wanted or paused",
			func() {
				client.Album.UpdateOneID(cooled.ID).
					SetStatus(album.StatusPaused).
					ExecX(ctx)
				rows, err := store.ListPackAlbums(ctx, a.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(ids(rows)).To(ConsistOf(
					eligible.ID, capped.ID, cooled.ID, inFly.ID, inPack.ID,
				))
				Expect(ids(rows)).NotTo(ContainElements(
					hasFile.ID, unmon.ID, unreleased.ID, unhydrated.ID,
				))
			},
		)

		It(
			"reports whether a download is in flight, single or as part of a pack",
			func() {
				live, err := store.AlbumHasLiveRecord(ctx, inFly.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(live).To(BeTrue())
				live, err = store.AlbumHasLiveRecord(ctx, inPack.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(live).To(BeTrue())
				live, err = store.AlbumHasLiveRecord(ctx, eligible.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(live).To(BeFalse())

				rec, err := store.AlbumLiveRecord(ctx, inFly.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(rec).NotTo(BeNil())
				rec, err = store.AlbumLiveRecord(ctx, inPack.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(rec).NotTo(BeNil())
				rec, err = store.AlbumLiveRecord(ctx, eligible.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(rec).To(BeNil())
			},
		)

		It("lists stale artists oldest first", func() {
			fresh, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-3", Name: "Fresh",
			})
			Expect(err).NotTo(HaveOccurred())
			client.Artist.UpdateOneID(fresh.ID).
				SetLastRefreshedAt(time.Now()).
				ExecX(ctx)
			older, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: "a-4", Name: "Older",
			})
			Expect(err).NotTo(HaveOccurred())
			client.Artist.UpdateOneID(older.ID).
				SetLastRefreshedAt(time.Now().Add(-48 * time.Hour)).ExecX(ctx)

			rows, err := store.ListArtistsStaleSince(ctx, cutoff)
			Expect(err).NotTo(HaveOccurred())
			Expect(rows).To(HaveLen(2))
			Expect(rows[0].ID).To(Equal(a.ID))
			Expect(rows[1].ID).To(Equal(older.ID))
		})
	})

	Describe("ListWantedAlbums", func() {
		It(
			"returns only monitored, released, hydrated wanted albums under the cap with no live record",
			func() {
				a := seed()
				client.Album.Update().SetMetadataFetchedAt(now).ExecX(ctx)
				nevermind, inUtero := albumByMBID("rg-1"), albumByMBID("rg-2")
				bleach := client.Album.Create().
					SetMbid("rg-3").SetTitle("Bleach").SetArtistID(a.ID).
					SetMetadataFetchedAt(now).SaveX(ctx)
				client.Album.Create().
					SetMbid("rg-4").SetTitle("Incesticide").SetArtistID(a.ID).
					SetMetadataFetchedAt(now).SetGrabFailures(3).ExecX(ctx)
				client.Album.Create().
					SetMbid("rg-5").SetTitle("Hormoaning").SetArtistID(a.ID).
					SetMetadataFetchedAt(now).SetMonitored(false).ExecX(ctx)
				client.Album.Create().
					SetMbid("rg-6").SetTitle("Not out").SetArtistID(a.ID).
					SetMetadataFetchedAt(now).SetReleaseDate(*day(30)).ExecX(ctx)
				client.Album.Create().
					SetMbid("rg-7").SetTitle("Stub").SetArtistID(a.ID).ExecX(ctx)
				client.DownloadRecord.Create().
					SetTitle("Nirvana - In Utero").
					SetStatus(downloadrecord.StatusDownloading).
					SetAlbumID(inUtero.ID).ExecX(ctx)
				client.Album.UpdateOneID(bleach.ID).
					SetStatus(album.StatusAvailable).ExecX(ctx)

				got, err := store.ListWantedAlbums(ctx, 3)
				Expect(err).NotTo(HaveOccurred())
				Expect(got).To(HaveLen(1))
				Expect(got[0].ID).To(Equal(nevermind.ID))
				Expect(got[0].Edges.Artist).NotTo(BeNil())
				Expect(got[0].Edges.Artist.Name).To(Equal("Nirvana"))
			},
		)
	})

	Describe("CompletePackRecord", func() {
		It("completes the record and returns unmatched albums to wanted", func() {
			a := seed()
			rec := client.DownloadRecord.Create().SetTitle("pack").
				SetStatus(downloadrecord.StatusImporting).SetArtistID(a.ID).
				AddAlbumIDs(albumByMBID("rg-1").ID, albumByMBID("rg-2").ID).
				SaveX(ctx)
			client.Album.Update().SetStatus(album.StatusDownloading).ExecX(ctx)
			client.Album.Update().Where(album.MbidEQ("rg-1")).
				SetStatus(album.StatusAvailable).ExecX(ctx)

			Expect(store.CompletePackRecord(
				ctx,
				rec.ID,
				[]uint32{
					albumByMBID("rg-1").ID,
					albumByMBID("rg-2").ID,
				},
			)).To(Succeed())

			got := client.DownloadRecord.GetX(ctx, rec.ID)
			Expect(got.Status).To(Equal(downloadrecord.StatusCompleted))
			Expect(got.ImportedAt).NotTo(BeNil())
			Expect(albumByMBID("rg-2").Status).To(Equal(album.StatusWanted))
			Expect(albumByMBID("rg-1").Status).To(Equal(album.StatusAvailable),
				"only an album still downloading goes back")
		})
	})

	It("cascades the delete to albums, tracks, members and credits", func() {
		a := seed()
		Expect(store.SetAlbumHydration(ctx, albumByMBID("rg-1").ID, HydrationParams{
			CreditsComplete: true,
			Credits: []MusicCreditSeed{
				{Name: "P", Role: "mix"},
			},
			Tracks: []TrackSeed{{
				Title: "T", Disc: 1, Position: 1,
				Featuring: []PersonSeed{{Name: "F"}},
			}},
		}, now)).To(Succeed())
		Expect(store.DeleteArtist(ctx, a.ID, nil)).Error().To(Succeed())
		Expect(client.Album.Query().Count(ctx)).To(BeZero())
		Expect(client.Track.Query().Count(ctx)).To(BeZero())
		Expect(client.ArtistMember.Query().Count(ctx)).To(BeZero())
		Expect(client.MusicCredit.Query().Count(ctx)).To(BeZero())
	})
})
