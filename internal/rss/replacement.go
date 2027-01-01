package rss

import (
	"context"
	"fmt"
	"slices"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/quality"
	"github.com/datahearth/streamline/internal/quality/qualityctx"
)

// ReplacementReleases returns the releases of the movie rec is for that may
// take over from rec, best first: what the missing search would pick from, and
// for a movie that has a file only what the profile would replace it with: the
// import compares nothing more. The error of a search no indexer answered is
// returned as it is.
func (s *MissingSearcher) ReplacementReleases(
	ctx context.Context,
	rec *ent.DownloadRecord,
) ([]indexer.SearchResult, error) {
	m := rec.Edges.Movie
	if m == nil {
		return nil, fmt.Errorf("download record %d is for no movie", rec.ID)
	}
	blocklist, err := s.db.RejectedReleases(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the blocked releases: %w", err)
	}
	files, err := s.db.ListMediaFilesByMovieID(ctx, m.ID)
	if err != nil {
		return nil, fmt.Errorf("list the files of %q: %w", m.Title, err)
	}
	results, err := s.indexers.SearchMovie(
		ctx, []string{m.Title, m.OriginalTitle}, m.Aliases, m.TmdbID, m.ImdbID,
	)
	if err != nil {
		return nil, fmt.Errorf("indexer search %q: %w", m.Title, err)
	}
	profile := qualityFor(ctx, config.MediaMovie, m.QualityProfile)
	found := rankAccepted(
		profile,
		dropOtherYears(
			dropRejected(ctx, results, blocklist.Movie, m.ID),
			m.Year, m.Title, m.OriginalTitle,
		),
		singleRelease,
	)
	if held := db.PresentFiles(files); len(held) > 0 {
		file := qualityctx.ContextFromRow(held[0])
		found = slices.DeleteFunc(found, func(r indexer.SearchResult) bool {
			return !quality.ReplacesFile(
				profile, file, qualityctx.ContextFromRelease(
					r.Title, r.Size, r.Seeders, r.HasSeeders, singleRelease,
				),
			)
		})
	}
	return found, nil
}

// ReplacementReleases returns the releases that may take over from rec, best
// first: single episodes for an episode, packs of the same season for a season
// pack.
func (s *EpisodeMissingSearcher) ReplacementReleases(
	ctx context.Context,
	rec *ent.DownloadRecord,
) ([]indexer.SearchResult, error) {
	e := rec.Edges.AnchorEpisode
	if e == nil || e.Edges.Season == nil || e.Edges.Season.Edges.TvShow == nil {
		return nil, fmt.Errorf("download record %d is for no episode", rec.ID)
	}
	se := e.Edges.Season
	show := se.Edges.TvShow
	blocklist, err := s.store.RejectedReleases(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the blocked releases: %w", err)
	}
	var (
		titles   = []string{show.Title, show.OriginalTitle}
		results  []indexer.SearchResult
		episodes = singleRelease
	)
	switch rec.Scope {
	case downloadrecord.ScopeSeason:
		counts, err := s.store.SeasonEpisodeCounts(ctx, []uint32{show.ID})
		if err != nil {
			return nil, fmt.Errorf("count the season's episodes: %w", err)
		}
		episodes = max(counts[show.ID][se.Number], singleRelease)
		results, err = s.indexers.SearchSeason(
			ctx, titles, show.Aliases, show.TvdbID, show.ImdbID, se.Number,
		)
		if err != nil {
			return nil, fmt.Errorf("season search %q: %w", show.Title, err)
		}
	case downloadrecord.ScopeEpisode:
		results, _, err = s.indexers.SearchEpisode(
			ctx, titles, show.Aliases, show.TvdbID, show.ImdbID,
			se.Number, e.Number, specialsFor(s.wholeShow(ctx, se, e), e),
		)
		if err != nil {
			return nil, fmt.Errorf("episode search %q: %w", show.Title, err)
		}
	default:
		return nil, fmt.Errorf("download record %d has no like", rec.ID)
	}
	return rankAccepted(
		qualityFor(ctx, config.MediaSeries, show.QualityProfile),
		dropRejected(
			ctx, dropOtherSeries(results, show), blocklist.Show, show.ID),
		episodes,
	), nil
}
