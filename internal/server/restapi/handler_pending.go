package restapi

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"strings"

	"github.com/datahearth/streamline/internal/db"

	"github.com/datahearth/streamline/ent"
	entartist "github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/quality"
	"github.com/datahearth/streamline/internal/quality/qualityctx"
)

func (s *Server) ListPending(
	ctx context.Context,
	req ListPendingRequestObject,
) (ListPendingResponseObject, error) {
	page, ok := positiveOr(req.Params.Page, uint16(1))
	if !ok {
		return ListPending400JSONResponse{
			BadRequestJSONResponse: errBadRequest(msgZeroPage),
		}, nil
	}
	limit, ok := limitOr(req.Params.Limit, 50, pendingMaxLimit)
	if !ok {
		return ListPending400JSONResponse{
			BadRequestJSONResponse: errBadRequest(limitRangeMsg(pendingMaxLimit)),
		}, nil
	}
	records, total, err := s.store.ListPendingDownloadRecords(
		ctx, limit, uint32(page-1)*limit,
	)
	if err != nil {
		return nil, err
	}
	out := PendingList{Items: make([]PendingItem, 0, len(records)), Total: total}
	for _, r := range records {
		out.Items = append(out.Items, toPendingItem(r))
	}
	return ListPending200JSONResponse{
		PendingListJSONResponse: PendingListJSONResponse(out),
	}, nil
}

// reasonIdentified replaces the unidentified reason once an operator has named
// the title. The proposal stays pending — naming it is not accepting it.
const reasonIdentified = "identified, review and import"

func (s *Server) IdentifyPending(
	ctx context.Context,
	request IdentifyPendingRequestObject,
) (IdentifyPendingResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return IdentifyPending403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	rec, err := s.store.FindPendingDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return IdentifyPending404JSONResponse{
				NotFoundJSONResponse: errNotFound("pending record not found"),
			}, nil
		}
		return nil, err
	}
	if matched(rec) {
		return IdentifyPending409JSONResponse{
			ConflictJSONResponse: errConflict(
				"this proposal is already matched to a title",
			),
		}, nil
	}

	kind := request.Body.Kind
	var providerID uint32
	if request.Body.ProviderId != nil {
		providerID = *request.Body.ProviderId
	}
	mbid := deref(request.Body.Mbid)
	if kind == IdentifyPendingRequestKindAlbum && mbid == "" ||
		kind != IdentifyPendingRequestKindAlbum && providerID == 0 {
		return IdentifyPending422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(
				"an album takes mbid, every other kind provider_id",
			),
		}, nil
	}

	switch kind {
	case IdentifyPendingRequestKindAlbum:
		albumID, resp := s.identifyAlbum(ctx, mbid)
		if resp != nil {
			return resp, nil
		}
		err = s.store.IdentifyAlbumDownloadRecord(
			ctx, request.Id, albumID, reasonIdentified,
		)
	case IdentifyPendingRequestKindBook:
		slot := cmp.Or(library.ParseBookRelease(rec.Title).Kind, book.MonitorEbook)
		bookID, resp := s.identifyBook(ctx, providerID, slot)
		if resp != nil {
			return resp, nil
		}
		err = s.store.IdentifyBookDownloadRecord(
			ctx, request.Id, bookID, downloadrecord.BookKind(slot), reasonIdentified,
		)
	case IdentifyPendingRequestKindSeries:
		filing, resp := s.identifySeries(ctx, rec, providerID)
		if resp != nil {
			return resp, nil
		}
		err = s.store.IdentifyDownloadRecord(
			ctx, request.Id, 0, filing.anchor, filing.episodes, filing.scope,
			reasonIdentified,
		)
	default:
		m, resp := s.identifyMovie(ctx, providerID)
		if resp != nil {
			return resp, nil
		}
		err = s.store.IdentifyDownloadRecord(
			ctx, request.Id, m, 0, nil, "", reasonIdentified,
		)
	}
	if err != nil {
		return IdentifyPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return IdentifyPending204Response{}, nil
}

// matched reports whether a proposal is filed under any title.
func matched(rec *ent.DownloadRecord) bool {
	return rec.Edges.Movie != nil || rec.Edges.AnchorEpisode != nil ||
		rec.Edges.Album != nil || rec.Edges.Book != nil
}

