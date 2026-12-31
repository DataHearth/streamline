package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/mediafile"
	entrequest "github.com/datahearth/streamline/ent/request"
	"github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/extension"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/request"
	"github.com/datahearth/streamline/internal/role"
	"github.com/datahearth/streamline/internal/utils/numeric"
)

// The most hits of each kind a music_search answers, taken in MusicBrainz's
// order once "Various Artists" is left out.
const (
	musicSearchArtists = 5
	musicSearchAlbums  = 10
	musicSearchTracks  = 10
)

// The most albums a genre's music_search answers, in all and per artist.
const (
	musicGenreAlbums    = 30
	musicGenrePerArtist = 2
)

const (
	musicTitleMax      = 500
	musicArtistNameMax = 200
)

var musicMBIDRe = regexp.MustCompile(
	`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`,
)

// musicRequests is what an extension holding music_requests reaches: the
// music searches and the request flow, in the name of an account the
// extension names.
type musicRequests struct {
	client   *ent.Client
	music    *music.Service
	requests request.Manager
}

// user answers who is asking: an account that exists and is not locked.
func (m musicRequests) user(ctx context.Context, id uint32) (*ent.User, error) {
	u, err := m.client.User.Get(ctx, id)
	if ent.IsNotFound(err) {
		return nil, &extension.MusicError{
			Code:    extension.MusicCodeUnknownUser,
			Message: fmt.Sprintf("no account has the id %d", id),
		}
	}
	if err != nil {
		return nil, err
	}
	if locked, _ := auth.IsLocked(
		auth.LockoutState{LockedUntil: u.LockedUntil}, time.Now(),
	); locked {
		return nil, &extension.MusicError{
			Code: extension.MusicCodeLocked, Message: "the account is locked",
		}
	}
	return u, nil
}

func (m musicRequests) Search(
	ctx context.Context,
	userID uint32,
	query string,
) (extension.MusicSearchResult, error) {
	if _, err := m.user(ctx, userID); err != nil {
		return extension.MusicSearchResult{}, err
	}
	var (
		failed  []string
		lastErr error
		ran     int
	)
	fail := func(name string, err error) {
		slog.WarnContext(ctx, "music search failed",
			"search", name, "error", err)
		failed, lastErr = append(failed, name), err
	}

	ran++
	artists, err := m.music.SearchArtists(ctx, query)
	if err != nil {
		fail("artists", err)
	}
	ran++
	albums, err := m.music.SearchReleaseGroups(ctx, query)
	if err != nil {
		fail("albums", err)
	}
	ran++
	recordings, err := m.music.SearchRecordings(ctx, query)
	if err != nil {
		fail("tracks", err)
	}
	if len(failed) == ran {
		return extension.MusicSearchResult{}, &extension.MusicError{
			Code:    extension.MusicCodeFailed,
			Message: "MusicBrainz could not be reached: " + lastErr.Error(),
		}
	}

	res := extension.MusicSearchResult{
		Artists: []extension.MusicArtistHit{},
		Albums:  []extension.MusicAlbumHit{},
		Tracks:  []extension.MusicTrackHit{},
		Failed:  failed,
	}
	for _, a := range artists {
		if len(res.Artists) == musicSearchArtists {
			break
		}
		if a.MBID == library.VariousArtistsMBID {
			continue
		}
		res.Artists = append(res.Artists, extension.MusicArtistHit{
			MBID: a.MBID, Name: a.Name, Disambiguation: a.Disambiguation,
		})
	}
	for _, rg := range albums {
		if len(res.Albums) == musicSearchAlbums {
			break
		}
		if rg.ArtistMBID == library.VariousArtistsMBID {
			continue
		}
		res.Albums = append(res.Albums, albumHit(rg.ReleaseGroupSearchResult))
	}
	for _, rec := range recordings {
		if len(res.Tracks) == musicSearchTracks {
			break
		}
		if hit, ok := trackHit(rec); ok {
			res.Tracks = append(res.Tracks, hit)
		}
	}
	return res, m.fillStates(ctx, &res)
}

