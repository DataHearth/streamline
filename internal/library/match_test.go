package library

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
)

var _ = Describe("TitleMatches", Label("unit", "library"), func() {
	It("ignores case + punctuation", func() {
		Expect(TitleMatches("the.matrix", "The Matrix")).To(BeTrue())
	})
	It("strips leading article 'the'", func() {
		Expect(TitleMatches("Matrix", "The Matrix")).To(BeTrue())
	})
	It("strips leading article 'a'", func() {
		Expect(TitleMatches("Bug's Life", "A Bug's Life")).To(BeTrue())
	})
	It("returns false for genuine difference", func() {
		Expect(TitleMatches("The Matrix", "The Matrix Reloaded")).To(BeFalse())
	})
	It("folds accents a scene release never carries", func() {
		Expect(TitleMatches("Détective Conan", "Detective Conan")).To(BeTrue())
	})
	It("spells a ligature the way a release types it", func() {
		Expect(
			TitleMatches("Le Cœur des hommes", "Le.Coeur.des.Hommes"),
		).To(BeTrue())
		Expect(TitleMatches("Kælan Mikla", "Kaelan Mikla")).To(BeTrue())
	})
	It("romanizes a title written in Cyrillic alone", func() {
		Expect(TitleMatches("Брат 2", "Brat 2")).To(BeTrue())
		Expect(TitleMatches("Сказка", "Брат")).To(BeFalse())
	})
	It("keeps a mark that is part of its letter", func() {
		Expect(TitleMatches("ばか", "はか")).To(BeFalse())
		Expect(TitleMatches("Чёрный", "Черныи")).To(BeTrue())
	})
	It("reads a two-script name by its Latin letters", func() {
		Expect(TitleMatches("Левиафан / Leviathan", "Leviathan")).To(BeTrue())
	})
})

var _ = Describe("TitleNamesSameWork", Label("unit", "library"), func() {
	It("accepts an exact match", func() {
		Expect(TitleNamesSameWork("Narcos", "Narcos")).To(BeTrue())
	})
	It("accepts release tags the parser could not cut", func() {
		Expect(TitleNamesSameWork("Narcos INTEGRALE FRENCH", "Narcos")).
			To(BeTrue())
		Expect(TitleNamesSameWork("Breaking Bad COMPLETE", "Breaking Bad")).
			To(BeTrue())
	})
	It("refuses a longer work built on the same name", func() {
		Expect(TitleNamesSameWork("Narcos Mexico", "Narcos")).To(BeFalse())
		Expect(TitleNamesSameWork("The Matrix Reloaded", "The Matrix")).
			To(BeFalse())
	})
	It("reaches a title held under the provider's fuller name", func() {
		Expect(TitleNamesSameWork(
			"Demon Slayer Kimetsu no Yaiba Infinity Castle",
			"Demon Slayer: Kimetsu no Yaiba Infinity Castle Chapter 1",
		)).To(BeTrue())
	})
})

var _ = Describe("MatchEpisode", Label("unit", "library"), func() {
	It("never reads an anime special's number as an absolute one", func() {
		seasons := []*ent.Season{{
			Number: 1,
			Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
				{ID: 105, Number: 5, AbsoluteNumber: 5},
			}},
		}}
		Expect(MatchEpisode(Parse("Show.S00E05.1080p.WEB-GRP"), seasons, true)).
			To(BeNil())
	})

	seasons := []*ent.Season{
		{Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
			{Number: 1, AbsoluteNumber: 1},
			{Number: 2, AbsoluteNumber: 2},
		}}},
		{Number: 2, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
			{Number: 1, AbsoluteNumber: 3},
		}}},
	}

	It("matches on season+episode for non-anime", func() {
		ep := MatchEpisode(ParseResult{Season: 1, Episode: 2}, seasons, false)
		Expect(ep).NotTo(BeNil())
		Expect(ep.AbsoluteNumber).To(Equal(uint16(2)))
	})

	It("matches on absolute number for anime", func() {
		ep := MatchEpisode(ParseResult{AbsoluteNumber: 3}, seasons, true)
		Expect(ep).NotTo(BeNil())
		Expect(ep.Number).To(Equal(uint16(1)))
	})

	It("returns nil when nothing matches", func() {
		Expect(
			MatchEpisode(ParseResult{Season: 9, Episode: 9}, seasons, false),
		).To(BeNil())
	})

	// TLC and Tsundere-Raws list a release as S02E03 and name the file inside
	// the torrent S02E15 — the absolute number in SxxExx form. Refusing it
	// fails the grab with ErrNoWantedFiles before any client is contacted.
	It(
		"reads an anime SxxExx as an absolute number when the season lacks it",
		func() {
			_, ep := MatchEpisodeInSeason(
				ParseResult{Season: 2, Episode: 3}, seasons, true,
			)
			Expect(ep).NotTo(BeNil())
			Expect(ep.AbsoluteNumber).To(Equal(uint16(3)))
			Expect(ep.Number).To(Equal(uint16(1)))
		},
	)

	It("prefers a real season+episode over the absolute fallback", func() {
		season, ep := MatchEpisodeInSeason(
			ParseResult{Season: 1, Episode: 2}, seasons, true,
		)
		Expect(ep).NotTo(BeNil())
		Expect(season).To(Equal(uint16(1)))
		Expect(ep.AbsoluteNumber).To(Equal(uint16(2)))
	})

	It("does not apply the absolute fallback to non-anime", func() {
		_, ep := MatchEpisodeInSeason(
			ParseResult{Season: 2, Episode: 3}, seasons, false,
		)
		Expect(ep).To(BeNil())
	})
})