// identifyAlbum resolves a release group to a library album, adding its
// artist first when the library does not hold it — under the manual policy,
// as an approved album request does, so naming one album never monitors a
// discography.
func (s *Server) identifyAlbum(
	ctx context.Context, mbid string,
) (uint32, IdentifyPendingResponseObject) {
	if al, err := s.store.FindAlbumByMBID(ctx, mbid); err != nil {
		return 0, IdentifyPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}
	} else if al != nil {
		return al.ID, nil
	}
	rg, err := s.metadataMusic.GetReleaseGroup(ctx, mbid)
	if err != nil || rg.ArtistMBID == "" {
		return 0, identifyMusicError(ctx, err, "could not resolve that album")
	}
	artist, err := s.store.FindArtistByMBID(ctx, rg.ArtistMBID)
	if err != nil {
		return 0, IdentifyPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}
	}
	if artist == nil {
		artist, err = s.music.Add(ctx, music.AddParams{
			MBID:    rg.ArtistMBID,
			Monitor: string(entartist.MonitorManual),
		})
		if err != nil {
			return 0, identifyMusicError(ctx, err, "could not add that artist")
		}
	}
	al, err := s.store.FindAlbumByMBID(ctx, mbid)
	if err == nil && al == nil {
		// The artist was held before this release group reached its
		// discography; one refresh is what an album request does too.
		if _, err = s.music.RefreshOne(ctx, artist.ID); err == nil {
			al, err = s.store.FindAlbumByMBID(ctx, mbid)
		}
	}
	if err != nil {
		return 0, identifyMusicError(ctx, err, "could not load that album")
	}
	if al == nil {
		return 0, IdentifyPending422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(fmt.Sprintf(
				"%s has no release group %s", artist.Name, mbid,
			)),
		}
	}
	return al.ID, nil
}

func identifyMusicError(
	ctx context.Context, err error, what string,
) IdentifyPendingResponseObject {
	switch {
	case err == nil, errors.Is(err, metadata.ErrNotFound):
		return IdentifyPending422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(
				what + ": MusicBrainz does not know it",
			),
		}
	case rateLimited(err):
		return IdentifyPending429JSONResponse{
			RateLimitedJSONResponse: errMusicBrainzRateLimited(err),
		}
	default:
		slog.WarnContext(ctx, "identify pending: music lookup failed",
			"error", err)
		return IdentifyPending422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(
				fmt.Sprintf("%s: %v", what, err),
			),
		}
	}
}

// identifyBook resolves a Hardcover id to a library book, adding it with only
// the slot the release fills monitored.
func (s *Server) identifyBook(
	ctx context.Context, hardcoverID uint32, slot string,
) (uint32, IdentifyPendingResponseObject) {
	existing, err := s.store.FindBookByHardcoverID(ctx, hardcoverID)
	if err != nil {
		return 0, IdentifyPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}
	}
	if existing != nil {
		return existing.ID, nil
	}
	added, err := s.books.AddBook(ctx, book.AddBookParams{
		HardcoverID: hardcoverID,
		Monitor:     slot,
	})
	switch {
	case err == nil:
		return added.ID, nil
	case rateLimited(err):
		return 0, IdentifyPending429JSONResponse{
			RateLimitedJSONResponse: errRateLimited(err),
		}
	case providerUnavailable(err):
		return 0, IdentifyPending503JSONResponse{
			ServiceUnavailableJSONResponse: errHardcoverUnavailable(err),
		}
	default:
		return 0, IdentifyPending422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(
				fmt.Sprintf("could not add that book: %v", err),
			),
		}
	}
}

// seriesFiling is how a release is filed within a show: the episode the record
// anchors to, the episodes its torrent covers and what it covers of the show.
type seriesFiling struct {
	anchor   uint32
	episodes []uint32
	scope    downloadrecord.Scope
}

