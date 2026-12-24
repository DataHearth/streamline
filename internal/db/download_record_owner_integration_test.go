package db

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	entmovie "github.com/datahearth/streamline/ent/movie"
)

var _ = Describe(
	"Download records of a deleted title",
	Label("integration", "db"),
	func() {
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

		record := func(
			hash string, status downloadrecord.Status, p CreateDownloadRecordParams,
		) *ent.DownloadRecord {
			GinkgoHelper()
			p.Title, p.Size, p.TorrentHash, p.Status = hash, 1, hash, status
			if p.DownloadClientName == "" {
				p.DownloadClientName = "qb"
			}
			rec, err := store.CreateDownloadRecord(ctx, p)
			Expect(err).NotTo(HaveOccurred())
			return rec
		}
		status := func(rec *ent.DownloadRecord) downloadrecord.Status {
			GinkgoHelper()
			return client.DownloadRecord.GetX(ctx, rec.ID).Status
		}
		movie := func(tmdb uint32) uint32 {
			GinkgoHelper()
			m, err := store.CreateMovie(ctx, CreateMovieParams{
				Title: "Dune", OriginalTitle: "Dune", Year: 2021, TmdbID: tmdb,
				Status: entmovie.StatusWanted, QualityProfile: "HD",
			})
			Expect(err).NotTo(HaveOccurred())
			return m.ID
		}
		show := func() (uint32, []*ent.Episode) {
			GinkgoHelper()
			s, err := store.CreateTVShow(ctx, CreateTVShowParams{
				Title: "Severance", Year: 2022, TvdbID: 371980,
				Seasons: []SeasonSeed{{Number: 1, Episodes: []EpisodeSeed{
					{Number: 1, Title: "One"}, {Number: 2, Title: "Two"},
				}}},
			})
			Expect(err).NotTo(HaveOccurred())
			return s.ID, s.Edges.Seasons[0].Edges.Episodes
		}
		artist := func(mbid, name string, albums ...string) *ent.Artist {
			GinkgoHelper()
			seeds := make([]AlbumSeed, 0, len(albums))
			for _, rg := range albums {
				seeds = append(seeds, AlbumSeed{MBID: rg, Title: rg, Type: "album"})
			}
			a, err := store.CreateArtist(ctx, CreateArtistParams{
				MBID: mbid, Name: name, Albums: seeds,
			})
			Expect(err).NotTo(HaveOccurred())
			return a
		}
		ref := func(hash string) torrentRef { return torrentRef{Client: "qb", Hash: hash} }

		Describe("deleting the title", func() {
			It("keeps a movie's records and dismisses the ones in flight", func() {
				id := movie(1)
				done := record("done", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{MovieID: id})
				inFlight := []*ent.DownloadRecord{
					record("dl", downloadrecord.StatusDownloading,
						CreateDownloadRecordParams{MovieID: id}),
					record("imp", downloadrecord.StatusImporting,
						CreateDownloadRecordParams{MovieID: id}),
					record("held", downloadrecord.StatusHeld,
						CreateDownloadRecordParams{MovieID: id}),
					record("failed", downloadrecord.StatusFailed,
						CreateDownloadRecordParams{MovieID: id}),
				}
				proposal := record("proposal", downloadrecord.StatusPending,
					CreateDownloadRecordParams{MovieID: id})
				// Another movie's download is nobody's business here.
				other := record("other", downloadrecord.StatusDownloading,
					CreateDownloadRecordParams{MovieID: movie(2)})

				Expect(store.DeleteMovie(ctx, id, nil)).To(Succeed())

				Expect(status(done)).To(Equal(downloadrecord.StatusCompleted))
				for _, rec := range inFlight {
					Expect(status(rec)).To(Equal(downloadrecord.StatusDismissed))
				}
				Expect(status(proposal)).To(Equal(downloadrecord.StatusPending))
				Expect(status(other)).To(Equal(downloadrecord.StatusDownloading))
				// What the adoption pass reads: every torrent is still known.
				Expect(store.AllDownloadRecordHashes(ctx)).To(HaveLen(7))
			})

			It("keeps a show's records, a pack's included", func() {
				id, eps := show()
				pack := record("pack", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{
						EpisodeID: eps[0].ID, EpisodeIDs: []uint32{eps[1].ID},
					})
				upgrade := record("upgrade", downloadrecord.StatusDownloading,
					CreateDownloadRecordParams{EpisodeID: eps[1].ID})

				Expect(store.DeleteTVShow(ctx, id, nil)).To(Succeed())

				Expect(status(pack)).To(Equal(downloadrecord.StatusCompleted))
				Expect(status(upgrade)).To(Equal(downloadrecord.StatusDismissed))
			})

			It("keeps an artist's records: its albums' and its packs'", func() {
				a := artist("a-1", "Nirvana", "rg-1")
				album := record("album", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{AlbumID: a.Edges.Albums[0].ID})
				pack := record("pack", downloadrecord.StatusHeld,
					CreateDownloadRecordParams{
						ArtistID: a.ID, AlbumIDs: []uint32{a.Edges.Albums[0].ID},
					})

				_, err := store.DeleteArtist(ctx, a.ID, nil)
				Expect(err).NotTo(HaveOccurred())

				Expect(status(album)).To(Equal(downloadrecord.StatusCompleted))
				Expect(status(pack)).To(Equal(downloadrecord.StatusDismissed))
			})
		})

		// A re-grab of the release a deleted title came from must be a plain
		// grab: the old record has nothing to widen, and its torrent may be gone.
		It("does not offer a deleted title's record to a re-grab to widen", func() {
			id := movie(1)
			record("H", downloadrecord.StatusCompleted,
				CreateDownloadRecordParams{MovieID: id})
			Expect(store.FindWidenableDownloadRecordByHash(ctx, "H")).NotTo(BeNil())

			Expect(store.DeleteMovie(ctx, id, nil)).To(Succeed())

			Expect(store.FindWidenableDownloadRecordByHash(ctx, "H")).To(BeNil())
		})

		Describe("SettleOwnerlessRecords", func() {
			It(
				"files a pack that lost its anchor under an episode it still links",
				func() {
					_, eps := show()
					pack := record("pack", downloadrecord.StatusDownloading,
						CreateDownloadRecordParams{
							EpisodeID: eps[0].ID, EpisodeIDs: []uint32{eps[1].ID},
						})
					// The provider stopped listing the anchor.
					client.Episode.DeleteOneID(eps[0].ID).ExecX(ctx)

					Expect(store.SettleOwnerlessRecords(ctx)).To(BeZero())

					got := client.DownloadRecord.GetX(ctx, pack.ID)
					Expect(got.Status).To(Equal(downloadrecord.StatusDownloading))
					Expect(
						got.QueryAnchorEpisode().OnlyIDX(ctx),
					).To(Equal(eps[1].ID))
				},
			)

			It("dismisses a download whose only episode went", func() {
				_, eps := show()
				rec := record("single", downloadrecord.StatusDownloading,
					CreateDownloadRecordParams{EpisodeID: eps[0].ID})
				client.Episode.DeleteOneID(eps[0].ID).ExecX(ctx)

				Expect(store.SettleOwnerlessRecords(ctx)).To(Equal(1))
				Expect(status(rec)).To(Equal(downloadrecord.StatusDismissed))
			})

			It("leaves a record that has its title alone", func() {
				rec := record("dl", downloadrecord.StatusDownloading,
					CreateDownloadRecordParams{MovieID: movie(1)})

				Expect(store.SettleOwnerlessRecords(ctx)).To(BeZero())
				Expect(status(rec)).To(Equal(downloadrecord.StatusDownloading))
			})
		})

		Describe("titleTorrents", func() {
			It("lists a movie's torrents once each, whatever their state", func() {
				id := movie(1)
				for hash, st := range map[string]downloadrecord.Status{
					"done": downloadrecord.StatusCompleted,
					"dl":   downloadrecord.StatusDownloading,
					"held": downloadrecord.StatusHeld,
					"fail": downloadrecord.StatusFailed,
					// Not the movie's to remove: a proposal nobody accepted, and
					// a torrent the operator said to leave alone.
					"proposal": downloadrecord.StatusPending,
					"ignored":  downloadrecord.StatusDismissed,
				} {
					record(hash, st, CreateDownloadRecordParams{MovieID: id})
				}
				// A re-grab widened onto the seeding torrent: same hash twice.
				record("done", downloadrecord.StatusDownloading,
					CreateDownloadRecordParams{MovieID: id})
				record("other", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{MovieID: movie(2)})

				Expect(titleTorrents(ctx, client, TitleMovie, id)).To(ConsistOf(
					ref("done"), ref("dl"), ref("held"), ref("fail"),
				))
			})

			It("leaves out a record that names no client or no torrent", func() {
				id := movie(1)
				_, err := store.CreateDownloadRecord(ctx, CreateDownloadRecordParams{
					Title: "upload", Size: 1, MovieID: id,
					Status: downloadrecord.StatusCompleted,
				})
				Expect(err).NotTo(HaveOccurred())
				_, err = store.CreateDownloadRecord(ctx, CreateDownloadRecordParams{
					Title: "no client", Size: 1, MovieID: id, TorrentHash: "H",
					Status: downloadrecord.StatusCompleted,
				})
				Expect(err).NotTo(HaveOccurred())

				Expect(titleTorrents(ctx, client, TitleMovie, id)).To(BeEmpty())
			})

			It("lists a show's torrents by every episode they cover", func() {
				id, eps := show()
				record("pack", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{
						EpisodeID: eps[0].ID, EpisodeIDs: []uint32{eps[1].ID},
					})
				record("single", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{EpisodeID: eps[1].ID})

				Expect(titleTorrents(ctx, client, TitleSeries, id)).
					To(ConsistOf(ref("pack"), ref("single")))
			})

			It("lists an artist's packs and its albums' torrents", func() {
				a := artist("a-1", "Nirvana", "rg-1", "rg-2")
				record("pack", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{ArtistID: a.ID})
				record("album", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{AlbumID: a.Edges.Albums[1].ID})
				record("other", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{
						AlbumID: artist("a-2", "Hole", "rg-9").Edges.Albums[0].ID,
					})

				Expect(titleTorrents(ctx, client, TitleArtist, a.ID)).
					To(ConsistOf(ref("pack"), ref("album")))
			})

			It("lists one album's torrents and deletes it alone", func() {
				a := artist("a-1", "Nirvana", "rg-1", "rg-2")
				gone, kept := a.Edges.Albums[0], a.Edges.Albums[1]
				record("pack", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{ArtistID: a.ID})
				record("gone", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{AlbumID: gone.ID})
				record("kept", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{AlbumID: kept.ID})

				Expect(titleTorrents(ctx, client, TitleAlbum, gone.ID)).
					To(ConsistOf(ref("gone")))
				Expect(store.DeleteAlbum(ctx, gone.ID, nil)).To(Succeed())
				Expect(store.FindAlbumByMBID(ctx, "rg-1")).To(BeNil())
				Expect(store.FindAlbumByMBID(ctx, "rg-2")).NotTo(BeNil())
				Expect(store.DeleteAlbum(ctx, gone.ID, nil)).
					To(Satisfy(ent.IsNotFound))
			})

			It("lists a book's torrents, and a series' through its volumes", func() {
				s, _, err := store.CreateSeries(ctx, CreateSeriesParams{
					HardcoverID: 50,
					Title:       "One Piece",
					Kind:        "manga",
					Monitor:     "all",
					Volumes: []BookSeed{
						{HardcoverID: 1, Title: "v1", Kind: "manga"},
						{HardcoverID: 2, Title: "v2", Kind: "manga"},
					},
				})
				Expect(err).NotTo(HaveOccurred())
				alone, err := store.CreateBook(ctx, BookSeed{
					HardcoverID: 9, Title: "Elantris", Kind: "novel",
				})
				Expect(err).NotTo(HaveOccurred())
				for i, v := range s.Edges.Volumes {
					record([]string{"v1", "v2"}[i], downloadrecord.StatusCompleted,
						CreateDownloadRecordParams{
							BookID: v.ID, BookKind: downloadrecord.BookKindEbook,
						})
				}
				record("alone", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{
						BookID: alone.ID, BookKind: downloadrecord.BookKindAudiobook,
					})

				Expect(titleTorrents(ctx, client, TitleBookSeries, s.ID)).
					To(ConsistOf(ref("v1"), ref("v2")))
				Expect(titleTorrents(ctx, client, TitleBook, alone.ID)).
					To(ConsistOf(ref("alone")))
			})
		})

		Describe("OwnedTorrentHashes", func() {
			It("names the torrents a title still holds", func() {
				gone, kept := movie(1), movie(2)
				record("gone", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{MovieID: gone})
				// One torrent two movies came from.
				record("both", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{MovieID: gone})
				record("both", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{MovieID: kept})
				Expect(store.DeleteMovie(ctx, gone, nil)).To(Succeed())

				Expect(
					store.OwnedTorrentHashes(ctx, []string{"gone", "both", "never"}),
				).
					To(HaveLen(1), "only the torrent the other movie still names")
				Expect(
					store.OwnedTorrentHashes(ctx, []string{"both"}),
				).To(HaveKey("both"))
				Expect(store.OwnedTorrentHashes(ctx, nil)).To(BeEmpty())
			})

			It("spares the torrent of an album handed to a co-artist", func() {
				owner := artist("a-1", "Nirvana", "rg-1")
				guest := artist("a-2", "Guest")
				shared := owner.Edges.Albums[0]
				client.Album.UpdateOne(shared).AddCoArtistIDs(guest.ID).ExecX(ctx)
				record("shared", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{AlbumID: shared.ID})

				listed, err := titleTorrents(ctx, client, TitleArtist, owner.ID)
				Expect(err).NotTo(HaveOccurred())
				Expect(listed).To(ConsistOf(ref("shared")))
				_, err = store.DeleteArtist(ctx, owner.ID, nil)
				Expect(err).NotTo(HaveOccurred())

				Expect(store.OwnedTorrentHashes(ctx, []string{"shared"})).
					To(HaveKey("shared"))
			})
		})

		Describe("DeleteDismissedDownloadRecords", func() {
			It("drops the dismissed records no client lists any more", func() {
				id := movie(1)
				listed := record("listed", downloadrecord.StatusDismissed,
					CreateDownloadRecordParams{MovieID: id})
				record("gone", downloadrecord.StatusDismissed,
					CreateDownloadRecordParams{})
				done := record("done", downloadrecord.StatusCompleted,
					CreateDownloadRecordParams{MovieID: id})

				Expect(
					store.DeleteDismissedDownloadRecords(ctx, []string{"listed"}),
				).
					To(Equal(1))

				Expect(client.DownloadRecord.Query().IDsX(ctx)).
					To(ConsistOf(listed.ID, done.ID))
			})
		})
	},
)
