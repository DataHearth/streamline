package db

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/credit"
	"github.com/datahearth/streamline/ent/person"
)

// ErrPersonNotFound reports a person id with no row in the library.
var ErrPersonNotFound = errors.New("person not found")

// Person is one cast member rolled up over the whole library.
type Person struct {
	// ID is the persons row id, and the only identity the API pages and
	// looks up by. The provider ids below are data the person carries, not a
	// key: series cast comes from TVDB with no tmdb id at all, so keying on
	// tmdb_id collapsed every such actor into one.
	ID         uint32
	TMDBID     uint32
	TVDBID     uint32
	Name       string
	ProfileURL string
	PersonBio
	// Credits counts the library items — movies plus series — the person is
	// credited on, not the credit rows: a person listed twice on one title is
	// one credit.
	Credits uint32
}

// PersonBio is the biographical record the provider person-detail call fills
// in, shared by both person shapes the API serves. Every field is frequently
// absent: neither provider guarantees a biography or a death date, and a
// TVDB-sourced person has no KnownFor at all.
type PersonBio struct {
	Biography    string
	KnownFor     string
	Birthday     string
	Deathday     string
	PlaceOfBirth string
	IMDbID       string
	InstagramID  string
	TwitterID    string
}

// personRow projects a stored row onto the API-facing shape, minus the
// Credits rollup no single-row query computes.
func personRow(p *ent.Person) Person {
	return Person{
		ID:         p.ID,
		TMDBID:     p.TmdbID,
		TVDBID:     p.TvdbID,
		Name:       p.Name,
		ProfileURL: p.ProfileURL,
		PersonBio:  personBio(p),
	}
}

func personBio(p *ent.Person) PersonBio {
	return PersonBio{
		Biography:    p.Biography,
		KnownFor:     p.KnownFor,
		Birthday:     p.Birthday,
		Deathday:     p.Deathday,
		PlaceOfBirth: p.PlaceOfBirth,
		IMDbID:       p.ImdbID,
		InstagramID:  p.InstagramID,
		TwitterID:    p.TwitterID,
	}
}

type ListPeopleParams struct {
	// Query matches the person's name, folded on both sides.
	Query  string
	Offset uint32
	Limit  uint16
}

// MovieCredit is one movie a person is credited on, with the character they
// play or the job they hold there — both belong to the pairing, not to the
// person.
type MovieCredit struct {
	Movie     *ent.Movie
	Character string
	Job       string
}

// SeriesCredit is the series counterpart of MovieCredit.
type SeriesCredit struct {
	Series    *ent.TVShow
	Character string
	Job       string
}

// PersonCredits is everything the library knows about one person: their
// identity and both credit lists.
type PersonCredits struct {
	ID         uint32
	TMDBID     uint32
	TVDBID     uint32
	Name       string
	ProfileURL string
	PersonBio
	Movies []MovieCredit
	Series []SeriesCredit
	// Counts is the same rollup the series list renders, keyed by show id.
	// The credit query leaves the season/episode tree unloaded, so a credited
	// show carries no counts of its own — and the SPA's status rollup reads an
	// absent count as zero, badging a complete show "missing".
	Counts map[uint32]EpisodeCounts
}

// creditItemKey counts a person's credits by library item rather than by
// credit row. A credit belongs to exactly one owner, so concatenating the
// null owner yields NULL and COALESCE falls through to the other one; the
// prefix keeps a movie id and a series id of the same number apart.
func creditItemKey(cr *entsql.SelectTable) string {
	return fmt.Sprintf(
		"COUNT(DISTINCT COALESCE('movie:' || %s, 'series:' || %s))",
		cr.C(credit.MovieColumn), cr.C(credit.TvShowColumn),
	)
}

// ListPeople pages the library's cast members by credit count. Counting,
// filtering, ordering and paging all happen in SQL — the alternative is
// loading every person and every credit into Go to count names. The ranking
// reads indexes alone, and only the page's own people are read whole: a person
// row carries a biography, and reading each one off a slow disk takes seconds.
func (db *DB) ListPeople(
	ctx context.Context,
	p ListPeopleParams,
) ([]Person, error) {
	var ranked []struct {
		ID      uint32 `sql:"id"`
		Credits uint32 `sql:"title_credits"`
	}
	err := db.client.Person.Query().
		Modify(func(s *entsql.Selector) { rankPeople(s, p) }).
		Scan(ctx, &ranked)
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}

	ids := make([]uint32, 0, len(ranked))
	for _, r := range ranked {
		ids = append(ids, r.ID)
	}
	rows, err := db.client.Person.Query().Where(person.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list people: %w", err)
	}
	byID := make(map[uint32]*ent.Person, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}

	out := make([]Person, 0, len(ranked))
	for _, r := range ranked {
		// Gone between the two reads.
		row, ok := byID[r.ID]
		if !ok {
			continue
		}
		item := personRow(row)
		item.Credits = r.Credits
		out = append(out, item)
	}
	return out, nil
}