// identifySeries resolves tvdbID to a show — adding it when the library does
// not have it — and returns how the record is filed within it. A non-nil
// response is the caller's return value.
func (s *Server) identifySeries(
	ctx context.Context, rec *ent.DownloadRecord, tvdbID uint32,
) (seriesFiling, IdentifyPendingResponseObject) {
	// FindTVShowByTVDBID reports "not in the library" as a nil row with a nil
	// error, so the row is what decides, not the error.
	existing, err := s.store.FindTVShowByTVDBID(ctx, tvdbID)
	if err != nil {
		return seriesFiling{}, IdentifyPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}
	}
	id := uint32(0)
	if existing != nil {
		id = existing.ID
	} else {
		added, aerr := s.tvshows.Add(ctx, tvdbID, "", "")
		if aerr != nil {
			return seriesFiling{}, IdentifyPending422JSONResponse{
				UnprocessableEntityJSONResponse: errUnprocessable(
					fmt.Sprintf("could not add that series: %v", aerr),
				),
			}
		}
		id = added.ID
	}

	// Load the tree fresh either way: Add returns the row it created without
	// the seasons the episode anchor is resolved against.
	show, err := s.tvshows.Get(ctx, id)
	if err != nil {
		return seriesFiling{}, IdentifyPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}
	}
	parsed := library.Parse(rec.Title)
	ep := download.AdoptionEpisode(rec.Title, show)
	if ep == nil {
		missing := fmt.Sprintf("season %d", parsed.Season)
		switch {
		case parsed.TitledSpecial && parsed.Season == 0:
			missing = "specials"
		case parsed.TitledSpecial:
			// A special goes to season 0 first, then to the season it names.
			missing = "specials and no " + missing
		}
		return seriesFiling{}, IdentifyPending422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(fmt.Sprintf(
				"%s has no %s to file this release against",
				show.Title, missing,
			)),
		}
	}
	return seriesFiling{
		anchor:   ep.ID,
		episodes: download.AdoptionEpisodes(rec.Title, show),
		scope:    download.AdoptionScope(rec.Title, show),
	}, nil
}

func (s *Server) identifyMovie(
	ctx context.Context, tmdbID uint32,
) (uint32, IdentifyPendingResponseObject) {
	// GetByTMDBID reports "not in the library" as a nil row with a nil error,
	// like FindTVShowByTVDBID above — the row decides, not the error.
	existing, err := s.movies.GetByTMDBID(ctx, tmdbID)
	if err != nil {
		return 0, IdentifyPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}
	}
	if existing != nil {
		return existing.ID, nil
	}
	added, _, err := s.movies.Add(ctx, tmdbID, "")
	if err != nil {
		return 0, IdentifyPending422JSONResponse{
			UnprocessableEntityJSONResponse: errUnprocessable(
				fmt.Sprintf("could not add that movie: %v", err),
			),
		}
	}
	return added.ID, nil
}

// PreviewPending answers what importing the proposal's torrent would do. The
// episodes a proposal is filed under say nothing about which file lands where
// or what each would replace, so without this the operator decides blind on
// anything wider than a single file.
func (s *Server) PreviewPending(
	ctx context.Context,
	request PreviewPendingRequestObject,
) (PreviewPendingResponseObject, error) {
	rec, err := s.store.FindPendingDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return PreviewPending404JSONResponse{
				NotFoundJSONResponse: errNotFound("pending record not found"),
			}, nil
		}
		return nil, err
	}
	ep := rec.Edges.AnchorEpisode
	if ep == nil || ep.Edges.Season == nil ||
		ep.Edges.Season.Edges.TvShow == nil {
		return PreviewPending409JSONResponse{
			ConflictJSONResponse: errConflict(
				"only a proposal matched to an episode can be previewed",
			),
		}, nil
	}
	// The anchor carries one season; the pack is matched
	// against the whole tree, exactly as the importer matches it.
	show, err := s.store.FindTVShowByID(ctx, ep.Edges.Season.Edges.TvShow.ID)
	if err != nil {
		return PreviewPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	files, err := s.downloads.ListTorrentFiles(
		ctx, rec.DownloadClientName, rec.TorrentHash,
	)
	if err != nil {
		// The client's error names its URL, and this route is open to
		// request_only users, who are never shown a download client's address.
		// The detail goes to the log for the admin instead.
		slog.WarnContext(ctx, "could not list a pending torrent's files",
			"download_client", rec.DownloadClientName,
			"torrent.hash", rec.TorrentHash, "error", err)
		return PreviewPending422JSONResponse{
			UnprocessableEntityJSONResponse: errConnectionFailed(
				"could not list the torrent's files from its download client",
			),
		}, nil
	}
	// As the importer: by title for a proposal filed for one special only.
	var special *ent.Episode
	if ids := db.RecordEpisodeIDs(rec); len(ids) == 1 {
		special = library.SpecialOf(show, ids[0])
	}
	return PreviewPending200JSONResponse{
		PendingPreviewJSONResponse: PendingPreviewJSONResponse(
			previewPack(files, show, special, rec.Title),
		),
	}, nil
}

