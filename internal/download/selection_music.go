package download

import (
	"slices"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
)

// albumWantedTracks must agree with what albumimport.New places (cut tracks,
// tracks that keep their file), or a selection drops a file the import would
// place.
func albumWantedTracks(
	alb *ent.Album,
	mode downloadrecord.ReplaceMode,
) []*ent.Track {
	var wanted []*ent.Track
	for _, t := range alb.Edges.Tracks {
		if alb.Monitored && !t.Monitored {
			continue
		}
		if mode == downloadrecord.ReplaceModeNone &&
			len(db.PresentFiles(t.Edges.MediaFiles)) > 0 {
			continue
		}
		wanted = append(wanted, t)
	}
	return wanted
}

// albumKeepSet keeps the audio files of the tracks alb wants and nothing else:
// a kept .cue beside part of an album would read as a disc image. Nil means
// take the torrent whole, including when a wanted track matches no file by
// name, because the import matches by tags and may still place it.
func albumKeepSet(
	files []metaFile,
	alb *ent.Album,
	mode downloadrecord.ReplaceMode,
) *pendingSelection {
	wanted := albumWantedTracks(alb, mode)
	if len(wanted) == 0 {
		return nil
	}
	var audio []metaFile
	var paths []string
	for _, f := range files {
		if library.IsReleaseAudio(f.Path, true) {
			audio = append(audio, f)
			paths = append(paths, f.Path)
		}
	}
	matcher := library.NewTrackMatcherByName(alb.Edges.Tracks, paths)

	found := make(map[*ent.Track]bool, len(wanted))
	sel := &pendingSelection{}
	for _, f := range audio {
		t := matcher.Match(library.TrackInfoFromName(f.Path))
		if t == nil || !slices.Contains(wanted, t) {
			continue
		}
		found[t] = true
		sel.files = append(sel.files, f.Index)
		sel.bytes += f.Size
	}
	if len(found) < len(wanted) || len(sel.files) == len(audio) {
		return nil
	}
	return sel
}

// packKeepSet keeps, for each folder matching a linked album, that album's
// keep-set, or the whole folder's audio when the album cannot be narrowed. A
// folder whose album has tracks but wants none keeps nothing: it is already
// imported. A folder whose album has no tracks is counted and taken whole. The
// count is how many folders matched an album that wants something: a nil
// selection with a non-zero count takes the torrent whole, with a zero count
// nothing in it is wanted.
func packKeepSet(
	files []metaFile,
	albums []*ent.Album,
	mode downloadrecord.ReplaceMode,
) (*pendingSelection, int) {
	var dirs []string
	groups := map[string][]metaFile{}
	audio := 0
	for _, f := range files {
		if !library.IsReleaseAudio(f.Path, true) {
			continue
		}
		audio++
		dir := library.PackAlbumDir(f.Path)
		if _, ok := groups[dir]; !ok {
			dirs = append(dirs, dir)
		}
		groups[dir] = append(groups[dir], f)
	}

	sel := &pendingSelection{}
	matched := 0
	for _, dir := range dirs {
		alb := library.MatchPackDir(dir, albums)
		if alb == nil {
			continue
		}
		if len(alb.Edges.Tracks) > 0 && len(albumWantedTracks(alb, mode)) == 0 {
			continue
		}
		matched++
		if part := albumKeepSet(groups[dir], alb, mode); part != nil {
			sel.files = append(sel.files, part.files...)
			sel.bytes += part.bytes
			continue
		}
		for _, f := range groups[dir] {
			sel.files = append(sel.files, f.Index)
			sel.bytes += f.Size
		}
	}
	if matched == 0 || len(sel.files) == audio {
		return nil, matched
	}
	slices.Sort(sel.files)
	return sel, matched
}
