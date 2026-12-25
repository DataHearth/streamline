package bittorrent

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// contentPaths decides where anacrolix's file storage puts each torrent. The
// layout is anacrolix's default — <download_dir>/<info name>[/<file path>],
// the location contract adoption and the importer derive a record's save path
// from — but the info name and file paths come from whoever authored the
// torrent, and the default trusts them. An empty name places a single-file
// torrent at the download dir itself, ".streamline-session" lands on the
// engine's own state, and another live torrent's name lands on its data; in
// each case anacrolix renames what is there out of the way on open, and
// remove-with-files later deletes it.
//
// Storage offers no hook that can refuse a torrent, so a refusal is made the
// way anacrolix already refuses a file escaping its torrent's directory: the
// file path returned points outside it, and OpenTorrent fails with "not sub
// path". torrentDir decides (it alone sees the infohash); filePath carries
// the verdict out, keyed on the *metainfo.Info pointer OpenTorrent hands both.
//
// Data on disk that no live torrent owns — one removed without its files — is
// told apart from a torrent resuming its own by size: a torrent the engine
// does not already hold may only open where each of its files is absent or
// already the length it declares, with no ".part" leftover beside it. The
// torrents restore re-adds are trusted outright, since the partial data there
// is theirs. A different release of identical sizes still passes; anacrolix
// then re-verifies it piece by piece.
type contentPaths struct {
	mu      sync.Mutex
	owners  map[string]metainfo.Hash
	refused map[*metainfo.Info]bool
	trusted map[metainfo.Hash]bool
	// onRefuse hears of every torrent torrentDir refuses. anacrolix swallows
	// the OpenTorrent failure on a magnet — the torrent stays registered, with
	// no info, forever — so this is the only place the refusal is visible.
	onRefuse func(ih metainfo.Hash, name string, holder *metainfo.Hash)
}

// newContentStorage is the engine's file storage, placed by a fresh
// contentPaths.
func newContentStorage(
	dir string,
	pc storage.PieceCompletion,
) (*drainingStorage, *contentPaths) {
	paths := newContentPaths()
	return newDrainingStorage(storage.NewFileOpts(storage.NewFileClientOpts{
		ClientBaseDir:   dir,
		PieceCompletion: pc,
		TorrentDirMaker: paths.torrentDir,
		FilePathMaker:   paths.filePath,
		// Pieces are read by uncachedPiece; what is left of the mapped IO is
		// the writes, and a mapped file replaced or truncated underneath it
		// (an import moving it, a user deleting it) faults the process with
		// SIGBUS instead of failing the write.
		DisableMmap: true,
		Logger:      storageSlogger(),
	}), pc, dir), paths
}

// pieceFiles is where the file storage put each of info's files: torrentDir
// always answers the base dir, and a torrent filePath refused never reaches
// OpenTorrent's success path, so the layout needs no admission check again.
func pieceFiles(base string, info *metainfo.Info) []string {
	files := info.UpvertedFiles()
	paths := make([]string, len(files))
	for i, fi := range files {
		paths[i] = filepath.Join(
			append([]string{base, info.BestName()}, fi.BestPath()...)...,
		)
	}
	return paths
}

func newContentPaths() *contentPaths {
	return &contentPaths{
		owners:  map[string]metainfo.Hash{},
		refused: map[*metainfo.Info]bool{},
		trusted: map[metainfo.Hash]bool{},
	}
}

// trust marks ih as the owner of whatever its name holds on disk.
func (p *contentPaths) trust(ih metainfo.Hash) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.trusted[ih] = true
}

// admits reports whether a torrent may be placed, without claiming its name.
func (p *contentPaths) admits(
	base string,
	info *metainfo.Info,
	ih metainfo.Hash,
) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.admitsLocked(base, info, ih)
}

func (p *contentPaths) admitsLocked(
	base string,
	info *metainfo.Info,
	ih metainfo.Hash,
) bool {
	name := info.BestName()
	if !safeContentName(name) {
		return false
	}
	if owner, taken := p.owners[name]; taken {
		return owner == ih
	}
	return p.trusted[ih] || fitsOnDisk(base, info)
}

func (p *contentPaths) torrentDir(
	base string,
	info *metainfo.Info,
	ih metainfo.Hash,
) string {
	p.mu.Lock()
	if !p.admitsLocked(base, info, ih) {
		p.refused[info] = true
		name := info.BestName()
		var holder *metainfo.Hash
		if owner, taken := p.owners[name]; taken && owner != ih {
			holder = &owner
		}
		onRefuse := p.onRefuse
		p.mu.Unlock()
		if onRefuse != nil {
			onRefuse(ih, name, holder)
		}
		return base
	}
	if p.trusted[ih] {
		if err := unnestSingleFile(base, info, ih); err != nil {
			p.refused[info] = true
			p.mu.Unlock()
			slog.WarnContext(
				context.Background(),
				"a restored torrent's file could not be moved to where it is read",
				"info_hash",
				ih.HexString(),
				"torrent",
				info.BestName(),
				"error",
				err,
			)
			return base
		}
	}
	p.owners[info.BestName()] = ih
	p.mu.Unlock()
	return base
}

// nestedSingleFile is where anacrolix before v1.65 kept the one file of a BEP 52
// torrent that has no v1 file list, relative to the download dir: under the
// torrent's name like a folder's, so <name>/<name>. Empty for any other torrent.
func nestedSingleFile(info *metainfo.Info) string {
	if !info.HasV2() || len(info.Files) > 0 {
		return ""
	}
	name := cmp.Or(info.NameUtf8, info.Name)
	if !safeContentName(name) {
		return ""
	}
	var files []string
	info.FileTree.Walk(nil, func(path []string, ft *metainfo.FileTree) {
		if !ft.IsDir() {
			files = append(files, filepath.Join(append([]string{name}, path...)...))
		}
	})
	if len(files) != 1 ||
		!strings.HasPrefix(files[0], name+string(filepath.Separator)) {
		return ""
	}
	return files[0]
}

