package rss

import (
	"context"
	"errors"
	"maps"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/db"
	dbmocks "github.com/datahearth/streamline/internal/db/mocks"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/rss/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/mediafiletest"
	"github.com/datahearth/streamline/internal/testutil/roottest"
)

func indexerConfig(names ...string) map[string]any {
	entries := make([]map[string]any, 0, len(names))
	for _, n := range names {
		entries = append(entries, map[string]any{
			"name": n, "host": "idx", "port": 9117, "api_key": "k",
			"protocol": "torznab", "enabled": true,
		})
	}
	// The scanner skips its pass without an enabled download client, so the
	// baseline config carries one; specs that want the skip path override it.
	cfg := defaultRSSConfig()
	cfg["indexers"] = entries
	return cfg
}

const (
	upgradableProfile = "upgradable"
	cappedProfile     = "capped"
	lockedProfile     = "locked"
	hdOnlyProfile     = "hdonly"
)

// upgradeConfig swaps the profile set for four: three differing only in
// upgrade policy — permissive, capped at 100, upgrades off — and one whose
// band is 1080p..1080p, so a spec can pin exactly which rule stopped a grab.
//
// Both scored formats are answerable from a *file* as well as from a release
// name — multi-audio via its audio_tracks arm, resolution-2160p from the
// stored column. That is a requirement, not a preference: ReplacesFile drops
// any format the file cannot answer from both sides, so a profile scored in
// title-only formats (remux and hdr, say) compares
// as an empty profile and no upgrade can ever fire. Two independent axes, so a
// spec can build a release that is in-band and still scores below the file.
func upgradeConfig(names ...string) map[string]any {
	profile := func(name string, extra map[string]any) map[string]any {
		p := map[string]any{
			"name":                 name,
			"preferred_resolution": "2160p",
			"min_resolution":       "1080p",
			"upgrade_allowed":      true,
			"formats": []map[string]any{
				{"name": "multi-audio", "score": 200},
				{"name": "resolution-2160p", "score": 50},
			},
		}
		maps.Copy(p, extra)
		return p
	}
	cfg := indexerConfig(names...)
	cfg["movie_quality_default_profile"] = upgradableProfile
	cfg["series_quality_default_profile"] = upgradableProfile
	cfg["quality_profiles"] = []map[string]any{
		profile(upgradableProfile, nil),
		profile(cappedProfile, map[string]any{"upgrade_until_score": 100}),
		profile(lockedProfile, map[string]any{"upgrade_allowed": false}),
		profile(hdOnlyProfile, map[string]any{"preferred_resolution": "1080p"}),
	}
	return cfg
}

// The two axes the upgrade profile scores. A MULTi token is what makes a
// *release* multi-audio; for a file it is the probed track count, and
// fileFixture derives one from the other so a fixture reads the same on both
// sides. Scores: plainFile 0, multiFile 200, uhdMultiFile 250, sdFile 0
// (below the band), plainUHDRelease 50, hdMultiRelease 200, uhdMultiRelease
// 250.
const (
	plainFile    = "Dune.2021.1080p.BluRay.x264-GROUP.mkv"
	multiFile    = "Dune.2021.1080p.MULTi.BluRay.x264-GROUP.mkv"
	sdFile       = "Dune.2021.720p.WEB-DL.x264-GROUP.mkv"
	uhdMultiFile = "Dune.2021.2160p.MULTi.BluRay.x265-GROUP.mkv"
	// No resolution token and no probe width — nothing says what this is.
	unknownFile = "Dune.2021.BluRay.x264-GROUP.mkv"

	uhdMultiRelease = "Dune.2021.2160p.MULTi.BluRay.x265-GROUP"
	hdMultiRelease  = "Dune.2021.1080p.MULTi.BluRay.x264-GROUP"
	plainUHDRelease = "Dune.2021.2160p.BluRay.x265-GROUP"
)

func movieWithFile(profile, basename string) *ent.Movie {
	return movieWithFileAt(profile, basename, 1920)
}

func movieWithFileAt(profile, basename string, width uint16) *ent.Movie {
	m := &ent.Movie{
		ID: 9, TmdbID: 42, Title: "Dune", Year: 2021,
		QualityProfile: profile,
	}
	m.Edges.MediaFiles = []*ent.MediaFile{fileFixture(
		"/movies/Dune (2021)/"+basename, basename, width,
	)}
	return m
}