func (m musicRequests) Info(context.Context) (extension.MusicInfoResult, error) {
	return extension.MusicInfoResult{GenreSearch: m.music.GenreSearch()}, nil
}

func (m musicRequests) SearchGenre(
	ctx context.Context,
	userID uint32,
	genre string,
) (extension.MusicSearchResult, error) {
	if _, err := m.user(ctx, userID); err != nil {
		return extension.MusicSearchResult{}, err
	}
	albums, err := m.music.AlbumsByGenre(ctx, genre)
	if errors.Is(err, music.ErrGenreSearchOff) {
		return extension.MusicSearchResult{}, &extension.MusicError{
			Code: extension.MusicCodeUnavailable, Message: err.Error(),
		}
	}
	if err != nil {
		slog.WarnContext(ctx, "music search failed",
			"search", "genre", "error", err)
		return extension.MusicSearchResult{}, &extension.MusicError{
			Code:    extension.MusicCodeFailed,
			Message: "the genre could not be looked up: " + err.Error(),
		}
	}
	found := extension.MusicSearchResult{}
	for _, rg := range albums {
		if rg.ArtistMBID != library.VariousArtistsMBID {
			found.Albums = append(found.Albums, albumHit(rg))
		}
	}
	if err := m.fillStates(ctx, &found); err != nil {
		return extension.MusicSearchResult{}, err
	}

	res := extension.MusicSearchResult{
		Artists: []extension.MusicArtistHit{},
		Albums:  []extension.MusicAlbumHit{},
		Tracks:  []extension.MusicTrackHit{},
	}
	perArtist := map[string]int{}
	for _, a := range found.Albums {
		if len(res.Albums) == musicGenreAlbums {
			break
		}
		// Held albums go before the count, or they would use up their artist's
		// places.
		if a.State == extension.MusicStateLibrary ||
			perArtist[a.Artist.MBID] == musicGenrePerArtist {
			continue
		}
		perArtist[a.Artist.MBID]++
		res.Albums = append(res.Albums, a)
	}
	return res, nil
}

func albumHit(rg metadata.ReleaseGroupSearchResult) extension.MusicAlbumHit {
	return extension.MusicAlbumHit{
		MBID: rg.MBID, Title: rg.Title, Type: string(rg.Type),
		Year: releaseYear(rg.ReleaseDate),
		Artist: extension.MusicArtistRef{
			MBID: rg.ArtistMBID, Name: rg.ArtistName,
		},
	}
}

func releaseYear(t *time.Time) uint16 {
	if t == nil {
		return 0
	}
	return numeric.SaturateU16(t.Year())
}

// trackHit is the recording with the one album it is offered on, or false
// when it is on nothing but "Various Artists" releases or is credited to them.
func trackHit(rec metadata.RecordingSearchResult) (extension.MusicTrackHit, bool) {
	rel, ok := pickRelease(rec.Releases)
	if !ok || rec.ArtistMBID == "" || rec.ArtistMBID == library.VariousArtistsMBID {
		return extension.MusicTrackHit{}, false
	}
	return extension.MusicTrackHit{
		MBID: rec.MBID, Title: rec.Title, Duration: rec.Duration,
		Album: extension.MusicAlbumRef{
			MBID: rel.GroupMBID, Title: rel.Title, Type: string(rel.Type),
			Year: yearOf(rel.Date),
		},
		Artist: extension.MusicArtistRef{
			MBID: rec.ArtistMBID, Name: rec.ArtistName,
		},
	}, true
}

// releaseRank orders the release types a track is offered on: an album, then
// an EP, then a single, live and other releases, and a compilation last.
var releaseRank = map[metadata.AlbumType]int{
	metadata.AlbumTypeAlbum:       0,
	metadata.AlbumTypeEP:          1,
	metadata.AlbumTypeSingle:      2,
	metadata.AlbumTypeLive:        3,
	metadata.AlbumTypeOther:       4,
	metadata.AlbumTypeCompilation: 5,
}

