package restapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/failover"
	"github.com/datahearth/streamline/internal/importer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/albumimport"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/media/music"
)

func (s *Server) GetDownloadQueue(
	ctx context.Context,
	_ GetDownloadQueueRequestObject,
) (GetDownloadQueueResponseObject, error) {
	snap, err := s.downloads.Queue(ctx)
	if err != nil {
		return nil, err
	}
	out := DownloadQueue{
		Items:       make([]QueueEntry, 0, len(snap.Items)),
		RefreshedAt: snap.RefreshedAt,
	}
	for _, it := range snap.Items {
		out.Items = append(out.Items, toQueueEntry(it))
	}
	return GetDownloadQueue200JSONResponse{
		DownloadQueueJSONResponse: DownloadQueueJSONResponse(out),
	}, nil
}

func (s *Server) CancelQueueItem(
	ctx context.Context,
	request CancelQueueItemRequestObject,
) (CancelQueueItemResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return CancelQueueItem403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	blocklist := request.Params.Blocklist != nil && *request.Params.Blocklist
	if err := s.downloads.CancelQueueItem(ctx, request.Id, blocklist); err != nil {
		if ent.IsNotFound(err) {
			return CancelQueueItem404JSONResponse{
				NotFoundJSONResponse: errNotFound(err.Error()),
			}, nil
		}
		if errors.Is(err, download.ErrRecordHeld) {
			return CancelQueueItem409JSONResponse{
				ConflictJSONResponse: errConflict(
					"download is held; resolve it via POST /downloads/{id}/resolve",
				),
			}, nil
		}
		return nil, err
	}
	return CancelQueueItem204Response{}, nil
}

func (s *Server) PauseQueueItem(
	ctx context.Context,
	request PauseQueueItemRequestObject,
) (PauseQueueItemResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return PauseQueueItem403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	if err := s.downloads.PauseQueueItem(ctx, request.Id); err != nil {
		if ent.IsNotFound(err) {
			return PauseQueueItem404JSONResponse{
				NotFoundJSONResponse: errNotFound(err.Error()),
			}, nil
		}
		if errors.Is(err, download.ErrRecordHeld) {
			return PauseQueueItem409JSONResponse{
				ConflictJSONResponse: errConflict(
					"download is held; resolve it via POST /downloads/{id}/resolve",
				),
			}, nil
		}
		return nil, err
	}
	return PauseQueueItem204Response{}, nil
}

// replaceConflicts are the refusals of a replacement that say something about
// the download itself. The SPA words each from its code.
var replaceConflicts = []struct {
	err  error
	code string
}{
	{failover.ErrBusy, "replace_busy"},
	{failover.ErrNotReplaceable, "not_replaceable"},
	{db.ErrNotDownloading, "not_replaceable"},
	{download.ErrStillDownloading, "still_downloading"},
}

// ReplaceQueueItem swaps a download for the best other release of its title.
func (s *Server) ReplaceQueueItem(
	ctx context.Context,
	request ReplaceQueueItemRequestObject,
) (ReplaceQueueItemResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ReplaceQueueItem403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	rec, err := s.replacer.Replace(ctx, request.Id)
	if err == nil {
		return ReplaceQueueItem200JSONResponse{ReplacedDownloadJSONResponse{
			Id: rec.ID, Title: rec.Title,
		}}, nil
	}
	for _, c := range replaceConflicts {
		if errors.Is(err, c.err) {
			return ReplaceQueueItem409JSONResponse{
				ConflictJSONResponse{Message: c.err.Error(), Code: &c.code},
			}, nil
		}
	}
	switch {
	case errors.Is(err, failover.ErrNoOtherRelease):
		code := "no_other_release"
		return ReplaceQueueItem422JSONResponse{
			UnprocessableEntityJSONResponse{Message: err.Error(), Code: &code},
		}, nil
	case errors.Is(err, music.ErrNoQualityProfile),
		errors.Is(err, book.ErrNoQualityProfile):
		return ReplaceQueueItem422JSONResponse{errNoQualityProfile(err.Error())}, nil
	case errors.Is(err, download.ErrNoSpace),
		errors.Is(err, download.ErrClientFull):
		return ReplaceQueueItem422JSONResponse{errGrabRejected(err.Error())}, nil
	}
	return nil, err
}

