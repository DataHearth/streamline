package library

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/tvshow"
	"github.com/datahearth/streamline/internal/utils/latin"
)

var (
	titleNonAlnum    = regexp.MustCompile(`[^a-z0-9]+`)
	titleLatinLetter = regexp.MustCompile(`[a-z]`)
	// A letter of any script but Latin: "not (a non-letter or a Latin one)".
	titleOtherScript = regexp.MustCompile(`[^\P{L}\p{Latin}]`)
	// An accent goes where a release name would not spell it; in other
	// scripts a mark is part of its letter (が is か plus a voicing mark).
	titleAccent      = regexp.MustCompile(`([\p{Latin}\p{Greek}\p{Cyrillic}])\p{M}+`)
	titleNonLetter   = regexp.MustCompile(`[^\p{L}\p{N}\p{M}]+`)
	titleArticleHead = regexp.MustCompile(`^(the|a|an)`)
	// TVDB disambiguates same-named shows inside the title string itself
	// ("Foundation (2021)"), so the year has to come off before comparing or
	// the disambiguated entry never equals the folder it belongs to.
	titleYearSuffix = regexp.MustCompile(`\s*\((?:19|20)\d{2}\)\s*$`)
)

// normalizeTitle lowercases, strips non-alphanumerics, and strips a leading
// article ("the"/"a"/"an") for tolerant title comparison (e.g. "The Batman" vs
// "the.batman" vs "Batman").
//
// NFD is what makes an accented library title comparable to a scene release,
// which never carries one: decomposing splits "é" into "e" plus a combining
// mark, and titleNonAlnum drops that mark like any other non-ASCII byte. The
// letters NFD leaves whole are spelled out first (latin.Spell): dropped as
// non-ASCII, "Kælan Mikla" and "Mgła" compared as "klanmikla" and "mga".
// Without it "Détective Conan" would normalize to "dtectiveconan" and match
// none of its own releases, so preferTitleMatches would find nothing to prefer
// and fall back to handing the whole result set to the season-pack grabber.
//
// A title with no Latin letter at all ("Сказка", "進撃の巨人") keeps the
// letters of its own script, Cyrillic romanized so that it equals the
// "Skazka" a scene release writes. A title holding any Latin letter is
// reduced to those: a tracker's "Левиафан / Leviathan" has to stay equal to
// "Leviathan". normalizePair is what compares two names that both hold
// another script.
func normalizeTitle(s string) string {
	s = titleYearSuffix.ReplaceAllString(s, "")
	s = latin.Spell(strings.ToLower(norm.NFD.String(s)))
	if titleLatinLetter.MatchString(s) {
		s = titleNonAlnum.ReplaceAllString(s, "")
	} else {
		s = foldAllScripts(s)
	}
	s = titleArticleHead.ReplaceAllString(s, "")
	return s
}

func foldAllScripts(s string) string {
	s = cyrillicToLatin.Replace(titleAccent.ReplaceAllString(s, "$1"))
	return titleNonLetter.ReplaceAllString(s, "")
}

// normalizeAllScripts is normalizeTitle keeping every script's letters,
// whatever the title holds.
func normalizeAllScripts(s string) string {
	s = titleYearSuffix.ReplaceAllString(s, "")
	s = latin.Spell(strings.ToLower(norm.NFD.String(s)))
	return titleArticleHead.ReplaceAllString(foldAllScripts(s), "")
}

// normalizePair normalizes two names for comparison with each other. When
// both hold letters of another script they are compared on every letter:
// reduced to their Latin ones, "患者A" was "a" and "勇気のReason" was
// "reason", equal to any release spelling that fragment. When either is
// Latin alone the other is read by its Latin letters, which is what keeps a
// two-script release name equal to the Latin title it carries.
func normalizePair(a, b string) (string, string) {
	if titleOtherScript.MatchString(a) && titleOtherScript.MatchString(b) {
		return normalizeAllScripts(a), normalizeAllScripts(b)
	}
	return normalizeTitle(a), normalizeTitle(b)
}

