package importer

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/albumimport"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/mediaserver"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/quality"
)

// albumImportMode is the transfer mode an album import uses. A move while the
// torrent seeds would pull the file out from under it, so it copies. A
// hardlink is safe from the tag writer, which renames a fresh copy over the
// file and so never reaches the torrent's bytes, but its first write splits
// the two: under music_tags.seeding copy that is accepted now and the import
// copies outright, under defer the hardlink is kept and the job tags the file
// once its torrent is gone. With tags off a hardlink stays a hardlink.
func albumImportMode(libCfg config.LibraryConfig) string {
	tags := libCfg.MusicTags
	switch {
	case libCfg.KeepTorrentSeeding && libCfg.ImportMode == "move":
		return "copy"
	case libCfg.ImportMode == "hardlink" &&
		tags.Mode != config.MusicTagsOff &&
		tags.Seeding == config.MusicTagsSeedingCopy:
		return "copy"
	}
	return libCfg.ImportMode
}

// listAudioFiles returns every audio file at path, which is a file or a
// directory walked recursively, WAV files among them when wav says the import
// converts them. Unreadable descendants are skipped; only an
// unreadable root is an error.
func listAudioFiles(path string, wav bool) ([]string, error) {
	var out []string
	err := filepath.WalkDir(
		path,
		func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				if p == path {
					return walkErr
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if library.IsReleaseAudio(p, wav) {
				out = append(out, p)
			}
			return nil
		},
	)
	slices.Sort(out)
	return out, err
}

// PlannedFile is one file of a held album, laid out for the person settling it.
type PlannedFile struct {
	albumimport.Reviewed
	Size int64
}

// TrackPlan is what someone choosing a held album's tracks picks from. Profile
// is the artist's, its zero value when none applies.
type TrackPlan struct {
	Files   []PlannedFile
	Album   *ent.Album
	Profile config.MusicQualityProfileEntry
}

// planProbes is how many files of a held album are measured at once.
const planProbes = 4

// AlbumTrackPlan lists the files importing the held record would read, each
// with its suggested track. ErrNotSingleAlbum means no plan applies to it.
func (w *Worker) AlbumTrackPlan(
	ctx context.Context,
	recordID uint32,
) (TrackPlan, error) {
	rec, err := w.db.FindHeldAlbumRecord(ctx, recordID)
	if err != nil {
		return TrackPlan{}, fmt.Errorf("load held record: %w", err)
	}
	alb := rec.Edges.Album
	if alb == nil || rec.Edges.Artist != nil || rec.Edges.Track != nil {
		return TrackPlan{}, ErrNotSingleAlbum
	}
	files, err := listAudioFiles(rec.SavePath, library.ConvertsWAV(w.probe))
	if err != nil {
		return TrackPlan{}, fmt.Errorf("list album files: %w", err)
	}
	files = w.sourceFilter(ctx, rec).Filter(files)
	read := make([]albumimport.File, 0, len(files))
	for _, path := range files {
		info, err := library.ReadTrackInfo(path)
		if err != nil {
			slog.WarnContext(ctx, "album track plan: tag read failed",
				"file", path, "error", err)
			info = library.TrackInfoFromName(path)
		}
		read = append(read, albumimport.File{Path: path, Info: info})
	}
	rules := albumimport.Rules{Replace: rec.ReplaceMode}
	if alb.Edges.Artist != nil {
		if p, ok := config.ResolveMusicQualityProfile(
			alb.Edges.Artist.QualityProfile,
		); ok {
			rules.Profile = p
		}
	}
	measured := w.assessAlbumFiles(ctx, files, library.ParseMusicRelease(rec.Title))
	rules.Assess = func(path string) albumimport.Quality { return measured[path] }
	plan := TrackPlan{Album: alb, Profile: rules.Profile}
	for _, r := range albumimport.Review(alb, read, rules) {
		f := PlannedFile{Reviewed: r}
		if st, err := os.Stat(r.Path); err == nil {
			f.Size = st.Size()
		}
		plan.Files = append(plan.Files, f)
	}
	return plan, nil
}

// assessAlbumFiles is assessAlbumFile over a whole album, a few files at once:
// someone is waiting for the answer, and each one is an ffprobe run.
func (w *Worker) assessAlbumFiles(
	ctx context.Context,
	paths []string,
	claim library.ParsedMusicRelease,
) map[string]albumimport.Quality {
	found := make([]albumimport.Quality, len(paths))
	var g errgroup.Group
	g.SetLimit(planProbes)
	for i, path := range paths {
		g.Go(func() error {
			defer observability.RecoverPanic(ctx, "album track plan probe", nil)
			found[i] = w.assessAlbumFile(ctx, path, claim)
			return nil
		})
	}
	_ = g.Wait()
	out := make(map[string]albumimport.Quality, len(paths))
	for i, path := range paths {
		out[path] = found[i]
	}
	return out
}

