package metadata

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/internal/buildinfo"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/otelx"
)

const (
	// maxMusicReleaseResponse bounds the heavy release call, whose
	// relationship expansion of a large release outgrows maxProviderResponse's
	// intent while staying far below it in practice.
	maxMusicReleaseResponse = 8 << 20

	genreListTTL = 24 * time.Hour

	// mbDefaultRetryAfter is how long a rate-limit answer with no usable
	// Retry-After asks callers to leave MusicBrainz alone.
	mbDefaultRetryAfter = time.Minute

	maxLookupGenres = 5
)

var (
	// ErrNotFound is a provider answering 404 for an id.
	ErrNotFound = errors.New("metadata: not found")

	deezerArtistRe = regexp.MustCompile(`deezer\.com/(?:[a-z]{2}/)?artist/(\d+)`)
	wikidataIDRe   = regexp.MustCompile(`/(Q\d+)$`)
	commonsFileRe  = regexp.MustCompile(
		`^https://commons\.wikimedia\.org/wiki/File:([^/?#]+)$`,
	)
	featJoinRe = regexp.MustCompile(`(?i)\b(feat\.?|featuring|ft\.?)(\s|$)`)
)

// MusicBrainz is the MusicProvider implementation. No API key; MusicBrainz
// mandates a descriptive User-Agent and at most 1 request/second
// (metadata.musicbrainz_interval, lifted for a mirror), shared by every
// caller through one limiter.
type MusicBrainz struct {
	client  *http.Client
	limiter *mbLimiter
	baseURL string

	genreMu      sync.Mutex
	genres       map[string]struct{}
	genresLoaded time.Time

	deezerShared memo[bool]
}

func NewMusicBrainz() *MusicBrainz {
	c := *otelx.HTTPClient
	// fetch follows a redirect itself, on the configured server.
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	m := config.Get().Metadata
	interval := m.MusicBrainzIntervalDuration()
	return &MusicBrainz{
		client:  &c,
		limiter: newMBLimiter(interval, backgroundGapFactor*interval),
		baseURL: strings.TrimRight(m.MusicBrainzURL, "/") + "/ws/2",
	}
}

// userAgent names streamline to the providers that ask clients to identify
// themselves.
func userAgent() string {
	version := buildinfo.Version
	if version == "" {
		version = "dev"
	}
	return "streamline/" + version + " (https://github.com/datahearth/streamline)"
}

// maxMBRedirects bounds the merges followed for one lookup.
const maxMBRedirects = 3

// redirectedPath is the web-service path a redirect names, without its host:
// MusicBrainz answers the lookup of a merged entity with a 301 to the entity
// it was merged into, and a mirror builds that address from the host name it
// was configured with, which need not be one this process can reach or one
// that serves the web service at all.
func redirectedPath(location string) (string, bool) {
	u, err := url.Parse(location)
	if err != nil {
		return "", false
	}
	_, path, ok := strings.Cut(u.EscapedPath(), "/ws/2/")
	if !ok || path == "" {
		return "", false
	}
	return "/" + path, true
}

// fetch waits for a token, issues the GET and hands the body to read. A 503 is
// MusicBrainz enforcing its limit and surfaces as *RateLimitedError; a 404 as
// ErrNotFound. A redirect to another web-service path is asked for on the
// configured server, with the same parameters.
func (m *MusicBrainz) fetch(
	ctx context.Context,
	path string,
	params url.Values,
	read func(io.Reader) error,
) error {
	return m.fetchHop(ctx, path, params, read, 0)
}

func (m *MusicBrainz) fetchHop(
	ctx context.Context,
	path string,
	params url.Values,
	read func(io.Reader) error,
	hop int,
) error {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.get",
		trace.WithAttributes(attribute.String("musicbrainz.endpoint", path)))
	defer span.End()

	if err := m.limiter.Wait(ctx); err != nil {
		return otelx.RecordSpanError(span, err)
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, m.baseURL+path+"?"+params.Encode(), nil,
	)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	req.Header.Set("User-Agent", userAgent())

	resp, err := m.client.Do(req)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	defer resp.Body.Close()

	recordProviderStatus(ctx, resp.StatusCode)
	switch resp.StatusCode {
	case http.StatusOK:
		return otelx.RecordSpanError(span, read(resp.Body))
	case http.StatusNotFound:
		return otelx.RecordSpanError(span,
			fmt.Errorf("musicbrainz: %s: %w", path, ErrNotFound))
	case http.StatusMovedPermanently, http.StatusFound,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		to, ok := redirectedPath(resp.Header.Get("Location"))
		if ok && to != path && hop < maxMBRedirects {
			return otelx.RecordSpanError(span,
				m.fetchHop(ctx, to, params, read, hop+1))
		}
	case http.StatusServiceUnavailable, http.StatusTooManyRequests:
		// MusicBrainz throttles with 503 and names it in these headers. A 503
		// carrying neither is a server that could not answer (a mirror whose
		// search backend timed out), and holding the limiter for it would
		// stop every background call over one slow query.
		if resp.StatusCode == http.StatusServiceUnavailable &&
			resp.Header.Get("Retry-After") == "" &&
			resp.Header.Get("X-RateLimit-Zone") == "" {
			slog.WarnContext(ctx, "musicbrainz unavailable",
				"musicbrainz.endpoint", path, "http.status_code", resp.StatusCode)
			return otelx.RecordSpanError(span,
				fmt.Errorf("musicbrainz: %s: %w", path, ErrUnavailable))
		}
		retry := mbDefaultRetryAfter
		// MusicBrainz's busy 503 can carry Retry-After: 0, which taken at its
		// word leaves the hydration worker retrying every 2s.
		if v := resp.Header.Get("Retry-After"); v != "" {
			if d := parseRetryAfter(v, time.Now()); d > 0 {
				retry = d
			}
		}
		slog.WarnContext(ctx, "musicbrainz rate limited",
			"musicbrainz.endpoint", path, "http.status_code", resp.StatusCode,
			// "global" is MusicBrainz shedding load for every client, not a
			// limit on this instance.
			"musicbrainz.ratelimit_zone", resp.Header.Get("X-RateLimit-Zone"),
			"retry_after", retry.Round(time.Second))
		m.limiter.hold(retry)
		return otelx.RecordSpanError(span, &RateLimitedError{RetryAfter: retry})
	}
	slog.WarnContext(ctx, "musicbrainz request non-200",
		"musicbrainz.endpoint", path, "http.status_code", resp.StatusCode)
	return otelx.RecordSpanError(span,
		fmt.Errorf("musicbrainz: %s returned %d", path, resp.StatusCode))
}

func (m *MusicBrainz) getMax(
	ctx context.Context,
	path string,
	params url.Values,
	limit int64,
	out any,
) error {
	params.Set("fmt", "json")
	return m.fetch(ctx, path, params, func(r io.Reader) error {
		return otelx.DecodeJSON(r, limit, out)
	})
}

func (m *MusicBrainz) get(
	ctx context.Context,
	path string,
	params url.Values,
	out any,
) error {
	return m.getMax(ctx, path, params, maxProviderResponse, out)
}

