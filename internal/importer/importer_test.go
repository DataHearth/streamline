package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/mediaevent"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/ent/tvshow"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	mockdb "github.com/datahearth/streamline/internal/db/mocks"
	mockdl "github.com/datahearth/streamline/internal/download/mocks"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/ffmpeg"
	mockffmpeg "github.com/datahearth/streamline/internal/ffmpeg/mocks"
	"github.com/datahearth/streamline/internal/library"
	msmocks "github.com/datahearth/streamline/internal/mediaserver/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
	"github.com/datahearth/streamline/internal/testutil/roottest"
)

func seedMediaFile(dir, name string) {
	GinkgoHelper()
	p := filepath.Join(dir, name)
	f, err := os.Create(p)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(f.Close)
	Expect(f.Truncate(newFileSize)).To(Succeed())
}

func fixtureRecord(
	id, movieID uint32,
	savePath string,
	attempts uint8,
) *ent.DownloadRecord {
	m := &ent.Movie{ID: movieID, Title: "Flick", Year: 2024, TmdbID: 999}
	r := &ent.DownloadRecord{
		ID:                 id,
		TorrentHash:        "hash",
		SavePath:           savePath,
		ImportAttempts:     attempts,
		Status:             downloadrecord.StatusImporting,
		DownloadClientName: "qbit",
		ReplaceMode:        downloadrecord.ReplaceModeNone,
	}
	r.Edges.Movie = m
	return r
}

