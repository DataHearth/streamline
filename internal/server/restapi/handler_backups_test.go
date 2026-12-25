package restapi

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	_ "modernc.org/sqlite"
)

var _ = Describe("Backup handlers", Label("unit"), func() {
	const (
		url    = "/api/v1/backups"
		manual = "streamline-manual-20261224231311-20261201T101112Z.db"
	)
	var app *apiKeyApp

	BeforeEach(func() {
		app = newAPIKeyApp()
		app.addMember("member@test.com")
		Expect(os.MkdirAll(app.backupDir, 0o700)).To(Succeed())
	})

	write := func(name string, data []byte) string {
		GinkgoHelper()
		p := filepath.Join(app.backupDir, name)
		Expect(os.WriteFile(p, data, 0o600)).To(Succeed())
		return p
	}
	send := func(method, path string, headers ...string) (*http.Response, []byte) {
		GinkgoHelper()
		req := app.req(method, path, app.adminKey, nil)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp := app.do(req)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp, body
	}
	list := func() BackupList {
		GinkgoHelper()
		resp, body := send(http.MethodGet, url)
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
		var out BackupList
		Expect(json.Unmarshal(body, &out)).To(Succeed())
		return out
	}

	It("refuses everyone but an admin", func() {
		p := write(manual, []byte("x"))
		for _, key := range []string{app.memberKey, app.requestOnlyKey} {
			for _, r := range [][2]string{
				{http.MethodGet, url},
				{http.MethodPost, url},
				{http.MethodGet, url + "/" + manual},
				{http.MethodDelete, url + "/" + manual},
			} {
				resp := app.do(app.req(r[0], r[1], key, nil))
				resp.Body.Close()
				Expect(
					resp.StatusCode,
				).To(Equal(http.StatusForbidden), r[0]+" "+r[1])
			}
		}
		Expect(p).To(BeAnExistingFile())
	})

	It("lists the backups newest first, with what is kept", func() {
		write(manual, []byte("12345"))
		write("streamline-scheduled-7-20261202T000000Z.db", nil)
		write(".streamline-manual-7-20261203T000000Z.db.partial", nil)
		out := list()
		Expect(out.Items).To(HaveLen(2))
		Expect(out.Items[0].Kind).To(Equal(BackupKindScheduled))
		Expect(out.Items[1]).To(Equal(Backup{
			Name:          manual,
			Kind:          BackupKindManual,
			CreatedAt:     time.Date(2026, 12, 1, 10, 11, 12, 0, time.UTC),
			SizeBytes:     5,
			SchemaVersion: 20261224231311,
		}))
		Expect(out.Run).To(BeNil())
		Expect(out.PreMigration).To(BeTrue())
		Expect(out.Retention).To(Equal(
			BackupRetention{Scheduled: 7, PreMigration: 5, Manual: 10},
		))
	})

	Describe("making one", func() {
		BeforeEach(func() {
			conn, err := sql.Open("sqlite",
				"file:"+filepath.Join(app.dataDir, "streamline.db"))
			Expect(err).NotTo(HaveOccurred())
			defer conn.Close()
			_, err = conn.Exec(`CREATE TABLE t (x INT)`)
			Expect(err).NotTo(HaveOccurred())
		})

		ended := func() BackupRun {
			GinkgoHelper()
			var run BackupRun
			Eventually(func() BackupRunState {
				run = *list().Run
				return run.State
			}, "10s", "10ms").ShouldNot(Equal(BackupRunStateRunning))
			return run
		}

		It("answers at once, refuses a second, and shows the result", func() {
			gate := make(chan struct{})
			app.freeSpace = func(string) (int64, bool) { <-gate; return 1 << 40, true }
			write(manual, nil)
			write("streamline-manual-7-20261101T000000Z.db", nil)

			resp, body := send(http.MethodPost, url)
			Expect(resp.StatusCode).To(Equal(http.StatusAccepted))
			var run BackupRun
			Expect(json.Unmarshal(body, &run)).To(Succeed())
			Expect(run.State).To(Equal(BackupRunStateRunning))

			resp, body = send(http.MethodPost, url)
			Expect(resp.StatusCode).To(Equal(http.StatusConflict))
			Expect(body).To(ContainSubstring(`"code":"backup_running"`))
			Expect(list().Run.State).To(Equal(BackupRunStateRunning))

			close(gate)
			run = ended()
			Expect(run.State).To(Equal(BackupRunStateSucceeded))
			Expect(*run.Removed).To(HaveLen(1))
			Expect((*run.Removed)[0].Name).
				To(Equal("streamline-manual-7-20261101T000000Z.db"))
			Expect(list().Items).To(ContainElement(*run.Backup))
		})

		It("gives both figures when the disk is short", func() {
			app.freeSpace = func(string) (int64, bool) { return 0, true }
			resp, _ := send(http.MethodPost, url)
			Expect(resp.StatusCode).To(Equal(http.StatusAccepted))
			run := ended()
			Expect(*run.Error).To(Equal(BackupRunErrorNoSpace))
			Expect(*run.NeededBytes).To(BeNumerically(">", 100<<20))
			Expect(*run.FreeBytes).To(BeZero(), "sent, though it is zero")
		})
	})

	Describe("downloading one", func() {
		var data []byte

		BeforeEach(func() {
			data = make([]byte, 200_000)
			_, _ = rand.Read(data)
			write(manual, data)
		})

		It("streams the file as an attachment nobody caches", func() {
			resp, body := send(http.MethodGet, url+"/"+manual)
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(bytes.Equal(body, data)).To(BeTrue())
			Expect(resp.ContentLength).To(Equal(int64(len(data))))
			Expect(
				resp.Header.Get("Content-Type"),
			).To(Equal("application/vnd.sqlite3"))
			Expect(resp.Header.Get("Content-Disposition")).
				To(Equal(`attachment; filename="` + manual + `"`))
			Expect(resp.Header.Get("Cache-Control")).To(Equal("no-store, private"))
			Expect(resp.Header.Get("Accept-Ranges")).To(Equal("bytes"))
		})

		It("resumes, and starts over when the validator is another file's", func() {
			resp, _ := send(http.MethodGet, url+"/"+manual)
			etag, modified := resp.Header.Get(
				"ETag",
			), resp.Header.Get(
				"Last-Modified",
			)
			Expect(etag).NotTo(BeEmpty())
			for _, validator := range []string{etag, modified} {
				resp, body := send(http.MethodGet, url+"/"+manual,
					"Range", "bytes=150000-", "If-Range", validator)
				Expect(resp.StatusCode).To(Equal(http.StatusPartialContent))
				Expect(resp.Header.Get("Content-Range")).
					To(Equal("bytes 150000-199999/200000"))
				Expect(bytes.Equal(body, data[150000:])).To(BeTrue())
			}
			resp, body := send(http.MethodGet, url+"/"+manual,
				"Range", "bytes=150000-", "If-Range", `"other"`)
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(body).To(HaveLen(len(data)))
			resp, _ = send(http.MethodGet, url+"/"+manual, "Range", "bytes=900000-")
			Expect(
				resp.StatusCode,
			).To(Equal(http.StatusRequestedRangeNotSatisfiable))
		})

		It("outlives the listener's write timeout, and the file's deletion", func() {
			// More than the socket buffers hold, so the server is still writing
			// when the timeout passes and when the file goes.
			data = make([]byte, 32<<20)
			_, _ = rand.Read(data)
			p := write(manual, data)
			handler := app.srv.Config.Handler
			app.srv.Close()
			app.srv = httptest.NewUnstartedServer(handler)
			app.srv.Config.WriteTimeout = 100 * time.Millisecond
			app.srv.Start()
			DeferCleanup(app.srv.Close)

			resp := app.do(
				app.req(http.MethodGet, url+"/"+manual, app.adminKey, nil),
			)
			defer resp.Body.Close()
			first := make([]byte, 1<<20)
			_, err := io.ReadFull(resp.Body, first)
			Expect(err).NotTo(HaveOccurred())
			gone, _ := send(http.MethodDelete, url+"/"+manual)
			Expect(gone.StatusCode).To(Equal(http.StatusNoContent))
			Expect(p).NotTo(BeAnExistingFile())
			time.Sleep(300 * time.Millisecond)
			rest, err := io.ReadAll(resp.Body)
			Expect(err).NotTo(HaveOccurred())
			Expect(bytes.Equal(first, data[:len(first)])).To(BeTrue())
			Expect(bytes.Equal(rest, data[len(first):])).To(BeTrue())
		})
	})

	DescribeTable("answers 404 for anything the list does not hold",
		func(name string) {
			live := filepath.Join(app.dataDir, "streamline.db")
			Expect(os.WriteFile(live, []byte("live"), 0o600)).To(Succeed())
			write(".streamline-manual-7-20261203T000000Z.db.partial", []byte("p"))
			write("notes.txt", []byte("n"))
			Expect(os.Symlink(live, filepath.Join(
				app.backupDir, "streamline-manual-7-20261204T000000Z.db",
			))).To(Succeed())
			for _, method := range []string{http.MethodGet, http.MethodDelete} {
				// Opaque, so the path is sent as written and never cleaned.
				req := app.req(method, "", app.adminKey, nil)
				req.URL.Opaque = "//" + req.URL.Host + url + "/" + name
				resp := app.do(req)
				resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNotFound), method)
			}
			Expect(live).To(BeAnExistingFile())
			Expect(filepath.Join(app.backupDir, "notes.txt")).To(BeAnExistingFile())
		},
		Entry("a backup that is gone", manual),
		Entry("a parent segment", "../streamline.db"),
		Entry("an escaped parent segment", "..%2Fstreamline.db"),
		Entry("a doubly escaped one", "..%252Fstreamline.db"),
		Entry("an absolute path", "%2Fetc%2Fpasswd"),
		Entry("a path below a valid name", manual+"%2F..%2F..%2Fstreamline.db"),
		Entry("a backslash", "..%5Cstreamline.db"),
		Entry("a partial file", ".streamline-manual-7-20261203T000000Z.db.partial"),
		Entry("another file of the folder", "notes.txt"),
		Entry("a link", "streamline-manual-7-20261204T000000Z.db"),
	)

	It("deletes a backup of every kind, once", func() {
		for _, kind := range []string{
			"scheduled", "pre-migration", "manual", "pre-restore",
		} {
			name := "streamline-" + kind + "-7-20261201T000000Z.db"
			p := write(name, nil)
			resp, _ := send(http.MethodDelete, url+"/"+name)
			Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
			Expect(p).NotTo(BeAnExistingFile())
			resp, _ = send(http.MethodDelete, url+"/"+name)
			Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
		}
	})
})
