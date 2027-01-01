package metadata

import (
	"context"
	"slices"
	"strings"
	"time"
)

type MovieResult struct {
	TMDBID        uint32
	Title         string
	OriginalTitle string
	Year          uint16
	Overview      string
	PosterPath    string
}

type CastMember struct {
	// TMDBID and TVDBID are each scoped to their own provider's id space, so
	// neither is globally unique on its own; exactly one is set depending on
	// which provider supplied the entry.
	TMDBID    uint32
	TVDBID    uint32
	Name      string
	Character string
	// Job is empty for an acting credit and names the crew role otherwise;
	// Department is the provider's grouping of that role, when one is known.
	Job        string
	Department string
	ProfileURL string
	// PersonURL links to the person's page on the source provider. Empty for
	// TMDB cast (the URL is derived from TMDBID); set directly for TVDB cast.
	PersonURL string
}

type MovieDetails struct {
	MovieResult
	Genres  []string
	Runtime uint16
	// Rating is TMDB's vote average (0–10). Zero when TMDB has no votes.
	Rating           float32
	VoteCount        uint32
	Cast             []CastMember
	Tagline          string
	ReleaseDate      string // ISO yyyy-mm-dd, as TMDB returns it
	OriginalLanguage string // ISO 639-1
	IMDbID           string // "tt" + digits; empty when TMDB links none
	// Aliases are TMDB's translated and alternative titles, excluding Title and
	// OriginalTitle. A film held under its localized title equals none of the
	// releases named in another language, so matchers compare against these as
	// well — the movie counterpart of TVResult.Aliases.
	Aliases []string
}

// PersonDetails is one person's biographical record, as either provider
// supplies it. Fields a provider does not carry stay empty rather than being
// synthesised — TVDB has no equivalent of KnownFor, and neither provider
// guarantees a biography, a death date or a birthplace.
type PersonDetails struct {
	Biography string
	// KnownFor is TMDB's known_for_department ("Acting", "Directing", …).
	// Always empty for TVDB.
	KnownFor     string
	Birthday     string // ISO yyyy-mm-dd, empty when unknown
	Deathday     string // ISO yyyy-mm-dd, empty when alive or unknown
	PlaceOfBirth string
	ProfileURL   string
	IMDbID       string
	InstagramID  string
	TwitterID    string
}

type Provider interface {
	SearchMovie(
		ctx context.Context,
		query string,
		year uint16,
	) ([]MovieResult, error)
	GetMovie(ctx context.Context, tmdbID uint32) (*MovieDetails, error)
	// GetPerson returns the biographical record behind a movie cast entry's
	// TMDBID.
	GetPerson(ctx context.Context, tmdbID uint32) (*PersonDetails, error)
	// Recommendations returns TMDB's "recommended" movies for the given
	// title, capped and ordered as TMDB returns them.
	Recommendations(ctx context.Context, tmdbID uint32) ([]MovieResult, error)
	// FetchReleaseInfo reads the given region's release dates: the earliest
	// digital (TMDB type 4) one and the certification, the theatrical
	// release's when it carries one. Zero values when the region lists none.
	FetchReleaseInfo(
		ctx context.Context,
		tmdbID uint32,
		region string,
	) (ReleaseInfo, error)
}

type ReleaseInfo struct {
	Digital       *time.Time
	Certification string
}

func PosterURL(path, size string) string {
	if path == "" {
		return ""
	}
	return "https://image.tmdb.org/t/p/" + size + path
}

// TVDBArtworkURL returns an absolute URL for a TVDB image reference. TVDB image
// fields are usually already absolute; relative paths are prefixed with the
// TVDB artwork host. Empty in, empty out.
func TVDBArtworkURL(p string) string {
	if p == "" || strings.HasPrefix(p, "http") {
		return p
	}
	return "https://artworks.thetvdb.com" + p
}

// CoverArtURL returns the Cover Art Archive front-cover URL for a
// release-group. CAA redirects to the image; 404 means no art exists.
func CoverArtURL(releaseGroupMBID string) string {
	if releaseGroupMBID == "" {
		return ""
	}
	return "https://coverartarchive.org/release-group/" + releaseGroupMBID + "/front-500"
}

