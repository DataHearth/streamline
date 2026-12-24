package restapi

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/restart"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

func dlClientOverride(entries ...map[string]any) map[string]any {
	return map[string]any{"download_clients": entries}
}

var _ = Describe(
	"Handler: DownloadClients",
	Label("unit", "server", "downloads"),
	func() {
		var app *apiKeyApp

		BeforeEach(func() {
			configtest.SetupFile()
			app = newAPIKeyApp()
		})

		Describe("ListDownloadClients", func() {
			It("returns empty array when none exist", func() {
				resp, err := http.Get(app.srv.URL + "/api/v1/download-clients")
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))

				var clients []DownloadClient
				Expect(json.NewDecoder(resp.Body).Decode(&clients)).To(Succeed())
				Expect(clients).To(BeEmpty())
			})

			It("returns clients with optional fields populated", func() {
				configtest.SetupFile(dlClientOverride(map[string]any{
					"name": "qbt-test", "client_type": "qbittorrent",
					"host": "localhost", "port": 8080, "auth_method": "password",
					"username": "admin", "password": "admin",
					"use_ssl": true, "priority": 5, "enabled": true,
				}))

				resp, err := http.Get(app.srv.URL + "/api/v1/download-clients")
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))

				var clients []DownloadClient
				Expect(json.NewDecoder(resp.Body).Decode(&clients)).To(Succeed())
				Expect(clients).To(HaveLen(1))
				Expect(clients[0].Name).To(Equal("qbt-test"))
				Expect(string(clients[0].ClientType)).To(Equal("qbittorrent"))
				Expect(clients[0].Username).NotTo(BeNil())
				Expect(*clients[0].Username).To(Equal("admin"))
				Expect(clients[0].PasswordSet).To(BeTrue())
				Expect(clients[0].UseSsl).NotTo(BeNil())
				Expect(*clients[0].UseSsl).To(BeTrue())
				Expect(clients[0].Priority).NotTo(BeNil())
				Expect(*clients[0].Priority).To(Equal(uint8(5)))
			})
		})

		Describe("CreateDownloadClient", func() {
			It("creates client with required fields", func() {
				body := `{"name": "qbt-min", "client_type": "qbittorrent", "host": "localhost", "port": 8080}`
				resp, err := http.Post(
					app.srv.URL+"/api/v1/download-clients",
					"application/json",
					strings.NewReader(body),
				)
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusCreated))

				var dc DownloadClient
				Expect(json.NewDecoder(resp.Body).Decode(&dc)).To(Succeed())
				Expect(dc.Name).To(Equal("qbt-min"))
				Expect(dc.Host).To(Equal("localhost"))
				Expect(dc.Port).To(Equal(uint16(8080)))

				got, ok := config.FindDownloadClient("qbt-min")
				Expect(ok).To(BeTrue())
				Expect(got.Host).To(Equal("localhost"))
			})

			It("creates client with all optional fields", func() {
				body := `{
					"name": "qbt-full",
					"client_type": "qbittorrent",
					"host": "localhost",
					"port": 8080,
					"username": "admin",
					"password": "secret",
					"use_ssl": true,
					"priority": 10,
					"enabled": false
				}`
				resp, err := http.Post(
					app.srv.URL+"/api/v1/download-clients",
					"application/json",
					strings.NewReader(body),
				)
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusCreated))

				var dc DownloadClient
				Expect(json.NewDecoder(resp.Body).Decode(&dc)).To(Succeed())
				Expect(dc.Enabled).To(BeFalse())
				Expect(dc.Username).NotTo(BeNil())
				Expect(*dc.Username).To(Equal("admin"))
				Expect(dc.PasswordSet).To(BeTrue())
			})

			It("returns 409 on duplicate name", func() {
				configtest.SetupFile(dlClientOverride(map[string]any{
					"name": "dup", "client_type": "qbittorrent",
					"host": "h", "port": 8080, "auth_method": "password",
				}))
				body := `{"name": "dup", "client_type": "qbittorrent", "host": "h2", "port": 8081}`
				resp, err := http.Post(
					app.srv.URL+"/api/v1/download-clients",
					"application/json",
					strings.NewReader(body),
				)
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusConflict))
			})
		})

		Describe("TestDownloadClient", func() {
			It("returns 404 when client does not exist", func() {
				app.downloads.EXPECT().
					TestByName(mock.Anything, "ghost").
					Return(nil, config.ErrDownloadClientNotFound).
					Once()

				req := app.req(http.MethodPost,
					"/api/v1/download-clients/ghost/test", "", nil)
				resp := app.do(req)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
			})

			It("returns 200 when client is reachable", func() {
				app.downloads.EXPECT().
					TestByName(mock.Anything, "qbt").
					Return(nil, nil).
					Once()

				req := app.req(http.MethodPost,
					"/api/v1/download-clients/qbt/test", "", nil)
				resp := app.do(req)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))
				Expect(io.ReadAll(resp.Body)).To(MatchJSON(`{}`))
			})

			It(
				"carries the save folder warning on a saved client and a draft",
				func() {
					warning := &download.SaveWarning{
						Code:         download.SaveWarningManualManagement,
						ClientPath:   "/downloads",
						MappedPath:   "/mnt/downloads",
						DownloadPath: "/data/torrents",
					}
					app.downloads.EXPECT().
						TestByName(mock.Anything, "qbt").
						Return(warning, nil).
						Once()
					app.downloads.EXPECT().
						Test(mock.Anything, mock.Anything).
						Return(warning, nil).
						Once()

					for path, body := range map[string]string{
						"/api/v1/download-clients/qbt/test": "",
						"/api/v1/download-clients/test": `{"name":"qbt",
						"client_type":"qbittorrent","host":"qb.lan","port":8080}`,
					} {
						resp := app.do(app.req(http.MethodPost, path, "",
							strings.NewReader(body)))
						defer resp.Body.Close()
						Expect(resp.StatusCode).To(Equal(http.StatusOK))
						Expect(io.ReadAll(resp.Body)).To(MatchJSON(`{"warning":{
						"code": "manual_management",
						"client_path": "/downloads",
						"mapped_path": "/mnt/downloads",
						"download_path": "/data/torrents"
					}}`))
					}
				},
			)

			It("returns 422 for unsupported client type", func() {
				app.downloads.EXPECT().
					TestByName(mock.Anything, "tx").
					Return(nil, download.ErrUnsupportedClient).
					Once()

				req := app.req(http.MethodPost,
					"/api/v1/download-clients/tx/test", "", nil)
				resp := app.do(req)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
			})
		})

		Describe("UpdateDownloadClient", func() {
			It("updates fields and returns 200", func() {
				configtest.SetupFile(dlClientOverride(map[string]any{
					"name": "qbt", "client_type": "qbittorrent",
					"host": "old", "port": 8080, "auth_method": "password",
					"password": "keep", "enabled": true,
				}))

				body := `{
					"name": "qbt",
					"client_type": "qbittorrent",
					"host": "old",
					"port": 8080,
					"enabled": false,
					"priority": 7
				}`
				req := app.req(http.MethodPut, "/api/v1/download-clients/qbt", "",
					strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				resp := app.do(req)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))

				var updated DownloadClient
				Expect(json.NewDecoder(resp.Body).Decode(&updated)).To(Succeed())
				Expect(updated.Enabled).To(BeFalse())
				Expect(updated.Priority).NotTo(BeNil())
				Expect(*updated.Priority).To(Equal(uint8(7)))

				// Blank password preserves the existing secret.
				got, _ := config.FindDownloadClient("qbt")
				Expect(got.Password).To(Equal("keep"))
			})

			It(
				"refuses a new address without the password, 422 secret_required",
				func() {
					configtest.SetupFile(dlClientOverride(map[string]any{
						"name": "qbt", "client_type": "qbittorrent",
						"host": "old", "port": 8080, "auth_method": "password",
						"password": "keep", "enabled": true,
					}))

					put := func(body string) *http.Response {
						req := app.req(
							http.MethodPut,
							"/api/v1/download-clients/qbt",
							"",
							strings.NewReader(body),
						)
						req.Header.Set("Content-Type", "application/json")
						return app.do(req)
					}

					resp := put(
						`{"name": "qbt", "client_type": "qbittorrent", "host": "new", "port": 2222}`,
					)
					defer resp.Body.Close()
					Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
					var e Error
					Expect(json.NewDecoder(resp.Body).Decode(&e)).To(Succeed())
					Expect(e.Code).To(HaveValue(Equal("secret_required")))
					got, _ := config.FindDownloadClient("qbt")
					Expect(got.Host).To(Equal("old"))

					resp2 := put(
						`{"name": "qbt", "client_type": "qbittorrent", "host": "new", "port": 2222, "password": "fresh"}`,
					)
					defer resp2.Body.Close()
					Expect(resp2.StatusCode).To(Equal(http.StatusOK))
					got, _ = config.FindDownloadClient("qbt")
					Expect(got.Host).To(Equal("new"))
					Expect(got.Password).To(Equal("fresh"))
				},
			)

			It("returns 404 for nonexistent client", func() {
				body := `{"name": "x", "client_type": "qbittorrent", "host": "x", "port": 1}`
				req := app.req(http.MethodPut, "/api/v1/download-clients/ghost", "",
					strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				resp := app.do(req)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
			})
		})

		Describe("DeleteDownloadClient", func() {
			It("deletes existing client and returns 204", func() {
				configtest.SetupFile(dlClientOverride(map[string]any{
					"name": "gone", "client_type": "qbittorrent",
					"host": "h", "port": 8080, "auth_method": "password",
				}))

				req := app.req(http.MethodDelete,
					"/api/v1/download-clients/gone", "", nil)
				resp := app.do(req)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNoContent))

				_, ok := config.FindDownloadClient("gone")
				Expect(ok).To(BeFalse())
			})

			It("returns 404 for nonexistent client", func() {
				req := app.req(http.MethodDelete,
					"/api/v1/download-clients/ghost", "", nil)
				resp := app.do(req)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
			})
		})

		Describe("builtin restart marking", func() {
			BeforeEach(restart.ResetForTest)

			It("marks restart-pending when a builtin client is created", func() {
				body := `{"name": "embedded", "client_type": "builtin",
					"download_dir": "/downloads", "enabled": true}`
				resp, err := http.Post(
					app.srv.URL+"/api/v1/download-clients",
					"application/json", strings.NewReader(body),
				)
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusCreated))
				Expect(restart.Pending()).To(BeTrue())
			})

			It("does not mark restart for external clients", func() {
				body := `{"name": "qbt", "client_type": "qbittorrent",
					"host": "localhost", "port": 8080}`
				resp, err := http.Post(
					app.srv.URL+"/api/v1/download-clients",
					"application/json", strings.NewReader(body),
				)
				Expect(err).NotTo(HaveOccurred())
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusCreated))
				Expect(restart.Pending()).To(BeFalse())
			})
		})
	},
)
