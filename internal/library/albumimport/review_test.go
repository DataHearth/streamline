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

var _ = Describe("Review", Label("unit", "albumimport"), func() {
	var alb *ent.Album

	file := func(path, title string, track uint16) File {
		return newFile(path, audiotags.Info{Title: title, Track: track, Disc: 1})
	}
	// row reduces a reviewed file to what the page draws it from.
	type row struct {
		Track uint32
		Match Match
		Aside Aside
		For   uint32
	}
	rows := func(reviewed []Reviewed) map[string]row {
		out := map[string]row{}
		for _, r := range reviewed {
			v := row{Match: r.Match, Aside: r.Aside}
			if r.Track != nil {
				v.Track = r.Track.ID
			}
			if r.For != nil {
				v.For = r.For.ID
			}
			out[r.Path] = v
		}
		return out
	}

	BeforeEach(func() {
		alb = &ent.Album{Title: "Keeper", Monitored: true}
		for i, title := range []string{
			"Initiation", "Eagle Fly Free", "Rise and Fall", "Keeper of the Seven Keys",
		} {
			n := uint32(i + 1)
			alb.Edges.Tracks = append(alb.Edges.Tracks, &ent.Track{
				ID: n, Disc: 1, Position: uint16(n), Title: title, Monitored: true,
			})
		}
	})

	It("places a file by the title it states, near or exact", func() {
		Expect(rows(Review(alb, []File{
			file("1", "Eagle Fly Free", 2),
			file("2", "Rise & Fall", 3),
			file("3", "Keeper of the 7 Keys", 9),
			file("4", "Initation", 1),
		}, Rules{}))).To(Equal(map[string]row{
			"1": {Track: 2, Match: MatchTitle},
			"2": {Track: 3, Match: MatchTitle},
			"3": {Track: 4, Match: MatchTitle},
			"4": {Track: 1, Match: MatchNear},
		}))
	})

	It("leaves a file naming no track aside rather than trust its number", func() {
		Expect(rows(Review(alb, []File{
			file("1", "Savage", 1),
			file("2", "Eagle Fly Free", 2),
		}, Rules{}))).To(Equal(map[string]row{
			"1": {},
			"2": {Track: 2, Match: MatchTitle},
		}))
	})

	It("goes by number when the title says nothing comparable", func() {
		Expect(rows(Review(alb, []File{
			file("1", "", 1),
			file("2", "Track 02", 2),
			file("3", "ライズ・アンド・フォール", 3),
		}, Rules{}))).To(Equal(map[string]row{
			"1": {Track: 1, Match: MatchNumber},
			"2": {Track: 2, Match: MatchNumber},
			"3": {Track: 3, Match: MatchScript},
		}))
	})

	It("keeps one file per track, the one the profile accepts first", func() {
		low := quality.TierHigh
		reviewed := Review(alb, []File{
			file("a.mp3", "Initiation", 1),
			file("b.flac", "Initiation", 1),
			file("c.flac", "Initiation", 1),
		}, Rules{
			Profile: config.MusicQualityProfileEntry{
				Tiers: []string{"lossless"}, Preferred: "lossless",
			},
			Assess: func(path string) Quality {
				if path == "a.mp3" {
					return Quality{Tier: low, Known: true, Probed: true}
				}
				return Quality{Tier: quality.TierLossless, Known: true, Probed: true}
			},
		})
		Expect(rows(reviewed)).To(Equal(map[string]row{
			"a.mp3":  {Aside: AsideDuplicate, For: 1},
			"b.flac": {Track: 1, Match: MatchTitle},
			"c.flac": {Aside: AsideDuplicate, For: 1},
		}))
		Expect(reviewed[0].OutOfProfile).To(BeTrue())
		Expect(reviewed[1].OutOfProfile).To(BeFalse())
	})

	It("says when a file is another version of a track or names a cut one", func() {
		alb.Edges.Tracks[0].Monitored = false
		Expect(rows(Review(alb, []File{
			file("1", "Initiation", 1),
			file("2", "Eagle Fly Free (Live)", 12),
		}, Rules{}))).To(Equal(map[string]row{
			"1": {Aside: AsideUnmonitored, For: 1},
			"2": {Aside: AsideVersion, For: 2},
		}))
	})

	It("names the other album a file is tagged with", func() {
		f := file("1", "Initiation", 1)
		f.Info.Album = "Chameleon"
		Expect(Review(alb, []File{f}, Rules{})[0].OtherAlbum).To(Equal("Chameleon"))
		f.Info.Album = "Keeper"
		Expect(Review(alb, []File{f}, Rules{})[0].OtherAlbum).To(BeEmpty())
	})

	It("does not guess at a title of another album", func() {
		f := file("1", "Initation", 1)
		f.Info.Album = "Chameleon"
		Expect(
			rows(Review(alb, []File{f}, Rules{})),
		).To(Equal(map[string]row{"1": {}}))
	})

	It("says which held file the download was made to replace", func() {
		alb.Edges.Tracks[0].Edges.MediaFiles = []*ent.MediaFile{{Quality: "high"}}
		files := []File{file("1", "Initiation", 1)}
		Expect(Review(alb, files, Rules{})[0].Replaces).To(BeFalse())
		Expect(Review(alb, files, Rules{
			Replace: downloadrecord.ReplaceModeAll,
		})[0].Replaces).To(BeTrue())
	})
})

var _ = Describe("ReplaceTracks", Label("unit", "albumimport"), func() {
	It("replaces the held file of the tracks it names and no other", func() {
		held := func(id uint32) *ent.Track {
			t := &ent.Track{
				ID:        id,
				Disc:      1,
				Position:  uint16(id),
				Title:     "T",
				Monitored: true,
			}
			t.Edges.MediaFiles = []*ent.MediaFile{{Quality: "lossless"}}
			return t
		}
		alb := &ent.Album{Monitored: true}
		alb.Edges.Tracks = []*ent.Track{held(1), held(2)}
		byPath := map[string]*ent.Track{
			"a": alb.Edges.Tracks[0], "b": alb.Edges.Tracks[1],
		}
		p := New(alb, []File{
			newFile("a", audiotags.Info{}), newFile("b", audiotags.Info{}),
		}, Rules{
			ByHand:        true,
			ReplaceTracks: []uint32{2},
			Track:         func(path string) *ent.Track { return byPath[path] },
		})
		Expect(p.Files[0].Outcome).To(Equal(Covered))
		Expect(p.Files[1].Outcome).To(Equal(Placed))
	})
})
