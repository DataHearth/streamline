package indexer

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

func splitHostPort(rawURL string) (string, uint16) {
	GinkgoHelper()
	u, err := url.Parse(rawURL)
	Expect(err).NotTo(HaveOccurred())
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	Expect(err).NotTo(HaveOccurred())
	return u.Hostname(), uint16(port)
}

type recordedSearch struct {
	mu   sync.Mutex
	qs   []string
	cats []string
}

func (r *recordedSearch) queries() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.qs...)
}

func (r *recordedSearch) categories() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.cats...)
}

// recordingIndexer serves two releases of different seeder counts through one
// torznab indexer and records every q and cat it is asked for.
func recordingIndexer() *recordedSearch {
	GinkgoHelper()
	rec := &recordedSearch{}
	item := func(n int, seeders string) testRSSItem {
		u := "https://idx.com/dl/" + strconv.Itoa(n)
		return testRSSItem{
			Title: "Release " + strconv.Itoa(n),
			GUID:  u,
			Link:  u,
			Size:  1000,
			Enclosure: testEnclosure{
				URL: u, Length: 1000, Type: "application/x-bittorrent",
			},
			ExtraXML: torznabAttrs(
				map[string]string{"seeders": seeders, "peers": "1"},
			),
		}
	}
	ts := httptest.NewServer(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec.mu.Lock()
			rec.qs = append(rec.qs, r.URL.Query().Get("q"))
			rec.cats = append(rec.cats, r.URL.Query().Get("cat"))
			rec.mu.Unlock()
			Expect(r.URL.Query().Get("t")).To(Equal("search"))
			w.Header().Set("Content-Type", "application/xml")
			_, err := w.Write(torznabXML([]testRSSItem{item(1, "5"), item(2, "90")}))
			Expect(err).NotTo(HaveOccurred())
		}),
	)
	DeferCleanup(ts.Close)
	host, port := splitHostPort(ts.URL)
	configtest.Setup(map[string]any{
		"indexers": []map[string]any{{
			"name": "Idx", "host": host, "port": int(port),
			"api_key": "k", "protocol": "torznab", "enabled": true,
		}},
	})
	return rec
}