var _ = Describe("Worker", Label("unit", "importer"), func() {
	var (
		storeMk *mockdb.MockStore
		msMk    *msmocks.MockRefresher
		libSvc  *library.ImportService
		w       *Worker
		tmp     string
		libDir  string
	)

	BeforeEach(func() {
		tmp = GinkgoT().TempDir()
		libDir = filepath.Join(tmp, "library")
		Expect(os.MkdirAll(libDir, 0o755)).To(Succeed())

		configtest.Setup(map[string]any{
			"library": map[string]any{
				"movie_path":           libDir,
				"import_mode":          "copy",
				"import_max_attempts":  3,
				"keep_torrent_seeding": true,
				"movie_naming":         "{title} ({year})/{title}.{ext}",
				"series_path":          libDir,
				"series_naming":        "{title}/{title} S{season}E{episode}.{ext}",
			},
		})

		storeMk = mockdb.NewMockStore(GinkgoT())
		msMk = msmocks.NewMockRefresher(GinkgoT())
		libSvc = library.NewImportService()
		w = NewWorker(Deps{DB: storeMk, Library: libSvc, MediaServer: msMk})
	})

	Describe("re-verifying a hold", func() {
		var payload string
		BeforeEach(func() {
			payload = filepath.Join(tmp, "dl")
			Expect(os.MkdirAll(payload, 0o755)).To(Succeed())
		})
		heldFor := func(id uint32, checks ...string) *ent.DownloadRecord {
			rec := &ent.DownloadRecord{
				ID:          id,
				Status:      downloadrecord.StatusHeld,
				SavePath:    payload,
				ReplaceMode: downloadrecord.ReplaceModeNone,
			}
			for _, c := range checks {
				rec.HoldReasons = append(rec.HoldReasons,
					schema.HoldReason{File: "f", Check: c})
			}
			return rec
		}
		queued := func() []uint32 {
			var ids []uint32
			for {
				select {
				case id := <-w.ch:
					ids = append(ids, id)
				default:
					return ids
				}
			}
		}
		withProbe := func() *mockffmpeg.MockProber {
			configtest.Setup(map[string]any{
				"ffmpeg": map[string]any{"enabled": true},
			})
			prober := mockffmpeg.NewMockProber(GinkgoT())
			prober.EXPECT().Available().Return(true).Maybe()
			w = NewWorker(
				Deps{
					DB:          storeMk,
					Library:     libSvc,
					MediaServer: msMk,
					Prober:      prober,
				},
			)
			return prober
		}
		quiet := mock.MatchedBy(func(ctx context.Context) bool {
			return events.DownloadStatusSuppressed(ctx)
		})
		loud := mock.MatchedBy(func(ctx context.Context) bool {
			return !events.DownloadStatusSuppressed(ctx)
		})

		Describe("Reverify", func() {
			It("sends the record back to the importer", func() {
				withProbe()
				storeMk.EXPECT().
					ReverifyHeldDownloadRecord(mock.Anything, uint32(1), mock.Anything, mock.Anything).
					Return(true, nil).
					Once()

				Expect(w.Reverify(context.Background(), heldFor(1, "resolution"))).
					To(Succeed())
				Expect(queued()).To(ConsistOf(uint32(1)))
			})

			It(
				"files no download_completed: the download finished long ago",
				func() {
					storeMk.EXPECT().
						ReverifyHeldDownloadRecord(quiet, uint32(1), mock.Anything, mock.Anything).
						Return(true, nil).
						Once()

					Expect(w.Reverify(context.Background(), heldFor(1, "track"))).
						To(Succeed())
				},
			)

			It(
				"keeps the reasons on the record, moving only the hold it read",
				func() {
					rec := heldFor(1, "track", "album")
					rec.HeldBuild = "1.1.0+abc"
					storeMk.EXPECT().
						ReverifyHeldDownloadRecord(mock.Anything, uint32(1), "1.1.0+abc", rec.HoldReasons).
						Return(true, nil).
						Once()

					Expect(w.Reverify(context.Background(), rec)).To(Succeed())
				},
			)

			It(
				"refuses a tier or bitrate hold whose file ffprobe cannot read",
				func() {
					prober := withProbe()
					track := filepath.Join(payload, "01.flac")
					Expect(os.WriteFile(track, []byte("x"), 0o644)).To(Succeed())
					prober.EXPECT().ProbeAudio(mock.Anything, track).
						Return(nil, errors.New("invalid data")).Twice()

					for _, check := range []string{"tier", "bitrate"} {
						rec := heldFor(1, check)
						rec.HoldReasons[0].File = track
						Expect(w.Reverify(context.Background(), rec)).
							To(MatchError(ErrProbeFailed), check)
					}
					Expect(queued()).To(BeEmpty())
				},
			)

			It(
				"refuses a tier or bitrate hold whose file is gone as a payload that is gone",
				func() {
					withProbe()
					for _, check := range []string{"tier", "bitrate"} {
						rec := heldFor(1, check)
						rec.HoldReasons[0].File = filepath.Join(payload, "01.flac")
						err := w.Reverify(context.Background(), rec)
						Expect(err).To(MatchError(ErrPayloadGone), check)
						Expect(err).NotTo(MatchError(ErrProbeFailed), check)
					}
					Expect(queued()).To(BeEmpty())
				},
			)

			It("re-runs a tier hold whose file ffprobe reads", func() {
				prober := withProbe()
				track := filepath.Join(payload, "01.flac")
				Expect(os.WriteFile(track, []byte("x"), 0o644)).To(Succeed())
				prober.EXPECT().ProbeAudio(mock.Anything, track).
					Return(&ffmpeg.AudioInfo{Codec: "flac"}, nil).Once()
				storeMk.EXPECT().
					ReverifyHeldDownloadRecord(mock.Anything, uint32(1), mock.Anything, mock.Anything).
					Return(true, nil).
					Once()

				rec := heldFor(1, "tier")
				rec.HoldReasons[0].File = track
				Expect(w.Reverify(context.Background(), rec)).To(Succeed())
				Expect(queued()).To(ConsistOf(uint32(1)))
			})

			It(
				"refuses a probe check without ffprobe: it would pass unchecked",
				func() {
					for _, check := range []string{
						"corrupt", "resolution", "duration", "codec", "tier", "bitrate",
					} {
						Expect(w.Reverify(context.Background(), heldFor(1, check))).
							To(MatchError(ErrProbeUnavailable), check)
					}
					Expect(queued()).To(BeEmpty())
				},
			)

			It("re-runs a check that needs no probe without ffprobe", func() {
				storeMk.EXPECT().
					ReverifyHeldDownloadRecord(mock.Anything, uint32(2), mock.Anything, mock.Anything).
					Return(true, nil).
					Once()

				Expect(w.Reverify(context.Background(), heldFor(2, "track"))).
					To(Succeed())
			})

			It(
				"refuses a record whose files are gone: it would fail, not hold",
				func() {
					rec := heldFor(3, "track")
					rec.SavePath = filepath.Join(tmp, "gone")
					Expect(w.Reverify(context.Background(), rec)).
						To(MatchError(ErrPayloadGone))
				},
			)

			It("reports a record resolved in the meantime", func() {
				storeMk.EXPECT().
					ReverifyHeldDownloadRecord(mock.Anything, uint32(4), mock.Anything, mock.Anything).
					Return(false, nil).
					Once()

				Expect(w.Reverify(context.Background(), heldFor(4, "track"))).
					To(MatchError(ErrNotHeld))
				Expect(queued()).To(BeEmpty())
			})
		})

		Describe("holding a re-verified record again", func() {
			reasons := []schema.HoldReason{
				{
					File:     "a.mkv",
					Check:    "resolution",
					Expected: "1080p",
					Actual:   "720p",
				},
				{File: "b.mkv", Check: "duration", Expected: "≥ 80m", Actual: "3m"},
			}
			holdAfter := func(prev []schema.HoldReason, now []schema.HoldReason) error {
				ctx := context.Background()
				rec := heldFor(1)
				rec.Status = downloadrecord.StatusImporting
				rec.ReverifiedReasons = prev
				return w.hold(ctx, trace.SpanFromContext(ctx), rec, now)
			}

			It("files no event for the same reasons, in any order", func() {
				swapped := []schema.HoldReason{reasons[1], reasons[0]}
				storeMk.EXPECT().HoldDownloadRecord(quiet, uint32(1), swapped).
					Return(nil).Once()

				Expect(holdAfter(reasons, swapped)).To(MatchError(errHeld))
			})

			It("files the hold when a reason changed", func() {
				now := []schema.HoldReason{reasons[0]}
				storeMk.EXPECT().HoldDownloadRecord(loud, uint32(1), now).
					Return(nil).Once()

				Expect(holdAfter(reasons, now)).To(MatchError(errHeld))
			})

			It(
				"files no event when a retry holds it again: the reasons outlive a run that ends without an outcome",
				func() {
					configtest.Setup(map[string]any{
						"library": map[string]any{
							"movie_path":   libDir,
							"import_mode":  "copy",
							"movie_naming": "{title} ({year})/{title}.{ext}",
							"probe":        map[string]any{"always_ask": true},
						},
					})
					seedMediaFile(payload, "Flick.2024.1080p.mkv")
					src := filepath.Join(payload, "Flick.2024.1080p.mkv")
					rec := fixtureRecord(1, 10, payload, 0)
					rec.ReverifiedReasons = alwaysAsk(src)
					// The movies root is offline on the first run, as on a
					// boot that finds a library mount not up yet.
					roots := roottest.Offline(db.RootMovies)
					offline := make(chan struct{})
					storeMk.EXPECT().
						FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
						RunAndReturn(func(context.Context, uint32) (*ent.DownloadRecord, error) {
							close(offline)
							return rec, nil
						}).
						Once()
					storeMk.EXPECT().
						FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
						RunAndReturn(func(context.Context, uint32) (*ent.DownloadRecord, error) {
							roots.Back(db.RootMovies)
							return rec, nil
						}).
						Once()
					storeMk.EXPECT().
						ListMediaFilesByMovieID(mock.Anything, uint32(10)).
						Return(nil, nil).
						Once()
					// Read here, not matched: a mismatch in the worker's goroutine
					// would panic the suite rather than fail the spec.
					suppressed := make(chan bool, 1)
					storeMk.EXPECT().
						HoldDownloadRecord(mock.Anything, uint32(1), alwaysAsk(src)).
						RunAndReturn(func(ctx context.Context, _ uint32, _ []schema.HoldReason) error {
							suppressed <- events.DownloadStatusSuppressed(ctx)
							return nil
						}).
						Once()

					ctx, cancel := context.WithCancel(context.Background())
					done := make(chan struct{})
					go func() { w.Start(ctx); close(done) }()
					DeferCleanup(func() { cancel(); <-done })

					w.Enqueue(1)
					Eventually(offline).Should(BeClosed())
					w.Enqueue(1)
					Eventually(suppressed).Should(Receive(BeTrue()))
				},
			)

			It("files the hold of a record nobody re-verified", func() {
				storeMk.EXPECT().HoldDownloadRecord(loud, uint32(1), reasons).
					Return(nil).Once()

				ctx := context.Background()
				Expect(w.hold(ctx, trace.SpanFromContext(ctx), heldFor(1), reasons)).
					To(MatchError(errHeld))
			})
		})

		Describe("ReverifyAfterUpgrade", func() {
			It("does nothing for a binary with no build", func() {
				Expect(
					w.ReverifyAfterUpgrade(context.Background(), ""),
				).To(Succeed())
				Expect(queued()).To(BeEmpty())
			})

			It("re-runs the holds a check can change and leaves the others", func() {
				withProbe()
				gone := heldFor(7, "track")
				gone.SavePath = filepath.Join(tmp, "gone")
				storeMk.EXPECT().
					ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
					Return([]*ent.DownloadRecord{
						heldFor(1, "resolution"),
						heldFor(2, schema.HoldCheckLocation),
						heldFor(3, "always_ask"),
						heldFor(4, "duration", "codec"),
						heldFor(5),
						heldFor(6, "track"),
						gone,
						heldFor(8, schema.HoldCheckLocation, "track"),
					}, nil).Once()
				for _, id := range []uint32{1, 4, 8} {
					storeMk.EXPECT().
						ReverifyHeldDownloadRecord(mock.Anything, id, mock.Anything, mock.Anything).
						Return(true, nil).
						Once()
				}
				By("going on past a record resolved in the meantime")
				storeMk.EXPECT().
					ReverifyHeldDownloadRecord(mock.Anything, uint32(6), mock.Anything, mock.Anything).
					Return(false, nil).
					Once()

				Expect(w.ReverifyAfterUpgrade(context.Background(), "1.2.0+abc")).
					To(Succeed())
				Expect(queued()).To(ConsistOf(uint32(1), uint32(4), uint32(8)))
			})

			It(
				"leaves a replacing record to a person when its title holds a file now",
				func() {
					replacing := func(id uint32) *ent.DownloadRecord {
						rec := heldFor(id, "track")
						rec.ReplaceMode = downloadrecord.ReplaceModeAll
						return rec
					}
					audiobook := replacing(2)
					audiobook.BookKind = downloadrecord.BookKindAudiobook
					storeMk.EXPECT().
						ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
						Return([]*ent.DownloadRecord{replacing(1), audiobook}, nil).
						Once()
					storeMk.EXPECT().
						RecordTargetHasFile(mock.Anything, uint32(1), downloadrecord.BookKind("")).
						Return(true, nil).
						Once()
					storeMk.EXPECT().
						RecordTargetHasFile(mock.Anything, uint32(2), downloadrecord.BookKindAudiobook).
						Return(false, nil).Once()
					storeMk.EXPECT().
						ReverifyHeldDownloadRecord(mock.Anything, uint32(2), mock.Anything, mock.Anything).
						Return(true, nil).
						Once()

					Expect(
						w.ReverifyAfterUpgrade(context.Background(), "1.2.0+abc"),
					).
						To(Succeed())
					Expect(queued()).To(ConsistOf(uint32(2)))
				},
			)

			Context("for a record that replaces nothing", func() {
				present := []*ent.MediaFile{{ID: 1, Path: "/library/have.mkv"}}
				missing := time.Now()

				It(
					"leaves a movie that holds a file: the import would fail",
					func() {
						filled := heldFor(1, "resolution")
						filled.Edges.Movie = &ent.Movie{ID: 10}
						gone := heldFor(2, "resolution")
						gone.Edges.Movie = &ent.Movie{ID: 11}
						withProbe()
						storeMk.EXPECT().
							ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
							Return([]*ent.DownloadRecord{filled, gone}, nil).
							Once()
						storeMk.EXPECT().
							ListMediaFilesByMovieID(mock.Anything, uint32(10)).
							Return(present, nil).Once()
						By("not counting a file missing from disk")
						storeMk.EXPECT().
							ListMediaFilesByMovieID(mock.Anything, uint32(11)).
							Return([]*ent.MediaFile{{ID: 2, MissingSince: &missing}}, nil).
							Once()
						storeMk.EXPECT().
							ReverifyHeldDownloadRecord(mock.Anything, uint32(2), mock.Anything, mock.Anything).
							Return(true, nil).
							Once()

						Expect(
							w.ReverifyAfterUpgrade(
								context.Background(),
								"1.2.0+abc",
							),
						).
							To(Succeed())
						Expect(queued()).To(ConsistOf(uint32(2)))
					},
				)

				It("leaves a single episode that holds a file", func() {
					seedMediaFile(payload, "Show.S01E01.1080p.mkv")
					filled := heldFor(1, "resolution")
					filled.Edges.AnchorEpisode = &ent.Episode{ID: 20}
					file := heldFor(2, "resolution")
					file.SavePath = filepath.Join(payload, "Show.S01E01.1080p.mkv")
					file.Edges.AnchorEpisode = &ent.Episode{ID: 21}
					empty := heldFor(3, "resolution")
					empty.Edges.AnchorEpisode = &ent.Episode{ID: 22}
					gone := heldFor(4, "resolution")
					gone.Edges.AnchorEpisode = &ent.Episode{ID: 23}
					withProbe()
					storeMk.EXPECT().
						ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
						Return([]*ent.DownloadRecord{filled, file, empty, gone}, nil).
						Once()
					for _, id := range []uint32{20, 21} {
						storeMk.EXPECT().
							FindMediaFileByEpisodeID(mock.Anything, id).
							Return(present[0], nil).Once()
					}
					storeMk.EXPECT().
						FindMediaFileByEpisodeID(mock.Anything, uint32(22)).
						Return(nil, &ent.NotFoundError{}).Once()
					By("not counting a file missing from disk")
					storeMk.EXPECT().
						FindMediaFileByEpisodeID(mock.Anything, uint32(23)).
						Return(&ent.MediaFile{ID: 2, MissingSince: &missing}, nil).
						Once()
					for _, id := range []uint32{3, 4} {
						storeMk.EXPECT().
							ReverifyHeldDownloadRecord(mock.Anything, id, mock.Anything, mock.Anything).
							Return(true, nil).
							Once()
					}

					Expect(
						w.ReverifyAfterUpgrade(context.Background(), "1.2.0+abc"),
					).
						To(Succeed())
					Expect(queued()).To(ConsistOf(uint32(3), uint32(4)))
				})

				It(
					"re-runs a season pack beside the files its episodes hold",
					func() {
						seedMediaFile(payload, "Show.S01E01.1080p.mkv")
						seedMediaFile(payload, "Show.S01E02.1080p.mkv")
						pack := heldFor(1, "resolution")
						pack.Edges.AnchorEpisode = &ent.Episode{ID: 20}
						withProbe()
						storeMk.EXPECT().
							ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
							Return([]*ent.DownloadRecord{pack}, nil).
							Once()
						storeMk.EXPECT().
							ReverifyHeldDownloadRecord(mock.Anything, uint32(1), mock.Anything, mock.Anything).
							Return(true, nil).
							Once()

						Expect(
							w.ReverifyAfterUpgrade(
								context.Background(),
								"1.2.0+abc",
							),
						).To(Succeed())
						Expect(queued()).To(ConsistOf(uint32(1)))
					},
				)
			})

			It("stops when the server shuts down", func() {
				storeMk.EXPECT().
					ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
					Return([]*ent.DownloadRecord{heldFor(1, "track")}, nil).
					Once()
				ctx, cancel := context.WithCancel(context.Background())
				cancel()

				Expect(w.ReverifyAfterUpgrade(ctx, "1.2.0+abc")).
					To(MatchError(context.Canceled))
				Expect(queued()).To(BeEmpty())
			})

			It("waits for room in the queue rather than drop a record", func() {
				for i := range channelCap {
					w.ch <- uint32(1000 + i)
				}
				storeMk.EXPECT().
					ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
					Return([]*ent.DownloadRecord{heldFor(1, "track")}, nil).
					Once()
				storeMk.EXPECT().
					ReverifyHeldDownloadRecord(mock.Anything, uint32(1), mock.Anything, mock.Anything).
					Return(true, nil).
					Once()

				done := make(chan error, 1)
				go func() {
					done <- w.ReverifyAfterUpgrade(context.Background(), "1.2.0+abc")
				}()
				Consistently(done, 200*time.Millisecond).ShouldNot(Receive())

				Expect(<-w.ch).To(Equal(uint32(1000)))
				Eventually(done).Should(Receive(BeNil()))
				Expect(queued()).To(ContainElement(uint32(1)))
			})

			It("gives up on a full queue when the server shuts down", func() {
				for i := range channelCap {
					w.ch <- uint32(1000 + i)
				}
				storeMk.EXPECT().
					ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
					Return([]*ent.DownloadRecord{heldFor(1, "track")}, nil).
					Once()
				storeMk.EXPECT().
					ReverifyHeldDownloadRecord(mock.Anything, uint32(1), mock.Anything, mock.Anything).
					Return(true, nil).
					Once()
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- w.ReverifyAfterUpgrade(ctx, "1.2.0+abc") }()
				Consistently(done, 100*time.Millisecond).ShouldNot(Receive())

				cancel()
				Eventually(done).Should(Receive(MatchError(context.Canceled)))
			})

			It("leaves the probe holds alone without ffprobe", func() {
				storeMk.EXPECT().
					ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
					Return([]*ent.DownloadRecord{heldFor(1, "resolution")}, nil).
					Once()

				Expect(w.ReverifyAfterUpgrade(context.Background(), "1.2.0+abc")).
					To(Succeed())
				Expect(queued()).To(BeEmpty())
			})

			It("stops at a store error", func() {
				storeMk.EXPECT().
					ListHeldRecordsFromOtherBuilds(mock.Anything, "1.2.0+abc").
					Return(nil, errors.New("disk gone")).Once()

				Expect(w.ReverifyAfterUpgrade(context.Background(), "1.2.0+abc")).
					To(MatchError(ContainSubstring("disk gone")))
			})
		})
	})

	It("counts nothing for a record that is no longer importing", func() {
		ctx := context.Background()
		storeMk.EXPECT().
			FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(nil, &ent.NotFoundError{}).Once()

		before := outcomeCounts()
		err := w.runImport(ctx, 1)
		Expect(err).To(MatchError(errNotImporting))
		// No RecordImportFailure expectation: the mock fails the spec if the
		// outcome is counted as an attempt.
		w.handleOutcome(ctx, 1, err)
		Expect(outcomeDelta(before)).To(BeEmpty())
	})

	Describe("an offline library root", func() {
		var (
			rec   *ent.DownloadRecord
			roots *roottest.Roots
		)

		expectImport := func() {
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().RecordImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).Once()
		}
		run := func() {
			GinkgoHelper()
			ctx := context.Background()
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).
				Once()
			w.handleOutcome(ctx, 1, w.runImport(ctx, 1))
		}

		BeforeEach(func() {
			src := filepath.Join(tmp, "dl")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			rec = fixtureRecord(1, 10, src, 0)
			roots = roottest.Offline(db.RootMovies)
		})

		It(
			"waits: no failure is recorded and nothing lands under the library",
			func() {
				run()

				Expect(os.ReadDir(libDir)).To(BeEmpty())
			},
		)

		It("does not burn attempts, and imports once the root returns", func() {
			for range 5 {
				run()
			}
			Expect(os.ReadDir(libDir)).To(BeEmpty())

			roots.Back(db.RootMovies)
			expectImport()
			run()

			Expect(os.ReadDir(libDir)).NotTo(BeEmpty())
		})

		It("imports a record for another root meanwhile", func() {
			roottest.Offline(db.RootMusic)
			expectImport()

			run()

			Expect(os.ReadDir(libDir)).NotTo(BeEmpty())
		})

		DescribeTable(
			"files a record under its root",
			func(rec *ent.DownloadRecord, want []db.LibraryRoot) {
				Expect(recordRoots(rec)).To(Equal(want))
			},
			Entry(
				"movie",
				&ent.DownloadRecord{
					Edges: ent.DownloadRecordEdges{Movie: &ent.Movie{}},
				},
				[]db.LibraryRoot{db.RootMovies},
			),
			Entry(
				"episode",
				&ent.DownloadRecord{
					Edges: ent.DownloadRecordEdges{AnchorEpisode: &ent.Episode{}},
				},
				[]db.LibraryRoot{db.RootSeries},
			),
			Entry(
				"album",
				&ent.DownloadRecord{
					Edges: ent.DownloadRecordEdges{Album: &ent.Album{}},
				},
				[]db.LibraryRoot{db.RootMusic},
			),
			Entry(
				"artist pack",
				&ent.DownloadRecord{
					Edges: ent.DownloadRecordEdges{Artist: &ent.Artist{}},
				},
				[]db.LibraryRoot{db.RootMusic},
			),
			Entry("ebook", &ent.DownloadRecord{
				BookKind: downloadrecord.BookKindEbook,
				Edges:    ent.DownloadRecordEdges{Book: &ent.Book{}},
			}, []db.LibraryRoot{db.RootEbooks}),
			Entry("audiobook", &ent.DownloadRecord{
				BookKind: downloadrecord.BookKindAudiobook,
				Edges:    ent.DownloadRecordEdges{Book: &ent.Book{}},
			}, []db.LibraryRoot{db.RootAudiobooks}),
		)
	})

	It("happy path: success writes success + refreshes media server", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		rec := fixtureRecord(1, 10, src, 0)

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return(nil, nil).Once()
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordImportSuccessParams) bool {
				return p.RecordID == 1 && p.MovieID == 10 && !p.QueueTranscode
			})).
			Return(nil).
			Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
	})

	It(
		"move mode drops the torrent and its leftovers even when seeding is kept",
		func() {
			configtest.Setup(map[string]any{
				"library": map[string]any{
					"movie_path":           libDir,
					"import_mode":          "move",
					"import_max_attempts":  3,
					"keep_torrent_seeding": true,
					"movie_naming":         "{title} ({year})/{title}.{ext}",
					"series_path":          libDir,
					"series_naming":        "{title}/{title} S{season}E{episode}.{ext}",
				},
			})
			libSvc = library.NewImportService()
			dlMk := mockdl.NewMockDownloader(GinkgoT())
			w = NewWorker(
				Deps{
					DB:          storeMk,
					Library:     libSvc,
					MediaServer: msMk,
					Download:    dlMk,
				},
			)

			src := filepath.Join(tmp, "dl")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			rec := fixtureRecord(1, 10, src, 0)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).
				Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().RecordImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).
				Once()
			dlMk.EXPECT().ListTorrentFiles(mock.Anything, "qbit", "hash").
				Return(nil, nil).Once()
			dlMk.EXPECT().RemoveTorrent(mock.Anything, "qbit", "hash", true).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())
		},
	)

	It(
		"queues a transcode job when the movie's profile is transcode-eligible",
		func() {
			configtest.Setup(map[string]any{
				"library": map[string]any{
					"movie_path":           libDir,
					"import_mode":          "copy",
					"import_max_attempts":  3,
					"keep_torrent_seeding": true,
					"movie_naming":         "{title} ({year})/{title}.{ext}",
					"series_path":          libDir,
					"series_naming":        "{title}/{title} S{season}E{episode}.{ext}",
				},
				"transcoding": map[string]any{"enabled": true},
				"quality_profiles": []map[string]any{{
					"name": "hd", "preferred_resolution": "1080p",
					"min_resolution": "720p",
					"transcode": map[string]any{
						"to": map[string]any{
							"container": "mkv", "video_codec": "hevc",
							"preset": "medium", "audio_codec": "aac",
						},
					},
				}},
				"movie_quality_default_profile":  "hd",
				"series_quality_default_profile": "hd",
			})
			src := filepath.Join(tmp, "dl")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			rec := fixtureRecord(1, 10, src, 0)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).
				Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().
				RecordImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordImportSuccessParams) bool {
					return p.RecordID == 1 && p.MovieID == 10 && p.QueueTranscode
				})).
				Return(nil).
				Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())
		},
	)

	It("attaches probe info to the movie media file row", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		rec := fixtureRecord(1, 10, src, 0)

		prober := mockffmpeg.NewMockProber(GinkgoT())
		prober.EXPECT().Available().Return(true).Once()
		prober.EXPECT().Probe(mock.Anything, mock.Anything).
			Return(&ffmpeg.Info{
				VideoCodec:  "h264",
				Width:       1920,
				Height:      1080,
				DurationSec: 5400,
				Container:   "matroska",
			}, nil).Once()
		wp := NewWorker(Deps{
			DB: storeMk, Library: libSvc, MediaServer: msMk, Prober: prober,
		})

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return(nil, nil).Once()
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordImportSuccessParams) bool {
				return p.RecordID == 1 && p.MovieID == 10 &&
					p.File.Probe != nil && p.File.Probe.VideoCodec == "h264"
			})).
			Return(nil).
			Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(wp.runImport(context.Background(), 1)).To(Succeed())
	})

	It("imports with no probe row when probing fails and is bypassed", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		rec := fixtureRecord(1, 10, src, 0)
		rec.VerificationBypassed = true

		prober := mockffmpeg.NewMockProber(GinkgoT())
		prober.EXPECT().Available().Return(true).Once()
		prober.EXPECT().Probe(mock.Anything, mock.Anything).
			Return(nil, ffmpeg.ErrUnreadable).Once()
		wp := NewWorker(Deps{
			DB: storeMk, Library: libSvc, MediaServer: msMk, Prober: prober,
		})

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return(nil, nil).Once()
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordImportSuccessParams) bool {
				return p.RecordID == 1 && p.MovieID == 10 && p.File.Probe == nil
			})).
			Return(nil).
			Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(wp.runImport(context.Background(), 1)).To(Succeed())
	})

	It("skips probing when ffmpeg is disabled", func() {
		configtest.Setup(map[string]any{
			"library": map[string]any{
				"movie_path":           libDir,
				"import_mode":          "copy",
				"import_max_attempts":  3,
				"keep_torrent_seeding": true,
				"movie_naming":         "{title} ({year})/{title}.{ext}",
				"series_path":          libDir,
				"series_naming":        "{title}/{title} S{season}E{episode}.{ext}",
			},
			"ffmpeg": map[string]any{
				"enabled": false,
			},
		})
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		rec := fixtureRecord(1, 10, src, 0)

		// No expectations set: mockery fails the spec if Probe or Available
		// is called while probing is disabled.
		prober := mockffmpeg.NewMockProber(GinkgoT())
		wp := NewWorker(Deps{
			DB: storeMk, Library: libSvc, MediaServer: msMk, Prober: prober,
		})

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return(nil, nil).Once()
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordImportSuccessParams) bool {
				return p.RecordID == 1 && p.MovieID == 10 && p.File.Probe == nil
			})).
			Return(nil).
			Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(wp.runImport(context.Background(), 1)).To(Succeed())
	})

	It("existing file + replace flag: old file replaced, import succeeds", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		old := filepath.Join(libDir, "old.mkv")
		Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
		rec := fixtureRecord(1, 10, src, 0)
		rec.ReplaceMode = downloadrecord.ReplaceModeAll

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return([]*ent.MediaFile{{ID: 5, Path: old}}, nil).Once()
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, replacingMovieFiles(5)).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
		Expect(old).NotTo(BeAnExistingFile())
	})

	It("a missing file does not stop an import without the replace flag", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		rec := fixtureRecord(1, 10, src, 0)
		since := time.Now()

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return([]*ent.MediaFile{
				{
					ID:           5,
					Path:         filepath.Join(libDir, "gone.mkv"),
					MissingSince: &since,
				},
			}, nil).Once()
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, replacingMovieFiles(5)).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
	})

	It("refuses when a present file sits beside a missing one", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		rec := fixtureRecord(1, 10, src, 0)
		since := time.Now()

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return([]*ent.MediaFile{
				{ID: 5, Path: "/lib/gone.mkv", MissingSince: &since},
				{ID: 6, Path: "/lib/here.mkv"},
			}, nil).Once()

		Expect(w.runImport(context.Background(), 1)).To(MatchError(ErrMovieHasFile))
	})

	It("replaces a file that sits at the replacement's own path", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		old := filepath.Join(libDir, "Flick (2024)", "Flick.mkv")
		Expect(os.MkdirAll(filepath.Dir(old), 0o755)).To(Succeed())
		Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
		rec := fixtureRecord(1, 10, src, 0)
		rec.ReplaceMode = downloadrecord.ReplaceModeAll

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return([]*ent.MediaFile{{ID: 5, Path: old}}, nil).Once()
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, replacingMovieFiles(5)).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
		got, err := os.ReadFile(old)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(got)).NotTo(Equal("old"))
		Expect(old + replacedSuffix).NotTo(BeAnExistingFile())
	})

	It("keeps the existing file when placing its replacement fails", func() {
		configtest.Setup(map[string]any{
			"library": map[string]any{
				"movie_path":   libDir,
				"import_mode":  "copy",
				"movie_naming": "../escape/{title}.{ext}",
				"series_path":  libDir,
			},
		})
		w = NewWorker(Deps{
			DB: storeMk, Library: library.NewImportService(), MediaServer: msMk,
		})
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		old := filepath.Join(libDir, "old.mkv")
		Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
		rec := fixtureRecord(1, 10, src, 0)
		rec.ReplaceMode = downloadrecord.ReplaceModeAll

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return([]*ent.MediaFile{{ID: 5, Path: old}}, nil).Once()

		Expect(w.runImport(context.Background(), 1)).
			To(MatchError(library.ErrUnsafePath))
		got, err := os.ReadFile(old)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(got)).To(Equal("old"))
		Expect(old + replacedSuffix).NotTo(BeAnExistingFile())
	})

	DescribeTable(
		"a replace whose record fails takes the new file back out, puts the old one back, and the retry imports",
		func(mode string, samePath bool) {
			setImportMode(libDir, mode)
			src := filepath.Join(tmp, "dl")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			srcFile := filepath.Join(src, "Flick.2024.1080p.mkv")
			rec := fixtureRecord(1, 10, src, 0)
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			rec.DownloadClientName = ""
			_, dest, err := libSvc.MovieDestination(src, rec.Edges.Movie)
			Expect(err).NotTo(HaveOccurred())
			old := filepath.Join(libDir, "old.mkv")
			if samePath {
				old = dest
			}
			Expect(os.MkdirAll(filepath.Dir(old), 0o755)).To(Succeed())
			Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Twice()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return([]*ent.MediaFile{{ID: 5, Path: old}}, nil).Twice()
			storeMk.EXPECT().
				RecordImportSuccess(mock.Anything, replacingMovieFiles(5)).
				Return(errors.New("database is locked")).Once()

			Expect(w.runImport(context.Background(), 1)).
				To(MatchError(ContainSubstring("record import success")))
			Expect(os.ReadFile(old)).To(BeEquivalentTo("old"))
			Expect(old + replacedSuffix).NotTo(BeAnExistingFile())
			Expect(os.Stat(srcFile)).To(HaveField("Size()", int64(newFileSize)))
			if !samePath {
				Expect(dest).NotTo(BeAnExistingFile())
			}

			storeMk.EXPECT().
				RecordImportSuccess(mock.Anything, replacingMovieFiles(5)).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())
			Expect(os.Stat(dest)).To(HaveField("Size()", int64(newFileSize)))
			Expect(old + replacedSuffix).NotTo(BeAnExistingFile())
			if !samePath {
				Expect(old).NotTo(BeAnExistingFile())
			}
			if mode == "move" {
				Expect(srcFile).NotTo(BeAnExistingFile())
			} else {
				Expect(srcFile).To(BeAnExistingFile())
			}
		},
		Entry("move, same path", "move", true),
		Entry("move, other path", "move", false),
		Entry("copy, same path", "copy", true),
		Entry("copy, other path", "copy", false),
		Entry("hardlink, same path", "hardlink", true),
		Entry("hardlink, other path", "hardlink", false),
	)

	Describe(
		"a replace whose record fails and whose undo is not proven safe",
		func() {
			var (
				src, srcFile, dest, old string
				rec                     *ent.DownloadRecord
			)

			// stage seeds the release and the movie's existing file, at dest when
			// samePath, else beside it.
			stage := func(mode string, samePath bool) {
				setImportMode(libDir, mode)
				src = filepath.Join(tmp, "dl")
				srcFile = filepath.Join(src, "Flick.2024.1080p.mkv")
				seedMarked(srcFile, "NEW", newFileSize)
				rec = fixtureRecord(1, 10, src, 0)
				rec.ReplaceMode = downloadrecord.ReplaceModeAll
				rec.DownloadClientName = ""
				var err error
				_, dest, err = libSvc.MovieDestination(src, rec.Edges.Movie)
				Expect(err).NotTo(HaveOccurred())
				old = filepath.Join(libDir, "old.mkv")
				if samePath {
					old = dest
				}
				seedMarked(old, "OLD", 3)
			}
			expectAttempt := func() {
				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
					Return(rec, nil).Once()
				storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
					Return([]*ent.MediaFile{{ID: 5, Path: old}}, nil).Once()
			}
			// failingWrite fails the success write after running change, which
			// stands for what happens to the source meanwhile.
			failingWrite := func(change func()) {
				storeMk.EXPECT().RecordImportSuccess(mock.Anything, mock.Anything).
					RunAndReturn(func(context.Context, db.RecordImportSuccessParams) error {
						change()
						return errors.New("database is locked")
					}).
					Once()
			}

			It(
				"keeps a moved file when a same-size file reappears at the source",
				func() {
					stage("move", false)
					expectAttempt()
					// The download client finds its file gone and preallocates it again.
					failingWrite(func() { seedMarked(srcFile, "", newFileSize) })

					err := w.runImport(context.Background(), 1)
					Expect(markOf(dest)).To(Equal("NEW"))
					Expect(markOf(srcFile)).To(Equal(""))
					Expect(markOf(old)).To(Equal("OLD"))
					Expect(err).To(MatchError(ErrReplaceNotUndone))
					Expect(err).To(MatchError(ContainSubstring(dest)))
					Expect(classify(err)).To(Equal(terminal))
				},
			)

			It(
				"keeps a hardlinked file whose source became another file of its size",
				func() {
					stage("hardlink", false)
					expectAttempt()
					failingWrite(func() {
						Expect(os.Remove(srcFile)).To(Succeed())
						seedMarked(srcFile, "", newFileSize)
					})

					err := w.runImport(context.Background(), 1)
					Expect(markOf(dest)).To(Equal("NEW"))
					Expect(markOf(old)).To(Equal("OLD"))
					Expect(err).To(MatchError(ErrReplaceNotUndone))
					Expect(classify(err)).To(Equal(terminal))
				},
			)

			It(
				"fails terminally on a refused undo, and a retry leaves the set-aside original alone",
				func() {
					stage("copy", true)
					expectAttempt()
					// The source changes size under the import.
					failingWrite(func() {
						Expect(os.Truncate(srcFile, newFileSize+1)).To(Succeed())
					})

					first := w.runImport(context.Background(), 1)
					Expect(markOf(dest)).To(Equal("NEW"))
					Expect(markOf(dest + replacedSuffix)).To(Equal("OLD"))

					// A retry by hand finds the original still set aside.
					expectAttempt()
					storeMk.EXPECT().
						RecordImportSuccess(mock.Anything, mock.Anything).
						Return(errors.New("database is locked")).
						Maybe()
					retry := w.runImport(context.Background(), 1)
					Expect(markOf(dest)).To(Equal("NEW"))
					Expect(markOf(dest + replacedSuffix)).To(Equal("OLD"))

					Expect(first).To(MatchError(ErrReplaceNotUndone))
					Expect(
						first,
					).To(MatchError(ContainSubstring(dest + replacedSuffix)))
					Expect(classify(first)).To(Equal(terminal))
					Expect(retry).To(MatchError(ErrAsideExists))
					Expect(classify(retry)).To(Equal(terminal))
				},
			)

			It(
				"removes nothing when the release was already in place through an alias",
				func() {
					setImportMode(libDir, "hardlink")
					rec = fixtureRecord(1, 10, "", 0)
					rec.DownloadClientName = ""
					dest := filepath.Join(libDir, "Flick (2024)", "Flick.mkv")
					seedMarked(dest, "NEW", newFileSize)
					// The download folder is an alias of the movie's library folder.
					alias := filepath.Join(tmp, "dl")
					Expect(os.Symlink(filepath.Dir(dest), alias)).To(Succeed())
					rec.SavePath = filepath.Join(alias, filepath.Base(dest))

					storeMk.EXPECT().
						FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
						Return(rec, nil).Once()
					storeMk.EXPECT().
						ListMediaFilesByMovieID(mock.Anything, uint32(10)).
						Return(nil, nil).
						Once()
					storeMk.EXPECT().
						RecordImportSuccess(mock.Anything, mock.Anything).
						Return(errors.New("database is locked")).
						Once()

					Expect(w.runImport(context.Background(), 1)).
						To(MatchError(ContainSubstring("record import success")))
					Expect(markOf(dest)).To(Equal("NEW"))
				},
			)
		},
	)

	Describe("a file left set aside by an earlier attempt", func() {
		var (
			src, srcFile, dest string
			rec                *ent.DownloadRecord
		)
		BeforeEach(func() {
			src = filepath.Join(tmp, "dl")
			srcFile = filepath.Join(src, "Flick.2024.1080p.mkv")
			seedMarked(srcFile, "NEW", newFileSize)
			rec = fixtureRecord(1, 10, src, 0)
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			rec.DownloadClientName = ""
			var err error
			_, dest, err = libSvc.MovieDestination(src, rec.Edges.Movie)
			Expect(err).NotTo(HaveOccurred())
		})
		// expectAttempt has the movie's row track a file of size at dest.
		expectAttempt := func(size int64) {
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return([]*ent.MediaFile{{ID: 5, Path: dest, Size: size}}, nil).Once()
		}

		It("puts the tracked original back and replaces it", func() {
			// The import was stopped after setting the original aside and
			// before the transfer ended.
			seedMarked(dest+replacedSuffix, "OLD", 3)
			expectAttempt(3)
			storeMk.EXPECT().
				RecordImportSuccess(mock.Anything, replacingMovieFiles(5)).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())
			Expect(markOf(dest)).To(Equal("NEW"))
			Expect(dest + replacedSuffix).NotTo(BeAnExistingFile())
		})

		It("leaves the original at its path when the replace fails again", func() {
			seedMarked(dest+replacedSuffix, "OLD", 3)
			expectAttempt(3)
			storeMk.EXPECT().
				RecordImportSuccess(mock.Anything, replacingMovieFiles(5)).
				Return(errors.New("database is locked")).Once()

			Expect(w.runImport(context.Background(), 1)).
				To(MatchError(ContainSubstring("record import success")))
			Expect(markOf(dest)).To(Equal("OLD"))
			Expect(dest + replacedSuffix).NotTo(BeAnExistingFile())
			Expect(markOf(srcFile)).To(Equal("NEW"))
		})

		It("puts the tracked original back before a hold", func() {
			seedMarked(dest+replacedSuffix, "OLD", 3)
			expectAttempt(3)
			prober := mockffmpeg.NewMockProber(GinkgoT())
			prober.EXPECT().Available().Return(true)
			prober.EXPECT().Probe(mock.Anything, mock.Anything).Return(&ffmpeg.Info{
				VideoCodec: "h264", Width: 720, Height: 800,
				DurationSec: 5400, Container: "matroska",
			}, nil)
			wp := NewWorker(Deps{
				DB: storeMk, Library: libSvc, MediaServer: msMk, Prober: prober,
			})
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(1), mock.Anything).
				Return(nil).Once()

			Expect(wp.runImport(context.Background(), 1)).To(MatchError(errHeld))
			Expect(markOf(dest)).To(Equal("OLD"))
			Expect(dest + replacedSuffix).NotTo(BeAnExistingFile())
			Expect(markOf(srcFile)).To(Equal("NEW"))
		})

		It("stops when the leftover's size is not the tracked file's", func() {
			seedMarked(dest+replacedSuffix, "OLD", 3)
			expectAttempt(4)

			err := w.runImport(context.Background(), 1)
			Expect(markOf(dest + replacedSuffix)).To(Equal("OLD"))
			Expect(dest).NotTo(BeAnExistingFile())
			Expect(markOf(srcFile)).To(Equal("NEW"))
			expectLeftoverNamed(
				err,
				dest+replacedSuffix,
				"its original path is free",
			)
		})

		It("stops a plain grab over a row marked missing", func() {
			rec.ReplaceMode = downloadrecord.ReplaceModeNone
			old := filepath.Join(libDir, "Flick (2024)", "Flick.2160p.REMUX.mkv")
			seedMarked(old+replacedSuffix, "ORIG", 4)
			since := time.Now()
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return([]*ent.MediaFile{
					{ID: 5, Path: old, Size: 4, MissingSince: &since},
				}, nil).
				Once()

			err := w.runImport(context.Background(), 1)
			Expect(markOf(old + replacedSuffix)).To(Equal("ORIG"))
			Expect(old).NotTo(BeAnExistingFile())
			Expect(dest).NotTo(BeAnExistingFile())
			expectLeftoverNamed(err, old+replacedSuffix, "its original path is free")
		})

		It("stops a plain episode grab over a row marked missing", func() {
			season, eps := buildShow()
			epSrc := filepath.Join(tmp, "ep", "Show.S01E01.1080p.mkv")
			seedMarked(epSrc, "NEW", newFileSize)
			old := filepath.Join(libDir, "Show", "Show S1E1.REMUX.mkv")
			seedMarked(old+replacedSuffix, "ORIG", 4)
			since := time.Now()
			epRec := episodeRecord(3, epSrc, season, eps[0])
			epRec.DownloadClientName = ""
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(3)).
				Return(epRec, nil).Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(&ent.MediaFile{ID: 8, Path: old, Size: 4, MissingSince: &since}, nil).
				Once()

			err := w.runImport(context.Background(), 3)
			Expect(markOf(old + replacedSuffix)).To(Equal("ORIG"))
			Expect(old).NotTo(BeAnExistingFile())
			Expect(markOf(epSrc)).To(Equal("NEW"))
			expectLeftoverNamed(err, old+replacedSuffix, "its original path is free")
		})

		It("puts a single episode's tracked original back and replaces it", func() {
			season, eps := buildShow()
			epSrc := filepath.Join(tmp, "ep", "Show.S01E01.1080p.mkv")
			seedMarked(epSrc, "NEW", newFileSize)
			old := filepath.Join(libDir, "Show", "Show S1E1.REMUX.mkv")
			seedMarked(old+replacedSuffix, "ORIG", 4)
			epRec := episodeRecord(3, epSrc, season, eps[0])
			epRec.ReplaceMode = downloadrecord.ReplaceModeUpgrades
			epRec.DownloadClientName = ""
			_, epDest, err := libSvc.EpisodeDestination(
				epSrc, season.Edges.TvShow, 1, eps[0])
			Expect(err).NotTo(HaveOccurred())
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(3)).
				Return(epRec, nil).Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(&ent.MediaFile{ID: 8, Path: old, Size: 4}, nil).Once()
			// By the write the original is set aside again and the release
			// placed, as in a replace that found the original at its path.
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, replacingEpisodeFiles(8)).
				RunAndReturn(func(context.Context, db.RecordEpisodeImportSuccessParams) error {
					Expect(markOf(old + replacedSuffix)).To(Equal("ORIG"))
					Expect(markOf(epDest)).To(Equal("NEW"))
					return nil
				}).
				Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 3)).To(Succeed())
			Expect(markOf(epDest)).To(Equal("NEW"))
			Expect(old).NotTo(BeAnExistingFile())
			Expect(old + replacedSuffix).NotTo(BeAnExistingFile())
		})

		It(
			"names a moved release's leftover at another path rather than missing media",
			func() {
				setImportMode(libDir, "move")
				// The import was stopped after the move: the release sits
				// untracked at its own path, the original aside at another.
				old := filepath.Join(libDir, "old.mkv")
				seedMarked(old+replacedSuffix, "OLD", 3)
				Expect(os.MkdirAll(filepath.Dir(dest), 0o755)).To(Succeed())
				Expect(os.Rename(srcFile, dest)).To(Succeed())
				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
					Return(rec, nil).Once()
				storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
					Return([]*ent.MediaFile{{ID: 5, Path: old, Size: 3}}, nil).Once()

				err := w.runImport(context.Background(), 1)
				Expect(markOf(old + replacedSuffix)).To(Equal("OLD"))
				Expect(old).NotTo(BeAnExistingFile())
				Expect(markOf(dest)).To(Equal("NEW"))
				expectLeftoverNamed(
					err,
					old+replacedSuffix,
					"its original path is free",
				)
			},
		)

		It(
			"stops a moved release's next attempt before it looks for the source",
			func() {
				setImportMode(libDir, "move")
				// The import was stopped after the move: the release sits
				// untracked at the original's path, the original beside it.
				seedMarked(dest+replacedSuffix, "OLD", 3)
				Expect(os.Rename(srcFile, dest)).To(Succeed())
				expectAttempt(3)

				err := w.runImport(context.Background(), 1)
				Expect(markOf(dest)).To(Equal("NEW"))
				Expect(markOf(dest + replacedSuffix)).To(Equal("OLD"))
				expectLeftoverNamed(
					err, dest+replacedSuffix, "its original path holds another file")
			},
		)
	})

	It("records a finished transfer when shutdown cancels the import", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		rec := fixtureRecord(1, 10, src, 0)
		rec.DownloadClientName = ""
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		// The shutdown lands while the import runs, before the transfer.
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			RunAndReturn(func(context.Context, uint32) ([]*ent.MediaFile, error) {
				cancel()
				return nil, nil
			}).Once()
		storeMk.EXPECT().RecordImportSuccess(mock.Anything, mock.Anything).
			RunAndReturn(func(ctx context.Context, _ db.RecordImportSuccessParams) error {
				return ctx.Err()
			}).
			Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).Once()

		Expect(w.runImport(ctx, 1)).To(Succeed())
	})

	It("existing file without replace flag: terminal ErrMovieHasFile", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")
		rec := fixtureRecord(1, 10, src, 0)

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Twice()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return([]*ent.MediaFile{{ID: 5, Path: "/lib/old.mkv"}}, nil).Once()
		storeMk.EXPECT().
			RecordImportFailure(mock.Anything, mock.MatchedBy(func(p db.RecordImportFailureParams) bool {
				return p.Terminal && p.Attempts == 1
			})).
			Return(nil).
			Once()

		err := w.runImport(context.Background(), 1)
		Expect(err).To(MatchError(ErrMovieHasFile))
		w.handleOutcome(context.Background(), 1, err)
	})

	It("two records for one movie: only one of them transfers", func() {
		srcA := filepath.Join(tmp, "dlA")
		srcB := filepath.Join(tmp, "dlB")
		for _, d := range []string{srcA, srcB} {
			Expect(os.MkdirAll(d, 0o755)).To(Succeed())
			seedMediaFile(d, "Flick.2024.1080p.mkv")
		}

		var mu sync.Mutex
		var files []*ent.MediaFile

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(fixtureRecord(1, 10, srcA, 0), nil).Once()
		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
			Return(fixtureRecord(2, 10, srcB, 0), nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			RunAndReturn(func(context.Context, uint32) ([]*ent.MediaFile, error) {
				mu.Lock()
				defer mu.Unlock()
				return files, nil
			}).Twice()
		storeMk.EXPECT().RecordImportSuccess(mock.Anything, mock.Anything).
			RunAndReturn(func(_ context.Context, p db.RecordImportSuccessParams) error {
				mu.Lock()
				defer mu.Unlock()
				files = append(files, &ent.MediaFile{ID: 5, Path: p.File.Path})
				return nil
			})
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil)
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil)

		errs := make(chan error, 2)
		var wg sync.WaitGroup
		for _, id := range []uint32{1, 2} {
			wg.Go(func() { errs <- w.runImport(context.Background(), id) })
		}
		wg.Wait()
		close(errs)

		failed := 0
		for err := range errs {
			if err != nil {
				Expect(err).To(MatchError(ErrMovieHasFile))
				failed++
			}
		}
		Expect(failed).To(Equal(1))
		Expect(files).To(HaveLen(1))
	})

	It("retryable error increments attempts, does not flip movie to failed", func() {
		rec := fixtureRecord(1, 10, filepath.Join(tmp, "nope"), 0)

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Twice()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return(nil, nil).Once()
		storeMk.EXPECT().
			RecordImportFailure(mock.Anything, mock.MatchedBy(func(p db.RecordImportFailureParams) bool {
				return p.RecordID == 1 && !p.Terminal && p.Attempts == 1
			})).
			Return(nil).
			Once()

		err := w.runImport(context.Background(), 1)
		Expect(err).To(HaveOccurred())
		w.handleOutcome(context.Background(), 1, err)
	})

	It("terminal error (ErrMultipleMedia) flips to failed on attempt 1", func() {
		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "a.mkv")
		seedMediaFile(src, "b.mkv")
		rec := fixtureRecord(1, 10, src, 0)

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Twice()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return(nil, nil).Once()
		storeMk.EXPECT().
			RecordImportFailure(mock.Anything, mock.MatchedBy(func(p db.RecordImportFailureParams) bool {
				return p.Terminal && p.Attempts == 1
			})).
			Return(nil).
			Once()

		err := w.runImport(context.Background(), 1)
		Expect(err).To(MatchError(library.ErrMultipleMedia))
		w.handleOutcome(context.Background(), 1, err)
	})

	It("retry exhaustion: attempts at MaxAttempts-1 + 1 flips to failed", func() {
		rec := fixtureRecord(1, 10, filepath.Join(tmp, "nope"), 2)

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Twice()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
			Return(nil, nil).Once()
		storeMk.EXPECT().
			RecordImportFailure(mock.Anything, mock.MatchedBy(func(p db.RecordImportFailureParams) bool {
				return p.Terminal && p.Attempts == 3
			})).
			Return(nil).
			Once()

		err := w.runImport(context.Background(), 1)
		Expect(err).To(HaveOccurred())
		w.handleOutcome(context.Background(), 1, err)
	})

	It("ctx cancel mid-run leaves state untouched", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		w.handleOutcome(ctx, 1, context.Canceled)
	})

	It("media server refresh failure does not fail the import", func() {
		src := filepath.Join(tmp, "dl2")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.mkv")
		rec := fixtureRecord(2, 11, src, 0)

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
			Return(rec, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(11)).
			Return(nil, nil).Once()
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, mock.Anything).
			Return(nil).
			Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(errors.New("boom")).
			Once()

		Expect(w.runImport(context.Background(), 2)).To(Succeed())
	})

	It("AllowedDownloadRoots non-empty + save_path outside = terminal", func() {
		config.Get().Library.AllowedDownloadRoots = []string{"/safe"}

		rec := fixtureRecord(3, 12, "/unsafe/path", 0)
		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(3)).
			Return(rec, nil).Twice()
		storeMk.EXPECT().
			RecordImportFailure(mock.Anything, mock.MatchedBy(func(p db.RecordImportFailureParams) bool {
				return p.Terminal
			})).
			Return(nil).
			Once()

		err := w.runImport(context.Background(), 3)
		Expect(err).To(MatchError(ErrPathNotAllowed))
		w.handleOutcome(context.Background(), 3, err)
	})

	It("AllowedDownloadRoots: a sibling sharing the prefix is refused", func() {
		config.Get().Library.AllowedDownloadRoots = []string{"/safe"}

		rec := fixtureRecord(4, 12, "/safe-evil/path", 0)
		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(4)).
			Return(rec, nil).Once()

		Expect(w.runImport(context.Background(), 4)).
			To(MatchError(ErrPathNotAllowed))
	})

	It("Enqueue dedupe: an in-flight ID is coalesced, not queued twice", func() {
		w.mu.Lock()
		w.inFlight[7] = struct{}{}
		w.mu.Unlock()
		w.Enqueue(7)
		Expect(w.ch).To(BeEmpty())

		w.mu.Lock()
		_, pending := w.requeue[7]
		w.mu.Unlock()
		Expect(pending).To(BeTrue())
	})

	// A hold writes status=held and only then unwinds to the delete that
	// clears inFlight. A resolve landing in that gap reads the record as held,
	// flips it back to importing and enqueues — and must not be dropped as a
	// duplicate, which would park the record at importing until the
	// import_scan tick.
	It("Enqueue during the tail of an import still runs an import", func() {
		configtest.Setup(map[string]any{
			"library": map[string]any{
				"movie_path":           libDir,
				"import_mode":          "copy",
				"import_max_attempts":  3,
				"keep_torrent_seeding": true,
				"movie_naming":         "{title} ({year})/{title}.{ext}",
				"series_path":          libDir,
				"series_naming":        "{title}/{title} S{season}E{episode}.{ext}",
				"probe":                map[string]any{"always_ask": true},
			},
		})

		src := filepath.Join(tmp, "dl")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Flick.2024.1080p.mkv")

		bypassed := fixtureRecord(5, 15, src, 0)
		bypassed.VerificationBypassed = true

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(5)).
			Return(fixtureRecord(5, 15, src, 0), nil).Once()
		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(5)).
			Return(bypassed, nil).Once()
		storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(15)).
			Return(nil, nil).Times(2)
		storeMk.EXPECT().
			HoldDownloadRecord(mock.Anything, uint32(5), mock.Anything).
			RunAndReturn(func(context.Context, uint32, []schema.HoldReason) error {
				w.Enqueue(5)
				return nil
			}).Once()

		imported := make(chan struct{})
		storeMk.EXPECT().
			RecordImportSuccess(mock.Anything, mock.Anything).
			RunAndReturn(func(context.Context, db.RecordImportSuccessParams) error {
				close(imported)
				return nil
			}).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() { w.Start(ctx); close(stopped) }()
		DeferCleanup(func() {
			cancel()
			Eventually(stopped).WithTimeout(time.Second).Should(BeClosed())
		})

		w.Enqueue(5)
		Eventually(imported).WithTimeout(5 * time.Second).Should(BeClosed())
	})

	It("Start returns once ctx is canceled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { w.Start(ctx); close(done) }()

		cancel()
		Eventually(done).WithTimeout(time.Second).Should(BeClosed())
	})

	It("Enqueue after shutdown is a no-op, not a panic", func() {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { w.Start(ctx); close(done) }()

		cancel()
		Eventually(done).WithTimeout(time.Second).Should(BeClosed())

		Expect(func() { w.Enqueue(99) }).NotTo(Panic())
		Expect(w.ch).To(BeEmpty())
	})

	It("Scan picks up importing rows and calls Enqueue for each", func() {
		storeMk.EXPECT().ListImportingDownloadRecords(mock.Anything).
			Return([]*ent.DownloadRecord{{ID: 42}, {ID: 43}}, nil).Once()
		Expect(w.Scan(context.Background())).To(Succeed())

		Eventually(func() int { return len(w.ch) }).
			WithTimeout(100 * time.Millisecond).
			Should(Equal(2))
	})

	It(
		"single-episode record imports the file + marks the episode available",
		func() {
			season, eps := buildShow()
			src := filepath.Join(tmp, "ep")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.mkv")
			rec := episodeRecord(1, src, season, eps[0])

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).
				Once()
			storeMk.EXPECT().
				FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(nil, &ent.NotFoundError{}).Once()
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
					return p.RecordID == 1 && p.EpisodeID == eps[0].ID &&
						!p.QueueTranscode
				})).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())
		},
	)

	It(
		"queues a transcode job when the show's profile is transcode-eligible",
		func() {
			configtest.Setup(map[string]any{
				"library": map[string]any{
					"movie_path":           libDir,
					"import_mode":          "copy",
					"import_max_attempts":  3,
					"keep_torrent_seeding": true,
					"movie_naming":         "{title} ({year})/{title}.{ext}",
					"series_path":          libDir,
					"series_naming":        "{title}/{title} S{season}E{episode}.{ext}",
				},
				"transcoding": map[string]any{"enabled": true},
				"quality_profiles": []map[string]any{{
					"name": "hd", "preferred_resolution": "1080p",
					"min_resolution": "720p",
					"transcode": map[string]any{
						"to": map[string]any{
							"container": "mkv", "video_codec": "hevc",
							"preset": "medium", "audio_codec": "aac",
						},
					},
				}},
				"movie_quality_default_profile":  "hd",
				"series_quality_default_profile": "hd",
			})
			season, eps := buildShow()
			src := filepath.Join(tmp, "ep-transcode")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.mkv")
			rec := episodeRecord(1, src, season, eps[0])

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).
				Once()
			storeMk.EXPECT().
				FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(nil, &ent.NotFoundError{}).Once()
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
					return p.RecordID == 1 && p.EpisodeID == eps[0].ID &&
						p.QueueTranscode
				})).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), 1)).To(Succeed())
		},
	)

	It("existing episode file + replace flag: replaced then imported", func() {
		season, eps := buildShow()
		src := filepath.Join(tmp, "ep-r")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S01E01.1080p.mkv")
		old := filepath.Join(libDir, "old-ep.mkv")
		Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
		rec := episodeRecord(
			1,
			filepath.Join(src, "Show.S01E01.1080p.mkv"),
			season,
			eps[0],
		)
		rec.ReplaceMode = downloadrecord.ReplaceModeAll

		storeMk.EXPECT().
			FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().
			FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
			Return(&ent.MediaFile{ID: 8, Path: old}, nil).Once()
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, replacingEpisodeFiles(8)).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
		Expect(old).NotTo(BeAnExistingFile())
	})

	It(
		"a moved episode whose record fails goes back to its source, the old file to its path",
		func() {
			setImportMode(libDir, "move")
			season, eps := buildShow()
			src := filepath.Join(tmp, "ep-r")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.mkv")
			srcFile := filepath.Join(src, "Show.S01E01.1080p.mkv")
			show := season.Edges.TvShow
			_, old, err := libSvc.EpisodeDestination(srcFile, show, 1, eps[0])
			Expect(err).NotTo(HaveOccurred())
			Expect(os.MkdirAll(filepath.Dir(old), 0o755)).To(Succeed())
			Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
			rec := episodeRecord(1, srcFile, season, eps[0])
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			rec.DownloadClientName = ""

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().
				FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(&ent.MediaFile{ID: 8, Path: old}, nil).Once()
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, replacingEpisodeFiles(8)).
				Return(errors.New("database is locked")).Once()

			Expect(w.runImport(context.Background(), 1)).
				To(MatchError(ContainSubstring("record episode import success")))
			Expect(os.ReadFile(old)).To(BeEquivalentTo("old"))
			Expect(old + replacedSuffix).NotTo(BeAnExistingFile())
			Expect(os.Stat(srcFile)).To(HaveField("Size()", int64(newFileSize)))
		},
	)

	It("existing episode file without replace: terminal ErrEpisodeHasFile", func() {
		season, eps := buildShow()
		src := filepath.Join(tmp, "ep-n")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S01E01.1080p.mkv")
		rec := episodeRecord(
			1,
			filepath.Join(src, "Show.S01E01.1080p.mkv"),
			season,
			eps[0],
		)

		storeMk.EXPECT().
			FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Twice()
		storeMk.EXPECT().
			FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
			Return(&ent.MediaFile{ID: 8, Path: "/lib/old-ep.mkv"}, nil).Once()
		storeMk.EXPECT().
			RecordImportFailure(mock.Anything, mock.MatchedBy(func(p db.RecordImportFailureParams) bool {
				return p.Terminal && p.Attempts == 1
			})).
			Return(nil).Once()

		err := w.runImport(context.Background(), 1)
		Expect(err).To(MatchError(ErrEpisodeHasFile))
		w.handleOutcome(context.Background(), 1, err)
	})

	It("a missing episode file does not stop an import without replace", func() {
		season, eps := buildShow()
		src := filepath.Join(tmp, "ep-n")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S01E01.1080p.mkv")
		rec := episodeRecord(
			1,
			filepath.Join(src, "Show.S01E01.1080p.mkv"),
			season,
			eps[0],
		)
		since := time.Now()

		storeMk.EXPECT().
			FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
			Return(rec, nil).Once()
		storeMk.EXPECT().
			FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
			Return(&ent.MediaFile{
				ID: 8, Path: filepath.Join(libDir, "gone.mkv"), MissingSince: &since,
			}, nil).Once()
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, replacingEpisodeFiles(8)).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 1)).To(Succeed())
	})

	It("season pack matches each file to its episode + records both", func() {
		season, eps := buildShow()
		src := filepath.Join(tmp, "pack")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S01E01.1080p.mkv")
		seedMediaFile(src, "Show.S01E02.1080p.mkv")
		rec := episodeRecord(2, src, season, eps[0])

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
			Return(rec, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, mock.Anything).
			Return(nil, &ent.NotFoundError{}).Twice()
		recorded := map[uint32]bool{}
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
				recorded[p.EpisodeID] = true
				return p.RecordID == 2 && !p.QueueTranscode && p.KeepRecord
			})).
			Return(nil).Twice()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 2)).To(Succeed())
		Expect(recorded).To(HaveKey(eps[0].ID))
		Expect(recorded).To(HaveKey(eps[1].ID))
	})

	// A special's release names its file by title; beside an extra, nothing
	// in it carries a number to match on.
	It("files a special's title-named file under its anchor", func() {
		season, eps := buildShow()
		season.Number = 0
		eps[0].Title = "The Lost Night"
		eps[1].Title = "Gag Reel"
		src := filepath.Join(tmp, "special")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.The.Lost.Night.1080p.mkv")
		seedMediaFile(src, "Show.The.Lost.Night.Deleted.Scenes.1080p.mkv")
		rec := episodeRecord(6, src, season, eps[0])
		rec.Edges.Episodes = []*ent.Episode{eps[0]}

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(6)).
			Return(rec, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
			Return(nil, &ent.NotFoundError{}).Once()
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
				return p.RecordID == 6 && p.EpisodeID == eps[0].ID
			})).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 6)).To(Succeed())
	})

	// A pack of several specials goes by number: one of them carrying the
	// anchor's title under its own number is not the anchor.
	It("files a pack of specials by number, whatever title a file carries", func() {
		season, eps := buildShow()
		season.Number = 0
		eps[0].Title = "The Lost Night"
		eps[1].Title = "Gag Reel"
		src := filepath.Join(tmp, "specials")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S00E01.1080p.mkv")
		seedMediaFile(src, "Show.S00E02.The.Lost.Night.1080p.mkv")
		rec := episodeRecord(7, src, season, eps[0])
		rec.Edges.Episodes = eps

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(7)).
			Return(rec, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, mock.Anything).
			Return(nil, &ent.NotFoundError{}).Twice()
		recorded := map[uint32]bool{}
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
				recorded[p.EpisodeID] = true
				return p.RecordID == 7
			})).
			Return(nil).Twice()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 7)).To(Succeed())
		Expect(recorded).To(HaveKey(eps[0].ID))
		Expect(recorded).To(HaveKey(eps[1].ID))
	})

	// Only a special is matched by title: a regular episode's title in a
	// file name files nothing.
	It("matches no file by title for a regular episode", func() {
		season, eps := buildShow()
		eps[0].Title = "The Lost Night"
		src := filepath.Join(tmp, "regular")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.The.Lost.Night.1080p.mkv")
		seedMediaFile(src, "Show.S01E02.1080p.mkv")
		rec := episodeRecord(8, src, season, eps[0])
		rec.Edges.Episodes = []*ent.Episode{eps[0]}

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(8)).
			Return(rec, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
			Return(nil, &ent.NotFoundError{}).Once()
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
				return p.RecordID == 8 && p.EpisodeID == eps[1].ID
			})).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 8)).To(Succeed())
	})

	Describe("a season pack whose later file fails", func() {
		var (
			ctx                context.Context
			entClient          *ent.Client
			store              db.Store
			show               *ent.TVShow
			e01, e02           *ent.Episode
			src                string
			srcE01, srcE02     string
			destE01, destE02   string
			dlMk               *mockdl.MockDownloader
			flaky              *failingEpisodeWrite
			recordStatus       func(id uint32) downloadrecord.Status
			episodeStatus      func(id uint32) episode.Status
			newPack            func(mode downloadrecord.ReplaceMode) *ent.DownloadRecord
			attemptsOf         func(id uint32) uint8
			episodeFileCreated func(id uint32) time.Time
		)
		BeforeEach(func() {
			ctx = context.Background()
			entClient = dbtest.SetupTestDB(ctx)
			DeferCleanup(entClient.Close)
			store = db.New(entClient)

			var err error
			show, err = store.CreateTVShow(ctx, db.CreateTVShowParams{
				Title: "Show", Year: 2024, TvdbID: 4243,
				Seasons: []db.SeasonSeed{{Number: 1, Episodes: []db.EpisodeSeed{
					{Number: 1, Title: "One"}, {Number: 2, Title: "Two"},
				}}},
			})
			Expect(err).NotTo(HaveOccurred())
			for _, e := range show.Edges.Seasons[0].Edges.Episodes {
				if e.Number == 1 {
					e01 = e
				} else {
					e02 = e
				}
			}
			src = filepath.Join(tmp, "pack")
			srcE01 = filepath.Join(src, "Show.S01E01.1080p.mkv")
			srcE02 = filepath.Join(src, "Show.S01E02.1080p.mkv")
			seedMarked(srcE01, "E01", newFileSize)
			seedMarked(srcE02, "E02", newFileSize)
			_, destE01, err = libSvc.EpisodeDestination(srcE01, show, 1, e01)
			Expect(err).NotTo(HaveOccurred())
			_, destE02, err = libSvc.EpisodeDestination(srcE02, show, 1, e02)
			Expect(err).NotTo(HaveOccurred())

			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).Maybe()
			dlMk = mockdl.NewMockDownloader(GinkgoT())
			dlMk.EXPECT().ListTorrentFiles(mock.Anything, "qbit", "packhash").
				Return(nil, errors.New("not listed")).Maybe()
			flaky = &failingEpisodeWrite{Store: store, episodeID: e02.ID, times: 1}
			w = NewWorker(Deps{
				DB: flaky, Library: libSvc, MediaServer: msMk, Download: dlMk,
			})

			newPack = func(mode downloadrecord.ReplaceMode) *ent.DownloadRecord {
				GinkgoHelper()
				rec, err := store.CreateDownloadRecord(
					ctx,
					db.CreateDownloadRecordParams{
						Title: "Show.S01.1080p", Size: 1, TorrentHash: "packhash",
						Status:    downloadrecord.StatusImporting,
						EpisodeID: e01.ID, EpisodeIDs: []uint32{e02.ID},
						SavePath:           src,
						DownloadClientName: "qbit",
					},
				)
				Expect(err).NotTo(HaveOccurred())
				entClient.DownloadRecord.UpdateOneID(rec.ID).
					SetReplaceMode(mode).ExecX(ctx)
				entClient.Episode.Update().
					SetStatus(episode.StatusImporting).ExecX(ctx)
				return rec
			}
			recordStatus = func(id uint32) downloadrecord.Status {
				return entClient.DownloadRecord.GetX(ctx, id).Status
			}
			attemptsOf = func(id uint32) uint8 {
				return entClient.DownloadRecord.GetX(ctx, id).ImportAttempts
			}
			episodeStatus = func(id uint32) episode.Status {
				return entClient.Episode.GetX(ctx, id).Status
			}
			episodeFileCreated = func(id uint32) time.Time {
				return entClient.MediaFile.Query().
					Where(mediafile.HasEpisodeWith(episode.ID(id))).
					OnlyX(ctx).CreateTime
			}
		})

		It(
			"counts the attempt, keeps a moved pack's torrent, and files the file left under its own episode",
			func() {
				setImportMode(libDir, "move")
				oldE01 := filepath.Join(libDir, "old-e01.mkv")
				seedMarked(oldE01, "OLD1", 4)
				seedMarked(destE02, "OLD2", 4)
				entClient.MediaFile.Create().SetPath(oldE01).SetSize(4).
					SetEpisodeID(e01.ID).SaveX(ctx)
				entClient.MediaFile.Create().SetPath(destE02).SetSize(4).
					SetEpisodeID(e02.ID).SaveX(ctx)
				rec := newPack(downloadrecord.ReplaceModeAll)

				By("failing on the second file: no torrent removal is expected yet")
				first := w.runImport(ctx, rec.ID)
				Expect(first).
					To(MatchError(ContainSubstring("record episode import success")))
				w.handleOutcome(ctx, rec.ID, first)
				Expect(
					recordStatus(rec.ID),
				).To(Equal(downloadrecord.StatusImporting))
				Expect(attemptsOf(rec.ID)).To(BeEquivalentTo(1))
				Expect(markOf(destE01)).To(Equal("E01"))
				Expect(markOf(srcE02)).To(Equal("E02"))
				Expect(markOf(destE02)).To(Equal("OLD2"))
				Expect(episodeStatus(e01.ID)).To(Equal(episode.StatusAvailable))

				By("retrying: the folder holds E02 alone, which is not the anchor")
				dlMk.EXPECT().RemoveTorrent(mock.Anything, "qbit", "packhash", true).
					Return(nil).Once()
				second := w.runImport(ctx, rec.ID)
				Expect(second).NotTo(HaveOccurred())
				w.handleOutcome(ctx, rec.ID, second)

				Expect(markOf(destE01)).To(Equal("E01"))
				Expect(markOf(destE02)).To(Equal("E02"))
				Expect(srcE02).NotTo(BeAnExistingFile())
				Expect(
					recordStatus(rec.ID),
				).To(Equal(downloadrecord.StatusCompleted))
				Expect(episodeStatus(e02.ID)).To(Equal(episode.StatusAvailable))
				Expect(entClient.MediaFile.Query().CountX(ctx)).To(Equal(2))
			},
		)

		It("does not replace again what its first attempt imported", func() {
			seedMarked(destE01, "OLD1", 4)
			entClient.MediaFile.Create().SetPath(destE01).SetSize(4).
				SetEpisodeID(e01.ID).SaveX(ctx)
			rec := newPack(downloadrecord.ReplaceModeAll)

			first := w.runImport(ctx, rec.ID)
			Expect(first).
				To(MatchError(ContainSubstring("record episode import success")))
			w.handleOutcome(ctx, rec.ID, first)
			Expect(recordStatus(rec.ID)).To(Equal(downloadrecord.StatusImporting))
			Expect(markOf(destE01)).To(Equal("E01"))
			created := episodeFileCreated(e01.ID)
			calls := flaky.calls[e01.ID]

			second := w.runImport(ctx, rec.ID)
			Expect(second).NotTo(HaveOccurred())

			Expect(flaky.calls[e01.ID]).To(Equal(calls))
			Expect(episodeFileCreated(e01.ID)).To(Equal(created))
			Expect(markOf(destE02)).To(Equal("E02"))
			Expect(recordStatus(rec.ID)).To(Equal(downloadrecord.StatusCompleted))
		})

		It("fails the record for good once the attempts run out", func() {
			flaky.times = 3
			rec := newPack(downloadrecord.ReplaceModeNone)

			for range 3 {
				err := w.runImport(ctx, rec.ID)
				Expect(err).To(HaveOccurred())
				w.handleOutcome(ctx, rec.ID, err)
			}

			got := entClient.DownloadRecord.GetX(ctx, rec.ID)
			Expect(got.Status).To(Equal(downloadrecord.StatusFailed))
			Expect(got.FailureReason).
				To(ContainSubstring("season pack imported"))
			// The episode that imported keeps its file; the other is searchable.
			Expect(episodeStatus(e01.ID)).To(Equal(episode.StatusAvailable))
			Expect(episodeStatus(e02.ID)).To(Equal(episode.StatusWanted))
			Expect(markOf(srcE02)).To(Equal("E02"))
		})

		It(
			"fails over a file it could not place, leaving a moved pack's torrent",
			func() {
				setImportMode(libDir, "move")
				// An untracked file sits where E02 renders.
				seedMarked(destE02, "UNT2", 4)
				rec := newPack(downloadrecord.ReplaceModeNone)
				flaky.times = 0

				err := w.runImport(ctx, rec.ID)
				Expect(err).To(MatchError(library.ErrDestExists))
				Expect(err).To(MatchError(ContainSubstring("Show.S01E02.1080p.mkv")))
				w.handleOutcome(ctx, rec.ID, err)

				// dlMk fails the spec on a RemoveTorrent: E02's source is still
				// the torrent's.
				Expect(markOf(srcE02)).To(Equal("E02"))
				Expect(markOf(destE02)).To(Equal("UNT2"))
				Expect(markOf(destE01)).To(Equal("E01"))
				Expect(recordStatus(rec.ID)).To(Equal(downloadrecord.StatusFailed))
				Expect(episodeStatus(e01.ID)).To(Equal(episode.StatusAvailable))
				Expect(episodeStatus(e02.ID)).To(Equal(episode.StatusWanted))
			},
		)

		It("completes a clean pack once and removes a moved torrent", func() {
			setImportMode(libDir, "move")
			flaky.times = 0
			rec := newPack(downloadrecord.ReplaceModeNone)
			dlMk.EXPECT().RemoveTorrent(mock.Anything, "qbit", "packhash", true).
				Return(nil).Once()

			Expect(w.runImport(ctx, rec.ID)).To(Succeed())

			Expect(flaky.completions).To(Equal(1))
			got := entClient.DownloadRecord.GetX(ctx, rec.ID)
			Expect(got.Status).To(Equal(downloadrecord.StatusCompleted))
			Expect(got.ImportedAt).NotTo(BeNil())
			Expect(episodeStatus(e01.ID)).To(Equal(episode.StatusAvailable))
			Expect(episodeStatus(e02.ID)).To(Equal(episode.StatusAvailable))
		})
	})

	Describe("a season pack beside a leftover set-aside file", func() {
		var (
			season              *ent.Season
			eps                 []*ent.Episode
			rec                 *ent.DownloadRecord
			src, srcE01, srcE02 string
			old1                string
		)
		BeforeEach(func() {
			season, eps = buildShow()
			src = filepath.Join(tmp, "pack")
			srcE01 = filepath.Join(src, "Show.S01E01.1080p.mkv")
			srcE02 = filepath.Join(src, "Show.S01E02.1080p.mkv")
			seedMarked(srcE01, "NEW1", newFileSize)
			seedMarked(srcE02, "NEW2", newFileSize)
			old1 = filepath.Join(libDir, "Show", "Show S1E1.REMUX.mkv")
			seedMarked(old1+replacedSuffix, "ORIG", 4)
			rec = episodeRecord(2, src, season, eps[0])
			rec.DownloadClientName = ""
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(rec, nil).
				Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
				Return(nil, &ent.NotFoundError{}).Once()
			// E02 has no file and imports; E01's leftover stops E01 alone.
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, recordingEpisode(eps[1].ID)).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).Once()
		})

		It(
			"leaves an episode whose row is marked missing, naming its leftover",
			func() {
				since := time.Now()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(&ent.MediaFile{ID: 8, Path: old1, Size: 4, MissingSince: &since}, nil).
					Once()

				err := w.runImport(context.Background(), 2)
				Expect(markOf(old1 + replacedSuffix)).To(Equal("ORIG"))
				Expect(old1).NotTo(BeAnExistingFile())
				Expect(markOf(srcE01)).To(Equal("NEW1"))
				expectLeftoverNamed(
					err,
					old1+replacedSuffix,
					"its original path is free",
				)
			},
		)

		It(
			"leaves an episode two of its files would take, naming its leftover once each",
			func() {
				srcE01b := filepath.Join(src, "alt", "Show.S01E01.720p.mkv")
				seedMarked(srcE01b, "NEW1B", newFileSize)
				since := time.Now()
				// The row is read once per pack file; it stays marked missing.
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(&ent.MediaFile{ID: 8, Path: old1, Size: 4, MissingSince: &since}, nil).
					Twice()

				err := w.runImport(context.Background(), 2)
				Expect(markOf(old1 + replacedSuffix)).To(Equal("ORIG"))
				Expect(old1).NotTo(BeAnExistingFile())
				Expect(markOf(srcE01)).To(Equal("NEW1"))
				Expect(markOf(srcE01b)).To(Equal("NEW1B"))
				expectLeftoverNamed(
					err,
					old1+replacedSuffix,
					"its original path is free",
				)
			},
		)
	})

	Describe("a season pack that cannot finish", func() {
		var (
			season           *ent.Season
			eps              []*ent.Episode
			rec              *ent.DownloadRecord
			srcE01, srcE02   string
			destE01, destE02 string
		)
		BeforeEach(func() {
			season, eps = buildShow()
			show := season.Edges.TvShow
			src := filepath.Join(tmp, "pack")
			srcE01 = filepath.Join(src, "Show.S01E01.1080p.mkv")
			srcE02 = filepath.Join(src, "Show.S01E02.1080p.mkv")
			seedMarked(srcE01, "NEW1", newFileSize)
			seedMarked(srcE02, "NEW2", newFileSize)
			var err error
			_, destE01, err = libSvc.EpisodeDestination(srcE01, show, 1, eps[0])
			Expect(err).NotTo(HaveOccurred())
			_, destE02, err = libSvc.EpisodeDestination(srcE02, show, 1, eps[1])
			Expect(err).NotTo(HaveOccurred())
			rec = episodeRecord(2, src, season, eps[0])
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			rec.DownloadClientName = ""
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(rec, nil).Once()
		})
		// blocked seeds an episode file whose original an earlier attempt
		// left set aside beside it.
		blocked := func(dest, mark string) {
			seedMarked(dest, mark, 4)
			seedMarked(dest+replacedSuffix, "OLD", 3)
		}
		// expectFailed has handleOutcome find the record still importing
		// after an earlier episode imported, and fail it for good.
		expectFailed := func() {
			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(rec, nil).Once()
			storeMk.EXPECT().
				RecordImportFailure(mock.Anything, mock.MatchedBy(
					func(p db.RecordImportFailureParams) bool {
						return p.RecordID == 2 && p.Terminal &&
							p.EpisodeID == eps[0].ID && p.Reason != ""
					})).
				Return(nil).Once()
		}

		It("names every set-aside file in the way when no episode imports", func() {
			blocked(destE01, "UNT1")
			blocked(destE02, "UNT2")
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(&ent.MediaFile{ID: 8, Path: destE01}, nil).Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
				Return(&ent.MediaFile{ID: 9, Path: destE02}, nil).Once()

			err := w.runImport(context.Background(), 2)
			Expect(err).To(MatchError(ErrAsideExists))
			Expect(err).To(MatchError(ContainSubstring(destE01 + replacedSuffix)))
			Expect(err).To(MatchError(ContainSubstring(destE02 + replacedSuffix)))
			Expect(classify(err)).To(Equal(terminal))
			Expect(markOf(destE01)).To(Equal("UNT1"))
			Expect(markOf(destE02 + replacedSuffix)).To(Equal("OLD"))
		})

		It(
			"keeps retrying when another episode's file failed to move aside",
			func() {
				blocked(destE01, "UNT1")
				// E02's row names a path under a regular file, which no rename
				// can reach.
				under := filepath.Join(destE01, "Show S1E2.mkv")
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(&ent.MediaFile{ID: 8, Path: destE01}, nil).Once()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
					Return(&ent.MediaFile{ID: 9, Path: under}, nil).Once()

				err := w.runImport(context.Background(), 2)
				Expect(
					err,
				).To(MatchError(ContainSubstring(destE01 + replacedSuffix)))
				Expect(err).To(MatchError(ContainSubstring(under)))
				Expect(classify(err)).To(Equal(retryable))
				Expect(markOf(destE01)).To(Equal("UNT1"))
				Expect(markOf(destE01 + replacedSuffix)).To(Equal("OLD"))
				Expect(markOf(srcE02)).To(Equal("NEW2"))
			},
		)

		It(
			"imports the other episodes and returns an error naming the one in the way",
			func() {
				blocked(destE02, "UNT2")
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(nil, &ent.NotFoundError{}).Once()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
					Return(&ent.MediaFile{ID: 9, Path: destE02}, nil).Once()
				storeMk.EXPECT().
					RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(
						func(p db.RecordEpisodeImportSuccessParams) bool {
							return p.EpisodeID == eps[0].ID
						})).
					Return(nil).Once()
				storeMk.EXPECT().
					MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
					Return(nil).Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
					Return(nil).Once()

				err := w.runImport(context.Background(), 2)
				Expect(err).To(MatchError(ErrAsideExists))
				Expect(
					err,
				).To(MatchError(ContainSubstring(destE02 + replacedSuffix)))
				Expect(markOf(destE01)).To(Equal("NEW1"))
				Expect(markOf(destE02)).To(Equal("UNT2"))
				Expect(markOf(destE02 + replacedSuffix)).To(Equal("OLD"))

				expectFailed()
				w.handleOutcome(context.Background(), 2, err)
			},
		)

		It(
			"keeps both files on a refused undo after an earlier episode was recorded",
			func() {
				seedMarked(destE02, "OLD2", 4)
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(nil, &ent.NotFoundError{}).Once()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
					Return(&ent.MediaFile{ID: 9, Path: destE02}, nil).Once()
				storeMk.EXPECT().
					RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(
						func(p db.RecordEpisodeImportSuccessParams) bool {
							return p.EpisodeID == eps[0].ID
						})).
					Return(nil).Once()
				storeMk.EXPECT().
					RecordEpisodeImportSuccess(mock.Anything, recordingEpisode(eps[1].ID, 9)).
					RunAndReturn(func(context.Context, db.RecordEpisodeImportSuccessParams) error {
						// The source changes size under the import.
						Expect(os.Truncate(srcE02, newFileSize+1)).To(Succeed())
						return errors.New("database is locked")
					}).
					Once()

				storeMk.EXPECT().
					MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
					Return(nil).Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
					Return(nil).Once()

				err := w.runImport(context.Background(), 2)
				Expect(err).To(MatchError(ErrReplaceNotUndone))
				Expect(markOf(destE02)).To(Equal("NEW2"))
				Expect(markOf(destE02 + replacedSuffix)).To(Equal("OLD2"))

				expectFailed()
				w.handleOutcome(context.Background(), 2, err)
			},
		)
	})

	It(
		"season pack moves an episode whose record fails back to its source, the old file to its path",
		func() {
			setImportMode(libDir, "move")
			season, eps := buildShow()
			show := season.Edges.TvShow
			src := filepath.Join(tmp, "pack")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.mkv")
			seedMediaFile(src, "Show.S01E02.1080p.mkv")
			srcE01 := filepath.Join(src, "Show.S01E01.1080p.mkv")
			srcE02 := filepath.Join(src, "Show.S01E02.1080p.mkv")
			_, destE01, err := libSvc.EpisodeDestination(srcE01, show, 1, eps[0])
			Expect(err).NotTo(HaveOccurred())
			_, destE02, err := libSvc.EpisodeDestination(srcE02, show, 1, eps[1])
			Expect(err).NotTo(HaveOccurred())
			// E01's old file sits elsewhere, E02's where its new one renders.
			oldE01 := filepath.Join(libDir, "old-e01.mkv")
			oldE02 := destE02
			for _, o := range []string{oldE01, oldE02} {
				Expect(os.MkdirAll(filepath.Dir(o), 0o755)).To(Succeed())
				Expect(os.WriteFile(o, []byte("old"), 0o644)).To(Succeed())
			}
			rec := episodeRecord(2, src, season, eps[0])
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			rec.DownloadClientName = ""

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(rec, nil).
				Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(&ent.MediaFile{ID: 8, Path: oldE01}, nil).Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
				Return(&ent.MediaFile{ID: 9, Path: oldE02}, nil).Once()
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, recordingEpisode(eps[0].ID, 8)).
				Return(nil).Once()
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, recordingEpisode(eps[1].ID, 9)).
				Return(errors.New("database is locked")).Once()
			// E01 is in the library whatever became of E02.
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 2)).
				To(MatchError(ContainSubstring("record episode import success")))
			// E01 was recorded: its new file stays, its old one is gone.
			Expect(os.Stat(destE01)).To(HaveField("Size()", int64(newFileSize)))
			Expect(srcE01).NotTo(BeAnExistingFile())
			Expect(oldE01).NotTo(BeAnExistingFile())
			Expect(oldE01 + replacedSuffix).NotTo(BeAnExistingFile())
			// E02 was not: its new file is back in the pack, its old one in place.
			Expect(os.ReadFile(oldE02)).To(BeEquivalentTo("old"))
			Expect(oldE02 + replacedSuffix).NotTo(BeAnExistingFile())
			Expect(os.Stat(srcE02)).To(HaveField("Size()", int64(newFileSize)))
		},
	)

	It("multi-season pack imports a file from a season past its anchor's", func() {
		season, eps := buildShow()
		show := season.Edges.TvShow
		s3e1 := &ent.Episode{ID: 301, Number: 1}
		s3 := &ent.Season{ID: 13, Number: 3}
		s3.Edges.Episodes = []*ent.Episode{s3e1}
		s3.Edges.TvShow = show
		s3e1.Edges.Season = s3
		show.Edges.Seasons = append(show.Edges.Seasons, s3)
		src := filepath.Join(tmp, "integrale")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S01E01.1080p.mkv")
		seedMediaFile(src, "Show.S03E01.1080p.mkv")
		rec := episodeRecord(5, src, season, eps[0])

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(5)).
			Return(rec, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, mock.Anything).
			Return(nil, &ent.NotFoundError{}).Twice()
		recorded := map[uint32]bool{}
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
				recorded[p.EpisodeID] = true
				return p.RecordID == 5
			})).
			Return(nil).Twice()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 5)).To(Succeed())
		Expect(recorded).To(HaveKey(eps[0].ID))
		Expect(recorded).To(HaveKey(s3e1.ID))
	})

	It("season pack records one series imported event for the whole pack", func() {
		ctx := context.Background()
		entClient := dbtest.SetupTestDB(ctx)
		DeferCleanup(entClient.Close)
		events.Register(entClient)

		season, eps := buildShow()
		// The event hangs off a real row: the show the fixture describes has to
		// exist for the media_events foreign key to hold.
		row := entClient.TVShow.Create().
			SetTitle("Show").SetYear(2024).SetTvdbID(4242).SaveX(ctx)
		season.Edges.TvShow.ID = row.ID

		src := filepath.Join(tmp, "pack-one-event")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S01E01.1080p.mkv")
		seedMediaFile(src, "Show.S01E02.1080p.mkv")
		rec := episodeRecord(2, src, season, eps[0])
		rec.Title = "Show.S01.1080p.WEB-DL-X"

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
			Return(rec, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, mock.Anything).
			Return(nil, &ent.NotFoundError{}).Twice()
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, mock.Anything).
			Return(nil).Twice()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).Once()

		Expect(w.runImport(ctx, 2)).To(Succeed())

		evs := entClient.MediaEvent.Query().
			Where(mediaevent.TypeEQ(mediaevent.Type(events.TypeImported))).
			WithTvShow().
			AllX(ctx)
		Expect(evs).To(HaveLen(1))
		Expect(evs[0].Edges.TvShow.ID).To(Equal(row.ID))
		Expect(evs[0].Payload).To(
			HaveKeyWithValue("episodes", BeNumerically("==", 2)),
		)
		Expect(evs[0].Payload).To(HaveKeyWithValue("source", "pack"))
		Expect(evs[0].Payload).To(
			HaveKeyWithValue("release_title", "Show.S01.1080p.WEB-DL-X"),
		)
		Expect(evs[0].Payload).To(HaveKeyWithValue(
			"seasons", ConsistOf(BeNumerically("==", 1)),
		))
	})

	It(
		"season pack queues transcode jobs when the show's profile is eligible",
		func() {
			configtest.Setup(map[string]any{
				"library": map[string]any{
					"movie_path":           libDir,
					"import_mode":          "copy",
					"import_max_attempts":  3,
					"keep_torrent_seeding": true,
					"movie_naming":         "{title} ({year})/{title}.{ext}",
					"series_path":          libDir,
					"series_naming":        "{title}/{title} S{season}E{episode}.{ext}",
				},
				"transcoding": map[string]any{"enabled": true},
				"quality_profiles": []map[string]any{{
					"name": "hd", "preferred_resolution": "1080p",
					"min_resolution": "720p",
					"transcode": map[string]any{
						"to": map[string]any{
							"container": "mkv", "video_codec": "hevc",
							"preset": "medium", "audio_codec": "aac",
						},
					},
				}},
				"movie_quality_default_profile":  "hd",
				"series_quality_default_profile": "hd",
			})
			season, eps := buildShow()
			src := filepath.Join(tmp, "pack-transcode")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.mkv")
			seedMediaFile(src, "Show.S01E02.1080p.mkv")
			rec := episodeRecord(2, src, season, eps[0])

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(rec, nil).
				Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, mock.Anything).
				Return(nil, &ent.NotFoundError{}).Twice()
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
					return p.RecordID == 2 && p.QueueTranscode
				})).
				Return(nil).Twice()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), 2)).To(Succeed())
		},
	)

	It("season pack skips a filed episode when replace is not requested", func() {
		season, eps := buildShow()
		src := filepath.Join(tmp, "pack-skip")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S01E01.1080p.mkv")
		seedMediaFile(src, "Show.S01E02.1080p.mkv")
		rec := episodeRecord(2, src, season, eps[0])

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
			Return(rec, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
			Return(&ent.MediaFile{ID: 8, Path: "/lib/kept.mkv"}, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
			Return(nil, &ent.NotFoundError{}).Once()
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
				return p.EpisodeID == eps[1].ID
			})).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 2)).To(Succeed())
	})

	It("season pack fills a missing episode file and skips a present one", func() {
		season, eps := buildShow()
		src := filepath.Join(tmp, "pack-missing")
		Expect(os.MkdirAll(src, 0o755)).To(Succeed())
		seedMediaFile(src, "Show.S01E01.1080p.mkv")
		seedMediaFile(src, "Show.S01E02.1080p.mkv")
		rec := episodeRecord(2, src, season, eps[0])
		since := time.Now()

		storeMk.EXPECT().FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
			Return(rec, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
			Return(&ent.MediaFile{ID: 8, Path: "/lib/kept.mkv"}, nil).Once()
		storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
			Return(&ent.MediaFile{
				ID: 9, Path: filepath.Join(libDir, "gone.mkv"), MissingSince: &since,
			}, nil).Once()
		storeMk.EXPECT().
			RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
				return p.EpisodeID == eps[1].ID &&
					slices.Equal(p.ReplacedFileIDs, []uint32{9})
			})).
			Return(nil).Once()
		storeMk.EXPECT().
			MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
			Return(nil).Once()
		storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
			Return(nil).Once()
		msMk.EXPECT().
			RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
			Return(nil).
			Once()

		Expect(w.runImport(context.Background(), 2)).To(Succeed())
	})

	Describe("import verification", func() {
		// probing returns info for every file the worker hands it; a Times(n)
		// per file would just restate len(files).
		proberReturning := func(info *ffmpeg.Info, err error) *Worker {
			GinkgoHelper()
			prober := mockffmpeg.NewMockProber(GinkgoT())
			prober.EXPECT().Available().Return(true)
			prober.EXPECT().Probe(mock.Anything, mock.Anything).Return(info, err)
			return NewWorker(Deps{
				DB: storeMk, Library: libSvc, MediaServer: msMk, Prober: prober,
			})
		}
		probed := func(width uint16, codec string) *ffmpeg.Info {
			return &ffmpeg.Info{
				VideoCodec: codec, Width: width, Height: 800,
				DurationSec: 5400, Container: "matroska",
			}
		}
		// proberFailingFor probes every file clean except basename, which reports
		// ErrUnreadable — for asserting a hold is scoped to one bad file.
		proberFailingFor := func(basename string) *Worker {
			GinkgoHelper()
			prober := mockffmpeg.NewMockProber(GinkgoT())
			prober.EXPECT().Available().Return(true)
			prober.EXPECT().Probe(mock.Anything, mock.Anything).
				RunAndReturn(func(_ context.Context, path string) (*ffmpeg.Info, error) {
					if filepath.Base(path) == basename {
						return nil, ffmpeg.ErrUnreadable
					}
					return probed(1920, "h264"), nil
				})
			return NewWorker(Deps{
				DB: storeMk, Library: libSvc, MediaServer: msMk, Prober: prober,
			})
		}

		It("holds a movie whose file is below the claimed resolution", func() {
			src := filepath.Join(tmp, "dl")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			rec := fixtureRecord(1, 10, src, 0)
			wp := proberReturning(probed(1280, "h264"), nil)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(1), mock.MatchedBy(
					func(rs []schema.HoldReason) bool {
						return len(rs) == 1 && rs[0].Check == "resolution"
					})).
				Return(nil).Once()

			Expect(wp.runImport(context.Background(), 1)).To(MatchError(errHeld))
		})

		It("counts a held import as held, never as succeeded", func() {
			ctx := context.Background()
			src := filepath.Join(tmp, "dl")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			rec := fixtureRecord(1, 10, src, 0)
			wp := proberReturning(probed(1280, "h264"), nil)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(1), mock.Anything).
				Return(nil).Once()

			before := outcomeCounts()
			err := wp.runImport(ctx, 1)
			Expect(err).To(MatchError(errHeld))
			// No RecordImportFailure expectation: a hold costs no attempt.
			wp.handleOutcome(ctx, 1, err)
			Expect(outcomeDelta(before)).To(Equal(map[string]int64{"held": 1}))
		})

		It("falls back to the release title for the resolution claim", func() {
			src := filepath.Join(tmp, "dl-generic")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "movie.mkv")
			rec := fixtureRecord(1, 10, src, 0)
			rec.Title = "Flick.2024.2160p.WEB-DL.x265-GRP"
			wp := proberReturning(probed(1280, "h264"), nil)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(1), mock.MatchedBy(
					func(rs []schema.HoldReason) bool {
						return len(rs) == 1 && rs[0].Check == "resolution" &&
							rs[0].Expected == "2160p" && rs[0].Actual == "720p"
					})).
				Return(nil).Once()

			Expect(wp.runImport(context.Background(), 1)).To(MatchError(errHeld))
		})

		It("holds a movie whose file will not probe", func() {
			src := filepath.Join(tmp, "dl-corrupt")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			rec := fixtureRecord(1, 10, src, 0)
			wp := proberReturning(nil, ffmpeg.ErrUnreadable)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(1), mock.MatchedBy(
					func(rs []schema.HoldReason) bool {
						return len(rs) == 1 && rs[0].Check == "corrupt"
					})).
				Return(nil).Once()

			Expect(wp.runImport(context.Background(), 1)).To(MatchError(errHeld))
		})

		It("keeps the existing movie file when the replacement is held", func() {
			src := filepath.Join(tmp, "dl-replace-held")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			old := filepath.Join(libDir, "old.mkv")
			Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
			rec := fixtureRecord(1, 10, src, 0)
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			wp := proberReturning(probed(720, "h264"), nil)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return([]*ent.MediaFile{{ID: 5, Path: old}}, nil).Once()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(1), mock.Anything).
				Return(nil).Once()

			Expect(wp.runImport(context.Background(), 1)).To(MatchError(errHeld))
			Expect(old).To(BeAnExistingFile())
		})

		It("keeps the existing episode file when the replacement is held", func() {
			season, eps := buildShow()
			src := filepath.Join(tmp, "ep-replace-held")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.mkv")
			old := filepath.Join(libDir, "old-ep.mkv")
			Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
			rec := episodeRecord(
				1,
				filepath.Join(src, "Show.S01E01.1080p.mkv"),
				season,
				eps[0],
			)
			rec.ReplaceMode = downloadrecord.ReplaceModeAll
			wp := proberReturning(probed(1280, "hevc"), nil)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().
				FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(&ent.MediaFile{ID: 8, Path: old}, nil).Once()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(1), mock.Anything).
				Return(nil).Once()

			Expect(wp.runImport(context.Background(), 1)).To(MatchError(errHeld))
			Expect(old).To(BeAnExistingFile())
		})

		It("imports a rejected file once verification is bypassed", func() {
			src := filepath.Join(tmp, "dl-bypass")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			rec := fixtureRecord(1, 10, src, 0)
			rec.VerificationBypassed = true
			wp := proberReturning(probed(1280, "h264"), nil)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().
				RecordImportSuccess(mock.Anything, mock.Anything).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).
				Once()

			Expect(wp.runImport(context.Background(), 1)).To(Succeed())
		})

		It("holds a clean movie when always_ask is on, without a prober", func() {
			configtest.Setup(map[string]any{
				"library": map[string]any{
					"movie_path":   libDir,
					"import_mode":  "copy",
					"movie_naming": "{title} ({year})/{title}.{ext}",
					"probe":        map[string]any{"always_ask": true},
				},
			})
			src := filepath.Join(tmp, "dl-ask")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Flick.2024.1080p.mkv")
			rec := fixtureRecord(1, 10, src, 0)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(1), mock.MatchedBy(
					func(rs []schema.HoldReason) bool {
						return len(rs) == 1 && rs[0].Check == "always_ask"
					})).
				Return(nil).Once()

			Expect(w.runImport(context.Background(), 1)).To(MatchError(errHeld))
		})

		It("fails, never holds, when the source file is missing", func() {
			configtest.Setup(map[string]any{
				"library": map[string]any{
					"movie_path":   libDir,
					"import_mode":  "copy",
					"movie_naming": "{title} ({year})/{title}.{ext}",
					"probe":        map[string]any{"always_ask": true},
				},
			})
			src := filepath.Join(tmp, "dl-empty")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			rec := fixtureRecord(1, 10, src, 0)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
				Return(rec, nil).Once()
			storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
				Return(nil, nil).Once()

			Expect(w.runImport(context.Background(), 1)).
				To(MatchError(library.ErrNoMedia))
		})

		It(
			"keeps the existing movie file when the replacement has no media",
			func() {
				src := filepath.Join(tmp, "dl-replace-empty")
				Expect(os.MkdirAll(src, 0o755)).To(Succeed())
				old := filepath.Join(libDir, "old.mkv")
				Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
				rec := fixtureRecord(1, 10, src, 0)
				rec.ReplaceMode = downloadrecord.ReplaceModeAll

				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
					Return(rec, nil).Once()
				storeMk.EXPECT().ListMediaFilesByMovieID(mock.Anything, uint32(10)).
					Return([]*ent.MediaFile{{ID: 5, Path: old}}, nil).Once()

				Expect(w.runImport(context.Background(), 1)).
					To(MatchError(library.ErrNoMedia))
				Expect(old).To(BeAnExistingFile())
			},
		)

		It(
			"keeps the existing episode file when the replacement has no media",
			func() {
				season, eps := buildShow()
				src := filepath.Join(tmp, "ep-replace-empty")
				Expect(os.MkdirAll(src, 0o755)).To(Succeed())
				old := filepath.Join(libDir, "old-ep.mkv")
				Expect(os.WriteFile(old, []byte("old"), 0o644)).To(Succeed())
				rec := episodeRecord(1, src, season, eps[0])
				rec.ReplaceMode = downloadrecord.ReplaceModeAll

				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, uint32(1)).
					Return(rec, nil).Once()
				storeMk.EXPECT().
					FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(&ent.MediaFile{ID: 8, Path: old}, nil).Once()

				Expect(w.runImport(context.Background(), 1)).
					To(MatchError(library.ErrNoMedia))
				Expect(old).To(BeAnExistingFile())
			},
		)

		It("holds a whole season pack when one file fails", func() {
			season, eps := buildShow()
			src := filepath.Join(tmp, "pack-held")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.mkv")
			seedMediaFile(src, "Show.S01E02.1080p.mkv")
			rec := episodeRecord(2, src, season, eps[0])
			wp := proberReturning(probed(1280, "h264"), nil)

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(rec, nil).Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, mock.Anything).
				Return(nil, &ent.NotFoundError{}).Twice()
			storeMk.EXPECT().
				HoldDownloadRecord(mock.Anything, uint32(2), mock.MatchedBy(
					func(rs []schema.HoldReason) bool {
						return len(rs) == 2 && rs[0].Check == "resolution"
					})).
				Return(nil).Once()

			Expect(wp.runImport(context.Background(), 2)).To(MatchError(errHeld))
		})

		// probedFile is an existing library file with probe results on it.
		// probed_at is what makes audio_tracks readable: without it
		// ContextFromRow reports every stream field unknown, since a zero count
		// cannot be told from a row nothing ever looked at.
		probedFile := func(id uint32, name string, tracks uint8) *ent.MediaFile {
			probed := time.Now()
			return &ent.MediaFile{
				ID:          id,
				Path:        filepath.Join(libDir, name),
				Width:       1920,
				AudioTracks: tracks,
				ProbedAt:    &probed,
			}
		}

		packProfileConfig := func() map[string]any {
			return map[string]any{
				"library": map[string]any{
					"movie_path":    libDir,
					"import_mode":   "copy",
					"series_path":   libDir,
					"series_naming": "{title}/{title} S{season}E{episode}.{ext}",
				},
				"movie_quality_default_profile":  "hd",
				"series_quality_default_profile": "hd",
				"quality_profiles": []map[string]any{{
					"name":                 "hd",
					"preferred_resolution": "1080p",
					"min_resolution":       "720p",
					"upgrade_allowed":      true,
					// multi-audio, not remux: remux is a release_title format, so
					// a file on disk cannot answer it and ReplacesFile drops it
					// from both sides. The track-count arm is what lets an
					// existing file be compared at all.
					"formats": []map[string]any{
						{"name": "multi-audio", "score": 200},
					},
				}},
			}
		}

		It("season pack replaces only the episodes it outscores", func() {
			configtest.Setup(packProfileConfig())
			season, eps := buildShow()
			src := filepath.Join(tmp, "pack-upgrades")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.MULTi.BluRay.x264-GRP.mkv")
			seedMediaFile(src, "Show.S01E02.1080p.MULTi.BluRay.x264-GRP.mkv")
			rec := episodeRecord(2, src, season, eps[0])
			rec.ReplaceMode = downloadrecord.ReplaceModeUpgrades

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(rec, nil).
				Once()
			// E01 holds a single-audio file the pack's MULTi beats; E02 already
			// holds a multi-audio one and ties.
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(probedFile(8, "Show.S01E01.1080p.WEB-DL.x264-GRP.mkv", 1), nil).
				Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
				Return(probedFile(9, "Show.S01E02.1080p.MULTi.BluRay.x264-GRP.mkv", 2), nil).
				Once()
			// Only E01's row is replaced, and only E01 is re-recorded.
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(
					func(p db.RecordEpisodeImportSuccessParams) bool {
						return p.EpisodeID == eps[0].ID &&
							slices.Equal(p.ReplacedFileIDs, []uint32{8})
					})).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).
				Once()

			Expect(w.runImport(context.Background(), 2)).To(Succeed())
		})

		It(
			"replaces a pack episode using the release title when the member filename carries no format markers",
			func() {
				configtest.Setup(packProfileConfig())
				season, eps := buildShow()
				src := filepath.Join(tmp, "pack-title-fallback")
				Expect(os.MkdirAll(src, 0o755)).To(Succeed())
				// Neither member's own name says MULTi — only the pack's
				// release title does, the way a real season-pack release is
				// usually named.
				seedMediaFile(src, "Show.S01E01.1080p.mkv")
				seedMediaFile(src, "Show.S01E02.1080p.mkv")
				rec := episodeRecord(2, src, season, eps[0])
				rec.ReplaceMode = downloadrecord.ReplaceModeUpgrades
				rec.Title = "Show.S01.1080p.MULTi.BluRay.x264-GRP"

				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
					Return(rec, nil).
					Once()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(probedFile(8, "Show.S01E01.1080p.WEB-DL.x264-GRP.mkv", 1), nil).
					Once()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
					Return(probedFile(9, "Show.S01E02.1080p.WEB-DL.x264-GRP.mkv", 1), nil).
					Once()
				recorded := map[uint32][]uint32{}
				storeMk.EXPECT().
					RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(
						func(p db.RecordEpisodeImportSuccessParams) bool {
							recorded[p.EpisodeID] = p.ReplacedFileIDs
							return p.RecordID == 2
						})).
					Return(nil).Twice()
				storeMk.EXPECT().
					MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
					Return(nil).Once()
				storeMk.EXPECT().
					CompleteSeasonPackRecord(mock.Anything, mock.Anything).
					Return(nil).
					Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
					Return(nil).
					Once()

				Expect(w.runImport(context.Background(), 2)).To(Succeed())
				Expect(recorded).To(HaveKeyWithValue(eps[0].ID, []uint32{8}))
				Expect(recorded).To(HaveKeyWithValue(eps[1].ID, []uint32{9}))
			},
		)

		It("season pack holds only on files it planned to import", func() {
			configtest.Setup(packProfileConfig())
			season, eps := buildShow()
			src := filepath.Join(tmp, "pack-hold-scope")
			Expect(os.MkdirAll(src, 0o755)).To(Succeed())
			seedMediaFile(src, "Show.S01E01.1080p.MULTi.BluRay.x264-GRP.mkv")
			seedMediaFile(src, "Show.S01E02.1080p.MULTi.BluRay.x264-GRP.mkv")
			rec := episodeRecord(2, src, season, eps[0])
			rec.ReplaceMode = downloadrecord.ReplaceModeUpgrades
			// E02 is the corrupt one, and E02 is the episode already holding a
			// multi-audio file — so nothing this import touches is bad.
			wp := proberFailingFor("Show.S01E02.1080p.MULTi.BluRay.x264-GRP.mkv")

			storeMk.EXPECT().
				FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
				Return(rec, nil).
				Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
				Return(probedFile(8, "Show.S01E01.1080p.WEB-DL.x264-GRP.mkv", 1), nil).
				Once()
			storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
				Return(probedFile(9, "Show.S01E02.1080p.MULTi.BluRay.x264-GRP.mkv", 2), nil).
				Once()
			storeMk.EXPECT().
				RecordEpisodeImportSuccess(mock.Anything, replacingEpisodeFiles(8)).
				Return(nil).Once()
			storeMk.EXPECT().
				MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
				Return(nil).Once()
			storeMk.EXPECT().CompleteSeasonPackRecord(mock.Anything, mock.Anything).
				Return(nil).Once()
			msMk.EXPECT().
				RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
				Return(nil).
				Once()

			// No HoldDownloadRecord expectation: the mock fails the spec if it fires.
			Expect(wp.runImport(context.Background(), 2)).To(Succeed())
		})

		It(
			"season pack leaves existing files alone when no profile resolves",
			func() {
				// quality_profiles is set to empty explicitly: the config loader
				// otherwise defaults it to a built-in "default" profile, which
				// would resolve and defeat the point of this spec.
				configtest.Setup(map[string]any{
					"library": map[string]any{
						"movie_path":    libDir,
						"import_mode":   "copy",
						"series_path":   libDir,
						"series_naming": "{title}/{title} S{season}E{episode}.{ext}",
					},
					"quality_profiles": []map[string]any{},
				})
				season, eps := buildShow()
				src := filepath.Join(tmp, "pack-no-profile")
				Expect(os.MkdirAll(src, 0o755)).To(Succeed())
				seedMediaFile(src, "Show.S01E01.1080p.BluRay.REMUX.x264-GRP.mkv")
				seedMediaFile(src, "Show.S01E02.1080p.BluRay.REMUX.x264-GRP.mkv")
				rec := episodeRecord(2, src, season, eps[0])
				rec.ReplaceMode = downloadrecord.ReplaceModeUpgrades

				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
					Return(rec, nil).
					Once()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(&ent.MediaFile{
						ID: 8,
						Path: filepath.Join(
							libDir,
							"Show.S01E01.1080p.WEB-DL.x264-GRP.mkv",
						),
						Width: 1920,
					}, nil).Once()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
					Return(&ent.MediaFile{
						ID: 9,
						Path: filepath.Join(
							libDir,
							"Show.S01E02.1080p.BluRay.REMUX.x264-GRP.mkv",
						),
						Width: 1920,
					}, nil).Once()

				// No RecordEpisodeImportSuccess: the mock fails the spec if it
				// fires with no profile resolved.
				Expect(
					w.runImport(context.Background(), 2),
				).To(MatchError(ErrEpisodeHasFile))
			},
		)

		It(
			"refuses to replace a pack episode whose probed resolution is above the profile's ceiling",
			func() {
				configtest.Setup(map[string]any{
					"library": map[string]any{
						"movie_path":    libDir,
						"import_mode":   "copy",
						"series_path":   libDir,
						"series_naming": "{title}/{title} S{season}E{episode}.{ext}",
					},
					"custom_formats": []map[string]any{{
						"name": "badgroup",
						"conditions": []map[string]any{{
							"type":     "release_group",
							"pattern":  `(?i)^BADGRP$`,
							"required": true,
						}},
					}},
					"movie_quality_default_profile":  "hd",
					"series_quality_default_profile": "hd",
					"quality_profiles": []map[string]any{{
						"name":                 "hd",
						"preferred_resolution": "1080p",
						"min_resolution":       "720p",
						"upgrade_allowed":      true,
						"min_score":            -2000,
						"formats": []map[string]any{
							{"name": "badgroup", "score": -1000},
						},
					}},
				})
				season, eps := buildShow()
				src := filepath.Join(tmp, "pack-out-of-band")
				Expect(os.MkdirAll(src, 0o755)).To(Succeed())
				seedMediaFile(src, "Show.S01E01.1080p.mkv")
				seedMediaFile(src, "Show.S01E02.1080p.mkv")
				rec := episodeRecord(2, src, season, eps[0])
				rec.ReplaceMode = downloadrecord.ReplaceModeUpgrades
				// The pack's naming claims 1080p, but the probe genuinely finds
				// 2160p — verification only holds on a claim the probe falls
				// short of, never one it exceeds, so this import proceeds.
				wp := proberReturning(probed(3840, "hevc"), nil)

				storeMk.EXPECT().
					FindImportingDownloadRecordByID(mock.Anything, uint32(2)).
					Return(rec, nil).
					Once()
				// E01's existing file matches a very-negative custom format, and
				// an unguarded ReplacesFile would let the incoming 0 (a rejected
				// release scores 0, same as "matched nothing") beat it.
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[0].ID).
					Return(&ent.MediaFile{
						ID: 8,
						Path: filepath.Join(
							libDir,
							"Show.S01E01.720p.WEB-DL.x264-BADGRP.mkv",
						),
					}, nil).Once()
				storeMk.EXPECT().FindMediaFileByEpisodeID(mock.Anything, eps[1].ID).
					Return(nil, &ent.NotFoundError{}).Once()
				storeMk.EXPECT().
					RecordEpisodeImportSuccess(mock.Anything, mock.MatchedBy(
						func(p db.RecordEpisodeImportSuccessParams) bool {
							return p.EpisodeID == eps[1].ID &&
								len(p.ReplacedFileIDs) == 0
						})).
					Return(nil).Once()
				storeMk.EXPECT().
					MarkRequestsAvailable(mock.Anything, mock.Anything, mock.Anything).
					Return(nil).Once()
				storeMk.EXPECT().
					CompleteSeasonPackRecord(mock.Anything, mock.Anything).
					Return(nil).
					Once()
				msMk.EXPECT().
					RefreshAll(mock.Anything, mock.Anything, libDir, mock.Anything).
					Return(nil).
					Once()

				// E01's row is named for no replacement: its file stays.
				Expect(wp.runImport(context.Background(), 2)).To(Succeed())
			},
		)
	})
})

