package restapi

import (
	"context"
	"log/slog"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/indexer"
)

func (s *Server) ListBlockedReleases(
	ctx context.Context,
	req ListBlockedReleasesRequestObject,
) (ListBlockedReleasesResponseObject, error) {
	page, ok := positiveOr(req.Params.Page, uint16(1))
	if !ok {
		return ListBlockedReleases400JSONResponse{
			BadRequestJSONResponse: errBadRequest(msgZeroPage),
		}, nil
	}
	limit, ok := limitOr(req.Params.Limit, 50, pendingMaxLimit)
	if !ok {
		return ListBlockedReleases400JSONResponse{
			BadRequestJSONResponse: errBadRequest(limitRangeMsg(pendingMaxLimit)),
		}, nil
	}
	records, total, err := s.store.ListBlockedDownloadRecords(
		ctx, limit, uint32(page-1)*limit,
	)
	if err != nil {
		return nil, err
	}
	out := BlockedReleaseList{
		Items: make([]HistoryEntry, 0, len(records)), Total: total,
	}
	for _, r := range records {
		out.Items = append(out.Items, toHistoryEntry(r))
	}
	return ListBlockedReleases200JSONResponse{
		BlockedReleaseListJSONResponse: BlockedReleaseListJSONResponse(out),
	}, nil
}

func (s *Server) BlockHistoryRelease(
	ctx context.Context,
	req BlockHistoryReleaseRequestObject,
) (BlockHistoryReleaseResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return BlockHistoryRelease403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	rec, err := s.store.FindDownloadRecordByID(ctx, req.Id)
	if ent.IsNotFound(err) {
		return BlockHistoryRelease404JSONResponse{
			NotFoundJSONResponse: errNotFound("download record not found"),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	err = s.store.BlockDownloadRecord(ctx, req.Id)
	if ent.IsNotFound(err) {
		return BlockHistoryRelease409JSONResponse{
			ConflictJSONResponse: errConflict(
				"this release cannot be blocked, or already is",
			),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "release blocked by hand",
		"record.id", rec.ID, "release", rec.Title)
	return BlockHistoryRelease204Response{}, nil
}

func (s *Server) UnblockRelease(
	ctx context.Context,
	req UnblockReleaseRequestObject,
) (UnblockReleaseResponseObject, error) {
	if err := requireAdmin(ctx); err != nil {
		return UnblockRelease403JSONResponse{
			ForbiddenJSONResponse: notAdminResp,
		}, nil
	}
	err := s.store.UnblockDownloadRecord(ctx, req.Id)
	if ent.IsNotFound(err) {
		return UnblockRelease404JSONResponse{
			NotFoundJSONResponse: errNotFound("no such blocked release"),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	slog.InfoContext(ctx, "release allowed again", "record.id", req.Id)
	return UnblockRelease204Response{}, nil
}

// markBlocked stamps the results blocked for the item the search was run for;
// result(i) is the release behind items[i]. A blocklist that cannot be read
// leaves them unmarked: a search missing its marks beats one that fails.
func (s *Server) markBlocked(
	ctx context.Context,
	kind db.BlockKind,
	id uint32,
	items []SearchResult,
	result func(i int) indexer.SearchResult,
) {
	if len(items) == 0 {
		return
	}
	list, err := s.store.RejectedReleases(ctx)
	if err != nil {
		slog.WarnContext(ctx, "blocklist unavailable, results unmarked",
			"error", err)
		return
	}
	for i := range items {
		r := result(i)
		if at, ok := list.BlockedAt(kind, id, r.InfoHash, r.Title); ok {
			items[i].BlockedAt = &at
		}
	}
}
