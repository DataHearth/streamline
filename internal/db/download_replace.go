package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/book"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/ent/predicate"
	"github.com/datahearth/streamline/ent/titletorrentremoval"
)

var (
	// ErrNotDownloading answers a replacement of a record that left
	// "downloading" since it was read.
	ErrNotDownloading = errors.New("the download is no longer in progress")
	// ErrTitleCovered answers an automatic replacement when another download
	// of the title is in flight.
	ErrTitleCovered = errors.New("another download of the title is in progress")
)

// StalledRecord is the refusal of a download that received nothing for too
// long, or that a person replaced while it still received data (Alive).
type StalledRecord struct {
	ID          uint32
	Reason      string
	IdleSeconds uint32
	Alive       bool
}

// ReplaceDownloadRecord files the release that takes over from a stalled one:
// in one transaction the new record is created, the old one fails with its
// release blocked for the title, and its torrent is owed a removal. The titles
// keep their status, since a download is still in flight for them.
//
// Nothing is written when the old record left "downloading"
// (ErrNotDownloading) or, unless byHand, when another download of the title is
// in flight (ErrTitleCovered).
func (db *DB) ReplaceDownloadRecord(
	ctx context.Context,
	old StalledRecord,
	p CreateDownloadRecordParams,
	byHand bool,
) (*ent.DownloadRecord, error) {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	rec, err := replaceDownloadRecord(ctx, tx.Client(), old, p, byHand)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return rec.Unwrap(), nil
}

func replaceDownloadRecord(
	ctx context.Context,
	c *ent.Client,
	old StalledRecord,
	p CreateDownloadRecordParams,
	byHand bool,
) (*ent.DownloadRecord, error) {
	stalled, err := withOwners(c.DownloadRecord.Query()).
		Where(
			downloadrecord.ID(old.ID),
			downloadrecord.StatusEQ(downloadrecord.StatusDownloading),
		).
		Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrNotDownloading
	}
	if err != nil {
		return nil, fmt.Errorf("read the stalled record: %w", err)
	}
	if !byHand {
		covered, err := otherDownloadInFlight(ctx, c, stalled)
		if err != nil {
			return nil, err
		}
		if covered {
			return nil, ErrTitleCovered
		}
	}
	rec, err := createDownloadRecord(ctx, c, p)
	if err != nil {
		return nil, fmt.Errorf("create the replacement record: %w", err)
	}
	rejected := downloadrecord.RejectedReasonStalled
	if old.Alive {
		rejected = downloadrecord.RejectedReasonByHand
	}
	if err := c.DownloadRecord.UpdateOneID(old.ID).
		SetStatus(downloadrecord.StatusFailed).
		SetFailureReason(old.Reason).
		SetIdleSeconds(old.IdleSeconds).
		SetReplacedBy(rec.Title).
		SetRejected(true).
		SetRejectedAt(time.Now()).
		SetRejectedReason(rejected).
		// Its files go with its torrent, so no later retry may look for them.
		ClearSavePath().
		Exec(ctx); err != nil {
		return nil, fmt.Errorf("refuse the stalled record: %w", err)
	}
	return rec, oweStalledTorrent(
		ctx, c, stalled.DownloadClientName, stalled.TorrentHash, byHand)
}

// RefuseStalledRecord fails a stalled download with its release blocked for
// the title and owes its torrent a removal, in one transaction, and gives the
// title back the status it has without it. For an upgrade that is "available":
// the title holds its file, and nothing is searched in its place.
func (db *DB) RefuseStalledRecord(ctx context.Context, old StalledRecord) error {
	rec, err := db.client.DownloadRecord.Query().
		Where(
			downloadrecord.ID(old.ID),
			downloadrecord.StatusEQ(downloadrecord.StatusDownloading),
		).
		WithMovie().
		WithAnchorEpisode(withEpisodeContext).
		WithAlbum(withAlbumContext).
		Only(ctx)
	if ent.IsNotFound(err) {
		return ErrNotDownloading
	}
	if err != nil {
		return fmt.Errorf("read the stalled record: %w", err)
	}
	err = db.rejectRecordAnd(
		ctx, rec, downloadrecord.RejectedReasonStalled, old.Reason, true,
		func(c *ent.Client) error {
			if err := c.DownloadRecord.UpdateOneID(old.ID).
				SetIdleSeconds(old.IdleSeconds).Exec(ctx); err != nil {
				return err
			}
			return oweStalledTorrent(
				ctx, c, rec.DownloadClientName, rec.TorrentHash, false)
		},
	)
	if ent.IsNotFound(err) {
		return ErrNotDownloading
	}
	return err
}

