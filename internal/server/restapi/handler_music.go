package restapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/roothealth"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/utils/numeric"
)

const (
	defaultMusicLimit = 20

	releaseSearchMinQuery = 2
	releaseSearchMaxQuery = 200
	releaseSearchMaxLimit = 20

	msgMusicParam = "unknown value for a music filter"
)

// musicLang is the overview locale of a request; the spec admits en and fr and
// the service falls back to English for anything else.
func musicLang[T ~string](lang *T) string {
	if lang == nil {
		return "en"
	}
	return string(*lang)
}

func (s *Server) SearchMusicArtists(
	ctx context.Context,
	request SearchMusicArtistsRequestObject,
) (SearchMusicArtistsResponseObject, error) {
	hits, err := s.music.SearchArtists(ctx, request.Params.Query)
	switch {
	case errors.Is(err, metadata.ErrRateLimited):
		return SearchMusicArtists429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}, nil
	case errors.Is(err, metadata.ErrUnavailable), errors.Is(err, context.Canceled):
		return nil, err
	case err != nil:
		return SearchMusicArtists500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	items := make([]MusicArtistSearchResult, len(hits))
	for i, h := range hits {
		items[i] = toMusicSearchHit(h)
	}
	return SearchMusicArtists200JSONResponse{
		Items: items,
	}, nil
}

func (s *Server) SearchMusicReleases(
	ctx context.Context,
	request SearchMusicReleasesRequestObject,
) (SearchMusicReleasesResponseObject, error) {
	query := strings.TrimSpace(request.Params.Query)
	if n := utf8.RuneCountInString(query); n < releaseSearchMinQuery ||
		n > releaseSearchMaxQuery {
		return SearchMusicReleases400JSONResponse{
			BadRequestJSONResponse: errBadRequest(fmt.Sprintf(
				"query must be %d to %d characters",
				releaseSearchMinQuery, releaseSearchMaxQuery,
			)),
		}, nil
	}
	limit, ok := limitOr(
		request.Params.Limit,
		releaseSearchMaxLimit,
		releaseSearchMaxLimit,
	)
	if !ok {
		return SearchMusicReleases400JSONResponse{
			BadRequestJSONResponse: errBadRequest(
				limitRangeMsg(releaseSearchMaxLimit),
			),
		}, nil
	}
	hits, err := s.music.SearchReleaseGroups(ctx, query)
	switch {
	case errors.Is(err, metadata.ErrRateLimited):
		return SearchMusicReleases429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}, nil
	case errors.Is(err, metadata.ErrUnavailable), errors.Is(err, context.Canceled):
		return nil, err
	case err != nil:
		return SearchMusicReleases500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	items := make([]MusicReleaseSearchResult, 0, min(len(hits), limit))
	for _, h := range hits[:min(len(hits), limit)] {
		items = append(items, toMusicReleaseHit(h))
	}
	return SearchMusicReleases200JSONResponse{Items: items}, nil
}

func toMusicReleaseHit(h music.ReleaseHit) MusicReleaseSearchResult {
	out := MusicReleaseSearchResult{
		Mbid:         h.MBID,
		Title:        h.Title,
		Artist:       h.ArtistName,
		ArtistMbid:   h.ArtistMBID,
		AlreadyAdded: h.AlreadyAdded,
	}
	if h.ReleaseDate != nil {
		y := numeric.SaturateU16(h.ReleaseDate.Year())
		out.Year = &y
	}
	if h.Type != "" {
		t := MusicAlbumType(h.Type)
		out.Type = &t
	}
	return out
}

func (s *Server) GetMusicArtistLookup(
	ctx context.Context,
	request GetMusicArtistLookupRequestObject,
) (GetMusicArtistLookupResponseObject, error) {
	detail, err := s.music.LookupArtist(
		ctx, request.Mbid, musicLang(request.Params.Lang),
	)
	switch {
	case errors.Is(err, metadata.ErrNotFound):
		return GetMusicArtistLookup404JSONResponse{
			NotFoundJSONResponse: errNotFound("artist not found"),
		}, nil
	case errors.Is(err, metadata.ErrRateLimited):
		return GetMusicArtistLookup429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}, nil
	case errors.Is(err, metadata.ErrUnavailable), errors.Is(err, context.Canceled):
		return nil, err
	case err != nil:
		return GetMusicArtistLookup500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return GetMusicArtistLookup200JSONResponse{
		MusicArtistLookupDetailResponseJSONResponse: MusicArtistLookupDetailResponseJSONResponse(
			toMusicLookupDetail(detail),
		),
	}, nil
}

