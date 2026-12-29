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
	"github.com/datahearth/streamline/internal/library/albumimport"
	"github.com/datahearth/streamline/internal/library/audiotags"
	"github.com/datahearth/streamline/internal/otelx"
)

// ReleaseFilesView is a release's torrent read against the album before any
// grab: each file with the track its name points at, and every track with
// whether it already holds a file and whether the release seems to carry it.
// A torrent lists names only, where the import reads tags, so a file named for
// no track can still fill one once it is downloaded. An upload's preview is
// given the tags and resolves each file as the import does.
type ReleaseFilesView struct {
	Files  []ReleaseFileView
	Tracks []ReleaseTrackView
	// TracksPending says the album's tracks are not known yet, so nothing could
	// be matched. Only an upload preview sets it.
	TracksPending bool
	// Verdict is set on an upload preview only: names alone do not say what the
	// import will find in a torrent's files.
	Verdict *UploadVerdict
}

// PreviewFile is a file to read against the library before the importer sees
// it. Tags is what its tags state, zero for a torrent's file.
type PreviewFile struct {
	Path string
	Size int64
	Tags audiotags.Info
}

func torrentFiles(files []download.ReleaseFile) []PreviewFile {
	out := make([]PreviewFile, 0, len(files))
	for _, f := range files {
		out = append(out, PreviewFile{Path: f.Path, Size: f.Size})
	}
	return out
}

type ReleaseFileView struct {
	Path string
	Size int64
	// TrackID is the track the file points at; 0 for none, which is every
	// file that is not audio.
	TrackID uint32
	// SuggestedTrackID is the track to offer for a file the verdict doubts; 0
	// for a file in no doubt and for one with none to offer. Only an upload
	// preview sets it.
	SuggestedTrackID uint32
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

	view, _ := albumFilesView(
		a, torrentFiles(files), library.ConvertsWAV(s.prober), albumimport.Rules{},
	)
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

// audioFiles is the files an import would read, with their tags completed the
// way it completes them.
func audioFiles(files []PreviewFile, wav bool) []albumimport.File {
	out := make([]albumimport.File, 0, len(files))
	for _, f := range files {
		if library.IsReleaseAudio(f.Path, wav) {
			out = append(out, albumimport.File{
				Path: f.Path, Info: library.CompleteTrackInfo(f.Tags, f.Path),
			})
		}
	}
	return out
}

// albumFilesView reads a file list against the album's tracks, and returns the
// import's plan for it too.
func albumFilesView(
	a *ent.Album,
	files []PreviewFile,
	wav bool,
	rules albumimport.Rules,
) (*ReleaseFilesView, albumimport.Plan) {
	tracks := a.Edges.Tracks
	plan := albumimport.New(a, audioFiles(files, wav), rules)
	trackOf := make(map[string]uint32, len(plan.Files))
	in := make(map[uint32]bool, len(tracks))
	for _, d := range plan.Files {
		if d.Track != nil {
			trackOf[d.Path] = d.Track.ID
			in[d.Track.ID] = true
		}
	}
	view := &ReleaseFilesView{Files: make([]ReleaseFileView, 0, len(files))}
	for _, f := range files {
		view.Files = append(view.Files, ReleaseFileView{
			Path: f.Path, Size: f.Size, TrackID: trackOf[f.Path],
		})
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
	return view, plan
}