// genreSet is MusicBrainz's controlled genre list, refreshed at most once a
// day. A failed fetch keeps the stale list, or none, and is not an error: a
// search is worth more without genres than not at all.
func (m *MusicBrainz) genreSet(ctx context.Context) map[string]struct{} {
	m.genreMu.Lock()
	defer m.genreMu.Unlock()
	if m.genres != nil && time.Since(m.genresLoaded) < genreListTTL {
		return m.genres
	}
	set := map[string]struct{}{}
	err := m.fetch(ctx, "/genre/all", url.Values{"fmt": {"txt"}},
		func(r io.Reader) error {
			sc := bufio.NewScanner(io.LimitReader(r, maxProviderResponse))
			for sc.Scan() {
				if g := strings.ToLower(strings.TrimSpace(sc.Text())); g != "" {
					set[g] = struct{}{}
				}
			}
			return sc.Err()
		})
	if err != nil {
		slog.WarnContext(ctx, "musicbrainz genre list not fetched", "error", err)
		return m.genres
	}
	m.genres, m.genresLoaded = set, time.Now()
	return set
}

type mbTag struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type mbArea struct {
	Name string `json:"name"`
}

type mbArtist struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	SortName       string   `json:"sort-name"`
	Disambiguation string   `json:"disambiguation"`
	Score          uint8    `json:"score"`
	Type           string   `json:"type"`
	Area           *mbArea  `json:"area"`
	BeginArea      *mbArea  `json:"begin-area"`
	LifeSpan       lifeSpan `json:"life-span"`
	Tags           []mbTag  `json:"tags"`
	Genres         []mbTag  `json:"genres"`
	Relations      []mbRel  `json:"relations"`
	Aliases        []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"aliases"`
}

// aliases leaves out search hints, which are misspellings filed to help
// MusicBrainz's own search. A legal name stays: it is where a performer's
// romanized name is often filed ("Gen Hoshino" for 星野源).
func (a mbArtist) aliases() []string {
	out := []string{}
	for _, al := range a.Aliases {
		out = appendAlias(out, a.Name, al.Name, al.Type == "Search hint")
	}
	return out
}

// appendAlias adds name to out unless skip, or it is empty, primary itself or
// already listed, case aside.
func appendAlias(out []string, primary, name string, skip bool) []string {
	name = strings.TrimSpace(name)
	if skip || name == "" || strings.EqualFold(name, primary) ||
		slices.ContainsFunc(out, func(o string) bool {
			return strings.EqualFold(o, name)
		}) {
		return out
	}
	return append(out, name)
}

type lifeSpan struct {
	Begin string `json:"begin"`
	End   string `json:"end"`
	Ended bool   `json:"ended"`
}

func (a mbArtist) toResult() ArtistResult {
	return ArtistResult{
		MBID:           a.ID,
		Name:           a.Name,
		SortName:       a.SortName,
		Disambiguation: a.Disambiguation,
		Score:          a.Score,
		Type:           artistKind(a.Type),
		Area:           joinAreas(a.BeginArea, a.Area),
		Since:          yearOf(a.LifeSpan.Begin),
	}
}

func artistKind(t string) string {
	switch t {
	case "Person":
		return "person"
	case "Group", "Orchestra", "Choir":
		return "group"
	}
	return ""
}

func joinAreas(areas ...*mbArea) string {
	var parts []string
	for _, a := range areas {
		if a != nil && a.Name != "" && !slices.Contains(parts, a.Name) {
			parts = append(parts, a.Name)
		}
	}
	return strings.Join(parts, ", ")
}

// yearOf reads the year of a MusicBrainz date (YYYY, YYYY-MM or YYYY-MM-DD).
func yearOf(date string) uint16 {
	if len(date) < 4 {
		return 0
	}
	y, err := strconv.ParseUint(date[:4], 10, 16)
	if err != nil {
		return 0
	}
	return uint16(y)
}

// topTag is the highest-count tag for which keep is true.
func topTag(tags []mbTag, keep func(string) bool) string {
	best, bestCount := "", -1
	for _, t := range tags {
		if keep(strings.ToLower(t.Name)) && t.Count > bestCount {
			best, bestCount = t.Name, t.Count
		}
	}
	return titleCase(best)
}

func titleCase(s string) string {
	prev := ' '
	return strings.Map(func(r rune) rune {
		out := r
		if unicode.IsSpace(prev) || prev == '-' || prev == '/' {
			out = unicode.ToUpper(r)
		}
		prev = r
		return out
	}, s)
}

func (m *MusicBrainz) SearchArtists(
	ctx context.Context,
	query string,
) ([]ArtistResult, error) {
	var payload struct {
		Artists []mbArtist `json:"artists"`
	}
	params := url.Values{"query": {query}, "limit": {"20"}}
	if err := m.get(ctx, "/artist", params, &payload); err != nil {
		return nil, err
	}
	var genres map[string]struct{}
	for _, a := range payload.Artists {
		if len(a.Tags) > 0 {
			genres = m.genreSet(ctx)
			break
		}
	}
	results := make([]ArtistResult, 0, len(payload.Artists))
	for _, a := range payload.Artists {
		r := a.toResult()
		r.Genre = topTag(a.Tags, func(n string) bool {
			_, ok := genres[n]
			return ok
		})
		results = append(results, r)
	}
	return results, nil
}

type mbReleaseGroup struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	PrimaryType      string   `json:"primary-type"`
	SecondaryTypes   []string `json:"secondary-types"`
	FirstReleaseDate string   `json:"first-release-date"`
	Genres           []mbTag  `json:"genres"`
	Aliases          []struct {
		Name string `json:"name"`
	} `json:"aliases"`
}

func (rg mbReleaseGroup) toInfo() ReleaseGroupInfo {
	info := ReleaseGroupInfo{MBID: rg.ID, Title: rg.Title, Type: mapAlbumType(rg)}
	if t, ok := parseMBDate(rg.FirstReleaseDate); ok {
		info.ReleaseDate = &t
		info.OriginalDate = rg.FirstReleaseDate
	}
	return info
}

// parseMBDate reads a MusicBrainz date, which may be YYYY, YYYY-MM or
// YYYY-MM-DD.
func parseMBDate(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02", "2006-01", "2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// topGenres returns at most maxLookupGenres genre names, most voted first.
func topGenres(tags []mbTag) []string {
	sorted := slices.Clone(tags)
	slices.SortStableFunc(sorted, func(a, b mbTag) int { return b.Count - a.Count })
	out := []string{}
	for _, g := range sorted {
		if len(out) == maxLookupGenres {
			break
		}
		out = append(out, titleCase(g.Name))
	}
	return out
}

func luceneQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// luceneEscape backslash-escapes the characters Lucene reads as syntax, so a
// person's free text cannot turn into an operator.
func luceneEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`+-&|!(){}[]^"~*?:\/`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

const releaseGroupSearchLimit = 20

func (m *MusicBrainz) SearchReleaseGroups(
	ctx context.Context,
	artist, album string,
) ([]ReleaseGroupSearchResult, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.search_release_groups",
		trace.WithAttributes(
			attribute.String("musicbrainz.artist", artist),
			attribute.String("musicbrainz.album", album),
		))
	defer span.End()

	q := "releasegroup:" + luceneQuote(album)
	if artist != "" {
		q += " AND artist:" + luceneQuote(artist)
	}
	res, err := m.searchReleaseGroups(ctx, q, 10)
	return res, otelx.RecordSpanError(span, err)
}

// SearchReleaseGroupsFreeText matches the text against release-group titles and
// artist credits in one request, for a person typing into a picker.
func (m *MusicBrainz) SearchReleaseGroupsFreeText(
	ctx context.Context,
	query string,
) ([]ReleaseGroupSearchResult, error) {
	ctx, span := tracer.Start(
		ctx,
		"metadata.musicbrainz.search_release_groups_free_text",
	)
	defer span.End()

	text := luceneEscape(strings.TrimSpace(query))
	q := "releasegroup:(" + text + ") OR artist:(" + text + ")"
	res, err := m.searchReleaseGroups(ctx, q, releaseGroupSearchLimit)
	return res, otelx.RecordSpanError(span, err)
}

