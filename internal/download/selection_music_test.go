package download

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
)

func trackOf(
	id uint32,
	disc uint8,
	pos uint16,
	title string,
	monitored bool,
	files ...*ent.MediaFile,
) *ent.Track {
	return &ent.Track{
		ID: id, Disc: disc, Position: pos, Title: title, Monitored: monitored,
		Edges: ent.TrackEdges{MediaFiles: files},
	}
}

func albumOf(
	id uint32,
	title string,
	year int,
	tracks ...*ent.Track,
) *ent.Album {
	released := time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	return &ent.Album{
		ID: id, Title: title, Monitored: true, ReleaseDate: &released,
		Edges: ent.AlbumEdges{Tracks: tracks},
	}
}

func trackIDs(tracks []*ent.Track) []uint32 {
	ids := make([]uint32, 0, len(tracks))
	for _, t := range tracks {
		ids = append(ids, t.ID)
	}
	return ids
}

const none = downloadrecord.ReplaceModeNone

const folder = "Gojira - Fortitude (2021) [FLAC]/"

func fortitudeFiles() []metaFile {
	return []metaFile{
		{Index: 0, Path: folder + "01 - Born for One Thing.flac", Size: 30 << 20},
		{Index: 1, Path: folder + "02 - Amazonia.flac", Size: 40 << 20},
		{Index: 2, Path: folder + "03 - Another World.flac", Size: 35 << 20},
		{Index: 3, Path: folder + "cover.jpg", Size: 1 << 20},
		{Index: 4, Path: folder + "Fortitude.cue", Size: 1 << 10},
		{Index: 5, Path: folder + "Fortitude.log", Size: 1 << 10},
	}
}

func fortitude(present ...*ent.MediaFile) *ent.Album {
	return albumOf(1, "Fortitude", 2021,
		trackOf(1, 1, 1, "Born for One Thing", false),
		trackOf(2, 1, 2, "Amazonia", true, present...),
		trackOf(3, 1, 3, "Another World", false),
	)
}

var _ = Describe("albumWantedTracks", Label("unit", "downloads"), func() {
	It("wants the monitored tracks with no present file under none", func() {
		got := albumWantedTracks(fortitude(), none)
		Expect(trackIDs(got)).To(Equal([]uint32{2}))
	})

	It("reads a file missing from disk as no file", func() {
		gone := time.Now()
		alb := fortitude(&ent.MediaFile{MissingSince: &gone})
		got := albumWantedTracks(alb, none)
		Expect(trackIDs(got)).To(Equal([]uint32{2}))
	})

	It("wants every track with no file of an unmonitored album", func() {
		alb := fortitude()
		alb.Monitored = false
		got := albumWantedTracks(alb, none)
		Expect(trackIDs(got)).To(Equal([]uint32{1, 2, 3}))
	})

	It("wants every monitored track under upgrades and all", func() {
		alb := fortitude(&ent.MediaFile{})
		Expect(albumWantedTracks(alb, none)).To(BeEmpty())
		for _, mode := range []downloadrecord.ReplaceMode{
			downloadrecord.ReplaceModeUpgrades, downloadrecord.ReplaceModeAll,
		} {
			Expect(trackIDs(albumWantedTracks(alb, mode))).To(Equal([]uint32{2}))
		}
	})
})

var _ = Describe("albumKeepSet", Label("unit", "downloads"), func() {
	It("keeps only the wanted track's audio file", func() {
		sel := albumKeepSet(
			fortitudeFiles(),
			fortitude(),
			none,
		)
		Expect(sel).NotTo(BeNil())
		Expect(sel.files).To(Equal([]int{1}))
		Expect(sel.bytes).To(Equal(int64(40 << 20)))
	})

	It("keeps a wanted track's title-only file", func() {
		files := fortitudeFiles()
		files[1].Path = folder + "Amazonia.flac"
		sel := albumKeepSet(files, fortitude(), none)
		Expect(sel).NotTo(BeNil())
		Expect(sel.files).To(Equal([]int{1}))
	})

	It("keeps everything when a wanted track has no file by name", func() {
		files := fortitudeFiles()
		files[1].Path = folder + "Track Two.flac"
		sel := albumKeepSet(files, fortitude(), none)
		Expect(sel).To(BeNil())
	})

	It("takes it whole when every audio file is wanted", func() {
		alb := fortitude()
		for _, t := range alb.Edges.Tracks {
			t.Monitored = true
		}
		sel := albumKeepSet(fortitudeFiles(), alb, none)
		Expect(sel).To(BeNil())
	})

	It("takes it whole for an album with no tracks", func() {
		alb := albumOf(1, "Fortitude", 2021)
		sel := albumKeepSet(fortitudeFiles(), alb, none)
		Expect(sel).To(BeNil())
	})

	It("reads the disc from a CD folder", func() {
		alb := albumOf(1, "Two Discs", 2020,
			trackOf(1, 1, 1, "A", false),
			trackOf(2, 2, 1, "Silvera", true),
		)
		files := []metaFile{
			{Index: 0, Path: "R/CD1/01 - A.flac", Size: 10},
			{Index: 1, Path: "R/CD2/01 - Silvera.flac", Size: 20},
		}
		sel := albumKeepSet(files, alb, none)
		Expect(sel).NotTo(BeNil())
		Expect(sel.files).To(Equal([]int{1}))
	})
})

