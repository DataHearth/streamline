package server

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	entartist "github.com/datahearth/streamline/ent/artist"
	entbook "github.com/datahearth/streamline/ent/book"
	"github.com/datahearth/streamline/ent/bookseries"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/request"
)

// artistRequestAdder lets the request service add an artist without knowing
// music.AddParams.
type artistRequestAdder struct {
	svc   *music.Service
	store db.Store
}

func (a artistRequestAdder) AddArtist(
	ctx context.Context,
	mbid, monitor, qualityProfile string,
) error {
	_, err := a.svc.Add(ctx, music.AddParams{
		MBID:           mbid,
		Monitor:        monitor,
		QualityProfile: qualityProfile,
	})
	if errors.Is(err, music.ErrArtistExists) {
		return fmt.Errorf("%w: %w", request.ErrAlreadyInLibrary, err)
	}
	return err
}

func (a artistRequestAdder) MonitorAll(
	ctx context.Context,
	mbid string,
) (bool, error) {
	row, err := a.store.FindArtistByMBID(ctx, mbid)
	if err != nil {
		return false, err
	}
	if row == nil {
		return false, fmt.Errorf("%w: %s", music.ErrArtistNotFound, mbid)
	}
	if row.Monitor == entartist.MonitorAll {
		return false, nil
	}
	return true, a.svc.MonitorArtistAll(ctx, row.ID)
}

// albumRequestMonitor monitors one album of a library artist, or one track of
// it, for the request service, looking for the release group once more after a
// refresh when the artist's stored list lacks it.
type albumRequestMonitor struct {
	svc   *music.Service
	store db.Store
}

func (a albumRequestMonitor) album(
	ctx context.Context,
	artistMBID, albumMBID string,
) (*ent.Album, error) {
	row, err := a.store.FindArtistByMBID(ctx, artistMBID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, fmt.Errorf(
			"%w: artist %s",
			request.ErrAlbumNotFound,
			artistMBID,
		)
	}
	artist, err := a.svc.Get(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	if target := findAlbum(artist, albumMBID); target != nil {
		return target, nil
	}
	artist, err = a.svc.RefreshOne(ctx, row.ID)
	if err != nil {
		return nil, err
	}
	if target := findAlbum(artist, albumMBID); target != nil {
		return target, nil
	}
	return nil, fmt.Errorf("%w: %s", request.ErrAlbumNotFound, albumMBID)
}

func (a albumRequestMonitor) MonitorAlbum(
	ctx context.Context,
	artistMBID, albumMBID string,
) (bool, error) {
	target, err := a.album(ctx, artistMBID, albumMBID)
	if err != nil {
		return false, err
	}
	if target.Status == album.StatusAvailable {
		held, err := a.store.IsAlbumMonitoredByMBID(ctx, albumMBID)
		if err != nil {
			return false, err
		}
		if held {
			return true, nil
		}
	}
	return false, a.svc.SetAlbumMonitored(ctx, target.ID, true)
}

// MonitorTrack fetches the album's tracks now, since a stub has none, and
// monitors the recording's track alone: on an unmonitored album the album is
// monitored with that track only (SetTrackMonitored), and a track already
// monitored on a monitored album is left as it is. A recording the album's
// edition lacks, a bonus track say, moves an album nobody follows yet to the
// edition holding it (FollowEditionHolding).
func (a albumRequestMonitor) MonitorTrack(
	ctx context.Context,
	artistMBID, albumMBID, recordingMBID string,
) (bool, error) {
	target, err := a.album(ctx, artistMBID, albumMBID)
	if err != nil {
		return false, err
	}
	if err := a.svc.HydrateAlbum(ctx, target.ID); err != nil {
		return false, err
	}
	hydrated, i, err := a.findTrack(ctx, target.ID, recordingMBID)
	if err != nil {
		return false, err
	}
	if i < 0 {
		moved, err := a.svc.FollowEditionHolding(ctx, target.ID, recordingMBID)
		if err != nil {
			return false, err
		}
		if moved {
			hydrated, i, err = a.findTrack(ctx, target.ID, recordingMBID)
			if err != nil {
				return false, err
			}
		}
	}
	if i < 0 {
		return false, fmt.Errorf(
			"%w: recording %s on album %s",
			request.ErrTrackNotFound,
			recordingMBID,
			albumMBID,
		)
	}
	t := hydrated.Edges.Tracks[i]
	if !hydrated.Monitored || !t.Monitored {
		if err := a.svc.SetTrackMonitored(ctx, t.ID, true); err != nil {
			return false, err
		}
	}
	return len(db.PresentFiles(t.Edges.MediaFiles)) > 0, nil
}

// findTrack reads the album with its tracks and the index of the recording's
// track, -1 when its edition lacks it.
func (a albumRequestMonitor) findTrack(
	ctx context.Context,
	albumID uint32,
	recordingMBID string,
) (*ent.Album, int, error) {
	hydrated, err := a.store.FindAlbumByID(ctx, albumID)
	if err != nil {
		return nil, -1, err
	}
	return hydrated, slices.IndexFunc(
		hydrated.Edges.Tracks,
		func(t *ent.Track) bool {
			return t.Mbid == recordingMBID
		},
	), nil
}

func findAlbum(a *ent.Artist, mbid string) *ent.Album {
	for _, al := range db.ArtistAlbums(a) {
		if al.Mbid == mbid {
			return al
		}
	}
	return nil
}

// bookRequestAdder adds a requested book or series through the books service
// and answers the request service's in-library questions from the library
// tables.
type bookRequestAdder struct {
	svc    book.Manager
	client *ent.Client
}

func (b bookRequestAdder) AddBook(
	ctx context.Context,
	hardcoverID uint32,
	monitor, qualityProfile string,
) error {
	_, err := b.svc.AddBook(ctx, book.AddBookParams{
		HardcoverID:    hardcoverID,
		Monitor:        monitor,
		QualityProfile: qualityProfile,
	})
	if errors.Is(err, book.ErrBookExists) {
		return fmt.Errorf("%w: %w", request.ErrAlreadyInLibrary, err)
	}
	return err
}

func (b bookRequestAdder) AddSeries(
	ctx context.Context,
	hardcoverID uint32,
	monitor, qualityProfile string,
) error {
	_, err := b.svc.AddSeries(ctx, book.AddSeriesParams{
		HardcoverID:    hardcoverID,
		Monitor:        monitor,
		QualityProfile: qualityProfile,
	})
	if errors.Is(err, book.ErrSeriesExists) {
		return fmt.Errorf("%w: %w", request.ErrAlreadyInLibrary, err)
	}
	return err
}

func (b bookRequestAdder) HasBook(
	ctx context.Context,
	hardcoverID uint32,
) (bool, error) {
	return b.client.Book.Query().
		Where(entbook.HardcoverID(hardcoverID)).Exist(ctx)
}

func (b bookRequestAdder) HasSeries(
	ctx context.Context,
	hardcoverID uint32,
) (bool, error) {
	return b.client.BookSeries.Query().
		Where(bookseries.HardcoverID(hardcoverID)).Exist(ctx)
}
