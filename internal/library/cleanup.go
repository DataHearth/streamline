package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/datahearth/streamline/ent"

	"github.com/datahearth/streamline/internal/library/audiotags"
)

// RemoveMediaFile deletes a media file together with its sidecars — the
// non-media files beside it that share its basename, such as `<stem>.nfo`,
// `<stem>.en.srt` or `<stem>-thumb.jpg`, and Jellyfin's `<stem>.trickplay`
// folder, the only directory it removes, since that removal is recursive and
// a left-behind one keeps the folder alive past the prune — then prunes the directories the
// deletion left empty, stopping below root so a library root survives even
// when it holds nothing else.
//
// Takes a context solely so the deletion is auditable. It removes files and
// walks directories away irreversibly, and callers only ever logged the error
// path — so the normal case, the one that actually deleted things, left no
// record of which sidecars went with the file or how far up the prune walked.
//
// Returns an error wrapping fs.ErrNotExist when path itself was not there to
// delete. Sidecars and the prune still run in that case; the error is how a
// caller that promised the operator a file would go can tell that it did not,
// instead of reporting a deletion that never happened.
//
// Returns ErrOutsideRoot, deleting nothing, when path does not resolve strictly
// below root. The path comes from a media_file row, and a row can hold a path
// a provider title or a naming template walked out of the library with.
// RemoveTrackedFile is RemoveMediaFile for a file's row: a file the drift check
// already found gone is what the delete wanted, so only a surprise is an error.
func RemoveTrackedFile(ctx context.Context, mf *ent.MediaFile, root string) error {
	err := RemoveMediaFile(ctx, mf.Path, root)
	if mf.MissingSince != nil && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func RemoveMediaFile(ctx context.Context, path, root string) error {
	if !PathUnderRoot(path, root) || filepath.Clean(path) == filepath.Clean(root) {
		return fmt.Errorf("remove %s: %w", path, ErrOutsideRoot)
	}
	dir := filepath.Dir(path)

	// The media file itself goes by path, not by a name matched against the
	// directory listing: a row whose path has drifted from disk would match no
	// entry and return success having deleted nothing, so "delete with files"
	// would keep a 2.7 GB file and still report the title removed. ENOENT is
	// held back rather than returned here so the sidecars and the prune still
	// run.
	missing := false
	if err := os.Remove(path); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", path, err)
		}
		missing = true
	}

	sidecars, err := RemoveSidecars(path)
	if err != nil {
		return err
	}
	pruned := PruneEmptyDirs(ctx, dir, root)
	slog.InfoContext(ctx, "media file removed",
		"file.path", path,
		"file_was_missing", missing,
		"sidecars_removed", sidecars,
		"dirs_pruned", pruned)
	if missing {
		return fmt.Errorf("media file %s: %w", path, fs.ErrNotExist)
	}
	return nil
}

// RemoveSidecars deletes the sidecars of the media file at path, whether or
// not the file itself is still there, and returns how many went.
func RemoveSidecars(path string) (int, error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", dir, err)
	}
	var removed int
	for _, e := range entries {
		remove := os.Remove
		switch {
		case e.IsDir() && strings.EqualFold(e.Name(), stem+".trickplay"):
			remove = os.RemoveAll
		case e.IsDir() || !isSidecar(e.Name(), stem):
			continue
		}
		if err := remove(filepath.Join(dir, e.Name())); err != nil &&
			!errors.Is(err, fs.ErrNotExist) {
			return removed, fmt.Errorf("remove %s: %w", e.Name(), err)
		}
		removed++
	}
	return removed, nil
}

// isSidecar reports whether name is companion metadata for stem: the same
// basename plus a suffix opening a new segment. Media files are excluded no
// matter how the names line up — "S01E01 - Title" is a prefix of
// "S01E01 - Title - Part 2.mkv", and deleting one episode must never take
// another episode's video with it.
func isSidecar(name, stem string) bool {
	if IsVideoPath(name) {
		return false
	}
	rest, ok := strings.CutPrefix(name, stem)
	if !ok || rest == "" {
		return false
	}
	return rest[0] == '.' || rest[0] == '-'
}

