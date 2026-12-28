package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/datahearth/streamline/internal/server/restapi"
)

// releaseCap is the most releases a search answers with.
const releaseCap = 25

const (
	monitorYes  = "yes"
	monitorNone = "none"
)

var (
	//nolint:staticcheck // the model reads it as a sentence, like the refusals
	errForeignRelease = errors.New(
		"Only a release returned by search_releases can be grabbed.",
	)
	//nolint:staticcheck // the model reads it as a sentence, like the refusals
	errReplaces = errors.New(
		"Replacing files already in the library is done in Streamline's web " +
			"interface.",
	)
)

// monitorChoices is what each kind can be told to monitor.
var monitorChoices = map[string][]string{
	kindMovie: {monitorYes, monitorNone},
	kindSeries: texts(
		restapi.AddSeriesRequestPresetAll,
		restapi.AddSeriesRequestPresetFuture,
		restapi.AddSeriesRequestPresetMissing,
		restapi.AddSeriesRequestPresetExisting,
		restapi.AddSeriesRequestPresetPilot,
		restapi.AddSeriesRequestPresetNone,
	),
	kindArtist: texts(
		restapi.MusicMonitorAll, restapi.MusicMonitorFuture,
		restapi.MusicMonitorManual, restapi.MusicMonitorNone,
	),
	kindBook: texts(
		restapi.BookMonitorBoth, restapi.BookMonitorEbook,
		restapi.BookMonitorAudiobook, restapi.BookMonitorNone,
	),
	kindBookSeries: texts(
		restapi.BookSeriesMonitorAll, restapi.BookSeriesMonitorFuture,
		restapi.BookSeriesMonitorNone,
	),
}

const monitorMeaning = "A series takes all, future (episodes not aired " +
	"yet), missing (episodes without a file), existing (episodes with one), " +
	"pilot or none. An artist takes all, future (albums not released yet), " +
	"manual (only the albums the user picks) or none. A book takes both, " +
	"ebook, audiobook or none; a book series all, future or none, for its " +
	"ebooks."

var writers = []toolDef{
	define(requesters, mcp.Tool{
		Name: "request_title",
		Description: "File a request for a title that is not in the library, " +
			"for someone who runs this Streamline to approve. The id is the " +
			"external_id lookup gave: media_id for a movie, tvshow, book or " +
			"book_series, media_mbid for an artist or album. An album also " +
			"takes its artist's artist_mbid and artist_name. A single track " +
			"cannot be requested: request its album.",
		InputSchema: input[requestInput](oneOf(
			"media_type", texts(
				restapi.RequestMediaTypeMovie, restapi.RequestMediaTypeTvshow,
				restapi.RequestMediaTypeArtist, restapi.RequestMediaTypeAlbum,
				restapi.RequestMediaTypeBook, restapi.RequestMediaTypeBookSeries,
			)...,
		)),
	}, requestTitle),
	define(adders, mcp.Tool{
		Name: "add_title",
		Description: "Add a title to the library by the external_id lookup " +
			"gave. Streamline searches for and downloads on its own whatever is " +
			"monitored, so monitor decides what gets downloaded: ask the user " +
			"when they did not say. A movie takes yes or none. " +
			monitorMeaning + " To get only chosen albums of an artist, add the " +
			"artist with manual and then grab or monitor those albums; with all, " +
			"the whole discography starts downloading. An album is added with " +
			"its artist.",
		InputSchema: input[addInput](
			oneOf(
				"kind", kindMovie, kindSeries, kindArtist, kindBook, kindBookSeries,
			),
			oneOf("monitor", everyMonitorChoice()...),
		),
	}, addTitle),
	define(adders, mcp.Tool{
		Name: "set_monitoring",
		Description: "Change what Streamline searches for and downloads on its " +
			"own. A movie, series, season, episode, album or track takes " +
			"monitored, true or false; on a series or a season it covers every " +
			"episode. An artist, book or book_series takes monitor, and a series " +
			"takes monitor instead of monitored to pick its episodes. " +
			monitorMeaning + " Monitoring one track of an album that is not " +
			"monitored gets that track alone.",
		InputSchema: input[monitoringInput](
			oneOf(
				"kind", kindMovie, kindSeries, kindSeason, kindEpisode, kindArtist,
				kindAlbum, kindTrack, kindBook, kindBookSeries,
			),
			oneOf("monitor", everyMonitorChoice()...),
		),
	}, setMonitoring),
	define(adders, mcp.Tool{
		Name: "search_releases",
		Description: "Search the user's indexers for releases of a title of " +
			"the library, best first, to pick one for grab_release. Kind series " +
			"finds packs of the whole series, season packs of one season, " +
			"artist discography packs. A rejected release fails the title's " +
			"quality profile, for the reason given; a blocked one was refused " +
			"for this title before; no_seeders means nobody shares it, so it " +
			"would not download. Every search costs the indexers a request: " +
			"search once per title.",
		InputSchema: input[releaseTarget](releaseTargets...),
	}, searchReleases),
	define(adders, mcp.Tool{
		Name: "grab_release",
		Description: "Download one release search_releases returned, for the " +
			"title it was searched for: give the same target, and the release " +
			"object as it was returned. Files already in the library are not " +
			"replaced, with one exception: a book whose edition the user " +
			"changed keeps the old edition's file only until the new one is " +
			"imported.",
		InputSchema: input[grabInput](releaseTargets...),
	}, grabRelease),
}

