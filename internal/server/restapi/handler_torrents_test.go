package restapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/bittorrent"
	"github.com/datahearth/streamline/internal/bittorrent/mocks"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
)

const testHash = "aabbccddeeff00112233445566778899aabbccdd"

var _ = Describe("Handler: Torrents", Label("unit", "server", "torrents"), func() {
	var app *apiKeyApp

	BeforeEach(func() {
		app = newAPIKeyApp()
	})

	It("lists torrents with live stats", func() {
		app.torrents.EXPECT().RestoreProgress().
			Return(bittorrent.RestoreProgress{}, false).Once()
		app.torrents.EXPECT().ListViews(mock.Anything).Return(
			[]bittorrent.TorrentView{{
				Hash: testHash,
				Name: "Test", Status: download.StatusSeeding,
				Progress: 1, Size: 100, Uploaded: 250, Ratio: 2.5, PeerCount: 3,
			}},
		).Once()
		app.torrents.EXPECT().PendingRemovals().Return(nil).Once()

		resp, err := http.Get(app.srv.URL + "/api/v1/torrents")
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		var list TorrentList
		Expect(json.NewDecoder(resp.Body).Decode(&list)).To(Succeed())
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Ratio).To(Equal(2.5))
		Expect(list.Items[0].Media).To(BeNil())
		Expect(list.RefreshedAt).NotTo(BeZero())
	})

	It("lists the removed torrents whose files are still on disk", func() {
		since := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
		app.torrents.EXPECT().RestoreProgress().
			Return(bittorrent.RestoreProgress{}, false).Once()
		app.torrents.EXPECT().ListViews(mock.Anything).
			Return(nil).Once()
		app.torrents.EXPECT().PendingRemovals().Return(
			[]bittorrent.PendingRemoval{{
				Hash: testHash, Name: "Test", Path: "/downloads/Test",
				Error: "permission denied", Since: since,
			}},
		).Once()

		resp, err := http.Get(app.srv.URL + "/api/v1/torrents")
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		var list TorrentList
		Expect(json.NewDecoder(resp.Body).Decode(&list)).To(Succeed())
		Expect(list.PendingRemovals).To(HaveLen(1))
		Expect(list.PendingRemovals[0].Name).To(Equal("Test"))
		Expect(list.PendingRemovals[0].Path).To(Equal("/downloads/Test"))
		Expect(*list.PendingRemovals[0].Error).To(Equal("permission denied"))
		Expect(list.PendingRemovals[0].Since).To(BeTemporally("==", since))
	})

	It("names the library title a tracked torrent is for", func() {
		app.torrents.EXPECT().RestoreProgress().
			Return(bittorrent.RestoreProgress{}, false).Once()
		app.torrents.EXPECT().ListViews(mock.Anything).Return(
			[]bittorrent.TorrentView{{
				Hash: testHash, Name: "Lamb Of God", Status: download.StatusSeeding,
				Tracked: true, ReleaseTitle: "Lamb Of God - Omens",
				Record: db.TorrentRecord{
					Title: "Lamb Of God - Omens", AlbumID: 7, AlbumArtistID: 3,
				},
			}},
		).Once()
		app.torrents.EXPECT().PendingRemovals().Return(nil).Once()

		resp, err := http.Get(app.srv.URL + "/api/v1/torrents")
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		var list TorrentList
		Expect(json.NewDecoder(resp.Body).Decode(&list)).To(Succeed())
		artist := uint32(3)
		Expect(list.Items[0].Media).To(Equal(&TorrentMedia{
			Kind: TorrentMediaKindAlbum, Id: 7, ArtistId: &artist,
		}))
	})

	It(
		"links a torrent to its download record only while Activity shows it",
		func() {
			const other = "00112233445566778899aabbccddeeff00112233"
			app.torrents.EXPECT().RestoreProgress().
				Return(bittorrent.RestoreProgress{}, false).Once()
			app.torrents.EXPECT().ListViews(mock.Anything).Return(
				[]bittorrent.TorrentView{
					{
						Hash:    testHash,
						Name:    "Demo Movie",
						Status:  download.StatusDownloading,
						Tracked: true,
						Record: db.TorrentRecord{
							Title:    "Demo Movie",
							RecordID: 42,
							MovieID:  1,
						},
					},
					// An adoption proposal: tracked, with no record Activity lists.
					{
						Hash:    other,
						Name:    "Demo Proposal",
						Status:  download.StatusSeeding,
						Tracked: true,
						Record: db.TorrentRecord{
							Title:   "Demo Proposal",
							MovieID: 2,
						},
					},
				},
			).Once()
			app.torrents.EXPECT().PendingRemovals().Return(nil).Once()

			resp, err := http.Get(app.srv.URL + "/api/v1/torrents")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var list TorrentList
			Expect(json.NewDecoder(resp.Body).Decode(&list)).To(Succeed())
			Expect(list.Items).To(HaveLen(2))
			Expect(list.Items[0].DownloadId).To(HaveValue(Equal(uint32(42))))
			Expect(list.Items[1].DownloadId).To(BeNil())
		},
	)

	It(
		"leaves the restore out of a list from an engine holding its torrents",
		func() {
			app.torrents.EXPECT().RestoreProgress().
				Return(bittorrent.RestoreProgress{}, false).Once()
			app.torrents.EXPECT().ListViews(mock.Anything).Return(nil).Once()
			app.torrents.EXPECT().PendingRemovals().Return(nil).Once()

			resp, err := http.Get(app.srv.URL + "/api/v1/torrents")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			var raw map[string]json.RawMessage
			Expect(json.NewDecoder(resp.Body).Decode(&raw)).To(Succeed())
			Expect(raw).NotTo(HaveKey("restoring"))
		},
	)

	It("reports the restore and its rows while the engine restores", func() {
		app.torrents.EXPECT().RestoreProgress().
			Return(bittorrent.RestoreProgress{Done: 120, Total: 450}, true).Once()
		app.torrents.EXPECT().ListViews(mock.Anything).Return(
			[]bittorrent.TorrentView{{
				Hash: testHash, Name: "Test",
				Status: bittorrent.StatusRestoring, Progress: 1,
			}},
		).Once()
		app.torrents.EXPECT().PendingRemovals().Return(nil).Once()

		resp, err := http.Get(app.srv.URL + "/api/v1/torrents")
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		var list TorrentList
		Expect(json.NewDecoder(resp.Body).Decode(&list)).To(Succeed())
		Expect(list.Restoring).To(Equal(
			&TorrentRestoreProgress{Done: 120, Total: 450},
		))
		Expect(list.Items).To(HaveLen(1))
		Expect(list.Items[0].Status).To(Equal(TorrentInfoStatusRestoring))
	})

	It("adds a torrent from a magnet link", func() {
		app.torrents.EXPECT().AddTorrent(mock.Anything, download.TorrentSource{
			Magnet: "magnet:?xt=urn:btih:" + testHash,
		}).Return(testHash, nil).Once()

		resp, err := http.Post(app.srv.URL+"/api/v1/torrents",
			"application/json", strings.NewReader(
				`{"magnet": "magnet:?xt=urn:btih:`+testHash+`"}`,
			))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusCreated))
		var res TorrentAddResult
		Expect(json.NewDecoder(resp.Body).Decode(&res)).To(Succeed())
		Expect(res.Hash).To(Equal(testHash))
	})

	It("rejects an add with both magnet and torrent", func() {
		resp, err := http.Post(app.srv.URL+"/api/v1/torrents",
			"application/json", strings.NewReader(
				`{"magnet": "magnet:?x", "torrent": "ZGF0YQ=="}`,
			))
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
	})

	It("forbids non-admin mutations", func() {
		app.addMember("member")
		req := app.req(http.MethodDelete,
			"/api/v1/torrents/"+testHash, "test-member-token", nil)
		resp := app.do(req)
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
	})

	It("refuses to delete the data of a torrent with no metadata", func() {
		app.torrents.EXPECT().Details(mock.Anything, testHash).
			Return(bittorrent.TorrentDetails{}, nil).Once()

		req, err := http.NewRequest(http.MethodDelete,
			app.srv.URL+"/api/v1/torrents/"+testHash+"?delete_files=true", nil)
		Expect(err).NotTo(HaveOccurred())
		resp, err := http.DefaultClient.Do(req)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusConflict))
		var body Error
		Expect(json.NewDecoder(resp.Body).Decode(&body)).To(Succeed())
		Expect(body.Code).To(HaveValue(Equal("files_unknown")))
	})

	It("blocklists the release of a torrent removed with blocklist", func() {
		app.torrents.EXPECT().RemoveTorrent(mock.Anything, testHash, false).
			Return(nil).Once()
		app.downloads.EXPECT().RejectRecordForHash(mock.Anything, testHash).
			Return(nil).Once()

		req, err := http.NewRequest(http.MethodDelete,
			app.srv.URL+"/api/v1/torrents/"+testHash+"?blocklist=true", nil)
		Expect(err).NotTo(HaveOccurred())
		resp, err := http.DefaultClient.Do(req)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
	})

	It("maps unknown hashes to 404", func() {
		app.torrents.EXPECT().Details(mock.Anything, testHash).
			Return(bittorrent.TorrentDetails{}, download.ErrTorrentNotFound).Once()
		resp, err := http.Get(app.srv.URL + "/api/v1/torrents/" + testHash)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
	})

	It("reports wanted per file from its priority", func() {
		app.torrents.EXPECT().Details(mock.Anything, testHash).
			Return(bittorrent.TorrentDetails{
				Hash: testHash, Name: "Test",
				Files: []bittorrent.FileView{
					{Index: 0, Path: "a", Priority: "normal"},
					{Index: 1, Path: "b", Priority: "skip"},
				},
			}, nil).Once()

		resp, err := http.Get(app.srv.URL + "/api/v1/torrents/" + testHash)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		var details TorrentDetails
		Expect(json.NewDecoder(resp.Body).Decode(&details)).To(Succeed())
		Expect(details.Files).To(HaveLen(2))
		Expect(details.Files[0].Wanted).To(BeTrue())
		Expect(details.Files[1].Wanted).To(BeFalse())
	})

	It("pauses a torrent via its pause subresource", func() {
		app.torrents.EXPECT().PauseTorrent(mock.Anything, testHash).
			Return(nil).Once()

		req := app.req(http.MethodPost,
			"/api/v1/torrents/"+testHash+"/pause", app.adminKey, nil)
		resp := app.do(req)
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
	})

	It("sets a single file's priority", func() {
		app.torrents.EXPECT().SetFilePriorities(mock.Anything, testHash,
			[]bittorrent.FilePriority{{Index: 0, Priority: "skip"}},
		).Return(nil).Once()

		req := app.req(http.MethodPatch,
			"/api/v1/torrents/"+testHash+"/files/0",
			app.adminKey, strings.NewReader(`{"priority": "skip"}`))
		req.Header.Set("Content-Type", "application/json")
		resp := app.do(req)
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
	})

	It("returns 404 when no builtin client is configured", func() {
		// direct StrictServer call — no engine wired. The claims stand in for
		// the middleware this call bypasses; without them the handler's own
		// admin check answers 403 before it can reach the missing engine.
		bare := New(Deps{})
		ctx := auth.ContextWithClaims(
			context.Background(),
			&auth.Claims{Role: roleAdmin},
		)
		resp, err := bare.ListTorrents(ctx, ListTorrentsRequestObject{})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(BeAssignableToTypeOf(ListTorrents404JSONResponse{}))
	})
})

