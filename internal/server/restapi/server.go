// Package restapi holds the OpenAPI StrictServer implementation for the
// /api/v1/* surface. gen.go provides the generated router + types; the
// handler_*.go files implement StrictServerInterface methods on *Server.
package restapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/bittorrent"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/dbbackup/runner"
	"github.com/datahearth/streamline/internal/download"
	"github.com/datahearth/streamline/internal/extension"
	"github.com/datahearth/streamline/internal/ffmpeg"
	"github.com/datahearth/streamline/internal/importer"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/bulkimport"
	"github.com/datahearth/streamline/internal/library/hygiene"
	"github.com/datahearth/streamline/internal/library/pathmigrate"
	"github.com/datahearth/streamline/internal/library/roothealth"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/media/movie"
	"github.com/datahearth/streamline/internal/media/music"
	"github.com/datahearth/streamline/internal/media/tvshow"
	"github.com/datahearth/streamline/internal/mediaserver"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/request"
	"github.com/datahearth/streamline/internal/rss"
	"github.com/datahearth/streamline/internal/scheduler"
	"github.com/datahearth/streamline/internal/server/middleware"
	"github.com/datahearth/streamline/internal/transcoding"
	"github.com/go-chi/chi/v5"
)

// Server implements StrictServerInterface. Holds the service-layer deps
// used by the handler_*.go files in this package.
type Server struct {
	auth            auth.Manager
	movies          movie.Manager
	metadata        metadata.Provider
	indexers        indexer.Manager
	downloads       download.Downloader
	replacer        DownloadReplacer
	mediaServers    mediaserver.Manager
	extensions      *extension.Manager
	refreshStatus   mediaserver.RefreshStatuses
	scheduler       scheduler.Controller
	bulkImports     bulkimport.Manager
	missingSearcher *rss.MissingSearcher
	tvshows         tvshow.Manager
	tvSearcher      *rss.EpisodeMissingSearcher
	metadataTV      metadata.TVProvider
	music           music.Manager
	books           book.Manager
	metadataBook    metadata.BookProvider
	metadataMusic   metadata.MusicProvider
	deepLinker      *mediaserver.DeepLinker
	renamer         library.Renamer
	seriesRenamer   library.Renamer
	musicRenamer    library.Renamer
	requests        request.Manager
	torrents        bittorrent.Manager
	pathMigrations  *pathmigrate.Service
	hygiene         *hygiene.Service
	backups         *runner.Runner
	backupDir       string
	importer        importer.Enqueuer
	trackPlans      importer.TrackPlanner
	reverifier      importer.Reverifier
	store           db.Store
	ent             *ent.Client
	publicURL       string
	prober          ffmpeg.Prober
	hardcover       authRejecter
	// transcoder is nil in any composition that wired no worker; the
	// /transcoding/* handlers read that as the feature being off.
	transcoder *transcoding.Worker
	// seeding caches the import review's torrent listing.
	seeding seedingCache
}

// authRejecter is a provider that can report its credentials being refused.
type authRejecter interface{ AuthRejected() bool }

// DownloadReplacer replaces a download with another release of its title.
type DownloadReplacer interface {
	Replace(ctx context.Context, id uint32) (*ent.DownloadRecord, error)
}

// Deps is the dependency set required by restapi handlers.
type Deps struct {
	Auth         auth.Manager
	Movies       movie.Manager
	Metadata     metadata.Provider
	Indexers     indexer.Manager
	Downloads    download.Downloader
	Replacer     DownloadReplacer
	MediaServers mediaserver.Manager
	Extensions   *extension.Manager
	// RefreshStatus feeds each media server's last_refresh; nil leaves it
	// out.
	RefreshStatus   mediaserver.RefreshStatuses
	Scheduler       scheduler.Controller
	BulkImports     bulkimport.Manager
	MissingSearcher *rss.MissingSearcher
	TVShows         tvshow.Manager
	TVSearcher      *rss.EpisodeMissingSearcher
	MetadataTV      metadata.TVProvider
	Music           music.Manager
	Books           book.Manager
	MetadataBook    metadata.BookProvider
	MetadataMusic   metadata.MusicProvider
	DeepLinker      *mediaserver.DeepLinker
	Renamer         library.Renamer
	SeriesRenamer   library.Renamer
	MusicRenamer    library.Renamer
	Requests        request.Manager
	Torrents        bittorrent.Manager
	PathMigrations  *pathmigrate.Service
	Hygiene         *hygiene.Service
	Backups         *runner.Runner
	BackupDir       string
	Importer        importer.Enqueuer
	TrackPlans      importer.TrackPlanner
	Reverifier      importer.Reverifier
	Store           db.Store
	Ent             *ent.Client
	PublicURL       string
	Prober          ffmpeg.Prober
	Hardcover       authRejecter
	Transcoder      *transcoding.Worker
}

