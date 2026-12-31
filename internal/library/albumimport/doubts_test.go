package albumimport

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/library/audiotags"
	"github.com/datahearth/streamline/internal/metadata"
)

func newFile(path string, info audiotags.Info) File {
	return File{Path: path, Info: info}
}

var _ = Describe("albumDoubts", Label("unit", "albumimport"), func() {
	alb := &ent.Album{Title: "Twoism"}
	file := func(album string) Decision {
		return Decision{
			File: newFile("/dl/"+album+".mp3", audiotags.Info{Album: album}),
		}
	}

	It(
		"holds files tagged as another album and lets the album's own through",
		func() {
			reasons := albumDoubts(
				[]Decision{file("Hi Scores"), file("Twoism"), file("")},
				alb,
			)
			Expect(reasons).To(ConsistOf(schema.HoldReason{
				File:     "/dl/Hi Scores.mp3",
				Check:    "album",
				Expected: "Twoism",
				Actual:   "Hi Scores",
			}))
		},
	)

	It("lets through files tagged with one of the album's other titles", func() {
		episode := &ent.Album{Title: "エピソード", Aliases: []string{"Episode"}}
		Expect(albumDoubts(
			[]Decision{file("Episode"), file("エピソード")}, episode,
		)).To(BeEmpty())
		Expect(albumDoubts([]Decision{file("Stranger")}, episode)).
			To(HaveLen(1))
	})
})

var _ = Describe("titleDoubts", Label("unit", "albumimport"), func() {
	file := func(track, title string) Decision {
		return Decision{
			File:  newFile("/dl/"+title+".flac", audiotags.Info{Title: title}),
			Track: &ent.Track{Title: track},
		}
	}

	It("holds only the bonus tracks another edition swapped in", func() {
		reasons := titleDoubts([]Decision{
			file("Enter the Machine", "Enter The Machine"),
			file("I Am Legend / Out for Blood", "I Am Legend-Out For Blood"),
			file("Heart of Darkness (live in Paris 2004)", "Burning Angel (Live)"),
		}, false)
		Expect(reasons).To(ConsistOf(schema.HoldReason{
			File:     "/dl/Burning Angel (Live).flac",
			Check:    "track",
			Expected: "Heart of Darkness (live in Paris 2004)",
			Actual:   "Burning Angel (Live)",
		}))
	})

	It("accepts a title a release shortens", func() {
		Expect(titleDoubts([]Decision{
			file("The Czar: Usurper / Escape / Martyr / Spiral", "The Czar"),
		}, false)).To(BeEmpty())
	})

	It("accepts a store's label and holds another spelling", func() {
		reasons := titleDoubts([]Decision{
			file("Un élan du cœur", "Un élan de cœur"),
			file("Cardiotonic", "Cardiotonic"),
			file("Dancefloor Bastards", "Dancefloor Bastards [Explicit]"),
		}, true)
		Expect(reasons).To(ConsistOf(schema.HoldReason{
			File:     "/dl/Un élan de cœur.flac",
			Check:    "track",
			Expected: "Un élan du cœur",
			Actual:   "Un élan de cœur",
		}))
	})

	It("sets aside the label every file of a live album carries", func() {
		Expect(titleDoubts([]Decision{
			file("Des milliards", "Des milliards (Live)"),
			file("Comme on vibre", "Comme on vibre (Live)"),
			file("Fluidité", "Fluidité (Live)"),
		}, true)).To(BeEmpty())
	})

	It("lists every title that differs when a person can answer", func() {
		reasons := titleDoubts([]Decision{
			file("Regret", "Regret"),
			file("New Land", "Nouvelle terre"),
			file("Hail the Apocalypse", "後悔"),
			file("後悔", "後悔"),
			file("Intro", ""),
		}, true)
		Expect(reasons).To(HaveLen(2))
		Expect(reasons[0].Actual).To(Equal("Nouvelle terre"))
		Expect(reasons[1].Actual).To(Equal("後悔"))
	})

	It("keeps the numbers of a release whose titles are mostly translated", func() {
		Expect(titleDoubts([]Decision{
			file("Oblivion", "Oubli"),
			file("Divinations", "Divinations"),
			file("Quintessence", "Quintessence (FR)"),
			file("The Last Baron", "Le Dernier Baron"),
			file("Ghost of Karelia", "Fantôme de Carélie"),
		}, false)).To(BeEmpty())
	})

	It("holds at exactly half the titles agreeing", func() {
		Expect(titleDoubts([]Decision{
			file("Oblivion", "Oblivion"),
			file("Divinations", "Something Else"),
		}, false)).To(HaveLen(1))
	})

	It("takes an untagged title as no evidence", func() {
		Expect(titleDoubts([]Decision{
			file("Oblivion", "Oblivion"),
			file("Divinations", ""),
		}, false)).To(BeEmpty())
	})

	It("takes a title in a script it cannot compare as no evidence", func() {
		Expect(titleDoubts([]Decision{
			file("Oblivion", "Oblivion"),
			file("Divinations", "東京"),
			file("東京", "Divinations"),
		}, false)).To(BeEmpty())
	})
})

