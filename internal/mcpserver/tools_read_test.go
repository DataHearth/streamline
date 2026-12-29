package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/server/restapi"
)

func day(s string) time.Time {
	GinkgoHelper()
	t, err := time.Parse(time.DateOnly, s)
	Expect(err).NotTo(HaveOccurred())
	return t
}

func emptyLibrary() map[string]any {
	return map[string]any{
		"GET /movies":        items[restapi.Movie](),
		"GET /series":        items[restapi.TVShow](),
		"GET /episodes":      items[restapi.EpisodeSearchHit](),
		"GET /music/artists": items[restapi.MusicArtist](),
		"GET /music/albums":  items[restapi.AlbumSearchHit](),
		"GET /music/tracks":  items[restapi.TrackSearchHit](),
		"GET /books":         items[restapi.ShelfItem](),
		"GET /people":        items[restapi.Person](),
	}
}

var libraryDown = refused{
	http.StatusConflict, "library_offline", "The series library is offline.",
}

var _ = Describe("Read tools", Label("unit", "mcp"), func() {
	Describe("search_library", func() {
		It("asks every list, and tells two films of one title apart", func() {
			answers := emptyLibrary()
			answers["GET /movies"] = items(
				restapi.Movie{Id: 1, Title: "Dune", Year: 1984, Status: "wanted"},
				restapi.Movie{Id: 2, Title: "Dune", Year: 2021, Status: "available"},
			)
			t := newToolbox(entuser.RoleMember, answers)

			out := ask[hitList](t, "search_library", args{"query": "dune"})
			Expect(out.Items).To(Equal([]hit{
				{Kind: "movie", ID: 1, Title: "Dune", Year: 1984, Status: "wanted"},
				{
					Kind:   "movie",
					ID:     2,
					Title:  "Dune",
					Year:   2021,
					Status: "available",
				},
			}))
			Expect(out.Failures).To(BeEmpty())
			Expect(t.called()).To(ConsistOf(
				"GET /movies", "GET /series", "GET /episodes",
				"GET /music/artists", "GET /music/albums", "GET /music/tracks",
				"GET /books", "GET /people",
			))
			for _, c := range t.calls {
				Expect(c.query.Get("query")).To(Equal("dune"), c.path)
				Expect(c.query.Get("limit")).To(Equal("10"), c.path)
			}
		})

		It("names an episode's show and number, a special's included", func() {
			answers := emptyLibrary()
			answers["GET /episodes"] = items(restapi.EpisodeSearchHit{
				Id: 40, Title: "Pilot", SeriesId: 4, SeriesTitle: "Lost",
				Season: 0, Episode: 1,
			})
			t := newToolbox(entuser.RoleMember, answers)
			out := ask[hitList](
				t, "search_library", args{"query": "pilot", "kind": "episode"},
			)
			Expect(out.Items).To(Equal([]hit{{
				Kind: "episode", ID: 40, Title: "Pilot", Series: "Lost",
				SeriesID: 4, Season: new(uint16(0)), Episode: new(uint16(1)),
			}}))
			Expect(t.called()).To(Equal([]string{"GET /episodes"}))
		})

		It("tells a book series from a book", func() {
			answers := emptyLibrary()
			answers["GET /books"] = items(
				restapi.ShelfItem{Type: "book", Id: 3, Title: "Sandman"},
				restapi.ShelfItem{Type: "series", Id: 3, Title: "Sandman"},
			)
			t := newToolbox(entuser.RoleMember, answers)
			out := ask[hitList](
				t, "search_library", args{"query": "sand", "kind": "book"},
			)
			Expect(out.Items).To(HaveExactElements(
				HaveField("Kind", "book"), HaveField("Kind", "book_series"),
			))
		})

		It("keeps what was found when one list fails, and names it", func() {
			answers := emptyLibrary()
			answers["GET /movies"] = items(restapi.Movie{Id: 1, Title: "Dune"})
			answers["GET /series"] = libraryDown
			t := newToolbox(entuser.RoleMember, answers)
			out := ask[hitList](t, "search_library", args{"query": "dune"})
			Expect(out.Items).To(ConsistOf(HaveField("Title", "Dune")))
			Expect(out.Failures).To(Equal([]failure{
				{Kind: "series", Error: "The series library is offline."},
			}))
		})

		It("fails when nothing could be read", func() {
			t := newToolbox(
				entuser.RoleMember, map[string]any{"GET /series": libraryDown},
			)
			Expect(t.refusal(
				"search_library", args{"query": "dune", "kind": "series"},
			)).To(Equal("The series library is offline."))
		})
	})

	DescribeTable("names the kinds there are for one there is not",
		func(tool string, in args, allowed ...string) {
			t := newToolbox(entuser.RoleMember, nil)
			text := t.refusal(tool, in)
			for _, kind := range allowed {
				Expect(text).To(ContainSubstring(kind))
			}
			Expect(t.called()).To(BeEmpty())
		},
		Entry("search_library", "search_library",
			args{"query": "x", "kind": "game"}, "movie", "person"),
		Entry("get_title", "get_title",
			args{"id": 1, "kind": "game"}, "movie", "book_series"),
		Entry("recently_added", "recently_added",
			args{"kind": "album"}, "movie", "series", "artist", "book"),
		Entry("lookup", "lookup",
			args{"query": "x", "kind": "track"}, "movie", "album"),
	)

	It("changes nothing through any of them, whatever the kind", func() {
		t := newToolbox(entuser.RoleAdmin, nil)
		t.lenient = true
		for _, def := range readers {
			Expect(def.audience).To(Equal(everyone), def.name)
			before := len(t.called())
			for _, in := range []args{
				{},
				{"query": "x"},
				{"query": "x", "kind": "movie"},
				{"query": "x", "kind": "series"},
				{"query": "x", "kind": "artist"},
				{"query": "x", "kind": "album"},
				{"query": "x", "kind": "book"},
				{"query": "x", "kind": "book_series"},
				{"id": 1, "kind": "movie"},
				{"id": 1, "kind": "series"},
				{"id": 1, "kind": "artist"},
				{"id": 1, "kind": "album"},
				{"id": 1, "kind": "book"},
				{"id": 1, "kind": "book_series"},
			} {
				t.callIn(context.Background(), def.name, in)
			}
			Expect(len(t.called())).To(BeNumerically(">", before), def.name)
		}
		Expect(t.called()).To(HaveEach(HavePrefix("GET ")))
	})

	Describe("get_title", func() {
		It("sums a film's files up, and gives no path", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"GET /movies/1": restapi.Movie{
					Id: 1, Title: "Alien", OriginalTitle: "Alien", Year: 1979,
					Status: "available", Monitored: true,
					Genres: &[]string{"Horror"},
					Crew: &[]restapi.CastMember{
						{Name: "Ridley Scott", Job: new("Director")},
						{Name: "Dan O'Bannon", Job: new("Writer")},
					},
					MediaFiles: &[]restapi.MediaFile{
						{
							Path: "/films/a.mkv", Size: 10,
							ParsedSource:     new("BluRay"),
							ParsedResolution: new("1080p"),
						},
						{
							Path:         "/films/b.mkv",
							Size:         5,
							ParsedSource: new("WEB-DL"),
							MediaInfo: &restapi.MediaInfo{
								Width:  3840,
								Height: 1600,
							},
						},
					},
				},
			})
			raw := ask[json.RawMessage](
				t, "get_title", args{"kind": "movie", "id": 1},
			)
			Expect(string(raw)).NotTo(ContainSubstring("/films"))
			var out title
			Expect(json.Unmarshal(raw, &out)).To(Succeed())
			Expect(out.Title).To(Equal("Alien"))
			Expect(out.OriginalTitle).To(BeEmpty())
			Expect(out.Genres).To(Equal([]string{"Horror"}))
			Expect(out.Directors).To(Equal([]string{"Ridley Scott"}))
			Expect(out.Files).To(Equal(&files{
				Count: 2, SizeBytes: 15,
				Sources:     []string{"BluRay", "WEB-DL"},
				Resolutions: []string{"1080p", "2160p"},
			}))
		})

		lost := restapi.TVShow{
			Id: 4, Title: "Lost", SeriesStatus: "ended",
			Seasons: &[]restapi.Season{
				{Number: 0, Episodes: &[]restapi.Episode{{
					Id: 39, Number: 1, HasFile: new(true), Path: new("/s.mkv"),
					Size: new(int64(1)),
				}}},
				{
					Number:    1,
					Total:     new(2),
					Available: new(2),
					Episodes: &[]restapi.Episode{
						{
							Id: 40, Number: 1, Title: new("Pilot (1)"),
							AirDate: new(day("2004-09-22")), Status: "available",
							HasFile: new(true), Path: new("/double.mkv"),
							Size: new(int64(8)), Quality: new("720p"),
							ParsedSource: new("HDTV"),
						},
						{
							Id: 41, Number: 2, Title: new("Pilot (2)"),
							Status: "available", HasFile: new(true),
							Path: new("/double.mkv"), Size: new(int64(8)),
						},
					},
				},
			},
		}

		It("lists a show's seasons, a double episode's file counted once", func() {
			t := newToolbox(
				entuser.RoleMember, map[string]any{"GET /series/4": lost},
			)
			out := ask[title](t, "get_title", args{"kind": "series", "id": 4})
			Expect(out.Files).To(Equal(&files{
				Count: 2, SizeBytes: 9, Qualities: []string{"720p"},
				Sources: []string{"HDTV"}, Resolutions: []string{"720p"},
			}))
			Expect(out.Seasons).To(HaveLen(2))
			Expect(out.Episodes).To(BeEmpty())
		})

		It("lists one season's episodes with their ids", func() {
			t := newToolbox(
				entuser.RoleMember, map[string]any{"GET /series/4": lost},
			)
			out := ask[title](
				t, "get_title", args{"kind": "series", "id": 4, "season": 1},
			)
			Expect(out.Seasons).To(HaveLen(1))
			Expect(out.Episodes).To(HaveLen(2))
			Expect(out.Episodes[0]).To(Equal(episode{
				ID: 40, Number: 1, Title: "Pilot (1)", AirDate: "2004-09-22",
				Status: "available", HasFile: true,
			}))

			Expect(t.refusal(
				"get_title", args{"kind": "series", "id": 4, "season": 9},
			)).To(Equal("Lost has no season 9"))
			Expect(t.refusal(
				"get_title", args{"kind": "movie", "id": 4, "season": 1},
			)).To(ContainSubstring("series only"))
		})

		It("puts what an artist has on disk first, and says what it left out",
			func() {
				albums := make([]restapi.MusicAlbum, 60)
				for i := range albums {
					albums[i] = restapi.MusicAlbum{
						Id: uint32(i + 1), Type: "single", Status: "skipped",
					}
				}
				albums[58].Type = "album"
				albums[59].TracksHave = 1
				albums[59].Quality = new(restapi.MusicTier("lossless"))
				t := newToolbox(entuser.RoleMember, map[string]any{
					"GET /music/artists/2": restapi.MusicArtistDetail{
						Id: 2, Name: "Nirvana", TracksHave: 1, Size: 30,
						Hydrating: true, Albums: albums,
					},
				})
				out := ask[title](t, "get_title", args{"kind": "artist", "id": 2})
				Expect(out.Albums).To(HaveLen(50))
				Expect(out.Albums[0].ID).To(Equal(uint32(60)))
				Expect(out.Albums[1].ID).To(Equal(uint32(59)))
				Expect(out.Omitted).To(Equal(10))
				Expect(out.StillFetching).To(BeTrue())
				Expect(out.Files).To(Equal(&files{
					Count: 1, SizeBytes: 30, Qualities: []string{"lossless"},
				}))
			})

		It("lists an album's tracks, a book's formats and a series' volumes",
			func() {
				t := newToolbox(entuser.RoleMember, map[string]any{
					"GET /music/albums/5": restapi.MusicAlbum{
						Id:          5,
						ReleaseDate: &openapi_types.Date{Time: day("1991-09-24")},
						Tracks: []restapi.MusicTrack{
							{Id: 50, Disc: 1, Number: 3},
						},
					},
					"GET /books/6": restapi.Book{
						Id: 6, Formats: []restapi.BookFormatSlot{{
							Format: "ebook", State: "available",
							File: &restapi.BookSlotFile{Container: "EPUB", Size: 2},
						}},
					},
					"GET /books/series/6": restapi.BookSeries{
						Id:      6,
						Volumes: []restapi.BookVolume{{Id: 61, Number: 1.5}},
					},
				})
				album := ask[title](t, "get_title", args{"kind": "album", "id": 5})
				Expect(album.Year).To(Equal(uint16(1991)))
				Expect(album.Tracks).To(Equal([]track{{ID: 50, Disc: 1, Number: 3}}))
				book := ask[title](t, "get_title", args{"kind": "book", "id": 6})
				Expect(book.Formats).To(Equal([]format{{
					Format: "ebook", State: "available", SizeBytes: 2,
					Container: "EPUB",
				}}))
				series := ask[title](
					t, "get_title", args{"kind": "book_series", "id": 6},
				)
				Expect(series.Volumes).To(Equal([]volume{{ID: 61, Number: 1.5}}))
			})

		It("cuts a long overview, on a whole character", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"GET /movies/1": restapi.Movie{
					Id: 1, Overview: new(strings.Repeat("é", 5000)),
				},
			})
			out := ask[title](t, "get_title", args{"kind": "movie", "id": 1})
			Expect(out.Overview).To(Equal(strings.Repeat("é", 600) + "…"))
		})
	})

	Describe("recently_added", func() {
		added := func() map[string]any {
			answers := emptyLibrary()
			answers["GET /movies"] = items(
				restapi.Movie{
					Id:      1,
					Title:   "Third",
					AddedAt: new(day("2026-12-03")),
				},
				restapi.Movie{
					Id:      2,
					Title:   "First",
					AddedAt: new(day("2026-12-01")),
				},
			)
			answers["GET /music/artists"] = items(restapi.MusicArtist{
				Id: 3, Name: "Fourth", AddedAt: day("2026-12-04"),
			})
			answers["GET /books"] = items(restapi.ShelfItem{
				Type: "series", Id: 4, Title: "Second", AddedAt: day("2026-12-02"),
			})
			return answers
		}

		It("merges the libraries newest first, with their dates", func() {
			t := newToolbox(entuser.RoleMember, added())
			out := ask[hitList](t, "recently_added", args{"limit": 3})
			Expect(out.Items).To(HaveExactElements(
				HaveField("Title", "Fourth"),
				HaveField("Title", "Third"),
				HaveField("Title", "Second"),
			))
			Expect(out.Items[0].AddedAt).To(HaveValue(Equal(day("2026-12-04"))))
			for _, c := range t.calls {
				sort := "recent"
				if c.path == "/books" {
					sort = "added"
				}
				Expect(c.query.Get("sort")).To(Equal(sort), c.path)
				Expect(c.query.Get("limit")).To(Equal("3"), c.path)
			}
		})

		It("keeps to one kind and to 50", func() {
			t := newToolbox(entuser.RoleMember, added())
			ask[hitList](t, "recently_added", args{"kind": "movie"})
			Expect(t.called()).To(Equal([]string{"GET /movies"}))
			Expect(t.last().query.Get("limit")).To(Equal("10"))
			Expect(t.refusal("recently_added", args{"limit": 51})).
				To(ContainSubstring("50"))
		})
	})

	It("passes the library summary on", func() {
		summary := restapi.LibrarySummary{
			Movies: restapi.MovieSummary{Total: 621, Available: 600},
		}
		t := newToolbox(
			entuser.RoleMember, map[string]any{"GET /library/summary": summary},
		)
		Expect(ask[restapi.LibrarySummary](t, "library_summary", nil)).
			To(Equal(summary))
	})

	It("titles a download by what it is for", func() {
		t := newToolbox(entuser.RoleMember, map[string]any{
			"GET /activity/queue": restapi.DownloadQueue{Items: []restapi.QueueEntry{
				{
					Title: "Alien.1979", Status: "downloading", Progress: 0.426,
					Size: 9, Eta: new(int64(60)),
					Movie: restapi.Movie{Id: 1, Title: "Alien"},
				},
				{
					Title: "Lost.S01", Status: "held",
					Episode: &restapi.EpisodeRef{
						SeriesId: new(uint32(4)), ShowTitle: "Lost", Season: 1,
						Episode: 1, Scope: new(restapi.EpisodeRefScopeSeason),
					},
					HoldReasons: &[]restapi.HoldReason{{Check: "duration"}},
				},
				{Album: &restapi.ActivityAlbumRef{
					Id: 5, Title: "Nevermind", ArtistName: "Nirvana",
				}},
			}},
		})
		out := ask[downloadList](t, "downloads", nil)
		Expect(out.Total).To(Equal(3))
		Expect(out.Items[0]).To(Equal(download{
			subject: subject{"movie", 1, "Alien"}, Release: "Alien.1979",
			Status: "downloading", Percent: 42, SizeBytes: 9, ETASeconds: 60,
		}))
		Expect(out.Items[1].subject).To(Equal(subject{"series", 4, "Lost S01"}))
		Expect(out.Items[1].FailedChecks).To(Equal([]string{"duration"}))
		Expect(out.Items[2].Title).To(Equal("Nirvana - Nevermind"))
	})

	It("lists the last events with what each was about", func() {
		t := newToolbox(entuser.RoleMember, map[string]any{
			"GET /activity": restapi.ActivityList{Events: []restapi.ActivityEvent{
				{
					Type: "grabbed", CreatedAt: day("2026-12-02"),
					Episode: &restapi.EpisodeRef{
						SeriesId: new(uint32(4)), ShowTitle: "Lost", Season: 1,
						Episode: 2,
					},
					Payload: &map[string]any{"release_title": "Lost.S01E02"},
				},
				{
					Type: "added", CreatedAt: day("2026-12-01"),
					BookSeries: &restapi.SeriesRef{Id: 6, Title: "Sandman"},
				},
			}},
		})
		out := ask[activityList](t, "recent_activity", args{"limit": 2})
		Expect(out.Items).To(Equal([]activityEvent{
			{
				Type: "grabbed", At: day("2026-12-02"),
				subject: subject{"series", 4, "Lost S01E02"},
				Release: "Lost.S01E02",
			},
			{
				Type: "added", At: day("2026-12-01"),
				subject: subject{"book_series", 6, "Sandman"},
			},
		}))
		Expect(t.last().query.Get("limit")).To(Equal("2"))
	})

	It("says why a download failed, was held or could not be imported", func() {
		movie := &restapi.Movie{Id: 1, Title: "Alien"}
		t := newToolbox(entuser.RoleMember, map[string]any{
			"GET /activity": restapi.ActivityList{Events: []restapi.ActivityEvent{
				{
					Type: "download_failed", Movie: movie,
					Payload: &map[string]any{"reason": "no space left"},
				},
				{
					Type: "import_held_for_review", Movie: movie,
					Payload: &map[string]any{
						"held_checks": []string{"duration", "resolution"},
						"held_count":  2,
					},
				},
				{
					Type: "import_failed", Movie: movie,
					Payload: &map[string]any{"error": "file is gone"},
				},
				{
					Type: "added", Movie: movie, Payload: &map[string]any{},
				},
			}},
		})
		events := ask[activityList](t, "recent_activity", nil).Items
		got := make([]string, len(events))
		for i, e := range events {
			got[i] = e.Error
		}
		Expect(got).To(Equal([]string{
			"no space left", "held by checks: duration, resolution",
			"file is gone", "",
		}))
	})

	Describe("my_requests", func() {
		filed := func() []restapi.Request {
			rows := make([]restapi.Request, 240)
			for i := range rows {
				rows[i] = restapi.Request{
					Id: uint32(i + 1), Title: fmt.Sprint(i),
					MediaType: "movie", Status: "pending",
					Requester: restapi.RequestUser{Id: 99, Email: "b@example.com"},
				}
				if i%4 == 0 {
					rows[i].Requester = restapi.RequestUser{
						Id: callerID, Email: "a@example.com",
					}
				}
			}
			rows[236].Status, rows[236].MediaType = "available", "album"
			return rows
		}

		for _, role := range []entuser.Role{
			entuser.RoleMember, entuser.RoleAdmin,
		} {
			It("counts only the caller's own for "+string(role), func() {
				t := newToolbox(
					role, map[string]any{"GET /requests": paged(filed())},
				)
				out := ask[requestList](t, "my_requests", nil)
				Expect(out.Total).To(Equal(60))
				Expect(out.ByStatus).
					To(Equal(map[string]int{"pending": 59, "available": 1}))
				Expect(out.ByMediaType).
					To(Equal(map[string]int{"movie": 59, "album": 1}))
				Expect(out.Items).To(HaveLen(50))
				Expect(out.Items[1].ID).To(Equal(uint32(5)))
				Expect(t.called()).To(HaveLen(3))
			})
		}

		It("asks for one status", func() {
			t := newToolbox(entuser.RoleRequestOnly, map[string]any{
				"GET /requests": paged([]restapi.Request{}),
			})
			out := ask[requestList](t, "my_requests", args{"status": "denied"})
			Expect(out.Total).To(BeZero())
			Expect(t.last().query.Get("status")).To(Equal("denied"))
		})
	})

	Describe("lookup", func() {
		catalogs := map[string]any{
			"GET /search/movie": []restapi.TMDBMovieResult{{
				TmdbId: 348, Title: "Alien", OriginalTitle: "Alien", Year: 1979,
				AlreadyAdded: new(true),
			}},
			"GET /series/lookup": restapi.SeriesLookupResultList{
				Items: []restapi.SeriesLookupResult{{TvdbId: 73739, Title: "Lost"}},
			},
			"GET /music/search": restapi.MusicArtistSearchResultList{
				Items: []restapi.MusicArtistSearchResult{{
					Mbid: "a-mbid", Name: "Nirvana", AlreadyAdded: true,
					LibraryId:      new(uint32(2)),
					Disambiguation: new("60s band from the UK"),
				}},
			},
			"GET /music/search/releases": restapi.MusicReleaseSearchResultList{
				Items: []restapi.MusicReleaseSearchResult{{
					Mbid: "rg-mbid", Title: "Nevermind", Artist: "Nirvana",
					ArtistMbid: "a-mbid",
				}},
			},
			"GET /books/search": restapi.BookLookupList{
				Items: []restapi.BookLookupHit{{HardcoverId: 12, Title: "Dune"}},
			},
		}

		DescribeTable("gives the id adding takes, and whether it is there",
			func(kind string, want lookupHit, called string) {
				t := newToolbox(entuser.RoleRequestOnly, catalogs)
				out := ask[lookupList](
					t, "lookup", args{"kind": kind, "query": "some title"},
				)
				Expect(out.Items).To(Equal([]lookupHit{want}))
				Expect(t.called()).To(Equal([]string{called}))
			},
			Entry("a movie", "movie", lookupHit{
				ExternalID: "348", Title: "Alien", Year: 1979, InLibrary: true,
			}, "GET /search/movie"),
			Entry("a series", "series", lookupHit{
				ExternalID: "73739", Title: "Lost",
			}, "GET /series/lookup"),
			Entry("an artist", "artist", lookupHit{
				ExternalID: "a-mbid", Title: "Nirvana", InLibrary: true,
				LibraryID: 2, Disambiguation: "60s band from the UK",
			}, "GET /music/search"),
			Entry("an album", "album", lookupHit{
				ExternalID: "rg-mbid", Title: "Nevermind", Artist: "Nirvana",
				ArtistMBID: "a-mbid",
			}, "GET /music/search/releases"),
			Entry("a book", "book", lookupHit{
				ExternalID: "12", Title: "Dune",
			}, "GET /books/search"),
			Entry("a book series", "book_series", lookupHit{
				ExternalID: "12", Title: "Dune",
			}, "GET /books/search"),
		)

		It("asks Hardcover for the one kind wanted", func() {
			t := newToolbox(entuser.RoleMember, catalogs)
			ask[lookupList](t, "lookup", args{"kind": "book", "query": "dune"})
			Expect(t.last().query.Get("type")).To(Equal("book"))
			ask[lookupList](
				t, "lookup", args{"kind": "book_series", "query": "dune"},
			)
			Expect(t.last().query.Get("type")).To(Equal("series"))
		})

		It("passes a provider's refusal on, unaltered", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"GET /books/search": refused{
					http.StatusServiceUnavailable, "hardcover_not_configured",
					"No Hardcover API key is configured.",
				},
			})
			Expect(t.refusal("lookup", args{"kind": "book", "query": "dune"})).
				To(Equal("No Hardcover API key is configured."))
		})
	})
})
