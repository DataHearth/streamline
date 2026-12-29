package library

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	mockffmpeg "github.com/datahearth/streamline/internal/ffmpeg/mocks"
	"github.com/datahearth/streamline/internal/library/audiotags"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("TrackInfoFromName", Label("unit", "library"), func() {
	DescribeTable("disc, track and title",
		func(p string, disc uint8, track uint16, title string) {
			info := TrackInfoFromName(p)
			Expect(info.Disc).To(Equal(disc), "disc")
			Expect(info.Track).To(Equal(track), "track")
			Expect(info.Title).To(Equal(title), "title")
		},
		Entry("number then title",
			"Avatar - Feathers & Flesh (2016)/03 - Black Waters.flac",
			uint8(0), uint16(3), "Black Waters"),
		Entry("dotted number",
			"Album/07. House of Eternal Hunt.flac",
			uint8(0), uint16(7), "House of Eternal Hunt"),
		Entry("number, artist, title",
			"Album/03 - Avatar - Black Waters.mp3",
			uint8(0), uint16(3), "Black Waters"),
		Entry("artist, album, number, title",
			"Album/Avatar - Feathers & Flesh - 11 - Night Never Ends.flac",
			uint8(0), uint16(11), "Night Never Ends"),
		Entry("disc folder",
			"Album/CD2/04 - Title.flac", uint8(2), uint16(4), "Title"),
		Entry("disc-track prefix",
			"Album/2-05 Title.flac", uint8(2), uint16(5), "Title"),
		Entry("three digits are disc and track",
			"Album/105 - Title.flac", uint8(1), uint16(5), "Title"),
		Entry("windows separators",
			`Album\CD1\01 - Title.flac`, uint8(1), uint16(1), "Title"),
		Entry("no number",
			"Album/Title.flac", uint8(0), uint16(0), "Title"),
		Entry("a year is not a track number",
			"Album/1984.flac", uint8(0), uint16(0), "1984"),
	)
})

var _ = Describe("ReadTrackInfo", Label("unit", "library"), func() {
	copyFixture := func(fixture, name string) string {
		GinkgoHelper()
		data, err := os.ReadFile(filepath.Join("audiotags", "testdata", fixture))
		Expect(err).NotTo(HaveOccurred())
		p := filepath.Join(GinkgoT().TempDir(), "CD2", name)
		Expect(os.MkdirAll(filepath.Dir(p), 0o755)).To(Succeed())
		Expect(os.WriteFile(p, data, 0o600)).To(Succeed())
		return p
	}

	It("reads an untagged file's disc, number and title off its path", func() {
		info, err := ReadTrackInfo(
			copyFixture("untagged.mp3", "7 - Gotta Get Away.mp3"),
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Disc).To(Equal(uint8(2)))
		Expect(info.Track).To(Equal(uint16(7)))
		Expect(info.Title).To(Equal("Gotta Get Away"))
	})

	It("fills only the fields the tags lack", func() {
		p := copyFixture("untagged.mp3", "7 - Name Title.mp3")
		Expect(audiotags.Write(p, audiotags.Tags{
			audiotags.KeyTitle: {"Tag Title"},
		}, audiotags.Policy{})).To(Succeed())
		info, err := ReadTrackInfo(p)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Title).To(Equal("Tag Title"))
		Expect(info.Track).To(Equal(uint16(7)))
	})
})

var _ = Describe("MatchTrack", Label("unit", "library"), func() {
	tracks := []*ent.Track{
		{ID: 1, Disc: 1, Position: 1, Title: "Eternal Rains Will Come"},
		{ID: 2, Disc: 1, Position: 2, Title: "Goblin"},
		{ID: 3, Disc: 1, Position: 3, Title: "葬送"},
	}

	It("matches a title read off a file name past its punctuation", func() {
		// "C1 - Goblin..flac": no tags, no track number, a trailing period.
		Expect(MatchTrack(tracks, audiotags.Info{Title: "Goblin."}).ID).
			To(Equal(uint32(2)))
		Expect(
			MatchTrack(tracks, audiotags.Info{Title: "eternal rains will come."}).ID,
		).
			To(Equal(uint32(1)))
	})

	It("still matches a title no normalization can read, when it is exact", func() {
		Expect(
			MatchTrack(tracks, audiotags.Info{Title: "葬送"}).ID,
		).To(Equal(uint32(3)))
	})

	It("matches nothing for another title", func() {
		Expect(MatchTrack(tracks, audiotags.Info{Title: "Goblins"})).To(BeNil())
	})
})

