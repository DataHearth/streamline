package importer

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/db"
	mockdb "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/download"
	mockdl "github.com/datahearth/streamline/internal/download/mocks"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/audiotags"
	musicmocks "github.com/datahearth/streamline/internal/media/music/mocks"
	msmocks "github.com/datahearth/streamline/internal/mediaserver/mocks"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

const albumNaming = "{Artist}/{Album} ({Year})/{Disc}{Track:02} - {Title}.{ext}"

// albumTracks are the three tracks every album fixture holds.
var albumTracks = []struct {
	id       uint32
	position uint16
	title    string
}{
	{11, 1, "Smells Like Teen Spirit"},
	{12, 2, "In Bloom"},
	{13, 3, "Come as You Are"},
}

// seedTrackFile writes a tagged copy of a testdata fixture into dir, tagged as
// the given track so the importer can match it, with the fixture's album,
// album artist and date cleared: the album checks compare against those. name
// keeps the fixture's extension: TagLib picks the format from it.
func seedTrackFile(dir, name, fixture string, position uint16, title string) string {
	GinkgoHelper()
	data, err := os.ReadFile(
		filepath.Join("..", "library", "audiotags", "testdata", fixture),
	)
	Expect(err).NotTo(HaveOccurred())
	path := filepath.Join(dir, name)
	Expect(os.WriteFile(path, data, 0o600)).To(Succeed())
	Expect(audiotags.Write(path, audiotags.Tags{
		audiotags.KeyArtist:      {"Source Artist"},
		audiotags.KeyTitle:       {title},
		audiotags.KeyTrackNumber: {strconv.Itoa(int(position))},
		audiotags.KeyDiscNumber:  {"1"},
		audiotags.KeyAlbum:       nil,
		audiotags.KeyAlbumArtist: nil,
		audiotags.KeyDate:        nil,
	}, audiotags.Policy{})).To(Succeed())
	return path
}

func fixtureAlbum() *ent.Album {
	released := time.Date(1991, 9, 24, 0, 0, 0, 0, time.UTC)
	alb := &ent.Album{
		ID: 5, Title: "Nevermind", Mbid: "rg-5", ReleaseDate: &released,
	}
	alb.Edges.Artist = &ent.Artist{ID: 4, Name: "Nirvana", Mbid: "artist-4"}
	for _, t := range albumTracks {
		alb.Edges.Tracks = append(alb.Edges.Tracks, &ent.Track{
			ID: t.id, Title: t.title, Disc: 1, Position: t.position,
			Mbid: "rec-" + t.title,
		})
	}
	return alb
}

func fixtureAlbumRecord(savePath string, alb *ent.Album) *ent.DownloadRecord {
	r := &ent.DownloadRecord{
		ID:                 1,
		TorrentHash:        "hash",
		SavePath:           savePath,
		Status:             downloadrecord.StatusImporting,
		DownloadClientName: "qbit",
		ReplaceMode:        downloadrecord.ReplaceModeNone,
	}
	r.Edges.Album = alb
	return r
}