func (s *Server) ListMusicArtists(
	ctx context.Context,
	request ListMusicArtistsRequestObject,
) (ListMusicArtistsResponseObject, error) {
	p := request.Params
	page, ok := positiveOr(p.Page, 1)
	if !ok {
		return ListMusicArtists400JSONResponse{
			BadRequestJSONResponse: errBadRequest(msgZeroPage),
		}, nil
	}
	limit, ok := limitOr(p.Limit, defaultMusicLimit, musicMaxLimit)
	if !ok {
		return ListMusicArtists400JSONResponse{
			BadRequestJSONResponse: errBadRequest(limitRangeMsg(musicMaxLimit)),
		}, nil
	}
	if (p.Status != nil && !p.Status.Valid()) ||
		(p.Monitored != nil && !p.Monitored.Valid()) ||
		(p.Sort != nil && !p.Sort.Valid()) ||
		(p.Order != nil && !p.Order.Valid()) {
		return ListMusicArtists400JSONResponse{
			BadRequestJSONResponse: errBadRequest(msgMusicParam),
		}, nil
	}
	params := db.ListArtistsParams{
		Status:    paramString(p.Status),
		Monitored: paramString(p.Monitored),
		Genre:     paramString(p.Genre),
		Query:     paramString(p.Query),
		Sort:      paramString(p.Sort),
		Order:     paramString(p.Order),
		Offset:    uint32(page-1) * uint32(limit),
		Limit:     limit,
		NoTotal:   skipTotal(p.WithTotal),
	}
	res, err := s.music.List(ctx, params)
	if err != nil {
		return ListMusicArtists500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	items := make([]MusicArtist, len(res.Items))
	for i, v := range res.Items {
		items[i] = toMusicArtist(v)
	}
	return ListMusicArtists200JSONResponse{
		Items: items,
		Limit: limit,
		Page:  uint32(page),
		Total: optTotal(res.Total, params.NoTotal),
	}, nil
}

func paramString[T ~string](v *T) string {
	if v == nil {
		return ""
	}
	return string(*v)
}

func (s *Server) GetMusicArtistCounts(
	ctx context.Context,
	request GetMusicArtistCountsRequestObject,
) (GetMusicArtistCountsResponseObject, error) {
	p := request.Params
	counts, err := s.music.Counts(ctx, db.ListArtistsParams{
		Status:    paramString(p.Status),
		Monitored: paramString(p.Monitored),
		Genre:     paramString(p.Genre),
		Query:     paramString(p.Query),
	})
	if err != nil {
		return GetMusicArtistCounts500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return GetMusicArtistCounts200JSONResponse{
		MusicArtistCountsResponseJSONResponse: MusicArtistCountsResponseJSONResponse(
			toMusicCounts(counts),
		),
	}, nil
}

func (s *Server) AddMusicArtist(
	ctx context.Context,
	request AddMusicArtistRequestObject,
) (AddMusicArtistResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return AddMusicArtist403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	if request.Body == nil || request.Body.Mbid == "" {
		return AddMusicArtist422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable("mbid is required"),
		}, nil
	}
	monitor := ""
	if request.Body.Monitor != nil {
		monitor = string(*request.Body.Monitor)
	}
	row, err := s.music.Add(ctx, music.AddParams{
		MBID:           request.Body.Mbid,
		Monitor:        monitor,
		QualityProfile: deref(request.Body.QualityProfile),
	})
	switch {
	case errors.Is(err, music.ErrArtistExists):
		return AddMusicArtist409JSONResponse{
			ConflictJSONResponse: errConflict(err.Error()),
		}, nil
	case errors.Is(err, music.ErrUnknownProfile),
		errors.Is(err, music.ErrInvalidMonitor):
		return AddMusicArtist422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(err.Error()),
		}, nil
	case errors.Is(err, metadata.ErrRateLimited):
		return AddMusicArtist429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}, nil
	case errors.Is(err, metadata.ErrUnavailable), errors.Is(err, context.Canceled):
		return nil, err
	case err != nil:
		return AddMusicArtist500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	view, err := s.music.Detail(ctx, row.ID, "en")
	if err != nil {
		return AddMusicArtist500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return AddMusicArtist201JSONResponse{
		MusicArtistCreatedJSONResponse: MusicArtistCreatedJSONResponse(
			toMusicArtistDetail(view),
		),
	}, nil
}

func (s *Server) GetMusicArtist(
	ctx context.Context,
	request GetMusicArtistRequestObject,
) (GetMusicArtistResponseObject, error) {
	view, err := s.music.Detail(ctx, request.Id, musicLang(request.Params.Lang))
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return GetMusicArtist404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case err != nil:
		return GetMusicArtist500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return GetMusicArtist200JSONResponse{
		MusicArtistDetailJSONResponse: MusicArtistDetailJSONResponse(
			toMusicArtistDetail(view),
		),
	}, nil
}

func (s *Server) GetMusicArtistTrackCredits(
	ctx context.Context,
	request GetMusicArtistTrackCreditsRequestObject,
) (GetMusicArtistTrackCreditsResponseObject, error) {
	tracks, err := s.music.TrackCredits(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return GetMusicArtistTrackCredits404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case err != nil:
		return GetMusicArtistTrackCredits500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return GetMusicArtistTrackCredits200JSONResponse{
		MusicArtistTrackCreditsJSONResponse: MusicArtistTrackCreditsJSONResponse(
			MusicArtistTrackCredits{Tracks: toMusicTrackCredits(tracks)},
		),
	}, nil
}

// ApplyMusicMonitoredTypes re-applies the all and future artists' policies
// under the current library.music_monitored_types. Admin only — it is a
// library-wide bulk mutation driven from the settings page.
func (s *Server) ApplyMusicMonitoredTypes(
	ctx context.Context,
	_ ApplyMusicMonitoredTypesRequestObject,
) (ApplyMusicMonitoredTypesResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ApplyMusicMonitoredTypes403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	on, off, err := s.music.ApplyMonitoredTypes(ctx)
	if err != nil {
		return ApplyMusicMonitoredTypes500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return ApplyMusicMonitoredTypes200JSONResponse{
		Monitored:   on,
		Unmonitored: off,
		Types:       musicAlbumTypes(config.Get().Library.MusicMonitoredTypes),
	}, nil
}

// RetagMusicLibrary queues every track file for a full rewrite by the
// music-tag-sync job. Admin only — a library-wide bulk action driven from the
// settings page.
func (s *Server) RetagMusicLibrary(
	ctx context.Context,
	_ RetagMusicLibraryRequestObject,
) (RetagMusicLibraryResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return RetagMusicLibrary403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	n, err := s.music.RetagLibrary(ctx)
	if errors.Is(err, music.ErrTagsOff) {
		return RetagMusicLibrary409JSONResponse{
			ConflictJSONResponse: conflictResp("music_tags_off", err.Error()),
		}, nil
	}
	if err != nil {
		return RetagMusicLibrary500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return RetagMusicLibrary202JSONResponse{Queued: n}, nil
}

func musicAlbumTypes(types []string) []MusicAlbumType {
	out := make([]MusicAlbumType, len(types))
	for i, t := range types {
		out[i] = MusicAlbumType(t)
	}
	return out
}

func (s *Server) PatchMusicArtist(
	ctx context.Context,
	request PatchMusicArtistRequestObject,
) (PatchMusicArtistResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return PatchMusicArtist403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	if request.Body == nil {
		return PatchMusicArtist422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable("body required"),
		}, nil
	}
	var err error
	if request.Body.Monitor != nil {
		err = s.music.SetArtistMonitor(
			ctx,
			request.Id,
			string(*request.Body.Monitor),
		)
	}
	if err == nil && request.Body.QualityProfile != nil {
		err = s.music.SetArtistQualityProfile(
			ctx, request.Id, *request.Body.QualityProfile,
		)
	}
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return PatchMusicArtist404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, music.ErrUnknownProfile),
		errors.Is(err, music.ErrInvalidMonitor):
		return PatchMusicArtist422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(err.Error()),
		}, nil
	case err != nil:
		return PatchMusicArtist500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	view, err := s.music.Detail(ctx, request.Id, musicLang(request.Params.Lang))
	if err != nil {
		return PatchMusicArtist500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return PatchMusicArtist200JSONResponse{
		MusicArtistDetailJSONResponse: MusicArtistDetailJSONResponse(
			toMusicArtistDetail(view),
		),
	}, nil
}

func (s *Server) DeleteMusicArtist(
	ctx context.Context,
	request DeleteMusicArtistRequestObject,
) (DeleteMusicArtistResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return DeleteMusicArtist403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	deleteFiles := request.Params.DeleteFiles != nil && *request.Params.DeleteFiles
	if deleteFiles {
		if err := roothealth.Require(ctx, db.RootMusic); err != nil {
			return nil, err
		}
	}
	err := s.music.Delete(ctx, request.Id, deleteFiles)
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return DeleteMusicArtist404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case err != nil:
		return DeleteMusicArtist500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return DeleteMusicArtist204Response{}, nil
}

// DeleteMusicAlbum removes an album MusicBrainz no longer has under its
// release group.
func (s *Server) DeleteMusicAlbum(
	ctx context.Context,
	request DeleteMusicAlbumRequestObject,
) (DeleteMusicAlbumResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return DeleteMusicAlbum403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	deleteFiles := request.Params.DeleteFiles != nil && *request.Params.DeleteFiles
	if deleteFiles {
		if err := roothealth.Require(ctx, db.RootMusic); err != nil {
			return nil, err
		}
	}
	err := s.music.DeleteAlbum(ctx, request.Id, deleteFiles)
	conflict := func(code, msg string) (DeleteMusicAlbumResponseObject, error) {
		return DeleteMusicAlbum409JSONResponse{Message: msg, Code: &code}, nil
	}
	switch {
	case errors.Is(err, music.ErrAlbumNotFound):
		return DeleteMusicAlbum404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, music.ErrAlbumListed):
		return conflict("album_listed", err.Error())
	case errors.Is(err, music.ErrOutsideRoot):
		return conflict(
			"outside_root",
			"a file of this album is outside the music library; nothing was deleted",
		)
	case errors.Is(err, metadata.ErrRateLimited):
		return DeleteMusicAlbum429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}, nil
	case errors.Is(err, metadata.ErrUnavailable), errors.Is(err, context.Canceled):
		return nil, err
	case err != nil:
		return DeleteMusicAlbum500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return DeleteMusicAlbum204Response{}, nil
}

func (s *Server) RefreshMusicArtist(
	ctx context.Context,
	request RefreshMusicArtistRequestObject,
) (RefreshMusicArtistResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return RefreshMusicArtist403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	_, err := s.music.RefreshOne(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return RefreshMusicArtist404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, metadata.ErrRateLimited):
		return RefreshMusicArtist429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}, nil
	case errors.Is(err, metadata.ErrUnavailable), errors.Is(err, context.Canceled):
		return nil, err
	case err != nil:
		return RefreshMusicArtist500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	view, err := s.music.Detail(ctx, request.Id, musicLang(request.Params.Lang))
	if err != nil {
		return RefreshMusicArtist500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return RefreshMusicArtist200JSONResponse{
		MusicArtistDetailJSONResponse: MusicArtistDetailJSONResponse(
			toMusicArtistDetail(view),
		),
	}, nil
}

func (s *Server) RenameMusicArtistFiles(
	ctx context.Context,
	request RenameMusicArtistFilesRequestObject,
) (RenameMusicArtistFilesResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return RenameMusicArtistFiles403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	if err := roothealth.Require(ctx, db.RootMusic); err != nil {
		return nil, err
	}
	if s.musicRenamer == nil {
		return RenameMusicArtistFiles500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, errRenamerNotConfigured),
		}, nil
	}
	var (
		plan library.RenamePlan
		err  error
	)
	if request.Params.Preview != nil && *request.Params.Preview {
		plan, err = s.musicRenamer.Preview(ctx, request.Id)
	} else {
		plan, err = s.musicRenamer.Apply(ctx, request.Id)
	}
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return RenameMusicArtistFiles404JSONResponse{
			NotFoundJSONResponse: errNotFound("artist not found"),
		}, nil
	case err != nil:
		return RenameMusicArtistFiles500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	out := MusicRenamePlan{
		ArtistId:   request.Id,
		Operations: make([]RenameOperation, 0, len(plan.Operations)),
	}
	for _, op := range plan.Operations {
		out.Operations = append(out.Operations, RenameOperation{
			MediaFileId: op.MediaFileID, From: op.From, To: op.To,
		})
	}
	return RenameMusicArtistFiles200JSONResponse{
		MusicRenamePlanResponseJSONResponse: MusicRenamePlanResponseJSONResponse(
			out,
		),
	}, nil
}