// importAlbumRecord imports a completed album download: every audio file is
// matched to a track by its tags, checked against the album unless the record
// bypasses verification (a doubt holds it for review), and placed under the
// music library, where its tags are written unless library.music_tags.mode
// is off. Tracks the release did not cover stay without a file and the album
// stays wanted.
func (w *Worker) importAlbumRecord(
	ctx context.Context,
	span trace.Span,
	rec *ent.DownloadRecord,
	libCfg config.LibraryConfig,
) error {
	files, err := listAudioFiles(rec.SavePath, library.ConvertsWAV(w.probe))
	if err != nil {
		return otelx.RecordSpanError(span, fmt.Errorf("list album files: %w", err))
	}
	keep := w.sourceFilter(ctx, rec)
	changed, held, err := w.importAlbumFiles(
		ctx, span, rec, rec.Edges.Album, keep.Filter(files), keep, libCfg, false,
	)
	if err != nil || held {
		return err
	}
	// The torrent is judged by what the import actually did: a forced copy left
	// the source untouched, so a configured "move" must not delete it.
	libCfg.ImportMode = albumImportMode(libCfg)
	w.cleanupTorrent(ctx, rec, libCfg)
	w.refreshMediaServers(ctx, mediaserver.KindMusic, libCfg.MusicPath, changed...)
	return nil
}

// cueImage reports whether the folders holding files are images of an album
// of tracks, its tracks only marked by the CUE sheet beside them — the rule
// the grab applies to a torrent's file list, read here off the disk through
// keep: a sheet a selective download skipped can still sit there in part.
func cueImage(files []string, tracks int, keep library.SourceFilter) bool {
	var listing []string
	seen := map[string]bool{}
	for _, f := range files {
		dir := filepath.Dir(f)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				listing = append(listing, filepath.Join(dir, e.Name()))
			}
		}
	}
	return library.CueImage(keep.Filter(listing), tracks)
}

// hydratedAlbum returns the album with its tracks: one added as a stub has
// none until its release data is fetched, and a download for it cannot be
// matched before that. One whose stored details are stale
// (music.DetailsStale) is fetched again now, best effort, since the tags
// written below carry them.
func (w *Worker) hydratedAlbum(
	ctx context.Context,
	alb *ent.Album,
) (*ent.Album, error) {
	if (alb.MetadataFetchedAt != nil && !music.DetailsStale(alb)) ||
		w.albums == nil {
		return alb, nil
	}
	if err := w.albums.HydrateAlbum(ctx, alb.ID); err != nil {
		return nil, fmt.Errorf("hydrate album %d: %w", alb.ID, err)
	}
	return w.db.FindAlbumByID(ctx, alb.ID)
}

// followFittingEdition makes the album follow the edition the files are of when
// the one it follows leaves doubts, and returns it with that edition's tracks;
// nil when it keeps its edition. MusicBrainz failing is logged only: the doubts
// then hold the import.
func (w *Worker) followFittingEdition(
	ctx context.Context,
	alb *ent.Album,
	plan albumimport.Plan,
) (*ent.Album, error) {
	if w.albums == nil || !plan.EditionDoubts() {
		return nil, nil
	}
	moved, err := w.albums.FollowFittingEdition(ctx, alb.ID, plan.Fits)
	if err != nil {
		slog.WarnContext(ctx, "album import: looking for the files' edition failed",
			"album.id", alb.ID, "error", err)
		return nil, nil
	}
	if !moved {
		return nil, nil
	}
	followed, err := w.db.FindAlbumByID(ctx, alb.ID)
	if err != nil {
		return nil, fmt.Errorf("reload album %d: %w", alb.ID, err)
	}
	slog.InfoContext(ctx, "album import: followed the edition the files are of",
		"album.id", alb.ID, "release.mbid", followed.EditionMbid)
	return followed, nil
}