// replacingMovieFiles matches a movie import success naming exactly ids as
// the rows it replaces.
func replacingMovieFiles(ids ...uint32) any {
	return mock.MatchedBy(func(p db.RecordImportSuccessParams) bool {
		return slices.Equal(p.ReplacedFileIDs, ids)
	})
}

// replacingEpisodeFiles is replacingMovieFiles for an episode import success.
func replacingEpisodeFiles(ids ...uint32) any {
	return mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
		return slices.Equal(p.ReplacedFileIDs, ids)
	})
}

// recordingEpisode matches the import success of episodeID naming exactly ids
// as the rows it replaces.
func recordingEpisode(episodeID uint32, ids ...uint32) any {
	return mock.MatchedBy(func(p db.RecordEpisodeImportSuccessParams) bool {
		return p.EpisodeID == episodeID && slices.Equal(p.ReplacedFileIDs, ids)
	})
}

// failingEpisodeWrite is a real store whose import success write for one
// episode fails its first times calls, as a locked database does. It counts
// the success writes per episode and the pack completions.
type failingEpisodeWrite struct {
	db.Store
	episodeID   uint32
	times       int
	calls       map[uint32]int
	completions int
}

func (s *failingEpisodeWrite) RecordEpisodeImportSuccess(
	ctx context.Context,
	p db.RecordEpisodeImportSuccessParams,
) error {
	if s.calls == nil {
		s.calls = map[uint32]int{}
	}
	s.calls[p.EpisodeID]++
	if p.EpisodeID == s.episodeID && s.times > 0 {
		s.times--
		return errors.New("database is locked")
	}
	return s.Store.RecordEpisodeImportSuccess(ctx, p)
}