// cyrillicToLatin is the common English romanization ("zh", "ya", "kh"), the
// one a Cyrillic name is compared under; cyrillicSpellings covers the others.
// Runs after NFD, where й and ё are и and е plus a combining mark.
var cyrillicToLatin = strings.NewReplacer(
	"а", "a", "б", "b", "в", "v", "г", "g", "д", "d", "е", "e", "ж", "zh",
	"з", "z", "и", "i", "к", "k", "л", "l", "м", "m", "н", "n", "о", "o",
	"п", "p", "р", "r", "с", "s", "т", "t", "у", "u", "ф", "f", "х", "kh",
	"ц", "ts", "ч", "ch", "ш", "sh", "щ", "shch", "ъ", "", "ы", "y", "ь", "",
	"э", "e", "ю", "yu", "я", "ya", "і", "i", "є", "e", "ґ", "g",
)

// cyrillicScientific is the scholarly romanization as a release name carries
// it, its carons dropped: "Сладкая жизнь" is uploaded as "Sladkaja_žizn".
// cyrillicLookalike is the Latin letter or digit each Cyrillic letter looks
// like, for the names typed on a Latin keyboard: "СКАЗКА" as "CKA3KA".
var (
	cyrillicScientific = strings.NewReplacer(
		"а", "a", "б", "b", "в", "v", "г", "g", "д", "d", "е", "e", "ё", "e",
		"ж", "z", "з", "z", "и", "i", "й", "j", "к", "k", "л", "l", "м", "m",
		"н", "n", "о", "o", "п", "p", "р", "r", "с", "s", "т", "t", "у", "u",
		"ф", "f", "х", "h", "ц", "c", "ч", "c", "ш", "s", "щ", "sc", "ъ", "",
		"ы", "y", "ь", "", "э", "e", "ю", "ju", "я", "ja", "і", "i", "є", "je",
	)
	cyrillicLookalike = strings.NewReplacer(
		"а", "a", "в", "b", "е", "e", "з", "3", "к", "k", "м", "m", "н", "h",
		"о", "o", "р", "p", "с", "c", "т", "t", "у", "y", "х", "x", "ч", "4",
		"б", "6", "і", "i",
	)
	cyrillicLetter = regexp.MustCompile(`\p{Cyrillic}`)
)

// cyrillicSpellings is a Cyrillic name under the Latin spellings a release
// may carry besides the common romanization: the scholarly one, and its
// look-alike letters when every letter has one. Nothing for a name with no
// Cyrillic in it.
func cyrillicSpellings(s string) []string {
	s = strings.ToLower(norm.NFC.String(s))
	if !cyrillicLetter.MatchString(s) {
		return nil
	}
	out := []string{cyrillicScientific.Replace(s)}
	if alike := cyrillicLookalike.Replace(s); !cyrillicLetter.MatchString(alike) {
		out = append(out, alike)
	}
	return out
}

// TitleComparable reports whether a title survives normalization: one made of
// punctuation alone ("!!!") normalizes to nothing and can be compared to no
// other.
func TitleComparable(s string) bool { return normalizeAllScripts(s) != "" }

// TitleMatches reports whether two titles are equal after normalization.
func TitleMatches(a, b string) bool {
	return ampersandAlso(a, b, func(a, b string) bool {
		na, nb := normalizePair(a, b)
		return na == nb
	})
}

// TitleMatchesStrict is TitleMatches for callers deciding whether two names
// denote the same thing: a name that normalizes to nothing ("!!!") matches
// nothing, where TitleMatches would call two of them equal.
func TitleMatchesStrict(a, b string) bool {
	return ampersandAlso(a, b, func(a, b string) bool {
		na, nb := normalizePair(a, b)
		return na != "" && na == nb
	})
}

