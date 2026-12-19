package indexer

import (
	"context"
	"strconv"
	"strings"
	"time"
)

type SearchResult struct {
	Title    string
	InfoURL  string
	Download string
	Size     int64
	Seeders  uint32
	// HasSeeders is false when the indexer gave no seeder count, which
	// leaves Seeders at 0 without saying nobody seeds the release.
	HasSeeders  bool
	Leechers    uint32
	Category    string
	PublishDate time.Time
	// Indexer is the configured name of the indexer this result came from.
	// Stamped by the search service during cross-indexer aggregation.
	Indexer string
	// ConfiguredIndexer is the config entry the result was fetched through,
	// stamped alongside Indexer. It differs from Indexer only behind
	// Prowlarr, where Indexer names the sub-tracker and this the Prowlarr
	// entry — the one carrying any per-indexer setting.
	ConfiguredIndexer string
	// IndexerPriority is that entry's `priority`, stamped with it. Between
	// two releases that score alike, and between two copies of one release,
	// the one from the higher-priority indexer is taken.
	IndexerPriority uint8
	// InfoHash is the v1 info hash as lowercase hex, when the indexer
	// published one or the link is a magnet; empty otherwise.
	InfoHash string

	// TMDBID/TVDBID are the provider ids the *tracker* published alongside the
	// release, not anything we asked for: Prowlarr re-emits the torznab attrs
	// on ReleaseResource, and the direct Torznab path reads the same attrs.
	//
	// Zero means the tracker said nothing — never "no match". An absent attr
	// decodes to zero exactly as an unrecorded quality condition reads as
	// unknown rather than false, and filterProviderIDs turns on that
	// distinction.
	TMDBID uint32
	TVDBID uint32
	// IMDbID is the numeric part of the tracker's IMDb id, under the same
	// zero-means-silent reading.
	IMDbID uint32

	// TitleMismatch marks a result whose name does not say it is the title
	// searched for, kept for a person to judge: an interactive search lists
	// it, and an automatic grab must not take it (rss.rankAccepted drops it).
	// Two filters set it:
	//
	//   - preferTitleMatches, on every result of a set in which nothing named
	//     the show at all. Browsing wants those — a show held under a
	//     translated title matches none of its releases — but the scope
	//     filters match on numbers alone, so a season-pack search for
	//     "Détective Conan" that nothing named came back holding
	//     The.Shield.S06 and Monk.S05, and the scorer has no way to tell
	//     those from the show it asked for.
	//   - flagSiblings, on a release of the right show numbered as the
	//     special searched for and titled as another special of the season:
	//     a tracker numbers specials its own way, so its S00E05 is often not
	//     the library's.
	//
	// namedSpecials clears it on a release naming the special by its title,
	// which confirms the show.
	//
	// The zero value is the permissive one on purpose: a result that never
	// passed through either filter (an RSS feed item, a whole-series pack)
	// carries no verdict and must not read as a rejected one.
	TitleMismatch bool
}

// NoSeeders reports a release its indexer says nobody seeds. Every automatic
// pick skips one, since it would sit in the client until it stalls; a count
// the indexer never gave is not a zero.
func (r SearchResult) NoSeeders() bool { return r.HasSeeders && r.Seeders == 0 }

// MediaKind is the library kind a search is scoped to. It decides the newznab
// category root and Prowlarr's search type — derived from whichever id
// happened to be set instead, the id-less retry in searchAll would send
// neither and keyword-search the whole catalogue.
type MediaKind uint8

const (
	KindUnknown MediaKind = iota
	KindMovie
	KindTV
	KindMusic
	KindEbook
	KindAudiobook
)

type SearchParams struct {
	Query  string
	Kind   MediaKind
	TMDBID uint32
	TVDBID uint32
	// IMDbID is the full "tt" form.
	IMDbID  string
	Season  uint16
	Episode uint16
}

// narrowed reports whether the query carries anything beyond the bare title.
// It is what makes the empty-result retry worth issuing: a query that named
// nothing else has no narrower form to fall back from.
func (p SearchParams) narrowed() bool {
	return p.TMDBID > 0 || p.TVDBID > 0 || p.IMDbID != "" || p.Season > 0
}

// imdbNumber reads the number out of an IMDb id, with or without its "tt"
// prefix; zero for anything that is not one. Trackers publish both spellings,
// and some drop the leading zeros, so ids are compared by value.
func imdbNumber(id string) uint32 {
	n, err := strconv.ParseUint(
		strings.TrimPrefix(strings.TrimSpace(id), "tt"),
		10,
		32,
	)
	if err != nil {
		return 0
	}
	return uint32(n)
}

type Client interface {
	Search(ctx context.Context, params SearchParams) ([]SearchResult, error)
	Feed(ctx context.Context) ([]SearchResult, error)
	TestConnection(ctx context.Context) error
}
