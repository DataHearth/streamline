package albumimport

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/metadata"
)

// Doubts lists what the files' tags give a person to answer before anything is
// placed. ask says they can answer file by file, which takes a single album: a
// discography pack is held only on an album or a title that clearly differs.
func (p Plan) Doubts(ask bool) []schema.HoldReason {
	placed := p.Placed()
	out := append(albumDoubts(placed, p.album), titleDoubts(placed, ask)...)
	if !ask {
		return out
	}
	out = append(out, p.unplacedDoubts()...)
	return append(out, missingDoubts(placed, p.album)...)
}

// EditionDoubts reports doubts another edition of the album could settle: they
// are about its tracks. Files tagged as another album stay in doubt whatever
// edition it follows, and an album with cut tracks keeps the edition the wanted
// ones were picked on.
func (p Plan) EditionDoubts() bool {
	if slices.ContainsFunc(p.album.Edges.Tracks, func(t *ent.Track) bool {
		return Cut(p.album, t)
	}) {
		return false
	}
	doubts := p.Doubts(true)
	return len(doubts) > 0 &&
		!slices.ContainsFunc(doubts, func(r schema.HoldReason) bool {
			return r.Check == "album"
		})
}

// Fits reports whether the plan's files are exactly an edition's tracks:
// following it would leave no doubt. Every file has to state a title, since a
// number alone fits any edition long enough.
func (p Plan) Fits(edition []metadata.EditionTrack) bool {
	alb := &ent.Album{Title: p.album.Title, Aliases: p.album.Aliases}
	for i, t := range edition {
		alb.Edges.Tracks = append(alb.Edges.Tracks, &ent.Track{
			ID: uint32(i + 1), Title: t.Title, Disc: t.Disc, Position: t.Position,
		})
	}
	files := make([]File, 0, len(p.Files))
	for _, d := range p.Files {
		if !library.TitleComparable(d.Info.Title) {
			return false
		}
		files = append(files, d.File)
	}
	return len(New(alb, files, Rules{}).Doubts(true)) == 0
}

// unplacedDoubts names the files left out for pointing at no track or losing
// one to another file.
func (p Plan) unplacedDoubts() []schema.HoldReason {
	out := make([]schema.HoldReason, 0, len(p.Files))
	for _, d := range p.Files {
		r := schema.HoldReason{File: d.Path, Check: "track", Actual: d.Info.Title}
		switch d.Outcome {
		case Unmatched:
		case Duplicate:
			r.Expected = d.Track.Title
		default:
			continue
		}
		out = append(out, r)
	}
	return out
}

// albumDoubts lists the files tagged as another album. Tracks match by
// tagged number first, so a download of the wrong album fills the right
// album's track slots one for one and would be placed without this. An
// untagged album is no evidence either way.
func albumDoubts(placed []Decision, alb *ent.Album) []schema.HoldReason {
	var out []schema.HoldReason
	for _, f := range placed {
		if f.Info.Album == "" ||
			library.AlbumTitleNamed(f.Info.Album, alb) {
			continue
		}
		out = append(out, schema.HoldReason{
			File:     f.Path,
			Check:    "album",
			Expected: alb.Title,
			Actual:   f.Info.Album,
		})
	}
	return out
}

