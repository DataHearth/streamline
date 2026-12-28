package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/datahearth/streamline/internal/server/restapi"
)

type titleInput struct {
	Kind   string  `json:"kind"`
	ID     uint32  `json:"id"`
	Season *uint16 `json:"season,omitempty" jsonschema:"series only: list this season's episodes; 0 is the specials"`
}

// title is one title of the library, whatever its kind: a field its kind does
// not have is left out.
type title struct {
	Kind           string     `json:"kind"`
	ID             uint32     `json:"id"`
	Title          string     `json:"title"`
	OriginalTitle  string     `json:"original_title,omitempty"`
	Year           uint16     `json:"year,omitempty"`
	ReleaseDate    string     `json:"release_date,omitempty"`
	Status         string     `json:"status"`
	Monitored      *bool      `json:"monitored,omitempty"`
	Monitor        string     `json:"monitor,omitempty"`
	QualityProfile string     `json:"quality_profile,omitempty"`
	Type           string     `json:"type,omitempty"`
	Network        string     `json:"network,omitempty"`
	ArtistID       uint32     `json:"artist_id,omitempty"`
	Author         string     `json:"author,omitempty"`
	Series         string     `json:"series,omitempty"`
	SeriesID       uint32     `json:"series_id,omitempty"`
	Genres         []string   `json:"genres,omitempty"`
	Rating         float32    `json:"rating,omitempty"`
	RuntimeMinutes uint16     `json:"runtime_minutes,omitempty"`
	Directors      []string   `json:"directors,omitempty"`
	Cast           []string   `json:"cast,omitempty"`
	Overview       string     `json:"overview,omitempty"`
	AddedAt        *time.Time `json:"added_at,omitempty"`
	FailureReason  string     `json:"failure_reason,omitempty"`
	Files          *files     `json:"files,omitempty"`
	StillFetching  bool       `json:"still_fetching,omitempty"  jsonschema:"set while Streamline is still reading its albums, tracks or volumes from the catalog"`

	Seasons  []season    `json:"seasons,omitempty"`
	Episodes []episode   `json:"episodes,omitempty"`
	Albums   []albumLine `json:"albums,omitempty"`
	Tracks   []track     `json:"tracks,omitempty"`
	Volumes  []volume    `json:"volumes,omitempty"`
	Formats  []format    `json:"formats,omitempty"`
	Omitted  int         `json:"omitted,omitempty"  jsonschema:"entries left out of the list above, which search_library finds by title"`
}

// files is what a title holds on disk, summed up.
type files struct {
	Count       int      `json:"count"`
	SizeBytes   int64    `json:"size_bytes"`
	Qualities   []string `json:"qualities,omitempty"`
	Sources     []string `json:"sources,omitempty"`
	Resolutions []string `json:"resolutions,omitempty"`
	Missing     int      `json:"missing_from_disk,omitempty"`
}

type season struct {
	Number    uint16 `json:"number"`
	Monitored bool   `json:"monitored"`
	Episodes  int    `json:"episodes"`
	Available int    `json:"available"`
	Missing   int    `json:"missing"`
	Unaired   int    `json:"unaired"`
}

type episode struct {
	ID        uint32 `json:"id"`
	Number    uint16 `json:"number"`
	Title     string `json:"title,omitempty"`
	AirDate   string `json:"air_date,omitempty"`
	Status    string `json:"status"`
	Monitored bool   `json:"monitored"`
	HasFile   bool   `json:"has_file"`
}

type albumLine struct {
	ID         uint32 `json:"id"`
	Title      string `json:"title"`
	Type       string `json:"type"`
	Year       uint16 `json:"year,omitempty"`
	Status     string `json:"status"`
	Monitored  bool   `json:"monitored"`
	Tracks     uint32 `json:"tracks"`
	TracksHave uint32 `json:"tracks_have"`
}

type track struct {
	ID        uint32 `json:"id"`
	Disc      int    `json:"disc"`
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Monitored bool   `json:"monitored"`
	HasFile   bool   `json:"has_file"`
}

