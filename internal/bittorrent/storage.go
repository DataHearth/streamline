package bittorrent

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"go.etcd.io/bbolt"

	"github.com/datahearth/streamline/internal/observability"
)

var (
	_ storage.ClientImplCloser = (*drainingStorage)(nil)
	// Without WriteTo every piece hash falls back to anacrolix's generic copy
	// through its mmap reader, the page-cache path uncachedPiece exists to avoid.
	_ io.WriterTo = guardedPiece{}
)

var errStorageClosed = errors.New("piece storage is closed")

// drainingStorage holds piece completion marks and storage shutdown apart.
//
// anacrolix v1.61.0 marks a hashed piece complete/not-complete with the client
// lock released (torrent.go:2645-2651 and :2706-2712) and the per-torrent
// storage lock already given up — finishHash drops it at torrent.go:2862,
// before calling pieceHashed at :2886 — from piece-hasher goroutines
// (torrent.go:2789) that Client.Close never awaits: its closeGroup covers only
// the per-torrent storage close (torrent.go:1113-1126). Closing the bolt
// completion store as soon as Client.Close returns therefore pulls the database
// out from under a mark that is still running, bolt fails it with "database not
// open", and the piece loses its persisted completion — so the next boot
// re-hashes and re-downloads it, contradicting this package's contract.
//
// Engine.Close is what actually fences the hasher marks, by waiting out
// PieceState.Marking (see waitPieceMarks). This type covers what that flag
// cannot see: storage.Piece.ReadAt marks a piece not-complete on a short read
// (storage/wrappers.go:119-127) from goroutines with no marking flag raised. It
// also keeps the two shutdown steps from overlapping at all, since holding the
// read lock for a whole mark makes Close's write lock a drain.
//
// One mutation bypasses both layers: filePieceImpl.markIncompletePieces
// (storage/file-piece.go:156-167) writes pieceCompletion().Set directly —
// never through MarkNotComplete — when Completion's file-size check finds a
// constituent file missing or short (file-piece.go:81-90, :107-149). That only
// fires when data has genuinely vanished from disk, where re-hashing is the
// right outcome anyway, so it is left unguarded.
//
// The lock has to span the whole mark rather than each store access: one
// MarkComplete is a Set followed by a full completion scan of the file's pieces
// (storage/file-piece.go:169-196), and a guard on the individual Get/Set would
// still let the store close in the gap between them.
type drainingStorage struct {
	inner      storage.ClientImplCloser
	completion storage.PieceCompletion
	base       string

	mu     sync.RWMutex
	closed bool
	// settling counts the settleFinishedFiles writes still running.
	settling sync.WaitGroup
}

func newDrainingStorage(
	inner storage.ClientImplCloser,
	completion storage.PieceCompletion,
	base string,
) *drainingStorage {
	return &drainingStorage{inner: inner, completion: completion, base: base}
}

func (d *drainingStorage) OpenTorrent(
	ctx context.Context,
	info *metainfo.Info,
	infoHash metainfo.Hash,
) (storage.TorrentImpl, error) {
	impl, err := d.inner.OpenTorrent(ctx, info, infoHash)
	if err != nil {
		return impl, err
	}
	// File storage leaves PieceWithHash nil (storage/file-client.go:121-124)
	// and anacrolix then routes every piece through Piece
	// (storage/wrappers.go:43-48), so guarding Piece covers all of them.
	files := pieceFiles(d.base, info)
	if err := d.recheckFinishedFilePieces(infoHash, info, files); err != nil {
		return impl, errors.Join(err, impl.Close())
	}
	if keys := finishedFilePieces(infoHash, info, files); len(keys) > 0 {
		d.settling.Add(1)
		go d.settleFinishedFiles(context.WithoutCancel(ctx), infoHash, keys)
	}
	segs := info.FileSegmentsIndex()
	piece := impl.Piece
	impl.Piece = func(p metainfo.Piece) storage.PieceImpl {
		return guardedPiece{
			PieceImpl: piece(p),
			read: uncachedPiece{
				files: files, segs: segs, offset: p.Offset(), length: p.Length(),
			},
			store:    d,
			infoHash: infoHash,
			index:    p.Index(),
		}
	}
	return impl, nil
}

