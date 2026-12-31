package download

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stretchr/testify/mock"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediaevent"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/ent/tvshow"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/testutil/cardiganntest"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

// downloadSpans captures everything the package tracer emits. It is installed
// at package init rather than per-spec because otel binds an already-created
// tracer to its delegate on the first SetTracerProvider call and never
// re-binds: a provider installed inside a spec would reach a tracer that has
// already resolved to the no-op default.
var downloadSpans = func() *tracetest.SpanRecorder {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(
		sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)),
	)
	return rec
}()

// linked builds the episodes edge of a record that links ids.
func linked(ids ...uint32) []*ent.Episode {
	eps := make([]*ent.Episode, len(ids))
	for i, id := range ids {
		eps[i] = &ent.Episode{ID: id}
	}
	return eps
}

func endedSpan(rec *tracetest.SpanRecorder, name string) sdktrace.ReadOnlySpan {
	GinkgoHelper()

	for _, s := range rec.Ended() {
		if s.Name() == name {
			return s
		}
	}
	Fail("no " + name + " span was recorded")
	return nil
}

func spanEvent(span sdktrace.ReadOnlySpan, name string) sdktrace.Event {
	GinkgoHelper()

	for _, ev := range span.Events() {
		if ev.Name == name {
			return ev
		}
	}
	Fail("span " + span.Name() + " carries no " + name + " event")
	return sdktrace.Event{}
}

func eventAttr(ev sdktrace.Event, key string) string {
	GinkgoHelper()

	for _, kv := range ev.Attributes {
		if string(kv.Key) == key {
			return kv.Value.AsString()
		}
	}
	Fail("event " + ev.Name + " carries no " + key + " attribute")
	return ""
}

