// Package albumimport decides what importing files into an album does: which
// file fills which track, what is left out, and what a person must answer for
// first. The importer acts on the decision and an upload's preview shows it,
// so the two cannot disagree.
package albumimport

import (
	"slices"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/audiotags"
	"github.com/datahearth/streamline/internal/quality"
)

// Quality is what could be established about one source file. Probed says the
// facts were measured rather than read off the extension or the release name:
// only a measurement may hold an import, since a claim cannot contradict
// itself.
type Quality struct {
	Tier   quality.AudioTier
	Known  bool
	Probed bool
	// Measured, and zero for a lossy file: only a lossless one has them.
	BitDepth     uint8
	SampleRateHz uint32
}

// Name is what MediaFile.quality stores: the tier, or empty when it could not
// be established.
func (q Quality) Name() string {
	if !q.Known {
		return ""
	}
	return q.Tier.String()
}

// File is one audio file with its tags, completed from its name
// (library.CompleteTrackInfo).
type File struct {
	Path string
	Info audiotags.Info
}

// Outcome is what the import does with one file.
type Outcome uint8

const (
	// Placed files fill their track.
	Placed Outcome = iota
	// Unmatched files point at no track.
	Unmatched
	// Unmonitored files are for a track cut from a monitored album.
	Unmonitored
	// Duplicate files are for a track an earlier file fills.
	Duplicate
	// Covered files are for a track that keeps the file it holds.
	Covered
)

// Decision is one file, the track it points at (nil when Unmatched) and what
// becomes of it. Quality is assessed only for a file that could fill its track.
type Decision struct {
	File
	Track   *ent.Track
	Outcome Outcome
	Quality Quality
}

// Rules is what the import was asked for.
type Rules struct {
	Replace downloadrecord.ReplaceMode
	Profile config.MusicQualityProfileEntry
	// ByHand says a person put these files on the album, which then fills the
	// tracks cut from it too.
	ByHand bool
	// Track names the track of each file in place of its tags, when someone
	// chose it.
	Track func(path string) *ent.Track
	// Assess establishes a file's quality; nil leaves every file unknown.
	Assess func(path string) Quality
}

// Plan is the decision over every file of one album.
type Plan struct {
	Files []Decision
	// ByTitle says the files' numbers name other titles of the album, so the
	// titles alone placed them.
	ByTitle bool

	album *ent.Album
}

// New binds each file to the track it fills. A track already holding a file is
// left alone unless the rules replace it: ReplaceModeAll takes every track the
// files cover, ReplaceModeUpgrades only those whose held tier the profile lets
// the file beat. Two files never fill one track: the first wins.
func New(alb *ent.Album, files []File, rules Rules) Plan {
	infos := make([]audiotags.Info, 0, len(files))
	for _, f := range files {
		infos = append(infos, f.Info)
	}
	// Decided over the whole release: whether its numbers name the album's
	// tracks.
	matcher := library.NewTrackMatcher(alb.Edges.Tracks, infos)
	plan := Plan{
		Files:   make([]Decision, 0, len(files)),
		ByTitle: rules.Track == nil && !matcher.ByNumber(),
		album:   alb,
	}
	claimed := map[uint32]struct{}{}
	for _, f := range files {
		d := Decision{File: f}
		if rules.Track != nil {
			d.Track = rules.Track(f.Path)
		} else {
			d.Track = matcher.Match(f.Info)
		}
		d.Outcome = rules.decide(alb, &d, claimed)
		if d.Outcome == Placed {
			claimed[d.Track.ID] = struct{}{}
		}
		plan.Files = append(plan.Files, d)
	}
	return plan
}

func (r Rules) decide(
	alb *ent.Album,
	d *Decision,
	claimed map[uint32]struct{},
) Outcome {
	if d.Track == nil {
		return Unmatched
	}
	if !r.ByHand && Cut(alb, d.Track) {
		return Unmonitored
	}
	if _, taken := claimed[d.Track.ID]; taken {
		return Duplicate
	}
	if r.Assess != nil {
		d.Quality = r.Assess(d.Path)
	}
	if len(db.PresentFiles(d.Track.Edges.MediaFiles)) > 0 &&
		!r.replaces(d.Track, d.Quality) {
		return Covered
	}
	return Placed
}

// replaces decides whether an incoming file takes the place of the files its
// track already holds.
func (r Rules) replaces(tr *ent.Track, q Quality) bool {
	switch r.Replace {
	case downloadrecord.ReplaceModeAll:
		return true
	case downloadrecord.ReplaceModeUpgrades:
		have, haveKnown := heldTier(tr)
		return q.Known && r.Profile.Profile().Replaces(have, haveKnown, q.Tier)
	}
	return false
}

// heldTier is the tier of a track's current file, known only when every file
// the track holds names a tier: one unreadable file makes the track neither an
// upgrade target nor an obstacle.
func heldTier(tr *ent.Track) (quality.AudioTier, bool) {
	var (
		worst quality.AudioTier
		first = true
	)
	for _, mf := range tr.Edges.MediaFiles {
		t, ok := quality.ParseAudioTier(mf.Quality)
		if !ok {
			return 0, false
		}
		if first || t < worst {
			worst, first = t, false
		}
	}
	return worst, !first
}

// Cut reports whether tr is left out of a monitored album. Every track of an
// unmonitored album is wanted by whoever imports into it.
func Cut(alb *ent.Album, tr *ent.Track) bool {
	return alb.Monitored && !tr.Monitored
}

// Placed is the files that fill a track.
func (p Plan) Placed() []Decision {
	return p.with(Placed)
}

// Has reports whether a file met the outcome.
func (p Plan) Has(o Outcome) bool {
	return slices.ContainsFunc(p.Files, func(d Decision) bool {
		return d.Outcome == o
	})
}

// Nothing reports an import that ends there: no file fills a track, and there
// is none a person could place. ask says one can be asked, which takes a
// single album.
func (p Plan) Nothing(ask bool) bool {
	if p.Has(Placed) {
		return false
	}
	return !ask || !p.Has(Unmatched) && !p.Has(Duplicate)
}

func (p Plan) with(o Outcome) []Decision {
	var out []Decision
	for _, d := range p.Files {
		if d.Outcome == o {
			out = append(out, d)
		}
	}
	return out
}