var _ = Describe("packKeepSet", Label("unit", "downloads"), func() {
	const (
		root = "Gojira/"
		fort = root + "2021 - Fortitude/"
	)

	packFiles := func() []metaFile {
		return []metaFile{
			{Index: 0, Path: root + "2016 - Magma/01 - The Star.flac", Size: 10},
			{Index: 1, Path: fort + "01 - Born for One Thing.flac", Size: 30},
			{Index: 2, Path: fort + "02 - Amazonia.flac", Size: 40},
			{Index: 3, Path: fort + "03 - Another World.flac", Size: 35},
			{Index: 4, Path: root + "Scans/front.jpg", Size: 1},
		}
	}

	It("keeps the wanted tracks of linked albums only", func() {
		sel, matched := packKeepSet(packFiles(), []*ent.Album{fortitude()}, none)
		Expect(matched).To(Equal(1))
		Expect(sel).NotTo(BeNil())
		Expect(sel.files).To(Equal([]int{2}))
		Expect(sel.bytes).To(Equal(int64(40)))
	})

	It("keeps a matched folder whole when a track has no file by name", func() {
		files := packFiles()
		files[2].Path = fort + "Track Two.flac"
		sel, matched := packKeepSet(files, []*ent.Album{fortitude()}, none)
		Expect(matched).To(Equal(1))
		Expect(sel).NotTo(BeNil())
		Expect(sel.files).To(Equal([]int{1, 2, 3}))
		Expect(sel.bytes).To(Equal(int64(105)))
	})

	It("keeps a track-less linked album's folder whole", func() {
		magma := albumOf(2, "Magma", 2016)
		sel, matched := packKeepSet(
			packFiles(), []*ent.Album{fortitude(), magma}, none,
		)
		Expect(matched).To(Equal(2))
		Expect(sel).NotTo(BeNil())
		Expect(sel.files).To(Equal([]int{0, 2}))
	})

	It("matches nothing when no folder names a linked album", func() {
		alb := albumOf(2, "Mobile Infantry", 2000, trackOf(9, 1, 1, "X", true))
		sel, matched := packKeepSet(packFiles(), []*ent.Album{alb}, none)
		Expect(sel).To(BeNil())
		Expect(matched).To(BeZero())
	})

	It("takes it whole when every audio file is wanted", func() {
		magma := albumOf(2, "Magma", 2016, trackOf(8, 1, 1, "The Star", true))
		alb := fortitude()
		for _, t := range alb.Edges.Tracks {
			t.Monitored = true
		}
		sel, matched := packKeepSet(packFiles(), []*ent.Album{alb, magma}, none)
		Expect(sel).To(BeNil())
		Expect(matched).To(Equal(2))
	})

	It("keeps nothing of a linked album that wants no track", func() {
		imported := fortitude(&ent.MediaFile{})
		magma := albumOf(2, "Magma", 2016, trackOf(8, 1, 1, "The Star", true))
		sel, matched := packKeepSet(packFiles(), []*ent.Album{imported, magma}, none)
		Expect(matched).To(Equal(1))
		Expect(sel).NotTo(BeNil())
		Expect(sel.files).To(Equal([]int{0}))
	})

	It("matches nothing when every linked album is already imported", func() {
		sel, matched := packKeepSet(
			packFiles(), []*ent.Album{fortitude(&ent.MediaFile{})}, none,
		)
		Expect(sel).To(BeNil())
		Expect(matched).To(BeZero())
	})

	It("keeps an imported album's wanted track under upgrades", func() {
		imported := fortitude(&ent.MediaFile{})
		magma := albumOf(2, "Magma", 2016, trackOf(8, 1, 1, "The Star", false))
		albums := []*ent.Album{imported, magma}
		sel, matched := packKeepSet(
			packFiles(), albums, downloadrecord.ReplaceModeUpgrades,
		)
		Expect(matched).To(Equal(1))
		Expect(sel).NotTo(BeNil())
		Expect(sel.files).To(Equal([]int{2}))
	})
})
