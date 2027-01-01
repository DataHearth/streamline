package music

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/metadatachange"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/ffmpeg"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/removal"
	"github.com/datahearth/streamline/internal/media/background"
	"github.com/datahearth/streamline/internal/mediaserver"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/posters"
)

var tracer = otel.Tracer("github.com/datahearth/streamline/internal/media/music")

const (
	artistKind = "artists"

	defaultPageLimit = 20

	detailsTTL        = 10 * time.Minute
	detailsCacheLimit = 32

	// refreshHeldEditions runs with the daily refresh: a list outlives one
	// failed pass.
	editionsTTL        = 48 * time.Hour
	editionsCacheLimit = 128
	heldEditionsLimit  = 100

	genreAlbumsTTL        = 24 * time.Hour
	genreAlbumsCacheLimit = 128
	genreAlbumsTimeout    = 30 * time.Second
)

var (
	ErrArtistExists    = errors.New("artist already exists")
	ErrArtistNotFound  = errors.New("artist not found")
	ErrAlbumNotFound   = errors.New("album not found")
	ErrTrackNotFound   = errors.New("track not found")
	ErrEditionNotFound = errors.New("that edition is not a release of this album")
	// ErrAlbumListed refuses to delete an album MusicBrainz still lists: the
	// next refresh of its artist would add it again.
	ErrAlbumListed = errors.New(
		"MusicBrainz still lists this album; stop monitoring it instead",
	)

	ErrNoQualityProfile = errors.New("no music quality profile configured")
	ErrUnknownProfile   = errors.New("unknown music quality profile")
	ErrInvalidMonitor   = errors.New("unknown monitor policy")

	// ErrOutsideRoot is a stored file path outside the music library root:
	// nothing is deleted.
	ErrOutsideRoot = library.ErrOutsideRoot
)