var _ = Describe("CompleteTrackInfo", Label("unit", "library"), func() {
	It("keeps what the tags state and takes the rest from the path", func() {
		Expect(CompleteTrackInfo(
			audiotags.Info{Title: "Stop"}, "CD2/04 - Other (Album Version).flac",
		)).To(Equal(audiotags.Info{Title: "Stop", Track: 4, Disc: 2}))
		full := audiotags.Info{Title: "Stop", Track: 7, Disc: 1}
		Expect(CompleteTrackInfo(full, "CD2/04 - Other.flac")).To(Equal(full))
	})
})

var _ = Describe("TrackMatcher", Label("unit", "library"), func() {
	album := []*ent.Track{
		{ID: 1, Disc: 1, Position: 1, Title: "Regret"},
		{ID: 2, Disc: 1, Position: 2, Title: "House of Eternal Hunt"},
		{ID: 3, Disc: 1, Position: 3, Title: "The Eagle Has Landed"},
		{ID: 4, Disc: 1, Position: 4, Title: "New Land"},
		{ID: 5, Disc: 2, Position: 1, Title: "Intro"},
		{ID: 6, Disc: 2, Position: 2, Title: "Hail the Apocalypse"},
	}

	It("trusts numbers that name the album's titles", func() {
		m := NewTrackMatcherByName(album, []string{
			"CD1/01 Regret.flac", "CD1/02 House Of Eternal Hunt.flac",
			"CD1/03 The Eagle Has Landed (Remastered).flac", "CD1/04 Track 4.flac",
		})
		Expect(m.ByNumber()).To(BeTrue())
		Expect(
			m.Match(TrackInfoFromName("CD1/04 Track 4.flac")).ID,
		).To(Equal(uint32(4)))
	})

	It("matches by title when the numbers name other titles", func() {
		// Feathers & Flesh (In His Own Words): an interlude before each song.
		files := []string{
			"CD1/01 An Ancient Old Tale.flac", "CD1/02 Regret.flac",
			"CD1/03 Each Feather A Blade.flac", "CD1/04 House Of Eternal Hunt.flac",
			"CD2/01 Wickedly They Play.flac", "CD2/02 New Land.flac",
		}
		m := NewTrackMatcherByName(album, files)
		Expect(m.ByNumber()).To(BeFalse())
		Expect(
			m.Match(TrackInfoFromName("CD1/01 An Ancient Old Tale.flac")),
		).To(BeNil())
		Expect(
			m.Match(TrackInfoFromName("CD1/02 Regret.flac")).ID,
		).To(Equal(uint32(1)))
		Expect(
			m.Match(TrackInfoFromName("CD1/04 House Of Eternal Hunt.flac")).ID,
		).To(Equal(uint32(2)))
		Expect(
			m.Match(TrackInfoFromName("CD2/02 New Land.flac")).ID,
		).To(Equal(uint32(4)))
		Expect(
			m.Match(TrackInfoFromName("CD2/01 Wickedly They Play.flac")),
		).To(BeNil())
	})

	It("prefers the file's disc when a title appears twice", func() {
		tracks := []*ent.Track{
			{ID: 1, Disc: 1, Position: 3, Title: "Hail the Apocalypse"},
			{ID: 2, Disc: 2, Position: 2, Title: "Hail the Apocalypse"},
			{ID: 3, Disc: 1, Position: 1, Title: "Regret"},
		}
		m := NewTrackMatcher(tracks, []audiotags.Info{
			{Disc: 1, Track: 1, Title: "Hail the Apocalypse"},
			{Disc: 1, Track: 3, Title: "Regret"},
		})
		Expect(m.ByNumber()).To(BeFalse())
		Expect(m.Match(audiotags.Info{Disc: 2, Title: "Hail the Apocalypse"}).ID).
			To(Equal(uint32(2)))
		Expect(m.Match(audiotags.Info{Title: "Hail the Apocalypse"}).ID).
			To(Equal(uint32(1)))
	})

	It("suggests the track a file names over the one its number reaches", func() {
		m := NewTrackMatcher(album, nil)
		Expect(m.Suggest(audiotags.Info{Disc: 1, Track: 3, Title: "New Land"}).ID).
			To(Equal(uint32(4)))
		Expect(m.Suggest(audiotags.Info{Disc: 1, Track: 3, Title: "Bonus Song"}).ID).
			To(Equal(uint32(3)))
		Expect(
			m.Suggest(
				audiotags.Info{
					Disc:  1,
					Track: 3,
					Title: "The Eagle Has Landed (Remastered)",
				},
			).ID,
		).To(Equal(uint32(3)))
		Expect(m.Suggest(audiotags.Info{Title: "Bonus Song"})).To(BeNil())
	})

	It("trusts numbers whose titles name no track of the album", func() {
		m := NewTrackMatcher(album, []audiotags.Info{
			{Disc: 1, Track: 1, Title: "Regret (version française)"},
			{Disc: 1, Track: 2, Title: "Maison de la chasse éternelle"},
			{Disc: 1, Track: 3, Title: "L'aigle a atterri"},
		})
		Expect(m.ByNumber()).To(BeTrue())
	})

	It("does not count a title in another script as a disagreement", func() {
		m := NewTrackMatcher(album, []audiotags.Info{
			{Disc: 1, Track: 1, Title: "後悔"},
			{Disc: 1, Track: 2, Title: "永遠の狩りの家"},
		})
		Expect(m.ByNumber()).To(BeTrue())
	})
})