func (s *Server) ResumeQueueItem(
	ctx context.Context,
	request ResumeQueueItemRequestObject,
) (ResumeQueueItemResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ResumeQueueItem403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	if err := s.downloads.ResumeQueueItem(ctx, request.Id); err != nil {
		if ent.IsNotFound(err) {
			return ResumeQueueItem404JSONResponse{
				NotFoundJSONResponse: errNotFound(err.Error()),
			}, nil
		}
		if errors.Is(err, download.ErrRecordHeld) {
			return ResumeQueueItem409JSONResponse{
				ConflictJSONResponse: errConflict(
					"download is held; resolve it via POST /downloads/{id}/resolve",
				),
			}, nil
		}
		return nil, err
	}
	return ResumeQueueItem204Response{}, nil
}

func (s *Server) ListDownloadHistory(
	ctx context.Context,
	request ListDownloadHistoryRequestObject,
) (ListDownloadHistoryResponseObject, error) {
	limit, ok := limitOr(request.Params.Limit, 0, activityMaxLimit)
	if !ok {
		return ListDownloadHistory400JSONResponse{
			BadRequestJSONResponse: errBadRequest(limitRangeMsg(activityMaxLimit)),
		}, nil
	}
	cursor := ""
	if request.Params.Cursor != nil {
		cursor = *request.Params.Cursor
	}
	res, err := s.store.ListDownloadHistory(ctx, limit, cursor)
	if err != nil {
		if strings.Contains(err.Error(), "decode cursor") {
			return ListDownloadHistory400JSONResponse{
				BadRequestJSONResponse: errBadRequest("invalid cursor"),
			}, nil
		}
		return nil, err
	}
	out := DownloadHistory{
		Items: make([]HistoryEntry, 0, len(res.Records)),
		Total: res.Total,
	}
	for _, r := range res.Records {
		out.Items = append(out.Items, toHistoryEntry(r))
	}
	if res.NextCursor != "" {
		c := res.NextCursor
		out.NextCursor = &c
	}
	return ListDownloadHistory200JSONResponse{
		DownloadHistoryJSONResponse: DownloadHistoryJSONResponse(out),
	}, nil
}

// GetHistoryItem is one history row, for a link to a record the history's
// loaded pages do not reach.
func (s *Server) GetHistoryItem(
	ctx context.Context,
	request GetHistoryItemRequestObject,
) (GetHistoryItemResponseObject, error) {
	rec, err := s.store.FindDownloadHistoryEntry(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return GetHistoryItem404JSONResponse{
				NotFoundJSONResponse: errNotFound("download record not in history"),
			}, nil
		}
		return nil, err
	}
	return GetHistoryItem200JSONResponse(toHistoryEntry(rec)), nil
}

func (s *Server) DeleteHistoryItem(
	ctx context.Context,
	request DeleteHistoryItemRequestObject,
) (DeleteHistoryItemResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return DeleteHistoryItem403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	if err := s.store.DeleteDownloadRecord(ctx, request.Id); err != nil {
		if ent.IsNotFound(err) {
			return DeleteHistoryItem404JSONResponse{
				NotFoundJSONResponse: errNotFound(err.Error()),
			}, nil
		}
		return nil, err
	}
	return DeleteHistoryItem204Response{}, nil
}

// retryable reports whether an import of the failed record could run again. A
// rejected release's files went with its torrent, and a record that failed
// before its download finished never had any.
func retryable(rec *ent.DownloadRecord) bool {
	return rec.Status == downloadrecord.StatusFailed &&
		!rec.Rejected && rec.SavePath != ""
}