func (s *failingEpisodeWrite) CompleteSeasonPackRecord(
	ctx context.Context,
	recordID uint32,
) error {
	s.completions++
	return s.Store.CompleteSeasonPackRecord(ctx, recordID)
}

// expectLeftoverNamed expects err to be the terminal ErrAsideExists naming
// the leftover aside and the state of its original path.
func expectLeftoverNamed(err error, aside, pathState string) {
	GinkgoHelper()
	Expect(err).To(MatchError(ErrAsideExists))
	Expect(err).To(MatchError(ContainSubstring(aside + ", " + pathState)))
	Expect(classify(err)).To(Equal(terminal))
}

// newFileSize is the size seedMediaFile gives a release's file.
const newFileSize = 60 << 20

// seedMarked writes a file of size whose first bytes are mark, so a spec can
// tell which file ended up where; an empty mark stands for a file of zeros.
func seedMarked(path, mark string, size int64) {
	GinkgoHelper()
	Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
	Expect(os.WriteFile(path, []byte(mark), 0o644)).To(Succeed())
	Expect(os.Truncate(path, size)).To(Succeed())
}

// markOf reads back the mark seedMarked wrote at path.
func markOf(path string) string {
	GinkgoHelper()
	f, err := os.Open(path)
	Expect(err).NotTo(HaveOccurred())
	defer f.Close()
	buf := make([]byte, 8)
	n, err := f.Read(buf)
	Expect(err).NotTo(HaveOccurred())
	return strings.TrimRight(string(buf[:n]), "\x00")
}

