package music

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/albumimport"
	"github.com/datahearth/streamline/internal/otelx"
)

// DiscographyFilesView is a discography pack's torrent read against the
// artist before any grab, the way the pack import will read it: audio files
// grouped by album folder, each folder matched by title (and year) to one of
// the albums the grab would link, then each file to a track by its name.
type DiscographyFilesView struct {
	Files []PackFileView
	// Folders is every folder holding audio, in the torrent's order.
	Folders []PackFolderView
	// Albums is what the grab would link: monitored, released, hydrated and
	// still waiting (wanted, paused or failed). Empty means the grab would be
	// refused, since a pack fills nothing else.
	Albums []PackAlbumView
	// Verdict is set on an upload preview only, as ReleaseFilesView's is.
	Verdict *UploadVerdict
}

type PackFileView struct {
	Path    string
	Size    int64
	AlbumID uint32
	TrackID uint32
}

type PackFolderView struct {
	Path string
	// AlbumID is the artist's album the folder names, 0 for none.
	AlbumID uint32
	// Waiting says the import will fill it: the album is one the grab links.
	// A folder naming an album that is complete or not monitored is skipped.
	Waiting bool
}

type PackAlbumView struct {
	ID     uint32
	Title  string
	Year   int
	Tracks []ReleaseTrackView
	// InRelease says a folder of the pack names the album.
	InRelease bool
}

// ArtistPackFiles lists a discography pack's files against the artist's
// albums. One request to the indexer, for the .torrent; a magnet answers
// download.ErrFileListUnavailable. Folder to album is the importer's own
// rule (library.MatchPackDir), so it says which albums the import fills;
// file to track reads names where the import reads tags, so that half is a
// preview.
func (s *Service) ArtistPackFiles(
	ctx context.Context,
	artistID uint32,
	result indexer.SearchResult,
) (*DiscographyFilesView, error) {
	ctx, span := tracer.Start(ctx, "music.artist_pack_files",
		trace.WithAttributes(
			attribute.Int("artist.id", int(artistID)),
			attribute.String("release.title", result.Title),
		))
	defer span.End()

	art, err := s.db.FindArtistByID(ctx, artistID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, notFound(err))
	}
	waiting, err := s.db.ListPackAlbums(ctx, artistID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	files, err := s.download.ReleaseFiles(ctx, result)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}

	// The tree carries tracks and files; the waiting list says which albums
	// the grab links, and so which the import matches folders against.
	all := db.ArtistAlbums(art)
	byID := make(map[uint32]*ent.Album, len(all))
	for _, a := range all {
		byID[a.ID] = a
	}
	linked := make([]*ent.Album, 0, len(waiting))
	for _, w := range waiting {
		if a, ok := byID[w.ID]; ok {
			linked = append(linked, a)
		}
	}

	view, _ := packFilesView(
		linked,
		all,
		torrentFiles(files),
		library.ConvertsWAV(s.prober),
		albumimport.Rules{},
	)
	span.SetAttributes(
		attribute.Int("files", len(view.Files)),
		attribute.Int("folders", len(view.Folders)),
		attribute.Int("albums.linked", len(linked)),
		attribute.Int("albums.named", countNamed(view.Albums)),
	)
	return view, nil
}

func countNamed(albums []PackAlbumView) int {
	n := 0
	for _, a := range albums {
		if a.InRelease {
			n++
		}
	}
	return n
}

// packFilesView reads a file list against the albums a folder may name:
// linked are the ones an import would fill, all every album of the artist. It
// returns the import's plan of each folder it would fill too.
func packFilesView(
	linked, all []*ent.Album,
	files []PreviewFile,
	wav bool,
	rules albumimport.Rules,
) (*DiscographyFilesView, map[string]albumimport.Plan) {
	byID := make(map[uint32]*ent.Album, len(all))
	for _, a := range all {
		byID[a.ID] = a
	}
	view := &DiscographyFilesView{Files: make([]PackFileView, 0, len(files))}

	// Each folder is one album import, planned over its own files.
	byDir := map[string][]albumimport.File{}
	named := map[uint32]bool{}
	for _, f := range audioFiles(files, wav) {
		dir := library.PackAlbumDir(f.Path)
		if _, seen := byDir[dir]; !seen {
			pf := PackFolderView{Path: dir}
			if a := library.MatchPackDir(dir, linked); a != nil {
				pf.AlbumID, pf.Waiting = a.ID, true
				named[a.ID] = true
			} else if a := library.MatchPackDir(dir, all); a != nil {
				pf.AlbumID = a.ID
			}
			view.Folders = append(view.Folders, pf)
		}
		byDir[dir] = append(byDir[dir], f)
	}

	plans := map[string]albumimport.Plan{}
	target := map[string]PackFileView{}
	in := map[uint32]bool{}
	for _, pf := range view.Folders {
		if !pf.Waiting {
			continue
		}
		plan := albumimport.New(byID[pf.AlbumID], byDir[pf.Path], rules)
		plans[pf.Path] = plan
		for _, d := range plan.Files {
			fv := PackFileView{AlbumID: pf.AlbumID}
			if d.Track != nil {
				fv.TrackID = d.Track.ID
				in[d.Track.ID] = true
			}
			target[d.Path] = fv
		}
	}
	for _, f := range files {
		fv := target[f.Path]
		fv.Path, fv.Size = f.Path, f.Size
		view.Files = append(view.Files, fv)
	}

	view.Albums = make([]PackAlbumView, 0, len(linked))
	for _, a := range linked {
		av := PackAlbumView{ID: a.ID, Title: a.Title, InRelease: named[a.ID]}
		if a.ReleaseDate != nil {
			av.Year = a.ReleaseDate.Year()
		}
		for _, t := range a.Edges.Tracks {
			av.Tracks = append(av.Tracks, releaseTrack(a, t, in[t.ID]))
		}
		view.Albums = append(view.Albums, av)
	}
	return view, plans
}