// Manager is the surface the REST handlers use.
type Manager interface {
	// FollowChange applies an artist's or an album's pending provider change
	// as MusicBrainz has it now: db.ErrNotFollowable for one that only
	// removes the item, db.ErrChangeConflict when it cannot be applied.
	FollowChange(ctx context.Context, c *ent.MetadataChange) error
	// FollowUnlistedDeletingFiles follows a tracks_unlisted change and
	// removes the tracks' files from disk: ErrDeleteFilesUnsupported for any
	// other change, ErrOutsideRoot when a file lies outside the music root.
	FollowUnlistedDeletingFiles(ctx context.Context, c *ent.MetadataChange) error
	Add(ctx context.Context, p AddParams) (*ent.Artist, error)
	List(ctx context.Context, p db.ListArtistsParams) (ArtistPage, error)
	Counts(ctx context.Context, p db.ListArtistsParams) (db.ArtistCounts, error)
	Detail(ctx context.Context, id uint32, lang string) (*ArtistView, error)
	TrackCredits(ctx context.Context, id uint32) ([]TrackView, error)
	AlbumDetail(ctx context.Context, id uint32) (*AlbumView, error)
	SetArtistMonitor(ctx context.Context, id uint32, monitor string) error
	ApplyMonitoredTypes(ctx context.Context) (int, int, error)
	SetArtistQualityProfile(ctx context.Context, id uint32, profile string) error
	SetAlbumMonitored(ctx context.Context, id uint32, m bool) error
	// SetTrackMonitored monitors or cuts one track (db.Store's
	// SetTrackMonitored): ErrTrackNotFound for an unknown track.
	SetTrackMonitored(ctx context.Context, id uint32, m bool) error
	AlbumEditions(
		ctx context.Context,
		id uint32,
	) (*ent.Album, []AlbumEdition, error)
	SetAlbumEdition(ctx context.Context, id uint32, releaseMBID string) error
	Delete(ctx context.Context, id uint32, deleteFiles bool) error
	// DeleteAlbum removes an album MusicBrainz no longer has under its
	// release group: ErrAlbumListed for one it still lists, ErrOutsideRoot
	// when deleteFiles meets a file outside the music root.
	DeleteAlbum(ctx context.Context, id uint32, deleteFiles bool) error
	RefreshOne(ctx context.Context, id uint32) (*ent.Artist, error)

	SearchArtists(ctx context.Context, query string) ([]LookupHit, error)
	SearchReleaseGroups(ctx context.Context, query string) ([]ReleaseHit, error)
	LookupArtist(ctx context.Context, mbid, lang string) (*LookupDetail, error)

	SearchAlbumReleases(ctx context.Context, albumID uint32) ([]AlbumRelease, error)
	BrowseArtistReleases(
		ctx context.Context,
		artistID uint32,
	) ([]AlbumRelease, error)
	GrabAlbumRelease(
		ctx context.Context,
		albumID uint32,
		result indexer.SearchResult,
		mode downloadrecord.ReplaceMode,
	) error
	GrabAlbum(
		ctx context.Context,
		albumID uint32,
		result indexer.SearchResult,
		replace bool,
	) error
	GrabArtistRelease(
		ctx context.Context,
		artistID uint32,
		result indexer.SearchResult,
		replace bool,
	) error
	AlbumReleaseFiles(
		ctx context.Context,
		albumID uint32,
		result indexer.SearchResult,
	) (*ReleaseFilesView, error)
	ArtistPackFiles(
		ctx context.Context,
		artistID uint32,
		result indexer.SearchResult,
	) (*DiscographyFilesView, error)
	AlbumUploadPreview(
		ctx context.Context,
		albumID uint32,
		files []PreviewFile,
		replace bool,
	) (*ReleaseFilesView, error)
	ArtistUploadPreview(
		ctx context.Context,
		artistID uint32,
		files []PreviewFile,
		replace bool,
	) (*DiscographyFilesView, error)
	UploadAlbum(
		ctx context.Context,
		albumID uint32,
		o UploadOptions,
		recv ReceiveFunc,
	) (*ent.DownloadRecord, error)
	UploadTrack(
		ctx context.Context,
		trackID uint32,
		o UploadOptions,
		recv ReceiveFunc,
	) (*ent.DownloadRecord, error)
	UploadArtist(
		ctx context.Context,
		artistID uint32,
		o UploadOptions,
		recv ReceiveFunc,
	) (*ent.DownloadRecord, []string, error)
	SearchAlbumNow(ctx context.Context, albumID uint32) error
	SearchArtistNow(ctx context.Context, artistID uint32) error
	SearchTrackNow(ctx context.Context, trackID uint32) error
	DeleteTrackFile(ctx context.Context, trackID uint32) error

	RetagLibrary(ctx context.Context) (int, error)
	TagSettingsChanged(ctx context.Context, before, after config.MusicTagsConfig)
	EditionSettingsChanged(
		ctx context.Context,
		before, after config.MusicEditionsConfig,
	)
	AlbumTags(ctx context.Context, albumID uint32) (*AlbumTagsView, error)
	ApplyAlbumTags(ctx context.Context, albumID uint32) (int, error)
	SetAlbumTagSettings(
		ctx context.Context,
		albumID uint32,
		s AlbumTagSettings,
	) error
	SetTrackTagOverrides(
		ctx context.Context,
		trackID uint32,
		overrides map[string][]string,
	) error
}

var _ Manager = (*Service)(nil)

type Service struct {
	// uploadMu makes an upload's busy check and its record one step.
	uploadMu sync.Mutex

	db        db.Store
	metadata  metadata.MusicProvider
	posters   posters.Manager
	covers    metadata.CoverProvider
	indexer   indexer.Manager
	download  download.Downloader
	overviews metadata.OverviewProvider
	photos    metadata.ArtistPhotoProvider
	links     metadata.ArtistLinkProvider
	popular   metadata.GenrePopularityProvider
	ms        mediaserver.Refresher
	prober    ffmpeg.Prober
	removals  removal.Starter

	details           *memo[*metadata.ArtistDetails]
	lookups           *memo[*lookupBody]
	releaseSearches   *memo[[]metadata.ReleaseGroupSearchResult]
	recordingSearches *memo[[]metadata.RecordingSearchResult]
	genreAlbums       *memo[[]metadata.ReleaseGroupSearchResult]
	genreDraws        *memo[[]metadata.PopularReleaseGroup]
	editions          *memo[[]metadata.ReleaseEdition]
	prefetching       sync.Mutex
	hydrate           hydrator
	seeding           seedingCache
	background        background.Group
}

