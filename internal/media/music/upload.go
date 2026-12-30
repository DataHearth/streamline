package music

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/albumimport"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/upload"
)

const defaultUploadTitle = "Upload"

// ReceiveFunc is the handler's half of an upload: it runs once the service has
// checked the target, and streams the request body into staging.
type ReceiveFunc func(ctx context.Context, kind upload.Kind) (*upload.Staged, error)

type UploadOptions struct {
	Replace bool
	Title   string
}

// UploadOutcome is what the import of an upload would do, tier aside: that is
// measured on the files themselves, once they are here.
type UploadOutcome string

const (
	// UploadImports places files with nothing to ask.
	UploadImports UploadOutcome = "import"
	// UploadReview holds the upload for a person to answer the reasons.
	UploadReview UploadOutcome = "review"
	// UploadNothing places no file and asks nothing: the import would fail, or
	// end with the library as it is.
	UploadNothing UploadOutcome = "nothing"
)

// UploadVerdict is the import's decision on an upload not sent yet, with the
// reasons it would be held for.
type UploadVerdict struct {
	Outcome UploadOutcome
	Reasons []schema.HoldReason
}

func uploadVerdict(nothing bool, reasons []schema.HoldReason) *UploadVerdict {
	if nothing {
		return &UploadVerdict{Outcome: UploadNothing}
	}
	if len(reasons) == 0 && config.Get().Library.Probe.AlwaysAsk {
		reasons = []schema.HoldReason{{Check: "always_ask"}}
	}
	if len(reasons) > 0 {
		return &UploadVerdict{Outcome: UploadReview, Reasons: reasons}
	}
	return &UploadVerdict{Outcome: UploadImports}
}

// uploadRules is what the importer goes by on an uploaded record.
func uploadRules(replace bool) albumimport.Rules {
	rules := albumimport.Rules{ByHand: true}
	if replace {
		rules.Replace = downloadrecord.ReplaceModeAll
	}
	return rules
}

// AlbumUploadPreview reads the files about to be uploaded against the album's
// tracks, by their tags then their names, and decides as the import will.
// upload.ErrRejected answers disc images, which the import refuses.
func (s *Service) AlbumUploadPreview(
	ctx context.Context,
	albumID uint32,
	files []PreviewFile,
	replace bool,
) (*ReleaseFilesView, error) {
	ctx, span := tracer.Start(ctx, "music.album_upload_preview",
		trace.WithAttributes(
			attribute.Int("album.id", int(albumID)),
			attribute.Int("files", len(files)),
		))
	defer span.End()

	wav := library.ConvertsWAV(s.prober)
	a, err := s.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, albumNotFound(err))
	}
	if err := s.checkAlbumsFree(ctx, albumID); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	if err := upload.CheckNames(
		upload.KindAlbum,
		filePaths(files),
		wav,
	); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	if err := upload.CheckSpace(filesSize(files)); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	view, plan := albumFilesView(a, inImportOrder(files), wav, uploadRules(replace))
	if a.MetadataFetchedAt == nil {
		view.TracksPending = true
		return view, nil
	}
	if library.CueImage(filePaths(files), len(a.Edges.Tracks)) {
		return nil, otelx.RecordSpanError(span, fmt.Errorf(
			"%w: this is a %s", upload.ErrRejected, library.CueImageReason))
	}
	doubts := plan.Doubts(true)
	view.Verdict = uploadVerdict(plan.Nothing(true), doubts)
	suggested := plan.Suggestions(doubts)
	for i, f := range view.Files {
		if t := suggested[f.Path]; t != nil {
			view.Files[i].SuggestedTrackID = t.ID
		}
	}
	return view, nil
}

