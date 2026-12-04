package mediaserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("Dispatcher", Label("unit", "mediaserver"), func() {
	var d *Dispatcher

	BeforeEach(func() {
		d = newDispatcher(0)
	})

	It("returns nil when no enabled servers", func() {
		configtest.Setup()
		Expect(d.RefreshAll(context.Background(), "movie", "/lib")).To(Succeed())
	})

	It("calls RefreshLibrary on each enabled server and joins errors", func() {
		var plexHit, jfHit bool
		plex := newPlexHTTPServer(
			map[string]string{"/lib": "1"},
			"1",
			http.StatusOK,
			&plexHit,
		)
		defer plex.Close()
		jf := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				jfHit = true
				w.WriteHeader(http.StatusUnauthorized)
			}),
		)
		defer jf.Close()

		configtest.Setup(mediaServerConfig(
			map[string]any{
				"name": "plex", "server_type": "plex",
				"host": plex.URL, "api_key": "tok", "enabled": true,
			},
			map[string]any{
				"name": "jf", "server_type": "jellyfin",
				"host": jf.URL, "api_key": "tok", "enabled": true,
			},
		))

		err := d.RefreshAll(context.Background(), "movie", "/lib")
		Expect(err).To(MatchError(ContainSubstring("jf")))
		Expect(
			err,
		).To(MatchError(ContainSubstring("jellyfin refresh: unexpected status 401")))
		Expect(plexHit).To(BeTrue())
		Expect(jfHit).To(BeTrue())
	})

	It("threads LibrarySection through to Plex when set", func() {
		var refreshedKey string
		ts := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				Expect(r.URL.Path).To(HavePrefix("/library/sections/"))
				refreshedKey = r.URL.Path[len("/library/sections/") : len(r.URL.Path)-len("/refresh")]
				w.WriteHeader(http.StatusOK)
			}),
		)
		defer ts.Close()

		configtest.Setup(mediaServerConfig(map[string]any{
			"name": "plex", "server_type": "plex",
			"host": ts.URL, "api_key": "tok", "enabled": true,
			"library_section": "42",
		}))

		Expect(d.RefreshAll(context.Background(), "movie", "/lib")).To(Succeed())
		Expect(refreshedKey).To(Equal("42"))
	})

	It("falls back to path-match when LibrarySection is nil", func() {
		var refreshedKey string
		// Wrap the handler to capture the refresh key.
		mux := http.NewServeMux()
		mux.HandleFunc(
			"/library/sections",
			func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, err := w.Write(jsonBytes(map[string]any{
					"MediaContainer": map[string]any{
						"Directory": []map[string]any{
							{
								"key":      "9",
								"Location": []map[string]any{{"path": "/lib"}},
							},
						},
					},
				}))
				Expect(err).NotTo(HaveOccurred())
			},
		)
		mux.HandleFunc(
			"/library/sections/",
			func(w http.ResponseWriter, r *http.Request) {
				refreshedKey = r.URL.Path[len("/library/sections/") : len(r.URL.Path)-len("/refresh")]
				w.WriteHeader(http.StatusOK)
			},
		)
		ts2 := httptest.NewServer(mux)
		defer ts2.Close()

		configtest.Setup(mediaServerConfig(map[string]any{
			"name": "plex", "server_type": "plex",
			"host": ts2.URL, "api_key": "tok", "enabled": true,
		}))

		Expect(d.RefreshAll(context.Background(), "movie", "/lib")).To(Succeed())
		Expect(refreshedKey).To(Equal("9"))
	})

	It("refreshes the TV section for a series import", func() {
		var refreshedKey string
		ts2 := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				refreshedKey = r.URL.Path[len("/library/sections/") : len(r.URL.Path)-len("/refresh")]
				w.WriteHeader(http.StatusOK)
			}),
		)
		defer ts2.Close()

		configtest.Setup(mediaServerConfig(map[string]any{
			"name": "plex", "server_type": "plex",
			"host": ts2.URL, "api_key": "tok", "enabled": true,
			"library_section": "1", "library_section_tv": "4",
		}))

		Expect(d.RefreshAll(context.Background(), "series", "/tv")).To(Succeed())
		Expect(refreshedKey).To(Equal("4"))
	})

	Describe("music and book kinds", func() {
		var refreshed []string
		var plex *httptest.Server

		BeforeEach(func() {
			refreshed = nil
			mux := http.NewServeMux()
			mux.HandleFunc(
				"/library/sections",
				func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					Expect(json.NewEncoder(w).Encode(map[string]any{
						"MediaContainer": map[string]any{
							"Directory": []map[string]any{
								{
									"key":  "1",
									"type": "movie",
									"Location": []map[string]any{
										{"path": "/plex/movies"},
									},
								},
								{
									"key":  "7",
									"type": "artist",
									"Location": []map[string]any{
										{"path": "/plex/music"},
									},
								},
							},
						},
					})).To(Succeed())
				},
			)
			mux.HandleFunc(
				"/library/sections/",
				func(w http.ResponseWriter, r *http.Request) {
					refreshed = append(refreshed, r.URL.Path)
					w.WriteHeader(http.StatusOK)
				},
			)
			plex = httptest.NewServer(mux)
			DeferCleanup(plex.Close)
		})

		It("rescans only the artist section for music, never the movie one", func() {
			configtest.Setup(mediaServerConfig(map[string]any{
				"name": "plex", "server_type": "plex",
				"host": plex.URL, "api_key": "tok", "enabled": true,
				"library_section": "1",
			}))

			Expect(
				d.RefreshAll(context.Background(), KindMusic, "/data/music"),
			).To(Succeed())
			Expect(refreshed).To(ConsistOf("/library/sections/7/refresh"))
		})

		It("reaches Plex for nothing on a book import", func() {
			configtest.Setup(mediaServerConfig(map[string]any{
				"name": "plex", "server_type": "plex",
				"host": plex.URL, "api_key": "tok", "enabled": true,
			}))

			Expect(
				d.RefreshAll(context.Background(), KindBook, "/data/books"),
			).To(Succeed())
			Expect(refreshed).To(BeEmpty())
		})

		It("refreshes Jellyfin and Emby for music and books", func() {
			var hits int
			jf := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/Library/VirtualFolders" {
						w.Header().Set("Content-Type", "application/json")
						Expect(json.NewEncoder(w).Encode([]map[string]any{
							{"Name": "All", "Locations": []string{"/data"}},
						})).To(Succeed())
						return
					}
					Expect(r.URL.Path).To(Equal("/Library/Refresh"))
					hits++
					w.WriteHeader(http.StatusNoContent)
				}),
			)
			DeferCleanup(jf.Close)
			configtest.Setup(mediaServerConfig(
				map[string]any{
					"name": "jf", "server_type": "jellyfin",
					"host": jf.URL, "api_key": "tok", "enabled": true,
				},
				map[string]any{
					"name": "emby", "server_type": "emby",
					"host": jf.URL, "api_key": "tok", "enabled": true,
				},
			))

			Expect(
				d.RefreshAll(context.Background(), KindMusic, "/data/music"),
			).To(Succeed())
			Expect(
				d.RefreshAll(context.Background(), KindBook, "/data/books"),
			).To(Succeed())
			Expect(hits).To(Equal(4))
		})

		It("skips a server holding no library of the kind", func() {
			var rescans []string
			empty := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/Library/VirtualFolders" {
						w.Header().Set("Content-Type", "application/json")
						Expect(json.NewEncoder(w).Encode([]map[string]any{
							{
								"Name":           "Movies",
								"CollectionType": "movies",
								"Locations":      []string{"/data/movies"},
							},
						})).To(Succeed())
						return
					}
					if r.URL.Path != "/library/sections" {
						rescans = append(rescans, r.URL.Path)
						w.WriteHeader(http.StatusNoContent)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					Expect(json.NewEncoder(w).Encode(map[string]any{
						"MediaContainer": map[string]any{
							"Directory": []map[string]any{
								{
									"key":  "1",
									"type": "movie",
									"Location": []map[string]any{
										{"path": "/plex/movies"},
									},
								},
							},
						},
					})).To(Succeed())
				}),
			)
			DeferCleanup(empty.Close)
			configtest.Setup(mediaServerConfig(
				map[string]any{
					"name": "plex", "server_type": "plex",
					"host": empty.URL, "api_key": "tok", "enabled": true,
				},
				map[string]any{
					"name": "jf", "server_type": "jellyfin",
					"host": empty.URL, "api_key": "tok", "enabled": true,
				},
			))

			Expect(
				d.RefreshAll(context.Background(), KindMusic, "/data/music"),
			).To(Succeed())
			Expect(rescans).To(BeEmpty())
			for _, name := range []string{"plex", "jf"} {
				_, ok := d.LastRefresh(name)
				Expect(ok).To(BeFalse())
			}
		})
	})

	It("aggregates errors when all servers fail", func() {
		jf1 := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			}),
		)
		defer jf1.Close()
		jf2 := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
			}),
		)
		defer jf2.Close()

		configtest.Setup(mediaServerConfig(
			map[string]any{
				"name": "jf1", "server_type": "jellyfin",
				"host": jf1.URL, "api_key": "tok", "enabled": true,
			},
			map[string]any{
				"name": "jf2", "server_type": "jellyfin",
				"host": jf2.URL, "api_key": "tok", "enabled": true,
			},
		))
		err := d.RefreshAll(context.Background(), "movie", "/lib")
		Expect(err).To(MatchError(ContainSubstring("jf1")))
		Expect(err).To(MatchError(ContainSubstring("jf2")))
	})

	It("propagates ctx cancellation to per-server calls", func() {
		ts := httptest.NewServer(
			http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}),
		)
		defer ts.Close()
		configtest.Setup(mediaServerConfig(map[string]any{
			"name": "jf", "server_type": "jellyfin",
			"host": ts.URL, "api_key": "tok", "enabled": true,
		}))

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := d.RefreshAll(ctx, "movie", "/lib")
		Expect(err).To(MatchError(ContainSubstring("context canceled")))
	})
})

// newPlexHTTPServer returns an httptest.Server that responds to
// /library/sections with the given path→key mapping and accepts
// /library/sections/<expectKey>/refresh with the given status.
// If hit != nil, it is set to true once /refresh is called.
func newPlexHTTPServer(
	pathToKey map[string]string,
	expectKey string,
	refreshStatus int,
	hit *bool,
) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc(
		"/library/sections",
		func(w http.ResponseWriter, _ *http.Request) {
			dirs := make([]map[string]any, 0, len(pathToKey))
			for p, k := range pathToKey {
				dirs = append(dirs, map[string]any{
					"key":      k,
					"Location": []map[string]any{{"path": p}},
				})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{"Directory": dirs},
			})
		},
	)
	mux.HandleFunc(
		"/library/sections/"+expectKey+"/refresh",
		func(w http.ResponseWriter, _ *http.Request) {
			if hit != nil {
				*hit = true
			}
			w.WriteHeader(refreshStatus)
		},
	)
	return httptest.NewServer(mux)
}
