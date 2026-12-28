package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/datahearth/streamline/internal/server/restapi"
)

// The kinds of title, as every tool names them.
const (
	kindMovie      = "movie"
	kindSeries     = "series"
	kindSeason     = "season"
	kindEpisode    = "episode"
	kindArtist     = "artist"
	kindAlbum      = "album"
	kindTrack      = "track"
	kindBook       = "book"
	kindBookSeries = "book_series"
	kindPerson     = "person"
)

const (
	searchHits = 10
	// lookupHits is also the most the providers behind lookup give at once.
	lookupHits = 20
	// listCap is the most entries a list in an answer holds.
	listCap      = 50
	overviewCap  = 600
	castCap      = 5
	recentWanted = 10
)

var readers = []toolDef{
	define(everyone, mcp.Tool{
		Name: "search_library",
		Description: "Search what is in the user's library by title or name: " +
			"movies, series, episodes, music artists, albums and tracks, books " +
			"and book series (both under kind book), and cast members. At most " +
			"10 hits of each. For something not in the library, use lookup.",
		InputSchema: input[searchInput](oneOf(
			"kind", kindMovie, kindSeries, kindEpisode, kindArtist, kindAlbum,
			kindTrack, kindBook, kindPerson,
		)),
	}, searchLibrary),
	define(everyone, mcp.Tool{
		Name: "get_title",
		Description: "Get one title of the library by the id a search gave: " +
			"what it is, its status, and its files summed up. A series lists " +
			"its seasons, and with season the episodes of that one; an artist " +
			"lists its albums, an album its tracks, a book series its volumes, " +
			"each with its id.",
		InputSchema: input[titleInput](oneOf(
			"kind", kindMovie, kindSeries, kindArtist, kindAlbum, kindBook,
			kindBookSeries,
		)),
	}, getTitle),
	define(everyone, mcp.Tool{
		Name: "recently_added",
		Description: "List the titles added to the library last, newest " +
			"first, with the date each was added. A title counts from the day " +
			"it was added, which can be before its files arrived. Kind book " +
			"covers book series too.",
		InputSchema: input[recentInput](
			oneOf("kind", kindMovie, kindSeries, kindArtist, kindBook),
			between("limit", 1, listCap),
		),
	}, recentlyAdded),
	define(everyone, mcp.Tool{
		Name: "library_summary",
		Description: "Count what the whole library holds (available), still " +
			"looks for (wanted) and has on its way (downloading). Movies are " +
			"counted in movies, series in episodes, music in releases and books " +
			"in the titles on the shelf.",
	}, librarySummary),
	define(everyone, mcp.Tool{
		Name: "downloads",
		Description: "List the downloads in progress. Held means the download " +
			"finished but failed a check and waits for someone to decide in " +
			"Streamline's web interface.",
	}, downloads),
	define(everyone, mcp.Tool{
		Name: "recent_activity",
		Description: "List what happened in the library last, newest first: " +
			"titles added, releases grabbed, downloads, imports, failures. The " +
			"drift events are about a file missing from disk.",
		InputSchema: input[activityInput](between("limit", 1, listCap)),
	}, recentActivity),
	define(everyone, mcp.Tool{
		Name: "my_requests",
		Description: "List and count the requests the user filed themselves, " +
			"newest first.",
		InputSchema: input[requestsInput](oneOf(
			"status", "pending", "approved", "denied", "available",
		)),
	}, myRequests),
	define(everyone, mcp.Tool{
		Name: "lookup",
		Description: "Look up a title that may not be in the library, in the " +
			"online catalogs Streamline adds from. Each hit says whether it is " +
			"in the library already, and has the external_id that adding or " +
			"requesting it takes.",
		InputSchema: input[lookupInput](oneOf(
			"kind", kindMovie, kindSeries, kindArtist, kindAlbum, kindBook,
			kindBookSeries,
		)),
	}, lookup),
}