// NewService wires the music service. overviews and photos may be nil, which
// turns the Wikipedia and Deezer steps of an add off; links may be nil, which
// leaves the photo step unable to tell namesakes sharing a Deezer page apart;
// popular may be nil, which turns the genre search off; prober may be nil, which
// leaves WAV releases rejected.
func NewService(
	store db.Store,
	meta metadata.MusicProvider,
	p posters.Manager,
	covers metadata.CoverProvider,
	idx indexer.Manager,
	dl download.Downloader,
	overviews metadata.OverviewProvider,
	photos metadata.ArtistPhotoProvider,
	links metadata.ArtistLinkProvider,
	popular metadata.GenrePopularityProvider,
	ms mediaserver.Refresher,
	prober ffmpeg.Prober,
	removals removal.Starter,
) *Service {
	return &Service{
		db: store, metadata: meta, posters: p, covers: covers,
		indexer: idx, download: dl, overviews: overviews, photos: photos,
		links: links, popular: popular, ms: ms, prober: prober, removals: removals,
		details: newMemo[*metadata.ArtistDetails](detailsTTL, detailsCacheLimit),
		lookups: newMemo[*lookupBody](detailsTTL, detailsCacheLimit),
		releaseSearches: newMemo[[]metadata.ReleaseGroupSearchResult](
			detailsTTL, detailsCacheLimit,
		),
		recordingSearches: newMemo[[]metadata.RecordingSearchResult](
			detailsTTL, detailsCacheLimit,
		),
		genreAlbums: newMemo[[]metadata.ReleaseGroupSearchResult](
			genreAlbumsTTL, genreAlbumsCacheLimit,
		),
		genreDraws: newMemo[[]metadata.PopularReleaseGroup](
			genreAlbumsTTL, genreAlbumsCacheLimit,
		),
		editions: newMemo[[]metadata.ReleaseEdition](
			editionsTTL, editionsCacheLimit,
		),
	}
}

// StopBackground cancels the work the service runs off its callers'
// goroutines (the hydration worker, cover resolution, the artist overview and
// photo step, the album tag write, search now) and waits for it to return, so
// none of it lands after the caller's own teardown. A media server refresh
// (mediaserver.RefreshInBackground) is not part of it: it calls only the
// Refresher, and starts nothing without one. The server never calls it: that
// work lives as long as the process.
func (s *Service) StopBackground() {
	s.background.Stop()
}

// Adder is the slice of the service the request flow and the adoption path
// add artists through.
type Adder interface {
	Add(ctx context.Context, p AddParams) (*ent.Artist, error)
	Get(ctx context.Context, id uint32) (*ent.Artist, error)
}

var _ Adder = (*Service)(nil)

type AddParams struct {
	MBID string
	// Monitor is a monitor policy: all, future, manual or none. Empty means all.
	Monitor        string
	QualityProfile string
}

func parseMonitor(m string) (artist.Monitor, error) {
	if m == "" {
		return artist.MonitorAll, nil
	}
	mon := artist.Monitor(m)
	if err := artist.MonitorValidator(mon); err != nil {
		return "", fmt.Errorf("%w: %q", ErrInvalidMonitor, m)
	}
	return mon, nil
}

// monitoredFor says whether a release group new to an artist is monitored
// under the policy: all monitors every release of a listed type
// (library.music_monitored_types), future those of them that are undated or
// not yet released, manual and none nothing.
func monitoredFor(
	policy artist.Monitor,
	typ metadata.AlbumType,
	date *time.Time,
	now time.Time,
	types []string,
) bool {
	if !slices.Contains(types, string(typ)) {
		return false
	}
	switch policy {
	case artist.MonitorAll:
		return true
	case artist.MonitorFuture:
		return date == nil || date.After(now)
	}
	return false
}

func albumSeeds(
	groups []metadata.ReleaseGroupInfo,
	policy artist.Monitor,
	now time.Time,
) []db.AlbumSeed {
	types := config.Get().Library.MusicMonitoredTypes
	seeds := make([]db.AlbumSeed, len(groups))
	for i, rg := range groups {
		seeds[i] = db.AlbumSeed{
			MBID:         rg.MBID,
			Title:        rg.Title,
			Type:         string(rg.Type),
			ReleaseDate:  rg.ReleaseDate,
			OriginalDate: rg.OriginalDate,
			Monitored:    monitoredFor(policy, rg.Type, rg.ReleaseDate, now, types),
		}
	}
	return seeds
}

func memberSeeds(members []metadata.ArtistMemberInfo) []db.MemberSeed {
	seeds := make([]db.MemberSeed, len(members))
	for i, m := range members {
		seeds[i] = db.MemberSeed{
			Name:        m.Name,
			MBID:        m.MBID,
			Instruments: m.Instruments,
			FromYear:    m.FromYear,
			ToYear:      m.ToYear,
		}
	}
	return seeds
}