var _ = Describe("TrackMatcher labels", Label("unit", "library"), func() {
	It("leaves a misspelt title to the metadata to fix", func() {
		// Sidilarsen's "Que la lumière soit": the release spells track 7 "Un
		// Élan De Coeur" where MusicBrainz has "Un élan du cœur". The ligature
		// and the accents fold; "de" for "du" is MusicBrainz's to correct.
		album := []*ent.Track{
			{ID: 1, Disc: 1, Position: 1, Title: "Deuxième vie"},
			{ID: 7, Disc: 1, Position: 7, Title: "Un élan du cœur"},
		}
		m := NewTrackMatcherByName(album, []string{
			"Sidilarsen - Deuxième Vie.flac",
			"Sidilarsen - Un Élan Du Coeur.flac",
			"Sidilarsen - Un Élan De Coeur.flac",
		})
		Expect(m.Match(TrackInfoFromName("Sidilarsen - Un Élan Du Coeur.flac")).ID).
			To(Equal(uint32(7)))
		Expect(
			m.Match(TrackInfoFromName("Sidilarsen - Un Élan De Coeur.flac")),
		).To(BeNil())
		Expect(TrackTitleAgrees(album[1], "Un élan de cœur")).To(BeFalse())
	})

	It("sets aside a store's label", func() {
		tracks := []*ent.Track{
			{ID: 1, Disc: 1, Position: 1, Title: "Go Fast"},
			{ID: 2, Disc: 1, Position: 2, Title: "Cardiotonic"},
			{ID: 3, Disc: 1, Position: 3, Title: "Dancefloor Bastards"},
		}
		m := NewTrackMatcher(tracks, []audiotags.Info{
			{Title: "Cardiotonic"},
			{Title: "Go Fast (Clean Version)"},
			{Title: "Dancefloor Bastards [Explicit]"},
		})
		Expect(
			m.Match(audiotags.Info{Title: "Dancefloor Bastards [Explicit]"}).ID,
		).To(Equal(uint32(3)))
		Expect(m.Match(audiotags.Info{Title: "Go Fast (Clean Version)"}).ID).
			To(Equal(uint32(1)))
	})

	It("sets aside a store's album version label", func() {
		tracks := []*ent.Track{
			{ID: 3, Disc: 1, Position: 3, Title: "Nothing (Why)"},
			{ID: 4, Disc: 1, Position: 4, Title: "Stop"},
			{ID: 7, Disc: 1, Position: 7, Title: "What About…"},
			{ID: 9, Disc: 1, Position: 9, Title: "Jenny’s Cryin’"},
			{ID: 15, Disc: 1, Position: 15, Title: "Stop (radio edit)"},
		}
		m := NewTrackMatcherByName(tracks, []string{
			"Dope - Nothing (Why) (Album Version).flac",
			"Dope - Stop (Album Version).flac",
			"Dope - What About... (Album Version).flac",
			"Dope - Jenny's Cryin' (Album Version).flac",
			"Dope - Stop (Radio Edit).flac",
		})
		for name, id := range map[string]uint32{
			"Dope - Nothing (Why) (Album Version).flac":  3,
			"Dope - Stop (Album Version).flac":           4,
			"Dope - What About... (Album Version).flac":  7,
			"Dope - Jenny's Cryin' (Album Version).flac": 9,
			"Dope - Stop (Radio Edit).flac":              15,
		} {
			t := m.Match(TrackInfoFromName(name))
			Expect(t).NotTo(BeNil(), name)
			Expect(t.ID).To(Equal(id), name)
		}
	})

	It("prefers a track titled as the album version over the bare one", func() {
		tracks := []*ent.Track{
			{ID: 1, Disc: 1, Position: 1, Title: "Stop"},
			{ID: 2, Disc: 1, Position: 2, Title: "Stop (album version)"},
		}
		m := NewTrackMatcherByName(tracks, []string{
			"Stop.flac", "Stop (Album Version).flac",
		})
		Expect(m.Match(TrackInfoFromName("Stop.flac")).ID).To(Equal(uint32(1)))
		Expect(m.Match(TrackInfoFromName("Stop (Album Version).flac")).ID).
			To(Equal(uint32(2)))
	})

	It("sets aside the label every file of a live album carries", func() {
		// In Bikini Dura Sidi: MusicBrainz titles the live tracks bare, and
		// spells "Des milliards" as "Des Millards", which stays unmatched.
		titles := []string{
			"Retourner la France", "Back to Basics", "Spread It",
			"A qui je nuis me pardonne", "Guerre à vendre", "Wall of Shame",
			"I feel fine", "Dancefloor Bastards", "Frapper la terre", "Fluidité",
			"Où il veut", "Comme on vibre", "La morale de la fable", "Des Millards",
		}
		tracks := make([]*ent.Track, 0, len(titles))
		for i, title := range titles {
			tracks = append(tracks, &ent.Track{
				ID: uint32(i + 1), Disc: 1, Position: uint16(i + 1), Title: title,
			})
		}
		files := make([]string, 0, 13)
		for _, title := range []string{
			"Back to Basics", "Comme on vibre", "Dancefloor Bastards",
			"Des milliards", "Fluidité", "Frapper la terre", "I Feel Fine",
			"La morale de la fable", "Où il veut", "Retourner la France",
			"Spread It", "Wall of Shame", "À qui je nuis me pardonne",
		} {
			files = append(files, "Sidilarsen - "+title+" (Live).flac")
		}
		m := NewTrackMatcherByName(tracks, files)
		got := map[uint32]bool{}
		for _, f := range files {
			if t := m.Match(TrackInfoFromName(f)); t != nil {
				got[t.ID] = true
			}
		}
		Expect(got).To(HaveLen(12))
		Expect(got).NotTo(HaveKey(uint32(5)))
		Expect(got).NotTo(HaveKey(uint32(14)))
	})

	It("keeps a live bonus file apart from the studio track", func() {
		tracks := []*ent.Track{
			{ID: 1, Disc: 1, Position: 1, Title: "Spread It"},
			{ID: 2, Disc: 1, Position: 2, Title: "Go Fast"},
		}
		m := NewTrackMatcherByName(tracks, []string{
			"Go Fast.flac", "Spread It (Live).flac",
		})
		Expect(m.Match(TrackInfoFromName("Go Fast.flac")).ID).To(Equal(uint32(2)))
		Expect(m.Match(TrackInfoFromName("Spread It (Live).flac"))).To(BeNil())
	})

	It("keeps a label every file carries when it names the recording", func() {
		// An instrumental edition is not the vocal album it shadows.
		tracks := []*ent.Track{
			{ID: 1, Disc: 1, Position: 1, Title: "Alpha Song"},
			{ID: 2, Disc: 1, Position: 2, Title: "Beta Song"},
		}
		m := NewTrackMatcherByName(tracks, []string{
			"Alpha Song (Instrumental).flac", "Beta Song (Instrumental).flac",
		})
		Expect(
			m.Match(TrackInfoFromName("Alpha Song (Instrumental).flac")),
		).To(BeNil())
		Expect(
			m.Match(TrackInfoFromName("Beta Song (Instrumental).flac")),
		).To(BeNil())
	})

	It("does not read another version, title or number as the track", func() {
		tracks := []*ent.Track{
			{ID: 1, Disc: 1, Position: 1, Title: "Paradise (Club Mix)"},
			{ID: 2, Disc: 1, Position: 2, Title: "Interlude 1"},
			{ID: 3, Disc: 1, Position: 3, Title: "Act 1 Scene 2"},
		}
		m := NewTrackMatcherByName(tracks, []string{
			"Paradise (Dub Mix).flac", "Interlude 2.flac", "Act 2 Scene 1.flac",
		})
		Expect(m.Match(TrackInfoFromName("Paradise (Dub Mix).flac"))).To(BeNil())
		Expect(m.Match(TrackInfoFromName("Interlude 2.flac"))).To(BeNil())
		Expect(m.Match(TrackInfoFromName("Act 2 Scene 1.flac"))).To(BeNil())
	})
})

