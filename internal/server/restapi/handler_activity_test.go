package restapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/importer"
	"github.com/datahearth/streamline/internal/library/albumimport"
)

func plannedFile(path string) albumimport.Reviewed {
	var r albumimport.Reviewed
	r.Path = path
	return r
}

var _ = Describe("Handler: Activity queue/history",
	Label("unit", "server", "activity"), func() {
		var app *apiKeyApp
		BeforeEach(func() { app = newAPIKeyApp() })

		It("GET /activity/queue returns the snapshot", func() {
			app.downloads.EXPECT().Queue(mock.Anything).Return(
				download.QueueSnapshot{
					RefreshedAt: time.Now(),
					Items: []download.QueueEntry{{
						RecordID: 1, Status: "downloading", Title: "rel",
						Movie:    &ent.Movie{ID: 2, Title: "Dune"},
						Progress: 0.5, Size: 100,
					}},
				}, nil).Once()

			resp, err := http.Get(app.srv.URL + "/api/v1/activity/queue")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var body DownloadQueue
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Items).To(HaveLen(1))
			Expect(body.Items[0].Movie.Title).To(Equal("Dune"))
			Expect(body.Items[0].Status).To(Equal(QueueEntryStatus("downloading")))
		})

		It("carries the torrent hash lower-cased, omitting an empty one", func() {
			app.downloads.EXPECT().Queue(mock.Anything).Return(
				download.QueueSnapshot{
					RefreshedAt: time.Now(),
					Items: []download.QueueEntry{
						{
							RecordID:       1,
							Status:         "downloading",
							Title:          "rel",
							Movie:          &ent.Movie{ID: 2, Title: "Dune"},
							DownloadClient: "builtin",
							TorrentHash:    "ABCDEF0123456789ABCDEF0123456789ABCDEF01",
						},
						{
							RecordID: 3, Status: "downloading", Title: "magnet",
							Movie: &ent.Movie{ID: 4, Title: "Arrival"},
						},
					},
				}, nil).Once()

			resp, err := http.Get(app.srv.URL + "/api/v1/activity/queue")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			var body DownloadQueue
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Items).To(HaveLen(2))
			Expect(body.Items[0].TorrentHash).To(HaveValue(
				Equal("abcdef0123456789abcdef0123456789abcdef01")))
			Expect(body.Items[1].TorrentHash).To(BeNil())
		})

		It("names the album, the pack's artist and the book a row is for", func() {
			album := &ent.Album{ID: 24, Title: "L'Enfant sauvage"}
			album.Edges.Artist = &ent.Artist{ID: 1, Name: "Gojira"}
			pos := 3.0
			volume := &ent.Book{
				ID: 8, Title: "Tome 3", AuthorName: "Goscinny",
				SeriesPosition: &pos,
			}
			volume.Edges.Series = &ent.BookSeries{ID: 2, Title: "Astérix"}
			app.downloads.EXPECT().Queue(mock.Anything).Return(
				download.QueueSnapshot{
					RefreshedAt: time.Now(),
					Items: []download.QueueEntry{
						{RecordID: 1, Status: "held", Title: "a", Album: album},
						{
							RecordID:     2,
							Status:       "downloading",
							Title:        "b",
							Artist:       &ent.Artist{ID: 1, Name: "Gojira"},
							PackAlbumIDs: []uint32{14, 35, 8},
						},
						{
							RecordID: 3,
							Status:   "downloading",
							Title:    "c",
							Book: &ent.Book{
								ID:         7,
								Title:      "Exhalation",
								AuthorName: "Ted Chiang",
							},
						},
						{
							RecordID: 4,
							Status:   "downloading",
							Title:    "d",
							Book:     volume,
							BookKind: "audiobook",
						},
					},
				}, nil).Once()

			resp, err := http.Get(app.srv.URL + "/api/v1/activity/queue")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var body DownloadQueue
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Items).To(HaveLen(4))
			Expect(
				body.Items[0].Album,
			).To(Equal(&ActivityAlbumRef{Id: 24, Title: "L'Enfant sauvage", ArtistId: 1, ArtistName: "Gojira"}))
			Expect(body.Items[0].Artist).To(BeNil())
			Expect(
				body.Items[1].Artist,
			).To(Equal(&ActivityArtistRef{Id: 1, Name: "Gojira", AlbumCount: 3}))
			Expect(body.Items[1].Album).To(BeNil())
			Expect(
				body.Items[2].Book,
			).To(Equal(&ActivityBookRef{Id: 7, Title: "Exhalation", Author: "Ted Chiang"}))
			Expect(body.Items[2].Movie.Id).To(BeZero())
			slot := ActivityBookRefSlotAudiobook
			Expect(body.Items[3].Book).To(Equal(&ActivityBookRef{
				Id: 8, Title: "Tome 3", Author: "Goscinny", Slot: &slot,
				Series: &BookSeriesRef{Id: 2, Title: "Astérix", Number: 3},
			}))
		})

		It("carries selection fields for an applied selection", func() {
			app.downloads.EXPECT().Queue(mock.Anything).Return(
				download.QueueSnapshot{
					RefreshedAt: time.Now(),
					Items: []download.QueueEntry{{
						RecordID: 1, Status: "downloading", Title: "rel",
						Movie:          &ent.Movie{ID: 2, Title: "Dune"},
						Progress:       0.5,
						Size:           1000,
						SelectionState: string(downloadrecord.SelectionStateApplied),
						SelectedFiles:  []int{0, 2},
						SelectedBytes:  600,
					}},
				}, nil).Once()

			resp, err := http.Get(app.srv.URL + "/api/v1/activity/queue")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var body DownloadQueue
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Items).To(HaveLen(1))
			entry := body.Items[0]
			Expect(*entry.SelectionState).To(Equal(QueueEntrySelectionStateApplied))
			Expect(*entry.SelectedFilesCount).To(Equal(2))
			Expect(*entry.SelectedBytes).To(Equal(int64(600)))
			Expect(entry.Size).To(Equal(int64(1000)))
		})

		It("omits selection fields when the selection was skipped", func() {
			app.downloads.EXPECT().Queue(mock.Anything).Return(
				download.QueueSnapshot{
					RefreshedAt: time.Now(),
					Items: []download.QueueEntry{{
						RecordID: 1, Status: "downloading", Title: "rel",
						Movie:          &ent.Movie{ID: 2, Title: "Dune"},
						Progress:       0.5,
						Size:           1000,
						SelectionState: string(downloadrecord.SelectionStateSkipped),
					}},
				}, nil).Once()

			resp, err := http.Get(app.srv.URL + "/api/v1/activity/queue")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var body DownloadQueue
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Items).To(HaveLen(1))
			entry := body.Items[0]
			Expect(entry.SelectionState).To(BeNil())
			Expect(entry.SelectedFilesCount).To(BeNil())
			Expect(entry.SelectedBytes).To(BeNil())
		})

		It("DELETE /activity/queue/{id} 404s when not found", func() {
			app.downloads.EXPECT().CancelQueueItem(mock.Anything, uint32(9), false).
				Return(&ent.NotFoundError{}).Once()
			req, _ := http.NewRequest(http.MethodDelete,
				app.srv.URL+"/api/v1/activity/queue/9", nil)
			resp, err := http.DefaultClient.Do(req)
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
		})

		It("DELETE /activity/queue/{id} blocks the release when asked", func() {
			app.downloads.EXPECT().CancelQueueItem(mock.Anything, uint32(9), true).
				Return(nil).Once()
			req, _ := http.NewRequest(http.MethodDelete,
				app.srv.URL+"/api/v1/activity/queue/9?blocklist=true", nil)
			resp, err := http.DefaultClient.Do(req)
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		DescribeTable("POST /activity/history/{id}/retry refuses a record "+
			"with no files to import",
			func(rec *ent.DownloadRecord) {
				app.store.EXPECT().
					FindDownloadRecordByID(mock.Anything, uint32(4)).
					Return(rec, nil).Once()
				resp, err := http.Post(
					app.srv.URL+"/api/v1/activity/history/4/retry",
					"application/json", nil)
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusConflict))
			},
			Entry("a rejected release", &ent.DownloadRecord{
				ID: 4, Status: downloadrecord.StatusFailed,
				SavePath: "/downloads/x", Rejected: true,
			}),
			Entry("a download that never finished", &ent.DownloadRecord{
				ID: 4, Status: downloadrecord.StatusFailed,
			}),
		)

		It("POST /activity/queue/{id}/pause returns 204", func() {
			app.downloads.EXPECT().PauseQueueItem(mock.Anything, uint32(3)).
				Return(nil).Once()
			resp, err := http.Post(
				app.srv.URL+"/api/v1/activity/queue/3/pause",
				"application/json", nil)
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		})

		It("DELETE /activity/queue/{id} 409s a held record", func() {
			app.downloads.EXPECT().CancelQueueItem(mock.Anything, uint32(7), false).
				Return(download.ErrRecordHeld).Once()
			req, _ := http.NewRequest(http.MethodDelete,
				app.srv.URL+"/api/v1/activity/queue/7", nil)
			resp, err := http.DefaultClient.Do(req)
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusConflict))
		})

		It("POST /activity/queue/{id}/pause 409s a held record", func() {
			app.downloads.EXPECT().PauseQueueItem(mock.Anything, uint32(7)).
				Return(download.ErrRecordHeld).Once()
			resp, err := http.Post(
				app.srv.URL+"/api/v1/activity/queue/7/pause",
				"application/json", nil)
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusConflict))
		})

		It("POST /activity/queue/{id}/resume 409s a held record", func() {
			app.downloads.EXPECT().ResumeQueueItem(mock.Anything, uint32(7)).
				Return(download.ErrRecordHeld).Once()
			resp, err := http.Post(
				app.srv.URL+"/api/v1/activity/queue/7/resume",
				"application/json", nil)
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusConflict))
		})

		It("POST /activity/history/clear-completed returns the count", func() {
			app.downloads.EXPECT().SeedingTorrents(mock.Anything).
				Return(download.NewSeedingSet(true, nil, []string{"B", "a"})).Once()
			app.store.EXPECT().DeleteAllCompletedDownloadRecords(
				mock.Anything, []string{"a", "b"},
			).Return(4, nil).Once()
			resp, err := http.Post(
				app.srv.URL+"/api/v1/activity/history/clear-completed",
				"application/json", nil)
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var body ClearCompletedResult
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Deleted).To(Equal(4))
		})

		It(
			"POST /activity/history/clear-completed clears nothing when a client cannot be listed",
			func() {
				app.downloads.EXPECT().SeedingTorrents(mock.Anything).
					Return(download.NewSeedingSet(false, nil, nil)).Once()
				resp, err := http.Post(
					app.srv.URL+"/api/v1/activity/history/clear-completed",
					"application/json", nil)
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusServiceUnavailable))
			},
		)

		It("GET /activity/history maps records and status", func() {
			rec := &ent.DownloadRecord{
				ID: 1, Title: "rel", Status: "completed",
				Size: 10, CreateTime: time.Now(), UpdateTime: time.Now(),
				TorrentHash: "abcdef0123456789abcdef0123456789abcdef01",
			}
			rec.Edges.Movie = &ent.Movie{ID: 2, Title: "Dune"}
			app.store.EXPECT().ListDownloadHistory(
				mock.Anything, mock.AnythingOfType("int"),
				mock.AnythingOfType("string")).
				Return(&db.DownloadHistoryResult{
					Records: []*ent.DownloadRecord{rec},
				}, nil).Once()
			resp, err := http.Get(
				app.srv.URL + "/api/v1/activity/history?limit=20")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var body DownloadHistory
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Items).To(HaveLen(1))
			Expect(body.Items[0].Status).To(
				Equal(HistoryEntryStatus("completed")))
			Expect(body.Items[0].TorrentHash).To(HaveValue(
				Equal("abcdef0123456789abcdef0123456789abcdef01")))
		})

		It("GET /activity/history/{id} serves one history row", func() {
			rec := &ent.DownloadRecord{
				ID: 9, Title: "Show.S01E02.1080p", Status: "failed",
				Size: 10, CreateTime: time.Now(), UpdateTime: time.Now(),
			}
			rec.Edges.AnchorEpisode = &ent.Episode{ID: 40, Number: 2}
			rec.Edges.AnchorEpisode.Edges.Season = &ent.Season{Number: 1}
			rec.Edges.AnchorEpisode.Edges.Season.Edges.TvShow = &ent.TVShow{
				ID:    3,
				Title: "Show",
			}
			app.store.EXPECT().FindDownloadHistoryEntry(mock.Anything, uint32(9)).
				Return(rec, nil).Once()
			resp, err := http.Get(app.srv.URL + "/api/v1/activity/history/9")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var body HistoryEntry
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Id).To(Equal(uint32(9)))
			Expect(body.Status).To(Equal(HistoryEntryStatus("failed")))
			Expect(body.Episode).NotTo(BeNil())
			Expect(body.Episode.SeriesId).To(HaveValue(Equal(uint32(3))))
		})

		It(
			"GET /activity/history/{id} 404s a record the history does not hold",
			func() {
				app.store.EXPECT().
					FindDownloadHistoryEntry(mock.Anything, uint32(9)).
					Return(nil, &ent.NotFoundError{}).
					Once()
				resp, err := http.Get(app.srv.URL + "/api/v1/activity/history/9")
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
			},
		)

		It("GET /activity/history counts a pack's albums", func() {
			rec := &ent.DownloadRecord{
				ID: 1, Title: "pack", Status: "completed",
				Size: 10, CreateTime: time.Now(), UpdateTime: time.Now(),
			}
			rec.Edges.Artist = &ent.Artist{ID: 1, Name: "Gojira"}
			rec.Edges.Albums = []*ent.Album{{ID: 14}, {ID: 35}}
			app.store.EXPECT().ListDownloadHistory(
				mock.Anything, mock.AnythingOfType("int"),
				mock.AnythingOfType("string")).
				Return(&db.DownloadHistoryResult{
					Records: []*ent.DownloadRecord{rec},
				}, nil).Once()
			resp, err := http.Get(
				app.srv.URL + "/api/v1/activity/history?limit=20")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			var body DownloadHistory
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
			Expect(body.Items).To(HaveLen(1))
			Expect(body.Items[0].Artist).To(Equal(
				&ActivityArtistRef{Id: 1, Name: "Gojira", AlbumCount: 2}))
		})

		It("rejects a limit above the documented maximum", func() {
			resp, err := http.Get(
				app.srv.URL + "/api/v1/activity/history?limit=2147483647")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusBadRequest))
		})
	})

