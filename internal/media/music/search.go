package music

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/media/searchwindow"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/utils/numeric"
)

// AlbumRelease is one indexer result judged against the artist's quality
// profile. A release the profile rejects is kept, with Score -1 and the
// reason, so the manual search can show it set aside.
type AlbumRelease struct {
	Result indexer.SearchResult
	Parsed library.ParsedMusicRelease
	Score  int
	// Reason says why Score is -1; empty otherwise.
	Reason string
}

func (r AlbumRelease) Rejected() bool { return r.Score < 0 }

// otherAlbumReason sets aside an album search result not named for the album.
const otherAlbumReason = "is not named for this album and artist"

// judge scores every result, dropping what the scope never lists and keeping
// the rest, best first with the rejected ones after. other, when set, names
// the reason a release is set aside whatever its quality; empty keeps it.
func judge(
	results []indexer.SearchResult,
	profile config.MusicQualityProfileEntry,
	scope library.MusicScope,
	wav bool,
	keep func(library.ParsedMusicRelease) bool,
	other func(indexer.SearchResult) string,
) []AlbumRelease {
	releases := make([]AlbumRelease, 0, len(results))
	for _, r := range results {
		parsed := library.ParseMusicRelease(r.Title)
		if !keep(parsed) {
			continue
		}
		score, reason := library.JudgeMusicRelease(parsed, profile, scope, wav)
		if other != nil {
			if why := other(r); why != "" {
				score, reason = -1, why
			}
		}
		releases = append(releases, AlbumRelease{
			Result: r, Parsed: parsed, Score: score, Reason: reason,
		})
	}
	slices.SortStableFunc(releases, func(x, y AlbumRelease) int {
		switch {
		case !x.Rejected() && y.Rejected():
			return -1
		case x.Rejected() && !y.Rejected():
			return 1
		case x.Score != y.Score:
			return y.Score - x.Score
		}
		return int(y.Result.Seeders) - int(x.Result.Seeders)
	})
	return releases
}

// answeringQuery drops, from what one search brought back, every result of an
// indexer none of whose results names the artist or could be the album. That
// is an indexer that did not search for the query: The Pirate Bay answers a
// term it cannot read with the hundred most seeded torrents of the category,
// and RuTracker matches a title it cannot read on the year alone. Judged per
// search, since the same indexer answers the artist's Latin name properly.
func answeringQuery(
	results []indexer.SearchResult,
	artist *ent.Artist,
	a *ent.Album,
) []indexer.SearchResult {
	answered := make(map[string]bool)
	for _, r := range results {
		if library.ReleaseOpensOnArtist(r.Title, artist) ||
			library.ReleaseNamesAlbum(r.Title, artist, a) {
			answered[r.Indexer] = true
		}
	}
	return slices.DeleteFunc(results, func(r indexer.SearchResult) bool {
		return !answered[r.Indexer]
	})
}

// withoutRepeats drops the releases a later query of one search found again.
func withoutRepeats(results []indexer.SearchResult) []indexer.SearchResult {
	type release struct {
		title, indexer string
		size           int64
	}
	seen := make(map[release]struct{}, len(results))
	return slices.DeleteFunc(results, func(r indexer.SearchResult) bool {
		k := release{r.Title, r.Indexer, r.Size}
		_, dup := seen[k]
		seen[k] = struct{}{}
		return dup
	})
}

// notRejected drops the releases the user rejected for the album from the
// held-download dialog, so an automatic pick takes the next-best one instead.
func notRejected(
	ctx context.Context,
	releases []AlbumRelease,
	blocklist *db.ReleaseBlocklist,
	albumID uint32,
) []AlbumRelease {
	return slices.DeleteFunc(slices.Clone(releases), func(r AlbumRelease) bool {
		if !blocklist.Album(albumID, r.Result.InfoHash, r.Result.Title) {
			return false
		}
		slog.InfoContext(ctx, "music search: skipping a release the user rejected",
			"album.id", albumID, "release", r.Result.Title)
		return true
	})
}