// setImportMode reconfigures the library the Worker specs import into with
// another transfer mode.
func setImportMode(libDir, mode string) {
	configtest.Setup(map[string]any{
		"library": map[string]any{
			"movie_path":           libDir,
			"import_mode":          mode,
			"import_max_attempts":  3,
			"keep_torrent_seeding": true,
			"movie_naming":         "{title} ({year})/{title}.{ext}",
			"series_path":          libDir,
			"series_naming":        "{title}/{title} S{season}E{episode}.{ext}",
		},
	})
}

// buildShow wires a one-season show with two episodes, with the season<->show
// and season->episodes edges populated for matcher + importer tests.
func buildShow() (*ent.Season, []*ent.Episode) {
	ep1 := &ent.Episode{ID: 101, Number: 1}
	ep2 := &ent.Episode{ID: 102, Number: 2}
	season := &ent.Season{ID: 11, Number: 1}
	season.Edges.Episodes = []*ent.Episode{ep1, ep2}
	show := &ent.TVShow{ID: 1, Title: "Show", Year: 2024, Type: tvshow.TypeStandard}
	show.Edges.Seasons = []*ent.Season{season}
	season.Edges.TvShow = show
	ep1.Edges.Season = season
	ep2.Edges.Season = season
	return season, []*ent.Episode{ep1, ep2}
}

