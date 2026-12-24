// Package pathmigrate re-roots a library: it rewrites every stored path under
// one root prefix to sit under a new one, optionally moving the files as it
// goes. Backs the "library path migration" action in advanced settings.
package pathmigrate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/roothealth"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

var (
	tracer = otel.Tracer(
		"github.com/datahearth/streamline/internal/library/pathmigrate",
	)
	meter = otel.Meter(
		"github.com/datahearth/streamline/internal/library/pathmigrate",
	)

	runs = otelx.Must(meter.Int64Counter(
		"streamline.library.pathmigrate.runs",
		metric.WithDescription("Library path migrations by outcome"),
	))
	filesMoved = otelx.Must(meter.Int64Counter(
		"streamline.library.pathmigrate.files_moved",
		metric.WithDescription("Files relocated by a library path migration"),
	))
)

// Root names the configured library root a migration targets.
type Root string

const (
	RootMovies     Root = "movies"
	RootSeries     Root = "series"
	RootDownloads  Root = "downloads"
	RootMusic      Root = "music"
	RootEbooks     Root = "ebooks"
	RootAudiobooks Root = "audiobooks"
)

// sampleLimit caps how many rewrites Preview returns so a 50k-file library
// doesn't ship 50k strings to the browser just to show what will happen.
const sampleLimit = 20

var (
	ErrMigrationRunning = errors.New("a path migration is already running")
	ErrInvalidPath      = errors.New(
		"both paths must be absolute and different",
	)
	// ErrMoveUnsupported guards the roots that can only be re-pointed. Download
	// rows point at torrent data the download client still owns, and moving it
	// breaks seeding. The run loop moves only files with rows, so on the music
	// and book roots it would leave .lrc lyrics and cover art behind, and it
	// does not take library.LockAlbumFiles.
	ErrMoveUnsupported = errors.New(
		"moving files is not supported for this root; move them yourself and re-point it",
	)
	ErrUnknownRoot = errors.New("unknown library root")
	// ErrAllSkipped ends a run that found rows under From but none of their
	// files: re-pointing the root then would take a working library offline.
	ErrAllSkipped = errors.New(
		"no file was found where expected; the root was left where it was",
	)
)

// Params describes one migration. From defaults to the root's currently
// configured value, which is the normal case — the operator only types where
// the library moved to.
type Params struct {
	Root      Root
	From      string
	To        string
	MoveFiles bool
}

// Rewrite is a single stored path and where it will end up.
type Rewrite struct {
	From string
	To   string
}

// RootState is one configured root, how much of the library is stored under
// it, and how much exists for that root's media type at all. Tracked == 0
// only means the config drifted when Total > 0 — an idle download queue is
// legitimately empty, and so is a fresh library. Tracked between the two is a
// root some of whose files are stored elsewhere.
type RootState struct {
	Root    Root
	Path    string
	Tracked int
	Total   int
}

// Preview is the dry run: what Start would do, without doing it. Skipped
// counts rows whose file isn't where the migration expects it (source missing
// in move mode, destination missing otherwise) — those rows are left alone.
type Preview struct {
	Root    Root
	From    string
	To      string
	Total   int
	Skipped int
	Samples []Rewrite
	CanMove bool
}

// Status is the live (or last) run. Only one migration runs at a time, so a
// single value covers the whole server.
type Status struct {
	Running    bool
	Root       Root
	From       string
	To         string
	MoveFiles  bool
	Total      int
	Done       int
	Skipped    int
	Current    string
	Error      string
	StartedAt  time.Time
	FinishedAt time.Time
}

type Service struct {
	store  db.Store
	mu     sync.Mutex
	status Status
}

func NewService(store db.Store) *Service {
	return &Service{store: store}
}

func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Roots reports each configured root together with how many stored paths
// currently sit under it. Tracked == 0 on a non-empty library means the config
// and the database disagree — the root was re-pointed without the stored paths
// following — and the operator has to name the old prefix by hand, because
// nothing on the server still knows it.
func (s *Service) Roots(ctx context.Context) ([]RootState, error) {
	ctx, span := tracer.Start(ctx, "pathmigrate.roots")
	defer span.End()

	roots := []Root{
		RootMovies, RootSeries, RootDownloads, RootMusic, RootEbooks, RootAudiobooks,
	}
	out := make([]RootState, 0, len(roots))
	for _, r := range roots {
		path, err := currentRoot(r)
		if err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		path = filepath.Clean(path)
		// Counting through collect keeps the "what counts as under this root"
		// rule in exactly one place; the rewrites it builds are discarded.
		tracked, err := s.collect(ctx, Params{Root: r, From: path, To: path})
		if err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		total, err := s.countAll(ctx, r)
		if err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		out = append(out, RootState{
			Root:    r,
			Path:    path,
			Tracked: len(tracked),
			Total:   total,
		})
	}
	return out, nil
}