type hit struct {
	Kind     string     `json:"kind"`
	ID       uint32     `json:"id"`
	Title    string     `json:"title"`
	Year     uint16     `json:"year,omitempty"`
	Status   string     `json:"status,omitempty"`
	Series   string     `json:"series,omitempty"`
	SeriesID uint32     `json:"series_id,omitempty"`
	Season   *uint16    `json:"season,omitempty"`
	Episode  *uint16    `json:"episode,omitempty"`
	Artist   string     `json:"artist,omitempty"`
	ArtistID uint32     `json:"artist_id,omitempty"`
	Album    string     `json:"album,omitempty"`
	AlbumID  uint32     `json:"album_id,omitempty"`
	Author   string     `json:"author,omitempty"`
	Titles   uint32     `json:"titles,omitempty"    jsonschema:"titles of the library a person is credited on"`
	AddedAt  *time.Time `json:"added_at,omitempty"`
}

// failure is a list left out of a merged answer, in the API's words.
type failure struct {
	Kind  string `json:"kind"`
	Error string `json:"error"`
}

type hitList struct {
	Items    []hit     `json:"items"`
	Failures []failure `json:"failures,omitempty" jsonschema:"kinds that could not be read"`
}

// source is one list endpoint, its rows read as hits.
type source struct {
	kind string
	read func(context.Context, Dispatcher, Caller, url.Values) ([]hit, error)
}

func listOf[T any](
	kind, path string,
	fixed url.Values,
	toHit func(T) hit,
) source {
	return source{kind, func(
		ctx context.Context, d Dispatcher, c Caller, query url.Values,
	) ([]hit, error) {
		q := url.Values{}
		for _, params := range []url.Values{fixed, query} {
			maps.Copy(q, params)
		}
		p, err := get[page[T]](ctx, d, c, path, q)
		if err != nil {
			return nil, err
		}
		hits := make([]hit, len(p.Items))
		for i, item := range p.Items {
			hits[i] = toHit(item)
		}
		return hits, nil
	}}
}

var (
	noTotal = url.Values{"with_total": {"false"}}

	searchSources = []source{
		listOf(kindMovie, "/movies", noTotal, movieHit),
		listOf(kindSeries, "/series", noTotal, seriesHit),
		listOf(kindEpisode, "/episodes", nil, episodeHit),
		listOf(kindArtist, "/music/artists", noTotal, artistHit),
		listOf(kindAlbum, "/music/albums", nil, albumHit),
		listOf(kindTrack, "/music/tracks", nil, trackHit),
		listOf(kindBook, "/books", noTotal, bookHit),
		listOf(kindPerson, "/people", nil, personHit),
	}
	recentSources = []source{
		listOf(kindMovie, "/movies", newest("recent"), movieHit),
		listOf(kindSeries, "/series", newest("recent"), seriesHit),
		listOf(kindArtist, "/music/artists", newest("recent"), artistHit),
		listOf(kindBook, "/books", newest("added"), bookHit),
	}
)

func newest(sort string) url.Values {
	return url.Values{
		"with_total": {"false"}, "sort": {sort}, "order": {"desc"},
	}
}

func movieHit(m restapi.Movie) hit {
	return hit{
		Kind: kindMovie, ID: m.Id, Title: m.Title, Year: m.Year,
		Status: string(m.Status), AddedAt: m.AddedAt,
	}
}

func seriesHit(s restapi.TVShow) hit {
	return hit{
		Kind: kindSeries, ID: s.Id, Title: s.Title, Year: s.Year,
		Status: string(s.SeriesStatus), AddedAt: s.AddedAt,
	}
}

func episodeHit(e restapi.EpisodeSearchHit) hit {
	h := hit{
		Kind: kindEpisode, ID: e.Id, Title: e.Title,
		Series: e.SeriesTitle, SeriesID: e.SeriesId,
		Season: &e.Season, Episode: &e.Episode,
	}
	if e.AirDate != nil {
		h.Year = yearOf(*e.AirDate)
	}
	return h
}