// ArtistUploadPreview reads the files about to be uploaded, as
// AlbumUploadPreview does, against every album of the artist: an upload fills
// any of them, monitored or not, so every one is a folder's candidate.
func (s *Service) ArtistUploadPreview(
	ctx context.Context,
	artistID uint32,
	files []PreviewFile,
	replace bool,
) (*DiscographyFilesView, error) {
	ctx, span := tracer.Start(ctx, "music.artist_upload_preview",
		trace.WithAttributes(
			attribute.Int("artist.id", int(artistID)),
			attribute.Int("files", len(files)),
		))
	defer span.End()

	wav := library.ConvertsWAV(s.prober)
	art, err := s.db.FindArtistByID(ctx, artistID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, notFound(err))
	}
	if err := upload.CheckNames(
		upload.KindArtist,
		filePaths(files),
		wav,
	); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	all := db.ArtistAlbums(art)
	view, plans := packFilesView(
		all, all, inImportOrder(files), wav, uploadRules(replace),
	)

	// Only what would be sent counts: the sheet leaves unmatched folders out.
	var sent int64
	for _, f := range view.Files {
		if f.AlbumID != 0 {
			sent += f.Size
		}
	}
	if err := upload.CheckSpace(sent); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	var matched []uint32
	for _, f := range view.Folders {
		if f.AlbumID != 0 {
			matched = append(matched, f.AlbumID)
		}
	}
	if err := s.checkAlbumsFree(ctx, matched...); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	if view.Verdict, err = packVerdict(all, plans); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	return view, nil
}

// packVerdict decides over the folders an upload keeps, the ones naming an
// album. Of two folders naming one album the import reads the first only, and
// asks which is right.
func packVerdict(
	all []*ent.Album,
	plans map[string]albumimport.Plan,
) (*UploadVerdict, error) {
	dirs := slices.Sorted(maps.Keys(plans))
	reasons, err := albumimport.FolderDoubts(
		dirs, all, func() ([]*ent.Album, error) { return all, nil },
	)
	if err != nil {
		return nil, err
	}
	nothing := true
	read := map[uint32]bool{}
	for _, dir := range dirs {
		a := library.MatchPackDir(dir, all)
		if read[a.ID] {
			continue
		}
		read[a.ID] = true
		// The import fetches the tracks first, so nothing is known of it here.
		if a.MetadataFetchedAt == nil {
			nothing = false
			continue
		}
		if plans[dir].Nothing(false) {
			continue
		}
		nothing = false
		reasons = append(reasons, plans[dir].Doubts(false)...)
	}
	return uploadVerdict(nothing, reasons), nil
}

// inImportOrder sorts files as the importer lists them: of two files for one
// track, the first is placed.
func inImportOrder(files []PreviewFile) []PreviewFile {
	return slices.SortedFunc(
		slices.Values(files),
		func(a, b PreviewFile) int { return cmp.Compare(a.Path, b.Path) },
	)
}

func filePaths(files []PreviewFile) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Path
	}
	return out
}

func filesSize(files []PreviewFile) int64 {
	var total int64
	for _, f := range files {
		total += f.Size
	}
	return total
}

// UploadAlbum receives files onto an album and files them as an uploaded
// download record, for the importer to place: on the tracks the sender chose
// (upload.Staged.Tracks), else by matching.
func (s *Service) UploadAlbum(
	ctx context.Context,
	albumID uint32,
	o UploadOptions,
	recv ReceiveFunc,
) (*ent.DownloadRecord, error) {
	ctx, span := tracer.Start(ctx, "music.upload_album",
		trace.WithAttributes(
			attribute.Int("album.id", int(albumID)),
			attribute.Bool("replace_existing", o.Replace),
		))
	defer span.End()

	a, err := s.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, albumNotFound(err))
	}
	if err := s.checkAlbumsFree(ctx, albumID); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	staged, err := recv(ctx, upload.KindAlbum)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	defer staged.Done()

	chosen, err := chosenTracks(
		staged,
		a.Edges.Tracks,
		library.ConvertsWAV(s.prober),
	)
	if err != nil {
		staged.Discard()
		return nil, otelx.RecordSpanError(span, err)
	}
	rec, err := s.commitUpload(ctx, staged, o, db.CreateDownloadRecordParams{
		AlbumID:          albumID,
		TrackAssignments: chosen,
	}, albumID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	slog.InfoContext(ctx, "album uploaded",
		"album.id", albumID, "download_record.id", rec.ID,
		"files", len(staged.Files), "tracks_chosen", len(chosen))
	return rec, nil
}