var _ = Describe("Service", Label("integration", "indexers"), func() {
	Describe("SearchBook", func() {
		DescribeTable("queries the slot's categories with and without the year",
			func(kind mediafile.BookKind, wantCat string) {
				rec := recordingIndexer()
				results, err := New(nil).SearchBook(
					context.Background(),
					"Brandon Sanderson", "Elantris", 2005, kind)
				Expect(err).NotTo(HaveOccurred())
				Expect(rec.queries()).To(ConsistOf(
					"Brandon Sanderson Elantris", "Brandon Sanderson Elantris 2005"))
				Expect(rec.categories()).To(HaveEach(wantCat))
				Expect(results).NotTo(BeEmpty())
			},
			Entry("ebook", mediafile.BookKindEbook, "7000,7020"),
			Entry("audiobook", mediafile.BookKindAudiobook, "3030"),
		)
	})

	Describe("SearchAlbum", func() {
		It("queries the music category with and without the year", func() {
			rec := recordingIndexer()
			results, err := New(nil).SearchAlbum(
				context.Background(), "Nirvana", "Nevermind", 1991)
			Expect(err).NotTo(HaveOccurred())
			Expect(rec.queries()).To(ConsistOf(
				"Nirvana Nevermind", "Nirvana Nevermind 1991"))
			Expect(rec.categories()).To(HaveEach("3000"))
			Expect(results).NotTo(BeEmpty())
			Expect(results[0].Seeders).To(Equal(uint32(90)))
		})

		It("issues only the bare query without a year", func() {
			rec := recordingIndexer()
			_, err := New(nil).SearchAlbum(
				context.Background(), "Nirvana", "Nevermind", 0)
			Expect(err).NotTo(HaveOccurred())
			Expect(rec.queries()).To(Equal([]string{"Nirvana Nevermind"}))
		})
	})

	Describe("SearchArtist", func() {
		It(
			"asks each indexer once, by the bare name, in the music category",
			func() {
				rec := recordingIndexer()
				results, err := New(
					nil,
				).SearchArtist(context.Background(), "  Nirvana ")
				Expect(err).NotTo(HaveOccurred())
				Expect(rec.queries()).To(Equal([]string{"Nirvana"}))
				Expect(rec.categories()).To(HaveEach("3000"))
				Expect(results).NotTo(BeEmpty())
			},
		)
	})

	Describe("SearchMovie", func() {
		It(
			"searches all enabled indexers in parallel and merges results sorted by seeders",
			func() {
				ctx := context.Background()

				ts1 := httptest.NewServer(
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/xml")
						w.WriteHeader(http.StatusOK)
						_, err := w.Write(torznabXML([]testRSSItem{
							{
								Title: "Interstellar 1080p BluRay-GROUP1",
								GUID:  "https://idx1.com/1",
								Link:  "https://idx1.com/dl/1",
								Size:  5000000000,
								Enclosure: testEnclosure{
									URL:    "https://idx1.com/dl/1",
									Length: 5000000000,
									Type:   "application/x-bittorrent",
								},
								ExtraXML: torznabAttrs(
									map[string]string{
										"seeders": "50",
										"peers":   "10",
									},
								),
							},
						}))
						Expect(err).NotTo(HaveOccurred())
					}),
				)
				defer ts1.Close()

				ts2 := httptest.NewServer(
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/xml")
						w.WriteHeader(http.StatusOK)
						_, err := w.Write(torznabXML([]testRSSItem{
							{
								Title: "Interstellar 2160p BluRay-GROUP2",
								GUID:  "https://idx2.com/1",
								Link:  "https://idx2.com/dl/1",
								Size:  10000000000,
								Enclosure: testEnclosure{
									URL:    "https://idx2.com/dl/1",
									Length: 10000000000,
									Type:   "application/x-bittorrent",
								},
								ExtraXML: torznabAttrs(
									map[string]string{
										"seeders": "200",
										"peers":   "20",
									},
								),
							},
						}))
						Expect(err).NotTo(HaveOccurred())
					}),
				)
				defer ts2.Close()

				host1, port1 := splitHostPort(ts1.URL)
				host2, port2 := splitHostPort(ts2.URL)
				configtest.Setup(map[string]any{
					"indexers": []map[string]any{
						{
							"name":     "Indexer1",
							"host":     host1,
							"port":     int(port1),
							"api_key":  "key1",
							"protocol": "torznab",
							"enabled":  true,
						},
						{
							"name":     "Indexer2",
							"host":     host2,
							"port":     int(port2),
							"api_key":  "key2",
							"protocol": "torznab",
							"enabled":  true,
						},
						// disabled — should be skipped
						{
							"name":     "Disabled",
							"host":     "nope",
							"port":     80,
							"api_key":  "key3",
							"protocol": "torznab",
							"enabled":  false,
						},
					},
				})

				svc := New(nil)
				results, err := svc.SearchMovie(
					ctx,
					[]string{"Interstellar"},
					nil,
					157336,
					"",
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(results).To(HaveLen(2))
				// Sorted by seeders desc: 200, then 50
				Expect(results[0].Seeders).To(Equal(uint32(200)))
				Expect(results[1].Seeders).To(Equal(uint32(50)))
				Expect(results[0].Indexer).To(Equal("Indexer2"))
				Expect(results[0].ConfiguredIndexer).To(Equal("Indexer2"))
			},
		)

		It(
			"keeps a Prowlarr sub-tracker's name and records the entry it came through",
			func() {
				ts := httptest.NewServer(
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						_, err := w.Write([]byte(`[{"title":"Interstellar 1080p",` +
							`"downloadUrl":"http://x/a.torrent","protocol":"torrent",` +
							`"indexer":"SubTracker","seeders":3}]`))
						Expect(err).NotTo(HaveOccurred())
					}),
				)
				defer ts.Close()

				host, port := splitHostPort(ts.URL)
				configtest.Setup(map[string]any{
					"indexers": []map[string]any{{
						"name": "prowlarr", "host": host, "port": int(port),
						"api_key": "k", "protocol": "prowlarr", "enabled": true,
					}},
				})

				results, err := New(nil).SearchMovie(
					context.Background(), []string{"Interstellar"}, nil, 157336, "",
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(results).To(HaveLen(1))
				Expect(results[0].Indexer).To(Equal("SubTracker"))
				Expect(results[0].ConfiguredIndexer).To(Equal("prowlarr"))
			},
		)

		It("matches on an alias without ever querying one", func() {
			ctx := context.Background()

			var (
				mu      sync.Mutex
				queried []string
			)
			ts := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					queried = append(queried, r.URL.Query().Get("q"))
					mu.Unlock()

					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusOK)
					_, err := w.Write(torznabXML([]testRSSItem{
						{
							Title: "Demon.Slayer.Infinity.Castle.2025.1080p.BluRay-GRP",
							GUID:  "https://idx.com/1",
							Link:  "https://idx.com/dl/1",
							Size:  5000000000,
							Enclosure: testEnclosure{
								URL:    "https://idx.com/dl/1",
								Length: 5000000000,
								Type:   "application/x-bittorrent",
							},
							ExtraXML: torznabAttrs(
								map[string]string{"seeders": "50", "peers": "10"},
							),
						},
					}))
					Expect(err).NotTo(HaveOccurred())
				}),
			)
			defer ts.Close()

			host, port := splitHostPort(ts.URL)
			configtest.Setup(map[string]any{
				"indexers": []map[string]any{
					{
						"name":     "Indexer1",
						"host":     host,
						"port":     int(port),
						"api_key":  "key1",
						"protocol": "torznab",
						"enabled":  true,
					},
				},
			})

			results, err := New(nil).SearchMovie(
				ctx,
				[]string{"Demon Slayer La Forteresse Infinie"},
				[]string{"Demon Slayer Infinity Castle"},
				1311031,
				"",
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1))
			// The point of the alias: without it the release matches no title,
			// preferTitleMatches falls back to the whole set, and the flag tells
			// the automatic grabbers to refuse what only a human should see.
			Expect(results[0].TitleMismatch).To(BeFalse())
			// Aliases widen what is matched, never what is asked for — one query
			// per title, or a show's alias list multiplies every search by its
			// length against rate-limited trackers.
			Expect(queried).To(ConsistOf("Demon Slayer La Forteresse Infinie"))
		})

		It("drops the other films an indexer answers a keyword search with",
			func() {
				ctx := context.Background()

				ts := httptest.NewServer(
					http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/xml")
						w.WriteHeader(http.StatusOK)
						_, err := w.Write(torznabXML([]testRSSItem{
							{
								Title: "Nonnas.2025.AD.MULTI.VFF.1080p.WEB.EAC3.5.1.x264-FW",
								GUID:  "https://idx.com/1",
								Link:  "https://idx.com/dl/1",
								Size:  5600000000,
								Enclosure: testEnclosure{
									URL:    "https://idx.com/dl/1",
									Length: 5600000000,
									Type:   "application/x-bittorrent",
								},
								ExtraXML: torznabAttrs(
									map[string]string{"seeders": "29"},
								),
							},
							{
								Title: "Comme.un.chef.2012.MULTI.VFF.1080p.BluRay.x264-GRP",
								GUID:  "https://idx.com/2",
								Link:  "https://idx.com/dl/2",
								Size:  4000000000,
								Enclosure: testEnclosure{
									URL:    "https://idx.com/dl/2",
									Length: 4000000000,
									Type:   "application/x-bittorrent",
								},
								ExtraXML: torznabAttrs(
									map[string]string{"seeders": "5"},
								),
							},
						}))
						Expect(err).NotTo(HaveOccurred())
					}),
				)
				defer ts.Close()

				host, port := splitHostPort(ts.URL)
				configtest.Setup(map[string]any{
					"indexers": []map[string]any{
						{
							"name":     "Indexer1",
							"host":     host,
							"port":     int(port),
							"api_key":  "key1",
							"protocol": "torznab",
							"enabled":  true,
						},
					},
				})

				results, err := New(nil).SearchMovie(
					ctx,
					[]string{"Comme un chef"},
					nil,
					127585,
					"",
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(results).To(HaveLen(1))
				Expect(results[0].Title).To(HavePrefix("Comme.un.chef"))
			},
		)
	})

	// The unit specs cover prowlarrQuery, filterProviderIDs and narrowed() one
	// at a time. What only shows up composed is searchAll's own wiring: that
	// the retry fires at all, that it carries the kind and drops the tokens,
	// and that a wrong-show release is gone before the caller's scope filters
	// ever see it.
	Describe("the Prowlarr fan-out", func() {
		It("retries on the bare title, keeping the category", func() {
			rec := newProwlarrRecorder(`[]`, `[
				{"title":"Show.S02E03.1080p.WEB-GRP","downloadUrl":"http://x/a.torrent",
				 "protocol":"torrent","seeders":10}
			]`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			results, _, err := New(nil).
				SearchEpisode(context.Background(), []string{"Show"},
					nil, 111, "", 2, 3, library.SpecialSet{})
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1))

			queries := rec.Queries()
			Expect(queries).To(HaveLen(2), "the empty first query must be retried")

			// First pass: fully narrowed.
			Expect(queries[0].Get("type")).To(Equal("tvsearch"))
			Expect(queries[0].Get("query")).To(Equal("Show{season:2}{episode:3}"))
			Expect(queries[0].Get("categories")).To(Equal("5000"))

			// The retry: bare title, tokens gone — keeping them would re-issue
			// the query that just came back empty — but the category stays, or
			// the pass keyword-searches every indexer's whole catalogue.
			Expect(queries[1].Get("query")).To(Equal("Show"))
			Expect(queries[1].Get("categories")).To(Equal("5000"))
		})

		It("searches a special by its title too and keeps it", func() {
			// The numbered search sees the series' releases (Prowlarr is sent
			// no season 0); the title query adds the special named by title.
			rec := newProwlarrRecorder(`[
				{"title":"Show.S00E01.1080p.WEB-GRP","downloadUrl":"http://x/a.torrent",
				 "protocol":"torrent","seeders":5},
				{"title":"Show.S02E01.1080p.WEB-GRP","downloadUrl":"http://x/b.torrent",
				 "protocol":"torrent","seeders":50}
			]`, `[
				{"title":"Show.The.Winter.Visitors.1080p.WEB-GRP",
				 "downloadUrl":"http://x/c.torrent","protocol":"torrent","seeders":20},
				{"title":"Show.Christmas.Recap.1080p.WEB-GRP",
				 "downloadUrl":"http://x/d.torrent","protocol":"torrent","seeders":90}
			]`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			results, hidden, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show"}, nil, 111, "",
				0, 1, specialSet("The Winter Visitors"),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(hidden).To(BeZero())
			titles := make([]string, 0, len(results))
			for _, r := range results {
				titles = append(titles, r.Title)
			}
			// Best seeded first across both queries.
			Expect(titles).To(Equal([]string{
				"Show.The.Winter.Visitors.1080p.WEB-GRP",
				"Show.S00E01.1080p.WEB-GRP",
			}))

			queries := rec.Queries()
			Expect(queries).To(HaveLen(2))
			Expect(queries[0].Get("query")).To(Equal("Show"))
			Expect(queries[1].Get("query")).To(Equal("Show The Winter Visitors"))
			Expect(queries[1].Get("type")).To(Equal("tvsearch"))
		})

		It("keeps the numbered results when the title query fails", func() {
			rec := newProwlarrRecorder(`[
				{"title":"Show.S00E01.1080p.WEB-GRP","downloadUrl":"http://x/a.torrent",
				 "protocol":"torrent","seeders":5}
			]`, `not json`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			results, _, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show"}, nil, 111, "",
				0, 1, specialSet("The Winter Visitors"),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1))
		})

		It("fails a special's search left empty by a failed title query", func() {
			// Nothing numbered and the title question unanswered: "no
			// release" would stamp a cooldown for a search that never ran.
			rec := newProwlarrRecorder(`[
				{"title":"Show.S02E01.1080p.WEB-GRP","downloadUrl":"http://x/b.torrent",
				 "protocol":"torrent","seeders":50}
			]`, `not json`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			results, _, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show"}, nil, 111, "",
				0, 1, specialSet("The Winter Visitors"),
			)
			Expect(Unavailable(err)).To(BeTrue())
			Expect(results).To(BeEmpty())
		})

		It("fails a special's search left with flagged results only", func() {
			// The automatic searches drop a flagged result, so for them this
			// list is as empty as none: the title question went unanswered.
			rec := newProwlarrRecorder(`[
				{"title":"Other.Thing.S00E01.1080p.WEB-GRP",
				 "downloadUrl":"http://x/b.torrent","protocol":"torrent","seeders":50}
			]`, `not json`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			_, _, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show"}, nil, 111, "",
				0, 1, specialSet("The Winter Visitors"),
			)
			Expect(Unavailable(err)).To(BeTrue())
		})

		// refusing answers the numbered search with body and refuses the
		// title query the way status says.
		refusing := func(body string, status int) *httptest.Server {
			var (
				mu    sync.Mutex
				calls int
			)
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					calls++
					first := calls == 1
					mu.Unlock()
					if !first {
						w.WriteHeader(status)
						return
					}
					_, _ = w.Write([]byte(body))
				}))
			DeferCleanup(srv.Close)
			return srv
		}

		It("reads a refused title query as answered with nothing", func() {
			// The automatic search stamps its cooldown on this answer and
			// moves on to the next show.
			srv := refusing(`[
				{"title":"Other.Thing.S00E01.1080p.WEB-GRP",
				 "downloadUrl":"http://x/b.torrent","protocol":"torrent","seeders":50}
			]`, http.StatusBadRequest)
			configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, srv.URL))

			results, _, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show"}, nil, 111, "",
				0, 1, specialSet("The Winter Visitors"),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(results[0].TitleMismatch).To(BeTrue())
		})

		It("reads a title query refused with no numbered result as empty", func() {
			srv := refusing(`[]`, http.StatusBadRequest)
			configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, srv.URL))

			results, _, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show"}, nil, 111, "",
				0, 1, specialSet("The Winter Visitors"),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(BeEmpty())
		})

		It("fails a special's search whose title query hit a server error", func() {
			srv := refusing(`[]`, http.StatusInternalServerError)
			configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, srv.URL))

			_, _, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show"}, nil, 111, "",
				0, 1, specialSet("The Winter Visitors"),
			)
			Expect(Unavailable(err)).To(BeTrue())
		})

		It("asks one title question per queried title and none per alias", func() {
			rec := newProwlarrRecorder(`[]`, `[]`, `[
				{"title":"Das.Show.The.Winter.Visitors.1080p.WEB-GRP",
				 "downloadUrl":"http://x/c.torrent","protocol":"torrent","seeders":20}
			]`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			results, _, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show", "Le Show"},
				[]string{"Das Show"}, 111, "",
				0, 1, specialSet("The Winter Visitors"),
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1), "named under an alias")
			Expect(results[0].TitleMismatch).To(BeFalse())

			asked := make([]string, 0, 4)
			for _, q := range rec.Queries() {
				asked = append(asked, q.Get("query"))
			}
			Expect(asked).To(Equal([]string{
				"Show", "Le Show",
				"Show The Winter Visitors", "Le Show The Winter Visitors",
			}))
		})

		It("reports a search cancelled during the title query as cancelled", func() {
			ctx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)
			var (
				mu    sync.Mutex
				calls int
			)
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					calls++
					second := calls == 2
					mu.Unlock()
					if second {
						cancel()
					}
					_, _ = w.Write([]byte(`[
						{"title":"Show.S00E01.1080p.WEB-GRP",
						 "downloadUrl":"http://x/a.torrent","protocol":"torrent"}
					]`))
				}))
			DeferCleanup(srv.Close)
			configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, srv.URL))

			_, _, err := New(nil).SearchEpisode(
				ctx, []string{"Show"}, nil, 111, "", 0, 1, specialSet("The Winter Visitors"),
			)
			Expect(err).To(MatchError(context.Canceled))
			Expect(Unavailable(err)).To(BeFalse())
		})

		DescribeTable("asks no title question",
			func(season uint16, specials ...string) {
				rec := newProwlarrRecorder(`[
					{"title":"Show.S00E01.1080p.WEB-GRP",
					 "downloadUrl":"http://x/a.torrent","protocol":"torrent"},
					{"title":"Show.S02E01.1080p.WEB-GRP",
					 "downloadUrl":"http://x/b.torrent","protocol":"torrent"}
				]`)
				DeferCleanup(rec.Close)
				configtest.Setup(prowlarrIndexerConfig(rec.URL()))

				results, _, err := New(nil).SearchEpisode(
					context.Background(), []string{"Show"}, nil, 111, "",
					season, 1, specialSet(specials...),
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(results).To(HaveLen(1))
				Expect(rec.Queries()).To(HaveLen(1))
			},
			Entry("for a regular episode", uint16(2), "The Winter Visitors"),
			Entry("for a special with a generic title", uint16(0), "Episode 1"),
			Entry("for a special with a short title", uint16(0), "Pie"),
			Entry("for a special with no title", uint16(0), ""),
			Entry("for a special with no titles at all", uint16(0)),
			Entry("for a sibling's title",
				uint16(0), "Episode 1", "The Winter Visitors"),
		)

		It("asks for a special's title with no id and checks the ids after", func() {
			// A tracker searching by id ignores the text, so the title is
			// asked alone; the ids then judge what came back.
			item := func(title, attr, id string) testRSSItem {
				u := "https://idx.com/dl/" + title
				return testRSSItem{
					Title: title, GUID: u, Link: u, Size: 1000,
					Enclosure: testEnclosure{
						URL: u, Length: 1000, Type: "application/x-bittorrent",
					},
					ExtraXML: torznabAttrs(map[string]string{attr: id}),
				}
			}
			var (
				mu       sync.Mutex
				requests []url.Values
			)
			ts := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					q := r.URL.Query()
					mu.Lock()
					requests = append(requests, q)
					mu.Unlock()
					items := []testRSSItem{
						item("Show.S00E01.1080p.WEB-GRP", "tvdbid", "111"),
					}
					if q.Get("tvdbid") == "" {
						items = []testRSSItem{
							item(
								"Show.The.Winter.Visitors.1080p.WEB-GRP",
								"tvdbid",
								"111",
							),
							item(
								"Show.The.Winter.Visitors.720p.HDTV-GRP",
								"tvdbid",
								"999",
							),
							item(
								"Show.The.Winter.Visitors.480p.HDTV-GRP",
								"imdbid",
								"tt0000001",
							),
						}
					}
					w.Header().Set("Content-Type", "application/xml")
					_, _ = w.Write(torznabXML(items))
				}))
			DeferCleanup(ts.Close)
			host, port := splitHostPort(ts.URL)
			configtest.Setup(map[string]any{
				"indexers": []map[string]any{{
					"name": "Idx", "host": host, "port": int(port),
					"api_key": "k", "protocol": "torznab", "enabled": true,
				}},
			})

			results, _, err := New(nil).SearchEpisode(
				context.Background(), []string{"Show (2010)"}, nil, 111, "tt0436992",
				0, 1, specialSet("The Winter Visitors! (2005)"),
			)
			Expect(err).NotTo(HaveOccurred())
			titles := make([]string, 0, len(results))
			for _, r := range results {
				titles = append(titles, r.Title)
			}
			Expect(titles).To(ConsistOf(
				"Show.S00E01.1080p.WEB-GRP",
				"Show.The.Winter.Visitors.1080p.WEB-GRP",
			))

			mu.Lock()
			defer mu.Unlock()
			Expect(requests).To(HaveLen(2), "one request per query, no fallback")
			titled := requests[1]
			Expect(titled.Get("q")).To(Equal("Show The Winter Visitors"))
			for _, param := range []string{"tvdbid", "imdbid", "season", "ep"} {
				Expect(titled.Has(param)).To(BeFalse(), param)
			}
		})

		It("does not re-send a movie search it sent no id with", func() {
			// prowlarrQuery never forwards the TMDB id, so the bare title
			// would be this very request again.
			rec := newProwlarrRecorder(`[]`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			_, err := New(nil).SearchMovie(context.Background(), []string{"Dune"},
				nil, 438631, "tt1160419")
			Expect(err).NotTo(HaveOccurred())
			Expect(rec.Queries()).To(HaveLen(1))
		})

		It("does not retry a query that was already bare", func() {
			// A movie search with no tmdbid names nothing beyond the title, so
			// there is no narrower form to fall back from.
			rec := newProwlarrRecorder(`[]`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			_, err := New(nil).SearchMovie(context.Background(), []string{"Dune"},
				nil, 0, "")
			Expect(err).NotTo(HaveOccurred())

			queries := rec.Queries()
			Expect(queries).To(HaveLen(1))
			Expect(queries[0].Get("type")).To(Equal("movie"))
			Expect(queries[0].Get("categories")).To(Equal("2000"))
		})

		It("drops a release the tracker labelled as another show", func() {
			// Both releases parse to the same title and the same SxxExx, so
			// neither filterToEpisode nor preferTitleMatches can separate
			// them — the tracker's own id is the only thing that does.
			rec := newProwlarrRecorder(`[
				{"title":"Show.S02E03.1080p.WEB-OURS","downloadUrl":"http://x/a.torrent",
				 "protocol":"torrent","seeders":5,"tvdbId":111},
				{"title":"Show.S02E03.2160p.WEB-OTHER","downloadUrl":"http://x/b.torrent",
				 "protocol":"torrent","seeders":900,"tvdbId":222}
			]`)
			DeferCleanup(rec.Close)
			configtest.Setup(prowlarrIndexerConfig(rec.URL()))

			results, _, err := New(nil).
				SearchEpisode(context.Background(), []string{"Show"},
					nil, 111, "", 2, 3, library.SpecialSet{})
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1))
			// The wrong show has 900 seeders and would win on score.
			Expect(results[0].Title).To(HaveSuffix("OURS"))
			Expect(results[0].TVDBID).To(Equal(uint32(111)))
		})
	})
})

