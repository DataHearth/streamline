package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	openapi_types "github.com/oapi-codegen/runtime/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/server/restapi"
)

// filmShelf serves films as the API does: the list with a rollup of the files,
// the detail with the files and the genres.
func filmShelf(films ...restapi.Movie) map[string]any {
	answers := map[string]any{}
	rows := make([]restapi.Movie, len(films))
	for i, m := range films {
		answers[fmt.Sprintf("GET /movies/%d", m.Id)] = m
		rows[i] = m
		rows[i].MediaFiles, rows[i].Genres = nil, nil
		if m.MediaFiles == nil {
			continue
		}
		sum := restapi.MovieFileSummary{}
		for _, f := range *m.MediaFiles {
			sum.FileCount++
			sum.SizeBytes += f.Size
		}
		sum.Resolution = (*m.MediaFiles)[0].ParsedResolution
		rows[i].FileSummary = &sum
	}
	answers["GET /movies"] = paged(rows)
	return answers
}

func film(id uint32, files ...restapi.MediaFile) restapi.Movie {
	m := restapi.Movie{
		Id: id, Year: 2000, Status: "wanted", Monitored: true,
		Genres: &[]string{"Drama"},
	}
	if len(files) > 0 {
		m.Status, m.MediaFiles = "available", &files
	}
	return m
}

func file(source, resolution string, size int64) restapi.MediaFile {
	f := restapi.MediaFile{Size: size}
	if source != "" {
		f.ParsedSource = &source
	}
	if resolution != "" {
		f.ParsedResolution = &resolution
	}
	return f
}

