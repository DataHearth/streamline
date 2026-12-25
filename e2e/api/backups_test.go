package api

import (
	"io"
	"net/http"
	"net/url"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/auth"
)

var _ = Describe("REST API backups", Label("e2e"), func() {
	type run struct {
		State  string `json:"state"`
		Backup struct {
			Name string `json:"name"`
		} `json:"backup"`
	}

	make1 := func() string {
		GinkgoHelper()
		resp := post("/api/v1/backups", adminAuth, nil)
		resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusAccepted))
		var last run
		Eventually(func() string {
			resp := get("/api/v1/backups", adminAuth)
			defer resp.Body.Close()
			var body struct {
				Run run `json:"run"`
			}
			decode(resp, &body)
			last = body.Run
			return last.State
		}).WithTimeout(10 * time.Second).WithPolling(20 * time.Millisecond).
			Should(Equal("succeeded"))
		return last.Backup.Name
	}

	mintKey := func(scope string) identity {
		GinkgoHelper()
		resp := post("/api/v1/auth/me/api-keys", adminAuth, map[string]any{
			"name": "e2e-backups-" + scope, "scope": scope,
		})
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusCreated))
		var key struct {
			RawToken string `json:"raw_token"`
		}
		decode(resp, &key)
		return identity{apiKey: key.RawToken}
	}

	// raw sends path byte for byte: net/http would clean a dot segment away.
	raw := func(method, path string, prepare func(*http.Request)) (int, []byte) {
		GinkgoHelper()
		u, err := url.Parse(baseURL)
		Expect(err).NotTo(HaveOccurred())
		req, err := http.NewRequest(method, baseURL, nil)
		Expect(err).NotTo(HaveOccurred())
		req.URL.Opaque = "//" + u.Host + path
		prepare(req)
		resp, err := httpClient.Do(req)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		Expect(err).NotTo(HaveOccurred())
		return resp.StatusCode, body
	}

	It("makes, downloads and deletes one", func() {
		name := make1()
		status, body := raw(http.MethodGet, "/api/v1/backups/"+name, adminAuth.apply)
		Expect(status).To(Equal(http.StatusOK))
		Expect(string(body[:15])).To(Equal("SQLite format 3"))

		resp := do(http.MethodDelete, "/api/v1/backups/"+name, adminAuth, nil)
		resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		status, _ = raw(http.MethodGet, "/api/v1/backups/"+name, adminAuth.apply)
		Expect(status).To(Equal(http.StatusNotFound))
	})

	It("opens to an admin's session alone, in every spelling of the path", func() {
		name := make1()
		cookie := func(id identity) func(*http.Request) {
			return func(r *http.Request) {
				r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: id.bearer})
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			}
		}
		refused := map[string]func(*http.Request){
			"read key":              mintKey("read").apply,
			"full key":              mintKey("full").apply,
			"non-admin key":         viewerAuth.apply,
			"non-admin bearer":      viewerSession.apply,
			"non-admin cookie":      cookie(viewerSession),
			"key beside the cookie": func(r *http.Request) { cookie(adminAuth)(r); viewerAuth.apply(r) },
		}
		paths := []string{
			"/api/v1/backups", "/api/v1/backups/", "/api/v1//backups",
			"/api/v1/./backups", "/api/v1/movies/../backups", "/api/v1/%62ackups",
			"/api/v1/backups/" + name, "/api/v1/backups/" + name + "/",
			"/api/v1/backups//" + name, "/api/v1/backups%2F" + name,
		}
		for who, prepare := range refused {
			key := who == "read key" || who == "full key" || who == "non-admin key"
			for _, path := range paths {
				for _, method := range []string{
					http.MethodGet, http.MethodHead, http.MethodPost, http.MethodDelete,
				} {
					status, body := raw(method, path, prepare)
					what := who + ": " + method + " " + path
					if key {
						Expect(status).To(Equal(http.StatusForbidden), what)
					} else {
						// A spelling no route has gets the web app's own page.
						if status == http.StatusOK {
							Expect(string(body)).
								To(Or(BeEmpty(), HavePrefix("<!doctype html>")), what)
						} else {
							Expect(status).To(BeElementOf(403, 404, 405), what)
						}
					}
					Expect(
						string(body),
					).NotTo(ContainSubstring("SQLite format"), what)
				}
			}
		}
		for _, prepare := range []func(*http.Request){adminAuth.apply, cookie(adminAuth)} {
			status, _ := raw(http.MethodGet, "/api/v1/backups", prepare)
			Expect(status).To(Equal(http.StatusOK))
			status, body := raw(http.MethodGet, "/api/v1/backups/"+name, prepare)
			Expect(status).To(Equal(http.StatusOK), "nothing above deleted it")
			Expect(string(body[:15])).To(Equal("SQLite format 3"))
		}
	})
})
