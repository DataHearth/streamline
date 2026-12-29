package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/server/restapi"
)

const handle = restapi.ReleaseHandlePrefix + "c2VhbGVk"

// with is a copy of base with the given arguments set, or taken out when nil.
func with(base, changes args) args {
	out := maps.Clone(base)
	for k, v := range changes {
		if v == nil {
			delete(out, k)
			continue
		}
		out[k] = v
	}
	return out
}

var _ = Describe("Write tools", Label("unit", "mcp"), func() {
	Describe("request_title", func() {
		album := args{
			"media_type": "album", "title": "Discovery",
			"media_mbid":  "48117b90-a16e-34ca-a514-19c702df1158",
			"artist_mbid": "056e4f3e-d505-4dad-8ec1-d04f521cbb56",
			"artist_name": "Daft Punk", "quality_profile": "Lossless",
		}

		It("files the request with what the API identifies the title by", func() {
			t := newToolbox(entuser.RoleRequestOnly, map[string]any{
				"POST /requests": restapi.Request{
					Id: 4, Title: "Discovery", Status: "pending",
				},
			})
			Expect(ask[requested](t, "request_title", album)).
				To(Equal(requested{4, "Discovery", "pending"}))
			Expect(t.last().body).To(MatchJSON(must(json.Marshal(album))))

			movie := args{"media_type": "movie", "title": "Alien", "media_id": 348}
			ask[requested](t, "request_title", movie)
			Expect(t.last().body).To(MatchJSON(must(json.Marshal(movie))))
		})

		It("does not offer a track", func() {
			t := newToolbox(entuser.RoleRequestOnly, nil)
			Expect(t.refusal(
				"request_title", with(album, args{"media_type": "track"}),
			)).To(ContainSubstring("media_type"))
			Expect(t.called()).To(BeEmpty())
		})
	})

	Describe("add_title", func() {
		DescribeTable("adds each kind with what to monitor",
			func(in args, path, body string, reply any, want added) {
				t := newToolbox(entuser.RoleMember, map[string]any{
					"POST " + path: reply,
				})
				Expect(ask[added](t, "add_title", in)).To(Equal(want))
				Expect(t.called()).To(Equal([]string{"POST " + path}))
				Expect(t.last().body).To(MatchJSON(body))
			},
			Entry("a movie",
				args{"kind": "movie", "external_id": "348", "monitor": "yes"},
				"/movies", `{"tmdb_id": 348}`,
				restapi.Movie{Id: 1, Title: "Alien"},
				added{Kind: "movie", ID: 1, Title: "Alien"},
			),
			Entry("a series, in a named profile",
				args{
					"kind": "series", "external_id": "81189", "monitor": "pilot",
					"quality_profile": "HD",
				},
				"/series",
				`{"tvdb_id": 81189, "preset": "pilot", "quality_profile": "HD"}`,
				restapi.TVShow{Id: 2, Title: "Breaking Bad"},
				added{Kind: "series", ID: 2, Title: "Breaking Bad"},
			),
			Entry("an artist, without its discography",
				args{"kind": "artist", "external_id": "mbid", "monitor": "manual"},
				"/music/artists", `{"mbid": "mbid", "monitor": "manual"}`,
				restapi.MusicArtistDetail{Id: 3, Name: "Daft Punk", Hydrating: true},
				added{
					Kind: "artist", ID: 3, Title: "Daft Punk", StillFetching: true,
				},
			),
			Entry("a book",
				args{"kind": "book", "external_id": "9", "monitor": "ebook"},
				"/books", `{"hardcover_id": 9, "monitor": "ebook"}`,
				restapi.Book{Id: 4, Title: "Exhalation"},
				added{Kind: "book", ID: 4, Title: "Exhalation"},
			),
			Entry("a book series",
				args{"kind": "book_series", "external_id": "9", "monitor": "future"},
				"/books/series", `{"hardcover_id": 9, "monitor": "future"}`,
				restapi.BookSeries{Id: 5, Title: "Berserk"},
				added{Kind: "book_series", ID: 5, Title: "Berserk"},
			),
		)

		DescribeTable(
			"refuses, before any request, a choice nobody made",
			func(changes args, text string) {
				t := newToolbox(entuser.RoleMember, nil)
				Expect(t.refusal("add_title", with(args{
					"kind": "artist", "external_id": "mbid", "monitor": "all",
				}, changes))).To(ContainSubstring(text))
				Expect(t.called()).To(BeEmpty())
			},
			Entry("no monitor", args{"monitor": nil}, "monitor"),
			Entry("another kind's monitor", args{"monitor": "pilot"},
				"monitor for kind artist is all, future, manual or none"),
			Entry(
				"an id of another catalog",
				args{"kind": "movie", "monitor": "yes"},
				`external_id for kind movie is the number lookup gave, not "mbid"`,
			),
			Entry("a kind that cannot be added", args{"kind": "album"}, "kind"),
		)

		unmonitored := args{
			"kind": "movie", "external_id": "348", "monitor": "none",
		}

		It("stops monitoring a movie added with none", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /movies":     restapi.Movie{Id: 12, Title: "Alien"},
				"PATCH /movies/12": restapi.Movie{Id: 12},
			})
			Expect(ask[added](t, "add_title", unmonitored).ID).
				To(BeEquivalentTo(12))
			Expect(t.called()).To(Equal(
				[]string{"POST /movies", "PATCH /movies/12"},
			))
			Expect(t.last().body).To(MatchJSON(`{"monitored": false}`))
		})

		It("says the movie was added when it stays monitored", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /movies":     restapi.Movie{Id: 12, Title: "Alien"},
				"PATCH /movies/12": refused{500, "", "database is locked"},
			})
			Expect(t.refusal("add_title", unmonitored)).To(And(
				ContainSubstring("Alien was added to the library (id 12)"),
				ContainSubstring("still monitored"),
				ContainSubstring("database is locked"),
			))
		})

		It("stops monitoring it for a client that hung up too", func() {
			ctx, hangUp := context.WithCancel(context.Background())
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /movies": answer(func(*http.Request, []byte) any {
					hangUp()
					return restapi.Movie{Id: 12, Title: "Alien"}
				}),
				"PATCH /movies/12": restapi.Movie{Id: 12},
			})
			_, err := addTitle(ctx, Dispatcher{Root: t.fakeAPI}, Caller{}, addInput{
				Kind: kindMovie, ExternalID: "348", Monitor: monitorNone,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(t.called()).To(ContainElement("PATCH /movies/12"))
		})
	})

	Describe("set_monitoring", func() {
		watched := restapi.TVShow{Id: 7, Monitored: true}

		DescribeTable("changes that one field of the title",
			func(in args, path, body string) {
				t := newToolbox(entuser.RoleMember, map[string]any{
					"GET /series/7": watched,
					"PATCH " + path: nil,
				})
				Expect(ask[done](t, "set_monitoring", in).Result).
					To(Equal("Monitoring changed."))
				Expect(t.last().String()).To(Equal("PATCH " + path))
				Expect(t.last().body).To(MatchJSON(body))
			},
			Entry("a movie", args{"kind": "movie", "id": 7, "monitored": false},
				"/movies/7", `{"monitored": false}`),
			Entry("a series", args{"kind": "series", "id": 7, "monitored": true},
				"/series/7", `{"monitored": true}`),
			Entry("some of a series",
				args{"kind": "series", "id": 7, "monitor": "future"},
				"/series/7", `{"preset": "future"}`),
			Entry("the specials",
				args{"kind": "season", "id": 7, "season": 0, "monitored": false},
				"/series/7/seasons/0", `{"monitored": false}`),
			Entry("a season",
				args{"kind": "season", "id": 7, "season": 2, "monitored": true},
				"/series/7/seasons/2", `{"monitored": true}`),
			Entry(
				"an episode",
				args{
					"kind":       "episode",
					"id":         7,
					"episode_id": 90,
					"monitored":  true,
				},
				"/series/7/episodes/90",
				`{"monitored": true}`,
			),
			Entry("an artist", args{"kind": "artist", "id": 7, "monitor": "manual"},
				"/music/artists/7", `{"monitor": "manual"}`),
			Entry("an album", args{"kind": "album", "id": 7, "monitored": true},
				"/music/albums/7", `{"monitored": true}`),
			Entry("a track", args{"kind": "track", "id": 7, "monitored": false},
				"/music/tracks/7", `{"monitored": false}`),
			Entry("a book", args{"kind": "book", "id": 7, "monitor": "audiobook"},
				"/books/7", `{"monitor": "audiobook"}`),
			Entry("a book series",
				args{"kind": "book_series", "id": 7, "monitor": "none"},
				"/books/series/7", `{"monitor": "none"}`),
		)

		DescribeTable("refuses, before any request, what would act on something "+
			"else",
			func(in args, text string) {
				t := newToolbox(entuser.RoleMember, nil)
				Expect(t.refusal("set_monitoring", with(args{"id": 7}, in))).
					To(ContainSubstring(text))
				Expect(t.called()).To(BeEmpty())
			},
			Entry("a series with a season",
				args{"kind": "series", "season": 2, "monitored": true},
				"season is for kind season only, not series"),
			Entry("a season with an episode",
				args{
					"kind":       "season",
					"season":     2,
					"episode_id": 90,
					"monitored":  true,
				},
				"episode_id is for kind episode only, not season"),
			Entry("a season without its number",
				args{"kind": "season", "monitored": true},
				"kind season needs season"),
			Entry("an episode without its id",
				args{"kind": "episode", "monitored": true},
				"kind episode needs episode_id"),
			Entry("nothing to change", args{"kind": "movie"},
				"kind movie takes monitored"),
			Entry("a movie with monitor",
				args{"kind": "movie", "monitored": true, "monitor": "all"},
				"kind movie takes monitored, true or false, and no monitor"),
			Entry("an artist with monitored",
				args{"kind": "artist", "monitored": true},
				"kind artist takes monitor (all, future, manual or none)"),
			Entry("an artist with nothing", args{"kind": "artist"},
				"monitor for kind artist is all, future, manual or none"),
			Entry("a book with an artist's choice",
				args{"kind": "book", "monitor": "manual"},
				"monitor for kind book is both, ebook, audiobook or none"),
			Entry("a series with both",
				args{"kind": "series", "monitored": true, "monitor": "all"},
				"either monitored or monitor"),
			Entry("a series with neither", args{"kind": "series"},
				"either monitored or monitor"),
		)

		Context("on a series that is not monitored", func() {
			idle := restapi.TVShow{Id: 7}
			pick := args{"kind": "series", "id": 7, "monitor": "pilot"}

			It("turns the series on before it picks the episodes", func() {
				t := newToolbox(entuser.RoleMember, map[string]any{
					"GET /series/7": idle, "PATCH /series/7": idle,
				})
				ask[done](t, "set_monitoring", pick)
				Expect(t.called()).To(Equal([]string{
					"GET /series/7", "PATCH /series/7", "PATCH /series/7",
				}))
				Expect(t.calls[1].body).To(MatchJSON(`{"monitored": true}`))
				Expect(t.calls[2].body).To(MatchJSON(`{"preset": "pilot"}`))
			})

			It("leaves it off for none", func() {
				t := newToolbox(entuser.RoleMember, map[string]any{
					"PATCH /series/7": idle,
				})
				ask[done](t, "set_monitoring", with(pick, args{"monitor": "none"}))
				Expect(t.called()).To(Equal([]string{"PATCH /series/7"}))
			})

			It("says every episode is monitored when the pick fails", func() {
				t := newToolbox(entuser.RoleMember, map[string]any{
					"GET /series/7": idle,
					"PATCH /series/7": answer(func(_ *http.Request, b []byte) any {
						var in restapi.PatchSeriesRequest
						Expect(json.Unmarshal(b, &in)).To(Succeed())
						if in.Preset != nil {
							return refused{500, "", "database is locked"}
						}
						return idle
					}),
				})
				Expect(t.refusal("set_monitoring", pick)).To(And(
					ContainSubstring("every episode of the series is now monitored"),
					ContainSubstring("database is locked"),
				))
			})

			DescribeTable("says a part turned on is still not searched for",
				func(in args, path string) {
					t := newToolbox(entuser.RoleMember, map[string]any{
						"GET /series/7": idle, "PATCH " + path: nil,
					})
					Expect(ask[done](t, "set_monitoring", in).Result).
						To(ContainSubstring("the series itself is not monitored"))
				},
				Entry("a season",
					args{"kind": "season", "id": 7, "season": 2, "monitored": true},
					"/series/7/seasons/2"),
				Entry("an episode",
					args{
						"kind":       "episode",
						"id":         7,
						"episode_id": 90,
						"monitored":  true,
					},
					"/series/7/episodes/90"),
			)
		})
	})

	// What each kind is searched and grabbed at, below its path.
	routes := []TableEntry{
		Entry("a movie", args{"kind": "movie", "id": 7}, "/movies/7", "/search"),
		Entry("a series", args{"kind": "series", "id": 7}, "/series/7", "/browse"),
		Entry("a season", args{"kind": "season", "id": 7, "season": 2},
			"/series/7/seasons/2", "/search"),
		Entry("an episode", args{"kind": "episode", "id": 7, "episode_id": 90},
			"/series/7/episodes/90", "/search"),
		Entry("an artist", args{"kind": "artist", "id": 7},
			"/music/artists/7", "/browse"),
		Entry("an album", args{"kind": "album", "id": 7},
			"/music/albums/7", "/search"),
		Entry("a book", args{"kind": "book", "id": 7}, "/books/7", "/search"),
	}

	results := func(in args, rows ...restapi.SearchResult) any {
		if in["kind"] == kindMovie {
			return rows
		}
		return restapi.SearchResultList{Items: rows}
	}

	Describe("search_releases", func() {
		grabbed := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
		full := restapi.SearchResult{
			Title: "Alien.1979.1080p.BluRay", DownloadUrl: handle, Size: 9000,
			Seeders: 3, Leechers: new(uint32(1)), Indexer: new("tracker"),
			InfoUrl: new("https://tracker.example/t/1"), Score: new(120),
			Rejected: new(true), RejectReason: new("resolution outside the band"),
			PreviouslyGrabbedAt: &grabbed, BlockedAt: &grabbed,
			Codec: new("x264"), MatchedFormats: &[]string{"BluRay"},
		}

		DescribeTable("searches each kind where the API has it",
			func(in args, path, search string) {
				t := newToolbox(entuser.RoleMember, map[string]any{
					"POST " + path + search: results(in, full),
				})
				out := ask[releaseList](t, "search_releases", in)
				Expect(out.Items).To(HaveLen(1))
				Expect(out.Items[0].Release.DownloadURL).To(Equal(handle))
				Expect(t.last().query).To(BeEmpty())
				Expect(t.last().body).To(BeEmpty())
			}, routes)

		It("answers what a person reads in the releases table", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /movies/7/search": []restapi.SearchResult{full, {
					Title: "dead", DownloadUrl: handle, NoSeeders: new(true),
				}},
			})
			a := t.callIn(
				context.Background(), "search_releases",
				args{"kind": "movie", "id": 7},
			)
			Expect(a.Result.StructuredContent).To(MatchJSON(fmt.Sprintf(`{"items": [{
				"title": "dead", "size": 0, "seeders": 0, "no_seeders": true,
				"release": {
					"title": "dead", "download_url": %[1]q, "size": 0, "seeders": 0
				}
			}, {
				"title": "Alien.1979.1080p.BluRay", "size": 9000, "seeders": 3,
				"score": 120, "rejected": true,
				"reject_reason": "resolution outside the band",
				"previously_grabbed_at": "2026-05-01T00:00:00Z",
				"blocked_at": "2026-05-01T00:00:00Z",
				"release": {
					"title": "Alien.1979.1080p.BluRay", "download_url": %[1]q,
					"size": 9000, "seeders": 3, "leechers": 1,
					"info_url": "https://tracker.example/t/1", "indexer": "tracker"
				}
			}]}`, handle)))
		})

		It("keeps the best 25, the acceptable ones first", func() {
			rows := make([]restapi.SearchResult, 40)
			for i := range rows {
				rows[i] = restapi.SearchResult{
					Title: fmt.Sprint(i), DownloadUrl: handle, Rejected: new(i < 30),
				}
			}
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /series/7/episodes/90/search": restapi.SearchResultList{
					Items: rows, HiddenPacks: new(4),
				},
			})
			out := ask[releaseList](t, "search_releases", args{
				"kind": "episode", "id": 7, "episode_id": 90,
			})
			Expect(out.Items).To(HaveLen(25))
			Expect(out.Items[0].Title).To(Equal("30"))
			Expect(out.Items[10].Title).To(Equal("0"))
			Expect(out.Omitted).To(Equal(15))
			Expect(out.HiddenPacks).To(Equal(4))
		})

		It("searches one format of a book, and of nothing else", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /books/7/search": items(restapi.SearchResult{
					Title: "Exhalation", DownloadUrl: handle,
					Slot: new(restapi.BookFormatAudiobook),
				}),
			})
			out := ask[releaseList](t, "search_releases", args{
				"kind": "book", "id": 7, "format": "audiobook",
			})
			Expect(t.last().query.Encode()).To(Equal("kind=audiobook"))
			Expect(out.Items[0].Release.Slot).
				To(HaveValue(Equal(restapi.BookFormatAudiobook)))

			Expect(t.refusal("search_releases", args{
				"kind": "album", "id": 7, "format": "ebook",
			})).To(ContainSubstring("format is for kind book only"))
			Expect(t.called()).To(HaveLen(1))
		})
	})

	Describe("grab_release", func() {
		found := args{
			"title": "Exhalation [M4B]", "download_url": handle, "size": 9000,
			"seeders": 3, "leechers": 1, "indexer": "tracker",
			"info_url": "https://tracker.example/t/1", "slot": "audiobook",
		}
		grab := args{"kind": "movie", "id": 7, "release": found}

		It("says which file a grab does replace", func() {
			listed := newToolbox(entuser.RoleMember, nil).list()
			i := slices.IndexFunc(listed, func(t *mcp.Tool) bool {
				return t.Name == "grab_release"
			})
			Expect(i).To(BeNumerically(">=", 0))
			Expect(listed[i].Description).
				To(ContainSubstring("a book whose edition the user changed"))
		})

		DescribeTable("posts the release as it was found",
			func(in args, path, _ string) {
				t := newToolbox(entuser.RoleMember, map[string]any{
					"POST " + path + "/grab": nil,
				})
				ask[done](t, "grab_release", with(in, args{"release": found}))
				Expect(t.called()).To(Equal([]string{"POST " + path + "/grab"}))
				Expect(t.last().body).To(MatchJSON(must(json.Marshal(found))))
			}, routes)

		It("sends no replace_existing even when told false", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /movies/7/grab": nil,
			})
			ask[done](t, "grab_release",
				with(grab, args{"replace_existing": false}))
			Expect(t.last().body).NotTo(ContainSubstring("replace_existing"))
		})

		It("takes the release of a search as it stands", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /movies/7/search": []restapi.SearchResult{{
					Title: "Alien", DownloadUrl: handle, Size: 1 << 53, Seeders: 3,
				}},
				"POST /movies/7/grab": nil,
			})
			target := args{"kind": "movie", "id": 7}
			var raw struct {
				Items []struct{ Release json.RawMessage }
			}
			a := t.callIn(context.Background(), "search_releases", target)
			Expect(json.Unmarshal(a.Result.StructuredContent, &raw)).To(Succeed())
			ask[done](t, "grab_release",
				with(target, args{"release": raw.Items[0].Release}))
			Expect(t.last().body).To(MatchJSON(raw.Items[0].Release))
		})

		const foreign = "Only a release returned by search_releases can be grabbed."
		DescribeTable("refuses anything else before any request",
			func(changes, release args, text string) {
				t := newToolbox(entuser.RoleMember, nil)
				Expect(t.refusal("grab_release", with(
					with(grab, args{"release": with(found, release)}), changes,
				))).To(ContainSubstring(text))
				Expect(t.called()).To(BeEmpty())
			},
			Entry("a magnet", nil, args{
				"download_url": "magnet:?xt=urn:btih:c12fe1c06bba254a9dc9f519b335aa7c1367a88a",
			}, foreign),
			Entry("a link", nil, args{
				"download_url": "https://tracker.example/dl/1.torrent",
			}, foreign),
			Entry("a link holding a handle", nil, args{
				"download_url": "https://tracker.example/" + handle,
			}, foreign),
			Entry("no link", nil, args{"download_url": ""}, foreign),
			Entry("replacing files", args{"replace_existing": true}, nil,
				"Replacing files already in the library is done in Streamline's "+
					"web interface."),
			Entry("replacing files from inside the release", nil,
				args{"replace_existing": true}, "replace_existing"),
			Entry("a book's format on a movie", args{"format": "ebook"}, nil,
				"format is for kind book only"),
		)
	})

	DescribeTable("passes a refusal on in the API's own words",
		func(status int, code string) {
			message := "why, in " + code + "'s words: 1337x said no"
			t := newToolbox(entuser.RoleMember, map[string]any{
				"POST /movies/7/grab":   refused{status, code, message},
				"POST /movies/7/search": refused{status, code, message},
				"POST /books":           refused{status, code, message},
			})
			Expect(t.refusal("grab_release", args{
				"kind": "movie", "id": 7, "release": args{
					"title":        "Alien",
					"download_url": handle,
					"size":         1,
					"seeders":      1,
				},
			})).To(Equal(message))
			Expect(t.refusal("search_releases", args{"kind": "movie", "id": 7})).
				To(Equal(message))
			Expect(t.refusal("add_title", args{
				"kind": "book", "external_id": "9", "monitor": "both",
			})).To(Equal(message))
		},
		Entry(nil, 422, "grab_rejected"),
		Entry(nil, 502, "indexers_unavailable"),
		Entry(nil, 409, "library_offline"),
		Entry(nil, 422, "no_quality_profile"),
		Entry(nil, 503, "hardcover_not_configured"),
		Entry(nil, 429, "rate_limited"),
	)
})

