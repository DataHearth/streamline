package importer

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/library"
)

var _ = Describe("releaseGroup", Label("unit", "importer"), func() {
	DescribeTable("picks the group a media file is stored with",
		func(file, releaseTitle, want string) {
			Expect(releaseGroup(library.Parse(file), releaseTitle)).To(Equal(want))
		},
		Entry("the file's own group wins",
			"Example.Show.S02E21.1080p.WEB.x264-FILEGRP.mkv",
			"Example.Show.S02.MULTI.1080p.BluRay.x265-PACKGRP", "FILEGRP"),
		Entry("a pack file named by its episode title takes the pack's",
			"Example Show - S02E21 - Un cœur et un croque-monsieur.mkv",
			"Example.Show.S02.MULTI.VFF.1080p.BluRay.AC3.2.0.x265-PACKGRP",
			"PACKGRP"),
		Entry("a generically named movie takes the release's",
			"movie.mkv",
			"Half-Time.2001.MULTI.1080p.BluRay.x265-GRP", "GRP"),
		Entry("a group with a bracketed tail and an extension in the title",
			"Example Show - S04E36 - Why-not.mkv",
			"Example Show S04E36 VOSTFR 1080p WEB x264 AAC -Sub-Raws (CR).mkv",
			"Sub-Raws"),
		Entry("neither names one",
			"Example Show - S01E01 - Le camping-car.mkv",
			"Example Show Saison 1 1080p WEB", ""),
	)
})
