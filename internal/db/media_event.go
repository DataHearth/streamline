package db

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/book"
	"github.com/datahearth/streamline/ent/mediaevent"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/ent/predicate"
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

	var preds []predicate.MediaEvent
	if len(f.Types) > 0 {
		preds = append(preds, mediaevent.TypeIn(f.Types...))
	}
	if f.MovieID != nil {
		preds = append(preds, mediaevent.HasMovieWith(movie.ID(*f.MovieID)))
	}
	// A series and a book series list their own rows and their episodes' or
	// volumes', which the root columns carry, so each reads one index range
	// newest first.
	if f.SeriesID != nil {
		preds = append(preds, mediaevent.SeriesRoot(*f.SeriesID))
	}
	if f.BookID != nil {
		preds = append(preds, mediaevent.HasBookWith(book.ID(*f.BookID)))
	}
	if f.BookSeriesID != nil {
		preds = append(preds, mediaevent.BookSeriesRoot(*f.BookSeriesID))
	}
	if f.Since != nil {
		preds = append(preds, mediaevent.CreateTimeGTE(*f.Since))
	}
	if f.Before != nil {
		preds = append(preds, mediaevent.CreateTimeLT(*f.Before))
	}
	if f.Cursor != "" {
		ts, id, err := decodeActivityCursor(f.Cursor)
		if err != nil {
			return nil, fmt.Errorf("recent activity: decode cursor: %w", err)
		}
		preds = append(preds, mediaevent.Or(
			mediaevent.CreateTimeLT(ts),
			mediaevent.And(mediaevent.CreateTimeEQ(ts), mediaevent.IDLT(id)),
		))
	}

	var (
		rows []*ent.MediaEvent
		err  error
	)
	if f.ArtistID != nil {
		rows, err = db.artistActivity(ctx, preds, *f.ArtistID, limit+1)
	} else {
		rows, err = activityRows(db.client.MediaEvent.Query().Where(preds...)).
			Limit(limit + 1).
			All(ctx)
	}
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

// activityRows orders a feed query newest first and loads what its rows
// render with.
func activityRows(q *ent.MediaEventQuery) *ent.MediaEventQuery {
	// An episode row renders as "Show — S01E03", so the season and its show
	// come along with it; without them the feed can only name a number.
	return q.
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
}

// artistWindow is how many of the newest rows an artist's history is first
// looked for in.
var artistWindow = 1000

// artistActivity is the newest n rows of an artist and of its albums, the
// co-credited ones included. An album can be credited to several artists, so
// no root column names the artist; the read takes the cheaper of two paths
// for the artist at hand.
//
// It first walks the newest artistWindow rows: an active artist fills the
// page there, after a few dozen rows. The owner test is the Has*With form on
// purpose: as a correlated EXISTS it keeps SQLite walking create_time, where
// the owner indexes would read every row the artist ever had.
//
// When the window holds fewer than n of them, it reads the artist's rows
// through the (owner, create_time) indexes: ids and times only, sorted, then
// the n rows themselves. A row outside the window is older than every row in
// it, so either path returns the same rows.
func (db *DB) artistActivity(
	ctx context.Context,
	preds []predicate.MediaEvent,
	id uint32,
	n int,
) ([]*ent.MediaEvent, error) {
	query := func(extra ...predicate.MediaEvent) *ent.MediaEventQuery {
		return db.client.MediaEvent.Query().
			Where(append(slices.Clone(preds), extra...)...).
			Order(ent.Desc(mediaevent.FieldCreateTime), ent.Desc(mediaevent.FieldID))
	}
	walk := mediaevent.Or(
		mediaevent.HasArtistWith(artist.ID(id)),
		mediaevent.HasAlbumWith(AlbumOfArtist(id)),
	)

	// The newest artistWindow rows the other filters keep, read as a
	// subquery SQLite streams, so the walk stops at the n-th match. Modify
	// keeps the modifier on the query, which All then applies.
	q := activityRows(db.client.MediaEvent.Query().Where(walk)).Limit(n)
	q.Modify(func(s *entsql.Selector) {
		t := entsql.Table(mediaevent.Table)
		newest := entsql.Select(t.Columns(
			append(slices.Clone(mediaevent.Columns), mediaevent.ForeignKeys...)...,
		)...).From(t)
		for _, p := range preds {
			p(newest)
		}
		newest.OrderBy(
			entsql.Desc(t.C(mediaevent.FieldCreateTime)),
			entsql.Desc(t.C(mediaevent.FieldID)),
		).Limit(artistWindow)
		s.From(newest.As(mediaevent.Table))
	})
	rows, err := q.All(ctx)
	if err != nil || len(rows) >= n {
		return rows, err
	}

	al := entsql.Table(album.Table)
	albums := entsql.Select(al.C(album.FieldID)).From(al)
	AlbumOfArtist(id)(albums)
	ids, err := query(mediaevent.Or(
		mediaevent.ArtistID(id),
		func(s *entsql.Selector) {
			s.Where(entsql.In(s.C(mediaevent.FieldAlbumID), albums))
		},
	)).Limit(n).IDs(ctx)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return activityRows(db.client.MediaEvent.Query().Where(mediaevent.IDIn(ids...))).
		All(ctx)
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
