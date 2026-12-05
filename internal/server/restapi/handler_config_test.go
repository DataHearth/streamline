package restapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/restart"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// startFakeOIDC spins up an httptest server that serves a minimal OIDC
// discovery document. Caller closes via DeferCleanup(srv.Close).
func startFakeOIDC() *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration",
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(
				[]byte(
					`{"issuer":"x","authorization_endpoint":"y","token_endpoint":"z","jwks_uri":"w"}`,
				),
			)
		})
	return httptest.NewServer(mux)
}

var _ = Describe("Handler: Config API", Label("unit", "server", "config"), func() {
	var app *apiKeyApp

	BeforeEach(func() {
		configtest.SetupFile(map[string]any{
			"auth": map[string]any{
				"mode":           "full",
				"session_secret": "test-secret-key-for-jwt",
			},
			"metadata": map[string]any{"tmdb_api_key": "test-key"},
		})

		restart.ResetForTest()
		DeferCleanup(restart.ResetForTest)

		app = newAPIKeyApp()
		app.addMember("member@test.com")
	})

	Describe("GetConfigAuth", func() {
		It("returns current auth config to an admin", func() {
			resp := app.do(
				app.req(http.MethodGet, "/api/v1/config/auth", app.adminKey, nil),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var got AuthConfigView
			Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
			Expect(string(got.RegistrationMode)).To(Equal("disabled"))
			Expect(got.SessionTtl).To(Equal("168h"))
		})

		It("rejects a non-admin with 403", func() {
			resp := app.do(
				app.req(http.MethodGet, "/api/v1/config/auth", app.memberKey, nil),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
		})
	})

	Describe("UpdateConfigAuth", func() {
		It("applies a valid registration_mode patch", func() {
			body := strings.NewReader(`{"registration_mode":"open"}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/auth", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(config.Get().Auth.RegistrationMode).To(Equal("open"))
		})

		It("returns 422 for invalid session_ttl", func() {
			body := strings.NewReader(`{"session_ttl":"not-a-duration"}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/auth", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
		})

		It("does NOT set restart flag on auth-only changes", func() {
			body := strings.NewReader(`{"session_ttl":"30m"}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/auth", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(restart.Pending()).To(BeFalse())
		})
	})

	Describe("Config library", func() {
		It("round-trips a monitor_specials patch", func() {
			body := strings.NewReader(`{"monitor_specials":true}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/library", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(config.Get().Library.MonitorSpecials).To(BeTrue())

			get := app.do(
				app.req(http.MethodGet, "/api/v1/config/library", app.adminKey, nil),
			)
			defer get.Body.Close()
			var got LibraryConfigView
			Expect(json.NewDecoder(get.Body).Decode(&got)).To(Succeed())
			Expect(got.MonitorSpecials).To(BeTrue())
		})

		It("round-trips convert_wav, on by default", func() {
			read := func() LibraryConfigView {
				GinkgoHelper()
				get := app.do(app.req(
					http.MethodGet, "/api/v1/config/library", app.adminKey, nil,
				))
				defer get.Body.Close()
				var got LibraryConfigView
				Expect(json.NewDecoder(get.Body).Decode(&got)).To(Succeed())
				return got
			}
			Expect(read().ConvertWav).To(BeTrue())

			resp := app.do(jsonReq(
				app, http.MethodPatch, "/api/v1/config/library",
				strings.NewReader(`{"convert_wav":false}`),
			))
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(read().ConvertWav).To(BeFalse())
		})

		It("round-trips music_monitored_types, dropping repeats", func() {
			Expect(config.Get().Library.MusicMonitoredTypes).
				To(Equal([]string{"album", "ep", "single"}))
			body := strings.NewReader(
				`{"music_monitored_types":["album","live","album"]}`,
			)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/library", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			var got LibraryConfigView
			Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
			Expect(got.MusicMonitoredTypes).
				To(Equal([]MusicAlbumType{"album", "live"}))
			Expect(config.Get().Library.MusicMonitoredTypes).
				To(Equal([]string{"album", "live"}))
		})

		It(
			"round-trips music_tags, upper-casing and deduplicating the key lists",
			func() {
				body := strings.NewReader(
					`{"music_tags":{"mode":"managed","seeding":"copy",` +
						`"art_max_px":600,"strip":["comment","ripper_*","COMMENT"]}}`,
				)
				resp := app.do(
					jsonReq(app, http.MethodPatch, "/api/v1/config/library", body),
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))
				var got LibraryConfigView
				Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
				Expect(*got.MusicTags.Mode).To(Equal(MusicTagsConfigModeManaged))
				Expect(*got.MusicTags.Seeding).To(Equal(MusicTagsConfigSeedingCopy))
				Expect(*got.MusicTags.ArtMaxPx).To(Equal(600))
				Expect(
					*got.MusicTags.Strip,
				).To(Equal([]string{"COMMENT", "RIPPER_*"}))
				tags := config.Get().Library.MusicTags
				Expect(tags.Mode).To(Equal("managed"))
				Expect(tags.Strip).To(Equal([]string{"COMMENT", "RIPPER_*"}))
				Expect(tags.Preserve).NotTo(BeEmpty())
			},
		)

		DescribeTable(
			"refuses a bad music_tags value with 422, changing nothing",
			func(body string) {
				before := config.Get().Library.MusicTags
				resp := app.do(
					jsonReq(app, http.MethodPatch, "/api/v1/config/library",
						strings.NewReader(body)),
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
				Expect(config.Get().Library.MusicTags).To(Equal(before))
			},
			Entry("an unknown mode", `{"music_tags":{"mode":"always"}}`),
			Entry("an unknown seeding policy", `{"music_tags":{"seeding":"wait"}}`),
			Entry("a cover too large", `{"music_tags":{"art_max_px":4000}}`),
			Entry("a cover past uint16", `{"music_tags":{"art_max_px":70000}}`),
			Entry(
				"a key that is not one",
				`{"music_tags":{"strip":["COM MENT/*"]}}`,
			),
		)

		It(
			"round-trips music_editions, upper-casing the countries and dropping repeats",
			func() {
				Expect(config.Get().Library.MusicEditions.Formats).To(BeEmpty())
				body := strings.NewReader(
					`{"music_editions":{"formats":["digital","cd","digital"],` +
						`"countries":["xw"," XE ","XW"],"lyrics":"any"}}`,
				)
				resp := app.do(
					jsonReq(app, http.MethodPatch, "/api/v1/config/library", body),
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))
				var got LibraryConfigView
				Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
				Expect(*got.MusicEditions.Formats).
					To(Equal([]MusicEditionFormat{"digital", "cd"}))
				Expect(*got.MusicEditions.Countries).To(Equal([]string{"XW", "XE"}))
				Expect(*got.MusicEditions.Lyrics).To(Equal(MusicEditionLyricsAny))
				want := config.MusicEditionsConfig{
					Formats:   []string{"digital", "cd"},
					Countries: []string{"XW", "XE"},
					Lyrics:    "any",
				}
				Expect(config.Get().Library.MusicEditions).To(Equal(want))
				// The suite stubs the call; what it was told is on the mock.
				var told []any
				for _, c := range app.music.Calls {
					if c.Method == "EditionSettingsChanged" {
						told = c.Arguments
					}
				}
				Expect(told).To(HaveLen(3))
				Expect(told[1].(config.MusicEditionsConfig).Formats).To(BeEmpty())
				Expect(told[2]).To(Equal(want))

				// One list patched leaves the other alone.
				resp2 := app.do(jsonReq(
					app, http.MethodPatch, "/api/v1/config/library",
					strings.NewReader(`{"music_editions":{"countries":[]}}`),
				))
				defer resp2.Body.Close()
				Expect(resp2.StatusCode).To(Equal(http.StatusOK))
				Expect(config.Get().Library.MusicEditions.Formats).
					To(Equal([]string{"digital", "cd"}))
				Expect(config.Get().Library.MusicEditions.Countries).To(BeEmpty())
				Expect(config.Get().Library.MusicEditions.Lyrics).To(Equal("any"))
			},
		)

		DescribeTable(
			"refuses a bad music_editions value with 422, changing nothing",
			func(body string) {
				before := config.Get().Library.MusicEditions
				resp := app.do(
					jsonReq(app, http.MethodPatch, "/api/v1/config/library",
						strings.NewReader(body)),
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
				Expect(config.Get().Library.MusicEditions).To(Equal(before))
			},
			Entry(
				"an unknown format",
				`{"music_editions":{"formats":["laserdisc"]}}`,
			),
			Entry(
				"a country of three letters",
				`{"music_editions":{"countries":["FRA"]}}`,
			),
			Entry(
				"a country that is not letters",
				`{"music_editions":{"countries":["X1"]}}`,
			),
			Entry(
				"an unknown lyrics preference",
				`{"music_editions":{"lyrics":"explicit"}}`,
			),
		)

		It("accepts an empty music_monitored_types", func() {
			body := strings.NewReader(`{"music_monitored_types":[]}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/library", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(config.Get().Library.MusicMonitoredTypes).To(BeEmpty())
		})

		It("refuses an unknown release type with 422", func() {
			body := strings.NewReader(
				`{"music_monitored_types":["album","bootleg"]}`,
			)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/library", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
			Expect(config.Get().Library.MusicMonitoredTypes).
				To(Equal([]string{"album", "ep", "single"}))
		})

		It("rejects a non-admin with 403", func() {
			resp := app.do(
				app.req(
					http.MethodGet,
					"/api/v1/config/library",
					app.memberKey,
					nil,
				),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
		})

		It("GET reflects the stored probe defaults, never null", func() {
			get := app.do(
				app.req(http.MethodGet, "/api/v1/config/library", app.adminKey, nil),
			)
			defer get.Body.Close()
			Expect(get.StatusCode).To(Equal(http.StatusOK))
			var got LibraryConfigView
			Expect(json.NewDecoder(get.Body).Decode(&got)).To(Succeed())
			Expect(got.Probe).NotTo(BeNil())
			Expect(got.Probe.AlwaysAsk).NotTo(BeNil())
			Expect(*got.Probe.AlwaysAsk).To(BeFalse())
			Expect(got.Probe.MinDurationRatio).NotTo(BeNil())
			Expect(*got.Probe.MinDurationRatio).To(Equal(0.5))
		})

		It("applies a probe-only patch without disturbing monitor_specials", func() {
			specialsBody := strings.NewReader(`{"monitor_specials":true}`)
			specialsResp := app.do(
				jsonReq(
					app,
					http.MethodPatch,
					"/api/v1/config/library",
					specialsBody,
				),
			)
			specialsResp.Body.Close()
			Expect(specialsResp.StatusCode).To(Equal(http.StatusOK))

			body := strings.NewReader(`{"probe":{"always_ask":true}}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/library", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var got LibraryConfigView
			Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
			Expect(got.MonitorSpecials).To(BeTrue())
			Expect(*got.Probe.AlwaysAsk).To(BeTrue())
			Expect(*got.Probe.MinDurationRatio).To(Equal(0.5))
		})

		It(
			"applies a probe patch naming only one field without resetting the other",
			func() {
				first := strings.NewReader(`{"probe":{"always_ask":true}}`)
				firstResp := app.do(
					jsonReq(app, http.MethodPatch, "/api/v1/config/library", first),
				)
				firstResp.Body.Close()
				Expect(firstResp.StatusCode).To(Equal(http.StatusOK))

				ratioOnly := strings.NewReader(
					`{"probe":{"min_duration_ratio":0.75}}`,
				)
				resp := app.do(
					jsonReq(
						app,
						http.MethodPatch,
						"/api/v1/config/library",
						ratioOnly,
					),
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))

				var got LibraryConfigView
				Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
				Expect(*got.Probe.MinDurationRatio).To(Equal(0.75))
				Expect(*got.Probe.AlwaysAsk).To(BeTrue())
			},
		)

		It("returns 422 for a min_duration_ratio above 1", func() {
			body := strings.NewReader(`{"probe":{"min_duration_ratio":1.5}}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/library", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
		})
	})

	Describe("Config ffmpeg", func() {
		// Every view asks the prober for a version; none of these specs is
		// about that field, so the answer is "no ffmpeg" and the call is
		// optional rather than expected once per view.
		BeforeEach(func() {
			app.prober.EXPECT().
				Version(mock.Anything).
				Return("", errors.New("ffmpeg not found")).
				Maybe()
		})

		It("round-trips an enabled patch and reports the live probe result", func() {
			app.prober.EXPECT().Available().Return(false).Once()

			body := strings.NewReader(`{"enabled":true}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/ffmpeg", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))
			Expect(config.Get().FFmpeg.Enabled).To(BeTrue())
			Expect(restart.Pending()).To(BeFalse())

			var patched FFmpegConfigView
			Expect(json.NewDecoder(resp.Body).Decode(&patched)).To(Succeed())
			Expect(patched.Enabled).To(BeTrue())
			Expect(patched.Found).NotTo(BeNil())
			Expect(*patched.Found).To(BeFalse())
			Expect(patched.RestartRequired).To(BeFalse())

			app.prober.EXPECT().Available().Return(true).Once()
			app.prober.EXPECT().ResolvedPath().Return("/usr/bin/ffprobe").Once()
			get := app.do(
				app.req(http.MethodGet, "/api/v1/config/ffmpeg", app.adminKey, nil),
			)
			defer get.Body.Close()
			Expect(get.StatusCode).To(Equal(http.StatusOK))
			var got FFmpegConfigView
			Expect(json.NewDecoder(get.Body).Decode(&got)).To(Succeed())
			Expect(got.Enabled).To(BeTrue())
			Expect(got.Found).NotTo(BeNil())
			Expect(*got.Found).To(BeTrue())
			Expect(got.ResolvedPath).NotTo(BeNil())
			Expect(*got.ResolvedPath).To(Equal("/usr/bin/ffprobe"))
		})

		It(
			"accepts a path-only partial patch, leaving enabled untouched, and marks a restart",
			func() {
				app.prober.EXPECT().Available().Return(true).Once()
				app.prober.EXPECT().ResolvedPath().Return("/usr/bin/ffprobe").Once()

				// ffmpeg.enabled defaults to true — this patch must not flip it.
				dir := GinkgoT().TempDir()
				body := strings.NewReader(`{"path":"` + dir + `"}`)
				resp := app.do(
					jsonReq(app, http.MethodPatch, "/api/v1/config/ffmpeg", body),
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))
				Expect(config.Get().FFmpeg.Path).To(Equal(dir))
				Expect(config.Get().FFmpeg.Enabled).To(BeTrue())
				Expect(restart.Pending()).To(BeTrue())

				var got FFmpegConfigView
				Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
				Expect(got.RestartRequired).To(BeTrue())
			},
		)

		It(
			"does NOT mark a restart when the patch re-sends the current path unchanged",
			func() {
				dir := GinkgoT().TempDir()

				app.prober.EXPECT().Available().Return(true).Once()
				app.prober.EXPECT().ResolvedPath().Return("/usr/bin/ffprobe").Once()
				first := app.do(
					jsonReq(app, http.MethodPatch, "/api/v1/config/ffmpeg",
						strings.NewReader(`{"path":"`+dir+`"}`)),
				)
				first.Body.Close()
				Expect(first.StatusCode).To(Equal(http.StatusOK))
				restart.ResetForTest()

				app.prober.EXPECT().Available().Return(true).Once()
				app.prober.EXPECT().ResolvedPath().Return("/usr/bin/ffprobe").Once()
				resp := app.do(
					jsonReq(app, http.MethodPatch, "/api/v1/config/ffmpeg",
						strings.NewReader(`{"path":"`+dir+`"}`)),
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))
				Expect(restart.Pending()).To(BeFalse())
			},
		)

		It(
			"preserves an existing non-default path on an enabled-only patch",
			func() {
				app.prober.EXPECT().Available().Return(true).Once()
				app.prober.EXPECT().ResolvedPath().Return("/usr/bin/ffprobe").Once()

				dir := GinkgoT().TempDir()
				pathBody := strings.NewReader(`{"path":"` + dir + `"}`)
				pathResp := app.do(
					jsonReq(
						app,
						http.MethodPatch,
						"/api/v1/config/ffmpeg",
						pathBody,
					),
				)
				pathResp.Body.Close()
				Expect(pathResp.StatusCode).To(Equal(http.StatusOK))
				restart.ResetForTest()

				app.prober.EXPECT().Available().Return(true).Once()
				app.prober.EXPECT().ResolvedPath().Return("/usr/bin/ffprobe").Once()
				enabledBody := strings.NewReader(`{"enabled":false}`)
				resp := app.do(
					jsonReq(
						app,
						http.MethodPatch,
						"/api/v1/config/ffmpeg",
						enabledBody,
					),
				)
				defer resp.Body.Close()
				Expect(resp.StatusCode).To(Equal(http.StatusOK))
				Expect(config.Get().FFmpeg.Path).To(Equal(dir))
				Expect(config.Get().FFmpeg.Enabled).To(BeFalse())
				Expect(restart.Pending()).To(BeFalse())
			},
		)

		It("ignores found and resolved_path sent in the patch body", func() {
			app.prober.EXPECT().Available().Return(false).Once()

			body := strings.NewReader(
				`{"enabled":true,"found":true,"resolved_path":"/usr/bin/ffprobe"}`,
			)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/ffmpeg", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var got FFmpegConfigView
			Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
			Expect(got.Found).NotTo(BeNil())
			Expect(*got.Found).To(BeFalse())
		})

		// The path deliberately isn't validated for existence: ffmpeg being
		// absent is a graceful degrade surfaced by the live prober as
		// found=false, and an existence check here would also poison every
		// unrelated config.Update while the directory is unavailable.
		It("stores a path that doesn't exist and reports found=false", func() {
			app.prober.EXPECT().Available().Return(false).Once()

			body := strings.NewReader(`{"path":"/does/not/exist"}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/ffmpeg", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var got FFmpegConfigView
			Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
			Expect(got.Found).NotTo(BeNil())
			Expect(*got.Found).To(BeFalse())
			Expect(config.Get().FFmpeg.Path).To(Equal("/does/not/exist"))
			Expect(restart.Pending()).To(BeTrue())
			restart.ResetForTest()
		})

		It("rejects a non-admin with 403", func() {
			resp := app.do(
				app.req(http.MethodGet, "/api/v1/config/ffmpeg", app.memberKey, nil),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
		})
	})

	Describe("UpdateConfigTranscoding verify block", func() {
		// The echoed view probes the hardware under the default hw_accel
		// auto, which execs the prober's ffmpeg.
		BeforeEach(func() {
			app.prober.EXPECT().
				FFmpegPath().
				Return("/does/not/exist/ffmpeg").
				Maybe()
		})

		It("patches the verify block and echoes it", func() {
			body := strings.NewReader(
				`{"verify":{"max_size_percent":110,"min_vmaf":90}}`,
			)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/transcoding", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var view TranscodingConfigView
			Expect(json.NewDecoder(resp.Body).Decode(&view)).To(Succeed())
			Expect(view.Verify.MaxSizePercent).To(Equal(110))
			Expect(view.Verify.MinVmaf).To(Equal(90))
			Expect(view.Verify.MinSizePercent).To(Equal(5))
		})

		It("refuses a verify percentage out of range", func() {
			body := strings.NewReader(`{"verify":{"max_size_percent":300}}`)
			resp := app.do(
				jsonReq(app, http.MethodPatch, "/api/v1/config/transcoding", body),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))

			var got Error
			Expect(json.NewDecoder(resp.Body).Decode(&got)).To(Succeed())
			Expect(got.Message).To(
				ContainSubstring("max_size_percent: must be between 0 and 200"),
			)
		})
	})

	Describe("OIDC provider CRUD", func() {
		var oidc *httptest.Server

		BeforeEach(func() {
			oidc = startFakeOIDC()
			DeferCleanup(oidc.Close)
		})

		It("full CRUD flow flips the restart flag on every mutation", func() {
			By("list returns empty + restart_required=false")
			resp := app.do(
				app.req(http.MethodGet, "/api/v1/config/oidc", app.adminKey, nil),
			)
			var list OIDCProviderListView
			Expect(json.NewDecoder(resp.Body).Decode(&list)).To(Succeed())
			resp.Body.Close()
			Expect(list.Providers).To(BeEmpty())
			Expect(list.RestartRequired).To(BeFalse())

			By("POST /config/oidc creates provider + flips restart")
			body := `{"name":"acme","issuer":"` + oidc.URL + `","client_id":"cid","client_secret":"s"}`
			resp = app.do(
				jsonReq(
					app,
					http.MethodPost,
					"/api/v1/config/oidc",
					strings.NewReader(body),
				),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusCreated))
			Expect(restart.Pending()).To(BeTrue())

			By("list reflects the new provider + restart_required=true")
			resp2 := app.do(
				app.req(http.MethodGet, "/api/v1/config/oidc", app.adminKey, nil),
			)
			Expect(json.NewDecoder(resp2.Body).Decode(&list)).To(Succeed())
			resp2.Body.Close()
			Expect(list.Providers).To(HaveLen(1))
			Expect(list.RestartRequired).To(BeTrue())

			By("GET /config/oidc/acme returns provider")
			respGet := app.do(
				app.req(
					http.MethodGet,
					"/api/v1/config/oidc/acme",
					app.adminKey,
					nil,
				),
			)
			var view OIDCProviderView
			Expect(json.NewDecoder(respGet.Body).Decode(&view)).To(Succeed())
			respGet.Body.Close()
			Expect(view.Name).To(Equal("acme"))
			Expect(view.ClientSecretSet).To(BeTrue())

			By("PATCH with blank client_secret keeps the stored secret")
			patch := `{"client_id":"new-cid","client_secret":""}`
			respP := app.do(
				jsonReq(
					app,
					http.MethodPatch,
					"/api/v1/config/oidc/acme",
					strings.NewReader(patch),
				),
			)
			defer respP.Body.Close()
			Expect(respP.StatusCode).To(Equal(http.StatusOK))
			Expect(config.Get().Auth.OIDC[0].ClientID).To(Equal("new-cid"))
			Expect(config.Get().Auth.OIDC[0].ClientSecret).To(Equal("s"))

			By(
				"PATCH moving the issuer without client_secret is 422 secret_required",
			)
			other := startFakeOIDC()
			DeferCleanup(other.Close)
			respM := app.do(
				jsonReq(
					app,
					http.MethodPatch,
					"/api/v1/config/oidc/acme",
					strings.NewReader(`{"issuer":"`+other.URL+`"}`),
				),
			)
			defer respM.Body.Close()
			Expect(respM.StatusCode).To(Equal(http.StatusUnprocessableEntity))
			var refused Error
			Expect(json.NewDecoder(respM.Body).Decode(&refused)).To(Succeed())
			Expect(refused.Code).To(HaveValue(Equal("secret_required")))
			Expect(config.Get().Auth.OIDC[0].Issuer).To(Equal(oidc.URL))

			By("PATCH moving the issuer with client_secret succeeds")
			respM2 := app.do(
				jsonReq(
					app,
					http.MethodPatch,
					"/api/v1/config/oidc/acme",
					strings.NewReader(
						`{"issuer":"`+other.URL+`","client_secret":"s2"}`,
					),
				),
			)
			defer respM2.Body.Close()
			Expect(respM2.StatusCode).To(Equal(http.StatusOK))
			Expect(config.Get().Auth.OIDC[0].Issuer).To(Equal(other.URL))
			Expect(config.Get().Auth.OIDC[0].ClientSecret).To(Equal("s2"))

			By("DELETE /config/oidc/acme removes it")
			respD := app.do(
				app.req(
					http.MethodDelete,
					"/api/v1/config/oidc/acme",
					app.adminKey,
					nil,
				),
			)
			respD.Body.Close()
			Expect(respD.StatusCode).To(Equal(http.StatusNoContent))
			Expect(config.Get().Auth.OIDC).To(BeEmpty())
		})

		It("rejects duplicate name with 409", func() {
			body := `{"name":"dup","issuer":"` + oidc.URL + `","client_id":"cid","client_secret":"s"}`
			resp := app.do(
				jsonReq(
					app,
					http.MethodPost,
					"/api/v1/config/oidc",
					strings.NewReader(body),
				),
			)
			resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusCreated))

			resp = app.do(
				jsonReq(
					app,
					http.MethodPost,
					"/api/v1/config/oidc",
					strings.NewReader(body),
				),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusConflict))
		})

		It("rejects unreachable issuer with 422", func() {
			body := `{"name":"bad","issuer":"http://127.0.0.1:1","client_id":"c","client_secret":"s"}`
			resp := app.do(
				jsonReq(
					app,
					http.MethodPost,
					"/api/v1/config/oidc",
					strings.NewReader(body),
				),
			)
			defer resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusUnprocessableEntity))
		})

		It("returns 404 on missing provider for GET / PATCH / DELETE", func() {
			resp := app.do(
				app.req(
					http.MethodGet,
					"/api/v1/config/oidc/ghost",
					app.adminKey,
					nil,
				),
			)
			resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNotFound))

			resp = app.do(jsonReq(app, http.MethodPatch, "/api/v1/config/oidc/ghost",
				strings.NewReader(`{"client_id":"x"}`)))
			resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNotFound))

			resp = app.do(
				app.req(
					http.MethodDelete,
					"/api/v1/config/oidc/ghost",
					app.adminKey,
					nil,
				),
			)
			resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusNotFound))
		})

		It("rejects non-admin callers with 403", func() {
			resp := app.do(
				app.req(http.MethodGet, "/api/v1/config/oidc", app.memberKey, nil),
			)
			resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusForbidden))
		})
	})
})

// jsonReq is a small helper for JSON POST/PATCH calls as the admin.
func jsonReq(app *apiKeyApp, method, path string, body io.Reader) *http.Request {
	GinkgoHelper()
	req := app.req(method, path, app.adminKey, body)
	req.Header.Set("Content-Type", "application/json")
	return req
}
