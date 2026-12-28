package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/datahearth/streamline/internal/server/restapi"
)

const (
	byStatus      = "status"
	byMonitored   = "monitored"
	byGenre       = "genre"
	byYear        = "year"
	byQuality     = "quality"
	bySource      = "source"
	byResolution  = "resolution"
	byNetwork     = "network"
	byQualityTier = "quality_tier"
	byType        = "type"
	byKind        = "kind"
	byFormat      = "format"

	unitEpisodeFile = "episode file"

	// unknown is a fact the library does not have. It is a group like any
	// other, so that groups account for every title.
	unknown = "unknown"
	noFile  = "no file"

	statusUnmonitored = "unmonitored"
	statusUpcoming    = "upcoming"

	groupCap = 200
)

var fileFacts = []string{byQuality, bySource, byResolution}

// dimension is one fact titles are grouped and filtered by. values is set for
// one with a closed list of them.
type dimension struct {
	name   string
	values []string
}

type surveyKind struct {
	unit string
	dims []dimension
	run  func(context.Context, Dispatcher, Caller, *survey) error
}

func (k surveyKind) names() []string {
	names := make([]string, len(k.dims))
	for i, dim := range k.dims {
		names[i] = dim.name
	}
	return names
}

var surveys = map[string]surveyKind{
	"movies": {
		unit: "movie",
		dims: []dimension{
			{byStatus, texts(
				restapi.MovieStatusAvailable, restapi.MovieStatusWanted,
				restapi.MovieStatusDownloading, restapi.MovieStatusImporting,
				restapi.MovieStatusFailed,
			)},
			{name: byMonitored},
			{name: byGenre},
			{name: byYear},
			{name: byQuality},
			{name: bySource},
			{name: byResolution},
		},
		run: surveyMovies,
	},
	"series": {
		unit: "series",
		dims: []dimension{
			{byStatus, texts(
				restapi.TVShowSeriesStatusContinuing,
				restapi.TVShowSeriesStatusEnded,
			)},
			{name: byMonitored},
			{name: byGenre},
			{name: byYear},
			{name: byQuality},
			{name: bySource},
			{name: byResolution},
			{name: byNetwork},
		},
		run: surveySeries,
	},
	"music": {
		unit: "album",
		dims: []dimension{
			{byStatus, texts(
				restapi.MusicAlbumStatusAvailable, restapi.MusicAlbumStatusWanted,
				restapi.MusicAlbumStatusDownloading,
				restapi.MusicAlbumStatusPaused, restapi.MusicAlbumStatusFailed,
				restapi.MusicAlbumStatusSkipped, restapi.MusicAlbumStatusUpcoming,
			)},
			{name: byMonitored},
			{name: byGenre},
			{name: byYear},
			{byQualityTier, texts(
				restapi.MusicTierHires, restapi.MusicTierLossless,
				restapi.MusicTierHigh, restapi.MusicTierStandard,
				restapi.MusicTierLow, unknown, noFile,
			)},
			{byType, texts(
				restapi.MusicAlbumTypeAlbum, restapi.MusicAlbumTypeEp,
				restapi.MusicAlbumTypeSingle, restapi.MusicAlbumTypeCompilation,
				restapi.MusicAlbumTypeLive, restapi.MusicAlbumTypeOther,
			)},
		},
		run: surveyMusic,
	},
	"books": {
		unit: "book",
		dims: []dimension{
			{byStatus, append(texts(
				restapi.BookFormatStateAvailable, restapi.BookFormatStateWanted,
				restapi.BookFormatStateDownloading,
			), statusUnmonitored, statusUpcoming)},
			{byKind, texts(
				restapi.BookKindNovel, restapi.BookKindBd, restapi.BookKindComic,
				restapi.BookKindManga,
			)},
			{name: byYear},
			{byFormat, texts(
				restapi.BookFormatEbook, restapi.BookFormatAudiobook, noFile,
			)},
		},
		run: surveyBooks,
	},
}

func texts[T ~string](values ...T) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}

