package rss

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/ffmpeg"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/roothealth"
	"github.com/datahearth/streamline/internal/media/searchwindow"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/quality"
	"github.com/datahearth/streamline/internal/quality/qualityctx"

	"go.opentelemetry.io/otel/attribute"
)

// FeedRunner is the consumer-facing surface for triggering one feed scan.
// jobs.RSSFeed accepts it.
type FeedRunner interface {
	Run(ctx context.Context) error
}

// FeedScanner pulls each indexer's RSS forward-feed once per tick, matches
// items against wanted movies by title+year, wanted albums by artist+title
// and wanted book slots by author+title, and grabs anything that passes the
// quality filter. Movies that already have a file are matched too, and
// grabbed as an upgrade when the release outscores what is on disk.
// Opportunistic — bypasses the missing-search cooldown.
type FeedScanner struct {
	store    db.Store
	indexers IndexerFeeder
	grabber  Downloader
	albums   AlbumGrabber
	books    BookGrabber
	prober   ffmpeg.Prober
}

func NewFeedScanner(
	store db.Store,
	indexers IndexerFeeder,
	grabber Downloader,
	albums AlbumGrabber,
	books BookGrabber,
	prober ffmpeg.Prober,
) *FeedScanner {
	return &FeedScanner{
		store:    store,
		indexers: indexers,
		grabber:  grabber,
		albums:   albums,
		books:    books,
		prober:   prober,
	}
}

// feedPass carries one tick's state: the two title+year indexes items are
// matched against, the profiles resolved for the movies in them, the movie IDs
// already grabbed and the releases the user rejected. grabbed is shared by
// both branches so a wanted grab and an upgrade grab never both fire for one
// movie.
type feedPass struct {
	wanted   map[string]*ent.Movie
	upgrades map[string]*ent.Movie
	profiles map[string]quality.Profile
	grabbed  map[uint32]struct{}
	rejected *db.ReleaseBlocklist
}

func (s *FeedScanner) Run(ctx context.Context) error {
	ctx, span := tracer.Start(download.Automatic(ctx), "rss.feed_scan")
	defer span.End()

	indexers := config.EnabledIndexers()
	if len(indexers) == 0 {
		return nil
	}

	wanted, err := s.store.ListWantedMovies(
		ctx, config.Get().Library.MaxGrabFailures,
	)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	// Same reasoning as MissingSearcher.Run: no client means every grab below
	// fails identically, after pulling each indexer's whole feed and bumping
	// grab_failures per matched movie. Kept after the wanted query so the span
	// still carries the backlog size.
	if _, ok := config.PickDownloadClient(); !ok {
		span.SetAttributes(attribute.Int("rss.feed_scan.wanted", len(wanted)))
		slog.InfoContext(ctx, "feed-scan: no enabled download client",
			"wanted", len(wanted),
		)
		return nil
	}
	upgradable, err := s.store.ListUpgradeCandidateMovies(ctx)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	// Only the movie part stops: this tick also carries the music and book passes.
	moviesOffline, err := roothealth.Offline(ctx, db.RootMovies)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if moviesOffline != nil {
		wanted, upgradable = nil, nil
	}

	// One read for the tick, shared by the three passes: every grab below is
	// automatic, and without it any of them could be a release the user
	// rejected.
	blocklist, err := s.store.RejectedReleases(ctx)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}

	pass := &feedPass{
		wanted:   buildWantedIndex(wanted),
		upgrades: buildWantedIndex(upgradable),
		profiles: resolveProfiles(ctx, wanted, upgradable),
		grabbed:  make(map[uint32]struct{}, len(wanted)+len(upgradable)),
		rejected: blocklist,
	}
	musicPass, err := s.newMusicPass(ctx)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	musicPass.rejected = blocklist
	bookPass, err := s.newBookPass(ctx)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	bookPass.rejected = blocklist
	var matched, albumsMatched, booksMatched int
	for _, idx := range indexers {
		items, err := s.indexers.Feed(ctx, idx.Name)
		if err != nil {
			slog.WarnContext(ctx, "feed-scan: indexer failed",
				"indexer", idx.Name, "error", err)
			continue
		}
		matched += s.processItems(ctx, items, pass)
		albumsMatched += s.processMusicItems(ctx, items, musicPass)
		booksMatched += s.processBookItems(ctx, items, bookPass)
	}

	span.SetAttributes(
		attribute.Int("rss.feed_scan.indexers", len(indexers)),
		attribute.Int("rss.feed_scan.upgrade_candidates", len(upgradable)),
		attribute.Int("rss.feed_scan.matched", matched),
		attribute.Int("rss.feed_scan.albums_matched", albumsMatched),
		attribute.Int("rss.feed_scan.books_matched", booksMatched),
	)
	slog.InfoContext(ctx, "feed-scan complete",
		"indexers", len(indexers), "matched", matched)
	return nil
}