// importAlbumFiles places the given source files into one album. pack is set
// when the album is one of a discography pack's: the record is then left for
// the caller to complete, and the torrent is not cleaned up here. held reports
// that the record was parked for review instead of imported. keep is the
// filter files already passed; the CUE image check of an applied selection
// lists their folders again through it.
func (w *Worker) importAlbumFiles(
	ctx context.Context,
	span trace.Span,
	rec *ent.DownloadRecord,
	alb *ent.Album,
	files []string,
	keep library.SourceFilter,
	libCfg config.LibraryConfig,
	pack bool,
) (changed []string, held bool, err error) {
	alb, err = w.hydratedAlbum(ctx, alb)
	if err != nil {
		return nil, false, otelx.RecordSpanError(span, err)
	}
	artist := alb.Edges.Artist
	if artist == nil {
		return nil, false, otelx.RecordSpanError(
			span,
			fmt.Errorf("album %d missing artist context", alb.ID),
		)
	}
	span.SetAttributes(
		attribute.Int64("album.id", int64(alb.ID)),
		attribute.Int64("artist.id", int64(artist.ID)),
	)
	defer w.lockEntity(fmt.Sprintf("album:%d", alb.ID))()

	// Checked before matching: the image's tags can name the first track, and
	// the whole disc would then be imported as that one track.
	// An applied selection's skipped neighbours, a .cue among them, are
	// half-written and left out; any other record's folder is read whole.
	cueKeep := library.SourceFilter(nil)
	if rec.SelectionState == downloadrecord.SelectionStateApplied {
		cueKeep = keep
	}
	if cueImage(files, len(alb.Edges.Tracks), cueKeep) {
		return nil, false, otelx.RecordSpanError(span, ErrCueImage)
	}

	profile, haveProfile := config.ResolveMusicQualityProfile(artist.QualityProfile)
	plan := w.planAlbumImport(ctx, rec, alb, files, profile)
	// Someone chose the track of each file: its tags are no evidence of a wrong
	// download, only of where the recording was first released.
	chosen := rec.Edges.Track != nil || rec.TrackAssignments != nil
	// A person can answer for a single album, in the resolve prompt. A pack has
	// no per-file prompt, so it keeps asking only when most titles agree.
	ask := !pack && !rec.VerificationBypassed && !chosen
	// A file whose tags could not be read is in no plan: the others may then
	// fit a shorter edition. An upload was reviewed against the edition shown.
	// Files of a refused quality are held on any edition, and may never land.
	if ask && !rec.Uploaded && len(plan.Files) == len(files) &&
		(!haveProfile || len(plan.TierDoubts(profile)) == 0) {
		followed, err := w.followFittingEdition(ctx, alb, plan)
		if err != nil {
			return nil, false, otelx.RecordSpanError(span, err)
		}
		if followed != nil {
			alb = followed
			plan = w.planAlbumImport(ctx, rec, alb, files, profile)
		}
	}
	if plan.Nothing(ask) {
		if plan.Has(albumimport.Covered) {
			return nil, false, otelx.RecordSpanError(span, ErrTracksHeld)
		}
		return nil, false, otelx.RecordSpanError(span, ErrNoAlbumTracks)
	}
	// Verified before anything is set aside or transferred, so a hold leaves
	// the library exactly as it was.
	if !rec.VerificationBypassed {
		var reasons []schema.HoldReason
		if !chosen {
			reasons = plan.Doubts(ask)
		}
		if haveProfile {
			reasons = append(reasons, plan.TierDoubts(profile)...)
		}
		// A pack asks once for the whole download, before its first album.
		if len(reasons) == 0 && !pack {
			reasons = alwaysAsk(rec.SavePath)
		}
		if len(reasons) > 0 {
			return nil, true, w.hold(ctx, span, rec, reasons)
		}
	}

	multiDisc := slices.ContainsFunc(alb.Edges.Tracks, func(t *ent.Track) bool {
		return t.Disc > 1
	})
	mode := albumImportMode(libCfg)
	tagging := libCfg.MusicTags.Mode != config.MusicTagsOff

	var (
		rows     []db.AdoptAlbumFile
		aside    []string
		replaced []*ent.MediaFile
		firstErr error
	)
	// The album's files change from here until the replaced ones are gone:
	// a tag write must not rename a copy of an old file over its path in
	// between. Released before the album is tagged, which takes it per file.
	unlockFiles := library.LockAlbumFiles(alb.ID)
	defer unlockFiles()
	// A WAV is converted here and its FLAC moved into place: the library
	// never holds the WAV, and the source stays as the torrent has it.
	convertDir := ""
	defer func() {
		if convertDir == "" {
			return
		}
		if err := os.RemoveAll(convertDir); err != nil {
			slog.WarnContext(ctx, "album import: conversion folder not removed",
				"path", convertDir, "error", err)
		}
	}()
	for _, f := range plan.Placed() {
		src, fileMode, format, q := f.Path, mode, f.Info.Format, f.Quality
		if isWAV(f.Path) {
			if convertDir == "" {
				dir, err := os.MkdirTemp(libCfg.MusicPath, convertDirPattern)
				if err != nil {
					firstErr = errors.Join(firstErr, err)
					continue
				}
				convertDir = dir
			}
			converted, measured, err := w.convertWAV(ctx, f.Path, convertDir)
			if err != nil {
				slog.WarnContext(
					ctx,
					"album import: WAV conversion failed",
					"file",
					filepath.Base(f.Path),
					"track.id",
					f.Track.ID,
					"error",
					err,
				)
				firstErr = errors.Join(firstErr, err)
				continue
			}
			src, fileMode, format = converted, "move", "flac"
			// The FLAC is what the library holds: a float WAV measures 32-bit
			// and its FLAC 24.
			facts := library.AudioFactsFromProbe(measured)
			q.Tier, q.Known = quality.AudioTierOf(facts)
			q.Probed = true
			q.BitDepth, q.SampleRateHz = facts.BitDepth, facts.SampleRateHz
		}
		old := f.Track.Edges.MediaFiles
		moved, err := setAside(ctx, old)
		if err != nil {
			slog.WarnContext(ctx, "album import: set existing file aside failed",
				"track.id", f.Track.ID, "error", err)
			firstErr = errors.Join(firstErr, err)
			continue
		}
		imported, err := w.lib.ImportAlbumTrack(
			ctx, src, artist, alb, f.Track, multiDisc,
			library.AudioNaming{
				Quality:      q.Name(),
				BitDepth:     q.BitDepth,
				SampleRateHz: q.SampleRateHz,
			},
			fileMode,
		)
		if err != nil {
			putBack(ctx, moved)
			slog.WarnContext(ctx, "album import: track import failed",
				"file", filepath.Base(f.Path), "track.id", f.Track.ID, "error", err)
			firstErr = errors.Join(firstErr, err)
			continue
		}
		aside = append(aside, moved...)
		replaced = append(replaced, old...)

		rows = append(rows, db.AdoptAlbumFile{
			TrackID:     f.Track.ID,
			Path:        imported.Path,
			Quality:     q.Name(),
			Format:      format,
			Size:        imported.Size,
			TagsPending: tagging,
			Measured:    q.Probed,
			BitDepth:    q.BitDepth,
			SampleRate:  q.SampleRateHz,
		})
	}
	if len(rows) == 0 {
		return nil, false, otelx.RecordSpanError(span, firstErr)
	}

	for _, mf := range replaced {
		if err := unlessGone(w.db.DeleteMediaFile(ctx, mf.ID)); err != nil {
			return nil, false, otelx.RecordSpanError(
				span, fmt.Errorf("delete replaced track media file: %w", err),
			)
		}
	}
	if err := w.db.RecordAlbumImportSuccess(ctx, db.RecordAlbumImportSuccessParams{
		RecordID:   rec.ID,
		AlbumID:    alb.ID,
		Files:      rows,
		KeepRecord: pack,
	}); err != nil {
		return nil, false, otelx.RecordSpanError(
			span, fmt.Errorf("record album import success: %w", err),
		)
	}
	dropAside(ctx, aside)
	unlockFiles()
	w.recordAlbumImported(ctx, alb.ID, rec.Title, pack, rows)
	// Tagged before the media servers hear of the files, so they index them
	// once. A file the torrent still shares is deferred to the job.
	coverResolved := false
	if tagging && w.tagger != nil {
		var err error
		if coverResolved, err = w.tagger.TagAlbum(ctx, alb.ID); err != nil {
			slog.WarnContext(
				ctx,
				"album import: tagging the files failed, the job retries",
				"album.id",
				alb.ID,
				"error",
				err,
			)
		}
	}
	// The tagger resolved the cover before writing the files; a second
	// pass would read every file again for nothing.
	if w.covers != nil && !coverResolved {
		w.covers.ResolveCoversInBackground(ctx, alb.ID)
	}

	if gaps := missingTracks(alb, rows); gaps > 0 {
		slog.WarnContext(ctx, "album imported with tracks still missing",
			"album.id", alb.ID, "imported", len(rows), "missing", gaps)
	}
	slog.InfoContext(ctx, "imported album",
		"album.id", alb.ID, "artist.id", artist.ID, "files", len(rows))

	w.markRequestsAvailableByMBID(ctx, "artist", artist.Mbid)
	for _, co := range alb.Edges.CoArtists {
		w.markRequestsAvailableByMBID(ctx, "artist", co.Mbid)
	}
	w.markRequestsAvailableByMBID(ctx, "album", alb.Mbid)
	if err := w.db.MarkTrackRequestsAvailable(ctx, alb.ID); err != nil {
		slog.WarnContext(ctx, "mark track requests available failed",
			"album.id", alb.ID, "error", err)
	}
	changed = mediaFilePaths(replaced)
	for _, r := range rows {
		changed = append(changed, r.Path)
	}
	return changed, false, nil
}