// recheckFinishedFilePieces sets every piece stored not-complete that touches a
// finished file back to unknown, so anacrolix hashes it instead of
// downloading it again.
//
// A download into such a piece wrecks the finished file. anacrolix writes a
// piece to its files' ".part" names, creating them if absent, so the finished
// file gets a new, sparse ".part" holding only that piece, and reads prefer
// the ".part" name. When the piece completes, v1.62.0 renamed the sparse file
// over the finished one, leaving it zeros but for the piece; v1.63.0 refuses
// the rename, but the sparse file stays in front of the real one.
// setCompletionFromPartFiles does not prevent this for a piece the
// finished file shares with an unfinished one, and a killed process leaves
// exactly that piece stored not-complete: the completion store writes a
// piece's false at once but buffers its true until a checkpoint, and the
// piece that finishes a file is usually the one it shares with the next.
//
// Hashing it passes on the data the two files already hold. If it fails,
// MarkNotComplete renames the finished file back to ".part" before anything
// is written to it.
func (d *drainingStorage) recheckFinishedFilePieces(
	infoHash metainfo.Hash,
	info *metainfo.Info,
	files []string,
) error {
	for i, fi := range info.UpvertedFiles() {
		if fi.Length == 0 {
			continue
		}
		if _, err := os.Stat(files[i]); err != nil {
			continue
		}
		for p := fi.BeginPieceIndex(info.PieceLength); p < fi.EndPieceIndex(info.PieceLength); p++ {
			key := metainfo.PieceKey{InfoHash: infoHash, Index: p}
			c, err := d.completion.Get(key)
			if err != nil {
				return fmt.Errorf("piece %d completion: %w", p, err)
			}
			if c.Ok && !c.Complete {
				if err := d.completion.Set(key, g.None[bool]()); err != nil {
					return fmt.Errorf("piece %d completion: %w", p, err)
				}
			}
		}
	}
	return nil
}

// settleChunk is how many pieces one settleFinishedFiles transaction writes.
const settleChunk = 10_000

// finishedFilePieces lists, in index order, the pieces that lie wholly in files
// already finished on disk: the pieces anacrolix's setCompletionFromPartFiles
// marks complete when the torrent opens.
func finishedFilePieces(
	infoHash metainfo.Hash,
	info *metainfo.Info,
	files []string,
) []metainfo.PieceKey {
	n := info.NumPieces()
	unfinished := make([]bool, n)
	for i, fi := range info.UpvertedFiles() {
		if fi.Length == 0 {
			continue
		}
		st, err := os.Stat(files[i])
		if err == nil && st.Mode().IsRegular() && st.Size() == fi.Length {
			continue
		}
		for p := fi.BeginPieceIndex(info.PieceLength); p < fi.EndPieceIndex(info.PieceLength); p++ {
			unfinished[p] = true
		}
	}
	keys := make([]metainfo.PieceKey, 0, n)
	for p, u := range unfinished {
		if !u {
			keys = append(keys, metainfo.PieceKey{InfoHash: infoHash, Index: p})
		}
	}
	return keys
}

// settleFinishedFiles writes the completion of a just-opened torrent's
// finished files to the store while the engine runs.
//
// anacrolix marks those pieces complete when the torrent opens, and its store
// buffers a complete mark until a checkpoint; only a downloaded piece is ever
// checkpointed, so these wait for Close. There they are written in one bolt
// transaction, in map order: bolt splits a page only at commit, so each key
// inserted out of order shifts the keys of its torrent already in the
// transaction, and the write grows with the square of the pieces per torrent.
// 3.3M pieces over 160 torrents took 84 s, past a pod's termination grace;
// the killed process saved nothing, and the next boot buffered the same marks
// again, so every shutdown ran out the same way.
//
// Keys go in index order (bolt's key order, so each insert appends) and in
// chunks, each its own transaction, so the write stays proportional to the
// pieces and holds bolt's writer briefly. Checkpoint writes only the keys
// still buffered: a piece already stored, or marked since, is left alone. A
// file finished on disk holds no piece a download still writes, so no key
// here can persist a piece whose data is not on disk yet.
func (d *drainingStorage) settleFinishedFiles(
	ctx context.Context,
	infoHash metainfo.Hash,
	keys []metainfo.PieceKey,
) {
	defer d.settling.Done()
	defer observability.RecoverPanic(ctx, "settle piece completion", nil)
	cp, ok := d.completion.(storage.PieceCompletionCheckpointer)
	if !ok {
		return
	}
	for start := 0; start < len(keys); start += settleChunk {
		chunk := keys[start:min(start+settleChunk, len(keys))]
		done, err := d.checkpoint(cp, chunk)
		if err != nil {
			slog.WarnContext(ctx, "could not save the completion of finished files",
				"info_hash", infoHash.HexString(), "error", err)
			return
		}
		if !done {
			return
		}
	}
}