// countAll returns how many rows exist for a root's media type regardless of
// where they are stored. media_files is shared by movies and episodes, so it
// is split by owner rather than counted whole.
func (s *Service) countAll(ctx context.Context, r Root) (int, error) {
	switch r {
	case RootMovies:
		return s.store.CountMovieMediaFiles(ctx)
	case RootSeries:
		return s.store.CountEpisodeMediaFiles(ctx)
	case RootDownloads:
		// Live rows only: terminal records (completed, failed, dismissed
		// adoption tombstones) keep their creation-time save_path forever, so
		// counting them keeps WarnOnDrift firing long after the root
		// legitimately moved and nothing reads those paths anymore.
		records, err := s.store.CountLiveDownloadRecords(ctx)
		if err != nil {
			return 0, err
		}
		sessions, err := s.store.CountTorrentSessions(ctx)
		if err != nil {
			return 0, err
		}
		return records + sessions, nil
	case RootMusic, RootEbooks, RootAudiobooks:
		return s.store.CountRootFiles(ctx, db.LibraryRoot(r))
	}
	return 0, ErrUnknownRoot
}

func (s *Service) Preview(ctx context.Context, p Params) (Preview, error) {
	ctx, span := tracer.Start(ctx, "pathmigrate.preview")
	defer span.End()

	p, err := s.resolve(p)
	if err != nil {
		return Preview{}, otelx.RecordSpanError(span, err)
	}
	targets, err := s.collect(ctx, p)
	if err != nil {
		return Preview{}, otelx.RecordSpanError(span, err)
	}

	out := Preview{
		Root:    p.Root,
		From:    p.From,
		To:      p.To,
		Total:   len(targets),
		CanMove: canMove(p.Root),
	}
	for _, t := range targets {
		if !t.missing && !onDisk(t, p.MoveFiles) {
			out.Skipped++
		}
		if len(out.Samples) < sampleLimit {
			out.Samples = append(out.Samples, Rewrite{From: t.from, To: t.to})
		}
	}
	span.SetAttributes(
		attribute.Int("migration.total", out.Total),
		attribute.Int("migration.skipped", out.Skipped),
	)
	return out, nil
}

// Start validates, snapshots the affected rows, and runs the migration in the
// background. The originating request returns immediately; progress is polled
// through Status.
func (s *Service) Start(ctx context.Context, p Params) (Status, error) {
	ctx, span := tracer.Start(ctx, "pathmigrate.start")
	defer span.End()

	p, err := s.resolve(p)
	if err != nil {
		return Status{}, otelx.RecordSpanError(span, err)
	}
	targets, err := s.collect(ctx, p)
	if err != nil {
		return Status{}, otelx.RecordSpanError(span, err)
	}

	s.mu.Lock()
	if s.status.Running {
		s.mu.Unlock()
		return Status{}, otelx.RecordSpanError(span, ErrMigrationRunning)
	}
	s.status = Status{
		Running:   true,
		Root:      p.Root,
		From:      p.From,
		To:        p.To,
		MoveFiles: p.MoveFiles,
		Total:     len(targets),
		StartedAt: time.Now(),
	}
	out := s.status
	s.mu.Unlock()

	slog.InfoContext(ctx, "library path migration started",
		"migration.root", p.Root, "migration.from", p.From,
		"migration.to", p.To, "migration.move_files", p.MoveFiles,
		"migration.total", len(targets))

	// Held from here, not from inside the goroutine: a rename asked for in
	// between would otherwise slip in ahead of the first move.
	moved := roothealth.Moving(db.LibraryRoot(p.Root))
	go s.run(context.WithoutCancel(ctx), p, targets, moved)
	return out, nil
}