func (s *Server) SearchMusicArtistNow(
	ctx context.Context,
	request SearchMusicArtistNowRequestObject,
) (SearchMusicArtistNowResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return SearchMusicArtistNow403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	err := s.music.SearchArtistNow(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return SearchMusicArtistNow404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case err != nil:
		return SearchMusicArtistNow500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return SearchMusicArtistNow202Response{}, nil
}

// toMusicSearchItems maps the judged releases of an album or artist search to
// API items, stamping each with its indexer's privacy and when it was blocked.
func (s *Server) toMusicSearchItems(
	ctx context.Context,
	kind db.BlockKind,
	id uint32,
	releases []music.AlbumRelease,
) []SearchResult {
	private := indexerPrivacy()
	items := make([]SearchResult, 0, len(releases))
	for _, r := range releases {
		item := toMusicSearchResult(r.Result, r.Parsed, r.Score, r.Reason)
		if p, ok := private[r.Result.ConfiguredIndexer]; ok {
			item.IndexerPrivate = &p
		}
		items = append(items, item)
	}
	s.markBlocked(ctx, kind, id, items, func(i int) indexer.SearchResult {
		return releases[i].Result
	})
	return items
}

// toReleaseFiles maps a release's files read against the album.
func toReleaseFiles(v *music.ReleaseFilesView) ReleaseFiles {
	out := ReleaseFiles{
		Files: make([]ReleaseFile, 0, len(v.Files)),
	}
	for _, f := range v.Files {
		rf := ReleaseFile{Path: f.Path, Size: f.Size}
		if f.TrackID != 0 {
			rf.TrackId = &f.TrackID
		}
		if f.SuggestedTrackID != 0 {
			rf.SuggestedTrackId = &f.SuggestedTrackID
		}
		out.Files = append(out.Files, rf)
	}
	out.Tracks = toReleaseTracks(v.Tracks)
	return out
}

func toReleaseTracks(tracks []music.ReleaseTrackView) []ReleaseTrack {
	out := make([]ReleaseTrack, 0, len(tracks))
	for _, t := range tracks {
		out = append(out, ReleaseTrack{
			Id:        t.ID,
			Disc:      t.Disc,
			Number:    t.Position,
			Title:     t.Title,
			HasFile:   t.HasFile,
			InRelease: t.InRelease,
			Monitored: t.Monitored,
		})
	}
	return out
}

// toDiscographyFiles maps a discography pack read against the artist.
func toDiscographyFiles(v *music.DiscographyFilesView) DiscographyFiles {
	out := DiscographyFiles{
		Files:   make([]DiscographyFile, 0, len(v.Files)),
		Folders: make([]DiscographyFolder, 0, len(v.Folders)),
		Albums:  make([]DiscographyAlbum, 0, len(v.Albums)),
	}
	for _, f := range v.Files {
		df := DiscographyFile{Path: f.Path, Size: f.Size}
		if f.AlbumID != 0 {
			df.AlbumId = &f.AlbumID
		}
		if f.TrackID != 0 {
			df.TrackId = &f.TrackID
		}
		out.Files = append(out.Files, df)
	}
	for _, f := range v.Folders {
		df := DiscographyFolder{Path: f.Path, Waiting: f.Waiting}
		if f.AlbumID != 0 {
			df.AlbumId = &f.AlbumID
		}
		out.Folders = append(out.Folders, df)
	}
	for _, a := range v.Albums {
		da := DiscographyAlbum{
			Id:        a.ID,
			Title:     a.Title,
			InRelease: a.InRelease,
			Tracks:    toReleaseTracks(a.Tracks),
		}
		if a.Year != 0 {
			da.Year = &a.Year
		}
		out.Albums = append(out.Albums, da)
	}
	return out
}

func (s *Server) BrowseMusicArtistReleases(
	ctx context.Context,
	request BrowseMusicArtistReleasesRequestObject,
) (BrowseMusicArtistReleasesResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return BrowseMusicArtistReleases403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	releases, err := s.music.BrowseArtistReleases(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return BrowseMusicArtistReleases404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, music.ErrNoQualityProfile):
		return BrowseMusicArtistReleases422JSONResponse{
			UnprocessableEntityJSONResponse: errNoQualityProfile(err.Error()),
		}, nil
	case indexerSearchFailed(err):
		return nil, err
	case err != nil:
		return BrowseMusicArtistReleases500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return BrowseMusicArtistReleases200JSONResponse{
		SearchResultsJSONResponse: SearchResultsJSONResponse(
			SearchResultList{Items: s.toMusicSearchItems(
				ctx, db.BlockArtist, request.Id, releases,
			)},
		),
	}, nil
}

// grabRefused reports whether err is the download manager refusing the grab
// itself rather than failing at it.
func grabRefused(err error) bool {
	return errors.Is(err, download.ErrUntrustedSource) ||
		errors.Is(err, download.ErrNoWantedFiles) ||
		errors.Is(err, download.ErrClientFull) ||
		errors.Is(err, download.ErrNoSpace) ||
		errors.Is(err, download.ErrUnsafeTorrentName) ||
		errors.Is(err, download.ErrCueImage)
}

func (s *Server) GrabMusicArtistRelease(
	ctx context.Context,
	request GrabMusicArtistReleaseRequestObject,
) (GrabMusicArtistReleaseResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return GrabMusicArtistRelease403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	sr, err := toIndexerResult(request.Body)
	switch {
	case errors.Is(err, errBadReleaseHandle):
		return GrabMusicArtistRelease422JSONResponse{
			UnprocessableEntityJSONResponse: errGrabRejected(err.Error()),
		}, nil
	case err != nil:
		return GrabMusicArtistRelease422JSONResponse{
			UnprocessableEntityJSONResponse: unprocessableResp(err.Error()),
		}, nil
	}
	err = s.music.GrabArtistRelease(
		ctx,
		request.Id,
		sr,
		replaceExisting(request.Body),
	)
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return GrabMusicArtistRelease404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, music.ErrNoQualityProfile):
		return GrabMusicArtistRelease422JSONResponse{
			UnprocessableEntityJSONResponse: errNoQualityProfile(err.Error()),
		}, nil
	case errors.Is(err, download.ErrTorrentAlreadyExists):
		return GrabMusicArtistRelease422JSONResponse{
			UnprocessableEntityJSONResponse: errAlreadyInClient(sr.Title),
		}, nil
	case grabRefused(err):
		return GrabMusicArtistRelease422JSONResponse{
			UnprocessableEntityJSONResponse: errGrabRejected(err.Error()),
		}, nil
	case err != nil:
		return GrabMusicArtistRelease500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return GrabMusicArtistRelease202Response{}, nil
}