// planAlbumImport reads the files' tags and decides what becomes of each.
func (w *Worker) planAlbumImport(
	ctx context.Context,
	rec *ent.DownloadRecord,
	alb *ent.Album,
	paths []string,
	profile config.MusicQualityProfileEntry,
) albumimport.Plan {
	files := make([]albumimport.File, 0, len(paths))
	for _, path := range paths {
		info, err := library.ReadTrackInfo(path)
		if err != nil {
			slog.WarnContext(ctx, "album import: tag read failed",
				"file", path, "error", err)
			continue
		}
		files = append(files, albumimport.File{Path: path, Info: info})
	}
	claim := library.ParseMusicRelease(rec.Title)
	rules := albumimport.Rules{
		Replace: rec.ReplaceMode,
		Profile: profile,
		ByHand:  rec.Uploaded || rec.TrackAssignments != nil,
		Assess: func(path string) albumimport.Quality {
			return w.assessAlbumFile(ctx, path, claim)
		},
	}
	switch {
	case rec.Edges.Track != nil:
		uploaded := trackByID(alb.Edges.Tracks, rec.Edges.Track.ID)
		rules.Track = func(string) *ent.Track { return uploaded }
	case rec.TrackAssignments != nil:
		rules.Track = func(path string) *ent.Track {
			return trackByID(alb.Edges.Tracks, rec.TrackAssignments[path])
		}
		rules.ReplaceTracks = rec.TrackReplacements
	}
	plan := albumimport.New(alb, files, rules)
	logAlbumPlan(ctx, alb, plan)
	return plan
}