// ampersandAlso answers match for the two names as they are, then with "&"
// read as "and" on both. Normalizing drops the one and keeps the other, so
// "Law & Order" never equalled the "Law.and.Order" every release of it is
// named. The plain comparison comes first and stays: it is what matches a
// name that leaves the "&" out altogether ("Law.Order").
func ampersandAlso(a, b string, match func(a, b string) bool) bool {
	if match(a, b) {
		return true
	}
	if !strings.Contains(a, "&") && !strings.Contains(b, "&") {
		return false
	}
	and := func(s string) string { return strings.ReplaceAll(s, "&", " and ") }
	return match(and(a), and(b))
}

// TitleMatchesAny reports whether title equals name or any of alts after
// normalization. alts are alternate names for the same work (TVDB aliases and
// translations), which is the only way a romaji folder name reaches an entry
// TVDB stores under its English title.
func TitleMatchesAny(title, name string, alts []string) bool {
	if TitleMatches(title, name) {
		return true
	}
	for _, a := range alts {
		if TitleMatches(title, a) {
			return true
		}
	}
	return false
}

// TitlePrefixMatches reports whether one normalized title starts with the
// other, both being non-empty. It is a weaker signal than TitleMatches and is
// only used to rank candidates, never to confirm one.
func TitlePrefixMatches(a, b string) bool {
	na, nb := normalizePair(a, b)
	if na == "" || nb == "" {
		return false
	}
	return strings.HasPrefix(na, nb) || strings.HasPrefix(nb, na)
}

// titleTagSuffix matches what may sit between a release's parsed title and the
// show it names while still leaving it the same show: the tags extractTitle
// could not cut. Normalization has already stripped the separators, hence the
// repetition — "Breaking Bad COMPLETE MULTI" leaves "completemulti".
//
// The list is deliberately short. A word that is not on it is treated as part
// of the title, so a release naming a longer work is refused; adding a word
// that can distinguish two works would let that release match again.
var titleTagSuffix = regexp.MustCompile(
	`^(?:complet|complete|integral|integrale|multi|french|truefrench|` +
		`vostfr|vff|vf|vo|uncut|extended|remastered|repack|proper)+$`,
)

// TitleNamesSameWork reports whether a release title names the same work as
// title. It is the confirming counterpart to TitlePrefixMatches, which a
// caller that grabs unattended cannot use: a prefix is shared by every longer
// work built on the same name, and bare prefix tolerance handed eight
// "Narcos Mexico" episodes to Narcos' season 2.
//
// The two directions are not the same question, so they get different answers.
// What a *release* carries beyond the title is either a tag the parser could
// not cut ("Breaking Bad COMPLETE") or the rest of another work's name
// ("Narcos Mexico"), and only the first is allowed. What a *library entry*
// carries beyond the release is the provider's disambiguating subtitle, which
// releases routinely drop — TMDB's "… Infinity Castle Chapter 1: The Return of
// Akaza" against a tracker's "… Infinity Castle" — so that direction stays
// tolerant. It leaves a release named for the shorter work matching the longer
// one, which is the only reading that reaches a title held under a fuller
// name.
func TitleNamesSameWork(release, title string) bool {
	return ampersandAlso(release, title, func(release, title string) bool {
		nr, nt := normalizePair(release, title)
		if nr == "" || nt == "" {
			return false
		}
		if strings.HasPrefix(nt, nr) {
			return true
		}
		rest, found := strings.CutPrefix(nr, nt)
		return found && titleTagSuffix.MatchString(rest)
	})
}

// minSpecialTitleChars is the shortest special title a release is matched
// by, counted in characters on its compared words: the alias harvest's floor
// (internal/metadata/aliases.go) for the same reason, a short common word
// matching most of a show's releases.
const minSpecialTitleChars = 4

