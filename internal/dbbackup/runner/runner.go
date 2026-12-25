// Package runner takes the manual backups asked for in the web UI: one at a
// time, in the background, with the last run kept in memory for the page to
// read. It sits beside dbbackup rather than in it because the migration runner
// imports dbbackup, which therefore cannot import observability.
package runner

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	"github.com/datahearth/streamline/internal/dbbackup"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

var tracer = otel.Tracer(
	"github.com/datahearth/streamline/internal/dbbackup/runner",
)

// SpaceMargin is what must stay free past the copy itself: the live database
// is usually on the same disk, and a backup filling it would fail its writes.
const SpaceMargin int64 = 100 << 20

// ErrRunning is returned by Start while a manual backup is being made.
var ErrRunning = errors.New("a backup is already being made")

// State is where a run is.
type State string

const (
	StateRunning   State = "running"
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
)

// Failure says why a run failed.
type Failure string

const (
	FailureNoSpace Failure = "no_space"
	FailureOther   Failure = "failed"
)

// Run is the live or last manual backup of this process.
type Run struct {
	State     State
	StartedAt time.Time
	// Written and Total are bytes; Total is an estimate, 0 until measured.
	Written int64
	Total   int64
	// Backup is the file a succeeded run made, Removed what the retention
	// deleted after it, newest first.
	Backup  *dbbackup.Backup
	Removed []dbbackup.Backup
	Failure Failure
	// Needed and Free are the two figures compared when the run was refused
	// for space before it began. A disk filling up during the copy leaves them
	// 0: what is free after the partial file is gone explains nothing.
	Needed int64
	Free   int64
}

// Config is what a Runner works on.
type Config struct {
	DBPath string
	Dir    string
	// Keep reads backup.retention.manual when a run ends.
	Keep func() int
	// FreeSpace is the free space of the disk holding a directory, false when
	// it cannot be read, which lets the run go ahead.
	FreeSpace func(dir string) (int64, bool)
}

// Runner makes manual backups.
type Runner struct {
	// life ends with the server and cancels the run in progress.
	life context.Context //nolint:containedctx // the server's lifetime, not a call's
	cfg  Config

	mu      sync.Mutex
	run     *Run
	partial string
}

// New returns a Runner whose runs are cancelled when life ends.
func New(life context.Context, cfg Config) *Runner {
	return &Runner{life: life, cfg: cfg}
}

// Current is the live or last run, nil when none was made since the start.
func (r *Runner) Current() *Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.run == nil {
		return nil
	}
	run := *r.run
	if run.State == StateRunning && r.partial != "" {
		if info, err := os.Stat(r.partial); err == nil {
			run.Written = min(info.Size(), run.Total)
		}
	}
	return &run
}

// Start begins a backup and returns at once; it carries on when ctx, the
// request's, ends. ErrRunning when one is being made already.
func (r *Runner) Start(ctx context.Context) (*Run, error) {
	if err := r.life.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	if r.run != nil && r.run.State == StateRunning {
		r.mu.Unlock()
		return nil, ErrRunning
	}
	r.run = &Run{State: StateRunning, StartedAt: time.Now().UTC()}
	r.partial = ""
	started := *r.run
	r.mu.Unlock()

	// The request's values, for the actor in the log lines, on the server's
	// lifetime.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(r.life, cancel)
	go func() {
		defer cancel()
		defer stop()
		defer observability.RecoverPanic(ctx, "manual database backup", func() {
			r.fail(FailureOther, 0, 0)
		})
		r.work(ctx)
	}()
	return &started, nil
}

func (r *Runner) work(ctx context.Context) {
	ctx, span := tracer.Start(ctx, "dbbackup.manual")
	defer span.End()

	total, err := dbbackup.EstimateSize(ctx, r.cfg.DBPath)
	if err != nil {
		r.failed(ctx, otelx.RecordSpanError(span, err))
		return
	}
	r.mu.Lock()
	r.run.Total = total
	r.mu.Unlock()

	needed := total + SpaceMargin
	if free, ok := r.freeSpace(); ok && free < needed {
		_ = otelx.RecordSpanError(span, errors.New("not enough free space"))
		slog.WarnContext(
			ctx,
			"manual database backup refused: not enough free space",
			"backup.needed_bytes",
			needed,
			"backup.free_bytes",
			free,
		)
		r.fail(FailureNoSpace, needed, free)
		return
	}

	b, err := dbbackup.SnapshotFileProgress(
		ctx, r.cfg.DBPath, r.cfg.Dir, dbbackup.KindManual,
		func(partial string) {
			r.mu.Lock()
			r.partial = partial
			r.mu.Unlock()
		},
	)
	if err != nil {
		r.failed(ctx, otelx.RecordSpanError(span, err))
		return
	}
	span.SetAttributes(attribute.Int64("backup.size_bytes", b.Size))
	slog.InfoContext(ctx, "database backed up by hand",
		"backup.name", b.Name, "backup.size_bytes", b.Size)

	removed := r.prune(ctx)
	r.mu.Lock()
	r.run.State = StateSucceeded
	r.run.Written = b.Size
	r.run.Total = b.Size
	r.run.Backup = &b
	r.run.Removed = removed
	r.mu.Unlock()
}

// prune applies the retention and returns what it deleted. The backup is made
// by then, so a failure here is only logged.
func (r *Runner) prune(ctx context.Context) []dbbackup.Backup {
	before, err := dbbackup.List(r.cfg.Dir)
	if err != nil {
		slog.WarnContext(ctx, "could not list the backups to prune", "error", err)
		return nil
	}
	names, err := dbbackup.Prune(r.cfg.Dir, dbbackup.KindManual, r.cfg.Keep())
	if err != nil {
		slog.WarnContext(ctx, "could not prune old manual backups", "error", err)
	}
	if len(names) == 0 {
		return nil
	}
	slog.InfoContext(ctx, "pruned old manual backups", "removed", names)
	gone := make(map[string]bool, len(names))
	for _, n := range names {
		gone[n] = true
	}
	removed := make([]dbbackup.Backup, 0, len(names))
	for _, b := range before {
		if gone[b.Name] {
			removed = append(removed, b)
		}
	}
	return removed
}

// freeSpace reads the backups directory's disk, or its parent's before the
// first backup creates it.
func (r *Runner) freeSpace() (int64, bool) {
	if free, ok := r.cfg.FreeSpace(r.cfg.Dir); ok {
		return free, true
	}
	return r.cfg.FreeSpace(filepath.Dir(r.cfg.Dir))
}

func (r *Runner) failed(ctx context.Context, err error) {
	if r.life.Err() != nil {
		slog.InfoContext(ctx, "manual database backup stopped with the server")
	} else {
		slog.ErrorContext(ctx, "manual database backup failed", "error", err)
	}
	if dbbackup.IsDiskFull(err) {
		r.fail(FailureNoSpace, 0, 0)
		return
	}
	r.fail(FailureOther, 0, 0)
}

func (r *Runner) fail(why Failure, needed, free int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.run.State = StateFailed
	r.run.Failure = why
	r.run.Needed = needed
	r.run.Free = free
}
