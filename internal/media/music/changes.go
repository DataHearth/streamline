package music

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/metadatachange"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/mediaserver"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/otelx"
)

var albumKinds = []metadatachange.Kind{
	metadatachange.KindEditionRemoved,
	metadatachange.KindEditionMerged,
	metadatachange.KindEditionPreferred,
	metadatachange.KindTracksUnlisted,
	metadatachange.KindAlbumRemoved,
	metadatachange.KindAlbumMerged,
}

func albumOwner(
	id uint32,
) db.ChangeOwner {
	return db.ChangeOwner{Type: db.ChangeOwnerAlbum, ID: id}
}

func artistOwner(
	id uint32,
) db.ChangeOwner {
	return db.ChangeOwner{Type: db.ChangeOwnerArtist, ID: id}
}

func countFiles(a *ent.Album) int {
	n := 0
	for _, t := range a.Edges.Tracks {
		n += len(db.PresentFiles(t.Edges.MediaFiles))
	}
	return n
}

// keptDetails is what a refresh writes over an album it must leave as it is:
// the album's own facts, its genres kept, and no tracks, which leaves the
// stored ones alone. What names the followed release comes from editions, the
// group as just fetched, when it still lists it. Writing it stamps the album
// fetched, so the backfill does not ask for it again in the same run.
func keptDetails(
	a *ent.Album,
	editions []metadata.ReleaseEdition,
) *metadata.ReleaseGroupDetails {
	d := storedDetails(a)
	if slices.ContainsFunc(editions, func(e metadata.ReleaseEdition) bool {
		return e.MBID == a.ReleaseMbid
	}) {
		d.Editions = editions
	}
	if a.Genres != nil {
		d.Genres = a.Genres
	}
	return d
}

func editionSummary(e metadata.ReleaseEdition) map[string]any {
	return map[string]any{
		"mbid":    e.MBID,
		"title":   e.Title,
		"country": e.Country,
		"date":    e.Date,
		"formats": e.Formats,
		"tracks":  e.Tracks,
	}
}

func storedEdition(a *ent.Album) map[string]any {
	out := map[string]any{
		"mbid":    cmpOr(a.EditionMbid, a.ReleaseMbid),
		"title":   a.Title,
		"country": cmpOr(a.EditionCountry, a.Country),
		"date":    a.EditionDate,
		"tracks":  len(a.Edges.Tracks),
	}
	if a.EditionFormats != nil {
		out["formats"] = splitList(*a.EditionFormats)
	}
	return out
}

