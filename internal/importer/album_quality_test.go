package importer

import (
	"context"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	mockdb "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/ffmpeg"
	mockffmpeg "github.com/datahearth/streamline/internal/ffmpeg/mocks"
	"github.com/datahearth/streamline/internal/library"
	musicmocks "github.com/datahearth/streamline/internal/media/music/mocks"
	msmocks "github.com/datahearth/streamline/internal/mediaserver/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe(
	"Worker album tier verification",
	Label("unit", "importer"),
	func() {
		var (
			storeMk  *mockdb.MockStore
			msMk     *msmocks.MockRefresher
			prober   *mockffmpeg.MockProber
			w        *Worker
			dlDir    string
			musicDir string
			alb      *ent.Album
		)

		BeforeEach(func() {
			tmp := GinkgoT().TempDir()
			dlDir = filepath.Join(tmp, "dl")
			musicDir = filepath.Join(tmp, "music")
			Expect(os.MkdirAll(dlDir, 0o755)).To(Succeed())
			configtest.Setup(map[string]any{
				"library": map[string]any{
					"music_path":          musicDir,
					"music_naming":        albumNaming,
					"import_mode":         "copy",
					"import_max_attempts": 3,
				},
				"music_quality_profiles": []map[string]any{{
					"name": "hifi", "tiers": []string{"hires", "lossless"},
					"preferred": "lossless",
				}},
				"music_quality_default_profile": "hifi",
			})
			storeMk = mockdb.NewMockStore(GinkgoT())
			msMk = msmocks.NewMockRefresher(GinkgoT())
			prober = mockffmpeg.NewMockProber(GinkgoT())
			w = NewWorker(Deps{
				DB: storeMk, Library: library.NewImportService(),
				MediaServer: msMk, Prober: prober,
			})
			alb = fixtureAlbum()
			prober.EXPECT().Available().Return(true).Maybe()
			prober.EXPECT().FFmpegPath().Return("/bin/ffmpeg").Maybe()
		})

		It(
			"parks the record held, moving nothing, when a measured tier is not ticked",
			func() {
				alb.Edges.Tracks = alb.Edges.Tracks[:1]
				seedTrackFile(
					dlDir,
					"a.flac",
					"tagged.flac",
					1,
					albumTracks[0].title,
				)
				rec := fixtureAlbumRecord(dlDir, alb)
				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, rec.ID).
					Return(rec, nil).
					Once()
				prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
					Return(&ffmpeg.AudioInfo{Codec: "mp3", BitrateKbps: 128, DurationSec: 200}, nil).
					Once()
				var reasons []schema.HoldReason
				storeMk.EXPECT().
					HoldDownloadRecord(mock.Anything, rec.ID, mock.Anything).
					Run(func(_ context.Context, _ uint32, r []schema.HoldReason) { reasons = r }).
					Return(nil).
					Once()

				Expect(
					w.runImport(context.Background(), rec.ID),
				).To(MatchError(errHeld))

				Expect(reasons).To(HaveLen(1))
				Expect(reasons[0].Check).To(Equal("tier"))
				Expect(reasons[0].Expected).To(Equal("hires/lossless"))
				Expect(reasons[0].Actual).To(Equal("low"))
				Expect(musicDir).NotTo(BeADirectory())
			},
		)

		It("keeps the album's edition when a measured tier is not ticked", func() {
			// The mock fails the test on any FollowFittingEdition call.
			w.albums = musicmocks.NewMockAlbumHydrator(GinkgoT())
			fetched := time.Now()
			alb.MetadataFetchedAt, alb.Genres = &fetched, []string{}
			alb.CreditsVersion = library.MusicCreditsVersion
			seedTrackFile(dlDir, "a.flac", "tagged.flac", 1, albumTracks[0].title)
			rec := fixtureAlbumRecord(dlDir, alb)
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, rec.ID).
				Return(rec, nil).Once()
			prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
				Return(&ffmpeg.AudioInfo{Codec: "mp3", BitrateKbps: 128}, nil).Once()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, rec.ID, mock.MatchedBy(
					func(rs []schema.HoldReason) bool {
						return len(rs) == 2 && rs[0].Check == "missing" &&
							rs[1].Check == "tier"
					},
				)).Return(nil).Once()

			Expect(w.runImport(context.Background(), rec.ID)).To(MatchError(errHeld))
		})

		It(
			"parks the record held when a file's title contradicts its track",
			func() {
				for i, title := range []string{
					albumTracks[0].title,
					albumTracks[1].title,
					"Burning Angel (Live)",
				} {
					seedTrackFile(
						dlDir,
						albumTracks[i].title+".flac",
						"tagged.flac",
						albumTracks[i].position,
						title,
					)
				}
				rec := fixtureAlbumRecord(dlDir, alb)
				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, rec.ID).
					Return(rec, nil).
					Once()
				prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
					Return(&ffmpeg.AudioInfo{Codec: "flac", BitDepth: 16, SampleRateHz: 44100, DurationSec: 200}, nil).
					Times(3)
				var reasons []schema.HoldReason
				storeMk.EXPECT().
					HoldDownloadRecord(mock.Anything, rec.ID, mock.Anything).
					Run(func(_ context.Context, _ uint32, r []schema.HoldReason) { reasons = r }).
					Return(nil).
					Once()

				Expect(
					w.runImport(context.Background(), rec.ID),
				).To(MatchError(errHeld))

				Expect(reasons).To(HaveLen(1))
				Expect(reasons[0].Check).To(Equal("track"))
				Expect(reasons[0].Expected).To(Equal(albumTracks[2].title))
				Expect(reasons[0].Actual).To(Equal("Burning Angel (Live)"))
				Expect(musicDir).NotTo(BeADirectory())
			},
		)

		Context("with a person's track choices on the record", func() {
			var paths []string

			BeforeEach(func() {
				paths = []string{
					seedTrackFile(
						dlDir,
						"01.flac",
						"tagged.flac",
						1,
						albumTracks[0].title,
					),
					seedTrackFile(
						dlDir,
						"02.flac",
						"tagged.flac",
						2,
						albumTracks[2].title,
					),
					seedTrackFile(
						dlDir,
						"03.flac",
						"tagged.flac",
						3,
						albumTracks[1].title,
					),
				}
			})

			It("files each file where it was put and leaves out the rest", func() {
				rec := fixtureAlbumRecord(dlDir, alb)
				rec.TrackAssignments = map[string]uint32{
					paths[1]: albumTracks[2].id,
					paths[2]: albumTracks[1].id,
				}
				prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
					Return(&ffmpeg.AudioInfo{Codec: "flac", BitDepth: 16, SampleRateHz: 44100, DurationSec: 200}, nil).
					Times(2)

				plan := w.planAlbumImport(
					context.Background(),
					rec,
					alb,
					paths,
					config.MusicQualityProfileEntry{},
				)

				placed := map[string]uint32{}
				for _, f := range plan.Placed() {
					placed[f.Path] = f.Track.ID
				}
				Expect(placed).To(Equal(rec.TrackAssignments))
			})

			It("suggests the track each file names", func() {
				held := fixtureAlbumRecord(dlDir, alb)
				held.Status = downloadrecord.StatusHeld
				storeMk.EXPECT().FindHeldAlbumRecord(mock.Anything, held.ID).
					Return(held, nil).Once()

				prober.EXPECT().ProbeAudio(mock.Anything, paths[1]).
					Return(&ffmpeg.AudioInfo{Codec: "mp3", BitrateKbps: 128}, nil)
				prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
					Return(&ffmpeg.AudioInfo{Codec: "flac", BitDepth: 16, SampleRateHz: 44100}, nil)

				plan, err := w.AlbumTrackPlan(context.Background(), held.ID)

				Expect(err).NotTo(HaveOccurred())
				Expect(plan.Album).To(Equal(alb))
				Expect(
					plan.Files,
				).To(HaveEach(HaveField("Size", BeNumerically(">", 0))))
				Expect(plan.Files[0].Quality.Label).To(Equal("FLAC 16/44.1"))
				Expect(plan.Files[0].OutOfProfile).To(BeFalse())
				Expect(plan.Files[1].Quality.Label).To(Equal("MP3 128"))
				Expect(plan.Files[1].OutOfProfile).To(BeTrue())
				suggested := map[string]uint32{}
				for _, f := range plan.Files {
					suggested[f.Path] = f.Track.ID
				}
				Expect(suggested).To(Equal(map[string]uint32{
					paths[0]: albumTracks[0].id,
					paths[1]: albumTracks[2].id,
					paths[2]: albumTracks[1].id,
				}))
			})

			It("has no plan for a discography pack", func() {
				pack := fixtureAlbumRecord(dlDir, alb)
				pack.Edges.Artist = alb.Edges.Artist
				storeMk.EXPECT().FindHeldAlbumRecord(mock.Anything, pack.ID).
					Return(pack, nil).Once()

				_, err := w.AlbumTrackPlan(context.Background(), pack.ID)

				Expect(err).To(MatchError(ErrNotSingleAlbum))
			})
		})

		It(
			"imports a measured tier the profile ticks and stores the tier as quality",
			func() {
				alb.Edges.Tracks = alb.Edges.Tracks[:1]
				seedTrackFile(
					dlDir,
					"a.flac",
					"tagged.flac",
					1,
					albumTracks[0].title,
				)
				rec := fixtureAlbumRecord(dlDir, alb)
				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, rec.ID).
					Return(rec, nil).
					Once()
				prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
					Return(&ffmpeg.AudioInfo{
						Codec:        "flac",
						BitDepth:     24,
						SampleRateHz: 96000,
						DurationSec:  200,
					}, nil).Once()
				var got db.RecordAlbumImportSuccessParams
				storeMk.EXPECT().
					RecordAlbumImportSuccess(mock.Anything, mock.Anything).
					Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
					Return(nil).
					Once()
				storeMk.EXPECT().
					MarkRequestsAvailableByMBID(mock.Anything, "artist", "artist-4").
					Return(nil).Once()
				storeMk.EXPECT().
					MarkRequestsAvailableByMBID(mock.Anything, "album", mock.Anything).
					Return(nil).Maybe()
				storeMk.EXPECT().
					MarkTrackRequestsAvailable(mock.Anything, alb.ID).
					Return(nil).Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
					Return(nil).
					Once()

				Expect(w.runImport(context.Background(), rec.ID)).To(Succeed())

				Expect(got.Files).To(HaveLen(1))
				Expect(got.Files[0].Quality).To(Equal("hires"))
				Expect(got.Files[0].Format).To(Equal("flac"))
			},
		)

		It("skips the check, with the file imported, when the probe fails", func() {
			alb.Edges.Tracks = alb.Edges.Tracks[:1]
			seedTrackFile(dlDir, "a.flac", "tagged.flac", 1, albumTracks[0].title)
			rec := fixtureAlbumRecord(dlDir, alb)
			storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, rec.ID).
				Return(rec, nil).Once()
			prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
				Return(nil, ffmpeg.ErrUnreadable).Once()
			var got db.RecordAlbumImportSuccessParams
			storeMk.EXPECT().RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Run(func(_ context.Context, p db.RecordAlbumImportSuccessParams) { got = p }).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailableByMBID(mock.Anything, "artist", "artist-4").
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailableByMBID(mock.Anything, "album", mock.Anything).
				Return(nil).Maybe()
			storeMk.EXPECT().
				MarkTrackRequestsAvailable(mock.Anything, mock.Anything).
				Return(nil).Maybe()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), rec.ID)).To(Succeed())

			Expect(got.Files).To(HaveLen(1))
			Expect(got.Files[0].Quality).To(Equal("lossless"))
		})

		It("flips a co-artist's artist request on import", func() {
			alb.Edges.Tracks = alb.Edges.Tracks[:1]
			alb.Edges.CoArtists = []*ent.Artist{
				{ID: 8, Name: "Guest", Mbid: "artist-8"},
			}
			seedTrackFile(dlDir, "a.flac", "tagged.flac", 1, albumTracks[0].title)
			rec := fixtureAlbumRecord(dlDir, alb)
			storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, rec.ID).
				Return(rec, nil).Once()
			prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
				Return(nil, ffmpeg.ErrUnreadable).Once()
			storeMk.EXPECT().RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailableByMBID(mock.Anything, "artist", "artist-4").
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailableByMBID(mock.Anything, "artist", "artist-8").
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailableByMBID(mock.Anything, "album", mock.Anything).
				Return(nil).Maybe()
			storeMk.EXPECT().
				MarkTrackRequestsAvailable(mock.Anything, mock.Anything).
				Return(nil).Maybe()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), rec.ID)).To(Succeed())
		})

		It("lets a bypassed record through whatever the measurement says", func() {
			seedTrackFile(dlDir, "a.flac", "tagged.flac", 1, albumTracks[0].title)
			rec := fixtureAlbumRecord(dlDir, alb)
			rec.VerificationBypassed = true
			storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, rec.ID).
				Return(rec, nil).Once()
			prober.EXPECT().ProbeAudio(mock.Anything, mock.Anything).
				Return(&ffmpeg.AudioInfo{Codec: "mp3", BitrateKbps: 128, DurationSec: 200}, nil).
				Once()
			storeMk.EXPECT().RecordAlbumImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailableByMBID(mock.Anything, "artist", "artist-4").
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailableByMBID(mock.Anything, "album", mock.Anything).
				Return(nil).Maybe()
			storeMk.EXPECT().
				MarkTrackRequestsAvailable(mock.Anything, mock.Anything).
				Return(nil).Maybe()
			msMk.EXPECT().
				RefreshAll(mock.Anything, "music", musicDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), rec.ID)).To(Succeed())
		})
	},
)