// pickRelease is the release a track is offered on: an official one before
// any other, then by type (releaseRank), then the earliest; a release with
// no date comes after the dated ones of its type. Releases credited to
// "Various Artists" are never picked.
func pickRelease(
	releases []metadata.RecordingRelease,
) (metadata.RecordingRelease, bool) {
	var eligible []metadata.RecordingRelease
	for _, r := range releases {
		if r.GroupMBID != "" && r.ArtistMBID != library.VariousArtistsMBID {
			eligible = append(eligible, r)
		}
	}
	if len(eligible) == 0 {
		return metadata.RecordingRelease{}, false
	}
	return slices.MinFunc(eligible, func(a, b metadata.RecordingRelease) int {
		if a.Official != b.Official {
			if a.Official {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(releaseRank[a.Type], releaseRank[b.Type]); c != 0 {
			return c
		}
		if (a.Date == "") != (b.Date == "") {
			if a.Date == "" {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Date, b.Date)
	}), true
}

// yearOf reads the year of a MusicBrainz date (YYYY, YYYY-MM or YYYY-MM-DD).
func yearOf(date string) uint16 {
	t, err := time.Parse("2006", date[:min(4, len(date))])
	if err != nil {
		return 0
	}
	return numeric.SaturateU16(t.Year())
}

// fillStates sets every state in the answer, with one query per table.
func (m musicRequests) fillStates(
	ctx context.Context,
	res *extension.MusicSearchResult,
) error {
	artistIDs := make(
		[]string, 0, len(res.Artists)+len(res.Albums)+len(res.Tracks),
	)
	albumIDs := make([]string, 0, len(res.Albums)+len(res.Tracks))
	trackIDs := make([]string, 0, len(res.Tracks))
	for _, a := range res.Artists {
		artistIDs = append(artistIDs, a.MBID)
	}
	for _, a := range res.Albums {
		albumIDs = append(albumIDs, a.MBID)
		artistIDs = append(artistIDs, a.Artist.MBID)
	}
	for _, t := range res.Tracks {
		trackIDs = append(trackIDs, t.MBID)
		albumIDs = append(albumIDs, t.Album.MBID)
		artistIDs = append(artistIDs, t.Artist.MBID)
	}
	artists, err := m.artistStates(ctx, artistIDs)
	if err != nil {
		return err
	}
	albums, err := m.albumStates(ctx, albumIDs)
	if err != nil {
		return err
	}
	tracks, err := m.trackStates(ctx, trackIDs)
	if err != nil {
		return err
	}
	for i := range res.Artists {
		res.Artists[i].State = artists[res.Artists[i].MBID]
	}
	for i := range res.Albums {
		a := &res.Albums[i]
		a.State, a.Artist.State = albums[a.MBID], artists[a.Artist.MBID]
	}
	for i := range res.Tracks {
		t := &res.Tracks[i]
		t.State = tracks[t.MBID]
		t.Album.State, t.Artist.State = albums[t.Album.MBID], artists[t.Artist.MBID]
	}
	return nil
}

// states starts every id at none.
func states(mbids []string) map[string]string {
	out := make(map[string]string, len(mbids))
	for _, id := range mbids {
		out[id] = extension.MusicStateNone
	}
	return out
}

// askedFor lists the ids among mbids that a request of the type asks for in
// one of the statuses.
func (m musicRequests) askedFor(
	ctx context.Context,
	mediaType entrequest.MediaType,
	mbids []string,
	statuses ...entrequest.Status,
) ([]string, error) {
	return m.client.Request.Query().
		Where(
			entrequest.MediaTypeEQ(mediaType),
			entrequest.MediaMbidIn(mbids...),
			entrequest.StatusIn(statuses...),
		).
		Select(entrequest.FieldMediaMbid).
		Strings(ctx)
}

// artistStates: library is an artist held with the policy all; one held with
// another policy is none unless an artist request for it is pending.
func (m musicRequests) artistStates(
	ctx context.Context,
	mbids []string,
) (map[string]string, error) {
	out := states(mbids)
	pending, err := m.askedFor(
		ctx, entrequest.MediaTypeArtist, mbids, entrequest.StatusPending,
	)
	if err != nil {
		return nil, err
	}
	for _, id := range pending {
		out[id] = extension.MusicStateRequested
	}
	held, err := m.client.Artist.Query().
		Where(artist.MbidIn(mbids...), artist.MonitorEQ(artist.MonitorAll)).
		Select(artist.FieldMbid).
		Strings(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range held {
		out[id] = extension.MusicStateLibrary
	}
	return out, nil
}

// albumStates: library is an album available, requested one monitored or
// asked for by a pending request; an unmonitored stub is none, and so is an
// album with a track cut, which can still be asked for whole.
func (m musicRequests) albumStates(
	ctx context.Context,
	mbids []string,
) (map[string]string, error) {
	out := states(mbids)
	pending, err := m.askedFor(
		ctx, entrequest.MediaTypeAlbum, mbids, entrequest.StatusPending,
	)
	if err != nil {
		return nil, err
	}
	for _, id := range pending {
		out[id] = extension.MusicStateRequested
	}
	rows, err := m.client.Album.Query().
		Where(
			album.MbidIn(mbids...),
			album.Or(album.Monitored(true), album.StatusEQ(album.StatusAvailable)),
			album.Not(album.HasTracksWith(track.Monitored(false))),
		).
		Select(album.FieldMbid, album.FieldStatus).
		All(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range rows {
		if a.Status == album.StatusAvailable {
			out[a.Mbid] = extension.MusicStateLibrary
		} else {
			out[a.Mbid] = extension.MusicStateRequested
		}
	}
	return out, nil
}

// trackStates: library is a recording with a file on disk on any album,
// requested one monitored on a monitored album or asked for by a pending
// request. An approved request counts only through the monitoring it set: a
// track cut since can be asked for again, as Create renews that request.
func (m musicRequests) trackStates(
	ctx context.Context,
	mbids []string,
) (map[string]string, error) {
	out := states(mbids)
	if len(mbids) == 0 {
		return out, nil
	}
	asked, err := m.askedFor(
		ctx, entrequest.MediaTypeTrack, mbids, entrequest.StatusPending,
	)
	if err != nil {
		return nil, err
	}
	wanted, err := m.client.Track.Query().
		Where(
			track.MbidIn(mbids...),
			track.Monitored(true),
			track.HasAlbumWith(album.Monitored(true)),
		).
		Select(track.FieldMbid).
		Strings(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range append(asked, wanted...) {
		out[id] = extension.MusicStateRequested
	}
	held, err := m.client.Track.Query().
		Where(
			track.MbidIn(mbids...),
			track.HasMediaFilesWith(mediafile.MissingSinceIsNil()),
		).
		Select(track.FieldMbid).
		Strings(ctx)
	if err != nil {
		return nil, err
	}
	for _, id := range held {
		out[id] = extension.MusicStateLibrary
	}
	return out, nil
}

func musicInvalid(format string, args ...any) error {
	return &extension.MusicError{
		Code: extension.MusicCodeInvalid, Message: fmt.Sprintf(format, args...),
	}
}

// checkAdd holds an ask to the fields its kind needs and lowercases its ids.
func checkAdd(c *extension.MusicAddCall) error {
	ids := []*string{&c.MBID}
	switch c.Kind {
	case "artist":
	case "album":
		ids = append(ids, &c.ArtistMBID)
	case "track":
		ids = append(ids, &c.AlbumMBID, &c.ArtistMBID)
	default:
		return musicInvalid("kind must be artist, album or track")
	}
	for _, id := range ids {
		*id = strings.ToLower(*id)
		if !musicMBIDRe.MatchString(*id) {
			return musicInvalid("%q is not a MusicBrainz id", *id)
		}
	}
	if n := utf8.RuneCountInString(c.Title); n < 1 || n > musicTitleMax {
		return musicInvalid("the title must be 1 to %d characters", musicTitleMax)
	}
	artistMBID := c.ArtistMBID
	if c.Kind == "artist" {
		artistMBID = c.MBID
	} else if n := utf8.RuneCountInString(c.ArtistName); n < 1 ||
		n > musicArtistNameMax {
		return musicInvalid(
			"the artist name must be 1 to %d characters", musicArtistNameMax,
		)
	}
	if artistMBID == library.VariousArtistsMBID {
		return musicInvalid("Various Artists cannot be added")
	}
	return nil
}

// Add files the ask as a request in the account's name and, for an admin or
// a member, approves it in the same call, so Streamline records who asked.
// Something already asked for, by anyone, is never an error: it answers what
// it is now.
func (m musicRequests) Add(
	ctx context.Context,
	c extension.MusicAddCall,
) (extension.MusicAddResult, error) {
	u, err := m.user(ctx, c.UserID)
	if err != nil {
		return extension.MusicAddResult{}, err
	}
	if err := checkAdd(&c); err != nil {
		return extension.MusicAddResult{}, err
	}
	p := request.CreateParams{
		MediaType: c.Kind, MediaMBID: c.MBID, Title: c.Title, RequesterID: u.ID,
	}
	if c.Kind != "artist" {
		p.ArtistMBID, p.ArtistName = c.ArtistMBID, c.ArtistName
	}
	if c.Kind == "track" {
		p.AlbumMBID = c.AlbumMBID
	}
	req, err := m.requests.Create(ctx, p)
	switch {
	case errors.Is(err, request.ErrDuplicate):
		return m.addedOrRequested(ctx, c)
	case errors.Is(err, request.ErrInvalidRequest):
		return extension.MusicAddResult{}, musicInvalid("%s", err.Error())
	case err != nil:
		return extension.MusicAddResult{}, err
	}
	if !role.AtLeast(string(u.Role), "member") {
		return requested(), nil
	}
	if _, err := m.requests.Approve(ctx, req.ID, u.ID, ""); err != nil {
		slog.WarnContext(ctx, "music request left pending: approval failed",
			"request.id", req.ID, "error", err)
		return requested(), nil
	}
	return extension.MusicAddResult{Outcome: extension.MusicOutcomeAdded}, nil
}

func requested() extension.MusicAddResult {
	return extension.MusicAddResult{Outcome: extension.MusicOutcomeRequested}
}

// addedOrRequested answers an ask the request flow already holds by the
// title's state now.
func (m musicRequests) addedOrRequested(
	ctx context.Context,
	c extension.MusicAddCall,
) (extension.MusicAddResult, error) {
	stateOf := m.artistStates
	switch c.Kind {
	case "album":
		stateOf = m.albumStates
	case "track":
		stateOf = m.trackStates
	}
	got, err := stateOf(ctx, []string{c.MBID})
	if err != nil {
		return extension.MusicAddResult{}, err
	}
	if got[c.MBID] == extension.MusicStateRequested {
		return requested(), nil
	}
	return extension.MusicAddResult{Outcome: extension.MusicOutcomeAdded}, nil
}

// State answers for the ids given, in the states a search gives its hits.
func (m musicRequests) State(
	ctx context.Context,
	c extension.MusicStateCall,
) (extension.MusicStateResult, error) {
	var res extension.MusicStateResult
	if _, err := m.user(ctx, c.UserID); err != nil {
		return res, err
	}
	if c.ArtistMBID == "" && c.AlbumMBID == "" {
		return res, musicInvalid("an artist or an album id is required")
	}
	for _, id := range []*string{&c.ArtistMBID, &c.AlbumMBID} {
		*id = strings.ToLower(*id)
		if *id != "" && !musicMBIDRe.MatchString(*id) {
			return res, musicInvalid("%q is not a MusicBrainz id", *id)
		}
	}
	if c.ArtistMBID != "" {
		got, err := m.artistStates(ctx, []string{c.ArtistMBID})
		if err != nil {
			return res, err
		}
		res.Artist = got[c.ArtistMBID]
	}
	if c.AlbumMBID != "" {
		got, err := m.albumStates(ctx, []string{c.AlbumMBID})
		if err != nil {
			return res, err
		}
		res.Album = got[c.AlbumMBID]
	}
	return res, nil
}
