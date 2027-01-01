package db

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/artistmember"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediaevent"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/metadatachange"
	"github.com/datahearth/streamline/ent/musiccredit"
	"github.com/datahearth/streamline/ent/predicate"
	"github.com/datahearth/streamline/ent/track"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/utils/numeric"
)

const (
	// hydratingCreditsWindow is how long after an album's tracks land its
	// missing credits still count as the artist hydrating. A heavy release
	// call that failed is retried by the metadata sweep, possibly a day later;
	// the SPA must not poll for that long.
	hydratingCreditsWindow = time.Hour

	// MaxCreditsTracks is the largest release the credits sweep retries: the
	// heavy relationship expansion of a box set outgrows the response cap.
	MaxCreditsTracks = 80
)

// PersonSeed is a credited person: a featured artist or a writer of a track.
type PersonSeed struct {
	Name string
	MBID string
}

type TrackSeed struct {
	MBID             string
	ReleaseTrackMBID string
	Title            string
	Aliases          []string
	Disc             uint8
	Position         uint16
	Duration         uint32
	Bonus            bool
	Artists          []PersonSeed
	ArtistCredit     string
	Featuring        []PersonSeed
	// Writers, Credits and Performers are stored only when the release
	// call's credits are complete.
	Writers    []MusicCreditSeed
	Credits    []MusicCreditSeed
	Performers []PerformerSeed
}

// MusicCreditSeed is one credit of an album or a track; Role is one of the
// musiccredit role values.
type MusicCreditSeed struct {
	PersonSeed
	Role string
}

type PerformerSeed struct {
	PersonSeed
	Instruments []string
	Guest       bool
}

// AlbumSeed is a release group as the artist's discography lists it. The
// tracks arrive later, through SetAlbumHydration.
type AlbumSeed struct {
	MBID         string
	Title        string
	Type         string
	ReleaseDate  *time.Time
	OriginalDate string
	Monitored    bool
}

type MemberSeed struct {
	Name        string
	MBID        string
	Instruments []string
	FromYear    uint16
	ToYear      uint16
}

type CreateArtistParams struct {
	MBID           string
	Name           string
	SortName       string
	Aliases        []string
	Monitor        artist.Monitor
	Type           string
	Origin         string
	Since          uint16
	Genre          string
	DeezerID       uint32
	WikidataID     string
	QualityProfile string
	Members        []MemberSeed
	Albums         []AlbumSeed
}

// RefreshArtistParams carries provider-sourced fields. Albums already stored
// keep their monitored flag and status; only albums new to the artist are
// created, with the seed's Monitored.
type RefreshArtistParams struct {
	Name        string
	SortName    string
	Aliases     []string
	Type        string
	Origin      string
	Since       uint16
	Genre       string
	DeezerID    uint32
	WikidataID  string
	Members     []MemberSeed
	Albums      []AlbumSeed
	RefreshedAt time.Time
}

// ArtistDetailsParams are the overview fields the Wikipedia step fills; only
// non-empty ones are written, so a locale with no article keeps what it had.
type ArtistDetailsParams struct {
	Overview         string
	OverviewSource   string
	OverviewFR       string
	OverviewSourceFR string
	DeezerID         uint32
}

// HydrationParams is everything one album's release call yields. Credits and
// Performers are written only when CreditsComplete: a light fallback has no
// relationships and must not erase what an earlier heavy call stored.
type HydrationParams struct {
	ReleaseMBID   string
	OriginalDate  string
	EditionDate   string
	Genres        []string
	Aliases       []string
	Barcode       string
	Label         string
	CatalogNumber string
	Country       string
	Media         []string
	// EditionFormats, EditionCountry and EditionDisambiguation name the
	// followed release (see the Album schema).
	EditionFormats        []string
	EditionCountry        string
	EditionDisambiguation string
	Studio                string
	Tracks                []TrackSeed
	Credits               []MusicCreditSeed
	Performers            []PerformerSeed
	CreditsComplete       bool
}

func joinCSV(s []string) string { return strings.Join(s, ",") }

// creditRole is a seed's role as the column stores it, nil for none.
func creditRole(r string) *musiccredit.Role {
	if r == "" {
		return nil
	}
	role := musiccredit.Role(r)
	return &role
}

func createAlbum(
	ctx context.Context,
	c *ent.Client,
	artistID uint32,
	a AlbumSeed,
) error {
	b := c.Album.Create().
		SetMbid(a.MBID).
		SetTitle(a.Title).
		SetMonitored(a.Monitored).
		SetArtistID(artistID).
		SetNillableReleaseDate(a.ReleaseDate).
		SetOriginalDate(a.OriginalDate)
	if a.Type != "" {
		b = b.SetType(album.Type(a.Type))
	}
	return b.Exec(ctx)
}

// sharedLink is one album linkSharedAlbums listed under an artist, logged by
// the caller once its transaction commits.
type sharedLink struct{ albumID, ownerID uint32 }

func logSharedLinks(ctx context.Context, artistID uint32, links []sharedLink) {
	for _, l := range links {
		slog.InfoContext(ctx, "listed shared album under artist",
			"album.id", l.albumID, "artist.id", artistID, "owner.id", l.ownerID)
	}
}

// linkSharedAlbums lists under the artist every seeded release group another
// artist already owns, since the mbid is one row however many artists it
// credits, and returns the mbids it handled so the caller neither inserts nor
// refreshes them (the owner keeps the row up to date), with the new links.
func linkSharedAlbums(
	ctx context.Context,
	c *ent.Client,
	artistID uint32,
	seeds []AlbumSeed,
) (map[string]bool, []sharedLink, error) {
	if len(seeds) == 0 {
		return nil, nil, nil
	}
	mbids := make([]string, len(seeds))
	for i, a := range seeds {
		mbids[i] = a.MBID
	}
	rows, err := c.Album.Query().
		Where(
			album.MbidIn(mbids...),
			album.Not(album.HasArtistWith(artist.IDEQ(artistID))),
		).
		WithArtist(func(q *ent.ArtistQuery) { q.Select(artist.FieldID) }).
		WithCoArtists(func(q *ent.ArtistQuery) { q.Select(artist.FieldID) }).
		All(ctx)
	if err != nil {
		return nil, nil, err
	}
	shared := make(map[string]bool, len(rows))
	var links []sharedLink
	for _, a := range rows {
		shared[a.Mbid] = true
		if slices.ContainsFunc(a.Edges.CoArtists, func(co *ent.Artist) bool {
			return co.ID == artistID
		}) {
			continue
		}
		if err := c.Album.UpdateOne(a).
			AddCoArtistIDs(artistID).
			Exec(ctx); err != nil {
			return nil, nil, err
		}
		links = append(links, sharedLink{albumID: a.ID, ownerID: a.Edges.Artist.ID})
	}
	return shared, links, nil
}

// AlbumOfArtist matches the albums listed under the artist: the ones it owns
// and the ones it is co-credited on.
func AlbumOfArtist(id uint32) predicate.Album {
	return albumOfArtists([]uint32{id})
}

// albumOfArtists tests the owner column and the join table directly, each by
// its index: through the edges, SQLite walks every album of the library and
// looks its artists up one by one.
func albumOfArtists(ids []uint32) predicate.Album {
	return func(s *entsql.Selector) {
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		b := entsql.Dialect(s.Dialect())
		co := b.Table(album.CoArtistsTable)
		s.Where(entsql.Or(
			entsql.In(s.C(album.ArtistColumn), args...),
			entsql.In(
				s.C(album.FieldID),
				b.Select(co.C(album.CoArtistsPrimaryKey[1])).
					From(co).
					Where(entsql.In(co.C(album.CoArtistsPrimaryKey[0]), args...)),
			),
		))
	}
}

// albumIDsOfArtists selects the ids of the albums listed under the artists.
func albumIDsOfArtists(dialect string, ids []uint32) *entsql.Selector {
	t := entsql.Dialect(dialect).Table(album.Table)
	sel := entsql.Dialect(dialect).Select(t.C(album.FieldID)).From(t)
	albumOfArtists(ids)(sel)
	return sel
}

// ArtistAlbums is every album listed under the artist, owned then co-credited,
// from an artist read with both edges loaded.
func ArtistAlbums(a *ent.Artist) []*ent.Album {
	return slices.Concat(a.Edges.Albums, a.Edges.CoAlbums)
}

// artistHasAlbum matches the artists with a listed album the predicates match.
func artistHasAlbum(p ...predicate.Album) predicate.Artist {
	return artist.Or(artist.HasAlbumsWith(p...), artist.HasCoAlbumsWith(p...))
}

func replaceMembers(
	ctx context.Context,
	c *ent.Client,
	artistID uint32,
	members []MemberSeed,
) error {
	if _, err := c.ArtistMember.Delete().
		Where(artistmember.HasArtistWith(artist.IDEQ(artistID))).
		Exec(ctx); err != nil {
		return err
	}
	if len(members) == 0 {
		return nil
	}
	creates := make([]*ent.ArtistMemberCreate, len(members))
	for i, m := range members {
		creates[i] = c.ArtistMember.Create().
			SetName(m.Name).
			SetMbid(m.MBID).
			SetInstruments(joinCSV(m.Instruments)).
			SetFromYear(m.FromYear).
			SetToYear(m.ToYear).
			SetOrdinal(numeric.SaturateU16(i)).
			SetArtistID(artistID)
	}
	return c.ArtistMember.CreateBulk(creates...).Exec(ctx)
}

