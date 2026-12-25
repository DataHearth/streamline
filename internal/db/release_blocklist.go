package db

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/predicate"
)

// ReleaseBlocklist is every release blocked for a title, indexed by the item
// it was grabbed for: the movie, the show (an episode or a season pack), the
// album, the artist (a discography pack) and the book. The automatic grab
// paths (missing searches and feed scans) drop a release it blocks before they
// pick one, so a blocked release is not grabbed again for that item. A manual
// grab is the user's own call and never consults it; a manual search marks
// what it blocks.
//
// A nil blocklist blocks nothing.
type ReleaseBlocklist struct {
	items [blockKinds]map[uint32]*releaseSet
}

// BlockKind names the item a release is blocked for.
type BlockKind uint8

const (
	BlockMovie BlockKind = iota
	BlockShow
	BlockAlbum
	BlockArtist
	BlockBook
	blockKinds
)

// releaseSet matches like the search results' previously_grabbed_at: a
// release carrying an info hash is blocked by a record with that hash, or by a
// hashless record of the same title (a record with a different hash under the
// same title is a different upload); a release with no hash is blocked by any
// record of its title. Both compare lowercase. The value is when it was
// blocked, the newest one winning.
type releaseSet struct {
	hash, title, unhashedTitle map[string]time.Time
}

func (r *releaseSet) add(hash, title string, at time.Time) {
	title = strings.ToLower(title)
	keepNewest(r.title, title, at)
	if hash == "" {
		keepNewest(r.unhashedTitle, title, at)
		return
	}
	keepNewest(r.hash, strings.ToLower(hash), at)
}

func keepNewest(m map[string]time.Time, key string, at time.Time) {
	if prev, ok := m[key]; !ok || at.After(prev) {
		m[key] = at
	}
}

func (r *releaseSet) blockedAt(hash, title string) (time.Time, bool) {
	if r == nil {
		return time.Time{}, false
	}
	title = strings.ToLower(title)
	if hash == "" {
		at, ok := r.title[title]
		return at, ok
	}
	if at, ok := r.hash[strings.ToLower(hash)]; ok {
		return at, true
	}
	at, ok := r.unhashedTitle[title]
	return at, ok
}

func (b *ReleaseBlocklist) add(kind BlockKind, id uint32, r *ent.DownloadRecord) {
	if b.items[kind] == nil {
		b.items[kind] = map[uint32]*releaseSet{}
	}
	s, ok := b.items[kind][id]
	if !ok {
		s = &releaseSet{
			hash:          map[string]time.Time{},
			title:         map[string]time.Time{},
			unhashedTitle: map[string]time.Time{},
		}
		b.items[kind][id] = s
	}
	at := r.UpdateTime
	if r.RejectedAt != nil {
		at = *r.RejectedAt
	}
	s.add(r.TorrentHash, r.Title, at)
}

// BlockedAt reports whether, and since when, the release is blocked for the
// item.
func (b *ReleaseBlocklist) BlockedAt(
	kind BlockKind,
	id uint32,
	infoHash, title string,
) (time.Time, bool) {
	if b == nil {
		return time.Time{}, false
	}
	return b.items[kind][id].blockedAt(infoHash, title)
}

func (b *ReleaseBlocklist) blocks(
	kind BlockKind,
	id uint32,
	infoHash, title string,
) bool {
	_, ok := b.BlockedAt(kind, id, infoHash, title)
	return ok
}

// Movie reports whether the release is blocked for the movie.
func (b *ReleaseBlocklist) Movie(id uint32, infoHash, title string) bool {
	return b.blocks(BlockMovie, id, infoHash, title)
}

// Show reports whether the release is blocked for any episode of the show.
// A release names its episodes, so a show-wide match is the same release.
func (b *ReleaseBlocklist) Show(id uint32, infoHash, title string) bool {
	return b.blocks(BlockShow, id, infoHash, title)
}

// Album reports whether the release is blocked for the album, grabbed for
// it alone or as part of a discography pack.
func (b *ReleaseBlocklist) Album(id uint32, infoHash, title string) bool {
	return b.blocks(BlockAlbum, id, infoHash, title)
}

// Book reports whether the release is blocked for the book, either slot.
func (b *ReleaseBlocklist) Book(id uint32, infoHash, title string) bool {
	return b.blocks(BlockBook, id, infoHash, title)
}

// Len is how many items carry a blocked release.
func (b *ReleaseBlocklist) Len() int {
	if b == nil {
		return 0
	}
	n := 0
	for _, m := range b.items {
		n += len(m)
	}
	return n
}