func findEdition(editions []metadata.ReleaseEdition, mbid string) map[string]any {
	i := slices.IndexFunc(
		editions,
		func(e metadata.ReleaseEdition) bool { return e.MBID == mbid },
	)
	if i < 0 {
		return map[string]any{"mbid": mbid}
	}
	return editionSummary(editions[i])
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// reportAlbumMerged records that MusicBrainz files the album under another
// release group, naming the library's own album for it when there is one.
func (s *Service) reportAlbumMerged(
	ctx context.Context,
	a *ent.Album,
	mbid, title string,
) error {
	owner := albumOwner(a.ID)
	target := map[string]any{"mbid": mbid, "title": title}
	other, err := s.db.FindAlbumByMBID(ctx, mbid)
	if err != nil {
		return err
	}
	if other != nil {
		target["id"] = other.ID
	}
	if err := s.db.ClearChange(
		ctx,
		owner,
		metadatachange.KindAlbumRemoved,
	); err != nil {
		return err
	}
	return s.db.ReportChange(
		ctx,
		owner,
		metadatachange.KindAlbumMerged,
		mbid,
		map[string]any{"files": countFiles(a), "target": target},
	)
}

// followMergedAlbum moves an album holding no files to the release group
// MusicBrainz files it under. The library's unused stub for that group gives
// way to it; when the library already uses that group's album, this one is
// the duplicate and is removed with its pending changes, which reports gone.
// An album with a download under way is left as it is.
func (s *Service) followMergedAlbum(
	ctx context.Context,
	a *ent.Album,
	mbid string,
) (gone bool, _ error) {
	if a.Status == album.StatusDownloading || a.Status == album.StatusPaused {
		return false, nil
	}
	dropped, err := s.db.RepointAlbum(ctx, a.ID, mbid)
	switch {
	case errors.Is(err, db.ErrAlbumInUse):
		if err := s.db.DeleteAlbum(ctx, a.ID, nil); err != nil {
			return false, err
		}
		slog.InfoContext(ctx, "removed an album MusicBrainz merged into one in use",
			"album.id", a.ID, "album.title", a.Title, "target.mbid", mbid)
		return true, s.posters.Remove(coverKind, a.ID)
	case err != nil:
		return false, err
	}
	a.Mbid = mbid
	if dropped != 0 {
		return false, s.posters.Remove(coverKind, dropped)
	}
	return false, nil
}

// followMovedAlbum is followMergedAlbum for an album holding no files whose
// release group answers not found: the release it follows names the group it
// sits in now. A release that is gone too, or still names this group, leaves
// the album as it is.
func (s *Service) followMovedAlbum(
	ctx context.Context,
	a *ent.Album,
) (gone bool, _ error) {
	release := cmpOr(a.EditionMbid, a.ReleaseMbid)
	if release == "" {
		return false, nil
	}
	mbid, _, err := s.metadata.ReleaseGroupOf(ctx, release)
	switch {
	case errors.Is(err, metadata.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	case mbid == "" || mbid == a.Mbid:
		return false, nil
	}
	return s.followMergedAlbum(ctx, a, mbid)
}

// reportAlbumGone records an album holding files whose release group
// MusicBrainz no longer answers for. A group can go without a merge: its
// releases are moved to another group and the emptied one is removed, so the
// release the album follows says where the album went. Only when that
// release is gone too, or names no other group, is the album removed.
func (s *Service) reportAlbumGone(ctx context.Context, a *ent.Album) error {
	if followed := cmpOr(a.EditionMbid, a.ReleaseMbid); followed != "" {
		mbid, title, err := s.metadata.ReleaseGroupOf(ctx, followed)
		switch {
		case errors.Is(err, metadata.ErrNotFound):
		case err != nil:
			return err
		case mbid != "" && mbid != a.Mbid:
			return s.reportAlbumMerged(ctx, a, mbid, title)
		}
	}
	owner := albumOwner(a.ID)
	if err := s.db.ClearChange(
		ctx,
		owner,
		metadatachange.KindAlbumMerged,
	); err != nil {
		return err
	}
	return s.db.ReportChange(
		ctx,
		owner,
		metadatachange.KindAlbumRemoved,
		"",
		map[string]any{"files": countFiles(a)},
	)
}

// reviewAlbum checks a refreshed album that holds files against what it
// follows, records what an admin has to decide, and reports whether the
// fetched release data can be written over it.
func (s *Service) reviewAlbum(
	ctx context.Context,
	a *ent.Album,
	d *metadata.ReleaseGroupDetails,
) (bool, error) {
	if d.MBID != "" && d.MBID != a.Mbid {
		return false, s.reportAlbumMerged(ctx, a, d.MBID, d.Title)
	}
	owner := albumOwner(a.ID)
	files := countFiles(a)
	if err := s.db.ClearChange(
		ctx,
		owner,
		metadatachange.KindAlbumMerged,
		metadatachange.KindAlbumRemoved,
	); err != nil {
		return false, err
	}

	followed := cmpOr(a.EditionMbid, a.ReleaseMbid)
	if followed != "" && !d.EditionListed {
		to, err := s.metadata.ResolveRelease(ctx, followed)
		switch {
		case errors.Is(err, metadata.ErrNotFound) || (err == nil && to == followed):
			return false, s.db.ReportChange(
				ctx,
				owner,
				metadatachange.KindEditionRemoved,
				followed,
				map[string]any{"files": files, "current": storedEdition(a)},
			)
		case err != nil:
			return false, err
		default:
			return false, s.db.ReportChange(
				ctx,
				owner,
				metadatachange.KindEditionMerged,
				to,
				map[string]any{
					"files":    files,
					"current":  storedEdition(a),
					"upstream": findEdition(d.Editions, to),
				},
			)
		}
	}
	if err := s.db.ClearChange(
		ctx,
		owner,
		metadatachange.KindEditionRemoved,
		metadatachange.KindEditionMerged,
	); err != nil {
		return false, err
	}

	if a.EditionMbid == "" && d.Canonical != "" && d.Canonical != d.ReleaseMBID {
		return true, s.db.ReportChange(
			ctx,
			owner,
			metadatachange.KindEditionPreferred,
			d.Canonical,
			map[string]any{
				"files":    files,
				"current":  findEdition(d.Editions, d.ReleaseMBID),
				"upstream": findEdition(d.Editions, d.Canonical),
			},
		)
	}
	return true, s.db.ClearChange(ctx, owner, metadatachange.KindEditionPreferred)
}

// reviewTracks records the tracks holding a file that the release just
// written no longer lists: the hydration kept their rows for the files.
func (s *Service) reviewTracks(
	ctx context.Context,
	albumID uint32,
	d *metadata.ReleaseGroupDetails,
) error {
	a, err := s.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return err
	}
	listed := make(map[string]bool, len(d.Tracks))
	for _, t := range d.Tracks {
		listed[t.ReleaseTrackMBID] = true
	}
	var (
		items []map[string]any
		ids   []string
	)
	for _, t := range a.Edges.Tracks {
		if t.ReleaseTrackMbid == "" || listed[t.ReleaseTrackMbid] ||
			len(db.PresentFiles(t.Edges.MediaFiles)) == 0 {
			continue
		}
		items = append(items, map[string]any{
			"id":    t.ID,
			"label": fmt.Sprintf("%d·%02d", t.Disc, t.Position),
			"title": t.Title,
		})
		ids = append(ids, strconv.FormatUint(uint64(t.ID), 10))
	}
	owner := albumOwner(albumID)
	if len(items) == 0 {
		return s.db.ClearChange(ctx, owner, metadatachange.KindTracksUnlisted)
	}
	return s.db.ReportChange(
		ctx,
		owner,
		metadatachange.KindTracksUnlisted,
		strings.Join(ids, ","),
		map[string]any{"files": countFiles(a), "items": items},
	)
}

// reviewArtist records an artist MusicBrainz merged or deleted and reports
// whether the fetched details are the artist's own and can be written.
func (s *Service) reviewArtist(
	ctx context.Context,
	row *ent.Artist,
	details *metadata.ArtistDetails,
	err error,
) (bool, error) {
	owner := artistOwner(row.ID)
	if errors.Is(err, metadata.ErrNotFound) {
		return false, s.db.ReportChange(
			ctx,
			owner,
			metadatachange.KindArtistRemoved,
			"",
			map[string]any{"albums": len(row.Edges.Albums)},
		)
	}
	if err != nil {
		return false, err
	}
	if details.MBID != "" && details.MBID != row.Mbid {
		target := map[string]any{"mbid": details.MBID, "title": details.Name}
		other, err := s.db.FindArtistByMBID(ctx, details.MBID)
		if err != nil {
			return false, err
		}
		if other != nil {
			target["id"] = other.ID
		}
		return false, s.db.ReportChange(
			ctx,
			owner,
			metadatachange.KindArtistMerged,
			details.MBID,
			map[string]any{"albums": len(row.Edges.Albums), "target": target},
		)
	}
	return true, s.db.ClearChange(ctx, owner,
		metadatachange.KindArtistRemoved, metadatachange.KindArtistMerged)
}

// FollowChange applies an album's or an artist's pending change the way
// MusicBrainz has it now, and forgets the change.
func (s *Service) FollowChange(ctx context.Context, c *ent.MetadataChange) error {
	owner := db.ChangeOwnerOf(c)
	switch c.Kind {
	case metadatachange.KindEditionRemoved, metadatachange.KindEditionPreferred:
		return s.SetAlbumEdition(ctx, owner.ID, "")
	case metadatachange.KindEditionMerged:
		return s.SetAlbumEdition(ctx, owner.ID, c.Fingerprint)
	case metadatachange.KindTracksUnlisted:
		ids, err := unlistedTrackIDs(c)
		if err != nil {
			return err
		}
		if err := s.db.DeleteAlbumTracks(ctx, owner.ID, ids); err != nil {
			return err
		}
		return s.db.ClearChange(ctx, owner, metadatachange.KindTracksUnlisted)
	case metadatachange.KindAlbumMerged:
		dropped, err := s.db.RepointAlbum(ctx, owner.ID, c.Fingerprint)
		if errors.Is(err, db.ErrAlbumInUse) {
			return fmt.Errorf("%w: %w", db.ErrChangeConflict, err)
		}
		if err != nil {
			return err
		}
		if dropped != 0 {
			if err := s.posters.Remove(coverKind, dropped); err != nil {
				return err
			}
		}
		if err := s.db.ClearChange(ctx, owner, albumKinds...); err != nil {
			return err
		}
		_, err = s.hydrateAlbum(ctx, owner.ID, hydrateFollow)
		return err
	case metadatachange.KindArtistMerged:
		kept, err := s.db.RepointArtist(ctx, owner.ID, c.Fingerprint)
		if err != nil {
			return err
		}
		if kept == owner.ID {
			if err := s.db.ClearChange(
				ctx,
				owner,
				metadatachange.KindArtistMerged,
			); err != nil {
				return err
			}
		}
		_, err = s.RefreshOne(ctx, kept)
		return err
	}
	return db.ErrNotFollowable
}

// ErrDeleteFilesUnsupported is a follow asked to delete files for a change
// that leaves none behind: only tracks_unlisted does.
var ErrDeleteFilesUnsupported = errors.New(
	"only a tracks_unlisted change has files to delete",
)

// unlistedTrackIDs reads the track ids a tracks_unlisted change names.
func unlistedTrackIDs(c *ent.MetadataChange) ([]uint32, error) {
	var ids []uint32
	for part := range strings.SplitSeq(c.Fingerprint, ",") {
		id, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, err
		}
		ids = append(ids, uint32(id))
	}
	return ids, nil
}