var _ = Describe("missingDoubts", Label("unit", "albumimport"), func() {
	var alb *ent.Album

	BeforeEach(func() {
		alb = &ent.Album{Monitored: true}
		for id := uint32(1); id <= 4; id++ {
			alb.Edges.Tracks = append(
				alb.Edges.Tracks,
				&ent.Track{ID: id, Monitored: true},
			)
		}
	})
	filled := func(ids ...uint32) []Decision {
		out := make([]Decision, 0, len(ids))
		for _, id := range ids {
			out = append(out, Decision{Track: alb.Edges.Tracks[id-1]})
		}
		return out
	}

	It("leaves a cut track out of the gap and the total", func() {
		alb.Edges.Tracks[3].Monitored = false
		Expect(missingDoubts(filled(1), alb)).To(ConsistOf(
			schema.HoldReason{Check: "missing", Expected: "3", Actual: "1"},
		))
		Expect(missingDoubts(filled(1, 2, 3), alb)).To(BeEmpty())
	})

	It("counts every track of an unmonitored album", func() {
		alb.Monitored = false
		alb.Edges.Tracks[3].Monitored = false
		Expect(missingDoubts(filled(1, 2, 3), alb)).To(ConsistOf(
			schema.HoldReason{Check: "missing", Expected: "4", Actual: "3"},
		))
	})
})

var _ = Describe(
	"the edition the files are of",
	Label("unit", "albumimport"),
	func() {
		album := func(titles ...string) *ent.Album {
			alb := &ent.Album{Title: "Low Tide"}
			for i, title := range titles {
				alb.Edges.Tracks = append(alb.Edges.Tracks, &ent.Track{
					ID: uint32(
						i + 1,
					),
					Disc:     1,
					Position: uint16(i + 1),
					Title:    title,
				})
			}
			return alb
		}
		edition := func(titles ...string) []metadata.EditionTrack {
			out := make([]metadata.EditionTrack, 0, len(titles))
			for i, title := range titles {
				out = append(out, metadata.EditionTrack{
					Disc: 1, Position: uint16(i + 1), Title: title,
				})
			}
			return out
		}
		files := func(titles ...string) []File {
			out := make([]File, 0, len(titles))
			for i, title := range titles {
				out = append(out, newFile("/dl/"+title+".flac", audiotags.Info{
					Disc: 1, Track: uint16(i + 1), Title: title,
				}))
			}
			return out
		}
		deluxe := album("Harbour", "Lantern", "Causeway", "Harbour (Demo)")

		DescribeTable("fits when each file has its track and no track is empty",
			func(tracks []metadata.EditionTrack, fits bool) {
				plan := New(deluxe, files("Harbour", "Lantern", "Causeway"), Rules{})
				Expect(plan.EditionDoubts()).To(BeTrue())
				Expect(plan.Fits(tracks)).To(Equal(fits))
			},
			Entry("the same songs", edition("Harbour", "Lantern", "Causeway"), true),
			Entry("the same songs in another order",
				edition("Causeway", "Harbour", "Lantern"), true),
			Entry("a track more",
				edition("Harbour", "Lantern", "Causeway", "Breakwater"), false),
			Entry("a track fewer", edition("Harbour", "Lantern"), false),
			Entry("as many tracks, another song",
				edition("Harbour", "Lantern", "Breakwater"), false),
			Entry("no track", nil, false),
		)

		It("takes no edition from files that state no title", func() {
			plan := New(deluxe, files("", "", ""), Rules{})
			Expect(
				plan.Fits(edition("Harbour", "Lantern", "Causeway")),
			).To(BeFalse())
		})

		It(
			"has nothing to settle without a doubt, or for another album's files",
			func() {
				same := files("Harbour", "Lantern")
				Expect(
					New(album("Harbour", "Lantern"), same, Rules{}).EditionDoubts(),
				).
					To(BeFalse())
				same[0].Info.Album = "High Water"
				Expect(New(deluxe, same, Rules{}).EditionDoubts()).To(BeFalse())
			},
		)

		It("keeps the edition an album's wanted tracks were picked on", func() {
			picked := album("Harbour", "Lantern", "Harbour (Demo)")
			picked.Monitored = true
			picked.Edges.Tracks[2].Monitored = true
			plan := New(picked, files("Harbour", "Lantern"), Rules{})
			Expect(plan.Doubts(true)).NotTo(BeEmpty())
			Expect(plan.EditionDoubts()).To(BeFalse())
		})
	},
)
