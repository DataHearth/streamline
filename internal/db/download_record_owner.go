package db

import (
	"context"
	"fmt"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/book"
	"github.com/datahearth/streamline/ent/bookseries"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/ent/predicate"
	"github.com/datahearth/streamline/ent/season"
	"github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/ent/tvshow"
)

// A download record outlives the title it was for: deleting a movie, an
// episode, an album, an artist, a track or a book sets the record's owner
// edge to null and leaves the row. Its torrent hash is how the adoption pass
// knows a torrent a client still lists (AllDownloadRecordHashes), and a
// completed record is what lets the builtin engine reap and rotate that
// torrent, so a record deleted with its title brought every torrent of it
// back as an unidentified proposal.

// ownerless matches a record filed under no title. The episodes a series
// record links are not its owner; the anchor is.
func ownerless() predicate.DownloadRecord {
	return downloadrecord.And(
		downloadrecord.Not(downloadrecord.HasMovie()),
		downloadrecord.Not(downloadrecord.HasAnchorEpisode()),
		downloadrecord.Not(downloadrecord.HasAlbum()),
		downloadrecord.Not(downloadrecord.HasArtist()),
		downloadrecord.Not(downloadrecord.HasTrack()),
		downloadrecord.Not(downloadrecord.HasBook()),
	)
}

// SettleOwnerlessRecords closes the records a deleted title left in flight
// and returns how many. One still downloading, importing, held or failed has
// nothing left to import into: it becomes dismissed, the status that only
// keeps a hash known. A completed one stays as it is, and a pending proposal
// reads as unidentified again.
//
// A series record whose anchor episode went while it still links others (the
// provider stopped listing the anchor of a pack) is filed under the first of
// those instead: the download is for them too.
//
// Every title delete runs it in its own transaction; the download monitor
// runs it for the deletes that go through a cascade (an unlisted episode, a
// merged album, a removed volume).
func (db *DB) SettleOwnerlessRecords(ctx context.Context) (int, error) {
	return settleOwnerlessRecords(ctx, db.client)
}

func settleOwnerlessRecords(ctx context.Context, c *ent.Client) (int, error) {
	unanchored, err := c.DownloadRecord.Query().
		Where(ownerless(), downloadrecord.HasEpisodes()).
		WithEpisodes(func(q *ent.EpisodeQuery) {
			q.Select(episode.FieldID).Order(ent.Asc(episode.FieldID))
		}).
		All(ctx)
	if err != nil {
		return 0, fmt.Errorf("list unanchored download records: %w", err)
	}
	for _, r := range unanchored {
		if err := c.DownloadRecord.UpdateOne(r).
			SetAnchorEpisodeID(r.Edges.Episodes[0].ID).
			Exec(ctx); err != nil {
			return 0, fmt.Errorf("anchor download record %d: %w", r.ID, err)
		}
	}
	n, err := c.DownloadRecord.Update().
		Where(
			ownerless(),
			downloadrecord.StatusIn(
				downloadrecord.StatusDownloading,
				downloadrecord.StatusImporting,
				downloadrecord.StatusHeld,
				downloadrecord.StatusFailed,
			),
		).
		SetStatus(downloadrecord.StatusDismissed).
		Save(ctx)
	if err != nil {
		return 0, fmt.Errorf("dismiss ownerless download records: %w", err)
	}
	return n, nil
}

// deleteTitle records what the title owes a removal on disk (oweTitle, nothing
// with a nil stat), runs del and settles the records it leaves without a title
// in one transaction, so neither the monitor nor the importer ever reads one
// still in flight.
func (db *DB) deleteTitle(
	ctx context.Context,
	kind TitleKind,
	id uint32,
	stat FileStat,
	del func(c *ent.Client) error,
) error {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return err
	}
	c := tx.Client()
	if err := oweTitle(ctx, c, kind, id, stat); err != nil {
		tx.Rollback()
		return err
	}
	if err := del(c); err != nil {
		tx.Rollback()
		return err
	}
	if _, err := settleOwnerlessRecords(ctx, c); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// TitleKind names what a title delete removes.
type TitleKind uint8

const (
	TitleMovie TitleKind = iota
	TitleSeries
	TitleArtist
	TitleAlbum
	TitleBook
	TitleBookSeries
)