// titleDoubts lists the files whose title contradicts the track they were
// matched to: another edition's bonus tracks land on the album's by number, and
// the tags would then call one recording another's name. everyFile lists every
// title that differs, a script the comparison cannot read included, for a
// person to answer. Without it, it speaks only when at least half the comparable
// titles agree, since a mostly different list is a translated release whose
// numbers are all there is to go on. A label every file's title ends with
// (library.ReleaseTitleLabel: a live album's "(Live)") contradicts nothing.
func titleDoubts(placed []Decision, everyFile bool) []schema.HoldReason {
	var (
		out             []schema.HoldReason
		agree, compared int
	)
	titles := make([]string, 0, len(placed))
	for _, f := range placed {
		titles = append(titles, library.StripStoreLabel(f.Info.Title))
	}
	label := library.ReleaseTitleLabel(titles)
	for _, f := range placed {
		if !library.TitleComparable(f.Info.Title) ||
			!library.TitleComparable(f.Track.Title) {
			title := strings.TrimSpace(f.Info.Title)
			if everyFile && title != "" &&
				!strings.EqualFold(title, strings.TrimSpace(f.Track.Title)) {
				out = append(out, schema.HoldReason{
					File:     f.Path,
					Check:    "track",
					Expected: f.Track.Title,
					Actual:   f.Info.Title,
				})
			}
			continue
		}
		compared++
		if library.TrackTitleAgrees(f.Track, f.Info.Title) ||
			library.TrackTitleAgrees(
				f.Track,
				library.StripTitleLabel(
					library.StripStoreLabel(f.Info.Title),
					label,
				),
			) {
			agree++
			continue
		}
		out = append(out, schema.HoldReason{
			File:     f.Path,
			Check:    "track",
			Expected: f.Track.Title,
			Actual:   f.Info.Title,
		})
	}
	if !everyFile && 2*agree < compared {
		return nil
	}
	return out
}

// missingDoubts says when the import would leave some of the album's tracks
// with no file. The reason belongs to the album, so it names no file: the
// release may be another edition, and only a person can tell if that is fine.
// A cut track with no file is neither missing nor counted in the total.
func missingDoubts(placed []Decision, alb *ent.Album) []schema.HoldReason {
	filled := make(map[uint32]struct{}, len(placed))
	for _, f := range placed {
		filled[f.Track.ID] = struct{}{}
	}
	empty, total := 0, 0
	for _, t := range alb.Edges.Tracks {
		_, ok := filled[t.ID]
		if !ok && len(t.Edges.MediaFiles) == 0 {
			if Cut(alb, t) {
				continue
			}
			empty++
		}
		total++
	}
	if empty == 0 {
		return nil
	}
	return []schema.HoldReason{{
		Check:    "missing",
		Expected: strconv.Itoa(total),
		Actual:   strconv.Itoa(total - empty),
	}}
}

// TierDoubts lists the measured files whose tier the artist's profile does not
// tick: a "FLAC" that is a 128k transcode, or a 24-bit pack under a profile
// that left hi-res unticked.
func (p Plan) TierDoubts(
	profile config.MusicQualityProfileEntry,
) []schema.HoldReason {
	mp := profile.Profile()
	var out []schema.HoldReason
	for _, f := range p.Placed() {
		if !f.Quality.Probed || !f.Quality.Known || mp.Accepts(f.Quality.Tier) {
			continue
		}
		out = append(out, schema.HoldReason{
			File:     f.Path,
			Check:    "tier",
			Expected: strings.Join(profile.Tiers, "/"),
			Actual:   f.Quality.Tier.String(),
		})
	}
	return out
}

// FolderDoubts lists the folders of a discography pack that name no album of
// the artist and the ones naming an album an earlier folder already took.
// linked is the albums the import fills; all is every album of the artist,
// asked for only when a folder names none of those.
func FolderDoubts(
	dirs []string,
	linked []*ent.Album,
	all func() ([]*ent.Album, error),
) ([]schema.HoldReason, error) {
	var (
		out    []schema.HoldReason
		albums []*ent.Album
		taken  = map[uint32]struct{}{}
	)
	for _, d := range dirs {
		if alb := library.MatchPackDir(d, linked); alb != nil {
			if _, dup := taken[alb.ID]; dup {
				out = append(out, schema.HoldReason{
					File:     d,
					Check:    "folder",
					Expected: alb.Title,
					Actual:   filepath.Base(d),
				})
			}
			taken[alb.ID] = struct{}{}
			continue
		}
		if albums == nil {
			var err error
			if albums, err = all(); err != nil {
				return nil, err
			}
		}
		if library.MatchPackDir(d, albums) == nil {
			out = append(out, schema.HoldReason{
				File: d, Check: "folder", Actual: filepath.Base(d),
			})
		}
	}
	return out, nil
}