// ReleaseCoverArtURL is CoverArtURL for one release.
func ReleaseCoverArtURL(releaseMBID string) string {
	return "https://coverartarchive.org/release/" + releaseMBID + "/front-500"
}

// TVResult is a single TVDB search hit.
type TVResult struct {
	TVDBID        uint32
	Title         string
	OriginalTitle string // untranslated TVDB name; blank when no language override
	Year          uint16
	Network       string
	Overview      string
	PosterPath    string
	// Aliases are TVDB's alternate names for the show. A folder named in romaji
	// ("Kimetsu no Yaiba", "Shingeki no Kyojin") only ever equals the entry
	// through one of these, so matchers compare against them as well as Title.
	Aliases []string
}

// EpisodeInfo is one episode as TVDB reports it.
type EpisodeInfo struct {
	TVDBID         uint32
	SeasonNumber   uint16
	Number         uint16
	AbsoluteNumber uint16
	Title          string
	Overview       string
	AirDate        *time.Time // nil when TVDB has no date (unaired/unknown)
}

// SeasonInfo is a season summary (episodes are carried flat on TVDetails).
type SeasonInfo struct {
	Number uint16
	Name   string
}

// SeriesType mirrors the schema enum values.
type SeriesType string

const (
	SeriesStandard SeriesType = "standard"
	SeriesAnime    SeriesType = "anime"
	SeriesDaily    SeriesType = "daily"
)

// TVDetails is the full TVDB record used to seed a show + its seasons/episodes.
type TVDetails struct {
	TVResult
	Status     string // "continuing" | "ended"
	Type       SeriesType
	Creator    string
	Runtime    uint16
	Rating     float32
	Genres     []string
	Cast       []CastMember
	Seasons    []SeasonInfo
	Episodes   []EpisodeInfo
	FirstAired string // ISO yyyy-mm-dd, as TVDB returns it
	IMDbID     string // "tt" + digits; empty when TVDB links none
	// Certification is the content rating for metadata.tmdb_region, empty
	// when the region is unset or TVDB lists none for it.
	Certification string
}

// TVProvider fetches TV-series metadata. Implemented by *TVDB.
type TVProvider interface {
	SearchSeries(ctx context.Context, query string) ([]TVResult, error)
	GetSeries(ctx context.Context, tvdbID uint32) (*TVDetails, error)
	// GetSeriesCredits returns a series' top-billed actors, then its principal
	// crew. Cheaper than GetSeries: one extended-record fetch, no episode
	// pagination.
	GetSeriesCredits(ctx context.Context, tvdbID uint32) ([]CastMember, error)
	// GetEpisodeCredits returns one episode's guest stars and crew; the
	// series regulars are left to GetSeriesCredits.
	GetEpisodeCredits(
		ctx context.Context,
		episodeTVDBID uint32,
	) ([]CastMember, error)
	// GetPerson returns the biographical record behind a series cast entry's
	// TVDBID.
	GetPerson(ctx context.Context, tvdbID uint32) (*PersonDetails, error)
}

// ArtistResult is a single MusicBrainz artist search hit.
type ArtistResult struct {
	MBID     string
	Name     string
	SortName string
	// Aliases are the artist's other names, search hints left out. Only a
	// lookup by id carries them.
	Aliases        []string
	Disambiguation string
	Score          uint8
	// Type is "group" or "person"; empty for a character, an "other" and a
	// hit that states none.
	Type string
	// Genre is the highest-count tag that MusicBrainz also lists as a genre,
	// so a folksonomy tag like "seen live" never reaches the screen.
	Genre string
	// Area is the begin area and the area, joined: "Gothenburg, Sweden".
	Area string
	// Since is the year the artist began, 0 when unknown.
	Since uint16
}

// AlbumType mirrors the Album schema enum values.
type AlbumType string

const (
	AlbumTypeAlbum       AlbumType = "album"
	AlbumTypeEP          AlbumType = "ep"
	AlbumTypeSingle      AlbumType = "single"
	AlbumTypeCompilation AlbumType = "compilation"
	AlbumTypeLive        AlbumType = "live"
	AlbumTypeOther       AlbumType = "other"
)

