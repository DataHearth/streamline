package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/failover"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/media/music"

	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
)

var _ = Describe("Handler: Blocklist", Label("unit", "server"), func() {
	var app *apiKeyApp

	BeforeEach(func() { app = newAPIKeyApp() })

	call := func(method, path string) *http.Response {
		GinkgoHelper()
		req, err := http.NewRequest(method, app.srv.URL+"/api/v1"+path, nil)
		Expect(err).NotTo(HaveOccurred())
		resp, err := http.DefaultClient.Do(req)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(resp.Body.Close)
		return resp
	}

	It("lists each entry as its history record", func() {
		at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
		rec := &ent.DownloadRecord{
			ID: 4, Title: "Rel", Status: downloadrecord.StatusFailed,
			Rejected: true, RejectedAt: &at,
			RejectedReason: downloadrecord.RejectedReasonHeld,
		}
		rec.Edges.Movie = &ent.Movie{ID: 2, Title: "The Glass Harbour"}
		app.store.EXPECT().
			ListBlockedDownloadRecords(mock.Anything, uint32(10), uint32(10)).
			Return([]*ent.DownloadRecord{rec}, 11, nil).Once()

		resp := call(http.MethodGet, "/activity/blocklist?page=2&limit=10")
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		var body BlockedReleaseList
		Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
		Expect(body.Total).To(BeEquivalentTo(11))
		Expect(body.Items).To(HaveLen(1))
		Expect(body.Items[0].BlockedAt).To(HaveValue(Equal(at)))
		Expect(body.Items[0].BlockedReason).
			To(HaveValue(Equal(HistoryEntryBlockedReasonHeld)))
		Expect(body.Items[0].Retryable).To(BeFalse())
	})

	It("refuses a page or a limit out of range", func() {
		for _, q := range []string{"page=0", "limit=0", "limit=101"} {
			Expect(call(http.MethodGet, "/activity/blocklist?"+q).StatusCode).
				To(Equal(http.StatusBadRequest), q)
		}
	})

	DescribeTable("POST /activity/history/{id}/block",
		func(find, block error, want int) {
			app.store.EXPECT().FindDownloadRecordByID(mock.Anything, uint32(4)).
				Return(&ent.DownloadRecord{ID: 4}, find).Once()
			if find == nil {
				app.store.EXPECT().BlockDownloadRecord(mock.Anything, uint32(4)).
					Return(block).Once()
			}
			Expect(call(http.MethodPost, "/activity/history/4/block").StatusCode).
				To(Equal(want))
		},
		Entry("blocks", nil, nil, http.StatusNoContent),
		Entry("no such record", &ent.NotFoundError{}, nil, http.StatusNotFound),
		Entry("nothing to block", nil, &ent.NotFoundError{}, http.StatusConflict),
	)

	DescribeTable("DELETE /activity/blocklist/{id}",
		func(err error, want int) {
			app.store.EXPECT().UnblockDownloadRecord(mock.Anything, uint32(4)).
				Return(err).Once()
			Expect(call(http.MethodDelete, "/activity/blocklist/4").StatusCode).
				To(Equal(want))
		},
		Entry("allows", nil, http.StatusNoContent),
		Entry("not blocked", &ent.NotFoundError{}, http.StatusNotFound),
	)
})