// SearchAlbumReleases queries the indexers for the album and judges every
// result against the artist's profile; the automatic search grabs from the
// same list. A discography never appears: it is rejected by scope, not
// listed. A release whose name does not read as this artist and this album
// stays listed but rejected: an indexer answers with whatever loosely matches
// the query, and a name that cannot be read is not known to be the album.
func (s *Service) SearchAlbumReleases(
	ctx context.Context,
	albumID uint32,
) ([]AlbumRelease, error) {
	ctx, span := tracer.Start(ctx, "music.search_album",
		trace.WithAttributes(attribute.Int("album.id", int(albumID))))
	defer span.End()

	a, err := s.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, albumNotFound(err))
	}
	artist := a.Edges.Artist
	if artist == nil {
		return nil, otelx.RecordSpanError(
			span, fmt.Errorf("album %d has no artist", albumID))
	}
	profile, ok := config.ResolveMusicQualityProfile(artist.QualityProfile)
	if !ok {
		return nil, otelx.RecordSpanError(span, ErrNoQualityProfile)
	}

	var year uint16
	if a.ReleaseDate != nil {
		year = numeric.SaturateU16(a.ReleaseDate.Year())
	}
	found, err := s.indexer.SearchAlbum(ctx, artist.Name, a.Title, year)
	if err != nil {
		return nil, otelx.RecordSpanError(span, fmt.Errorf("search album: %w", err))
	}
	results := answeringQuery(found, artist, a)
	if name, title, ok := library.LatinAlbumQuery(artist, a); ok {
		// No year: one more request per indexer, not two.
		found, err := s.indexer.SearchAlbum(ctx, name, title, 0)
		if err != nil {
			return nil, otelx.RecordSpanError(
				span, fmt.Errorf("search album: %w", err))
		}
		results = append(results, answeringQuery(found, artist, a)...)
		// Trackers file a translated work under names nobody can list: Этажи
		// is "Floor" on two of them, and the artist's name is the only query
		// that finds it. Sent last and only when nothing named the album.
		if !slices.ContainsFunc(results, func(r indexer.SearchResult) bool {
			return library.ReleaseNamesAlbum(r.Title, artist, a)
		}) {
			found, err := s.indexer.SearchArtist(ctx, name)
			if err != nil {
				return nil, otelx.RecordSpanError(
					span, fmt.Errorf("search album: %w", err))
			}
			results = append(results, answeringQuery(found, artist, a)...)
		}
	}
	results = withoutRepeats(results)
	releases := judge(results, profile, library.MusicScopeAlbum,
		library.ConvertsWAV(s.prober),
		func(p library.ParsedMusicRelease) bool { return !p.Discography },
		func(r indexer.SearchResult) string {
			if !library.ReleaseNamesAlbum(r.Title, artist, a) {
				return otherAlbumReason
			}
			return ""
		})
	span.SetAttributes(attribute.Int("releases", len(releases)))
	return releases, nil
}

// BrowseArtistReleases queries the indexers for the artist's name and keeps
// only the discography packs whose artist part is this artist, judged against
// the artist's profile. One request per enabled indexer, no MusicBrainz call.
func (s *Service) BrowseArtistReleases(
	ctx context.Context,
	artistID uint32,
) ([]AlbumRelease, error) {
	ctx, span := tracer.Start(ctx, "music.browse_artist",
		trace.WithAttributes(attribute.Int("artist.id", int(artistID))))
	defer span.End()

	a, err := s.db.FindArtistRow(ctx, artistID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, notFound(err))
	}
	profile, ok := config.ResolveMusicQualityProfile(a.QualityProfile)
	if !ok {
		return nil, otelx.RecordSpanError(span, ErrNoQualityProfile)
	}
	results, err := s.indexer.SearchArtist(ctx, a.Name)
	if err != nil {
		return nil, otelx.RecordSpanError(span, fmt.Errorf("search artist: %w", err))
	}
	byArtist := make([]indexer.SearchResult, 0, len(results))
	for _, r := range results {
		if library.ReleaseNamedByArtist(r.Title, a) {
			byArtist = append(byArtist, r)
		}
	}
	releases := judge(byArtist, profile, library.MusicScopeArtist,
		library.ConvertsWAV(s.prober),
		func(p library.ParsedMusicRelease) bool { return p.Discography }, nil)
	span.SetAttributes(attribute.Int("releases", len(releases)))
	return releases, nil
}

