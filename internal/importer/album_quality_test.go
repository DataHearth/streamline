package importer

import (
	"context"
	"os"
	"path/filepath"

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
	"github.com/datahearth/streamline/internal/library/audiotags"
	msmocks "github.com/datahearth/streamline/internal/mediaserver/mocks"
	"github.com/datahearth/streamline/internal/quality"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

func albumFileQualityOf(tier string) albumFileQuality {
	t, ok := quality.ParseAudioTier(tier)
	return albumFileQuality{tier: t, known: ok}
}

var _ = Describe("replacesTrack", Label("unit", "importer"), func() {
	profile := config.MusicQualityProfileEntry{
		Name:           "p",
		Tiers:          []string{"hires", "lossless", "high"},
		Preferred:      "lossless",
		UpgradeAllowed: true,
	}
	track := func(quality ...string) *ent.Track {
		tr := &ent.Track{}
		for _, q := range quality {
			tr.Edges.MediaFiles = append(
				tr.Edges.MediaFiles,
				&ent.MediaFile{Quality: q},
			)
		}
		return tr
	}
	rec := func(mode downloadrecord.ReplaceMode) *ent.DownloadRecord {
		return &ent.DownloadRecord{ReplaceMode: mode}
	}
	incoming := func(tier string) albumFileQuality {
		return albumFileQualityOf(tier)
	}

	It("takes every covered track in replace mode all", func() {
		Expect(replacesTrack(
			rec(
				downloadrecord.ReplaceModeAll,
			),
			track("lossless"),
			incoming("high"),
			profile,
		)).To(BeTrue())
	})

	It("leaves a covered track alone with no replace mode", func() {
		Expect(replacesTrack(
			rec(
				downloadrecord.ReplaceModeNone,
			),
			track("high"),
			incoming("lossless"),
			profile,
		)).To(BeFalse())
	})

	It("upgrades a track only when the incoming tier beats its own", func() {
		up := rec(downloadrecord.ReplaceModeUpgrades)
		Expect(
			replacesTrack(up, track("high"), incoming("lossless"), profile),
		).To(BeTrue())
		Expect(
			replacesTrack(up, track("high"), incoming("high"), profile),
		).To(BeFalse())
		Expect(
			replacesTrack(up, track("lossless"), incoming("hires"), profile),
		).To(BeFalse())
	})

	It("neither upgrades nor blocks on a held file of unknown tier", func() {
		up := rec(downloadrecord.ReplaceModeUpgrades)
		Expect(
			replacesTrack(up, track(""), incoming("lossless"), profile),
		).To(BeFalse())
		Expect(
			replacesTrack(up, track("high", ""), incoming("lossless"), profile),
		).To(BeFalse())
	})

	It("compares against the worst file a track holds", func() {
		up := rec(downloadrecord.ReplaceModeUpgrades)
		Expect(
			replacesTrack(
				up,
				track("lossless", "high"),
				incoming("lossless"),
				profile,
			),
		).
			To(BeTrue())
	})
})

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

				plan, _, _ := w.planAlbumImport(
					context.Background(),
					rec,
					alb,
					paths,
					config.MusicQualityProfileEntry{},
				)

				placed := map[string]uint32{}
				for _, f := range plan {
					placed[f.path] = f.tr.ID
				}
				Expect(placed).To(Equal(rec.TrackAssignments))
			})

			It("suggests the track each file names", func() {
				held := fixtureAlbumRecord(dlDir, alb)
				held.Status = downloadrecord.StatusHeld
				storeMk.EXPECT().FindHeldAlbumRecord(mock.Anything, held.ID).
					Return(held, nil).Once()

				plan, err := w.AlbumTrackPlan(context.Background(), held.ID)

				Expect(err).NotTo(HaveOccurred())
				Expect(plan.Tracks).To(Equal(alb.Edges.Tracks))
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

var _ = Describe("albumHoldReasons", Label("unit", "importer"), func() {
	alb := &ent.Album{Title: "Twoism"}
	file := func(album string) albumFile {
		return albumFile{
			path: "/dl/" + album + ".mp3",
			info: audiotags.Info{Album: album},
		}
	}

	It(
		"holds files tagged as another album and lets the album's own through",
		func() {
			reasons := albumHoldReasons(
				[]albumFile{file("Hi Scores"), file("Twoism"), file("")},
				alb,
			)
			Expect(reasons).To(ConsistOf(schema.HoldReason{
				File:     "/dl/Hi Scores.mp3",
				Check:    "album",
				Expected: "Twoism",
				Actual:   "Hi Scores",
			}))
		},
	)

	It("lets through files tagged with one of the album's other titles", func() {
		episode := &ent.Album{Title: "エピソード", Aliases: []string{"Episode"}}
		Expect(albumHoldReasons(
			[]albumFile{file("Episode"), file("エピソード")}, episode,
		)).To(BeEmpty())
		Expect(albumHoldReasons([]albumFile{file("Stranger")}, episode)).
			To(HaveLen(1))
	})
})

var _ = Describe("trackHoldReasons", Label("unit", "importer"), func() {
	file := func(track, title string) albumFile {
		return albumFile{
			path: "/dl/" + title + ".flac",
			info: audiotags.Info{Title: title},
			tr:   &ent.Track{Title: track},
		}
	}

	It("holds only the bonus tracks another edition swapped in", func() {
		reasons := trackHoldReasons([]albumFile{
			file("Enter the Machine", "Enter The Machine"),
			file("I Am Legend / Out for Blood", "I Am Legend-Out For Blood"),
			file("Heart of Darkness (live in Paris 2004)", "Burning Angel (Live)"),
		}, false)
		Expect(reasons).To(ConsistOf(schema.HoldReason{
			File:     "/dl/Burning Angel (Live).flac",
			Check:    "track",
			Expected: "Heart of Darkness (live in Paris 2004)",
			Actual:   "Burning Angel (Live)",
		}))
	})

	It("accepts a title a release shortens", func() {
		Expect(trackHoldReasons([]albumFile{
			file("The Czar: Usurper / Escape / Martyr / Spiral", "The Czar"),
		}, false)).To(BeEmpty())
	})

	It("accepts a store's label and holds another spelling", func() {
		reasons := trackHoldReasons([]albumFile{
			file("Un élan du cœur", "Un élan de cœur"),
			file("Cardiotonic", "Cardiotonic"),
			file("Dancefloor Bastards", "Dancefloor Bastards [Explicit]"),
		}, true)
		Expect(reasons).To(ConsistOf(schema.HoldReason{
			File:     "/dl/Un élan de cœur.flac",
			Check:    "track",
			Expected: "Un élan du cœur",
			Actual:   "Un élan de cœur",
		}))
	})

	It("sets aside the label every file of a live album carries", func() {
		Expect(trackHoldReasons([]albumFile{
			file("Des milliards", "Des milliards (Live)"),
			file("Comme on vibre", "Comme on vibre (Live)"),
			file("Fluidité", "Fluidité (Live)"),
		}, true)).To(BeEmpty())
	})

	It("lists every title that differs when a person can answer", func() {
		reasons := trackHoldReasons([]albumFile{
			file("Regret", "Regret"),
			file("New Land", "Nouvelle terre"),
			file("Hail the Apocalypse", "後悔"),
			file("後悔", "後悔"),
			file("Intro", ""),
		}, true)
		Expect(reasons).To(HaveLen(2))
		Expect(reasons[0].Actual).To(Equal("Nouvelle terre"))
		Expect(reasons[1].Actual).To(Equal("後悔"))
	})

	It("keeps the numbers of a release whose titles are mostly translated", func() {
		Expect(trackHoldReasons([]albumFile{
			file("Oblivion", "Oubli"),
			file("Divinations", "Divinations"),
			file("Quintessence", "Quintessence (FR)"),
			file("The Last Baron", "Le Dernier Baron"),
			file("Ghost of Karelia", "Fantôme de Carélie"),
		}, false)).To(BeEmpty())
	})

	It("holds at exactly half the titles agreeing", func() {
		Expect(trackHoldReasons([]albumFile{
			file("Oblivion", "Oblivion"),
			file("Divinations", "Something Else"),
		}, false)).To(HaveLen(1))
	})

	It("takes an untagged title as no evidence", func() {
		Expect(trackHoldReasons([]albumFile{
			file("Oblivion", "Oblivion"),
			file("Divinations", ""),
		}, false)).To(BeEmpty())
	})

	It("takes a title in a script it cannot compare as no evidence", func() {
		Expect(trackHoldReasons([]albumFile{
			file("Oblivion", "Oblivion"),
			file("Divinations", "東京"),
			file("東京", "Divinations"),
		}, false)).To(BeEmpty())
	})
})

var _ = Describe("missingHoldReasons", Label("unit", "importer"), func() {
	var alb *ent.Album

	BeforeEach(func() {
		alb = &ent.Album{Monitored: true}
		for id := uint32(1); id <= 4; id++ {
			alb.Edges.Tracks = append(
				alb.Edges.Tracks,
				&ent.Track{ID: id, Monitored: true},
			)
		}
	})
	filled := func(ids ...uint32) []albumFile {
		out := make([]albumFile, 0, len(ids))
		for _, id := range ids {
			out = append(out, albumFile{tr: alb.Edges.Tracks[id-1]})
		}
		return out
	}

	It("leaves a cut track out of the gap and the total", func() {
		alb.Edges.Tracks[3].Monitored = false
		Expect(missingHoldReasons(filled(1), alb)).To(ConsistOf(
			schema.HoldReason{Check: "missing", Expected: "3", Actual: "1"},
		))
		Expect(missingHoldReasons(filled(1, 2, 3), alb)).To(BeEmpty())
	})

	It("counts every track of an unmonitored album", func() {
		alb.Monitored = false
		alb.Edges.Tracks[3].Monitored = false
		Expect(missingHoldReasons(filled(1, 2, 3), alb)).To(ConsistOf(
			schema.HoldReason{Check: "missing", Expected: "4", Actual: "3"},
		))
	})
})