// previewPack buckets a torrent's files by what each action would do with
// them: fill an empty episode, beat an episode that already has a file, or
// lose to it. It applies the same extension / size / sample filters the
// importer's own file walk does, and reaches the same per-file verdict through
// qualityctx.Replaces, so the counts cannot promise a file the import then
// skips. Two files landing on one episode count once — the importer imports
// whichever it reaches first.
//
// The one thing it cannot mirror is the probe: the files are still in the
// download client, so upgrades/keeps are decided on filename and size alone
// and the import may land on a slightly different split.
func previewPack(
	files []download.TorrentFile,
	show *ent.TVShow,
	special *ent.Episode,
	releaseTitle string,
) PendingPreview {
	out := PendingPreview{
		Imports:  []PendingPreviewEpisode{},
		Upgrades: []PendingPreviewEpisode{},
		Keeps:    []PendingPreviewEpisode{},
	}
	profile, hasProfile := config.ResolveScoredProfile(
		config.MediaSeries,
		show.QualityProfile,
	)
	seen := map[uint32]bool{}
	for _, f := range files {
		name := path.Base(f.Path)
		if !library.MediaExts[strings.ToLower(filepath.Ext(name))] ||
			f.Size < library.MinEpisodeSize ||
			library.SampleRe.MatchString(name) {
			continue
		}
		season, ep := library.MatchFileEpisode(name, show, special)
		if ep == nil {
			out.Unmatched++
			continue
		}
		if seen[ep.ID] {
			continue
		}
		seen[ep.ID] = true
		item := PendingPreviewEpisode{Season: season, Episode: ep.Number}
		if ep.Title != "" {
			item.Title = &ep.Title
		}
		held := db.PresentFiles(ep.Edges.MediaFiles)
		switch {
		case len(held) == 0:
			out.Imports = append(out.Imports, item)
		case hasProfile && replacesEpisodeFile(
			profile, held[0], name, f.Size, releaseTitle,
		):
			out.Upgrades = append(out.Upgrades, item)
		default:
			// No profile resolves, or the file on disk wins. takesPackFile
			// answers false for both, so neither action touches this episode.
			out.Keeps = append(out.Keeps, item)
		}
	}
	return out
}

// replacesEpisodeFile is takesPackFile's "upgrades" arm minus the probe, which
// the preview cannot have.
func replacesEpisodeFile(
	profile quality.Profile,
	existing *ent.MediaFile,
	name string,
	size int64,
	releaseTitle string,
) bool {
	return qualityctx.Replaces(
		profile,
		qualityctx.ContextFromRow(existing),
		qualityctx.ContextFromPackFile(name, size, nil, releaseTitle),
	)
}

func (s *Server) ImportPending(
	ctx context.Context,
	request ImportPendingRequestObject,
) (ImportPendingResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ImportPending403JSONResponse{ForbiddenJSONResponse: notAdminResp}, nil
	}
	rec, err := s.store.FindPendingDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return ImportPending404JSONResponse{
				NotFoundJSONResponse: errNotFound("pending record not found"),
			}, nil
		}
		return nil, err
	}
	if !matched(rec) {
		return ImportPending409JSONResponse{
			ConflictJSONResponse: errConflict(
				"identify this proposal before importing it",
			),
		}, nil
	}
	// Flip to importing; the import_scan safety-net job re-enqueues it.
	if err := s.store.UpdateDownloadRecordStatus(
		ctx, request.Id, downloadrecord.StatusImporting,
	); err != nil {
		return ImportPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return ImportPending204Response{}, nil
}