var _ = Describe("the Torznab id ladder", Label("integration", "indexers"),
	func() {
		It("asks by TMDB id, then IMDb id alone, then the bare title", func() {
			var (
				mu      sync.Mutex
				queries []url.Values
			)
			ts := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					queries = append(queries, r.URL.Query())
					mu.Unlock()
					_, err := w.Write(torznabXML(nil))
					Expect(err).NotTo(HaveOccurred())
				}))
			DeferCleanup(ts.Close)
			host, port := splitHostPort(ts.URL)
			configtest.Setup(map[string]any{
				"indexers": []map[string]any{{
					"name":     "Jackett",
					"host":     host,
					"port":     int(port),
					"api_key":  "key",
					"protocol": "torznab",
					"enabled":  true,
				}},
			})

			_, err := New(nil).SearchMovie(context.Background(), []string{"Dune"},
				nil, 438631, "tt1160419")
			Expect(err).NotTo(HaveOccurred())

			mu.Lock()
			defer mu.Unlock()
			Expect(queries).To(HaveLen(3))
			Expect(queries[0].Get("tmdbid")).To(Equal("438631"))
			Expect(queries[0]).NotTo(HaveKey("imdbid"))
			Expect(queries[1].Get("imdbid")).To(Equal("tt1160419"))
			Expect(queries[1]).NotTo(HaveKey("tmdbid"))
			Expect(queries[1].Get("t")).To(Equal("movie"))
			Expect(queries[2]).NotTo(HaveKey("imdbid"))
			Expect(queries[2]).NotTo(HaveKey("tmdbid"))
			Expect(queries[2].Get("q")).To(Equal("Dune"))
		})

		It("walks the same ladder when Jackett refuses an id", func() {
			// Jackett answers an id its tracker cannot search by with a 400
			// and error 203; the bare title is answered.
			var (
				mu      sync.Mutex
				queries []url.Values
			)
			ts := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					queries = append(queries, r.URL.Query())
					mu.Unlock()
					w.Header().Set("Content-Type", "application/xml")
					q := r.URL.Query()
					if q.Has("tmdbid") || q.Has("imdbid") {
						w.WriteHeader(http.StatusBadRequest)
						_, err := w.Write([]byte(xml.Header +
							`<error code="203" description="Function Not Available" />`))
						Expect(err).NotTo(HaveOccurred())
						return
					}
					_, err := w.Write(torznabXML([]testRSSItem{{
						Title: "Dune.2021.1080p.WEB-GRP",
						Link:  "http://x/a.torrent",
					}}))
					Expect(err).NotTo(HaveOccurred())
				}))
			DeferCleanup(ts.Close)
			host, port := splitHostPort(ts.URL)
			configtest.Setup(map[string]any{
				"indexers": []map[string]any{{
					"name":     "Jackett",
					"host":     host,
					"port":     int(port),
					"api_key":  "key",
					"protocol": "torznab",
					"enabled":  true,
				}},
			})

			results, err := New(nil).SearchMovie(context.Background(),
				[]string{"Dune"}, nil, 438631, "tt1160419")
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1), "the bare title's release is kept")

			mu.Lock()
			defer mu.Unlock()
			Expect(queries).To(HaveLen(3))
			Expect(queries[0].Get("tmdbid")).To(Equal("438631"))
			Expect(queries[1].Get("imdbid")).To(Equal("tt1160419"))
			Expect(queries[2].Get("t")).To(Equal("search"))
			Expect(queries[2].Get("q")).To(Equal("Dune"))
		})
	},
)