// ReleaseGroupInfo is one release-group in an artist's discography.
type ReleaseGroupInfo struct {
	MBID        string
	Title       string
	Type        AlbumType
	ReleaseDate *time.Time // nil when MusicBrainz has no first-release-date
	// OriginalDate is the same first-release-date as MusicBrainz wrote it,
	// YYYY, YYYY-MM or YYYY-MM-DD; empty when it has none.
	OriginalDate string
}

// ReleaseGroupSearchResult is a MusicBrainz release-group search hit with its
// credited artist, used to match scanned album folders.
type ReleaseGroupSearchResult struct {
	ReleaseGroupInfo
	ArtistMBID string
	ArtistName string
	Score      uint8
}

// RecordingSearchResult is a MusicBrainz recording search hit: the
// recording, its first credited artist and the releases it is on.
type RecordingSearchResult struct {
	MBID       string
	Title      string
	Duration   uint32 // seconds, 0 when unknown
	ArtistMBID string
	ArtistName string
	Releases   []RecordingRelease
}

// RecordingRelease is one release a recording is on, by its release group.
type RecordingRelease struct {
	GroupMBID string
	// Title is the release group's, or the release's when the search left
	// the group's out.
	Title string
	Type  AlbumType
	// Date is the release's, as MusicBrainz wrote it; empty when it has none.
	Date     string
	Official bool
	// ArtistMBID is the release's first credited artist, the recording's
	// when the release names none of its own.
	ArtistMBID string
}

// PersonInfo is a credited person, with the MusicBrainz artist id when the
// relationship names one.
type PersonInfo struct {
	Name string
	MBID string
}

// TrackInfo is one track of the canonical release picked for a release-group.
type TrackInfo struct {
	MBID string // recording MBID
	// ReleaseTrackMBID is the track's own id on the canonical release.
	ReleaseTrackMBID string
	Title            string
	Disc             uint8
	Position         uint16
	Duration         uint32 // seconds, 0 when unknown
	// Artists are the artists the track is credited to, before any "feat."
	// join phrase; on a split release they differ from the album's.
	Artists []PersonInfo
	// ArtistCredit is Artists as MusicBrainz joins them ("A x B", "A & B"),
	// canonical names, no "feat." part.
	ArtistCredit string
	// Featuring are the artists credited after a "feat." join phrase.
	Featuring []PersonInfo
	// Writers are the people credited on the recorded work, each under one
	// role: composer, lyricist, writer or arranger. A person both composer
	// and lyricist appears twice.
	Writers []CreditInfo
	// Credits are the production credits of this recording itself, the
	// recording-level relations also folded into the album's Credits; and
	// Performers its performers, with the instruments played on it. Both come
	// from the heavy release call only.
	Credits    []CreditInfo
	Performers []PerformerInfo
	// Bonus is set only when MusicBrainz says so: a medium titled "bonus" or a
	// track titled "(bonus track)".
	Bonus bool
	// Aliases are the titles the recording carries on the group's releases
	// in another script.
	Aliases []string
}

// CreditInfo is one credit of an album or a track.
type CreditInfo struct {
	PersonInfo
	// Role is producer, recording, mix, mastering, artwork, conductor,
	// remixer or arranger for a production credit, and composer, lyricist,
	// writer or arranger for a writer of the work.
	Role string
}

// PerformerInfo is one performer of an album, folded over its recordings.
type PerformerInfo struct {
	PersonInfo
	Instruments []string
	// Recordings counts the recordings the person performs on, which is what
	// the guest heuristic divides by PerformerRecordings.
	Recordings int
}

// ReleaseEdition is one release of a release group, for a person choosing
// which one an album follows.
type ReleaseEdition struct {
	MBID           string
	Title          string
	Disambiguation string
	Date           string
	Country        string
	Official       bool
	Formats        []string
	Tracks         int
	Discs          int
	// Censored is a release whose disambiguation says so (censoredRe).
	Censored bool
	// Label, CatalogNumber, FrontCover and TrackList come from
	// ReleaseGroupEditions only.
	Label         string
	CatalogNumber string
	// FrontCover is a release the Cover Art Archive holds a front cover of.
	FrontCover bool
	TrackList  []EditionTrack
}

// EditionTrack is one audio track of a ReleaseEdition.
type EditionTrack struct {
	// MBID is the recording, ReleaseTrackMBID the track on this release.
	MBID             string
	ReleaseTrackMBID string
	Title            string
	Disc             uint8
	Position         uint16
	Duration         uint32
}