var _ = Describe("Manager", Label("unit", "downloads"), func() {
	var (
		ctx   context.Context
		store *dbmocks.MockStore
		mgr   Downloader
	)

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		mgr = New(store, nil)
	})

	Describe("Grab", func() {
		When("no enabled download client exists", func() {
			It("returns the no-client error", func() {
				configtest.Setup()
				_, err := mgr.Grab(ctx, indexer.SearchResult{Title: "x"}, 1)
				Expect(
					err,
				).To(MatchError(ContainSubstring("no enabled download client")))
			})
		})
	})

	Describe("downloadSavePath", func() {
		BeforeEach(func() {
			configtest.Setup(map[string]any{
				"library": map[string]any{"download_path": "/downloads"},
			})
		})

		It("joins a plain torrent name under the download path", func() {
			path, err := downloadSavePath("The.Batman.2022.1080p")
			Expect(err).ToNot(HaveOccurred())
			Expect(path).To(Equal("/downloads/The.Batman.2022.1080p"))
		})

		It("rejects a traversing torrent name", func() {
			_, err := downloadSavePath("../../etc/passwd")
			Expect(err).To(MatchError(ErrUnsafeTorrentName))
		})

		It("rejects a name carrying a separator", func() {
			_, err := downloadSavePath("sub/dir")
			Expect(err).To(MatchError(ErrUnsafeTorrentName))
		})

		It("rejects a dot-dot name", func() {
			_, err := downloadSavePath("..")
			Expect(err).To(MatchError(ErrUnsafeTorrentName))
		})
	})

	Describe("resolveTorrentSource", func() {
		// One enabled indexer on the default HTTPS port plus one on an explicit
		// port, so both the implied-port and explicit-port paths are covered.
		BeforeEach(func() {
			configtest.Setup(map[string]any{
				"indexers": []map[string]any{
					{
						"name":     "public",
						"host":     "tracker.example",
						"port":     443,
						"use_ssl":  true,
						"api_key":  "k",
						"protocol": "torznab",
						"enabled":  true,
					},
					{
						"name":     "lan",
						"host":     "192.168.1.5",
						"port":     9696,
						"api_key":  "k",
						"protocol": "prowlarr",
						"enabled":  true,
					},
					{
						"name":     "off",
						"host":     "disabled.example",
						"port":     80,
						"api_key":  "k",
						"protocol": "torznab",
						"enabled":  false,
					},
				},
			})
		})

		It("passes magnet links through without a fetch", func() {
			src, err := resolveTorrentSource(ctx, nil, "magnet:?xt=urn:btih:abc", "")
			Expect(err).NotTo(HaveOccurred())
			Expect(src.Magnet).To(Equal("magnet:?xt=urn:btih:abc"))
		})

		DescribeTable("rejects URLs outside the configured indexers",
			func(dl string) {
				_, err := resolveTorrentSource(ctx, nil, dl, "")
				Expect(err).To(MatchError(ErrUntrustedSource))
			},
			Entry("cloud metadata", "http://169.254.169.254/latest/meta-data/"),
			Entry("loopback", "http://127.0.0.1:8080/admin"),
			Entry("an unconfigured LAN host", "http://192.168.1.9:9696/dl"),
			Entry(
				"another port on a configured host",
				"http://192.168.1.5:8080/admin",
			),
			Entry("a disabled indexer", "http://disabled.example/dl"),
			Entry("a non-HTTP scheme", "file:///etc/passwd"),
			Entry("a scheme-relative URL", "//tracker.example/dl"),
		)

		It("accepts a link to a configured indexer", func() {
			// Reaching the transport (and failing there) proves the guard let
			// the URL through — resolution of a non-existent host cannot
			// succeed, but it is not ErrUntrustedSource.
			_, err := resolveTorrentSource(
				ctx,
				nil,
				"https://tracker.example/dl?id=1",
				"",
			)
			Expect(err).NotTo(MatchError(ErrUntrustedSource))
		})

		Context("with a native cardigann indexer", func() {
			BeforeEach(func() {
				cardiganntest.Install()
				configtest.Setup(map[string]any{
					"indexers": []map[string]any{{
						"name":     "YTS",
						"protocol": "cardigann",
						"enabled":  true,
						"cardigann": map[string]any{
							"definition": "yts",
							"commit":     cardiganntest.Upstream.Commit,
						},
					}},
				})
			})

			It("trusts links on the tracker's own site and fetches them", func() {
				srv := httptest.NewServer(http.HandlerFunc(
					func(w http.ResponseWriter, _ *http.Request) {
						_, _ = w.Write([]byte("d8:announce0:e"))
					}))
				DeferCleanup(srv.Close)
				target, err := url.Parse(srv.URL)
				Expect(err).NotTo(HaveOccurred())
				orig := otelx.HTTPClient.Transport
				otelx.HTTPClient.Transport = roundTripFunc(
					func(r *http.Request) (*http.Response, error) {
						Expect(r.URL.Host).To(Equal("yts.gg"))
						r = r.Clone(r.Context())
						r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
						return http.DefaultTransport.RoundTrip(r)
					})
				DeferCleanup(func() { otelx.HTTPClient.Transport = orig })

				src, err := resolveTorrentSource(
					ctx,
					nil,
					"https://yts.gg/torrent/download/AAA",
					"",
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(src.Bytes)).To(Equal("d8:announce0:e"))
			})

			It("still refuses another host", func() {
				_, err := resolveTorrentSource(
					ctx,
					nil,
					"https://yts.mx/torrent/download/AAA",
					"",
				)
				Expect(err).To(MatchError(ErrUntrustedSource))
			})

			It("trusts the API host its searches go to", func() {
				Expect(checkReleaseSource(
					"https://movies-api.accel.li/download/AAA",
				)).To(Succeed())
				Expect(checkReleaseSource(
					"https://movies-api.accel.li:8443/download/AAA",
				)).To(MatchError(ErrUntrustedSource))
			})
		})

		Context("when the indexer redirects", func() {
			indexerRedirectingTo := func(location string) string {
				GinkgoHelper()
				ts := httptest.NewServer(http.HandlerFunc(
					func(w http.ResponseWriter, r *http.Request) {
						http.Redirect(w, r, location, http.StatusFound)
					}))
				DeferCleanup(ts.Close)
				endpoint, err := url.Parse(ts.URL)
				Expect(err).NotTo(HaveOccurred())
				port, err := strconv.Atoi(endpoint.Port())
				Expect(err).NotTo(HaveOccurred())
				configtest.Setup(map[string]any{
					"indexers": []map[string]any{{
						"name":     "lan",
						"host":     endpoint.Hostname(),
						"port":     port,
						"api_key":  "k",
						"protocol": "torznab",
						"enabled":  true,
					}},
				})
				return ts.URL + "/dl"
			}

			It("refuses a hop to a host outside the configured indexers", func() {
				dl := indexerRedirectingTo(
					"http://169.254.169.254/latest/meta-data/",
				)
				_, err := resolveTorrentSource(ctx, nil, dl, "")
				Expect(err).To(MatchError(ErrUntrustedSource))
			})

			It("takes a redirect to a magnet as the magnet", func() {
				const magnet = "magnet:?xt=urn:btih:abc"
				src, err := resolveTorrentSource(
					ctx,
					nil,
					indexerRedirectingTo(magnet),
					"",
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(src.Magnet).To(Equal(magnet))
			})
		})
	})

	// Indexer release links authenticate through the query string — Jackett
	// emits ?jackett_apikey=, Prowlarr ?apikey= (its header auth does not cover
	// download links) — so the *url.Error a failed fetch produces carries the
	// credential in its message. grab hands that error to RecordSpanError,
	// which writes it to the span status and an exception event, both of which
	// are exported to the OTLP backend.
	Describe("grab telemetry", func() {
		const key = "PASSKEYSECRET"

		It("keeps the release link's credentials off the span", func() {
			ts := httptest.NewServer(
				http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
			)
			endpoint, err := url.Parse(ts.URL)
			Expect(err).NotTo(HaveOccurred())
			port, err := strconv.Atoi(endpoint.Port())
			Expect(err).NotTo(HaveOccurred())
			// Closed before the grab so the fetch fails in the transport, which
			// is what produces the *url.Error under test.
			ts.Close()

			configtest.Setup(map[string]any{
				"indexers": []map[string]any{
					{
						"name":     "tracker",
						"host":     endpoint.Hostname(),
						"port":     port,
						"api_key":  key,
						"protocol": "torznab",
						"enabled":  true,
					},
				},
				"download_clients": []map[string]any{
					{
						"name":        "qb",
						"client_type": "qbittorrent",
						"host":        "127.0.0.1",
						"port":        8080,
						"auth_method": "password",
						"username":    "u",
						"password":    "p",
						"enabled":     true,
					},
				},
			})

			download := ts.URL + "/dl?apikey=" + key + "&id=99"
			downloadSpans.Reset()
			_, err = mgr.Grab(ctx, indexer.SearchResult{
				Title:    "Some Movie 2160p",
				Download: download,
			}, 1)
			Expect(err).To(HaveOccurred())

			span := endedSpan(downloadSpans, "download.grab")

			// Both carry the rendered error, so both have to be checked, and
			// asserting the endpoint survives in each proves the check is
			// reading the failure and not an empty string.
			Expect(span.Status().Description).NotTo(ContainSubstring(key))
			Expect(span.Status().Description).To(ContainSubstring(ts.URL + "/dl"))

			message := eventAttr(spanEvent(span, "exception"), "exception.message")
			Expect(message).NotTo(ContainSubstring(key))
			Expect(message).To(ContainSubstring(ts.URL + "/dl"))
		})
	})

	Describe("GrabEpisode", func() {
		When("no enabled download client exists", func() {
			It("returns the no-client error", func() {
				configtest.Setup()
				_, err := mgr.GrabEpisode(
					ctx,
					indexer.SearchResult{Title: "x"},
					1,
					nil,
				)
				Expect(
					err,
				).To(MatchError(ContainSubstring("no enabled download client")))
			})
		})
	})

	Describe("CheckStatus", func() {
		BeforeEach(func() {
			// Every tick also re-checks the records held for their payload's
			// location; none here.
			store.EXPECT().
				ListHeldRecordsByCheck(mock.Anything, schema.HoldCheckLocation).
				Return(nil, nil).Maybe()
		})

		When("the store fails to list downloading records", func() {
			It("returns the wrapped error", func() {
				boom := errors.New("db boom")
				store.EXPECT().
					ListDownloadingRecordsWithMovie(mock.Anything).
					Return(nil, boom).Once()

				_, err := mgr.CheckStatus(ctx)
				Expect(err).To(MatchError(boom))
			})
		})

		When("there are no downloading records", func() {
			It("returns an empty slice without polling any client", func() {
				store.EXPECT().
					ListDownloadingRecordsWithMovie(mock.Anything).
					Return(nil, nil).Once()

				completed, err := mgr.CheckStatus(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(completed).To(BeEmpty())
			})
		})

		When("a record references no known download client", func() {
			It("skips it and returns no completions", func() {
				configtest.Setup()
				store.EXPECT().
					ListDownloadingRecordsWithMovie(mock.Anything).
					Return([]*ent.DownloadRecord{
						{ID: 1, TorrentHash: "abc"},
					}, nil).Once()

				completed, err := mgr.CheckStatus(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(completed).To(BeEmpty())
			})
		})

		When("the client refused the torrent for good", func() {
			It("fails the record with the client's reason and bumps the anchor",
				func() {
					configtest.Setup(map[string]any{
						"download_clients": []map[string]any{{
							"name": "embedded", "client_type": "builtin",
							"download_dir": "/downloads", "enabled": true,
						}},
					})
					refusal := fmt.Errorf("%w: name %q is held",
						ErrTorrentRefused, "pack")
					refusedMgr := New(store, &fakePassClient{getTorrentErr: refusal})
					store.EXPECT().
						ListDownloadingRecordsWithMovie(mock.Anything).
						Return([]*ent.DownloadRecord{{
							ID:                 11,
							TorrentHash:        "abc",
							DownloadClientName: "embedded",
							Edges: ent.DownloadRecordEdges{
								AnchorEpisode: &ent.Episode{ID: 5},
							},
						}}, nil).Once()
					store.EXPECT().
						FailDownloadRecord(mock.Anything, uint32(11), refusal.Error()).
						Return(nil).Once()
					store.EXPECT().
						IncrementEpisodeGrabFailures(mock.Anything, uint32(5)).
						Return(nil).Once()

					completed, err := refusedMgr.CheckStatus(ctx)

					Expect(err).NotTo(HaveOccurred())
					Expect(completed).To(BeEmpty())
				})

			It("takes a pending-selection record out of the selection pass", func() {
				configtest.Setup(map[string]any{
					"download_clients": []map[string]any{{
						"name": "embedded", "client_type": "builtin",
						"download_dir": "/downloads", "enabled": true,
					}},
				})
				refusal := fmt.Errorf(
					"%w: name %q is held",
					ErrTorrentRefused,
					"pack",
				)
				refusedMgr := New(store, &fakePassClient{getTorrentErr: refusal})
				store.EXPECT().
					ListDownloadingRecordsWithMovie(mock.Anything).
					Return([]*ent.DownloadRecord{{
						ID:                 12,
						TorrentHash:        "abc",
						DownloadClientName: "embedded",
						SelectionState:     downloadrecord.SelectionStatePending,
						Edges: ent.DownloadRecordEdges{
							Album: &ent.Album{ID: 7},
						},
					}}, nil).Once()
				store.EXPECT().SetDownloadRecordSelection(
					mock.Anything, uint32(12), downloadrecord.SelectionStateSkipped,
					[]int(nil), int64(0),
				).Return(nil).Once()
				store.EXPECT().
					FailDownloadRecord(mock.Anything, uint32(12), refusal.Error()).
					Return(nil).Once()

				completed, err := refusedMgr.CheckStatus(ctx)

				Expect(err).NotTo(HaveOccurred())
				Expect(completed).To(BeEmpty())
			})
		})

		When("a download is still in flight", func() {
			It("measures how long it has received nothing, and saves it", func() {
				configtest.Setup(map[string]any{
					"download_clients": []map[string]any{{
						"name": "embedded", "client_type": "builtin",
						"download_dir": "/downloads", "enabled": true,
					}},
				})
				client := &fakePassClient{torrent: &Torrent{
					Hash: "abc", Status: StatusDownloading, Size: 10, Done: 5,
				}}
				idleMgr := New(store, client).(*download)
				rec := &ent.DownloadRecord{
					ID: 7, TorrentHash: "abc", DownloadClientName: "embedded",
					ProgressBytes: 5, IdleSeconds: 3600,
				}
				store.EXPECT().ListDownloadingRecordsWithMovie(mock.Anything).
					Return([]*ent.DownloadRecord{rec}, nil).Twice()
				store.EXPECT().
					SyncDownloadStateForRecord(mock.Anything, uint32(7), false).
					Return(nil).Twice()

				_, err := idleMgr.CheckStatus(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(idleMgr.idle.get(rec)).To(Equal(time.Hour))

				store.EXPECT().
					SetDownloadRecordIdle(
						mock.Anything, uint32(7), int64(9), uint32(0),
					).
					Return(nil).Once()
				client.torrent.Done = 9
				_, err = idleMgr.CheckStatus(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(idleMgr.idle.get(rec)).To(BeZero())
			})
		})

		When(
			"a client-paused torrent belongs to a pending-selection record",
			func() {
				// spec §4.2: qBittorrent reports "paused" while stopped at metadata
				// during Flow B. A pending record must not flash the paused badge —
				// that state is RunSelectionPass's window to resolve, not something
				// the user did.
				It("syncs season state as NOT paused", func() {
					configtest.Setup(map[string]any{
						"download_clients": []map[string]any{{
							"name": "embedded", "client_type": "builtin",
							"download_dir": "/downloads", "enabled": true,
						}},
					})
					client := &fakePassClient{
						torrent: &Torrent{Hash: "abc", Status: StatusPaused},
					}
					pendingMgr := New(store, client)
					store.EXPECT().
						ListDownloadingRecordsWithMovie(mock.Anything).
						Return([]*ent.DownloadRecord{{
							ID:                 7,
							TorrentHash:        "abc",
							DownloadClientName: "embedded",
							SelectionState:     downloadrecord.SelectionStatePending,
						}}, nil).Once()
					store.EXPECT().
						SyncDownloadStateForRecord(mock.Anything, uint32(7), false).
						Return(nil).Once()

					completed, err := pendingMgr.CheckStatus(ctx)

					Expect(err).NotTo(HaveOccurred())
					Expect(completed).To(BeEmpty())
				})
			},
		)

		When(
			"a seeding-looking torrent belongs to a pending-selection record",
			func() {
				// A pending selection wants no file, so a client that scopes
				// progress to wanted files reports it complete with nothing
				// downloaded. Importing then imports an empty payload.
				It("does not flip the record to importing", func() {
					configtest.Setup(map[string]any{
						"download_clients": []map[string]any{{
							"name": "embedded", "client_type": "builtin",
							"download_dir": "/downloads", "enabled": true,
						}},
					})
					client := &fakePassClient{
						torrent: &Torrent{
							Hash: "abc", Name: "Show.S01", Status: StatusSeeding,
						},
					}
					pendingMgr := New(store, client)
					store.EXPECT().
						ListDownloadingRecordsWithMovie(mock.Anything).
						Return([]*ent.DownloadRecord{{
							ID:                 9,
							TorrentHash:        "abc",
							DownloadClientName: "embedded",
							SelectionState:     downloadrecord.SelectionStatePending,
						}}, nil).Once()
					store.EXPECT().
						SyncDownloadStateForRecord(mock.Anything, uint32(9), false).
						Return(nil).Once()

					completed, err := pendingMgr.CheckStatus(ctx)

					Expect(err).NotTo(HaveOccurred())
					Expect(completed).To(BeEmpty())
					// UpdateDownloadRecordStatus/MarkRecordEpisodesImporting carry
					// no expectation above: calling either would panic the mock.
				})
			},
		)

		When(
			"a client-paused torrent belongs to a resolved-selection record",
			func() {
				// Negative control for the spec above: only selection_state=pending
				// suppresses the paused mirror. A record whose selection already
				// resolved (applied here; skipped/unsupported take the same path)
				// is paused exactly like any other in-flight record — hardcoding
				// paused=false in CheckStatus would leave this green too.
				It("syncs season state as paused=true", func() {
					configtest.Setup(map[string]any{
						"download_clients": []map[string]any{{
							"name": "embedded", "client_type": "builtin",
							"download_dir": "/downloads", "enabled": true,
						}},
					})
					client := &fakePassClient{
						torrent: &Torrent{Hash: "abc", Status: StatusPaused},
					}
					pendingMgr := New(store, client)
					store.EXPECT().
						ListDownloadingRecordsWithMovie(mock.Anything).
						Return([]*ent.DownloadRecord{{
							ID:                 8,
							TorrentHash:        "abc",
							DownloadClientName: "embedded",
							SelectionState:     downloadrecord.SelectionStateApplied,
						}}, nil).Once()
					store.EXPECT().
						SyncDownloadStateForRecord(mock.Anything, uint32(8), true).
						Return(nil).Once()

					completed, err := pendingMgr.CheckStatus(ctx)

					Expect(err).NotTo(HaveOccurred())
					Expect(completed).To(BeEmpty())
				})
			},
		)
	})

	Describe("RemoveTorrent", func() {
		When("the download client is unknown", func() {
			It("returns a not-found error", func() {
				configtest.Setup()
				Expect(
					mgr.RemoveTorrent(ctx, "ghost", "abc", false),
				).To(MatchError(ContainSubstring("not found")))
			})
		})
	})

	Describe("Test", func() {
		When("the supplied client type is unsupported", func() {
			It("returns ErrUnsupportedClient", func() {
				// Free-form TestParams bypass config's oneof validation, so an
				// unknown type still reaches buildClient's default guard.
				_, err := mgr.Test(ctx, TestParams{
					ClientType: "rtorrent",
					Host:       "rt.local",
				})
				Expect(err).To(MatchError(ErrUnsupportedClient))
			})
		})
	})

	Describe("TestByName", func() {
		When("the entry is missing", func() {
			It("returns ErrDownloadClientNotFound", func() {
				configtest.Setup()
				_, err := mgr.TestByName(ctx, "ghost")
				Expect(err).To(MatchError(ContainSubstring("not found")))
			})
		})
	})

	Describe("PurgeOldRecords", func() {
		BeforeEach(func() { configtest.Setup() })

		It("returns nil when both deletes succeed with zero rows", func() {
			cleaner := mgr.(Cleaner)
			store.EXPECT().DeleteCompletedDownloadRecordsBefore(
				mock.Anything, mock.AnythingOfType("time.Time"), []string(nil),
			).Return(0, nil).Once()
			store.EXPECT().DeleteFailedDownloadRecordsBefore(
				mock.Anything, mock.AnythingOfType("time.Time"), []string(nil),
			).Return(0, nil).Once()
			store.EXPECT().DeleteDismissedDownloadRecords(
				mock.Anything, []string(nil),
			).Return(0, nil).Once()
			Expect(cleaner.PurgeOldRecords(ctx)).To(Succeed())
		})

		It("passes the right cutoffs to each delete", func() {
			cleaner := mgr.(Cleaner)
			var compCutoff, failCutoff time.Time
			store.EXPECT().DeleteCompletedDownloadRecordsBefore(
				mock.Anything, mock.AnythingOfType("time.Time"), []string(nil),
			).Run(func(_ context.Context, c time.Time, _ []string) { compCutoff = c }).
				Return(2, nil).Once()
			store.EXPECT().DeleteFailedDownloadRecordsBefore(
				mock.Anything, mock.AnythingOfType("time.Time"), []string(nil),
			).Run(func(_ context.Context, c time.Time, _ []string) { failCutoff = c }).
				Return(1, nil).Once()
			store.EXPECT().DeleteDismissedDownloadRecords(
				mock.Anything, []string(nil),
			).Return(0, nil).Once()

			Expect(cleaner.PurgeOldRecords(ctx)).To(Succeed())
			Expect(
				time.Since(compCutoff),
			).To(BeNumerically("~", completedRecordRetention, time.Second))
			Expect(
				time.Since(failCutoff),
			).To(BeNumerically("~", failedRecordRetention, time.Second))
		})

		It("joins the errors of every delete that fails", func() {
			cleaner := mgr.(Cleaner)
			store.EXPECT().DeleteCompletedDownloadRecordsBefore(
				mock.Anything, mock.Anything, mock.Anything,
			).Return(0, errors.New("comp")).Once()
			store.EXPECT().DeleteFailedDownloadRecordsBefore(
				mock.Anything, mock.Anything, mock.Anything,
			).Return(0, errors.New("fail")).Once()
			store.EXPECT().DeleteDismissedDownloadRecords(
				mock.Anything, mock.Anything,
			).Return(0, errors.New("dismissed")).Once()
			err := cleaner.PurgeOldRecords(ctx)
			Expect(err).To(MatchError(ContainSubstring("comp")))
			Expect(err).To(MatchError(ContainSubstring("fail")))
			Expect(err).To(MatchError(ContainSubstring("dismissed")))
		})
	})

	Describe("Queue", func() {
		It("wraps the store error", func() {
			boom := errors.New("db boom")
			store.EXPECT().ListActiveDownloadRecords(mock.Anything).
				Return(nil, boom).Once()
			_, err := mgr.Queue(ctx)
			Expect(err).To(MatchError(boom))
		})

		It("orders by status, stalled after downloading, then progress", func() {
			now := time.Now()
			entries := []QueueEntry{
				{RecordID: 1, Status: "downloading", Progress: 0.42, CreatedAt: now},
				{RecordID: 2, Status: "paused", Progress: 0.9, CreatedAt: now},
				{RecordID: 3, Status: "downloading", Progress: 0.77, CreatedAt: now},
				{
					RecordID:  4,
					Status:    "importing",
					Progress:  1,
					CreatedAt: now.Add(-time.Hour),
				},
				{RecordID: 5, Status: "held", Progress: 1, CreatedAt: now},
				{
					RecordID:  6,
					Status:    "downloading",
					Progress:  0.42,
					CreatedAt: now.Add(time.Minute),
				},
				{RecordID: 7, Status: "error", Progress: 0.1, CreatedAt: now},
				{RecordID: 8, Status: "stalled", Progress: 0.5, CreatedAt: now},
				{RecordID: 9, Status: "stalled", Progress: 0.9, CreatedAt: now},
				{RecordID: 10, Status: "queued", Progress: 0.6, CreatedAt: now},
				{RecordID: 11, Status: "queued", CreatedAt: now.Add(-time.Hour)},
			}
			sortQueue(entries)
			ids := make([]uint32, 0, len(entries))
			for _, e := range entries {
				ids = append(ids, e.RecordID)
			}
			Expect(ids).To(Equal([]uint32{4, 5, 7, 3, 6, 1, 9, 8, 11, 10, 2}))
		})

		It("keeps a stalled torrent stalled rather than downloading", func() {
			Expect(liveQueueStatus(StatusStalled)).To(Equal("stalled"))
		})

		It("tells a torrent waiting for a slot from one downloading", func() {
			Expect(liveQueueStatus(StatusQueued)).To(Equal("queued"))
		})

		It("lists a pack's albums in id order", func() {
			rec := &ent.DownloadRecord{
				ID: 8, Title: "Upload", Status: downloadrecord.StatusImporting,
			}
			rec.Edges.Artist = &ent.Artist{ID: 1, Name: "Dr. Peacock"}
			rec.Edges.Albums = []*ent.Album{
				{ID: 12, Title: "Trip to Lapland"},
				{ID: 3, Title: "Proof 1"},
			}
			store.EXPECT().ListActiveDownloadRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			snap, err := mgr.Queue(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(snap.Items[0].PackAlbumIDs).To(Equal([]uint32{3, 12}))
			Expect(snap.Items[0].PackAlbumTitles).
				To(Equal([]string{"Proof 1", "Trip to Lapland"}))
		})

		It("maps importing records to progress 1.0 without polling", func() {
			rec := &ent.DownloadRecord{
				ID: 7, Title: "Dune", Status: downloadrecord.StatusImporting,
			}
			rec.Edges.Movie = &ent.Movie{ID: 1, Title: "Dune"}
			store.EXPECT().ListActiveDownloadRecords(mock.Anything).
				Return([]*ent.DownloadRecord{rec}, nil).Once()
			snap, err := mgr.Queue(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(snap.Items).To(HaveLen(1))
			Expect(snap.Items[0].Status).To(Equal("importing"))
			Expect(snap.Items[0].Progress).To(Equal(1.0))
		})

		It("serves the cached snapshot within the TTL (one store call)", func() {
			// Two calls in immediate succession land inside the 2s TTL
			// window, so the store is queried exactly once.
			store.EXPECT().ListActiveDownloadRecords(mock.Anything).
				Return(nil, nil).Once()
			_, err := mgr.Queue(ctx)
			Expect(err).NotTo(HaveOccurred())
			_, err = mgr.Queue(ctx)
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("CancelQueueItem", func() {
		It("propagates NotFound when the record is absent", func() {
			store.EXPECT().
				FindActiveDownloadRecordByID(mock.Anything, uint32(9)).
				Return(nil, &ent.NotFoundError{}).Once()
			err := mgr.CancelQueueItem(ctx, 9, false)
			Expect(ent.IsNotFound(err)).To(BeTrue())
		})

		It("deletes the record and reverts the movie (no client edge)", func() {
			rec := &ent.DownloadRecord{
				ID: 3, Status: downloadrecord.StatusDownloading,
			}
			rec.Edges.Movie = &ent.Movie{ID: 5}
			store.EXPECT().
				FindActiveDownloadRecordByID(mock.Anything, uint32(3)).
				Return(rec, nil).Once()
			store.EXPECT().
				DeleteDownloadRecord(mock.Anything, uint32(3)).
				Return(nil).Once()
			store.EXPECT().
				SettleMovieAfterDownload(mock.Anything, uint32(5)).
				Return(nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingEpisodes(mock.Anything).
				Return(0, nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingAlbumsAndBooks(mock.Anything).
				Return(0, nil).Once()
			Expect(mgr.CancelQueueItem(ctx, 3, false)).To(Succeed())
		})

		It("keeps the record as a rejected release with blocklist", func() {
			rec := &ent.DownloadRecord{
				ID: 3, Status: downloadrecord.StatusDownloading,
			}
			rec.Edges.Movie = &ent.Movie{ID: 5}
			store.EXPECT().
				FindActiveDownloadRecordByID(mock.Anything, uint32(3)).
				Return(rec, nil).Once()
			store.EXPECT().
				RejectCancelledRecord(
					mock.MatchedBy(events.DownloadStatusSuppressed),
					uint32(3), cancelledByHandReason,
				).
				Return(nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingEpisodes(mock.Anything).
				Return(0, nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingAlbumsAndBooks(mock.Anything).
				Return(0, nil).Once()
			Expect(mgr.CancelQueueItem(ctx, 3, true)).To(Succeed())
		})

		It("reverts an album's or episode's media in the same call", func() {
			rec := &ent.DownloadRecord{
				ID: 6, Status: downloadrecord.StatusDownloading,
			}
			rec.Edges.Album = &ent.Album{ID: 21}
			store.EXPECT().
				FindActiveDownloadRecordByID(mock.Anything, uint32(6)).
				Return(rec, nil).Once()
			store.EXPECT().
				DeleteDownloadRecord(mock.Anything, uint32(6)).
				Return(nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingEpisodes(mock.Anything).
				Return(0, nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingAlbumsAndBooks(mock.Anything).
				Return(1, nil).Once()
			Expect(mgr.CancelQueueItem(ctx, 6, false)).To(Succeed())
		})

		It("still reports the cancel when the revert fails", func() {
			rec := &ent.DownloadRecord{
				ID: 7, Status: downloadrecord.StatusDownloading,
			}
			rec.Edges.Book = &ent.Book{ID: 8}
			store.EXPECT().
				FindActiveDownloadRecordByID(mock.Anything, uint32(7)).
				Return(rec, nil).Once()
			store.EXPECT().
				DeleteDownloadRecord(mock.Anything, uint32(7)).
				Return(nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingEpisodes(mock.Anything).
				Return(0, errors.New("database is locked")).Once()
			Expect(mgr.CancelQueueItem(ctx, 7, false)).To(Succeed(),
				"the record is already gone; the monitor retries the revert")
		})

		DescribeTable(
			"files the cancellation against the record's owner",
			func(edges ent.DownloadRecordEdges, scope events.Scope, id uint32) {
				got, gotID, ok := cancelledOwner(&ent.DownloadRecord{Edges: edges})
				Expect(ok).To(BeTrue())
				Expect(got).To(Equal(scope))
				Expect(gotID).To(Equal(id))
			},
			Entry("a movie", ent.DownloadRecordEdges{Movie: &ent.Movie{ID: 1}},
				events.ScopeMovie, uint32(1)),
			Entry(
				"an episode",
				ent.DownloadRecordEdges{AnchorEpisode: &ent.Episode{ID: 2}},
				events.ScopeEpisode,
				uint32(2),
			),
			Entry("an album", ent.DownloadRecordEdges{Album: &ent.Album{ID: 3}},
				events.ScopeAlbum, uint32(3)),
			Entry("a book", ent.DownloadRecordEdges{Book: &ent.Book{ID: 4}},
				events.ScopeBook, uint32(4)),
			Entry(
				"a discography pack",
				ent.DownloadRecordEdges{Artist: &ent.Artist{ID: 5}},
				events.ScopeArtist,
				uint32(5),
			),
		)

		It("has no owner for a record matching nothing", func() {
			_, _, ok := cancelledOwner(&ent.DownloadRecord{})
			Expect(ok).To(BeFalse())
		})

		It("refuses a held record without touching it", func() {
			store.EXPECT().
				FindActiveDownloadRecordByID(mock.Anything, uint32(4)).
				Return(&ent.DownloadRecord{
					ID: 4, Status: downloadrecord.StatusHeld,
				}, nil).Once()
			Expect(mgr.CancelQueueItem(ctx, 4, false)).To(MatchError(ErrRecordHeld))
		})
	})

	Describe("PurgeRecordForHash", func() {
		It("is a no-op when no record tracks the hash", func() {
			store.EXPECT().
				FindLiveDownloadRecordByHash(mock.Anything, "H").
				Return(nil, nil).Once()
			Expect(mgr.PurgeRecordForHash(ctx, "H")).To(Succeed())
		})

		It("deletes the record and reverts its movie", func() {
			rec := &ent.DownloadRecord{
				ID: 7, Status: downloadrecord.StatusDownloading, TorrentHash: "H",
			}
			rec.Edges.Movie = &ent.Movie{ID: 5}
			store.EXPECT().
				FindLiveDownloadRecordByHash(mock.Anything, "H").
				Return(rec, nil).Once()
			store.EXPECT().
				DeleteDownloadRecord(mock.Anything, uint32(7)).
				Return(nil).Once()
			store.EXPECT().
				SettleMovieAfterDownload(mock.Anything, uint32(5)).
				Return(nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingEpisodes(mock.Anything).
				Return(0, nil).Once()
			store.EXPECT().
				RevertOrphanedDownloadingAlbumsAndBooks(mock.Anything).
				Return(0, nil).Once()
			Expect(mgr.PurgeRecordForHash(ctx, "H")).To(Succeed())
		})
	})

	Describe("PauseQueueItem", func() {
		It("propagates NotFound when the record is absent", func() {
			store.EXPECT().
				FindActiveDownloadRecordByID(mock.Anything, uint32(1)).
				Return(nil, &ent.NotFoundError{}).Once()
			Expect(ent.IsNotFound(mgr.PauseQueueItem(ctx, 1))).To(BeTrue())
		})

		It("refuses a held record", func() {
			store.EXPECT().
				FindActiveDownloadRecordByID(mock.Anything, uint32(2)).
				Return(&ent.DownloadRecord{
					ID: 2, Status: downloadrecord.StatusHeld,
				}, nil).Once()
			Expect(mgr.PauseQueueItem(ctx, 2)).To(MatchError(ErrRecordHeld))
		})
	})
})

// stubClient is a no-op Client used to assert buildClient returns the injected
// builtin engine by pointer identity. A local stub (rather than
// download/mocks) keeps this internal test package free of the import cycle
// download/mocks → download.
type stubClient struct{}

func (stubClient) AddTorrent(context.Context, TorrentSource) (string, error) {
	return "", nil
}

func (stubClient) GetTorrent(context.Context, string) (*Torrent, error) {
	return nil, nil
}

func (stubClient) ListTorrents(context.Context) ([]Torrent, error) {
	return nil, nil
}
func (stubClient) RemoveTorrent(context.Context, string, bool) error { return nil }
func (stubClient) PauseTorrent(context.Context, string) error        { return nil }
func (stubClient) ResumeTorrent(context.Context, string) error       { return nil }
func (stubClient) TestConnection(context.Context) error              { return nil }

func (stubClient) ListFiles(context.Context, string) ([]TorrentFile, error) {
	return nil, nil
}

func (stubClient) SetWantedFiles(context.Context, string, []int) error { return nil }

var _ = Describe("GrabAlbum and GrabBook", Label("unit", "downloads"), func() {
	var (
		ctx    context.Context
		store  *dbmocks.MockStore
		mgr    Downloader
		client *fakeSelectiveClient
	)

	result := indexer.SearchResult{
		Title:    "Release",
		Download: "magnet:?xt=urn:btih:deadbeef",
	}

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		client = &fakeSelectiveClient{addHash: "abc123"}
		mgr = New(store, client)
		store.EXPECT().
			FindLiveDownloadRecordByHash(mock.Anything, mock.Anything).
			Return(nil, nil).Maybe()
		// The whole-torrent grab: what these specs file does not depend on
		// selecting files.
		configtest.Setup(map[string]any{
			"download": map[string]any{"selective_files": false},
			"download_clients": []map[string]any{{
				"name": "embedded", "client_type": "builtin",
				"download_dir": "/downloads", "enabled": true,
			}},
		})
	})

	It("GrabAlbum files the record under the album only", func() {
		store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
			func(p db.CreateDownloadRecordParams) bool {
				return p.AlbumID == 7 && p.MovieID == 0 && p.EpisodeID == 0 &&
					len(p.EpisodeIDs) == 0 && p.BookID == 0 && p.BookKind == ""
			},
		)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()

		rec, err := mgr.GrabAlbum(ctx, result, 7, downloadrecord.ReplaceModeNone)

		Expect(err).NotTo(HaveOccurred())
		Expect(rec.ID).To(BeEquivalentTo(42))
		Expect(client.addTorrentCalls).To(Equal(1))
	})

	It("stores the album grab's replace mode on the record at create", func() {
		store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
			func(p db.CreateDownloadRecordParams) bool {
				return p.AlbumID == 7 &&
					p.ReplaceMode == downloadrecord.ReplaceModeUpgrades
			},
		)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()

		_, err := mgr.GrabAlbum(ctx, result, 7, downloadrecord.ReplaceModeUpgrades)

		Expect(err).NotTo(HaveOccurred())
	})

	Describe("GrabArtistPack", func() {
		It("stores the pack grab's replace mode on the record at create", func() {
			store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
				Return([]*ent.Album{{ID: 10}}, nil).Once()
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return p.ArtistID == 3 &&
						p.ReplaceMode == downloadrecord.ReplaceModeAll
				},
			)).Return(&ent.DownloadRecord{ID: 44}, nil).Once()
			store.EXPECT().SetAlbumStatus(
				mock.Anything, uint32(10), mock.Anything, album.StatusDownloading,
			).Return(true, nil).Once()

			_, err := mgr.GrabArtistPack(
				ctx,
				result,
				3,
				downloadrecord.ReplaceModeAll,
			)

			Expect(err).NotTo(HaveOccurred())
		})

		It(
			"files the record under the artist and links the linkable albums",
			func() {
				store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
					Return([]*ent.Album{{ID: 10}, {ID: 11}}, nil).Once()
				store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
					func(p db.CreateDownloadRecordParams) bool {
						return p.ArtistID == 3 && p.AlbumID == 0 &&
							len(
								p.AlbumIDs,
							) == 2 && p.AlbumIDs[0] == 10 && p.AlbumIDs[1] == 11
					},
				)).Return(&ent.DownloadRecord{ID: 44}, nil).Once()
				for _, id := range []uint32{10, 11} {
					store.EXPECT().SetAlbumStatus(
						mock.Anything, id,
						[]album.Status{
							album.StatusWanted,
							album.StatusPaused,
							album.StatusFailed,
						},
						album.StatusDownloading,
					).Return(true, nil).Once()
				}

				rec, err := mgr.GrabArtistPack(
					ctx,
					result,
					3,
					downloadrecord.ReplaceModeNone,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(rec.ID).To(BeEquivalentTo(44))
				Expect(client.addTorrentCalls).To(Equal(1))
			},
		)

		It(
			"refuses a pack with no linkable album before touching the client",
			func() {
				store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
					Return(nil, nil).Once()

				_, err := mgr.GrabArtistPack(
					ctx,
					result,
					3,
					downloadrecord.ReplaceModeNone,
				)

				Expect(err).To(MatchError(ErrNoWantedFiles))
				Expect(client.addTorrentCalls).To(BeZero())
			},
		)

		It("leaves the albums alone when the torrent is not added", func() {
			store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
				Return([]*ent.Album{{ID: 10}}, nil).Once()
			client.addErr = errors.New("client refused")

			_, err := mgr.GrabArtistPack(
				ctx,
				result,
				3,
				downloadrecord.ReplaceModeNone,
			)

			Expect(err).To(MatchError(ContainSubstring("client refused")))
		})

		It("carries on when an album's status write fails", func() {
			store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
				Return([]*ent.Album{{ID: 10}}, nil).Once()
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.Anything).
				Return(&ent.DownloadRecord{ID: 44}, nil).Once()
			store.EXPECT().
				SetAlbumStatus(mock.Anything, uint32(10), mock.Anything, mock.Anything).
				Return(false, errors.New("locked")).
				Once()

			_, err := mgr.GrabArtistPack(
				ctx,
				result,
				3,
				downloadrecord.ReplaceModeNone,
			)
			Expect(err).NotTo(HaveOccurred())
		})

		It("surfaces a failed album listing", func() {
			store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
				Return(nil, errors.New("locked")).Once()
			_, err := mgr.GrabArtistPack(
				ctx,
				result,
				3,
				downloadrecord.ReplaceModeNone,
			)
			Expect(err).To(MatchError(ContainSubstring("list pack albums")))
		})
	})

	It("GrabBook files the record under the book with the slot kind", func() {
		store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
			func(p db.CreateDownloadRecordParams) bool {
				return p.BookID == 9 &&
					p.BookKind == downloadrecord.BookKindAudiobook &&
					p.MovieID == 0 && p.EpisodeID == 0 && p.AlbumID == 0
			},
		)).Return(&ent.DownloadRecord{ID: 43}, nil).Once()

		rec, err := mgr.GrabBook(ctx, result, 9, mediafile.BookKindAudiobook)

		Expect(err).NotTo(HaveOccurred())
		Expect(rec.ID).To(BeEquivalentTo(43))
		Expect(client.addTorrentCalls).To(Equal(1))
	})
})

var _ = Describe("buildClient builtin", Label("unit", "downloads"), func() {
	It("returns the injected engine", func() {
		engine := &stubClient{}
		d := New(nil, engine).(*download)
		c, err := d.buildClient(config.DownloadClientEntry{
			ClientType: "builtin", Name: "embedded",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(c).To(BeIdenticalTo(engine))
	})

	It("errors when no engine is running", func() {
		d := New(nil, nil).(*download)
		_, err := d.buildClient(config.DownloadClientEntry{
			ClientType: "builtin", Name: "embedded",
		})
		Expect(err).To(MatchError(ErrUnsupportedClient))
		Expect(err.Error()).To(ContainSubstring("restart"))
	})
})

// fakeSelectiveClient is a spy Client recording AddTorrent/SetWantedFiles
// calls for the selective-grab specs below — a hand-rolled fake instead of
// download/mocks for the same import-cycle reason as stubClient.
type fakeSelectiveClient struct {
	stubClient
	addTorrentCalls int
	addTorrentSrc   TorrentSource
	addHash         string
	addErr          error
	setWantedCalls  int
	setWantedHash   string
	setWantedFiles  []int
	setWantedErr    error
	listFilesCalls  int
	listFilesHash   string
	listFilesResult []TorrentFile
	listFilesErr    error
	resumeCalls     int
	getTorrentErr   error
}

func (f *fakeSelectiveClient) GetTorrent(context.Context, string) (*Torrent, error) {
	return nil, f.getTorrentErr
}

func (f *fakeSelectiveClient) ResumeTorrent(context.Context, string) error {
	f.resumeCalls++
	return nil
}

func (f *fakeSelectiveClient) ListFiles(
	_ context.Context, hash string,
) ([]TorrentFile, error) {
	f.listFilesCalls++
	f.listFilesHash = hash
	return f.listFilesResult, f.listFilesErr
}

func (f *fakeSelectiveClient) AddTorrent(
	_ context.Context, src TorrentSource,
) (string, error) {
	f.addTorrentCalls++
	f.addTorrentSrc = src
	if f.addErr != nil {
		return "", f.addErr
	}
	return f.addHash, nil
}

func (f *fakeSelectiveClient) SetWantedFiles(
	_ context.Context, hash string, wanted []int,
) error {
	f.setWantedCalls++
	f.setWantedHash = hash
	f.setWantedFiles = wanted
	return f.setWantedErr
}

var _ = Describe("GrabEpisode selective files", Label("unit", "downloads"), func() {
	var (
		ctx    context.Context
		store  *dbmocks.MockStore
		mgr    Downloader
		client *fakeSelectiveClient
		srv    *httptest.Server
	)

	// twoEpisodeRelease serves a 2-file torrent (S01E01, S01E02, both above the
	// episode floor) over an httptest server addressed by one enabled indexer,
	// with a builtin download client wired to the fake, and returns the
	// release plus a show whose season holds the two matching episodes
	// (21, 22). resolveTorrentSource has to actually fetch bytes for Flow A to
	// engage (it gates on len(src.Bytes) > 0), which is why this fetches for
	// real instead of stubbing TorrentSource directly.
	// serveRelease serves a torrent of files (each above the episode floor)
	// the same way and returns the release naming it.
	serveRelease := func(
		selectiveFiles bool, title string, files ...string,
	) indexer.SearchResult {
		info := metainfo.Info{Name: "Show"}
		for _, f := range files {
			info.Files = append(info.Files, metainfo.FileInfo{
				Path: []string{f}, Length: aboveFloor,
			})
		}
		raw := buildTorrentBytes(info)
		srv = httptest.NewServer(http.HandlerFunc(
			func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(raw) },
		))
		DeferCleanup(srv.Close)
		endpoint, err := url.Parse(srv.URL)
		Expect(err).NotTo(HaveOccurred())
		port, err := strconv.Atoi(endpoint.Port())
		Expect(err).NotTo(HaveOccurred())
		configtest.Setup(map[string]any{
			"download": map[string]any{"selective_files": selectiveFiles},
			"indexers": []map[string]any{{
				"name": "tracker", "host": endpoint.Hostname(), "port": port,
				"api_key": "k", "protocol": "torznab", "enabled": true,
			}},
			"download_clients": []map[string]any{{
				"name": "embedded", "client_type": "builtin",
				"download_dir": "/downloads", "enabled": true,
			}},
		})
		return indexer.SearchResult{Title: title, Download: srv.URL + "/dl"}
	}
	twoEpisodeRelease := func(selectiveFiles bool) (indexer.SearchResult, *ent.TVShow) {
		show := &ent.TVShow{
			ID:   1,
			Type: tvshow.TypeStandard,
			Edges: ent.TVShowEdges{Seasons: []*ent.Season{{
				Number: 1,
				Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
					{ID: 21, Number: 1},
					{ID: 22, Number: 2},
				}},
			}}},
		}
		result := serveRelease(
			selectiveFiles, "Show S01", "Show.S01E01.mkv", "Show.S01E02.mkv",
		)
		return result, show
	}
	// A special (id 90, season 0) known by its title alone.
	specialShow := func() *ent.TVShow {
		return &ent.TVShow{
			ID:    1,
			Title: "Show",
			Type:  tvshow.TypeStandard,
			Edges: ent.TVShowEdges{Seasons: []*ent.Season{{
				Number: 0,
				Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
					{ID: 90, Number: 4, Title: "The Lost Night"},
				}},
			}}},
		}
	}

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		client = &fakeSelectiveClient{addHash: "abc123"}
		mgr = New(store, client)
		store.EXPECT().
			FindLiveDownloadRecordByHash(mock.Anything, mock.Anything).
			Return(nil, nil).Maybe()
		// The §4.6 hash pre-check runs before Flow A on every grab whose
		// selective_files is on; these specs are all about a hash with no live
		// record behind it. Maybe rather than Once because the flag-off spec
		// below must not reach it at all, and asserts that itself.
		store.EXPECT().
			FindWidenableDownloadRecordByHash(mock.Anything, mock.Anything).
			Return(nil, nil).Maybe()
	})

	It("zero matches: never calls AddTorrent, error wraps ErrNoWantedFiles", func() {
		result, show := twoEpisodeRelease(true)
		// Wanted episode 999 doesn't exist on the season, so nothing matches.
		store.EXPECT().
			TVShowForEpisode(mock.Anything, uint32(21)).
			Return(show, nil).Once()

		_, err := mgr.GrabEpisode(ctx, result, 21, []uint32{999})

		Expect(errors.Is(err, ErrNoWantedFiles)).To(BeTrue())
		Expect(client.addTorrentCalls).To(Equal(0))
	})

	It("a special named by title: its file is kept, the rest skipped", func() {
		result := serveRelease(true, "Show.The.Lost.Night.1080p.WEB-GRP",
			"Show.The.Lost.Night.1080p.mkv", "Show.The.Lost.Night.Trailer.mkv")
		store.EXPECT().
			TVShowForEpisode(mock.Anything, uint32(90)).
			Return(specialShow(), nil).Once()
		store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
			func(p db.CreateDownloadRecordParams) bool {
				return p.EpisodeID == 90 &&
					p.SelectionState == downloadrecord.SelectionStateApplied &&
					len(p.SelectedFiles) == 1 && p.SelectedFiles[0] == 0
			},
		)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()
		store.EXPECT().SetDownloadRecordSelection(
			mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
			[]int{0}, aboveFloor,
		).Return(nil).Once()

		_, err := mgr.GrabEpisode(ctx, result, 90, []uint32{90})

		Expect(err).NotTo(HaveOccurred())
		Expect(client.addTorrentSrc.WantedFiles).To(Equal([]int{0}))
	})

	It("a special's lone unnamed video: grabbed whole, never refused", func() {
		result := serveRelease(
			true,
			"Show.The.Lost.Night.1080p.WEB-GRP",
			"feature.mkv",
		)
		store.EXPECT().
			TVShowForEpisode(mock.Anything, uint32(90)).
			Return(specialShow(), nil).Once()
		store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
			func(p db.CreateDownloadRecordParams) bool {
				return p.EpisodeID == 90 && p.SelectionState == ""
			},
		)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()

		_, err := mgr.GrabEpisode(ctx, result, 90, []uint32{90})

		Expect(err).NotTo(HaveOccurred())
		Expect(client.addTorrentCalls).To(Equal(1))
		Expect(client.addTorrentSrc.Selective).To(BeFalse())
	})

	It("a special's release holding another episode: ErrNoWantedFiles", func() {
		result := serveRelease(true, "Show.The.Lost.Night.1080p.WEB-GRP",
			"Show.S03E02.1080p.mkv")
		show := specialShow()
		show.Edges.Seasons = append(show.Edges.Seasons, &ent.Season{
			Number: 3,
			Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
				{ID: 32, Number: 2},
			}},
		})
		store.EXPECT().
			TVShowForEpisode(mock.Anything, uint32(90)).
			Return(show, nil).Once()

		_, err := mgr.GrabEpisode(ctx, result, 90, []uint32{90})

		Expect(errors.Is(err, ErrNoWantedFiles)).To(BeTrue())
		Expect(client.addTorrentCalls).To(Equal(0))
	})

	It(
		"partial match: AddTorrent gets the keep-set, record applied, SetWantedFiles confirmed",
		func() {
			result, show := twoEpisodeRelease(true)
			store.EXPECT().
				TVShowForEpisode(mock.Anything, uint32(21)).
				Return(show, nil).Once()
			// The keep-set is part of the insert, not only of the post-add
			// confirmation: a confirmation that fails for any reason other than
			// ErrNotSupported leaves the record applied, and an applied record
			// with no selected_files renders "0 B of 24 GB selected".
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return p.EpisodeID == 21 &&
						p.SelectionState == downloadrecord.SelectionStateApplied &&
						len(p.EpisodeIDs) == 1 && p.EpisodeIDs[0] == 21 &&
						len(p.SelectedFiles) == 1 && p.SelectedFiles[0] == 0 &&
						p.SelectedBytes == aboveFloor
				},
			)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()
			store.EXPECT().SetDownloadRecordSelection(
				mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
				[]int{0}, aboveFloor,
			).Return(nil).Once()

			_, err := mgr.GrabEpisode(ctx, result, 21, []uint32{21})

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentCalls).To(Equal(1))
			Expect(client.addTorrentSrc.Selective).To(BeTrue())
			Expect(client.addTorrentSrc.WantedFiles).To(Equal([]int{0}))
			Expect(client.setWantedCalls).To(Equal(1))
			Expect(client.setWantedHash).To(Equal("abc123"))
			Expect(client.setWantedFiles).To(Equal([]int{0}))
		},
	)

	It(
		"every candidate wanted: whole grab, record left at the skipped default",
		func() {
			// The matched == videoTotal arm: selecting here would be a no-op
			// selection, so the grab collapses back to a plain whole-torrent one
			// and the record never claims to be selective.
			result, show := twoEpisodeRelease(true)
			store.EXPECT().
				TVShowForEpisode(mock.Anything, uint32(21)).
				Return(show, nil).Once()
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return p.SelectionState == "" &&
						p.SelectedFiles == nil && p.SelectedBytes == 0
				},
			)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()

			_, err := mgr.GrabEpisode(ctx, result, 21, []uint32{21, 22})

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentCalls).To(Equal(1))
			Expect(client.addTorrentSrc.Selective).To(BeFalse())
			Expect(client.addTorrentSrc.WantedFiles).To(BeNil())
			// SetDownloadRecordSelection carries no expectation above: calling
			// it would panic the mock.
			Expect(client.setWantedCalls).To(Equal(0))
		},
	)

	It(
		"SetWantedFiles ErrNotSupported flips the record unsupported; grab still succeeds",
		func() {
			result, show := twoEpisodeRelease(true)
			client.setWantedErr = ErrNotSupported
			store.EXPECT().
				TVShowForEpisode(mock.Anything, uint32(21)).
				Return(show, nil).Once()
			store.EXPECT().
				CreateDownloadRecord(mock.Anything, mock.Anything).
				Return(&ent.DownloadRecord{ID: 42}, nil).Once()
			store.EXPECT().SetDownloadRecordSelection(
				mock.Anything, uint32(42),
				downloadrecord.SelectionStateUnsupported, []int(nil), int64(0),
			).Return(nil).Once()

			_, err := mgr.GrabEpisode(ctx, result, 21, []uint32{21})

			Expect(err).NotTo(HaveOccurred())
			Expect(client.setWantedCalls).To(Equal(1))
		},
	)

	It(
		"nil wantedEpisodes: no decode, no SetWantedFiles, whole-torrent grab",
		func() {
			result, _ := twoEpisodeRelease(true)
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return len(p.EpisodeIDs) == 0 && p.SelectionState == ""
				},
			)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()

			_, err := mgr.GrabEpisode(ctx, result, 21, nil)

			Expect(err).NotTo(HaveOccurred())
			// TVShowForEpisode carries no expectation above: calling it would
			// panic the mock, so reaching here proves the gate never opened.
			Expect(client.addTorrentSrc.Selective).To(BeFalse())
			Expect(client.addTorrentSrc.WantedFiles).To(BeNil())
			Expect(client.setWantedCalls).To(Equal(0))
		},
	)

	It(
		"selective_files off: identical to a nil wanted set even with one present",
		func() {
			result, _ := twoEpisodeRelease(false)
			store.EXPECT().
				CreateDownloadRecord(mock.Anything, mock.Anything).
				Return(&ent.DownloadRecord{ID: 42}, nil).Once()

			_, err := mgr.GrabEpisode(ctx, result, 21, []uint32{21})

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentSrc.Selective).To(BeFalse())
			Expect(client.setWantedCalls).To(Equal(0))
			// The §4.6 hash pre-check is part of the feature, so off means it
			// never runs — duplicate detection is AddTorrent's again.
			store.AssertNotCalled(
				GinkgoT(), "FindWidenableDownloadRecordByHash",
				mock.Anything, mock.Anything,
			)
		},
	)

	It(
		"magnet: no bytes to inspect, record created pending, no SetWantedFiles",
		func() {
			configtest.Setup(map[string]any{
				"download": map[string]any{"selective_files": true},
				"download_clients": []map[string]any{{
					"name": "embedded", "client_type": "builtin",
					"download_dir": "/downloads", "enabled": true,
				}},
			})
			result := indexer.SearchResult{
				Title:    "Show S01",
				Download: "magnet:?xt=urn:btih:deadbeef",
			}
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return p.EpisodeID == 21 &&
						p.SelectionState == downloadrecord.SelectionStatePending &&
						len(p.EpisodeIDs) == 1 && p.EpisodeIDs[0] == 21
				},
			)).Return(&ent.DownloadRecord{ID: 43}, nil).Once()

			_, err := mgr.GrabEpisode(ctx, result, 21, []uint32{21})

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentCalls).To(Equal(1))
			Expect(client.addTorrentSrc.Selective).To(BeTrue())
			Expect(client.addTorrentSrc.WantedFiles).To(BeNil())
			// TVShowForEpisode and SetWantedFiles carry no expectation above:
			// calling either would panic the mock — the pass owns resolution.
			Expect(client.setWantedCalls).To(Equal(0))
		},
	)
})

