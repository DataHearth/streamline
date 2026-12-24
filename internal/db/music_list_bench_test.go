package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// BenchmarkArtistListPage reads a page of the artist list, step by step, from a
// library of three thousand albums and thirty thousand tracks. Run it with
// go test ./internal/db -run '^$' -bench ArtistListPage.
func BenchmarkArtistListPage(b *testing.B) {
	ctx := context.Background()
	path := filepath.Join(b.TempDir(), "streamline.db")
	seedDiscographies(b, path)
	client, err := Open(ctx, path)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { client.Close() })
	store := New(client)
	now := time.Now()

	for _, limit := range []uint16{20, 100} {
		p := ListArtistsParams{Limit: limit, Now: now}
		rows, _, err := store.ListArtists(ctx, p)
		if err != nil {
			b.Fatal(err)
		}
		ids := make([]uint32, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
		}
		for _, step := range []struct {
			name string
			run  func() error
		}{
			{"list", func() error {
				_, _, err := store.ListArtists(ctx, p)
				return err
			}},
			{"rollups", func() error {
				_, err := store.AlbumRollups(ctx, ids)
				return err
			}},
			{"hydrating", func() error {
				_, err := store.HydratingArtists(ctx, ids, now)
				return err
			}},
		} {
			b.Run(fmt.Sprintf("%s-%d", step.name, limit), func(b *testing.B) {
				for b.Loop() {
					if err := step.run(); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// seedDiscographies writes a migrated database of a hundred artists with
// thirty albums of ten tracks each, half the albums on disk, one in thirty
// shared with the next artist and one in ten still without its credits.
func seedDiscographies(b *testing.B, path string) {
	b.Helper()
	ctx := context.Background()
	client, err := Open(ctx, path)
	if err != nil {
		b.Fatal(err)
	}
	if err := client.Close(); err != nil {
		b.Fatal(err)
	}
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		b.Fatal(err)
	}
	defer raw.Close()
	now := time.Now().UTC()
	for _, s := range []struct {
		query string
		args  []any
	}{
		{`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 100)
INSERT INTO artists (id, create_time, update_time, mbid, name)
SELECT i, ?, ?, 'artist-' || i, 'Artist ' || i FROM n`, []any{now, now}},
		{`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 3000)
INSERT INTO albums (id, create_time, update_time, mbid, title, artist_albums, status,
 genres, aliases, metadata_fetched_at, credits_fetched_at)
SELECT i, ?, ?, 'album-' || i, 'Album ' || i, (i - 1) / 30 + 1,
 CASE WHEN i % 2 THEN 'available' ELSE 'wanted' END,
 '["rock","alternative rock","grunge"]', '["Another title","A third title"]', ?,
 CASE WHEN i % 10 THEN ? END FROM n`, []any{now, now, now, now}},
		{`INSERT INTO artist_co_albums (artist_id, album_id)
SELECT artist_albums % 100 + 1, id FROM albums WHERE id % 30 = 0`, nil},
		{`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 30000)
INSERT INTO tracks (id, create_time, update_time, title, position, album_tracks, duration)
SELECT i, ?, ?, 'Track ' || i, (i - 1) % 10 + 1, (i - 1) / 10 + 1, 200 FROM n`, []any{now, now}},
		{`INSERT INTO media_files (create_time, update_time, path, size, track_media_files)
SELECT ?, ?, '/music/' || id || '.flac', 30000000, id FROM tracks WHERE album_tracks % 2`, []any{now, now}},
		{`ANALYZE`, nil},
	} {
		if _, err := raw.ExecContext(ctx, s.query, s.args...); err != nil {
			b.Fatalf("%v: %s", err, s.query)
		}
	}
}