func (s *Server) GetMusicAlbum(
	ctx context.Context,
	request GetMusicAlbumRequestObject,
) (GetMusicAlbumResponseObject, error) {
	view, err := s.music.AlbumDetail(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrAlbumNotFound):
		return GetMusicAlbum404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case err != nil:
		return GetMusicAlbum500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return GetMusicAlbum200JSONResponse{
		MusicAlbumDetailJSONResponse: MusicAlbumDetailJSONResponse(
			toMusicAlbum(*view, view.Album.Edges.Artist.ID),
		),
	}, nil
}

func (s *Server) PatchMusicAlbum(
	ctx context.Context,
	request PatchMusicAlbumRequestObject,
) (PatchMusicAlbumResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return PatchMusicAlbum403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	var err error
	var tags music.AlbumTagSettings
	if b := request.Body; b != nil {
		tags.Managed = b.TagsManaged
		if b.TagOverrides != nil {
			overrides, verr := tagOverrides(*b.TagOverrides)
			if verr != nil {
				return PatchMusicAlbum422JSONResponse{
					UnprocessableEntityJSONResponse: errUnprocessable(verr.Error()),
				}, nil
			}
			tags.Overrides = &overrides
		}
		if b.Monitored != nil {
			err = s.music.SetAlbumMonitored(ctx, request.Id, *b.Monitored)
		}
	}
	if err == nil && (tags.Managed != nil || tags.Overrides != nil) {
		err = s.music.SetAlbumTagSettings(ctx, request.Id, tags)
	}
	var view *music.AlbumView
	if err == nil {
		view, err = s.music.AlbumDetail(ctx, request.Id)
	}
	switch {
	case errors.Is(err, music.ErrAlbumNotFound):
		return PatchMusicAlbum404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case err != nil:
		return PatchMusicAlbum500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return PatchMusicAlbum200JSONResponse{
		MusicAlbumDetailJSONResponse: MusicAlbumDetailJSONResponse(
			toMusicAlbum(*view, view.Album.Edges.Artist.ID),
		),
	}, nil
}

func (s *Server) SearchMusicAlbumReleases(
	ctx context.Context,
	request SearchMusicAlbumReleasesRequestObject,
) (SearchMusicAlbumReleasesResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return SearchMusicAlbumReleases403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	releases, err := s.music.SearchAlbumReleases(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrAlbumNotFound):
		return SearchMusicAlbumReleases404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, music.ErrNoQualityProfile):
		return SearchMusicAlbumReleases422JSONResponse{
			UnprocessableEntityJSONResponse: errNoQualityProfile(err.Error()),
		}, nil
	case indexerSearchFailed(err):
		return nil, err
	case err != nil:
		return SearchMusicAlbumReleases500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return SearchMusicAlbumReleases200JSONResponse{
		SearchResultsJSONResponse: SearchResultsJSONResponse(
			SearchResultList{Items: s.toMusicSearchItems(
				ctx, db.BlockAlbum, request.Id, releases,
			)},
		),
	}, nil
}

