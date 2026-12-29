package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/artwork"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/bittorrent"
	"github.com/datahearth/streamline/internal/buildinfo"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/dbbackup"
	"github.com/datahearth/streamline/internal/dbbackup/runner"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/extension"
	"github.com/datahearth/streamline/internal/failover"
	"github.com/datahearth/streamline/internal/ffmpeg"
	"github.com/datahearth/streamline/internal/importer"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/jobs"
	jobsstate "github.com/datahearth/streamline/internal/jobs/state"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/bulkimport"
	"github.com/datahearth/streamline/internal/library/hygiene"
	"github.com/datahearth/streamline/internal/library/pathmigrate"
	"github.com/datahearth/streamline/internal/library/removal"
	"github.com/datahearth/streamline/internal/library/roothealth"
	"github.com/datahearth/streamline/internal/mailer"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/media/movie"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/media/tvshow"
	"github.com/datahearth/streamline/internal/mediaserver"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/oauth"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/posters"
	"github.com/datahearth/streamline/internal/request"
	"github.com/datahearth/streamline/internal/rss"
	"github.com/datahearth/streamline/internal/scheduler"
	"github.com/datahearth/streamline/internal/server/middleware"
	"github.com/datahearth/streamline/internal/sysinfo"
	"github.com/datahearth/streamline/internal/transcoding"
	"go.opentelemetry.io/otel"
)

// App holds the assembled application components.
// The caller is responsible for starting the scheduler and HTTP server,
// and for closing the database when done.
type App struct {
	Server     *Server
	Scheduler  *scheduler.Scheduler
	DB         *ent.Client
	Store      db.Store
	Auth       auth.Manager
	Downloads  download.Downloader
	Importer   *importer.Worker
	HTTPLogger *observability.HTTPLogger
	Torrents   *bittorrent.Engine
	Extensions *extension.Manager
	// MediaServers holds the refreshes collected over its window; shutdown
	// flushes it, or the last imports would never reach the servers.
	MediaServers *mediaserver.Dispatcher
}

// httpAccessSkip filters which requests bypass the HTTP access log.
// Health probes and static assets/Scalar docs would otherwise drown out
// the signal in real traffic. A request /mcp made of itself is part of one
// already logged.
func httpAccessSkip(r *http.Request) bool {
	p := r.URL.Path
	switch {
	case middleware.IsDelegated(r.Context()):
		return true
	case p == "/health":
		return true
	case strings.HasPrefix(p, "/static/"):
		return true
	case p == "/api/docs":
		return true
	case strings.HasPrefix(p, "/api/docs/"):
		return true
	}
	return false
}