func (db *DB) CreateArtist(
	ctx context.Context,
	p CreateArtistParams,
) (*ent.Artist, error) {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	b := tx.Artist.Create().
		SetMbid(p.MBID).
		SetName(p.Name).
		SetSortName(p.SortName).
		SetAliases(append([]string{}, p.Aliases...)).
		SetOrigin(p.Origin).
		SetSince(p.Since).
		SetGenre(p.Genre).
		SetDeezerID(p.DeezerID).
		SetWikidataID(p.WikidataID).
		SetQualityProfile(p.QualityProfile)
	if p.Monitor != "" {
		b = b.SetMonitor(p.Monitor)
	}
	if p.Type != "" {
		b = b.SetType(artist.Type(p.Type))
	}
	row, err := b.Save(ctx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := replaceMembers(ctx, tx.Client(), row.ID, p.Members); err != nil {
		tx.Rollback()
		return nil, err
	}
	shared, links, err := linkSharedAlbums(ctx, tx.Client(), row.ID, p.Albums)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	for _, a := range p.Albums {
		if shared[a.MBID] {
			continue
		}
		if err := createAlbum(ctx, tx.Client(), row.ID, a); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	logSharedLinks(ctx, row.ID, links)
	return db.FindArtistByID(ctx, row.ID)
}

// withAlbumTree eager-loads an album's tracks in disc order with their files
// and credits (those matching trackCredits, all of them without any), the
// album's own credits, and the artists it is listed under.
func withAlbumTree(q *ent.AlbumQuery, trackCredits ...predicate.MusicCredit) {
	withAlbumArtists(q)
	q.WithCredits(func(cq *ent.MusicCreditQuery) {
		cq.Order(ent.Asc(musiccredit.FieldOrdinal))
	}).WithTracks(func(tq *ent.TrackQuery) {
		tq.Order(ent.Asc(track.FieldDisc), ent.Asc(track.FieldPosition)).
			WithMediaFiles().
			WithCredits(func(cq *ent.MusicCreditQuery) {
				cq.Where(trackCredits...).Order(ent.Asc(musiccredit.FieldOrdinal))
			})
	})
}

// withAlbumArtists eager-loads the album's owner and co-artists.
func withAlbumArtists(q *ent.AlbumQuery) {
	q.WithArtist().WithCoArtists(func(aq *ent.ArtistQuery) {
		aq.Order(ent.Asc(artist.FieldID))
	})
}

func (db *DB) FindArtistByID(ctx context.Context, id uint32) (*ent.Artist, error) {
	// Every credit of every track is hundreds of pages for a large discography,
	// each an uncached read on a networked volume the first time an artist
	// loads. The page shows only the guests across the discography, and
	// FindAlbumByID has the rest for one release. Filtering to the kinds a track
	// row displays would save nothing: those rows share their pages with the rest.
	featuring := musiccredit.KindEQ(musiccredit.KindFeaturing)
	return db.client.Artist.Query().
		Where(artist.IDEQ(id)).
		WithMembers(func(mq *ent.ArtistMemberQuery) {
			mq.Order(ent.Asc(artistmember.FieldOrdinal))
		}).
		WithAlbums(func(q *ent.AlbumQuery) {
			q.Order(ent.Desc(album.FieldReleaseDate), ent.Asc(album.FieldTitle))
			withAlbumTree(q, featuring)
		}).
		WithCoAlbums(func(q *ent.AlbumQuery) {
			q.Order(ent.Desc(album.FieldReleaseDate), ent.Asc(album.FieldTitle))
			withAlbumTree(q, featuring)
		}).
		Only(ctx)
}

func (db *DB) FindArtistTrackCredits(
	ctx context.Context,
	id uint32,
) (*ent.Artist, error) {
	withTrackCredits := func(q *ent.AlbumQuery) {
		withAlbumArtists(q)
		q.WithTracks(func(tq *ent.TrackQuery) {
			tq.WithCredits(func(cq *ent.MusicCreditQuery) {
				cq.Where(musiccredit.KindIn(musiccredit.KindArtist, musiccredit.KindWriter)).
					Order(ent.Asc(musiccredit.FieldOrdinal))
			})
		})
	}
	return db.client.Artist.Query().
		Where(artist.IDEQ(id)).
		WithAlbums(withTrackCredits).
		WithCoAlbums(withTrackCredits).
		Only(ctx)
}

// SetAlbumEdition stores the release a person chose; empty goes back to the
// canonical one.
func (db *DB) SetAlbumEdition(
	ctx context.Context,
	id uint32,
	releaseMBID string,
) error {
	return db.client.Album.UpdateOneID(id).SetEditionMbid(releaseMBID).Exec(ctx)
}

func (db *DB) ListArtistAlbumTitles(
	ctx context.Context,
	artistID uint32,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(AlbumOfArtist(artistID)).
		Order(ent.Asc(album.FieldReleaseDate), ent.Asc(album.FieldID)).
		All(ctx)
}

func (db *DB) FindAlbumByID(ctx context.Context, id uint32) (*ent.Album, error) {
	q := db.client.Album.Query().Where(album.IDEQ(id))
	withAlbumTree(q)
	return q.Only(ctx)
}

func (db *DB) FindTrackByID(ctx context.Context, id uint32) (*ent.Track, error) {
	return db.client.Track.Query().
		Where(track.IDEQ(id)).
		WithMediaFiles().
		WithAlbum(func(q *ent.AlbumQuery) { q.WithArtist() }).
		Only(ctx)
}

func (db *DB) FindArtistByMBID(
	ctx context.Context,
	mbid string,
) (*ent.Artist, error) {
	row, err := db.client.Artist.Query().Where(artist.MbidEQ(mbid)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

// ArtistIDsByMBID maps each of the mbids that is a library artist to its id.
func (db *DB) ArtistIDsByMBID(
	ctx context.Context,
	mbids []string,
) (map[string]uint32, error) {
	out := make(map[string]uint32, len(mbids))
	if len(mbids) == 0 {
		return out, nil
	}
	rows, err := db.client.Artist.Query().
		Where(artist.MbidIn(mbids...)).
		Select(artist.FieldID, artist.FieldMbid).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("artist ids by mbid: %w", err)
	}
	for _, r := range rows {
		out[r.Mbid] = r.ID
	}
	return out, nil
}

func (db *DB) AlbumIDsByMBID(
	ctx context.Context,
	mbids []string,
) (map[string]uint32, error) {
	out := make(map[string]uint32, len(mbids))
	if len(mbids) == 0 {
		return out, nil
	}
	rows, err := db.client.Album.Query().
		Where(album.MbidIn(mbids...)).
		Select(album.FieldID, album.FieldMbid).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("album ids by mbid: %w", err)
	}
	for _, r := range rows {
		out[r.Mbid] = r.ID
	}
	return out, nil
}

// ListArtistsParams filters, sorts and pages the artist list. Status is
// "wanted", "downloading", "available" or ""; Monitored is "monitored",
// "unmonitored" or ""; Genre is an artist's genre or ""; Sort is "recent" or
// "name", or "" for recent behind a Query's match rank (byArtistMatch).
type ListArtistsParams struct {
	Status    string
	Monitored string
	Genre     string
	Query     string
	Sort      string
	Order     string
	Offset    uint32
	Limit     uint16
	// Now anchors the upcoming split, so the filter and the counts agree.
	Now time.Time
	// NoTotal skips counting the matches, for a caller that shows only the
	// page: the count is a second pass over every match.
	NoTotal bool
}

// ArtistCounts is the faceted tally behind the artist list's toolbar: each
// facet is counted with the other facet's filter applied and its own left
// out, each with its own "all" row, and the query narrows every one.
type ArtistCounts struct {
	Total          uint32
	StatusTotal    uint32
	Wanted         uint32
	Downloading    uint32
	Available      uint32
	MonitoredTotal uint32
	Monitored      uint32
	Unmonitored    uint32
	Albums         uint32
	// Letters tallies the artists under every filter by the letter the name
	// sort files them under.
	Letters map[string]uint32
	// Genres tallies them by genre with the other filters applied, most first.
	Genres []GenreCount
}

// GenreCount is one row of the artist list's genre facet.
type GenreCount struct {
	Name  string `sql:"name"`
	Count uint32 `sql:"n"`
}

// releasedAlbum is an album that is not upcoming: undated, or dated today or
// earlier. An undated album is never upcoming.
func releasedAlbum(now time.Time) predicate.Album {
	return album.Or(album.ReleaseDateIsNil(), album.ReleaseDateLTE(now))
}

// wantedAlbum is a monitored album the library is missing and that is out.
func wantedAlbum(now time.Time) predicate.Album {
	return album.And(
		album.Monitored(true),
		album.StatusEQ(album.StatusWanted),
		releasedAlbum(now),
	)
}

func downloadingAlbum() predicate.Album {
	return album.And(
		album.Monitored(true),
		album.StatusIn(album.StatusDownloading, album.StatusPaused),
	)
}

// artistHas is the status facet: what an artist has, not its one headline
// status. An artist with one album wanted and another downloading is under both
// wanted and downloading, and available only with neither. The artist's own
// status field stays the rollup (music.artistStatusAt).
func artistHas(status string, now time.Time) predicate.Artist {
	downloading := artistHasAlbum(downloadingAlbum())
	wanted := artistHasAlbum(album.And(
		album.Monitored(true),
		album.StatusIn(album.StatusWanted, album.StatusFailed),
		releasedAlbum(now),
	))
	switch status {
	case "downloading":
		return downloading
	case "wanted":
		return wanted
	case "available":
		return artist.And(artist.Not(downloading), artist.Not(wanted))
	}
	return nil
}

func artistFilters(p ListArtistsParams, skip facet) []predicate.Artist {
	var out []predicate.Artist
	if p.Status != "" && skip != facetStatus {
		if pr := artistHas(p.Status, p.Now); pr != nil {
			out = append(out, pr)
		}
	}
	if p.Genre != "" && skip != facetGenre {
		out = append(out, artist.GenreEQ(p.Genre))
	}
	switch {
	case skip == facetMonitored:
	case p.Monitored == "monitored":
		out = append(out, artist.MonitorNEQ(artist.MonitorNone))
	case p.Monitored == "unmonitored":
		out = append(out, artist.MonitorEQ(artist.MonitorNone))
	}
	if p.Query != "" {
		out = append(out, artist.Or(
			func(s *entsql.Selector) {
				s.Where(entsql.Or(
					foldContains(s, artist.FieldName, p.Query),
					foldContains(s, artist.FieldSortName, p.Query),
					foldContains(s, artist.FieldGenre, p.Query),
					foldAliasContains(s, p.Query),
				))
			},
			artistHasAlbum(func(s *entsql.Selector) {
				s.Where(entsql.Or(
					foldContains(s, album.FieldTitle, p.Query),
					foldAliasContains(s, p.Query),
				))
			}),
		))
	}
	return out
}

// ListArtists returns one page of the filtered, sorted list with each artist's
// albums loaded as tiles (selectAlbumTile's columns, no tracks, no credits),
// a shared album with its artists, and how many artists the filters match
// unless p.NoTotal.
func (db *DB) ListArtists(
	ctx context.Context,
	p ListArtistsParams,
) ([]*ent.Artist, uint32, error) {
	desc := p.Order == "desc"
	var order []artist.OrderOption
	if p.Sort == "" && p.Query != "" {
		order = append(order, byArtistMatch(p.Query))
	}
	switch p.Sort {
	case "name":
		order = append(order, orderArtistName(desc))
	default:
		if p.Order == "asc" {
			order = append(order, artist.ByCreateTime())
		} else {
			order = append(order, artist.ByCreateTime(entsql.OrderDesc()))
		}
	}
	order = append(order, artist.ByID())
	base := db.client.Artist.Query().Where(artistFilters(p, facetAll)...)
	var total int
	if !p.NoTotal {
		var err error
		if total, err = base.Clone().Count(ctx); err != nil {
			return nil, 0, fmt.Errorf("count artists: %w", err)
		}
	}
	rows, err := base.
		Order(order...).
		Offset(int(p.Offset)).
		Limit(int(p.Limit)).
		WithAlbums(selectAlbumTile).
		WithCoAlbums(selectAlbumTile).
		All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list artists: %w", err)
	}
	if err := db.loadSharedAlbumArtists(ctx, rows); err != nil {
		return nil, 0, err
	}
	return rows, numeric.SaturateU32(total), nil
}

// selectAlbumTile reads the columns an album tile shows. The genres, aliases
// and tag overrides are JSON a page of long discographies would decode
// thousands of times for nothing.
func selectAlbumTile(q *ent.AlbumQuery) {
	q.Select(
		album.FieldID,
		album.FieldMbid,
		album.FieldTitle,
		album.FieldType,
		album.FieldReleaseDate,
		album.FieldMonitored,
		album.FieldStatus,
		album.FieldFailureReason,
		album.FieldMetadataFetchedAt,
	)
}

// loadSharedAlbumArtists sets the owner and the co-artists of the rows' albums
// that several library artists share, and leaves both unset on every other
// album, whose only artist is the row it is listed under.
func (db *DB) loadSharedAlbumArtists(ctx context.Context, rows []*ent.Artist) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]uint32, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	nameOnly := func(q *ent.ArtistQuery) {
		q.Select(artist.FieldID, artist.FieldMbid, artist.FieldName)
	}
	shared, err := db.client.Album.Query().
		Where(albumOfArtists(ids), sharedAlbum()).
		Select(album.FieldID).
		WithArtist(nameOnly).
		WithCoArtists(func(q *ent.ArtistQuery) {
			nameOnly(q)
			q.Order(ent.Asc(artist.FieldID))
		}).
		All(ctx)
	if err != nil {
		return fmt.Errorf("shared album artists: %w", err)
	}
	byID := make(map[uint32]*ent.Album, len(shared))
	for _, a := range shared {
		byID[a.ID] = a
	}
	for _, r := range rows {
		for _, a := range ArtistAlbums(r) {
			if s := byID[a.ID]; s != nil {
				a.Edges.Artist, a.Edges.CoArtists = s.Edges.Artist, s.Edges.CoArtists
			}
		}
	}
	return nil
}