var _ = Describe("a title with an ampersand", Label("unit", "library"), func() {
	DescribeTable(
		"equals the release that spells it \"and\", or leaves it out",
		func(release, title string) {
			Expect(TitleNamesSameWork(release, title)).To(BeTrue())
			Expect(TitleMatches(release, title)).To(BeTrue())
			Expect(TitleMatchesStrict(release, title)).To(BeTrue())
		},
		Entry("Law & Order", "Law and Order", "Law & Order"),
		Entry("Rick & Morty", "Rick.and.Morty", "Rick & Morty"),
		Entry(
			"the ampersand on the release side",
			"Mr & Mrs Smith",
			"Mr. and Mrs. Smith",
		),
		Entry("a release that drops it", "Law Order", "Law & Order"),
	)

	It(
		"does not make \"and\" optional between two titles that both spell it",
		func() {
			Expect(TitleMatches("Law and Order", "Law Order")).To(BeFalse())
		},
	)
})

// undated is a set of specials known by title alone: no air date, and a
// show whose premiere year is unknown.
func undated(titles ...string) SpecialSet {
	var set SpecialSet
	for _, t := range titles {
		set.Specials = append(set.Specials, Special{Title: t})
	}
	return set
}

var _ = Describe("NamesSpecial", Label("unit", "library"), func() {
	who := []string{"Harbor Watch (2005)", "Harbor Watch"}
	gear := []string{"Car Club"}
	show := []string{"Show", "The Show Original"}

	DescribeTable("names the special by its own title",
		func(release string, shows []string, special string) {
			Expect(NamesSpecial(release, shows, undated(special))).To(BeZero())
		},
		Entry("title right after the show",
			"Harbor.Watch.The.Day.of.the.Storm", who, "The Day of the Storm"),
		Entry("a kind of special and a word of its own",
			"Show.Behind.the.Line.1080p.WEB-GRP", show, "Behind the Line"),
		Entry("a recap of something named",
			"Show.Recap.of.the.Storm.1080p.WEB-GRP", show, "Recap of the Storm"),
		Entry("the making of the show, named after it",
			"Harbor.Watch.The.Making.of.Harbor.Watch.1080p.WEB-GRP", who,
			"The Making of Harbor Watch"),
		Entry("year between the show and the title",
			"Harbor.Watch.2005.The.Day.of.the.Storm", who, "The Day of the Storm"),
		Entry("year after the title",
			"Harbor.Watch.The.Day.of.the.Storm.2013.1080p.BluRay.x264-GRP",
			who, "The Day of the Storm"),
		Entry("a file name",
			"Harbor.Watch.The.Day.of.the.Storm.mkv", who, "The Day of the Storm"),
		Entry("a fansub tag and brackets",
			"[Group] Show - The Title Here [1080p]", show, "The Title Here"),
		Entry("OVA before the title",
			"Show.OVA.The.Title.Here.1080p.WEB-GRP", show, "The Title Here"),
		Entry("Special before the title",
			"Show.Special.The.Title.Here.1080p.WEB-GRP", show, "The Title Here"),
		Entry("a title opening with the word special",
			"Show.Special.Delivery.1080p.WEB-GRP", show, "Special Delivery"),
		Entry("spaces, accents, case and a tag",
			"Morvanel - Le Dernier Pont (Spécial) MULTI 1080p",
			[]string{"Morvanel"}, "Le dernier pont"),
		Entry("a title opening with an A that is no article",
			"Show.Avra.1080p.WEB-GRP", show, "Avra"),
		Entry("a title opening with An that is no article",
			"Show.Anna.720p.HDTV-GRP", show, "Anna"),
		Entry("a show's alias", "The.Show.Original.The.Title.Here.720p.HDTV-GRP",
			show, "The Title Here"),
		Entry("the show's article dropped",
			"Show.Original.The.Title.Here.720p.HDTV-GRP", show, "The Title Here"),
		Entry(
			"the title's article dropped",
			"Harbor.Watch.Day.of.the.Storm.720p.HDTV-GRP",
			who,
			"The Day of the Storm",
		),
		Entry("punctuation and an apostrophe",
			"Show.Bakers.Lane.Whats.Left.720p.HDTV-GRP",
			show, "Baker's Lane: What's Left?"),
		Entry("an ampersand for and",
			"Show.Cops.and.Robbers.720p.HDTV-GRP", show, "Cops & Robbers"),
		Entry("a part spelled out",
			"Car.Club.Africa.Special.Part.1.720p.HDTV-GRP", gear,
			"Africa Special, Part One"),
		Entry("a part in brackets",
			"Car.Club.Africa.Special.Part.01.720p.HDTV-GRP", gear,
			"Africa Special (1)"),
		Entry("a title that repeats the show's name",
			"Car.Club.Polar.Special.720p.HDTV-GRP", gear, "Car Club: Polar Special"),
		Entry("the word special only in the release",
			"Car.Club.Patagonia.Special.720p.HDTV-GRP", gear, "Patagonia"),
		Entry("the word special only in the library",
			"Car.Club.Patagonia.720p.HDTV-GRP", gear, "Patagonia Special"),
		Entry("a numbered special under another number",
			"Car.Club.S00E57.Patagonia.Special.720p.HDTV-GRP", gear,
			"Patagonia Special"),
		Entry("an episode 0 of a season",
			"Harbor.Watch.S07E00.The.Day.of.the.Storm.720p.HDTV-GRP", who,
			"The Day of the Storm"),
		Entry("a special under a season token",
			"Show.S05.Special.The.Title.Here.1080p.WEB-GRP", show, "The Title Here"),
		Entry("release tags after the title",
			"Show.The.Title.Here.FRENCH.REPACK.2019.720p.HDTV-GRP",
			show, "The Title Here"),
		Entry("a title ending in a year",
			"Show.Lake.Fair.1985.720p.HDTV-GRP", show, "Lake Fair 1985"),
	)

	DescribeTable(
		"names the special in more spellings",
		func(release string, shows []string, special string) {
			Expect(NamesSpecial(release, shows, undated(special))).To(BeZero())
		},
		Entry(
			"cut at a source tag",
			"Show.The.Title.Here.HDTV-G",
			show,
			"The Title Here",
		),
		Entry(
			"cut at a codec tag",
			"Show.The.Title.Here.x264-G",
			show,
			"The Title Here",
		),
		Entry("a curly apostrophe",
			"Show.Bakers.Lane.720p.HDTV-GRP", show, "Baker’s Lane"),
		Entry(
			"pt for part",
			"Car.Club.Africa.Special.Pt.2.720p.HDTV-GRP",
			gear,
			"Africa Special Part 2",
		),
		Entry("part as a word of the title",
			"Show.Part.of.Us.720p.HDTV-GRP", show, "Part of Us"),
		Entry("the article a", "Show.Night.to.Keep.720p.HDTV-GRP",
			show, "A Night to Keep"),
		Entry("the article an", "Show.Evening.Out.720p.HDTV-GRP",
			show, "An Evening Out"),
		Entry(
			"an article after the repeated show name",
			"Car.Club.Polar.Special.720p.HDTV-GRP",
			gear,
			"Car Club: The Polar Special",
		),
		Entry(
			"the show's name repeated in another case",
			"Car.Club.Polar.Special.720p.HDTV-GRP",
			gear,
			"CAR CLUB - Polar Special",
		),
		Entry("a decomposed accent",
			"Show.Cafe.Origins.720p.HDTV-GRP", show, "Cafe\u0301 Origins"),
		Entry(
			"a three-digit special number",
			"Car.Club.S00E100.Patagonia.Special.720p.HDTV-GRP",
			gear,
			"Patagonia Special",
		),
		Entry("OAD before the title",
			"Show.OAD.The.Title.Here.720p.HDTV-GRP", show, "The Title Here"),
		Entry("a number after the marker",
			"[Grp] Show OAD 01 - The Title Here [1080p]", show, "The Title Here"),
		Entry("a title of five characters in another script",
			"Show.静かな夜道.1080p.WEB-GRP", show, "静かな夜道"),
	)

	// Every spelling Parse reads as one special is cut from the name.
	DescribeTable("names the special after a separated season token",
		func(release string, shows []string, special string) {
			p := Parse(release)
			Expect(p.Season).To(BeZero())
			Expect(p.Episode).To(Equal(uint16(5)))
			Expect(NamesSpecial(release, shows, undated(special))).To(BeZero())
		},
		Entry("a dot", "Show.S00.E05.Other.One.720p.HDTV-GRP", show, "Other One"),
		Entry("a space", "Show S00 E05 Other One 720p", show, "Other One"),
		Entry("dashes", "Show - S00 - 05 - Other One [1080p]", show, "Other One"),
		Entry(
			"a versioned dashed number",
			"[Group] Show S00 - 05v2 - Other One [1080p]",
			show,
			"Other One",
		),
		Entry("Ep", "Show.S00.Ep05.Other.One.720p.HDTV-GRP", show, "Other One"),
		Entry("spelled out",
			"Show Season 0 Episode 5 Other One 720p", show, "Other One"),
		Entry("a year before the token",
			"Harbor.Watch.2005.S00.E05.The.Day.of.the.Storm.1080p-GRP", who,
			"The Day of the Storm"),
	)

	// The season's other titles decide a match that is not word for word.
	DescribeTable("picks among the season's specials",
		func(release string, titles []string, want int) {
			Expect(NamesSpecial(release, show, undated(titles...))).To(Equal(want))
		},
		Entry("a year no sibling carries",
			"Show.Christmas.Special.2011.720p.HDTV-GRP",
			[]string{"Christmas Special", "Christmas Special 2012"}, -1),
		Entry("the sibling's year",
			"Show.Christmas.Special.2012.720p.HDTV-GRP",
			[]string{"Christmas Special", "Christmas Special 2012"}, 1),
		Entry("the sibling's year, held as a suffix",
			"Show.Christmas.Special.2012.720p.HDTV-GRP",
			[]string{"Christmas Special", "Christmas Special (2012)"}, 1),
		Entry("no year",
			"Show.Christmas.Special.720p.HDTV-GRP",
			[]string{"Christmas Special", "Christmas Special 2012"}, 0),
		Entry("a tag word the sibling carries",
			"Show.The.Reunion.Extended.720p.HDTV-GRP",
			[]string{"The Reunion", "The Reunion (Extended)"}, 1),
		Entry("no tag word",
			"Show.The.Reunion.720p.HDTV-GRP",
			[]string{"The Reunion", "The Reunion (Extended)"}, 0),
		Entry("the word special a sibling carries",
			"Show.Polar.Special.720p.HDTV-GRP",
			[]string{"Polar", "Polar Special"}, 1),
		Entry("two specials titled alike",
			"Show.The.Reunion.720p.HDTV-GRP",
			[]string{"The Reunion", "Gag Reel", "The Reunion"}, -1),
		Entry("a year dropped, no sibling in the way",
			"Show.Christmas.Special.720p.HDTV-GRP",
			[]string{"Gag Reel", "Christmas Special 2012"}, 1),
		Entry("a year added, no sibling in the way",
			"Show.Christmas.Special.2012.720p.HDTV-GRP",
			[]string{"Gag Reel", "Christmas Special"}, 1),
		Entry("another year, the sibling not held",
			"Show.Christmas.Special.2011.720p.HDTV-GRP",
			[]string{"Gag Reel", "Christmas Special 2012"}, -1),
		Entry("another year before the word special",
			"Show.Live.2019.Special.720p.HDTV-GRP", []string{"Live 2020"}, -1),
		Entry("a separated special number",
			"Show.S00.E12.The.Day.of.the.Storm.720p.HDTV-GRP",
			[]string{"The Day of the Storm", "The Time of the Storm"}, 0),
		Entry("a glued special number",
			"Show.S00E12.The.Day.of.the.Storm.720p.HDTV-GRP",
			[]string{"The Day of the Storm", "The Time of the Storm"}, 0),
		Entry("an untitled sibling",
			"Show.The.Title.Here.720p.HDTV-GRP", []string{"", "The Title Here"}, 1),
	)

	// The library holds one yearly special under the shared title; the other
	// years' have titles of their own.
	DescribeTable("compares a year to the one the special aired",
		func(release string, shows []string, set SpecialSet, want int) {
			Expect(NamesSpecial(release, shows, set)).To(Equal(want))
		},
		Entry("the air year after the title",
			"Show.Christmas.Special.2012.1080p.WEB-GRP", show,
			SpecialSet{Specials: []Special{{"Christmas Special", 2012}}}, 0),
		Entry("another year after the title",
			"Show.Christmas.Special.2016.1080p.WEB-GRP", show,
			SpecialSet{Specials: []Special{{"Christmas Special", 2012}}}, -1),
		Entry("the next year after the title",
			"Show.Christmas.Special.2013.1080p.WEB-GRP", show,
			SpecialSet{Specials: []Special{{"Christmas Special", 2012}}}, -1),
		Entry("the year before, a special aired on New Year's Day",
			"Show.New.Year.Special.2012.1080p.WEB-GRP", show,
			SpecialSet{Specials: []Special{{"New Year Special", 2013}}}, -1),
		Entry("another year before the title",
			"Show.2016.Christmas.Special.1080p.WEB-GRP", show,
			SpecialSet{
				ShowYear: 2005,
				Specials: []Special{{"Christmas Special", 2012}},
			}, -1),
		Entry("another year before the title, the premiere year unknown",
			"Show.2016.Christmas.Special.1080p.WEB-GRP", show,
			SpecialSet{Specials: []Special{{"Christmas Special", 2012}}}, -1),
		Entry("the air year before the title",
			"Show.2012.Christmas.Special.1080p.WEB-GRP", show,
			SpecialSet{
				ShowYear: 2005,
				Specials: []Special{{"Christmas Special", 2012}},
			}, 0),
		Entry("the show's premiere year before the title",
			"Show.2016.Christmas.Special.1080p.WEB-GRP", show,
			SpecialSet{
				ShowYear: 2016,
				Specials: []Special{{"Christmas Special", 2018}},
			}, 0),
		Entry("the premiere year before the title, another year after it",
			"Show.2016.Christmas.Special.2017.1080p.WEB-GRP", show,
			SpecialSet{
				ShowYear: 2016,
				Specials: []Special{{"Christmas Special", 2018}},
			}, -1),
		Entry("the year a name states, whatever year the special aired",
			"Harbor.Watch.2005.The.Day.of.the.Storm.1080p.BluRay-GRP", who,
			SpecialSet{Specials: []Special{{"The Day of the Storm", 2013}}}, 0),
		Entry("the air year, for a show whose name states another",
			"Harbor.Watch.2013.The.Day.of.the.Storm.1080p.BluRay-GRP", who,
			SpecialSet{Specials: []Special{{"The Day of the Storm", 2013}}}, -1),
		Entry("neither the stated year nor the air year",
			"Harbor.Watch.1963.The.Day.of.the.Storm.1080p.BluRay-GRP", who,
			SpecialSet{Specials: []Special{{"The Day of the Storm", 2013}}}, -1),
		Entry("a year the name does not state, the special never aired",
			"Harbor.Watch.1963.The.Day.of.the.Storm.1080p.BluRay-GRP", who,
			SpecialSet{Specials: []Special{{Title: "The Day of the Storm"}}}, -1),
		Entry("any year after the title, the special never aired",
			"Show.Christmas.Special.2016.1080p.WEB-GRP", show,
			SpecialSet{Specials: []Special{{Title: "Christmas Special"}}}, 0),
		Entry("any year before the title, the special never aired",
			"Show.2016.Christmas.Special.1080p.WEB-GRP", show,
			SpecialSet{
				ShowYear: 2005,
				Specials: []Special{{Title: "Christmas Special"}},
			}, 0),
		Entry("a year the title carries, aired the year after",
			"Show.Live.2012.1080p.WEB-GRP", show,
			SpecialSet{Specials: []Special{{"Live 2012", 2013}}}, 0),
		Entry("the title's year before the title",
			"Show.2013.New.Year.Special.1080p.WEB-GRP", show,
			SpecialSet{
				ShowYear: 2005,
				Specials: []Special{{"New Year Special 2013", 2012}},
			}, 0),
		Entry("the title's year dropped, another year before the title",
			"Show.2016.Christmas.Special.1080p.WEB-GRP", show,
			SpecialSet{
				ShowYear: 2005,
				Specials: []Special{{"Christmas Special 2012", 2012}},
			}, -1),
		Entry("the exact sibling, dated another year than the release",
			"Show.Christmas.Special.2016.1080p.WEB-GRP", show,
			SpecialSet{Specials: []Special{
				{"Christmas Special", 2012}, {"Christmas Special 2016", 2016},
			}}, 1),
		Entry("the year behind a special marker and a season token",
			"Show.2016.S00E09.Special.Christmas.Special.1080p.WEB-GRP", show,
			SpecialSet{
				ShowYear: 2005,
				Specials: []Special{{"Christmas Special", 2012}},
			}, -1),
		Entry("another work named as the show and the special, dated",
			"Avatar.The.Last.Airbender.2010.1080p.BluRay-GRP", []string{"Avatar"},
			SpecialSet{Specials: []Special{{"The Last Airbender", 2022}}}, -1),
		Entry("another work named as the show and the special, undated",
			"Avatar.The.Last.Airbender.1080p.BluRay-GRP", []string{"Avatar"},
			SpecialSet{Specials: []Special{{"The Last Airbender", 2022}}}, 0),
		Entry("a file named by the title and another year",
			"Show - Christmas Special (2016).mkv", show,
			SpecialSet{Specials: []Special{{"Christmas Special", 2012}}}, -1),
	)

	DescribeTable("refuses",
		func(release string, shows []string, special string) {
			Expect(NamesSpecial(release, shows, undated(special))).To(Equal(-1))
		},
		Entry("a later part",
			"Car.Club.Africa.Special.Part.10.720p.HDTV-GRP", gear,
			"Africa Special Part 1"),
		Entry("a part of a title held whole",
			"Car.Club.Africa.Special.Part.1.720p.HDTV-GRP", gear, "Africa Special"),
		Entry("a generic title, another number",
			"Show.2010.Episode.10.720p.HDTV-GRP", show, "Episode 1"),
		Entry("a generic title, the same number",
			"Show.Episode.1.720p.HDTV-GRP", show, "Episode 1"),
		Entry("a recap", "Show.Recap.1080p.WEB-GRP", show, "Recap"),
		Entry("a numbered recap",
			"Show.Recap.2.1080p.WEB-GRP", show, "Recap 2"),
		Entry("a recap special",
			"Show.Recap.Special.1080p.WEB-GRP", show, "Recap Special"),
		Entry("a preview", "Show.Preview.1080p.WEB-GRP", show, "Preview"),
		Entry("an interview",
			"Show.The.Interview.1080p.WEB-GRP", show, "The Interview"),
		Entry("interviews", "Show.Interviews.1080p.WEB-GRP", show, "Interviews"),
		Entry("a teaser", "Show.Teaser.1080p.WEB-GRP", show, "Teaser"),
		Entry("a teaser trailer",
			"Show.Teaser.Trailer.1080p.WEB-GRP", show, "Teaser Trailer"),
		Entry("a promo", "Show.Promo.1080p.WEB-GRP", show, "Promo"),
		Entry("a featurette",
			"Show.Featurette.1080p.WEB-GRP", show, "Featurette"),
		Entry("a making of",
			"Show.Making.Of.1080p.WEB-GRP", show, "Making Of"),
		Entry("the making of",
			"Show.The.Making.Of.1080p.WEB-GRP", show, "The Making Of"),
		Entry("behind the scenes",
			"Show.Behind.the.Scenes.1080p.WEB-GRP", show, "Behind the Scenes"),
		Entry("deleted scenes",
			"Show.Deleted.Scenes.1080p.WEB-GRP", show, "Deleted Scenes"),
		Entry("the making of the show, the show's name being all it adds",
			"Car.Club.The.Making.Of.1080p.WEB-GRP", gear, "Car Club: The Making Of"),
		Entry("Special N", "Show.Special.2.720p.HDTV-GRP", show, "Special 2"),
		Entry("Part N", "Show.Part.2.720p.HDTV-GRP", show, "Part 2"),
		Entry("Chapter N", "Show.Chapter.2.720p.HDTV-GRP", show, "Chapter Two"),
		Entry("OVA N", "Show.OVA.2.720p.HDTV-GRP", show, "OVA 2"),
		Entry(
			"Pilot inside a word",
			"Show.Pilots.Wanted.720p.HDTV-GRP",
			show,
			"Pilot",
		),
		Entry("Pilot", "Show.Pilot.720p.HDTV-GRP", show, "Pilot"),
		Entry("Extras", "Show.Extras.720p.HDTV-GRP", show, "Extras"),
		Entry("Trailer", "Show.Trailer.720p.HDTV-GRP", show, "Trailer"),
		Entry("a title under four characters",
			"Show.Pie.1080p.WEB-GRP", show, "Pie"),
		Entry("a title under four characters past its article",
			"Show.The.Day.1080p.WEB-GRP", show, "The Day"),
		Entry("a longer title on the special's",
			"Show.2010.The.Return.of.the.Tide.720p.HDTV-GRP", show, "The Return"),
		Entry("a sequel number",
			"Show.The.Movie.2.2021.720p.HDTV-GRP", show, "The Movie"),
		Entry("another year after the show's name",
			"Harbor.Watch.1963.The.Day.of.the.Storm.720p.HDTV-GRP",
			who, "The Day of the Storm"),
		Entry("another work built on the show's name",
			"Harbor.Watch.2005.Confidential.The.Day.of.the.Storm.720p.HDTV-GRP",
			who, "The Day of the Storm"),
		Entry("a trailer",
			"Harbor.Watch.2005.The.Day.of.the.Storm.Trailer.720p.HDTV-GRP",
			who, "The Day of the Storm"),
		Entry("deleted scenes",
			"Harbor.Watch.2005.The.Day.of.the.Storm.Deleted.Scenes.720p.HDTV-GRP",
			who, "The Day of the Storm"),
		Entry("a soundtrack",
			"Harbor.Watch.2005.The.Day.of.the.Storm.OST.FLAC-GRP",
			who, "The Day of the Storm"),
		Entry("a release group",
			"Show.2010.Some.Other.Special.720p.HDTV.x264-DIMENSION",
			show, "Dimension"),
		Entry("a release group and no tag",
			"Show.2010.Some.Other.Special-RiSE", show, "Rise"),
		Entry("a source tag",
			"Show.2010.Some.Other.Special.1080p.Blu-ray.x264-GRP", show, "Blu-ray"),
		Entry("a source tag as the whole name", "Show.BluRay-GRP", show, "Blu-ray"),
		Entry("a codec tag", "Show.2010.H264-GRP", show, "H264"),
		Entry(
			"an edition tag",
			"Show.2010.Extended.720p.HDTV-GRP",
			show,
			"Extended",
		),
		Entry("inside a word, sunrise",
			"Show.2010.Sunrise.720p.HDTV-GRP", show, "Rise"),
		Entry(
			"another show",
			"Lighthouse.The.Day.of.the.Storm.1080p-GRP",
			who,
			"The Day of the Storm",
		),
		Entry("the special's title missing",
			"Harbor.Watch.2005.1080p.BluRay.x264-GRP", who, "The Day of the Storm"),
		Entry("the title only inside the show's own name",
			"Harbor.Watch.2005.1080p.BluRay-GRP", who, "Harbor"),
		Entry("a regular episode carrying the title",
			"Harbor.Watch.S07E05.The.Day.of.the.Storm.720p.HDTV-GRP", who,
			"The Day of the Storm"),
		Entry("a season pack carrying the title",
			"Show.S00.The.Title.Here.720p.HDTV-GRP", show, "The Title Here"),
		Entry("a complete pack carrying the title",
			"Show.The.Title.Here.COMPLETE.720p.HDTV-GRP", show, "The Title Here"),
		Entry(
			"a pack with its special",
			"Show.S01.+.The.Title.Here.Special.720p.HDTV-GRP",
			show,
			"The Title Here",
		),
		Entry("an empty show name",
			"The.Title.Here.720p.HDTV-GRP", []string{""}, "The Title Here"),
		Entry("two trailing years",
			"Show.The.Title.Here.2012.2013.720p.HDTV-GRP", show, "The Title Here"),
		Entry("a special titled as its show",
			"Car.Club.Car.Club.720p.HDTV-GRP", gear, "Car Club"),
		Entry("a title of two characters in another script",
			"Show.夜道.1080p.WEB-GRP", show, "夜道"),
		Entry("a source tag spelled in two words",
			"Show.Blu-ray.720p.x264-GRP", show, "Blu-ray"),
		Entry("no show name at all",
			"The.Title.Here.720p.HDTV-GRP", nil, "The Title Here"),
	)
})