func (s *Server) GrabMusicAlbumRelease(
	ctx context.Context,
	request GrabMusicAlbumReleaseRequestObject,
) (GrabMusicAlbumReleaseResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return GrabMusicAlbumRelease403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	sr, err := toIndexerResult(request.Body)
	switch {
	case errors.Is(err, errBadReleaseHandle):
		return GrabMusicAlbumRelease422JSONResponse{
			UnprocessableEntityJSONResponse: errGrabRejected(err.Error()),
		}, nil
	case err != nil:
		return GrabMusicAlbumRelease422JSONResponse{
			UnprocessableEntityJSONResponse: unprocessableResp(err.Error()),
		}, nil
	}
	err = s.music.GrabAlbum(ctx, request.Id, sr, replaceExisting(request.Body))
	switch {
	case errors.Is(err, music.ErrAlbumNotFound):
		return GrabMusicAlbumRelease404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, music.ErrNoQualityProfile):
		return GrabMusicAlbumRelease422JSONResponse{
			UnprocessableEntityJSONResponse: errNoQualityProfile(err.Error()),
		}, nil
	case errors.Is(err, download.ErrTorrentAlreadyExists):
		return GrabMusicAlbumRelease422JSONResponse{
			UnprocessableEntityJSONResponse: errAlreadyInClient(sr.Title),
		}, nil
	case grabRefused(err):
		return GrabMusicAlbumRelease422JSONResponse{
			UnprocessableEntityJSONResponse: errGrabRejected(err.Error()),
		}, nil
	case err != nil:
		return GrabMusicAlbumRelease500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return GrabMusicAlbumRelease202Response{}, nil
}