var _ = Describe("Every tool", Label("unit", "mcp"), func() {
	// Arguments each tool takes, so that a tool added without any fails here.
	used := map[string]args{
		"search_library":  {"query": "alien"},
		"get_title":       {"kind": "movie", "id": 7},
		"recently_added":  {},
		"library_summary": {},
		"downloads":       {},
		"recent_activity": {},
		"my_requests":     {},
		"lookup":          {"kind": "series", "query": "alien"},
		"library_stats":   {"kind": "movies"},
		"request_title":   {"media_type": "movie", "title": "Alien", "media_id": 1},
		"add_title":       {"kind": "movie", "external_id": "1", "monitor": "none"},
		"set_monitoring":  {"kind": "series", "id": 7, "monitor": "all"},
		"search_releases": {"kind": "series", "id": 7},
		"grab_release": {"kind": "movie", "id": 7, "release": args{
			"title": "Alien", "download_url": handle, "size": 1, "seeders": 1,
		}},
	}

	It("reads and never writes when it is for everyone, and deletes nothing",
		func() {
			Expect(slices.Collect(maps.Keys(used))).To(HaveLen(len(tools)))
			for _, def := range tools {
				role := entuser.RoleMember
				if def.audience == requesters {
					role = entuser.RoleRequestOnly
				}
				t := newToolbox(role, nil)
				t.lenient = true
				Expect(used).To(HaveKey(def.name))
				a := t.callIn(context.Background(), def.name, used[def.name])
				Expect(a.Error).To(BeNil(), def.name)
				Expect(a.Result.IsError).To(BeFalse(),
					"%s: %v", def.name, a.Result.Content)

				Expect(t.calls).NotTo(BeEmpty(), def.name)
				for _, c := range t.calls {
					Expect(c.method).NotTo(Equal(http.MethodDelete), def.name)
					if def.audience == everyone {
						Expect(c.method).To(Equal(http.MethodGet), def.name)
					}
				}
			}
		})

	It("tells a client which tools write, and that none destroys", func() {
		hints := map[string]bool{}
		for _, role := range []entuser.Role{
			entuser.RoleMember, entuser.RoleRequestOnly,
		} {
			for _, t := range newToolbox(role, nil).list() {
				Expect(
					t.Annotations.DestructiveHint,
				).To(HaveValue(BeFalse()), t.Name)
				hints[t.Name] = t.Annotations.ReadOnlyHint
			}
		}
		Expect(hints).To(HaveLen(len(tools)))
		for _, def := range tools {
			Expect(hints).To(HaveKeyWithValue(def.name, def.audience == everyone))
		}
	})
})