// ReleaseGroupDetails carries the canonical release pick and its track list.
type ReleaseGroupDetails struct {
	ReleaseGroupInfo
	// ArtistMBID and ArtistName are the first credited artist, the one an
	// album request is verified against.
	ArtistMBID  string
	ArtistName  string
	ReleaseMBID string
	// Canonical is the release MusicBrainz's listing would pick now.
	// ReleaseMBID differs from it when the edition asked for is still listed
	// under the group (EditionListed); otherwise ReleaseMBID fell back to it.
	Canonical     string
	EditionListed bool
	// Editions summarises every release listed under the group.
	Editions []ReleaseEdition
	// Barcode is the canonical release's UPC/EAN, empty when MusicBrainz has none.
	Barcode       string
	Label         string
	CatalogNumber string
	// Country is a two-letter region; XW, XE and the like are dropped.
	Country string
	// EditionDate is the canonical release's own date as MusicBrainz wrote
	// it, which can differ from the release group's first-release-date.
	EditionDate string
	// Genres are the release group's top genres by vote, at most five.
	Genres []string
	// Aliases are the group's other titles: its MusicBrainz aliases and the
	// titles of its releases that differ from its own.
	Aliases []string
	// Media is the union of the release group's physical media: cd, vinyl,
	// digital, cassette.
	Media  []string
	Studio string
	Tracks []TrackInfo
	// Credits and Performers come from the heavy release call only.
	Credits    []CreditInfo
	Performers []PerformerInfo
	// PerformerRecordings is how many recordings carry a performer
	// relationship at all.
	PerformerRecordings int
	// CreditsComplete is false when the heavy call failed and the light one
	// supplied the tracks: the album is hydrated but its credits are not.
	CreditsComplete bool
}

// Followed is the release the details were read from, as the group lists it,
// false when it does not.
func (d *ReleaseGroupDetails) Followed() (ReleaseEdition, bool) {
	i := slices.IndexFunc(d.Editions, func(e ReleaseEdition) bool {
		return e.MBID == d.ReleaseMBID
	})
	if d.ReleaseMBID == "" || i < 0 {
		return ReleaseEdition{}, false
	}
	return d.Editions[i], true
}

// ArtistMemberInfo is one member of a group.
type ArtistMemberInfo struct {
	Name        string
	MBID        string
	Instruments []string
	// FromYear and ToYear are 0 when the relationship carries no date.
	FromYear uint16
	ToYear   uint16
	// Ended is set when the relationship is over; ToYear may still be 0.
	Ended bool
}

// CoverHit is one cover-art search result.
type CoverHit struct {
	ArtistName string
	CoverURL   string
}

// CoverProvider finds album artwork outside MusicBrainz's own archive.
// Implemented by *Deezer.
type CoverProvider interface {
	// CoverByUPC returns the cover URL of the album carrying the barcode, ""
	// when the provider has none.
	CoverByUPC(ctx context.Context, barcode string) (string, error)
	// SearchCover returns the provider's first hit for the artist and album,
	// nil when there is none. Matching the hit's artist is the caller's job.
	SearchCover(ctx context.Context, artist, album string) (*CoverHit, error)
}

// ArtistDetails is the full artist record used to seed an artist and its albums.
type ArtistDetails struct {
	ArtistResult
	// Origin is the begin area and the area, joined; empty when unknown.
	Origin string
	// Genres are the artist's MusicBrainz genres, most-voted first,
	// title-cased.
	Genres  []string
	Members []ArtistMemberInfo
	// DeezerID comes from MusicBrainz's own url-rel, 0 when it has none.
	DeezerID uint32
	// WikidataID is the Q-number of the artist's Wikidata item.
	WikidataID    string
	ReleaseGroups []ReleaseGroupInfo
}

// ArtistPhotoProvider finds an artist's picture outside MusicBrainz, which has
// none. Implemented by *Deezer.
type ArtistPhotoProvider interface {
	// ArtistByID returns the artist with the provider's id, nil when it has
	// none.
	ArtistByID(ctx context.Context, id uint32) (*DeezerArtist, error)
	// SearchArtists returns the provider's first page of hits. Whether a hit
	// is the right artist is the caller's call.
	SearchArtists(ctx context.Context, name string) ([]DeezerArtist, error)
}

