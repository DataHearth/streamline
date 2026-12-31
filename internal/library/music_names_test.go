package library

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/library/audiotags"
)

var _ = Describe("music names", Label("unit", "library"), func() {
	hoshino := &ent.Artist{Name: "星野源", SortName: "Hoshino, Gen"}
	episode := &ent.Album{Title: "エピソード", Aliases: []string{"Episode"}}
	ic3peak := &ent.Artist{Name: "IC3PEAK", SortName: "IC3PEAK"}
	skazka := &ent.Album{Title: "Сказка", Aliases: []string{"Fairytale", "Skazka"}}

	It("reads a sort name forwards", func() {
		Expect(ArtistNames(hoshino)).To(Equal([]string{"星野源", "Gen Hoshino"}))
		Expect(ArtistNames(&ent.Artist{
			Name: "Ado", SortName: "Ado", Aliases: []string{"アド"},
		})).To(Equal([]string{"Ado", "アド"}))
		Expect(ArtistNames(ic3peak)).To(Equal([]string{"IC3PEAK"}))
		Expect(
			ArtistNames(
				&ent.Artist{Name: "The Glitch Mob", SortName: "Glitch Mob, The"},
			),
		).
			To(Equal([]string{"The Glitch Mob"}))
		Expect(
			ArtistNames(
				&ent.Artist{
					Name:     "Earth, Wind & Fire",
					SortName: "Earth, Wind & Fire",
				},
			),
		).
			To(Equal([]string{"Earth, Wind & Fire"}))
	})

	DescribeTable("a release under a sort name or an alias",
		func(name string, artist *ent.Artist, album *ent.Album, names bool) {
			Expect(ReleaseNamesAlbum(name, artist, album)).To(Equal(names))
		},
		Entry("romanized artist, translated title",
			"Gen Hoshino - Episode (2011) [FLAC]", hoshino, episode, true),
		Entry("scene style",
			"Gen.Hoshino.Episode.2011.FLAC-GRP", hoshino, episode, true),
		Entry("own script", "星野源 - エピソード [FLAC]", hoshino, episode, true),
		Entry("that artist's other album",
			"Gen Hoshino - Stranger (2013) [FLAC]", hoshino, episode, false),
		Entry("a translated alias",
			"IC3PEAK - Fairytale (2018) [FLAC]", ic3peak, skazka, true),
		Entry("another album",
			"IC3PEAK - Kiss of Death - 2022 (FLAC)", ic3peak, skazka, false),
		Entry("look-alike Latin letters",
			"IC3PEAK - CKA3KA (2018) [MP3 320]", ic3peak, skazka, true),
		Entry("another romanization",
			"IC3PEAK.Sladkaja_žizn[FLAC_16bits_44.1khz](2017)", ic3peak,
			&ent.Album{Title: "Сладкая жизнь"}, true),
	)

	It("finds a pack by an artist's sort name", func() {
		Expect(ReleaseNamedByArtist("Gen Hoshino - Discography [FLAC]", hoshino)).
			To(BeTrue())
		Expect(ReleaseNamedByArtist("Gen Hoshi - Discography [FLAC]", hoshino)).
			To(BeFalse())
	})

	DescribeTable("a guest credit written into a track title",
		func(a, b string, match bool) {
			Expect(TrackTitlesMatch(a, b)).To(Equal(match))
			Expect(TrackTitlesMatch(b, a)).To(Equal(match))
		},
		Entry("in brackets, beside a live label",
			"One Step Closer (feat. Jonathan Davis) (Live Projekt Revolution 2004)",
			"One Step Closer (live Projekt Revolution 2004)", true),
		Entry("spelled ft, in square brackets",
			"Numb [ft Jay-Z]", "Numb", true),
		Entry("outside brackets, before a label",
			"Points of Authority feat. Jay-Z (Live)", "Points of Authority (Live)",
			true),
		Entry("spelled featuring, at the end",
			"Wish featuring Jonathan Davis", "Wish", true),
		Entry("another song once the guest is set aside",
			"Faint (feat. Jay-Z)", "Numb", false),
		Entry("a band name holding the word",
			"Little Feat Blues", "Little Blues", false),
		Entry("a version label is part of the title",
			"Faint (Demo 2002)", "Faint", false),
	)

	DescribeTable("an English contraction and the words it stands for",
		func(a, b string, match bool) {
			Expect(TrackTitlesMatch(a, b)).To(Equal(match))
			Expect(TrackTitlesMatch(b, a)).To(Equal(match))
			Expect(TrackTitleAgrees(&ent.Track{Title: a}, b)).To(Equal(match))
		},
		Entry("you're", "Do You Know What You Are Fighting For",
			"Do You Know What You're Fighting For", true),
		Entry("a typographic apostrophe", "I Am Alive", "I’m Alive", true),
		Entry("can't, against one word", "I Cannot Stop", "I Can't Stop", true),
		Entry("won't", "We Will Not Fall", "We Won't Fall", true),
		Entry("don't", "Do Not Cry", "Don't Cry", true),
		Entry("it's", "It Is Over", "It's Over", true),
		Entry("beside a guest credit", "You Are Mine",
			"You're Mine (feat. Someone)", true),
		Entry("written without its apostrophe", "Don't Cry", "Dont Cry", true),
		Entry("the opposite", "Do Cry", "Don't Cry", false),
		Entry("a possessive is no verb", "The King Is Horses",
			"The King's Horses", false),
	)

	DescribeTable("one title in two spellings",
		func(a, b string, match bool) {
			Expect(TrackTitlesMatch(a, b)).To(Equal(match))
			Expect(TrackTitlesMatch(b, a)).To(Equal(match))
			Expect(TrackTitleAgrees(&ent.Track{Title: a}, b)).To(Equal(match))
			Expect(TrackTitleAgrees(&ent.Track{Title: b}, a)).To(Equal(match))
		},
		Entry("an umlaut typed out", "Hörst du den Regen",
			"Hoerst du den Regen", true),
		Entry("an umlaut left out", "Hörst du den Regen",
			"Horst du den Regen", true),
		Entry("a decomposed umlaut", "Ho\u0308rst du den Regen",
			"Hoerst du den Regen", true),
		Entry("a number in figures", "Three Rivers", "3 Rivers", true),
		Entry("a number of two figures", "Twelve Rivers", "12 Rivers", true),
		Entry("a multiplication sign", "3 × 5", "3 x 5", true),
		Entry("beside a contraction", "You Are Number One",
			"You're Number 1", true),
		Entry("another number", "Three Rivers", "4 Rivers", false),
		Entry("a number another one starts with", "One", "Ten Rivers", false),
		Entry("a figure inside a longer number", "Three Rivers",
			"30 Rivers", false),
	)

	It("sets an opening (Intro) aside only to compare with a given track", func() {
		harbour := &ent.Track{Title: "Harbour"}
		Expect(TrackTitleAgrees(harbour, "(Intro) Harbour")).To(BeTrue())
		Expect(TrackTitleAgrees(harbour, "[intro] Harbour")).To(BeTrue())
		Expect(TrackTitleAgrees(harbour, "(Intro) Lighthouse")).To(BeFalse())
		Expect(TrackTitleAgrees(harbour, "(Intro)")).To(BeFalse())
		Expect(TrackTitleIs(harbour, "(Intro) Harbour")).To(BeFalse())
	})

	DescribeTable("the closest title to offer for a file",
		func(title string, want uint32) {
			tracks := []*ent.Track{
				{ID: 1, Title: "Un élan du cœur"},
				{ID: 2, Title: "Cardiotonic, Part 1"},
				{ID: 3, Title: "Shade in the Shadow"},
				{ID: 4, Title: "Shade in the Shadows!"},
				{ID: 5, Title: "Keeper of the Seven Keys"},
			}
			got := ClosestTrack(tracks, title)
			if want == 0 {
				Expect(got).To(BeNil())
				return
			}
			Expect(got).To(HaveField("ID", want))
		},
		Entry("a letter off", "Un élan de cœur", uint32(1)),
		Entry("under a store's label", "Un elan de coeur [Explicit]", uint32(1)),
		Entry("another part is another title", "Cardiotonic, Part 2", uint32(0)),
		Entry("a number in figures", "Keeper of the 7 Keys", uint32(5)),
		Entry("another number is another title", "Keeper of the 8 Keys", uint32(0)),
		Entry("the nearer of two", "Shade in the Shadow", uint32(3)),
		Entry("two equally near", "Shade in the Shadoww", uint32(0)),
		Entry("another song", "Pleasure Drone", uint32(0)),
		Entry("no title", "", uint32(0)),
	)

	It("reads a guest credit as the track's title when matching a file", func() {
		closer := &ent.Track{
			ID:       10,
			Disc:     5,
			Position: 10,
			Title:    "One Step Closer (live Projekt Revolution 2004)",
		}
		file := "One Step Closer (feat. Jonathan Davis) (Live Projekt Revolution 2004)"
		Expect(TrackTitleIs(closer, file)).To(BeTrue())
		Expect(TrackTitleAgrees(closer, file)).To(BeTrue())
		Expect(MatchTrack([]*ent.Track{closer}, audiotags.Info{Title: file})).
			To(Equal(closer))
	})

	It("matches a file to a track by the title another release gives it", func() {
		tracks := []*ent.Track{
			{
				ID:       1,
				Disc:     1,
				Position: 1,
				Title:    "Считалочка",
				Aliases:  []string{"Sčitaločka"},
			},
			{
				ID:       2,
				Disc:     1,
				Position: 2,
				Title:    "Привет",
				Aliases:  []string{"Privet"},
			},
		}
		Expect(matchTitle(tracks, 1, "Privet")).To(Equal(tracks[1]))
		Expect(matchTitle(tracks, 1, "Scitalocka")).To(Equal(tracks[0]))
		Expect(matchTitle(tracks, 1, "Poka")).To(BeNil())
		Expect(TrackTitleAgrees(tracks[1], "Privet")).To(BeTrue())
		Expect(TrackTitleAgrees(tracks[1], "Sčitaločka")).To(BeFalse())
	})

	It("matches a pack folder and a feed title by an alias", func() {
		Expect(MatchPackDir("/dl/pack/2018 - Skazka", []*ent.Album{skazka})).
			To(Equal(skazka))
		Expect(AlbumTitleNamed("Fairytale", skazka)).To(BeTrue())
		Expect(AlbumTitleNamed("Kiss of Death", skazka)).To(BeFalse())
	})
})

var _ = Describe("OtherScript", Label("unit", "library"), func() {
	track := &ent.Track{Title: "丸の内サディスティック"}

	DescribeTable(
		"says when a title cannot be compared with the track's",
		func(t *ent.Track, title string, want bool) {
			Expect(OtherScript(t, title)).To(Equal(want))
		},
		Entry("romanised", track, "Marunouchi Sadistic", true),
		Entry("in the track's own script", track, "幸福論", false),
		Entry(
			"both in Latin letters",
			&ent.Track{Title: "Wither"},
			"Morphine",
			false,
		),
		Entry("no letter to compare", track, "03", false),
		Entry(
			"an alias in the file's script",
			&ent.Track{
				Title:   "丸の内",
				Aliases: []string{"Marunouchi"},
			},
			"Morphine",
			false,
		),
	)
})