// FollowUnlistedDeletingFiles follows a tracks_unlisted change as
// FollowChange does and removes the tracks' files from disk first, where
// FollowChange leaves them there untracked. Every path is checked against the
// music root before anything is deleted (ErrOutsideRoot, nothing touched),
// and it holds the album's file lock, so no tag write renames a copy back over
// a deleted file. The album's status stays as it is: the tracks are ones the
// edition no longer lists, so the album lacks nothing more without them,
// where DeleteTrackFile would send it back to wanted and to the searches.
func (s *Service) FollowUnlistedDeletingFiles(
	ctx context.Context,
	c *ent.MetadataChange,
) error {
	owner := db.ChangeOwnerOf(c)
	ctx, span := tracer.Start(ctx, "music.follow_unlisted_deleting_files",
		trace.WithAttributes(attribute.Int64("album.id", int64(owner.ID))))
	defer span.End()

	if c.Kind != metadatachange.KindTracksUnlisted ||
		owner.Type != db.ChangeOwnerAlbum {
		return otelx.RecordSpanError(span, ErrDeleteFilesUnsupported)
	}
	ids, err := unlistedTrackIDs(c)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	defer library.LockAlbumFiles(owner.ID)()

	root := config.Get().Library.MusicPath
	var files []*ent.MediaFile
	for _, id := range ids {
		t, err := s.db.FindTrackByID(ctx, id)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return otelx.RecordSpanError(span, err)
		}
		if t.Edges.Album == nil || t.Edges.Album.ID != owner.ID {
			continue
		}
		for _, f := range t.Edges.MediaFiles {
			if !library.PathUnderRoot(f.Path, root) {
				return otelx.RecordSpanError(span,
					fmt.Errorf("delete %s: %w", f.Path, ErrOutsideRoot))
			}
			files = append(files, f)
		}
	}
	if len(files) > 0 {
		removed := make([]string, 0, len(files))
		for _, f := range files {
			removed = append(removed, f.Path)
		}
		defer mediaserver.RefreshInBackground(
			ctx, s.ms, mediaserver.KindMusic, root, removed...,
		)
	}
	for _, f := range files {
		// A file already gone is what the delete wanted; its row still goes.
		if err := library.RemoveMediaFile(ctx, f.Path, root); err != nil &&
			!errors.Is(err, fs.ErrNotExist) {
			return otelx.RecordSpanError(span, err)
		}
		if err := s.db.DeleteMediaFile(ctx, f.ID); err != nil {
			return otelx.RecordSpanError(span,
				fmt.Errorf("delete media file %d: %w", f.ID, err))
		}
	}
	span.SetAttributes(attribute.Int("files.deleted", len(files)))
	if err := s.db.DeleteAlbumTracks(ctx, owner.ID, ids); err != nil {
		return otelx.RecordSpanError(span, err)
	}
	return otelx.RecordSpanError(span,
		s.db.ClearChange(ctx, owner, metadatachange.KindTracksUnlisted))
}