func episodeRecord(
	id uint32,
	savePath string,
	season *ent.Season,
	ep *ent.Episode,
) *ent.DownloadRecord {
	r := &ent.DownloadRecord{
		ID:                 id,
		TorrentHash:        "hash",
		SavePath:           savePath,
		Status:             downloadrecord.StatusImporting,
		DownloadClientName: "qbit",
		ReplaceMode:        downloadrecord.ReplaceModeNone,
	}
	r.Edges.AnchorEpisode = ep
	_ = season
	return r
}

var _ = Describe("undoReplace", Label("unit", "importer"), func() {
	var dir, placed, src string

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		placed = filepath.Join(dir, "library", "Flick.mkv")
		src = filepath.Join(dir, "dl", "Flick.2024.1080p.mkv")
		Expect(os.MkdirAll(filepath.Dir(placed), 0o755)).To(Succeed())
		Expect(os.MkdirAll(filepath.Dir(src), 0o755)).To(Succeed())
		Expect(os.WriteFile(placed, []byte("new"), 0o644)).To(Succeed())
		Expect(os.WriteFile(placed+replacedSuffix, []byte("old"), 0o644)).
			To(Succeed())
	})

	It(
		"keeps a placed copy its source does not match, and the old one aside",
		func() {
			Expect(os.WriteFile(src, []byte("changed"), 0o644)).To(Succeed())

			err := undoReplace(
				context.Background(),
				src,
				library.ImportedFile{
					Path:     placed,
					Transfer: "copy",
				},
				[]string{placed},
			)

			Expect(err).To(MatchError(ErrReplaceNotUndone))
			Expect(err).To(MatchError(ContainSubstring(placed + replacedSuffix)))
			Expect(os.ReadFile(placed)).To(BeEquivalentTo("new"))
			Expect(os.ReadFile(placed + replacedSuffix)).To(BeEquivalentTo("old"))
			Expect(os.ReadFile(src)).To(BeEquivalentTo("changed"))
		},
	)

	It(
		"leads its reason with the set-aside path, within the stored 256 bytes",
		func() {
			dir := filepath.Join(dir, "data", "media", "movies",
				"Mission Impossible Dead Reckoning Part One (2023) {tmdb-575264}")
			placed := filepath.Join(
				dir,
				"Mission Impossible Dead Reckoning Part One (2023) [Bluray-2160p].mkv",
			)
			old := filepath.Join(
				dir,
				"Mission Impossible Dead Reckoning Part One (2023) [WEBDL-1080p].mkv",
			)
			src := filepath.Join(
				dir,
				"..",
				"..",
				"..",
				"torrents",
				"Mission.Impossible.Dead.Reckoning.Part.One.2023.2160p.UHD.BluRay.x265-GRP.mkv",
			)
			seedMarked(placed, "NEW", 10)
			seedMarked(old+replacedSuffix, "OLD", 3)
			seedMarked(old, "SQUAT", 5)
			seedMarked(src, "OTHER", 10)

			err := undoReplace(context.Background(), src,
				library.ImportedFile{Path: placed, Transfer: "move"}, []string{old})

			Expect(err).To(MatchError(ErrReplaceNotUndone))
			reason := err.Error()[:256]
			Expect(reason).To(ContainSubstring(old + replacedSuffix))
		},
	)

	It("removes a hardlink where the platform reports no link count", func() {
		DeferCleanup(func(count func(os.FileInfo) uint64, reported bool) {
			linkCount, linksReported = count, reported
		}, linkCount, linksReported)
		linkCount = func(os.FileInfo) uint64 { return 1 }
		linksReported = false
		Expect(os.Link(placed, src)).To(Succeed())
		Expect(os.Remove(placed + replacedSuffix)).To(Succeed())

		err := undoReplace(context.Background(), src,
			library.ImportedFile{Path: placed, Transfer: "hardlink"}, nil)

		Expect(err).NotTo(HaveOccurred())
		Expect(placed).NotTo(BeAnExistingFile())
		Expect(os.ReadFile(src)).To(BeEquivalentTo("new"))
	})

	It(
		"takes nothing out when nothing was transferred, and puts nothing over it",
		func() {
			err := undoReplace(context.Background(), placed,
				library.ImportedFile{Path: placed}, []string{placed})

			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(placed)).To(BeEquivalentTo("new"))
			Expect(os.ReadFile(placed + replacedSuffix)).To(BeEquivalentTo("old"))
		},
	)
})