func (s *Service) run(
	ctx context.Context, p Params, targets []target, moved func(),
) {
	defer moved()
	// A panic here must not take the process down mid-migration, nor leave the
	// status "running" and the root held for good.
	defer observability.RecoverPanic(ctx, "library path migration", func() {
		s.finish(ctx, errors.New("the migration stopped on an internal error"))
	})
	ctx, span := tracer.Start(ctx, "pathmigrate.run",
		trace.WithAttributes(attribute.String("migration.root", string(p.Root))))
	defer span.End()

	var runErr error
	skipped := 0
	for _, t := range targets {
		s.progress(t.from)
		present := onDisk(t, p.MoveFiles)
		if !present && !t.missing {
			s.skip()
			skipped++
			continue
		}
		if p.MoveFiles && present {
			if err := library.MoveFile(ctx, t.from, t.to); err != nil {
				runErr = fmt.Errorf("move %s → %s: %w", t.from, t.to, err)
				break
			}
		}
		if err := t.save(ctx, t.to); err != nil {
			runErr = fmt.Errorf("persist %s: %w", t.to, err)
			break
		}
		s.advance()
	}
	switch {
	case runErr != nil:
	case len(targets) > 0 && skipped == len(targets):
		runErr = ErrAllSkipped
	default:
		if runErr = s.persistRoot(ctx, p); runErr == nil {
			s.followRemovals(ctx, p)
		}
	}
	if runErr != nil {
		runErr = otelx.RecordSpanError(span, runErr)
	}
	s.finish(ctx, runErr)
}

// followRemovals takes the files deleted titles still owe a removal along to
// the new root: left on the old path they would lie outside every library root,
// where nothing is ever deleted. A failure is logged and does not fail the
// migration, whose own files have moved.
func (s *Service) followRemovals(ctx context.Context, p Params) {
	if p.Root == RootDownloads {
		return
	}
	rows, err := s.store.ListFileRemovalsByPathPrefix(ctx, p.From)
	if err != nil {
		slog.WarnContext(ctx, "could not move pending file removals to the new root",
			"migration.root", p.Root, "error", err)
		return
	}
	for _, r := range rows {
		if !under(r.Path, p.From) {
			continue
		}
		t := target{from: r.Path, to: rewrite(r.Path, p.From, p.To)}
		if stayed := onDisk(t, true) && !onDisk(t, false); stayed && p.MoveFiles {
			err = library.MoveFile(ctx, t.from, t.to)
		} else if stayed {
			// Left behind by whoever moved the library. A row on the new path
			// would find nothing there and read as done.
			continue
		}
		if err == nil {
			err = s.store.UpdateFileRemovalPath(ctx, r.ID, t.to)
		}
		if err != nil {
			slog.WarnContext(
				ctx,
				"could not move a pending file removal to the new root",
				"file.path",
				t.from,
				"file.target",
				t.to,
				"error",
				err,
			)
			err = nil
		}
	}
}

// closeReviewScans drops the open orphan reviews filed under the root's old
// path. Their entries name files by the prefix the migration has just emptied:
// no later scan would match them again, so each would open a second review of
// the same files under the new root beside the first, and committing one of the
// old entries acts on a path that holds nothing. The next orphan scan files
// what is still untracked afresh, under the new root.
func (s *Service) closeReviewScans(ctx context.Context, oldRoot string) {
	for {
		scan, err := s.store.FindOpenImportScanForSource(ctx, oldRoot)
		if err == nil {
			err = s.store.DeleteImportScan(ctx, scan.ID)
		}
		if err != nil {
			if !ent.IsNotFound(err) {
				slog.WarnContext(
					ctx,
					"could not close a review scan of the old root",
					"migration.root.path",
					oldRoot,
					"error",
					err,
				)
			}
			return
		}
	}
}