type fakeSpaceSelectiveClient struct {
	fakeSelectiveClient
	space spaceClient
}

func (f *fakeSpaceSelectiveClient) FreeSpace(ctx context.Context) (int64, error) {
	return f.space.FreeSpace(ctx)
}

func (f *fakeSpaceSelectiveClient) ListTorrents(
	ctx context.Context,
) ([]Torrent, error) {
	return f.space.ListTorrents(ctx)
}

var _ = Describe("GrabAlbum and GrabArtistPack selective files",
	Label("unit", "downloads"), func() {
		var (
			ctx    context.Context
			store  *dbmocks.MockStore
			mgr    Downloader
			client *fakeSelectiveClient
		)

		// serve hands out a .torrent of info over an httptest server addressed
		// by one enabled indexer, with a builtin client and download settings.
		serve := func(
			download map[string]any, info metainfo.Info,
		) indexer.SearchResult {
			GinkgoHelper()
			raw := buildTorrentBytes(info)
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) {
					defer GinkgoRecover()
					_, err := w.Write(raw)
					Expect(err).NotTo(HaveOccurred())
				},
			))
			DeferCleanup(srv.Close)
			endpoint, err := url.Parse(srv.URL)
			Expect(err).NotTo(HaveOccurred())
			port, err := strconv.Atoi(endpoint.Port())
			Expect(err).NotTo(HaveOccurred())
			configtest.Setup(map[string]any{
				"download": download,
				"indexers": []map[string]any{{
					"name": "tracker", "host": endpoint.Hostname(), "port": port,
					"api_key": "k", "protocol": "torznab", "enabled": true,
				}},
				"download_clients": []map[string]any{{
					"name": "embedded", "client_type": "builtin",
					"download_dir": "/downloads", "enabled": true,
				}},
			})
			return indexer.SearchResult{
				Title: info.Name, Size: 1 << 30, Download: srv.URL + "/dl",
			}
		}
		selective := map[string]any{"selective_files": true}

		albumInfo := func() metainfo.Info {
			info := metainfo.Info{Name: strings.TrimSuffix(folder, "/")}
			for _, f := range fortitudeFiles() {
				info.Files = append(info.Files, metainfo.FileInfo{
					Path:   []string{strings.TrimPrefix(f.Path, folder)},
					Length: f.Size,
				})
			}
			return info
		}

		packInfo := func() metainfo.Info {
			file := func(size int64, path ...string) metainfo.FileInfo {
				return metainfo.FileInfo{Path: path, Length: size}
			}
			return metainfo.Info{
				Name: "Gojira - Discography",
				Files: []metainfo.FileInfo{
					file(10<<20, "2016 - Magma", "01 - The Shooting Star.flac"),
					file(30<<20, "2021 - Fortitude", "01 - Born for One Thing.flac"),
					file(40<<20, "2021 - Fortitude", "02 - Amazonia.flac"),
					file(35<<20, "2021 - Fortitude", "03 - Another World.flac"),
					file(1<<20, "Scans", "front.jpg"),
				},
			}
		}

		BeforeEach(func() {
			ctx = context.Background()
			store = dbmocks.NewMockStore(GinkgoT())
			client = &fakeSelectiveClient{addHash: "abc123"}
			mgr = New(store, client)
			store.EXPECT().
				FindLiveDownloadRecordByHash(mock.Anything, mock.Anything).
				Return(nil, nil).Maybe()
			store.EXPECT().
				FindWidenableDownloadRecordByHash(mock.Anything, mock.Anything).
				Return(nil, nil).Maybe()
		})

		It("adds an album .torrent with only the wanted track selected", func() {
			result := serve(selective, albumInfo())
			store.EXPECT().FindAlbumByID(mock.Anything, uint32(1)).
				Return(fortitude(), nil).Once()
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return p.AlbumID == 1 &&
						p.SelectionState == downloadrecord.SelectionStateApplied &&
						slices.Equal(p.SelectedFiles, []int{1}) &&
						p.SelectedBytes == 40<<20
				},
			)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()
			store.EXPECT().SetDownloadRecordSelection(
				mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
				[]int{1}, int64(40<<20),
			).Return(nil).Once()

			_, err := mgr.GrabAlbum(ctx, result, 1, downloadrecord.ReplaceModeNone)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentSrc.Selective).To(BeTrue())
			Expect(client.addTorrentSrc.WantedFiles).To(Equal([]int{1}))
			Expect(client.setWantedFiles).To(Equal([]int{1}))
		})

		It(
			"adds an album .torrent whole when the wanted track has no file by name",
			func() {
				info := albumInfo()
				info.Files[1].Path = []string{"Track Two.flac"}
				result := serve(selective, info)
				store.EXPECT().FindAlbumByID(mock.Anything, uint32(1)).
					Return(fortitude(), nil).Once()
				store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
					func(p db.CreateDownloadRecordParams) bool {
						return p.SelectionState == "" && p.SelectedFiles == nil
					},
				)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()

				_, err := mgr.GrabAlbum(
					ctx, result, 1, downloadrecord.ReplaceModeNone,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(client.addTorrentSrc.Selective).To(BeFalse())
				Expect(client.addTorrentSrc.WantedFiles).To(BeNil())
				Expect(client.setWantedCalls).To(BeZero())
			},
		)

		It("refuses a pack .torrent no folder of which names a linked album",
			func() {
				result := serve(selective, packInfo())
				store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
					Return([]*ent.Album{{ID: 2}}, nil).Once()
				store.EXPECT().FindAlbumByID(mock.Anything, uint32(2)).Return(
					albumOf(2, "Mobile Infantry", 2000,
						trackOf(9, 1, 1, "X", true)),
					nil,
				).Once()

				_, err := mgr.GrabArtistPack(
					ctx, result, 3, downloadrecord.ReplaceModeNone,
				)

				Expect(errors.Is(err, ErrNoWantedFiles)).To(BeTrue())
				Expect(client.addTorrentCalls).To(BeZero())
			})

		It("adds a pack .torrent with only the linked albums' wanted files",
			func() {
				result := serve(selective, packInfo())
				store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
					Return([]*ent.Album{{ID: 1}}, nil).Once()
				store.EXPECT().FindAlbumByID(mock.Anything, uint32(1)).
					Return(fortitude(), nil).Once()
				store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
					func(p db.CreateDownloadRecordParams) bool {
						return p.ArtistID == 3 &&
							p.SelectionState == downloadrecord.SelectionStateApplied &&
							slices.Equal(p.SelectedFiles, []int{2}) &&
							p.SelectedBytes == 40<<20
					},
				)).Return(&ent.DownloadRecord{ID: 44}, nil).Once()
				store.EXPECT().SetDownloadRecordSelection(
					mock.Anything, uint32(44), downloadrecord.SelectionStateApplied,
					[]int{2}, int64(40<<20),
				).Return(nil).Once()
				store.EXPECT().SetAlbumStatus(
					mock.Anything, uint32(1), mock.Anything, album.StatusDownloading,
				).Return(true, nil).Once()

				_, err := mgr.GrabArtistPack(
					ctx, result, 3, downloadrecord.ReplaceModeNone,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(client.addTorrentSrc.Selective).To(BeTrue())
				Expect(client.addTorrentSrc.WantedFiles).To(Equal([]int{2}))
			})

		It("parks an album magnet pending", func() {
			configtest.Setup(map[string]any{
				"download": selective,
				"download_clients": []map[string]any{{
					"name": "embedded", "client_type": "builtin",
					"download_dir": "/downloads", "enabled": true,
				}},
			})
			result := indexer.SearchResult{
				Title:    "Gojira - Fortitude",
				Download: "magnet:?xt=urn:btih:deadbeef",
			}
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return p.AlbumID == 1 &&
						p.SelectionState == downloadrecord.SelectionStatePending
				},
			)).Return(&ent.DownloadRecord{ID: 43}, nil).Once()
			notified := 0
			mgr.(SelectionNotifier).OnSelectionPending(func() { notified++ })

			_, err := mgr.GrabAlbum(ctx, result, 1, downloadrecord.ReplaceModeNone)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentSrc.Selective).To(BeTrue())
			Expect(client.addTorrentSrc.WantedFiles).To(BeNil())
			Expect(client.setWantedCalls).To(BeZero())
			Expect(notified).To(Equal(1))
		})

		It("grabs whole with selective_files off", func() {
			// No .cue in this release: the CUE-image check would load the
			// album too, and FindAlbumByID must stay uncalled here.
			info := albumInfo()
			info.Files = info.Files[:4]
			result := serve(map[string]any{"selective_files": false}, info)
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return p.AlbumID == 1 && p.SelectionState == ""
				},
			)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()
			notified := 0
			mgr.(SelectionNotifier).OnSelectionPending(func() { notified++ })

			_, err := mgr.GrabAlbum(ctx, result, 1, downloadrecord.ReplaceModeNone)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentSrc.Selective).To(BeFalse())
			Expect(client.addTorrentSrc.WantedFiles).To(BeNil())
			Expect(client.setWantedCalls).To(BeZero())
			Expect(notified).To(BeZero())
		})

		It("checks free space against the selected bytes", func() {
			spacer := &fakeSpaceSelectiveClient{space: spaceClient{free: 100 << 20}}
			spacer.addHash = "abc123"
			mgr = New(store, spacer)
			result := serve(map[string]any{
				"selective_files":  true,
				"space_check":      true,
				"space_reserve_gb": 0,
			}, albumInfo())
			store.EXPECT().FindAlbumByID(mock.Anything, uint32(1)).
				Return(fortitude(), nil).Once()
			store.EXPECT().
				CreateDownloadRecord(mock.Anything, mock.Anything).
				Return(&ent.DownloadRecord{ID: 42}, nil).Once()
			store.EXPECT().SetDownloadRecordSelection(
				mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
				[]int{1}, int64(40<<20),
			).Return(nil).Once()

			_, err := mgr.GrabAlbum(ctx, result, 1, downloadrecord.ReplaceModeNone)

			Expect(err).NotTo(HaveOccurred())
			Expect(spacer.addTorrentCalls).To(Equal(1))
		})
	})