// GrabArtistRelease grabs a discography pack for the artist. The download
// manager links the record to every album of the artist that is monitored,
// released, hydrated and wanted, paused or failed, and marks them downloading.
func (s *Service) GrabArtistRelease(
	ctx context.Context,
	artistID uint32,
	result indexer.SearchResult,
	replace bool,
) error {
	ctx, span := tracer.Start(ctx, "music.grab_artist_pack",
		trace.WithAttributes(
			attribute.Int("artist.id", int(artistID)),
			attribute.String("release.title", result.Title),
			attribute.Bool("replace_existing", replace),
		))
	defer span.End()

	a, err := s.db.FindArtistRow(ctx, artistID)
	if err != nil {
		return otelx.RecordSpanError(span, notFound(err))
	}
	if _, ok := config.ResolveMusicQualityProfile(a.QualityProfile); !ok {
		return otelx.RecordSpanError(span, ErrNoQualityProfile)
	}
	rec, err := s.download.GrabArtistPack(ctx, result, artistID)
	if err != nil {
		return otelx.RecordSpanError(span, fmt.Errorf("grab artist pack: %w", err))
	}
	if replace {
		if err := s.db.SetDownloadRecordReplaceMode(
			ctx, rec.ID, downloadrecord.ReplaceModeAll,
		); err != nil {
			slog.WarnContext(ctx, "grab artist pack: set replace mode failed",
				"download_record.id", rec.ID, "error", err)
		}
	}
	slog.InfoContext(ctx, "discography pack grabbed",
		"artist.id", artistID, "release", result.Title, "indexer", result.Indexer)
	return nil
}

// searchAlbum searches the indexers for one album and grabs the best release
// the profile accepts. It reports whether it grabbed, and the error of a search
// no indexer answered, which ends a pass over several albums. last_search_at
// is stamped whenever the indexers answered, so the cooldown advances on an
// empty result too; a failed search stamps nothing and counts no strike.
func (s *Service) searchAlbum(ctx context.Context, a *ent.Album) (bool, error) {
	ctx, span := tracer.Start(download.Automatic(ctx), "music.search_album_pass",
		trace.WithAttributes(attribute.Int("album.id", int(a.ID))))
	defer span.End()

	// One row per pass at the album's scope, as a movie search writes: the
	// outcome is what an empty history otherwise leaves unexplained.
	outcome, results := "no_match", 0
	defer func() {
		if err := events.Record(
			ctx, nil, events.TypeSearched, events.ScopeAlbum, a.ID,
			map[string]any{"outcome": outcome, "results": results},
		); err != nil {
			slog.WarnContext(ctx, "music search: record searched event failed",
				"album.id", a.ID, "error", err)
		}
	}()

	// Read before the query, so a failing database does not cost an indexer
	// request; without it the pick could be the release the user rejected.
	blocklist, err := s.db.RejectedReleases(ctx)
	if err != nil {
		outcome = "blocklist_failed"
		otelx.RecordSpanError(span, err)
		slog.WarnContext(ctx, "music search: rejected releases unavailable",
			"album.id", a.ID, "error", err)
		return false, nil
	}
	releases, err := s.SearchAlbumReleases(ctx, a.ID)
	if err != nil {
		outcome = "search_failed"
		otelx.RecordSpanError(span, err)
		slog.WarnContext(ctx, "music search: search failed",
			"album.id", a.ID, "error", err)
		if indexer.Unavailable(err) {
			return false, err
		}
		return false, nil
	}
	results = len(releases)
	if err := s.db.SetAlbumLastSearchAt(ctx, a.ID, time.Now()); err != nil {
		otelx.RecordSpanError(span, err)
		slog.WarnContext(ctx, "music search: stamp last_search_at failed",
			"album.id", a.ID, "error", err)
	}
	accepted := slices.DeleteFunc(
		notRejected(ctx, releases, blocklist, a.ID),
		func(r AlbumRelease) bool { return r.Rejected() || r.Result.NoSeeders() },
	)
	if len(accepted) == 0 {
		return false, nil
	}

	// A CUE disc image is only known once the release's own .torrent is
	// read, so its refusal costs no strike and the next release is tried in
	// the same pass.
	// ponytail: the image is fetched again next pass; blocklist it if those
	// requests ever matter against a rate-limited tracker.
	for _, r := range accepted {
		if err = s.GrabAlbumRelease(ctx, a.ID, r.Result); !errors.Is(
			err, download.ErrCueImage,
		) {
			break
		}
		slog.InfoContext(ctx, "music search: release is a CD image, trying the next",
			"album.id", a.ID, "release", r.Result.Title)
	}
	if errors.Is(err, download.ErrCueImage) {
		outcome = "cue_image"
		return false, nil
	}
	if err != nil {
		outcome = "grab_failed"
		otelx.RecordSpanError(span, err)
		slog.WarnContext(ctx, "music search: grab failed",
			"album.id", a.ID, "error", err)
		if !searchwindow.ReleaseBlameless(err) {
			if e := s.db.IncrementAlbumGrabFailures(ctx, a.ID); e != nil {
				slog.WarnContext(ctx, "music search: bump grab_failures failed",
					"album.id", a.ID, "error", e)
			}
		}
		return false, nil
	}
	outcome = "grabbed"
	if err := s.db.ResetAlbumGrabFailures(ctx, a.ID); err != nil {
		slog.WarnContext(ctx, "music search: reset grab_failures failed",
			"album.id", a.ID, "error", err)
	}
	return true, nil
}