func artistHit(a restapi.MusicArtist) hit {
	return hit{
		Kind: kindArtist, ID: a.Id, Title: a.Name,
		Status: string(a.Status), AddedAt: &a.AddedAt,
	}
}

func albumHit(a restapi.AlbumSearchHit) hit {
	return hit{
		Kind: kindAlbum, ID: a.Id, Title: a.Title, Year: dateYear(a.ReleaseDate),
		Artist: a.ArtistName, ArtistID: a.ArtistId,
	}
}

func trackHit(t restapi.TrackSearchHit) hit {
	return hit{
		Kind: kindTrack, ID: t.Id, Title: t.Title,
		Artist: t.ArtistName, ArtistID: t.ArtistId,
		Album: t.AlbumTitle, AlbumID: t.AlbumId,
	}
}

func bookHit(b restapi.ShelfItem) hit {
	return hit{
		Kind: shelfKind(b.Type), ID: b.Id, Title: b.Title, Year: val(b.Year),
		Status: string(b.Status), Author: b.Author, AddedAt: &b.AddedAt,
	}
}

func personHit(p restapi.Person) hit {
	return hit{Kind: kindPerson, ID: p.Id, Title: p.Name, Titles: p.Credits}
}

// shelfKind tells a book from a book series, whose ids overlap.
func shelfKind(t restapi.BookShelfType) string {
	if t == restapi.BookShelfTypeSeries {
		return kindBookSeries
	}
	return kindBook
}

// only keeps the source of one kind, or all of them for none.
func only(sources []source, kind string) []source {
	i := slices.IndexFunc(sources, func(s source) bool { return s.kind == kind })
	if i < 0 {
		return sources
	}
	return sources[i : i+1]
}

// gather reads every source. One that fails leaves the others standing, and is
// an error only when none is left.
func gather(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	sources []source,
	query url.Values,
) (hitList, error) {
	hits, errs := make([][]hit, len(sources)), make([]error, len(sources))
	err := each(ctx, len(sources), func(ctx context.Context, i int) error {
		hits[i], errs[i] = sources[i].read(ctx, d, c, query)
		return nil
	})
	if err != nil {
		return hitList{}, err
	}
	out := hitList{Items: slices.Concat(hits...)}
	for i, err := range errs {
		if err != nil {
			out.Failures = append(
				out.Failures, failure{sources[i].kind, err.Error()},
			)
		}
	}
	if len(out.Failures) == len(sources) {
		return hitList{}, errs[0]
	}
	return out, nil
}

type searchInput struct {
	Query string `json:"query"          jsonschema:"part of a title or a name"`
	Kind  string `json:"kind,omitempty" jsonschema:"leave out to search everything"`
}

func searchLibrary(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in searchInput,
) (hitList, error) {
	out, err := gather(ctx, d, c, only(searchSources, in.Kind), url.Values{
		"query": {in.Query}, "limit": {strconv.Itoa(searchHits)},
	})
	for i := range out.Items {
		out.Items[i].AddedAt = nil
	}
	return out, err
}

type recentInput struct {
	Kind  string `json:"kind,omitempty"  jsonschema:"leave out for everything"`
	Limit int    `json:"limit,omitempty" jsonschema:"10 when left out"`
}

func recentlyAdded(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in recentInput,
) (hitList, error) {
	limit := cmp.Or(in.Limit, recentWanted)
	out, err := gather(ctx, d, c, only(recentSources, in.Kind), url.Values{
		"limit": {strconv.Itoa(limit)},
	})
	slices.SortStableFunc(out.Items, func(a, b hit) int {
		return val(b.AddedAt).Compare(val(a.AddedAt))
	})
	out.Items = out.Items[:min(limit, len(out.Items))]
	return out, err
}

func librarySummary(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	_ struct{},
) (restapi.LibrarySummary, error) {
	return get[restapi.LibrarySummary](ctx, d, c, "/library/summary", nil)
}