// NewFromConfig wires all application dependencies from the config singleton.
// Logging uses the process-wide slog.Default installed by cmd/main.go after
// observability.Setup, so no logger is plumbed through component constructors.
func NewFromConfig(ctx context.Context) (*App, error) {
	// 1. Ensure a session secret exists.
	if err := ensureSessionSecret(ctx); err != nil {
		return nil, err
	}
	cfg := config.Get()

	// Plex client identifier: a stable per-install ID required by Plex's PIN
	// OAuth flow. Generated lazily — only once a Plex server is configured —
	// and persisted; adding a Plex server via the API mints it inline. Here we
	// cover a config that already lists a Plex server on boot.
	if err := config.EnsurePlexClientID(ctx); errors.Is(err, config.ErrReadOnly) {
		slog.WarnContext(
			ctx,
			"plex client id not persisted (read-only config) — set media_server.plex_client_id to keep it stable",
		)
	} else if err != nil {
		slog.WarnContext(
			ctx,
			"could not persist plex client id — id rotates on restart",
			"error",
			err,
		)
	} else if cfg.MediaServer.PlexClientID == "" {
		cfg = config.Get()
	}

	// 2. Open database. Boot reads it and the torrent engine's piece
	// completion page by page, which on slow storage costs minutes.
	prewarm(ctx, bootFiles(cfg.DatabasePath()))
	dbClient, err := db.Open(ctx, cfg.DatabasePath())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if err := db.RegisterEntityMetrics(
		otel.Meter("streamline"),
		dbClient,
	); err != nil {
		dbClient.Close()
		return nil, fmt.Errorf("register entity metrics: %w", err)
	}

	events.Register(dbClient)

	store := db.New(dbClient)
	roothealth.Register(store)

	// 3. Create metadata / media / indexer / download services
	tmdb := metadata.NewTMDB()
	tvdb := metadata.NewTVDB()
	mb := metadata.NewMusicBrainz()
	var (
		bookMeta        metadata.BookProvider
		hardcoverHealth interface{ AuthRejected() bool }
	)
	hc, err := metadata.NewHardcover()
	switch {
	case errors.Is(err, metadata.ErrHardcoverKeyMissing):
		slog.WarnContext(ctx, "hardcover api key missing, books are unavailable")
	case err != nil:
		dbClient.Close()
		return nil, fmt.Errorf("create hardcover provider: %w", err)
	default:
		bookMeta, hardcoverHealth = hc, hc
	}
	postersSvc, err := posters.New(cfg.DataDir)
	if err != nil {
		dbClient.Close()
		return nil, fmt.Errorf("create posters service: %w", err)
	}
	indexerSvc := indexer.New(store)
	var torrentEngine *bittorrent.Engine
	var builtinClient download.Client
	if _, ok := config.BuiltinDownloadClient(); ok {
		var err error
		torrentEngine, err = bittorrent.New(ctx, store)
		if err != nil {
			dbClient.Close()
			return nil, fmt.Errorf("builtin torrent engine: %w", err)
		}
		builtinClient = torrentEngine
	}
	dlManager := download.New(store, builtinClient)
	dispatcher := mediaserver.NewDispatcher()
	removals := removal.New(store, dlManager, dispatcher)
	movieSvc := movie.NewService(
		store, tmdb, postersSvc, dlManager, dispatcher, removals,
	)
	tvSvc := tvshow.NewService(
		store, tvdb, postersSvc, dlManager, dispatcher, removals,
	)
	deezer := metadata.NewDeezer()
	lookupArt, err := artwork.New(artwork.Deps{
		DataDir: cfg.DataDir,
		Posters: postersSvc,
		Library: artwork.EntLibrary{Client: dbClient},
		Deezer:  deezer,
		Links:   mb,
	})
	if err != nil {
		dbClient.Close()
		return nil, fmt.Errorf("create lookup art service: %w", err)
	}
	// Constructed once and kept: the music service, bulk import, the media-probe backfill job and
	// the restapi Server (system-info + config/ffmpeg endpoints) reuse this
	// same prober.
	prober := ffmpeg.NewCLI(cfg.FFmpeg.Path)
	musicSvc := music.NewService(
		store, mb, postersSvc, deezer, indexerSvc, dlManager,
		metadata.NewWikipedia(), deezer, mb, dispatcher, prober, removals,
	)
	var mail mailer.Sender
	if cfg.SMTP.Enabled() {
		mail = mailer.New()
	}
	bookSvc := book.NewService(
		store, bookMeta, postersSvc, indexerSvc, dlManager, dispatcher, mail,
		removals,
	)
	mediaServerSvc := mediaserver.New()
	// Nothing else creates the library roots — the importer only makes per-title
	// subfolders, so on a fresh install they'd first appear after an import that
	// bulk-import refuses to run until they exist.
	for _, p := range []string{cfg.Library.MoviePath, cfg.Library.SeriesPath} {
		if p == "" {
			continue
		}
		if err := library.MkdirLibraryDir(p); err != nil {
			dbClient.Close()
			return nil, fmt.Errorf("create library path %s: %w", p, err)
		}
	}
	libSvc := library.NewImportService()
	bulkImportSvc := bulkimport.NewService(
		store,
		tmdb,
		tvdb,
		libSvc,
		movieSvc,
		tvSvc,
		dispatcher,
		mb,
		musicSvc,
		bookMeta,
		bookSvc,
		bulkimport.WithProber(prober),
	)
	hygieneSvc := hygiene.New(store, tmdb, tvdb)
	if n, err := bulkImportSvc.AbortInflight(ctx); err != nil {
		slog.WarnContext(
			ctx,
			"bulk import: failed to abort inflight scans on boot",
			"error",
			err,
		)
	} else if n > 0 {
		slog.InfoContext(
			ctx,
			"bulk import: cleared inflight scans on boot",
			"aborted_count",
			n,
		)
	}
	musicSvc.ResumeHydration(ctx)
	deepLinker := mediaserver.NewDeepLinker(nil)
	renamer := movie.NewRenameService(store, dispatcher)
	seriesRenamer := tvshow.NewRenameService(store, dispatcher)
	backups := runner.New(ctx, runner.Config{
		DBPath: cfg.DatabasePath(),
		Dir:    dbbackup.Dir(cfg.DataDir),
		Keep:   func() int { return int(config.Get().Backup.Retention.Manual) },
		FreeSpace: func(dir string) (int64, bool) {
			u := sysinfo.DiskUsageFor(dir)
			if u == nil {
				return 0, false
			}
			return u.FreeBytes, true
		},
	})
	pathMigrations := pathmigrate.NewService(store)
	pathMigrations.WarnOnDrift(ctx)
	hygieneSvc.Probe = prober
	imp := importer.NewWorker(importer.Deps{
		DB:          store,
		Library:     libSvc,
		Download:    dlManager,
		MediaServer: dispatcher,
		Prober:      prober,
		Covers:      musicSvc,
		Albums:      musicSvc,
		Tagger:      musicSvc,
	})
	go imp.Start(ctx)

	transcoder := transcoding.NewWorker(transcoding.Deps{
		DB:          store,
		Prober:      prober,
		MediaServer: dispatcher,
		Download:    dlManager,
	})
	// The worker is always constructed — the REST surface answers off it and
	// off the config switch, not off whether it is running — but there is
	// nothing for it to do unless both binaries resolve, and one resolving
	// does not prove the other.
	if prober.FFmpegPath() == "" || !prober.Available() {
		slog.WarnContext(
			ctx,
			"transcoding worker idle: needs both ffmpeg and ffprobe",
			"ffmpeg.path",
			cfg.FFmpeg.Path,
			"ffmpeg.found",
			prober.FFmpegPath() != "",
			"ffprobe.found",
			prober.Available(),
		)
	} else {
		go transcoder.Start(ctx)
		if cfg.Transcoding.Enabled {
			version, err := prober.Version(ctx)
			if err != nil {
				slog.WarnContext(ctx, "could not read the ffmpeg version",
					"error", err,
				)
			} else {
				slog.InfoContext(ctx, "transcoding worker started",
					"ffmpeg.version", version,
					"max_concurrent", cfg.Transcoding.MaxConcurrent,
				)
			}
		}
	}

	// 4. Create auth service
	authSvc, err := auth.New(store)
	if err != nil {
		dbClient.Close()
		return nil, fmt.Errorf("create auth service: %w", err)
	}

	// 5. Bootstrap seed admin (no-op once any user exists).
	if err := authSvc.BootstrapSeedAdmin(ctx); err != nil {
		dbClient.Close()
		return nil, fmt.Errorf("bootstrap seed admin: %w", err)
	}

	// 6. Initialize OIDC providers (a failed discovery is logged and skipped).
	oidcMgr := auth.NewOIDCManager()
	oidcMgr.Init(ctx, config.PublicURL())

	// 7. Login/register rate limiter: 5 attempts per 15 minutes per IP.
	limiter := auth.NewLimiter(5, 15*time.Minute)

	// 8. Middleware
	// The scheduler is built ahead of the extension manager, whose library
	// scan service runs the drift-check job through it.
	sched := scheduler.New(scheduler.WithStateHook(jobsstate.NewHook(dbClient)))
	reqSvc := request.NewService(
		store,
		movieSvc,
		tvSvc,
		artistRequestAdder{svc: musicSvc, store: store},
		albumRequestMonitor{svc: musicSvc, store: store},
		bookRequestAdder{svc: bookSvc, client: dbClient},
		mb,
	)
	extMgr := extension.NewManager(
		cfg.DataDir,
		cfg.DatabasePath(),
		prober,
		libraryScanner{client: dbClient, jobs: sched},
		musicRequests{client: dbClient, music: musicSvc, requests: reqSvc},
	)
	apiLimiter := apiFailureLimiter()
	authMW := middleware.NewAuth(
		authSvc,
		apiLimiter,
		authExcludePaths,
		extMgr.SelfAuthenticated,
	)
	startExtensions(ctx, dbClient, extMgr)
	// After the library hooks, so an import it starts reaches the extensions,
	// and off the boot path: each record costs a stat of its save path, and an
	// audio hold a probe of each file it names, which a stalled network mount
	// would hold for minutes.
	go func() {
		defer observability.RecoverPanic(ctx, "held import re-verify", nil)
		err := imp.ReverifyAfterUpgrade(ctx, buildinfo.ID())
		if err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "re-verifying held imports failed", "error", err)
		}
	}()

	missingSearcher := rss.NewMissingSearcher(store, indexerSvc, dlManager)
	feedScanner := rss.NewFeedScanner(
		store,
		indexerSvc,
		dlManager,
		musicSvc,
		bookSvc,
		prober,
	)

	tvMissing := rss.NewEpisodeMissingSearcher(store, indexerSvc, dlManager)
	tvFeedScanner := rss.NewTVFeedScanner(store, indexerSvc, dlManager)

	failoverSvc := failover.New(
		store,
		dlManager.(download.Replacer),
		failover.Searchers{
			Movies: missingSearcher, Series: tvMissing,
			Music: musicSvc, Books: bookSvc,
		},
	)

	// currentInterval is the interval a job runs at now, which an admin may
	// have changed since boot; d is the one it was registered with.
	currentInterval := func(name string, d time.Duration) time.Duration {
		if info, err := sched.Get(name); err == nil {
			return info.Interval
		}
		return d
	}
	jobsToRegister := []struct {
		name     string
		interval string
		fn       func(d time.Duration) scheduler.JobFunc
	}{
		{
			"download-monitor",
			cfg.Schedule.DownloadMonitor,
			func(time.Duration) scheduler.JobFunc {
				return jobs.DownloadMonitor(
					dlManager,
					dlManager.(download.SeedReaper),
					dlManager.(download.Adopter),
					imp,
				)
			},
		},
		{
			"import-scan",
			cfg.Schedule.ImportScan,
			func(time.Duration) scheduler.JobFunc { return imp.Scan },
		},
		{
			"movie-rss-sync",
			cfg.Schedule.MovieRSSSync,
			func(time.Duration) scheduler.JobFunc { return jobs.RSSFeed(feedScanner) },
		},
		{
			"movie-missing-search",
			cfg.Schedule.MovieMissingSearch,
			func(time.Duration) scheduler.JobFunc { return jobs.MissingSearch(missingSearcher) },
		},
		{
			"movie-metadata-refresh",
			cfg.Schedule.MovieMetadataRefresh,
			func(time.Duration) scheduler.JobFunc { return jobs.MetadataRefresh(movieSvc) },
		},
		{
			"music-missing-search",
			cfg.Schedule.MusicMissingSearch,
			func(time.Duration) scheduler.JobFunc {
				return jobs.MissingSearch(jobs.RunnerFunc(musicSvc.SearchMissing))
			},
		},
		{
			"music-metadata-refresh",
			cfg.Schedule.MusicMetadataRefresh,
			func(time.Duration) scheduler.JobFunc { return jobs.MetadataRefresh(musicSvc) },
		},
		{
			"book-missing-search",
			cfg.Schedule.BookMissingSearch,
			func(time.Duration) scheduler.JobFunc {
				return jobs.MissingSearch(jobs.RunnerFunc(bookSvc.SearchMissing))
			},
		},
		{
			"book-metadata-refresh",
			cfg.Schedule.BookMetadataRefresh,
			func(time.Duration) scheduler.JobFunc { return jobs.MetadataRefresh(bookSvc) },
		},
		{
			"tv-missing-search",
			cfg.Schedule.TVMissingSearch,
			func(time.Duration) scheduler.JobFunc { return jobs.MissingSearch(tvMissing) },
		},
		{
			"tv-rss-sync",
			cfg.Schedule.TVRSSSync,
			func(time.Duration) scheduler.JobFunc { return jobs.RSSFeed(tvFeedScanner) },
		},
		{
			"tv-metadata-refresh",
			cfg.Schedule.TVMetadataRefresh,
			func(time.Duration) scheduler.JobFunc { return jobs.TVMetadataRefresh(tvSvc) },
		},
		{
			"cleanup",
			cfg.Schedule.Cleanup,
			func(time.Duration) scheduler.JobFunc { return jobs.Cleanup(dlManager.(download.Cleaner)) },
		},
		{
			"movie-orphan-scan",
			cfg.Schedule.MovieOrphanScan,
			func(time.Duration) scheduler.JobFunc { return jobs.OrphanScan(hygieneSvc) },
		},
		{
			"tv-orphan-scan",
			cfg.Schedule.TVOrphanScan,
			func(time.Duration) scheduler.JobFunc { return jobs.SeriesOrphanScan(hygieneSvc) },
		},
		{
			"drift-check",
			cfg.Schedule.DriftCheck,
			// The grace window is the interval times the grace ticks, so it has
			// to be the interval the job runs at now, not the one it booted with.
			func(d time.Duration) scheduler.JobFunc {
				return func(ctx context.Context) error {
					return jobs.DriftCheck(
						hygieneSvc,
						currentInterval("drift-check", d),
					)(
						ctx,
					)
				}
			},
		},
		{
			"media-probe",
			cfg.Schedule.MediaProbe,
			func(time.Duration) scheduler.JobFunc { return jobs.MediaProbe(hygieneSvc) },
		},
		{
			"cardigann-update",
			cfg.Schedule.CardigannUpdate,
			func(time.Duration) scheduler.JobFunc { return jobs.CardigannUpdate() },
		},
		{
			"file-selection",
			cfg.Schedule.FileSelection,
			func(time.Duration) scheduler.JobFunc {
				return jobs.FileSelection(dlManager.(download.SelectionResolver))
			},
		},
		{
			"music-tag-sync",
			cfg.Schedule.MusicTagSync,
			func(time.Duration) scheduler.JobFunc { return musicSvc.SyncTags },
		},
		{
			"database-backup",
			cfg.Schedule.DatabaseBackup,
			func(d time.Duration) scheduler.JobFunc {
				return jobs.DatabaseBackup(
					cfg.DatabasePath(),
					dbbackup.Dir(cfg.DataDir),
					func() time.Duration { return currentInterval("database-backup", d) },
					extMgr.DataPaths,
				)
			},
		},
	}
	for _, j := range jobsToRegister {
		d, err := time.ParseDuration(j.interval)
		if err != nil {
			dbClient.Close()
			return nil, fmt.Errorf("parse %s interval: %w", j.name, err)
		}
		sched.Register(j.name, d, j.fn(d))
	}
	// Each tick would otherwise hold its step back for up to its interval: a
	// finished download reading as downloading before the import starts, a
	// magnet's selection waiting with its files already known. A grab kicks
	// the selection pass too, since a magnet's files can be known before its
	// record is written.
	dlManager.(download.SelectionNotifier).OnSelectionPending(func() {
		sched.Kick("file-selection")
	})
	if torrentEngine != nil {
		torrentEngine.OnCompleted(func(string) { sched.Kick("download-monitor") })
		torrentEngine.OnFilesKnown(func(string) { sched.Kick("file-selection") })
	}

	sched.Register(
		"purge-sessions",
		time.Hour,
		jobs.PurgeSessions(authSvc),
		scheduler.WithSystem(),
	)
	sched.Register(
		"purge-api-keys",
		time.Hour,
		jobs.PurgeAPIKeys(authSvc),
		scheduler.WithSystem(),
	)
	// Purged even while OAuth is off: the rows outlive the setting.
	oauthSvc := oauth.NewService(
		store, oauth.NewClientResolver(oauth.GuardedHTTPClient()),
	)
	sched.Register(
		"purge-oauth-grants",
		time.Hour,
		jobs.PurgeOAuthGrants(oauthSvc),
		scheduler.WithSystem(),
	)
	if _, on := oauth.Issuer(); !on {
		oauthSvc = nil
		if cfg.MCP.Enabled {
			slog.InfoContext(ctx, "assistants can only connect to /mcp with an "+
				"API key: signing in needs an https public URL without a path",
				"public_url", config.PublicURL())
		}
	}
	sched.Register(
		"extension-cache-sweep",
		time.Hour,
		extMgr.SweepCaches,
		scheduler.WithSystem(),
	)
	purgeUploads := jobs.PurgeUploads(store)
	sched.Register(
		"purge-uploads",
		time.Hour,
		purgeUploads,
		scheduler.WithSystem(),
	)
	if err := purgeUploads(ctx); err != nil {
		slog.WarnContext(ctx, "boot upload sweep failed", "error", err)
	}
	sched.Register(
		"title-removals",
		time.Minute,
		removals.Run,
		scheduler.WithSystem(),
	)
	// Apart from the monitor, whose pass it would hold up: replacing a
	// download searches every indexer.
	sched.Register(
		"stalled-downloads",
		time.Minute,
		failoverSvc.Run,
		scheduler.WithSystem(),
	)
	// What a process that died after a title's delete still owes. Off the
	// boot path: the builtin engine answers only once its restore is done.
	removals.Start(ctx)

	if err := jobsstate.Seed(ctx, dbClient, sched.List()); err != nil {
		dbClient.Close()
		return nil, fmt.Errorf("seed scheduled_job rows: %w", err)
	}
	paused, err := jobsstate.PausedNames(ctx, dbClient)
	if err != nil {
		dbClient.Close()
		return nil, fmt.Errorf("load paused job names: %w", err)
	}
	for _, name := range paused {
		if err := sched.Pause(name); err != nil {
			slog.WarnContext(ctx, "could not re-pause job from DB state",
				"job", name, "error", err)
		}
	}

	// 10. HTTP access logger (nil when disabled). Mounted as outermost
	//     middleware so every request — including 404s and panics — is
	//     accounted for.
	httpLogger, err := observability.NewHTTPLogger(cfg.Log.HTTP)
	if err != nil {
		dbClient.Close()
		return nil, fmt.Errorf("http access logger: %w", err)
	}

	var torrentsAPI bittorrent.Manager
	if torrentEngine != nil {
		torrentsAPI = torrentEngine
	}

	// 11. HTTP server
	srv := New(Config{
		DB:              store,
		Ent:             dbClient,
		Movies:          movieSvc,
		Metadata:        tmdb,
		Indexers:        indexerSvc,
		Downloads:       dlManager,
		Replacer:        failoverSvc,
		MediaServers:    mediaServerSvc,
		ExtensionHost:   extMgr,
		RefreshStatus:   dispatcher,
		DeepLinker:      deepLinker,
		Renamer:         renamer,
		SeriesRenamer:   seriesRenamer,
		MusicRenamer:    music.NewRenamer(store, dispatcher),
		Auth:            authSvc,
		Limiter:         limiter,
		OIDC:            oidcMgr,
		Scheduler:       sched,
		BulkImports:     bulkImportSvc,
		MissingSearcher: missingSearcher,
		TVShows:         tvSvc,
		Requests:        reqSvc,
		TVSearcher:      tvMissing,
		MetadataTV:      tvdb,
		Posters:         postersSvc,
		LookupArt:       lookupArt,
		Torrents:        torrentsAPI,
		PathMigrations:  pathMigrations,
		Hygiene:         hygieneSvc,
		Backups:         backups,
		BackupDir:       dbbackup.Dir(cfg.DataDir),
		Importer:        imp,
		TrackPlans:      imp,
		Reverifier:      imp,
		Prober:          prober,
		Transcoder:      transcoder,
		OAuth:           oauthSvc,
		APILimiter:      apiLimiter,
		Music:           musicSvc,
		Books:           bookSvc,
		MetadataBook:    bookMeta,
		MetadataMusic:   mb,
		Hardcover:       hardcoverHealth,
		AuthMiddleware:  authMW,
		Extensions: extMgr.Middleware(
			bookFiles{client: dbClient},
			postersSvc,
			lookupArt,
		),
		HTTPLog: httpLogger.Middleware(httpAccessSkip),
	})

	return &App{
		Server:     srv,
		Scheduler:  sched,
		DB:         dbClient,
		Store:      store,
		Auth:       authSvc,
		Downloads:  dlManager,
		Importer:   imp,
		HTTPLogger: httpLogger,
		Torrents:   torrentEngine,
		Extensions: extMgr,

		MediaServers: dispatcher,
	}, nil
}