var (
	// squareTagRe is a bracketed tag, which in a release name is never part
	// of a title: a fansub group, a resolution, a checksum.
	squareTagRe = regexp.MustCompile(`\[[^\]]*\]`)
	yearWordRe  = regexp.MustCompile(`^(?:19|20)\d{2}$`)
	digitsRe    = regexp.MustCompile(`^\d+$`)
	// wordGlue closes an apostrophe up, as release names do ("Bakers"), and
	// spells the ampersand out.
	wordGlue = strings.NewReplacer("'", "", "’", "", "&", " and ")

	numberWords = map[string]string{
		"one": "1", "two": "2", "three": "3", "four": "4", "five": "5",
		"six": "6", "seven": "7", "eight": "8", "nine": "9", "ten": "10",
	}
	// specialMarkers are the words a release may put between the show and a
	// special's title, with or without a number after them ("OAD 01 - Title").
	specialMarkers = map[string]bool{
		"special": true, "ova": true, "oav": true, "oad": true,
	}
	// genericSpecialWords name no special in particular: a title made of
	// them, numbers and release tags ("Episode 3", "Pilot", "Extras",
	// "Recap", "Behind the Scenes") is carried by too many releases to match
	// on. They name a kind of special, and a show's releases of that kind
	// are many: a recap of every season, a trailer of every film.
	//
	// A title is generic when every word of it is, so a phrase is listed
	// word by word, its joining words included ("making", "of"; "behind",
	// "the", "scenes"), and a title needs one word outside the list to be
	// matched ("Behind the Line", "The Making of Harbor Watch").
	genericSpecialWords = map[string]bool{
		"episode": true, "part": true, "chapter": true, "ova": true,
		"oav": true, "oad": true, "pilot": true, "extra": true,
		"extras": true, "bonus": true, "trailer": true, "trailers": true,
		"teaser": true, "teasers": true, "promo": true, "promos": true,
		"preview": true, "previews": true, "recap": true, "recaps": true,
		"interview": true, "interviews": true, "featurette": true,
		"featurettes": true, "deleted": true, "scenes": true,
		"making": true, "behind": true, "of": true, "the": true,
	}
)

// titleWords splits a title into the words it is compared by: lowercased,
// accents and apostrophes dropped, "&" read as "and", a number as its digits
// whether spelled out or zero-padded, and "part" dropped before a number, so
// "Part One", "Part 01" and "(1)" are the same word.
func titleWords(s string) []string {
	s = latin.Spell(strings.ToLower(norm.NFD.String(s)))
	words := splitWords(wordGlue.Replace(titleAccent.ReplaceAllString(s, "$1")))
	for i, w := range words {
		if n, ok := numberWords[w]; ok {
			words[i] = n
		} else if digitsRe.MatchString(w) && len(w) > 1 {
			words[i] = strings.TrimLeft(w[:len(w)-1], "0") + w[len(w)-1:]
		}
	}
	out := make([]string, 0, len(words))
	for i, w := range words {
		if (w == "part" || w == "pt") && i+1 < len(words) &&
			digitsRe.MatchString(words[i+1]) {
			continue
		}
		out = append(out, w)
	}
	return out
}

// sansArticle drops a leading article, a whole word: "Avra" keeps its A.
func sansArticle(words []string) []string {
	if len(words) > 1 &&
		(words[0] == "the" || words[0] == "a" || words[0] == "an") {
		return words[1:]
	}
	return words
}

// titleCore drops what a release and the library add to the end of a
// special's title independently of each other: the word "special", the tags
// titleTagSuffix knows and one year ("Polar" / "Polar Special", "The
// Reunion" / "The Reunion Extended 2012"). The first word always stays.
func titleCore(words []string) []string {
	year := false
	for n := len(words); n > 1; n-- {
		switch last := words[n-1]; {
		case last == "special" || titleTagSuffix.MatchString(last):
		case !year && yearWordRe.MatchString(last):
			year = true
		default:
			return words[:n]
		}
	}
	return words[:min(len(words), 1)]
}