var _ = Describe("markBlocked", Label("integration", "server"), func() {
	It("marks a release only for the item it was blocked for", func() {
		ctx := context.Background()
		client, err := db.Open(ctx, ":memory:")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { client.Close() })
		store := db.New(client)
		movie := client.Movie.Create().SetTitle("M").SetOriginalTitle("M").
			SetYear(2025).SetTmdbID(1).SaveX(ctx)
		rec, err := store.CreateDownloadRecord(ctx, db.CreateDownloadRecordParams{
			Title: "Rel.A", TorrentHash: "aa", MovieID: movie.ID,
			Status: downloadrecord.StatusCompleted,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(store.BlockDownloadRecord(ctx, rec.ID)).To(Succeed())
		srv := &Server{store: store}
		found := []indexer.SearchResult{
			{Title: "Rel.A", InfoHash: "aa"}, {Title: "Rel.B", InfoHash: "bb"},
		}

		items := srv.toSearchResults(ctx, found, movie.ID, 0)
		Expect(items[0].BlockedAt).NotTo(BeNil())
		Expect(items[1].BlockedAt).To(BeNil())
		Expect(srv.toSearchResults(ctx, found, movie.ID+1, 0)[0].BlockedAt).
			To(BeNil())
	})

	It("leaves the results unmarked when the blocklist cannot be read", func() {
		store := dbmocks.NewMockStore(GinkgoT())
		store.EXPECT().RejectedReleases(mock.Anything).
			Return(nil, errors.New("locked")).Once()
		items := []SearchResult{{Title: "Rel.A"}}
		(&Server{store: store}).markBlocked(
			context.Background(), db.BlockMovie, 1, items,
			func(int) indexer.SearchResult {
				return indexer.SearchResult{Title: "Rel.A"}
			},
		)
		Expect(items[0].BlockedAt).To(BeNil())
	})
})

var _ = Describe("Handler: ReplaceQueueItem", Label("unit", "server"), func() {
	var app *apiKeyApp

	BeforeEach(func() { app = newAPIKeyApp() })

	replace := func(key string) (*http.Response, Error) {
		GinkgoHelper()
		req, err := http.NewRequest(
			http.MethodPost, app.srv.URL+"/api/v1/activity/queue/7/replace", nil)
		Expect(err).NotTo(HaveOccurred())
		if key != "" {
			req.Header.Set("X-API-Key", key)
		}
		resp, err := http.DefaultClient.Do(req)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(resp.Body.Close)
		var body Error
		if resp.StatusCode != http.StatusOK {
			Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
		}
		return resp, body
	}

	It("answers the release that took over", func() {
		app.replacer.rec = &ent.DownloadRecord{ID: 9, Title: "New"}
		resp, _ := replace("")
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		Expect(app.replacer.asked).To(BeEquivalentTo(7))
		var body ReplacedDownloadJSONResponse
		Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
		Expect(body.Id).To(BeEquivalentTo(9))
		Expect(body.Title).To(Equal("New"))
	})

	DescribeTable("names why nothing changed",
		func(err error, status int, code string) {
			app.replacer.err = fmt.Errorf("replace: %w", err)
			resp, body := replace("")
			Expect(resp.StatusCode).To(Equal(status))
			Expect(body.Code).To(HaveValue(Equal(code)))
		},
		Entry(nil, failover.ErrNoOtherRelease, 422, "no_other_release"),
		Entry(nil, download.ErrNoSpace, 422, "grab_rejected"),
		Entry(nil, download.ErrClientFull, 422, "grab_rejected"),
		Entry(nil, music.ErrNoQualityProfile, 422, "no_quality_profile"),
		Entry(nil, book.ErrNoQualityProfile, 422, "no_quality_profile"),
		Entry(nil, failover.ErrBusy, 409, "replace_busy"),
		Entry(nil, failover.ErrNotReplaceable, 409, "not_replaceable"),
		Entry(nil, db.ErrNotDownloading, 409, "not_replaceable"),
		Entry(nil, download.ErrStillDownloading, 409, "still_downloading"),
		Entry(nil, download.ErrNotOurs, 409, "torrent_not_ours"),
		Entry(nil, &indexer.UnavailableError{Failures: []indexer.IndexerFailure{{
			Indexer: "A", Outcome: "timeout", Err: indexer.ErrUnreachable,
		}}}, 504, "indexers_unavailable"),
	)

	It("is an admin's call", func() {
		app.addMember("member")
		resp, _ := replace(app.memberKey)
		Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
		Expect(app.replacer.asked).To(BeZero())
	})
})
