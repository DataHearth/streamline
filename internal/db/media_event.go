package db

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/book"
	"github.com/datahearth/streamline/ent/bookseries"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/mediaevent"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/ent/predicate"
	"github.com/datahearth/streamline/ent/season"
	"github.com/datahearth/streamline/ent/tvshow"
)

type ActivityFilter struct {
	Types    []mediaevent.Type
	MovieID  *uint32
	SeriesID *uint32
	// ArtistID matches the artist's own rows and every one of its albums'.
	ArtistID *uint32
	BookID   *uint32
	// BookSeriesID matches the series' own rows and its volumes'.
	BookSeriesID *uint32
	Since        *time.Time
	Before       *time.Time
	Limit        int
	Cursor       string
}

type ActivityResult struct {
	Events     []*ent.MediaEvent
	NextCursor string
}

const defaultActivityLimit = 50

func (db *DB) RecentActivity(
	ctx context.Context,
	f ActivityFilter,
) (*ActivityResult, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultActivityLimit
	}

	// An episode row renders as "Show — S01E03", so the season and its show
	// come along with it; without them the feed can only name a number.
	q := db.client.MediaEvent.Query().
		Order(ent.Desc(mediaevent.FieldCreateTime), ent.Desc(mediaevent.FieldID)).
		WithMovie().
		WithTvShow().
		WithEpisode(func(eq *ent.EpisodeQuery) {
			eq.WithSeason(func(sq *ent.SeasonQuery) { sq.WithTvShow() })
		}).
		// An album row renders as "Artist — Album" and a volume as
		// "Series · Vol. n", so their parents come along the same way.
		WithArtist().
		WithAlbum(func(aq *ent.AlbumQuery) { aq.WithArtist() }).
		WithBook(func(bq *ent.BookQuery) { bq.WithSeries() }).
		WithBookSeries()

	if len(f.Types) > 0 {
		q = q.Where(mediaevent.TypeIn(f.Types...))
	}
	if f.MovieID != nil {
		q = q.Where(mediaevent.HasMovieWith(movie.ID(*f.MovieID)))
	}
	// A series, an artist and a book series own rows of their own and rows of
	// their children (episodes, albums, volumes), so both sides are matched.
	// Each side compares the owner column itself, so SQLite can read it
	// through its owner index. Written as Has*With, each side is a correlated
	// EXISTS, and SQLite walks the create_time index from the newest row,
	// testing each one until LIMIT matches: the whole table for a title with
	// few events.
	if f.SeriesID != nil {
		id := *f.SeriesID
		q = q.Where(mediaevent.Or(
			ownedBy(mediaevent.TvShowColumn, id),
			ownedByAny(mediaevent.EpisodeColumn, episode.Table,
				episode.HasSeasonWith(season.HasTvShowWith(tvshow.ID(id)))),
		))
	}
	if f.ArtistID != nil {
		id := *f.ArtistID
		q = q.Where(mediaevent.Or(
			ownedBy(mediaevent.ArtistColumn, id),
			ownedByAny(mediaevent.AlbumColumn, album.Table,
				AlbumOfArtist(id)),
		))
	}
	if f.BookID != nil {
		q = q.Where(mediaevent.HasBookWith(book.ID(*f.BookID)))
	}
	if f.BookSeriesID != nil {
		id := *f.BookSeriesID
		q = q.Where(mediaevent.Or(
			ownedBy(mediaevent.BookSeriesColumn, id),
			ownedByAny(mediaevent.BookColumn, book.Table,
				book.HasSeriesWith(bookseries.ID(id))),
		))
	}
	if f.Since != nil {
		q = q.Where(mediaevent.CreateTimeGTE(*f.Since))
	}
	if f.Before != nil {
		q = q.Where(mediaevent.CreateTimeLT(*f.Before))
	}
	if f.Cursor != "" {
		ts, id, err := decodeActivityCursor(f.Cursor)
		if err != nil {
			return nil, fmt.Errorf("recent activity: decode cursor: %w", err)
		}
		q = q.Where(
			mediaevent.Or(
				mediaevent.CreateTimeLT(ts),
				mediaevent.And(
					mediaevent.CreateTimeEQ(ts),
					mediaevent.IDLT(id),
				),
			),
		)
	}

	rows, err := q.Limit(limit + 1).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("recent activity: query: %w", err)
	}

	res := &ActivityResult{}
	if len(rows) > limit {
		res.Events = rows[:limit]
		last := res.Events[limit-1]
		res.NextCursor = encodeActivityCursor(last.CreateTime, last.ID)
	} else {
		res.Events = rows
	}
	return res, nil
}

// ownedBy matches the events whose owner column names the row id.
func ownedBy(column string, id uint32) predicate.MediaEvent {
	return predicate.MediaEvent(entsql.FieldEQ(column, id))
}

// ownedByAny matches the events whose owner column names a row of table
// that every predicate matches: column IN (SELECT id FROM table WHERE ...).
// The predicates are ent's own, for the table's entity. Has*With renders the
// same match as a correlated EXISTS, which SQLite cannot read through the
// column's index inside an OR (ent/ent#4397).
func ownedByAny[P ~func(*entsql.Selector)](
	column, table string,
	preds ...P,
) predicate.MediaEvent {
	return func(s *entsql.Selector) {
		t := entsql.Table(table)
		rows := entsql.Select(t.C("id")).From(t)
		for _, p := range preds {
			p(rows)
		}
		s.Where(entsql.In(s.C(column), rows))
	}
}

func encodeActivityCursor(t time.Time, id uint32) string {
	raw := fmt.Sprintf("%d|%d", t.UnixNano(), id)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeActivityCursor(s string) (time.Time, uint32, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return time.Time{}, 0, err
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return time.Time{}, 0, errors.New("malformed cursor")
	}
	ns, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return time.Time{}, 0, err
	}
	id, err := strconv.ParseUint(parts[1], 10, 32)
	if err != nil {
		return time.Time{}, 0, err
	}
	return time.Unix(0, ns).UTC(), uint32(id), nil
}