type statsInput struct {
	Kind    string      `json:"kind"`
	GroupBy []string    `json:"group_by,omitempty" jsonschema:"one or two facts; leave out for the totals alone"`
	Filter  statsFilter `json:"filter,omitzero"    jsonschema:"count only the titles that match all of these"`
}

type statsFilter struct {
	Status      string `json:"status,omitempty"`
	Monitored   *bool  `json:"monitored,omitempty"`
	Genre       string `json:"genre,omitempty"`
	Year        uint16 `json:"year,omitempty"`
	Quality     string `json:"quality,omitempty"`
	Source      string `json:"source,omitempty"       jsonschema:"BluRay, Remux, WEB-DL, WEBRip, HDTV, DVDRip..."`
	Resolution  string `json:"resolution,omitempty"   jsonschema:"2160p, 1080p, 720p, sd..."`
	Network     string `json:"network,omitempty"`
	QualityTier string `json:"quality_tier,omitempty"`
	Type        string `json:"type,omitempty"`
	Kind        string `json:"kind,omitempty"         jsonschema:"books only: novel, bd, comic or manga"`
	Format      string `json:"format,omitempty"       jsonschema:"books only: ebook or audiobook"`
}

// wanted is the filter as the value asked for by dimension.
func (f statsFilter) wanted() map[string]string {
	out := map[string]string{
		byStatus: f.Status, byGenre: f.Genre, byQuality: f.Quality,
		bySource: f.Source, byResolution: f.Resolution, byNetwork: f.Network,
		byQualityTier: f.QualityTier, byType: f.Type, byKind: f.Kind,
		byFormat: f.Format,
	}
	if f.Monitored != nil {
		out[byMonitored] = monitoredText(*f.Monitored)
	}
	if f.Year != 0 {
		out[byYear] = yearText(f.Year)
	}
	maps.DeleteFunc(out, func(_, v string) bool { return v == "" })
	return out
}

type statsGroup struct {
	Key       []string `json:"key"        jsonschema:"one value per group_by fact, in its order"`
	Count     int      `json:"count"`
	SizeBytes int64    `json:"size_bytes"`
}

type stats struct {
	Unit           string       `json:"unit"                     jsonschema:"what is counted"`
	TotalCount     int          `json:"total_count"`
	TotalSizeBytes int64        `json:"total_size_bytes"`
	Groups         []statsGroup `json:"groups,omitempty"         jsonschema:"largest first"`
	GroupsOmitted  int          `json:"groups_omitted,omitempty" jsonschema:"smallest groups left out"`
}

var surveyors = []toolDef{
	define(everyone, mcp.Tool{
		Name: "library_stats",
		Description: "Count the titles of one library and add up their size " +
			"on disk, grouped and filtered by what they are. Use it for every " +
			"\"how many\" and \"how big\" question instead of listing titles.\n" +
			"movies and series: status, monitored, genre, year, quality, " +
			"source, resolution; series also network. music counts albums, EPs " +
			"and singles: status, monitored, genre (the artist's), year, " +
			"quality_tier, type. books counts each volume of a series: status, " +
			"kind, year, format.\n" +
			"Most libraries also hold titles with no file yet: filter on status " +
			"available for what is really there. Series grouped or filtered by " +
			"quality, source or resolution are counted in episode files. A Remux " +
			"is an untouched Blu-ray and has its own source. unknown means " +
			"Streamline does not know, no file that there is nothing on disk. A " +
			"title counts in each of its genres or formats, so groups can add " +
			"up to more than the total.",
		InputSchema: input[statsInput](
			oneOf("kind", "movies", "series", "music", "books"),
			oneOf(
				"group_by", byStatus, byMonitored, byGenre, byYear, byQuality,
				bySource, byResolution, byNetwork, byQualityTier, byType, byKind,
				byFormat,
			),
			func(s *jsonschema.Schema) {
				s.Properties["group_by"].MaxItems = new(2)
				s.Properties["group_by"].UniqueItems = true
			},
		),
	}, libraryStats),
}

