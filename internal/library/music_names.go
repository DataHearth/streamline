package library

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/datahearth/streamline/ent"
)

// ArtistNames is every name a release may credit the artist under: its name,
// its MusicBrainz sort name read forwards, then its aliases. A sort name is
// written in Latin script whatever the name's own, so 星野源's "Hoshino, Gen"
// is the "Gen Hoshino" a release outside Japan carries.
func ArtistNames(a *ent.Artist) []string {
	names := []string{a.Name}
	sort := a.SortName
	// A name holding a comma of its own ("Earth, Wind & Fire") is its own
	// sort name, and is not a "Last, First".
	if last, first, ok := strings.Cut(sort, ", "); ok && sort != a.Name &&
		!strings.Contains(first, ",") {
		sort = first + " " + last
	}
	for _, n := range append([]string{sort}, a.Aliases...) {
		if n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	return withCyrillicSpellings(names)
}

// TrackTitles is every title a file of the track may state: its own, then
// the ones its recording carries on the album's other-script releases.
func TrackTitles(t *ent.Track) []string {
	return append([]string{t.Title}, t.Aliases...)
}

// TrackTitleIs reports whether title names the track: TrackTitlesMatch
// against any of the track's titles. Importing a file and re-hydrating an
// album onto another edition both ask it, so a file the importer places on a
// track keeps that track when the album changes edition.
func TrackTitleIs(t *ent.Track, title string) bool {
	return slices.ContainsFunc(TrackTitles(t), func(own string) bool {
		return TrackTitlesMatch(own, title)
	})
}

// TrackTitleAgrees is TitlePrefixMatches against any of the track's titles,
// a guest credit in either set aside and both spelled alike as
// TrackTitlesMatch does. An "(Intro)" opening either title is set aside too:
// it says what the track is, not which one, so it never finds a track.
func TrackTitleAgrees(t *ent.Track, title string) bool {
	title = stripIntro(title)
	return slices.ContainsFunc(TrackTitles(t), func(own string) bool {
		return spellingsAlso(stripIntro(own), title, func(own, title string) bool {
			return TitlePrefixMatches(own, title) ||
				TitlePrefixMatches(StripFeaturing(own), StripFeaturing(title))
		})
	})
}

// TrackTitlesMatch is TitleMatchesStrict for two track titles, which also
// match once a guest credit written into either is set aside: MusicBrainz
// moves a guest between a track's title and its artist credit, and a store or
// a tagger writes it into the title ("One Step Closer (feat. Jonathan Davis)
// (Live Projekt Revolution 2004)" against "One Step Closer (live Projekt
// Revolution 2004)"). An English contraction equals the words it stands for
// ("You're Fighting" and "You Are Fighting"), and a title equals its other
// spelling (spellAlike).
func TrackTitlesMatch(a, b string) bool {
	return spellingsAlso(a, b, func(a, b string) bool {
		if TitleMatchesStrict(a, b) {
			return true
		}
		fa, fb := StripFeaturing(a), StripFeaturing(b)
		return (fa != a || fb != b) && TitleMatchesStrict(fa, fb)
	})
}

// contractions spells out the English contractions that have one reading. "'d"
// (had, would) and a noun's "'s" (a possessive) have two, so they stay.
var contractions = []struct {
	short *regexp.Regexp
	long  string
}{
	{regexp.MustCompile(`(?i)\bwon['’‘]t\b`), "will not"},
	{regexp.MustCompile(`(?i)\bshan['’‘]t\b`), "shall not"},
	{regexp.MustCompile(`(?i)\bcan['’‘]t\b`), "can not"},
	{
		regexp.MustCompile(
			`(?i)\b(are|could|did|do|does|had|has|have|is|might|must|need|should|was|were|would)n['’‘]t\b`,
		),
		"$1 not",
	},
	{regexp.MustCompile(`(?i)\b(i)['’‘]m\b`), "$1 am"},
	{regexp.MustCompile(`(?i)\b(you|we|they)['’‘]re\b`), "$1 are"},
	{
		regexp.MustCompile(
			`(?i)\b(i|you|he|she|it|we|they|that|there|who)['’‘]ll\b`,
		), "$1 will",
	},
	{
		regexp.MustCompile(
			`(?i)\b(i|you|we|they|could|should|would|might|must)['’‘]ve\b`,
		), "$1 have",
	},
	{regexp.MustCompile(`(?i)\blet['’‘]s\b`), "let us"},
	{
		regexp.MustCompile(
			`(?i)\b(it|he|she|that|there|here|what|where|who|how)['’‘]s\b`,
		), "$1 is",
	},
}

func spellContractions(s string) string {
	for _, c := range contractions {
		s = c.short.ReplaceAllString(s, c.long)
	}
	return s
}

// spellingsAlso answers match for the two titles as they are, then with their
// contractions spelled out, then in one spelling (spellAlike). The plain
// comparison comes first and stays: it is what matches a "Dont" written
// without its apostrophe.
func spellingsAlso(a, b string, match func(a, b string) bool) bool {
	if match(a, b) {
		return true
	}
	ca, cb := spellContractions(a), spellContractions(b)
	if (ca != a || cb != b) && match(ca, cb) {
		return true
	}
	sa, sb := spellAlike(ca), spellAlike(cb)
	return (sa != ca || sb != cb) && match(sa, sb)
}

// typedLetters is how a German umlaut and a multiplication sign are typed
// without their key. The umlaut read as its bare letter ("Hörst", "Horst") is
// the plain comparison's.
var typedLetters = strings.NewReplacer(
	"ä", "ae", "ö", "oe", "ü", "ue", "Ä", "Ae", "Ö", "Oe", "Ü", "Ue", "×", "x",
)

// spellAlike writes a title's typedLetters out and its numbers up to twelve in
// words: in figures "One" would be a prefix of "Ten".
func spellAlike(s string) string {
	s = typedLetters.Replace(norm.NFC.String(s))
	return numberFigure.ReplaceAllStringFunc(s, func(n string) string {
		return numberNames[n]
	})
}

// introLabel is the "(Intro)" a release writes before a title.
var introLabel = regexp.MustCompile(`(?i)^\s*[\[(]\s*intro\s*[\])]\s*`)

// stripIntro is title without its introLabel, else title as it is.
func stripIntro(title string) string {
	if bare := introLabel.ReplaceAllString(title, ""); bare != "" {
		return bare
	}
	return title
}

// ClosestTrack is the track whose title is a small spelling difference away
// from title (a typo, a dropped letter), nil when none is or two are equally
// near. A guess to offer a person, never a match: titles that differ by a
// number ("Part 1", "Part 2") are not close, though one may spell it out
// ("Keeper of the 7 Keys").
func ClosestTrack(tracks []*ent.Track, title string) *ent.Track {
	title = digitWords(spellContractions(StripFeaturing(StripStoreLabel(title))))
	var closest *ent.Track
	best, tied := 0, false
	for _, t := range tracks {
		near := -1
		for _, own := range TrackTitles(t) {
			d, ok := titleDistance(
				digitWords(spellContractions(StripFeaturing(own))), title,
			)
			if ok && (near < 0 || d < near) {
				near = d
			}
		}
		switch {
		case near < 0:
		case closest == nil || near < best:
			closest, best, tied = t, near, false
		case near == best:
			tied = true
		}
	}
	if tied {
		return nil
	}
	return closest
}

// titleDistance is the edit distance of two normalized titles, ok only when it
// is at most a fifth of the longer one and both hold the same digits.
func titleDistance(a, b string) (int, bool) {
	na, nb := normalizePair(a, b)
	if na == "" || nb == "" || digitsOf(na) != digitsOf(nb) {
		return 0, false
	}
	ra, rb := []rune(na), []rune(nb)
	row := make([]int, len(rb)+1)
	for j := range row {
		row[j] = j
	}
	for i, x := range ra {
		diagonal := row[0]
		row[0] = i + 1
		for j, y := range rb {
			cost := diagonal
			if x != y {
				cost++
			}
			diagonal = row[j+1]
			row[j+1] = min(cost, row[j]+1, diagonal+1)
		}
	}
	d := row[len(rb)]
	return d, 5*d <= max(len(ra), len(rb))
}

// numberWord and numberFigure are the English numbers a title spells out or
// writes as a digit.
var (
	numberWord = regexp.MustCompile(
		`(?i)\b(one|two|three|four|five|six|seven|eight|nine|ten|eleven|twelve)\b`,
	)
	wordNumbers = map[string]string{
		"one": "1", "two": "2", "three": "3", "four": "4", "five": "5",
		"six": "6", "seven": "7", "eight": "8", "nine": "9", "ten": "10",
		"eleven": "11", "twelve": "12",
	}
	numberFigure = regexp.MustCompile(`\b(?:[1-9]|1[0-2])\b`)
	numberNames  = func() map[string]string {
		names := make(map[string]string, len(wordNumbers))
		for name, figure := range wordNumbers {
			names[figure] = name
		}
		return names
	}()
)

func digitWords(s string) string {
	return numberWord.ReplaceAllStringFunc(s, func(w string) string {
		return wordNumbers[strings.ToLower(w)]
	})
}

func digitsOf(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsDigit(r) {
			return r
		}
		return -1
	}, s)
}