var _ = Describe("ReleaseTitleLabel", Label("unit", "library"), func() {
	It("reads the label every titled file ends with", func() {
		Expect(ReleaseTitleLabel([]string{
			"Back to Basics (Live)", "Comme on vibre (live)", "", "Fluidité [Live]",
		})).To(Equal("live"))
		Expect(ReleaseTitleLabel([]string{
			"Regret (Remastered 2011)", "New Land (Remastered  2011)",
		})).To(Equal("remastered 2011"))
		Expect(ReleaseTitleLabel([]string{
			"Regret (2011 Remaster)", "New Land (2011 Remaster)",
		})).To(Equal("2011 remaster"))
		Expect(ReleaseTitleLabel([]string{
			"One (Live at Wembley)", "Two (Live at Wembley)",
		})).To(Equal("live at wembley"))
	})

	It("reads none when a file lacks it or carries another", func() {
		Expect(ReleaseTitleLabel([]string{"Spread It (Live)", "Go Fast"})).
			To(BeEmpty())
		Expect(ReleaseTitleLabel([]string{"Spread It (Live)", "Go Fast (Demo)"})).
			To(BeEmpty())
		Expect(ReleaseTitleLabel([]string{"Spread It (Live)"})).To(BeEmpty())
	})

	It("reads none for a label that names the recording", func() {
		for _, label := range []string{"Instrumental", "Demo", "Karaoke Version", "Acoustic"} {
			Expect(ReleaseTitleLabel([]string{
				"Alpha (" + label + ")", "Beta (" + label + ")",
			})).To(BeEmpty(), label)
		}
	})

	It("strips only that label", func() {
		Expect(StripTitleLabel("Où il veut (Live)", "live")).To(Equal("Où il veut"))
		Expect(StripTitleLabel("Où il veut (Demo)", "live")).
			To(Equal("Où il veut (Demo)"))
		Expect(StripTitleLabel("(Live)", "live")).To(Equal("(Live)"))
		Expect(StripTitleLabel("Où il veut (Live)", "")).
			To(Equal("Où il veut (Live)"))
	})
})