func (s *FeedScanner) processItems(
	ctx context.Context,
	items []indexer.SearchResult,
	pass *feedPass,
) int {
	matched := 0
	for _, item := range items {
		if m := matchItem(item, pass.wanted); m != nil {
			if _, already := pass.grabbed[m.ID]; already {
				continue
			}
			if rejected(ctx, item, pass.rejected.Movie, m.ID) {
				continue
			}
			res := evaluateRelease(
				pass.profiles[m.QualityProfile],
				item,
				singleRelease,
			)
			if res.Rejected {
				slog.DebugContext(ctx, "feed-scan: quality rejected",
					"movie", m.Title, "release", item.Title,
					"reason", res.RejectReason)
				continue
			}
			matched++
			pass.grabbed[m.ID] = struct{}{}
			if _, err := s.grabber.Grab(ctx, item, m.ID); err != nil {
				slog.WarnContext(ctx, "feed-scan: grab failed",
					"movie", m.Title, "error", err)
				if !searchwindow.ReleaseBlameless(err) {
					if bumpErr := s.store.IncrementMovieGrabFailures(
						ctx,
						m.ID,
					); bumpErr != nil {
						slog.WarnContext(ctx, "feed-scan: bump grab_failures failed",
							"movie", m.Title, "error", bumpErr)
					}
				}
				continue
			}
			s.markSearched(ctx, m)
			continue
		}
		if m := matchItem(item, pass.upgrades); m != nil {
			if s.tryUpgrade(ctx, item, m, pass) {
				matched++
			}
		}
	}
	return matched
}

// tryUpgrade grabs item as a replacement for the movie's current file when the
// release outscores it under the movie's profile, and flags the new record so
// the importer overwrites instead of skipping. Reports whether it grabbed.
func (s *FeedScanner) tryUpgrade(
	ctx context.Context,
	item indexer.SearchResult,
	m *ent.Movie,
	pass *feedPass,
) bool {
	if _, already := pass.grabbed[m.ID]; already {
		return false
	}
	p := pass.profiles[m.QualityProfile]
	files := db.PresentFiles(m.Edges.MediaFiles)
	if !p.UpgradeAllowed || len(files) == 0 {
		return false
	}
	if rejected(ctx, item, pass.rejected.Movie, m.ID) {
		return false
	}
	rel := evaluateRelease(p, item, singleRelease)
	if rel.Rejected {
		slog.DebugContext(ctx, "feed-scan: quality rejected",
			"movie", m.Title, "release", item.Title,
			"reason", rel.RejectReason)
		return false
	}
	mf := files[0]
	file := qualityctx.ContextFromRow(mf)
	release := qualityctx.ContextFromRelease(
		item.Title, item.Size, item.Seeders, item.HasSeeders, singleRelease,
	)
	if !quality.ReplacesFile(p, file, release) {
		// Evaluate again here (cheap, pure) so the log can tell a band refusal
		// from a tie or an upgrade_until_score cap apart, rather than naming
		// only the first of ReplacesFile's three guards.
		slog.DebugContext(ctx, "feed-scan: upgrade skipped",
			"movie", m.Title, "release", item.Title,
			"file.resolution", file.Resolution,
			"file_score", quality.Evaluate(p, file).Score,
			"release_score", quality.Evaluate(p, release).Score)
		return false
	}
	cur := quality.Evaluate(p, file)

	pass.grabbed[m.ID] = struct{}{}
	rec, err := s.grabber.Grab(ctx, item, m.ID)
	if err != nil {
		slog.WarnContext(ctx, "feed-scan: upgrade grab failed",
			"movie", m.Title, "release", item.Title, "error", err)
		if !searchwindow.ReleaseBlameless(err) {
			if bumpErr := s.store.IncrementMovieGrabFailures(
				ctx,
				m.ID,
			); bumpErr != nil {
				slog.WarnContext(ctx, "feed-scan: bump grab_failures failed",
					"movie", m.Title, "error", bumpErr)
			}
		}
		return false
	}
	// Without the flag the importer refuses the transfer with ErrDestExists, so
	// the upgrade this run just grabbed can never land: actionable, not noise.
	if err := s.store.SetDownloadRecordReplaceMode(
		ctx, rec.ID, downloadrecord.ReplaceModeAll,
	); err != nil {
		slog.ErrorContext(ctx, "feed-scan: set replace mode failed",
			"movie", m.Title, "record.id", rec.ID, "error", err)
	}
	s.markSearched(ctx, m)
	slog.InfoContext(ctx, "feed-scan: grabbed upgrade",
		"movie", m.Title, "release", item.Title,
		"file_score", cur.Score, "release_score", rel.Score)
	return true
}