var (
	// featuringBracket is a guest credit in brackets anywhere in a title:
	// "(feat. X)", "[ft X]", "(featuring X)".
	featuringBracket = regexp.MustCompile(
		`(?i)\s*[\[(]\s*(?:feat\.?|ft\.?|featuring)\s[^\[\]()]*[\])]`,
	)
	// featuringBare is a guest credit outside brackets, up to the next
	// bracket or the end: "Song feat. X (Live)". Only the spellings that
	// cannot be a word of a title ("Little Feat") are read here.
	featuringBare = regexp.MustCompile(
		`(?i)\s+(?:feat\.|ft\.|featuring)\s+[^\[\]()]+`,
	)
)

// StripFeaturing is title without the guest credit written into it, else
// title as it is.
func StripFeaturing(title string) string {
	bare := featuringBracket.ReplaceAllString(title, "")
	bare = strings.TrimSpace(featuringBare.ReplaceAllString(bare, " "))
	if bare == "" {
		return title
	}
	return bare
}

// AlbumTitles is every title a release of the album may carry: its own, then
// the aliases MusicBrainz lists for it.
func AlbumTitles(a *ent.Album) []string {
	titles := []string{a.Title}
	for _, t := range a.Aliases {
		if !slices.Contains(titles, t) {
			titles = append(titles, t)
		}
	}
	return withCyrillicSpellings(titles)
}

