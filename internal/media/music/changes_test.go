package music

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/mediaevent"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/metadatachange"
	"github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/metadata"
)

var _ = Describe("Provider changes", Label("unit", "integration", "music"), func() {
	var (
		e   *env
		alb *ent.Album
	)

	BeforeEach(func() {
		e = newEnv(false)
		_, albums := e.seedArtist("Dream Theater", albumSeed{
			mbid: "rg-1", title: "Train of Thought", monitored: true,
			tracks: []string{"A", "B"},
		})
		alb = albums[0]
		e.client.Album.UpdateOneID(alb.ID).SetReleaseMbid("rel-us").ExecX(e.ctx)
		for _, t := range tracksOf(e, alb.ID) {
			e.client.Track.UpdateOne(t).
				SetReleaseTrackMbid("rt-" + t.Title).
				ExecX(e.ctx)
			e.addFile(t, "/music/"+t.Title+".flac", "lossless")
		}
	})

	release := func(id string, titles ...string) *metadata.ReleaseGroupDetails {
		d := &metadata.ReleaseGroupDetails{
			MBID: "rg-1", ReleaseMBID: id, Canonical: id, EditionListed: true,
			CreditsComplete: true,
			Editions: []metadata.ReleaseEdition{
				{MBID: "rel-us", Country: "US", Tracks: 2},
				{MBID: "rel-jp", Country: "JP", Tracks: 3},
			},
		}
		for i, t := range titles {
			d.Tracks = append(d.Tracks, metadata.TrackInfo{
				MBID: "rec-" + t, ReleaseTrackMBID: "rt-" + t, Title: t,
				Disc: 1, Position: uint16(i + 1),
			})
		}
		return d
	}
	onEdition := func(d *metadata.ReleaseGroupDetails) {
		e.provider.EXPECT().GetReleaseGroupEdition(mock.Anything, "rg-1", "rel-us").
			Return(d, nil).Once()
	}
	refresh := func() {
		GinkgoHelper()
		_, err := e.svc.hydrateAlbum(e.ctx, alb.ID, hydrateRefresh)
		Expect(err).NotTo(HaveOccurred())
	}
	only := func() *ent.MetadataChange {
		GinkgoHelper()
		return e.client.MetadataChange.Query().WithAlbum().OnlyX(e.ctx)
	}
	none := func() {
		GinkgoHelper()
		Expect(e.client.MetadataChange.Query().CountX(e.ctx)).To(BeZero())
	}

	It("asks about a preferred edition and keeps the one the files are of", func() {
		d := release("rel-us", "A", "B")
		d.Canonical = "rel-jp"
		onEdition(d)
		refresh()

		c := only()
		Expect(c.Kind).To(Equal(metadatachange.KindEditionPreferred))
		Expect(c.Fingerprint).To(Equal("rel-jp"))
		Expect(
			c.Payload,
		).To(HaveKeyWithValue("upstream", HaveKeyWithValue("country", "JP")))
		Expect(c.Payload).To(HaveKeyWithValue("files", BeNumerically("==", 2)))
		got := e.client.Album.GetX(e.ctx, alb.ID)
		Expect(got.ReleaseMbid).To(Equal("rel-us"))
		Expect(got.EditionFormats).NotTo(BeNil(), "or the backfill asks forever")
		Expect(got.EditionCountry).To(Equal("US"))
	})

	It("keeps the album as it is when its edition was merged away", func() {
		d := release("rel-jp", "A", "B", "C")
		d.EditionListed = false
		onEdition(d)
		e.provider.EXPECT().
			ResolveRelease(mock.Anything, "rel-us").
			Return("rel-jp", nil).
			Once()
		refresh()

		c := only()
		Expect(c.Kind).To(Equal(metadatachange.KindEditionMerged))
		Expect(c.Fingerprint).To(Equal("rel-jp"))
		Expect(tracksOf(e, alb.ID)).To(HaveLen(2))
	})

	It("records an edition MusicBrainz deleted", func() {
		d := release("rel-jp", "A", "B", "C")
		d.EditionListed = false
		onEdition(d)
		e.provider.EXPECT().ResolveRelease(mock.Anything, "rel-us").
			Return("", metadata.ErrNotFound).Once()
		refresh()

		Expect(only().Kind).To(Equal(metadatachange.KindEditionRemoved))
		Expect(tracksOf(e, alb.ID)).To(HaveLen(2))
	})

	It("asks about a track holding a file that left the tracklist", func() {
		onEdition(release("rel-us", "A"))
		refresh()

		c := only()
		Expect(c.Kind).To(Equal(metadatachange.KindTracksUnlisted))
		Expect(c.Payload).To(HaveKeyWithValue("items",
			ContainElement(HaveKeyWithValue("title", "B"))))
		Expect(tracksOf(e, alb.ID)).To(HaveLen(2))
	})

	It("records a release group merged into another", func() {
		d := release("rel-us", "A", "B")
		d.MBID = "rg-2"
		onEdition(d)
		refresh()

		c := only()
		Expect(c.Kind).To(Equal(metadatachange.KindAlbumMerged))
		Expect(c.Fingerprint).To(Equal("rg-2"))
	})

	Describe("a release group MusicBrainz no longer answers for", func() {
		gone := func() {
			e.provider.EXPECT().
				GetReleaseGroupEdition(mock.Anything, "rg-1", "rel-us").
				Return(nil, metadata.ErrNotFound).
				Once()
		}

		It("is a merge when the followed release sits in another group", func() {
			gone()
			e.provider.EXPECT().ReleaseGroupOf(mock.Anything, "rel-us").
				Return("rg-2", "Train of Thought", nil).Once()
			refresh()

			c := only()
			Expect(c.Kind).To(Equal(metadatachange.KindAlbumMerged))
			Expect(c.Fingerprint).To(Equal("rg-2"))
			Expect(c.Payload).To(HaveKeyWithValue("target",
				HaveKeyWithValue("title", "Train of Thought")))
		})

		It("is a removal when the release still names the same group", func() {
			gone()
			e.provider.EXPECT().ReleaseGroupOf(mock.Anything, "rel-us").
				Return("rg-1", "Train of Thought", nil).Once()
			refresh()

			Expect(only().Kind).To(Equal(metadatachange.KindAlbumRemoved))
		})

		It("replaces a recorded removal once the merge shows", func() {
			gone()
			e.provider.EXPECT().ReleaseGroupOf(mock.Anything, "rel-us").
				Return("", "", metadata.ErrNotFound).Once()
			refresh()
			Expect(only().Kind).To(Equal(metadatachange.KindAlbumRemoved))

			d := release("rel-us", "A", "B")
			d.MBID = "rg-2"
			onEdition(d)
			refresh()
			Expect(only().Kind).To(Equal(metadatachange.KindAlbumMerged))
		})

		It("waits out a rate limit without recording anything", func() {
			gone()
			e.provider.EXPECT().ReleaseGroupOf(mock.Anything, "rel-us").
				Return("", "", &metadata.RateLimitedError{}).Once()
			_, err := e.svc.hydrateAlbum(e.ctx, alb.ID, hydrateRefresh)
			Expect(err).To(MatchError(metadata.ErrRateLimited))
			none()
		})
	})

	Describe("DeleteAlbum", func() {
		It("refuses an album MusicBrainz still lists", func() {
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(release("rel-us", "A", "B"), nil).Once()

			Expect(e.svc.DeleteAlbum(e.ctx, alb.ID, false)).
				To(MatchError(ErrAlbumListed))
			Expect(e.client.Album.Query().CountX(e.ctx)).To(Equal(1))
		})

		It("removes one whose release group answers as another", func() {
			d := release("rel-us", "A", "B")
			d.MBID = "rg-2"
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(d, nil).Once()
			e.posters.EXPECT().Remove("albums", alb.ID).Return(nil).Once()

			Expect(e.svc.DeleteAlbum(e.ctx, alb.ID, false)).To(Succeed())
			Expect(e.client.Album.Query().CountX(e.ctx)).To(BeZero())
			Expect(e.client.Track.Query().CountX(e.ctx)).To(BeZero())
			Expect(e.client.MediaFile.Query().CountX(e.ctx)).To(BeZero())
		})

		It("removes one a refresh recorded as gone, without asking again", func() {
			gone := metadata.ErrNotFound
			e.provider.EXPECT().
				GetReleaseGroupEdition(mock.Anything, "rg-1", "rel-us").
				Return(nil, gone).Once()
			e.provider.EXPECT().ReleaseGroupOf(mock.Anything, "rel-us").
				Return("", "", gone).Once()
			refresh()
			e.posters.EXPECT().Remove("albums", alb.ID).Return(nil).Once()

			Expect(e.svc.DeleteAlbum(e.ctx, alb.ID, false)).To(Succeed())
			Expect(e.client.Album.Query().CountX(e.ctx)).To(BeZero())
			none()
		})

		It("deletes nothing when a file lies outside the music root", func() {
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(nil, metadata.ErrNotFound).Once()

			Expect(e.svc.DeleteAlbum(e.ctx, alb.ID, true)).
				To(MatchError(ErrOutsideRoot))
			Expect(e.client.Album.Query().CountX(e.ctx)).To(Equal(1))
			Expect(e.client.MediaFile.Query().CountX(e.ctx)).To(Equal(2))
		})

		It("removes the files from disk when asked", func() {
			root := config.Get().Library.MusicPath
			tracks := tracksOf(e, alb.ID)
			paths := make([]string, 0, len(tracks))
			for _, t := range tracks {
				f := filepath.Join(root, "gone", t.Title+".flac")
				Expect(os.MkdirAll(filepath.Dir(f), 0o755)).To(Succeed())
				Expect(os.WriteFile(f, []byte("x"), 0o600)).To(Succeed())
				e.client.MediaFile.Update().
					Where(mediafile.HasTrackWith(track.ID(t.ID))).
					SetPath(f).ExecX(e.ctx)
				paths = append(paths, f)
			}
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(nil, metadata.ErrNotFound).Once()
			e.posters.EXPECT().Remove("albums", alb.ID).Return(nil).Once()

			Expect(e.svc.DeleteAlbum(e.ctx, alb.ID, true)).To(Succeed())
			for _, f := range paths {
				Expect(f).NotTo(BeAnExistingFile())
			}
			Expect(e.client.Album.Query().CountX(e.ctx)).To(BeZero())
		})

		It("goes through when the caller hangs up in the middle", func() {
			root := config.Get().Library.MusicPath
			tracks := tracksOf(e, alb.ID)
			paths := make([]string, 0, len(tracks))
			for _, t := range tracks {
				f := filepath.Join(root, "gone", t.Title+".flac")
				Expect(os.MkdirAll(filepath.Dir(f), 0o755)).To(Succeed())
				Expect(os.WriteFile(f, []byte("x"), 0o600)).To(Succeed())
				e.client.MediaFile.Update().
					Where(mediafile.HasTrackWith(track.ID(t.ID))).
					SetPath(f).ExecX(e.ctx)
				paths = append(paths, f)
			}
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(nil, metadata.ErrNotFound).Once()
			e.posters.EXPECT().Remove("albums", alb.ID).Return(nil).Once()

			Expect(e.svc.DeleteAlbum(e.hangUpAtDelete(), alb.ID, true)).
				To(Succeed())
			for _, f := range paths {
				Expect(f).NotTo(BeAnExistingFile())
			}
			Expect(e.client.Album.Query().CountX(e.ctx)).To(BeZero())
		})

		It("answers not found for an unknown album", func() {
			Expect(e.svc.DeleteAlbum(e.ctx, alb.ID+100, false)).
				To(MatchError(ErrAlbumNotFound))
		})
	})

	It("forgets a change once MusicBrainz no longer has it", func() {
		d := release("rel-us", "A", "B")
		d.Canonical = "rel-jp"
		onEdition(d)
		refresh()
		only()

		onEdition(release("rel-us", "A", "B"))
		refresh()
		none()
	})

	It("follows MusicBrainz without asking for an album holding no files", func() {
		e.client.MediaFile.Delete().Where(mediafile.HasTrackWith(
			track.HasAlbumWith(album.ID(alb.ID)))).ExecX(e.ctx)
		e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
			Return(release("rel-jp", "A", "B", "C"), nil).Once()
		refresh()

		none()
		Expect(e.client.Album.GetX(e.ctx, alb.ID).ReleaseMbid).To(Equal("rel-jp"))
		Expect(tracksOf(e, alb.ID)).To(HaveLen(3))
	})

	Describe("an album holding no files that MusicBrainz merged", func() {
		var other *ent.Album

		BeforeEach(func() {
			e.client.MediaFile.Delete().Where(mediafile.HasTrackWith(
				track.HasAlbumWith(album.ID(alb.ID)))).ExecX(e.ctx)
			other = e.client.Album.Create().
				SetMbid("rg-2").
				SetTitle("Train of Thought").
				SetArtistID(alb.QueryArtist().OnlyIDX(e.ctx)).
				SaveX(e.ctx)
		})
		merged := func() {
			d := release("rel-us", "A", "B")
			d.MBID = "rg-2"
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(d, nil).Once()
		}
		use := func(id uint32) {
			e.client.MediaEvent.Create().SetType(mediaevent.TypeImported).
				SetAlbumID(id).ExecX(e.ctx)
		}

		It("leaves the library when the other album is in use", func() {
			use(alb.ID)
			use(other.ID)
			Expect(e.store.ReportChange(e.ctx, albumOwner(alb.ID),
				metadatachange.KindAlbumRemoved, "rg-1", nil)).To(Succeed())
			merged()
			e.posters.EXPECT().Remove("albums", alb.ID).Return(nil).Once()
			refresh()

			none()
			Expect(e.client.Album.Query().Where(album.ID(alb.ID)).ExistX(e.ctx)).
				To(BeFalse())
			Expect(e.client.Album.GetX(e.ctx, other.ID).Mbid).To(Equal("rg-2"))
		})

		It("takes the group over from a stub nothing was done with", func() {
			use(alb.ID)
			merged()
			e.posters.EXPECT().Remove("albums", other.ID).Return(nil).Once()
			refresh()

			none()
			Expect(e.client.Album.GetX(e.ctx, alb.ID).Mbid).To(Equal("rg-2"))
			Expect(e.client.Album.Query().Where(album.ID(other.ID)).ExistX(e.ctx)).
				To(BeFalse())
		})

		It("stays while a download is under way", func() {
			use(other.ID)
			e.client.Album.UpdateOneID(alb.ID).
				SetStatus(album.StatusDownloading).ExecX(e.ctx)
			merged()
			refresh()

			Expect(e.client.Album.GetX(e.ctx, alb.ID).Mbid).To(Equal("rg-1"))
			Expect(e.client.Album.Query().Where(album.ID(other.ID)).ExistX(e.ctx)).
				To(BeTrue())
		})

		It(
			"leaves when its emptied group is gone and its release sits in the other",
			func() {
				use(other.ID)
				e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
					Return(nil, metadata.ErrNotFound).Once()
				e.provider.EXPECT().ReleaseGroupOf(mock.Anything, "rel-us").
					Return("rg-2", "Train of Thought", nil).Once()
				e.posters.EXPECT().Remove("albums", alb.ID).Return(nil).Once()
				refresh()

				Expect(e.client.Album.Query().Where(album.ID(alb.ID)).ExistX(e.ctx)).
					To(BeFalse())
			},
		)
	})

	Describe("following", func() {
		It("drops the tracks that left the tracklist", func() {
			onEdition(release("rel-us", "A"))
			refresh()

			Expect(e.svc.FollowChange(e.ctx, only())).To(Succeed())
			Expect(tracksOf(e, alb.ID)).To(ConsistOf(HaveField("Title", "A")))
			none()
		})

		Describe("deleting files", func() {
			// The tracks' files, moved under the music root and onto the disk.
			place := func() map[string]string {
				GinkgoHelper()
				paths := map[string]string{}
				for _, f := range e.client.MediaFile.Query().WithTrack().AllX(e.ctx) {
					path := filepath.Join(
						config.Get().Library.MusicPath, "Dream Theater",
						"Train of Thought", f.Edges.Track.Title+".flac",
					)
					Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
					Expect(os.WriteFile(path, []byte("x"), 0o600)).To(Succeed())
					e.client.MediaFile.UpdateOne(f).SetPath(path).ExecX(e.ctx)
					paths[f.Edges.Track.Title] = path
				}
				return paths
			}

			It(
				"removes the unlisted tracks' files and leaves the album's status",
				func() {
					e.client.Album.UpdateOneID(alb.ID).
						SetStatus(album.StatusAvailable).ExecX(e.ctx)
					paths := place()
					onEdition(release("rel-us", "A"))
					refresh()

					Expect(
						e.svc.FollowUnlistedDeletingFiles(e.ctx, only()),
					).To(Succeed())

					Expect(paths["B"]).NotTo(BeAnExistingFile())
					Expect(paths["A"]).To(BeAnExistingFile())
					Expect(
						tracksOf(e, alb.ID),
					).To(ConsistOf(HaveField("Title", "A")))
					Expect(e.client.MediaFile.Query().CountX(e.ctx)).To(Equal(1))
					Expect(e.client.Album.GetX(e.ctx, alb.ID).Status).
						To(Equal(album.StatusAvailable))
					none()
				},
			)

			It("deletes nothing when a file lies outside the music root", func() {
				paths := place()
				outside := filepath.Join(GinkgoT().TempDir(), "B.flac")
				Expect(os.WriteFile(outside, []byte("x"), 0o600)).To(Succeed())
				b := e.client.Track.Query().Where(
					track.TitleEQ("B"), track.HasAlbumWith(album.ID(alb.ID)),
				).OnlyX(e.ctx)
				e.addFile(b, outside, "lossless")
				onEdition(release("rel-us", "A"))
				refresh()

				Expect(e.svc.FollowUnlistedDeletingFiles(e.ctx, only())).
					To(MatchError(ErrOutsideRoot))

				Expect(paths["B"]).To(BeAnExistingFile())
				Expect(outside).To(BeAnExistingFile())
				Expect(tracksOf(e, alb.ID)).To(HaveLen(2))
				Expect(only().Kind).To(Equal(metadatachange.KindTracksUnlisted))
			})

			It("refuses a change that leaves no files behind", func() {
				d := release("rel-us", "A", "B")
				d.Canonical = "rel-jp"
				onEdition(d)
				refresh()

				Expect(e.svc.FollowUnlistedDeletingFiles(e.ctx, only())).
					To(MatchError(ErrDeleteFilesUnsupported))
				Expect(only().Kind).To(Equal(metadatachange.KindEditionPreferred))
			})
		})

		It("moves to the edition MusicBrainz prefers", func() {
			d := release("rel-us", "A", "B")
			d.Canonical = "rel-jp"
			onEdition(d)
			refresh()

			e.provider.EXPECT().ReleaseGroupEditions(mock.Anything, "rg-1").
				Return(d.Editions, nil).Once()
			e.provider.EXPECT().GetReleaseGroup(mock.Anything, "rg-1").
				Return(release("rel-jp", "A", "B", "C"), nil).Once()
			Expect(e.svc.FollowChange(e.ctx, only())).To(Succeed())

			Expect(
				e.client.Album.GetX(e.ctx, alb.ID).ReleaseMbid,
			).To(Equal("rel-jp"))
			Expect(tracksOf(e, alb.ID)).To(HaveLen(3))
			none()
		})

		It("has nothing to follow for an album MusicBrainz deleted", func() {
			e.provider.EXPECT().
				GetReleaseGroupEdition(mock.Anything, "rg-1", "rel-us").
				Return(nil, metadata.ErrNotFound).
				Once()
			e.provider.EXPECT().ReleaseGroupOf(mock.Anything, "rel-us").
				Return("", "", metadata.ErrNotFound).Once()
			refresh()

			c := only()
			Expect(c.Kind).To(Equal(metadatachange.KindAlbumRemoved))
			Expect(e.svc.FollowChange(e.ctx, c)).To(MatchError(db.ErrNotFollowable))
		})
	})
})

func tracksOf(e *env, albumID uint32) []*ent.Track {
	GinkgoHelper()
	return e.client.Track.Query().
		Where(track.HasAlbumWith(album.ID(albumID))).
		Order(ent.Asc(track.FieldPosition)).
		AllX(e.ctx)
}