// sharedAlbum matches the albums with a co-artist, read from the join table
// once: its key starts with the artist, so a lookup by album has no index.
func sharedAlbum() predicate.Album {
	return func(s *entsql.Selector) {
		b := entsql.Dialect(s.Dialect())
		co := b.Table(album.CoArtistsTable)
		s.Where(entsql.In(
			s.C(album.FieldID),
			b.Select(co.C(album.CoArtistsPrimaryKey[1])).From(co),
		))
	}
}

// byArtistMatch ranks a search hit by its name: equal to the query, then
// starting with it, then holding it (or its sort name, genre or an alias
// does), then an artist found only through an album title. A palette asking for five artists
// otherwise fills them with the newest ones whose album title holds the query
// ("Shadow Moses" for "ado") and leaves out the artist named Ado.
func byArtistMatch(query string) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		f := foldText(query)
		name := "fold(" + s.C(artist.FieldName) + ")"
		s.OrderExpr(entsql.ExprP(
			"CASE WHEN "+name+" = ? THEN 0 WHEN "+name+" LIKE ? THEN 1 WHEN "+
				name+" LIKE ? OR fold("+s.C(artist.FieldSortName)+") LIKE ? OR fold("+
				s.C(
					artist.FieldGenre,
				)+") LIKE ? OR EXISTS (SELECT 1 FROM json_each("+
				s.C(aliasesColumn)+") WHERE fold(value) LIKE ?) THEN 2 ELSE 3 END",
			f,
			f+"%",
			"%"+f+"%",
			"%"+f+"%",
			"%"+f+"%",
			"%"+f+"%",
		))
	}
}

// orderArtistName sorts by letter first, so "#" comes before A and each letter
// is one unbroken run: the SPA's letter sections and the page offsets it adds up
// from ArtistCounts.Letters both depend on it.
func orderArtistName(desc bool) func(*entsql.Selector) {
	return func(s *entsql.Selector) {
		dir := ""
		if desc {
			dir = " DESC"
		}
		name := s.C(artist.FieldName)
		s.OrderExpr(
			entsql.Expr(
				"sort_letter(" + name + ")" + dir + ", fold(" + name + ")" + dir,
			),
		)
	}
}

func (db *DB) artistLetters(
	ctx context.Context,
	p ListArtistsParams,
) (map[string]uint32, error) {
	var rows []struct {
		Letter string `sql:"letter"`
		N      uint32 `sql:"n"`
	}
	err := db.client.Artist.Query().
		Where(artistFilters(p, facetAll)...).
		Modify(func(s *entsql.Selector) {
			letter := "sort_letter(" + s.C(artist.FieldName) + ")"
			s.Select(entsql.As(letter, "letter"), entsql.As("COUNT(*)", "n")).
				GroupBy(letter)
		}).
		Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("count artist letters: %w", err)
	}
	out := make(map[string]uint32, len(rows))
	for _, r := range rows {
		out[r.Letter] = r.N
	}
	return out, nil
}

func (db *DB) artistGenres(
	ctx context.Context,
	p ListArtistsParams,
) ([]GenreCount, error) {
	out := []GenreCount{}
	err := db.client.Artist.Query().
		Where(append(artistFilters(p, facetGenre), artist.GenreNEQ(""))...).
		Modify(func(s *entsql.Selector) {
			genre := s.C(artist.FieldGenre)
			s.Select(entsql.As(genre, "name"), entsql.As("COUNT(*)", "n")).
				GroupBy(genre).
				OrderExpr(entsql.Expr("n DESC, fold(" + genre + ")"))
		}).
		Scan(ctx, &out)
	if err != nil {
		return nil, fmt.Errorf("count artist genres: %w", err)
	}
	return out, nil
}

// ArtistCoverAlbums lists the artist's released albums, newest first, for the
// photo fallback: an artist without one shows the cover of its newest release.
func (db *DB) ArtistCoverAlbums(
	ctx context.Context,
	artistID uint32,
) ([]uint32, error) {
	ids, err := db.client.Album.Query().
		Where(AlbumOfArtist(artistID), releasedAlbum(time.Now())).
		Order(album.ByReleaseDate(entsql.OrderDesc(), entsql.OrderNullsLast()), album.ByID(entsql.OrderDesc())).
		IDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list artist cover albums: %w", err)
	}
	return ids, nil
}

func (db *DB) ArtistCounts(
	ctx context.Context,
	p ListArtistsParams,
) (ArtistCounts, error) {
	count := func(skip facet, extra ...predicate.Artist) (uint32, error) {
		n, err := db.client.Artist.Query().
			Where(append(artistFilters(p, skip), extra...)...).
			Count(ctx)
		return numeric.SaturateU32(n), err
	}
	var (
		c   ArtistCounts
		err error
	)
	steps := []struct {
		dst   *uint32
		skip  facet
		extra []predicate.Artist
	}{
		{&c.StatusTotal, facetStatus, nil},
		{&c.Wanted, facetStatus, []predicate.Artist{artistHas("wanted", p.Now)}},
		{
			&c.Downloading, facetStatus,
			[]predicate.Artist{artistHas("downloading", p.Now)},
		},
		{
			&c.Available, facetStatus,
			[]predicate.Artist{artistHas("available", p.Now)},
		},
		{&c.MonitoredTotal, facetMonitored, nil},
		{
			&c.Monitored, facetMonitored,
			[]predicate.Artist{artist.MonitorNEQ(artist.MonitorNone)},
		},
		{
			&c.Unmonitored, facetMonitored,
			[]predicate.Artist{artist.MonitorEQ(artist.MonitorNone)},
		},
	}
	for _, s := range steps {
		if *s.dst, err = count(s.skip, s.extra...); err != nil {
			return ArtistCounts{}, fmt.Errorf("count artists: %w", err)
		}
	}
	total, err := db.client.Artist.Query().Count(ctx)
	if err != nil {
		return ArtistCounts{}, fmt.Errorf("count artists: %w", err)
	}
	albums, err := db.client.Album.Query().Count(ctx)
	if err != nil {
		return ArtistCounts{}, fmt.Errorf("count albums: %w", err)
	}
	c.Total, c.Albums = numeric.SaturateU32(total), numeric.SaturateU32(albums)
	if c.Letters, err = db.artistLetters(ctx, p); err != nil {
		return ArtistCounts{}, err
	}
	if c.Genres, err = db.artistGenres(ctx, p); err != nil {
		return ArtistCounts{}, err
	}
	return c, nil
}