func (s *Server) ReplacePending(
	ctx context.Context,
	request ReplacePendingRequestObject,
) (ReplacePendingResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ReplacePending403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	rec, err := s.store.FindPendingDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return ReplacePending404JSONResponse{
				NotFoundJSONResponse: errNotFound("pending record not found"),
			}, nil
		}
		return nil, err
	}
	if !matched(rec) {
		return ReplacePending409JSONResponse{
			ConflictJSONResponse: errConflict(
				"identify this proposal before replacing anything",
			),
		}, nil
	}

	// The importer owns the replacement; nothing is pre-deleted here. A
	// pre-delete would take one file, the record's *anchor*, which on a pack is
	// a handle rather than anything the torrent holds — so Replace could delete
	// a file the release has no copy of, and skip the other N because the
	// record is still replace_mode "none". Worse on every shape, it would run
	// here, before anything is probed: a held import would already have
	// destroyed the only copy on disk, which is exactly the ordering
	// importSingleEpisode/importMovieRecord go out of their way to avoid.
	//
	// "upgrades" rather than "all" because a pack proposal is not a release the
	// operator inspected: it is hundreds of files, and quality.ReplacesFile is
	// what decides, per episode, against that episode's own file. A movie or a
	// single episode has no second opinion to reach, so the importer's
	// `!= none` check reads it as the plain overwrite it is. It can therefore
	// legitimately replace nothing — the preview says so before the click.
	if err := s.store.SetDownloadRecordReplaceMode(
		ctx, request.Id, downloadrecord.ReplaceModeUpgrades,
	); err != nil {
		return ReplacePending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}

	removeOld := request.Body != nil &&
		request.Body.RemoveOldTorrent != nil &&
		*request.Body.RemoveOldTorrent
	if removeOld {
		s.removeOldTorrent(ctx, rec)
	}

	if err := s.store.UpdateDownloadRecordStatus(
		ctx, request.Id, downloadrecord.StatusImporting,
	); err != nil {
		return ReplacePending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	return ReplacePending204Response{}, nil
}

// removeOldTorrent best-effort removes the torrent that produced the existing
// file when it is still tracked and distinct from the proposal.
func (s *Server) removeOldTorrent(ctx context.Context, pending *ent.DownloadRecord) {
	var (
		old *ent.DownloadRecord
		err error
	)
	switch {
	case pending.Edges.Movie != nil:
		old, err = s.store.LatestImportedRecordForMovie(ctx, pending.Edges.Movie.ID)
	case pending.Edges.AnchorEpisode != nil:
		old, err = s.store.LatestImportedRecordForEpisode(
			ctx,
			pending.Edges.AnchorEpisode.ID,
		)
	default:
		return
	}
	if err != nil {
		return // ent.NotFound or transient: nothing to remove
	}
	// Both lookups answer a completed import, so never the proposal itself.
	// The hash check is for a proposal of the very torrent that was imported.
	if old.TorrentHash == "" ||
		old.TorrentHash == pending.TorrentHash ||
		old.DownloadClientName == "" {
		return
	}
	if err := s.downloads.RemoveTorrent(
		ctx, old.DownloadClientName, old.TorrentHash, false,
	); err != nil {
		slog.WarnContext(ctx, "replace pending: remove old torrent failed",
			"hash", old.TorrentHash, "error", err)
	}
}

// ForgetPending deletes a proposal instead of dismissing it, which is what
// puts its torrent back in front of the adoption sweep. Nothing is asked of the
// download client: the torrent keeps seeding, and the next tick re-matches it
// against the library as it stands then.
func (s *Server) ForgetPending(
	ctx context.Context,
	request ForgetPendingRequestObject,
) (ForgetPendingResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ForgetPending403JSONResponse{ForbiddenJSONResponse: notAdminResp}, nil
	}
	deleted, err := s.store.DeletePendingDownloadRecord(ctx, request.Id)
	if err != nil {
		return ForgetPending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	if !deleted {
		return ForgetPending404JSONResponse{
			NotFoundJSONResponse: errNotFound("pending record not found"),
		}, nil
	}
	return ForgetPending204Response{}, nil
}

func (s *Server) IgnorePending(
	ctx context.Context,
	request IgnorePendingRequestObject,
) (IgnorePendingResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return IgnorePending403JSONResponse{ForbiddenJSONResponse: notAdminResp}, nil
	}
	rec, err := s.store.FindPendingDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return IgnorePending404JSONResponse{
				NotFoundJSONResponse: errNotFound("pending record not found"),
			}, nil
		}
		return nil, err
	}
	if err := s.store.UpdateDownloadRecordStatus(
		ctx, request.Id, downloadrecord.StatusDismissed,
	); err != nil {
		return IgnorePending500JSONResponse{
			InternalErrorJSONResponse: errInternal(ctx, err),
		}, nil
	}
	if request.Body != nil &&
		request.Body.RemoveTorrent != nil &&
		*request.Body.RemoveTorrent &&
		rec.TorrentHash != "" && rec.DownloadClientName != "" {
		if err := s.downloads.RemoveTorrent(
			ctx, rec.DownloadClientName, rec.TorrentHash, false,
		); err != nil {
			slog.WarnContext(ctx, "ignore pending: remove torrent failed",
				"hash", rec.TorrentHash, "error", err)
		}
	}
	return IgnorePending204Response{}, nil
}