// unnestSingleFile moves the file a torrent added by an earlier release has at
// nestedSingleFile to where the storage reads it. That place is usually the
// folder the file is in, so it goes through a name of its own beside it, where
// the next start finds it after a crash. A file already in place, or a folder
// that holds anything else, is left as it is.
func unnestSingleFile(base string, info *metainfo.Info, ih metainfo.Hash) error {
	nested := nestedSingleFile(info)
	files := pieceFiles(base, info)
	if nested == "" || len(files) != 1 || files[0] == filepath.Join(base, nested) {
		return nil
	}
	for _, suffix := range []string{"", ".part"} {
		from := filepath.Join(base, nested) + suffix
		to := files[0] + suffix
		aside := filepath.Join(base, "."+ih.HexString()+suffix)
		if isRegular(to) {
			continue
		}
		if !isRegular(aside) {
			if !isRegular(from) {
				continue
			}
			if err := os.Rename(from, aside); err != nil {
				return err
			}
		}
		// Up to the download dir, stopping at the first folder with anything in it.
		for d := filepath.Dir(from); d != filepath.Clean(base); d = filepath.Dir(d) {
			if os.Remove(d) != nil {
				break
			}
		}
		err := os.MkdirAll(filepath.Dir(to), 0o750)
		if err == nil {
			err = os.Rename(aside, to)
		}
		if err != nil {
			return errors.Join(err,
				os.MkdirAll(filepath.Dir(from), 0o750), os.Rename(aside, from))
		}
	}
	return nil
}

func isRegular(path string) bool {
	st, err := os.Lstat(path)
	return err == nil && st.Mode().IsRegular()
}

// fitsOnDisk reports whether nothing on disk under the torrent's name would
// be overwritten or renamed away by it.
func fitsOnDisk(base string, info *metainfo.Info) bool {
	for _, fi := range info.UpvertedFiles() {
		path := filepath.Join(append(
			[]string{base, info.BestName()}, fi.BestPath()...,
		)...)
		if st, err := os.Stat(path); err == nil && st.Size() != fi.Length {
			return false
		}
		if _, err := os.Stat(path + ".part"); err == nil {
			return false
		}
	}
	return true
}

// removeTorrentData deletes the files info lists under base, each with the
// ".part" anacrolix keeps an incomplete one at, then every directory they
// leave empty, up to and including the torrent's own. It never removes the
// torrent's folder whole: two torrents named alike share <base>/<name> —
// RuTracker roots many uploads at the artist's name — and removing an Omens
// LP that way would have taken the Resolution album another torrent had left
// beside it.
func removeTorrentData(base string, info *metainfo.Info) error {
	name := info.BestName()
	root := filepath.Join(base, name)
	dirs := map[string]struct{}{}
	for _, fi := range info.UpvertedFiles() {
		rel := filepath.Join(append([]string{name}, fi.BestPath()...)...)
		// filePath's rule: a path walking out of the torrent's directory was
		// never written there, so it is never deleted either.
		if rel != name && !strings.HasPrefix(rel, name+string(filepath.Separator)) {
			continue
		}
		path := filepath.Join(base, rel)
		for _, f := range []string{path, path + ".part"} {
			// A directory standing where a single-file torrent's file would
			// be is some other torrent's folder; the file was never stored.
			if st, err := os.Lstat(f); err != nil || st.IsDir() {
				continue
			}
			if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		for d := filepath.Dir(path); d == root ||
			strings.HasPrefix(d, root+string(filepath.Separator)); d = filepath.Dir(d) {
			dirs[d] = struct{}{}
		}
	}
	// Deepest first, so each parent is tried after its children. os.Remove
	// refuses a directory that still holds anything, which is what keeps the
	// files and folders no torrent here listed.
	ordered := make([]string, 0, len(dirs))
	for d := range dirs {
		ordered = append(ordered, d)
	}
	slices.SortFunc(ordered, func(a, b string) int { return len(b) - len(a) })
	for _, d := range ordered {
		_ = os.Remove(d)
	}
	return nil
}

func (p *contentPaths) filePath(opts storage.FilePathMakerOpts) string {
	name := opts.Info.BestName()
	rel := filepath.Join(append([]string{name}, opts.File.BestPath()...)...)
	p.mu.Lock()
	refused := p.refused[opts.Info]
	delete(p.refused, opts.Info)
	p.mu.Unlock()
	// Join has already resolved any ".." in the file path, so one that walked
	// out of the torrent's own directory no longer starts with its name.
	if refused ||
		(rel != name && !strings.HasPrefix(rel, name+string(filepath.Separator))) {
		return ".."
	}
	return rel
}

// release frees every name ih holds, once the torrent is gone.
func (p *contentPaths) release(ih metainfo.Hash) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for name, owner := range p.owners {
		if owner == ih {
			delete(p.owners, name)
		}
	}
	delete(p.trusted, ih)
}

// hold claims name for no torrent, so that nothing is placed under it while a
// removed torrent's files there are being deleted. It reports false when a
// torrent owns the name.
func (p *contentPaths) hold(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, taken := p.owners[name]; taken {
		return false
	}
	p.owners[name] = metainfo.Hash{}
	return true
}

func (p *contentPaths) unhold(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.owners[name] == (metainfo.Hash{}) {
		delete(p.owners, name)
	}
}

func safeContentName(name string) bool {
	return name != "" && name != "." && name != ".." &&
		name != sessionDirName && !strings.ContainsAny(name, `/\`)
}