// prowlarrRecorder is a Prowlarr /api/v1/search stand-in that records every
// query it is asked and replies with the next canned body, repeating the last
// one once the list is spent.
type prowlarrRecorder struct {
	srv     *httptest.Server
	mu      sync.Mutex
	queries []url.Values
	bodies  []string
	calls   int
}

func newProwlarrRecorder(bodies ...string) *prowlarrRecorder {
	rec := &prowlarrRecorder{bodies: bodies}
	rec.srv = httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			rec.mu.Lock()
			rec.queries = append(rec.queries, r.URL.Query())
			body := rec.bodies[min(rec.calls, len(rec.bodies)-1)]
			rec.calls++
			rec.mu.Unlock()

			w.Header().Set("Content-Type", "application/json")
			_, err := w.Write([]byte(body))
			Expect(err).NotTo(HaveOccurred())
		}))
	return rec
}

func (r *prowlarrRecorder) URL() string { return r.srv.URL }
func (r *prowlarrRecorder) Close()      { r.srv.Close() }

func (r *prowlarrRecorder) Queries() []url.Values {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]url.Values(nil), r.queries...)
}

func prowlarrIndexerConfig(rawURL string) map[string]any {
	GinkgoHelper()
	host, port := splitHostPort(rawURL)
	return map[string]any{
		"indexers": []map[string]any{
			{
				"name":     "Prowlarr",
				"host":     host,
				"port":     int(port),
				"api_key":  "key",
				"protocol": "prowlarr",
				"enabled":  true,
			},
		},
	}
}