// RetryFailedImport hands a terminally-failed record back to the importer.
// Nothing else can: resolve only accepts a held record and the importer's scan
// only picks up records already importing, so without this a record that
// exhausted library.import_max_attempts is unreachable — including after the
// operator fixes whatever caused it.
func (s *Server) RetryFailedImport(
	ctx context.Context,
	request RetryFailedImportRequestObject,
) (RetryFailedImportResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return RetryFailedImport403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	rec, err := s.store.FindDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return RetryFailedImport404JSONResponse{
				NotFoundJSONResponse: errNotFound("download record not found"),
			}, nil
		}
		return nil, err
	}
	if rec.Status != downloadrecord.StatusFailed {
		return RetryFailedImport409JSONResponse{
			ConflictJSONResponse: errConflict("download record has not failed"),
		}, nil
	}
	if rec.Rejected {
		return RetryFailedImport409JSONResponse{
			ConflictJSONResponse: errConflict(
				"this release is blocked; allow it first",
			),
		}, nil
	}
	if !retryable(rec) {
		return RetryFailedImport409JSONResponse{
			ConflictJSONResponse: errConflict(
				"the download's files are gone; search for the title again",
			),
		}, nil
	}
	if err := s.store.RetryFailedDownloadRecord(ctx, rec.ID); err != nil {
		return nil, err
	}
	s.importer.Enqueue(rec.ID)
	slog.InfoContext(ctx, "retrying a failed import",
		"record.id", rec.ID, "save_path", rec.SavePath)
	return RetryFailedImport204Response{}, nil
}

func (s *Server) ClearCompletedHistory(
	ctx context.Context,
	_ ClearCompletedHistoryRequestObject,
) (ClearCompletedHistoryResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ClearCompletedHistory403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	// A record whose torrent still seeds is kept, or the adoption pass files
	// that torrent as an unidentified proposal on its next tick.
	live := s.downloads.SeedingTorrents(ctx)
	if !live.Complete {
		return ClearCompletedHistory503JSONResponse{
			ServiceUnavailableJSONResponse: errServiceUnavailable(
				"a download client could not be listed, so nothing was cleared: " +
					"the records of torrents it still seeds cannot be told apart",
			),
		}, nil
	}
	n, err := s.store.DeleteAllCompletedDownloadRecords(ctx, live.Hashes())
	if err != nil {
		return nil, err
	}
	return ClearCompletedHistory200JSONResponse{
		ClearCompletedResultJSONResponse: ClearCompletedResultJSONResponse(
			ClearCompletedResult{Deleted: n},
		),
	}, nil
}

