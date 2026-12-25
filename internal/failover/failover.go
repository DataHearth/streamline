// Package failover replaces a download that receives nothing any more with
// another release of the same title: on its own once download.stall_timeout is
// over, or when a person asks.
//
// The searching is the media services' and the taking over is the download
// manager's; what is here is which download to act on, and what one search may
// lead to.
package failover

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/otelx"
)

// maxCandidates is how many releases one replacement tries. Each may cost its
// tracker a .torrent download.
const maxCandidates = 5

var (
	tracer = otel.Tracer("github.com/datahearth/streamline/internal/failover")
	meter  = otel.Meter("github.com/datahearth/streamline/internal/failover")

	outcomes = otelx.Must(meter.Int64Counter(
		"streamline.download.stalled",
		metric.WithDescription("What became of the stalled downloads acted on"),
	))
)

var (
	// ErrNoOtherRelease answers a replacement for which the indexers have no
	// other release the profile accepts and the client takes.
	ErrNoOtherRelease = errors.New("no other release was found")
	// ErrNotReplaceable answers a download that is no longer in progress, or of
	// a kind another release cannot take over from.
	ErrNotReplaceable = errors.New("this download cannot be replaced")
	// ErrBusy answers a replacement of a download that is being replaced.
	ErrBusy = errors.New("this download is being replaced already")
)

// Searcher finds the releases that may take over from a record, best first,
// the title's blocked ones left out.
type Searcher interface {
	ReplacementReleases(
		ctx context.Context,
		rec *ent.DownloadRecord,
	) ([]indexer.SearchResult, error)
}

// afterOutage is how long nothing is searched once no indexer answered. Each
// attempt waits out the timeout of every one of them.
const afterOutage = 15 * time.Minute

// Store is what the service reads and writes itself.
type Store interface {
	FindStallableRecord(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	OtherDownloadInFlight(
		ctx context.Context,
		rec *ent.DownloadRecord,
	) (bool, error)
	SetReplaceSearchedAt(ctx context.Context, id uint32, at time.Time) error
}

// Searchers holds the search of each kind of title.
type Searchers struct{ Movies, Series, Music, Books Searcher }

func (s Searchers) of(rec *ent.DownloadRecord) Searcher {
	switch e := rec.Edges; {
	case e.Movie != nil:
		return s.Movies
	case e.AnchorEpisode != nil:
		return s.Series
	case e.Album != nil:
		return s.Music
	case e.Book != nil:
		return s.Books
	}
	return nil
}

type Service struct {
	store     Store
	downloads download.Replacer
	search    Searchers

	mu   sync.Mutex
	busy map[uint32]struct{}

	// quietUntil is read and written by Run alone, which never overlaps itself.
	quietUntil time.Time
}

func New(store Store, downloads download.Replacer, search Searchers) *Service {
	return &Service{
		store: store, downloads: downloads, search: search,
		busy: map[uint32]struct{}{},
	}
}

// claim takes rec for one replacement; the func gives it back.
func (s *Service) claim(id uint32) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, taken := s.busy[id]; taken {
		return nil, false
	}
	s.busy[id] = struct{}{}
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.busy, id)
	}, true
}

// Run acts on the downloads whose time is up. Every stalled upgrade is
// refused, and at most one other download is replaced: each costs every
// indexer a search, and a client that lost its connection stalls all of its
// downloads at once.
func (s *Service) Run(ctx context.Context) error {
	due, err := s.downloads.DueStalled(ctx)
	if err != nil || len(due) == 0 {
		return err
	}
	ctx, span := tracer.Start(ctx, "failover.run")
	defer span.End()
	span.SetAttributes(attribute.Int("downloads.due", len(due)))

	searched := false
	for _, d := range due {
		if !d.Upgrade && (searched || time.Now().Before(s.quietUntil)) {
			continue
		}
		done, ok := s.claim(d.Record.ID)
		if !ok {
			continue
		}
		if d.Upgrade {
			err = s.downloads.RefuseStalled(ctx, d.Record)
			record(ctx, "refused", err)
		} else {
			searched, err = s.replaceDue(ctx, d.Record)
		}
		done()
		if movedOn(err) {
			slog.InfoContext(ctx, "a stalled download moved on, it is left alone",
				"record.id", d.Record.ID, "release", d.Record.Title, "reason", err)
			continue
		}
		if err != nil {
			otelx.RecordSpanError(span, err)
			slog.WarnContext(ctx, "acting on a stalled download failed",
				"record.id", d.Record.ID, "release", d.Record.Title, "error", err)
		}
	}
	return nil
}