// MoveSidecars carries the sidecars of a media file renamed from → to over to
// its new name, directories included — Jellyfin keeps trickplay in a
// `<stem>.trickplay` folder. Left behind, a sidecar keeps the old folder alive
// past PruneEmptyDirs and the media server shows a ghost item for it (51 old
// series folders after one bulk rename); moved, the server keeps trickplay it
// would spend hours regenerating. One that cannot move — its target taken, a
// folder another user owns — is logged and left where it is: the media file
// already moved, and its metadata must not fail the rename.
func MoveSidecars(ctx context.Context, from, to string) {
	srcDir, dstDir := filepath.Dir(from), filepath.Dir(to)
	oldStem := strings.TrimSuffix(filepath.Base(from), filepath.Ext(from))
	newStem := strings.TrimSuffix(filepath.Base(to), filepath.Ext(to))
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		slog.WarnContext(
			ctx,
			"list sidecars failed",
			"dir.path",
			srcDir,
			"error",
			err,
		)
		return
	}
	for _, e := range entries {
		if !isSidecar(e.Name(), oldStem) {
			continue
		}
		src := filepath.Join(srcDir, e.Name())
		dst := filepath.Join(dstDir, newStem+strings.TrimPrefix(e.Name(), oldStem))
		if _, err := os.Lstat(dst); !errors.Is(err, fs.ErrNotExist) {
			slog.WarnContext(ctx, "sidecar left behind, target exists",
				"file.path", src, "file.target", dst, "error", err)
			continue
		}
		if err := os.Rename(src, dst); err != nil {
			slog.WarnContext(ctx, "move sidecar failed",
				"file.path", src, "file.target", dst, "error", err)
			continue
		}
		slog.InfoContext(ctx, "moved sidecar", "file.path", src, "file.target", dst)
	}
}

// externalMetadata names the media-server metadata files that sit beside a
// library file without carrying its basename. Plex, Jellyfin and the *arr stack
// write them, and so does the music tag writer (cover.jpg or cover.png beside
// an album, folder.jpg in its artist's folder). isSidecar keys on the media file's stem,
// so none of these is a sidecar, and a directory holding one would survive
// every prune — on a library migrated from the *arr stack that is nearly every
// directory (629 of 1003 on the homelab), so deleting a title would leave its
// folder behind forever. Matched case-insensitively against the whole basename.
var externalMetadata = map[string]bool{
	"movie.nfo": true, "tvshow.nfo": true, "season.nfo": true,
	"poster.jpg": true, "poster.png": true,
	"fanart.jpg": true, "fanart.png": true,
	"banner.jpg": true, "banner.png": true,
	"thumb.jpg": true, "thumb.png": true,
	"landscape.jpg": true, "landscape.png": true,
	"backdrop.jpg": true, "folder.jpg": true, "folder.png": true,
	"cover.jpg": true, "cover.png": true,
	"clearlogo.png": true, "clearart.png": true, "logo.png": true,
	"disc.png": true, "discart.png": true,
	".ds_store": true, "thumbs.db": true,
}

// PruneEmptyDirs walks up from dir removing each directory until one refuses.
// A non-empty directory is exactly what should stop the walk, and os.Remove
// reporting ENOTEMPTY is how that shows up — the error is the exit condition,
// not a failure. root is never removed, nor is anything outside it.
//
// A directory holding nothing but externalMetadata counts as empty: its
// contents are descriptions of media that is gone. Anything else in it — a
// second episode, a stray archive, a subdirectory — stops the walk, so the
// season folder of a show that still has episodes keeps its artwork.
//
// Returns how many directories it removed, and names each one: the walk can
// climb several levels, and a root computed slightly wrong takes real
// directories with it. Without the trail there would be nothing afterwards to
// say which ones went.
func PruneEmptyDirs(ctx context.Context, dir, root string) int {
	root = filepath.Clean(root)
	prefix := root + string(filepath.Separator)
	var pruned int
	for dir = filepath.Clean(dir); strings.HasPrefix(dir, prefix); dir = filepath.Dir(dir) {
		if !dropMetadataOnly(ctx, dir) {
			return pruned
		}
		if err := os.Remove(dir); err != nil {
			return pruned
		}
		pruned++
		slog.InfoContext(ctx, "pruned empty library directory", "dir.path", dir)
	}
	return pruned
}

// droppable is an entry that does not keep a folder alive: media-server
// metadata, or a copy a tag write killed mid-way left behind.
func droppable(name string) bool {
	return externalMetadata[strings.ToLower(name)] ||
		strings.HasPrefix(name, audiotags.TempPrefix)
}

// dropMetadataOnly empties dir when every entry left in it is externalMetadata,
// and reports whether dir is now empty. A directory that already is empty, or
// that holds anything worth keeping, is left exactly as it was.
func dropMetadataOnly(ctx context.Context, dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		return err == nil
	}
	for _, e := range entries {
		if e.IsDir() || !droppable(e.Name()) {
			return false
		}
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if err := os.Remove(path); err != nil {
			return false
		}
		slog.InfoContext(ctx, "removed orphaned media-server metadata",
			"file.path", path)
	}
	return true
}
