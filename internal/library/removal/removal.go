// Package removal deletes from disk what a title deleted with its files left
// there: its library files, and its torrents through their download clients.
//
// The title's delete transaction records what is owed (db.FileRemoval,
// db.TitleTorrentRemoval); this package works that list off right after the
// delete, at boot and every minute, until nothing is left on it. It would
// rather leave a file behind than delete one that is not the title's: a file
// goes only while it measures what it did when the title was deleted and no
// title in the library tracks its path.
package removal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/library/roothealth"
	"github.com/datahearth/streamline/internal/media/background"
	"github.com/datahearth/streamline/internal/mediaserver"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

var tracer = otel.Tracer(
	"github.com/datahearth/streamline/internal/library/removal",
)

// Store is what the removals read and settle.
type Store interface {
	ListFileRemovals(
		ctx context.Context,
		afterID uint32,
		limit int,
	) ([]*ent.FileRemoval, error)
	DeleteFileRemovals(ctx context.Context, ids []uint32) error
	ListMediaFilePathsFrom(ctx context.Context, prefix string) ([]string, error)
	PlacingSince(ctx context.Context, since time.Time) (bool, error)
}

// Torrents removes the torrents deleted titles still owe.
type Torrents interface {
	RemoveOwedTorrents(ctx context.Context) error
}

// Starter starts working off what a title delete has just recorded.
type Starter interface {
	Start(ctx context.Context)
}

// Service works off the removals deleted titles owe.
type Service struct {
	store    Store
	torrents Torrents
	ms       mediaserver.Refresher
	bg       background.Group

	// files and clients each serialise one half of a pass. They are apart so
	// that a download client that takes its whole timeout to answer never
	// holds the next title's files.
	files   sync.Mutex
	clients sync.Mutex

	// failing holds the last failure logged for each file, and held for each
	// root, under files: a pass runs every minute, and the same reason is
	// worth one warning.
	failing map[uint32]string
	held    map[db.LibraryRoot]string
}

// New returns a Service. ms may be nil, which refreshes no media server.
func New(store Store, torrents Torrents, ms mediaserver.Refresher) *Service {
	return &Service{
		store:    store,
		torrents: torrents,
		ms:       ms,
		failing:  map[uint32]string{},
		held:     map[db.LibraryRoot]string{},
	}
}

// Start runs a pass in the background, apart from the caller's cancellation.
func (s *Service) Start(ctx context.Context) {
	s.bg.Start(context.WithoutCancel(ctx), func(ctx context.Context) {
		defer observability.RecoverPanic(
			ctx, "removing a deleted title's files", nil,
		)
		if err := s.Run(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx,
				"removing deleted titles' files failed, will retry", "error", err)
		}
	})
}

// StopBackground cancels the passes Start began and waits for them.
func (s *Service) StopBackground() { s.bg.Stop() }

// Run is one pass over everything owed. What could not be removed stays owed
// and is no error; an error is a list that could not be read or settled.
func (s *Service) Run(ctx context.Context) error {
	return errors.Join(s.removeFiles(ctx), s.removeTorrents(ctx))
}

func (s *Service) removeTorrents(ctx context.Context) error {
	s.clients.Lock()
	defer s.clients.Unlock()
	return s.torrents.RemoveOwedTorrents(ctx)
}

// File is a tracked file and the library root it belongs to.
type File struct {
	Root db.LibraryRoot
	Path string
}

// Files pairs each row's path with root.
func Files(root db.LibraryRoot, rows ...*ent.MediaFile) []File {
	out := make([]File, 0, len(rows))
	for _, f := range rows {
		out = append(out, File{Root: root, Path: f.Path})
	}
	return out
}

type measured struct {
	identity *db.FileIdentity
	owed     bool
}

// Identify measures the files of a title about to be deleted and returns the
// lookup its delete transaction records them with. The files are read here,
// ahead of the transaction, since a slow volume would otherwise hold the
// database's one writer for every stat; the lookup itself reads only a path a
// rename has changed since.
//
// A file that cannot be read fails the delete before anything changes:
// without its measure nothing could tell it from another file later, so it
// would stay on disk with no title left to delete it from.
func Identify(ctx context.Context, files []File) (db.FileStat, error) {
	known := make(map[string]measured, len(files))
	for _, f := range files {
		m, err := measure(ctx, f.Root, f.Path)
		if err != nil {
			return nil, err
		}
		known[f.Path] = m
	}
	return func(
		root db.LibraryRoot,
		path string,
	) (*db.FileIdentity, bool, error) {
		m, ok := known[path]
		if !ok {
			var err error
			if m, err = measure(ctx, root, path); err != nil {
				return nil, false, err
			}
		}
		return m.identity, m.owed, nil
	}, nil
}