func logAlbumPlan(ctx context.Context, alb *ent.Album, plan albumimport.Plan) {
	if plan.ByTitle {
		slog.InfoContext(
			ctx,
			"album import: track numbers name other titles, matching by title",
			"album.id",
			alb.ID,
		)
	}
	for _, f := range plan.Files {
		file := filepath.Base(f.Path)
		switch f.Outcome {
		case albumimport.Unmatched:
			slog.WarnContext(ctx, "album import: file matched no track",
				"file", file, "album.id", alb.ID)
		case albumimport.Unmonitored:
			slog.InfoContext(ctx, "album import: leaving out an unmonitored track",
				"track.id", f.Track.ID, "file", file)
		case albumimport.Duplicate:
			slog.WarnContext(
				ctx,
				"album import: track already filled by another file",
				"file",
				file,
				"track.id",
				f.Track.ID,
			)
		case albumimport.Covered:
			slog.InfoContext(ctx, "album import: leaving track's file in place",
				"track.id", f.Track.ID, "file", file)
		}
	}
}

func trackByID(tracks []*ent.Track, id uint32) *ent.Track {
	if i := slices.IndexFunc(tracks, func(t *ent.Track) bool {
		return t.ID == id
	}); i >= 0 {
		return tracks[i]
	}
	return nil
}

// missingTracks counts the album's tracks that hold no file once rows landed,
// cut tracks aside.
func missingTracks(alb *ent.Album, rows []db.AdoptAlbumFile) int {
	filled := map[uint32]struct{}{}
	for _, r := range rows {
		filled[r.TrackID] = struct{}{}
	}
	missing := 0
	for _, t := range alb.Edges.Tracks {
		_, got := filled[t.ID]
		if !got && len(t.Edges.MediaFiles) == 0 && !albumimport.Cut(alb, t) {
			missing++
		}
	}
	return missing
}

// recordAlbumImported files one imported event for the album, however many
// tracks it took: the per-file create hook leaves track files alone, since an
// album is one import from where its owner stands. A pack records one per
// album it filled, against that album.
func (w *Worker) recordAlbumImported(
	ctx context.Context,
	albumID uint32,
	release string,
	pack bool,
	rows []db.AdoptAlbumFile,
) {
	var size int64
	for _, r := range rows {
		size += r.Size
	}
	p := map[string]any{
		"release_title": release,
		"tracks":        len(rows),
		"size_bytes":    size,
	}
	if q := rows[0].Quality; q != "" {
		p["quality"] = q
	}
	if pack {
		p["source"] = "pack"
	}
	if err := events.Record(
		ctx, nil, events.TypeImported, events.ScopeAlbum, albumID, p,
	); err != nil {
		slog.WarnContext(ctx, "album import: record imported event failed",
			"album.id", albumID, "error", err)
	}
}