var _ = Describe("SetTorrentListenPort", Label("unit", "restapi"), func() {
	// Direct StrictServer calls, matching the "returns 404 when no builtin
	// client is configured" spec already in this file: the claims stand in for
	// the middleware these calls bypass.
	adminCtx := func() context.Context {
		return auth.ContextWithClaims(
			context.Background(),
			&auth.Claims{Role: roleAdmin},
		)
	}
	body := func(port int32) SetTorrentListenPortRequestObject {
		return SetTorrentListenPortRequestObject{Body: &ListenPortUpdate{Port: port}}
	}

	It("refuses a caller with no admin claim", func() {
		// No claims at all: the handler's own admin check answers 403 before
		// it can reach the missing engine.
		resp, err := New(
			Deps{},
		).SetTorrentListenPort(context.Background(), body(43037))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(BeAssignableToTypeOf(SetTorrentListenPort403JSONResponse{}))
	})

	It("404s when no builtin engine is configured", func() {
		resp, err := New(Deps{}).SetTorrentListenPort(adminCtx(), body(43037))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(BeAssignableToTypeOf(SetTorrentListenPort404JSONResponse{}))
	})

	It("passes the port to the engine", func() {
		mgr := mocks.NewMockManager(GinkgoT())
		mgr.EXPECT().
			SetListenPort(mock.Anything, uint16(43037)).
			Return(nil).
			Once()

		resp, err := New(
			Deps{Torrents: mgr},
		).SetTorrentListenPort(adminCtx(), body(43037))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(BeAssignableToTypeOf(SetTorrentListenPort204Response{}))
	})

	It("rejects a port outside uint16 without reaching the engine", func() {
		mgr := mocks.NewMockManager(GinkgoT())

		resp, err := New(
			Deps{Torrents: mgr},
		).SetTorrentListenPort(adminCtx(), body(70000))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(BeAssignableToTypeOf(SetTorrentListenPort400JSONResponse{}))
	})

	It("400s a nil body before dereferencing it", func() {
		mgr := mocks.NewMockManager(GinkgoT())

		resp, err := New(Deps{Torrents: mgr}).SetTorrentListenPort(
			adminCtx(), SetTorrentListenPortRequestObject{},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(BeAssignableToTypeOf(SetTorrentListenPort400JSONResponse{}))
	})
})
