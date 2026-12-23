package library

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
)

var _ = Describe("Release identity years", Label("unit", "library"), func() {
	DescribeTable(
		"preserves the last year while distinguishing title years",
		func(name string, titleYear, year uint16) {
			p := Parse(name)
			Expect(p.TitleYear).To(Equal(titleYear))
			Expect(p.Year).To(Equal(year))
		},
		Entry(
			"numeric episode title",
			"Stargate.SG-1.S02E21.1969.1080p.WEB",
			uint16(0),
			uint16(1969),
		),
		Entry(
			"both years",
			"Stargate.SG-1.1997.S02E21.1969.1080p",
			uint16(1997),
			uint16(1969),
		),
		Entry("movie", "Blade.Runner.2049.2017.2160p", uint16(2017), uint16(2017)),
	)
	DescribeTable(
		"rejects only contradictory numbered TV release years",
		func(name, title string, premiered, conflict uint16) {
			show := &ent.TVShow{Title: title, Year: premiered}
			Expect(OtherSeriesYear(name, show)).To(Equal(conflict))
		},
		Entry(
			"Avatar remake",
			"Avatar.The.Last.Airbender.2024.S01E05.1080p",
			"Avatar: The Last Airbender",
			uint16(2005),
			uint16(2024),
		),
		Entry(
			"whole-series remake",
			"Avatar.The.Last.Airbender.(2024).Complete",
			"Avatar: The Last Airbender",
			uint16(2005),
			uint16(2024),
		),
		Entry(
			"country tag",
			"Ghosts.US.2019.S01E01.1080p",
			"Ghosts",
			uint16(2021),
			uint16(2019),
		),
		Entry(
			"matching show",
			"Ghosts.US.2021.S01E01.1080p",
			"Ghosts",
			uint16(2021),
			uint16(0),
		),
		Entry(
			"named special",
			"Harbor.Watch.2008.The.Day.of.the.Storm.1080p",
			"Harbor Watch",
			uint16(2005),
			uint16(0),
		),
		Entry(
			"Christmas special",
			"Harbor.Watch.2008.Christmas.Special.1080p",
			"Harbor Watch",
			uint16(2005),
			uint16(0),
		),
		Entry(
			"numbered special",
			"Harbor.Watch.S00E03.2008.1080p.WEB",
			"Harbor Watch",
			uint16(2005),
			uint16(0),
		),
		Entry(
			"year before specials-only pack",
			"Harbor.Watch.2008.S00.Complete",
			"Harbor Watch",
			uint16(2005),
			uint16(0),
		),
		Entry(
			"dated special",
			"Harbor.Watch.2008.12.25.1080p",
			"Harbor Watch",
			uint16(2005),
			uint16(0),
		),
		Entry(
			"late-year pilot",
			"Harbor.Watch.2004.S01E01.1080p",
			"Harbor Watch",
			uint16(2005),
			uint16(0),
		),
		Entry(
			"numeric episode title",
			"Stargate.SG-1.S02E21.1969.1080p.WEB",
			"Stargate SG-1",
			uint16(1997),
			uint16(0),
		),
		Entry(
			"numeric show name",
			"Space.1999.S01E01",
			"Space: 1999",
			uint16(1975),
			uint16(0),
		),
		Entry(
			"no year",
			"Avatar.The.Last.Airbender.S01E05.The.King.of.Omashu.1080p",
			"Avatar: The Last Airbender",
			uint16(2005),
			uint16(0),
		),
		Entry(
			"ambiguous post-number year",
			"Avatar.The.Last.Airbender.S01E05.2024.2160p.WEB",
			"Avatar: The Last Airbender",
			uint16(2005),
			uint16(0),
		),
	)
	It(
		"recognizes a year that's part of an original, translated, or alternate title",
		func() {
			show := &ent.TVShow{
				Title:         "Translated",
				OriginalTitle: "Original 1999",
				Aliases:       []string{"Alt 2000"},
				Year:          1975,
			}
			Expect(OtherSeriesYear("Original.1999.S01E01", show)).To(BeZero())
			Expect(OtherSeriesYear("Alt.2000.S01E01", show)).To(BeZero())
			Expect(
				OtherSeriesYear("Alt.2000.2024.S01E01", show),
			).To(Equal(uint16(2024)))
		},
	)
})
