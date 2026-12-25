package music

import (
	"context"
	"fmt"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/indexer"
)

// ReplacementReleases returns the releases of the album rec is for that may
// take over from rec, best first: what the missing search would pick from.
func (s *Service) ReplacementReleases(
	ctx context.Context,
	rec *ent.DownloadRecord,
) ([]indexer.SearchResult, error) {
	a := rec.Edges.Album
	if a == nil {
		return nil, fmt.Errorf("download record %d is for no album", rec.ID)
	}
	blocklist, err := s.db.RejectedReleases(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the blocked releases: %w", err)
	}
	found, err := s.SearchAlbumReleases(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	var out []indexer.SearchResult
	for _, r := range notRejected(ctx, found, blocklist, a.ID) {
		if !r.Rejected() && !r.Result.NoSeeders() {
			out = append(out, r.Result)
		}
	}
	return out, nil
}