// artistDetails fetches an artist and its release groups through a ten-minute
// cache shared by the lookup and the add, so an artist looked up and then
// added costs one set of MusicBrainz requests.
func (s *Service) artistDetails(
	ctx context.Context,
	mbid string,
) (*metadata.ArtistDetails, error) {
	return s.details.do(mbid, func() (*metadata.ArtistDetails, error) {
		return s.metadata.GetArtist(ctx, mbid)
	})
}

// Add creates the artist and one stub album per release group in a single
// transaction and returns. Tracks, credits, covers, the overview and the photo
// arrive in the background, so a prolific artist adds in seconds and one
// upstream failure cannot fail the add. A request costs 1 + ceil(n/100)
// MusicBrainz calls, none on a cache hit.
func (s *Service) Add(ctx context.Context, p AddParams) (*ent.Artist, error) {
	ctx, span := tracer.Start(ctx, "music.add",
		trace.WithAttributes(attribute.String("mbid", p.MBID)))
	defer span.End()

	policy, err := parseMonitor(p.Monitor)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	if p.QualityProfile != "" {
		if _, ok := config.LookupMusicQualityProfile(p.QualityProfile); !ok {
			return nil, otelx.RecordSpanError(span,
				fmt.Errorf("%w: %q", ErrUnknownProfile, p.QualityProfile))
		}
	}
	existing, err := s.db.FindArtistByMBID(ctx, p.MBID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	if existing != nil {
		return nil, otelx.RecordSpanError(
			span,
			fmt.Errorf("%w: mbid %s", ErrArtistExists, p.MBID),
		)
	}

	details, err := s.artistDetails(ctx, p.MBID)
	if err != nil {
		return nil, otelx.RecordSpanError(span, fmt.Errorf("get artist: %w", err))
	}
	row, err := s.db.CreateArtist(ctx, db.CreateArtistParams{
		MBID:           details.MBID,
		Name:           details.Name,
		SortName:       details.SortName,
		Aliases:        details.Aliases,
		Monitor:        policy,
		Type:           details.Type,
		Origin:         details.Origin,
		Since:          details.Since,
		Genre:          details.Genre,
		DeezerID:       details.DeezerID,
		WikidataID:     details.WikidataID,
		QualityProfile: p.QualityProfile,
		Members:        memberSeeds(details.Members),
		Albums:         albumSeeds(details.ReleaseGroups, policy, time.Now()),
	})
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	span.SetAttributes(attribute.Int("artist.id", int(row.ID)))

	s.afterAdd(ctx, row, false)
	slog.InfoContext(ctx, "artist added",
		"artist.id", row.ID, "mbid", row.Mbid,
		"albums", len(row.Edges.Albums), "monitor", policy)
	return row, nil
}

// afterAdd starts the background work of an artist whose albums are stubs:
// hydration of every album that has no tracks yet and the overview and photo
// step. It never fails the caller.
func (s *Service) afterAdd(ctx context.Context, a *ent.Artist, force bool) {
	items := make([]hydrateItem, 0, len(a.Edges.Albums))
	for _, al := range a.Edges.Albums {
		if al.MetadataFetchedAt == nil {
			items = append(items, hydrateItem{
				albumID:   al.ID,
				monitored: al.Monitored,
				date:      al.ReleaseDate,
			})
		}
	}
	s.enqueueHydration(a.ID, items...)
	// Nobody waits on the photo of an artist just added, so its MusicBrainz
	// calls go behind any lookup a person makes meanwhile.
	s.fillDetailsInBackground(metadata.Prefetch(ctx), a.ID, force)
}

func (s *Service) Get(ctx context.Context, id uint32) (*ent.Artist, error) {
	ctx, span := tracer.Start(ctx, "music.get",
		trace.WithAttributes(attribute.Int("artist.id", int(id))))
	defer span.End()
	row, err := s.db.FindArtistByID(ctx, id)
	if err != nil {
		return nil, otelx.RecordSpanError(span, notFound(err))
	}
	return row, nil
}

func (s *Service) SetArtistQualityProfile(
	ctx context.Context,
	id uint32,
	profile string,
) error {
	ctx, span := tracer.Start(ctx, "music.set_artist_quality_profile",
		trace.WithAttributes(
			attribute.Int("artist.id", int(id)),
			attribute.String("quality_profile", profile),
		))
	defer span.End()
	if profile != "" {
		if _, ok := config.LookupMusicQualityProfile(profile); !ok {
			return otelx.RecordSpanError(span,
				fmt.Errorf("%w: %q", ErrUnknownProfile, profile))
		}
	}
	return otelx.RecordSpanError(
		span,
		notFound(s.db.SetArtistQualityProfile(ctx, id, profile)),
	)
}

// SetArtistMonitor stores the policy and applies it to the artist's existing
// albums. It never touches album status.
func (s *Service) SetArtistMonitor(
	ctx context.Context,
	id uint32,
	monitor string,
) error {
	ctx, span := tracer.Start(ctx, "music.set_artist_monitor",
		trace.WithAttributes(
			attribute.Int("artist.id", int(id)),
			attribute.String("monitor", monitor),
		))
	defer span.End()
	policy, err := parseMonitor(monitor)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	on, off, err := s.db.SetArtistMonitor(
		ctx, id, policy, config.Get().Library.MusicMonitoredTypes, time.Now(),
	)
	if err != nil {
		return otelx.RecordSpanError(span, notFound(err))
	}
	// One artist-scoped row for the whole re-apply, carrying how many albums
	// it moved — the series twin records one row with its episode count, not
	// one per episode.
	if err := events.Record(
		ctx, nil, events.TypeMonitoringChanged, events.ScopeArtist, id,
		map[string]any{
			"monitor":   string(policy),
			"monitored": policy != artist.MonitorNone,
			"albums":    on + off,
		},
	); err != nil {
		slog.WarnContext(ctx, "music: record monitoring event failed",
			"artist.id", id, "error", err)
	}
	return nil
}

// MonitorArtistAll moves the artist to the policy all and applies it to its
// albums, leaving every album whose flag was set by hand as it is.
func (s *Service) MonitorArtistAll(ctx context.Context, id uint32) error {
	ctx, span := tracer.Start(ctx, "music.monitor_artist_all",
		trace.WithAttributes(attribute.Int("artist.id", int(id))))
	defer span.End()
	on, off, err := s.db.MonitorArtistAll(
		ctx, id, config.Get().Library.MusicMonitoredTypes, time.Now(),
	)
	if err != nil {
		return otelx.RecordSpanError(span, notFound(err))
	}
	if err := events.Record(
		ctx, nil, events.TypeMonitoringChanged, events.ScopeArtist, id,
		map[string]any{
			"monitor":   string(artist.MonitorAll),
			"monitored": true,
			"albums":    on + off,
		},
	); err != nil {
		slog.WarnContext(ctx, "music: record monitoring event failed",
			"artist.id", id, "error", err)
	}
	return nil
}

// ApplyMonitoredTypes applies the current library.music_monitored_types to
// the albums of every artist whose policy is all or future. Manual and none
// artists are left alone, and so is every album whose flag was set by hand.
// It returns how many albums it monitored and unmonitored.
func (s *Service) ApplyMonitoredTypes(ctx context.Context) (int, int, error) {
	types := config.Get().Library.MusicMonitoredTypes
	ctx, span := tracer.Start(ctx, "music.apply_monitored_types",
		trace.WithAttributes(attribute.StringSlice("types", types)))
	defer span.End()
	on, off, err := s.db.ReapplyMonitorPolicies(ctx, types, time.Now())
	if err != nil {
		return 0, 0, otelx.RecordSpanError(span, err)
	}
	span.SetAttributes(
		attribute.Int("albums.monitored", on),
		attribute.Int("albums.unmonitored", off),
	)
	slog.InfoContext(ctx, "music monitored types applied",
		"types", types, "albums.monitored", on, "albums.unmonitored", off)
	return on, off, nil
}

func (s *Service) SetAlbumMonitored(ctx context.Context, id uint32, m bool) error {
	ctx, span := tracer.Start(ctx, "music.set_album_monitored",
		trace.WithAttributes(
			attribute.Int("album.id", int(id)),
			attribute.Bool("monitored", m),
		))
	defer span.End()
	err := s.db.SetAlbumMonitored(ctx, id, m)
	if ent.IsNotFound(err) {
		err = ErrAlbumNotFound
	}
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if err := events.Record(
		ctx, nil, events.TypeMonitoringChanged, events.ScopeAlbum, id,
		map[string]any{"monitored": m},
	); err != nil {
		slog.WarnContext(ctx, "music: record monitoring event failed",
			"album.id", id, "error", err)
	}
	return nil
}

func (s *Service) SetTrackMonitored(ctx context.Context, id uint32, m bool) error {
	ctx, span := tracer.Start(ctx, "music.set_track_monitored",
		trace.WithAttributes(
			attribute.Int("track.id", int(id)),
			attribute.Bool("monitored", m),
		))
	defer span.End()
	t, err := s.db.FindTrackByID(ctx, id)
	if err != nil {
		return otelx.RecordSpanError(span, trackNotFound(err))
	}
	// Cutting a track of an unmonitored album changes nothing, so there is no
	// change to record.
	if !m && !t.Edges.Album.Monitored {
		return nil
	}
	if err := s.db.SetTrackMonitored(ctx, id, m); err != nil {
		return otelx.RecordSpanError(span, trackNotFound(err))
	}
	albumID := t.Edges.Album.ID
	if err := events.Record(
		ctx, nil, events.TypeMonitoringChanged, events.ScopeAlbum, albumID,
		map[string]any{"monitored": m, "track": t.Title},
	); err != nil {
		slog.WarnContext(ctx, "music: record monitoring event failed",
			"album.id", albumID, "track.id", id, "error", err)
	}
	return nil
}

// Delete removes the artist; albums, tracks and media-file rows cascade in the
// schema. Files on disk are removed only when deleteFiles is set, in the
// background once the rows are gone. The cached
// artist photo and album covers go with it.
func (s *Service) Delete(ctx context.Context, id uint32, deleteFiles bool) error {
	ctx, span := tracer.Start(ctx, "music.delete",
		trace.WithAttributes(
			attribute.Int("artist.id", int(id)),
			attribute.Bool("delete_files", deleteFiles),
		))
	defer span.End()

	row, err := s.db.FindArtistByID(ctx, id)
	if err != nil {
		return otelx.RecordSpanError(span, notFound(err))
	}
	// A shared album is still another artist's: DeleteArtist hands it to
	// them, so neither its files nor its cover go with this artist.
	owned := slices.DeleteFunc(
		slices.Clone(row.Edges.Albums),
		func(a *ent.Album) bool {
			return len(a.Edges.CoArtists) > 0
		},
	)
	var stat db.FileStat
	if deleteFiles {
		// From here on the delete goes through whatever becomes of the caller:
		// measuring a long list of files on slow storage outlasts a client.
		ctx = context.WithoutCancel(ctx)
		// Held past the delete, so no tag write or rename changes a file
		// between its measure and the transaction, or puts one back after it.
		ids := make([]uint32, 0, len(owned))
		for _, a := range owned {
			ids = append(ids, a.ID)
		}
		slices.Sort(ids)
		var files []removal.File
		for _, albumID := range ids {
			defer library.LockAlbumFiles(albumID)()
			// Read again under the lock: the renamer may have moved a
			// file since the artist was loaded.
			a, err := s.db.FindAlbumByID(ctx, albumID)
			if ent.IsNotFound(err) {
				continue
			}
			if err != nil {
				return otelx.RecordSpanError(span, err)
			}
			files = append(files,
				removal.Files(db.RootMusic, albumFiles(a)...)...)
		}
		if stat, err = removal.Identify(ctx, files); err != nil {
			return otelx.RecordSpanError(span, err)
		}
	}
	moved, err := s.db.DeleteArtist(ctx, id, stat)
	if err != nil {
		return otelx.RecordSpanError(span, notFound(err))
	}
	if deleteFiles {
		s.removals.Start(ctx)
	}
	if len(moved) > 0 {
		slog.InfoContext(ctx, "shared albums handed to a co-artist",
			"artist.id", id, "albums", moved)
		// Their files name the deleted owner as the album artist.
		s.tagsChanged(ctx, moved...)
	}
	if err := s.posters.Remove(artistKind, id); err != nil {
		slog.WarnContext(ctx, "artist poster was not removed",
			"artist.id", id, "error", err)
	}
	for _, a := range owned {
		if err := s.posters.Remove(coverKind, a.ID); err != nil {
			slog.WarnContext(ctx, "album poster was not removed",
				"album.id", a.ID, "error", err)
		}
	}
	slog.InfoContext(ctx, "artist deleted", "artist.id", id)
	return nil
}

// albumGone reports whether MusicBrainz no longer has the album under its
// release group: a refresh already recorded it removed or merged, or a lookup
// now answers not found or with another group.
func (s *Service) albumGone(ctx context.Context, a *ent.Album) (bool, error) {
	recorded, err := s.db.AlbumHasChange(
		ctx,
		a.ID,
		metadatachange.KindAlbumRemoved,
		metadatachange.KindAlbumMerged,
	)
	if err != nil || recorded {
		return recorded, err
	}
	d, err := s.metadata.GetReleaseGroup(ctx, a.Mbid)
	switch {
	case errors.Is(err, metadata.ErrNotFound):
		return true, nil
	case err != nil:
		return false, err
	}
	return d.MBID != "" && d.MBID != a.Mbid, nil
}

// DeleteAlbum removes one album from the library: its tracks, its history
// and its cover. It is for an album MusicBrainz no longer has under its
// release group (ErrAlbumListed otherwise), since a refresh adds a listed one
// back. With deleteFiles its files go from disk, every path checked against
// the music root before anything is deleted (ErrOutsideRoot, nothing
// touched), and its torrents go with their data; without it the files stay
// on disk, untracked.
func (s *Service) DeleteAlbum(
	ctx context.Context,
	id uint32,
	deleteFiles bool,
) error {
	ctx, span := tracer.Start(ctx, "music.delete_album",
		trace.WithAttributes(
			attribute.Int("album.id", int(id)),
			attribute.Bool("delete_files", deleteFiles),
		))
	defer span.End()

	a, err := s.db.FindAlbumByID(ctx, id)
	if ent.IsNotFound(err) {
		return otelx.RecordSpanError(span, ErrAlbumNotFound)
	}
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	gone, err := s.albumGone(ctx, a)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	if !gone {
		return otelx.RecordSpanError(span, ErrAlbumListed)
	}

	// Held to the end, so no tag write or rename changes or puts back a file.
	defer library.LockAlbumFiles(id)()
	var stat db.FileStat
	if deleteFiles {
		// Read again under the lock: the renamer may have moved a file.
		if a, err = s.db.FindAlbumByID(ctx, id); err != nil {
			return otelx.RecordSpanError(span, err)
		}
		root := config.Get().Library.MusicPath
		files := albumFiles(a)
		for _, f := range files {
			if !library.PathUnderRoot(f.Path, root) {
				return otelx.RecordSpanError(span,
					fmt.Errorf("delete %s: %w", f.Path, ErrOutsideRoot))
			}
		}
		// From here on the delete goes through whatever becomes of the caller:
		// measuring a long list of files on slow storage outlasts a client.
		ctx = context.WithoutCancel(ctx)
		stat, err = removal.Identify(ctx, removal.Files(db.RootMusic, files...))
		if err != nil {
			return otelx.RecordSpanError(span, err)
		}
	}
	if err := s.db.DeleteAlbum(ctx, id, stat); err != nil {
		if ent.IsNotFound(err) {
			err = ErrAlbumNotFound
		}
		return otelx.RecordSpanError(span, err)
	}
	if deleteFiles {
		s.removals.Start(ctx)
	}
	if err := s.posters.Remove(coverKind, id); err != nil {
		slog.WarnContext(ctx, "album poster was not removed",
			"album.id", id, "error", err)
	}
	slog.InfoContext(ctx, "album deleted",
		"album.id", id, "delete_files", deleteFiles)
	return nil
}

const (
	// tracklessStale is how long an album that came back without tracks is
	// left before MusicBrainz is asked again; tracklessHorizon bounds that to
	// albums that are out or near release.
	tracklessStale   = 7 * 24 * time.Hour
	tracklessHorizon = 90 * 24 * time.Hour
	tracklessPerRun  = 5
)

// RefreshOne re-fetches the artist and its discography synchronously
// (1 + ceil(n/100) MusicBrainz calls). An artist MusicBrainz merged or
// deleted is recorded as a metadata change and nothing is written. Otherwise
// the artist's own facts and members are rewritten, release groups new to it
// become albums under its monitor policy, and albums its discography no
// longer lists are pruned (db.RefreshArtist). Every album is then re-fetched
// in the background, and the covers of the hydrated ones, the photo and the
// overview are asked for again.
func (s *Service) RefreshOne(ctx context.Context, id uint32) (*ent.Artist, error) {
	ctx, span := tracer.Start(ctx, "music.refresh_one",
		trace.WithAttributes(attribute.Int("artist.id", int(id))))
	defer span.End()

	row, err := s.db.FindArtistByID(ctx, id)
	if err != nil {
		return nil, otelx.RecordSpanError(span, notFound(err))
	}
	details, err := s.metadata.GetArtist(ctx, row.Mbid)
	own, err := s.reviewArtist(ctx, row, details, err)
	if err != nil {
		return nil, otelx.RecordSpanError(span, fmt.Errorf("get artist: %w", err))
	}
	if !own {
		return row, nil
	}
	s.details.put(row.Mbid, details)

	now := time.Now()
	removed, err := s.db.RefreshArtist(ctx, id, db.RefreshArtistParams{
		Name:        details.Name,
		SortName:    details.SortName,
		Aliases:     details.Aliases,
		Type:        details.Type,
		Origin:      details.Origin,
		Since:       details.Since,
		Genre:       details.Genre,
		DeezerID:    details.DeezerID,
		WikidataID:  details.WikidataID,
		Members:     memberSeeds(details.Members),
		Albums:      albumSeeds(details.ReleaseGroups, row.Monitor, now),
		RefreshedAt: now,
	})
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	if len(removed) > 0 {
		slog.InfoContext(ctx, "albums no longer in the discography removed",
			"artist.id", id, "albums", removed)
	}
	for _, albumID := range removed {
		if err := s.posters.Remove(coverKind, albumID); err != nil {
			slog.WarnContext(ctx, "album poster was not removed",
				"album.id", albumID, "error", err)
		}
	}

	updated, err := s.db.FindArtistByID(ctx, id)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	var albumIDs []uint32
	for _, a := range updated.Edges.Albums {
		albumIDs = append(albumIDs, a.ID)
	}
	// A title, date or type the refresh changed reaches the files under
	// managed; the hash settles the albums where nothing did.
	s.tagsChanged(ctx, albumIDs...)
	items := make([]hydrateItem, 0, len(updated.Edges.Albums))
	var hydrated []uint32
	for _, a := range updated.Edges.Albums {
		items = append(items, hydrateItem{
			albumID: a.ID, monitored: a.Monitored, date: a.ReleaseDate,
		})
		if a.MetadataFetchedAt != nil {
			hydrated = append(hydrated, a.ID)
		}
	}
	s.enqueueHydration(id, items...)
	s.fillDetailsInBackground(ctx, id, true)
	s.refreshCoversInBackground(ctx, hydrated...)
	return updated, nil
}

func notFound(err error) error {
	if ent.IsNotFound(err) {
		return ErrArtistNotFound
	}
	return err
}

func albumNotFound(err error) error {
	if ent.IsNotFound(err) {
		return ErrAlbumNotFound
	}
	return err
}

// GrabAlbumRelease grabs one release as the album's single download record and
// marks the album downloading. A failed grab touches no status, and a failed
// status write is only logged, since the torrent is already added. The mode is
// the record's replace mode from the start: the importer reads it.
func (s *Service) GrabAlbumRelease(
	ctx context.Context,
	albumID uint32,
	result indexer.SearchResult,
	mode downloadrecord.ReplaceMode,
) error {
	ctx, span := tracer.Start(ctx, "music.grab_album",
		trace.WithAttributes(
			attribute.Int("album.id", int(albumID)),
			attribute.String("release.title", result.Title),
			attribute.String("replace_mode", string(mode)),
		))
	defer span.End()

	if _, err := s.db.FindAlbumByID(ctx, albumID); err != nil {
		return otelx.RecordSpanError(span, albumNotFound(err))
	}
	if _, err := s.download.GrabAlbum(ctx, result, albumID, mode); err != nil {
		return otelx.RecordSpanError(span, fmt.Errorf("grab album: %w", err))
	}

	_, err := s.db.SetAlbumStatus(
		ctx, albumID,
		[]album.Status{album.StatusWanted, album.StatusPaused, album.StatusFailed},
		album.StatusDownloading,
	)
	if err != nil {
		slog.WarnContext(ctx, "mark album downloading failed",
			"album.id", albumID, "error", err)
	}
	slog.InfoContext(ctx, "album grabbed",
		"album.id", albumID, "release", result.Title, "indexer", result.Indexer)
	return nil
}

// GrabAlbum is GrabAlbumRelease for a manual grab: replace flags the record
// so the importer, once the new files are placed and verified, removes the old
// file of every track the release matched.
func (s *Service) GrabAlbum(
	ctx context.Context,
	albumID uint32,
	result indexer.SearchResult,
	replace bool,
) error {
	mode := downloadrecord.ReplaceModeNone
	if replace {
		mode = downloadrecord.ReplaceModeAll
	}
	return s.GrabAlbumRelease(ctx, albumID, result, mode)
}
