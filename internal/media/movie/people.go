package movie

import (
	"context"
	"log/slog"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

// personDetailConcurrency bounds the provider person-detail calls one
// enrichment pass has in flight. A title credits a dozen-plus people and
// fetching them strictly serially is a visible pause on the add that asked
// for them; four keeps that short without turning one import into a burst
// against the provider's rate limit.
const personDetailConcurrency = 4

// enrichPeople fills in the biographical record of every person this movie
// credits who has never been enriched, and runs *after* the title's
// transaction has committed.
//
// That ordering is the whole point. ReplaceCast writes the credits inside the
// caller's transaction, and this is single-writer SQLite: a dozen provider
// round-trips issued from inside that transaction would hold the write lock
// across the network and stall every other writer in the process for as long
// as the slowest one took.
//
// A person is enriched once ever — db.PeopleNeedingDetails only returns rows
// with a nil details_fetched_at — so an actor credited on thirty titles costs
// one call, not thirty.
//
// Nothing here can fail the import. The movie and its cast are already
// committed and matter far more than a biography; a lookup that errors is
// logged and skipped with the stamp left nil, so the next metadata refresh
// retries it.
func (s *Service) enrichPeople(ctx context.Context, movieID uint32) {
	ctx, span := tracer.Start(ctx, "movie.enrich_people",
		trace.WithAttributes(attribute.Int64("movie.id", int64(movieID))),
	)
	defer span.End()

	people, err := s.db.PeopleNeedingDetails(ctx, db.CastOwnerMovie, movieID)
	if err != nil {
		otelx.RecordSpanError(span, err)
		slog.WarnContext(ctx, "cast enrichment work list failed",
			"movie.id", movieID, "error", err)
		return
	}
	if len(people) == 0 {
		return
	}
	span.SetAttributes(attribute.Int("people.pending", len(people)))

	sem := make(chan struct{}, personDetailConcurrency)
	var wg sync.WaitGroup
	for _, p := range people {
		// The movie service holds the TMDB client and nothing else, so a
		// person carrying only a tvdb id is left to whichever series credits
		// them; one with neither has nothing to look up at all.
		if p.TMDBID == 0 {
			continue
		}
		sem <- struct{}{}
		wg.Go(func() {
			defer observability.RecoverPanic(ctx, "movie.enrich_people", nil)
			defer func() { <-sem }()
			s.enrichPerson(ctx, p)
		})
	}
	wg.Wait()
}

// enrichPeopleInBackground runs enrichPeople off its caller's goroutine, for
// an add: the movie and its cast are committed and the answer does not carry
// the biographies, so the request does not wait for one provider call per
// person, and a client that hung up does not stop them. The passes run one at
// a time, so a run of adds (a bulk import commit) keeps the provider at
// personDetailConcurrency calls and not that many per title added.
func (s *Service) enrichPeopleInBackground(ctx context.Context, movieID uint32) {
	s.background.Start(context.WithoutCancel(ctx), func(bg context.Context) {
		defer observability.RecoverPanic(bg, "movie.enrich_people", nil)
		s.enrichQueue.Lock()
		defer s.enrichQueue.Unlock()
		if bg.Err() != nil {
			return
		}
		s.enrichPeople(bg, movieID)
	})
}

func (s *Service) enrichPerson(ctx context.Context, p db.Person) {
	d, err := s.metadata.GetPerson(ctx, p.TMDBID)
	if err != nil {
		slog.WarnContext(ctx, "person details fetch failed",
			"person.id", p.ID, "person.tmdb_id", p.TMDBID, "error", err)
		return
	}
	if d == nil {
		return
	}
	if err := s.db.SavePersonDetails(ctx, p.ID, *d); err != nil {
		slog.WarnContext(ctx, "person details save failed",
			"person.id", p.ID, "error", err)
	}
}

// fetchPeoplePhotos keeps a local copy of the photo of everyone a movie
// credits, which is what extensions read; Fetch skips one already cached.
// A failed download is retried by the next pass.
func (s *Service) fetchPeoplePhotos(ctx context.Context) {
	if s.posters == nil {
		return
	}
	ctx, span := tracer.Start(ctx, "movie.fetch_people_photos")
	defer span.End()
	people, err := s.db.PeopleWithPhotos(ctx, db.CastOwnerMovie)
	if err != nil {
		otelx.RecordSpanError(span, err)
		slog.WarnContext(ctx, "people photo work list failed", "error", err)
		return
	}
	span.SetAttributes(attribute.Int("people.count", len(people)))
	for _, p := range people {
		if err := s.posters.Fetch(ctx, "people", p.ID, p.ProfileURL); err != nil {
			slog.WarnContext(ctx, "person photo fetch failed",
				"person.id", p.ID, "error", err)
		}
	}
}
