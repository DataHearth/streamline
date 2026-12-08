package db

import (
	"context"
	"fmt"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/book"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/hook"
)

// mediaEventRoots fills a new event's History roots from its owner: the show
// of a series or episode event, the book series of a book series event or of
// a volume's. An event never changes owner and an episode never changes
// season, so a create sets them for good; the one later move, a standalone
// book joining a series, is written by addVolumes.
func mediaEventRoots() ent.Hook {
	return hook.On(func(next ent.Mutator) ent.Mutator {
		return hook.MediaEventFunc(
			func(ctx context.Context, m *ent.MediaEventMutation) (ent.Value, error) {
				if err := fillMediaEventRoots(ctx, m); err != nil {
					return nil, err
				}
				return next.Mutate(ctx, m)
			},
		)
	}, ent.OpCreate)
}

func fillMediaEventRoots(ctx context.Context, m *ent.MediaEventMutation) error {
	c := m.Client()
	if id, ok := m.TvShowID(); ok {
		m.SetSeriesRoot(id)
	}
	if id, ok := m.EpisodeID(); ok {
		show, err := c.Episode.Query().
			Where(episode.ID(id)).
			QuerySeason().
			QueryTvShow().
			OnlyID(ctx)
		if err != nil {
			return fmt.Errorf("media event: show of episode %d: %w", id, err)
		}
		m.SetSeriesRoot(show)
	}
	if id, ok := m.BookSeriesID(); ok {
		m.SetBookSeriesRoot(id)
	}
	if id, ok := m.BookID(); ok {
		series, err := c.Book.Query().
			Where(book.ID(id)).
			QuerySeries().
			OnlyID(ctx)
		switch {
		case ent.IsNotFound(err):
		case err != nil:
			return fmt.Errorf("media event: series of book %d: %w", id, err)
		default:
			m.SetBookSeriesRoot(series)
		}
	}
	return nil
}