// chosenTracks is the sender's file to track choice as the record keeps it, by
// the staged file's full path, nil when they chose nothing. Every received
// audio file needs a track of the album to itself: one left out would vanish
// with the staging folder once the import is done.
func chosenTracks(
	staged *upload.Staged,
	tracks []*ent.Track,
	wav bool,
) (map[string]uint32, error) {
	if staged.Tracks == nil {
		return nil, nil
	}
	titles := make(map[uint32]string, len(tracks))
	for _, t := range tracks {
		titles[t.ID] = t.Title
	}
	out := make(map[string]uint32, len(staged.Tracks))
	taken := make(map[uint32]bool, len(staged.Tracks))
	for _, f := range staged.Files {
		if !library.IsReleaseAudio(f.Path, wav) {
			continue
		}
		id, ok := staged.Tracks[f.Path]
		if !ok {
			return nil, fmt.Errorf(
				"%w: no track is chosen for %s", upload.ErrRejected, f.Path)
		}
		title, ok := titles[id]
		if !ok {
			return nil, fmt.Errorf(
				"%w: the track chosen for %s is not on this album",
				upload.ErrRejected, f.Path)
		}
		if taken[id] {
			return nil, fmt.Errorf(
				"%w: two files are on %s", upload.ErrRejected, title)
		}
		taken[id] = true
		out[filepath.Join(staged.Dir, filepath.FromSlash(f.Path))] = id
	}
	if len(out) != len(staged.Tracks) {
		return nil, fmt.Errorf(
			"%w: a track is chosen for a file that was not sent", upload.ErrRejected)
	}
	return out, nil
}

// UploadTrack receives exactly one audio file, pinned to the track.
func (s *Service) UploadTrack(
	ctx context.Context,
	trackID uint32,
	o UploadOptions,
	recv ReceiveFunc,
) (*ent.DownloadRecord, error) {
	ctx, span := tracer.Start(ctx, "music.upload_track",
		trace.WithAttributes(
			attribute.Int("track.id", int(trackID)),
			attribute.Bool("replace_existing", o.Replace),
		))
	defer span.End()

	t, err := s.db.FindTrackByID(ctx, trackID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, trackNotFound(err))
	}
	albumID := t.Edges.Album.ID
	if err := s.checkAlbumsFree(ctx, albumID); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	staged, err := recv(ctx, upload.KindTrack)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	defer staged.Done()
	if len(staged.Files) != 1 ||
		!library.IsReleaseAudio(
			staged.Files[0].Path,
			library.ConvertsWAV(s.prober),
		) {
		staged.Discard()
		return nil, otelx.RecordSpanError(span, fmt.Errorf(
			"%w: a track takes exactly one audio file", upload.ErrRejected))
	}
	if len(db.PresentFiles(t.Edges.MediaFiles)) > 0 && !o.Replace {
		staged.Discard()
		return nil, otelx.RecordSpanError(span, fmt.Errorf(
			"%w: track already has a file; replace it to upload",
			upload.ErrRejected))
	}

	rec, err := s.commitUpload(ctx, staged, o, db.CreateDownloadRecordParams{
		AlbumID: albumID,
		TrackID: trackID,
	}, albumID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	slog.InfoContext(ctx, "track uploaded",
		"track.id", trackID, "album.id", albumID, "download_record.id", rec.ID)
	return rec, nil
}