// trailingYear is the year titleCore drops, empty without one.
func trailingYear(words []string) string {
	for _, w := range words[len(titleCore(words)):] {
		if yearWordRe.MatchString(w) {
			return w
		}
	}
	return ""
}

// cutWords returns words past prefix, false when they do not start with it.
func cutWords(words, prefix []string) ([]string, bool) {
	if len(words) < len(prefix) || !slices.Equal(words[:len(prefix)], prefix) {
		return nil, false
	}
	return words[len(prefix):], true
}

// showWords is a show's name as a release spells it: no year suffix, no
// leading article.
func showWords(show string) []string {
	return sansArticle(titleWords(titleYearSuffix.ReplaceAllString(show, "")))
}

// specialWords is a special's title as a release spells it: less a repeat of
// the show's name ("Car Club: Polar Special") and a leading article. nil for
// a title that names nothing: the show's own name, or a titleCore under
// minSpecialTitleChars or made of generic words, numbers and release tags
// only, in one word ("Extended", "Recap"), in two written as one
// ("Blu-ray") or in several ("Behind the Scenes").
func specialWords(special string, show []string) []string {
	w := sansArticle(titleWords(special))
	if rest, ok := cutWords(w, show); ok {
		w = sansArticle(rest)
	}
	core := titleCore(w)
	joined := strings.Join(core, "")
	if utf8.RuneCountInString(joined) < minSpecialTitleChars ||
		isNonGroupTag(joined) ||
		!slices.ContainsFunc(core, func(t string) bool {
			return !genericSpecialWords[t] && !isNonGroupTag(t)
		}) {
		return nil
	}
	return w
}

// seasonMark stands for the season token in releaseWords. splitWords never
// yields it, so no title word is ever taken for it.
const seasonMark = "\x00"

// seasonTokenRes are the regexes Parse reads a season token with, in the
// order it tries them: the token is cut out whatever its spelling ("S00E05",
// "S00.E05", "S00 - 05", "Season 0 Episode 5", "S05").
var seasonTokenRes = []*regexp.Regexp{
	seasonEpRe, specialEpRe, seasonPackRe, longSeasonRe,
}

// versionRe is the version a dashed special number may carry (05v2).
var versionRe = regexp.MustCompile(`^v\d`)

// releaseWords is a release name's words up to its first technical tag, the
// container extension and every bracketed tag left out, and its season token,
// however it is spelled, as one seasonMark. The release group is not cut:
// with no technical tag before it, it reads as one more word.
func releaseWords(release string) []string {
	if i := strings.LastIndex(release, "."); i > 0 &&
		mediaExtensions[strings.ToLower(release[i+1:])] {
		release = release[:i]
	}
	release = squareTagRe.ReplaceAllString(release, " ")
	release = release[:techIndex(release)]
	for _, re := range seasonTokenRes {
		m := re.FindStringSubmatchIndex(release)
		if m == nil {
			continue
		}
		// The token ends with its last number: specialEpRe and seasonPackRe
		// match a character or a word past it.
		end := m[1]
		if last := slices.Max(m[2:]); last >= 0 {
			end = last
		}
		if versionRe.MatchString(release[end:]) {
			end += 2
		}
		words := titleWords(release[:m[0]])
		words = append(words, seasonMark)
		return append(words, titleWords(release[end:])...)
	}
	return titleWords(release)
}

// Special is one of a show's specials as a release is matched against it:
// its title and the year it aired, 0 for a special with no air date.
type Special struct {
	Title string
	Year  uint16
}

// SpecialSet is the specials NamesSpecial picks among, with the year the
// show premiered (0 when unknown), which a release may carry after the
// show's name whatever year the special aired.
type SpecialSet struct {
	ShowYear uint16
	Specials []Special
}