// withCyrillicSpellings adds, after the names, the other Latin spellings of
// each one written in Cyrillic.
func withCyrillicSpellings(names []string) []string {
	for _, n := range slices.Clone(names) {
		for _, spelled := range cyrillicSpellings(n) {
			if !slices.Contains(names, spelled) {
				names = append(names, spelled)
			}
		}
	}
	return names
}

// LatinAlbumQuery is the artist name and album title to query indexers with
// beside the stored ones, when either is not written in Latin script and the
// library holds a Latin name for it: trackers outside the name's own country
// file "星野源" under "Gen Hoshino" and "Сказка" under "Skazka", and several
// drop the characters they cannot index and search on what is left. A part
// with no Latin name stays as it is.
func LatinAlbumQuery(artist *ent.Artist, a *ent.Album) (string, string, bool) {
	name := latinName(ArtistNames(artist))
	title := latinName(AlbumTitles(a))
	return name, title, name != artist.Name || title != a.Title
}

// latinName is names[0] when it is in Latin script, else the first name that
// is, one without diacritics before one with them: MusicBrainz lists the
// scholarly romanization ("Fàntèxī", "triviṣa-itihāsa") beside the name
// releases carry ("Fantasy", "Sandokushi"). With no Latin name, names[0].
func latinName(names []string) string {
	if latinScript(names[0]) {
		return names[0]
	}
	for _, plain := range []bool{true, false} {
		for _, n := range names {
			if latinScript(n) && (!plain || isASCII(n)) {
				return n
			}
		}
	}
	return names[0]
}

// OtherScript reports a title that no title of the track can be compared with,
// being written in another script than all of them.
func OtherScript(t *ent.Track, title string) bool {
	return !slices.ContainsFunc(TrackTitles(t), func(own string) bool {
		return !scriptsDiffer(own, title)
	})
}

// scriptsDiffer reports two titles that cannot be compared letter by letter:
// one is written in Latin letters, the other holds none.
func scriptsDiffer(a, b string) bool {
	return latinScript(a) && noLatin(b) || latinScript(b) && noLatin(a)
}

func noLatin(s string) bool {
	letters := false
	for _, r := range s {
		if unicode.Is(unicode.Latin, r) {
			return false
		}
		letters = letters || unicode.IsLetter(r)
	}
	return letters
}

func isASCII(s string) bool {
	return strings.IndexFunc(
		s,
		func(r rune) bool { return r > unicode.MaxASCII },
	) < 0
}

func latinScript(s string) bool {
	latin := false
	for _, r := range s {
		if !unicode.IsLetter(r) {
			continue
		}
		if !unicode.Is(unicode.Latin, r) {
			return false
		}
		latin = true
	}
	return latin
}

// AlbumTitleNamed is TitleNamesSameWork against any of the album's titles.
func AlbumTitleNamed(release string, a *ent.Album) bool {
	return slices.ContainsFunc(AlbumTitles(a), func(t string) bool {
		return TitleNamesSameWork(release, t)
	})
}

// ReleaseNamesAlbum is ReleaseNamesWork under any of the artist's names and
// any of the album's titles.
func ReleaseNamesAlbum(name string, artist *ent.Artist, a *ent.Album) bool {
	for _, c := range ArtistNames(artist) {
		for _, t := range AlbumTitles(a) {
			if ReleaseNamesWork(name, c, t) {
				return true
			}
		}
	}
	return false
}

// ReleaseNamedByArtist is ReleaseNamedByCreator under any of the artist's
// names.
func ReleaseNamedByArtist(name string, artist *ent.Artist) bool {
	return slices.ContainsFunc(ArtistNames(artist), func(c string) bool {
		return ReleaseNamedByCreator(name, c)
	})
}

// ReleaseOpensOnArtist is ReleaseOpensOnCreator under any of the artist's
// names.
func ReleaseOpensOnArtist(name string, artist *ent.Artist) bool {
	return slices.ContainsFunc(ArtistNames(artist), func(c string) bool {
		return ReleaseOpensOnCreator(name, c)
	})
}