var releaseTargets = []constraint{
	oneOf(
		"kind", kindMovie, kindSeries, kindSeason, kindEpisode, kindArtist,
		kindAlbum, kindBook,
	),
	oneOf(
		"format", texts(restapi.BookFormatEbook, restapi.BookFormatAudiobook)...,
	),
}

func everyMonitorChoice() []string {
	var all []string
	for _, kind := range []string{
		kindMovie, kindSeries, kindArtist, kindBook, kindBookSeries,
	} {
		for _, choice := range monitorChoices[kind] {
			all = addNew(all, choice)
		}
	}
	return all
}

// checkMonitor refuses a choice that belongs to another kind, which the schema
// cannot say.
func checkMonitor(kind, choice string) error {
	if choices := monitorChoices[kind]; !slices.Contains(choices, choice) {
		return fmt.Errorf("monitor for kind %s is %s", kind, either(choices))
	}
	return nil
}

type requestInput struct {
	MediaType      restapi.RequestMediaType `json:"media_type"`
	Title          string                   `json:"title"`
	MediaID        *uint32                  `json:"media_id,omitempty"`
	MediaMBID      *string                  `json:"media_mbid,omitempty"`
	ArtistMBID     *string                  `json:"artist_mbid,omitempty"     jsonschema:"album only"`
	ArtistName     *string                  `json:"artist_name,omitempty"     jsonschema:"album only"`
	QualityProfile *string                  `json:"quality_profile,omitempty" jsonschema:"only when the user names one"`
}

