package book

import (
	"context"
	"fmt"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/indexer"
)

// ReplacementReleases returns the releases of the slot rec is for that may
// take over from rec, best first: what the missing search would pick from.
func (s *Service) ReplacementReleases(
	ctx context.Context,
	rec *ent.DownloadRecord,
) ([]indexer.SearchResult, error) {
	if rec.Edges.Book == nil {
		return nil, fmt.Errorf("download record %d is for no book", rec.ID)
	}
	blocklist, err := s.db.RejectedReleases(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the blocked releases: %w", err)
	}
	b, err := s.findBook(ctx, rec.Edges.Book.ID)
	if err != nil {
		return nil, err
	}
	found, err := s.slotReleases(ctx, b, string(rec.BookKind), true)
	if err != nil {
		return nil, err
	}
	found = namingBook(found, b)
	sortReleases(found)
	var out []indexer.SearchResult
	for _, r := range found {
		if !r.Rejected && !blocklist.Book(b.ID, r.InfoHash, r.Title) {
			out = append(out, r.SearchResult)
		}
	}
	return out, nil
}