// replaceDue replaces one download on its own and reports whether the indexers
// were searched for it.
func (s *Service) replaceDue(
	ctx context.Context,
	rec *ent.DownloadRecord,
) (bool, error) {
	covered, err := s.store.OtherDownloadInFlight(ctx, rec)
	if err != nil || covered {
		return false, err
	}
	_, err = s.replace(ctx, rec, false)
	record(ctx, "replaced", err)
	if errors.Is(err, ErrNoOtherRelease) {
		slog.InfoContext(ctx, "no other release for a stalled download, it stays",
			"record.id", rec.ID, "release", rec.Title)
		err = nil
	}
	if indexer.Unavailable(err) {
		s.quietUntil = time.Now().Add(afterOutage)
	}
	return true, err
}

// Replace replaces the download with the best other release at once, whatever
// its origin and however long it has been stalled, and returns the new record.
// On an error the download is as it was.
//
// It outlives the caller: a search can take longer than a browser waits, and a
// request that hung up must not stop the taking over half way.
func (s *Service) Replace(
	ctx context.Context,
	id uint32,
) (*ent.DownloadRecord, error) {
	ctx, span := tracer.Start(context.WithoutCancel(ctx), "failover.replace")
	defer span.End()
	span.SetAttributes(attribute.Int64("record.id", int64(id)))

	done, ok := s.claim(id)
	if !ok {
		return nil, otelx.RecordSpanError(span, ErrBusy)
	}
	defer done()
	rec, err := s.store.FindStallableRecord(ctx, id)
	if ent.IsNotFound(err) {
		err = ErrNotReplaceable
	}
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	// Before the search, which costs every indexer a request.
	if err := s.downloads.CheckStalled(ctx, rec); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	created, err := s.replace(ctx, rec, true)
	record(ctx, "replaced_by_hand", err)
	return created, otelx.RecordSpanError(span, err)
}

func (s *Service) replace(
	ctx context.Context,
	rec *ent.DownloadRecord,
	byHand bool,
) (*ent.DownloadRecord, error) {
	search := s.search.of(rec)
	if search == nil {
		return nil, ErrNotReplaceable
	}
	releases, err := search.ReplacementReleases(ctx, rec)
	if err != nil {
		return nil, err
	}
	tried := 0
	for _, r := range releases {
		// The same release from another tracker stalls on the same missing
		// seeders, and is what is about to be blocked.
		if strings.EqualFold(r.Title, rec.Title) ||
			r.InfoHash != "" && strings.EqualFold(r.InfoHash, rec.TorrentHash) {
			continue
		}
		if tried++; tried > maxCandidates {
			break
		}
		created, err := s.downloads.ReplaceStalled(ctx, rec, r, byHand)
		if err == nil {
			return created, nil
		}
		if !download.TryNextRelease(err) {
			// The title moved on, or no release would do now. The indexers did
			// answer, so they are not asked again before their time.
			if !movedOn(err) {
				s.stampSearch(ctx, rec)
			}
			return nil, fmt.Errorf("replace %q: %w", rec.Title, err)
		}
		slog.InfoContext(
			ctx,
			"a release cannot replace the stalled one, trying the next",
			"record.id",
			rec.ID,
			"release",
			r.Title,
			"error",
			err,
		)
	}
	s.stampSearch(ctx, rec)
	return nil, ErrNoOtherRelease
}

// movedOn reports a decision called off because the download, or its title, is
// not what it was when the decision was due.
func movedOn(err error) bool {
	return errors.Is(err, download.ErrStillDownloading) ||
		errors.Is(err, db.ErrNotDownloading) || errors.Is(err, db.ErrTitleCovered)
}

func (s *Service) stampSearch(ctx context.Context, rec *ent.DownloadRecord) {
	if err := s.store.SetReplaceSearchedAt(ctx, rec.ID, time.Now()); err != nil {
		slog.WarnContext(ctx, "stamp a stalled download's search failed",
			"record.id", rec.ID, "error", err)
	}
}

func record(ctx context.Context, outcome string, err error) {
	switch {
	case errors.Is(err, ErrNoOtherRelease):
		outcome = "no_other_release"
	case movedOn(err):
		outcome = "moved_on"
	case err != nil:
		outcome = "failed"
	}
	outcomes.Add(ctx, 1, metric.WithAttributes(attribute.String("outcome", outcome)))
}
