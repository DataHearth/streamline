package db

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/book"
	"github.com/datahearth/streamline/ent/bookseries"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/fileremoval"
	"github.com/datahearth/streamline/ent/importscan"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/ent/predicate"
	"github.com/datahearth/streamline/ent/season"
	"github.com/datahearth/streamline/ent/titletorrentremoval"
	"github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/ent/tvshow"
)

// A title deleted with its files leaves two kinds of rows, written in the
// transaction that deletes it: a FileRemoval for each file and a
// TitleTorrentRemoval for each torrent. Either the title is gone and all it
// had on disk is owed a removal, or nothing changed.

// FileIdentity is what tells the file a removal is for from another one that
// has taken its path: size in bytes and modification time in Unix
// nanoseconds. An inode number is no part of it, since network and union
// filesystems hand out others after a remount.
type FileIdentity struct {
	Size  int64
	MTime int64
}

// FileStat reads the identity of a tracked file whose title is being deleted.
// A nil identity with owed true is a path holding no file; owed false is a
// file to leave on disk. An error stops the delete with nothing changed.
type FileStat func(
	root LibraryRoot,
	path string,
) (identity *FileIdentity, owed bool, err error)

// removalChunk bounds the rows one statement carries, under SQLite's limit on
// bound variables.
const removalChunk = 500

// titleFiles matches the files a title delete takes with it.
func titleFiles(kind TitleKind, id uint32) (predicate.MediaFile, error) {
	switch kind {
	case TitleMovie:
		return mediafile.HasMovieWith(movie.ID(id)), nil
	case TitleSeries:
		return mediafile.HasEpisodeWith(
			episode.HasSeasonWith(season.HasTvShowWith(tvshow.ID(id))),
		), nil
	case TitleArtist:
		return mediafile.HasTrackWith(
			track.HasAlbumWith(album.HasArtistWith(artist.ID(id))),
		), nil
	case TitleAlbum:
		return mediafile.HasTrackWith(track.HasAlbumWith(album.ID(id))), nil
	case TitleBook:
		return mediafile.HasBookWith(book.ID(id)), nil
	case TitleBookSeries:
		return mediafile.HasBookWith(
			book.HasSeriesWith(bookseries.ID(id)),
		), nil
	}
	return nil, fmt.Errorf("title files: unknown kind %d", kind)
}

func (k TitleKind) root(bookKind mediafile.BookKind) LibraryRoot {
	switch k {
	case TitleMovie:
		return RootMovies
	case TitleSeries:
		return RootSeries
	case TitleArtist, TitleAlbum:
		return RootMusic
	}
	return BookRoot(string(bookKind))
}

// oweTitle records what a title about to be deleted has on disk: its files,
// as stat identifies them, and its torrents. It runs in the delete's own
// transaction, so the paths are the rows' as they stand when the title goes,
// whatever a rename did since the caller read them. A nil stat is a delete
// that leaves the files, and records nothing.
func oweTitle(
	ctx context.Context,
	c *ent.Client,
	kind TitleKind,
	id uint32,
	stat FileStat,
) error {
	if stat == nil {
		return nil
	}
	ofTitle, err := titleFiles(kind, id)
	if err != nil {
		return err
	}
	files, err := c.MediaFile.Query().
		Where(ofTitle).
		Select(mediafile.FieldPath, mediafile.FieldBookKind).
		All(ctx)
	if err != nil {
		return fmt.Errorf("list title files: %w", err)
	}
	// Two episodes in one file are two rows with one path.
	seen := make(map[string]struct{}, len(files))
	creates := make([]*ent.FileRemovalCreate, 0, len(files))
	paths := make([]string, 0, len(files))
	for _, f := range files {
		if _, ok := seen[f.Path]; ok {
			continue
		}
		seen[f.Path] = struct{}{}
		root := kind.root(f.BookKind)
		identity, owed, err := stat(root, f.Path)
		if err != nil {
			return err
		}
		if !owed {
			continue
		}
		create := c.FileRemoval.Create().
			SetPath(f.Path).
			SetRoot(fileremoval.Root(root))
		if identity != nil {
			create.SetSize(identity.Size).SetMtime(identity.MTime)
		}
		creates = append(creates, create)
		paths = append(paths, f.Path)
	}
	// An earlier title's removal still owed at one of these paths gives way:
	// this delete is for what is there now.
	for chunk := range slices.Chunk(paths, removalChunk) {
		if _, err := c.FileRemoval.Delete().
			Where(fileremoval.PathIn(chunk...)).
			Exec(ctx); err != nil {
			return fmt.Errorf("replace file removals: %w", err)
		}
	}
	for chunk := range slices.Chunk(creates, removalChunk) {
		if err := c.FileRemoval.CreateBulk(chunk...).Exec(ctx); err != nil {
			return fmt.Errorf("record file removals: %w", err)
		}
	}
	return oweTitleTorrents(ctx, c, kind, id)
}