// Overview is an artist biography extract with the page it came from.
type Overview struct {
	Text      string
	SourceURL string
}

// ArtistLinkProvider reads what MusicBrainz links as an artist's picture,
// which is how namesakes are told apart. Implemented by *MusicBrainz.
type ArtistLinkProvider interface {
	// ArtistArt returns the Deezer page and Commons image MusicBrainz links
	// for the artist, each empty when it links none.
	ArtistArt(ctx context.Context, mbid string) (ArtistArt, error)
	// DeezerArtistShared reports whether more than one MusicBrainz artist
	// links the Deezer artist page: Deezer files namesakes under one page,
	// whose picture is only ever one of them.
	DeezerArtistShared(ctx context.Context, id uint32) (bool, error)
}

// OverviewProvider fetches artist overviews. Implemented by *Wikipedia.
type OverviewProvider interface {
	// Overviews returns the extract of the Wikidata item's article in each of
	// langs that has one; a language without an article is absent from the map.
	Overviews(
		ctx context.Context,
		wikidataID string,
		langs []string,
	) (map[string]Overview, error)
}

// PopularReleaseGroup is a release group with how many people listened to it,
// 0 when that is unknown.
type PopularReleaseGroup struct {
	MBID      string
	Listeners uint32
}

// GenrePopularityProvider finds what people listen to in a genre. Implemented
// by *ListenBrainz.
type GenrePopularityProvider interface {
	// PopularReleaseGroups returns a sample of the genre's release groups,
	// most listeners first and none twice; none for an unknown genre.
	PopularReleaseGroups(
		ctx context.Context,
		genre string,
	) ([]PopularReleaseGroup, error)
}

// MusicProvider fetches music metadata. Implemented by *MusicBrainz.
type MusicProvider interface {
	SearchArtists(ctx context.Context, query string) ([]ArtistResult, error)
	// GetArtist returns the artist plus its full release-group listing
	// (browse-paginated internally).
	GetArtist(ctx context.Context, mbid string) (*ArtistDetails, error)
	// GetReleaseGroup picks the canonical release (earliest official) and
	// returns its track list.
	GetReleaseGroup(ctx context.Context, mbid string) (*ReleaseGroupDetails, error)
	// GetReleaseGroupEdition is GetReleaseGroup following the release a person
	// chose instead of the canonical one.
	GetReleaseGroupEdition(
		ctx context.Context,
		mbid, edition string,
	) (*ReleaseGroupDetails, error)
	ReleaseGroupEditions(ctx context.Context, mbid string) ([]ReleaseEdition, error)
	// ResolveRelease returns the id MusicBrainz now answers for a release:
	// another one when it was merged, ErrNotFound when it was deleted.
	ResolveRelease(ctx context.Context, mbid string) (string, error)
	// ReleaseGroupOf returns the id and title of the release group a release
	// is filed under now, following the release's own merges; ErrNotFound
	// when the release was deleted.
	ReleaseGroupOf(
		ctx context.Context,
		releaseMBID string,
	) (mbid, title string, err error)
	SearchReleaseGroups(
		ctx context.Context,
		artist, album string,
	) ([]ReleaseGroupSearchResult, error)
	// SearchReleaseGroupsFreeText is one search over release-group titles and
	// artist credits, for a person typing rather than the scanner's exact pair.
	SearchReleaseGroupsFreeText(
		ctx context.Context,
		query string,
	) ([]ReleaseGroupSearchResult, error)
	// SearchRecordings is one search over recording titles and artist
	// credits, for a person typing.
	SearchRecordings(
		ctx context.Context,
		query string,
	) ([]RecordingSearchResult, error)
	// StudioAlbumsOfGenre returns those of the release groups that are studio
	// albums or soundtracks tagged with the genre, minus the ones it is only a
	// secondary tag of, in no useful order. mbids holds at most GenreAlbumsMax.
	StudioAlbumsOfGenre(
		ctx context.Context,
		genre string,
		mbids []string,
	) ([]ReleaseGroupSearchResult, error)
	// RecordingReleases lists the ids of every release holding the
	// recording, across release groups.
	RecordingReleases(ctx context.Context, recordingMBID string) ([]string, error)
}
