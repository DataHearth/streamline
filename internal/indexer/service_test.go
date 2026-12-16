package indexer

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("Service", Label("unit", "indexers"), func() {
	var (
		ctx context.Context
		svc Manager
	)

	BeforeEach(func() {
		ctx = context.Background()
		svc = New(nil)
	})

	Describe("SearchMovie", func() {
		When("no indexers are enabled", func() {
			It(
				"returns an empty result slice without contacting any indexer",
				func() {
					configtest.Setup()
					results, err := svc.SearchMovie(
						ctx,
						[]string{"Interstellar"},
						nil,
						157336,
						"",
					)
					Expect(err).NotTo(HaveOccurred())
					Expect(results).To(BeEmpty())
				},
			)
		})

		When("the titles slice is empty after dedup", func() {
			It("returns nil without contacting any indexer", func() {
				configtest.Setup()
				results, err := svc.SearchMovie(ctx, []string{"", ""},
					nil, 0, "")
				Expect(err).NotTo(HaveOccurred())
				Expect(results).To(BeNil())
			})
		})
	})

	Describe("SearchAlbum", func() {
		It("returns an empty slice when no indexer is enabled", func() {
			configtest.Setup()
			results, err := svc.SearchAlbum(ctx, "Nirvana", "Nevermind", 1991)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(BeEmpty())
		})

		It("returns nil when artist and album are both empty", func() {
			configtest.Setup()
			results, err := svc.SearchAlbum(ctx, "", "", 1991)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(BeNil())
		})
	})

	Describe("SearchArtist", func() {
		It("returns an empty slice when no indexer is enabled", func() {
			configtest.Setup()
			results, err := svc.SearchArtist(ctx, "Nirvana")
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(BeEmpty())
		})

		It("returns nil for a blank name", func() {
			configtest.Setup()
			results, err := svc.SearchArtist(ctx, "  ")
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(BeNil())
		})
	})

	Describe("SearchBook", func() {
		It("returns an empty slice when no indexer is enabled", func() {
			configtest.Setup()
			results, err := svc.SearchBook(
				ctx, "Brandon Sanderson", "Elantris", 2005, mediafile.BookKindEbook)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(BeEmpty())
		})

		It("returns nil when author and title are both empty", func() {
			configtest.Setup()
			results, err := svc.SearchBook(
				ctx,
				"",
				"",
				2005,
				mediafile.BookKindEbook,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(BeNil())
		})

		It("rejects an unknown kind without contacting any indexer", func() {
			rec := recordingIndexer()
			_, err := svc.SearchBook(
				ctx,
				"Brandon Sanderson",
				"Elantris",
				2005,
				mediafile.BookKind("comic"),
			)
			Expect(err).To(MatchError(ContainSubstring("unknown book kind")))
			Expect(rec.queries()).To(BeEmpty())
		})
	})

	Describe("SearchSeason", func() {
		When("no indexers are enabled", func() {
			It(
				"returns an empty result slice without contacting any indexer",
				func() {
					configtest.Setup()
					results, err := svc.SearchSeason(
						ctx,
						[]string{"The Black Sea"},
						nil,
						12345,
						"",
						3,
					)
					Expect(err).NotTo(HaveOccurred())
					Expect(results).To(BeEmpty())
				},
			)
		})

		When("the titles slice is empty after dedup", func() {
			It("returns nil without contacting any indexer", func() {
				configtest.Setup()
				results, err := svc.SearchSeason(ctx, []string{"", ""},
					nil, 0, "", 0)
				Expect(err).NotTo(HaveOccurred())
				Expect(results).To(BeNil())
			})
		})
	})

	Describe("SearchEpisode", func() {
		When("no indexers are enabled", func() {
			It(
				"returns an empty result slice without contacting any indexer",
				func() {
					configtest.Setup()
					results, hidden, err := svc.SearchEpisode(
						ctx,
						[]string{"The Black Sea"},
						nil,
						12345,
						"",
						3,
						5,
						library.SpecialSet{},
					)
					Expect(err).NotTo(HaveOccurred())
					Expect(results).To(BeEmpty())
					Expect(hidden).To(BeZero())
				},
			)
		})

		When("the titles slice is empty after dedup", func() {
			It("returns nil without contacting any indexer", func() {
				configtest.Setup()
				results, hidden, err := svc.SearchEpisode(
					ctx,
					[]string{"", ""},
					nil,
					0,
					"",
					0,
					0,
					library.SpecialSet{},
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(results).To(BeNil())
				Expect(hidden).To(BeZero())
			})
		})
	})

	Describe("dedupTitles", func() {
		It("strips empty entries and collapses duplicates first-seen order", func() {
			Expect(dedupTitles(nil)).To(BeNil())
			Expect(dedupTitles([]string{})).To(BeNil())
			Expect(dedupTitles([]string{""})).To(BeEmpty())
			Expect(
				dedupTitles([]string{"Fight Club", "Fight Club"}),
			).To(Equal([]string{"Fight Club"}))
			Expect(
				dedupTitles([]string{"", "Astérix", ""}),
			).To(Equal([]string{"Astérix"}))
			Expect(
				dedupTitles([]string{"Fight Club", "Astérix", "Fight Club"}),
			).To(Equal([]string{"Fight Club", "Astérix"}))
		})
	})

	Describe("dedupResults", func() {
		rel := func(idx, dl string) SearchResult {
			return SearchResult{
				Title:    "Slime.S04E07.1080p-GRP",
				Indexer:  idx,
				Download: dl,
				Size:     1_400_000_000,
			}
		}

		It("collapses one release answered under two proxy links", func() {
			out := dedupResults([]SearchResult{
				rel("C411", "http://p/1?q=local"),
				rel("C411", "http://p/1?q=original"),
			})
			Expect(out).To(HaveLen(1))
			Expect(out[0].Download).To(Equal("http://p/1?q=local"))
		})

		It("keeps the same release on a different tracker", func() {
			Expect(dedupResults([]SearchResult{
				rel("C411", "http://p/1"),
				rel("TR4KER", "http://p/2"),
			})).To(HaveLen(2))
		})

		It("collapses one torrent reached through two indexer entries", func() {
			viaProwlarr := rel("TR4KER", "http://prowlarr/1")
			viaProwlarr.InfoURL = "https://tr4ker.example/torrent/9"
			native := rel("tr4ker-native", "https://tr4ker.example/dl/9")
			native.InfoURL = viaProwlarr.InfoURL
			Expect(dedupResults([]SearchResult{viaProwlarr, native})).To(HaveLen(1))

			viaProwlarr.InfoURL, native.InfoURL = "", ""
			viaProwlarr.InfoHash, native.InfoHash = "abc", "abc"
			Expect(dedupResults([]SearchResult{viaProwlarr, native})).To(HaveLen(1))
		})

		It("keeps two torrents listed on one details page", func() {
			a := rel("C411", "http://p/1")
			a.InfoURL = "https://c411.example/group/3"
			b := a
			b.Title, b.Size = "Slime.S04E07.2160p-GRP", 6_000_000_000
			Expect(dedupResults([]SearchResult{a, b})).To(HaveLen(2))
		})

		It("keeps a same-named release of a different size", func() {
			a := rel("C411", "http://p/1")
			b := a
			b.Size = 426_000_000
			Expect(dedupResults([]SearchResult{a, b})).To(HaveLen(2))
		})
	})

	Describe("Feed", func() {
		When("the named indexer is not configured", func() {
			It("returns ErrIndexerNotFound", func() {
				configtest.Setup()
				results, err := svc.Feed(ctx, "ghost")
				Expect(err).To(MatchError(config.ErrIndexerNotFound))
				Expect(results).To(BeNil())
			})
		})
	})

	Describe("TestByName", func() {
		When("the named indexer is not configured", func() {
			It("returns ErrIndexerNotFound", func() {
				configtest.Setup()
				Expect(svc.TestByName(ctx, "ghost")).
					To(MatchError(config.ErrIndexerNotFound))
			})
		})
	})

	Describe("filterToSeason", func() {
		It("keeps only season packs of exactly the season", func() {
			in := []SearchResult{
				{Title: "Breaking.Bad.S01.MULTI.1080p.BluRay.x265.RamirouHD"},
				{Title: "Breaking.Bad.S01E05.1080p.WEB.x265-GRP"},
				{Title: "Breaking.Bad.S02.MULTI.2160p.WEBRip.x265-SQUEEZE"},
				{Title: "Breaking.Bad.INTEGRALE.MULTI.1080p.WEB.x265-NoTAG"},
				{
					Title: "Breaking.Bad.The.Complete.Series.Collection.MULTi.1080p.PopHD",
				},
				{Title: "Breaking.Bad.COMPLETE.S01-S05.Bluray.Remux.1080p-GRP"},
			}
			out := filterToSeason(in, 1)
			titles := make([]string, len(out))
			for i, r := range out {
				titles[i] = r.Title
			}
			// S02 (wrong season), the single episode, the integral, the complete
			// collection and the S01-S05 range are all dropped.
			Expect(titles).To(ConsistOf(
				"Breaking.Bad.S01.MULTI.1080p.BluRay.x265.RamirouHD",
			))
		})
	})

	Describe("filterToEpisode", func() {
		It("keeps the requested episode, absolute numbers and dailies", func() {
			in := []SearchResult{
				{Title: "Breaking.Bad.S01E05.1080p.WEB.x265-GRP"},
				{Title: "Breaking.Bad.S01E06.1080p.WEB.x265-GRP"},
				{Title: "Breaking.Bad.S02E05.1080p.WEB.x265-GRP"},
				{Title: "Breaking.Bad.S01.MULTI.1080p.BluRay.x265.RamirouHD"},
				{Title: "[SubsPlease] Breaking Bad - 05 (1080p) [A1B2C3D4]"},
				{Title: "Breaking.Bad.2011.09.25.FRENCH.720p.WEB-GRP"},
				// Names no scope at all: a tracker that publishes packs under the
				// bare show title, and a different show entirely.
				{Title: "Breaking Bad"},
				{Title: "Breaking Bad The Movie 2017 Web-DL 720p AVC AAC VOSTF"},
			}
			out, _ := filterToEpisode(in, 1, 5)
			titles := make([]string, len(out))
			for i, r := range out {
				titles[i] = r.Title
			}
			Expect(titles).To(ConsistOf(
				"Breaking.Bad.S01E05.1080p.WEB.x265-GRP",
				"[SubsPlease] Breaking Bad - 05 (1080p) [A1B2C3D4]",
				"Breaking.Bad.2011.09.25.FRENCH.720p.WEB-GRP",
			))
		})

		It("counts only the dropped packs that cover the episode", func() {
			in := []SearchResult{
				{Title: "Breaking.Bad.S01.MULTI.1080p.BluRay.x265.RamirouHD"},
				{Title: "Breaking.Bad.COMPLETE.S01-S05.Bluray.Remux.1080p-GRP"},
				{Title: "Breaking.Bad.INTEGRALE.MULTI.1080p.WEB.x265-NoTAG"},
				// Covers other seasons, not season 1.
				{Title: "Breaking.Bad.S02-S03.MULTI.1080p.WEB.x265-GRP"},
				// Plain noise: another episode, nowhere to send anyone.
				{Title: "Breaking.Bad.S01E06.1080p.WEB.x265-GRP"},
			}
			out, hidden := filterToEpisode(in, 1, 5)
			Expect(out).To(BeEmpty())
			Expect(hidden).To(Equal(3))
		})

		It("never counts a complete pack as covering a special", func() {
			// An integral holds the numbered seasons; season 0 is outside it,
			// as it is outside the show-level counts. Only a pack of the
			// specials season itself covers a special.
			integral := SearchResult{
				Title: "The.Big.Bang.Theory.2007.INTEGRALE.MULTI.1080p.WEB-GRP",
			}
			ranged := SearchResult{
				Title: "The.Big.Bang.Theory.COMPLETE.S01-S12.1080p.BluRay-GRP",
			}
			specials := SearchResult{
				Title: "The.Big.Bang.Theory.S00.Specials.1080p.WEB-GRP",
			}
			out, hidden := filterToEpisode([]SearchResult{integral, ranged}, 0, 1)
			Expect(out).To(BeEmpty())
			Expect(hidden).To(BeZero())

			out, hidden = filterToEpisode(
				[]SearchResult{integral, ranged, specials}, 0, 1,
			)
			Expect(out).To(BeEmpty())
			Expect(hidden).To(Equal(1))
		})

		It("counts a range opening at S00 for the specials and its seasons", func() {
			// S00 is the specials season beside the numbered range.
			in := []SearchResult{
				{Title: "The.Big.Bang.Theory.S00-S12.1080p.BluRay-GRP"},
			}
			for _, season := range []uint16{0, 1, 5, 12} {
				out, hidden := filterToEpisode(in, season, 1)
				Expect(out).To(BeEmpty())
				Expect(hidden).To(Equal(1), "season %d", season)
			}

			out, hidden := filterToEpisode(in, 13, 1)
			Expect(out).To(BeEmpty())
			Expect(hidden).To(BeZero())
		})

		It(
			"counts a pack listing the specials for the seasons it lists only",
			func() {
				in := []SearchResult{{Title: "Show.S05+S00.1080p.BluRay-GRP"}}
				for season, want := range map[uint16]int{0: 1, 1: 0, 4: 0, 5: 1} {
					out, hidden := filterToEpisode(in, season, 1)
					Expect(out).To(BeEmpty())
					Expect(hidden).To(Equal(want), "season %d", season)
				}
			},
		)

		It("offers a special numbered apart from S00 to no pack search", func() {
			in := []SearchResult{
				{Title: "[Group] Show S00 - 05 [1080p]"},
				{Title: "Show.Integrale + S00.MULTI.1080p-GRP"},
				{Title: "Show.S00.Specials.1080p.WEB-GRP"},
			}
			out := filterToSeason(in, 0)
			Expect(out).To(HaveLen(1))
			Expect(out[0].Title).To(ContainSubstring("Specials"))
		})

		It(
			"leaves a numbered special and a specials pack matching their show",
			func() {
				in := []SearchResult{
					{Title: "Show.S00E01.1080p.WEB-GRP"},
					{Title: "Show.S00.Specials.1080p.WEB-GRP"},
					{Title: "Show.S00-S12.1080p.BluRay-GRP"},
					{Title: "Show.Confidential.S00E01.1080p.WEB-GRP"},
				}
				out := preferTitleMatches(in, []string{"Show"})
				Expect(out).To(HaveLen(3))
				for _, r := range out {
					Expect(r.TitleMismatch).To(BeFalse(), r.Title)
				}
			},
		)

		It("drops absolute-numbered and dated releases for a special", func() {
			in := []SearchResult{
				{Title: "[SubsPlease] Show - 18 (1080p) [ABCD1234].mkv"},
				{Title: "Show.2011.09.25.1080p.WEB-GRP"},
				{Title: "Show.S00.2011.09.25.1080p.WEB-GRP"},
			}
			out, hidden := filterToEpisode(in, 0, 18)
			Expect(out).To(BeEmpty())
			Expect(hidden).To(BeZero())

			out, _ = filterToEpisode(in, 1, 1)
			Expect(out).To(Equal(in[:2]))
		})

		It("keeps a special numbered after S00 for that special alone", func() {
			in := []SearchResult{{Title: "[Group] Show S00 - 05 [1080p]"}}
			out, hidden := filterToEpisode(in, 0, 5)
			Expect(out).To(HaveLen(1))
			Expect(hidden).To(BeZero())

			for _, at := range [][2]uint16{{0, 4}, {1, 5}} {
				out, hidden = filterToEpisode(in, at[0], at[1])
				Expect(out).To(BeEmpty(), "S%02dE%02d", at[0], at[1])
				Expect(hidden).To(BeZero())
			}
		})

		DescribeTable(
			"drops a complete pack carrying an absolute number or a date",
			func(title string) {
				// These names read as an anime or daily episode to the
				// "names nothing" fallback, which would keep the whole
				// series as one episode's release.
				in := []SearchResult{{Title: title}}

				out, hidden := filterToEpisode(in, 0, 1)
				Expect(out).To(BeEmpty())
				Expect(hidden).To(BeZero())

				out, hidden = filterToEpisode(in, 1, 1)
				Expect(out).To(BeEmpty())
				Expect(hidden).To(Equal(1))
			},
			Entry(
				"a ranged anime batch",
				"[Group] Naruto Complete 001-220 [BD 1080p]",
			),
			Entry(
				"a counted anime batch",
				"[Group] Cowboy Bebop Complete - 26 [1080p]",
			),
			Entry("a bare integrale", "One Piece Integrale 1-1000"),
			Entry(
				"a bracketed integrale",
				"[Group] Detective Conan Integrale 01-1100 [1080p]",
			),
			Entry("a total count", "[Group] Bleach Complete 366 (BD 1080p)"),
			Entry("a dated complete", "The Daily Show 2011.09.25 COMPLETE 720p"),
		)
	})

	Describe("a special filed under a numbered season", func() {
		const named = "Show.S05.Special.The.Lost.Night.1080p.WEB-GRP"

		It("is neither season 5's pack nor a pack hiding its episodes", func() {
			Expect(filterToSeason([]SearchResult{{Title: named}}, 5)).To(BeEmpty())

			out, hidden := filterToEpisode([]SearchResult{{Title: named}}, 5, 1)
			Expect(out).To(BeEmpty())
			Expect(hidden).To(BeZero())
		})

		It("is found by its title, as an SxxE00 special is", func() {
			in := []SearchResult{
				{Title: named},
				{Title: "Show.S11E00.The.Lost.Night.720p.HDTV-GRP"},
			}
			Expect(
				namedSpecials(in, []string{"Show"}, specialSet("The Lost Night")),
			).
				To(HaveLen(2))
		})
	})

	Describe("refusedByAll", func() {
		refused := IndexerFailure{
			Indexer: "a", Outcome: "bad_request",
			Err: fmt.Errorf("%w: 400 (%w)", ErrUnexpectedStatus, ErrBadRequest),
		}
		down := IndexerFailure{
			Indexer: "b", Outcome: "unreachable", Err: ErrUnreachable,
		}

		It("is a search every indexer refused", func() {
			Expect(refusedByAll(&UnavailableError{
				Failures: []IndexerFailure{refused, refused},
			})).To(BeTrue())
		})

		It("is not one an indexer failed another way", func() {
			Expect(refusedByAll(&UnavailableError{
				Failures: []IndexerFailure{refused, down},
			})).To(BeFalse())
		})

		It("is no other error", func() {
			Expect(refusedByAll(nil)).To(BeFalse())
			Expect(refusedByAll(ErrBadRequest)).To(BeFalse())
			Expect(refusedByAll(&UnavailableError{})).To(BeFalse())
		})
	})

	Describe("namedSpecials", func() {
		specials := specialSet("The Day of the Storm", "The Time of the Storm")

		It("keeps the releases naming the special by title, unflagged", func() {
			in := []SearchResult{
				{Title: "Harbor.Watch.2005.The.Day.of.the.Storm.1080p.BluRay-GRP"},
				{
					Title:         "Harbor.Watch.The.Day.of.the.Storm.720p.HDTV-GRP",
					TitleMismatch: true,
				},
				// A special numbered as the tracker numbers it.
				{Title: "Harbor.Watch.S00E77.The.Day.of.the.Storm.1080p-GRP"},
				// A regular episode and packs, whatever else they name.
				{Title: "Harbor.Watch.S07E05.The.Day.of.the.Storm.1080p-GRP"},
				{Title: "Harbor.Watch.S07.The.Day.of.the.Storm.1080p-GRP"},
				{Title: "Harbor.Watch.COMPLETE.The.Day.of.the.Storm.1080p-GRP"},
				// Another special, another work, another show.
				{Title: "Harbor.Watch.The.Time.of.the.Storm.1080p-GRP"},
				{Title: "Harbor.Watch.Confidential.The.Day.of.the.Storm.1080p-GRP"},
				{Title: "Lighthouse.The.Day.of.the.Storm.1080p-GRP"},
			}
			out := namedSpecials(in, []string{"Harbor Watch (2005)"}, specials)
			Expect(out).To(HaveLen(3))
			Expect(out[0].Title).To(HavePrefix("Harbor.Watch.2005"))
			Expect(out[1].Title).To(HaveSuffix("HDTV-GRP"))
			Expect(out[1].TitleMismatch).To(BeFalse(),
				"the show was confirmed, so the automatic searches may grab it")
			Expect(out[2].Title).To(ContainSubstring("S00E77"))
		})

		It("keeps nothing a sibling's title claims as well", func() {
			in := []SearchResult{
				{Title: "Show.Christmas.Special.2011.720p.HDTV-GRP"},
			}
			Expect(namedSpecials(
				in,
				[]string{"Show"},
				specialSet("Christmas Special", "Christmas Special 2012"),
			)).To(BeEmpty())
			Expect(namedSpecials(in, []string{"Show"},
				specialSet("Christmas Special"))).To(HaveLen(1))
		})

		It("keeps nothing dated another year than the special aired", func() {
			in := []SearchResult{
				{Title: "Show.Christmas.Special.2016.1080p.WEB-GRP"},
				{Title: "Show.2016.Christmas.Special.1080p.WEB-GRP"},
				{Title: "Show.Christmas.Special.2012.1080p.WEB-GRP"},
				{Title: "Show.2005.Christmas.Special.1080p.WEB-GRP"},
			}
			out := namedSpecials(in, []string{"Show"}, library.SpecialSet{
				ShowYear: 2005,
				Specials: []library.Special{
					{Title: "Christmas Special", Year: 2012},
				},
			})
			Expect(out).To(HaveLen(2))
			Expect(out[0].Title).To(ContainSubstring("Special.2012"))
			Expect(out[1].Title).To(HavePrefix("Show.2005"))
		})
	})

	// A tracker numbers its specials its own way, so the number alone does
	// not say a release is the special searched for.
	Describe("flagSiblings", func() {
		It("flags a numbered release titled as another special", func() {
			out := flagSiblings([]SearchResult{
				{Title: "Harbor.Watch.S00E05.The.Time.of.the.Storm.1080p-GRP"},
				{Title: "Harbor.Watch.S00E05.The.Day.of.the.Storm.1080p-GRP"},
				{Title: "Harbor.Watch.S00E05.1080p-GRP"},
			}, []string{"Harbor Watch"},
				specialSet("The Day of the Storm", "The Time of the Storm"))
			Expect(out).To(HaveLen(3), "still there to browse")
			Expect(out[0].TitleMismatch).To(BeTrue())
			Expect(out[1].TitleMismatch).To(BeFalse())
			Expect(out[2].TitleMismatch).To(BeFalse())
		})

		DescribeTable(
			"flags a sibling whatever its season token's spelling",
			func(sibling string) {
				out := flagSiblings([]SearchResult{{Title: sibling}},
					[]string{"Show"}, specialSet("Searched One", "Other One"))
				Expect(out[0].TitleMismatch).To(BeTrue())
			},
			Entry("glued", "Show.S00E05.Other.One.720p.HDTV-GRP"),
			Entry("a dot", "Show.S00.E05.Other.One.720p.HDTV-GRP"),
			Entry("a space", "Show S00 E05 Other One 720p"),
			Entry("dashes", "Show - S00 - 05 - Other One [1080p]"),
			Entry(
				"a versioned dashed number",
				"[Group] Show S00 - 05v2 - Other One [1080p]",
			),
			Entry("Ep", "Show.S00.Ep05.Other.One.720p.HDTV-GRP"),
			Entry("spelled out", "Show Season 0 Episode 5 Other One 720p"),
		)
	})

	Describe("mergeNamed", func() {
		It("lists a release both named and numbered once, unflagged", func() {
			r := SearchResult{
				Title: "1.Stone.S00E01.The.Title.Here.720p-GRP",
				Size:  9,
			}
			flagged := r
			flagged.TitleMismatch = true
			out := mergeNamed([]SearchResult{r}, []SearchResult{flagged})
			Expect(out).To(HaveLen(1))
			Expect(out[0].TitleMismatch).To(BeFalse())
		})

		It("orders the merged list by seeders", func() {
			out := mergeNamed(
				[]SearchResult{{Title: "named", Seeders: 5}},
				[]SearchResult{
					{Title: "numbered", Seeders: 50},
					{Title: "numbered too", Seeders: 1},
				},
			)
			Expect(out).To(HaveLen(3))
			Expect(out[0].Title).To(Equal("numbered"))
			Expect(out[1].Title).To(Equal("named"))
		})
	})

	Describe("filterProviderIDs", func() {
		It("drops a release the tracker labelled as another show", func() {
			// The one filter here that does not guess: the tracker said what
			// the release is for, so a disagreement settles it outright —
			// where preferTitleMatches can only prefer.
			in := []SearchResult{
				{Title: "right show", TVDBID: 81189},
				{Title: "wrong show", TVDBID: 99999},
				{Title: "unlabelled"},
			}
			out := filterProviderIDs(in, SearchParams{
				Kind:   KindTV,
				TVDBID: 81189,
			})
			titles := make([]string, len(out))
			for i, r := range out {
				titles[i] = r.Title
			}
			Expect(titles).To(ConsistOf("right show", "unlabelled"))
		})

		It("reads a zero id as unsaid, not as a mismatch", func() {
			// Most releases on most trackers carry none; reading zero as a
			// mismatch empties the result set.
			in := []SearchResult{{Title: "a"}, {Title: "b"}}
			Expect(filterProviderIDs(in, SearchParams{
				Kind:   KindMovie,
				TMDBID: 438631,
			})).To(HaveLen(2))
		})

		It("compares only the id the search itself asked about", func() {
			// A series' TMDB id on a release says nothing about the TVDB id
			// the library holds, so a TV search must not read it as a verdict.
			in := []SearchResult{{Title: "a", TMDBID: 1396, TVDBID: 81189}}
			Expect(filterProviderIDs(in, SearchParams{
				Kind:   KindTV,
				TVDBID: 81189,
			})).To(HaveLen(1))
		})

		It("leaves an unscoped search untouched", func() {
			in := []SearchResult{{Title: "a", TVDBID: 99999}}
			Expect(filterProviderIDs(in, SearchParams{Query: "a"})).To(HaveLen(1))
		})

		It("compares IMDb ids by value, whatever their spelling", func() {
			// Trackers publish "tt0903747", "0903747" and "903747" alike.
			in := []SearchResult{
				{Title: "right", IMDbID: 903747},
				{Title: "wrong", IMDbID: 111161},
				{Title: "unlabelled"},
			}
			out := filterProviderIDs(in, SearchParams{
				Kind:   KindTV,
				IMDbID: "tt0903747",
			})
			titles := make([]string, len(out))
			for i, r := range out {
				titles[i] = r.Title
			}
			Expect(titles).To(ConsistOf("right", "unlabelled"))
		})
	})

	Describe("imdbNumber", func() {
		It("reads the number with or without the prefix, zero otherwise", func() {
			Expect(imdbNumber("tt0903747")).To(Equal(uint32(903747)))
			Expect(imdbNumber("0903747")).To(Equal(uint32(903747)))
			Expect(imdbNumber("")).To(BeZero())
			Expect(imdbNumber("nm0000190")).To(BeZero())
		})
	})

	Describe("fallbacks", func() {
		ids := SearchParams{
			Query: "Dune", Kind: KindMovie, TMDBID: 438631, IMDbID: "tt1160419",
		}

		It("asks a Torznab endpoint by IMDb id alone before the bare title", func() {
			Expect(fallbacks("torznab", ids)).To(Equal([]SearchParams{
				{Query: "Dune", Kind: KindMovie, IMDbID: "tt1160419"},
				{Query: "Dune", Kind: KindMovie},
			}))
		})

		It("has nothing wider to offer a Prowlarr movie search", func() {
			// Prowlarr never forwards an id, so both the IMDb rung and the
			// bare title would re-issue the query that just came back.
			Expect(fallbacks("prowlarr", ids)).To(BeEmpty())
		})

		It("drops a Prowlarr season to the bare title", func() {
			Expect(fallbacks("prowlarr", SearchParams{
				Query: "Show", Kind: KindTV, TVDBID: 1, Season: 2, Episode: 3,
			})).To(Equal([]SearchParams{{Query: "Show", Kind: KindTV}}))
		})

		It("skips the IMDb rung when it was the only id already", func() {
			Expect(fallbacks("torznab", SearchParams{
				Query: "Dune", Kind: KindMovie, IMDbID: "tt1160419",
			})).To(Equal([]SearchParams{{Query: "Dune", Kind: KindMovie}}))
		})

		It("has nothing wider to offer a bare title", func() {
			Expect(fallbacks("torznab", SearchParams{Query: "Dune"})).To(BeEmpty())
		})
	})

	Describe("sendsNarrowed", func() {
		It("reads Torznab and built-in indexers as sending every narrowing", func() {
			for _, protocol := range []string{"torznab", "cardigann"} {
				Expect(sendsNarrowed(protocol, SearchParams{TMDBID: 1})).To(BeTrue())
				Expect(sendsNarrowed(protocol, SearchParams{Season: 1})).To(BeTrue())
				Expect(
					sendsNarrowed(protocol, SearchParams{Query: "x"}),
				).To(BeFalse())
			}
		})

		It("reads Prowlarr as sending a TV season only", func() {
			// prowlarrQuery drops every id, and an episode with no season.
			Expect(sendsNarrowed("prowlarr", SearchParams{
				Kind: KindMovie, TMDBID: 1, IMDbID: "tt1",
			})).To(BeFalse())
			Expect(sendsNarrowed("prowlarr", SearchParams{
				Kind: KindTV, TVDBID: 1,
			})).To(BeFalse())
			Expect(sendsNarrowed("prowlarr", SearchParams{
				Kind: KindTV, Episode: 3,
			})).To(BeFalse())
			Expect(sendsNarrowed("prowlarr", SearchParams{
				Kind: KindTV, TVDBID: 1, Season: 2,
			})).To(BeTrue())
		})
	})

	Describe("searchWithFallbacks", func() {
		refused := fmt.Errorf("torznab search: %w: status 400: %w",
			ErrUnexpectedStatus, ErrBadRequest)
		torznab := config.IndexerEntry{Name: "Jackett", Protocol: "torznab"}
		episode := SearchParams{
			Query: "Show", Kind: KindTV, TVDBID: 111, Season: 2, Episode: 3,
		}
		release := []SearchResult{{Title: "Show.S02E03.1080p.WEB-GRP"}}

		It("retries a refused narrowed query once on the bare title", func() {
			client := &scriptedClient{answers: []scriptedAnswer{
				{err: refused},
				{res: release},
			}}

			res, err := searchWithFallbacks(ctx, client, torznab, episode)
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(release))
			Expect(client.asked).To(Equal([]SearchParams{
				episode,
				// The kind stays, so the category root still applies; the
				// ids, season and episode go.
				{Query: "Show", Kind: KindTV},
			}))
		})

		It("does not retry again when the bare title comes back empty", func() {
			client := &scriptedClient{answers: []scriptedAnswer{
				{err: refused},
				{},
			}}

			res, err := searchWithFallbacks(ctx, client, torznab, episode)
			Expect(err).NotTo(HaveOccurred(), "the bare title was answered")
			Expect(res).To(BeEmpty())
			Expect(client.asked).To(HaveLen(2))
		})

		It("walks the IMDb rung before the bare title on a refusal", func() {
			movie := SearchParams{
				Query: "Dune", Kind: KindMovie, TMDBID: 438631, IMDbID: "tt1160419",
			}
			client := &scriptedClient{answers: []scriptedAnswer{
				{err: refused},
				{err: refused},
				{res: release},
			}}

			res, err := searchWithFallbacks(ctx, client, torznab, movie)
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(Equal(release))
			Expect(client.asked).To(Equal([]SearchParams{
				movie,
				{Query: "Dune", Kind: KindMovie, IMDbID: "tt1160419"},
				{Query: "Dune", Kind: KindMovie},
			}))
		})

		It("does not retry a refused query that was not narrowed", func() {
			client := &scriptedClient{answers: []scriptedAnswer{{err: refused}}}

			_, err := searchWithFallbacks(ctx, client, torznab,
				SearchParams{Query: "Dune", Kind: KindMovie})
			Expect(err).To(MatchError(ErrBadRequest))
			Expect(client.asked).To(HaveLen(1))
		})

		It("does not retry a refused Prowlarr movie search", func() {
			// Prowlarr sends no id, so the bare title is the same request.
			client := &scriptedClient{answers: []scriptedAnswer{{err: refused}}}

			_, err := searchWithFallbacks(ctx, client,
				config.IndexerEntry{Name: "Prowlarr", Protocol: "prowlarr"},
				SearchParams{Query: "Dune", Kind: KindMovie, TMDBID: 438631})
			Expect(err).To(MatchError(ErrBadRequest))
			Expect(client.asked).To(HaveLen(1))
		})

		It("does not retry a query that failed for another reason", func() {
			client := &scriptedClient{answers: []scriptedAnswer{{
				err: fmt.Errorf("%w: status 500", ErrUnexpectedStatus),
			}}}

			_, err := searchWithFallbacks(ctx, client, torznab, episode)
			Expect(err).To(MatchError(ErrUnexpectedStatus))
			Expect(client.asked).To(HaveLen(1))
		})

		It("reports the retry's failure when no leg was answered", func() {
			client := &scriptedClient{answers: []scriptedAnswer{
				{err: refused},
				{err: fmt.Errorf("%w: timeout", ErrUnreachable)},
			}}

			_, err := searchWithFallbacks(ctx, client, torznab, episode)
			Expect(err).To(MatchError(ErrUnreachable))
		})

		It("stops the ladder at a retry that failed for another reason", func() {
			movie := SearchParams{
				Query: "Dune", Kind: KindMovie, TMDBID: 438631, IMDbID: "tt1160419",
			}
			client := &scriptedClient{answers: []scriptedAnswer{
				{},
				{err: fmt.Errorf("%w: timeout", ErrUnreachable)},
			}}

			_, err := searchWithFallbacks(ctx, client, torznab, movie)
			// The first leg was answered empty, but the wider question never
			// was: read as "nothing found", it would stamp the missing
			// search's no-match cooldown for a search the tracker timed out on.
			Expect(err).To(MatchError(ErrUnreachable))
			Expect(client.asked).To(HaveLen(2), "no bare-title leg after a timeout")
		})

		It(
			"reads a refused wider leg after an empty answer as nothing found",
			func() {
				// A refusal is the tracker answering that it cannot search that
				// way, so the empty first answer stands.
				client := &scriptedClient{answers: []scriptedAnswer{
					{},
					{err: refused},
				}}

				res, err := searchWithFallbacks(ctx, client, torznab, episode)
				Expect(err).NotTo(HaveOccurred())
				Expect(res).To(BeEmpty())
			},
		)
	})

	Describe("SearchParams.narrowed", func() {
		It("reports whether the query carried more than a bare title", func() {
			// What gates the empty-result retry: a query that named nothing
			// else has no narrower form to fall back from.
			Expect(SearchParams{Query: "x"}.narrowed()).To(BeFalse())
			Expect(SearchParams{Query: "x", Kind: KindTV}.narrowed()).To(BeFalse())
			Expect(SearchParams{TMDBID: 1}.narrowed()).To(BeTrue())
			Expect(SearchParams{TVDBID: 1}.narrowed()).To(BeTrue())
			Expect(SearchParams{IMDbID: "tt1"}.narrowed()).To(BeTrue())
			// A season counts, since it narrows at the tracker. An episode is
			// only ever sent beside one.
			Expect(SearchParams{Season: 1}.narrowed()).To(BeTrue())
			Expect(SearchParams{Episode: 1}.narrowed()).To(BeFalse())
		})
	})

	Describe("preferTitleMatches", func() {
		It(
			"keeps this show's releases when another show shares the numbers",
			func() {
				in := []SearchResult{
					{Title: "Breaking.Bad.S01E05.1080p.WEB.x265-GRP"},
					{Title: "Ted Lasso S01E05 1080p WEB H264-CAKES"},
					{Title: "Reacher S01E05 1080p HEVC x265-MeGusta"},
					// A pack keyword and a fansub tag both survive extractTitle, so
					// the comparison has to tolerate them.
					{Title: "Breaking.Bad.S01.COMPLETE.MULTI.1080p.WEB-GRP"},
					{Title: "[SubsPlease] Breaking Bad - 05 (1080p) [A1B2C3D4]"},
				}
				out := preferTitleMatches(
					in,
					[]string{"Breaking Bad", "Breaking Bad"},
				)
				titles := make([]string, len(out))
				for i, r := range out {
					titles[i] = r.Title
				}
				Expect(titles).To(ConsistOf(
					"Breaking.Bad.S01E05.1080p.WEB.x265-GRP",
					"Breaking.Bad.S01.COMPLETE.MULTI.1080p.WEB-GRP",
					"[SubsPlease] Breaking Bad - 05 (1080p) [A1B2C3D4]",
				))
			},
		)

		// The real shape of the homelab case, with the real strings: TMDB's
		// primary French title carries no "Le film" and the US titles no
		// "Forteresse", so the library's own two titles match three of the five
		// releases a tracker holds. The alias set is what reaches the rest, and
		// the English ones match a *longer* alias rather than a shorter one —
		// prefix tolerance runs in both directions on purpose.
		It("reaches releases named in another language through an alias", func() {
			in := []SearchResult{
				{
					Title: "Demon.Slayer.Kimetsu.no.Yaiba.La.Forteresse.Infinie.2025.HYBRID.MULTi.VFF.1080p.Bluray.Remux",
				},
				{
					Title: "Demon.Slayer.Kimetsu.No.Yaiba.Le.Film.La.Forteresse.Infinie.2025.AD.MULTI.VFF.1080p.BLURAY",
				},
				{
					Title: "Demon.Slayer.Kimetsu.no.Yaiba.Infinity.Castle.2025.MULTi.1080p.Bluray.10bits.AAC.2.0.x265-KAF",
				},
				{
					Title: "Gekijouban.Kimetsu.no.Yaiba.Mugenjou-hen.2025.1080p.BluRay.x264",
				},
				{Title: "Nonnas.2025.AD.MULTI.VFF.1080p.WEB.EAC3.5.1.x264-FW"},
			}
			out := preferTitleMatches(in, matchTitles(
				[]string{
					"Demon Slayer : Kimetsu no Yaiba La Forteresse Infinie",
					"劇場版「鬼滅の刃」無限城編 第一章 猗窩座再来",
				},
				[]string{
					"Demon Slayer Kimetsu no Yaiba - Le film La Forteresse infinie",
					"Demon Slayer: Kimetsu no Yaiba Infinity Castle Chapter 1: The Return of Akaza",
					"Gekijouban Kimetsu no Yaiba Mugenjou-hen",
				},
			))
			titles := make([]string, len(out))
			for i, r := range out {
				titles[i] = r.Title
			}
			Expect(titles).To(ConsistOf(
				"Demon.Slayer.Kimetsu.no.Yaiba.La.Forteresse.Infinie.2025.HYBRID.MULTi.VFF.1080p.Bluray.Remux",
				"Demon.Slayer.Kimetsu.No.Yaiba.Le.Film.La.Forteresse.Infinie.2025.AD.MULTI.VFF.1080p.BLURAY",
				"Demon.Slayer.Kimetsu.no.Yaiba.Infinity.Castle.2025.MULTi.1080p.Bluray.10bits.AAC.2.0.x265-KAF",
				"Gekijouban.Kimetsu.no.Yaiba.Mugenjou-hen.2025.1080p.BluRay.x264",
			))
		})

		// The homelab case: a "Narcos" season-2 search comes back holding only
		// Narcos Mexico, whose name starts with the show's. Prefix tolerance
		// would read all eight as matches and the missing-search grab them.
		It("refuses a longer show built on this one's name", func() {
			in := []SearchResult{
				{Title: "Narcos Mexico S02E03 German DL 1080p BluRay x264-AWARDS"},
				{Title: "Narcos Mexico S02E04 German DL 1080p BluRay x264-AWARDS"},
			}
			out := preferTitleMatches(in, []string{"Narcos", "Narcos"})
			Expect(out).To(HaveLen(2))
			for _, r := range out {
				Expect(r.TitleMismatch).To(BeTrue())
			}
		})

		// The whole-series scope: "COMPLETE"/"INTEGRALE" is a tag every show's
		// packs carry, so IsWholeSeriesPack separates nothing by show and this
		// filter is the only thing between a Narcos browse and Narcos Mexico's
		// integral. The kept release is the one the homelab actually grabbed.
		It("keeps this show's integral and drops the other show's", func() {
			in := []SearchResult{
				{Title: "Narcos.INTEGRALE.FRENCH.1080p.WEB.10bits.EAC3.5.1.H265-FW"},
				{Title: "Narcos.Mexico.COMPLETE.S01-S03.MULTi.1080p.WEB.x265-GRP"},
			}
			out := preferTitleMatches(in, []string{"Narcos", "Narcos"})
			titles := make([]string, len(out))
			for i, r := range out {
				titles[i] = r.Title
			}
			Expect(titles).To(ConsistOf(
				"Narcos.INTEGRALE.FRENCH.1080p.WEB.10bits.EAC3.5.1.H265-FW",
			))
		})

		It("keeps everything when no release names the show", func() {
			// A library holding a show under a translated title matches none of
			// its English releases, and dropping them leaves nothing to grab.
			in := []SearchResult{
				{
					Title: "That.Time.I.Got.Reincarnated.as.a.Slime.S04E20.VOSTFR.1080p.WEB",
				},
				{Title: "Slime.Datta.Ken.S04E20.VOSTFR.1080p.WEB"},
			}
			out := preferTitleMatches(in, []string{
				"Moi, quand je me réincarne en Slime",
				"転生したらスライムだった件",
			})
			Expect(out).To(HaveLen(2))
			for _, r := range out {
				Expect(r.TitleMismatch).To(BeTrue())
			}
		})
	})
})

var _ = Describe("withoutAudiobooks", Label("unit", "indexers"), func() {
	It(
		"drops the audiobook subcategory and keeps the rest of the audio root",
		func() {
			got := withoutAudiobooks([]SearchResult{
				{Title: "album", Category: "3000"},
				{Title: "lossless", Category: "3040"},
				{Title: "audiobook", Category: catAudiobook},
				{Title: "uncategorised"},
			})
			Expect(got).To(HaveLen(3))
			Expect(got).NotTo(ContainElement(HaveField("Title", "audiobook")))
		},
	)
})

// scriptedAnswer is one reply of a scriptedClient.
type scriptedAnswer struct {
	res []SearchResult
	err error
}

// scriptedClient answers each Search with the next scripted reply, recording
// what it was asked. A call past the script fails the spec.
type scriptedClient struct {
	answers []scriptedAnswer
	asked   []SearchParams
}

func (c *scriptedClient) Search(
	_ context.Context,
	params SearchParams,
) ([]SearchResult, error) {
	GinkgoHelper()
	c.asked = append(c.asked, params)
	Expect(len(c.asked)).To(BeNumerically("<=", len(c.answers)),
		"searched more often than scripted")
	a := c.answers[len(c.asked)-1]
	return a.res, a.err
}

func (c *scriptedClient) Feed(context.Context) ([]SearchResult, error) {
	return nil, ErrFeedUnsupported
}

func (c *scriptedClient) TestConnection(context.Context) error { return nil }
