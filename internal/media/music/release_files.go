package music

import (
	"cmp"
	"context"
	"slices"

	"github.com/datahearth/streamline/internal/db"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/otelx"
)

// ReleaseFilesView is a release's torrent read against the album before any
// grab: each file with the track its name points at, and every track with
// whether it already holds a file and whether the release seems to carry it.
// It reads names, where the import reads tags, so it is a preview: a file
// named for no track can still fill one once its tags are read.
type ReleaseFilesView struct {
	Files  []ReleaseFileView
	Tracks []ReleaseTrackView
	// TracksPending says the album's tracks are not known yet, so nothing could
	// be matched. Only an upload preview sets it.
	TracksPending bool
}

type ReleaseFileView struct {
	Path string
	Size int64
	// TrackID is the track the file's name points at; 0 for none, which is
	// every file that is not audio.
	TrackID uint32
}

type ReleaseTrackView struct {
	ID        uint32
	Disc      uint8
	Position  uint16
	Title     string
	HasFile   bool
	InRelease bool
	// Monitored is false only for a track cut from a monitored album, the
	// one case the import leaves a track out.
	Monitored bool
}

func releaseTrack(a *ent.Album, t *ent.Track, inRelease bool) ReleaseTrackView {
	return ReleaseTrackView{
		ID:        t.ID,
		Disc:      t.Disc,
		Position:  t.Position,
		Title:     t.Title,
		HasFile:   len(db.PresentFiles(t.Edges.MediaFiles)) > 0,
		InRelease: inRelease,
		Monitored: !a.Monitored || t.Monitored,
	}
}

// AlbumReleaseFiles lists the files of one release of the album and maps them
// onto its tracks. It costs one request to the indexer, for the .torrent; a
// magnet answers download.ErrFileListUnavailable.
func (s *Service) AlbumReleaseFiles(
	ctx context.Context,
	albumID uint32,
	result indexer.SearchResult,
) (*ReleaseFilesView, error) {
	ctx, span := tracer.Start(ctx, "music.album_release_files",
		trace.WithAttributes(
			attribute.Int("album.id", int(albumID)),
			attribute.String("release.title", result.Title),
		))
	defer span.End()

	a, err := s.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, albumNotFound(err))
	}
	files, err := s.download.ReleaseFiles(ctx, result)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}

	view := albumFilesView(a, files, library.ConvertsWAV(s.prober))
	span.SetAttributes(
		attribute.Int("files", len(view.Files)),
		attribute.Int("tracks_matched", countInRelease(view.Tracks)),
	)
	return view, nil
}

func countInRelease(tracks []ReleaseTrackView) int {
	n := 0
	for _, t := range tracks {
		if t.InRelease {
			n++
		}
	}
	return n
}

// albumFilesView reads a plain file list against the album's tracks.
func albumFilesView(
	a *ent.Album,
	files []download.ReleaseFile,
	wav bool,
) *ReleaseFilesView {
	tracks := a.Edges.Tracks
	var audio []string
	for _, f := range files {
		if library.IsReleaseAudio(f.Path, wav) {
			audio = append(audio, f.Path)
		}
	}
	// The importer's own decision, made over the whole release.
	matcher := library.NewTrackMatcherByName(tracks, audio)
	in := make(map[uint32]bool, len(tracks))
	view := &ReleaseFilesView{Files: make([]ReleaseFileView, 0, len(files))}
	for _, f := range files {
		fv := ReleaseFileView{Path: f.Path, Size: f.Size}
		if library.IsReleaseAudio(f.Path, wav) {
			if t := matcher.MatchByName(f.Path); t != nil {
				fv.TrackID = t.ID
				in[t.ID] = true
			}
		}
		view.Files = append(view.Files, fv)
	}
	view.Tracks = make([]ReleaseTrackView, 0, len(tracks))
	for _, t := range tracks {
		view.Tracks = append(view.Tracks, releaseTrack(a, t, in[t.ID]))
	}
	slices.SortFunc(view.Tracks, func(x, y ReleaseTrackView) int {
		return cmp.Or(
			cmp.Compare(x.Disc, y.Disc),
			cmp.Compare(x.Position, y.Position),
		)
	})
	return view
}