// OweTorrentRemoval has the removal pass take a torrent no record uses out of
// its client, with its data.
func (db *DB) OweTorrentRemoval(
	ctx context.Context,
	clientName, hash string,
) error {
	return oweStalledTorrent(ctx, db.client, clientName, hash, false)
}

func oweStalledTorrent(
	ctx context.Context,
	c *ent.Client,
	clientName, hash string,
	byHand bool,
) error {
	if hash == "" || clientName == "" {
		return nil
	}
	owed, err := c.TitleTorrentRemoval.Query().
		Where(
			titletorrentremoval.ClientEQ(clientName),
			titletorrentremoval.HashEQ(hash),
		).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("check torrent removal: %w", err)
	}
	if owed {
		return nil
	}
	if err := c.TitleTorrentRemoval.Create().
		SetClient(clientName).
		SetHash(hash).
		SetStalled(true).
		SetByHand(byHand).
		Exec(ctx); err != nil {
		return fmt.Errorf("record torrent removal: %w", err)
	}
	return nil
}

// withOwners loads what a record is for, ids only where that is enough.
func withOwners(q *ent.DownloadRecordQuery) *ent.DownloadRecordQuery {
	return q.
		WithMovie().
		WithAnchorEpisode(withEpisodeContext).
		WithEpisodes(func(q *ent.EpisodeQuery) { q.Select(episode.FieldID) }).
		WithAlbum(withAlbumContext).
		WithBook()
}

// ListStallableRecords returns the records downloading a movie, an episode, a
// season pack, an album or a book slot, oldest first: the downloads another
// release can take over from. A whole-series pack and a discography have no
// like to be replaced with, and an upload has no torrent.
func (db *DB) ListStallableRecords(
	ctx context.Context,
) ([]*ent.DownloadRecord, error) {
	return withOwners(db.client.DownloadRecord.Query()).
		Where(
			downloadrecord.StatusEQ(downloadrecord.StatusDownloading),
			stallable(),
		).
		Order(ent.Asc(downloadrecord.FieldID)).
		All(ctx)
}

// FindStallableRecord is ListStallableRecords for one record.
func (db *DB) FindStallableRecord(
	ctx context.Context,
	id uint32,
) (*ent.DownloadRecord, error) {
	return withOwners(db.client.DownloadRecord.Query()).
		Where(
			downloadrecord.ID(id),
			downloadrecord.StatusEQ(downloadrecord.StatusDownloading),
			stallable(),
		).
		Only(ctx)
}

func stallable() predicate.DownloadRecord {
	return downloadrecord.And(
		downloadrecord.Uploaded(false),
		downloadrecord.TorrentHashNEQ(""),
		downloadrecord.Or(
			downloadrecord.HasMovie(),
			downloadrecord.HasAlbum(),
			downloadrecord.HasBook(),
			downloadrecord.And(
				downloadrecord.HasAnchorEpisode(),
				downloadrecord.ScopeIn(
					downloadrecord.ScopeEpisode, downloadrecord.ScopeSeason,
				),
			),
		),
	)
}

// OtherDownloadInFlight reports whether a download other than rec is in flight
// for anything rec is for. rec's owner edges must be loaded.
func (db *DB) OtherDownloadInFlight(
	ctx context.Context,
	rec *ent.DownloadRecord,
) (bool, error) {
	return otherDownloadInFlight(ctx, db.client, rec)
}

func otherDownloadInFlight(
	ctx context.Context,
	c *ent.Client,
	rec *ent.DownloadRecord,
) (bool, error) {
	var target predicate.DownloadRecord
	switch e := rec.Edges; {
	case e.Movie != nil:
		target = downloadrecord.HasMovieWith(movie.ID(e.Movie.ID))
	case e.AnchorEpisode != nil:
		target = downloadrecord.HasEpisodesWith(
			episode.IDIn(recordEpisodeIDs(rec)...))
	case e.Album != nil:
		target = albumLiveRecords(e.Album.ID)
	case e.Book != nil:
		target = downloadrecord.And(
			downloadrecord.HasBookWith(book.ID(e.Book.ID)),
			downloadrecord.BookKindEQ(rec.BookKind),
		)
	default:
		return false, nil
	}
	live, err := c.DownloadRecord.Query().
		Where(
			downloadrecord.IDNEQ(rec.ID),
			downloadrecord.StatusIn(inFlightRecordStatuses...),
			target,
		).
		Exist(ctx)
	if err != nil {
		return false, fmt.Errorf("check the title's other downloads: %w", err)
	}
	return live, nil
}