// apiFailureLimiter returns the budget /api/v1 credential failures are metered
// against, per client address. It is separate from the login limiter so a
// browser fumbling a password cannot throttle the same operator's API client,
// and wider than it because one expired session fires every query on the page
// at once and each of those 401s is charged.
//
// The hidden auth.api_failure_limit key overrides the count, and 0 turns
// metering off entirely (e2e seam). The sweep that asserts all 131 API routes
// refuse an anonymous caller is, by construction, exactly the traffic this
// limiter exists to stop: metered, it would prove the limiter works and stop
// proving what it was written to prove. No default and no schema entry, so an
// install can only run on the value below.
func apiFailureLimiter() auth.Limiter {
	limit := uint64(20)
	if raw := config.HiddenString("auth.api_failure_limit"); raw != "" {
		parsed, err := strconv.ParseUint(raw, 10, 8)
		if err == nil {
			limit = parsed
		}
	}
	if limit == 0 {
		return nil
	}
	return auth.NewLimiter(uint8(limit), 15*time.Minute)
}

// ensureSessionSecret leaves the config singleton holding a JWT signing
// secret. A configured one is used as it is: config.Load already refused one
// it could not accept.
//
// With nothing configured it generates one and tries to persist it to the
// backing config file so sessions survive restarts. If persistence fails (no
// backing file in tests, read-only mount in compose/k8s), it falls back to an
// in-memory secret and warns — sessions will then reset every restart, which
// is preferable to refusing to boot.
func ensureSessionSecret(ctx context.Context) error {
	cfg := config.Get()
	if config.SecretValue(
		cfg.Auth.SessionSecret,
		cfg.Auth.SessionSecretFile,
	) != "" {
		return nil
	}
	secret, err := generateSessionSecret()
	if err != nil {
		return fmt.Errorf("generate session secret: %w", err)
	}
	if err := config.Update(ctx, func(c *config.Config) error {
		c.Auth.SessionSecret = secret
		return nil
	}); err != nil {
		if errors.Is(err, config.ErrNoPath) ||
			errors.Is(err, config.ErrReadOnly) {
			slog.WarnContext(
				ctx,
				"session secret not persisted (read-only or no backing file) — set auth.session_secret to keep sessions across restarts",
			)
		} else {
			slog.WarnContext(
				ctx,
				"could not persist generated session secret — sessions will not survive restart",
				"error",
				err,
			)
		}
		cfg.Auth.SessionSecret = secret
		return nil
	}
	slog.InfoContext(ctx, "generated and persisted new session secret")
	return nil
}

// generateSessionSecret returns 64 bytes of crypto/rand encoded as base64.
func generateSessionSecret() (string, error) {
	b := make([]byte, 64)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

var authExcludePaths = []string{
	"/health",
	"/api/docs",
	"/api/v1/openapi.yaml",
	"/static/",
	"/login",
	"/register",
	"/auth/login",
	"/auth/register",
	"/auth/config",
	"/auth/invite/",
	"/auth/oidc/",
	// These three check their own credentials, and answer what a client
	// expects of them where the login redirect would stop it.
	"/mcp",
	"/oauth/token",
	"/.well-known/",
}