// New constructs a Server from the given Deps.
func New(d Deps) *Server {
	return &Server{
		auth:            d.Auth,
		movies:          d.Movies,
		metadata:        d.Metadata,
		indexers:        d.Indexers,
		downloads:       d.Downloads,
		replacer:        d.Replacer,
		mediaServers:    d.MediaServers,
		extensions:      d.Extensions,
		refreshStatus:   d.RefreshStatus,
		scheduler:       d.Scheduler,
		bulkImports:     d.BulkImports,
		missingSearcher: d.MissingSearcher,
		tvshows:         d.TVShows,
		tvSearcher:      d.TVSearcher,
		metadataTV:      d.MetadataTV,
		music:           d.Music,
		books:           d.Books,
		metadataBook:    d.MetadataBook,
		metadataMusic:   d.MetadataMusic,
		deepLinker:      d.DeepLinker,
		renamer:         d.Renamer,
		seriesRenamer:   d.SeriesRenamer,
		musicRenamer:    d.MusicRenamer,
		requests:        d.Requests,
		torrents:        d.Torrents,
		pathMigrations:  d.PathMigrations,
		hygiene:         d.Hygiene,
		backups:         d.Backups,
		backupDir:       d.BackupDir,
		importer:        d.Importer,
		trackPlans:      d.TrackPlans,
		reverifier:      d.Reverifier,
		store:           d.Store,
		ent:             d.Ent,
		publicURL:       d.PublicURL,
		prober:          d.Prober,
		hardcover:       d.Hardcover,
		transcoder:      d.Transcoder,
	}
}

// Mount wires the /api/v1/* routes onto r using the generated strict
// handler adapter, with the default-deny role guard (rbac.go) in front of
// every operation.
func Mount(r chi.Router, s *Server) {
	handler := NewStrictHandlerWithOptions(
		s,
		[]StrictMiddlewareFunc{dropAbandonedRead, roleGuard},
		StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  requestError,
			ResponseErrorHandlerFunc: responseError,
		},
	)
	HandlerWithOptions(handler, ChiServerOptions{
		BaseURL:    "/api/v1",
		BaseRouter: r,
		// Param-binding failures (e.g. ?page=70000 into a uint16) otherwise
		// fall back to the generated text/plain http.Error on an all-JSON API.
		ErrorHandlerFunc: func(
			w http.ResponseWriter,
			r *http.Request,
			err error,
		) {
			denyJSON(r.Context(), w, http.StatusBadRequest, paramErrMessage(err))
		},
	})
}

// requestError handles request decode failures. middleware.BodyLimit's
// MaxBytesReader tripping mid-decode (which the generated code wraps with %w)
// gets its 413; every other decode failure echoes as a 400 — echoing the
// decode/binding failure is echoing user input, not internal state — in the
// JSON error shape every other response on this API uses.
func requestError(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		if _, werr := w.Write(
			[]byte(middleware.BodyTooLargeJSON),
		); werr != nil {
			slog.ErrorContext(
				r.Context(), "body limit write failed", "error", werr,
			)
		}
		return
	}
	denyJSON(r.Context(), w, http.StatusBadRequest, err.Error())
}