// NamesSpecial returns which of set's specials a release names by its title:
// "Harbor.Watch.2005.The.Day.of.the.Storm.1080p", the way most specials are
// released. -1 when it names none, or no single one. Unattended grabs trust
// the answer, so titles are compared word for word, never by prefix or
// substring.
//
// The name must open with one of shows (the library's titles and aliases),
// then may carry a year, a season token and specialMarkers. The year must be
// one a name states as its "(year)" suffix, when any does: another show of
// the same name is not this one's. With none stated it is the show's when it
// is the set's ShowYear, and otherwise dates the special, so it must be the
// year the special aired (yearsAgree). A release that numbers a regular
// episode or reads as a pack never passes, so the season token left is a
// special's: S00Exx under whatever number the tracker gave it, SxxE00, or the
// season a titled special is filed under. What follows, up to the first
// technical tag, is the title (pickTitle): a word after it ("Trailer", "Part
// 2") or before it ("Confidential") is another release.
func NamesSpecial(release string, shows []string, set SpecialSet) int {
	if p := Parse(release); (p.Season > 0 && p.Episode > 0) ||
		ParseSeasonSpan(release) != (SeasonSpan{}) {
		return -1
	}
	words := sansArticle(releaseWords(release))
	stated := statedYears(shows)
	for _, show := range shows {
		sw := showWords(show)
		tail, ok := cutWords(words, sw)
		if len(sw) == 0 || !ok {
			continue
		}
		lead := ""
		if len(tail) > 0 && yearWordRe.MatchString(tail[0]) {
			switch {
			case len(stated) > 0:
				if !slices.Contains(stated, tail[0]) {
					continue
				}
			case tail[0] != yearWord(set.ShowYear):
				lead = tail[0]
			}
			tail = tail[1:]
		}
		if len(tail) > 0 && tail[0] == seasonMark {
			tail = tail[1:]
		}
		if i := pastMarkers(tail, set.Specials, sw, lead); i >= 0 {
			return i
		}
	}
	return -1
}

// yearWord is a year as releaseWords spells it, empty for 0.
func yearWord(year uint16) string {
	if year == 0 {
		return ""
	}
	return strconv.Itoa(int(year))
}

// statedYears is every year shows state as a "(year)" suffix.
func statedYears(shows []string) []string {
	var years []string
	for _, show := range shows {
		if m := titleYearSuffix.FindString(show); m != "" {
			years = append(years, yearRe.FindString(m))
		}
	}
	return years
}

// pastMarkers picks the special tail spells (pickTitle), as it stands or past
// leading specialMarkers: a title is free to open with one itself ("Special
// Delivery"), so the tail is tried before each is dropped.
func pastMarkers(tail []string, specials []Special, show []string, lead string) int {
	for marker := false; ; tail = tail[1:] {
		if i, found := pickTitle(sansArticle(tail), specials, show, lead); found {
			return i
		}
		switch {
		case len(tail) > 0 && specialMarkers[tail[0]]:
			marker = true
		case marker && len(tail) > 0 && digitsRe.MatchString(tail[0]):
			marker = false
		default:
			return -1
		}
	}
}

// pickTitle picks the special whose title words spell. Titles sharing words'
// titleCore are the candidates, and the season's other specials decide
// between them: the one equal to words word for word wins ("Christmas Special
// 2012" over "Christmas Special"), else a candidate standing alone and dated
// no other year. Two exact titles, or several candidates and none exact
// ("…Christmas.Special.2011" against those two), name no single special:
// found with -1, so no shorter reading is tried. So does a pick the release
// dates another year than it aired (yearsAgree).
func pickTitle(
	words []string, specials []Special, show []string, lead string,
) (index int, found bool) {
	core := titleCore(words)
	year := trailingYear(words)
	var exact, candidates []int
	otherYear := false
	for i, sp := range specials {
		tw := specialWords(sp.Title, show)
		if tw == nil || !slices.Equal(titleCore(tw), core) {
			continue
		}
		candidates = append(candidates, i)
		if y := trailingYear(tw); y != "" && year != "" && y != year {
			otherYear = true
		}
		if slices.Equal(tw, words) {
			exact = append(exact, i)
		}
	}
	pick := -1
	switch {
	case len(candidates) == 0:
		return -1, false
	case len(exact) == 1:
		pick = exact[0]
	case len(exact) == 0 && len(candidates) == 1 && !otherYear:
		pick = candidates[0]
	}
	if pick >= 0 {
		titled := trailingYear(specialWords(specials[pick].Title, show))
		if !yearsAgree(yearWord(specials[pick].Year), titled, year, lead) {
			pick = -1
		}
	}
	return pick, true
}