var _ = Describe("Worker album import", Label("unit", "importer"), func() {
	var (
		storeMk  *mockdb.MockStore
		msMk     *msmocks.MockRefresher
		dlMk     *mockdl.MockDownloader
		w        *Worker
		dlDir    string
		musicDir string
		logs     *bytes.Buffer
		alb      *ent.Album
		tagger   *recordingTagger
		// torrentFiles is what the client lists for the record's torrent;
		// empty leaves the import reading the whole save path.
		torrentFiles []download.TorrentFile
	)

	setup := func(mode string, keepSeeding bool, tags ...map[string]any) {
		lib := map[string]any{
			"music_path":           musicDir,
			"music_naming":         albumNaming,
			"import_mode":          mode,
			"import_max_attempts":  3,
			"keep_torrent_seeding": keepSeeding,
		}
		if len(tags) > 0 {
			lib["music_tags"] = tags[0]
		}
		configtest.Setup(map[string]any{"library": lib})
		tagger = &recordingTagger{}
		w = NewWorker(Deps{
			DB:          storeMk,
			Library:     library.NewImportService(),
			MediaServer: msMk,
			Download:    dlMk,
			Tagger:      tagger,
		})
	}

	destOf := func(position uint16, title, ext string) string {
		return filepath.Join(
			musicDir, "Nirvana", "Nevermind (1991)",
			fmt.Sprintf("%02d - %s.%s", position, title, ext),
		)
	}

	expectFind := func(rec *ent.DownloadRecord) {
		storeMk.EXPECT().
			FindImportingDownloadRecordByID(mock.Anything, rec.ID).
			Return(rec, nil).Once()
	}

	BeforeEach(func() {
		tmp := GinkgoT().TempDir()
		dlDir = filepath.Join(tmp, "dl")
		musicDir = filepath.Join(tmp, "music")
		Expect(os.MkdirAll(dlDir, 0o755)).To(Succeed())
		logs = &bytes.Buffer{}
		GinkgoWriter.TeeTo(logs)
		DeferCleanup(GinkgoWriter.ClearTeeWriters)

		storeMk = mockdb.NewMockStore(GinkgoT())
		msMk = msmocks.NewMockRefresher(GinkgoT())
		dlMk = mockdl.NewMockDownloader(GinkgoT())
		alb = fixtureAlbum()
		setup("copy", true)
		torrentFiles = nil
		dlMk.EXPECT().
			ListTorrentFiles(mock.Anything, "qbit", "hash").
			RunAndReturn(func(context.Context, string, string) ([]download.TorrentFile, error) {
				return torrentFiles, nil
			}).
			Maybe()
		storeMk.EXPECT().
			MarkRequestsAvailableByMBID(mock.Anything, "artist", "artist-4").
			Return(nil).Maybe()
		storeMk.EXPECT().
			MarkRequestsAvailableByMBID(mock.Anything, "album", mock.Anything).
			Return(nil).Maybe()
		storeMk.EXPECT().
			MarkTrackRequestsAvailable(mock.Anything, mock.Anything).
			Return(nil).Maybe()
	})

	Describe("uploaded records", func() {
		uploadedRecord := func(track *ent.Track) *ent.DownloadRecord {
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.DownloadClientName = ""
			rec.Uploaded = true
			rec.Edges.Track = track
			return rec
		}

		BeforeEach(func() {
			setup("move", true)
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).Once()
		})

		It("copies an album's tracks, then removes the staging folder", func() {
			staging := filepath.Join(dlDir, "staged")
			Expect(os.MkdirAll(staging, 0o755)).To(Succeed())
			a := seedTrackFile(
				staging,
				"a.mp3",
				"tagged.mp3",
				1,
				albumTracks[0].title,
			)
			rec := uploadedRecord(nil)
			rec.VerificationBypassed = true
			rec.SavePath = staging
			expectFind(rec)
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(destOf(1, albumTracks[0].title, "mp3")).To(BeAnExistingFile())
			Expect(a).NotTo(BeAnExistingFile())
			Expect(staging).NotTo(BeAnExistingFile())
		})

		It("does not hold a track upload tagged with another album", func() {
			staging := filepath.Join(dlDir, "staged")
			Expect(os.MkdirAll(staging, 0o755)).To(Succeed())
			path := seedTrackFile(
				staging,
				"x.flac",
				"tagged.flac",
				9,
				"Nothing Like It",
			)
			Expect(audiotags.Write(path, audiotags.Tags{
				audiotags.KeyAlbum: {"Greatest Hits"},
			}, audiotags.Policy{})).To(Succeed())
			rec := uploadedRecord(alb.Edges.Tracks[2])
			rec.SavePath = staging
			expectFind(rec)
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(destOf(3, albumTracks[2].title, "flac")).To(BeAnExistingFile())
		})

		It(
			"files an album upload on the tracks chosen for it, asking nothing",
			func() {
				staging := filepath.Join(dlDir, "staged")
				Expect(os.MkdirAll(staging, 0o755)).To(Succeed())
				// Its tags name the first track, and leave two of the three empty.
				path := seedTrackFile(
					staging, "x.flac", "tagged.flac", 1, albumTracks[0].title,
				)
				rec := uploadedRecord(nil)
				rec.SavePath = staging
				rec.TrackAssignments = map[string]uint32{path: albumTracks[1].id}
				expectFind(rec)
				storeMk.EXPECT().
					RecordAlbumImportSuccess(mock.Anything, mock.Anything).
					Return(nil).Once()

				Expect(w.runImport(context.Background(), 1)).To(Succeed())

				Expect(
					destOf(2, albumTracks[1].title, "flac"),
				).To(BeAnExistingFile())
			},
		)

		It("files an untagged track upload under its track", func() {
			staging := filepath.Join(dlDir, "staged")
			Expect(os.MkdirAll(staging, 0o755)).To(Succeed())
			seedTrackFile(staging, "x.flac", "tagged.flac", 9, "Nothing Like It")
			rec := uploadedRecord(alb.Edges.Tracks[2])
			rec.SavePath = staging
			expectFind(rec)
			var got db.RecordAlbumImportSuccessParams
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(got.Files).To(ConsistOf(HaveField("TrackID", uint32(13))))
			Expect(destOf(3, albumTracks[2].title, "flac")).To(BeAnExistingFile())
		})
	})

	It(
		"imports matched tracks, queues them for their tags and leaves the gap",
		func() {
			seedTrackFile(dlDir, "a.mp3", "tagged.mp3", 1, albumTracks[0].title)
			seedTrackFile(dlDir, "b.flac", "tagged.flac", 2, albumTracks[1].title)
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.VerificationBypassed = true

			expectFind(rec)
			var got db.RecordAlbumImportSuccessParams
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(got.RecordID).To(Equal(uint32(1)))
			Expect(got.AlbumID).To(Equal(uint32(5)))
			Expect(got.Files).To(ConsistOf(
				HaveField("TrackID", uint32(11)),
				HaveField("TrackID", uint32(12)),
			))
			for _, f := range got.Files {
				// No probe here: a flac reads as lossless off its extension, an
				// mp3 with no claim in the release title stays unknown.
				if f.Format == "flac" {
					Expect(f.Quality).To(Equal("lossless"))
				} else {
					Expect(f.Quality).To(BeEmpty())
				}
				Expect(f.Path).To(HaveSuffix("." + f.Format))
				Expect(f.Path).To(HavePrefix(musicDir))
				Expect(f.Size).To(BeNumerically(">", 0))
				Expect(f.TagsPending).To(BeTrue())
			}
			Expect(tagger.calls).To(Equal([]uint32{alb.ID}))
			first := got.Files[0]
			info, err := audiotags.Read(first.Path)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Title).To(Equal(albumTracks[0].title))
			Expect(info.Track).To(Equal(uint16(1)))
			Expect(logs.String()).To(ContainSubstring("tracks still missing"))
		},
	)

	It("resolves the album's cover once its files are recorded", func() {
		covers := musicmocks.NewMockCoverResolver(GinkgoT())
		w.covers = covers
		for i, t := range albumTracks {
			seedTrackFile(
				dlDir, string(rune('a'+i))+".mp3", "tagged.mp3", t.position, t.title,
			)
		}
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)
		storeMk.EXPECT().
			RecordAlbumImportSuccess(mock.Anything, mock.Anything).Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
			Return(nil).
			Once()
		covers.EXPECT().ResolveCoversInBackground(mock.Anything, uint32(5)).Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
	})

	It("leaves the cover alone when tagging already resolved it", func() {
		covers := musicmocks.NewMockCoverResolver(GinkgoT())
		w.covers = covers
		tagger.resolves = true
		for i, t := range albumTracks {
			seedTrackFile(
				dlDir, string(rune('a'+i))+".mp3", "tagged.mp3", t.position, t.title,
			)
		}
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)
		storeMk.EXPECT().
			RecordAlbumImportSuccess(mock.Anything, mock.Anything).Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
		Expect(tagger.calls).To(Equal([]uint32{alb.ID}))
		// The mock fails the spec on any ResolveCoversInBackground call.
	})

	It("imports a full album without reporting a gap", func() {
		for i, t := range albumTracks {
			seedTrackFile(
				dlDir, string(rune('a'+i))+".mp3", "tagged.mp3", t.position, t.title,
			)
		}
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)
		storeMk.EXPECT().
			RecordAlbumImportSuccess(mock.Anything, mock.MatchedBy(
				func(p db.RecordAlbumImportSuccessParams) bool { return len(p.Files) == 3 },
			)).Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
		Expect(logs.String()).NotTo(ContainSubstring("tracks still missing"))
	})

	It("matches untagged files by the number and title their names state", func() {
		data, err := os.ReadFile(
			filepath.Join("..", "library", "audiotags", "testdata", "untagged.mp3"),
		)
		Expect(err).NotTo(HaveOccurred())
		for _, t := range albumTracks {
			name := fmt.Sprintf("%d - %s.mp3", t.position, t.title)
			Expect(
				os.WriteFile(filepath.Join(dlDir, name), data, 0o600),
			).To(Succeed())
		}
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)
		var got db.RecordAlbumImportSuccessParams
		storeMk.EXPECT().
			RecordAlbumImportSuccess(mock.Anything, mock.Anything).
			Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
		Expect(got.Files).To(ConsistOf(
			HaveField("Path", destOf(1, albumTracks[0].title, "mp3")),
			HaveField("Path", destOf(2, albumTracks[1].title, "mp3")),
			HaveField("Path", destOf(3, albumTracks[2].title, "mp3")),
		))
	})

	It("holds the files that lost a track or matched none", func() {
		seedTrackFile(dlDir, "a.mp3", "tagged.mp3", 1, albumTracks[0].title)
		b := seedTrackFile(dlDir, "b.mp3", "tagged.mp3", 1, albumTracks[0].title)
		c := seedTrackFile(dlDir, "c.mp3", "tagged.mp3", 9, "Not On The Album")
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)
		var reasons []schema.HoldReason
		storeMk.EXPECT().
			HoldDownloadRecord(mock.Anything, rec.ID, mock.Anything).
			Run(func(_ context.Context, _ uint32, r []schema.HoldReason) { reasons = r }).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(MatchError(errHeld))

		Expect(reasons).To(ConsistOf(
			schema.HoldReason{
				File: b, Check: "track",
				Expected: albumTracks[0].title, Actual: albumTracks[0].title,
			},
			schema.HoldReason{File: c, Check: "track", Actual: "Not On The Album"},
			schema.HoldReason{Check: "missing", Expected: "3", Actual: "1"},
		))
	})

	Describe("files of another edition", func() {
		var hydrator *musicmocks.MockAlbumHydrator

		// Two of the album's three tracks: the shorter edition's.
		BeforeEach(func() {
			hydrator = musicmocks.NewMockAlbumHydrator(GinkgoT())
			w.albums = hydrator
			fetched := time.Now()
			alb.MetadataFetchedAt, alb.Genres = &fetched, []string{}
			alb.CreditsVersion = library.MusicCreditsVersion
			for _, t := range albumTracks[:2] {
				seedTrackFile(
					dlDir, t.title+".mp3", "tagged.mp3", t.position, t.title,
				)
			}
		})

		expectHold := func(rec *ent.DownloadRecord) {
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, rec.ID, []schema.HoldReason{
					{Check: "missing", Expected: "3", Actual: "2"},
				}).
				Return(nil).Once()
		}

		It("imports them once the album follows it", func() {
			rec := fixtureAlbumRecord(dlDir, alb)
			expectFind(rec)
			shorter := fixtureAlbum()
			shorter.Edges.Tracks = shorter.Edges.Tracks[:2]
			hydrator.EXPECT().
				FollowFittingEdition(mock.Anything, alb.ID, mock.Anything).
				RunAndReturn(func(
					_ context.Context, _ uint32,
					fits func([]metadata.EditionTrack) bool,
				) (bool, error) {
					tracks := make([]metadata.EditionTrack, 0, len(albumTracks))
					for _, t := range albumTracks {
						tracks = append(tracks, metadata.EditionTrack{
							Disc: 1, Position: t.position, Title: t.title,
						})
					}
					Expect(fits(tracks)).To(BeFalse())
					return fits(tracks[:2]), nil
				}).Once()
			storeMk.EXPECT().FindAlbumByID(mock.Anything, alb.ID).
				Return(shorter, nil).Once()
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.MatchedBy(
					func(p db.RecordAlbumImportSuccessParams) bool {
						return len(p.Files) == 2
					},
				)).Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())
		})

		DescribeTable("holds them",
			func(err error) {
				rec := fixtureAlbumRecord(dlDir, alb)
				expectFind(rec)
				hydrator.EXPECT().
					FollowFittingEdition(mock.Anything, alb.ID, mock.Anything).
					Return(false, err).Once()
				expectHold(rec)

				Expect(w.runImport(context.Background(), 1)).To(MatchError(errHeld))
			},
			Entry("when no edition fits", nil),
			Entry("when MusicBrainz does not answer", metadata.ErrUnavailable),
		)

		It("does not look for one for an upload", func() {
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.Uploaded = true
			expectFind(rec)
			expectHold(rec)

			Expect(w.runImport(context.Background(), 1)).To(MatchError(errHeld))
		})
	})

	It("holds a clean album when always_ask is on", func() {
		configtest.Setup(map[string]any{"library": map[string]any{
			"music_path":   musicDir,
			"music_naming": albumNaming,
			"import_mode":  "copy",
			"probe":        map[string]any{"always_ask": true},
		}})
		for i, t := range albumTracks {
			seedTrackFile(
				dlDir, string(rune('a'+i))+".mp3", "tagged.mp3", t.position, t.title,
			)
		}
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)
		storeMk.EXPECT().
			HoldDownloadRecord(mock.Anything, rec.ID, []schema.HoldReason{{
				File: dlDir, Check: "always_ask", Expected: "manual approval",
			}}).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(MatchError(errHeld))
		Expect(destOf(1, albumTracks[0].title, "mp3")).NotTo(BeAnExistingFile())
	})

	It("lets the first file claim a track once someone waved the hold", func() {
		seedTrackFile(dlDir, "a.mp3", "tagged.mp3", 1, albumTracks[0].title)
		seedTrackFile(dlDir, "b.mp3", "tagged.mp3", 1, albumTracks[0].title)
		seedTrackFile(dlDir, "c.mp3", "tagged.mp3", 9, "Not On The Album")
		rec := fixtureAlbumRecord(dlDir, alb)
		rec.VerificationBypassed = true
		expectFind(rec)
		storeMk.EXPECT().
			RecordAlbumImportSuccess(mock.Anything, mock.MatchedBy(
				func(p db.RecordAlbumImportSuccessParams) bool { return len(p.Files) == 1 },
			)).Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
	})

	Describe("seeding safety", func() {
		sum := func(p string) []byte {
			GinkgoHelper()
			b, err := os.ReadFile(p)
			Expect(err).NotTo(HaveOccurred())
			return b
		}

		It(
			"keeps a hardlink under seeding: defer, for the job to tag once the torrent is gone",
			func() {
				setup("hardlink", true)
				src := seedTrackFile(
					dlDir,
					"a.mp3",
					"tagged.mp3",
					1,
					albumTracks[0].title,
				)
				rec := fixtureAlbumRecord(dlDir, alb)
				rec.VerificationBypassed = true
				expectFind(rec)
				var got db.RecordAlbumImportSuccessParams
				storeMk.EXPECT().
					RecordAlbumImportSuccess(mock.Anything, mock.Anything).
					Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
					Return(nil).Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
					Return(nil).
					Once()

				Expect(w.runImport(context.Background(), 1)).To(Succeed())

				srcInfo, err := os.Stat(src)
				Expect(err).NotTo(HaveOccurred())
				dstInfo, err := os.Stat(got.Files[0].Path)
				Expect(err).NotTo(HaveOccurred())
				Expect(os.SameFile(srcInfo, dstInfo)).To(BeTrue())
				Expect(got.Files[0].TagsPending).To(BeTrue())
			},
		)

		It(
			"copies instead of hardlinking under seeding: copy, so the tags land at once",
			func() {
				setup(
					"hardlink",
					true,
					map[string]any{"mode": "import", "seeding": "copy"},
				)
				src := seedTrackFile(
					dlDir,
					"a.mp3",
					"tagged.mp3",
					1,
					albumTracks[0].title,
				)
				before := sum(src)
				rec := fixtureAlbumRecord(dlDir, alb)
				rec.VerificationBypassed = true
				expectFind(rec)
				var got db.RecordAlbumImportSuccessParams
				storeMk.EXPECT().
					RecordAlbumImportSuccess(mock.Anything, mock.Anything).
					Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
					Return(nil).Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
					Return(nil).
					Once()

				Expect(w.runImport(context.Background(), 1)).To(Succeed())

				Expect(sum(src)).To(Equal(before))
				srcInfo, err := os.Stat(src)
				Expect(err).NotTo(HaveOccurred())
				dstInfo, err := os.Stat(got.Files[0].Path)
				Expect(err).NotTo(HaveOccurred())
				Expect(os.SameFile(srcInfo, dstInfo)).To(BeFalse())
			},
		)

		It("copies instead of moving while the torrent keeps seeding", func() {
			setup("move", true)
			src := seedTrackFile(
				dlDir,
				"a.mp3",
				"tagged.mp3",
				1,
				albumTracks[0].title,
			)
			before := sum(src)
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.VerificationBypassed = true
			expectFind(rec)
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(sum(src)).To(Equal(before))
		})

		It("keeps move when the torrent is not seeded", func() {
			setup("move", false)
			src := seedTrackFile(
				dlDir,
				"a.mp3",
				"tagged.mp3",
				1,
				albumTracks[0].title,
			)
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.VerificationBypassed = true
			expectFind(rec)
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()
			dlMk.EXPECT().RemoveTorrent(mock.Anything, "qbit", "hash", true).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(src).NotTo(BeAnExistingFile())
		})
	})

	It(
		"queues every file for the tag writer and tags the album before the media servers hear of it",
		func() {
			seedTrackFile(dlDir, "a.opus", "tagged.opus", 1, albumTracks[0].title)
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.VerificationBypassed = true
			expectFind(rec)
			var got db.RecordAlbumImportSuccessParams
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
				Return(nil).Once()
			refreshed := false
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Run(func(context.Context, string, string, ...string) { refreshed = true }).
				Return(nil).
				Once()
			tagger.onCall = func() { Expect(refreshed).To(BeFalse()) }

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(got.Files).To(HaveLen(1))
			Expect(
				got.Files[0].Path,
			).To(Equal(destOf(1, albumTracks[0].title, "opus")))
			Expect(got.Files[0].TagsPending).To(BeTrue())
			Expect(tagger.calls).To(Equal([]uint32{alb.ID}))
		},
	)

	It("neither queues nor tags with tags off", func() {
		setup("copy", true, map[string]any{"mode": "off"})
		seedTrackFile(dlDir, "a.mp3", "tagged.mp3", 1, albumTracks[0].title)
		rec := fixtureAlbumRecord(dlDir, alb)
		rec.VerificationBypassed = true
		expectFind(rec)
		var got db.RecordAlbumImportSuccessParams
		storeMk.EXPECT().
			RecordAlbumImportSuccess(mock.Anything, mock.Anything).
			Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())

		Expect(got.Files[0].TagsPending).To(BeFalse())
		Expect(tagger.calls).To(BeEmpty())
	})

	Describe("an existing library file", func() {
		var existing string

		BeforeEach(func() {
			existing = destOf(1, albumTracks[0].title, "mp3")
			Expect(os.MkdirAll(filepath.Dir(existing), 0o755)).To(Succeed())
			Expect(os.WriteFile(existing, []byte("old"), 0o600)).To(Succeed())
			seedTrackFile(dlDir, "a.mp3", "tagged.mp3", 1, albumTracks[0].title)
		})

		It("is refused when the destination holds an untracked file", func() {
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.VerificationBypassed = true
			expectFind(rec)

			err := w.runImport(context.Background(), 1)

			Expect(err).To(MatchError(library.ErrDestExists))
			Expect(classify(err)).To(Equal(terminal))
			Expect(os.ReadFile(existing)).To(Equal([]byte("old")))
		})

		It("is refused when the track already holds a file", func() {
			alb.Edges.Tracks[0].Edges.MediaFiles = []*ent.MediaFile{
				{ID: 77, Path: existing},
			}
			rec := fixtureAlbumRecord(dlDir, alb)
			expectFind(rec)

			err := w.runImport(context.Background(), 1)

			Expect(err).To(MatchError(library.ErrDestExists))
			Expect(os.ReadFile(existing)).To(Equal([]byte("old")))
		})

		DescribeTable(
			"is set aside, replaced and its row deleted when it is replaced",
			func(replace func(rec *ent.DownloadRecord)) {
				alb.Edges.Tracks[0].Edges.MediaFiles = []*ent.MediaFile{
					{ID: 77, Path: existing},
				}
				rec := fixtureAlbumRecord(dlDir, alb)
				rec.VerificationBypassed = true
				replace(rec)
				expectFind(rec)
				storeMk.EXPECT().
					DeleteMediaFile(mock.Anything, uint32(77)).
					Return(nil).
					Once()
				storeMk.EXPECT().
					RecordAlbumImportSuccess(mock.Anything, mock.Anything).
					Return(nil).Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
					Return(nil).
					Once()

				Expect(w.runImport(context.Background(), 1)).To(Succeed())

				data, err := os.ReadFile(existing)
				Expect(err).NotTo(HaveOccurred())
				Expect(data).NotTo(Equal([]byte("old")))
				Expect(existing + replacedSuffix).NotTo(BeAnExistingFile())
			},
			Entry("by the record", func(rec *ent.DownloadRecord) {
				rec.ReplaceMode = downloadrecord.ReplaceModeAll
			}),
			Entry("by a person, for that track", func(rec *ent.DownloadRecord) {
				id := alb.Edges.Tracks[0].ID
				rec.TrackAssignments = map[string]uint32{
					filepath.Join(dlDir, "a.mp3"): id,
				}
				rec.TrackReplacements = []uint32{id}
			}),
		)

		It("does not stop a missing track being filled without replace", func() {
			since := time.Now()
			gone := existing + ".gone"
			alb.Edges.Tracks[0].Edges.MediaFiles = []*ent.MediaFile{
				{ID: 77, Path: gone, MissingSince: &since},
			}
			Expect(os.Remove(existing)).To(Succeed())
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.VerificationBypassed = true
			expectFind(rec)
			storeMk.EXPECT().
				DeleteMediaFile(mock.Anything, uint32(77)).
				Return(nil).
				Once()
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())
			Expect(existing).To(BeAnExistingFile())
		})

		It("stays in place when it cannot be set aside", func() {
			alb.Edges.Tracks[0].Edges.MediaFiles = []*ent.MediaFile{
				{ID: 77, Path: existing},
			}
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.VerificationBypassed = true
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			// A directory in the way of the aside target makes the rename fail.
			Expect(os.MkdirAll(existing+replacedSuffix, 0o755)).To(Succeed())
			Expect(os.WriteFile(
				filepath.Join(existing+replacedSuffix, "x"), []byte("x"), 0o600,
			)).To(Succeed())
			expectFind(rec)

			Expect(w.runImport(context.Background(), 1)).NotTo(Succeed())
			Expect(os.ReadFile(existing)).To(Equal([]byte("old")))
		})
	})

	It("holds a release no file of which matches a track", func() {
		seedTrackFile(dlDir, "a.mp3", "tagged.mp3", 9, "Nope")
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)
		storeMk.EXPECT().
			HoldDownloadRecord(mock.Anything, rec.ID, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(MatchError(errHeld))
	})

	It("fails terminally when a waved release matches no track", func() {
		seedTrackFile(dlDir, "a.mp3", "tagged.mp3", 9, "Nope")
		Expect(os.WriteFile(filepath.Join(dlDir, "cover.jpg"), []byte("x"), 0o600)).
			To(Succeed())
		rec := fixtureAlbumRecord(dlDir, alb)
		rec.VerificationBypassed = true
		expectFind(rec)

		err := w.runImport(context.Background(), 1)

		Expect(err).To(MatchError(ErrNoAlbumTracks))
		Expect(classify(err)).To(Equal(terminal))
	})

	It("refuses a single-file CD image with a cue sheet beside it", func() {
		seedTrackFile(
			dlDir,
			"Nirvana - Nevermind.flac",
			"tagged.flac",
			1,
			albumTracks[0].title,
		)
		Expect(
			os.WriteFile(
				filepath.Join(dlDir, "Nirvana - Nevermind.CUE"),
				[]byte("x"),
				0o600,
			),
		).
			To(Succeed())
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)

		err := w.runImport(context.Background(), 1)

		Expect(err).To(MatchError(ErrCueImage))
		Expect(classify(err)).To(Equal(terminal))
	})

	Context("when another download shares the torrent's folder", func() {
		// Two torrents named alike share <download_path>/<name>: the Omens LP
		// held on ten tracks of Resolution that sat beside it.
		var foreign string

		BeforeEach(func() {
			Expect(os.MkdirAll(filepath.Join(dlDir, "own"), 0o755)).To(Succeed())
			Expect(os.MkdirAll(filepath.Join(dlDir, "other"), 0o755)).To(Succeed())
			foreign = seedTrackFile(
				filepath.Join(dlDir, "other"), "02.flac", "tagged.flac",
				2, albumTracks[1].title,
			)
		})

		DescribeTable("imports only the torrent's own files",
			func(prefix string) {
				seedTrackFile(
					filepath.Join(dlDir, "own"), "01.mp3", "tagged.mp3",
					1, albumTracks[0].title,
				)
				torrentFiles = []download.TorrentFile{{Path: prefix + "own/01.mp3"}}
				rec := fixtureAlbumRecord(dlDir, alb)
				rec.VerificationBypassed = true
				expectFind(rec)
				var got db.RecordAlbumImportSuccessParams
				storeMk.EXPECT().
					RecordAlbumImportSuccess(mock.Anything, mock.Anything).
					Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
					Return(nil).Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
					Return(nil).
					Once()

				Expect(w.runImport(context.Background(), 1)).To(Succeed())

				Expect(got.Files).To(ConsistOf(HaveField("TrackID", uint32(11))))
				Expect(foreign).To(BeAnExistingFile())
			},
			// The builtin engine lists a path inside the torrent's folder,
			// the external clients lead with the folder's own name.
			Entry("as the builtin engine lists it", ""),
			Entry("as qBittorrent lists it", "dl/"),
		)

		It("still refuses the torrent's own single-file CUE image", func() {
			seedTrackFile(
				filepath.Join(dlDir, "own"), "Nirvana - Nevermind.flac",
				"tagged.flac", 1, albumTracks[0].title,
			)
			Expect(os.WriteFile(
				filepath.Join(dlDir, "own", "Nirvana - Nevermind.cue"),
				[]byte("x"), 0o600,
			)).To(Succeed())
			torrentFiles = []download.TorrentFile{
				{Path: "own/Nirvana - Nevermind.flac"},
				{Path: "own/Nirvana - Nevermind.cue"},
			}
			rec := fixtureAlbumRecord(dlDir, alb)
			expectFind(rec)

			Expect(w.runImport(context.Background(), 1)).To(MatchError(ErrCueImage))
		})

		It(
			"reads a cue sheet the torrent does not list when no selection applies",
			func() {
				seedTrackFile(
					filepath.Join(dlDir, "own"), "Nirvana - Nevermind.flac",
					"tagged.flac", 1, albumTracks[0].title,
				)
				Expect(os.WriteFile(
					filepath.Join(dlDir, "own", "Nirvana - Nevermind.cue"),
					[]byte("x"), 0o600,
				)).To(Succeed())
				torrentFiles = []download.TorrentFile{
					{Path: "own/Nirvana - Nevermind.flac"},
				}
				rec := fixtureAlbumRecord(dlDir, alb)
				expectFind(rec)

				Expect(
					w.runImport(context.Background(), 1),
				).To(MatchError(ErrCueImage))
			},
		)
	})

	Context("when a selective download fetched one track", func() {
		const (
			first  = "01 - Smells Like Teen Spirit.flac"
			second = "02 - In Bloom.flac"
			third  = "03 - Come as You Are.flac"
			sheet  = "Nevermind.cue"
			ripLog = "Nevermind.log"
		)

		BeforeEach(func() {
			alb.Monitored = true
			for _, t := range alb.Edges.Tracks {
				t.Monitored = t.ID == 12
			}
			torrentFiles = []download.TorrentFile{
				{Index: 0, Path: first},
				{Index: 1, Path: second, Wanted: true},
				{Index: 2, Path: third},
				{Index: 3, Path: sheet},
				{Index: 4, Path: ripLog},
			}
			seedTrackFile(dlDir, second, "tagged.flac", 2, albumTracks[1].title)
		})

		writeStub := func(name string) string {
			GinkgoHelper()
			p := filepath.Join(dlDir, name)
			Expect(os.WriteFile(p, []byte("abc"), 0o600)).To(Succeed())
			return p
		}

		appliedRecord := func() *ent.DownloadRecord {
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.SelectionState = downloadrecord.SelectionStateApplied
			rec.SelectedFiles = []int{1}
			return rec
		}

		expectImport := func() *db.RecordAlbumImportSuccessParams {
			var got db.RecordAlbumImportSuccessParams
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()
			return &got
		}

		It("imports only the selected file", func() {
			const stray = "09 - Not On The Album.flac"
			torrentFiles = append(torrentFiles, download.TorrentFile{
				Index: 5, Path: stray,
			})
			stub := writeStub(first)
			// The head of the next track, written on the piece it shares
			// with the wanted one, carries its tags.
			head := seedTrackFile(
				dlDir,
				third,
				"tagged.flac",
				3,
				albumTracks[2].title,
			)
			// No track claims this one: placed, it would hold the record.
			seedTrackFile(dlDir, stray, "tagged.flac", 9, "Not On The Album")
			writeStub(sheet)
			writeStub(ripLog)
			rec := appliedRecord()
			expectFind(rec)
			got := expectImport()
			var held []schema.HoldReason
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, rec.ID, mock.Anything).
				Run(func(_ context.Context, _ uint32, r []schema.HoldReason) { held = r }).
				Return(nil).
				Maybe()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(held).To(BeEmpty())
			Expect(got.Files).To(ConsistOf(HaveField("TrackID", uint32(12))))
			Expect(logs.String()).NotTo(ContainSubstring(first))
			Expect(logs.String()).NotTo(ContainSubstring(third))
			Expect(destOf(1, albumTracks[0].title, "flac")).NotTo(BeAnExistingFile())
			Expect(destOf(3, albumTracks[2].title, "flac")).NotTo(BeAnExistingFile())
			Expect(stub).To(BeAnExistingFile())
			Expect(head).To(BeAnExistingFile())
		})

		It("does not read an unselected cue sheet as a disc image", func() {
			writeStub(sheet)
			writeStub(ripLog)
			expectFind(appliedRecord())
			got := expectImport()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(got.Files).To(ConsistOf(HaveField("TrackID", uint32(12))))
		})

		It("keeps every listed file when the selection is not applied", func() {
			alb.Monitored = false
			seedTrackFile(dlDir, first, "tagged.flac", 1, albumTracks[0].title)
			seedTrackFile(dlDir, third, "tagged.flac", 3, albumTracks[2].title)
			for i := range torrentFiles {
				torrentFiles[i].Wanted = false
			}
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.SelectionState = downloadrecord.SelectionStateSkipped
			expectFind(rec)
			got := expectImport()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(got.Files).To(ConsistOf(
				HaveField("TrackID", uint32(11)),
				HaveField("TrackID", uint32(12)),
				HaveField("TrackID", uint32(13)),
			))
		})
	})

	Describe("unmonitored tracks", func() {
		// monitorAlbum monitors the album and every track but the cut ones.
		monitorAlbum := func(cut ...uint32) {
			alb.Monitored = true
			for _, t := range alb.Edges.Tracks {
				t.Monitored = !slices.Contains(cut, t.ID)
			}
		}
		seedAll := func() []string {
			paths := make([]string, 0, len(albumTracks))
			for i, t := range albumTracks {
				paths = append(paths, seedTrackFile(
					dlDir,
					string(rune('a'+i))+".mp3",
					"tagged.mp3",
					t.position,
					t.title,
				))
			}
			return paths
		}
		expectImport := func() *db.RecordAlbumImportSuccessParams {
			var got db.RecordAlbumImportSuccessParams
			storeMk.EXPECT().
				RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()
			return &got
		}

		It("leaves a cut track's file out and holds nothing for its gap", func() {
			monitorAlbum(13)
			seedAll()
			rec := fixtureAlbumRecord(dlDir, alb)
			expectFind(rec)
			got := expectImport()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(got.Files).To(ConsistOf(
				HaveField("TrackID", uint32(11)),
				HaveField("TrackID", uint32(12)),
			))
			Expect(destOf(3, albumTracks[2].title, "mp3")).NotTo(BeAnExistingFile())
			Expect(logs.String()).NotTo(ContainSubstring("tracks still missing"))
		})

		It("keeps a cut track's file under replace mode all", func() {
			monitorAlbum(11)
			existing := destOf(1, albumTracks[0].title, "mp3")
			Expect(os.MkdirAll(filepath.Dir(existing), 0o755)).To(Succeed())
			Expect(os.WriteFile(existing, []byte("old"), 0o600)).To(Succeed())
			alb.Edges.Tracks[0].Edges.MediaFiles = []*ent.MediaFile{
				{ID: 77, Path: existing},
			}
			seedAll()
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			expectFind(rec)
			got := expectImport()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(got.Files).To(ConsistOf(
				HaveField("TrackID", uint32(12)),
				HaveField("TrackID", uint32(13)),
			))
			Expect(os.ReadFile(existing)).To(Equal([]byte("old")))
		})

		It("imports every track of an unmonitored album", func() {
			for _, t := range alb.Edges.Tracks {
				t.Monitored = t.ID == 12
			}
			seedAll()
			rec := fixtureAlbumRecord(dlDir, alb)
			expectFind(rec)
			got := expectImport()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())

			Expect(got.Files).To(HaveLen(3))
		})

		It("fails terminally when the release holds only cut tracks", func() {
			monitorAlbum(11, 12)
			seedTrackFile(dlDir, "a.mp3", "tagged.mp3", 1, albumTracks[0].title)
			seedTrackFile(dlDir, "b.mp3", "tagged.mp3", 2, albumTracks[1].title)
			rec := fixtureAlbumRecord(dlDir, alb)
			expectFind(rec)

			err := w.runImport(context.Background(), 1)

			Expect(err).To(MatchError(ErrNoAlbumTracks))
			Expect(classify(err)).To(Equal(terminal))
		})

		Describe("placed by hand", func() {
			BeforeEach(func() {
				monitorAlbum(13)
			})

			It("imports an album upload's cut track", func() {
				seedAll()
				rec := fixtureAlbumRecord(dlDir, alb)
				rec.DownloadClientName = ""
				rec.Uploaded = true
				rec.VerificationBypassed = true
				expectFind(rec)
				got := expectImport()

				Expect(w.runImport(context.Background(), 1)).To(Succeed())

				Expect(got.Files).To(HaveLen(3))
			})

			It("imports a track upload onto a cut track", func() {
				seedTrackFile(dlDir, "c.mp3", "tagged.mp3", 3, albumTracks[2].title)
				rec := fixtureAlbumRecord(dlDir, alb)
				rec.DownloadClientName = ""
				rec.Uploaded = true
				rec.Edges.Track = alb.Edges.Tracks[2]
				expectFind(rec)
				got := expectImport()

				Expect(w.runImport(context.Background(), 1)).To(Succeed())

				Expect(got.Files).To(ConsistOf(HaveField("TrackID", uint32(13))))
			})

			It("imports a file someone placed on a cut track", func() {
				paths := seedAll()
				rec := fixtureAlbumRecord(dlDir, alb)
				rec.VerificationBypassed = true
				rec.TrackAssignments = map[string]uint32{
					paths[0]: 11, paths[1]: 12, paths[2]: 13,
				}
				expectFind(rec)
				got := expectImport()

				Expect(w.runImport(context.Background(), 1)).To(Succeed())

				Expect(got.Files).To(HaveLen(3))
			})
		})
	})

	It("hands the album to the failure write on a terminal outcome", func() {
		rec := fixtureAlbumRecord(dlDir, alb)
		expectFind(rec)
		storeMk.EXPECT().
			RecordImportFailure(mock.Anything, mock.MatchedBy(
				func(p db.RecordImportFailureParams) bool {
					return p.RecordID == 1 && p.AlbumID == 5 && p.Terminal &&
						p.Reason != ""
				},
			)).Return(nil).Once()

		w.handleOutcome(context.Background(), 1, ErrNoAlbumTracks)
	})
})

// recordingTagger stands in for the music service's tag writer: the importer
// owes it a call per album, before the media servers are told.
type recordingTagger struct {
	calls  []uint32
	onCall func()
	// resolves is what TagAlbum reports about the cover.
	resolves bool
}

func (r *recordingTagger) TagAlbum(_ context.Context, albumID uint32) (bool, error) {
	r.calls = append(r.calls, albumID)
	if r.onCall != nil {
		r.onCall()
	}
	return r.resolves, nil
}
