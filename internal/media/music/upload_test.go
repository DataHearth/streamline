package music

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library/audiotags"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/upload"
)

var _ = Describe("uploads", Label("unit", "integration", "music"), func() {
	var e *env

	BeforeEach(func() {
		e = newEnv(false)
	})

	// stage writes the named files under a fresh dir and returns the receive
	// func handing them over, plus whether it was ever called.
	stage := func(names ...string) (ReceiveFunc, *bool, string) {
		GinkgoHelper()
		dir := GinkgoT().TempDir()
		called := false
		recv := func(context.Context, upload.Kind) (*upload.Staged, error) {
			called = true
			s := &upload.Staged{Dir: dir}
			for _, n := range names {
				full := filepath.Join(dir, filepath.FromSlash(n))
				Expect(os.MkdirAll(filepath.Dir(full), 0o700)).To(Succeed())
				Expect(os.WriteFile(full, []byte("x"), 0o600)).To(Succeed())
				s.Files = append(s.Files, upload.File{Path: n, Size: 1})
			}
			return s, nil
		}
		return recv, &called, dir
	}

	exists := func(dir string, name string) bool {
		_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name)))
		return err == nil
	}

	var al *ent.Album

	seedAlbum := func() {
		GinkgoHelper()
		_, albums := e.seedArtist("Avatar", albumSeed{
			mbid:   "rg-ff",
			title:  "Feathers & Flesh",
			tracks: []string{"Regret", "Intro"},
		})
		al = albums[0]
	}

	Describe("UploadAlbum", func() {
		It("refuses a busy album before reading a byte", func() {
			seedAlbum()
			_, err := e.store.CreateDownloadRecord(
				e.ctx,
				db.CreateDownloadRecordParams{
					Title:   "t",
					Status:  downloadrecord.StatusDownloading,
					AlbumID: al.ID,
				},
			)
			Expect(err).NotTo(HaveOccurred())

			recv, called, _ := stage("01.flac")
			_, err = e.svc.UploadAlbum(e.ctx, al.ID, UploadOptions{}, recv)
			Expect(err).To(MatchError(upload.ErrConflict))
			Expect(err).To(MatchError(ContainSubstring(
				"a download for this album is in progress, cancel it in Activity first",
			)))
			var busy *upload.BusyError
			Expect(errors.As(err, &busy)).To(BeTrue())
			Expect(busy.Reason).To(Equal(upload.ReasonDownloadInProgress))
			Expect(*called).To(BeFalse())
		})

		DescribeTable("names what holds the album and the way out",
			func(status downloadrecord.Status, uploaded bool, reason, want string) {
				seedAlbum()
				_, err := e.store.CreateDownloadRecord(
					e.ctx,
					db.CreateDownloadRecordParams{
						Title:    "t",
						Status:   status,
						AlbumID:  al.ID,
						Uploaded: uploaded,
					},
				)
				Expect(err).NotTo(HaveOccurred())

				recv, called, _ := stage("01.flac")
				_, err = e.svc.UploadAlbum(e.ctx, al.ID, UploadOptions{}, recv)
				Expect(err).To(MatchError(upload.ErrConflict))
				Expect(err).To(MatchError(ContainSubstring(want)))
				var busy *upload.BusyError
				Expect(errors.As(err, &busy)).To(BeTrue())
				Expect(busy.Reason).To(Equal(reason))
				Expect(*called).To(BeFalse())
			},
			Entry(
				"an upload still importing",
				downloadrecord.StatusImporting,
				true,
				upload.ReasonUploadImporting,
				"an earlier upload for this album is still being imported, wait for it to finish",
			),
			Entry(
				"an upload held",
				downloadrecord.StatusHeld,
				true,
				upload.ReasonUploadHeld,
				"an earlier upload for this album is waiting for a decision in Activity, resolve it first",
			),
			Entry(
				"a download importing",
				downloadrecord.StatusImporting,
				false,
				upload.ReasonDownloadImporting,
				"a download for this album is still being imported, wait for it to finish",
			),
			Entry(
				"a download held",
				downloadrecord.StatusHeld,
				false,
				upload.ReasonDownloadHeld,
				"a download for this album is waiting for a decision in Activity, resolve it first",
			),
		)

		It("files an uploaded record and marks the album downloading", func() {
			seedAlbum()
			e.client.Album.UpdateOneID(al.ID).
				SetStatus(album.StatusWanted).
				ExecX(e.ctx)
			recv, _, dir := stage("01 - Regret.flac")

			rec, err := e.svc.UploadAlbum(e.ctx, al.ID, UploadOptions{}, recv)
			Expect(err).NotTo(HaveOccurred())
			Expect(rec.Uploaded).To(BeTrue())
			Expect(rec.SavePath).To(Equal(dir))
			Expect(rec.Title).To(Equal("Upload"))
			Expect(rec.Status).To(Equal(downloadrecord.StatusImporting))
			Expect(rec.ReplaceMode).NotTo(Equal(downloadrecord.ReplaceModeAll))
			linked := e.client.DownloadRecord.GetX(e.ctx, rec.ID).
				QueryAlbum().OnlyX(e.ctx)
			Expect(linked.ID).To(Equal(al.ID))
			Expect(e.client.Album.GetX(e.ctx, al.ID).Status).
				To(Equal(album.StatusDownloading))
		})

		It("carries the title and replace mode", func() {
			seedAlbum()
			recv, _, _ := stage("01.flac")
			rec, err := e.svc.UploadAlbum(
				e.ctx, al.ID, UploadOptions{Replace: true, Title: "Feathers"}, recv,
			)
			Expect(err).NotTo(HaveOccurred())
			got := e.client.DownloadRecord.GetX(e.ctx, rec.ID)
			Expect(got.Title).To(Equal("Feathers"))
			Expect(got.ReplaceMode).To(Equal(downloadrecord.ReplaceModeAll))
		})

		Describe("with the tracks chosen", func() {
			var regret, intro uint32

			// choose hands over the staged files with a track for each path.
			choose := func(tracks map[string]uint32, names ...string) (*ent.DownloadRecord, string, error) {
				GinkgoHelper()
				recv, _, dir := stage(names...)
				rec, err := e.svc.UploadAlbum(
					e.ctx,
					al.ID,
					UploadOptions{},
					func(ctx context.Context, k upload.Kind) (*upload.Staged, error) {
						s, err := recv(ctx, k)
						s.Tracks = tracks
						return s, err
					},
				)
				return rec, dir, err
			}

			BeforeEach(func() {
				seedAlbum()
				for _, t := range al.QueryTracks().AllX(e.ctx) {
					if t.Title == "Regret" {
						regret = t.ID
					} else {
						intro = t.ID
					}
				}
			})

			It("keeps them on the record by the staged path", func() {
				rec, dir, err := choose(
					map[string]uint32{"CD1/x.flac": intro, "y.flac": regret},
					"CD1/x.flac", "y.flac", "album.cue",
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(e.client.DownloadRecord.GetX(e.ctx, rec.ID).TrackAssignments).
					To(Equal(map[string]uint32{
						filepath.Join(dir, "CD1", "x.flac"): intro,
						filepath.Join(dir, "y.flac"):        regret,
					}))
			})

			DescribeTable("refuses a choice that would lose or misplace a file",
				func(tracks func() map[string]uint32, reason string) {
					_, dir, err := choose(tracks(), "x.flac", "y.flac")
					Expect(err).To(MatchError(upload.ErrRejected))
					Expect(err).To(MatchError(ContainSubstring(reason)))
					Expect(dir).NotTo(BeADirectory())
					Expect(
						e.client.DownloadRecord.Query().CountX(e.ctx),
					).To(BeZero())
				},
				Entry("a file left out", func() map[string]uint32 {
					return map[string]uint32{"x.flac": regret}
				}, "no track is chosen for y.flac"),
				Entry("one track twice", func() map[string]uint32 {
					return map[string]uint32{"x.flac": regret, "y.flac": regret}
				}, "two files are on Regret"),
				Entry("another album's track", func() map[string]uint32 {
					return map[string]uint32{"x.flac": regret, "y.flac": 9999}
				}, "y.flac is not on this album"),
				Entry("a file that was not sent", func() map[string]uint32 {
					return map[string]uint32{
						"x.flac": regret, "y.flac": intro, "z.flac": 1,
					}
				}, "was not sent"),
			)
		})

		It("lets one of several simultaneous uploads through", func() {
			seedAlbum()
			results := make(chan error, 8)
			var wg sync.WaitGroup
			for range cap(results) {
				recv, _, _ := stage("01.flac")
				wg.Go(func() {
					_, err := e.svc.UploadAlbum(e.ctx, al.ID, UploadOptions{}, recv)
					results <- err
				})
			}
			wg.Wait()
			close(results)

			var ok, busy int
			for err := range results {
				switch {
				case err == nil:
					ok++
				case errors.Is(err, upload.ErrConflict):
					busy++
				}
			}
			Expect(ok).To(Equal(1))
			Expect(busy).To(Equal(cap(results) - 1))
			Expect(e.client.DownloadRecord.Query().CountX(e.ctx)).To(Equal(1))
		})

		It("leaves no record and the album untouched when the body fails", func() {
			seedAlbum()
			e.client.Album.UpdateOneID(al.ID).
				SetStatus(album.StatusWanted).
				ExecX(e.ctx)
			lost := errors.New("connection reset")

			_, err := e.svc.UploadAlbum(e.ctx, al.ID, UploadOptions{},
				func(context.Context, upload.Kind) (*upload.Staged, error) {
					return nil, lost
				})

			Expect(err).To(MatchError(lost))
			Expect(e.client.DownloadRecord.Query().CountX(e.ctx)).To(BeZero())
			Expect(
				e.client.Album.GetX(e.ctx, al.ID).Status,
			).To(Equal(album.StatusWanted))
		})

		It("maps a missing album to ErrAlbumNotFound", func() {
			recv, called, _ := stage("01.flac")
			_, err := e.svc.UploadAlbum(e.ctx, 999, UploadOptions{}, recv)
			Expect(err).To(MatchError(ErrAlbumNotFound))
			Expect(*called).To(BeFalse())
		})
	})

	Describe("UploadTrack", func() {
		var tr *ent.Track

		BeforeEach(func() {
			seedAlbum()
			tr = e.client.Track.Query().
				Where(track.HasAlbumWith(album.IDEQ(al.ID)), track.Position(1)).
				OnlyX(e.ctx)
		})

		It("pins the record to the track", func() {
			recv, _, _ := stage("anything.flac")
			rec, err := e.svc.UploadTrack(e.ctx, tr.ID, UploadOptions{}, recv)
			Expect(err).NotTo(HaveOccurred())
			got := e.client.DownloadRecord.GetX(e.ctx, rec.ID)
			Expect(got.QueryTrack().OnlyX(e.ctx).ID).To(Equal(tr.ID))
			Expect(got.QueryAlbum().OnlyX(e.ctx).ID).To(Equal(al.ID))
		})

		It("refuses a track holding a file without replace", func() {
			e.addFile(tr, "/music/x/01.flac", "lossless")
			recv, _, dir := stage("01.flac")
			_, err := e.svc.UploadTrack(e.ctx, tr.ID, UploadOptions{}, recv)
			Expect(err).To(MatchError(upload.ErrRejected))
			Expect(exists(dir, "01.flac")).To(BeFalse())
		})

		It("fills a file missing from disk without replace", func() {
			mf := e.addFile(tr, "/music/x/01.flac", "lossless")
			e.client.MediaFile.UpdateOneID(mf.ID).
				SetMissingSince(time.Now()).ExecX(e.ctx)
			recv, _, _ := stage("01.flac")
			_, err := e.svc.UploadTrack(e.ctx, tr.ID, UploadOptions{}, recv)
			Expect(err).NotTo(HaveOccurred())
		})

		It("takes a replacement when asked", func() {
			e.addFile(tr, "/music/x/01.flac", "lossless")
			recv, _, _ := stage("01.flac")
			_, err := e.svc.UploadTrack(
				e.ctx,
				tr.ID,
				UploadOptions{Replace: true},
				recv,
			)
			Expect(err).NotTo(HaveOccurred())
		})

		It("refuses two files", func() {
			recv, _, dir := stage("01.flac", "02.flac")
			_, err := e.svc.UploadTrack(e.ctx, tr.ID, UploadOptions{}, recv)
			Expect(err).To(MatchError(upload.ErrRejected))
			Expect(exists(dir, "01.flac")).To(BeFalse())
		})

		It("maps a missing track to ErrTrackNotFound", func() {
			recv, _, _ := stage("01.flac")
			_, err := e.svc.UploadTrack(e.ctx, 9999, UploadOptions{}, recv)
			Expect(err).To(MatchError(ErrTrackNotFound))
		})
	})

	Describe("UploadArtist", func() {
		var (
			artist *ent.Artist
			a, b   *ent.Album
		)

		BeforeEach(func() {
			date := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			var albums []*ent.Album
			artist, albums = e.seedArtist("Avatar",
				albumSeed{
					mbid: "rg-a", title: "Album A", date: &date,
					tracks: []string{"One"},
				},
				albumSeed{mbid: "rg-b", title: "Album B", monitored: true},
			)
			a, b = albums[0], albums[1]
		})

		It("links the matched albums and drops the other folders", func() {
			recv, _, dir := stage(
				"Album A (2001)/01.flac",
				"Album B/CD1/01.flac",
				"Bootleg/01.flac",
			)
			rec, skipped, err := e.svc.UploadArtist(
				e.ctx,
				artist.ID,
				UploadOptions{},
				recv,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(skipped).To(Equal([]string{"Bootleg"}))
			Expect(exists(dir, "Bootleg/01.flac")).To(BeFalse())
			Expect(exists(dir, "Album A (2001)/01.flac")).To(BeTrue())

			got := e.client.DownloadRecord.GetX(e.ctx, rec.ID)
			Expect(got.QueryArtist().OnlyX(e.ctx).ID).To(Equal(artist.ID))
			ids := got.QueryAlbums().IDsX(e.ctx)
			Expect(ids).To(ConsistOf(a.ID, b.ID))
			Expect(got.Uploaded).To(BeTrue())
		})

		It("matches folders under a wrapping discography folder", func() {
			recv, _, _ := stage("Discography/Album A/01.flac")
			rec, skipped, err := e.svc.UploadArtist(
				e.ctx,
				artist.ID,
				UploadOptions{},
				recv,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(skipped).To(BeEmpty())
			Expect(e.client.DownloadRecord.GetX(e.ctx, rec.ID).
				QueryAlbums().IDsX(e.ctx)).To(ConsistOf(a.ID))
		})

		It("rejects an upload matching nothing and removes the staging", func() {
			recv, _, dir := stage("Bootleg/01.flac")
			_, _, err := e.svc.UploadArtist(e.ctx, artist.ID, UploadOptions{}, recv)
			Expect(err).To(MatchError(upload.ErrRejected))
			_, statErr := os.Stat(dir)
			Expect(os.IsNotExist(statErr)).To(BeTrue())
			Expect(e.client.DownloadRecord.Query().CountX(e.ctx)).To(BeZero())
		})

		It("refuses only when an album it names has a download in flight", func() {
			_, err := e.store.CreateDownloadRecord(
				e.ctx,
				db.CreateDownloadRecordParams{
					Title:   "t",
					Status:  downloadrecord.StatusImporting,
					AlbumID: b.ID,
				},
			)
			Expect(err).NotTo(HaveOccurred())

			recv, _, _ := stage("Album A/01.flac")
			_, _, err = e.svc.UploadArtist(e.ctx, artist.ID, UploadOptions{}, recv)
			Expect(err).NotTo(HaveOccurred())

			recv, _, dir := stage("Album B/01.flac")
			_, _, err = e.svc.UploadArtist(e.ctx, artist.ID, UploadOptions{}, recv)
			Expect(err).To(MatchError(upload.ErrConflict))
			Expect(exists(dir, "Album B/01.flac")).To(BeFalse())
		})
	})

	Describe("previews", func() {
		It("reads an album's files like a release's", func() {
			seedAlbum()
			files := []download.ReleaseFile{
				{Path: "02 - Intro.flac", Size: 10},
				{Path: "cover.jpg", Size: 1},
			}
			release := indexer.SearchResult{Title: "x", Download: "https://i/dl"}
			e.dl.EXPECT().
				ReleaseFiles(mock.Anything, release).
				Return(files, nil).
				Once()

			want, err := e.svc.AlbumReleaseFiles(e.ctx, al.ID, release)
			Expect(err).NotTo(HaveOccurred())
			got, err := e.svc.AlbumUploadPreview(
				e.ctx,
				al.ID,
				torrentFiles(files),
				false,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Files).To(Equal(want.Files))
			Expect(got.Tracks).To(Equal(want.Tracks))
			Expect(got.Files[0].TrackID).NotTo(BeZero())
			Expect(want.Verdict).To(BeNil(), "names are no verdict on a torrent")
		})

		It("reads the tags before the name, as the import does", func() {
			seedAlbum()
			named := []PreviewFile{{Path: "rip-a.flac", Size: 1}}
			v, err := e.svc.AlbumUploadPreview(e.ctx, al.ID, named, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(v.Files[0].TrackID).To(BeZero())

			named[0].Tags = audiotags.Info{Title: "Intro", Track: 1, Disc: 1}
			v, err = e.svc.AlbumUploadPreview(e.ctx, al.ID, named, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(v.Files[0].TrackID).NotTo(BeZero())
			Expect(v.Tracks[0].InRelease).To(BeTrue())
		})

		It("reads the tags of a discography's files too", func() {
			artist, _ := e.seedArtist("Avatar",
				albumSeed{mbid: "rg-a", title: "Album A", tracks: []string{"One"}},
			)
			v, err := e.svc.ArtistUploadPreview(e.ctx, artist.ID, []PreviewFile{{
				Path: "Album A/rip-a.flac", Size: 1,
				Tags: audiotags.Info{Title: "One", Track: 1, Disc: 1},
			}}, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(v.Files[0].TrackID).NotTo(BeZero())
		})

		Describe("the verdict on an album", func() {
			tagged := func(path, title string, track uint16) PreviewFile {
				return PreviewFile{
					Path: path, Size: 1,
					Tags: audiotags.Info{Title: title, Track: track},
				}
			}
			verdict := func(replace bool, files ...PreviewFile) *UploadVerdict {
				GinkgoHelper()
				v, err := e.svc.AlbumUploadPreview(e.ctx, al.ID, files, replace)
				Expect(err).NotTo(HaveOccurred())
				return v.Verdict
			}
			BeforeEach(seedAlbum)

			It("imports files that agree with every track", func() {
				Expect(verdict(false,
					tagged("a.flac", "Regret", 1), tagged("b.flac", "Intro", 2),
				)).To(Equal(&UploadVerdict{Outcome: UploadImports}))
			})

			It("reviews a title that contradicts its track", func() {
				Expect(verdict(false,
					tagged("a.flac", "Regret", 1), tagged("b.flac", "Outro", 2),
				)).To(Equal(&UploadVerdict{
					Outcome: UploadReview,
					Reasons: []schema.HoldReason{{
						File: "b.flac", Check: "track",
						Expected: "Intro", Actual: "Outro",
					}},
				}))
			})

			It("offers a track for the files it doubts, and only those", func() {
				v, err := e.svc.AlbumUploadPreview(e.ctx, al.ID, []PreviewFile{
					tagged("a.flac", "Intro", 2), tagged("b.flac", "Regrett!", 0),
				}, false)
				Expect(err).NotTo(HaveOccurred())
				Expect(v.Files[0].SuggestedTrackID).To(BeZero())
				Expect(v.Files[1].TrackID).To(BeZero())
				Expect(v.Files[1].SuggestedTrackID).To(Equal(v.Tracks[0].ID))
			})

			It("reviews files it recognises none of, for a person to place", func() {
				v := verdict(false, tagged("a.flac", "Unknown", 0))
				Expect(v.Outcome).To(Equal(UploadReview))
				Expect(v.Reasons).To(ContainElement(schema.HoldReason{
					File: "a.flac", Check: "track", Actual: "Unknown",
				}))
			})

			It(
				"places the file the import places, whatever order they came in",
				func() {
					v := verdict(
						false,
						tagged(
							"b.flac",
							"Intro",
							2,
						),
						tagged("a copy.flac", "Regret", 1),
						tagged("a.flac", "Regret", 1),
					)
					Expect(v.Reasons).To(ConsistOf(schema.HoldReason{
						File: "a.flac", Check: "track",
						Expected: "Regret", Actual: "Regret",
					}))
				},
			)

			It("reviews an album the files would leave incomplete", func() {
				Expect(verdict(false, tagged("a.flac", "Regret", 1)).Reasons).
					To(ConsistOf(schema.HoldReason{
						Check: "missing", Expected: "2", Actual: "1",
					}))
			})

			It("reviews every import while always_ask is on", func() {
				configtest.Setup(map[string]any{
					"library": map[string]any{
						"probe": map[string]any{"always_ask": true},
					},
				})
				Expect(verdict(false,
					tagged("a.flac", "Regret", 1), tagged("b.flac", "Intro", 2),
				).Reasons).To(ConsistOf(schema.HoldReason{Check: "always_ask"}))
			})

			It("imports nothing over held tracks unless they are replaced", func() {
				tracks := al.QueryTracks().AllX(e.ctx)
				for _, t := range tracks {
					e.client.MediaFile.Create().SetTrack(t).
						SetPath(fmt.Sprintf("/m/%d.flac", t.ID)).SetSize(1).
						SaveX(e.ctx)
				}
				files := []PreviewFile{
					tagged("a.flac", "Regret", 1), tagged("b.flac", "Intro", 2),
				}
				Expect(verdict(false, files...).Outcome).To(Equal(UploadNothing))
				Expect(verdict(true, files...).Outcome).To(Equal(UploadImports))
			})

			It("imports nothing from a folder holding no audio", func() {
				Expect(
					verdict(false, PreviewFile{Path: "cover.jpg", Size: 1}).Outcome,
				).
					To(Equal(UploadNothing))
			})

			It("refuses a disc image, as the import does", func() {
				_, err := e.svc.AlbumUploadPreview(e.ctx, al.ID, []PreviewFile{
					{Path: "Life.flac", Size: 1}, {Path: "Life.cue", Size: 1},
				}, false)
				Expect(err).To(MatchError(upload.ErrRejected))
			})
		})

		It("reviews two folders of a discography naming one album", func() {
			artist, _ := e.seedArtist("Avatar",
				albumSeed{mbid: "rg-a", title: "Album A", tracks: []string{"One"}},
			)
			files := []PreviewFile{
				{Path: "Album A/01 - One.flac", Size: 1},
				{Path: "Bootleg/01 - One.flac", Size: 1},
			}
			v, err := e.svc.ArtistUploadPreview(e.ctx, artist.ID, files, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(v.Verdict).To(Equal(&UploadVerdict{Outcome: UploadImports}),
				"a folder naming no album is not sent, so it asks nothing")

			files[1].Path = "Copy/Album A/01 - One.flac"
			v, err = e.svc.ArtistUploadPreview(e.ctx, artist.ID, files, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(v.Verdict).To(Equal(&UploadVerdict{
				Outcome: UploadReview,
				Reasons: []schema.HoldReason{{
					File: "Copy/Album A", Check: "folder",
					Expected: "Album A", Actual: "Album A",
				}},
			}))
		})

		It("reads a discography against every album of the artist", func() {
			artist, albums := e.seedArtist("Avatar",
				albumSeed{mbid: "rg-a", title: "Album A", tracks: []string{"One"}},
				albumSeed{mbid: "rg-b", title: "Album B"},
			)
			v, err := e.svc.ArtistUploadPreview(
				e.ctx,
				artist.ID,
				[]PreviewFile{
					{Path: "Album A/01 - One.flac", Size: 1},
					{Path: "Album B/01.flac", Size: 1},
					{Path: "Bootleg/01.flac", Size: 1},
				}, false)
			Expect(err).NotTo(HaveOccurred())
			got := map[string]uint32{}
			for _, f := range v.Folders {
				got[f.Path] = f.AlbumID
			}
			Expect(got).To(Equal(map[string]uint32{
				"Album A": albums[0].ID,
				"Album B": albums[1].ID,
				"Bootleg": 0,
			}))
			Expect(v.Files[0].TrackID).NotTo(BeZero())
		})

		It("answers a busy album before anything is sent", func() {
			seedAlbum()
			_, err := e.store.CreateDownloadRecord(
				e.ctx,
				db.CreateDownloadRecordParams{
					Title: "t", Status: downloadrecord.StatusHeld, AlbumID: al.ID,
				},
			)
			Expect(err).NotTo(HaveOccurred())

			_, err = e.svc.AlbumUploadPreview(e.ctx, al.ID, []PreviewFile{
				{Path: "01.flac", Size: 1},
			}, false)
			Expect(err).To(MatchError(upload.ErrConflict))
		})

		It("refuses media of the wrong kind and passes a booklet", func() {
			seedAlbum()
			_, err := e.svc.AlbumUploadPreview(e.ctx, al.ID, []PreviewFile{
				{Path: "01.flac", Size: 1}, {Path: "Booklet.pdf", Size: 1},
			}, false)
			Expect(err).NotTo(HaveOccurred())

			_, err = e.svc.AlbumUploadPreview(e.ctx, al.ID, []PreviewFile{
				{Path: "01.flac", Size: 1}, {Path: "bonus.mkv", Size: 1},
			}, false)
			Expect(err).To(MatchError(upload.ErrRejected))
		})

		It("says when an album's tracks are not known yet", func() {
			seedAlbum()
			e.client.Album.UpdateOneID(al.ID).ClearMetadataFetchedAt().ExecX(e.ctx)

			v, err := e.svc.AlbumUploadPreview(e.ctx, al.ID, []PreviewFile{
				{Path: "01.flac", Size: 1},
			}, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(v.TracksPending).To(BeTrue())
		})

		It("answers a busy album only for a discography naming it", func() {
			artist, albums := e.seedArtist("Avatar",
				albumSeed{mbid: "rg-a", title: "Album A"},
				albumSeed{mbid: "rg-b", title: "Album B"},
			)
			_, err := e.store.CreateDownloadRecord(
				e.ctx,
				db.CreateDownloadRecordParams{
					Title:   "t",
					Status:  downloadrecord.StatusImporting,
					AlbumID: albums[1].ID,
				},
			)
			Expect(err).NotTo(HaveOccurred())

			_, err = e.svc.ArtistUploadPreview(
				e.ctx,
				artist.ID,
				[]PreviewFile{
					{Path: "Album A/01.flac", Size: 1},
				}, false)
			Expect(err).NotTo(HaveOccurred())
			_, err = e.svc.ArtistUploadPreview(
				e.ctx,
				artist.ID,
				[]PreviewFile{
					{Path: "Album B/01.flac", Size: 1},
				}, false)
			Expect(err).To(MatchError(upload.ErrConflict))
		})

		It("maps a missing artist to ErrArtistNotFound", func() {
			_, err := e.svc.ArtistUploadPreview(e.ctx, 999, nil, false)
			Expect(err).To(MatchError(ErrArtistNotFound))
		})
	})
})