func measure(
	ctx context.Context,
	root db.LibraryRoot,
	path string,
) (measured, error) {
	if !insideRoot(path, roothealth.Path(root)) {
		// Error, not warn: the operator asked for the files and is about to
		// be told the title was removed, and this one is findable only here.
		slog.ErrorContext(ctx,
			"a deleted title's file lies outside its library root and stays on disk",
			"library.root", root, "file.path", path)
		return measured{}, nil
	}
	info, err := os.Lstat(path)
	switch {
	case gone(err):
		// A volume that went away since the caller checked reads the same.
		return measured{owed: true}, roothealth.Require(ctx, root)
	case err != nil:
		return measured{}, fmt.Errorf("measure %s: %w", path, err)
	case info.IsDir():
		slog.ErrorContext(ctx,
			"a deleted title's file is a folder and stays on disk",
			"library.root", root, "file.path", path)
		return measured{}, nil
	}
	return measured{
		identity: &db.FileIdentity{
			Size: info.Size(), MTime: info.ModTime().UnixNano(),
		},
		owed: true,
	}, nil
}

// insideRoot reports whether path lies strictly below root. An unset root
// holds nothing.
func insideRoot(path, root string) bool {
	return root != "" && library.PathUnderRoot(path, root) &&
		filepath.Clean(path) != filepath.Clean(root)
}

// gone reports a path that holds nothing, one whose folder is no folder
// included.
func gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// page bounds the files removed between two writes: each settles a page's
// rows at once, where one write per file would queue every other writer
// behind thousands of them.
const page = 100

// renameFile is os.Rename everywhere but in the specs, which use it to refuse
// a removal and to land an import in the middle of one.
var renameFile = os.Rename

var errRootEmpty = errors.New(
	"the library root is missing or empty, as an unmounted volume is",
)

func (s *Service) removeFiles(ctx context.Context) error {
	s.files.Lock()
	defer s.files.Unlock()
	ctx, span := tracer.Start(ctx, "removal.files")
	defer span.End()

	var afterID uint32
	var removed, left int
	defer func() {
		span.SetAttributes(
			attribute.Int("files.removed", removed),
			attribute.Int("files.left", left),
		)
	}()
	for {
		rows, err := s.store.ListFileRemovals(ctx, afterID, page)
		if err != nil {
			return otelx.RecordSpanError(span, err)
		}
		if len(rows) == 0 {
			return nil
		}
		afterID = rows[len(rows)-1].ID

		usable := s.usableRoots(ctx, rows)
		var settled []uint32
		changed := map[db.LibraryRoot][]string{}
		for _, row := range rows {
			root := db.LibraryRoot(row.Root)
			if ctx.Err() != nil || !usable[root] {
				left++
				continue
			}
			out, err := s.remove(ctx, row)
			if err != nil && ctx.Err() == nil {
				s.reportFailure(ctx, row, err)
			}
			if out == stillOwed {
				left++
				continue
			}
			settled = append(settled, row.ID)
			delete(s.failing, row.ID)
			if out == fileGone {
				removed++
				changed[root] = append(changed[root], row.Path)
			}
		}
		// Whatever becomes of the context: the files are gone by now.
		done := context.WithoutCancel(ctx)
		for root, paths := range changed {
			mediaserver.RefreshInBackground(
				done, s.ms, serverKind(root), roothealth.Path(root), paths...,
			)
		}
		if err := s.store.DeleteFileRemovals(done, settled); err != nil {
			return otelx.RecordSpanError(span, err)
		}
		if err := ctx.Err(); err != nil {
			return otelx.RecordSpanError(span, err)
		}
	}
}