var _ = Describe("StripStoreLabel", Label("unit", "library"), func() {
	It("drops a store's label and nothing else", func() {
		Expect(StripStoreLabel("Dancefloor Bastards [Explicit]")).
			To(Equal("Dancefloor Bastards"))
		Expect(StripStoreLabel("Go Fast (Clean Version)")).To(Equal("Go Fast"))
		Expect(StripStoreLabel("Stop (Album Version)")).To(Equal("Stop"))
		Expect(StripStoreLabel("Stop (Single Version)")).
			To(Equal("Stop (Single Version)"))
		Expect(StripStoreLabel("Go Fast (Live)")).To(Equal("Go Fast (Live)"))
		Expect(StripStoreLabel("[Explicit]")).To(Equal("[Explicit]"))
	})
})

var _ = Describe("MatchTrack on a file name", Label("unit", "library"), func() {
	tracks := []*ent.Track{
		{ID: 1, Disc: 1, Position: 1, Title: "Open Water"},
		{ID: 2, Disc: 1, Position: 2, Title: "Pray the Sun Away"},
		{ID: 3, Disc: 2, Position: 1, Title: "Fiddler's Day: Part One"},
	}

	It("matches on disc and number", func() {
		Expect(MatchTrack(tracks, TrackInfoFromName("A/02 - whatever.flac")).ID).
			To(Equal(uint32(2)))
		Expect(MatchTrack(tracks, TrackInfoFromName("A/CD2/01 - whatever.flac")).ID).
			To(Equal(uint32(3)))
	})

	It("falls back to a loose title when there is no number", func() {
		Expect(
			MatchTrack(tracks, TrackInfoFromName("A/Fiddlers Day Part One.flac")).ID,
		).
			To(Equal(uint32(3)))
	})

	It("matches nothing for an unknown name", func() {
		Expect(
			MatchTrack(tracks, TrackInfoFromName("A/09 - Bonus.flac")),
		).To(BeNil())
	})
})