// ResolveHeldDownload releases a download held by import verification. import
// re-runs the import with verification bypassed and reverify with it on (both
// refused on a hold for the payload's location, which releases itself); regrab
// and delete both remove the torrent with its files, differing only in whether
// the media goes back to wanted for another search.
func (s *Server) ResolveHeldDownload(
	ctx context.Context,
	request ResolveHeldDownloadRequestObject,
) (ResolveHeldDownloadResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return ResolveHeldDownload403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	// The generated wrapper only json-decodes, so an unknown or absent action
	// arrives here as a value no branch below claims — and the tail of this
	// function is the destructive one.
	switch request.Body.Action {
	case ResolveHeldRequestActionImport,
		ResolveHeldRequestActionReverify,
		ResolveHeldRequestActionRegrab,
		ResolveHeldRequestActionDelete:
	default:
		return ResolveHeldDownload400JSONResponse{
			BadRequestJSONResponse: errBadRequest(
				"action must be one of import, reverify, regrab, delete",
			),
		}, nil
	}
	if request.Body.Action == ResolveHeldRequestActionReverify &&
		(request.Body.TrackAssignments != nil ||
			request.Body.ReplaceTracks != nil ||
			request.Body.FolderAssignments != nil) {
		return ResolveHeldDownload400JSONResponse{
			BadRequestJSONResponse: errBadRequest(
				"track_assignments, replace_tracks and folder_assignments go " +
					"with import only",
			),
		}, nil
	}

	rec, err := s.store.FindDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return ResolveHeldDownload404JSONResponse{
				NotFoundJSONResponse: errNotFound("download record not found"),
			}, nil
		}
		return nil, err
	}
	if rec.Status != downloadrecord.StatusHeld {
		return notHeldAnymore(), nil
	}

	// A location hold has no files to import or check: the download monitor
	// releases it on the first tick that finds the payload, and an import
	// started now would spend every attempt on the path that is missing.
	if (request.Body.Action == ResolveHeldRequestActionImport ||
		request.Body.Action == ResolveHeldRequestActionReverify) &&
		download.IsLocationHold(rec) {
		return ResolveHeldDownload409JSONResponse{
			ConflictJSONResponse: errConflict(
				"the download's files were not found; it imports once " +
					"they are at the expected or the client's path",
			),
		}, nil
	}

	if request.Body.Action == ResolveHeldRequestActionReverify {
		err := s.reverifier.Reverify(ctx, rec)
		if errors.Is(err, importer.ErrProbeUnavailable) ||
			errors.Is(err, importer.ErrProbeFailed) ||
			errors.Is(err, importer.ErrPayloadGone) ||
			errors.Is(err, importer.ErrNotHeld) {
			return ResolveHeldDownload409JSONResponse{
				ConflictJSONResponse: errConflict(err.Error()),
			}, nil
		}
		if err != nil {
			return nil, err
		}
		s.downloads.ForgetQueue()
		return ResolveHeldDownload204Response{}, nil
	}

	if request.Body.Action == ResolveHeldRequestActionImport {
		choices, resp, err := s.heldAssignments(ctx, rec.ID, request.Body)
		if resp != nil || err != nil {
			return resp, err
		}
		err = s.store.ReleaseHeldDownloadRecord(ctx, rec.ID, choices)
		if ent.IsNotFound(err) {
			return notHeldAnymore(), nil
		}
		if err != nil {
			return nil, err
		}
		s.importer.Enqueue(rec.ID)
		s.downloads.ForgetQueue()
		return ResolveHeldDownload204Response{}, nil
	}

	// The record is claimed before its files go: the boot pass may have sent
	// it back to the importer since it was read, and its payload must stay
	// for that import.
	requeue := request.Body.Action == ResolveHeldRequestActionRegrab
	reason := "rejected by user"
	if requeue {
		reason = "rejected by user (re-grab)"
	}
	err = s.store.FailHeldDownloadRecord(
		ctx, rec.ID, downloadrecord.RejectedReasonHeld, reason, requeue,
	)
	if ent.IsNotFound(err) {
		return notHeldAnymore(), nil
	}
	if err != nil {
		return nil, err
	}
	if rec.TorrentHash != "" {
		if err := s.downloads.RemoveTorrent(
			ctx, rec.DownloadClientName, rec.TorrentHash, true,
		); err != nil {
			slog.WarnContext(ctx, "resolve held: remove torrent failed",
				"hash", rec.TorrentHash, "error", err)
		}
	}
	s.downloads.ForgetQueue()
	return ResolveHeldDownload204Response{}, nil
}

// notHeldAnymore answers a resolve for a record that is not held, or that
// moved on between its read and its write.
func notHeldAnymore() ResolveHeldDownload409JSONResponse {
	return ResolveHeldDownload409JSONResponse{
		ConflictJSONResponse: errConflict("download record is not held"),
	}
}

// heldAssignments validates a resolve's chosen tracks and folders against the
// record. resp is set when the request cannot proceed.
func (s *Server) heldAssignments(
	ctx context.Context,
	id uint32,
	body *ResolveHeldDownloadJSONRequestBody,
) (choices db.HeldChoices, resp ResolveHeldDownloadResponseObject, _ error) {
	reject := func(err error) (db.HeldChoices, ResolveHeldDownloadResponseObject, error) {
		return db.HeldChoices{}, ResolveHeldDownload409JSONResponse{
			ConflictJSONResponse: errConflict(err.Error()),
		}, nil
	}
	var problem string
	if body.TrackAssignments != nil {
		plan, err := s.trackPlans.AlbumTrackPlan(ctx, id)
		if errors.Is(err, importer.ErrNotSingleAlbum) {
			return reject(err)
		}
		if err != nil {
			return choices, nil, err
		}
		choices.Tracks, problem = checkTrackAssignments(plan, *body.TrackAssignments)
	}
	if body.ReplaceTracks != nil && problem == "" {
		choices.Replace = *body.ReplaceTracks
		assigned := slices.Collect(maps.Values(choices.Tracks))
		for _, id := range choices.Replace {
			if !slices.Contains(assigned, id) {
				problem = fmt.Sprintf(
					"replace_tracks names track %d, which no file is assigned to",
					id,
				)
				break
			}
		}
	}
	if body.FolderAssignments != nil && problem == "" {
		plan, err := s.trackPlans.PackFolderPlan(ctx, id)
		if errors.Is(err, importer.ErrNotPack) {
			return reject(err)
		}
		if err != nil {
			return choices, nil, err
		}
		choices.Folders, problem = checkFolderAssignments(
			plan,
			*body.FolderAssignments,
		)
	}
	if problem != "" {
		return choices, ResolveHeldDownload422JSONResponse{
			UnprocessableEntityJSONResponse: errAssignmentRejected(problem),
		}, nil
	}
	return choices, nil, nil
}

