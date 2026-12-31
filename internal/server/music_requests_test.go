package server

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	entartist "github.com/datahearth/streamline/ent/artist"
	entrequest "github.com/datahearth/streamline/ent/request"
	"github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/extension"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/metadata"
	metamocks "github.com/datahearth/streamline/internal/metadata/mocks"
	postersmocks "github.com/datahearth/streamline/internal/posters/mocks"
	"github.com/datahearth/streamline/internal/request"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

func testMBID(
	n int,
) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

var _ = Describe("musicRequests", Label("integration", "server", "music"), func() {
	var (
		ctx     context.Context
		client  *ent.Client
		store   db.Store
		mb      *metamocks.MockMusicProvider
		popular *metamocks.MockGenrePopularityProvider
		m       musicRequests

		admin, member, requestOnly, locked uint32
	)

	newUser := func(email string, r user.Role) *ent.UserCreate {
		return client.User.Create().SetEmail(email).SetRole(r)
	}

	codeOf := func(err error) string {
		GinkgoHelper()
		me, ok := errors.AsType[*extension.MusicError](err)
		Expect(ok).To(BeTrue(), "%v is not a MusicError", err)
		return me.Code
	}

	artistRequests := func(id string) []*ent.Request {
		return client.Request.Query().
			Where(entrequest.MediaMbid(id)).
			WithRequester().
			AllX(ctx)
	}

	// newArtist is what MusicBrainz answers for an artist with no release
	// groups, so adding it leaves nothing to hydrate in the background.
	newArtist := func(id, name string) {
		mb.EXPECT().GetArtist(mock.Anything, id).
			Return(&metadata.ArtistDetails{
				MBID: id, Name: name,
			}, nil).Maybe()
	}

	BeforeEach(func() {
		ctx = context.Background()
		root := GinkgoT().TempDir()
		configtest.Setup(map[string]any{
			"library": map[string]any{
				"music_path":            filepath.Join(root, "music"),
				"music_monitored_types": []string{"album", "ep"},
			},
		})
		// A file, not the shared-cache memory database: an artist add starts
		// the hydration worker, whose reads would hit that database's table
		// locks while an approval writes. A file has the server's WAL and
		// single writer.
		var err error
		client, err = db.Open(ctx, filepath.Join(root, "core.db"))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { client.Close() })
		store = db.New(client)
		mb = metamocks.NewMockMusicProvider(GinkgoT())
		popular = metamocks.NewMockGenrePopularityProvider(GinkgoT())
		covers := postersmocks.NewMockManager(GinkgoT())
		covers.EXPECT().Path(mock.Anything, mock.Anything).
			Return(filepath.Join(root, "no-cover")).Maybe()
		// The hydration an artist add starts looks for a cover; there is none.
		covers.EXPECT().
			Fetch(mock.Anything, mock.Anything, mock.Anything, mock.Anything).
			Return(errors.New("no cover")).Maybe()
		svc := music.NewService(
			store, mb, covers, nil, nil, nil, nil, nil, nil, popular, nil, nil, nil,
		)
		// Registered after client.Close, so it runs first: an add's
		// background hydration stops while the database stands.
		DeferCleanup(svc.StopBackground)
		m = musicRequests{
			client: client,
			music:  svc,
			requests: request.NewService(
				store, nil, nil,
				artistRequestAdder{svc: svc, store: store},
				albumRequestMonitor{svc: svc, store: store},
				nil, mb,
			),
		}
		admin = newUser("admin@x.io", user.RoleAdmin).SaveX(ctx).ID
		member = newUser("member@x.io", user.RoleMember).SaveX(ctx).ID
		requestOnly = newUser("ro@x.io", user.RoleRequestOnly).SaveX(ctx).ID
		locked = newUser("locked@x.io", user.RoleAdmin).
			SetLockedUntil(time.Now().Add(time.Hour)).SaveX(ctx).ID
	})

	addArtist := func(userID uint32, id string) (extension.MusicAddResult, error) {
		return m.Add(ctx, extension.MusicAddCall{
			UserID: userID,
			Kind:   "artist",
			MBID:   id,
			Title:  "Artist " + id[len(id)-2:],
		})
	}

	Describe("Add", func() {
		DescribeTable("answers each role's outcome",
			func(who func() uint32, outcome string, status entrequest.Status) {
				newArtist(testMBID(1), "BADBADNOTGOOD")

				res, err := addArtist(who(), testMBID(1))

				Expect(err).NotTo(HaveOccurred())
				Expect(res.Outcome).To(Equal(outcome))
				reqs := artistRequests(testMBID(1))
				Expect(reqs).To(HaveLen(1))
				Expect(reqs[0].Status).To(Equal(status))
				Expect(reqs[0].Edges.Requester.ID).To(Equal(who()))
				held := client.Artist.Query().
					Where(entartist.Mbid(testMBID(1))).ExistX(ctx)
				Expect(held).To(Equal(outcome == extension.MusicOutcomeAdded))
			},
			Entry("an admin's is added", func() uint32 { return admin },
				"added", entrequest.StatusApproved),
			Entry("a member's is added", func() uint32 { return member },
				"added", entrequest.StatusApproved),
			Entry("a request-only account's waits for approval",
				func() uint32 { return requestOnly },
				"requested", entrequest.StatusPending),
		)

		It("refuses a locked account and asks for nothing", func() {
			_, err := addArtist(locked, testMBID(1))
			Expect(codeOf(err)).To(Equal(extension.MusicCodeLocked))
			Expect(artistRequests(testMBID(1))).To(BeEmpty())
		})

		It("refuses an account that does not exist", func() {
			_, err := addArtist(999, testMBID(1))
			Expect(codeOf(err)).To(Equal(extension.MusicCodeUnknownUser))
		})

		It("answers asking twice by what the title is now", func() {
			newArtist(testMBID(1), "A")
			newArtist(testMBID(2), "B")
			Expect(addArtist(requestOnly, testMBID(1))).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))

			By("a pending request, asked for again by anyone")
			Expect(addArtist(requestOnly, testMBID(1))).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))
			Expect(addArtist(member, testMBID(1))).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))
			Expect(artistRequests(testMBID(1))).To(HaveLen(1))

			By("an artist added whole, asked for again")
			Expect(addArtist(admin, testMBID(2))).
				To(HaveField("Outcome", extension.MusicOutcomeAdded))
			Expect(addArtist(requestOnly, testMBID(2))).
				To(HaveField("Outcome", extension.MusicOutcomeAdded))
			Expect(artistRequests(testMBID(2))).To(HaveLen(1))
		})

		Context(
			"with the artist held as manual and an album monitored by hand",
			func() {
				var live uint32

				BeforeEach(func() {
					_, err := store.CreateArtist(ctx, db.CreateArtistParams{
						MBID: testMBID(
							1,
						),
						Name:    "A",
						Monitor: entartist.MonitorManual,
						Albums: []db.AlbumSeed{
							{MBID: testMBID(10), Title: "Studio", Type: "album"},
							{MBID: testMBID(11), Title: "Live", Type: "live"},
						},
					})
					Expect(err).NotTo(HaveOccurred())
					live = client.Album.Query().
						Where(album.Mbid(testMBID(11))).
						OnlyIDX(ctx)
					Expect(store.SetAlbumMonitored(ctx, live, true)).To(Succeed())
				})

				It("offers the artist and adds it whole, keeping the album", func() {
					mb.EXPECT().SearchArtists(mock.Anything, "artist").
						Return([]metadata.ArtistResult{{MBID: testMBID(1), Name: "A"}}, nil)
					mb.EXPECT().SearchReleaseGroupsFreeText(mock.Anything, "artist").
						Return(nil, nil)
					mb.EXPECT().SearchRecordings(mock.Anything, "artist").
						Return(nil, nil)

					res, err := m.Search(ctx, member, "artist")
					Expect(err).NotTo(HaveOccurred())
					Expect(res.Artists).To(ConsistOf(
						HaveField("State", extension.MusicStateNone),
					))

					Expect(addArtist(member, testMBID(1))).
						To(HaveField("Outcome", extension.MusicOutcomeAdded))

					Expect(
						client.Artist.Query().
							Where(entartist.Mbid(testMBID(1))).
							OnlyX(ctx).
							Monitor,
					).
						To(Equal(entartist.MonitorAll))
					Expect(client.Album.GetX(ctx, live).Monitored).To(BeTrue())
					Expect(
						client.Album.Query().
							Where(album.Mbid(testMBID(10))).
							OnlyX(ctx).
							Monitored,
					).
						To(BeTrue())
					reqs := artistRequests(testMBID(1))
					Expect(reqs).To(HaveLen(1))
					Expect(reqs[0].Status).To(Equal(entrequest.StatusApproved))
				})

				It("reuses an earlier approved request for the artist", func() {
					earlier, err := store.CreateRequest(ctx, db.CreateRequestParams{
						MediaType: "artist", MediaMBID: testMBID(1), Title: "A",
						RequesterID: requestOnly,
					})
					Expect(err).NotTo(HaveOccurred())
					Expect(
						store.ApproveRequest(ctx, earlier.ID, admin),
					).To(Succeed())
					Expect(store.MarkRequestAvailable(ctx, earlier.ID)).To(Succeed())

					Expect(addArtist(member, testMBID(1))).
						To(HaveField("Outcome", extension.MusicOutcomeAdded))

					reqs := artistRequests(testMBID(1))
					Expect(reqs).To(HaveLen(1))
					Expect(reqs[0].ID).To(Equal(earlier.ID))
					Expect(reqs[0].Status).To(Equal(entrequest.StatusApproved))
					Expect(reqs[0].Edges.Requester.ID).To(Equal(member))
					Expect(client.Album.GetX(ctx, live).Monitored).To(BeTrue())
				})

				It("adds one more album of the artist for a member", func() {
					mb.EXPECT().GetReleaseGroup(mock.Anything, testMBID(10)).
						Return(&metadata.ReleaseGroupDetails{
							ArtistMBID: testMBID(1), ArtistName: "A",
						}, nil).Once()

					res, err := m.Add(ctx, extension.MusicAddCall{
						UserID:     member,
						Kind:       "album",
						MBID:       testMBID(10),
						Title:      "Studio",
						ArtistMBID: testMBID(1),
						ArtistName: "A",
					})

					Expect(err).NotTo(HaveOccurred())
					Expect(res.Outcome).To(Equal(extension.MusicOutcomeAdded))
					Expect(
						client.Album.Query().
							Where(album.Mbid(testMBID(10))).
							OnlyX(ctx).
							Monitored,
					).
						To(BeTrue())
					Expect(
						client.Artist.Query().
							Where(entartist.Mbid(testMBID(1))).
							OnlyX(ctx).
							Monitor,
					).
						To(Equal(entartist.MonitorManual))
				})
			},
		)

		DescribeTable("refuses an ask that does not hold",
			func(c extension.MusicAddCall, code string) {
				c.UserID = member
				_, err := m.Add(ctx, c)
				Expect(codeOf(err)).To(Equal(code))
				Expect(client.Request.Query().CountX(ctx)).To(BeZero())
			},
			Entry(
				"an unknown kind",
				extension.MusicAddCall{
					Kind:  "playlist",
					MBID:  testMBID(1),
					Title: "A",
				},
				extension.MusicCodeInvalid,
			),
			Entry("an id that is not a UUID",
				extension.MusicAddCall{Kind: "artist", MBID: "abc", Title: "A"},
				extension.MusicCodeInvalid),
			Entry("no title",
				extension.MusicAddCall{Kind: "artist", MBID: testMBID(1)},
				extension.MusicCodeInvalid),
			Entry("an album with no artist name",
				extension.MusicAddCall{
					Kind:       "album",
					MBID:       testMBID(10),
					ArtistMBID: testMBID(1),
					Title:      "IV",
				},
				extension.MusicCodeInvalid),
			Entry("Various Artists",
				extension.MusicAddCall{
					Kind: "artist", MBID: library.VariousArtistsMBID,
					Title: "Various Artists",
				},
				extension.MusicCodeInvalid),
			Entry("an album of Various Artists",
				extension.MusicAddCall{
					Kind:       "album",
					MBID:       testMBID(10),
					Title:      "Hits",
					ArtistMBID: library.VariousArtistsMBID,
					ArtistName: "Various Artists",
				},
				extension.MusicCodeInvalid),
			Entry("a track with no album",
				extension.MusicAddCall{
					Kind: "track", MBID: testMBID(20),
					ArtistMBID: testMBID(1), ArtistName: "A", Title: "Song",
				},
				extension.MusicCodeInvalid),
			Entry("a track of Various Artists",
				extension.MusicAddCall{
					Kind: "track", MBID: testMBID(20), AlbumMBID: testMBID(10),
					ArtistMBID: library.VariousArtistsMBID,
					ArtistName: "Various Artists", Title: "Song",
				},
				extension.MusicCodeInvalid),
		)

		It("leaves the request pending and says so when approval fails", func() {
			mb.EXPECT().GetArtist(mock.Anything, testMBID(1)).
				Return(nil, errors.New("musicbrainz is down")).Once()

			res, err := addArtist(admin, testMBID(1))

			Expect(err).NotTo(HaveOccurred())
			Expect(res.Outcome).To(Equal(extension.MusicOutcomeRequested))
			Expect(artistRequests(testMBID(1))).To(ConsistOf(
				HaveField("Status", entrequest.StatusPending),
			))
		})
	})

	Describe("Add a track", func() {
		var artistMBID, albumMBID, recording string

		BeforeEach(func() {
			artistMBID, albumMBID, recording = testMBID(
				1,
			), testMBID(
				10,
			), testMBID(
				21,
			)
		})

		// edition is what MusicBrainz lists for the album, one track per
		// recording given.
		edition := func(recordings ...string) *metadata.ReleaseGroupDetails {
			d := &metadata.ReleaseGroupDetails{
				MBID: albumMBID, Title: "Studio", Type: metadata.AlbumTypeAlbum,
				ArtistMBID:  artistMBID,
				ArtistName:  "A",
				ReleaseMBID: testMBID(30),
			}
			for i, r := range recordings {
				d.Tracks = append(d.Tracks, metadata.TrackInfo{
					MBID: r, Title: fmt.Sprintf("Song %d", i+1),
					Disc: 1, Position: uint16(i + 1),
				})
			}
			return d
		}
		knownAlbum := func(d *metadata.ReleaseGroupDetails) {
			mb.EXPECT().GetReleaseGroup(mock.Anything, albumMBID).
				Return(d, nil).Maybe()
			mb.EXPECT().GetArtist(mock.Anything, d.ArtistMBID).
				Return(&metadata.ArtistDetails{
					MBID: d.ArtistMBID, Name: d.ArtistName,
					ReleaseGroups: []metadata.ReleaseGroupInfo{d.ReleaseGroupInfo},
				}, nil).Maybe()
		}
		addTrack := func(userID uint32) (extension.MusicAddResult, error) {
			return m.Add(ctx, extension.MusicAddCall{
				UserID:     userID,
				Kind:       "track",
				MBID:       recording,
				AlbumMBID:  albumMBID,
				ArtistMBID: artistMBID,
				ArtistName: "A",
				Title:      "Song 2",
			})
		}
		trackRequests := func() []*ent.Request {
			return client.Request.Query().
				Where(entrequest.MediaTypeEQ(entrequest.MediaTypeTrack)).
				AllX(ctx)
		}
		theAlbum := func() *ent.Album {
			return client.Album.Query().Where(album.Mbid(albumMBID)).
				WithTracks().OnlyX(ctx)
		}
		monitoredTracks := func() []string {
			var out []string
			for _, t := range theAlbum().Edges.Tracks {
				if t.Monitored {
					out = append(out, t.Mbid)
				}
			}
			return out
		}

		It("adds an admin's track with that track alone wanted", func() {
			knownAlbum(edition(testMBID(20), recording, testMBID(22)))

			res, err := addTrack(admin)

			Expect(err).NotTo(HaveOccurred())
			Expect(res.Outcome).To(Equal(extension.MusicOutcomeAdded))
			reqs := trackRequests()
			Expect(reqs).To(HaveLen(1))
			Expect(reqs[0].Status).To(Equal(entrequest.StatusApproved))
			Expect(reqs[0].MediaMbid).To(Equal(recording))
			Expect(reqs[0].AlbumMbid).To(Equal(albumMBID))
			Expect(
				client.Artist.Query().Where(entartist.Mbid(artistMBID)).
					OnlyX(ctx).Monitor,
			).To(Equal(entartist.MonitorManual))
			al := theAlbum()
			Expect(al.Monitored).To(BeTrue())
			Expect(al.TracksPicked).To(BeTrue())
			Expect(monitoredTracks()).To(ConsistOf(recording))
		})

		It("follows the edition holding a track the canonical one lacks", func() {
			knownAlbum(edition(testMBID(20), testMBID(22)))
			deluxe := edition(testMBID(20), testMBID(22), recording)
			deluxe.ReleaseMBID = testMBID(31)
			mb.EXPECT().RecordingReleases(mock.Anything, recording).
				Return([]string{testMBID(40), testMBID(31)}, nil).Once()
			mb.EXPECT().ReleaseGroupEditions(mock.Anything, albumMBID).
				Return([]metadata.ReleaseEdition{
					{MBID: testMBID(30), Official: true, Tracks: 2},
					{MBID: testMBID(31), Official: true, Tracks: 3},
				}, nil)
			mb.EXPECT().
				GetReleaseGroupEdition(mock.Anything, albumMBID, testMBID(31)).
				Return(deluxe, nil)

			res, err := addTrack(admin)

			Expect(err).NotTo(HaveOccurred())
			Expect(res.Outcome).To(Equal(extension.MusicOutcomeAdded))
			Expect(trackRequests()[0].Status).To(Equal(entrequest.StatusApproved))
			Expect(theAlbum().EditionMbid).To(Equal(testMBID(31)))
			Expect(monitoredTracks()).To(ConsistOf(recording))
		})

		It("never moves an album wanted whole to another edition", func() {
			d := edition(testMBID(20), testMBID(22))
			knownAlbum(d)
			_, err := store.CreateArtist(ctx, db.CreateArtistParams{
				MBID: artistMBID, Name: "A", Monitor: entartist.MonitorManual,
				Albums: []db.AlbumSeed{{
					MBID: albumMBID, Title: "Studio", Type: "album",
					Monitored: true,
				}},
			})
			Expect(err).NotTo(HaveOccurred())

			_, err = addTrack(admin)

			Expect(err).NotTo(HaveOccurred())
			Expect(trackRequests()[0].Status).To(Equal(entrequest.StatusPending))
			Expect(theAlbum().EditionMbid).To(BeEmpty())
		})

		It("leaves a request-only account's track pending and adds nothing", func() {
			res, err := addTrack(requestOnly)

			Expect(err).NotTo(HaveOccurred())
			Expect(res.Outcome).To(Equal(extension.MusicOutcomeRequested))
			Expect(trackRequests()).To(ConsistOf(
				HaveField("Status", entrequest.StatusPending),
			))
			Expect(client.Artist.Query().CountX(ctx)).To(BeZero())
		})

		It("keeps the request pending when no edition holds the recording", func() {
			knownAlbum(edition(testMBID(20), testMBID(22)))
			mb.EXPECT().RecordingReleases(mock.Anything, recording).
				Return([]string{testMBID(40)}, nil)
			mb.EXPECT().ReleaseGroupEditions(mock.Anything, albumMBID).
				Return([]metadata.ReleaseEdition{
					{MBID: testMBID(30), Official: true, Tracks: 2},
				}, nil)
			Expect(addTrack(requestOnly)).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))
			id := trackRequests()[0].ID

			_, err := m.requests.Approve(ctx, id, admin, "")

			Expect(err).To(MatchError(request.ErrTrackNotFound))
			Expect(client.Request.GetX(ctx, id).Status).
				To(Equal(entrequest.StatusPending))
			Expect(theAlbum().Monitored).To(BeFalse())
			Expect(theAlbum().EditionMbid).To(BeEmpty())

			By("an admin asking answers requested, as for any failed approval")
			Expect(addTrack(admin)).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))
			Expect(trackRequests()).To(HaveLen(1))
		})

		It("answers asking twice by what the track is now", func() {
			knownAlbum(edition(testMBID(20), recording))
			Expect(addTrack(requestOnly)).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))

			By("a pending request, asked for again by anyone")
			Expect(addTrack(member)).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))
			Expect(trackRequests()).To(HaveLen(1))

			By("the track wanted once the request is approved")
			_, err := m.requests.Approve(ctx, trackRequests()[0].ID, admin, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(addTrack(requestOnly)).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))
			Expect(trackRequests()).To(ConsistOf(
				HaveField("Status", entrequest.StatusApproved),
			))
		})

		It("asks nothing for a track of an album already wanted whole", func() {
			knownAlbum(edition(testMBID(20), recording))
			_, err := store.CreateArtist(ctx, db.CreateArtistParams{
				MBID: artistMBID, Name: "A", Monitor: entartist.MonitorManual,
				Albums: []db.AlbumSeed{{
					MBID: albumMBID, Title: "Studio", Type: "album", Monitored: true,
				}},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(m.music.HydrateAlbum(ctx, theAlbum().ID)).To(Succeed())

			Expect(addTrack(member)).
				To(HaveField("Outcome", extension.MusicOutcomeRequested))

			Expect(trackRequests()).To(BeEmpty())
			Expect(theAlbum().TracksPicked).To(BeFalse())
			Expect(monitoredTracks()).To(ConsistOf(testMBID(20), recording))
		})

		It(
			"never adds Various Artists for an album MusicBrainz credits to them",
			func() {
				d := edition(recording)
				d.ArtistMBID, d.ArtistName = library.VariousArtistsMBID, "Various Artists"
				mb.EXPECT().GetReleaseGroup(mock.Anything, albumMBID).Return(d, nil)

				Expect(addTrack(admin)).
					To(HaveField("Outcome", extension.MusicOutcomeRequested))

				Expect(trackRequests()).To(ConsistOf(
					HaveField("Status", entrequest.StatusPending),
				))
				Expect(client.Artist.Query().CountX(ctx)).To(BeZero())
			},
		)
	})

	// The music provider mock expects nothing here, so any call to MusicBrainz
	// fails the spec.
	Describe("State", func() {
		BeforeEach(func() {
			_, err := store.CreateArtist(ctx, db.CreateArtistParams{
				MBID: testMBID(1), Name: "Held", Monitor: entartist.MonitorAll,
				Albums: []db.AlbumSeed{
					{MBID: testMBID(10), Title: "Available", Type: "album"},
					{
						MBID: testMBID(11), Title: "Monitored", Type: "album",
						Monitored: true,
					},
					{MBID: testMBID(12), Title: "Stub", Type: "album"},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			client.Album.Update().Where(album.Mbid(testMBID(10))).
				SetStatus(album.StatusAvailable).ExecX(ctx)
			_, err = store.CreateArtist(ctx, db.CreateArtistParams{
				MBID: testMBID(2), Name: "Manual", Monitor: entartist.MonitorManual,
			})
			Expect(err).NotTo(HaveOccurred())
			for _, r := range []db.CreateRequestParams{
				{MediaType: "artist", MediaMBID: testMBID(3), Title: "Asked"},
				{
					MediaType: "album", MediaMBID: testMBID(13), Title: "Asked",
					ArtistMBID: testMBID(3), ArtistName: "Asked",
				},
			} {
				r.RequesterID = requestOnly
				_, err := store.CreateRequest(ctx, r)
				Expect(err).NotTo(HaveOccurred())
			}
		})

		DescribeTable("answers for the ids given and no other",
			func(artistMBID, albumMBID string, want extension.MusicStateResult) {
				before := client.Request.Query().CountX(ctx)

				res, err := m.State(ctx, extension.MusicStateCall{
					UserID: member, ArtistMBID: artistMBID, AlbumMBID: albumMBID,
				})

				Expect(err).NotTo(HaveOccurred())
				Expect(res).To(Equal(want))
				Expect(client.Request.Query().CountX(ctx)).To(Equal(before))
			},
			Entry("an artist held whole", testMBID(1), "",
				extension.MusicStateResult{Artist: "library"}),
			Entry("an artist held as manual", testMBID(2), "",
				extension.MusicStateResult{Artist: "none"}),
			Entry("an artist asked for", testMBID(3), "",
				extension.MusicStateResult{Artist: "requested"}),
			Entry("an artist Streamline does not know", testMBID(4), "",
				extension.MusicStateResult{Artist: "none"}),
			Entry("an album available", "", testMBID(10),
				extension.MusicStateResult{Album: "library"}),
			Entry("an album monitored", "", testMBID(11),
				extension.MusicStateResult{Album: "requested"}),
			Entry("an album neither monitored nor available", "", testMBID(12),
				extension.MusicStateResult{Album: "none"}),
			Entry("an album asked for", "", testMBID(13),
				extension.MusicStateResult{Album: "requested"}),
			Entry("an album Streamline does not know", "", testMBID(14),
				extension.MusicStateResult{Album: "none"}),
			Entry("both at once", testMBID(3), testMBID(10),
				extension.MusicStateResult{Artist: "requested", Album: "library"}),
		)

		It("takes an id in capitals", func() {
			const id = "abcdef00-0000-4000-8000-000000000001"
			_, err := store.CreateArtist(ctx, db.CreateArtistParams{
				MBID: id, Name: "Capitals", Monitor: entartist.MonitorAll,
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(m.State(ctx, extension.MusicStateCall{
				UserID: member, ArtistMBID: strings.ToUpper(id),
			})).To(Equal(extension.MusicStateResult{Artist: "library"}))
		})

		DescribeTable("refuses an ask that does not hold",
			func(who func() uint32, artistMBID, albumMBID, code string) {
				_, err := m.State(ctx, extension.MusicStateCall{
					UserID: who(), ArtistMBID: artistMBID, AlbumMBID: albumMBID,
				})
				Expect(codeOf(err)).To(Equal(code))
			},
			Entry("no id", func() uint32 { return member }, "", "",
				extension.MusicCodeInvalid),
			Entry("an artist id that is not a UUID",
				func() uint32 { return member }, "abc", testMBID(10),
				extension.MusicCodeInvalid),
			Entry("an album id that is not a UUID",
				func() uint32 { return member }, testMBID(1), "abc",
				extension.MusicCodeInvalid),
			Entry("a locked account", func() uint32 { return locked },
				testMBID(1), "", extension.MusicCodeLocked),
			Entry("an account that does not exist", func() uint32 { return 999 },
				testMBID(1), "", extension.MusicCodeUnknownUser),
		)
	})

	Describe("Search", func() {
		It(
			"states every hit for the library and leaves Various Artists out",
			func() {
				_, err := store.CreateArtist(ctx, db.CreateArtistParams{
					MBID: testMBID(1), Name: "Held", Monitor: entartist.MonitorAll,
					Albums: []db.AlbumSeed{
						{MBID: testMBID(10), Title: "Available", Type: "album"},
						{
							MBID:      testMBID(11),
							Title:     "Monitored",
							Type:      "album",
							Monitored: true,
						},
						{MBID: testMBID(12), Title: "Stub", Type: "album"},
					},
				})
				Expect(err).NotTo(HaveOccurred())
				client.Album.Update().Where(album.Mbid(testMBID(10))).
					SetStatus(album.StatusAvailable).ExecX(ctx)
				_, err = store.CreateArtist(ctx, db.CreateArtistParams{
					MBID: testMBID(
						2,
					),
					Name:    "Manual",
					Monitor: entartist.MonitorManual,
				})
				Expect(err).NotTo(HaveOccurred())
				for _, r := range []db.CreateRequestParams{
					{MediaType: "artist", MediaMBID: testMBID(3), Title: "Asked"},
					{
						MediaType: "album", MediaMBID: testMBID(13), Title: "Asked",
						ArtistMBID: testMBID(3), ArtistName: "Asked",
					},
				} {
					r.RequesterID = requestOnly
					_, err := store.CreateRequest(ctx, r)
					Expect(err).NotTo(HaveOccurred())
				}
				mb.EXPECT().
					SearchArtists(mock.Anything, "q").
					Return([]metadata.ArtistResult{
						{MBID: library.VariousArtistsMBID, Name: "Various Artists"},
						{MBID: testMBID(1), Name: "Held"},
						{
							MBID:           testMBID(2),
							Name:           "Manual",
							Disambiguation: "the other one",
						},
						{MBID: testMBID(3), Name: "Asked"},
						{MBID: testMBID(4), Name: "New"},
					}, nil).
					Once()
				rg := func(id string, artist string) metadata.ReleaseGroupSearchResult {
					return metadata.ReleaseGroupSearchResult{
						MBID: id, Title: "T", Type: metadata.AlbumTypeAlbum,
						ArtistMBID: artist, ArtistName: "N",
					}
				}
				dated := rg(testMBID(14), testMBID(4))
				year := time.Date(2016, 7, 8, 0, 0, 0, 0, time.UTC)
				dated.ReleaseDate = &year
				mb.EXPECT().SearchReleaseGroupsFreeText(mock.Anything, "q").
					Return([]metadata.ReleaseGroupSearchResult{
						rg(testMBID(19), library.VariousArtistsMBID),
						rg(testMBID(10), testMBID(1)),
						rg(testMBID(11), testMBID(1)),
						rg(testMBID(12), testMBID(1)),
						rg(testMBID(13), testMBID(3)),
						dated,
					}, nil).Once()
				mb.EXPECT().
					SearchRecordings(mock.Anything, "q").
					Return(nil, nil).
					Once()

				res, err := m.Search(ctx, requestOnly, "q")

				Expect(err).NotTo(HaveOccurred())
				Expect(res.Failed).To(BeEmpty())
				Expect(res.Tracks).To(BeEmpty())
				Expect(res.Tracks).NotTo(BeNil())
				Expect(res.Artists).To(Equal([]extension.MusicArtistHit{
					{MBID: testMBID(1), Name: "Held", State: "library"},
					{
						MBID:           testMBID(2),
						Name:           "Manual",
						Disambiguation: "the other one",
						State:          "none",
					},
					{MBID: testMBID(3), Name: "Asked", State: "requested"},
					{MBID: testMBID(4), Name: "New", State: "none"},
				}))
				albumOf := func(id, state, artist, artistState string, year uint16) extension.MusicAlbumHit {
					return extension.MusicAlbumHit{
						MBID:  id,
						Title: "T",
						Type:  "album",
						Year:  year,
						State: state,
						Artist: extension.MusicArtistRef{
							MBID: artist, Name: "N", State: artistState,
						},
					}
				}
				Expect(res.Albums).To(Equal([]extension.MusicAlbumHit{
					albumOf(testMBID(10), "library", testMBID(1), "library", 0),
					albumOf(testMBID(11), "requested", testMBID(1), "library", 0),
					albumOf(testMBID(12), "none", testMBID(1), "library", 0),
					albumOf(testMBID(13), "requested", testMBID(3), "requested", 0),
					albumOf(testMBID(14), "none", testMBID(4), "none", 2016),
				}))
			},
		)

		It("answers at most five artists", func() {
			hits := make([]metadata.ArtistResult, 0, 7)
			for i := range 7 {
				hits = append(hits, metadata.ArtistResult{MBID: testMBID(i + 1)})
			}
			mb.EXPECT().SearchArtists(mock.Anything, "q").Return(hits, nil).Once()
			mb.EXPECT().SearchReleaseGroupsFreeText(mock.Anything, "q").
				Return(nil, nil).Once()
			mb.EXPECT().SearchRecordings(mock.Anything, "q").Return(nil, nil).Once()

			res, err := m.Search(ctx, member, "q")

			Expect(err).NotTo(HaveOccurred())
			Expect(res.Artists).To(HaveLen(musicSearchArtists))
			Expect(res.Albums).To(BeEmpty())
			Expect(res.Albums).NotTo(BeNil())
		})

		It("names a search that failed and keeps the others", func() {
			mb.EXPECT().SearchArtists(mock.Anything, "q").
				Return([]metadata.ArtistResult{{MBID: testMBID(1), Name: "A"}}, nil).
				Once()
			mb.EXPECT().SearchReleaseGroupsFreeText(mock.Anything, "q").
				Return(nil, &metadata.RateLimitedError{RetryAfter: time.Minute}).
				Once()
			mb.EXPECT().SearchRecordings(mock.Anything, "q").Return(nil, nil).Once()

			res, err := m.Search(ctx, member, "q")

			Expect(err).NotTo(HaveOccurred())
			Expect(res.Failed).To(Equal([]string{"albums"}))
			Expect(res.Artists).To(HaveLen(1))
			Expect(res.Albums).To(BeEmpty())
		})

		It("fails when every search failed", func() {
			mb.EXPECT().SearchArtists(mock.Anything, "q").
				Return(nil, errors.New("connection refused")).Once()
			mb.EXPECT().SearchReleaseGroupsFreeText(mock.Anything, "q").
				Return(nil, &metadata.RateLimitedError{RetryAfter: time.Minute}).
				Once()
			mb.EXPECT().SearchRecordings(mock.Anything, "q").
				Return(nil, errors.New("connection refused")).Once()

			_, err := m.Search(ctx, member, "q")

			Expect(codeOf(err)).To(Equal(extension.MusicCodeFailed))
		})

		It("states each track by its monitoring, its file and its request", func() {
			_, err := store.CreateArtist(ctx, db.CreateArtistParams{
				MBID:    testMBID(1),
				Name:    "A",
				Monitor: entartist.MonitorManual,
				Albums: []db.AlbumSeed{
					{MBID: testMBID(10), Title: "T", Type: "album"},
				},
			})
			Expect(err).NotTo(HaveOccurred())
			al := client.Album.Query().Where(album.Mbid(testMBID(10))).OnlyIDX(ctx)
			seeds := make([]db.TrackSeed, 0, 4)
			for i := range 4 {
				seeds = append(seeds, db.TrackSeed{
					MBID: testMBID(20 + i), Title: fmt.Sprintf("S%d", i),
					Disc: 1, Position: uint16(i + 1),
				})
			}
			Expect(store.SetAlbumHydration(ctx, al, db.HydrationParams{
				Tracks: seeds,
			}, time.Now())).To(Succeed())
			trackOf := func(mbid string) uint32 {
				return client.Track.Query().Where(track.Mbid(mbid)).OnlyIDX(ctx)
			}
			// 20 picked on its album, 21 and 23 cut from it (21 after its
			// request was approved), 22 cut but holding a file, 24 asked for by
			// a pending request, 25 unknown.
			Expect(store.SetTrackMonitored(ctx, trackOf(testMBID(20)), true)).
				To(Succeed())
			client.MediaFile.Create().SetPath("/m/22.flac").SetSize(1).
				SetTrackID(trackOf(testMBID(22))).ExecX(ctx)
			_, err = store.CreateRequest(ctx, db.CreateRequestParams{
				MediaType: "track", MediaMBID: testMBID(24), Title: "S4",
				RequesterID: requestOnly, AlbumMBID: testMBID(11),
				ArtistMBID: testMBID(1), ArtistName: "A",
			})
			Expect(err).NotTo(HaveOccurred())
			approved, err := store.CreateRequest(ctx, db.CreateRequestParams{
				MediaType: "track", MediaMBID: testMBID(21), Title: "S1",
				RequesterID: requestOnly, AlbumMBID: testMBID(10),
				ArtistMBID: testMBID(1), ArtistName: "A",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(store.ApproveRequest(ctx, approved.ID, requestOnly)).
				To(Succeed())
			mb.EXPECT().SearchArtists(mock.Anything, "q").Return(nil, nil).Once()
			mb.EXPECT().SearchReleaseGroupsFreeText(mock.Anything, "q").
				Return(nil, nil).Once()
			recs := make([]metadata.RecordingSearchResult, 0, 6)
			for i := range 6 {
				recs = append(recs, metadata.RecordingSearchResult{
					MBID: testMBID(20 + i), Title: "S", ArtistMBID: testMBID(1),
					ArtistName: "A",
					Releases: []metadata.RecordingRelease{{
						GroupMBID: testMBID(10), Title: "T",
						Type: metadata.AlbumTypeAlbum, Official: true,
					}},
				})
			}
			mb.EXPECT().SearchRecordings(mock.Anything, "q").Return(recs, nil).Once()

			res, err := m.Search(ctx, member, "q")

			Expect(err).NotTo(HaveOccurred())
			states := map[string]string{}
			for _, t := range res.Tracks {
				states[t.MBID] = t.State
				Expect(t.Album.State).To(Equal(extension.MusicStateNone),
					"an album wanted for one track can still be asked for whole")
			}
			Expect(states).To(Equal(map[string]string{
				testMBID(20): extension.MusicStateRequested,
				testMBID(21): extension.MusicStateNone,
				testMBID(22): extension.MusicStateLibrary,
				testMBID(23): extension.MusicStateNone,
				testMBID(24): extension.MusicStateRequested,
				testMBID(25): extension.MusicStateNone,
			}))
		})

		It("refuses a locked account before searching", func() {
			_, err := m.Search(ctx, locked, "q")
			Expect(codeOf(err)).To(Equal(extension.MusicCodeLocked))
		})
	})

	Describe("SearchGenre", func() {
		// known has the providers answer the albums, most listened first; each
		// is a release group and the artist it is by.
		known := func(albums ...[2]string) {
			ranked := make([]metadata.PopularReleaseGroup, len(albums))
			found := make([]metadata.ReleaseGroupSearchResult, len(albums))
			for i, a := range albums {
				ranked[i].MBID = a[0]
				found[i] = metadata.ReleaseGroupSearchResult{
					MBID: a[0], Title: "T", Type: metadata.AlbumTypeAlbum,
					ArtistMBID: a[1], ArtistName: "N",
				}
			}
			popular.EXPECT().PopularReleaseGroups(mock.Anything, "jazz").
				Return(ranked, nil).Once()
			mb.EXPECT().StudioAlbumsOfGenre(mock.Anything, "jazz", mock.Anything).
				Return(found, nil).Once()
		}
		// hold puts albums of one artist in the library, available.
		hold := func(artistMBID string, mbids ...string) {
			GinkgoHelper()
			p := db.CreateArtistParams{
				MBID: artistMBID, Name: "N", Monitor: entartist.MonitorManual,
			}
			for _, id := range mbids {
				p.Albums = append(p.Albums, db.AlbumSeed{
					MBID: id, Title: "T", Type: "album",
				})
			}
			_, err := store.CreateArtist(ctx, p)
			Expect(err).NotTo(HaveOccurred())
			client.Album.Update().Where(album.MbidIn(mbids...)).
				SetStatus(album.StatusAvailable).ExecX(ctx)
		}
		search := func() []string {
			GinkgoHelper()
			res, err := m.SearchGenre(ctx, requestOnly, "jazz")
			Expect(err).NotTo(HaveOccurred())
			out := make([]string, len(res.Albums))
			for i, a := range res.Albums {
				out[i] = a.MBID
			}
			return out
		}

		It("keeps the listener order and two albums of an artist", func() {
			known(
				[2]string{testMBID(10), testMBID(1)},
				[2]string{testMBID(11), testMBID(2)},
				[2]string{testMBID(12), testMBID(1)},
				[2]string{testMBID(13), testMBID(1)},
				[2]string{testMBID(14), testMBID(3)},
			)
			Expect(search()).To(Equal([]string{
				testMBID(10), testMBID(11), testMBID(12), testMBID(14),
			}))
		})

		It("leaves held albums out before counting an artist's two", func() {
			hold(testMBID(1), testMBID(10), testMBID(11))
			known(
				[2]string{testMBID(10), testMBID(1)},
				[2]string{testMBID(11), testMBID(1)},
				[2]string{testMBID(12), testMBID(1)},
				[2]string{testMBID(13), testMBID(1)},
			)
			Expect(search()).To(Equal([]string{testMBID(12), testMBID(13)}))
		})

		It("reads the library on every call, not once a day", func() {
			known(
				[2]string{testMBID(10), testMBID(1)},
				[2]string{testMBID(11), testMBID(2)},
			)
			Expect(search()).To(Equal([]string{testMBID(10), testMBID(11)}))
			hold(testMBID(1), testMBID(10))
			Expect(search()).To(Equal([]string{testMBID(11)}))
		})

		It("answers at most thirty albums", func() {
			albums := make([][2]string, 31)
			for i := range albums {
				albums[i] = [2]string{testMBID(100 + i), testMBID(i + 1)}
			}
			known(albums...)
			got := search()
			Expect(got).To(HaveLen(30))
			Expect(got[29]).To(Equal(testMBID(129)))
		})

		It("leaves Various Artists out and keeps a requested album", func() {
			_, err := store.CreateRequest(ctx, db.CreateRequestParams{
				MediaType: "album", MediaMBID: testMBID(11), Title: "T",
				ArtistMBID: testMBID(1), ArtistName: "N", RequesterID: member,
			})
			Expect(err).NotTo(HaveOccurred())
			known(
				[2]string{testMBID(10), library.VariousArtistsMBID},
				[2]string{testMBID(11), testMBID(1)},
			)

			res, err := m.SearchGenre(ctx, requestOnly, "jazz")

			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(extension.MusicSearchResult{
				Artists: []extension.MusicArtistHit{},
				Albums: []extension.MusicAlbumHit{{
					MBID: testMBID(11), Title: "T", Type: "album",
					State: extension.MusicStateRequested,
					Artist: extension.MusicArtistRef{
						MBID: testMBID(
							1,
						),
						Name:  "N",
						State: extension.MusicStateNone,
					},
				}},
				Tracks: []extension.MusicTrackHit{},
			}))
		})

		It("answers three empty lists for a genre nobody listens to", func() {
			known()
			Expect(m.SearchGenre(ctx, member, "jazz")).
				To(Equal(extension.MusicSearchResult{
					Artists: []extension.MusicArtistHit{},
					Albums:  []extension.MusicAlbumHit{},
					Tracks:  []extension.MusicTrackHit{},
				}))
		})

		It("fails when the genre cannot be looked up", func() {
			popular.EXPECT().PopularReleaseGroups(mock.Anything, "jazz").
				Return(nil, errors.New("connection refused")).Once()

			_, err := m.SearchGenre(ctx, member, "jazz")

			Expect(codeOf(err)).To(Equal(extension.MusicCodeFailed))
			Expect(err).To(MatchError(ContainSubstring("connection refused")))
		})

		It(
			"is unavailable on a server that cannot rank a genre, and says so",
			func() {
				Expect(m.Info(ctx)).
					To(Equal(extension.MusicInfoResult{GenreSearch: true}))
				m.music = music.NewService(
					store, mb, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				)

				Expect(m.Info(ctx)).To(Equal(extension.MusicInfoResult{}))
				_, err := m.SearchGenre(ctx, member, "jazz")
				Expect(codeOf(err)).To(Equal(extension.MusicCodeUnavailable))
				Expect(err).To(MatchError(
					ContainSubstring("metadata.listenbrainz_token"),
				))
			},
		)

		It("refuses a locked and an unknown account before searching", func() {
			_, err := m.SearchGenre(ctx, locked, "jazz")
			Expect(codeOf(err)).To(Equal(extension.MusicCodeLocked))
			_, err = m.SearchGenre(ctx, 999, "jazz")
			Expect(codeOf(err)).To(Equal(extension.MusicCodeUnknownUser))
		})
	})
})

var _ = Describe("track hits", Label("unit", "server", "music"), func() {
	va := library.VariousArtistsMBID
	release := func(
		group string,
		typ metadata.AlbumType,
		date string,
		artist string,
	) metadata.RecordingRelease {
		return metadata.RecordingRelease{
			GroupMBID: group, Title: group, Type: typ, Date: date,
			Official: true, ArtistMBID: artist,
		}
	}
	unofficial := func(r metadata.RecordingRelease) metadata.RecordingRelease {
		r.Official = false
		return r
	}
	recording := func(releases ...metadata.RecordingRelease) metadata.RecordingSearchResult {
		return metadata.RecordingSearchResult{
			MBID: "rec", Title: "Song", Duration: 290,
			ArtistMBID: "a", ArtistName: "A", Releases: releases,
		}
	}

	It("leaves out a track found only on Various Artists releases", func() {
		_, ok := trackHit(recording(
			release("hits", metadata.AlbumTypeCompilation, "2001", va),
			release("more-hits", metadata.AlbumTypeCompilation, "2002", va),
		))
		Expect(ok).To(BeFalse())
	})

	It("offers a track on its own release over a Various Artists one", func() {
		hit, ok := trackHit(recording(
			release("hits", metadata.AlbumTypeAlbum, "1990", va),
			release("single", metadata.AlbumTypeSingle, "2016-05-01", "a"),
		))
		Expect(ok).To(BeTrue())
		Expect(hit).To(Equal(extension.MusicTrackHit{
			MBID: "rec", Title: "Song", Duration: 290,
			Album: extension.MusicAlbumRef{
				MBID: "single", Title: "single", Type: "single", Year: 2016,
			},
			Artist: extension.MusicArtistRef{MBID: "a", Name: "A"},
		}))
	})

	It("leaves out a recording credited to Various Artists", func() {
		rec := recording(release("x", metadata.AlbumTypeAlbum, "2001", va))
		rec.ArtistMBID = va
		_, ok := trackHit(rec)
		Expect(ok).To(BeFalse())
	})

	DescribeTable(
		"picks the album a track is offered on",
		func(want string, releases ...metadata.RecordingRelease) {
			got, ok := pickRelease(releases)
			Expect(ok).To(BeTrue())
			Expect(got.GroupMBID).To(Equal(want))
		},
		Entry(
			"an official album before an EP, a single, live, other and a compilation",
			"album",
			release("comp", metadata.AlbumTypeCompilation, "1990", "a"),
			release("other", metadata.AlbumTypeOther, "1990", "a"),
			release("live", metadata.AlbumTypeLive, "1990", "a"),
			release("single", metadata.AlbumTypeSingle, "1990", "a"),
			release("ep", metadata.AlbumTypeEP, "1990", "a"),
			release("album", metadata.AlbumTypeAlbum, "2000", "a"),
		),
		Entry("live before other", "live",
			release("other", metadata.AlbumTypeOther, "1990", "a"),
			release("live", metadata.AlbumTypeLive, "2000", "a"),
		),
		Entry("the earliest within a type, an undated one last", "early",
			release("undated", metadata.AlbumTypeAlbum, "", "a"),
			release("late", metadata.AlbumTypeAlbum, "2016-07-08", "a"),
			release("early", metadata.AlbumTypeAlbum, "2016-01", "a"),
		),
		Entry("an official release before a bootleg album", "single",
			unofficial(release("bootleg", metadata.AlbumTypeAlbum, "1990", "a")),
			release("single", metadata.AlbumTypeSingle, "2000", "a"),
		),
	)
})