// UploadArtist receives a discography: each album folder is matched against
// every album of the artist, the folders that match none are dropped from
// staging and returned.
func (s *Service) UploadArtist(
	ctx context.Context,
	artistID uint32,
	o UploadOptions,
	recv ReceiveFunc,
) (*ent.DownloadRecord, []string, error) {
	ctx, span := tracer.Start(ctx, "music.upload_artist",
		trace.WithAttributes(
			attribute.Int("artist.id", int(artistID)),
			attribute.Bool("replace_existing", o.Replace),
		))
	defer span.End()

	art, err := s.db.FindArtistByID(ctx, artistID)
	if err != nil {
		return nil, nil, otelx.RecordSpanError(span, notFound(err))
	}
	all := db.ArtistAlbums(art)
	staged, err := recv(ctx, upload.KindArtist)
	if err != nil {
		return nil, nil, otelx.RecordSpanError(span, err)
	}
	defer staged.Done()

	// Matching reads the last folder names, so a top folder wrapping the
	// whole discography changes nothing.
	var matched []uint32
	var skipped, dropped []string
	dirs := map[string]*ent.Album{}
	for _, f := range staged.Files {
		dir := library.PackAlbumDir(f.Path)
		a, seen := dirs[dir]
		if !seen {
			a = library.MatchPackDir(dir, all)
			dirs[dir] = a
			if a == nil {
				skipped = append(skipped, dir)
			} else if !slices.Contains(matched, a.ID) {
				matched = append(matched, a.ID)
			}
		}
		if a == nil {
			dropped = append(dropped, f.Path)
		}
	}
	if len(matched) == 0 {
		staged.Discard()
		return nil, nil, otelx.RecordSpanError(span, fmt.Errorf(
			"%w: no folder matches an album of this artist", upload.ErrRejected))
	}
	if err := staged.Drop(dropped); err != nil {
		staged.Discard()
		return nil, nil, otelx.RecordSpanError(span, err)
	}

	// Only the albums the upload names can clash, and only the received names
	// say which they are; the preview answers this before the bytes are sent.
	rec, err := s.commitUpload(ctx, staged, o, db.CreateDownloadRecordParams{
		ArtistID: artistID,
		AlbumIDs: matched,
	}, matched...)
	if err != nil {
		return nil, nil, otelx.RecordSpanError(span, err)
	}
	span.SetAttributes(
		attribute.Int("albums.matched", len(matched)),
		attribute.Int("folders.skipped", len(skipped)),
	)
	slog.InfoContext(ctx, "discography uploaded",
		"artist.id", artistID, "download_record.id", rec.ID,
		"albums", len(matched), "skipped", len(skipped))
	return rec, skipped, nil
}

// checkAlbumsFree refuses with upload.ErrConflict when any of the albums has
// a download or an upload in flight.
func (s *Service) checkAlbumsFree(ctx context.Context, ids ...uint32) error {
	target := "this album"
	if len(ids) > 1 {
		target = "one of these albums"
	}
	for _, id := range ids {
		rec, err := s.db.AlbumLiveRecord(ctx, id)
		if err != nil {
			return err
		}
		if rec != nil {
			return upload.Busy(target, rec.Uploaded, string(rec.Status))
		}
	}
	return nil
}

// commitUpload files the staged upload as a client-less record in importing,
// unless one of the albums took a download while it was being received. Check,
// mark and insert hold uploadMu, or two uploads finishing together both pass the
// check. Any failure removes the staging folder: nothing refers to it.
func (s *Service) commitUpload(
	ctx context.Context,
	staged *upload.Staged,
	o UploadOptions,
	p db.CreateDownloadRecordParams,
	albumIDs ...uint32,
) (*ent.DownloadRecord, error) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()

	if err := s.checkAlbumsFree(ctx, albumIDs...); err != nil {
		staged.Discard()
		return nil, err
	}
	s.markAlbumsDownloading(ctx, albumIDs...)

	var size int64
	for _, f := range staged.Files {
		size += f.Size
	}
	p.Title = cmp.Or(o.Title, defaultUploadTitle)
	p.Size = size
	p.Status = downloadrecord.StatusImporting
	p.SavePath = staged.Dir
	p.Uploaded = true
	if o.Replace {
		p.ReplaceMode = downloadrecord.ReplaceModeAll
	}
	rec, err := s.db.CreateDownloadRecord(ctx, p)
	if err != nil {
		staged.Discard()
		return nil, fmt.Errorf("create upload record: %w", err)
	}
	return rec, nil
}

func (s *Service) markAlbumsDownloading(ctx context.Context, ids ...uint32) {
	for _, id := range ids {
		_, err := s.db.SetAlbumStatus(
			ctx,
			id,
			[]album.Status{
				album.StatusWanted,
				album.StatusPaused,
				album.StatusFailed,
			},
			album.StatusDownloading,
		)
		if err != nil {
			slog.WarnContext(ctx, "mark album downloading failed",
				"album.id", id, "error", err)
		}
	}
}

func trackNotFound(err error) error {
	if ent.IsNotFound(err) {
		return ErrTrackNotFound
	}
	return err
}