// subject is what a download or an event is about, with the id of the title it
// is found under: an episode's is its series.
type subject struct {
	Kind  string `json:"kind"`
	ID    uint32 `json:"id"`
	Title string `json:"title"`
}

func episodeSubject(e *restapi.EpisodeRef) subject {
	s := subject{Kind: kindSeries, ID: val(e.SeriesId), Title: e.ShowTitle}
	switch val(e.Scope) {
	case restapi.EpisodeRefScopeSeries:
	case restapi.EpisodeRefScopeSeason:
		s.Title = fmt.Sprintf("%s S%02d", e.ShowTitle, e.Season)
	default:
		s.Title = fmt.Sprintf("%s S%02dE%02d", e.ShowTitle, e.Season, e.Episode)
	}
	return s
}

func albumSubject(a *restapi.ActivityAlbumRef) subject {
	return subject{kindAlbum, a.Id, a.ArtistName + " - " + a.Title}
}

func bookSubject(b *restapi.ActivityBookRef) subject {
	return subject{kindBook, b.Id, b.Title}
}

type download struct {
	subject
	Release       string   `json:"release"`
	Status        string   `json:"status"`
	Percent       int      `json:"percent"`
	SizeBytes     int64    `json:"size_bytes"`
	ETASeconds    int64    `json:"eta_seconds,omitempty"`
	FailureReason string   `json:"failure_reason,omitempty"`
	FailedChecks  []string `json:"failed_checks,omitempty"`
}

type downloadList struct {
	Total int        `json:"total"`
	Items []download `json:"items"`
}

func downloads(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	_ struct{},
) (downloadList, error) {
	queue, err := get[restapi.DownloadQueue](ctx, d, c, "/activity/queue", nil)
	if err != nil {
		return downloadList{}, err
	}
	out := downloadList{Total: len(queue.Items), Items: []download{}}
	for _, e := range queue.Items[:min(listCap, len(queue.Items))] {
		row := download{
			subject:       queueSubject(e),
			Release:       e.Title,
			Status:        string(e.Status),
			Percent:       int(e.Progress * 100),
			SizeBytes:     e.Size,
			ETASeconds:    val(e.Eta),
			FailureReason: val(e.FailureReason),
		}
		for _, r := range val(e.HoldReasons) {
			row.FailedChecks = append(row.FailedChecks, string(r.Check))
		}
		out.Items = append(out.Items, row)
	}
	return out, nil
}

func queueSubject(e restapi.QueueEntry) subject {
	switch {
	case e.Episode != nil:
		return episodeSubject(e.Episode)
	case e.Album != nil:
		return albumSubject(e.Album)
	case e.Artist != nil:
		return subject{kindArtist, e.Artist.Id, e.Artist.Name}
	case e.Book != nil:
		return bookSubject(e.Book)
	}
	return subject{kindMovie, e.Movie.Id, e.Movie.Title}
}

type activityInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"20 when left out"`
}

type activityEvent struct {
	Type string    `json:"type"`
	At   time.Time `json:"at"`
	subject
	Release string `json:"release,omitempty"`
	Error   string `json:"error,omitempty"`
}

type activityList struct {
	Items []activityEvent `json:"items"`
}

func recentActivity(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in activityInput,
) (activityList, error) {
	list, err := get[restapi.ActivityList](ctx, d, c, "/activity", url.Values{
		"limit": {strconv.Itoa(cmp.Or(in.Limit, 20))},
	})
	if err != nil {
		return activityList{}, err
	}
	out := activityList{Items: make([]activityEvent, len(list.Events))}
	for i, e := range list.Events {
		payload := val(e.Payload)
		release, _ := payload["release_title"].(string)
		out.Items[i] = activityEvent{
			Type:    string(e.Type),
			At:      e.CreatedAt,
			subject: eventSubject(e),
			Release: release,
			Error:   eventError(payload),
		}
	}
	return out, nil
}

// eventError is why something went wrong, which each kind of event keeps under
// a name of its own.
func eventError(payload map[string]any) string {
	for _, name := range []string{"error", "reason"} {
		if why, _ := payload[name].(string); why != "" {
			return why
		}
	}
	held, _ := payload["held_checks"].([]any)
	if len(held) == 0 {
		return ""
	}
	checks := make([]string, len(held))
	for i, check := range held {
		checks[i] = fmt.Sprint(check)
	}
	return "held by checks: " + strings.Join(checks, ", ")
}

func eventSubject(e restapi.ActivityEvent) subject {
	switch {
	case e.Movie != nil:
		return subject{kindMovie, e.Movie.Id, e.Movie.Title}
	case e.Episode != nil:
		return episodeSubject(e.Episode)
	case e.Series != nil:
		return subject{kindSeries, e.Series.Id, e.Series.Title}
	case e.Artist != nil:
		return subject{kindArtist, e.Artist.Id, e.Artist.Name}
	case e.Album != nil:
		return albumSubject(e.Album)
	case e.Book != nil:
		return bookSubject(e.Book)
	case e.BookSeries != nil:
		return subject{kindBookSeries, e.BookSeries.Id, e.BookSeries.Title}
	}
	return subject{}
}

type requestsInput struct {
	Status string `json:"status,omitempty" jsonschema:"leave out for every status"`
}

type requestRow struct {
	ID          uint32    `json:"id"`
	MediaType   string    `json:"media_type"`
	Title       string    `json:"title"`
	Artist      string    `json:"artist,omitempty"`
	Status      string    `json:"status"`
	Reason      string    `json:"reason,omitempty" jsonschema:"what the reviewer answered"`
	RequestedAt time.Time `json:"requested_at"`
}

type requestList struct {
	Total       int            `json:"total"`
	ByStatus    map[string]int `json:"by_status"`
	ByMediaType map[string]int `json:"by_media_type"`
	Items       []requestRow   `json:"items"         jsonschema:"at most 50"`
}

func myRequests(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in requestsInput,
) (requestList, error) {
	query := url.Values{}
	if in.Status != "" {
		query.Set("status", in.Status)
	}
	// The API gives a member and an admin everyone's.
	all, err := walk[restapi.Request](ctx, d, c, "/requests", query)
	if err != nil {
		return requestList{}, err
	}
	out := requestList{
		ByStatus:    map[string]int{},
		ByMediaType: map[string]int{},
		Items:       []requestRow{},
	}
	for _, r := range all {
		if r.Requester.Id != c.User.ID {
			continue
		}
		out.Total++
		out.ByStatus[string(r.Status)]++
		out.ByMediaType[string(r.MediaType)]++
		if len(out.Items) < listCap {
			out.Items = append(out.Items, requestRow{
				ID: r.Id, MediaType: string(r.MediaType), Title: r.Title,
				Artist: val(r.ArtistName), Status: string(r.Status),
				Reason: val(r.Reason), RequestedAt: r.CreatedAt,
			})
		}
	}
	return out, nil
}

type lookupInput struct {
	Kind  string `json:"kind"`
	Query string `json:"query" jsonschema:"title or name, at least 2 characters"`
}

type lookupHit struct {
	ExternalID     string `json:"external_id"`
	Title          string `json:"title"`
	OriginalTitle  string `json:"original_title,omitempty"`
	Year           uint16 `json:"year,omitempty"`
	Type           string `json:"type,omitempty"`
	Network        string `json:"network,omitempty"`
	Artist         string `json:"artist,omitempty"`
	ArtistMBID     string `json:"artist_mbid,omitempty"`
	Author         string `json:"author,omitempty"`
	Volumes        uint32 `json:"volumes,omitempty"`
	Disambiguation string `json:"disambiguation,omitempty"`
	Genre          string `json:"genre,omitempty"`
	Area           string `json:"area,omitempty"`
	InLibrary      bool   `json:"in_library"`
	LibraryID      uint32 `json:"library_id,omitempty"`
}

type lookupList struct {
	Items []lookupHit `json:"items"`
}

func lookup(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in lookupInput,
) (lookupList, error) {
	var (
		hits  []lookupHit
		err   error
		query = url.Values{"query": {in.Query}}
	)
	switch in.Kind {
	case kindMovie:
		var found []restapi.TMDBMovieResult
		found, err = get[[]restapi.TMDBMovieResult](
			ctx, d, c, "/search/movie", url.Values{"q": {in.Query}},
		)
		for _, m := range found {
			hits = append(hits, lookupHit{
				ExternalID: idText(m.TmdbId), Title: m.Title,
				OriginalTitle: unless(m.OriginalTitle, m.Title), Year: m.Year,
				InLibrary: val(m.AlreadyAdded),
			})
		}
	case kindSeries:
		var found restapi.SeriesLookupResultList
		found, err = get[restapi.SeriesLookupResultList](
			ctx, d, c, "/series/lookup", query,
		)
		for _, s := range found.Items {
			hits = append(hits, lookupHit{
				ExternalID: idText(s.TvdbId), Title: s.Title, Year: s.Year,
				Network: val(s.Network), InLibrary: val(s.AlreadyAdded),
			})
		}
	case kindArtist:
		var found restapi.MusicArtistSearchResultList
		found, err = get[restapi.MusicArtistSearchResultList](
			ctx, d, c, "/music/search", query,
		)
		for _, a := range found.Items {
			hits = append(hits, lookupHit{
				ExternalID: a.Mbid, Title: a.Name, Type: string(val(a.Type)),
				Year: val(a.Since), Disambiguation: val(a.Disambiguation),
				Genre: val(a.Genre), Area: val(a.Area),
				InLibrary: a.AlreadyAdded, LibraryID: val(a.LibraryId),
			})
		}
	case kindAlbum:
		var found restapi.MusicReleaseSearchResultList
		found, err = get[restapi.MusicReleaseSearchResultList](
			ctx, d, c, "/music/search/releases", query,
		)
		for _, a := range found.Items {
			hits = append(hits, lookupHit{
				ExternalID: a.Mbid, Title: a.Title, Type: string(val(a.Type)),
				Year: val(a.Year), Artist: a.Artist, ArtistMBID: a.ArtistMbid,
				InLibrary: a.AlreadyAdded,
			})
		}
	default:
		query.Set("type", string(restapi.SearchBooksParamsTypeBook))
		if in.Kind == kindBookSeries {
			query.Set("type", string(restapi.SearchBooksParamsTypeSeries))
		}
		var found restapi.BookLookupList
		found, err = get[restapi.BookLookupList](
			ctx, d, c, "/books/search", query,
		)
		for _, b := range found.Items {
			hits = append(hits, lookupHit{
				ExternalID: idText(b.HardcoverId), Title: b.Title,
				OriginalTitle: unless(val(b.OriginalTitle), b.Title),
				Year:          val(b.Year), Type: string(val(b.Kind)),
				Author: b.Author, Volumes: val(b.Volumes),
				InLibrary: b.AlreadyAdded, LibraryID: val(b.LibraryId),
			})
		}
	}
	return lookupList{Items: hits[:min(lookupHits, len(hits))]}, err
}

// val is what p points to, or the zero value for an absent field.
func val[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}

// unless drops s when it only repeats other.
func unless(s, other string) string {
	if s == other {
		return ""
	}
	return s
}

func idText(id uint32) string { return strconv.FormatUint(uint64(id), 10) }

func yearOf(t time.Time) uint16 {
	return uint16(max(t.Year(), 0)) //nolint:gosec // years fit
}

func dateYear(d *openapi_types.Date) uint16 {
	if d == nil {
		return 0
	}
	return yearOf(d.Time)
}

func dateText(d *openapi_types.Date) string {
	if d == nil {
		return ""
	}
	return d.Format(time.DateOnly)
}