// AlbumRollup is what an album tile reports about its tracks without loading
// them.
type AlbumRollup struct {
	TrackCount    uint32
	TracksHave    uint32
	TracksMissing uint32
	Size          int64
	Duration      uint32
}

// AlbumRollups tallies tracks, tracks holding a file, monitored tracks without
// one, file bytes and runtime per album listed under the given artists, in one
// query however many albums they have: a track's files are summed first, so a
// track holding two of them is still one track.
func (db *DB) AlbumRollups(
	ctx context.Context,
	artistIDs []uint32,
) (map[uint32]AlbumRollup, error) {
	out := map[uint32]AlbumRollup{}
	if len(artistIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		AlbumID  uint32 `sql:"album_id"`
		Tracks   uint32 `sql:"tracks"`
		Have     uint32 `sql:"have"`
		Missing  uint32 `sql:"missing"`
		Size     int64  `sql:"size"`
		Duration int64  `sql:"duration"`
	}
	err := db.client.Track.Query().
		Modify(func(s *entsql.Selector) {
			b := entsql.Dialect(s.Dialect())
			t := b.Table(track.Table).As("rollup_track")
			f := b.Table(mediafile.Table).As("rollup_file")
			// size is NULL for a track without a file, which is what the
			// outer counts test.
			tracks := b.Select(
				entsql.As(t.C(track.AlbumColumn), "album_id"),
				t.C(track.FieldMonitored),
				t.C(track.FieldDuration),
				entsql.As("SUM("+f.C(mediafile.FieldSize)+")", "size"),
			).
				From(t).
				LeftJoin(f).
				On(t.C(track.FieldID), f.C(mediafile.TrackColumn)).
				Where(entsql.In(
					t.C(track.AlbumColumn),
					albumIDsOfArtists(s.Dialect(), artistIDs),
				)).
				GroupBy(t.C(track.AlbumColumn), t.C(track.FieldID)).
				As("rollup")
			size, monitored := tracks.C("size"), tracks.C(track.FieldMonitored)
			s.Select(
				tracks.C("album_id"),
				entsql.As("COUNT(*)", "tracks"),
				entsql.As("COUNT("+size+")", "have"),
				entsql.As("SUM("+monitored+" AND "+size+" IS NULL)", "missing"),
				entsql.As("COALESCE(SUM("+size+"), 0)", "size"),
				entsql.As("SUM("+tracks.C(track.FieldDuration)+")", "duration"),
			).
				From(tracks).
				GroupBy(tracks.C("album_id"))
		}).
		Scan(ctx, &rows)
	if err != nil {
		return nil, fmt.Errorf("album rollups: %w", err)
	}
	for _, r := range rows {
		out[r.AlbumID] = AlbumRollup{
			TrackCount:    r.Tracks,
			TracksHave:    r.Have,
			TracksMissing: r.Missing,
			Size:          r.Size,
			Duration:      numeric.SaturateU32(int(r.Duration)),
		}
	}
	return out, nil
}

// albumHydrating matches an album still being filled in: tracks not written
// yet, or written but the credits missing and not too long ago and the
// release small enough for the credits sweep to retry.
func albumHydrating(now time.Time) predicate.Album {
	return album.Or(
		album.MetadataFetchedAtIsNil(),
		album.And(
			album.CreditsFetchedAtIsNil(),
			album.MetadataFetchedAtGT(now.Add(-hydratingCreditsWindow)),
			album.HasTracks(),
			smallRelease(),
		),
	)
}

func smallRelease() predicate.Album {
	return func(s *entsql.Selector) {
		s.Where(entsql.ExprP(
			"(SELECT COUNT(*) FROM "+track.Table+
				" WHERE "+track.Table+"."+track.AlbumColumn+" = "+s.C(album.FieldID)+
				") <= ?",
			MaxCreditsTracks,
		))
	}
}

// HydratingArtists reports, for each of the artists, whether any album listed
// under it, owned or co-credited, is still being filled in. It drives the
// SPA's polling.
func (db *DB) HydratingArtists(
	ctx context.Context,
	artistIDs []uint32,
	now time.Time,
) (map[uint32]bool, error) {
	out := map[uint32]bool{}
	if len(artistIDs) == 0 {
		return out, nil
	}
	ids, err := db.client.Artist.Query().
		Where(
			artist.IDIn(artistIDs...),
			artistHasAlbum(albumHydrating(now)),
		).
		IDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("hydrating artists: %w", err)
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// RefreshArtist rewrites the artist's provider-sourced fields and members and
// reconciles its release groups: stored albums update title, type and date
// only, new ones are created, and those no longer listed are pruned
// (pruneUnlistedAlbums). It returns the ids of the deleted albums.
func (db *DB) RefreshArtist(
	ctx context.Context,
	id uint32,
	p RefreshArtistParams,
) ([]uint32, error) {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	c := tx.Client()
	u := c.Artist.UpdateOneID(id).
		SetName(p.Name).
		SetSortName(p.SortName).
		SetAliases(append([]string{}, p.Aliases...)).
		SetOrigin(p.Origin).
		SetSince(p.Since).
		SetGenre(p.Genre).
		SetWikidataID(p.WikidataID).
		SetLastRefreshedAt(p.RefreshedAt)
	if p.DeezerID != 0 {
		u = u.SetDeezerID(p.DeezerID)
	}
	if p.Type != "" {
		u = u.SetType(artist.Type(p.Type))
	} else {
		u = u.ClearType()
	}
	if err := u.Exec(ctx); err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := replaceMembers(ctx, c, id, p.Members); err != nil {
		tx.Rollback()
		return nil, err
	}
	existing, err := c.Album.Query().
		Where(album.HasArtistWith(artist.IDEQ(id))).
		All(ctx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	byMBID := make(map[string]*ent.Album, len(existing))
	for _, a := range existing {
		byMBID[a.Mbid] = a
	}
	shared, links, err := linkSharedAlbums(ctx, c, id, p.Albums)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	for _, a := range p.Albums {
		if shared[a.MBID] {
			continue
		}
		if cur := byMBID[a.MBID]; cur != nil {
			u := c.Album.UpdateOne(cur).
				SetTitle(a.Title).
				SetNillableReleaseDate(a.ReleaseDate)
			if a.OriginalDate != "" {
				u = u.SetOriginalDate(a.OriginalDate)
			}
			if a.Type != "" {
				u = u.SetType(album.Type(a.Type))
			}
			if err := u.Exec(ctx); err != nil {
				tx.Rollback()
				return nil, err
			}
			continue
		}
		if err := createAlbum(ctx, c, id, a); err != nil {
			tx.Rollback()
			return nil, err
		}
	}
	removed, err := pruneUnlistedAlbums(ctx, c, id, p.Albums)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	logSharedLinks(ctx, id, links)
	return removed, nil
}

// albumInUse matches an album something was done with: files, download
// history, an acquisition event, a co-artist or a monitor flag set by hand.
func albumInUse() predicate.Album {
	return album.Or(
		album.HasTracksWith(track.HasMediaFiles()),
		album.HasDownloadRecords(),
		album.HasPackRecords(),
		album.HasEventsWith(mediaevent.TypeIn(
			mediaevent.TypeGrabbed,
			mediaevent.TypeDownloadCompleted,
			mediaevent.TypeDownloadFailed,
			mediaevent.TypeDownloadCancelled,
			mediaevent.TypeGrabWidened,
			mediaevent.TypeDownloadReplaced,
			mediaevent.TypeImported,
			mediaevent.TypeImportFailed,
			mediaevent.TypeImportHeldForReview,
			mediaevent.TypeFileRenamed,
			mediaevent.TypeFileRemoved,
			mediaevent.TypeRequestApproved,
		)),
		album.HasCoArtists(),
		album.MonitorPinned(true),
	)
}

// pruneUnlistedAlbums handles the albums the artist owns that its discography
// no longer lists — a release group MusicBrainz merged away, or one the
// discography fetch leaves out, like a bootleg-only one. An album nothing
// was ever done with is deleted. One holding files, download history, an
// acquisition event, a co-artist or a monitor flag set by hand is kept, and
// unmonitored unless its flag was set by hand or it has a co-artist. The
// events written for every album (added, searched by the missing-album job,
// metadata or monitoring changes) are not use: counting them would keep
// nearly every bootleg album a scheduled search has tried.
// An empty listing prunes nothing: it says nothing about the stored albums.
// It returns the deleted albums' ids.
func pruneUnlistedAlbums(
	ctx context.Context,
	c *ent.Client,
	artistID uint32,
	listed []AlbumSeed,
) ([]uint32, error) {
	if len(listed) == 0 {
		return nil, nil
	}
	mbids := make([]string, 0, len(listed))
	for _, a := range listed {
		mbids = append(mbids, a.MBID)
	}
	unlisted := album.And(
		album.HasArtistWith(artist.IDEQ(artistID)),
		album.MbidNotIn(mbids...),
	)
	ids, err := c.Album.Query().Where(unlisted, album.Not(albumInUse())).IDs(ctx)
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		if _, err := c.Album.Delete().
			Where(album.IDIn(ids...)).
			Exec(ctx); err != nil {
			return nil, err
		}
	}
	err = c.Album.Update().
		Where(
			unlisted,
			album.Monitored(true),
			album.MonitorPinned(false),
			album.Not(album.HasCoArtists()),
		).
		SetMonitored(false).
		Exec(ctx)
	return ids, err
}

// SetArtistDetails writes the overview fields that are non-empty and stamps
// details_fetched_at.
func (db *DB) SetArtistDetails(
	ctx context.Context,
	id uint32,
	p ArtistDetailsParams,
	at time.Time,
) error {
	u := db.client.Artist.UpdateOneID(id).SetDetailsFetchedAt(at)
	if p.Overview != "" {
		u = u.SetOverview(p.Overview).SetOverviewSource(p.OverviewSource)
	}
	if p.OverviewFR != "" {
		u = u.SetOverviewFr(p.OverviewFR).SetOverviewSourceFr(p.OverviewSourceFR)
	}
	if p.DeezerID != 0 {
		u = u.SetDeezerID(p.DeezerID)
	}
	return u.Exec(ctx)
}

// SetArtistMonitor stores the policy and applies it to the artist's existing
// albums in one transaction (applyMonitorPolicy), clearing every album's
// monitor_pinned: choosing a policy is starting over, so any policy but manual
// also monitors every track again and settles the status of the albums that
// had one cut. It returns how many albums it monitored and unmonitored.
func (db *DB) SetArtistMonitor(
	ctx context.Context,
	id uint32,
	monitor artist.Monitor,
	types []string,
	now time.Time,
) (int, int, error) {
	return db.setArtistMonitor(ctx, id, monitor, types, now, false)
}

// MonitorArtistAll stores the policy all and applies it to the artist's
// albums whose flag was not set by hand; those keep their flag and their
// monitor_pinned. It is how an artist request reaches an artist the library
// already holds, where an album asked for earlier must not be dropped.
func (db *DB) MonitorArtistAll(
	ctx context.Context,
	id uint32,
	types []string,
	now time.Time,
) (int, int, error) {
	return db.setArtistMonitor(ctx, id, artist.MonitorAll, types, now, true)
}

func (db *DB) setArtistMonitor(
	ctx context.Context,
	id uint32,
	monitor artist.Monitor,
	types []string,
	now time.Time,
	keepPinned bool,
) (int, int, error) {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Artist.UpdateOneID(id).SetMonitor(monitor).Exec(ctx); err != nil {
		tx.Rollback()
		return 0, 0, err
	}
	owned := album.HasArtistWith(artist.IDEQ(id))
	if keepPinned {
		owned = album.And(owned, album.MonitorPinned(false))
	} else if err := tx.Album.Update().
		Where(owned, album.MonitorPinned(true)).
		SetMonitorPinned(false).Exec(ctx); err != nil {
		tx.Rollback()
		return 0, 0, err
	}
	if monitor != artist.MonitorManual {
		cut, err := tx.Album.Query().
			Where(owned, album.HasTracksWith(track.Monitored(false))).
			IDs(ctx)
		if err != nil {
			tx.Rollback()
			return 0, 0, err
		}
		if err := monitorAllTracks(ctx, tx.Client(), owned); err != nil {
			tx.Rollback()
			return 0, 0, err
		}
		for _, albumID := range cut {
			if err := settleAlbumStatus(ctx, tx.Client(), albumID); err != nil {
				tx.Rollback()
				return 0, 0, err
			}
		}
	}
	on, off, err := applyMonitorPolicy(
		ctx,
		tx.Client(),
		owned,
		monitor,
		types,
		now,
	)
	if err != nil {
		tx.Rollback()
		return 0, 0, err
	}
	return on, off, tx.Commit()
}

// ReapplyMonitorPolicies applies every artist's own all or future policy to
// its albums again, in one transaction — the catch-up after
// library.music_monitored_types changes, which on its own only reaches
// albums a policy is applied to later. Manual and none artists are left
// alone, and so is every album whose flag was set by hand (monitor_pinned).
// It returns how many albums it monitored and unmonitored.
func (db *DB) ReapplyMonitorPolicies(
	ctx context.Context,
	types []string,
	now time.Time,
) (int, int, error) {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return 0, 0, err
	}
	var on, off int
	for _, policy := range []artist.Monitor{artist.MonitorAll, artist.MonitorFuture} {
		owned := album.And(
			album.HasArtistWith(artist.MonitorEQ(policy)),
			album.MonitorPinned(false),
		)
		n, f, err := applyMonitorPolicy(ctx, tx.Client(), owned, policy, types, now)
		if err != nil {
			tx.Rollback()
			return 0, 0, err
		}
		on, off = on+n, off+f
	}
	return on, off, tx.Commit()
}