var _ = Describe("CueImage", Label("unit", "library"), func() {
	DescribeTable("audio files beside a CUE sheet, against the album's tracks",
		func(paths []string, tracks int, want bool) {
			Expect(CueImage(paths, tracks)).To(Equal(want))
		},
		Entry(
			"flac image",
			[]string{
				"Album/Album.flac",
				"Album/Album.cue",
				"Album/Album.log",
			},
			10,
			true,
		),
		Entry("ape image, a format the library never imports",
			[]string{"Album/CD.ape", "Album/CD.cue"}, 10, true),
		Entry(
			"one image per disc folder",
			[]string{
				"A/CD1/a.flac",
				"A/CD1/a.cue",
				"A/CD2/b.flac",
				"A/CD2/b.cue",
			},
			20,
			true,
		),
		Entry(
			"one image per vinyl side beside one sheet",
			[]string{
				"Rammstein – Zeit [2LP] 2022.cue",
				"Side A.flac",
				"Side B.flac",
				"Side C.flac",
				"Side D.flac",
			},
			12,
			true,
		),
		Entry("tracks not fetched yet: one file beside a sheet",
			[]string{"A/A.flac", "A/A.cue"}, 0, true),
		Entry("tracks not fetched yet: sides cannot be told from tracks",
			[]string{"A/Side A.flac", "A/Side B.flac", "A/A.cue"}, 0, false),
		Entry("a one-track album's image is its track",
			[]string{"A/A.flac", "A/A.cue"}, 1, false),
		Entry("tracks with a sheet",
			[]string{"A/01.flac", "A/02.flac", "A/A.cue"}, 2, false),
		Entry("one file, no sheet", []string{"A/A.flac"}, 10, false),
		Entry("sheet in another folder",
			[]string{"A/A.flac", "A/Scans/A.cue"}, 10, false),
		Entry("OS separators", []string{`A\A.wv`, `A\A.CUE`}, 10, true),
	)
})

var _ = Describe("ConvertsWAV", Label("unit", "library"), func() {
	DescribeTable("needs ffmpeg enabled and found, and the switch on",
		func(enabled, convert, ffprobe bool, ffmpegPath string, want bool) {
			configtest.Setup(map[string]any{
				"ffmpeg":  map[string]any{"enabled": enabled},
				"library": map[string]any{"convert_wav": convert},
			})
			p := mockffmpeg.NewMockProber(GinkgoT())
			p.EXPECT().Available().Return(ffprobe).Maybe()
			p.EXPECT().FFmpegPath().Return(ffmpegPath).Maybe()
			Expect(ConvertsWAV(p)).To(Equal(want))
		},
		Entry("all on", true, true, true, "/bin/ffmpeg", true),
		Entry("ffmpeg disabled", false, true, true, "/bin/ffmpeg", false),
		Entry("switch off", true, false, true, "/bin/ffmpeg", false),
		Entry("no ffprobe", true, true, false, "/bin/ffmpeg", false),
		Entry("no ffmpeg binary", true, true, true, "", false),
	)

	It("is false without a prober", func() {
		configtest.Setup()
		Expect(ConvertsWAV(nil)).To(BeFalse())
	})
})

var _ = Describe("IsReleaseAudio", Label("unit", "library"), func() {
	DescribeTable("audio files, and WAV only when it converts",
		func(p string, wav, want bool) {
			Expect(IsReleaseAudio(p, wav)).To(Equal(want))
		},
		Entry("flac", "a/01.flac", false, true),
		Entry("wav, converting", "a/01 x.WAV", true, true),
		Entry("wav, not converting", "a/01 x.wav", false, false),
		Entry("hidden wav", "a/.01.wav", true, false),
		Entry("cue", "a/x.cue", true, false),
	)
})