func (s *FeedScanner) markSearched(ctx context.Context, m *ent.Movie) {
	if err := s.store.ResetMovieGrabFailures(ctx, m.ID); err != nil {
		slog.WarnContext(ctx, "feed-scan: reset grab_failures failed",
			"movie", m.Title, "error", err)
	}
	if err := s.store.SetMovieLastSearchAt(ctx, m.ID, time.Now()); err != nil {
		slog.WarnContext(ctx, "feed-scan: set last_search_at failed",
			"movie", m.Title, "error", err)
	}
}

// resolveProfiles resolves each distinct profile name once per tick. Resolving
// per item recompiles every custom format's regex for every RSS item an
// indexer returns.
func resolveProfiles(
	ctx context.Context,
	lists ...[]*ent.Movie,
) map[string]quality.Profile {
	profiles := make(map[string]quality.Profile)
	for _, list := range lists {
		for _, m := range list {
			if _, ok := profiles[m.QualityProfile]; ok {
				continue
			}
			profiles[m.QualityProfile] = qualityFor(
				ctx,
				config.MediaMovie,
				m.QualityProfile,
			)
		}
	}
	return profiles
}

// buildWantedIndex keys each movie by every name a release may carry it under:
// its title, then its original title and the providers' alternative titles. A
// title outranks another movie's alias, so the second pass only fills keys the
// first left free.
func buildWantedIndex(movies []*ent.Movie) map[string]*ent.Movie {
	byTitleYear := make(map[string]*ent.Movie, len(movies))
	for _, m := range movies {
		byTitleYear[titleYearKey(m.Title, m.Year)] = m
	}
	for _, m := range movies {
		for _, name := range append([]string{m.OriginalTitle}, m.Aliases...) {
			key := titleYearKey(name, m.Year)
			if showKey(name) != "" && byTitleYear[key] == nil {
				byTitleYear[key] = m
			}
		}
	}
	return byTitleYear
}

// titleYearKey folds the title the way the TV, music and book feeds fold a
// name (showKey). A release name spells no colon, apostrophe or accent, so
// keyed on the lower-cased title alone, "Spider-Man: No Way Home", "Ocean's
// Eleven" and "Amélie" never equalled any release of theirs, and the feed is
// the only pass that upgrades a movie.
func titleYearKey(title string, year uint16) string {
	return fmt.Sprintf("%s|%d", showKey(title), year)
}

func matchItem(
	item indexer.SearchResult,
	byTitleYear map[string]*ent.Movie,
) *ent.Movie {
	parsed := library.Parse(item.Title)
	if parsed.Year == 0 {
		return nil
	}
	if m, ok := byTitleYear[titleYearKey(parsed.Title, parsed.Year)]; ok {
		return m
	}
	return nil
}