// applyMonitorPolicy sets the monitored flag of the owned albums from the
// policy: all monitors the albums of the listed types, future those of them
// that are undated or not yet released, none nothing, and manual leaves the
// flags alone. An album it monitors has every track monitored. It returns how
// many flags it turned on and off; an album already in the wanted state is not
// counted.
func applyMonitorPolicy(
	ctx context.Context,
	c *ent.Client,
	owned predicate.Album,
	policy artist.Monitor,
	types []string,
	now time.Time,
) (int, int, error) {
	var want predicate.Album
	switch policy {
	case artist.MonitorManual:
		return 0, 0, nil
	case artist.MonitorNone:
		n, err := c.Album.Update().
			Where(owned, album.Monitored(true)).
			SetMonitored(false).Save(ctx)
		return 0, n, err
	case artist.MonitorAll:
		want = albumTypeIn(types)
	case artist.MonitorFuture:
		want = album.And(
			albumTypeIn(types),
			album.Or(album.ReleaseDateIsNil(), album.ReleaseDateGT(now)),
		)
	default:
		return 0, 0, fmt.Errorf("unknown monitor policy %q", policy)
	}
	turnedOn := album.And(owned, want, album.Monitored(false))
	if err := monitorAllTracks(ctx, c, turnedOn); err != nil {
		return 0, 0, err
	}
	on, err := c.Album.Update().
		Where(turnedOn).
		SetMonitored(true).Save(ctx)
	if err != nil {
		return 0, 0, err
	}
	off, err := c.Album.Update().
		Where(owned, album.Not(want), album.Monitored(true)).
		SetMonitored(false).Save(ctx)
	return on, off, err
}

// albumTypeIn matches the albums of the listed release types; an empty list
// matches none.
func albumTypeIn(types []string) predicate.Album {
	if len(types) == 0 {
		return album.IDLT(0)
	}
	ts := make([]album.Type, len(types))
	for i, t := range types {
		ts[i] = album.Type(t)
	}
	return album.TypeIn(ts...)
}

func (db *DB) SetArtistQualityProfile(
	ctx context.Context,
	id uint32,
	profile string,
) error {
	return db.client.Artist.UpdateOneID(id).SetQualityProfile(profile).Exec(ctx)
}