var _ = Describe("SpecialQuery", Label("unit", "library"), func() {
	DescribeTable("builds the text asked of an indexer",
		func(show, special, want string) {
			Expect(SpecialQuery(show, special)).To(Equal(want))
		},
		Entry("year suffix and punctuation dropped",
			"Harbor Watch (2005)", "The Day of the Storm (2013)",
			"Harbor Watch The Day of the Storm"),
		Entry("apostrophes closed up, other marks spaced",
			"Show", "Baker's Lane: What's Left?", "Show Bakers Lane Whats Left"),
		Entry("the show's name said once",
			"Car Club", "Car Club: Polar Special", "Car Club Polar Special"),
		Entry("a generic title", "Show", "Episode 3", ""),
		Entry("a kind of special", "Show", "Recap", ""),
		Entry("a kind of special in several words",
			"Show", "Behind the Scenes", ""),
		Entry("a kind of special and a word of its own",
			"Show", "Behind the Line", "Show Behind the Line"),
		Entry("a short title", "Show", "Pie", ""),
		Entry("no title", "Show", "  ", ""),
		Entry("no show", "", "The Title Here", ""),
		Entry("the show's name repeated in another case",
			"Car Club", "CAR CLUB: Polar Special", "Car Club Polar Special"),
		Entry("a special titled as its show", "Car Club", "Car Club", ""),
	)
})