func libraryStats(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in statsInput,
) (stats, error) {
	kind := surveys[in.Kind]
	s := &survey{by: in.GroupBy, wanted: in.Filter.wanted()}
	for _, name := range slices.Concat(
		s.by, slices.Sorted(maps.Keys(s.wanted)),
	) {
		i := slices.IndexFunc(kind.dims, func(dim dimension) bool {
			return dim.name == name
		})
		if i < 0 {
			return stats{}, fmt.Errorf(
				"%s have no %s: use %s", in.Kind, name, either(kind.names()),
			)
		}
		value, filtered := s.wanted[name]
		values := kind.dims[i].values
		if filtered && values != nil && !slices.ContainsFunc(
			values, func(v string) bool { return fold(v) == fold(value) },
		) {
			return stats{}, fmt.Errorf(
				"%s of %s is %s", name, in.Kind, either(values),
			)
		}
	}
	if err := kind.run(ctx, d, c, s); err != nil {
		return stats{}, err
	}
	unit := kind.unit
	if in.Kind == "series" && s.uses(fileFacts...) {
		unit = unitEpisodeFile
	}
	return s.result(unit), nil
}

// facts are what is known of one title: the values it has in each dimension.
type facts map[string][]string

func (f facts) set(name, value string) {
	f[name] = []string{cmp.Or(value, unknown)}
}

func (f facts) setAll(name string, values []string, none string) {
	if len(values) == 0 {
		values = []string{none}
	}
	f[name] = values
}

func (f facts) setFile(v videoFile) {
	f.set(byQuality, v.quality)
	f.set(bySource, v.source)
	f.set(byResolution, v.resolution)
}

func (f facts) setNoFile() {
	for _, name := range fileFacts {
		f.set(name, noFile)
	}
}

// survey tallies titles into groups.
type survey struct {
	by     []string
	wanted map[string]string

	mu     sync.Mutex
	count  int
	size   int64
	groups map[string]*statsGroup
}

// uses reports whether the answer depends on any of the dimensions.
func (s *survey) uses(names ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool {
		_, filtered := s.wanted[name]
		return filtered || slices.Contains(s.by, name)
	})
}

// keeps reports whether the filter lets a title through, going by the facts
// known so far: one still missing rules nothing out.
func (s *survey) keeps(f facts) bool {
	for name, value := range s.wanted {
		have, known := f[name]
		if known && !slices.ContainsFunc(have, func(v string) bool {
			return fold(v) == fold(value)
		}) {
			return false
		}
	}
	return true
}

func (s *survey) add(f facts, size int64) {
	if !s.keeps(f) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
	s.size += size
	if len(s.by) == 0 {
		return
	}
	keys := [][]string{nil}
	for _, name := range s.by {
		var longer [][]string
		for _, key := range keys {
			for _, value := range f[name] {
				longer = append(longer, append(slices.Clone(key), value))
			}
		}
		keys = longer
	}
	if s.groups == nil {
		s.groups = map[string]*statsGroup{}
	}
	for _, key := range keys {
		id := strings.Join(key, "\x00")
		g := s.groups[id]
		if g == nil {
			g = &statsGroup{Key: key}
			s.groups[id] = g
		}
		g.Count++
		g.SizeBytes += size
	}
}

func (s *survey) result(unit string) stats {
	out := stats{Unit: unit, TotalCount: s.count, TotalSizeBytes: s.size}
	for _, g := range s.groups {
		out.Groups = append(out.Groups, *g)
	}
	slices.SortFunc(out.Groups, func(a, b statsGroup) int {
		return cmp.Or(
			cmp.Compare(b.Count, a.Count), slices.Compare(a.Key, b.Key),
		)
	})
	if extra := len(out.Groups) - groupCap; extra > 0 {
		out.Groups, out.GroupsOmitted = out.Groups[:groupCap], extra
	}
	return out
}

// oldestFirst orders a walk so that a title added during it lands at the end
// and moves no other to a page already read.
func oldestFirst(sort string) url.Values {
	return url.Values{"sort": {sort}, "order": {"asc"}}
}