// paramErrMessage keeps a binding failure's 400 body to the parameter's
// name: the raw error spells out the Go type the value failed to fit
// ("out of range for uint16"), which is internal detail, not API contract.
func paramErrMessage(err error) string {
	if e, ok := errors.AsType[*InvalidParamFormatError](err); ok {
		return fmt.Sprintf("invalid value for parameter %s", e.ParamName)
	}
	if e, ok := errors.AsType[*UnmarshalingParamError](err); ok {
		return fmt.Sprintf("invalid value for parameter %s", e.ParamName)
	}
	if e, ok := errors.AsType[*RequiredParamError](err); ok {
		return fmt.Sprintf("missing required parameter %s", e.ParamName)
	}
	return "invalid request parameters"
}

// statusClientClosedRequest is nginx's non-standard status for a request whose
// client hung up before the answer.
const statusClientClosedRequest = 499

// dropAbandonedRead answers a read whose client hung up through responseError,
// whatever the handler made of its cancelled query: most turn it into a 500.
// A write keeps its own answer, since it may have gone through.
func dropAbandonedRead(f StrictHandlerFunc, _ string) StrictHandlerFunc {
	return func(
		ctx context.Context,
		w http.ResponseWriter,
		r *http.Request,
		request any,
	) (any, error) {
		resp, err := f(ctx, w, r, request)
		if r.Method == http.MethodGet && errors.Is(ctx.Err(), context.Canceled) {
			return nil, ctx.Err()
		}
		return resp, err
	}
}

// responseError handles a handler returning a non-nil error. The generated
// default writes err.Error() as text/plain, which would hand the client the
// raw internal error; log it and return an opaque JSON 500 instead.
func responseError(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	// Not a server fault, and its message is what the SPA shows.
	if offline, ok := errors.AsType[*roothealth.OfflineError](err); ok {
		code := codeLibraryOffline
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		if encErr := json.NewEncoder(w).Encode(
			Error{Message: offline.Error(), Code: &code},
		); encErr != nil {
			slog.ErrorContext(ctx, "json encode failed", "error", encErr)
		}
		return
	}
	// Not a server fault either, and as temporary as the migration is.
	if moving, ok := errors.AsType[*roothealth.MovingError](err); ok {
		code := "library_moving"
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		if encErr := json.NewEncoder(w).Encode(
			Error{Message: moving.Error(), Code: &code},
		); encErr != nil {
			slog.ErrorContext(ctx, "json encode failed", "error", encErr)
		}
		return
	}
	// A request transition its status does not allow. The message says which
	// status the request is in.
	if errors.Is(err, request.ErrWrongState) {
		code := "request_state"
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		if encErr := json.NewEncoder(w).Encode(
			Error{Message: err.Error(), Code: &code},
		); encErr != nil {
			slog.ErrorContext(ctx, "json encode failed", "error", encErr)
		}
		return
	}
	if ue, ok := errors.AsType[*indexer.UnavailableError](err); ok {
		status := http.StatusBadGateway
		if ue.TimedOut() {
			status = http.StatusGatewayTimeout
		}
		slog.WarnContext(ctx, "release search: no indexer answered", "error", err)
		code := codeIndexersUnavailable
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if encErr := json.NewEncoder(w).Encode(
			Error{Message: ue.Error(), Code: &code},
		); encErr != nil {
			slog.ErrorContext(ctx, "json encode failed", "error", encErr)
		}
		return
	}
	if errors.Is(err, metadata.ErrUnavailable) {
		slog.WarnContext(ctx, "metadata provider unavailable", "error", err)
		code := codeProviderUnavailable
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		if encErr := json.NewEncoder(w).Encode(Error{
			Message: "MusicBrainz is not answering; try again shortly.",
			Code:    &code,
		}); encErr != nil {
			slog.ErrorContext(ctx, "json encode failed", "error", encErr)
		}
		return
	}
	// The caller left before the answer — the SPA aborts a search nobody is
	// waiting on — so there is nobody to answer and nothing went wrong here.
	// 499 is the access log's name for it.
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		slog.DebugContext(ctx, "client went away before the answer", "error", err)
		w.WriteHeader(statusClientClosedRequest)
		return
	}
	slog.ErrorContext(ctx, "api handler returned an error", "error", err)
	denyJSON(
		ctx,
		w,
		http.StatusInternalServerError,
		internalErrorMessage,
	)
}