func (s *Server) GetMusicAlbumReleaseFiles(
	ctx context.Context,
	request GetMusicAlbumReleaseFilesRequestObject,
) (GetMusicAlbumReleaseFilesResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return GetMusicAlbumReleaseFiles403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	sr, err := toIndexerResult(request.Body)
	switch {
	case errors.Is(err, errBadReleaseHandle):
		return GetMusicAlbumReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: errGrabRejected(err.Error()),
		}, nil
	case err != nil:
		return GetMusicAlbumReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: unprocessableResp(err.Error()),
		}, nil
	}
	view, err := s.music.AlbumReleaseFiles(ctx, request.Id, sr)
	switch {
	case errors.Is(err, music.ErrAlbumNotFound):
		return GetMusicAlbumReleaseFiles404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, download.ErrUntrustedSource):
		return GetMusicAlbumReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: errGrabRejected(err.Error()),
		}, nil
	case errors.Is(err, download.ErrFileListUnavailable):
		return GetMusicAlbumReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: errFilesUnavailable(err.Error()),
		}, nil
	case err != nil:
		// Anything else is the indexer not handing the .torrent over, or a
		// payload that does not decode. The error text can name the indexer's
		// address, so it goes to the log and the caller gets the gist.
		slog.WarnContext(ctx, "release files: fetch failed",
			"album.id", request.Id, "release", sr.Title, "error", err)
		return GetMusicAlbumReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: errTorrentUnreadable(
				"the indexer did not hand over a readable .torrent for this release",
			),
		}, nil
	}
	return GetMusicAlbumReleaseFiles200JSONResponse(toReleaseFiles(view)), nil
}