// yearsAgree reports whether the years a release carries fit the special
// picked for it. Yearly specials share a title ("Christmas Special"), and the
// library often holds one of them under it while the others have titles of
// their own, so a release dated another year is another special. aired is the
// special's air year and titled the year its own title ends with, each empty
// without one; trailing is the year after the release's title and lead a
// year before it that is not the show's, each empty without one.
//
// A year must be the special's exactly, not one either way: a special has one
// air date, and the neighbouring year is where the next yearly one sits. A
// year the title itself carries is the title's word, compared to the
// release's alone ("Live 2012" aired in 2013). A special with no air date
// has no year to refuse a release by.
func yearsAgree(aired, titled, trailing, lead string) bool {
	if aired == "" {
		return true
	}
	if trailing != "" && titled == "" && trailing != aired {
		return false
	}
	return lead == "" || lead == aired || lead == titled
}

// SpecialQuery is the text asked of an indexer for a special by its title:
// the show's name then the special's, each without its "(year)" suffix and
// its punctuation, the show's name said once. Empty when the title names
// nothing (specialWords), which would ask for the show alone.
func SpecialQuery(show, special string) string {
	plain := func(s string) []string {
		return splitWords(apostrophes.Replace(
			titleYearSuffix.ReplaceAllString(s, ""),
		))
	}
	sw, tw := plain(show), plain(special)
	if len(sw) == 0 || specialWords(special, showWords(show)) == nil {
		return ""
	}
	if len(tw) > len(sw) && slices.EqualFunc(tw[:len(sw)], sw, strings.EqualFold) {
		tw = tw[len(sw):]
	}
	return strings.Join(append(sw, tw...), " ")
}

var apostrophes = strings.NewReplacer("'", "", "’", "")

// ShowNames is every name a release may carry for the show.
func ShowNames(show *ent.TVShow) []string {
	return append([]string{show.Title, show.OriginalTitle}, show.Aliases...)
}

// Specials is the show's season 0 episodes.
func Specials(show *ent.TVShow) []*ent.Episode {
	for _, se := range show.Edges.Seasons {
		if se.Number == 0 {
			return se.Edges.Episodes
		}
	}
	return nil
}

// SpecialOf is the show's season 0 episode holding id, nil when id is none of
// its specials.
func SpecialOf(show *ent.TVShow, id uint32) *ent.Episode {
	for _, e := range Specials(show) {
		if e.ID == id {
			return e
		}
	}
	return nil
}

// SpecialsOf is the show's specials as NamesSpecial reads them, in the order
// Specials lists them.
func SpecialsOf(show *ent.TVShow) SpecialSet {
	set := SpecialSet{ShowYear: show.Year}
	for _, e := range Specials(show) {
		set.Specials = append(set.Specials, specialOf(e))
	}
	return set
}

// specialOf is an episode's title and the year it aired, 0 with no air date.
func specialOf(e *ent.Episode) Special {
	sp := Special{Title: e.Title}
	if !e.AirDate.IsZero() {
		sp.Year = uint16(e.AirDate.UTC().Year()) //nolint:gosec // a calendar year
	}
	return sp
}