type requested struct {
	ID     uint32 `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

func requestTitle(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in requestInput,
) (requested, error) {
	r, err := post[restapi.Request](
		ctx, d, c, "/requests", nil, restapi.CreateRequestRequest{
			MediaType: in.MediaType, Title: in.Title,
			MediaId: in.MediaID, MediaMbid: in.MediaMBID,
			ArtistMbid: in.ArtistMBID, ArtistName: in.ArtistName,
			QualityProfile: in.QualityProfile,
		},
	)
	if err != nil {
		return requested{}, err
	}
	return requested{r.Id, r.Title, string(r.Status)}, nil
}

type addInput struct {
	Kind           string  `json:"kind"`
	ExternalID     string  `json:"external_id"`
	Monitor        string  `json:"monitor"`
	QualityProfile *string `json:"quality_profile,omitempty" jsonschema:"only when the user names one"`
}

type added struct {
	Kind          string `json:"kind"`
	ID            uint32 `json:"id"`
	Title         string `json:"title"`
	StillFetching bool   `json:"still_fetching,omitempty" jsonschema:"set while Streamline is still reading its albums or volumes from the catalog"`
}

func addTitle(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in addInput,
) (added, error) {
	if err := checkMonitor(in.Kind, in.Monitor); err != nil {
		return added{}, err
	}
	if in.Kind == kindArtist {
		a, err := post[restapi.MusicArtistDetail](
			ctx, d, c, "/music/artists", nil, restapi.AddMusicArtistRequest{
				Mbid: in.ExternalID, QualityProfile: in.QualityProfile,
				Monitor: new(restapi.MusicMonitor(in.Monitor)),
			},
		)
		return added{in.Kind, a.Id, a.Name, a.Hydrating}, err
	}

	n, err := strconv.ParseUint(in.ExternalID, 10, 32)
	if err != nil {
		return added{}, fmt.Errorf(
			"external_id for kind %s is the number lookup gave, not %q",
			in.Kind, in.ExternalID,
		)
	}
	id := uint32(n)
	switch in.Kind {
	case kindMovie:
		return addMovie(ctx, d, c, id, in)
	case kindSeries:
		s, err := post[restapi.TVShow](
			ctx, d, c, "/series", nil, restapi.AddSeriesRequest{
				TvdbId: id, QualityProfile: in.QualityProfile,
				Preset: new(restapi.AddSeriesRequestPreset(in.Monitor)),
			},
		)
		return added{Kind: in.Kind, ID: s.Id, Title: s.Title}, err
	case kindBook:
		b, err := post[restapi.Book](
			ctx, d, c, "/books", nil, restapi.AddBookRequest{
				HardcoverId: id, QualityProfile: in.QualityProfile,
				Monitor: new(restapi.BookMonitor(in.Monitor)),
			},
		)
		return added{Kind: in.Kind, ID: b.Id, Title: b.Title}, err
	default:
		s, err := post[restapi.BookSeries](
			ctx, d, c, "/books/series", nil, restapi.AddBookSeriesRequest{
				HardcoverId: id, QualityProfile: in.QualityProfile,
				Monitor: new(restapi.BookSeriesMonitor(in.Monitor)),
			},
		)
		return added{in.Kind, s.Id, s.Title, s.Hydrating}, err
	}
}

func addMovie(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	id uint32,
	in addInput,
) (added, error) {
	m, err := post[restapi.Movie](
		ctx, d, c, "/movies", nil, restapi.AddMovieRequest{
			TmdbId: id, QualityProfile: in.QualityProfile,
		},
	)
	if err != nil {
		return added{}, err
	}
	if in.Monitor == monitorNone {
		// The API adds every movie monitored. A client that hangs up here must
		// not leave it downloading one the user did not want downloaded.
		if err := patch(
			context.WithoutCancel(ctx), d, c,
			fmt.Sprintf("/movies/%d", m.Id),
			restapi.UpdateMovieRequest{Monitored: new(false)},
		); err != nil {
			return added{}, fmt.Errorf(
				"%s was added to the library (id %d) but is still monitored, so "+
					"Streamline may download it: %w", m.Title, m.Id, err,
			)
		}
	}
	return added{Kind: in.Kind, ID: m.Id, Title: m.Title}, nil
}

// target is the title of the library a tool acts on, or a part of one.
type target struct {
	Kind      string  `json:"kind"`
	ID        uint32  `json:"id"                   jsonschema:"the library id; for a season or an episode, the id of its series"`
	Season    *uint16 `json:"season,omitempty"     jsonschema:"the season's number, for kind season only; 0 is the specials"`
	EpisodeID *uint32 `json:"episode_id,omitempty" jsonschema:"for kind episode only: the id get_title or search_library gave"`
}

// path is where the API has the target. A season or an episode on a kind that
// takes none is refused: ignoring it would act on the whole title.
func (t target) path() (string, error) {
	switch {
	case t.Kind == kindSeason && t.Season == nil:
		return "", errors.New("kind season needs season, the season's number")
	case t.Kind == kindEpisode && t.EpisodeID == nil:
		return "", errors.New("kind episode needs episode_id")
	case t.Kind != kindSeason && t.Season != nil:
		return "", fmt.Errorf("season is for kind season only, not %s", t.Kind)
	case t.Kind != kindEpisode && t.EpisodeID != nil:
		return "", fmt.Errorf(
			"episode_id is for kind episode only, not %s", t.Kind,
		)
	}
	switch t.Kind {
	case kindMovie:
		return fmt.Sprintf("/movies/%d", t.ID), nil
	case kindSeries:
		return fmt.Sprintf("/series/%d", t.ID), nil
	case kindSeason:
		return fmt.Sprintf("/series/%d/seasons/%d", t.ID, *t.Season), nil
	case kindEpisode:
		return fmt.Sprintf("/series/%d/episodes/%d", t.ID, *t.EpisodeID), nil
	case kindArtist:
		return fmt.Sprintf("/music/artists/%d", t.ID), nil
	case kindAlbum:
		return fmt.Sprintf("/music/albums/%d", t.ID), nil
	case kindTrack:
		return fmt.Sprintf("/music/tracks/%d", t.ID), nil
	case kindBook:
		return fmt.Sprintf("/books/%d", t.ID), nil
	default:
		return fmt.Sprintf("/books/series/%d", t.ID), nil
	}
}

// done is the answer of a tool that has nothing to tell but that it worked.
type done struct {
	Result string `json:"result"`
}

type monitoringInput struct {
	target

	Monitored *bool  `json:"monitored,omitempty"`
	Monitor   string `json:"monitor,omitempty"`
}

func setMonitoring(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in monitoringInput,
) (done, error) {
	path, err := in.path()
	if err != nil {
		return done{}, err
	}
	body, err := in.body()
	if err != nil {
		return done{}, err
	}
	// Streamline searches for nothing of a series that is not monitored itself,
	// whatever its episodes say.
	idle, err := in.turnsOnPartOfIdleSeries(ctx, d, c)
	if err != nil {
		return done{}, err
	}
	if idle && in.Kind == kindSeries {
		return pickOfIdleSeries(ctx, d, c, path, body)
	}
	if err := patch(ctx, d, c, path, body); err != nil {
		return done{}, err
	}
	if idle {
		return done{
			"Monitoring changed, but the series itself is not monitored, so " +
				"nothing of it is searched for. Set monitor on kind series to " +
				"turn it on with the episodes the user wants.",
		}, nil
	}
	return done{"Monitoring changed."}, nil
}

func (in monitoringInput) turnsOnPartOfIdleSeries(
	ctx context.Context,
	d Dispatcher,
	c Caller,
) (bool, error) {
	switch in.Kind {
	case kindSeries:
		if in.Monitored != nil || in.Monitor == monitorNone {
			return false, nil
		}
	case kindSeason, kindEpisode:
		if !*in.Monitored {
			return false, nil
		}
	default:
		return false, nil
	}
	show, err := get[restapi.TVShow](
		ctx, d, c, fmt.Sprintf("/series/%d", in.ID), nil,
	)
	return !show.Monitored, err
}

// pickOfIdleSeries turns a series on, then narrows it to the preset in body.
// Turning it on monitors every episode, so the two cannot go in one call nor in
// the other order.
func pickOfIdleSeries(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	path string,
	body any,
) (done, error) {
	// A client that hangs up in between must not leave every episode wanted.
	ctx = context.WithoutCancel(ctx)
	if err := patch(
		ctx, d, c, path, restapi.PatchSeriesRequest{Monitored: new(true)},
	); err != nil {
		return done{}, err
	}
	if err := patch(ctx, d, c, path, body); err != nil {
		return done{}, fmt.Errorf(
			"every episode of the series is now monitored, not only the ones "+
				"asked for: %w", err,
		)
	}
	return done{"Monitoring changed."}, nil
}

func patch(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	path string,
	body any,
) error {
	return d.Do(ctx, c, http.MethodPatch, apiRoot+path, nil, body, nil)
}

func (in monitoringInput) body() (any, error) {
	switch in.Kind {
	case kindArtist, kindBook, kindBookSeries:
		if in.Monitored != nil {
			return nil, fmt.Errorf(
				"kind %s takes monitor (%s), not monitored",
				in.Kind, either(monitorChoices[in.Kind]),
			)
		}
	case kindSeries:
		if (in.Monitored == nil) == (in.Monitor == "") {
			return nil, errors.New(
				"kind series takes either monitored or monitor",
			)
		}
	default:
		if in.Monitored == nil || in.Monitor != "" {
			return nil, fmt.Errorf(
				"kind %s takes monitored, true or false, and no monitor", in.Kind,
			)
		}
	}
	if in.Monitored == nil {
		if err := checkMonitor(in.Kind, in.Monitor); err != nil {
			return nil, err
		}
	}

	switch in.Kind {
	case kindMovie:
		return restapi.UpdateMovieRequest{Monitored: in.Monitored}, nil
	case kindSeries:
		if in.Monitored != nil {
			return restapi.PatchSeriesRequest{Monitored: in.Monitored}, nil
		}
		return restapi.PatchSeriesRequest{
			Preset: new(restapi.PatchSeriesRequestPreset(in.Monitor)),
		}, nil
	case kindArtist:
		return restapi.PatchMusicArtistRequest{
			Monitor: new(restapi.MusicMonitor(in.Monitor)),
		}, nil
	case kindAlbum:
		return restapi.PatchMusicAlbumRequest{Monitored: in.Monitored}, nil
	case kindTrack:
		return restapi.PatchMusicTrackRequest{Monitored: in.Monitored}, nil
	case kindBook:
		return restapi.PatchBookRequest{
			Monitor: new(restapi.BookMonitor(in.Monitor)),
		}, nil
	case kindBookSeries:
		return restapi.PatchBookSeriesRequest{
			Monitor: new(restapi.BookSeriesMonitor(in.Monitor)),
		}, nil
	default:
		return restapi.MonitorToggleRequest{Monitored: *in.Monitored}, nil
	}
}

// releaseTarget is what a release is searched and grabbed for.
type releaseTarget struct {
	target

	Format string `json:"format,omitempty" jsonschema:"for kind book only; leave out for both"`
}

func (t releaseTarget) route() (string, url.Values, error) {
	path, err := t.path()
	if err != nil {
		return "", nil, err
	}
	if t.Format == "" {
		return path, nil, nil
	}
	if t.Kind != kindBook {
		return "", nil, fmt.Errorf("format is for kind book only, not %s", t.Kind)
	}
	return path, url.Values{"kind": {t.Format}}, nil
}

// release is what the API needs back to grab a release. The assistant returns
// it as it got it.
type release struct {
	Title       string              `json:"title"`
	DownloadURL string              `json:"download_url"       jsonschema:"opaque: return it unchanged"`
	Size        int64               `json:"size"`
	Seeders     uint32              `json:"seeders"`
	Leechers    *uint32             `json:"leechers,omitempty"`
	InfoURL     *string             `json:"info_url,omitempty"`
	Indexer     *string             `json:"indexer,omitempty"`
	Slot        *restapi.BookFormat `json:"slot,omitempty"`
}

type foundRelease struct {
	Title               string     `json:"title"`
	Size                int64      `json:"size"                            jsonschema:"in bytes"`
	Seeders             uint32     `json:"seeders"`
	NoSeeders           bool       `json:"no_seeders,omitempty"`
	Score               *int       `json:"score,omitempty"`
	Rejected            bool       `json:"rejected,omitempty"`
	RejectReason        string     `json:"reject_reason,omitempty"`
	PreviouslyGrabbedAt *time.Time `json:"previously_grabbed_at,omitempty"`
	BlockedAt           *time.Time `json:"blocked_at,omitempty"`
	Release             release    `json:"release"`
}

type releaseList struct {
	Items       []foundRelease `json:"items"`
	Omitted     int            `json:"omitted,omitempty"      jsonschema:"releases left out, below the ones listed"`
	HiddenPacks int            `json:"hidden_packs,omitempty" jsonschema:"season and series packs that cover the episode, which a search for its season or its series lists"`
}

func searchReleases(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in releaseTarget,
) (releaseList, error) {
	path, query, err := in.route()
	if err != nil {
		return releaseList{}, err
	}
	var found restapi.SearchResultList
	switch in.Kind {
	case kindMovie:
		found.Items, err = post[[]restapi.SearchResult](
			ctx, d, c, path+"/search", query, nil,
		)
	case kindSeries, kindArtist:
		found, err = post[restapi.SearchResultList](
			ctx, d, c, path+"/browse", query, nil,
		)
	default:
		found, err = post[restapi.SearchResultList](
			ctx, d, c, path+"/search", query, nil,
		)
	}
	if err != nil {
		return releaseList{}, err
	}

	// The API orders by score, which a rejected release has too.
	slices.SortStableFunc(found.Items, func(a, b restapi.SearchResult) int {
		return first(!val(a.Rejected), !val(b.Rejected))
	})
	shown := found.Items[:min(releaseCap, len(found.Items))]
	out := releaseList{
		Items:       make([]foundRelease, len(shown)),
		Omitted:     len(found.Items) - len(shown),
		HiddenPacks: val(found.HiddenPacks),
	}
	for i, r := range shown {
		out.Items[i] = foundRelease{
			Title: r.Title, Size: r.Size, Seeders: r.Seeders,
			NoSeeders: val(r.NoSeeders), Score: r.Score,
			Rejected: val(r.Rejected), RejectReason: val(r.RejectReason),
			PreviouslyGrabbedAt: r.PreviouslyGrabbedAt, BlockedAt: r.BlockedAt,
			Release: release{
				Title: r.Title, DownloadURL: r.DownloadUrl, Size: r.Size,
				Seeders: r.Seeders, Leechers: r.Leechers, InfoURL: r.InfoUrl,
				Indexer: r.Indexer, Slot: r.Slot,
			},
		}
	}
	return out, nil
}

type grabInput struct {
	releaseTarget

	Release         release `json:"release"`
	ReplaceExisting bool    `json:"replace_existing,omitempty" jsonschema:"always refused: replacing files is done in the web interface"`
}

func grabRelease(
	ctx context.Context,
	d Dispatcher,
	c Caller,
	in grabInput,
) (done, error) {
	// The API takes a magnet or a link too. Text the assistant read somewhere
	// must not get a torrent of its choosing downloaded.
	if !strings.HasPrefix(
		in.Release.DownloadURL, restapi.ReleaseHandlePrefix,
	) {
		return done{}, errForeignRelease
	}
	if in.ReplaceExisting {
		return done{}, errReplaces
	}
	path, query, err := in.route()
	if err != nil {
		return done{}, err
	}
	r := in.Release
	if err := d.Do(
		ctx, c, http.MethodPost, apiRoot+path+"/grab", query,
		restapi.SearchResult{
			Title: r.Title, DownloadUrl: r.DownloadURL, Size: r.Size,
			Seeders: r.Seeders, Leechers: r.Leechers, InfoUrl: r.InfoURL,
			Indexer: r.Indexer, Slot: r.Slot,
		}, nil,
	); err != nil {
		return done{}, err
	}
	return done{
		"The download client has the release. downloads shows its progress.",
	}, nil
}
