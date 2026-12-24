package db

import (
	"context"
	"fmt"
	"time"

	"go.opentelemetry.io/otel"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/utils/numeric"
)

var tracer = otel.Tracer("github.com/datahearth/streamline/internal/db")

// LibraryFigures is one library in the unit it is counted in: movies,
// episodes, releases or shelf titles. Downloading is everything on its way,
// importing and paused included where the medium has them.
type LibraryFigures struct {
	Total       uint32 `sql:"total"`
	Available   uint32 `sql:"available"`
	Downloading uint32 `sql:"downloading"`
	Wanted      uint32 `sql:"wanted"`
}

// LibrarySummary is what each library holds, still wants and has on its way.
type LibrarySummary struct {
	Movies LibraryFigures

	Shows    uint32
	Episodes LibraryFigures

	Artists  uint32
	Releases LibraryFigures

	// Titles counts the shelf, where a series is one title; Books and
	// BookSeries are the two kinds of it.
	Books      uint32
	BookSeries uint32
	Titles     LibraryFigures
}

// LibrarySummary counts the four libraries by the rules of their list
// endpoints: a figure here is the sum of what the list's rows report.
func (db *DB) LibrarySummary(
	ctx context.Context,
	now time.Time,
) (LibrarySummary, error) {
	ctx, span := tracer.Start(ctx, "db.library_summary")
	defer span.End()

	var out LibrarySummary
	for _, step := range []func(context.Context, *LibrarySummary, time.Time) error{
		db.summarizeMovies,
		db.summarizeSeries,
		db.summarizeMusic,
		db.summarizeBooks,
	} {
		if err := step(ctx, &out, now); err != nil {
			return LibrarySummary{}, otelx.RecordSpanError(span, err)
		}
	}
	return out, nil
}

func (db *DB) summarizeMovies(
	ctx context.Context,
	out *LibrarySummary,
	_ time.Time,
) error {
	var rows []struct {
		Status    movie.Status `json:"status"`
		Monitored bool         `json:"monitored"`
		Count     int          `json:"count"`
	}
	err := db.client.Movie.Query().
		GroupBy(movie.FieldStatus, movie.FieldMonitored).
		Aggregate(ent.Count()).
		Scan(ctx, &rows)
	if err != nil {
		return fmt.Errorf("summarize movies: %w", err)
	}
	for _, r := range rows {
		n := numeric.SaturateU32(r.Count)
		out.Movies.Total += n
		switch r.Status {
		case movie.StatusAvailable:
			out.Movies.Available += n
		case movie.StatusDownloading, movie.StatusImporting:
			out.Movies.Downloading += n
		case movie.StatusWanted:
			// An unmonitored movie keeps the status, but nothing searches
			// for it.
			if r.Monitored {
				out.Movies.Wanted += n
			}
		}
	}
	return nil
}

// summarizeSeries counts episodes with the scope of episodeCounts: a special
// is out of every figure but the in-flight one, an episode counts when it and
// its show are monitored or it holds a file, and one with no air date or a
// future one is unaired, not wanted.
func (db *DB) summarizeSeries(
	ctx context.Context,
	out *LibrarySummary,
	now time.Time,
) error {
	shows, err := db.client.TVShow.Query().Count(ctx)
	if err != nil {
		return fmt.Errorf("summarize series: %w", err)
	}
	out.Shows = numeric.SaturateU32(shows)

	q := &sqlBuilder{}
	q.w(`SELECT
 COALESCE(SUM(regular AND (followed OR has_file)), 0) AS total,
 COALESCE(SUM(regular AND has_file), 0) AS available,
 COALESCE(SUM(status IN (?, ?)), 0) AS downloading,
 COALESCE(SUM(regular AND followed AND aired AND NOT has_file), 0) AS wanted
 FROM (SELECT e.status AS status, s.number > 0 AS regular,
  e.monitored AND t.monitored AS followed,
  e.air_date IS NOT NULL AND e.air_date <= ? AS aired,
  EXISTS (SELECT 1 FROM media_files m WHERE m.episode_media_files = e.id) AS has_file
  FROM episodes e
  JOIN seasons s ON s.id = e.season_episodes
  JOIN tv_shows t ON t.id = s.tv_show_seasons)`,
		string(episode.StatusDownloading), string(episode.StatusImporting), now)
	var rows []LibraryFigures
	if err := db.scanRaw(
		ctx,
		q,
		[]string{"total", "available", "downloading", "wanted"},
		&rows,
	); err != nil {
		return fmt.Errorf("summarize episodes: %w", err)
	}
	if len(rows) > 0 {
		out.Episodes = rows[0]
	}
	return nil
}

// summarizeMusic counts releases that are out and either monitored or on
// disk. It reads the albums rather than each artist's list, so a release
// shared by several library artists counts once. Upcoming is a wanted release
// with a date ahead: one already grabbed is on its way whatever its date says.
func (db *DB) summarizeMusic(
	ctx context.Context,
	out *LibrarySummary,
	now time.Time,
) error {
	artists, err := db.client.Artist.Query().Count(ctx)
	if err != nil {
		return fmt.Errorf("summarize artists: %w", err)
	}
	out.Artists = numeric.SaturateU32(artists)

	var rows []struct {
		Status album.Status `json:"status"`
		Count  int          `json:"count"`
	}
	err = db.client.Album.Query().
		Where(
			album.Or(album.Monitored(true), album.StatusEQ(album.StatusAvailable)),
			album.Or(album.StatusNEQ(album.StatusWanted), releasedAlbum(now)),
		).
		GroupBy(album.FieldStatus).
		Aggregate(ent.Count()).
		Scan(ctx, &rows)
	if err != nil {
		return fmt.Errorf("summarize albums: %w", err)
	}
	for _, r := range rows {
		n := numeric.SaturateU32(r.Count)
		out.Releases.Total += n
		switch r.Status {
		case album.StatusAvailable:
			out.Releases.Available += n
		case album.StatusDownloading, album.StatusPaused:
			out.Releases.Downloading += n
		case album.StatusWanted:
			out.Releases.Wanted += n
		}
	}
	return nil
}

func (db *DB) summarizeBooks(
	ctx context.Context,
	out *LibrarySummary,
	now time.Time,
) error {
	q := &sqlBuilder{}
	q.w("SELECT type, status, COUNT(*) AS n FROM (")
	shelfUnion(q, ShelfParams{}, now, "")
	q.w(") AS shelf GROUP BY type, status")
	var rows []struct {
		Type   string `sql:"type"`
		Status string `sql:"status"`
		N      uint32 `sql:"n"`
	}
	if err := db.scanRaw(
		ctx,
		q,
		[]string{"type", "status", "n"},
		&rows,
	); err != nil {
		return fmt.Errorf("summarize shelf: %w", err)
	}
	for _, r := range rows {
		out.Titles.Total += r.N
		if r.Type == "series" {
			out.BookSeries += r.N
		} else {
			out.Books += r.N
		}
		switch r.Status {
		case "available":
			out.Titles.Available += r.N
		case "downloading":
			out.Titles.Downloading += r.N
		case "wanted":
			out.Titles.Wanted += r.N
		}
	}
	return nil
}