// fakePrefetchClient adds a MagnetMetadataFetcher implementation on top of
// fakeSelectiveClient. It is a separate type (rather than a method on
// fakeSelectiveClient itself) so the existing magnet specs above, which use
// a plain *fakeSelectiveClient, keep exercising a client that does NOT carry
// the optional capability — client.(MagnetMetadataFetcher) must fail for them.
type fakePrefetchClient struct {
	fakeSelectiveClient
	fetchCalls  int
	fetchMagnet string
	fetchBytes  []byte
	fetchErr    error
}

func (f *fakePrefetchClient) FetchMagnetMetadata(
	_ context.Context, magnet string,
) ([]byte, error) {
	f.fetchCalls++
	f.fetchMagnet = magnet
	return f.fetchBytes, f.fetchErr
}

var _ = Describe("GrabEpisode magnet prefetch", Label("unit", "downloads"), func() {
	var (
		ctx    context.Context
		store  *dbmocks.MockStore
		mgr    Downloader
		client *fakePrefetchClient
	)

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		client = &fakePrefetchClient{
			addHash: "abc123",
		}
		mgr = New(store, client)
		// The §4.6 hash pre-check runs before Flow A on every grab.
		store.EXPECT().
			FindWidenableDownloadRecordByHash(mock.Anything, mock.Anything).
			Return(nil, nil).Once()
		configtest.Setup(map[string]any{
			"download": map[string]any{"selective_files": true},
			"download_clients": []map[string]any{{
				"name": "embedded", "client_type": "builtin",
				"download_dir": "/downloads", "enabled": true,
			}},
		})
	})

	magnetResult := func() indexer.SearchResult {
		return indexer.SearchResult{
			Title:    "Show S01",
			Download: "magnet:?xt=urn:btih:deadbeef",
		}
	}

	// twoEpisodeShow matches the two-file torrent both prefetch fixtures below
	// hand back: S01E01 id=21, S01E02 id=22.
	twoEpisodeShow := func() *ent.TVShow {
		return &ent.TVShow{
			ID:   1,
			Type: tvshow.TypeStandard,
			Edges: ent.TVShowEdges{Seasons: []*ent.Season{{
				Number: 1,
				Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
					{ID: 21, Number: 1},
					{ID: 22, Number: 2},
				}},
			}}},
		}
	}

	twoEpisodeMetainfo := func() []byte {
		return buildTorrentBytes(metainfo.Info{
			Name: "Show",
			Files: []metainfo.FileInfo{
				{Path: []string{"Show.S01E01.mkv"}, Length: aboveFloor},
				{Path: []string{"Show.S01E02.mkv"}, Length: aboveFloor},
			},
		})
	}

	It(
		"fetcher success: AddTorrent gets Bytes+WantedFiles, record applied immediately",
		func() {
			client.fetchBytes = twoEpisodeMetainfo()
			show := twoEpisodeShow()
			store.EXPECT().
				TVShowForEpisode(mock.Anything, uint32(21)).
				Return(show, nil).Once()
			store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
				func(p db.CreateDownloadRecordParams) bool {
					return p.EpisodeID == 21 &&
						p.SelectionState == downloadrecord.SelectionStateApplied
				},
			)).Return(&ent.DownloadRecord{ID: 42}, nil).Once()
			store.EXPECT().SetDownloadRecordSelection(
				mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
				[]int{0}, aboveFloor,
			).Return(nil).Once()

			_, err := mgr.GrabEpisode(ctx, magnetResult(), 21, []uint32{21})

			Expect(err).NotTo(HaveOccurred())
			Expect(client.fetchCalls).To(Equal(1))
			Expect(client.fetchMagnet).To(Equal("magnet:?xt=urn:btih:deadbeef"))
			Expect(client.addTorrentCalls).To(Equal(1))
			Expect(client.addTorrentSrc.Magnet).To(BeEmpty())
			Expect(client.addTorrentSrc.Bytes).NotTo(BeEmpty())
			Expect(client.addTorrentSrc.WantedFiles).To(Equal([]int{0}))
			Expect(client.setWantedCalls).To(Equal(1))
		},
	)

	It("fetcher error: falls back to magnet add, record pending", func() {
		client.fetchErr = errors.New("rpc timeout")
		store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
			func(p db.CreateDownloadRecordParams) bool {
				return p.EpisodeID == 21 &&
					p.SelectionState == downloadrecord.SelectionStatePending
			},
		)).Return(&ent.DownloadRecord{ID: 43}, nil).Once()

		_, err := mgr.GrabEpisode(ctx, magnetResult(), 21, []uint32{21})

		Expect(err).NotTo(HaveOccurred())
		Expect(client.fetchCalls).To(Equal(1))
		Expect(client.addTorrentCalls).To(Equal(1))
		Expect(client.addTorrentSrc.Magnet).To(Equal("magnet:?xt=urn:btih:deadbeef"))
		// TVShowForEpisode and SetWantedFiles carry no expectation above:
		// calling either would panic the mock.
		Expect(client.setWantedCalls).To(Equal(0))
	})

	It(
		"zero match on prefetched bytes: fails wrapping ErrNoWantedFiles, no AddTorrent",
		func() {
			client.fetchBytes = twoEpisodeMetainfo()
			show := twoEpisodeShow()
			store.EXPECT().
				TVShowForEpisode(mock.Anything, uint32(21)).
				Return(show, nil).Once()

			_, err := mgr.GrabEpisode(ctx, magnetResult(), 21, []uint32{999})

			Expect(errors.Is(err, ErrNoWantedFiles)).To(BeTrue())
			Expect(client.fetchCalls).To(Equal(1))
			Expect(client.addTorrentCalls).To(Equal(0))
		},
	)
})