type volume struct {
	ID     uint32  `json:"id"     jsonschema:"a book id"`
	Number float32 `json:"number"`
	Status string  `json:"status"`
}

type format struct {
	Format    string `json:"format"`
	State     string `json:"state"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	Container string `json:"container,omitempty"`
}

func getTitle(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in titleInput,
) (title, error) {
	if in.Season != nil && in.Kind != kindSeries {
		return title{}, fmt.Errorf("season is for a series only, not %s", in.Kind)
	}
	switch in.Kind {
	case kindMovie:
		return readTitle(ctx, d, c, "/movies/%d", in.ID, movieTitle)
	case kindSeries:
		show, err := get[restapi.TVShow](
			ctx, d, c, fmt.Sprintf("/series/%d", in.ID), nil,
		)
		if err != nil {
			return title{}, err
		}
		return seriesTitle(show, in.Season)
	case kindArtist:
		return readTitle(ctx, d, c, "/music/artists/%d", in.ID, artistTitle)
	case kindAlbum:
		return readTitle(ctx, d, c, "/music/albums/%d", in.ID, albumTitle)
	case kindBook:
		return readTitle(ctx, d, c, "/books/%d", in.ID, bookTitle)
	default:
		return readTitle(
			ctx, d, c, "/books/series/%d", in.ID, bookSeriesTitle,
		)
	}
}

func readTitle[T any](
	ctx context.Context,
	d Dispatcher,
	c Caller,
	path string,
	id uint32,
	toTitle func(T) title,
) (title, error) {
	v, err := get[T](ctx, d, c, fmt.Sprintf(path, id), nil)
	if err != nil {
		return title{}, err
	}
	return toTitle(v), nil
}

func movieTitle(m restapi.Movie) title {
	t := title{
		Kind: kindMovie, ID: m.Id, Title: m.Title,
		OriginalTitle:  unless(m.OriginalTitle, m.Title),
		Year:           m.Year,
		ReleaseDate:    dateText(m.ReleaseDate),
		Status:         string(m.Status),
		Monitored:      &m.Monitored,
		QualityProfile: val(m.QualityProfile),
		Genres:         val(m.Genres),
		Rating:         val(m.Rating),
		RuntimeMinutes: val(m.Runtime),
		Directors:      directors(m.Crew),
		Cast:           topCast(m.Cast),
		Overview:       clip(val(m.Overview)),
		AddedAt:        m.AddedAt,
	}
	for _, f := range val(m.MediaFiles) {
		t.hold(videoFile{
			size: f.Size, quality: val(f.Quality), source: val(f.ParsedSource),
			resolution: resolutionOf(val(f.ParsedResolution), f.MediaInfo),
			missing:    val(f.MissingFromDisk),
		})
	}
	return t
}

func seriesTitle(s restapi.TVShow, number *uint16) (title, error) {
	t := title{
		Kind: kindSeries, ID: s.Id, Title: s.Title,
		OriginalTitle:  unless(val(s.OriginalTitle), s.Title),
		Year:           s.Year,
		ReleaseDate:    dateText(s.FirstAired),
		Status:         string(s.SeriesStatus),
		Monitored:      &s.Monitored,
		QualityProfile: val(s.QualityProfile),
		Type:           string(s.Type),
		Network:        val(s.Network),
		Genres:         val(s.Genres),
		Rating:         val(s.Rating),
		RuntimeMinutes: val(s.Runtime),
		Directors:      directors(s.Crew),
		Cast:           topCast(s.Cast),
		Overview:       clip(val(s.Overview)),
		AddedAt:        s.AddedAt,
	}
	for _, f := range episodeFiles(s) {
		t.hold(f)
	}
	for _, se := range val(s.Seasons) {
		if number != nil && se.Number != *number {
			continue
		}
		t.Seasons = append(t.Seasons, season{
			Number: se.Number, Monitored: se.Monitored, Episodes: val(se.Total),
			Available: val(se.Available), Missing: val(se.Missing),
			Unaired: val(se.Unaired),
		})
		if number == nil {
			continue
		}
		for _, e := range val(se.Episodes) {
			line := episode{
				ID: e.Id, Number: e.Number, Title: val(e.Title),
				Status: string(e.Status), Monitored: e.Monitored,
				HasFile: val(e.HasFile),
			}
			if e.AirDate != nil {
				line.AirDate = e.AirDate.Format(time.DateOnly)
			}
			t.Episodes = append(t.Episodes, line)
		}
	}
	if number != nil && len(t.Seasons) == 0 {
		return title{}, fmt.Errorf("%s has no season %d", s.Title, *number)
	}
	return t, nil
}

func artistTitle(a restapi.MusicArtistDetail) title {
	t := title{
		Kind: kindArtist, ID: a.Id, Title: a.Name,
		Year:           val(a.Since),
		Status:         string(a.Status),
		Monitor:        string(a.Monitor),
		QualityProfile: a.QualityProfile,
		Type:           string(val(a.Type)),
		Overview:       clip(val(a.Overview)),
		AddedAt:        &a.AddedAt,
		StillFetching:  a.Hydrating,
	}
	if genre := val(a.Genre); genre != "" {
		t.Genres = []string{genre}
	}
	if a.TracksHave > 0 {
		t.Files = &files{Count: int(a.TracksHave), SizeBytes: a.Size}
	}
	// What the library holds first, then studio albums: a discography can run
	// to hundreds of live records and singles.
	slices.SortStableFunc(a.Albums, func(x, y restapi.MusicAlbum) int {
		return cmp.Or(
			first(x.TracksHave > 0, y.TracksHave > 0),
			first(
				x.Type == restapi.MusicAlbumTypeAlbum,
				y.Type == restapi.MusicAlbumTypeAlbum,
			),
		)
	})
	kept := a.Albums[:min(listCap, len(a.Albums))]
	t.Omitted = len(a.Albums) - len(kept)
	for _, al := range kept {
		if q := string(val(al.Quality)); q != "" && t.Files != nil {
			t.Files.Qualities = addNew(t.Files.Qualities, q)
		}
		t.Albums = append(t.Albums, albumLine{
			ID: al.Id, Title: al.Title, Type: string(al.Type),
			Year: dateYear(al.ReleaseDate), Status: string(al.Status),
			Monitored: al.Monitored, Tracks: al.TrackCount,
			TracksHave: al.TracksHave,
		})
	}
	return t
}

func albumTitle(a restapi.MusicAlbum) title {
	t := title{
		Kind: kindAlbum, ID: a.Id, Title: a.Title,
		Year:          dateYear(a.ReleaseDate),
		ReleaseDate:   dateText(a.ReleaseDate),
		Status:        string(a.Status),
		Monitored:     &a.Monitored,
		Type:          string(a.Type),
		ArtistID:      a.ArtistId,
		FailureReason: val(a.FailureReason),
		StillFetching: a.TracksPending,
	}
	if a.TracksHave > 0 {
		t.Files = &files{Count: int(a.TracksHave), SizeBytes: val(a.Size)}
		if q := string(val(a.Quality)); q != "" {
			t.Files.Qualities = []string{q}
		}
	}
	for _, tr := range a.Tracks {
		t.Tracks = append(t.Tracks, track{
			ID: tr.Id, Disc: int(tr.Disc), Number: int(tr.Number),
			Title: tr.Title, Monitored: tr.Monitored, HasFile: tr.HasFile,
		})
	}
	return t
}

func bookTitle(b restapi.Book) title {
	t := title{
		Kind: kindBook, ID: b.Id, Title: b.Title,
		OriginalTitle:  unless(val(b.OriginalTitle), b.Title),
		Year:           b.FirstPublished,
		Status:         string(b.Status),
		Monitor:        string(b.Monitor),
		QualityProfile: val(b.QualityProfile),
		Type:           string(b.Kind),
		Author:         b.Author,
		Rating:         val(b.Rating),
		Overview:       clip(val(b.Overview)),
		AddedAt:        &b.AddedAt,
	}
	if genre := val(b.Genre); genre != "" {
		t.Genres = []string{genre}
	}
	if b.Series != nil {
		t.Series, t.SeriesID = b.Series.Title, b.Series.Id
	}
	for _, slot := range b.Formats {
		f := format{Format: string(slot.Format), State: string(slot.State)}
		if slot.File != nil {
			f.SizeBytes, f.Container = slot.File.Size, slot.File.Container
		}
		t.Formats = append(t.Formats, f)
	}
	return t
}

func bookSeriesTitle(s restapi.BookSeries) title {
	t := title{
		Kind: kindBookSeries, ID: s.Id, Title: s.Title,
		OriginalTitle:  unless(val(s.OriginalTitle), s.Title),
		Year:           s.Since,
		Status:         string(s.Status),
		Monitor:        string(s.Monitor),
		QualityProfile: val(s.QualityProfile),
		Type:           string(s.Kind),
		Author:         s.Author,
		Rating:         val(s.Rating),
		Overview:       clip(val(s.Overview)),
		AddedAt:        &s.AddedAt,
		StillFetching:  s.Hydrating,
	}
	for _, v := range s.Volumes {
		t.Volumes = append(t.Volumes, volume{v.Id, v.Number, string(v.Status)})
	}
	return t
}

type videoFile struct {
	size                        int64
	quality, source, resolution string
	missing                     bool
}

func (t *title) hold(f videoFile) {
	if t.Files == nil {
		t.Files = &files{}
	}
	t.Files.Count++
	t.Files.SizeBytes += f.size
	t.Files.Qualities = addNew(t.Files.Qualities, f.quality)
	t.Files.Sources = addNew(t.Files.Sources, f.source)
	t.Files.Resolutions = addNew(t.Files.Resolutions, f.resolution)
	if f.missing {
		t.Files.Missing++
	}
}

// episodeFiles is each file a show holds, specials included. A double episode
// is one file on two episodes.
func episodeFiles(s restapi.TVShow) []videoFile {
	var out []videoFile
	seen := map[string]bool{}
	for _, se := range val(s.Seasons) {
		for _, e := range val(se.Episodes) {
			path := val(e.Path)
			if !val(e.HasFile) || (path != "" && seen[path]) {
				continue
			}
			seen[path] = true
			out = append(out, videoFile{
				size: val(e.Size), quality: val(e.Quality),
				source:     val(e.ParsedSource),
				resolution: episodeResolution(e),
				missing:    val(e.MissingFromDisk),
			})
		}
	}
	return out
}

// episodeResolution reads an episode's probe first: the API gives no parsed
// resolution for it, only the quality its import recorded, which is one.
func episodeResolution(e restapi.Episode) string {
	return cmp.Or(probedResolution(e.MediaInfo), val(e.Quality))
}

func resolutionOf(parsed string, probe *restapi.MediaInfo) string {
	return cmp.Or(parsed, probedResolution(probe))
}

// probedResolution names what the probe measured. A film wider than 16:9 is
// short for its class, and one narrower is slim for it, so either side counts.
func probedResolution(m *restapi.MediaInfo) string {
	switch {
	case m == nil || m.Height == 0 || m.Width == 0:
		return ""
	case m.Height >= 2000 || m.Width >= 3800:
		return "2160p"
	case m.Height >= 1000 || m.Width >= 1900:
		return "1080p"
	case m.Height >= 700 || m.Width >= 1260:
		return "720p"
	}
	return "sd"
}

func directors(crew *[]restapi.CastMember) []string {
	var names []string
	for _, m := range val(crew) {
		if val(m.Job) == "Director" {
			names = addNew(names, m.Name)
		}
	}
	return names
}

func topCast(cast *[]restapi.CastMember) []string {
	var names []string
	for _, m := range val(cast) {
		if len(names) == castCap {
			break
		}
		names = append(names, m.Name)
	}
	return names
}

func clip(s string) string {
	if r := []rune(s); len(r) > overviewCap {
		return string(r[:overviewCap]) + "…"
	}
	return s
}

func addNew(list []string, s string) []string {
	if s == "" || slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// first orders the one that holds a property before the one that does not.
func first(a, b bool) int {
	switch {
	case a && !b:
		return -1
	case b && !a:
		return 1
	}
	return 0
}