// checkFolderAssignments is checkTrackAssignments for a pack's folders.
func checkFolderAssignments(
	plan importer.FolderPlan,
	chosen []FolderAssignment,
) (map[string]uint32, string) {
	if len(chosen) == 0 {
		return nil, "choose an album for at least one folder"
	}
	folders := make(map[string]struct{}, len(plan.Folders))
	for _, f := range plan.Folders {
		folders[f.Path] = struct{}{}
	}
	albums := make(map[uint32]string, len(plan.Albums))
	for _, a := range plan.Albums {
		albums[a.ID] = a.Title
	}
	out := make(map[string]uint32, len(chosen))
	taken := make(map[uint32]struct{}, len(chosen))
	for _, c := range chosen {
		if _, ok := folders[c.Folder]; !ok {
			return nil, c.Folder + " is not a folder of this download"
		}
		title, ok := albums[c.AlbumId]
		if !ok {
			return nil, c.Folder + " is assigned an album that is not this artist's"
		}
		if _, dup := taken[c.AlbumId]; dup {
			return nil, "two folders are assigned to " + title
		}
		taken[c.AlbumId] = struct{}{}
		out[c.Folder] = c.AlbumId
	}
	return out, ""
}

// checkTrackAssignments turns a held album's chosen tracks into what the import
// reads, or says why it cannot: the paths come from the client, and only the
// record's own files may reach the importer.
func checkTrackAssignments(
	plan importer.TrackPlan,
	chosen []TrackAssignment,
) (map[string]uint32, string) {
	if len(chosen) == 0 {
		return nil, "choose a track for at least one file"
	}
	files := make(map[string]struct{}, len(plan.Files))
	for _, f := range plan.Files {
		files[f.Path] = struct{}{}
	}
	tracks := make(map[uint32]string, len(plan.Album.Edges.Tracks))
	for _, t := range plan.Album.Edges.Tracks {
		tracks[t.ID] = t.Title
	}
	out := make(map[string]uint32, len(chosen))
	taken := make(map[uint32]struct{}, len(chosen))
	for _, c := range chosen {
		if _, ok := files[c.File]; !ok {
			return nil, c.File + " is not a file of this download"
		}
		title, ok := tracks[c.TrackId]
		if !ok {
			return nil, c.File + " is assigned a track that is not on this album"
		}
		if _, dup := taken[c.TrackId]; dup {
			return nil, "two files are assigned to " + title
		}
		taken[c.TrackId] = struct{}{}
		out[c.File] = c.TrackId
	}
	return out, ""
}