var _ = Describe("library_stats", Label("unit", "mcp"), func() {
	survey := func(t *toolbox, in args) stats {
		GinkgoHelper()
		return ask[stats](t, "library_stats", in)
	}

	Describe("movies", func() {
		It("counts a film with no source as unknown, and never drops it", func() {
			t := newToolbox(entuser.RoleMember, filmShelf(
				film(1, file("BluRay", "1080p", 10)),
				film(2, file("WEB-DL", "1080p", 5)),
				film(3, file("", "1080p", 1)),
			))
			Expect(survey(t, args{
				"kind": "movies", "group_by": []string{"source"},
			})).To(Equal(stats{
				Unit: "movie", TotalCount: 3, TotalSizeBytes: 16,
				Groups: []statsGroup{
					{Key: []string{"BluRay"}, Count: 1, SizeBytes: 10},
					{Key: []string{"WEB-DL"}, Count: 1, SizeBytes: 5},
					{Key: []string{"unknown"}, Count: 1, SizeBytes: 1},
				},
			}))
		})

		It("tells a film with no file from one whose source is unknown", func() {
			t := newToolbox(entuser.RoleMember, filmShelf(
				film(1, file("", "", 1)), film(2), film(3),
			))
			out := survey(t, args{
				"kind": "movies", "group_by": []string{"source", "resolution"},
			})
			Expect(out.Groups).To(Equal([]statsGroup{
				{Key: []string{"no file", "no file"}, Count: 2},
				{Key: []string{"unknown", "unknown"}, Count: 1, SizeBytes: 1},
			}))
			Expect(t.called()).To(ConsistOf("GET /movies", "GET /movies/1"))
		})

		It("reads the resolution off the probe when the name gave none", func() {
			probed := file("BluRay", "", 1)
			probed.MediaInfo = &restapi.MediaInfo{Width: 1920, Height: 800}
			t := newToolbox(entuser.RoleMember, filmShelf(film(1, probed)))
			out := survey(t, args{
				"kind": "movies", "group_by": []string{"resolution"},
			})
			Expect(out.Groups).To(Equal([]statsGroup{
				{Key: []string{"1080p"}, Count: 1, SizeBytes: 1},
			}))
		})

		DescribeTable("names a probed size",
			func(width, height int, want string) {
				Expect(probedResolution(&restapi.MediaInfo{
					Width: width, Height: height,
				})).To(Equal(want))
			},
			Entry("scope 4K", 3840, 1600, "2160p"),
			Entry("4:3 4K", 2880, 2160, "2160p"),
			Entry("scope HD", 1920, 800, "1080p"),
			Entry("4:3 HD", 1440, 1080, "1080p"),
			Entry("scope 720p", 1280, 536, "720p"),
			Entry("4:3 720p", 960, 720, "720p"),
			Entry("a DVD", 720, 576, "sd"),
			Entry("nothing measured", 0, 0, ""),
		)

		It("groups only what the filter keeps, however the source is spelled",
			func() {
				t := newToolbox(entuser.RoleMember, filmShelf(
					film(1, file("BluRay", "1080p", 10)),
					film(2, file("BluRay", "2160p", 40)),
					film(3, file("WEB-DL", "2160p", 20)),
				))
				Expect(survey(t, args{
					"kind": "movies", "group_by": []string{"resolution"},
					"filter": args{"source": "Blu-ray"},
				})).To(Equal(stats{
					Unit: "movie", TotalCount: 2, TotalSizeBytes: 50,
					Groups: []statsGroup{
						{Key: []string{"1080p"}, Count: 1, SizeBytes: 10},
						{Key: []string{"2160p"}, Count: 1, SizeBytes: 40},
					},
				}))
			})

		It("counts a film once, by its largest file, at its full size", func() {
			t := newToolbox(entuser.RoleMember, filmShelf(film(
				1, file("WEB-DL", "720p", 3), file("BluRay", "1080p", 9),
			)))
			out := survey(t, args{
				"kind": "movies", "group_by": []string{"source"},
			})
			Expect(out.Groups).To(Equal([]statsGroup{
				{Key: []string{"BluRay"}, Count: 1, SizeBytes: 12},
			}))
		})

		It("counts a film under each of its genres, with a file or without",
			func() {
				both, one := film(1, file("BluRay", "1080p", 9)), film(2)
				both.Genres = &[]string{"Horror", "Science Fiction"}
				one.Genres = &[]string{"Horror"}
				t := newToolbox(entuser.RoleMember, filmShelf(both, one))
				Expect(survey(t, args{
					"kind": "movies", "group_by": []string{"genre"},
				})).To(Equal(stats{
					Unit: "movie", TotalCount: 2, TotalSizeBytes: 9,
					Groups: []statsGroup{
						{Key: []string{"Horror"}, Count: 2, SizeBytes: 9},
						{Key: []string{"Science Fiction"}, Count: 1, SizeBytes: 9},
					},
				}))
			})

		It("walks every page, and reads no detail it does not need", func() {
			films := make([]restapi.Movie, 250)
			for i := range films {
				films[i] = film(uint32(i+1), file("BluRay", "1080p", 2))
				films[i].Monitored = i%2 == 0
				films[i].Year = 2001 + uint16(i%2)
			}
			t := newToolbox(entuser.RoleMember, filmShelf(films...))
			out := survey(t, args{
				"kind": "movies", "group_by": []string{"monitored", "year"},
				"filter": args{"status": "available"},
			})
			Expect(out).To(Equal(stats{
				Unit: "movie", TotalCount: 250, TotalSizeBytes: 500,
				Groups: []statsGroup{
					{Key: []string{"monitored", "2001"}, Count: 125, SizeBytes: 250},
					{
						Key:   []string{"unmonitored", "2002"},
						Count: 125, SizeBytes: 250,
					},
				},
			}))
			Expect(t.called()).To(Equal(
				slices.Repeat([]string{"GET /movies"}, 3),
			))

			out = survey(t, args{
				"kind":   "movies",
				"filter": args{"monitored": false, "source": "BluRay"},
			})
			Expect(out.TotalCount).To(Equal(125))
			Expect(out.Groups).To(BeEmpty())
			Expect(t.called()).To(HaveLen(3 + 3 + 125))
		})

		It("leaves out a film deleted under it, and fails on any other error",
			func() {
				answers := filmShelf(
					film(1, file("BluRay", "1080p", 1)),
					film(2, file("BluRay", "1080p", 1)),
				)
				answers["GET /movies/1"] = refused{
					http.StatusNotFound, "", "movie not found",
				}
				t := newToolbox(entuser.RoleMember, answers)
				in := args{"kind": "movies", "group_by": []string{"source"}}
				Expect(survey(t, in).TotalCount).To(Equal(1))

				answers["GET /movies/1"] = refused{
					http.StatusInternalServerError, "", "internal error",
				}
				Expect(t.refusal("library_stats", in)).To(Equal("internal error"))
			})

		It("stops asking once the client has hung up", func() {
			ctx, hangUp := context.WithCancel(context.Background())
			DeferCleanup(hangUp)
			films := make([]restapi.Movie, 250)
			serve := paged(films)
			t := newToolbox(entuser.RoleMember, map[string]any{
				"GET /movies": answer(func(r *http.Request, body []byte) any {
					hangUp()
					return serve(r, body)
				}),
			})
			d := Dispatcher{Root: t.fakeAPI}
			_, err := libraryStats(
				ctx, d, Caller{User: &ownerFixture}, statsInput{Kind: "movies"},
			)
			Expect(err).To(MatchError(context.Canceled))
			Expect(t.called()).To(HaveLen(1))
		})

		It("stops reading details once the client has hung up", func() {
			ctx, hangUp := context.WithCancel(context.Background())
			DeferCleanup(hangUp)
			films := make([]restapi.Movie, 90)
			for i := range films {
				films[i] = film(uint32(i+1), file("BluRay", "1080p", 2))
			}
			answers := filmShelf(films...)
			for i := range films {
				answers[fmt.Sprintf("GET /movies/%d", i+1)] = answer(
					func(*http.Request, []byte) any {
						hangUp()
						return films[i]
					},
				)
			}
			t := newToolbox(entuser.RoleMember, answers)
			_, err := libraryStats(
				ctx, Dispatcher{Root: t.fakeAPI}, Caller{User: &ownerFixture},
				statsInput{Kind: "movies", GroupBy: []string{"source"}},
			)
			Expect(err).To(MatchError(context.Canceled))
			Expect(len(t.called())).To(BeNumerically("<=", 1+parallelCalls))
		})

		It("keeps the largest groups when there are too many", func() {
			films := make([]restapi.Movie, 400)
			for i := range films {
				films[i] = film(uint32(i + 1))
				films[i].Year = uint16(1700 + min(i, 300))
			}
			t := newToolbox(entuser.RoleMember, filmShelf(films...))
			out := survey(t, args{
				"kind": "movies", "group_by": []string{"year"},
			})
			Expect(out.Groups).To(HaveLen(groupCap))
			Expect(out.Groups[0]).
				To(Equal(statsGroup{Key: []string{"2000"}, Count: 100}))
			Expect(out.GroupsOmitted).To(Equal(301 - groupCap))
			Expect(out.TotalCount).To(Equal(400))
		})
	})

	Describe("series", func() {
		shows := func() map[string]any {
			lost := restapi.TVShow{
				Id: 4, Year: 2004, SeriesStatus: "ended", Monitored: true,
				Network: new("ABC"), Genres: &[]string{"Drama", "Mystery"},
				HaveEpisodes: new(uint32(2)),
				LastAdded:    &restapi.SeriesAddition{},
			}
			full := lost
			full.Seasons = &[]restapi.Season{
				{Number: 1, Episodes: &[]restapi.Episode{
					{
						HasFile: new(true), Path: new("/a.mkv"), Size: new(int64(4)),
						ParsedSource: new("BluRay"), Quality: new("1080p"),
					},
					{
						HasFile: new(true), Path: new("/b.mkv"), Size: new(int64(2)),
						ParsedSource: new("WEB-DL"),
						MediaInfo:    &restapi.MediaInfo{Width: 1280, Height: 720},
					},
					{HasFile: new(false)},
				}},
			}
			return map[string]any{
				"GET /series": items(lost, restapi.TVShow{
					Id: 5, Year: 2026, SeriesStatus: "continuing",
				}),
				"GET /series/4": full,
			}
		}

		It("counts shows, and reads only those that hold files", func() {
			t := newToolbox(entuser.RoleMember, shows())
			Expect(survey(t, args{
				"kind": "series", "group_by": []string{"network", "status"},
			})).To(Equal(stats{
				Unit: "series", TotalCount: 2, TotalSizeBytes: 6,
				Groups: []statsGroup{
					{Key: []string{"ABC", "ended"}, Count: 1, SizeBytes: 6},
					{Key: []string{"unknown", "continuing"}, Count: 1},
				},
			}))
			Expect(t.called()).To(ConsistOf("GET /series", "GET /series/4"))
		})

		It("counts episode files by what a file is", func() {
			t := newToolbox(entuser.RoleMember, shows())
			Expect(survey(t, args{
				"kind": "series", "group_by": []string{"resolution"},
			})).To(Equal(stats{
				Unit: "episode file", TotalCount: 2, TotalSizeBytes: 6,
				Groups: []statsGroup{
					{Key: []string{"1080p"}, Count: 1, SizeBytes: 4},
					{Key: []string{"720p"}, Count: 1, SizeBytes: 2},
				},
			}))
			Expect(survey(t, args{
				"kind": "series", "filter": args{"source": "bluray"},
			})).To(Equal(stats{
				Unit: "episode file", TotalCount: 1, TotalSizeBytes: 4,
			}))
		})
	})

	Describe("music", func() {
		It("counts an album once, under its owner's genre", func() {
			shared := restapi.MusicAlbumSummary{
				Id: 50, ArtistId: 2, Type: "album", Status: "available",
				ReleaseDate: &openapi_types.Date{Time: day("1991-09-24")},
				TracksHave:  12,
			}
			detail := restapi.MusicAlbum{
				Id: 50, ArtistId: 2, Type: "album", Status: "available",
				ReleaseDate: shared.ReleaseDate, TracksHave: 12,
				Size: new(int64(300)), Quality: new(restapi.MusicTierLossless),
			}
			t := newToolbox(entuser.RoleMember, map[string]any{
				"GET /music/artists": items(
					restapi.MusicArtist{
						Id: 2, Genre: new("Grunge"), TracksHave: 12,
						Albums: []restapi.MusicAlbumSummary{shared},
					},
					restapi.MusicArtist{
						Id: 3, Genre: new("Pop"),
						Albums: []restapi.MusicAlbumSummary{shared, {
							Id: 51, ArtistId: 3, Type: "single", Status: "wanted",
						}},
					},
				),
				"GET /music/artists/2": restapi.MusicArtistDetail{
					Id: 2, Genre: new("Grunge"),
					Albums: []restapi.MusicAlbum{detail},
				},
			})
			Expect(survey(t, args{
				"kind": "music", "group_by": []string{"genre", "quality_tier"},
			})).To(Equal(stats{
				Unit: "album", TotalCount: 2, TotalSizeBytes: 300,
				Groups: []statsGroup{
					{Key: []string{"Grunge", "lossless"}, Count: 1, SizeBytes: 300},
					{Key: []string{"Pop", "no file"}, Count: 1},
				},
			}))
			Expect(survey(t, args{
				"kind": "music", "group_by": []string{"year"},
				"filter": args{"type": "single"},
			}).Groups).To(Equal([]statsGroup{
				{Key: []string{"unknown"}, Count: 1},
			}))
		})
	})

	Describe("books", func() {
		slots := func(ebook, audiobook string, size int64) []restapi.BookFormatSlot {
			out := []restapi.BookFormatSlot{
				{Format: "ebook", State: restapi.BookFormatState(ebook)},
				{Format: "audiobook", State: restapi.BookFormatState(audiobook)},
			}
			for i := range out {
				if out[i].State == "available" {
					out[i].File = &restapi.BookSlotFile{Size: size}
				}
			}
			return out
		}

		It("counts each volume of a series as a book", func() {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"GET /books": items(
					restapi.ShelfItem{
						Type: "book", Id: 1, Kind: "novel", Year: new(uint16(1965)),
						Formats: &[]restapi.BookShelfFormat{
							{Format: "ebook", State: "available"},
							{Format: "audiobook", State: "available"},
						},
					},
					restapi.ShelfItem{
						Type: "book", Id: 2, Kind: "novel", Status: "available",
						Formats: &[]restapi.BookShelfFormat{
							{Format: "ebook", State: "unmonitored"},
							{Format: "audiobook", State: "unmonitored"},
						},
					},
					restapi.ShelfItem{Type: "series", Id: 1, Kind: "manga"},
				),
				"GET /books/1": restapi.Book{
					Id: 1, Formats: slots("available", "available", 5),
				},
				"GET /books/2": restapi.Book{
					Id: 2, Status: "available",
					Formats: slots("unmonitored", "unmonitored", 0),
				},
				"GET /books/series/1": restapi.BookSeries{
					Id: 1, Kind: "manga", Volumes: []restapi.BookVolume{
						{Id: 11, Status: "available"},
						{Id: 12, Status: "wanted"},
						{Id: 13, Status: "upcoming"},
					},
				},
				"GET /books/11": restapi.Book{
					Id: 11, Formats: slots("available", "unmonitored", 7),
				},
				"GET /books/12": restapi.Book{
					Id: 12, Formats: slots("wanted", "unmonitored", 0),
				},
			})
			Expect(survey(t, args{
				"kind": "books", "group_by": []string{"kind", "status"},
			})).To(Equal(stats{
				Unit: "book", TotalCount: 5, TotalSizeBytes: 17,
				Groups: []statsGroup{
					{Key: []string{"manga", "available"}, Count: 1, SizeBytes: 7},
					{Key: []string{"manga", "upcoming"}, Count: 1},
					{Key: []string{"manga", "wanted"}, Count: 1},
					{Key: []string{"novel", "available"}, Count: 1, SizeBytes: 10},
					{Key: []string{"novel", "unmonitored"}, Count: 1},
				},
			}))
			Expect(survey(t, args{
				"kind": "books", "group_by": []string{"format"},
			}).Groups).To(Equal([]statsGroup{
				{Key: []string{"no file"}, Count: 3},
				{Key: []string{"ebook"}, Count: 2, SizeBytes: 17},
				{Key: []string{"audiobook"}, Count: 1, SizeBytes: 10},
			}))
		})

		shelved := func(status, ebook string, file *restapi.BookSlotFile) stats {
			GinkgoHelper()
			t := newToolbox(entuser.RoleMember, map[string]any{
				"GET /books": items(restapi.ShelfItem{
					Type: "book", Id: 1, Status: restapi.BookItemStatus(status),
					Formats: &[]restapi.BookShelfFormat{
						{Format: "ebook", State: restapi.BookFormatState(ebook)},
						{Format: "audiobook", State: "unmonitored"},
					},
				}),
				"GET /books/1": restapi.Book{
					Id: 1, Status: restapi.BookItemStatus(status),
					Formats: []restapi.BookFormatSlot{
						{
							Format: "ebook", File: file,
							State: restapi.BookFormatState(ebook),
						},
						{Format: "audiobook", State: "unmonitored"},
					},
				},
			})
			return survey(t, args{
				"kind": "books", "group_by": []string{"status", "format"},
			})
		}

		DescribeTable("counts the file a book keeps until its new edition comes",
			func(status, state string) {
				Expect(shelved(
					status, state, &restapi.BookSlotFile{Size: 5},
				).Groups).To(Equal([]statsGroup{
					{Key: []string{state, "ebook"}, Count: 1, SizeBytes: 5},
				}))
			},
			Entry("a monitored one", "wanted", "wanted"),
			Entry("one no longer monitored", "available", "unmonitored"),
		)

		It("tells a book not out yet from one it is looking for", func() {
			Expect(shelved("available", "wanted", nil).Groups).
				To(Equal([]statsGroup{
					{Key: []string{"upcoming", "no file"}, Count: 1},
				}))
			Expect(shelved("wanted", "wanted", nil).Groups).
				To(Equal([]statsGroup{
					{Key: []string{"wanted", "no file"}, Count: 1},
				}))
		})
	})

	// A title added between two pages lands at the end of a list read oldest
	// first; in any other order it moves the rest to a page already read.
	DescribeTable("reads a library oldest first, on every page",
		func(kind, path, sort string, rows answer) {
			t := newToolbox(entuser.RoleMember, map[string]any{
				"GET " + path: rows, "GET /books/1": restapi.Book{},
			})
			Expect(survey(t, args{"kind": kind}).TotalCount).To(Equal(150))
			pages := slices.DeleteFunc(t.calls, func(c fakeCall) bool {
				return c.path != path
			})
			Expect(pages).To(HaveLen(2))
			for _, c := range pages {
				Expect(c.query).To(HaveKeyWithValue("sort", []string{sort}))
				Expect(c.query).To(HaveKeyWithValue("order", []string{"asc"}))
			}
		},
		Entry("movies", "movies", "/movies", "recent",
			paged(make([]restapi.Movie, 150))),
		Entry("series", "series", "/series", "recent",
			paged(make([]restapi.TVShow, 150))),
		Entry("music", "music", "/music/artists", "recent",
			paged(slices.Repeat([]restapi.MusicArtist{{
				Id: 1, Albums: []restapi.MusicAlbumSummary{{ArtistId: 1}},
			}}, 150))),
		Entry("books", "books", "/books", "added",
			paged(slices.Repeat([]restapi.ShelfItem{{
				Type: "book", Id: 1,
			}}, 150))),
	)

	DescribeTable("says what a library can be counted by",
		func(in args, want string) {
			t := newToolbox(entuser.RoleMember, nil)
			Expect(t.refusal("library_stats", in)).To(ContainSubstring(want))
			Expect(t.called()).To(BeEmpty())
		},
		Entry("a dimension it lacks",
			args{"kind": "books", "group_by": []string{"network"}},
			"books have no network: use status, kind, year or format"),
		Entry("a filter it lacks",
			args{"kind": "movies", "filter": args{"network": "HBO"}},
			"movies have no network"),
		Entry("a value it lacks",
			args{"kind": "series", "filter": args{"status": "available"}},
			"status of series is continuing or ended"),
		Entry("an unknown dimension",
			args{"kind": "movies", "group_by": []string{"title"}}, "genre"),
		Entry("three dimensions",
			args{
				"kind": "movies", "group_by": []string{"year", "genre", "source"},
			}, "maxItems"),
		Entry("an unknown library", args{"kind": "games"}, "movies"),
	)
})