// persistRoot moves the configured root along with the rows, by applying the
// migration to the root itself rather than assuming the root *is* From. That
// keeps parent-prefix runs honest: migrating /mnt → /mnt/streamline leaves the
// movie root at /mnt/streamline/movies, not at /mnt/streamline.
//
// A root outside the migrated prefix is left alone — the operator moved a
// subtree, and the library still lives where it did. A read-only instance is
// configured externally: the operator has already edited the root themselves
// and only wants the stored paths fixed up, so ErrReadOnly is not a failure.
func (s *Service) persistRoot(ctx context.Context, p Params) error {
	root, err := currentRoot(p.Root)
	if err != nil {
		return err
	}
	root = filepath.Clean(root)
	if !under(root, p.From) {
		slog.InfoContext(
			ctx,
			"configured root sits outside the migrated prefix, left it untouched",
			"migration.root",
			p.Root,
			"migration.configured",
			root,
		)
		return nil
	}
	moved := rewrite(root, p.From, p.To)
	// Whatever becomes of the config below: the rows have moved, so what the
	// open reviews of this root name is no longer there.
	s.closeReviewScans(ctx, root)

	patch := config.LibraryPatch{}
	switch p.Root {
	case RootMovies:
		patch.MoviePath = &moved
	case RootSeries:
		patch.SeriesPath = &moved
	case RootDownloads:
		patch.DownloadPath = &moved
	case RootMusic:
		patch.MusicPath = &moved
	case RootEbooks:
		patch.EbookPath = &moved
	case RootAudiobooks:
		patch.AudiobookPath = &moved
	}
	if _, err := config.UpdateLibrary(ctx, patch); err != nil {
		if errors.Is(err, config.ErrReadOnly) {
			slog.InfoContext(ctx, "config is read-only, left the root untouched",
				"migration.root", p.Root, "migration.to", p.To)
			return nil
		}
		return fmt.Errorf("persist %s root: %w", p.Root, err)
	}
	return nil
}

// currentRoot returns the configured path for one root family.
func currentRoot(r Root) (string, error) {
	cfg := config.Get()
	switch r {
	case RootMovies:
		return cfg.Library.MoviePath, nil
	case RootSeries:
		return cfg.Library.SeriesPath, nil
	case RootDownloads:
		return cfg.Library.DownloadPath, nil
	case RootMusic:
		return cfg.Library.MusicPath, nil
	case RootEbooks:
		return cfg.Library.EbookPath, nil
	case RootAudiobooks:
		return cfg.Library.AudiobookPath, nil
	}
	return "", ErrUnknownRoot
}

func canMove(r Root) bool {
	return r == RootMovies || r == RootSeries
}

func (s *Service) resolve(p Params) (Params, error) {
	current, err := currentRoot(p.Root)
	if err != nil {
		return Params{}, err
	}
	if strings.TrimSpace(p.From) == "" {
		p.From = current
	}
	p.From = filepath.Clean(strings.TrimSpace(p.From))
	p.To = filepath.Clean(strings.TrimSpace(p.To))
	if !filepath.IsAbs(p.From) || !filepath.IsAbs(p.To) || p.From == p.To {
		return Params{}, ErrInvalidPath
	}
	if p.MoveFiles && !canMove(p.Root) {
		return Params{}, ErrMoveUnsupported
	}
	return p, nil
}

// target is one stored path plus the write that re-points its row. Carrying
// the write as a closure keeps the movie/series/download row kinds from
// leaking into the run loop.
type target struct {
	from string
	to   string
	// missing marks a file already known to be gone: its row follows the root
	// anyway, so the drift check looks for it where it would come back. Left on
	// the old path it could never heal.
	missing bool
	save    func(ctx context.Context, path string) error
}

func (s *Service) collect(ctx context.Context, p Params) ([]target, error) {
	if p.Root == RootDownloads {
		return s.collectDownloads(ctx, p)
	}
	files, err := s.store.ListMediaFilesByPathPrefix(ctx, p.From)
	if err != nil {
		return nil, err
	}
	out := make([]target, 0, len(files))
	for _, f := range files {
		if !under(f.Path, p.From) {
			continue
		}
		id := f.ID
		out = append(out, target{
			from:    f.Path,
			to:      rewrite(f.Path, p.From, p.To),
			missing: f.MissingSince != nil,
			save: func(ctx context.Context, path string) error {
				return s.store.UpdateMediaFilePath(ctx, id, path)
			},
		})
	}
	return out, nil
}

func (s *Service) collectDownloads(
	ctx context.Context,
	p Params,
) ([]target, error) {
	records, err := s.store.ListDownloadRecordsByPathPrefix(ctx, p.From)
	if err != nil {
		return nil, err
	}
	var out []target
	for _, r := range records {
		if !under(r.SavePath, p.From) {
			continue
		}
		id := r.ID
		out = append(out, target{
			from: r.SavePath,
			to:   rewrite(r.SavePath, p.From, p.To),
			save: func(ctx context.Context, path string) error {
				return s.store.SetDownloadRecordSavePath(ctx, id, path)
			},
		})
	}

	sessions, err := s.store.ListTorrentSessionsByPathPrefix(ctx, p.From)
	if err != nil {
		return nil, err
	}
	for _, sess := range sessions {
		if !under(sess.SavePath, p.From) {
			continue
		}
		hash := sess.InfoHash
		out = append(out, target{
			from: sess.SavePath,
			to:   rewrite(sess.SavePath, p.From, p.To),
			save: func(ctx context.Context, path string) error {
				return s.store.SetTorrentSessionSavePath(ctx, hash, path)
			},
		})
	}
	return out, nil
}