// SetAlbumMonitored sets the flag by hand and pins it. Monitoring the album
// monitors every one of its tracks and settles its status in the same
// transaction.
func (db *DB) SetAlbumMonitored(
	ctx context.Context,
	id uint32,
	monitored bool,
) error {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return err
	}
	if err := tx.Album.UpdateOneID(id).
		SetMonitored(monitored).
		SetMonitorPinned(true).
		Exec(ctx); err != nil {
		tx.Rollback()
		return err
	}
	if monitored {
		if err := monitorAllTracks(ctx, tx.Client(), album.ID(id)); err != nil {
			tx.Rollback()
			return err
		}
		if err := settleAlbumStatus(ctx, tx.Client(), id); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// SetTrackMonitored monitors or cuts one track and settles its album's status
// in one transaction, pinning the album's flag like SetAlbumMonitored.
// Monitoring a track of an unmonitored album monitors the album with that
// track alone (tracks_picked); cutting a track of an unmonitored album changes
// nothing.
func (db *DB) SetTrackMonitored(
	ctx context.Context,
	id uint32,
	monitored bool,
) error {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return err
	}
	if err := setTrackMonitored(ctx, tx.Client(), id, monitored); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func setTrackMonitored(
	ctx context.Context,
	c *ent.Client,
	id uint32,
	monitored bool,
) error {
	tr, err := c.Track.Query().Where(track.ID(id)).WithAlbum().Only(ctx)
	if err != nil {
		return err
	}
	al := tr.Edges.Album
	if !monitored && !al.Monitored {
		return nil
	}
	siblings := track.And(track.HasAlbumWith(album.ID(al.ID)), track.IDNEQ(id))
	u := c.Album.UpdateOneID(al.ID).SetMonitorPinned(true)
	switch {
	case !monitored:
		others, err := c.Track.Query().
			Where(siblings, track.Monitored(true)).
			Exist(ctx)
		if err != nil {
			return fmt.Errorf(
				"look for a monitored track of album %d: %w",
				al.ID,
				err,
			)
		}
		// The last monitored track keeps its flag and the album goes
		// unmonitored instead: an album whose tracks were all cut would read
		// as complete.
		if !others {
			u.SetMonitored(false)
			break
		}
		if err := c.Track.UpdateOneID(id).SetMonitored(false).Exec(ctx); err != nil {
			return fmt.Errorf("unmonitor track %d: %w", id, err)
		}
	case !al.Monitored:
		if err := c.Track.Update().
			Where(siblings).
			SetMonitored(false).
			Exec(ctx); err != nil {
			return fmt.Errorf("unmonitor the tracks of album %d: %w", al.ID, err)
		}
		if err := c.Track.UpdateOneID(id).SetMonitored(true).Exec(ctx); err != nil {
			return fmt.Errorf("monitor track %d: %w", id, err)
		}
		u.SetMonitored(true).SetTracksPicked(true)
	default:
		if err := c.Track.UpdateOneID(id).SetMonitored(true).Exec(ctx); err != nil {
			return fmt.Errorf("monitor track %d: %w", id, err)
		}
	}
	if err := u.Exec(ctx); err != nil {
		return fmt.Errorf("update album %d: %w", al.ID, err)
	}
	return settleAlbumStatus(ctx, c, al.ID)
}

// monitorAllTracks monitors every track of the albums and clears their
// tracks_picked.
func monitorAllTracks(
	ctx context.Context,
	c *ent.Client,
	albums predicate.Album,
) error {
	if err := c.Track.Update().
		Where(track.HasAlbumWith(albums), track.Monitored(false)).
		SetMonitored(true).
		Exec(ctx); err != nil {
		return fmt.Errorf("monitor every track: %w", err)
	}
	if err := c.Album.Update().
		Where(albums, album.TracksPicked(true)).
		SetTracksPicked(false).
		Exec(ctx); err != nil {
		return fmt.Errorf("clear tracks_picked: %w", err)
	}
	return nil
}

// SetAlbumStatus moves the album to `to` only while it is in one of the from
// statuses, and reports whether it did, so a concurrent change is never
// overwritten. It clears failure_reason: only the import-failure writers park
// an album at failed, and they set the reason themselves.
func (db *DB) SetAlbumStatus(
	ctx context.Context,
	id uint32,
	from []album.Status,
	to album.Status,
) (bool, error) {
	n, err := db.client.Album.Update().
		Where(album.IDEQ(id), album.StatusIn(from...)).
		SetStatus(to).
		ClearFailureReason().
		Save(ctx)
	return n > 0, err
}

// DeleteArtist deletes the artist and, in the same transaction, first gives
// every album it owns that another artist is co-credited on to its lowest-id
// co-artist: an album that is still another artist's is not deleted with this
// one, and its files stay where they are. It returns the moved albums' ids.
// The download records of what is deleted stay, settled in the same
// transaction (SettleOwnerlessRecords). stat is DeleteMovie's.
func (db *DB) DeleteArtist(
	ctx context.Context,
	id uint32,
	stat FileStat,
) ([]uint32, error) {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Album.Query().
		Where(album.HasArtistWith(artist.IDEQ(id)), album.HasCoArtists()).
		WithCoArtists(func(q *ent.ArtistQuery) {
			q.Select(artist.FieldID).Order(ent.Asc(artist.FieldID))
		}).
		All(ctx)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	moved := make([]uint32, 0, len(rows))
	for _, a := range rows {
		heir := a.Edges.CoArtists[0].ID
		if err := tx.Album.UpdateOne(a).
			SetArtistID(heir).
			RemoveCoArtistIDs(heir).
			Exec(ctx); err != nil {
			tx.Rollback()
			return nil, err
		}
		moved = append(moved, a.ID)
	}
	// After the hand-over, so a shared album's files are not among them.
	if err := oweTitle(ctx, tx.Client(), TitleArtist, id, stat); err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Artist.DeleteOneID(id).Exec(ctx); err != nil {
		tx.Rollback()
		return nil, err
	}
	if _, err := settleOwnerlessRecords(ctx, tx.Client()); err != nil {
		tx.Rollback()
		return nil, err
	}
	return moved, tx.Commit()
}

// DeleteAlbum deletes one album with its tracks and their file rows, and
// dismisses its download records still in flight, in one transaction. stat is
// DeleteMovie's.
func (db *DB) DeleteAlbum(ctx context.Context, id uint32, stat FileStat) error {
	return db.deleteTitle(ctx, TitleAlbum, id, stat, func(c *ent.Client) error {
		return c.Album.DeleteOneID(id).Exec(ctx)
	})
}

// SetAlbumHydration stores one album's release call in a transaction: the
// album-level facts, its tracks (updated in place by disc and position, so a
// track already holding a file keeps it, and one the release no longer
// lists is deleted unless it holds a file), the featuring credits of every
// track and, when CreditsComplete, the album's credits and performers, the
// tracks' writers and the studio. It stamps metadata_fetched_at, and
// credits_fetched_at when the credits landed. A track it creates is monitored
// unless the album was picked by a track (tracks_picked); an album left with no
// monitored track goes unmonitored with every track monitored. It touches
// status only to settle the album against its new track list (see
// settleAlbumStatus).
func (db *DB) SetAlbumHydration(
	ctx context.Context,
	albumID uint32,
	p HydrationParams,
	at time.Time,
) error {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return err
	}
	c := tx.Client()
	u := c.Album.UpdateOneID(albumID).
		SetLabel(p.Label).
		SetCatalogNumber(p.CatalogNumber).
		SetCountry(p.Country).
		SetMedia(joinCSV(p.Media)).
		SetEditionDate(p.EditionDate).
		// Never NULL once hydrated, like the genres below.
		SetEditionFormats(joinCSV(p.EditionFormats)).
		SetEditionCountry(p.EditionCountry).
		SetEditionDisambiguation(p.EditionDisambiguation).
		// Never NULL once hydrated: NULL is the marker the backfill reads.
		SetGenres(append([]string{}, p.Genres...)).
		SetAliases(append([]string{}, p.Aliases...)).
		SetMetadataFetchedAt(at)
	if p.OriginalDate != "" {
		u = u.SetOriginalDate(p.OriginalDate)
	}
	if p.ReleaseMBID != "" {
		u = u.SetReleaseMbid(p.ReleaseMBID)
	}
	if p.Barcode != "" {
		u = u.SetBarcode(p.Barcode)
	}
	if p.CreditsComplete {
		u = u.SetStudio(p.Studio).SetCreditsFetchedAt(at).
			SetCreditsVersion(library.MusicCreditsVersion)
	}
	al, err := u.Save(ctx)
	if err != nil {
		tx.Rollback()
		return err
	}

	existing, err := c.Track.Query().
		Where(track.HasAlbumWith(album.IDEQ(albumID))).
		WithMediaFiles().
		All(ctx)
	if err != nil {
		tx.Rollback()
		return err
	}
	rows, unmatched := MatchStoredTracks(existing, p.Tracks)
	for i, t := range p.Tracks {
		var id uint32
		if cur := rows[i]; cur != nil {
			id = cur.ID
			if err := c.Track.UpdateOneID(id).
				SetMbid(t.MBID).
				SetReleaseTrackMbid(t.ReleaseTrackMBID).
				SetTitle(t.Title).
				SetAliases(append([]string{}, t.Aliases...)).
				SetDisc(t.Disc).
				SetPosition(t.Position).
				SetDuration(t.Duration).
				SetBonus(t.Bonus).
				SetArtistCredit(t.ArtistCredit).
				Exec(ctx); err != nil {
				tx.Rollback()
				return err
			}
		} else {
			row, err := c.Track.Create().
				SetMbid(t.MBID).
				SetReleaseTrackMbid(t.ReleaseTrackMBID).
				SetTitle(t.Title).
				SetAliases(append([]string{}, t.Aliases...)).
				SetDisc(t.Disc).
				SetPosition(t.Position).
				SetDuration(t.Duration).
				SetBonus(t.Bonus).
				SetArtistCredit(t.ArtistCredit).
				SetMonitored(!al.TracksPicked).
				SetAlbumID(albumID).
				Save(ctx)
			if err != nil {
				tx.Rollback()
				return err
			}
			id = row.ID
		}
		kinds := []musiccredit.Kind{
			musiccredit.KindArtist,
			musiccredit.KindFeaturing,
		}
		if p.CreditsComplete {
			kinds = append(
				kinds,
				musiccredit.KindWriter,
				musiccredit.KindCredit,
				musiccredit.KindPerformer,
			)
		}
		if _, err := c.MusicCredit.Delete().Where(
			entsql.FieldEQ(musiccredit.TrackColumn, id),
			musiccredit.KindIn(kinds...),
		).Exec(ctx); err != nil {
			tx.Rollback()
			return err
		}
		var creates []*ent.MusicCreditCreate
		for i, a := range t.Artists {
			creates = append(creates, c.MusicCredit.Create().
				SetKind(musiccredit.KindArtist).
				SetName(a.Name).SetMbid(a.MBID).
				SetOrdinal(numeric.SaturateU16(i)).SetTrackID(id))
		}
		for i, f := range t.Featuring {
			creates = append(creates, c.MusicCredit.Create().
				SetKind(musiccredit.KindFeaturing).
				SetName(f.Name).SetMbid(f.MBID).
				SetOrdinal(numeric.SaturateU16(i)).SetTrackID(id))
		}
		if p.CreditsComplete {
			for i, w := range t.Writers {
				creates = append(creates, c.MusicCredit.Create().
					SetKind(musiccredit.KindWriter).
					SetNillableRole(creditRole(w.Role)).
					SetName(w.Name).SetMbid(w.MBID).
					SetOrdinal(numeric.SaturateU16(i)).SetTrackID(id))
			}
			for i, cr := range t.Credits {
				creates = append(creates, c.MusicCredit.Create().
					SetKind(musiccredit.KindCredit).
					SetRole(musiccredit.Role(cr.Role)).
					SetName(cr.Name).SetMbid(cr.MBID).
					SetOrdinal(numeric.SaturateU16(i)).SetTrackID(id))
			}
			for i, pf := range t.Performers {
				creates = append(creates, c.MusicCredit.Create().
					SetKind(musiccredit.KindPerformer).
					SetName(pf.Name).SetMbid(pf.MBID).
					SetInstruments(joinCSV(pf.Instruments)).
					SetOrdinal(numeric.SaturateU16(i)).SetTrackID(id))
			}
		}
		if len(creates) > 0 {
			if err := c.MusicCredit.CreateBulk(creates...).Exec(ctx); err != nil {
				tx.Rollback()
				return err
			}
		}
	}

	// A stored track the release does not list goes, unless it holds a file:
	// an album re-picked onto another edition (a bonus-track pressing
	// replaced by the standard one) would otherwise keep the extra tracks
	// forever, each one missing. No tracks at all is a release MusicBrainz
	// no longer knows, which says nothing about the stored ones.
	if len(p.Tracks) > 0 {
		gone := make([]uint32, 0, len(unmatched))
		for _, t := range unmatched {
			gone = append(gone, t.ID)
		}
		if len(gone) > 0 {
			if _, err := c.Track.Delete().Where(
				track.IDIn(gone...),
				track.Not(track.HasMediaFiles()),
			).Exec(ctx); err != nil {
				tx.Rollback()
				return err
			}
		}
	}

	if err := unmonitorAllCutAlbum(ctx, c, albumID); err != nil {
		tx.Rollback()
		return err
	}

	if p.CreditsComplete {
		if _, err := c.MusicCredit.Delete().Where(
			entsql.FieldEQ(musiccredit.AlbumColumn, albumID),
		).Exec(ctx); err != nil {
			tx.Rollback()
			return err
		}
		var creates []*ent.MusicCreditCreate
		for i, cr := range p.Credits {
			creates = append(creates, c.MusicCredit.Create().
				SetKind(musiccredit.KindCredit).
				SetRole(musiccredit.Role(cr.Role)).
				SetName(cr.Name).SetMbid(cr.MBID).
				SetOrdinal(numeric.SaturateU16(i)).SetAlbumID(albumID))
		}
		for i, pf := range p.Performers {
			creates = append(creates, c.MusicCredit.Create().
				SetKind(musiccredit.KindPerformer).
				SetName(pf.Name).SetMbid(pf.MBID).
				SetInstruments(joinCSV(pf.Instruments)).
				SetGuest(pf.Guest).
				SetOrdinal(numeric.SaturateU16(i)).SetAlbumID(albumID))
		}
		if len(creates) > 0 {
			if err := c.MusicCredit.CreateBulk(creates...).Exec(ctx); err != nil {
				tx.Rollback()
				return err
			}
		}
	}
	if err := settleAlbumStatus(ctx, c, albumID); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

// unmonitorAllCutAlbum unmonitors an album left with tracks but none
// monitored, which would otherwise read as complete, and monitors every track
// for whoever turns it back on. Its status is settled against those tracks: an
// available album whose cut tracks held no file goes back to wanted, which
// nothing searches while it is unmonitored.
func unmonitorAllCutAlbum(
	ctx context.Context,
	c *ent.Client,
	albumID uint32,
) error {
	allCut, err := c.Album.Query().
		Where(
			album.ID(albumID),
			album.HasTracks(),
			album.Not(album.HasTracksWith(track.Monitored(true))),
		).
		Exist(ctx)
	if err != nil {
		return fmt.Errorf("look for a monitored track of album %d: %w", albumID, err)
	}
	if !allCut {
		return nil
	}
	if err := monitorAllTracks(ctx, c, album.ID(albumID)); err != nil {
		return err
	}
	if err := c.Album.UpdateOneID(albumID).
		SetMonitored(false).
		Exec(ctx); err != nil {
		return fmt.Errorf("unmonitor album %d: %w", albumID, err)
	}
	return settleAlbumStatus(ctx, c, albumID)
}

// settleCompletedAlbum moves a wanted or failed album whose every monitored
// track now holds a file to available, clearing its failure reason. A
// re-hydration is what completes it: a person re-picking the edition the files
// are of, or a refresh dropping a track nobody holds. Without it the album
// would keep its old status — a failed one would stay failed with an error
// about tracks it no longer lacks, and nothing searches a failed album, so it
// would never move. An album in flight is left to its record.
func settleCompletedAlbum(
	ctx context.Context,
	c *ent.Client,
	albumID uint32,
) error {
	if err := c.Album.Update().
		Where(
			album.ID(albumID),
			album.StatusIn(album.StatusWanted, album.StatusFailed),
			completeAlbum(),
		).
		SetStatus(album.StatusAvailable).
		ClearFailureReason().
		Exec(ctx); err != nil {
		return fmt.Errorf("settle completed album %d: %w", albumID, err)
	}
	return nil
}

// settleAlbumStatus moves the album to available once complete
// (settleCompletedAlbum) and from available back to wanted when it is not. An
// album in flight is left to its record, and an incomplete failed one stays
// failed.
func settleAlbumStatus(
	ctx context.Context,
	c *ent.Client,
	albumID uint32,
) error {
	if err := settleCompletedAlbum(ctx, c, albumID); err != nil {
		return err
	}
	if err := c.Album.Update().
		Where(
			album.ID(albumID),
			album.StatusEQ(album.StatusAvailable),
			album.Not(completeAlbum()),
		).
		SetStatus(album.StatusWanted).
		Exec(ctx); err != nil {
		return fmt.Errorf("return incomplete album %d to wanted: %w", albumID, err)
	}
	return nil
}

// albumHoldsFiles is an album one of whose tracks holds a file still on disk:
// one a refresh asks about rather than changes.
func albumHoldsFiles() predicate.Album {
	return album.HasTracksWith(
		track.HasMediaFilesWith(mediafile.MissingSinceIsNil()),
	)
}

// followsPick is an album that follows the automatic edition pick: nobody
// chose an edition for it.
func followsPick() predicate.Album {
	return album.Or(album.EditionMbidIsNil(), album.EditionMbidEQ(""))
}

// PinHeldAlbumEditions makes every album holding files that follows the
// automatic pick follow the release it holds, before the pick's rules change:
// a refresh would otherwise ask about every one whose pick moved. One already
// asked about its pick keeps following it, and its question with it. Returns
// how many albums were pinned.
func (db *DB) PinHeldAlbumEditions(ctx context.Context) (int, error) {
	n, err := db.client.Album.Update().
		Where(
			followsPick(),
			album.ReleaseMbidNotNil(),
			album.ReleaseMbidNEQ(""),
			albumHoldsFiles(),
			album.Not(album.HasMetadataChangesWith(
				metadatachange.KindEQ(metadatachange.KindEditionPreferred),
			)),
		).
		Modify(func(u *entsql.UpdateBuilder) {
			u.Set(album.FieldEditionMbid, entsql.Expr(album.FieldReleaseMbid))
		}).
		Save(ctx)
	if err != nil {
		return 0, fmt.Errorf("pin album editions: %w", err)
	}
	return n, nil
}

// ListAlbumsFollowingPick returns the hydrated albums an edition pick moves:
// they hold no file, nobody chose their edition and no download is under way
// for them. Monitored and newest first, with the artist loaded.
func (db *DB) ListAlbumsFollowingPick(ctx context.Context) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			album.MetadataFetchedAtNotNil(),
			followsPick(),
			album.Not(albumHoldsFiles()),
			album.StatusNotIn(album.StatusDownloading, album.StatusPaused),
		).
		WithArtist().
		Order(
			ent.Desc(album.FieldMonitored),
			ent.Desc(album.FieldReleaseDate),
			ent.Asc(album.FieldID),
		).
		All(ctx)
}