// widenShow is a two-episode show (S01E01 id=21, S01E02 id=22) matching the
// file names widenSelection's mock ListFiles responses use below.
func widenShow() *ent.TVShow {
	return &ent.TVShow{
		ID:   1,
		Type: tvshow.TypeStandard,
		Edges: ent.TVShowEdges{Seasons: []*ent.Season{{
			Number: 1,
			Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
				{ID: 21, Number: 1},
				{ID: 22, Number: 2},
			}},
		}}},
	}
}

var _ = Describe(
	"grab widens a live hash's selection",
	Label("unit", "downloads"),
	func() {
		var (
			ctx    context.Context
			store  *dbmocks.MockStore
			mgr    Downloader
			client *fakeSelectiveClient
		)

		const hash = "abc123"

		selectiveConfig := func() {
			configtest.Setup(map[string]any{
				"download": map[string]any{"selective_files": true},
				"download_clients": []map[string]any{{
					"name": "embedded", "client_type": "builtin",
					"download_dir": "/downloads", "enabled": true,
				}},
			})
		}

		BeforeEach(func() {
			ctx = context.Background()
			store = dbmocks.NewMockStore(GinkgoT())
			client = &fakeSelectiveClient{addHash: hash}
			mgr = New(store, client)
			// Off here, for the flag-off specs; the ones that need it on call
			// selectiveConfig() themselves.
			configtest.Setup(map[string]any{
				"download": map[string]any{"selective_files": false},
				"download_clients": []map[string]any{{
					"name": "embedded", "client_type": "builtin",
					"download_dir": "/downloads", "enabled": true,
				}},
			})
		})

		It(
			"live selective record + same hash: no AddTorrent, union written, "+
				"SetWantedFiles called, status seeding->downloading, no failure bump",
			func() {
				selectiveConfig()
				live := &ent.DownloadRecord{
					ID:                 42,
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusCompleted,
					Edges: ent.DownloadRecordEdges{
						Episodes: linked(21),
					},
					SelectionState: downloadrecord.SelectionStateApplied,
				}
				client.listFilesResult = []TorrentFile{
					{Index: 0, Path: "Show.S01E01.mkv", Size: aboveFloor},
					{Index: 1, Path: "Show.S01E02.mkv", Size: aboveFloor},
				}
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()
				store.EXPECT().
					TVShowForEpisode(mock.Anything, uint32(22)).
					Return(widenShow(), nil).Once()
				store.EXPECT().
					AddDownloadRecordEpisodes(
						mock.Anything, uint32(42), []uint32{22},
					).
					Return(nil).Once()
				store.EXPECT().
					SetDownloadRecordSelection(
						mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
						[]int{0, 1}, 2*aboveFloor,
					).
					Return(nil).Once()
				store.EXPECT().
					MarkEpisodeDownloading(mock.Anything, uint32(22)).
					Return(true, nil).Once()
				store.EXPECT().
					UpdateDownloadRecordStatus(
						mock.Anything, uint32(42), downloadrecord.StatusDownloading,
					).
					Return(nil).Once()

				result := indexer.SearchResult{
					Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
				}
				_, err := mgr.GrabEpisode(ctx, result, 22, []uint32{22})

				Expect(err).NotTo(HaveOccurred())
				Expect(client.addTorrentCalls).To(Equal(0))
				Expect(client.setWantedCalls).To(Equal(1))
				Expect(client.setWantedHash).To(Equal(hash))
				Expect(client.setWantedFiles).To(Equal([]int{0, 1}))
			},
		)

		It(
			"live skipped-state (non-selective) record + same hash: "+
				"ErrTorrentAlreadyExists exactly as today",
			func() {
				selectiveConfig()
				live := &ent.DownloadRecord{
					ID:                 42,
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusDownloading,
				}
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()

				result := indexer.SearchResult{
					Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
				}
				_, err := mgr.GrabEpisode(ctx, result, 22, []uint32{22})

				Expect(errors.Is(err, ErrTorrentAlreadyExists)).To(BeTrue())
				Expect(client.addTorrentCalls).To(Equal(0))
				// AddDownloadRecordEpisodes carries no expectation above:
				// calling it would panic the mock.
			},
		)

		It(
			"hash hit with an unsupported-state record: ErrTorrentAlreadyExists, "+
				"no union write, no ListFiles call",
			func() {
				selectiveConfig()
				live := &ent.DownloadRecord{
					ID:                 42,
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusDownloading,
					Edges: ent.DownloadRecordEdges{
						Episodes: linked(21),
					},
					SelectionState: downloadrecord.SelectionStateUnsupported,
				}
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()

				result := indexer.SearchResult{
					Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
				}
				_, err := mgr.GrabEpisode(ctx, result, 22, []uint32{22})

				Expect(errors.Is(err, ErrTorrentAlreadyExists)).To(BeTrue())
				Expect(client.addTorrentCalls).To(Equal(0))
				Expect(client.listFilesCalls).To(Equal(0))
				// AddDownloadRecordEpisodes carries no expectation above:
				// calling it would panic the mock.
			},
		)

		It(
			"selective_files off: no hash pre-check at all, AddTorrent owns "+
				"duplicate detection",
			func() {
				// Outer BeforeEach's config turns download.selective_files off,
				// and this spec does not call selectiveConfig(). Off has to be
				// the whole-torrent path:
				// the whole pre-check is skipped, so the grab reaches the client
				// unfiltered and a duplicate hash is whatever AddTorrent says
				// it is.
				store.EXPECT().
					FindLiveDownloadRecordByHash(mock.Anything, hash).
					Return(nil, nil).Once()
				store.EXPECT().
					CreateDownloadRecord(mock.Anything, mock.Anything).
					Return(&ent.DownloadRecord{ID: 99}, nil).Once()

				result := indexer.SearchResult{
					Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
				}
				_, err := mgr.GrabEpisode(ctx, result, 22, []uint32{22})

				Expect(err).NotTo(HaveOccurred())
				Expect(client.addTorrentCalls).To(Equal(1))
				Expect(client.listFilesCalls).To(Equal(0))
				// FindWidenableDownloadRecordByHash carries no expectation
				// above: calling it would panic the mock.
			},
		)

		It(
			"selective_files off: an in-flight record on the hash refuses the grab",
			func() {
				store.EXPECT().
					FindLiveDownloadRecordByHash(mock.Anything, hash).
					Return(&ent.DownloadRecord{ID: 7}, nil).Once()

				result := indexer.SearchResult{
					Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
				}
				_, err := mgr.GrabEpisode(ctx, result, 22, []uint32{22})

				Expect(err).To(MatchError(ErrTorrentAlreadyExists))
				Expect(client.addTorrentCalls).To(Equal(0))
			},
		)

		It("concurrent grabs of one hash file exactly one record", func() {
			var created atomic.Int32
			store.EXPECT().
				FindLiveDownloadRecordByHash(mock.Anything, hash).
				RunAndReturn(func(
					context.Context, string,
				) (*ent.DownloadRecord, error) {
					if created.Load() > 0 {
						return &ent.DownloadRecord{ID: 1}, nil
					}
					time.Sleep(20 * time.Millisecond)
					return nil, nil
				}).Maybe()
			store.EXPECT().
				CreateDownloadRecord(mock.Anything, mock.Anything).
				RunAndReturn(func(
					context.Context, db.CreateDownloadRecordParams,
				) (*ent.DownloadRecord, error) {
					created.Add(1)
					return &ent.DownloadRecord{ID: 1}, nil
				}).Maybe()

			result := indexer.SearchResult{
				Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
			}
			errs := make([]error, 4)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Go(func() {
					_, errs[i] = mgr.GrabEpisode(ctx, result, 22, []uint32{22})
				})
			}
			wg.Wait()

			Expect(created.Load()).To(Equal(int32(1)))
			refused := 0
			for _, err := range errs {
				if errors.Is(err, ErrTorrentAlreadyExists) {
					refused++
				}
			}
			Expect(refused).To(Equal(3))
		})

		It("no live record: normal grab proceeds", func() {
			selectiveConfig()
			store.EXPECT().
				FindWidenableDownloadRecordByHash(mock.Anything, hash).
				Return(nil, nil).Once()
			store.EXPECT().
				CreateDownloadRecord(mock.Anything, mock.Anything).
				Return(&ent.DownloadRecord{ID: 99}, nil).Once()

			result := indexer.SearchResult{
				Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
			}
			_, err := mgr.GrabEpisode(ctx, result, 22, []uint32{22})

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentCalls).To(Equal(1))
		})

		It(
			"widen with a metadata-less client: record flipped pending, no SetWantedFiles",
			func() {
				selectiveConfig()
				live := &ent.DownloadRecord{
					ID:                 42,
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusDownloading,
					Edges: ent.DownloadRecordEdges{
						Episodes: linked(21),
					},
					SelectionState: downloadrecord.SelectionStatePending,
				}
				client.listFilesResult = nil // metadata not yet resolved
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()
				store.EXPECT().
					AddDownloadRecordEpisodes(
						mock.Anything, uint32(42), []uint32{22},
					).
					Return(nil).Once()
				store.EXPECT().
					SetDownloadRecordSelection(
						mock.Anything, uint32(42), downloadrecord.SelectionStatePending,
						[]int(nil), int64(0),
					).
					Return(nil).Once()

				result := indexer.SearchResult{
					Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
				}
				rec, err := mgr.GrabEpisode(ctx, result, 22, []uint32{22})

				Expect(err).NotTo(HaveOccurred())
				Expect(
					rec.SelectionState,
				).To(Equal(downloadrecord.SelectionStatePending))
				Expect(client.addTorrentCalls).To(Equal(0))
				Expect(client.setWantedCalls).To(Equal(0))
				// TVShowForEpisode/MarkEpisodeDownloading/UpdateDownloadRecordStatus
				// carry no expectation above: calling any of them would panic the
				// mock, so reaching here proves the pending flip returned early.
			},
		)

		It(
			"widen where the keep-set matches nothing: no SetWantedFiles call, "+
				"no union write",
			func() {
				selectiveConfig()
				live := &ent.DownloadRecord{
					ID:                 42,
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusDownloading,
					Edges: ent.DownloadRecordEdges{
						Episodes: linked(21),
					},
					SelectionState: downloadrecord.SelectionStateApplied,
				}
				// A video file the show's own season/episode list has no
				// counterpart for — matches neither 21 nor 22.
				client.listFilesResult = []TorrentFile{
					{Index: 0, Path: "Show.S05E99.mkv", Size: aboveFloor},
				}
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()
				store.EXPECT().
					TVShowForEpisode(mock.Anything, uint32(22)).
					Return(widenShow(), nil).Once()

				result := indexer.SearchResult{
					Title: "Show S01", Download: "magnet:?xt=urn:btih:" + hash,
				}
				_, err := mgr.GrabEpisode(ctx, result, 22, []uint32{22})

				Expect(errors.Is(err, ErrTorrentAlreadyExists)).To(BeTrue())
				Expect(client.setWantedCalls).To(Equal(0))
				// AddDownloadRecordEpisodes/SetDownloadRecordSelection
				// carry no expectation above: calling either would panic the
				// mock, so reaching here proves no DB write happened.
			},
		)

		It(
			"widening across two seasons records one series-scoped "+
				"grab_widened event",
			func() {
				selectiveConfig()
				entClient := dbtest.SetupTestDB(ctx)
				DeferCleanup(entClient.Close)
				events.Register(entClient)

				show := entClient.TVShow.Create().
					SetTitle("Show").
					SetOriginalTitle("Show").
					SetYear(2020).
					SetTvdbID(1).
					SaveX(ctx)

				liveShow := &ent.TVShow{
					ID:   show.ID,
					Type: tvshow.TypeStandard,
					Edges: ent.TVShowEdges{Seasons: []*ent.Season{
						{Number: 1, Edges: ent.SeasonEdges{
							Episodes: []*ent.Episode{{ID: 21, Number: 1}},
						}},
						{Number: 2, Edges: ent.SeasonEdges{
							Episodes: []*ent.Episode{
								{ID: 23, Number: 1},
								{ID: 24, Number: 2},
							},
						}},
					}},
				}

				live := &ent.DownloadRecord{
					ID:                 42,
					Title:              "Show S02",
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusCompleted,
					Edges: ent.DownloadRecordEdges{
						Episodes: linked(21),
					},
					SelectionState: downloadrecord.SelectionStateApplied,
				}
				client.listFilesResult = []TorrentFile{
					{Index: 0, Path: "Show.S02E01.mkv", Size: aboveFloor},
					{Index: 1, Path: "Show.S02E02.mkv", Size: aboveFloor},
				}
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()
				store.EXPECT().
					TVShowForEpisode(mock.Anything, uint32(23)).
					Return(liveShow, nil).Once()
				store.EXPECT().
					AddDownloadRecordEpisodes(
						mock.Anything, uint32(42), []uint32{23, 24},
					).
					Return(nil).Once()
				store.EXPECT().
					SetDownloadRecordSelection(
						mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
						[]int{0, 1}, 2*aboveFloor,
					).
					Return(nil).Once()
				store.EXPECT().
					MarkEpisodeDownloading(mock.Anything, uint32(23)).
					Return(true, nil).Once()
				store.EXPECT().
					MarkEpisodeDownloading(mock.Anything, uint32(24)).
					Return(true, nil).Once()
				store.EXPECT().
					UpdateDownloadRecordStatus(
						mock.Anything, uint32(42), downloadrecord.StatusDownloading,
					).
					Return(nil).Once()

				result := indexer.SearchResult{
					Title: "Show S02", Download: "magnet:?xt=urn:btih:" + hash,
				}
				_, err := mgr.GrabEpisode(ctx, result, 23, []uint32{23, 24})
				Expect(err).NotTo(HaveOccurred())

				evs := entClient.MediaEvent.Query().
					Where(mediaevent.TypeEQ(mediaevent.Type(events.TypeGrabWidened))).
					AllX(ctx)
				Expect(evs).To(HaveLen(1))
				Expect(evs[0].Payload).To(HaveKeyWithValue("episodes", float64(2)))
				Expect(
					evs[0].Payload,
				).To(HaveKeyWithValue("release_title", "Show S02"))
				Expect(evs[0].Payload["seasons"]).To(ConsistOf(float64(2)))
			},
		)
	},
)