func (s *Server) GetMusicArtistReleaseFiles(
	ctx context.Context,
	request GetMusicArtistReleaseFilesRequestObject,
) (GetMusicArtistReleaseFilesResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return GetMusicArtistReleaseFiles403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	sr, err := toIndexerResult(request.Body)
	switch {
	case errors.Is(err, errBadReleaseHandle):
		return GetMusicArtistReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: errGrabRejected(err.Error()),
		}, nil
	case err != nil:
		return GetMusicArtistReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: unprocessableResp(err.Error()),
		}, nil
	}
	view, err := s.music.ArtistPackFiles(ctx, request.Id, sr)
	switch {
	case errors.Is(err, music.ErrArtistNotFound):
		return GetMusicArtistReleaseFiles404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, download.ErrUntrustedSource):
		return GetMusicArtistReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: errGrabRejected(err.Error()),
		}, nil
	case errors.Is(err, download.ErrFileListUnavailable):
		return GetMusicArtistReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: errFilesUnavailable(err.Error()),
		}, nil
	case err != nil:
		slog.WarnContext(ctx, "release files: fetch failed",
			"artist.id", request.Id, "release", sr.Title, "error", err)
		return GetMusicArtistReleaseFiles422JSONResponse{
			UnprocessableEntityJSONResponse: errTorrentUnreadable(
				"the indexer did not hand over a readable .torrent for this release",
			),
		}, nil
	}
	return GetMusicArtistReleaseFiles200JSONResponse(toDiscographyFiles(view)), nil
}

func (s *Server) SearchMusicAlbumNow(
	ctx context.Context,
	request SearchMusicAlbumNowRequestObject,
) (SearchMusicAlbumNowResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return SearchMusicAlbumNow403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	err := s.music.SearchAlbumNow(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrAlbumNotFound):
		return SearchMusicAlbumNow404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case err != nil:
		return SearchMusicAlbumNow500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return SearchMusicAlbumNow202Response{}, nil
}