// SearchAlbumNow runs one search-and-grab pass for the album in the
// background. It waives the cooldown and the failure cap, and does nothing for
// an album that is not wanted, is upcoming, or already has a download in
// flight. A missing quality profile is logged, not answered.
func (s *Service) SearchAlbumNow(ctx context.Context, albumID uint32) error {
	ctx, span := tracer.Start(ctx, "music.search_album_now",
		trace.WithAttributes(attribute.Int("album.id", int(albumID))))
	defer span.End()

	a, err := s.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return otelx.RecordSpanError(span, albumNotFound(err))
	}
	if a.Status != album.StatusWanted ||
		albumStatusAt(a, time.Now()) == StatusUpcoming {
		return nil
	}
	live, err := s.db.AlbumHasLiveRecord(ctx, albumID)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if live {
		return nil
	}
	if _, ok := config.PickDownloadClient(); !ok {
		slog.InfoContext(ctx, "music search-now: no enabled download client",
			"album.id", albumID)
		return nil
	}
	bg := trace.ContextWithSpanContext(
		context.WithoutCancel(ctx),
		trace.SpanContext{},
	)
	s.background.Start(bg, func(bg context.Context) {
		defer observability.RecoverPanic(bg, "music.search_album", nil)
		_, _ = s.searchAlbum(bg, a)
	})
	return nil
}

// SearchArtistNow runs the album pass over the artist's monitored, released,
// hydrated, wanted albums one after the other in the background.
func (s *Service) SearchArtistNow(ctx context.Context, artistID uint32) error {
	ctx, span := tracer.Start(ctx, "music.search_artist_now",
		trace.WithAttributes(attribute.Int("artist.id", int(artistID))))
	defer span.End()

	if _, err := s.db.FindArtistRow(ctx, artistID); err != nil {
		return otelx.RecordSpanError(span, notFound(err))
	}
	albums, err := s.db.ListArtistAlbumsForSearch(ctx, artistID)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if len(albums) == 0 {
		return nil
	}
	if _, ok := config.PickDownloadClient(); !ok {
		slog.InfoContext(ctx, "music search-now: no enabled download client",
			"artist.id", artistID)
		return nil
	}
	bg := trace.ContextWithSpanContext(
		context.WithoutCancel(ctx),
		trace.SpanContext{},
	)
	s.background.Start(bg, func(bg context.Context) {
		defer observability.RecoverPanic(bg, "music.search_artist", nil)
		bg, span := tracer.Start(bg, "music.search_artist",
			trace.WithAttributes(
				attribute.Int("artist.id", int(artistID)),
				attribute.Int("albums", len(albums)),
			))
		defer span.End()
		grabbed := 0
		for _, a := range albums {
			live, err := s.db.AlbumHasLiveRecord(bg, a.ID)
			if err != nil || live {
				continue
			}
			ok, err := s.searchAlbum(bg, a)
			if err != nil {
				// No indexer answered: every album after it would wait out
				// the same timeout for the same non-answer.
				otelx.RecordSpanError(span, err)
				break
			}
			if ok {
				grabbed++
			}
		}
		span.SetAttributes(attribute.Int("grabbed", grabbed))
	})
	return nil
}

// SearchTrackNow searches for the album holding the track: indexers answer by
// artist and album, and the importer fills the missing track from the grabbed
// release.
func (s *Service) SearchTrackNow(ctx context.Context, trackID uint32) error {
	t, err := s.db.FindTrackByID(ctx, trackID)
	if err != nil {
		if ent.IsNotFound(err) {
			return ErrTrackNotFound
		}
		return err
	}
	return s.SearchAlbumNow(ctx, t.Edges.Album.ID)
}
