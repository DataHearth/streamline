package download

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/observability"
)

// saveCheckTimeout bounds everything a connection test does after the login.
// saveCheckGrace is what the caller waits on top, so a check cut off by the
// timeout still removes its marker folder before the test answers.
const (
	saveCheckTimeout = 5 * time.Second
	saveCheckGrace   = time.Second
)

// saveMarkerPattern names the marker folder sameFolder creates. It is not a
// dot name because qBittorrent leaves hidden entries out of its listing.
const saveMarkerPattern = "streamline-test-*"

// SaveWarningCode says why the downloads a client saves will not be imported.
type SaveWarningCode string

const (
	// SaveWarningManualManagement: qBittorrent ignores the category's save
	// path under Manual torrent management.
	SaveWarningManualManagement SaveWarningCode = "manual_management"
	// SaveWarningCategoryNoPath: the managed category has no save path.
	SaveWarningCategoryNoPath SaveWarningCode = "category_no_path"
	// SaveWarningFolderUnreachable: the category's folder is not one
	// streamline can open.
	SaveWarningFolderUnreachable SaveWarningCode = "folder_unreachable"
	// SaveWarningOutsideRoots: streamline can open the folder, and
	// library.allowed_download_roots refuses every import from it.
	SaveWarningOutsideRoots SaveWarningCode = "outside_allowed_roots"
)

// SaveWarning is what a successful connection test adds when new downloads
// would not be imported from where the client saves them.
type SaveWarning struct {
	Code SaveWarningCode
	// ClientPath is the folder as the client names it, MappedPath the same
	// one through download.path_mappings, DownloadPath library.download_path.
	ClientPath   string
	MappedPath   string
	DownloadPath string
}

// SaveFolder is where a client saves the torrents streamline adds.
type SaveFolder struct {
	Path string
	// Default is the client's default save folder.
	Default string
	// Cause is what to blame when streamline does not find that folder.
	Cause SaveWarningCode
}

// SaveFolderReporter is an optional Client capability: the folder new
// downloads land in, and what a folder on the client's own disk holds.
type SaveFolderReporter interface {
	SaveFolder(ctx context.Context) (SaveFolder, error)
	// ListFolder returns the names directly in path. A folder the client does
	// not have is fs.ErrNotExist, a client that cannot list ErrNotSupported.
	ListFolder(ctx context.Context, path string) ([]string, error)
}

var _ SaveFolderReporter = (*QBittorrent)(nil)

// checkSaveFolder runs saveFolderWarning within saveCheckTimeout. The
// connection already works by then, so every failure here is a nil warning.
// It runs on its own goroutine because a stat on a dead network mount takes no
// context.
func checkSaveFolder(ctx context.Context, c SaveFolderReporter) *SaveWarning {
	done := make(chan *SaveWarning, 1)
	go func() {
		defer observability.RecoverPanic(ctx, "download.check_save_folder",
			func() { done <- nil })
		ctx, cancel := context.WithTimeout(ctx, saveCheckTimeout)
		defer cancel()
		w, err := saveFolderWarning(ctx, c)
		if err != nil {
			slog.DebugContext(ctx,
				"cannot tell whether downloads land where streamline looks",
				"error", err)
		}
		done <- w
	}()
	select {
	case w := <-done:
		return w
	case <-time.After(saveCheckTimeout + saveCheckGrace):
		slog.WarnContext(ctx, "checking the download client's save folder timed out")
		return nil
	}
}

// saveFolderWarning decides whether an import would find what c saves. It
// mirrors payloadPaths: a payload is looked for in library.download_path, then
// in the client's folder through download.path_mappings. It warns only on
// proof; an error, or an answer that settles nothing, is no warning.
func saveFolderWarning(
	ctx context.Context,
	c SaveFolderReporter,
) (*SaveWarning, error) {
	folder, err := c.SaveFolder(ctx)
	if err != nil {
		return nil, err
	}
	lib := config.Get().Library
	root := filepath.Clean(lib.DownloadPath)
	mapped := filepath.Clean(MapClientPath(folder.Path))
	if mapped == root {
		return nil, nil
	}
	warn := func(code SaveWarningCode) *SaveWarning {
		return &SaveWarning{
			Code:         code,
			ClientPath:   folder.Path,
			MappedPath:   mapped,
			DownloadPath: root,
		}
	}

	reachable := canEnter(mapped)
	if !reachable && willAppear(mapped, root, MapClientPath(folder.Default)) {
		_, err := c.ListFolder(ctx, folder.Path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Not created yet, in a parent streamline can open.
			reachable = true
		case err != nil:
			return nil, err
		}
	}
	if reachable {
		if sameDir(mapped, root) || underAnyRoot(mapped, lib.AllowedDownloadRoots) {
			return nil, nil
		}
		return warn(SaveWarningOutsideRoots), nil
	}

	same, err := sameFolder(ctx, c, folder.Path, root)
	if err != nil || same {
		return nil, err
	}
	return warn(folder.Cause), nil
}

// canEnter reports whether a payload inside dir could be stat'ed, which is all
// payloadLocation.locate asks. The trailing dot makes the stat need the same
// search permission on dir itself. A Windows client's path is relative here
// and would be read against the working directory.
func canEnter(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	_, err := os.Stat(dir + string(filepath.Separator) + ".")
	return err == nil
}

// willAppear reports whether dir sits inside a parent streamline can open, so
// that it shows up once the client creates it.
func willAppear(dir string, parents ...string) bool {
	return filepath.IsAbs(dir) && slices.ContainsFunc(parents, func(p string) bool {
		return library.PathUnderRoot(dir, p) && canEnter(p)
	})
}

// sameDir reports whether two paths of this process are one directory, as two
// bind mounts of one folder are.
func sameDir(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

func underAnyRoot(path string, roots []string) bool {
	return len(roots) == 0 || slices.ContainsFunc(roots, func(r string) bool {
		return library.PathUnderRoot(path, r)
	})
}

// sameFolder reports whether clientPath is root under the client's own name
// for it, as with one volume mounted at two paths and no mapping. Paths cannot
// answer that, so an empty marker folder is created in root and looked for in
// the client's listing. os.Remove, not RemoveAll: only an empty folder may go.
// One left behind by a crash is an empty folder no scan reads.
//
// Equal listings count as the same folder too: a client on another host can be
// served a cached listing that predates the marker.
func sameFolder(
	ctx context.Context,
	c SaveFolderReporter,
	clientPath, root string,
) (bool, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return false, err
	}
	marker, err := os.MkdirTemp(root, saveMarkerPattern)
	if err != nil {
		return false, err
	}
	defer func() {
		if err := os.Remove(marker); err != nil {
			slog.WarnContext(ctx, "removing the connection test's folder failed",
				"path", marker, "error", err)
		}
	}()

	names, err := c.ListFolder(ctx, clientPath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if slices.Contains(names, filepath.Base(marker)) {
		return true, nil
	}
	ours := make([]string, 0, len(entries))
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			ours = append(ours, e.Name())
		}
	}
	slices.Sort(ours)
	slices.Sort(names)
	return len(ours) > 0 && slices.Equal(ours, names), nil
}