// usableRoots says, for the roots of rows, whether their files may be deleted
// now, and logs a change of answer.
func (s *Service) usableRoots(
	ctx context.Context,
	rows []*ent.FileRemoval,
) map[db.LibraryRoot]bool {
	out := map[db.LibraryRoot]bool{}
	for _, row := range rows {
		root := db.LibraryRoot(row.Root)
		if _, ok := out[root]; ok {
			continue
		}
		err := roothealth.Require(ctx, root)
		out[root] = err == nil
		if err == nil {
			delete(s.held, root)
			continue
		}
		if s.held[root] != err.Error() {
			s.held[root] = err.Error()
			slog.WarnContext(ctx,
				"deleted titles' files wait for their library root",
				"library.root", root, "error", err)
		}
	}
	return out
}

func (s *Service) reportFailure(
	ctx context.Context,
	row *ent.FileRemoval,
	err error,
) {
	level := slog.LevelWarn
	if s.failing[row.ID] == err.Error() {
		level = slog.LevelDebug
	}
	s.failing[row.ID] = err.Error()
	slog.Log(ctx, level,
		"a deleted title's file could not be removed, will retry",
		"file.path", row.Path, "library.root", row.Root, "error", err)
}

type outcome uint8

const (
	// stillOwed leaves the row for the next pass.
	stillOwed outcome = iota
	// fileGone is a file deleted now, or found gone.
	fileGone
	// fileKept is a path that holds another file by now: nothing is owed.
	fileKept
)

// remove deletes the file row is for.
//
// The file is first renamed to a name only this row uses, and deleted under
// that one once the library is seen to have no claim on it. An import that
// finds the very file it would place already at its destination takes it as
// it is (a hardlink of the same torrent), so checking for a claim and then
// deleting in place could delete a file an import took in between, before its
// row was written. With the path empty nothing can take the file any more, and
// what took it before the rename still shows as an import under way or as a
// row: the file is then put back.
func (s *Service) remove(
	ctx context.Context,
	row *ent.FileRemoval,
) (outcome, error) {
	root := roothealth.Path(db.LibraryRoot(row.Root))
	if !insideRoot(row.Path, root) {
		return stillOwed, library.ErrOutsideRoot
	}
	aside := asidePath(row)

	at, err := os.Lstat(row.Path)
	if err != nil && !gone(err) {
		return stillOwed, err
	}
	occupied := err == nil
	// A pass that died between the rename and the delete left the file here.
	set, err := os.Lstat(aside)
	if err != nil && !gone(err) {
		return stillOwed, err
	}
	if err == nil {
		if !occupied {
			return s.deleteAside(ctx, row, aside, root)
		}
		if !same(set, row) {
			return kept(ctx, row, "another file sits at "+aside)
		}
		// The path was taken again meanwhile, by whatever at is.
		if err := os.Remove(aside); err != nil && !gone(err) {
			return stillOwed, err
		}
	}

	switch {
	case !occupied && row.Mtime != nil:
		// Nothing there is also what an unmounted volume shows, and with no
		// other file tracked on it roothealth cannot tell.
		if err := reachable(ctx, db.LibraryRoot(row.Root), root); err != nil {
			return stillOwed, err
		}
		return s.cleanUp(ctx, row, root)
	case !occupied:
		return s.cleanUp(ctx, row, root)
	case !same(at, row):
		return kept(ctx, row, "the file at its path is another one")
	}
	if claimed, placing, err := s.claims(ctx, row); err != nil || placing {
		return stillOwed, err
	} else if claimed {
		return kept(ctx, row, "a title in the library tracks its path")
	}
	if err := renameFile(row.Path, aside); err != nil {
		return stillOwed, err
	}
	return s.deleteAside(ctx, row, aside, root)
}

// asidePath is the name a file is deleted under. It sits in the file's own
// folder, so the rename stays on one filesystem, and is hidden and no media
// name, so no scan takes it for a title.
func asidePath(row *ent.FileRemoval) string {
	return filepath.Join(
		filepath.Dir(row.Path),
		fmt.Sprintf(".streamline-%d.removing", row.ID),
	)
}