func (s *Server) SearchMusicTrackNow(
	ctx context.Context,
	request SearchMusicTrackNowRequestObject,
) (SearchMusicTrackNowResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return SearchMusicTrackNow403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	err := s.music.SearchTrackNow(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrTrackNotFound),
		errors.Is(err, music.ErrAlbumNotFound):
		return SearchMusicTrackNow404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case err != nil:
		return SearchMusicTrackNow500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return SearchMusicTrackNow202Response{}, nil
}

func (s *Server) DeleteMusicTrackFile(
	ctx context.Context,
	request DeleteMusicTrackFileRequestObject,
) (DeleteMusicTrackFileResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return DeleteMusicTrackFile403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	if err := roothealth.Require(ctx, db.RootMusic); err != nil {
		return nil, err
	}
	err := s.music.DeleteTrackFile(ctx, request.Id)
	switch {
	case errors.Is(err, music.ErrTrackNotFound):
		return DeleteMusicTrackFile404JSONResponse{
			NotFoundJSONResponse: errNotFound(err.Error()),
		}, nil
	case errors.Is(err, music.ErrOutsideRoot):
		return DeleteMusicTrackFile409JSONResponse{
			ConflictJSONResponse: errConflict(
				"a file of this track is outside the music library; nothing was deleted",
			),
		}, nil
	case err != nil:
		return DeleteMusicTrackFile500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return DeleteMusicTrackFile204Response{}, nil
}

// ListMusicAlbumEditions lists the releases an album can follow.
func (s *Server) ListMusicAlbumEditions(
	ctx context.Context,
	request ListMusicAlbumEditionsRequestObject,
) (ListMusicAlbumEditionsResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return ListMusicAlbumEditions403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	alb, editions, err := s.music.AlbumEditions(ctx, request.Id)
	switch {
	case ent.IsNotFound(err):
		return ListMusicAlbumEditions404JSONResponse{
			NotFoundJSONResponse: errNotFound("album not found"),
		}, nil
	case errors.Is(err, metadata.ErrRateLimited):
		return ListMusicAlbumEditions429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}, nil
	case err != nil:
		return nil, err
	}
	out := ListMusicAlbumEditions200JSONResponse{
		Current:  alb.ReleaseMbid,
		Chosen:   alb.EditionMbid,
		Editions: make([]MusicAlbumEdition, 0, len(editions)),
	}
	for _, e := range editions {
		row := MusicAlbumEdition{
			Mbid:     e.MBID,
			Title:    e.Title,
			Date:     e.Date,
			Country:  e.Country,
			Official: e.Official,
			Formats:  e.Formats,
			Tracks:   e.Tracks,
			Discs:    e.Discs,

			Censored:       e.Censored,
			Cover:          e.FrontCover,
			Disambiguation: optString(e.Disambiguation),
			Label:          optString(e.Label),
			CatalogNumber:  optString(e.CatalogNumber),
			Tracklist:      make([]MusicEditionTrack, len(e.TrackList)),
		}
		if row.Formats == nil {
			row.Formats = []string{}
		}
		for i, t := range e.TrackList {
			row.Tracklist[i] = MusicEditionTrack{
				Title:    t.Title,
				Disc:     t.Disc,
				Number:   t.Position,
				Duration: t.Duration,
				TrackId:  optU32(e.TrackIDs[i]),
			}
		}
		out.Editions = append(out.Editions, row)
	}
	return out, nil
}

// SetMusicAlbumEdition makes an album follow one release.
func (s *Server) SetMusicAlbumEdition(
	ctx context.Context,
	request SetMusicAlbumEditionRequestObject,
) (SetMusicAlbumEditionResponseObject, error) {
	if err := requireNotRequestOnly(ctx); err != nil {
		return SetMusicAlbumEdition403JSONResponse{
			ForbiddenJSONResponse: requestOnlyResp,
		}, nil
	}
	err := s.music.SetAlbumEdition(ctx, request.Id, request.Body.ReleaseMbid)
	switch {
	case ent.IsNotFound(err):
		return SetMusicAlbumEdition404JSONResponse{
			NotFoundJSONResponse: errNotFound("album not found"),
		}, nil
	case errors.Is(err, music.ErrEditionNotFound):
		code := "edition_not_found"
		return SetMusicAlbumEdition422JSONResponse{
			Message: err.Error(), Code: &code,
		}, nil
	case errors.Is(err, metadata.ErrRateLimited):
		return SetMusicAlbumEdition429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}, nil
	case err != nil:
		return nil, err
	}
	return SetMusicAlbumEdition204Response{}, nil
}
