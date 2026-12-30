package albumimport

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/library/audiotags"
	"github.com/datahearth/streamline/internal/quality"
)

var _ = Describe("replaces", Label("unit", "albumimport"), func() {
	profile := config.MusicQualityProfileEntry{
		Name:           "p",
		Tiers:          []string{"hires", "lossless", "high"},
		Preferred:      "lossless",
		UpgradeAllowed: true,
	}
	track := func(quality ...string) *ent.Track {
		tr := &ent.Track{}
		for _, q := range quality {
			tr.Edges.MediaFiles = append(
				tr.Edges.MediaFiles,
				&ent.MediaFile{Quality: q},
			)
		}
		return tr
	}
	rules := func(mode downloadrecord.ReplaceMode) Rules {
		return Rules{Replace: mode, Profile: profile}
	}
	incoming := func(tier string) Quality {
		t, ok := quality.ParseAudioTier(tier)
		return Quality{Tier: t, Known: ok}
	}

	It("takes every covered track in replace mode all", func() {
		Expect(
			rules(
				downloadrecord.ReplaceModeAll,
			).replaces(track("lossless"), incoming("high")),
		).To(BeTrue())
	})

	It("leaves a covered track alone with no replace mode", func() {
		Expect(
			rules(
				downloadrecord.ReplaceModeNone,
			).replaces(track("high"), incoming("lossless")),
		).To(BeFalse())
	})

	It("upgrades a track only when the incoming tier beats its own", func() {
		up := rules(downloadrecord.ReplaceModeUpgrades)
		Expect(
			up.replaces(track("high"), incoming("lossless")),
		).To(BeTrue())
		Expect(
			up.replaces(track("high"), incoming("high")),
		).To(BeFalse())
		Expect(
			up.replaces(track("lossless"), incoming("hires")),
		).To(BeFalse())
	})

	It("neither upgrades nor blocks on a held file of unknown tier", func() {
		up := rules(downloadrecord.ReplaceModeUpgrades)
		Expect(
			up.replaces(track(""), incoming("lossless")),
		).To(BeFalse())
		Expect(
			up.replaces(track("high", ""), incoming("lossless")),
		).To(BeFalse())
	})

	It("compares against the worst file a track holds", func() {
		up := rules(downloadrecord.ReplaceModeUpgrades)
		Expect(
			up.replaces(track("lossless", "high"), incoming("lossless")),
		).
			To(BeTrue())
	})
})

var _ = Describe("New", Label("unit", "albumimport"), func() {
	var alb *ent.Album
	file := func(path, title string, track uint16) File {
		return File{Path: path, Info: audiotags.Info{Title: title, Track: track}}
	}
	outcomes := func(p Plan) map[string]Outcome {
		out := map[string]Outcome{}
		for _, d := range p.Files {
			out[d.Path] = d.Outcome
		}
		return out
	}

	BeforeEach(func() {
		alb = &ent.Album{Title: "Life", Monitored: true}
		for i, title := range []string{"Stop", "Nothing", "Bitch", "Jenny"} {
			alb.Edges.Tracks = append(alb.Edges.Tracks, &ent.Track{
				ID: uint32(i + 1), Title: title, Disc: 1,
				Position: uint16(i + 1), Monitored: true,
			})
		}
	})

	It("says what becomes of each file", func() {
		alb.Edges.Tracks[1].Monitored = false
		alb.Edges.Tracks[2].Edges.MediaFiles = []*ent.MediaFile{{Path: "/m/3.flac"}}
		files := []File{
			file("1.flac", "Stop", 1),
			file("1 copy.flac", "Stop", 1),
			file("2.flac", "Nothing", 2),
			file("3.flac", "Bitch", 3),
			file("x.flac", "Unknown", 0),
		}

		Expect(outcomes(New(alb, files, Rules{}))).To(Equal(map[string]Outcome{
			"1.flac": Placed, "1 copy.flac": Duplicate, "2.flac": Unmonitored,
			"3.flac": Covered, "x.flac": Unmatched,
		}))
		Expect(outcomes(New(alb, files, Rules{
			ByHand: true, Replace: downloadrecord.ReplaceModeAll,
		}))).To(Equal(map[string]Outcome{
			"1.flac": Placed, "1 copy.flac": Duplicate, "2.flac": Placed,
			"3.flac": Placed, "x.flac": Unmatched,
		}))
	})

	It("asks about unplaced files only where a person can place them", func() {
		p := New(alb, []File{file("x.flac", "Unknown", 0)}, Rules{})
		Expect(p.Nothing(true)).To(BeFalse())
		Expect(p.Nothing(false)).To(BeTrue())
		Expect(p.Doubts(true)).NotTo(BeEmpty())
		Expect(p.Doubts(false)).To(BeEmpty())
	})
})

var _ = Describe("Suggestions", Label("unit", "albumimport"), func() {
	var alb *ent.Album

	file := func(path, title string, track uint16) File {
		return newFile(path, audiotags.Info{Title: title, Track: track, Disc: 1})
	}
	suggest := func(replace downloadrecord.ReplaceMode, files ...File) map[string]uint32 {
		p := New(alb, files, Rules{ByHand: true, Replace: replace})
		out := map[string]uint32{}
		for path, t := range p.Suggestions(p.Doubts(true)) {
			out[path] = t.ID
		}
		return out
	}

	BeforeEach(func() {
		alb = &ent.Album{Title: "Legacy"}
		for i, title := range []string{
			"Born on Judgment Day", "Pleasure Drone", "Shade in the Shadow",
		} {
			n := uint8(i + 1)
			alb.Edges.Tracks = append(alb.Edges.Tracks, &ent.Track{
				ID: uint32(n), Disc: 1, Position: uint16(n), Title: title,
			})
		}
	})

	It("offers the empty track an unplaced file nearly names", func() {
		Expect(suggest(downloadrecord.ReplaceModeNone,
			file("a.flac", "Born on Judgment Day", 1),
			file("b.flac", "Pleasure Drone", 2),
			file("c.flac", "Shade in the Shadwo", 0),
		)).To(Equal(map[string]uint32{"c.flac": 3}))
	})

	It("offers nothing for a second file of a filled track", func() {
		Expect(suggest(downloadrecord.ReplaceModeNone,
			file("a.flac", "Born on Judgment Day", 1),
			file("b.flac", "Born on Judgment Day", 1),
		)).To(BeEmpty())
	})

	It("offers the track a title names over the one its number does", func() {
		Expect(suggest(downloadrecord.ReplaceModeNone,
			file("a.flac", "Born on Judgment Day", 1),
			file("b.flac", "Shade in the Shadow", 2),
		)).To(Equal(map[string]uint32{"b.flac": 3}))
	})

	It("offers the numbered track to a title it cannot place", func() {
		Expect(suggest(downloadrecord.ReplaceModeNone,
			file("a.flac", "Un autre titre", 2),
		)).To(Equal(map[string]uint32{"a.flac": 2}))
	})

	It("offers a track holding a file only when it is replaced", func() {
		alb.Edges.Tracks[2].Edges.MediaFiles = []*ent.MediaFile{{ID: 1}}
		lost := file("c.flac", "Shade in the Shadwo", 0)
		Expect(suggest(downloadrecord.ReplaceModeNone, lost)).To(BeEmpty())
		Expect(suggest(downloadrecord.ReplaceModeAll, lost)).
			To(Equal(map[string]uint32{"c.flac": 3}))
	})
})