func (s *Service) progress(current string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.Current = current
}

func (s *Service) advance() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.Done++
}

func (s *Service) skip() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.Skipped++
}

func (s *Service) finish(ctx context.Context, err error) {
	s.mu.Lock()
	s.status.Running = false
	s.status.Current = ""
	s.status.FinishedAt = time.Now()
	if err != nil {
		s.status.Error = err.Error()
	}
	done, skipped := s.status.Done, s.status.Skipped
	s.mu.Unlock()

	if err != nil {
		runs.Add(ctx, 1, metric.WithAttributes(
			attribute.String("outcome", "failed"),
		))
		slog.ErrorContext(ctx, "library path migration failed",
			"error", err, "migration.done", done, "migration.skipped", skipped)
		return
	}
	// A rare, operator-triggered, whole-library file move. Without these
	// counters it reports only through logs and a Status struct someone has
	// to remember to poll, so a failed migration surfaces on no dashboard.
	runs.Add(ctx, 1, metric.WithAttributes(
		attribute.String("outcome", "completed"),
	))
	filesMoved.Add(ctx, int64(done))
	slog.InfoContext(ctx, "library path migration finished",
		"migration.done", done, "migration.skipped", skipped)
}

// onDisk reports whether the file this target expects is actually there: the
// source when the migration moves files, otherwise the destination the
// operator claims to have already moved it to. Rows that fail the check are
// skipped rather than re-pointed at a path with nothing behind it.
func onDisk(t target, moveFiles bool) bool {
	path := t.to
	if moveFiles {
		path = t.from
	}
	_, err := os.Stat(path)
	return err == nil
}

// under keeps /media/movies from claiming rows stored under /media/movies2:
// the SQL prefix filter is deliberately loose so an exact root match is still
// returned, and this narrows it to real descendants plus the root itself.
func under(path, root string) bool {
	return path == root ||
		strings.HasPrefix(path, root+string(filepath.Separator))
}

func rewrite(path, from, to string) string {
	if path == from {
		return to
	}
	rel := strings.TrimPrefix(path, from+string(filepath.Separator))
	return filepath.Join(to, rel)
}

// WarnOnDrift logs a CRITICAL line for every root whose stored paths all sit
// somewhere other than where the config now points, and a WARN for a root only
// part of whose paths do. Nothing else notices either situation, and the fix —
// POST /library/path-migration — is only reachable by an operator who knows
// to look. The consequence differs by root: a media
// root whose files cannot be reached is held offline by roothealth, while
// dangling download paths break importing instead.
func (s *Service) WarnOnDrift(ctx context.Context) {
	roots, err := s.Roots(ctx)
	if err != nil {
		slog.WarnContext(ctx, "could not check library paths against stored records",
			"error", err)
		return
	}
	for _, r := range roots {
		if r.Total == 0 || r.Tracked >= r.Total {
			continue
		}
		// Some under the root, some not: files adopted where they lay are
		// legitimately elsewhere, so this is a warning to look, not an outage.
		// Left unsaid, rows a re-point missed stay on the old prefix unnoticed.
		if r.Tracked > 0 {
			slog.WarnContext(
				ctx,
				"some stored paths sit outside their configured root",
				"library.root",
				string(r.Root),
				"library.path",
				r.Path,
				"records.outside",
				r.Total-r.Tracked,
				"records.total",
				r.Total,
				"remedy",
				"POST /api/v1/library/path-migration from their folder to this root, unless they belong there",
			)
			continue
		}
		msg := "library root does not match any stored path — held offline if those files cannot be reached"
		if r.Root == RootDownloads {
			msg = "download root does not match any stored path — downloads cannot import"
		}
		//nolint:sloglint // LogAttrs takes slog.Attr by API design
		slog.LogAttrs(ctx, observability.LevelCritical, msg,
			slog.String("library.root", string(r.Root)),
			slog.String("library.path", r.Path),
			slog.Int("records.total", r.Total),
			slog.String("remedy", "POST /api/v1/library/path-migration to re-root"),
		)
	}
}