// RejectedReleases loads the blocklist: every rejected record, keyed by the
// items it was grabbed for. Rejected records are
// a handful, so the whole set is read once per pass rather than per item.
func (db *DB) RejectedReleases(ctx context.Context) (*ReleaseBlocklist, error) {
	recs, err := db.client.DownloadRecord.Query().
		// An upload has no release name for an indexer's result to match.
		Where(downloadrecord.Rejected(true), downloadrecord.Uploaded(false)).
		WithMovie().
		WithAnchorEpisode(func(q *ent.EpisodeQuery) {
			q.WithSeason(func(sq *ent.SeasonQuery) { sq.WithTvShow() })
		}).
		WithAlbum().
		WithAlbums().
		WithArtist().
		WithBook().
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list rejected releases: %w", err)
	}
	b := &ReleaseBlocklist{}
	for _, r := range recs {
		if m := r.Edges.Movie; m != nil {
			b.add(BlockMovie, m.ID, r)
		}
		if e := r.Edges.AnchorEpisode; e != nil {
			if se := e.Edges.Season; se != nil && se.Edges.TvShow != nil {
				b.add(BlockShow, se.Edges.TvShow.ID, r)
			}
		}
		if a := r.Edges.Album; a != nil {
			b.add(BlockAlbum, a.ID, r)
		}
		for _, a := range r.Edges.Albums {
			b.add(BlockAlbum, a.ID, r)
		}
		if a := r.Edges.Artist; a != nil {
			b.add(BlockArtist, a.ID, r)
		}
		if bk := r.Edges.Book; bk != nil {
			b.add(BlockBook, bk.ID, r)
		}
	}
	return b, nil
}

// blocked is a blocklist entry: a rejected record that still names its title
// and a release. An upload's rejection only releases its staging folder.
func blocked() predicate.DownloadRecord {
	return downloadrecord.And(
		downloadrecord.Rejected(true),
		downloadrecord.Uploaded(false),
		downloadrecord.Not(ownerless()),
	)
}

// ListBlockedDownloadRecords pages through the blocklist, newest entry first,
// each record with what a history row reads.
func (db *DB) ListBlockedDownloadRecords(
	ctx context.Context,
	limit, offset uint32,
) ([]*ent.DownloadRecord, uint32, error) {
	total, err := db.client.DownloadRecord.Query().Where(blocked()).Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("count blocked releases: %w", err)
	}
	recs, err := withHistoryEdges(db.client.DownloadRecord.Query()).
		Where(blocked()).
		Order(
			ent.Desc(downloadrecord.FieldRejectedAt),
			ent.Desc(downloadrecord.FieldID),
		).
		Limit(int(limit)).
		Offset(int(offset)).
		All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list blocked releases: %w", err)
	}
	return recs, uint32(total), nil // #nosec G115 -- a row count
}

// BlockDownloadRecord blocks the release of a finished download, completed or
// failed, for the title it was for. Nothing else about the record or the title
// changes, its place in the history included. A record that is still in
// flight, already blocked, an upload or left without a title is a not-found.
func (db *DB) BlockDownloadRecord(ctx context.Context, id uint32) error {
	rec, err := db.client.DownloadRecord.Query().
		Where(
			downloadrecord.ID(id),
			downloadrecord.StatusIn(
				downloadrecord.StatusCompleted, downloadrecord.StatusFailed,
			),
			downloadrecord.Rejected(false),
			downloadrecord.Uploaded(false),
			downloadrecord.Not(ownerless()),
		).
		Only(ctx)
	if err != nil {
		return err
	}
	return db.client.DownloadRecord.UpdateOneID(id).
		SetRejected(true).
		SetRejectedAt(time.Now()).
		SetRejectedReason(downloadrecord.RejectedReasonByHand).
		SetUpdateTime(rec.UpdateTime).
		Exec(ctx)
}

// UnblockDownloadRecord takes a release off the blocklist: the automatic
// picks may take it again for the title. The record stays in the history.
func (db *DB) UnblockDownloadRecord(ctx context.Context, id uint32) error {
	rec, err := db.client.DownloadRecord.Query().
		Where(downloadrecord.ID(id), blocked()).
		Only(ctx)
	if err != nil {
		return err
	}
	return db.client.DownloadRecord.UpdateOneID(id).
		SetRejected(false).
		ClearRejectedAt().
		ClearRejectedReason().
		SetUpdateTime(rec.UpdateTime).
		Exec(ctx)
}
