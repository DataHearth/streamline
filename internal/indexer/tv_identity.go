package indexer

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/datahearth/streamline/ent"
)

var (
	tvReleaseGroup = regexp.MustCompile(`^(\s*\[[^\]]+\])+\s*`)
	tvReleaseYear  = regexp.MustCompile(`^(19\d{2}|20\d{2})(?: |$)`)
	// Some trackers place the series year just after the episode number.
	// Require a technical tag or the end of the name there, so the first
	// word of an episode title ("2001 A Space Odyssey") is not a series year.
	tvYearAfterNumber = regexp.MustCompile(`^(?:s\d{1,2}(?: ?e\d{1,3})?|\d{1,2}x\d{1,3}) (19\d{2}|20\d{2})(?:$| (?:\d{3,4}[pi]|web|webdl|webrip|bluray|bdrip|hdtv|dvdrip|x264|x265|h264|h265|hevc)(?: |$))`)
)

func tvReleaseWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

// MatchesTVReleaseIdentity rejects explicit contradictions, not absent
// evidence. The indexer's title/alias matching still decides what a release
// with no stated identity is likely to be.
func MatchesTVReleaseIdentity(r SearchResult, show *ent.TVShow) bool {
	if show.TvdbID != 0 && r.TVDBID != 0 && show.TvdbID != r.TVDBID {
		return false
	}
	imdb := imdbNumber(show.ImdbID)
	if imdb != 0 && r.IMDbID != 0 && imdb != r.IMDbID {
		return false
	}
	if show.Year == 0 {
		return true
	}

	words := tvReleaseWords(tvReleaseGroup.ReplaceAllString(r.Title, ""))
	// Consume the longest known name before inspecting the suffix. A year
	// inside a name like "Space: 1999" must not be read as release metadata.
	prefix := 0
	for _, title := range append([]string{show.Title, show.OriginalTitle}, show.Aliases...) {
		name := tvReleaseWords(title)
		if len(name) > prefix && len(name) <= len(words) && slices.Equal(words[:len(name)], name) {
			prefix = len(name)
		}
	}
	if prefix == 0 {
		return true
	}
	suffix := strings.Join(words[prefix:], " ")
	// A date after the show name is the episode's air date, not the year
	// the series premiered.
	if tvEpisodeDate.MatchString(suffix) {
		return true
	}
	m := tvReleaseYear.FindStringSubmatch(suffix)
	if m == nil {
		m = tvYearAfterNumber.FindStringSubmatch(suffix)
	}
	if m == nil {
		return true
	}
	year, _ := strconv.Atoi(m[1])
	return year == int(show.Year)
}

var tvEpisodeDate = regexp.MustCompile(`^(?:19|20)\d{2} (?:0?[1-9]|1[0-2]) (?:0?[1-9]|[12]\d|3[01])(?: |$)`)

// FilterTVReleaseIdentity preserves indexer order and leaves its slice intact.
func FilterTVReleaseIdentity(results []SearchResult, show *ent.TVShow) []SearchResult {
	return slices.DeleteFunc(slices.Clone(results), func(r SearchResult) bool {
		return !MatchesTVReleaseIdentity(r, show)
	})
}