func torrentFilesOf(files []metaFile) []TorrentFile {
	out := make([]TorrentFile, len(files))
	for i, f := range files {
		out[i] = TorrentFile{Index: f.Index, Path: f.Path, Size: f.Size}
	}
	return out
}

func packFiles() []metaFile {
	const magma = "Gojira - Discography/2016 - Magma/"
	const fort = "Gojira - Discography/2021 - Fortitude/"
	return []metaFile{
		{Index: 0, Path: magma + "01 - The Shooting Star.flac", Size: 10 << 20},
		{Index: 1, Path: fort + "01 - Born for One Thing.flac", Size: 30 << 20},
		{Index: 2, Path: fort + "02 - Amazonia.flac", Size: 40 << 20},
		{Index: 3, Path: fort + "03 - Another World.flac", Size: 35 << 20},
		{Index: 4, Path: "Gojira - Discography/Scans/front.jpg", Size: 1 << 20},
	}
}

var _ = Describe(
	"grab widens a live album or pack selection",
	Label("unit", "downloads"),
	func() {
		var (
			ctx    context.Context
			store  *dbmocks.MockStore
			mgr    Downloader
			client *fakeSelectiveClient
		)

		const hash = "abc123"
		magnet := indexer.SearchResult{
			Title: "Gojira - Fortitude", Download: "magnet:?xt=urn:btih:" + hash,
		}

		// fortitudeSecondTrack is Fortitude once Amazonia is imported and
		// Another World monitored: the one track a second grab is for.
		fortitudeSecondTrack := func(albumID uint32) *ent.Album {
			alb := fortitude(&ent.MediaFile{ID: 7})
			alb.ID = albumID
			alb.Edges.Tracks[2].Monitored = true
			return alb
		}

		BeforeEach(func() {
			ctx = context.Background()
			store = dbmocks.NewMockStore(GinkgoT())
			client = &fakeSelectiveClient{addHash: hash}
			mgr = New(store, client)
			configtest.Setup(map[string]any{
				"download": map[string]any{"selective_files": true},
				"download_clients": []map[string]any{{
					"name": "embedded", "client_type": "builtin",
					"download_dir": "/downloads", "enabled": true,
				}},
			})
		})

		It("widens a completed album record", func() {
			entClient := dbtest.SetupTestDB(ctx)
			DeferCleanup(entClient.Close)
			events.Register(entClient)
			artist := entClient.Artist.Create().
				SetMbid("a-widen").SetName("Gojira").SaveX(ctx)
			dbAlbum := entClient.Album.Create().
				SetMbid("rg-widen").SetTitle("Fortitude").SetArtist(artist).
				SaveX(ctx)

			live := &ent.DownloadRecord{
				ID:                 42,
				Title:              "Gojira - Fortitude (2021) [FLAC]",
				TorrentHash:        hash,
				DownloadClientName: "embedded",
				Status:             downloadrecord.StatusCompleted,
				ReplaceMode:        downloadrecord.ReplaceModeNone,
				SelectionState:     downloadrecord.SelectionStateApplied,
				SelectedFiles:      []int{1},
				SelectedBytes:      40 << 20,
				Edges: ent.DownloadRecordEdges{
					Album: &ent.Album{ID: dbAlbum.ID},
				},
			}
			client.listFilesResult = torrentFilesOf(fortitudeFiles())
			store.EXPECT().
				FindWidenableDownloadRecordByHash(mock.Anything, hash).
				Return(live, nil).Once()
			store.EXPECT().FindAlbumByID(mock.Anything, dbAlbum.ID).
				Return(fortitudeSecondTrack(dbAlbum.ID), nil).Once()
			store.EXPECT().SetDownloadRecordReplaceMode(
				mock.Anything, uint32(42), downloadrecord.ReplaceModeNone,
			).Return(nil).Once()
			store.EXPECT().SetDownloadRecordSelection(
				mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
				[]int{1, 2}, int64(75<<20),
			).Return(nil).Once()
			store.EXPECT().UpdateDownloadRecordStatus(
				mock.Anything, uint32(42), downloadrecord.StatusDownloading,
			).Return(nil).Once()

			rec, err := mgr.GrabAlbum(
				ctx, magnet, dbAlbum.ID, downloadrecord.ReplaceModeNone,
			)

			Expect(err).NotTo(HaveOccurred())
			Expect(rec.Status).To(Equal(downloadrecord.StatusDownloading))
			Expect(client.addTorrentCalls).To(BeZero())
			Expect(client.setWantedHash).To(Equal(hash))
			Expect(client.setWantedFiles).To(Equal([]int{1, 2}))
			Expect(client.resumeCalls).To(Equal(1))
			evs := entClient.MediaEvent.Query().
				Where(mediaevent.TypeEQ(mediaevent.Type(events.TypeGrabWidened))).
				AllX(ctx)
			Expect(evs).To(HaveLen(1))
			Expect(evs[0].Payload).To(HaveKeyWithValue("tracks", float64(1)))
			Expect(evs[0].Payload).To(HaveKeyWithValue(
				"release_title", "Gojira - Fortitude (2021) [FLAC]",
			))
		})

		It("grabs again an imported album whose torrent its client dropped",
			func() {
				live := &ent.DownloadRecord{
					ID:                 42,
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusCompleted,
					SelectionState:     downloadrecord.SelectionStateApplied,
					SelectedFiles:      []int{1},
					Edges: ent.DownloadRecordEdges{
						Album: &ent.Album{ID: 1},
					},
				}
				client.getTorrentErr = fmt.Errorf("%w: %s", ErrTorrentNotFound, hash)
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()
				store.EXPECT().CreateDownloadRecord(mock.Anything, mock.MatchedBy(
					func(p db.CreateDownloadRecordParams) bool {
						return p.AlbumID == 1 && p.TorrentHash == hash &&
							p.SelectionState == downloadrecord.SelectionStatePending
					},
				)).Return(&ent.DownloadRecord{ID: 43}, nil).Once()

				rec, err := mgr.GrabAlbum(
					ctx, magnet, 1, downloadrecord.ReplaceModeNone,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(rec.ID).To(Equal(uint32(43)))
				Expect(client.addTorrentCalls).To(Equal(1))
				Expect(client.listFilesCalls).To(BeZero())
			})

		It("leaves the track count out when widening a pending album record",
			func() {
				entClient := dbtest.SetupTestDB(ctx)
				DeferCleanup(entClient.Close)
				events.Register(entClient)
				artist := entClient.Artist.Create().
					SetMbid("a-widen-pending").SetName("Gojira").SaveX(ctx)
				dbAlbum := entClient.Album.Create().
					SetMbid("rg-widen-pending").SetTitle("Fortitude").
					SetArtist(artist).SaveX(ctx)

				live := &ent.DownloadRecord{
					ID:                 42,
					Title:              "Gojira - Fortitude (2021) [FLAC]",
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusDownloading,
					SelectionState:     downloadrecord.SelectionStatePending,
					Edges: ent.DownloadRecordEdges{
						Album: &ent.Album{ID: dbAlbum.ID},
					},
				}
				alb := fortitude()
				alb.ID = dbAlbum.ID
				alb.Edges.Tracks[2].Monitored = true
				client.listFilesResult = torrentFilesOf(fortitudeFiles())
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()
				store.EXPECT().FindAlbumByID(mock.Anything, dbAlbum.ID).
					Return(alb, nil).Once()
				store.EXPECT().SetDownloadRecordReplaceMode(
					mock.Anything, uint32(42), downloadrecord.ReplaceModeNone,
				).Return(nil).Once()
				store.EXPECT().SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
					[]int{1, 2}, int64(75<<20),
				).Return(nil).Once()

				_, err := mgr.GrabAlbum(
					ctx, magnet, dbAlbum.ID, downloadrecord.ReplaceModeNone,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(client.setWantedFiles).To(Equal([]int{1, 2}))
				evs := entClient.MediaEvent.Query().
					Where(mediaevent.TypeEQ(mediaevent.Type(events.TypeGrabWidened))).
					AllX(ctx)
				Expect(evs).To(HaveLen(1))
				Expect(evs[0].Payload).NotTo(HaveKey("tracks"))
			})

		It(
			"widens an album record to every file when a wanted track has no file by name",
			func() {
				live := &ent.DownloadRecord{
					ID:                 42,
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusDownloading,
					SelectionState:     downloadrecord.SelectionStateApplied,
					SelectedFiles:      []int{1},
					Edges: ent.DownloadRecordEdges{
						Album: &ent.Album{ID: 1},
					},
				}
				files := fortitudeFiles()
				files[2].Path = folder + "Track Three.flac"
				client.listFilesResult = torrentFilesOf(files)
				var total int64
				for _, f := range files {
					total += f.Size
				}
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()
				store.EXPECT().FindAlbumByID(mock.Anything, uint32(1)).
					Return(fortitudeSecondTrack(1), nil).Once()
				store.EXPECT().SetDownloadRecordReplaceMode(
					mock.Anything, uint32(42), downloadrecord.ReplaceModeNone,
				).Return(nil).Once()
				store.EXPECT().SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
					[]int{0, 1, 2, 3, 4, 5}, total,
				).Return(nil).Once()

				_, err := mgr.GrabAlbum(
					ctx,
					magnet,
					1,
					downloadrecord.ReplaceModeNone,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(client.addTorrentCalls).To(BeZero())
				Expect(client.setWantedFiles).To(Equal([]int{0, 1, 2, 3, 4, 5}))
			},
		)

		It("links the new albums of a pack and widens to their folders", func() {
			entClient := dbtest.SetupTestDB(ctx)
			DeferCleanup(entClient.Close)
			events.Register(entClient)
			artist := entClient.Artist.Create().
				SetMbid("a-widen-pack").SetName("Gojira").SaveX(ctx)

			live := &ent.DownloadRecord{
				ID:                 42,
				Title:              "Gojira - Discography",
				TorrentHash:        hash,
				DownloadClientName: "embedded",
				Status:             downloadrecord.StatusDownloading,
				SelectionState:     downloadrecord.SelectionStateApplied,
				SelectedFiles:      []int{2},
				Edges: ent.DownloadRecordEdges{
					Artist: &ent.Artist{ID: artist.ID},
					Albums: []*ent.Album{{ID: 1}},
				},
			}
			client.listFilesResult = torrentFilesOf(packFiles())
			store.EXPECT().
				FindWidenableDownloadRecordByHash(mock.Anything, hash).
				Return(live, nil).Once()
			store.EXPECT().ListPackAlbums(mock.Anything, artist.ID).
				Return([]*ent.Album{{ID: 5}}, nil).Once()
			store.EXPECT().FindAlbumByID(mock.Anything, uint32(1)).
				Return(fortitude(), nil).Once()
			store.EXPECT().FindAlbumByID(mock.Anything, uint32(5)).Return(
				albumOf(5, "Magma", 2016,
					trackOf(51, 1, 1, "The Shooting Star", true)),
				nil,
			).Once()
			store.EXPECT().
				AddDownloadRecordAlbums(mock.Anything, uint32(42), []uint32{5}).
				Return(nil).Once()
			store.EXPECT().SetDownloadRecordReplaceMode(
				mock.Anything, uint32(42), downloadrecord.ReplaceModeNone,
			).Return(nil).Once()
			store.EXPECT().SetDownloadRecordSelection(
				mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
				[]int{0, 2}, int64(50<<20),
			).Return(nil).Once()
			store.EXPECT().SetAlbumStatus(
				mock.Anything, uint32(5), mock.Anything, album.StatusDownloading,
			).Return(true, nil).Once()

			_, err := mgr.GrabArtistPack(
				ctx, magnet, artist.ID, downloadrecord.ReplaceModeNone,
			)

			Expect(err).NotTo(HaveOccurred())
			Expect(client.addTorrentCalls).To(BeZero())
			Expect(client.setWantedFiles).To(Equal([]int{0, 2}))
			evs := entClient.MediaEvent.Query().
				Where(mediaevent.TypeEQ(mediaevent.Type(events.TypeGrabWidened))).
				AllX(ctx)
			Expect(evs).To(HaveLen(1))
			Expect(evs[0].ArtistID).NotTo(BeNil())
			Expect(*evs[0].ArtistID).To(Equal(artist.ID))
			Expect(evs[0].Payload).To(HaveKeyWithValue("albums", float64(1)))
			Expect(evs[0].Payload).To(HaveKeyWithValue(
				"release_title", "Gojira - Discography",
			))
		})

		It(
			"records a pack widen that adds files to an album it already links",
			func() {
				entClient := dbtest.SetupTestDB(ctx)
				DeferCleanup(entClient.Close)
				events.Register(entClient)
				artist := entClient.Artist.Create().
					SetMbid("a-widen-pack-linked").SetName("Gojira").SaveX(ctx)

				live := &ent.DownloadRecord{
					ID:                 42,
					Title:              "Gojira - Discography",
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusCompleted,
					SelectionState:     downloadrecord.SelectionStateApplied,
					SelectedFiles:      []int{2},
					Edges: ent.DownloadRecordEdges{
						Artist: &ent.Artist{ID: artist.ID},
						Albums: []*ent.Album{{ID: 1}},
					},
				}
				client.listFilesResult = torrentFilesOf(packFiles())
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()
				store.EXPECT().ListPackAlbums(mock.Anything, artist.ID).
					Return([]*ent.Album{{ID: 1}}, nil).Once()
				store.EXPECT().FindAlbumByID(mock.Anything, uint32(1)).Return(
					albumOf(1, "Fortitude", 2021,
						trackOf(1, 1, 1, "Born for One Thing", false),
						trackOf(2, 1, 2, "Amazonia", true, &ent.MediaFile{}),
						trackOf(3, 1, 3, "Another World", true)),
					nil,
				).Once()
				store.EXPECT().SetDownloadRecordReplaceMode(
					mock.Anything, uint32(42), downloadrecord.ReplaceModeNone,
				).Return(nil).Once()
				store.EXPECT().SetDownloadRecordSelection(
					mock.Anything, uint32(42), downloadrecord.SelectionStateApplied,
					[]int{2, 3}, int64(75<<20),
				).Return(nil).Once()
				store.EXPECT().UpdateDownloadRecordStatus(
					mock.Anything, uint32(42), downloadrecord.StatusDownloading,
				).Return(nil).Once()
				store.EXPECT().SetAlbumStatus(
					mock.Anything, uint32(1), mock.Anything, album.StatusDownloading,
				).Return(true, nil).Maybe()

				_, err := mgr.GrabArtistPack(
					ctx, magnet, artist.ID, downloadrecord.ReplaceModeNone,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(client.setWantedFiles).To(Equal([]int{2, 3}))
				evs := entClient.MediaEvent.Query().
					Where(mediaevent.TypeEQ(mediaevent.Type(events.TypeGrabWidened))).
					AllX(ctx)
				Expect(evs).To(HaveLen(1))
				Expect(evs[0].Payload).NotTo(HaveKey("albums"))
			},
		)

		It("answers a pack widen no folder of which matches as a duplicate", func() {
			live := &ent.DownloadRecord{
				ID:                 42,
				TorrentHash:        hash,
				DownloadClientName: "embedded",
				Status:             downloadrecord.StatusDownloading,
				SelectionState:     downloadrecord.SelectionStatePending,
				Edges: ent.DownloadRecordEdges{
					Artist: &ent.Artist{ID: 3},
					Albums: []*ent.Album{{ID: 2}},
				},
			}
			client.listFilesResult = torrentFilesOf(packFiles())
			store.EXPECT().
				FindWidenableDownloadRecordByHash(mock.Anything, hash).
				Return(live, nil).Once()
			store.EXPECT().ListPackAlbums(mock.Anything, uint32(3)).
				Return([]*ent.Album{{ID: 2}}, nil).Once()
			store.EXPECT().FindAlbumByID(mock.Anything, uint32(2)).Return(
				albumOf(2, "Mobile Infantry", 2000, trackOf(9, 1, 1, "X", true)),
				nil,
			).Once()

			_, err := mgr.GrabArtistPack(
				ctx, magnet, 3, downloadrecord.ReplaceModeNone,
			)

			Expect(errors.Is(err, ErrTorrentAlreadyExists)).To(BeTrue())
			Expect(client.setWantedCalls).To(BeZero())
		})

		It(
			"treats a grab for another album on the same hash as a duplicate",
			func() {
				live := &ent.DownloadRecord{
					ID:                 42,
					TorrentHash:        hash,
					DownloadClientName: "embedded",
					Status:             downloadrecord.StatusDownloading,
					SelectionState:     downloadrecord.SelectionStateApplied,
					SelectedFiles:      []int{1},
					Edges: ent.DownloadRecordEdges{
						Album: &ent.Album{ID: 9},
					},
				}
				store.EXPECT().
					FindWidenableDownloadRecordByHash(mock.Anything, hash).
					Return(live, nil).Once()

				_, err := mgr.GrabAlbum(
					ctx,
					magnet,
					1,
					downloadrecord.ReplaceModeNone,
				)

				Expect(errors.Is(err, ErrTorrentAlreadyExists)).To(BeTrue())
				Expect(client.addTorrentCalls).To(BeZero())
				Expect(client.listFilesCalls).To(BeZero())
				Expect(client.setWantedCalls).To(BeZero())
			},
		)
	},
)

// seedReapClient serves the seed-complete sweep one canned listing and
// records what it was asked to remove.
type seedReapClient struct {
	stubClient

	torrents []Torrent
	listErr  error
	failHash string
	removed  []string
	deleted  []bool
}

func (c *seedReapClient) ListTorrents(context.Context) ([]Torrent, error) {
	return c.torrents, c.listErr
}

func (c *seedReapClient) RemoveTorrent(
	_ context.Context,
	hash string,
	deleteFiles bool,
) error {
	if hash == c.failHash {
		return errors.New("client boom")
	}
	c.removed = append(c.removed, hash)
	c.deleted = append(c.deleted, deleteFiles)
	return nil
}

var _ = Describe(
	"RemoveSeedCompleteTorrents",
	Label("unit", "downloads"),
	func() {
		var (
			ctx    context.Context
			store  *dbmocks.MockStore
			client *seedReapClient
		)

		BeforeEach(func() {
			ctx = context.Background()
			store = dbmocks.NewMockStore(GinkgoT())
		})

		// reaper wires the injected engine behind the named client entry. The
		// engine is handed over as the builtin either way, so a qbittorrent
		// entry is how a non-builtin client reporting the same listing is
		// spelled.
		reaper := func(clientType string, torrents ...Torrent) SeedReaper {
			GinkgoHelper()
			client = &seedReapClient{torrents: torrents}
			entry := map[string]any{
				"name": "embedded", "client_type": clientType,
				"download_dir": "/downloads", "enabled": true,
			}
			if clientType != "builtin" {
				entry["host"] = "localhost"
				entry["port"] = 8080
				entry["auth_method"] = "password"
			}
			configtest.Setup(map[string]any{
				"download_clients": []map[string]any{entry},
			})
			return New(store, client).(SeedReaper)
		}

		seedStopped := Torrent{
			Hash: "h1", Name: "The.Batman.2022.1080p.BluRay-X",
			Status: StatusCompleted, SeedingStopped: true,
		}

		It("removes an imported torrent with its files", func() {
			mgr := reaper("builtin", seedStopped)
			store.EXPECT().
				FindImportedDownloadRecordByHash(mock.Anything, "h1").
				Return(&ent.DownloadRecord{ID: 7}, nil).
				Once()

			Expect(mgr.RemoveSeedCompleteTorrents(ctx)).To(Succeed())
			Expect(client.removed).To(Equal([]string{"h1"}))
			Expect(client.deleted).To(Equal([]bool{true}))
		})

		It("leaves a torrent whose record is held", func() {
			mgr := reaper("builtin", seedStopped)
			// The query answers for a completed record only, so a held one
			// reads as no row here — its files are what resolve still needs.
			store.EXPECT().
				FindImportedDownloadRecordByHash(mock.Anything, "h1").
				Return(nil, nil).
				Once()

			Expect(mgr.RemoveSeedCompleteTorrents(ctx)).To(Succeed())
			Expect(client.removed).To(BeEmpty())
		})

		It("leaves an untracked torrent alone", func() {
			mgr := reaper("builtin", seedStopped)
			store.EXPECT().
				FindImportedDownloadRecordByHash(mock.Anything, "h1").
				Return(nil, nil).
				Once()

			Expect(mgr.RemoveSeedCompleteTorrents(ctx)).To(Succeed())
			Expect(client.removed).To(BeEmpty())
		})

		It("leaves a torrent that is still seeding", func() {
			mgr := reaper("builtin", Torrent{
				Hash: "h1", Name: "x", Status: StatusSeeding,
			})
			// No EXPECT: a torrent still inside its limits must not even be
			// looked up. The mock fails the spec on any call.

			Expect(mgr.RemoveSeedCompleteTorrents(ctx)).To(Succeed())
			Expect(client.removed).To(BeEmpty())
		})

		It("ignores a non-builtin client reporting the same shape", func() {
			mgr := reaper("qbittorrent", seedStopped)

			Expect(mgr.RemoveSeedCompleteTorrents(ctx)).To(Succeed())
			Expect(client.removed).To(BeEmpty())
		})

		It("logs a removal failure and keeps sweeping", func() {
			mgr := reaper("builtin", seedStopped, Torrent{
				Hash: "h2", Name: "Dune.2021.1080p.BluRay-X",
				Status: StatusCompleted, SeedingStopped: true,
			})
			client.failHash = "h1"
			store.EXPECT().
				FindImportedDownloadRecordByHash(mock.Anything, "h1").
				Return(&ent.DownloadRecord{ID: 7}, nil).
				Once()
			store.EXPECT().
				FindImportedDownloadRecordByHash(mock.Anything, "h2").
				Return(&ent.DownloadRecord{ID: 8}, nil).
				Once()

			Expect(mgr.RemoveSeedCompleteTorrents(ctx)).To(Succeed())
			Expect(client.removed).To(Equal([]string{"h2"}))
		})
	},
)

var _ = Describe(
	"PurgeOldRecords with a builtin client",
	Label("unit", "downloads"),
	func() {
		var (
			ctx    context.Context
			store  *dbmocks.MockStore
			client *seedReapClient
			mgr    Cleaner
		)

		BeforeEach(func() {
			ctx = context.Background()
			store = dbmocks.NewMockStore(GinkgoT())
			client = &seedReapClient{torrents: []Torrent{
				{Hash: "h1", SeedingStopped: true},
				{Hash: "h2"},
			}}
			configtest.Setup(map[string]any{
				"download_clients": []map[string]any{{
					"name": "embedded", "client_type": "builtin",
					"download_dir": "/downloads", "enabled": true,
				}},
			})
			mgr = New(store, client).(Cleaner)
		})

		It("keeps the records of every torrent the engine still holds", func() {
			store.EXPECT().DeleteCompletedDownloadRecordsBefore(
				mock.Anything, mock.AnythingOfType("time.Time"),
				[]string{"h1", "h2"},
			).Return(0, nil).Once()
			store.EXPECT().DeleteFailedDownloadRecordsBefore(
				mock.Anything, mock.AnythingOfType("time.Time"),
				[]string{"h1", "h2"},
			).Return(0, nil).Once()
			store.EXPECT().DeleteDismissedDownloadRecords(
				mock.Anything, []string{"h1", "h2"},
			).Return(0, nil).Once()

			Expect(mgr.PurgeOldRecords(ctx)).To(Succeed())
		})

		It("purges nothing when the engine cannot be listed", func() {
			client.listErr = errors.New("engine boom")
			// No delete EXPECT: any torrent the engine holds could be one of
			// the records. The mock fails the spec on a call.
			Expect(mgr.PurgeOldRecords(ctx)).
				To(MatchError(ContainSubstring("could not be listed")))
		})
	},
)

var _ = Describe("extractBtihFromMagnet", Label("unit", "downloads"), func() {
	DescribeTable("returns the infohash as lowercase hex",
		func(magnet, want string) {
			Expect(extractBtihFromMagnet(magnet)).To(Equal(want))
		},
		Entry("hex",
			"magnet:?xt=urn:btih:AABBCCDDEEFF00112233445566778899AABBCCDD&dn=x",
			"aabbccddeeff00112233445566778899aabbccdd"),
		Entry("base32 decodes to the same hex the client reports",
			"magnet:?xt=urn:btih:VK54ZXPO74ABCIRTIRKWM54ITGVLXTG5&dn=x",
			"aabbccddeeff00112233445566778899aabbccdd"),
		Entry("no btih", "magnet:?dn=x", ""),
	)
})

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