// rankPeople turns s into the page of person ids p asks for, each with its
// credit count, the most credited first. It counts per person rather than over
// a join, so that SQLite walks the names and never starts from the credits,
// where it would read a row of both tables for each.
func rankPeople(s *entsql.Selector, p ListPeopleParams) {
	// The partial index on title credits answers both subqueries alone.
	// Episode credits stay out: a long show's guest list would bury the cast.
	titleCredits := func() (*entsql.Selector, *entsql.SelectTable) {
		cr := entsql.Dialect(s.Dialect()).Table(credit.Table).As("person_credit")
		return entsql.Dialect(s.Dialect()).Select().From(cr).Where(entsql.And(
			entsql.ColumnsEQ(cr.C(credit.PersonColumn), s.C(person.FieldID)),
			entsql.IsNull(cr.C(credit.EpisodeColumn)),
		)), cr
	}
	credited, cr := titleCredits()
	count, countCr := titleCredits()
	s.Select(entsql.As(s.C(person.FieldID), "id")).
		AppendSelectExprAs(
			count.SelectExpr(entsql.Raw(creditItemKey(countCr))), "title_credits",
		).
		Where(entsql.Exists(credited.Select(cr.C(credit.PersonColumn)))).
		OrderBy(entsql.Desc("title_credits"), s.C(person.FieldName)).
		Limit(int(p.Limit)).
		Offset(int(p.Offset))
	if p.Query != "" {
		s.Where(foldContains(s, person.FieldName, p.Query))
	}
}

// PersonCredits returns every library item the given person is credited on.
// ErrPersonNotFound when no such person row exists.
func (db *DB) PersonCredits(
	ctx context.Context,
	id uint32,
) (*PersonCredits, error) {
	p, err := db.client.Person.Query().
		Where(person.ID(id)).
		WithCredits(func(q *ent.CreditQuery) {
			q.WithMovie().WithTvShow().WithEpisode(func(q *ent.EpisodeQuery) {
				q.WithSeason(func(q *ent.SeasonQuery) { q.WithTvShow() })
			})
		}).
		Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrPersonNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("person credits: %w", err)
	}

	out := &PersonCredits{
		ID:         p.ID,
		TMDBID:     p.TmdbID,
		TVDBID:     p.TvdbID,
		Name:       p.Name,
		ProfileURL: p.ProfileURL,
		PersonBio:  personBio(p),
		Movies:     make([]MovieCredit, 0, len(p.Edges.Credits)),
		Series:     make([]SeriesCredit, 0, len(p.Edges.Credits)),
	}
	type seriesKey struct {
		show           uint32
		character, job string
	}
	seen := make(map[seriesKey]struct{}, len(p.Edges.Credits))
	for _, c := range p.Edges.Credits {
		show := c.Edges.TvShow
		if ep := c.Edges.Episode; ep != nil && ep.Edges.Season != nil {
			show = ep.Edges.Season.Edges.TvShow
		}
		switch {
		case c.Edges.Movie != nil:
			out.Movies = append(out.Movies, MovieCredit{
				Movie:     c.Edges.Movie,
				Character: c.Character,
				Job:       c.Job,
			})
		case show != nil:
			// A guest on five episodes is one credit on the series.
			k := seriesKey{show.ID, c.Character, c.Job}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			out.Series = append(out.Series, SeriesCredit{
				Series:    show,
				Character: c.Character,
				Job:       c.Job,
			})
		}
	}
	slices.SortFunc(out.Movies, func(a, b MovieCredit) int {
		return strings.Compare(a.Movie.Title, b.Movie.Title)
	})
	slices.SortFunc(out.Series, func(a, b SeriesCredit) int {
		return strings.Compare(a.Series.Title, b.Series.Title)
	})

	showIDs := make([]uint32, 0, len(out.Series))
	for _, c := range out.Series {
		showIDs = append(showIDs, c.Series.ID)
	}
	out.Counts, err = db.episodeCounts(ctx, showIDs, time.Now())
	if err != nil {
		return nil, fmt.Errorf("person credits: %w", err)
	}
	return out, nil
}