// deleteAside deletes the file set aside at aside, or puts it back when it
// turns out not to be the one recorded, or to be claimed.
func (s *Service) deleteAside(
	ctx context.Context,
	row *ent.FileRemoval,
	aside, root string,
) (outcome, error) {
	info, err := os.Lstat(aside)
	if err != nil {
		return stillOwed, err
	}
	if !same(info, row) {
		if err := putBack(aside, row.Path); err != nil {
			return stillOwed, err
		}
		return kept(ctx, row, "the file at its path is another one")
	}
	claimed, placing, err := s.claims(ctx, row)
	if err != nil || placing || claimed {
		if err := errors.Join(err, putBack(aside, row.Path)); err != nil {
			return stillOwed, err
		}
		if claimed {
			return kept(ctx, row, "a title in the library tracks its path")
		}
		return stillOwed, nil
	}
	if err := os.Remove(aside); err != nil {
		return stillOwed, err
	}
	return s.cleanUp(ctx, row, root)
}

// claims reports whether the library tracks row's path (claimed), or an
// import may be about to (placing). Placing is read first: an import that ends
// between the two reads has written its row by the second.
func (s *Service) claims(
	ctx context.Context,
	row *ent.FileRemoval,
) (claimed, placing bool, err error) {
	placing, err = s.store.PlacingSince(ctx, row.CreateTime)
	if err != nil || placing {
		return false, placing, err
	}
	tracked, err := s.store.ListMediaFilePathsFrom(ctx, row.Path)
	if err != nil {
		return false, false, err
	}
	return slices.Contains(tracked, row.Path), false, nil
}

// cleanUp takes what the deleted file leaves around it: its sidecars, unless a
// tracked file goes by the same name (the title came back in another format),
// and the folders it leaves empty.
func (s *Service) cleanUp(
	ctx context.Context,
	row *ent.FileRemoval,
	root string,
) (outcome, error) {
	stem := strings.TrimSuffix(row.Path, filepath.Ext(row.Path))
	tracked, err := s.store.ListMediaFilePathsFrom(ctx, stem)
	if err != nil {
		return stillOwed, err
	}
	shared := false
	for _, p := range tracked {
		if rest := p[len(stem):]; rest != "" &&
			(rest[0] == '.' || rest[0] == '-') {
			shared = true
		}
	}
	var sidecars int
	if !shared {
		if sidecars, err = library.RemoveSidecars(row.Path); err != nil {
			return stillOwed, err
		}
	}
	pruned := library.PruneEmptyDirs(ctx, filepath.Dir(row.Path), root)
	slog.InfoContext(ctx, "removed a deleted title's file",
		"file.path", row.Path,
		"sidecars_removed", sidecars,
		"dirs_pruned", pruned)
	return fileGone, nil
}

// kept settles a row whose path holds a file the delete was not for.
func kept(
	ctx context.Context,
	row *ent.FileRemoval,
	reason string,
) (outcome, error) {
	slog.WarnContext(ctx, "a deleted title's file was left on disk",
		"file.path", row.Path, "library.root", row.Root, "reason", reason)
	return fileKept, nil
}

// same reports whether info is the file row was recorded for.
func same(info fs.FileInfo, row *ent.FileRemoval) bool {
	return !info.IsDir() && row.Size != nil && row.Mtime != nil &&
		info.Size() == *row.Size && info.ModTime().UnixNano() == *row.Mtime
}

// putBack returns a file set aside to its path without ever replacing one
// that has landed there: a link refuses a taken name. A filesystem with no
// hard links gets a rename once the path is seen empty.
func putBack(aside, path string) error {
	err := os.Link(aside, path)
	if err == nil {
		return os.Remove(aside)
	}
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("put %s back: %w", path, err)
	}
	if _, statErr := os.Lstat(path); !gone(statErr) {
		return fmt.Errorf("put %s back: %w", path, err)
	}
	return os.Rename(aside, path)
}

// reachable reports whether root's volume can be told to be there, read again
// for a file found missing: the volume may have gone since the pass began.
func reachable(ctx context.Context, root db.LibraryRoot, path string) error {
	if err := roothealth.Require(ctx, root); err != nil {
		return err
	}
	//nolint:gosec // the configured library root
	dir, err := os.Open(path)
	if gone(err) {
		return errRootEmpty
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	if _, err := dir.Readdirnames(1); errors.Is(err, io.EOF) {
		return errRootEmpty
	} else if err != nil {
		return err
	}
	return nil
}

func serverKind(root db.LibraryRoot) string {
	switch root {
	case db.RootMovies:
		return "movie"
	case db.RootSeries:
		return "series"
	case db.RootMusic:
		return mediaserver.KindMusic
	}
	return mediaserver.KindBook
}
