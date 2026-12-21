package library

import (
	"slices"
	"strconv"

	"github.com/datahearth/streamline/ent"
)

// OtherYear reports a stated year outside the one-year tolerance, unless it
// is part of a work's name instead of evidence of a different release.
func OtherYear(stated, year uint16, names ...string) bool {
	delta := int(stated) - int(year)
	if stated == 0 || year == 0 || (delta >= -1 && delta <= 1) {
		return false
	}
	yearToken := strconv.Itoa(int(stated))
	return !slices.ContainsFunc(names, func(name string) bool {
		return slices.Contains(yearRe.FindAllString(name, -1), yearToken)
	})
}

// OtherSeriesYear returns a contradictory title year on a numbered TV
// release or a numbered-season pack. Specials and dailies can carry their
// air year, and leave identity matching to their existing rules.
func OtherSeriesYear(name string, show *ent.TVShow) uint16 {
	p := Parse(name)
	if p.TitleYear == 0 || p.AirDate != nil || p.TitledSpecial {
		return 0
	}
	if p.Season == 0 {
		span := ParseSeasonSpan(name)
		if span.From == 0 && !span.Complete {
			return 0
		}
	}
	names := append([]string{show.Title, show.OriginalTitle}, show.Aliases...)
	if OtherYear(p.TitleYear, show.Year, names...) {
		return p.TitleYear
	}
	return 0
}