// checkpoint writes one chunk under the drain lock and reports false once the
// storage has closed, which writes whatever is left itself.
func (d *drainingStorage) checkpoint(
	cp storage.PieceCompletionCheckpointer,
	keys []metainfo.PieceKey,
) (bool, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		return false, nil
	}
	return true, cp.Checkpoint(keys)
}

// Close refuses every mark and settle write from here on, waits out the ones
// running, and closes the store, which writes what is still buffered.
func (d *drainingStorage) Close() error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.settling.Wait()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.inner.Close()
}

// mark runs one completion mark under the drain lock, refusing it once the
// storage is closed.
func (d *drainingStorage) mark(
	infoHash metainfo.Hash, index int, complete bool, f func() error,
) error {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		// A refused mark is lost completion state — the piece gets re-hashed or
		// re-downloaded on the next boot — and this line is the only evidence an
		// operator ever gets, so it must not be swallowed.
		slog.WarnContext(context.Background(),
			"piece completion mark arrived after the storage closed",
			"info_hash", infoHash.HexString(), "piece", index,
			"complete", complete)
		return errStorageClosed
	}
	return f()
}

// settledCompletion keeps a piece the store already holds complete from being
// written to it again.
//
// Opening a torrent marks every piece of its finished files complete
// (anacrolix's setCompletionFromPartFiles), and anacrolix v1.63.0's bolt store
// buffers each such mark as a change to persist on Close, held or not. With
// hundreds of seeding torrents that is every piece in the store, rewritten in
// one bolt transaction at shutdown: longer than the pod's termination grace,
// so the process was killed before the completions that did change were saved.
//
// It wraps the store NewBoltPieceCompletion returns, which is a
// PieceCompletionCheckpointer and PieceCompletionPersistenter; anacrolix
// type-asserts both, so they are passed through.
type settledCompletion struct{ storage.PieceCompletion }

func (c settledCompletion) Set(
	key metainfo.PieceKey,
	complete g.Option[bool],
) error {
	if complete.Ok && complete.Value {
		if held, err := c.Get(key); err == nil && held.Ok && held.Complete {
			return nil
		}
	}
	return c.PieceCompletion.Set(key, complete)
}

func (c settledCompletion) Checkpoint(keys []metainfo.PieceKey) error {
	return c.PieceCompletion.(storage.PieceCompletionCheckpointer).Checkpoint(keys)
}

func (c settledCompletion) Persistent() bool {
	return c.PieceCompletion.(storage.PieceCompletionPersistenter).Persistent()
}

// pruneCompletion deletes what the bolt completion store at path holds for
// torrents outside live, a set of hex info hashes. anacrolix never forgets a
// removed torrent's pieces, so the store only grows: homelab's held 917
// torrents for 492 sessions. It must run before NewBoltPieceCompletion opens
// the file, which bolt locks.
func pruneCompletion(path string, live map[string]bool) error {
	db, err := bbolt.Open(path, 0o660, &bbolt.Options{Timeout: time.Second})
	if err != nil {
		return err
	}
	err = db.Update(func(tx *bbolt.Tx) error {
		// anacrolix's bucket (storage/bolt-piece-completion.go), one nested
		// bucket per info hash.
		completion := tx.Bucket([]byte("completion"))
		if completion == nil {
			return nil
		}
		var stale [][]byte
		err := completion.ForEach(func(k, v []byte) error {
			if v == nil && !live[hex.EncodeToString(k)] {
				stale = append(stale, k)
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range stale {
			if err := completion.DeleteBucket(k); err != nil {
				return err
			}
		}
		return nil
	})
	return errors.Join(err, db.Close())
}

type guardedPiece struct {
	storage.PieceImpl
	read     uncachedPiece
	store    *drainingStorage
	infoHash metainfo.Hash
	index    int
}

func (p guardedPiece) MarkComplete() error {
	return p.store.mark(p.infoHash, p.index, true, p.PieceImpl.MarkComplete)
}

func (p guardedPiece) MarkNotComplete() error {
	return p.store.mark(p.infoHash, p.index, false, p.PieceImpl.MarkNotComplete)
}

func (p guardedPiece) ReadAt(b []byte, off int64) (int, error) {
	return p.read.ReadAt(b, off)
}

func (p guardedPiece) WriteTo(w io.Writer) (int64, error) {
	return p.read.WriteTo(w)
}
