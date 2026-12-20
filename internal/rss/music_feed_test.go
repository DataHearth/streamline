package rss

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/rss/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/roottest"
)

func musicConfig(names ...string) map[string]any {
	cfg := indexerConfig(names...)
	cfg["music_quality_default_profile"] = "lossless"
	cfg["music_quality_profiles"] = []map[string]any{{
		"name":            "lossless",
		"tiers":           []string{"hires", "lossless"},
		"preferred":       "hires",
		"upgrade_allowed": true,
	}}
	return cfg
}

func wantedAlbum() *ent.Album {
	a := &ent.Album{ID: 1, Title: "Album Title", Monitored: true}
	a.Edges.Artist = &ent.Artist{
		ID: 101, Name: "Artist Name", QualityProfile: "lossless",
	}
	return a
}

var _ = Describe("FeedScanner music pass", Label("unit", "rss"), func() {
	var (
		ctx     context.Context
		store   *dbmocks.MockStore
		feeder  *mocks.MockIndexerFeeder
		grabber *mocks.MockDownloader
		albums  *mocks.MockAlbumGrabber
		scanner *FeedScanner
		// upgradeAlbums is what the store lists as holding files.
		upgradeAlbums []*ent.Album
	)

	run := func(wanted []*ent.Album, items ...indexer.SearchResult) {
		GinkgoHelper()
		store.EXPECT().
			ListWantedMovies(mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		store.EXPECT().ListUpgradeCandidateMovies(mock.Anything).
			Return(nil, nil).Once()
		store.EXPECT().ListWantedAlbums(mock.Anything, uint8(3)).
			Return(wanted, nil).Once()
		store.EXPECT().ListWantedBooks(mock.Anything, uint8(3)).
			Return(nil, nil).Once()
		store.EXPECT().ListUpgradeCandidateAlbums(mock.Anything).
			Return(upgradeAlbums, nil).Once()
		store.EXPECT().ListUpgradeCandidateBooks(mock.Anything).
			Return(nil, nil).Once()
		feeder.EXPECT().Feed(mock.Anything, "idx").Return(items, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	}

	expectBookkeeping := func(id uint32) {
		store.EXPECT().ResetAlbumGrabFailures(mock.Anything, id).Return(nil).Once()
		store.EXPECT().SetAlbumLastSearchAt(
			mock.Anything, id, mock.AnythingOfType("time.Time"),
		).Return(nil).Once()
	}

	BeforeEach(func() {
		ctx = context.Background()
		upgradeAlbums = nil
		store = dbmocks.NewMockStore(GinkgoT())
		// Nothing rejected; blocklist_integration_test.go covers the filter.
		store.EXPECT().RejectedReleases(mock.Anything).Return(nil, nil).Maybe()
		feeder = mocks.NewMockIndexerFeeder(GinkgoT())
		grabber = mocks.NewMockDownloader(GinkgoT())
		albums = mocks.NewMockAlbumGrabber(GinkgoT())
		configtest.Setup(musicConfig("idx"))
		scanner = NewFeedScanner(store, feeder, grabber, albums, nil, nil)
	})

	flacItem := indexer.SearchResult{
		Title:    "Artist Name - Album Title (2020) [FLAC]",
		Category: "3040",
	}

	It("grabs nothing and reads no album while music is offline", func() {
		roottest.Offline(db.RootMusic)
		store.EXPECT().
			ListWantedMovies(mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		store.EXPECT().
			ListUpgradeCandidateMovies(mock.Anything).
			Return(nil, nil).
			Once()
		store.EXPECT().
			ListWantedBooks(mock.Anything, uint8(3)).
			Return(nil, nil).
			Once()
		store.EXPECT().
			ListUpgradeCandidateBooks(mock.Anything).
			Return(nil, nil).
			Once()
		feeder.EXPECT().Feed(mock.Anything, "idx").
			Return([]indexer.SearchResult{flacItem}, nil).Once()

		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("grabs a matching release once and records the success", func() {
		item := flacItem
		albums.EXPECT().
			GrabAlbumRelease(mock.Anything, uint32(1), item, downloadrecord.ReplaceModeNone).
			Return(nil).
			Once()
		expectBookkeeping(1)
		// Same release again (second indexer, repeated item): no second grab.
		run([]*ent.Album{wantedAlbum()}, item, item)
	})

	It("matches case- and punctuation-insensitively", func() {
		albums.EXPECT().
			GrabAlbumRelease(mock.Anything, uint32(1), mock.Anything, downloadrecord.ReplaceModeNone).
			Return(nil).
			Once()
		expectBookkeeping(1)
		run(
			[]*ent.Album{wantedAlbum()},
			indexer.SearchResult{
				Title:    "artist.name - ALBUM.TITLE.2020.FLAC",
				Category: "3040",
			},
		)
	})

	It("skips a format outside the profile", func() {
		run(
			[]*ent.Album{wantedAlbum()},
			indexer.SearchResult{
				Title:    "Artist Name - Album Title (2020) [MP3 320]",
				Category: "3010",
			},
			indexer.SearchResult{
				Title:    "Artist Name - Album Title (2020)",
				Category: "3040",
			},
		)
	})

	It(
		"matches an accented artist against the release that drops the accent",
		func() {
			a := wantedAlbum()
			a.Edges.Artist.Name = "Björk"
			item := indexer.SearchResult{
				Title:    "Bjork - Album Title (2020) [FLAC]",
				Category: "3040",
			}
			albums.EXPECT().
				GrabAlbumRelease(mock.Anything, uint32(1), item, downloadrecord.ReplaceModeNone).
				Return(nil).
				Once()
			expectBookkeeping(1)
			run([]*ent.Album{a}, item)
		},
	)

	It("passes the failure cap to the candidate query", func() {
		run(nil, flacItem)
	})

	It("does not let a recent last_search_at block a feed grab", func() {
		a := wantedAlbum()
		recent := time.Now()
		a.LastSearchAt = &recent
		albums.EXPECT().
			GrabAlbumRelease(mock.Anything, uint32(1), mock.Anything, downloadrecord.ReplaceModeNone).
			Return(nil).
			Once()
		expectBookkeeping(1)
		run([]*ent.Album{a}, flacItem)
	})

	It("skips discographies", func() {
		run(
			[]*ent.Album{wantedAlbum()},
			indexer.SearchResult{
				Title:    "Artist Name - Album Title Discography [FLAC]",
				Category: "3040",
			},
		)
	})

	DescribeTable("never matches items outside the music categories",
		func(category string) {
			run(
				[]*ent.Album{wantedAlbum()},
				indexer.SearchResult{Title: flacItem.Title, Category: category},
			)
		},
		Entry("empty", ""),
		Entry("movies", "2040"),
		Entry("audiobooks", "3030"),
		Entry("ebooks", "7020"),
		Entry("unparsable", "music"),
	)

	It("bumps grab_failures on a release failure", func() {
		albums.EXPECT().
			GrabAlbumRelease(mock.Anything, uint32(1), mock.Anything, downloadrecord.ReplaceModeNone).
			Return(fmt.Errorf("add torrent: %w", download.ErrNoWantedFiles)).
			Once()
		store.EXPECT().IncrementAlbumGrabFailures(mock.Anything, uint32(1)).
			Return(nil).Once()
		run([]*ent.Album{wantedAlbum()}, flacItem)
	})

	It("does not bump grab_failures on a transport failure", func() {
		albums.EXPECT().
			GrabAlbumRelease(mock.Anything, uint32(1), mock.Anything, downloadrecord.ReplaceModeNone).
			Return(fmt.Errorf("grab: %w", download.ErrUnreachable)).
			Once()
		run([]*ent.Album{wantedAlbum()}, flacItem)
	})

	Describe("upgrades", func() {
		heldAlbum := func(qualities ...string) *ent.Album {
			a := wantedAlbum()
			a.Status = "available"
			for i, q := range qualities {
				tr := &ent.Track{ID: uint32(i + 1)}
				tr.Edges.MediaFiles = []*ent.MediaFile{{Quality: q}}
				a.Edges.Tracks = append(a.Edges.Tracks, tr)
			}
			return a
		}
		mp3Item := indexer.SearchResult{
			Title:    "Artist Name - Album Title (2020) [MP3 320]",
			Category: "3010",
		}

		It("grabs a better tier with replace mode upgrades", func() {
			upgradeAlbums = []*ent.Album{heldAlbum("high", "high")}
			albums.EXPECT().
				GrabAlbumRelease(mock.Anything, uint32(1), flacItem, downloadrecord.ReplaceModeUpgrades).
				Return(nil).
				Once()
			run(nil, flacItem, flacItem)
		})

		It("compares against the worst tier on disk", func() {
			upgradeAlbums = []*ent.Album{heldAlbum("lossless", "high")}
			albums.EXPECT().
				GrabAlbumRelease(mock.Anything, uint32(1), flacItem, downloadrecord.ReplaceModeUpgrades).
				Return(nil).
				Once()
			run(nil, flacItem)
		})

		It("leaves an album already at the preferred ceiling alone", func() {
			upgradeAlbums = []*ent.Album{heldAlbum("hires")}
			run(nil, flacItem)
		})

		It("leaves an album whose files have no known tier alone", func() {
			upgradeAlbums = []*ent.Album{heldAlbum("high", "")}
			run(nil, flacItem)
		})

		It(
			"grabs no upgrade for an album whose files are all missing from disk",
			func() {
				a := heldAlbum("high", "high")
				for _, tr := range a.Edges.Tracks {
					tr.Edges.MediaFiles[0].MissingSince = new(time.Now())
				}
				upgradeAlbums = []*ent.Album{a}
				run(nil, flacItem)
			},
		)

		It(
			"reads the tier from the files on disk, not one missing from disk",
			func() {
				a := heldAlbum("lossless", "high")
				a.Edges.Tracks[1].Edges.MediaFiles[0].MissingSince = new(time.Now())
				upgradeAlbums = []*ent.Album{a}
				run(nil, flacItem)
			},
		)

		It("does not grab an equal or worse tier", func() {
			upgradeAlbums = []*ent.Album{heldAlbum("lossless")}
			run(nil, mp3Item)
		})

		It("does nothing when the profile forbids upgrades", func() {
			configtest.Setup(func() map[string]any {
				cfg := musicConfig("idx")
				cfg["music_quality_profiles"] = []map[string]any{{
					"name":      "lossless",
					"tiers":     []string{"hires", "lossless"},
					"preferred": "hires",
				}}
				return cfg
			}())
			upgradeAlbums = []*ent.Album{heldAlbum("high")}
			run(nil, flacItem)
		})

		It("skips a release whose tier the name does not state", func() {
			upgradeAlbums = []*ent.Album{heldAlbum("high")}
			run(nil, indexer.SearchResult{
				Title:    "Artist Name - Album Title (2020)",
				Category: "3040",
			})
		})

		It("bumps grab_failures when the upgrade grab fails", func() {
			upgradeAlbums = []*ent.Album{heldAlbum("high")}
			albums.EXPECT().
				GrabAlbumRelease(mock.Anything, uint32(1), flacItem, downloadrecord.ReplaceModeUpgrades).
				Return(fmt.Errorf("add: %w", download.ErrNoWantedFiles)).
				Once()
			store.EXPECT().IncrementAlbumGrabFailures(mock.Anything, uint32(1)).
				Return(nil).Once()
			run(nil, flacItem)
		})
	})
})

var _ = DescribeTable("splitCreatorTitle", Label("unit", "rss"),
	func(name, creator, title string, ok bool) {
		c, t, got := splitCreatorTitle(name)
		Expect(got).To(Equal(ok))
		Expect(c).To(Equal(creator))
		Expect(t).To(Equal(title))
	},
	Entry("bracketed", "A - B (2020) [FLAC]", "A", "B", true),
	Entry("dotted", "A.B - C.D.2020.FLAC", "A B", "C D", true),
	Entry("year first token kept", "A - 1989 [FLAC]", "A", "1989", true),
	Entry("no separator", "A.B.C.2020.FLAC", "", "", false),
)