func (k TitleKind) String() string {
	switch k {
	case TitleMovie:
		return "movie"
	case TitleSeries:
		return "series"
	case TitleArtist:
		return "artist"
	case TitleAlbum:
		return "album"
	case TitleBook:
		return "book"
	case TitleBookSeries:
		return "book_series"
	}
	return "unknown"
}

// torrentRef names one torrent in one download client.
type torrentRef struct {
	Client string `json:"download_client_name"`
	Hash   string `json:"torrent_hash"`
}

// titleTorrents lists the torrents streamline holds for a title: one entry per
// client and hash named by a record of it, whatever the record's status but
// pending (a proposal nobody accepted for the title) and dismissed (a torrent
// the operator said to leave alone). It is read before the title is deleted,
// since the records name no title afterwards.
func titleTorrents(
	ctx context.Context,
	c *ent.Client,
	kind TitleKind,
	id uint32,
) ([]torrentRef, error) {
	var owner predicate.DownloadRecord
	switch kind {
	case TitleMovie:
		owner = downloadrecord.HasMovieWith(movie.ID(id))
	case TitleSeries:
		inShow := episode.HasSeasonWith(season.HasTvShowWith(tvshow.ID(id)))
		owner = downloadrecord.Or(
			downloadrecord.HasAnchorEpisodeWith(inShow),
			downloadrecord.HasEpisodesWith(inShow),
		)
	case TitleArtist:
		// Albums the artist owns. DeleteArtist reads this once the shared ones
		// are handed to a co-artist, so their own torrents are not among them.
		owned := album.HasArtistWith(artist.ID(id))
		owner = downloadrecord.Or(
			downloadrecord.HasArtistWith(artist.ID(id)),
			downloadrecord.HasAlbumWith(owned),
			downloadrecord.HasTrackWith(track.HasAlbumWith(owned)),
		)
	case TitleAlbum:
		owner = downloadrecord.Or(
			downloadrecord.HasAlbumWith(album.ID(id)),
			downloadrecord.HasTrackWith(track.HasAlbumWith(album.ID(id))),
		)
	case TitleBook:
		owner = downloadrecord.HasBookWith(book.ID(id))
	case TitleBookSeries:
		owner = downloadrecord.HasBookWith(
			book.HasSeriesWith(bookseries.ID(id)),
		)
	default:
		return nil, fmt.Errorf("title torrents: unknown kind %d", kind)
	}
	var refs []torrentRef
	err := c.DownloadRecord.Query().
		Where(
			owner,
			downloadrecord.TorrentHashNEQ(""),
			downloadrecord.DownloadClientNameNEQ(""),
			downloadrecord.StatusNotIn(
				downloadrecord.StatusPending,
				downloadrecord.StatusDismissed,
			),
		).
		Unique(true).
		Select(
			downloadrecord.FieldDownloadClientName,
			downloadrecord.FieldTorrentHash,
		).
		Scan(ctx, &refs)
	if err != nil {
		return nil, fmt.Errorf("list title torrents: %w", err)
	}
	return refs, nil
}

// OwnedTorrentHashes returns, among hashes, those a record filed under a title
// names: a torrent some title in the library still came from, or is still
// being downloaded for.
func (db *DB) OwnedTorrentHashes(
	ctx context.Context,
	hashes []string,
) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	if len(hashes) == 0 {
		return out, nil
	}
	owned, err := db.client.DownloadRecord.Query().
		Where(
			downloadrecord.TorrentHashIn(hashes...),
			downloadrecord.Not(ownerless()),
		).
		Unique(true).
		Select(downloadrecord.FieldTorrentHash).
		Strings(ctx)
	if err != nil {
		return nil, fmt.Errorf("list owned torrent hashes: %w", err)
	}
	for _, h := range owned {
		out[h] = struct{}{}
	}
	return out, nil
}

// DeleteDismissedDownloadRecords deletes the dismissed records whose torrent
// is not in keepHashes and returns how many. A dismissed record exists to keep
// a torrent a client lists out of the adoption pass, so once no client lists
// the torrent the row says nothing.
func (db *DB) DeleteDismissedDownloadRecords(
	ctx context.Context,
	keepHashes []string,
) (int, error) {
	return db.client.DownloadRecord.Delete().Where(sparingHashes(keepHashes,
		downloadrecord.StatusEQ(downloadrecord.StatusDismissed),
	)...).Exec(ctx)
}