func recordEpisodeIDs(rec *ent.DownloadRecord) []uint32 {
	ids := make([]uint32, 0, len(rec.Edges.Episodes)+1)
	for _, e := range rec.Edges.Episodes {
		ids = append(ids, e.ID)
	}
	if a := rec.Edges.AnchorEpisode; a != nil {
		ids = append(ids, a.ID)
	}
	return ids
}

// RecordTitleHoldsFile reports whether everything rec is for already has its
// file on disk, which makes the download an upgrade. rec's owner edges must be
// loaded.
func (db *DB) RecordTitleHoldsFile(
	ctx context.Context,
	rec *ent.DownloadRecord,
) (bool, error) {
	present := mediafile.MissingSinceIsNil()
	var (
		holds bool
		err   error
	)
	switch e := rec.Edges; {
	case e.Movie != nil:
		holds, err = db.client.MediaFile.Query().
			Where(mediafile.HasMovieWith(movie.ID(e.Movie.ID)), present).
			Exist(ctx)
	case e.AnchorEpisode != nil:
		var lacking bool
		lacking, err = db.client.Episode.Query().
			Where(
				episode.IDIn(recordEpisodeIDs(rec)...),
				episode.Not(episode.HasMediaFilesWith(present)),
			).
			Exist(ctx)
		holds = !lacking
	case e.Album != nil:
		holds, err = db.client.Album.Query().
			Where(album.ID(e.Album.ID), completeAlbum()).
			Exist(ctx)
	case e.Book != nil:
		holds, err = db.client.MediaFile.Query().
			Where(
				mediafile.HasBookWith(book.ID(e.Book.ID)),
				mediafile.BookKindEQ(mediafile.BookKind(rec.BookKind)),
				present,
			).
			Exist(ctx)
	}
	if err != nil {
		return false, fmt.Errorf("check what the title holds: %w", err)
	}
	return holds, nil
}

// SetReplaceSearchedAt records that the indexers had no release to replace a
// stalled download with.
func (db *DB) SetReplaceSearchedAt(
	ctx context.Context,
	id uint32,
	at time.Time,
) error {
	return db.client.DownloadRecord.Update().
		Where(
			downloadrecord.ID(id),
			downloadrecord.StatusEQ(downloadrecord.StatusDownloading),
		).
		SetReplaceSearchedAt(at).
		Exec(ctx)
}

// TorrentHashesInUse returns, among hashes, those a record still needs the
// torrent of: one in flight or waiting on a decision, an imported one, whose
// torrent may be seeding, or a failed one whose files a retry would read. A
// refused release needs nothing.
func (db *DB) TorrentHashesInUse(
	ctx context.Context,
	hashes []string,
) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	if len(hashes) == 0 {
		return out, nil
	}
	used, err := db.client.DownloadRecord.Query().
		Where(
			downloadrecord.TorrentHashIn(hashes...),
			downloadrecord.StatusNEQ(downloadrecord.StatusDismissed),
			downloadrecord.Or(
				downloadrecord.Rejected(false),
				// Blocked by hand after its import: the files stay.
				downloadrecord.StatusEQ(downloadrecord.StatusCompleted),
			),
		).
		Unique(true).
		Select(downloadrecord.FieldTorrentHash).
		Strings(ctx)
	if err != nil {
		return nil, fmt.Errorf("list torrent hashes in use: %w", err)
	}
	for _, h := range used {
		out[h] = struct{}{}
	}
	return out, nil
}

// ClientFinishedGrabSince reports whether client finished downloading a grab
// made after at. An adopted torrent, which has no indexer, may have been
// complete long before its record.
func (db *DB) ClientFinishedGrabSince(
	ctx context.Context,
	client string,
	at time.Time,
) (bool, error) {
	done, err := db.client.DownloadRecord.Query().
		Where(
			downloadrecord.DownloadClientName(client),
			downloadrecord.IndexerNameNEQ(""),
			downloadrecord.CreateTimeGT(at),
			downloadrecord.StatusIn(
				downloadrecord.StatusImporting,
				downloadrecord.StatusHeld,
				downloadrecord.StatusCompleted,
			),
		).
		Exist(ctx)
	if err != nil {
		return false, fmt.Errorf("check the client's finished grabs: %w", err)
	}
	return done, nil
}