// GetHeldDownloadTrackPlan lists a held album's files and tracks.
func (s *Server) GetHeldDownloadTrackPlan(
	ctx context.Context,
	request GetHeldDownloadTrackPlanRequestObject,
) (GetHeldDownloadTrackPlanResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return GetHeldDownloadTrackPlan403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	rec, err := s.store.FindDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return GetHeldDownloadTrackPlan404JSONResponse{
				NotFoundJSONResponse: errNotFound("download record not found"),
			}, nil
		}
		return nil, err
	}
	if rec.Status != downloadrecord.StatusHeld {
		return GetHeldDownloadTrackPlan409JSONResponse{
			ConflictJSONResponse: errConflict("download record is not held"),
		}, nil
	}
	plan, err := s.trackPlans.AlbumTrackPlan(ctx, rec.ID)
	if errors.Is(err, importer.ErrNotSingleAlbum) {
		return GetHeldDownloadTrackPlan409JSONResponse{
			ConflictJSONResponse: errConflict(err.Error()),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	out := GetHeldDownloadTrackPlan200JSONResponse{
		Files:  make([]TrackPlanFile, 0, len(plan.Files)),
		Tracks: make([]TrackPlanTrack, 0, len(plan.Album.Edges.Tracks)),
	}
	if plan.Album.EditionDate != "" {
		out.EditionDate = &plan.Album.EditionDate
	}
	if len(plan.Profile.Tiers) > 0 {
		out.Profile = &TrackPlanProfile{Name: plan.Profile.Name}
		for _, t := range plan.Profile.Tiers {
			out.Profile.Tiers = append(out.Profile.Tiers, MusicTier(t))
		}
	}
	for _, f := range plan.Files {
		out.Files = append(out.Files, trackPlanFile(f))
	}
	for _, t := range plan.Album.Edges.Tracks {
		row := TrackPlanTrack{
			Id: t.ID, Disc: t.Disc, Position: t.Position, Title: t.Title,
			Monitored: !albumimport.Cut(plan.Album, t),
		}
		if held := db.PresentFiles(t.Edges.MediaFiles); len(held) > 0 {
			row.HasFile = true
			row.Quality = optString(library.MusicFileLabel(held[0]))
		}
		out.Tracks = append(out.Tracks, row)
	}
	return out, nil
}

func trackPlanFile(f importer.PlannedFile) TrackPlanFile {
	row := TrackPlanFile{
		File:         f.Path,
		Size:         f.Size,
		Quality:      optString(f.Quality.Label),
		OtherAlbum:   optString(f.OtherAlbum),
		OutOfProfile: f.OutOfProfile,
		Replaces:     f.Replaces,
	}
	if f.Track != nil {
		row.TrackId = &f.Track.ID
		match := TrackPlanFileMatch(f.Match)
		row.Match = &match
	}
	if f.For != nil {
		row.AsideTrackId = &f.For.ID
		aside := TrackPlanFileAside(f.Aside)
		row.Aside = &aside
	}
	return row
}

// GetHeldDownloadFolderPlan lists a held discography pack's folders and albums.
func (s *Server) GetHeldDownloadFolderPlan(
	ctx context.Context,
	request GetHeldDownloadFolderPlanRequestObject,
) (GetHeldDownloadFolderPlanResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return GetHeldDownloadFolderPlan403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	rec, err := s.store.FindDownloadRecordByID(ctx, request.Id)
	if err != nil {
		if ent.IsNotFound(err) {
			return GetHeldDownloadFolderPlan404JSONResponse{
				NotFoundJSONResponse: errNotFound("download record not found"),
			}, nil
		}
		return nil, err
	}
	if rec.Status != downloadrecord.StatusHeld {
		return GetHeldDownloadFolderPlan409JSONResponse{
			ConflictJSONResponse: errConflict("download record is not held"),
		}, nil
	}
	plan, err := s.trackPlans.PackFolderPlan(ctx, rec.ID)
	if errors.Is(err, importer.ErrNotPack) {
		return GetHeldDownloadFolderPlan409JSONResponse{
			ConflictJSONResponse: errConflict(err.Error()),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	out := GetHeldDownloadFolderPlan200JSONResponse{
		Folders: make([]FolderPlanFolder, 0, len(plan.Folders)),
		Albums:  make([]FolderPlanAlbum, 0, len(plan.Albums)),
	}
	for _, f := range plan.Folders {
		row := FolderPlanFolder{Folder: f.Path, Files: f.Files}
		if f.Album != nil {
			row.AlbumId = &f.Album.ID
		}
		if f.For != nil {
			row.AsideAlbumId = &f.For.ID
		}
		out.Folders = append(out.Folders, row)
	}
	for _, a := range plan.Albums {
		row := FolderPlanAlbum{
			Id: a.ID, Title: a.Title, Wanted: plan.Wanted[a.ID],
		}
		if a.ReleaseDate != nil {
			year := a.ReleaseDate.Year()
			row.Year = &year
		}
		out.Albums = append(out.Albums, row)
	}
	return out, nil
}