var _ = Describe("SpecialTitles", Label("unit", "library"), func() {
	show := &ent.TVShow{Edges: ent.TVShowEdges{Seasons: []*ent.Season{
		{Number: 1, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
			{ID: 11, Title: "Pilot"},
		}}},
		{Number: 0, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
			{ID: 1, Title: "Gag Reel"},
			{
				ID: 2, Title: "The Lost Night",
				AirDate: time.Date(2013, 12, 25, 0, 0, 0, 0, time.UTC),
			},
			{ID: 3, Title: "The Long Road"},
		}}},
	}}}
	show.Year = 2005

	It("lists a special first, then its siblings, with the years", func() {
		Expect(SpecialTitles(show, 2)).To(Equal(SpecialSet{
			ShowYear: 2005,
			Specials: []Special{
				{Title: "The Lost Night", Year: 2013},
				{Title: "Gag Reel"},
				{Title: "The Long Road"},
			},
		}))
	})

	It("lists nothing for a regular episode", func() {
		Expect(SpecialTitles(show, 11)).To(Equal(SpecialSet{}))
	})

	It("lists every special in the season's order", func() {
		Expect(SpecialsOf(show)).To(Equal(SpecialSet{
			ShowYear: 2005,
			Specials: []Special{
				{Title: "Gag Reel"},
				{Title: "The Lost Night", Year: 2013},
				{Title: "The Long Road"},
			},
		}))
	})
})