// detail reads one title. One deleted since it was listed is not found, which
// is no error.
func detail[T any](
	ctx context.Context,
	d Dispatcher,
	c Caller,
	format string,
	id uint32,
) (T, bool, error) {
	v, err := get[T](ctx, d, c, fmt.Sprintf(format, id), nil)
	var refused *APIError
	if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
		return v, false, nil
	}
	return v, err == nil, err
}

func surveyMovies(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	s *survey,
) error {
	rows, err := walk[restapi.Movie](
		ctx, d, c, "/movies", oldestFirst("recent"),
	)
	if err != nil {
		return err
	}
	return each(ctx, len(rows), func(ctx context.Context, i int) error {
		m := rows[i]
		sum := val(m.FileSummary)
		f := facts{}
		f.set(byStatus, string(m.Status))
		f.set(byMonitored, monitoredText(m.Monitored))
		f.set(byYear, yearText(m.Year))
		if sum.FileCount == 0 {
			f.setNoFile()
		} else if sum.Resolution != nil {
			f.set(byResolution, *sum.Resolution)
		}
		if !s.keeps(f) {
			return nil
		}
		_, resolved := f[byResolution]
		if s.uses(byGenre) || (sum.FileCount > 0 &&
			(s.uses(byQuality, bySource) || s.uses(byResolution) && !resolved)) {
			full, found, err := detail[restapi.Movie](
				ctx, d, c, "/movies/%d", m.Id,
			)
			if !found {
				return err
			}
			f.setAll(byGenre, val(full.Genres), unknown)
			f.setNoFile()
			if held := val(full.MediaFiles); len(held) > 0 {
				largest := slices.MaxFunc(held, func(a, b restapi.MediaFile) int {
					return cmp.Compare(a.Size, b.Size)
				})
				f.setFile(movieFile(largest))
			}
		}
		s.add(f, sum.SizeBytes)
		return nil
	})
}

func surveySeries(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	s *survey,
) error {
	rows, err := walk[restapi.TVShow](
		ctx, d, c, "/series", oldestFirst("recent"),
	)
	if err != nil {
		return err
	}
	perFile := s.uses(fileFacts...)
	return each(ctx, len(rows), func(ctx context.Context, i int) error {
		show := rows[i]
		f := facts{}
		f.set(byStatus, string(show.SeriesStatus))
		f.set(byMonitored, monitoredText(show.Monitored))
		f.set(byYear, yearText(show.Year))
		f.set(byNetwork, val(show.Network))
		f.setAll(byGenre, val(show.Genres), unknown)
		if !s.keeps(f) {
			return nil
		}
		// last_added and not have_episodes, which leaves the specials out.
		if show.LastAdded == nil {
			if !perFile {
				s.add(f, 0)
			}
			return nil
		}
		full, found, err := detail[restapi.TVShow](
			ctx, d, c, "/series/%d", show.Id,
		)
		if !found {
			return err
		}
		var size int64
		for _, held := range episodeFiles(full) {
			size += held.size
			if perFile {
				one := maps.Clone(f)
				one.setFile(held)
				s.add(one, held.size)
			}
		}
		if !perFile {
			s.add(f, size)
		}
		return nil
	})
}

func surveyMusic(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	s *survey,
) error {
	rows, err := walk[restapi.MusicArtist](
		ctx, d, c, "/music/artists", oldestFirst("recent"),
	)
	if err != nil {
		return err
	}
	return each(ctx, len(rows), func(ctx context.Context, i int) error {
		artist := rows[i]
		known := facts{}
		known.set(byGenre, val(artist.Genre))
		if !s.keeps(known) {
			return nil
		}
		// A shared album is listed under each of its artists, and counts under
		// the one that owns it.
		if artist.TracksHave == 0 {
			for _, a := range artist.Albums {
				if a.ArtistId == artist.Id {
					s.add(albumFacts(known, restapi.MusicAlbum{
						Status: a.Status, Monitored: a.Monitored, Type: a.Type,
						ReleaseDate: a.ReleaseDate, TracksHave: a.TracksHave,
					}), 0)
				}
			}
			return nil
		}
		full, found, err := detail[restapi.MusicArtistDetail](
			ctx, d, c, "/music/artists/%d", artist.Id,
		)
		if !found {
			return err
		}
		for _, a := range full.Albums {
			if a.ArtistId == artist.Id {
				s.add(albumFacts(known, a), val(a.Size))
			}
		}
		return nil
	})
}