// GenreAlbumsMax is how many ids StudioAlbumsOfGenre takes: every match fits
// in the one page of 100 a MusicBrainz search answers at most.
const GenreAlbumsMax = 100

func (m *MusicBrainz) StudioAlbumsOfGenre(
	ctx context.Context,
	genre string,
	mbids []string,
) ([]ReleaseGroupSearchResult, error) {
	if len(mbids) == 0 {
		return nil, nil
	}
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.studio_albums_of_genre",
		trace.WithAttributes(attribute.String("musicbrainz.genre", genre)))
	defer span.End()

	q := "rgid:(" + strings.Join(mbids, " OR ") + ") AND tag:" + luceneQuote(genre) +
		" AND primarytype:album AND NOT secondarytype:(Compilation OR Live" +
		` OR Remix OR "DJ-mix" OR "Mixtape/Street" OR Demo)`
	hits, err := m.releaseGroupHits(ctx, q, GenreAlbumsMax)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	var results []ReleaseGroupSearchResult
	for _, h := range hits {
		if isMainGenre(genre, h.Tags) {
			results = append(results, h.toResult())
		}
	}
	return results, nil
}

// isMainGenre reports whether the genre holds at least half the votes of the
// most voted tag. MusicBrainz users write "hip hop" and "hip-hop" alike.
func isMainGenre(genre string, tags []mbTag) bool {
	fold := func(s string) string {
		return strings.ReplaceAll(strings.ToLower(s), "-", " ")
	}
	votes, top := 0, 0
	for _, t := range tags {
		top = max(top, t.Count)
		if fold(t.Name) == fold(genre) {
			votes = max(votes, t.Count)
		}
	}
	return votes > 0 && 2*votes >= top
}

func (m *MusicBrainz) searchReleaseGroups(
	ctx context.Context,
	q string,
	limit int,
) ([]ReleaseGroupSearchResult, error) {
	hits, err := m.releaseGroupHits(ctx, q, limit)
	if err != nil {
		return nil, err
	}
	results := make([]ReleaseGroupSearchResult, len(hits))
	for i, h := range hits {
		results[i] = h.toResult()
	}
	return results, nil
}