var _ = Describe("Handler: resolve held downloads",
	Label("unit", "server", "activity"), func() {
		var app *apiKeyApp
		BeforeEach(func() { app = newAPIKeyApp() })

		held := func(id uint32) *ent.DownloadRecord {
			return &ent.DownloadRecord{
				ID:                 id,
				Status:             downloadrecord.StatusHeld,
				TorrentHash:        "H",
				DownloadClientName: "qb",
			}
		}

		post := func(id uint32, action string) *http.Response {
			GinkgoHelper()
			body := strings.NewReader(`{"action":"` + action + `"}`)
			resp, err := http.Post(
				fmt.Sprintf("%s/api/v1/downloads/%d/resolve", app.srv.URL, id),
				"application/json", body)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(resp.Body.Close)
			return resp
		}

		It("import releases the record and re-enqueues it", func() {
			app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(1)).
				Return(held(1), nil).Once()
			app.store.EXPECT().
				ReleaseHeldDownloadRecord(mock.Anything, uint32(1), db.HeldChoices{}).
				Return(nil).Once()
			app.importer.EXPECT().Enqueue(uint32(1)).Once()
			app.downloads.EXPECT().ForgetQueue().Once()

			Expect(post(1, "import").StatusCode).To(Equal(http.StatusNoContent))
		})

		It(
			"regrab claims the record, then deletes the torrent with its data",
			func() {
				app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(2)).
					Return(held(2), nil).Once()
				claim := app.store.EXPECT().
					FailHeldDownloadRecord(mock.Anything, uint32(2), downloadrecord.RejectedReasonHeld, mock.Anything, true).
					Return(nil).Once()
				app.downloads.EXPECT().
					RemoveTorrent(mock.Anything, "qb", "H", true).Return(nil).Once().
					NotBefore(claim)
				app.downloads.EXPECT().ForgetQueue().Once()

				Expect(post(2, "regrab").StatusCode).To(Equal(http.StatusNoContent))
			},
		)

		It(
			"delete claims the record, then removes the torrent without requeueing",
			func() {
				app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(3)).
					Return(held(3), nil).Once()
				claim := app.store.EXPECT().
					FailHeldDownloadRecord(mock.Anything, uint32(3), downloadrecord.RejectedReasonHeld, mock.Anything, false).
					Return(nil).Once()
				app.downloads.EXPECT().
					RemoveTorrent(mock.Anything, "qb", "H", true).Return(nil).Once().
					NotBefore(claim)
				app.downloads.EXPECT().ForgetQueue().Once()

				Expect(post(3, "delete").StatusCode).To(Equal(http.StatusNoContent))
			},
		)

		It(
			"409s a delete or regrab that lost the record to a re-verify, removing nothing",
			func() {
				for _, action := range []string{"delete", "regrab"} {
					app.store.EXPECT().
						FindDownloadRecordByID(mock.Anything, uint32(4)).
						Return(held(4), nil).
						Once()
					app.store.EXPECT().
						FailHeldDownloadRecord(mock.Anything, uint32(4), downloadrecord.RejectedReasonHeld, mock.Anything, action == "regrab").
						Return(&ent.NotFoundError{}).Once()

					// No RemoveTorrent expectation: the mock fails the spec on a call.
					Expect(
						post(4, action).StatusCode,
					).To(Equal(http.StatusConflict), action)
				}
			},
		)

		It("409s an import that lost the record to a re-verify", func() {
			app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(5)).
				Return(held(5), nil).Once()
			app.store.EXPECT().
				ReleaseHeldDownloadRecord(mock.Anything, uint32(5), db.HeldChoices{}).
				Return(&ent.NotFoundError{}).Once()

			// No Enqueue expectation: nothing is sent to the importer.
			Expect(post(5, "import").StatusCode).To(Equal(http.StatusConflict))
		})

		It("409s an import of a record held for its payload's location", func() {
			// No files to import: the download monitor releases it once they
			// are found, and an import now would spend every attempt on ENOENT.
			rec := held(6)
			rec.HoldReasons = []schema.HoldReason{{
				File: "X", Check: schema.HoldCheckLocation,
				Expected: "/srv/downloads/X", Actual: "/srv/qbit/X",
			}}
			app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(6)).
				Return(rec, nil).Once()

			Expect(post(6, "import").StatusCode).To(Equal(http.StatusConflict))
		})

		It("reverify hands the record to the importer", func() {
			rec := held(10)
			app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(10)).
				Return(rec, nil).Once()
			app.reverifier.EXPECT().Reverify(mock.Anything, rec).
				Return(nil).Once()
			app.downloads.EXPECT().ForgetQueue().Once()

			Expect(post(10, "reverify").StatusCode).
				To(Equal(http.StatusNoContent))
		})

		DescribeTable("409s a reverify the importer refuses",
			func(refusal error) {
				rec := held(11)
				app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(11)).
					Return(rec, nil).Once()
				app.reverifier.EXPECT().Reverify(mock.Anything, rec).
					Return(refusal).Once()

				resp := post(11, "reverify")
				Expect(resp.StatusCode).To(Equal(http.StatusConflict))
				body, err := io.ReadAll(resp.Body)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(body)).To(ContainSubstring(refusal.Error()))
			},
			Entry("without ffprobe", importer.ErrProbeUnavailable),
			Entry("with a file ffprobe cannot read",
				fmt.Errorf("%w: a.flac: invalid data", importer.ErrProbeFailed)),
			Entry("with its files gone", importer.ErrPayloadGone),
			Entry("resolved in the meantime", importer.ErrNotHeld),
		)

		It("409s a reverify of a record held for its payload's location", func() {
			rec := held(12)
			rec.HoldReasons = []schema.HoldReason{{
				File: "X", Check: schema.HoldCheckLocation,
				Expected: "/srv/downloads/X", Actual: "/srv/qbit/X",
			}}
			app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(12)).
				Return(rec, nil).Once()

			Expect(post(12, "reverify").StatusCode).
				To(Equal(http.StatusConflict))
		})

		It("400s a reverify carrying assignments", func() {
			resp, err := http.Post(
				app.srv.URL+"/api/v1/downloads/13/resolve",
				"application/json",
				strings.NewReader(`{"action":"reverify","track_assignments":[]}`),
			)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(resp.Body.Close)
			Expect(resp.StatusCode).To(Equal(http.StatusBadRequest))
		})

		It("409s a record that is not held", func() {
			rec := held(4)
			rec.Status = downloadrecord.StatusCompleted
			app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(4)).
				Return(rec, nil).Once()

			Expect(post(4, "import").StatusCode).To(Equal(http.StatusConflict))
		})

		It("404s an unknown record", func() {
			app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(9)).
				Return(nil, &ent.NotFoundError{}).Once()

			Expect(post(9, "import").StatusCode).To(Equal(http.StatusNotFound))
		})

		It("400s an unrecognised action instead of deleting", func() {
			Expect(post(5, "cancel").StatusCode).To(Equal(http.StatusBadRequest))
		})

		Context("with chosen tracks", func() {
			plan := importer.TrackPlan{
				Files: []importer.PlannedFile{
					{Reviewed: plannedFile("/dl/a.flac")},
					{Reviewed: plannedFile("/dl/b.flac")},
				},
				Album: &ent.Album{Edges: ent.AlbumEdges{Tracks: []*ent.Track{
					{ID: 7, Title: "Wither"},
					{ID: 8, Title: "The Shattered Fortress"},
				}}},
			}
			postChoices := func(choices string) *http.Response {
				GinkgoHelper()
				resp, err := http.Post(
					app.srv.URL+"/api/v1/downloads/9/resolve",
					"application/json",
					strings.NewReader(
						`{"action":"import","replace_tracks":[7],"track_assignments":`+choices+`}`,
					),
				)
				Expect(err).NotTo(HaveOccurred())
				DeferCleanup(resp.Body.Close)
				return resp
			}

			BeforeEach(func() {
				app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(9)).
					Return(held(9), nil).Once()
				app.trackPlans.EXPECT().AlbumTrackPlan(mock.Anything, uint32(9)).
					Return(plan, nil).Once()
			})

			It("releases the record with them", func() {
				app.store.EXPECT().ReleaseHeldDownloadRecord(
					mock.Anything, uint32(9),
					db.HeldChoices{
						Tracks:  map[string]uint32{"/dl/a.flac": 8, "/dl/b.flac": 7},
						Replace: []uint32{7},
					},
				).
					Return(nil).Once()
				app.importer.EXPECT().Enqueue(uint32(9)).Once()
				app.downloads.EXPECT().ForgetQueue().Once()

				resp := postChoices(
					`[{"file":"/dl/a.flac","track_id":8},{"file":"/dl/b.flac","track_id":7}]`,
				)
				Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
			})

			DescribeTable("refuses",
				func(choices, message string) {
					resp := postChoices(choices)
					Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
					var body struct{ Code, Message string }
					Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
					Expect(body.Code).To(Equal("assignment_rejected"))
					Expect(body.Message).To(ContainSubstring(message))
				},
				Entry(
					"a file outside the download",
					`[{"file":"/etc/passwd","track_id":7}]`,
					"not a file of this download",
				),
				Entry("a track outside the album",
					`[{"file":"/dl/a.flac","track_id":99}]`, "not on this album"),
				Entry(
					"one track twice",
					`[{"file":"/dl/a.flac","track_id":7},{"file":"/dl/b.flac","track_id":7}]`,
					"two files are assigned to Wither",
				),
				Entry("nothing chosen", `[]`, "at least one file"),
				Entry(
					"a replaced track no file is on",
					`[{"file":"/dl/a.flac","track_id":8}]`,
					"no file is assigned to",
				),
			)
		})

		Context("with chosen folders", func() {
			plan := importer.FolderPlan{
				Folders: []importer.PlannedFolder{{Path: "/dl/a"}, {Path: "/dl/b"}},
				Albums: []*ent.Album{
					{ID: 7, Title: "Awake"},
					{ID: 8, Title: "Octavarium"},
				},
			}
			postChoices := func(choices string) *http.Response {
				GinkgoHelper()
				resp, err := http.Post(
					app.srv.URL+"/api/v1/downloads/9/resolve",
					"application/json",
					strings.NewReader(
						`{"action":"import","folder_assignments":`+choices+`}`,
					),
				)
				Expect(err).NotTo(HaveOccurred())
				DeferCleanup(resp.Body.Close)
				return resp
			}

			BeforeEach(func() {
				app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(9)).
					Return(held(9), nil).Once()
				app.trackPlans.EXPECT().PackFolderPlan(mock.Anything, uint32(9)).
					Return(plan, nil).Once()
			})

			It("releases the record with them", func() {
				app.store.EXPECT().ReleaseHeldDownloadRecord(
					mock.Anything, uint32(9),
					db.HeldChoices{Folders: map[string]uint32{"/dl/b": 8}},
				).
					Return(nil).Once()
				app.importer.EXPECT().Enqueue(uint32(9)).Once()
				app.downloads.EXPECT().ForgetQueue().Once()

				resp := postChoices(`[{"folder":"/dl/b","album_id":8}]`)
				Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
			})

			DescribeTable(
				"refuses",
				func(choices string) {
					Expect(postChoices(choices).StatusCode).
						To(Equal(http.StatusUnprocessableEntity))
				},
				Entry(
					"a folder outside the download",
					`[{"folder":"/etc","album_id":7}]`,
				),
				Entry(
					"another artist's album",
					`[{"folder":"/dl/a","album_id":99}]`,
				),
				Entry(
					"one album twice",
					`[{"folder":"/dl/a","album_id":7},{"folder":"/dl/b","album_id":7}]`,
				),
				Entry("nothing chosen", `[]`),
			)
		})

		It("400s a body with no action at all", func() {
			resp, err := http.Post(
				app.srv.URL+"/api/v1/downloads/6/resolve",
				"application/json", strings.NewReader(`{}`))
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(resp.Body.Close)
			Expect(resp.StatusCode).To(Equal(http.StatusBadRequest))
		})
	})