// ListAlbumsAwaitingHydration returns up to limit albums whose tracks have not
// been fetched, monitored and newest first, with the artist loaded.
func (db *DB) ListAlbumsAwaitingHydration(
	ctx context.Context,
	limit int,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(album.MetadataFetchedAtIsNil()).
		WithArtist().
		Order(
			ent.Desc(album.FieldMonitored),
			ent.Desc(album.FieldReleaseDate),
			ent.Asc(album.FieldID),
		).
		Limit(limit).
		All(ctx)
}

// ListAlbumsAwaitingCredits returns up to limit hydrated albums with tracks
// whose heavy release call never succeeded, small enough to retry.
func (db *DB) ListAlbumsAwaitingCredits(
	ctx context.Context,
	limit int,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			album.MetadataFetchedAtNotNil(),
			album.CreditsFetchedAtIsNil(),
			album.HasTracks(),
			smallRelease(),
		).
		WithArtist().
		Order(ent.Asc(album.FieldMetadataFetchedAt), ent.Asc(album.FieldID)).
		Limit(limit).
		All(ctx)
}

// MatchStoredTracks pairs each listed track with the stored row it updates, nil
// for one that needs a new row, and returns the rows left over. A recording
// keeps its row wherever the edition places it, since the row carries its file,
// marks and overrides. A position alone only names whatever song an edition puts
// there, so a row holding a file changes recording there only under the same
// title (library.TrackTitleIs, the importer's own rule, a guest credit
// written into either title set aside), as when MusicBrainz merges two
// recordings or one edition credits the song to another recording: anything
// looser would leave the file under another song's title. That held row outranks an empty one carrying the listed
// recording, which has nothing to keep and is left over, or the file would stay
// on a row the release no longer lists beside an empty twin in its place.
// A held row whose title the edition lists nowhere at its own position follows
// that title to wherever the edition lists it, still under another recording:
// Results May Vary's digital edition inserts Take It Home at 9 and credits the
// six songs after it to other recordings, and their files stayed on six rows
// the release no longer listed beside six empty twins one place further.
func MatchStoredTracks(
	stored []*ent.Track,
	listed []TrackSeed,
) ([]*ent.Track, []*ent.Track) {
	held := func(r *ent.Track) bool { return len(r.Edges.MediaFiles) > 0 }
	sameRecording := func(s TrackSeed, r *ent.Track) bool {
		return s.MBID != "" && s.MBID == r.Mbid
	}
	sameSlot := func(s TrackSeed, r *ent.Track) bool {
		return s.Disc == r.Disc && s.Position == r.Position
	}
	sameTitle := func(s TrackSeed, r *ent.Track) bool {
		return s.Title == r.Title ||
			slices.ContainsFunc(
				append([]string{s.Title}, s.Aliases...),
				func(title string) bool { return library.TrackTitleIs(r, title) },
			)
	}
	matched := make([]*ent.Track, len(listed))
	free := slices.Clone(stored)
	take := func(accept func(TrackSeed, *ent.Track) bool) {
		for i, s := range listed {
			if matched[i] != nil {
				continue
			}
			if j := slices.IndexFunc(free, func(r *ent.Track) bool {
				return accept(s, r)
			}); j >= 0 {
				matched[i] = free[j]
				free = slices.Delete(free, j, j+1)
			}
		}
	}
	// Held rows choose first, or a file's recording could lose its row to an
	// empty twin at the listed position and stay behind as a duplicate.
	take(func(s TrackSeed, r *ent.Track) bool {
		return held(r) && sameRecording(s, r) && sameSlot(s, r)
	})
	take(func(s TrackSeed, r *ent.Track) bool {
		return held(r) && sameRecording(s, r)
	})
	take(func(s TrackSeed, r *ent.Track) bool {
		return held(r) && sameSlot(s, r) && sameTitle(s, r)
	})
	take(func(s TrackSeed, r *ent.Track) bool {
		return held(r) && sameTitle(s, r)
	})
	take(func(s TrackSeed, r *ent.Track) bool {
		return sameRecording(s, r) && sameSlot(s, r)
	})
	take(sameRecording)
	take(func(s TrackSeed, r *ent.Track) bool {
		return !held(r) && sameSlot(s, r)
	})
	return matched, free
}

