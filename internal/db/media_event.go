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
		rows, err = db.artistActivity(
			ctx, preds, len(f.Types) > 0, *f.ArtistID, limit+1,
		)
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
var artistWindow = 600

// artistIndexCap is the most rows an artist may have for its history to be
// read through the owner indexes.
var artistIndexCap = 1000

// artistActivity is the newest n rows of an artist and of its albums, the
// co-credited ones included. An album can be credited to several artists, so
// no root column names the artist, and the read picks between two plans.
//
// The walk (artistWalk) goes down create_time, newest first, until the n-th
// match. Its cost follows how far back that match is: a few dozen rows for an
// active artist, the whole table for one with few rows. The index read
// (artistIndexIDs) takes the artist's rows from the (owner, create_time)
// indexes; its cost follows how many rows the artist has.
//
// So the newest artistWindow rows are walked first, which answers an active
// artist. Otherwise the index read answers an artist with at most
// artistIndexCap rows, and the walk goes on for one with more. A type filter
// is not in the owner indexes, so with one the walk alone is used.
func (db *DB) artistActivity(
	ctx context.Context,
	preds []predicate.MediaEvent,
	typed bool,
	id uint32,
	n int,
) ([]*ent.MediaEvent, error) {
	walk := artistWalk(id)
	walkAll := func() ([]*ent.MediaEvent, error) {
		return activityRows(
			db.client.MediaEvent.Query().Where(append(slices.Clone(preds), walk)...),
		).Limit(n).All(ctx)
	}
	if typed {
		return walkAll()
	}
	if artistWindow > 0 {
		rows, err := db.artistWindowRows(ctx, preds, walk, n)
		if err != nil || len(rows) >= n {
			return rows, err
		}
	}

	ids, over, err := db.artistIndexIDs(ctx, preds, id, n)
	if err != nil {
		return nil, err
	}
	if over {
		return walkAll()
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return activityRows(db.client.MediaEvent.Query().Where(mediaevent.IDIn(ids...))).
		All(ctx)
}

// artistIndexIDs reads the ids and times of the artist's rows the other
// filters keep from the (owner, create_time) indexes, at most
// artistIndexCap+1 of them, and returns the newest n ids, or over when the
// artist has more than artistIndexCap. A row has one owner, so the artist's
// rows and its albums' are a UNION ALL.
func (db *DB) artistIndexIDs(
	ctx context.Context,
	preds []predicate.MediaEvent,
	id uint32,
	n int,
) ([]uint32, bool, error) {
	t := entsql.Table(mediaevent.Table)
	side := func(owner predicate.MediaEvent) *entsql.Selector {
		b := entsql.Select(t.C(mediaevent.FieldID), t.C(mediaevent.FieldCreateTime)).
			From(t)
		for _, p := range preds {
			p(b)
		}
		owner(b)
		return b
	}
	var rows []struct {
		ID    uint32 `json:"id"`
		Total int    `json:"total"`
	}
	err := db.client.MediaEvent.Query().
		Modify(func(s *entsql.Selector) {
			owned := entsql.Select(mediaevent.FieldID, mediaevent.FieldCreateTime).
				From(side(mediaevent.ArtistID(id)).
					UnionAll(side(albumEventsOfArtist(id))).
					As("owned")).
				Limit(artistIndexCap + 1)
			s.From(owned.As(mediaevent.Table)).
				Select(s.C(mediaevent.FieldID)).
				AppendSelectExprAs(entsql.Raw("COUNT(*) OVER ()"), "total").
				OrderBy(
					entsql.Desc(s.C(mediaevent.FieldCreateTime)),
					entsql.Desc(s.C(mediaevent.FieldID)),
				).
				Limit(n)
		}).
		Scan(ctx, &rows)
	if err != nil {
		return nil, false, err
	}
	if len(rows) > 0 && rows[0].Total > artistIndexCap {
		return nil, true, nil
	}
	ids := make([]uint32, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids, false, nil
}

// artistWindowRows walks the newest artistWindow rows the other filters
// keep, as a subquery SQLite streams, so the walk stops at the n-th match.
// Modify keeps the modifier on the query, which All then applies.
func (db *DB) artistWindowRows(
	ctx context.Context,
	preds []predicate.MediaEvent,
	walk predicate.MediaEvent,
	n int,
) ([]*ent.MediaEvent, error) {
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
	return q.All(ctx)
}

// artistWalk matches the rows of the artist and of its albums with no owner
// index: the unary + keeps SQLite on create_time, newest first, so a read with
// a LIMIT stops at its last match, and each row costs two comparisons, the
// album list being read once.
func artistWalk(id uint32) predicate.MediaEvent {
	return func(s *entsql.Selector) {
		s.Where(entsql.Or(
			entsql.P(func(b *entsql.Builder) {
				b.WriteString("+").Ident(s.C(mediaevent.FieldArtistID)).
					WriteOp(entsql.OpEQ).Arg(id)
			}),
			entsql.P(func(b *entsql.Builder) {
				b.WriteString("+").Ident(s.C(mediaevent.FieldAlbumID)).
					WriteString(" IN ").Wrap(func(b *entsql.Builder) {
					b.Join(albumsOfArtist(id))
				})
			}),
		))
	}
}

// albumsOfArtist selects the ids of the albums the artist owns or is
// co-credited on, through the owner index of each side.
func albumsOfArtist(id uint32) *entsql.Selector {
	al := entsql.Table(album.Table)
	co := entsql.Table(album.CoArtistsTable)
	return entsql.Select(al.C(album.FieldID)).
		From(al).
		Where(entsql.EQ(al.C(album.ArtistColumn), id)).
		Union(entsql.Select(co.C(album.CoArtistsPrimaryKey[1])).
			From(co).
			Where(entsql.EQ(co.C(album.CoArtistsPrimaryKey[0]), id)))
}

// albumEventsOfArtist matches the rows of the albums the artist owns or is
// co-credited on, as album_events IN (owned UNION co-credited): read through
// the owner indexes on both sides, where AlbumOfArtist's EXISTS scans every
// album.
func albumEventsOfArtist(id uint32) predicate.MediaEvent {
	return func(s *entsql.Selector) {
		s.Where(entsql.In(s.C(mediaevent.FieldAlbumID), albumsOfArtist(id)))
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