// SpecialTitles is what a search for the show's episode id hands
// NamesSpecial: that special first, then the show's other specials. The zero
// set when id is not one of its specials.
func SpecialTitles(show *ent.TVShow, id uint32) SpecialSet {
	special := SpecialOf(show, id)
	if special == nil {
		return SpecialSet{}
	}
	set := SpecialSet{
		ShowYear: show.Year,
		Specials: []Special{specialOf(special)},
	}
	for _, other := range Specials(show) {
		if other.ID != id {
			set.Specials = append(set.Specials, specialOf(other))
		}
	}
	return set
}

// NamedSpecial is the special of the show a release names by its title
// (NamesSpecial against every special), nil for none.
func NamedSpecial(release string, show *ent.TVShow) *ent.Episode {
	if i := NamesSpecial(release, ShowNames(show), SpecialsOf(show)); i >= 0 {
		return Specials(show)[i]
	}
	return nil
}

// MatchFileEpisode resolves one file of a release to an episode of the show.
// special is the season 0 episode the release was taken for, nil for any
// other release: a file naming it by title (NamedSpecial) is that episode,
// whatever number it carries. Every other file goes by MatchEpisodeInSeason.
func MatchFileEpisode(
	name string,
	show *ent.TVShow,
	special *ent.Episode,
) (uint16, *ent.Episode) {
	if special != nil {
		if named := NamedSpecial(
			name,
			show,
		); named != nil &&
			named.ID == special.ID {
			return 0, special
		}
	}
	return MatchEpisodeInSeason(
		Parse(name), show.Edges.Seasons, show.Type == tvshow.TypeAnime,
	)
}

// MatchEpisode resolves a parsed release to an episode within the show's
// seasons. Anime packs match on absolute number; everything else on
// season+episode number. Returns nil when nothing matches.
func MatchEpisode(
	parsed ParseResult,
	seasons []*ent.Season,
	anime bool,
) *ent.Episode {
	_, ep := MatchEpisodeInSeason(parsed, seasons, anime)
	return ep
}

// MatchEpisodeInSeason is MatchEpisode plus the number of the season the match
// lives in — episodes don't carry it, and callers rendering a destination path
// need it. Returns (0, nil) when nothing matches.
func MatchEpisodeInSeason(
	parsed ParseResult,
	seasons []*ent.Season,
	anime bool,
) (uint16, *ent.Episode) {
	for _, se := range seasons {
		for _, e := range se.Edges.Episodes {
			if anime && parsed.AbsoluteNumber > 0 {
				if e.AbsoluteNumber == parsed.AbsoluteNumber {
					return se.Number, e
				}
				continue
			}
			if se.Number == parsed.Season && e.Number == parsed.Episode {
				return se.Number, e
			}
		}
	}
	// An anime group may write the absolute number in SxxExx form: TLC and
	// Tsundere-Raws both publish "The.Elusive.Samurai.S02E15" for the episode
	// TVDB numbers S02E03 (absolute 15), listing it on the indexer as S02E03
	// and naming the file inside the torrent S02E15. The parser reads a real
	// season and episode there, so AbsoluteNumber is 0 and the loop above never
	// consults it — a grab whose keep-set matched nothing then fails with
	// ErrNoWantedFiles before any client is contacted, and the episode is never
	// filled no matter how many acceptable releases exist.
	//
	// Only reached once the exact season+episode found nothing, so a season
	// that genuinely holds that episode still wins. Never for season 0: a
	// special's number counts the specials, so S00E05 is not absolute 5.
	if anime && parsed.AbsoluteNumber == 0 && parsed.Season > 0 &&
		parsed.Episode > 0 {
		for _, se := range seasons {
			for _, e := range se.Edges.Episodes {
				if e.AbsoluteNumber == parsed.Episode {
					return se.Number, e
				}
			}
		}
	}
	return 0, nil
}