// ListAlbumsAwaitingDetails returns up to limit hydrated albums holding at
// least one file whose release data predates what the tag writer reads:
// genres never fetched (hydrated before the genres and edition date were
// part of hydration), credits stored under an older layout than
// library.MusicCreditsVersion, or tracks carrying no credited artist
// (hydrated before those were stored; listed at any size, once its retry is
// due), or no formats of the followed release, which is what its panel names
// the edition by. Albums without files wait for their import, except a monitored one
// whose aliases were never fetched: the searches compare release names with
// them, so it is listed with or without files.
//
// An album waiting on its credits layout is listed only when its release is
// small enough for the heavy call (the credits sweep's own cap) and its last
// fetch is older than retryBefore: a refetch that falls back to the light
// call succeeds without moving the version, and would otherwise head the list
// on every pass. The longest-unfetched come first, so such an album goes to
// the back once tried.
func (db *DB) ListAlbumsAwaitingDetails(
	ctx context.Context,
	retryBefore time.Time,
	limit int,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			album.MetadataFetchedAtNotNil(),
			album.Or(album.And(album.AliasesIsNil(), album.Monitored(true)), album.And(
				album.Or(
					album.GenresIsNil(),
					album.EditionFormatsIsNil(),
					album.And(
						album.CreditsFetchedAtNotNil(),
						album.CreditsVersionLT(library.MusicCreditsVersion),
						album.MetadataFetchedAtLT(retryBefore),
						smallRelease(),
					),
					// Hydrated before track artists were stored. The light call
					// carries them too, so a release too large for the heavy one
					// still gets them.
					album.And(
						album.MetadataFetchedAtLT(retryBefore),
						album.Not(album.HasTracksWith(track.HasCreditsWith(
							musiccredit.KindEQ(musiccredit.KindArtist),
						))),
					),
				),
				album.HasTracksWith(track.HasMediaFiles()),
			)),
		).
		WithArtist().
		Order(ent.Asc(album.FieldMetadataFetchedAt), ent.Asc(album.FieldID)).
		Limit(limit).
		All(ctx)
}

// ListAlbumsTrackless returns up to limit albums that were hydrated before
// staleBefore and still have no tracks, released before releasedBefore or
// undated: MusicBrainz may have gained a release since.
func (db *DB) ListAlbumsTrackless(
	ctx context.Context,
	staleBefore, releasedBefore time.Time,
	limit int,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			album.MetadataFetchedAtLT(staleBefore),
			album.Not(album.HasTracks()),
			album.Or(
				album.ReleaseDateIsNil(),
				album.ReleaseDateLT(releasedBefore),
			),
		).
		WithArtist().
		Order(ent.Asc(album.FieldMetadataFetchedAt), ent.Asc(album.FieldID)).
		Limit(limit).
		All(ctx)
}

// ListHeldAlbums returns up to limit albums a held download is for.
func (db *DB) ListHeldAlbums(
	ctx context.Context,
	limit int,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(album.HasDownloadRecordsWith(
			downloadrecord.StatusEQ(downloadrecord.StatusHeld),
		)).
		Order(ent.Asc(album.FieldID)).
		Limit(limit).
		All(ctx)
}

func (db *DB) ListUpcomingAlbums(
	ctx context.Context,
	from, to time.Time,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			album.Monitored(true),
			album.ReleaseDateGTE(from),
			album.ReleaseDateLT(to),
		).
		WithArtist().
		Order(ent.Asc(album.FieldReleaseDate)).
		All(ctx)
}

// ListEligibleAlbumsForSync returns wanted, monitored, released and hydrated
// albums under the failure cap whose cooldown has expired or never started,
// least recently searched first (never-searched rows lead, SQLite sorts NULL
// first). Albums with an in-flight download record are excluded so a stale
// status cannot trigger a second grab. An unreleased album is not missing, and
// an unhydrated one has no tracks to import into.
func (db *DB) ListEligibleAlbumsForSync(
	ctx context.Context,
	maxGrabFailures uint8,
	notSearchedSince time.Time,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			album.StatusEQ(album.StatusWanted),
			album.Monitored(true),
			releasedAlbum(time.Now()),
			album.MetadataFetchedAtNotNil(),
			album.GrabFailuresLT(maxGrabFailures),
			album.Or(
				album.LastSearchAtIsNil(),
				album.LastSearchAtLT(notSearchedSince),
			),
			album.Not(album.HasDownloadRecordsWith(liveRecord())),
			album.Not(album.HasPackRecordsWith(liveRecord())),
		).
		WithArtist().
		Order(ent.Asc(album.FieldLastSearchAt), ent.Asc(album.FieldID)).
		All(ctx)
}

func liveRecord() predicate.DownloadRecord {
	return downloadrecord.StatusIn(inFlightRecordStatuses...)
}

// ListArtistAlbumsForSearch returns the artist's albums a search-now pass may
// work: monitored, released, hydrated and wanted. The cooldown and the failure
// cap are the caller's to waive.
func (db *DB) ListArtistAlbumsForSearch(
	ctx context.Context,
	artistID uint32,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			AlbumOfArtist(artistID),
			wantedAlbum(time.Now()),
			album.MetadataFetchedAtNotNil(),
		).
		WithArtist().
		Order(ent.Desc(album.FieldReleaseDate), ent.Asc(album.FieldID)).
		All(ctx)
}

// ListPackAlbums returns the artist's albums a discography pack may cover:
// monitored, released, hydrated, and wanted, paused or failed.
func (db *DB) ListPackAlbums(
	ctx context.Context,
	artistID uint32,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			AlbumOfArtist(artistID),
			album.Monitored(true),
			releasedAlbum(time.Now()),
			album.MetadataFetchedAtNotNil(),
			album.StatusIn(
				album.StatusWanted,
				album.StatusPaused,
				album.StatusFailed,
			),
		).
		Order(ent.Asc(album.FieldID)).
		All(ctx)
}

func (db *DB) SetAlbumLastSearchAt(
	ctx context.Context,
	id uint32,
	when time.Time,
) error {
	return db.client.Album.UpdateOneID(id).SetLastSearchAt(when).Exec(ctx)
}

func (db *DB) IncrementAlbumGrabFailures(ctx context.Context, id uint32) error {
	return db.client.Album.UpdateOneID(id).AddGrabFailures(1).Exec(ctx)
}

func (db *DB) ResetAlbumGrabFailures(ctx context.Context, id uint32) error {
	return db.client.Album.UpdateOneID(id).SetGrabFailures(0).Exec(ctx)
}

// ListArtistsStaleSince returns the artists never refreshed or last refreshed
// before cutoff, oldest first. Keyed on last_refreshed_at, not
// update_time, which moves on every write.
func (db *DB) ListArtistsStaleSince(
	ctx context.Context,
	cutoff time.Time,
) ([]*ent.Artist, error) {
	return db.client.Artist.Query().
		Where(artist.Or(
			artist.LastRefreshedAtIsNil(),
			artist.LastRefreshedAtLT(cutoff),
		)).
		Order(ent.Asc(artist.FieldLastRefreshedAt), ent.Asc(artist.FieldID)).
		All(ctx)
}

// ListWantedAlbums returns the monitored, released, hydrated and wanted albums
// under the grab-failure cap that no live download record already covers,
// with their artist loaded. The cooldown is not applied: the feed scanner
// already holds the release.
func (db *DB) ListWantedAlbums(
	ctx context.Context,
	maxGrabFailures uint8,
) ([]*ent.Album, error) {
	return db.client.Album.Query().
		Where(
			album.Monitored(true),
			album.StatusEQ(album.StatusWanted),
			releasedAlbum(time.Now()),
			album.MetadataFetchedAtNotNil(),
			album.GrabFailuresLT(maxGrabFailures),
			album.Not(album.HasDownloadRecordsWith(liveRecord())),
			album.Not(album.HasPackRecordsWith(liveRecord())),
		).
		WithArtist().
		All(ctx)
}

// ArtistMemberMBIDs returns the MusicBrainz ids of the artist's members that
// carry one.
func (db *DB) ArtistMemberMBIDs(
	ctx context.Context,
	artistID uint32,
) ([]string, error) {
	return db.client.ArtistMember.Query().
		Where(
			artistmember.HasArtistWith(artist.IDEQ(artistID)),
			artistmember.MbidNEQ(""),
		).
		Select(artistmember.FieldMbid).
		Strings(ctx)
}

// albumLiveRecords matches the download records in flight for the album,
// filed under it or linking it as part of a discography pack.
func albumLiveRecords(albumID uint32) predicate.DownloadRecord {
	return downloadrecord.And(
		liveRecord(),
		downloadrecord.Or(
			downloadrecord.HasAlbumWith(album.ID(albumID)),
			downloadrecord.HasAlbumsWith(album.ID(albumID)),
		),
	)
}

// AlbumHasLiveRecord reports whether a download for the album is in flight,
// whether filed under the album or as part of a discography pack.
func (db *DB) AlbumHasLiveRecord(ctx context.Context, albumID uint32) (bool, error) {
	return db.client.DownloadRecord.Query().
		Where(albumLiveRecords(albumID)).
		Exist(ctx)
}

// AlbumLiveRecord returns the oldest download record in flight for the album,
// single or pack, or nil when there is none.
func (db *DB) AlbumLiveRecord(
	ctx context.Context,
	albumID uint32,
) (*ent.DownloadRecord, error) {
	return firstOrNil(db.client.DownloadRecord.Query().
		Where(albumLiveRecords(albumID)).
		Order(ent.Asc(downloadrecord.FieldID)).
		First(ctx))
}

// FindArtistRow returns the artist alone: no albums, members or credits.
func (db *DB) FindArtistRow(ctx context.Context, id uint32) (*ent.Artist, error) {
	return db.client.Artist.Get(ctx, id)
}
