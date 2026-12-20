package rss

import (
	"context"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/media/book"
)

// IndexerSearcher is the subset of indexer.Service that rss.MissingSearcher
// needs.
type IndexerSearcher interface {
	SearchMovie(
		ctx context.Context,
		titles, aliases []string,
		tmdbID uint32,
		imdbID string,
	) ([]indexer.SearchResult, error)
}

// Downloader is the subset of download.Manager that rss.MissingSearcher
// needs.
type Downloader interface {
	Grab(
		ctx context.Context,
		result indexer.SearchResult,
		movieID uint32,
	) (*ent.DownloadRecord, error)
}

// IndexerFeeder is the subset of indexer.Manager that rss.FeedScanner needs.
// The enabled-indexer set is read from config; this only fetches a feed by name.
type IndexerFeeder interface {
	Feed(ctx context.Context, indexerName string) ([]indexer.SearchResult, error)
}

// TVIndexerSearcher is the subset of indexer.Manager that
// rss.EpisodeMissingSearcher needs.
type TVIndexerSearcher interface {
	SearchSeason(
		ctx context.Context,
		titles, aliases []string,
		tvdbID uint32,
		imdbID string,
		season uint16,
	) ([]indexer.SearchResult, error)
	SearchEpisode(
		ctx context.Context,
		titles, aliases []string,
		tvdbID uint32,
		imdbID string,
		season, episode uint16,
		specials library.SpecialSet,
	) ([]indexer.SearchResult, int, error)
}

// EpisodeGrabber is the subset of download.Downloader that
// rss.EpisodeMissingSearcher needs.
type EpisodeGrabber interface {
	GrabEpisode(
		ctx context.Context,
		result indexer.SearchResult,
		episodeID uint32,
		wantedEpisodes []uint32,
	) (*ent.DownloadRecord, error)
}

// EligibleEpisodeLister is the subset of db.Store that
// rss.EpisodeMissingSearcher needs.
type EligibleEpisodeLister interface {
	ListEligibleEpisodesForSync(
		ctx context.Context,
		maxGrabFailures uint8,
		notSearchedSince time.Time,
		airedBefore time.Time,
	) ([]*ent.TVShow, error)
	// TVShowForEpisode reads the show with every season and episode: the
	// listing above narrows the episode edges to what a pass may act on.
	TVShowForEpisode(ctx context.Context, episodeID uint32) (*ent.TVShow, error)
	SetEpisodeStatus(ctx context.Context, id uint32, status episode.Status) error
	SetEpisodeLastSearchAt(ctx context.Context, id uint32, when time.Time) error
	IncrementEpisodeGrabFailures(ctx context.Context, id uint32) error
	ResetEpisodeGrabFailures(ctx context.Context, id uint32) error
	// SeasonEpisodeCounts sizes a season pack: the episode edges above are
	// filtered to what a pass may act on, and a pack costs every episode it
	// holds.
	SeasonEpisodeCounts(
		ctx context.Context,
		showIDs []uint32,
	) (map[uint32]map[uint16]int, error)
	// UpgradeCandidateShow loads the on-disk episodes one pack grab may
	// replace, for the show it is about to grab for.
	UpgradeCandidateShow(ctx context.Context, showID uint32) (*ent.TVShow, error)
	// RejectedReleases is the blocklist every automatic pick filters on.
	RejectedReleases(ctx context.Context) (*db.ReleaseBlocklist, error)
	// SetDownloadRecordReplaceMode tells the import which of the episodes a
	// grab covers it may overwrite.
	SetDownloadRecordReplaceMode(
		ctx context.Context,
		id uint32,
		mode downloadrecord.ReplaceMode,
	) error
}

// TVFeedStore is what rss.TVFeedScanner needs on top of the missing-search
// surface: every show's on-disk episodes in one query, since a feed tick
// matches its items against the whole library rather than one show.
type TVFeedStore interface {
	EligibleEpisodeLister
	ListUpgradeCandidateShows(ctx context.Context) ([]*ent.TVShow, error)
	// ListShowNames is every show of the library with its names and year
	// only: which show a release name belongs to is decided over all of them.
	ListShowNames(ctx context.Context) ([]*ent.TVShow, error)
}

// AlbumGrabber is the subset of music.Service the feed scanner needs.
type AlbumGrabber interface {
	GrabAlbumRelease(
		ctx context.Context,
		albumID uint32,
		result indexer.SearchResult,
		mode downloadrecord.ReplaceMode,
	) error
}

// BookGrabber is the subset of book.Service the feed scanner needs.
type BookGrabber interface {
	GrabBookRelease(ctx context.Context, bookID uint32, p book.GrabParams) error
}