// fileFixture builds the row the scorer actually sees: stored parsed_* columns
// plus probe results. probed_at is what makes the stream fields readable at
// all — without it ContextFromRow reports them unknown, since an empty
// audio_langs cannot otherwise be told from a row nothing ever looked at.
func fileFixture(path, releaseName string, width uint16) *ent.MediaFile {
	tracks := uint8(1)
	langs := "eng"
	if strings.Contains(strings.ToLower(releaseName), "multi") {
		tracks, langs = 2, "eng,fra"
	}
	probed := time.Now()
	return mediafiletest.StoredParse(&ent.MediaFile{
		Path:        path,
		Size:        8_000_000_000,
		Width:       width,
		VideoCodec:  "h264",
		AudioTracks: tracks,
		AudioLangs:  langs,
		ProbedAt:    &probed,
	}, releaseName)
}

var _ = Describe("FeedScanner.Run", Label("unit", "rss"), func() {
	var (
		ctx     context.Context
		store   *dbmocks.MockStore
		feeder  *mocks.MockIndexerFeeder
		grabber *mocks.MockDownloader
		scanner *FeedScanner
	)

	newScanner := func() {
		scanner = NewFeedScanner(store, feeder, grabber, nil, nil, nil)
	}

	noUpgrades := func() {
		GinkgoHelper()
		store.EXPECT().ListUpgradeCandidateMovies(mock.Anything).
			Return(nil, nil).Once()
	}

	upgradeCandidates := func(movies ...*ent.Movie) {
		GinkgoHelper()
		store.EXPECT().
			ListWantedMovies(mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		store.EXPECT().ListUpgradeCandidateMovies(mock.Anything).
			Return(movies, nil).Once()
	}

	BeforeEach(func() {
		ctx = context.Background()
		store = dbmocks.NewMockStore(GinkgoT())
		// Nothing rejected; blocklist_integration_test.go covers the filter.
		store.EXPECT().RejectedReleases(mock.Anything).Return(nil, nil).Maybe()
		feeder = mocks.NewMockIndexerFeeder(GinkgoT())
		grabber = mocks.NewMockDownloader(GinkgoT())
		store.EXPECT().ListWantedAlbums(mock.Anything, mock.Anything).
			Return(nil, nil).Maybe()
		store.EXPECT().ListWantedBooks(mock.Anything, mock.Anything).
			Return(nil, nil).Maybe()
		store.EXPECT().ListUpgradeCandidateAlbums(mock.Anything).
			Return(nil, nil).Maybe()
		store.EXPECT().ListUpgradeCandidateBooks(mock.Anything).
			Return(nil, nil).Maybe()
	})

	Describe("an offline library root", func() {
		feed := func(title string) {
			feeder.EXPECT().Feed(mock.Anything, "a").
				Return([]indexer.SearchResult{{Title: title}}, nil).Once()
		}

		It("grabs no wanted movie while movies are offline", func() {
			configtest.Setup(indexerConfig("a"))
			newScanner()
			roottest.Offline(db.RootMovies)
			store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).Return(
				[]*ent.Movie{{ID: 7, TmdbID: 42, Title: "Dune", Year: 2021}}, nil,
			).Once()
			noUpgrades()
			feed("Dune.2021.1080p.BluRay.x264-GROUP")

			Expect(scanner.Run(ctx)).To(Succeed())
		})

		It("grabs no upgrade while movies are offline", func() {
			configtest.Setup(upgradeConfig("a"))
			newScanner()
			roottest.Offline(db.RootMovies)
			upgradeCandidates(movieWithFile(upgradableProfile, plainFile))
			feed(uhdMultiRelease)

			Expect(scanner.Run(ctx)).To(Succeed())
		})

		It("still grabs a movie while music is offline", func() {
			configtest.Setup(indexerConfig("a"))
			newScanner()
			roottest.Offline(db.RootMusic)
			store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).Return(
				[]*ent.Movie{{ID: 7, TmdbID: 42, Title: "Dune", Year: 2021}}, nil,
			).Once()
			noUpgrades()
			feed("Dune.2021.1080p.BluRay.x264-GROUP")
			grabber.EXPECT().Grab(mock.Anything, mock.Anything, uint32(7)).
				Return(&ent.DownloadRecord{}, nil).Once()
			store.EXPECT().ResetMovieGrabFailures(mock.Anything, uint32(7)).
				Return(nil).Once()
			store.EXPECT().SetMovieLastSearchAt(
				mock.Anything, uint32(7), mock.AnythingOfType("time.Time"),
			).Return(nil).Once()

			Expect(scanner.Run(ctx)).To(Succeed())
		})
	})

	It("noops when no indexers are configured", func() {
		configtest.Setup()
		newScanner()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("skips the pass when no download client is enabled", func() {
		cfg := indexerConfig("a")
		cfg["download_clients"] = []map[string]any{}
		configtest.Setup(cfg)
		newScanner()
		store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).
			Return([]*ent.Movie{{ID: 7, TmdbID: 42, Title: "Dune", Year: 2021}}, nil).
			Once()
		// No Feed call: the whole point is not to pull feeds we can't act on.
		// No upgrade-candidate call either — that query only pays off for a
		// pass that can still grab.
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("reads the wanted movies under library.max_grab_failures", func() {
		cfg := indexerConfig("a")
		cfg["library"].(map[string]any)["max_grab_failures"] = 5
		configtest.Setup(cfg)
		newScanner()
		store.EXPECT().ListWantedMovies(mock.Anything, uint8(5)).
			Return(nil, nil).Once()
		noUpgrades()
		feeder.EXPECT().Feed(mock.Anything, "a").Return(nil, nil).Once()

		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("continues to the next indexer on per-indexer error", func() {
		configtest.Setup(indexerConfig("a", "b"))
		newScanner()
		store.EXPECT().
			ListWantedMovies(mock.Anything, mock.Anything).
			Return(nil, nil).
			Once()
		noUpgrades()
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return(nil, errors.New("boom")).Once()
		feeder.EXPECT().Feed(mock.Anything, "b").Return(nil, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("grabs on title+year match passing the quality filter", func() {
		configtest.Setup(indexerConfig("a"))
		newScanner()
		wanted := &ent.Movie{ID: 7, TmdbID: 42, Title: "Dune", Year: 2021}
		store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).
			Return([]*ent.Movie{wanted}, nil).Once()
		noUpgrades()
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{
				{Title: "Dune.2021.1080p.BluRay.x264-GROUP"},
			}, nil).Once()
		grabber.EXPECT().Grab(mock.Anything, mock.Anything, uint32(7)).
			Return(&ent.DownloadRecord{}, nil).Once()
		store.EXPECT().ResetMovieGrabFailures(mock.Anything, uint32(7)).
			Return(nil).Once()
		store.EXPECT().SetMovieLastSearchAt(
			mock.Anything, uint32(7), mock.AnythingOfType("time.Time"),
		).Return(nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("rejects items that fail the quality filter without grabbing", func() {
		configtest.Setup(indexerConfig("a"))
		newScanner()
		wanted := &ent.Movie{ID: 7, TmdbID: 42, Title: "Dune", Year: 2021}
		store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).
			Return([]*ent.Movie{wanted}, nil).Once()
		noUpgrades()
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{
				{Title: "Dune.2021.480p.CAM.XViD-LOL"},
			}, nil).Once()
		// No grabber/store EXPECTs — quality reject means no further calls.
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("filters against the movie's own profile, not the default", func() {
		configtest.Setup(defaultRSSConfig(), indexerConfig("a"))
		newScanner()
		wanted := &ent.Movie{
			ID: 7, TmdbID: 42, Title: "Dune", Year: 2021,
			QualityProfile: uhdProfile,
		}
		store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).
			Return([]*ent.Movie{wanted}, nil).Once()
		noUpgrades()
		// 1080p clears the default profile but not the movie's 2160p floor.
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{
				{Title: "Dune.2021.1080p.BluRay.x264-GROUP"},
			}, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("bumps grab_failures when grab errors", func() {
		configtest.Setup(indexerConfig("a"))
		newScanner()
		wanted := &ent.Movie{ID: 7, TmdbID: 42, Title: "Dune", Year: 2021}
		store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).
			Return([]*ent.Movie{wanted}, nil).Once()
		noUpgrades()
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{
				{Title: "Dune.2021.1080p.BluRay.x264-GROUP"},
			}, nil).Once()
		grabber.EXPECT().Grab(mock.Anything, mock.Anything, uint32(7)).
			Return(nil, errors.New("client offline")).Once()
		store.EXPECT().IncrementMovieGrabFailures(mock.Anything, uint32(7)).
			Return(nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("skips items whose titles have no parseable year", func() {
		configtest.Setup(indexerConfig("a"))
		newScanner()
		wanted := &ent.Movie{ID: 7, TmdbID: 42, Title: "Dune", Year: 2021}
		store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).
			Return([]*ent.Movie{wanted}, nil).Once()
		noUpgrades()
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{
				{Title: "Random Pack Without Year"},
			}, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("only grabs the first match when two indexers return the same movie", func() {
		configtest.Setup(indexerConfig("a", "b"))
		newScanner()
		wanted := &ent.Movie{ID: 7, TmdbID: 42, Title: "Dune", Year: 2021}
		store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).
			Return([]*ent.Movie{wanted}, nil).Once()
		noUpgrades()
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{
				{Title: "Dune.2021.1080p.BluRay.x264-GROUP"},
			}, nil).Once()
		feeder.EXPECT().Feed(mock.Anything, "b").
			Return([]indexer.SearchResult{
				{Title: "Dune.2021.1080p.WEB-DL.x265-OTHER"},
			}, nil).Once()
		grabber.EXPECT().Grab(mock.Anything, mock.Anything, uint32(7)).
			Return(&ent.DownloadRecord{}, nil).Once()
		store.EXPECT().ResetMovieGrabFailures(mock.Anything, uint32(7)).
			Return(nil).Once()
		store.EXPECT().SetMovieLastSearchAt(
			mock.Anything, uint32(7), mock.AnythingOfType("time.Time"),
		).Return(nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("grabs an upgrade and flags the record replace_existing", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		upgradeCandidates(movieWithFile(upgradableProfile, plainFile))
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		grabber.EXPECT().Grab(mock.Anything, mock.Anything, uint32(9)).
			Return(&ent.DownloadRecord{ID: 55}, nil).Once()
		store.EXPECT().
			SetDownloadRecordReplaceMode(
				mock.Anything, uint32(55), downloadrecord.ReplaceModeAll,
			).
			Return(nil).Once()
		store.EXPECT().ResetMovieGrabFailures(mock.Anything, uint32(9)).
			Return(nil).Once()
		store.EXPECT().SetMovieLastSearchAt(
			mock.Anything, uint32(9), mock.AnythingOfType("time.Time"),
		).Return(nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("grabs no upgrade for a movie whose file is missing from disk", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		m := movieWithFile(upgradableProfile, plainFile)
		m.Edges.MediaFiles[0].MissingSince = new(time.Now())
		upgradeCandidates(m)
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		// No grab expectation: the strict mock fails the spec if one fires.
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("leaves the file alone when the release scores no higher", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		upgradeCandidates(movieWithFile(upgradableProfile, multiFile))
		// Inside the band and accepted, but a plain 2160p scores 0 against the
		// file's remux 200.
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: plainUHDRelease}}, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("leaves the file alone when the release only ties its score", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		upgradeCandidates(movieWithFile(upgradableProfile, multiFile))
		// hdMultiRelease is the same 1080p remux-only match as the file
		// already on disk: 200 == 200, and ShouldUpgrade requires strictly
		// greater.
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: hdMultiRelease}}, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("stops upgrading once the file is at the profile's cap", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		upgradeCandidates(movieWithFile(cappedProfile, multiFile))
		// The release does outscore the file (250 > 200); only
		// upgrade_until_score=100 against the file's 200 stops the grab.
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("never upgrades under a profile with upgrade_allowed false", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		upgradeCandidates(movieWithFile(lockedProfile, plainFile))
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("only grabs one upgrade when two indexers carry the release", func() {
		configtest.Setup(upgradeConfig("a", "b"))
		newScanner()
		upgradeCandidates(movieWithFile(upgradableProfile, plainFile))
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		feeder.EXPECT().Feed(mock.Anything, "b").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		grabber.EXPECT().Grab(mock.Anything, mock.Anything, uint32(9)).
			Return(&ent.DownloadRecord{ID: 55}, nil).Once()
		store.EXPECT().
			SetDownloadRecordReplaceMode(
				mock.Anything, uint32(55), downloadrecord.ReplaceModeAll,
			).
			Return(nil).Once()
		store.EXPECT().ResetMovieGrabFailures(mock.Anything, uint32(9)).
			Return(nil).Once()
		store.EXPECT().SetMovieLastSearchAt(
			mock.Anything, uint32(9), mock.AnythingOfType("time.Time"),
		).Return(nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("grabs a wanted movie once when it is also an upgrade candidate", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		m := movieWithFile(upgradableProfile, plainFile)
		store.EXPECT().ListWantedMovies(mock.Anything, mock.Anything).
			Return([]*ent.Movie{m}, nil).Once()
		store.EXPECT().ListUpgradeCandidateMovies(mock.Anything).
			Return([]*ent.Movie{m}, nil).Once()
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		// One grab, and no replace_existing: the wanted path owns the movie
		// this tick and the shared grabbed map keeps the upgrade path off it.
		grabber.EXPECT().Grab(mock.Anything, mock.Anything, uint32(9)).
			Return(&ent.DownloadRecord{ID: 55}, nil).Once()
		store.EXPECT().ResetMovieGrabFailures(mock.Anything, uint32(9)).
			Return(nil).Once()
		store.EXPECT().SetMovieLastSearchAt(
			mock.Anything, uint32(9), mock.AnythingOfType("time.Time"),
		).Return(nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("refuses to replace a file above the profile band", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		upgradeCandidates(movieWithFileAt(hdOnlyProfile, uhdMultiFile, 3840))
		// The release is in-band and scores 200 against the 2160p file's 0 —
		// but that 0 is the band rejecting the file, not a verdict on it.
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: hdMultiRelease}}, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("refuses to replace a file whose resolution is unknown", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		upgradeCandidates(movieWithFileAt(upgradableProfile, unknownFile, 0))
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})

	It("upgrades a file that sits below the profile band", func() {
		configtest.Setup(upgradeConfig("a"))
		newScanner()
		upgradeCandidates(movieWithFileAt(upgradableProfile, sdFile, 1280))
		feeder.EXPECT().Feed(mock.Anything, "a").
			Return([]indexer.SearchResult{{Title: uhdMultiRelease}}, nil).Once()
		grabber.EXPECT().Grab(mock.Anything, mock.Anything, uint32(9)).
			Return(&ent.DownloadRecord{ID: 55}, nil).Once()
		store.EXPECT().
			SetDownloadRecordReplaceMode(
				mock.Anything, uint32(55), downloadrecord.ReplaceModeAll,
			).
			Return(nil).Once()
		store.EXPECT().ResetMovieGrabFailures(mock.Anything, uint32(9)).
			Return(nil).Once()
		store.EXPECT().SetMovieLastSearchAt(
			mock.Anything, uint32(9), mock.AnythingOfType("time.Time"),
		).Return(nil).Once()
		Expect(scanner.Run(ctx)).To(Succeed())
	})
})

// A release name spells no colon, apostrophe or accent, and writes "&" out.
var _ = Describe(
	"matching a feed item to a wanted movie",
	Label("unit", "rss"),
	func() {
		DescribeTable("finds the movie under the spelling a release gives it",
			func(m *ent.Movie, release string) {
				index := buildWantedIndex([]*ent.Movie{m})
				Expect(
					matchItem(indexer.SearchResult{Title: release}, index),
				).To(BeIdenticalTo(m))
			},
			Entry("a colon and a hyphen",
				&ent.Movie{Title: "Spider-Man: No Way Home", Year: 2021},
				"Spider-Man.No.Way.Home.2021.1080p.BluRay.x264-GRP"),
			Entry("an apostrophe",
				&ent.Movie{Title: "Ocean's Eleven", Year: 2001},
				"Oceans.Eleven.2001.1080p.BluRay.x264-GRP"),
			Entry("an accent",
				&ent.Movie{Title: "Amélie", Year: 2001},
				"Amelie.2001.1080p.BluRay.x264-GRP"),
			Entry("an ampersand",
				&ent.Movie{Title: "Fast & Furious", Year: 2009},
				"Fast.and.Furious.2009.1080p.BluRay.x264-GRP"),
			Entry("its original title",
				&ent.Movie{
					Title:         "The Intouchables",
					OriginalTitle: "Intouchables",
					Year:          2011,
				},
				"Intouchables.2011.FRENCH.1080p.BluRay.x264-GRP"),
			Entry("an alternative title a provider lists",
				&ent.Movie{
					Title: "Le Fabuleux Destin d'Amélie Poulain", Year: 2001,
					Aliases: []string{"Amelie"},
				},
				"Amelie.2001.1080p.BluRay.x264-GRP"),
		)

		It("keeps a movie's own title ahead of another movie's alias", func() {
			owner := &ent.Movie{ID: 1, Title: "Crash", Year: 2004}
			other := &ent.Movie{
				ID:      2,
				Title:   "Collision",
				Year:    2004,
				Aliases: []string{"Crash"},
			}

			index := buildWantedIndex([]*ent.Movie{other, owner})
			Expect(matchItem(
				indexer.SearchResult{
					Title: "Crash.2004.1080p.BluRay.x264-GRP",
				},
				index,
			)).To(BeIdenticalTo(owner))
		})
	},
)