func oweTitleTorrents(
	ctx context.Context,
	c *ent.Client,
	kind TitleKind,
	id uint32,
) error {
	torrents, err := titleTorrents(ctx, c, kind, id)
	if err != nil {
		return err
	}
	for _, t := range torrents {
		owed, err := c.TitleTorrentRemoval.Query().
			Where(
				titletorrentremoval.ClientEQ(t.Client),
				titletorrentremoval.HashEQ(t.Hash),
			).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf("check torrent removal: %w", err)
		}
		if owed {
			continue
		}
		if err := c.TitleTorrentRemoval.Create().
			SetClient(t.Client).
			SetHash(t.Hash).
			Exec(ctx); err != nil {
			return fmt.Errorf("record torrent removal: %w", err)
		}
	}
	return nil
}

// ListFileRemovals returns one keyset page of the files still to be deleted.
func (db *DB) ListFileRemovals(
	ctx context.Context,
	afterID uint32,
	limit int,
) ([]*ent.FileRemoval, error) {
	rows, err := db.client.FileRemoval.Query().
		Where(fileremoval.IDGT(afterID)).
		Order(ent.Asc(fileremoval.FieldID)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list file removals: %w", err)
	}
	return rows, nil
}

func (db *DB) ListFileRemovalPaths(ctx context.Context) ([]string, error) {
	paths, err := db.client.FileRemoval.Query().
		Select(fileremoval.FieldPath).
		Strings(ctx)
	if err != nil {
		return nil, fmt.Errorf("list file removal paths: %w", err)
	}
	return paths, nil
}

func (db *DB) ListFileRemovalsByPathPrefix(
	ctx context.Context,
	prefix string,
) ([]*ent.FileRemoval, error) {
	rows, err := db.client.FileRemoval.Query().
		Where(fileremoval.PathHasPrefix(prefix)).
		Order(ent.Asc(fileremoval.FieldID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list file removals under %s: %w", prefix, err)
	}
	return rows, nil
}

func (db *DB) UpdateFileRemovalPath(
	ctx context.Context,
	id uint32,
	path string,
) error {
	if err := db.client.FileRemoval.UpdateOneID(id).
		SetPath(path).
		Exec(ctx); err != nil {
		return fmt.Errorf("update file removal %d path: %w", id, err)
	}
	return nil
}

func (db *DB) DeleteFileRemovals(ctx context.Context, ids []uint32) error {
	for chunk := range slices.Chunk(ids, removalChunk) {
		if _, err := db.client.FileRemoval.Delete().
			Where(fileremoval.IDIn(chunk...)).
			Exec(ctx); err != nil {
			return fmt.Errorf("delete file removals: %w", err)
		}
	}
	return nil
}

// ListMediaFilePathsFrom returns the tracked paths starting with prefix. It
// compares a range, which the index on path answers; a LIKE would read the
// whole table, once per file a deleted title had.
func (db *DB) ListMediaFilePathsFrom(
	ctx context.Context,
	prefix string,
) ([]string, error) {
	paths, err := db.client.MediaFile.Query().
		Where(
			mediafile.PathGTE(prefix),
			mediafile.PathLT(prefix+"\U0010FFFF"),
		).
		Select(mediafile.FieldPath).
		Strings(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tracked paths from %s: %w", prefix, err)
	}
	return paths, nil
}

// PlacingSince reports whether something may be placing files in the library
// for a title added after since: a download record importing, touched after it,
// or a bulk import committing. Both hold that state from before their first
// file is placed until its row is written, so with neither, and no row on a
// path, nothing is about to claim the file there.
func (db *DB) PlacingSince(ctx context.Context, since time.Time) (bool, error) {
	importing, err := db.client.DownloadRecord.Query().
		Where(
			downloadrecord.StatusEQ(downloadrecord.StatusImporting),
			downloadrecord.UpdateTimeGTE(since),
		).
		Exist(ctx)
	if err != nil {
		return false, fmt.Errorf("check importing records: %w", err)
	}
	if importing {
		return true, nil
	}
	committing, err := db.client.ImportScan.Query().
		Where(importscan.StatusEQ(importscan.StatusCommitting)).
		Exist(ctx)
	if err != nil {
		return false, fmt.Errorf("check committing imports: %w", err)
	}
	return committing, nil
}

// ListTitleTorrentRemovals lists the torrents of deleted titles their clients
// are still to be asked to remove.
func (db *DB) ListTitleTorrentRemovals(
	ctx context.Context,
) ([]*ent.TitleTorrentRemoval, error) {
	rows, err := db.client.TitleTorrentRemoval.Query().
		Order(ent.Asc(titletorrentremoval.FieldID)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list title torrent removals: %w", err)
	}
	return rows, nil
}

func (db *DB) DeleteTitleTorrentRemoval(ctx context.Context, id uint32) error {
	_, err := db.client.TitleTorrentRemoval.Delete().
		Where(titletorrentremoval.ID(id)).
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("delete title torrent removal %d: %w", id, err)
	}
	return nil
}