func albumFacts(artist facts, a restapi.MusicAlbum) facts {
	f := maps.Clone(artist)
	f.set(byStatus, string(a.Status))
	f.set(byMonitored, monitoredText(a.Monitored))
	f.set(byYear, yearText(dateYear(a.ReleaseDate)))
	f.set(byType, string(a.Type))
	f.set(byQualityTier, string(val(a.Quality)))
	if a.TracksHave == 0 {
		f.set(byQualityTier, noFile)
	}
	return f
}

func surveyBooks(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	s *survey,
) error {
	rows, err := walk[restapi.ShelfItem](
		ctx, d, c, "/books", oldestFirst("added"),
	)
	if err != nil {
		return err
	}
	return each(ctx, len(rows), func(ctx context.Context, i int) error {
		item := rows[i]
		known := facts{}
		known.set(byKind, string(item.Kind))
		if !s.keeps(known) {
			return nil
		}
		if item.Type == restapi.BookShelfTypeBook {
			return surveyBook(ctx, d, c, s, known, item.Id)
		}
		series, found, err := detail[restapi.BookSeries](
			ctx, d, c, "/books/series/%d", item.Id,
		)
		if !found {
			return err
		}
		for _, v := range series.Volumes {
			if v.Status == restapi.BookVolumeStatusUpcoming {
				f := maps.Clone(known)
				f.set(byStatus, statusUpcoming)
				f.set(byYear, yearText(dateYear(v.ReleaseDate)))
				f.set(byFormat, noFile)
				s.add(f, 0)
				continue
			}
			// A volume's own status speaks of its ebook alone, and says
			// available for one nobody wants.
			if err := surveyBook(ctx, d, c, s, known, v.Id); err != nil {
				return err
			}
		}
		return nil
	})
}

// surveyBook counts a book, always from its detail: the row of the shelf does
// not say that a slot keeps a file while it waits for another edition's.
func surveyBook(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	s *survey,
	known facts,
	id uint32,
) error {
	b, found, err := detail[restapi.Book](ctx, d, c, "/books/%d", id)
	if !found {
		return err
	}
	var size int64
	for _, slot := range b.Formats {
		size += val(slot.File).Size
	}
	s.add(bookFacts(known, b), size)
	return nil
}

func bookFacts(known facts, b restapi.Book) facts {
	var held []string
	states := map[restapi.BookFormatState]bool{}
	for _, slot := range b.Formats {
		states[slot.State] = true
		if slot.File != nil {
			held = append(held, string(slot.Format))
		}
	}
	status := statusUnmonitored
	for _, state := range []restapi.BookFormatState{
		restapi.BookFormatStateDownloading,
		restapi.BookFormatStateWanted,
		restapi.BookFormatStateAvailable,
	} {
		if states[state] {
			status = string(state)
			break
		}
	}
	// The API calls a book available until it is released, whatever its slots
	// wait for.
	if b.Status == restapi.BookItemStatusAvailable && len(held) == 0 &&
		status == string(restapi.BookFormatStateWanted) {
		status = statusUpcoming
	}
	f := maps.Clone(known)
	f.set(byStatus, status)
	f.set(byYear, yearText(b.FirstPublished))
	f.setAll(byFormat, held, noFile)
	return f
}

func monitoredText(on bool) string {
	if on {
		return "monitored"
	}
	return "unmonitored"
}

func yearText(year uint16) string {
	if year == 0 {
		return ""
	}
	return strconv.Itoa(int(year))
}

// fold is what two spellings of a value share: Blu-ray and BluRay are one
// source.
func fold(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func either(values []string) string {
	last := len(values) - 1
	return strings.Join(values[:last], ", ") + " or " + values[last]
}