var _ = Describe("NamedSpecial", Label("unit", "library"), func() {
	show := &ent.TVShow{
		Title: "Show", Year: 2005,
		Edges: ent.TVShowEdges{Seasons: []*ent.Season{
			{Number: 0, Edges: ent.SeasonEdges{Episodes: []*ent.Episode{
				{
					ID: 1, Title: "Christmas Special",
					AirDate: time.Date(2012, 12, 25, 0, 0, 0, 0, time.UTC),
				},
				{ID: 2, Title: "The Lost Night"},
			}}},
		}},
	}

	It("reads the air year off the episode", func() {
		Expect(NamedSpecial("Show.Christmas.Special.2012.1080p.WEB", show)).
			To(HaveField("ID", uint32(1)))
		Expect(NamedSpecial("Show.Christmas.Special.2016.1080p.WEB", show)).
			To(BeNil())
	})

	It("reads the premiere year off the show", func() {
		Expect(NamedSpecial("Show.2005.Christmas.Special.1080p.WEB", show)).
			To(HaveField("ID", uint32(1)))
		Expect(NamedSpecial("Show.2016.Christmas.Special.1080p.WEB", show)).
			To(BeNil())
	})
})

var _ = Describe("ShowNames", Label("unit", "library"), func() {
	It("lists the title, the original title and every alias", func() {
		Expect(ShowNames(&ent.TVShow{
			Title: "Copper Room", OriginalTitle: "La sala de cobre",
			Aliases: []string{"Das Kupferhaus", "La Sala de Cobre"},
		})).To(Equal([]string{
			"Copper Room", "La sala de cobre", "Das Kupferhaus", "La Sala de Cobre",
		}))
	})
})