// statusServer answers every request with status and body, counting them.
type statusServer struct {
	*httptest.Server
	mu    sync.Mutex
	calls int
}

func newStatusServer(status int, body string) *statusServer {
	s := &statusServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			s.mu.Lock()
			s.calls++
			s.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
	return s
}

func (s *statusServer) Calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// prowlarrEntries configures one Prowlarr entry per URL, named in order.
func prowlarrEntries(names []string, urls ...string) map[string]any {
	GinkgoHelper()
	entries := make([]map[string]any, 0, len(urls))
	for i, u := range urls {
		host, port := splitHostPort(u)
		entries = append(entries, map[string]any{
			"name":     names[i],
			"host":     host,
			"port":     int(port),
			"api_key":  "key",
			"protocol": "prowlarr",
			"enabled":  true,
		})
	}
	return map[string]any{"indexers": entries}
}

var _ = Describe("a search no indexer answers", Label("integration", "indexers"),
	func() {
		It("fails instead of reading as an empty result", func() {
			down := newStatusServer(http.StatusInternalServerError, `{}`)
			DeferCleanup(down.Close)
			configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, down.URL))

			results, err := New(nil).SearchMovie(context.Background(),
				[]string{"Dune", "Dune: Part One"}, nil, 438631, "")
			Expect(results).To(BeEmpty())
			Expect(err).To(MatchError(ErrNoIndexerAnswered))
			Expect(Unavailable(err)).To(BeTrue())
			// Not a transport failure, so not ErrUnreachable either.
			Expect(err).NotTo(MatchError(ErrUnreachable))

			var ue *UnavailableError
			Expect(errors.As(err, &ue)).To(BeTrue())
			Expect(ue.Failures).To(HaveLen(1))
			Expect(ue.Failures[0].Indexer).To(Equal("Prowlarr"))
			Expect(ue.Failures[0].Outcome).To(Equal("unexpected_status"))
			Expect(ue.TimedOut()).To(BeFalse())
		})

		It("keeps what the indexers that answered found", func() {
			down := newStatusServer(http.StatusBadGateway, `{}`)
			DeferCleanup(down.Close)
			up := newStatusServer(http.StatusOK, `[
				{"title":"Dune.2021.1080p.WEB-GRP","downloadUrl":"http://x/a.torrent",
				 "protocol":"torrent","seeders":10}
			]`)
			DeferCleanup(up.Close)
			configtest.Setup(prowlarrEntries(
				[]string{"Down", "Up"}, down.URL, up.URL,
			))

			results, err := New(nil).SearchMovie(context.Background(),
				[]string{"Dune"}, nil, 438631, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1))
		})

		It("reads a timed-out indexer as an unreachable one that timed out", func() {
			release := make(chan struct{})
			slow := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-release:
					case <-r.Context().Done():
					}
				}))
			DeferCleanup(slow.Close)
			DeferCleanup(func() { close(release) })
			was := otelx.HTTPClient.Timeout
			otelx.HTTPClient.Timeout = 100 * time.Millisecond
			DeferCleanup(func() { otelx.HTTPClient.Timeout = was })
			configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, slow.URL))

			_, err := New(nil).SearchMovie(context.Background(),
				[]string{"Dune"}, nil, 438631, "")
			Expect(Unavailable(err)).To(BeTrue())
			Expect(err).To(MatchError(ErrUnreachable))
			var ue *UnavailableError
			Expect(errors.As(err, &ue)).To(BeTrue())
			Expect(ue.TimedOut()).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("Prowlarr: timed out"))
		})

		It("fails a query whose retry failed", func() {
			// The narrow request answered empty and the wider one was never
			// answered: nothing says the episode is not there.
			var (
				mu    sync.Mutex
				calls int
			)
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					calls++
					n := calls
					mu.Unlock()
					if n == 1 {
						_, _ = w.Write([]byte(`[]`))
						return
					}
					w.WriteHeader(http.StatusServiceUnavailable)
				}))
			DeferCleanup(srv.Close)
			configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, srv.URL))

			_, _, err := New(nil).SearchEpisode(context.Background(),
				[]string{"Show"}, nil, 111, "", 2, 3, library.SpecialSet{})
			Expect(Unavailable(err)).To(BeTrue())
			mu.Lock()
			defer mu.Unlock()
			Expect(calls).To(Equal(2))
		})

		It("reports a cancelled search as cancelled, not as an outage", func() {
			srv := newStatusServer(http.StatusOK, `[]`)
			DeferCleanup(srv.Close)
			configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, srv.URL))

			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := New(nil).SearchMovie(ctx, []string{"Dune"}, nil, 1, "")
			Expect(err).To(MatchError(context.Canceled))
			Expect(Unavailable(err)).To(BeFalse())
		})

		It("is not an error when no indexer is enabled", func() {
			configtest.Setup(map[string]any{})
			results, err := New(nil).SearchMovie(context.Background(),
				[]string{"Dune"}, nil, 1, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(BeEmpty())
		})
	})

var _ = Describe("the Prowlarr retry", Label("integration", "indexers"), func() {
	It("does not re-send an id-only movie or series search", func() {
		srv := newStatusServer(http.StatusOK, `[]`)
		DeferCleanup(srv.Close)
		configtest.Setup(prowlarrEntries([]string{"Prowlarr"}, srv.URL))

		_, err := New(nil).SearchMovie(context.Background(),
			[]string{"Dune"}, nil, 438631, "tt1160419")
		Expect(err).NotTo(HaveOccurred())
		Expect(srv.Calls()).To(Equal(1))

		_, err = New(nil).SearchSeries(context.Background(),
			[]string{"Show"}, nil, 111, "tt1")
		Expect(err).NotTo(HaveOccurred())
		Expect(srv.Calls()).To(Equal(2))
	})
})
