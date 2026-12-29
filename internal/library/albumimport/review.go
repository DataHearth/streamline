package albumimport

import (
	"slices"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/audiotags"
)

// Match is what put a file on its track.
type Match string

const (
	// MatchTitle files state the track's title.
	MatchTitle Match = "title"
	// MatchNear files state a title a small spelling difference away.
	MatchNear Match = "near"
	// MatchNumber files carry the track's number, and no title of their own.
	MatchNumber Match = "number"
	// MatchScript files carry the track's number, and a title written in
	// another script than the track's.
	MatchScript Match = "script"
)

// Aside is why a file that points at a track is not on it.
type Aside string

const (
	// AsideDuplicate files name a track another file fills.
	AsideDuplicate Aside = "duplicate"
	// AsideUnmonitored files name a track cut from the album.
	AsideUnmonitored Aside = "unmonitored"
	// AsideVersion files are another recording of the track: "(Live)".
	AsideVersion Aside = "version"
)

// Reviewed is one file as a person settling the album is shown it: on Track
// for the reason Match gives, or left aside. An aside file that points at a
// track has it in For.
type Reviewed struct {
	File
	Track *ent.Track
	Match Match
	Aside Aside
	For   *ent.Track
	// OtherAlbum is the album the file's tags name when it is not this one.
	OtherAlbum string
	Quality    Quality
	// OutOfProfile says the artist's profile does not tick the file's tier.
	OutOfProfile bool
	// Replaces says the download itself was made to replace the file the track
	// holds.
	Replaces bool
}

// Review lays the files out for a person. It is stricter than New, which
// imports by number a file whose title says something else: such a file is left
// aside, for them to place.
func Review(alb *ent.Album, files []File, rules Rules) []Reviewed {
	infos := make([]audiotags.Info, 0, len(files))
	for _, f := range files {
		infos = append(infos, f.Info)
	}
	matcher := library.NewTrackMatcher(alb.Edges.Tracks, infos)
	profile := rules.Profile.Profile()

	out := make([]Reviewed, len(files))
	for i, f := range files {
		out[i] = Reviewed{File: f}
		if f.Info.Album != "" && !library.AlbumTitleNamed(f.Info.Album, alb) {
			out[i].OtherAlbum = f.Info.Album
		}
		if rules.Assess != nil {
			q := rules.Assess(f.Path)
			out[i].Quality = q
			out[i].OutOfProfile = len(profile.Tiers) > 0 &&
				q.Probed && q.Known && !profile.Accepts(q.Tier)
		}
	}

	taken := map[uint32]bool{}
	place := func(r *Reviewed, t *ent.Track, m Match) {
		switch {
		case Cut(alb, t):
			r.Aside, r.For = AsideUnmonitored, t
		case taken[t.ID]:
			r.Aside, r.For = AsideDuplicate, t
		default:
			taken[t.ID] = true
			r.Track, r.Match = t, m
			r.Replaces = rules.replaces(t, r.Quality)
		}
	}
	settled := func(r *Reviewed) bool { return r.Track != nil || r.Aside != "" }

	// Of two files naming one track the one the profile accepts goes on it.
	for _, rejected := range []bool{false, true} {
		for i := range out {
			if out[i].OutOfProfile != rejected {
				continue
			}
			if t := matcher.Named(out[i].Info); t != nil {
				place(&out[i], t, MatchTitle)
			}
		}
	}
	// A title that only resembles a track's says nothing when the file's tags
	// name another album.
	for i := range out {
		if settled(&out[i]) || out[i].OtherAlbum != "" {
			continue
		}
		free := slices.DeleteFunc(
			slices.Clone(alb.Edges.Tracks),
			func(t *ent.Track) bool { return taken[t.ID] || Cut(alb, t) },
		)
		if t := library.ClosestTrack(free, out[i].Info.Title); t != nil {
			place(&out[i], t, MatchNear)
		}
	}
	for i := range out {
		if settled(&out[i]) {
			continue
		}
		if t := matcher.Numbered(out[i].Info); t != nil {
			m := MatchNumber
			if library.OtherScript(t, out[i].Info.Title) {
				m = MatchScript
			}
			place(&out[i], t, m)
		} else if t := matcher.OtherVersion(out[i].Info); t != nil {
			out[i].Aside, out[i].For = AsideVersion, t
		}
	}
	return out
}
