package music

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/attribute"

	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/otelx"
)

// ReleaseHit is one MusicBrainz release-group search hit with its local state.
type ReleaseHit struct {
	metadata.ReleaseGroupSearchResult
	AlreadyAdded bool
}

// SearchReleaseGroups searches MusicBrainz release groups by free text, one
// request remembered for ten minutes, and flags the hits whose album the
// library already holds with one query.
func (s *Service) SearchReleaseGroups(
	ctx context.Context,
	query string,
) ([]ReleaseHit, error) {
	ctx, span := tracer.Start(ctx, "music.search_release_groups")
	defer span.End()

	results, err := s.releaseSearches.do(
		strings.ToLower(strings.TrimSpace(query)),
		func() ([]metadata.ReleaseGroupSearchResult, error) {
			return s.metadata.SearchReleaseGroupsFreeText(ctx, query)
		},
	)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	mbids := make([]string, len(results))
	for i, r := range results {
		mbids[i] = r.MBID
	}
	held, err := s.db.AlbumIDsByMBID(ctx, mbids)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	hits := make([]ReleaseHit, len(results))
	for i, r := range results {
		_, in := held[r.MBID]
		hits[i] = ReleaseHit{ReleaseGroupSearchResult: r, AlreadyAdded: in}
	}
	span.SetAttributes(attribute.Int("hits", len(hits)))
	return hits, nil
}

// SearchRecordings searches MusicBrainz recordings by free text, one request
// remembered for ten minutes.
func (s *Service) SearchRecordings(
	ctx context.Context,
	query string,
) ([]metadata.RecordingSearchResult, error) {
	ctx, span := tracer.Start(ctx, "music.search_recordings")
	defer span.End()

	results, err := s.recordingSearches.do(
		strings.ToLower(strings.TrimSpace(query)),
		func() ([]metadata.RecordingSearchResult, error) {
			return s.metadata.SearchRecordings(ctx, query)
		},
	)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	span.SetAttributes(attribute.Int("hits", len(results)))
	return results, nil
}

// ErrGenreSearchOff is a genre search on a server with no
// GenrePopularityProvider.
var ErrGenreSearchOff = errors.New(
	"searching by genre needs metadata.listenbrainz_token",
)

// GenreSearch tells whether AlbumsByGenre can answer.
func (s *Service) GenreSearch() bool { return s.popular != nil }

// AlbumsByGenre lists studio albums and soundtracks out of a random sample of
// what people listen to in the genre, most listeners first, remembered for a
// day.
func (s *Service) AlbumsByGenre(
	ctx context.Context,
	genre string,
) ([]metadata.ReleaseGroupSearchResult, error) {
	if !s.GenreSearch() {
		return nil, ErrGenreSearchOff
	}
	ctx, span := tracer.Start(ctx, "music.albums_by_genre")
	defer span.End()

	genre = strings.TrimSpace(genre)
	albums, err := s.genreAlbums.do(
		strings.ToLower(genre),
		func() ([]metadata.ReleaseGroupSearchResult, error) {
			// Every caller waiting on this genre gets this load's outcome, so
			// the first one leaving must not cancel it.
			ctx, cancel := context.WithTimeout(
				context.WithoutCancel(ctx), genreAlbumsTimeout,
			)
			defer cancel()
			return s.popularAlbums(ctx, genre)
		},
	)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	span.SetAttributes(attribute.Int("hits", len(albums)))
	return albums, nil
}

func (s *Service) popularAlbums(
	ctx context.Context,
	genre string,
) ([]metadata.ReleaseGroupSearchResult, error) {
	// Remembered apart from the albums: ListenBrainz takes a run of calls for a
	// scraper's, so asking again after MusicBrainz failed must not repeat them.
	popular, err := s.genreDraws.do(
		strings.ToLower(genre),
		func() ([]metadata.PopularReleaseGroup, error) {
			return s.popular.PopularReleaseGroups(ctx, genre)
		},
	)
	if err != nil {
		return nil, err
	}
	popular = popular[:min(len(popular), metadata.GenreAlbumsMax)]
	mbids := make([]string, len(popular))
	rank := make(map[string]int, len(popular))
	for i, p := range popular {
		mbids[i], rank[p.MBID] = p.MBID, i
	}
	albums, err := s.metadata.StudioAlbumsOfGenre(ctx, genre, mbids)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(albums, func(a, b metadata.ReleaseGroupSearchResult) int {
		return cmp.Compare(rank[a.MBID], rank[b.MBID])
	})
	return albums, nil
}