type mbReleaseGroupHit struct {
	mbReleaseGroup
	Score        uint8   `json:"score"`
	Tags         []mbTag `json:"tags"`
	ArtistCredit []struct {
		Artist struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"artist"`
	} `json:"artist-credit"`
}

func (h mbReleaseGroupHit) toResult() ReleaseGroupSearchResult {
	res := ReleaseGroupSearchResult{ReleaseGroupInfo: h.toInfo(), Score: h.Score}
	if len(h.ArtistCredit) > 0 {
		res.ArtistMBID = h.ArtistCredit[0].Artist.ID
		res.ArtistName = h.ArtistCredit[0].Artist.Name
	}
	return res
}

func (m *MusicBrainz) releaseGroupHits(
	ctx context.Context,
	q string,
	limit int,
) ([]mbReleaseGroupHit, error) {
	var payload struct {
		ReleaseGroups []mbReleaseGroupHit `json:"release-groups"`
	}
	params := url.Values{"query": {q}, "limit": {strconv.Itoa(limit)}}
	if err := m.get(ctx, "/release-group", params, &payload); err != nil {
		return nil, err
	}
	return payload.ReleaseGroups, nil
}

const recordingSearchLimit = 25

// SearchRecordings matches the text against recording titles and artist
// credits in one request, for a person typing.
func (m *MusicBrainz) SearchRecordings(
	ctx context.Context,
	query string,
) ([]RecordingSearchResult, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.search_recordings")
	defer span.End()

	var payload struct {
		Recordings []struct {
			ID           string     `json:"id"`
			Title        string     `json:"title"`
			Length       uint32     `json:"length"`
			ArtistCredit []mbCredit `json:"artist-credit"`
			Releases     []struct {
				Title        string         `json:"title"`
				Status       string         `json:"status"`
				Date         string         `json:"date"`
				ArtistCredit []mbCredit     `json:"artist-credit"`
				ReleaseGroup mbReleaseGroup `json:"release-group"`
			} `json:"releases"`
		} `json:"recordings"`
	}
	text := luceneEscape(strings.TrimSpace(query))
	params := url.Values{
		"query": {"recording:(" + text + ") OR artist:(" + text + ")"},
		"limit": {strconv.Itoa(recordingSearchLimit)},
	}
	if err := m.get(ctx, "/recording", params, &payload); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	results := make([]RecordingSearchResult, 0, len(payload.Recordings))
	for _, rec := range payload.Recordings {
		res := RecordingSearchResult{
			MBID: rec.ID, Title: rec.Title, Duration: rec.Length / 1000,
		}
		if len(rec.ArtistCredit) > 0 {
			res.ArtistMBID = rec.ArtistCredit[0].Artist.ID
			res.ArtistName = rec.ArtistCredit[0].Artist.Name
		}
		for _, rel := range rec.Releases {
			// A release names its own credit only where it differs from the
			// recording's, as on a compilation.
			artist := res.ArtistMBID
			if len(rel.ArtistCredit) > 0 {
				artist = rel.ArtistCredit[0].Artist.ID
			}
			title := rel.ReleaseGroup.Title
			if title == "" {
				title = rel.Title
			}
			res.Releases = append(res.Releases, RecordingRelease{
				GroupMBID:  rel.ReleaseGroup.ID,
				Title:      title,
				Type:       mapAlbumType(rel.ReleaseGroup),
				Date:       rel.Date,
				Official:   rel.Status == "Official",
				ArtistMBID: artist,
			})
		}
		results = append(results, res)
	}
	return results, nil
}

// RecordingReleases browses the releases holding the recording, a page of
// 100 at a time.
func (m *MusicBrainz) RecordingReleases(
	ctx context.Context,
	recordingMBID string,
) ([]string, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.recording_releases",
		trace.WithAttributes(attribute.String("musicbrainz.mbid", recordingMBID)))
	defer span.End()

	var ids []string
	for {
		var page struct {
			Count    int `json:"release-count"`
			Releases []struct {
				ID string `json:"id"`
			} `json:"releases"`
		}
		params := url.Values{
			"recording": {recordingMBID},
			"limit":     {"100"},
			"offset":    {strconv.Itoa(len(ids))},
		}
		if err := m.get(ctx, "/release", params, &page); err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		for _, r := range page.Releases {
			ids = append(ids, r.ID)
		}
		if len(ids) >= page.Count || len(page.Releases) == 0 {
			return ids, nil
		}
	}
}

func mapAlbumType(rg mbReleaseGroup) AlbumType {
	for _, s := range rg.SecondaryTypes {
		switch s {
		case "Compilation":
			return AlbumTypeCompilation
		case "Live":
			return AlbumTypeLive
		case "Remix", "DJ-mix", "Mixtape/Street", "Demo":
			return AlbumTypeOther
		}
	}
	switch rg.PrimaryType {
	case "Album":
		return AlbumTypeAlbum
	case "EP":
		return AlbumTypeEP
	case "Single":
		return AlbumTypeSingle
	}
	return AlbumTypeOther
}

type mbRel struct {
	Type       string   `json:"type"`
	TargetType string   `json:"target-type"`
	Direction  string   `json:"direction"`
	Attributes []string `json:"attributes"`
	Begin      string   `json:"begin"`
	End        string   `json:"end"`
	Ended      bool     `json:"ended"`
	Artist     *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
	URL *struct {
		Resource string `json:"resource"`
	} `json:"url"`
	Place *struct {
		Name string `json:"name"`
	} `json:"place"`
	Work *struct {
		Relations []mbRel `json:"relations"`
	} `json:"work"`
}

func (m *MusicBrainz) GetArtist(
	ctx context.Context,
	mbid string,
) (*ArtistDetails, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.get_artist",
		trace.WithAttributes(attribute.String("musicbrainz.mbid", mbid)))
	defer span.End()

	var artist mbArtist
	if err := m.get(
		ctx,
		"/artist/"+url.PathEscape(mbid),
		url.Values{"inc": {"genres+artist-rels+url-rels+aliases"}},
		&artist,
	); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	details := &ArtistDetails{
		ArtistResult: artist.toResult(),
		Origin:       joinAreas(artist.BeginArea, artist.Area),
	}
	details.Aliases = artist.aliases()
	if g := topGenres(artist.Genres); len(g) > 0 {
		details.Genres = g
	}
	if len(details.Genres) > 0 {
		details.Genre = details.Genres[0]
	}
	for _, rel := range artist.Relations {
		switch {
		case rel.Type == "member of band" && rel.Direction == "backward" &&
			rel.Artist != nil:
			details.Members = mergeMember(details.Members, memberOf(rel))
		case rel.URL != nil:
			readURLRel(rel, details)
		}
	}

	for offset := 0; ; {
		var page struct {
			Count         int              `json:"release-group-count"`
			ReleaseGroups []mbReleaseGroup `json:"release-groups"`
		}
		// website-default leaves out the release groups with no official
		// release (fan remix compilations, bootleg live recordings), as the
		// MusicBrainz site does: as albums they would be wanted and searched for.
		params := url.Values{
			"artist":               {mbid},
			"limit":                {"100"},
			"offset":               {fmt.Sprint(offset)},
			"release-group-status": {"website-default"},
		}
		if err := m.get(ctx, "/release-group", params, &page); err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		for _, rg := range page.ReleaseGroups {
			details.ReleaseGroups = append(details.ReleaseGroups, rg.toInfo())
		}
		offset += len(page.ReleaseGroups)
		if offset >= page.Count || len(page.ReleaseGroups) == 0 {
			break
		}
	}
	return details, nil
}

// ArtistArt is what MusicBrainz links as one artist's picture: its Deezer
// page and its own image (a Wikimedia Commons file), each empty when none.
type ArtistArt struct {
	DeezerID uint32
	ImageURL string
}

// ArtistArt reads one artist's url-rels for the links a search result never
// carries: the lookup art proxy's way to tell namesakes apart.
func (m *MusicBrainz) ArtistArt(
	ctx context.Context,
	mbid string,
) (ArtistArt, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.artist_art",
		trace.WithAttributes(attribute.String("musicbrainz.mbid", mbid)))
	defer span.End()

	var artist mbArtist
	if err := m.get(
		ctx,
		"/artist/"+url.PathEscape(mbid),
		url.Values{"inc": {"url-rels"}},
		&artist,
	); err != nil {
		return ArtistArt{}, otelx.RecordSpanError(span, err)
	}
	var d ArtistDetails
	var art ArtistArt
	for _, rel := range artist.Relations {
		if rel.URL == nil {
			continue
		}
		readURLRel(rel, &d)
		if rel.Type == "image" && art.ImageURL == "" {
			art.ImageURL = commonsImageURL(rel.URL.Resource)
		}
	}
	art.DeezerID = d.DeezerID
	return art, nil
}

// commonsImageURL turns a Wikimedia Commons file page into a 500 px
// rendition of the file, "" for any other address.
func commonsImageURL(resource string) string {
	m := commonsFileRe.FindStringSubmatch(resource)
	if m == nil {
		return ""
	}
	return "https://commons.wikimedia.org/wiki/Special:FilePath/" + m[1] + "?width=500"
}

// deezerSharedTTL is how long DeezerArtistShared remembers an answer: the
// tiles of one search ask about the same page, and editors rarely move it.
const deezerSharedTTL = 24 * time.Hour

// DeezerArtistShared reports whether more than one MusicBrainz artist links
// the Deezer artist page id. Deezer files namesakes under one page, and
// MusicBrainz then links the grunge Nirvana and the 60s UK band to the same
// one, whose picture is only ever one of them. A page MusicBrainz does not
// know is not shared.
func (m *MusicBrainz) DeezerArtistShared(
	ctx context.Context,
	id uint32,
) (bool, error) {
	key := strconv.FormatUint(uint64(id), 10)
	if shared, ok := m.deezerShared.get(key); ok {
		return shared, nil
	}
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.deezer_artist_shared",
		trace.WithAttributes(attribute.Int64("deezer.artist_id", int64(id))))
	defer span.End()

	var payload struct {
		Relations []mbRel `json:"relations"`
	}
	err := m.get(ctx, "/url", url.Values{
		"resource": {"https://www.deezer.com/artist/" + key},
		"inc":      {"artist-rels"},
	}, &payload)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return false, otelx.RecordSpanError(span, err)
	}
	artists := map[string]struct{}{}
	for _, rel := range payload.Relations {
		if rel.Artist != nil {
			artists[rel.Artist.ID] = struct{}{}
		}
	}
	shared := len(artists) > 1
	m.deezerShared.put(key, shared, deezerSharedTTL)
	return shared, nil
}

var ignoredMemberAttributes = []string{"original", "additional"}

// mergeMember folds one more membership relation into the list. MusicBrainz files
// a relation per instrument and per stint, so one person arrives several times.
func mergeMember(members []ArtistMemberInfo, m ArtistMemberInfo) []ArtistMemberInfo {
	i := slices.IndexFunc(
		members,
		func(x ArtistMemberInfo) bool { return x.MBID == m.MBID },
	)
	if i < 0 {
		return append(members, m)
	}
	cur := &members[i]
	for _, inst := range m.Instruments {
		if !slices.Contains(cur.Instruments, inst) {
			cur.Instruments = append(cur.Instruments, inst)
		}
	}
	if m.FromYear != 0 && (cur.FromYear == 0 || m.FromYear < cur.FromYear) {
		cur.FromYear = m.FromYear
	}
	if !cur.Ended || !m.Ended {
		cur.Ended, cur.ToYear = false, 0
	} else {
		cur.ToYear = max(cur.ToYear, m.ToYear)
	}
	return members
}

func memberOf(rel mbRel) ArtistMemberInfo {
	mem := ArtistMemberInfo{
		Name:     rel.Artist.Name,
		MBID:     rel.Artist.ID,
		FromYear: yearOf(rel.Begin),
		ToYear:   yearOf(rel.End),
		Ended:    rel.Ended,
	}
	for _, a := range rel.Attributes {
		if !slices.Contains(ignoredMemberAttributes, strings.ToLower(a)) {
			mem.Instruments = append(mem.Instruments, a)
		}
	}
	return mem
}

func readURLRel(rel mbRel, d *ArtistDetails) {
	switch {
	case rel.Type == "wikidata":
		if m := wikidataIDRe.FindStringSubmatch(rel.URL.Resource); m != nil {
			d.WikidataID = m[1]
		}
	case d.DeezerID == 0:
		if m := deezerArtistRe.FindStringSubmatch(rel.URL.Resource); m != nil {
			if id, err := strconv.ParseUint(m[1], 10, 32); err == nil {
				d.DeezerID = uint32(id)
			}
		}
	}
}

type mbRelease struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Disambig string `json:"disambiguation"`
	Status   string `json:"status"`
	Date     string `json:"date"`
	Barcode  string `json:"barcode"`
	Country  string `json:"country"`
	Text     struct {
		Script string `json:"script"`
	} `json:"text-representation"`
	LabelInfo []mbLabelInfo   `json:"label-info"`
	Media     []mbMedium      `json:"media"`
	Relations []mbRel         `json:"relations"`
	RG        *mbReleaseGroup `json:"release-group"`
	Art       struct {
		Front bool `json:"front"`
	} `json:"cover-art-archive"`
}

type mbLabelInfo struct {
	CatalogNumber string `json:"catalog-number"`
	Label         *struct {
		Name string `json:"name"`
	} `json:"label"`
}

type mbMedium struct {
	Position   uint8     `json:"position"`
	Title      string    `json:"title"`
	Format     string    `json:"format"`
	TrackCount int       `json:"track-count"`
	Tracks     []mbTrack `json:"tracks"`
}

type mbTrack struct {
	ID           string     `json:"id"`
	Position     uint16     `json:"position"`
	Title        string     `json:"title"`
	Length       uint32     `json:"length"`
	Recording    mbRecord   `json:"recording"`
	ArtistCredit []mbCredit `json:"artist-credit"`
}

// duration is the length this release gives the track, else the recording's
// own: many releases carry no track lengths while their recordings do.
func (t mbTrack) duration() uint32 {
	if t.Length != 0 {
		return t.Length / 1000
	}
	return t.Recording.Length / 1000
}

type mbRecord struct {
	ID        string  `json:"id"`
	Length    uint32  `json:"length"`
	Relations []mbRel `json:"relations"`
}

type mbCredit struct {
	Name       string `json:"name"`
	JoinPhrase string `json:"joinphrase"`
	Artist     struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
}

// canonicalRelease is the release an album follows when nobody picked one:
// among the official releases, a sung one before a release without its vocals
// (instrumentals, karaoke), and the censorship prefs.Lyrics asks for before
// the other (releaseVariant), then the one of the most preferred format family,
// then of the most preferred country (prefs, both orders empty by default),
// then the earliest. Among releases out the same day the one with the fewest
// audio tracks wins, then the fewest audio discs, then the first listed: the
// standard edition, which is what releases on the indexers carry. MusicBrainz
// lists Avatar's Feathers & Flesh CD + live DVD first, and the deluxe one
// next, so the first listed would give the album a concert's chapters or two
// bonus songs no ordinary release has. Video discs never count (fillRelease
// skips them). Falls back to the first listed release when none is official.
func canonicalRelease(
	releases []mbRelease,
	prefs config.MusicEditionsConfig,
) string {
	best := ""
	var bestRank editionRank
	for _, r := range releases {
		if r.Status != "Official" {
			continue
		}
		rk := rankEdition(toEdition(r), releaseFamily(r.Media), prefs)
		if best == "" || rk.compare(bestRank) < 0 {
			best, bestRank = r.ID, rk
		}
	}
	if best == "" && len(releases) > 0 {
		return releases[0].ID
	}
	return best
}

// PreferredEdition is the one of editions, at least one and all official, that
// canonicalRelease's order puts first.
func PreferredEdition(
	editions []ReleaseEdition,
	prefs config.MusicEditionsConfig,
) ReleaseEdition {
	return slices.MinFunc(editions, func(a, b ReleaseEdition) int {
		return rankEdition(a, formatsFamily(a.Formats), prefs).
			compare(rankEdition(b, formatsFamily(b.Formats), prefs))
	})
}

// editionRank is an edition's place in canonicalRelease's order, lower first.
type editionRank struct {
	variant, format, country int
	date                     string
	tracks, discs            int
}

func rankEdition(
	e ReleaseEdition,
	family string,
	prefs config.MusicEditionsConfig,
) editionRank {
	tracks := e.Tracks
	if tracks == 0 {
		// Nothing counted is no information, not the smallest edition.
		tracks = math.MaxInt
	}
	return editionRank{
		variant: releaseVariant(e.Disambiguation, prefs.Lyrics),
		format:  preferenceRank(prefs.Formats, family),
		country: preferenceRank(prefs.Countries, e.Country),
		date:    releaseSortDate(e.Date),
		tracks:  tracks,
		discs:   e.Discs,
	}
}

func (r editionRank) compare(o editionRank) int {
	return cmp.Or(
		cmp.Compare(r.variant, o.variant),
		cmp.Compare(r.format, o.format),
		cmp.Compare(r.country, o.country),
		cmp.Compare(r.date, o.date),
		cmp.Compare(r.tracks, o.tracks),
		cmp.Compare(r.discs, o.discs),
	)
}

// Words of a release's MusicBrainz disambiguation, matched whole and case
// aside: censoredRe for a censored release ("clean", "cleaned", "edited
// tracks"; never "uncensored" or "unedited"), voicelessRe for one without its
// vocals.
var (
	censoredRe  = regexp.MustCompile(`(?i)\b(clean(?:ed)?|edited|censored)\b`)
	voicelessRe = regexp.MustCompile(`(?i)\b(instrumentals?|karaoke|a ?cappella)\b`)
)

// releaseVariant ranks a release by what its disambiguation says of its
// vocals, lower first. A release without them (Korn's The Path of Totality
// has an instrumental CD dated before the album) is last whatever lyrics
// says; a censored one follows lyrics, empty reading as uncensored. It ranks
// before the formats and countries: a worldwide digital release is often
// only the clean one, the explicit one carrying no country (Limp Bizkit's
// Chocolate Starfish).
func releaseVariant(disambiguation, lyrics string) int {
	if voicelessRe.MatchString(disambiguation) {
		return 2
	}
	censored := censoredRe.MatchString(disambiguation)
	switch lyrics {
	case config.MusicEditionLyricsAny:
		return 0
	case config.MusicEditionLyricsCensored:
		if censored {
			return 0
		}
		return 1
	}
	if censored {
		return 1
	}
	return 0
}

// preferenceRank is v's place in an order of preference, after every listed
// value when it is not listed (or empty).
func preferenceRank(order []string, v string) int {
	if i := slices.Index(order, v); v != "" && i >= 0 {
		return i
	}
	return len(order)
}

// releaseFamily is the format family every audio medium of a release is of,
// empty when they differ or one is of none: a CD + vinyl box is neither.
func releaseFamily(media []mbMedium) string {
	var formats []string
	for _, md := range media {
		if !isVideoMedium(md) {
			formats = append(formats, md.Format)
		}
	}
	return formatsFamily(formats)
}

func formatsFamily(formats []string) string {
	family := ""
	for _, format := range formats {
		f := mediumFamily(format)
		if f == "" || family != "" && f != family {
			return ""
		}
		family = f
	}
	return family
}

// EditionPick is why an album follows the release it does.
type EditionPick string

const (
	// EditionChosen is a release pinned on the album.
	EditionChosen EditionPick = "chosen"
	// EditionFirstFormat is one of the format the settings put first,
	// EditionFormat one of another format they list.
	EditionFirstFormat EditionPick = "first_format"
	EditionFormat      EditionPick = "format"
	EditionCountry     EditionPick = "country"
	// EditionEarliest is one no preference names: its date decided.
	EditionEarliest EditionPick = "earliest"
)

// AutomaticPick is the preference that speaks for a release followed by the
// automatic pick, read in canonicalRelease's order. formats are its audio
// mediums', country its own as MusicBrainz has it.
func AutomaticPick(
	formats []string,
	country string,
	prefs config.MusicEditionsConfig,
) EditionPick {
	family := formatsFamily(formats)
	switch {
	case family != "" && len(prefs.Formats) > 0 && prefs.Formats[0] == family:
		return EditionFirstFormat
	case family != "" && slices.Contains(prefs.Formats, family):
		return EditionFormat
	case country != "" && slices.Contains(prefs.Countries, country):
		return EditionCountry
	}
	return EditionEarliest
}

// mediumFamily folds a MusicBrainz medium format into its family
// (config.MusicEditionFormats), empty for any other.
func mediumFamily(format string) string {
	switch {
	case slices.Contains(
		[]string{"CD", "CD-R", "HDCD", "SACD", "Enhanced CD"}, format,
	):
		return "cd"
	case strings.Contains(format, "Vinyl"):
		return "vinyl"
	case format == "Digital Media":
		return "digital"
	case format == "Cassette":
		return "cassette"
	}
	return ""
}

// audioSize counts a release's audio tracks and discs, video discs left out.
func audioSize(media []mbMedium) (tracks, discs int) {
	for _, md := range media {
		if isVideoMedium(md) {
			continue
		}
		discs++
		tracks += md.TrackCount
	}
	return tracks, discs
}

// releaseSortDate makes a MusicBrainz date (YYYY, YYYY-MM or YYYY-MM-DD)
// sort lexically by when it can have happened: a partial date ranks after
// every fuller date inside its period and before the next period, and an
// undated release after every dated one. Compared raw, "2022" sorts before
// "2022-10-07", and Omens would take a Russian pressing dated only by its
// year, three bonus tracks included, over the standard edition released that
// day.
func releaseSortDate(date string) string {
	switch len(date) {
	case 0:
		return "9999-99-99"
	case 4:
		return date + "-99-99"
	case 7:
		return date + "-99"
	}
	return date
}

const (
	heavyReleaseInc = "recordings+artist-credits+labels+artist-rels+" +
		"recording-level-rels+work-rels+work-level-rels+place-rels"
	lightReleaseInc = "recordings+artist-credits+labels"
)

// mbLookupReleaseCap is the most releases a release-group lookup embeds, with
// nothing saying more exist: Slipknot's self-titled answers 25 of its 39, so
// its 2025 anniversary edition could be neither picked nor chosen. A lookup
// that reaches it is read again from the browse, and most groups, far below
// it, keep their one call.
const mbLookupReleaseCap = 25

type mbReleaseGroupDetail struct {
	mbReleaseGroup
	Releases     []mbRelease `json:"releases"`
	ArtistCredit []mbCredit  `json:"artist-credit"`
}

// aliases is every other title the group goes by: its own aliases, then the
// titles of its releases, pseudo-releases included, since that is where
// MusicBrainz files a transliteration.
func (rg mbReleaseGroupDetail) aliases() []string {
	out := []string{}
	for _, a := range rg.Aliases {
		out = appendAlias(out, rg.Title, a.Name, false)
	}
	for _, r := range rg.Releases {
		out = appendAlias(out, rg.Title, r.Title, false)
	}
	return out
}

// fillTrackAliases gives each track the titles its recording carries on the
// group's releases in another script: a pseudo-release is the same track
// list transliterated or translated, recording for recording. A group with
// no such release costs nothing; otherwise one browse reads every release
// with its recordings, since the one sharing the followed recordings can sit
// anywhere in the group and two releases of one title can hold different
// recordings. A browse that fails for any reason but a rate limit leaves the
// tracks without aliases; a rate limit is the caller's to wait out.
func (m *MusicBrainz) fillTrackAliases(
	ctx context.Context,
	details *ReleaseGroupDetails,
	releases []mbRelease,
) error {
	var script string
	for _, r := range releases {
		if r.ID == details.ReleaseMBID {
			script = r.Text.Script
		}
	}
	other := func(r mbRelease) bool {
		return r.ID != details.ReleaseMBID && (r.Status == "Pseudo-Release" ||
			(r.Text.Script != "" && r.Text.Script != script))
	}
	titles := map[string][]string{}
	if slices.ContainsFunc(releases, other) {
		all, err := m.browseReleases(ctx, details.MBID, "recordings")
		switch {
		case err == nil:
		case errors.Is(err, ErrRateLimited) || ctx.Err() != nil:
			return err
		default:
			slog.WarnContext(ctx, "musicbrainz track aliases: releases unreadable",
				"musicbrainz.release_group", details.MBID, "error", err)
		}
		for _, r := range all {
			if !other(r) {
				continue
			}
			for _, md := range r.Media {
				for _, t := range md.Tracks {
					titles[t.Recording.ID] = append(titles[t.Recording.ID], t.Title)
				}
			}
		}
	}
	for i, t := range details.Tracks {
		aliases := []string{}
		for _, title := range titles[t.MBID] {
			aliases = appendAlias(aliases, t.Title, title, false)
		}
		details.Tracks[i].Aliases = aliases
	}
	return nil
}

func (m *MusicBrainz) fetchReleaseGroup(
	ctx context.Context,
	mbid string,
) (mbReleaseGroupDetail, error) {
	var rg mbReleaseGroupDetail
	err := m.get(
		ctx,
		"/release-group/"+url.PathEscape(mbid),
		url.Values{
			"inc": {"releases+media+artist-credits+genres+aliases"},
		},
		&rg,
	)
	if err != nil || len(rg.Releases) < mbLookupReleaseCap {
		return rg, err
	}
	rg.Releases, err = m.browseReleases(ctx, mbid, "media")
	return rg, err
}

// browseReleases reads every release of a group from the paged browse.
func (m *MusicBrainz) browseReleases(
	ctx context.Context,
	mbid string,
	inc string,
) ([]mbRelease, error) {
	var releases []mbRelease
	for {
		var page struct {
			Count    int         `json:"release-count"`
			Releases []mbRelease `json:"releases"`
		}
		params := url.Values{
			"release-group": {mbid},
			"inc":           {inc},
			"limit":         {"100"},
			"offset":        {fmt.Sprint(len(releases))},
		}
		if err := m.get(ctx, "/release", params, &page); err != nil {
			return nil, err
		}
		releases = append(releases, page.Releases...)
		if len(releases) >= page.Count || len(page.Releases) == 0 {
			return releases, nil
		}
	}
}

// editionsInc is what a person compares editions by: their track lists, their
// labels and whether they have a cover.
const editionsInc = "recordings+labels+media"

// ReleaseGroupEditions lists every release of the group with audio, oldest
// first, each with its track list. One call answers for a group of ordinary
// size; MusicBrainz cuts a page short past about 500 tracks. A failure that is
// neither a rate limit nor an unknown group is ErrUnavailable: nothing here is
// the caller's to fix.
func (m *MusicBrainz) ReleaseGroupEditions(
	ctx context.Context,
	mbid string,
) ([]ReleaseEdition, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.release_group_editions",
		trace.WithAttributes(attribute.String("musicbrainz.mbid", mbid)))
	defer span.End()

	releases, err := m.browseReleases(ctx, mbid, editionsInc)
	if err != nil {
		if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrRateLimited) &&
			!errors.Is(err, ErrUnavailable) && !errors.Is(err, context.Canceled) {
			err = fmt.Errorf("%w: %w", ErrUnavailable, err)
		}
		return nil, otelx.RecordSpanError(span, err)
	}
	slices.SortStableFunc(releases, func(a, b mbRelease) int {
		return strings.Compare(releaseSortDate(a.Date), releaseSortDate(b.Date))
	})
	out := make([]ReleaseEdition, 0, len(releases))
	for _, r := range releases {
		e := toEdition(r)
		if e.Tracks == 0 {
			continue
		}
		e.FrontCover = r.Art.Front
		if len(r.LabelInfo) > 0 && r.LabelInfo[0].Label != nil {
			e.Label = r.LabelInfo[0].Label.Name
		}
		for _, md := range r.Media {
			if isVideoMedium(md) {
				continue
			}
			for _, t := range md.Tracks {
				e.TrackList = append(e.TrackList, EditionTrack{
					MBID:             t.Recording.ID,
					ReleaseTrackMBID: t.ID,
					Title:            t.Title,
					Disc:             max(md.Position, 1),
					Position:         t.Position,
					Duration:         t.duration(),
				})
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (m *MusicBrainz) GetReleaseGroup(
	ctx context.Context,
	mbid string,
) (*ReleaseGroupDetails, error) {
	return m.GetReleaseGroupEdition(ctx, mbid, "")
}

// GetReleaseGroupEdition is GetReleaseGroup with edition, a release a person
// chose, in place of the canonical one. An edition MusicBrainz no longer lists
// under the group falls back to the canonical one.
func (m *MusicBrainz) GetReleaseGroupEdition(
	ctx context.Context,
	mbid, edition string,
) (*ReleaseGroupDetails, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.get_release_group",
		trace.WithAttributes(attribute.String("musicbrainz.mbid", mbid)))
	defer span.End()

	rg, err := m.fetchReleaseGroup(ctx, mbid)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	canonical := canonicalRelease(rg.Releases, config.Get().Library.MusicEditions)
	listed := edition != "" && slices.ContainsFunc(
		rg.Releases,
		func(r mbRelease) bool { return r.ID == edition },
	)
	release := canonical
	if listed {
		release = edition
	}
	details := &ReleaseGroupDetails{
		ReleaseGroupInfo: rg.toInfo(),
		ReleaseMBID:      release,
		Canonical:        canonical,
		EditionListed:    listed,
		Genres:           topGenres(rg.Genres),
		Aliases:          rg.aliases(),
	}
	for _, r := range rg.Releases {
		details.Editions = append(details.Editions, toEdition(r))
	}
	if len(rg.ArtistCredit) > 0 {
		details.ArtistMBID = rg.ArtistCredit[0].Artist.ID
		details.ArtistName = rg.ArtistCredit[0].Artist.Name
	}
	var formats []string
	for _, r := range rg.Releases {
		for _, md := range r.Media {
			formats = append(formats, md.Format)
		}
	}
	if details.ReleaseMBID == "" {
		details.Media = mapMedia(formats)
		return details, nil
	}

	rel, complete, err := m.getRelease(ctx, details.ReleaseMBID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	if len(formats) == 0 {
		for _, md := range rel.Media {
			formats = append(formats, md.Format)
		}
	}
	details.Media = mapMedia(formats)
	details.CreditsComplete = complete
	fillRelease(details, rel, complete)
	if err := m.fillTrackAliases(ctx, details, rg.Releases); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	return details, nil
}

// getRelease asks for the heavy relationship expansion and, when that fails
// for any reason but a rate limit or a missing release, retries once with the
// light call: a large release can 503 or time out under the expansion, and its
// tracks are worth having without its credits.
func (m *MusicBrainz) getRelease(
	ctx context.Context,
	releaseMBID string,
) (mbRelease, bool, error) {
	path := "/release/" + url.PathEscape(releaseMBID)
	var rel mbRelease
	err := m.getMax(ctx, path, url.Values{"inc": {heavyReleaseInc}},
		maxMusicReleaseResponse, &rel)
	if err == nil {
		return rel, true, nil
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrRateLimited) ||
		errors.Is(err, ErrUnavailable) || ctx.Err() != nil {
		return mbRelease{}, false, err
	}
	slog.WarnContext(ctx, "musicbrainz heavy release call failed, retrying light",
		"musicbrainz.release", releaseMBID, "error", err)
	rel = mbRelease{}
	if lerr := m.getMax(ctx, path, url.Values{"inc": {lightReleaseInc}},
		maxMusicReleaseResponse, &rel); lerr != nil {
		return mbRelease{}, false, lerr
	}
	return rel, false, nil
}

func toEdition(r mbRelease) ReleaseEdition {
	tracks, discs := audioSize(r.Media)
	var formats []string
	for _, md := range r.Media {
		if !isVideoMedium(md) && md.Format != "" &&
			!slices.Contains(formats, md.Format) {
			formats = append(formats, md.Format)
		}
	}
	return ReleaseEdition{
		MBID:           r.ID,
		Title:          r.Title,
		Disambiguation: r.Disambig,
		Date:           r.Date,
		Country:        r.Country,
		Official:       r.Status == "Official",
		Formats:        formats,
		Tracks:         tracks,
		Discs:          discs,
		Censored:       censoredRe.MatchString(r.Disambig),
	}
}

func (m *MusicBrainz) ResolveRelease(
	ctx context.Context,
	mbid string,
) (string, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.resolve_release",
		trace.WithAttributes(attribute.String("musicbrainz.mbid", mbid)))
	defer span.End()
	var rel struct {
		ID string `json:"id"`
	}
	if err := m.get(
		ctx,
		"/release/"+url.PathEscape(mbid),
		url.Values{},
		&rel,
	); err != nil {
		return "", otelx.RecordSpanError(span, err)
	}
	return rel.ID, nil
}

func (m *MusicBrainz) ReleaseGroupOf(
	ctx context.Context,
	releaseMBID string,
) (string, string, error) {
	ctx, span := tracer.Start(ctx, "metadata.musicbrainz.release_group_of",
		trace.WithAttributes(attribute.String("musicbrainz.mbid", releaseMBID)))
	defer span.End()
	var rel mbRelease
	if err := m.get(
		ctx,
		"/release/"+url.PathEscape(releaseMBID),
		url.Values{"inc": {"release-groups"}},
		&rel,
	); err != nil {
		return "", "", otelx.RecordSpanError(span, err)
	}
	if rel.RG == nil {
		return "", "", nil
	}
	return rel.RG.ID, rel.RG.Title, nil
}

// videoFormats are the MusicBrainz medium formats that hold video. DVD-Audio
// and the CD variants are audio and stay out.
var videoFormats = []string{
	"DVD", "DVD-Video", "Blu-ray", "HD-DVD", "VHS", "Betamax",
	"VCD", "SVCD", "LaserDisc", "UMD", "CED", "VHD",
}

func isVideoMedium(md mbMedium) bool {
	return slices.Contains(videoFormats, md.Format)
}

func mapMedia(formats []string) []string {
	have := map[string]bool{}
	for _, f := range formats {
		if family := mediumFamily(f); family != "" {
			have[family] = true
		}
	}
	var out []string
	for _, k := range []string{"cd", "vinyl", "digital", "cassette"} {
		if have[k] {
			out = append(out, k)
		}
	}
	return out
}

func validCountry(c string) string {
	if len(c) != 2 || c[0] == 'X' {
		return ""
	}
	for _, r := range c {
		if r < 'A' || r > 'Z' {
			return ""
		}
	}
	return c
}

// roleByType maps a release or recording relationship to a production role,
// grouped the way Picard groups them into tags.
var roleByType = map[string]string{
	"producer":            "producer",
	"recording":           "recording",
	"engineer":            "recording",
	"recording engineer":  "recording",
	"audio":               "recording",
	"sound":               "recording",
	"mix":                 "mix",
	"mastering":           "mastering",
	"design/illustration": "artwork",
	"graphic design":      "artwork",
	"art direction":       "artwork",
	"photography":         "artwork",
	"conductor":           "conductor",
	"remixer":             "remixer",
	"arranger":            "arranger",
	"instrument arranger": "arranger",
	"vocal arranger":      "arranger",
	"orchestrator":        "arranger",
}

// writerRoleByType maps a work relationship to the role its person is
// credited under on the recording.
var writerRoleByType = map[string]string{
	"composer":            "composer",
	"lyricist":            "lyricist",
	"librettist":          "lyricist",
	"writer":              "writer",
	"arranger":            "arranger",
	"instrument arranger": "arranger",
	"vocal arranger":      "arranger",
	"orchestrator":        "arranger",
}

func fillRelease(d *ReleaseGroupDetails, rel mbRelease, heavy bool) {
	if _, ok := parseMBDate(rel.Date); ok {
		d.EditionDate = rel.Date
	}
	d.Barcode = rel.Barcode
	d.Country = validCountry(rel.Country)
	if len(rel.LabelInfo) > 0 {
		li := rel.LabelInfo[0]
		d.CatalogNumber = li.CatalogNumber
		if li.Label != nil {
			d.Label = li.Label.Name
		}
	}

	performers := map[string]*PerformerInfo{}
	var performerOrder []string
	creditSeen := map[string]bool{}
	// addCredit records a production credit on the album and returns it,
	// nil when the relation is none.
	addCredit := func(rel mbRel) *CreditInfo {
		role, ok := roleByType[rel.Type]
		if !ok || rel.TargetType != "artist" || rel.Artist == nil {
			return nil
		}
		c := CreditInfo{
			Name: rel.Artist.Name, MBID: rel.Artist.ID,
			Role: role,
		}
		key := creditKey(rel.Artist.ID, rel.Artist.Name) + "|" + role
		if !creditSeen[key] {
			creditSeen[key] = true
			d.Credits = append(d.Credits, c)
		}
		return &c
	}
	placeCount := map[string]int{}

	for _, r := range rel.Relations {
		addCredit(r)
	}
	// A video disc's tracks are chapters of a film, not songs: a CD + DVD
	// edition otherwise lists the DVD as a disc of tracks no audio release
	// carries. Kept only when the release has nothing else.
	audioOnly := slices.ContainsFunc(rel.Media, func(md mbMedium) bool {
		return !isVideoMedium(md)
	})
	for _, md := range rel.Media {
		if audioOnly && isVideoMedium(md) {
			continue
		}
		disc := md.Position
		if disc == 0 {
			disc = 1
		}
		mediumBonus := strings.Contains(strings.ToLower(md.Title), "bonus")
		for _, t := range md.Tracks {
			ti := TrackInfo{
				MBID:             t.Recording.ID,
				ReleaseTrackMBID: t.ID,
				Title:            t.Title,
				Disc:             disc,
				Position:         t.Position,
				Duration:         t.duration(),
				Artists:          trackArtists(t.ArtistCredit),
				ArtistCredit:     trackArtistCredit(t.ArtistCredit),
				Featuring:        featuring(t.ArtistCredit),
				Bonus: mediumBonus || strings.HasSuffix(
					strings.ToLower(strings.TrimSpace(t.Title)), "(bonus track)"),
			}
			seenOnRecording := map[string]bool{}
			writerSeen := map[string]bool{}
			trackCreditSeen := map[string]bool{}
			trackPerformers := map[string]int{}
			performerBearing := false
			for _, rr := range t.Recording.Relations {
				if c := addCredit(rr); c != nil && heavy {
					key := creditKey(c.MBID, c.Name) + "|" + c.Role
					if !trackCreditSeen[key] {
						trackCreditSeen[key] = true
						ti.Credits = append(ti.Credits, *c)
					}
				}
				switch {
				case rr.Type == "recording" && rr.TargetType == "place" &&
					rr.Place != nil:
					placeCount[rr.Place.Name]++
				case (rr.Type == "instrument" || rr.Type == "vocal") &&
					rr.Artist != nil:
					performerBearing = true
					key := creditKey(rr.Artist.ID, rr.Artist.Name)
					p := performers[key]
					if p == nil {
						p = &PerformerInfo{
							Name: rr.Artist.Name, MBID: rr.Artist.ID,
						}
						performers[key] = p
						performerOrder = append(performerOrder, key)
					}
					if !seenOnRecording[key] {
						seenOnRecording[key] = true
						p.Recordings++
					}
					instruments := rr.Attributes
					if len(instruments) == 0 && rr.Type == "vocal" {
						instruments = []string{"vocals"}
					}
					for _, in := range instruments {
						if !slices.Contains(p.Instruments, in) {
							p.Instruments = append(p.Instruments, in)
						}
					}
					if !heavy {
						break
					}
					idx, ok := trackPerformers[key]
					if !ok {
						idx = len(ti.Performers)
						trackPerformers[key] = idx
						ti.Performers = append(ti.Performers, PerformerInfo{
							Name: rr.Artist.Name, MBID: rr.Artist.ID,
						})
					}
					tp := &ti.Performers[idx]
					for _, in := range instruments {
						if !slices.Contains(tp.Instruments, in) {
							tp.Instruments = append(tp.Instruments, in)
						}
					}
				case rr.Type == "performance" && rr.Work != nil:
					for _, wr := range rr.Work.Relations {
						role, ok := writerRoleByType[wr.Type]
						if !ok || wr.Artist == nil {
							continue
						}
						key := creditKey(wr.Artist.ID, wr.Artist.Name) + "|" + role
						if writerSeen[key] {
							continue
						}
						writerSeen[key] = true
						ti.Writers = append(ti.Writers, CreditInfo{
							Name: wr.Artist.Name, MBID: wr.Artist.ID,
							Role: role,
						})
					}
				}
			}
			if performerBearing {
				d.PerformerRecordings++
			}
			d.Tracks = append(d.Tracks, ti)
		}
	}
	if !heavy {
		return
	}
	for _, key := range performerOrder {
		d.Performers = append(d.Performers, *performers[key])
	}
	slices.SortStableFunc(d.Performers, func(a, b PerformerInfo) int {
		return b.Recordings - a.Recordings
	})
	best, bestN := "", 0
	for name, n := range placeCount {
		if n > bestN || (n == bestN && name < best) {
			best, bestN = name, n
		}
	}
	d.Studio = best
}

func creditKey(mbid, name string) string {
	if mbid != "" {
		return mbid
	}
	return strings.ToLower(name)
}

// featuring returns the credited artists after the first "feat." join phrase.
// Artists before it are co-primary credits of a collaboration, not guests.
func featuring(credits []mbCredit) []PersonInfo {
	return creditedPeople(credits[featStart(credits):])
}

// trackArtists returns the credited artists before the first "feat." join
// phrase, all of them when there is none.
func trackArtists(credits []mbCredit) []PersonInfo {
	return creditedPeople(credits[:featStart(credits)])
}

// trackArtistCredit joins the artists before the first "feat." with
// MusicBrainz's own join phrases, the last one (the "feat." itself) dropped.
func trackArtistCredit(credits []mbCredit) string {
	var b strings.Builder
	join := ""
	for _, c := range credits[:featStart(credits)] {
		people := creditedPeople([]mbCredit{c})
		if len(people) == 0 {
			continue
		}
		b.WriteString(join)
		b.WriteString(people[0].Name)
		join = c.JoinPhrase
	}
	return b.String()
}

func featStart(credits []mbCredit) int {
	for i := 1; i < len(credits); i++ {
		if featJoinRe.MatchString(credits[i-1].JoinPhrase) {
			return i
		}
	}
	return len(credits)
}

func creditedPeople(credits []mbCredit) []PersonInfo {
	var out []PersonInfo
	for _, c := range credits {
		name := c.Artist.Name
		if name == "" {
			name = c.Name
		}
		if name != "" && utf8.ValidString(name) {
			out = append(out, PersonInfo{Name: name, MBID: c.Artist.ID})
		}
	}
	return out
}
