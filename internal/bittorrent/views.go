package bittorrent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	antorrent "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/types"

	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
)

// Manager is the surface the /api/v1/torrents handlers consume. Implemented
// by *Engine; mocked for handler tests.
type Manager interface {
	AddTorrent(ctx context.Context, src download.TorrentSource) (string, error)
	PauseTorrent(ctx context.Context, hash string) error
	ResumeTorrent(ctx context.Context, hash string) error
	RemoveTorrent(ctx context.Context, hash string, deleteFiles bool) error
	ListViews(ctx context.Context) []TorrentView
	// RestoreProgress reports how far the boot restore of the persisted
	// sessions has got; ok is false once it has ended.
	RestoreProgress() (progress RestoreProgress, ok bool)
	// PendingRemovals lists the removed torrents whose files are still on
	// disk, oldest first.
	PendingRemovals() []PendingRemoval
	Details(ctx context.Context, hash string) (TorrentDetails, error)
	SetFilePriorities(ctx context.Context, hash string, prios []FilePriority) error
	SetListenPort(ctx context.Context, port uint16) error
	Runtime() RuntimeStatus
}

var _ Manager = (*Engine)(nil)

// RuntimeStatus reports the live engine's bind state for the builtin
// download-client read view: the actually bound listen port and interface.
type RuntimeStatus struct {
	Running        bool
	PortBound      uint16
	InterfaceBound string
}

func (e *Engine) Runtime() RuntimeStatus {
	return RuntimeStatus{
		Running: true,
		//nolint:gosec // LocalPort is a bound TCP/UDP port, 0..65535
		PortBound:      uint16(e.client.LocalPort()),
		InterfaceBound: e.bindAddr,
	}
}

// TorrentView is one torrent with live transfer stats.
type TorrentView struct {
	Hash          string
	Name          string
	Status        download.TorrentStatus
	Progress      float64 // 0..1
	Size          int64
	DownloadSpeed int64 // bytes/sec
	UploadSpeed   int64 // bytes/sec
	Uploaded      int64
	Ratio         float64
	ETA           int64 // seconds; 0 = unknown
	Seeds         int
	PeerCount     int
	// KnownPeers is every peer the tracker and DHT have named, connected or
	// not. Seeds and PeerCount are *connections*, so a complete torrent nobody
	// is currently pulling from reads 0/0 — the same thing an unreachable
	// engine reads. This is the number that tells those two apart.
	KnownPeers int
	SavePath   string
	AddedAt    time.Time
	// SeedingStopped is set once the ratio/time limit stopped seeding.
	SeedingStopped bool
	// Tracked is false for arbitrary adds with no download_record.
	Tracked bool
	// ReleaseTitle is the title of the release the newest download_record
	// holding the torrent was grabbed as; empty when untracked.
	ReleaseTitle string
	// Record is that newest record, with the library title it is for; zero
	// when untracked.
	Record db.TorrentRecord
}

type FileView struct {
	Index      int
	Path       string
	Size       int64
	Downloaded int64
	Priority   string
}

type PeerView struct {
	Addr         string
	Client       string
	DownloadRate float64
	UploadRate   float64
}

type TorrentDetails struct {
	TorrentView
	Files    []FileView
	Trackers []string
	Peers    []PeerView
	// HashFailures counts the pieces that failed their hash check since the
	// engine started: a seeder serving altered files shows up here, where the
	// progress only reads as stuck short of 100%.
	HashFailures int64
}

// FilePriority is one file-priority assignment (index into Details.Files).
type FilePriority struct {
	Index    int
	Priority string
}

// ListViews lists the engine's torrents. While boot restores the sessions it
// answers from the session rows (restoringViews) and leaves the client alone:
// each re-add holds the client lock for a whole torrent's piece completion
// read, and a listing that takes that lock waits one such read per torrent.
func (e *Engine) ListViews(ctx context.Context) []TorrentView {
	if e.isRestoring() {
		// nil once the restore has released its rows, an instant before or
		// after the check above: the client is the list again.
		if rows := e.restored.rows(); rows != nil {
			return e.restoringViews(ctx, rows)
		}
	}
	live := e.client.Torrents()
	hashes := make([]string, 0, len(live))
	for _, t := range live {
		hashes = append(hashes, t.InfoHash().HexString())
	}
	tracked := e.trackedRecords(ctx, hashes)
	out := make([]TorrentView, 0, len(live))
	for _, t := range live {
		out = append(out, e.torrentView(t, tracked))
	}
	sortViews(out)
	return out
}

// sortViews imposes a stable order on the list. anacrolix keeps torrents in a
// map, so Torrents() hands them back in a different sequence on every call —
// and the SPA polls this endpoint every two seconds. Its own comparator ties
// on any two rows sharing a status and a progress, which is every completed
// torrent, and a stable sort then preserves whatever arbitrary order arrived:
// the rows visibly shuffle on each poll. Oldest first, hash breaking the tie
// so two torrents added in the same instant still can't swap.
func sortViews(views []TorrentView) {
	slices.SortFunc(views, func(a, b TorrentView) int {
		if c := a.AddedAt.Compare(b.AddedAt); c != 0 {
			return c
		}
		return strings.Compare(a.Hash, b.Hash)
	})
}

// torrentView maps one live snapshot onto the management view.
func (e *Engine) torrentView(
	t *antorrent.Torrent,
	tracked map[string]db.TorrentRecord,
) TorrentView {
	l := e.live(t)
	rec, isTracked := tracked[l.hash]
	return TorrentView{
		Hash:           l.hash,
		Name:           l.name,
		Status:         l.status,
		Progress:       l.progress,
		Size:           l.size,
		DownloadSpeed:  l.downloadSpeed,
		UploadSpeed:    l.uploadSpeed,
		Uploaded:       l.uploaded,
		Ratio:          ratio(l.uploaded, l.size),
		ETA:            l.eta,
		Seeds:          l.seeds,
		PeerCount:      l.activePeers,
		KnownPeers:     l.knownPeers,
		SavePath:       e.downloadDir,
		AddedAt:        l.addedAt,
		SeedingStopped: l.seedingStopped,
		Tracked:        isTracked,
		ReleaseTitle:   rec.Title,
		Record:         rec,
	}
}

// trackedRecords maps the hashes some download_record owns to its newest
// record. A lookup failure degrades to "nothing tracked" (display-only data,
// and the list refreshes every poll) rather than failing the view.
func (e *Engine) trackedRecords(
	ctx context.Context,
	hashes []string,
) map[string]db.TorrentRecord {
	recs, err := e.store.DownloadRecordsByHash(ctx, hashes)
	if err != nil {
		slog.WarnContext(ctx, "listing tracked torrent hashes failed", "error", err)
		return map[string]db.TorrentRecord{}
	}
	return recs
}

func (e *Engine) Details(
	ctx context.Context,
	hash string,
) (TorrentDetails, error) {
	if err := e.awaitRestore(ctx); err != nil {
		return TorrentDetails{}, err
	}
	t, err := e.torrent(hash)
	if err != nil {
		return TorrentDetails{}, err
	}
	stats := t.Stats()
	d := TorrentDetails{
		TorrentView: e.torrentView(
			t, e.trackedRecords(ctx, []string{t.InfoHash().HexString()}),
		),
		Files:        []FileView{},
		Trackers:     []string{},
		Peers:        []PeerView{},
		HashFailures: stats.PiecesDirtiedBad.Int64(),
	}
	if t.Info() != nil {
		for i, f := range t.Files() {
			d.Files = append(d.Files, FileView{
				Index:      i,
				Path:       f.DisplayPath(),
				Size:       f.Length(),
				Downloaded: f.BytesCompleted(),
				Priority:   priorityName(f.Priority()),
			})
		}
	}
	mi := t.Metainfo()
	for _, tier := range mi.UpvertedAnnounceList() {
		d.Trackers = append(d.Trackers, tier...)
	}
	// Stamped once the counters are read: the client lock can hold the read
	// back, and a stamp taken before it would divide a longer interval's
	// bytes by a shorter one.
	conns, counts := readPeerCounts(t)
	rates := e.peerRates(t.InfoHash().HexString(), time.Now(), counts)
	for _, pc := range conns {
		name, _ := pc.PeerClientName.Load().(string)
		r := rates[pc]
		d.Peers = append(d.Peers, PeerView{
			Addr:         fmt.Sprint(pc.RemoteAddr),
			Client:       name,
			DownloadRate: float64(r.down),
			UploadRate:   float64(r.up),
		})
	}
	return d, nil
}

// SetFilePriorities applies the manual per-file PATCH path (the /torrents
// detail view's priority editor) and persists the resulting keep-set exactly
// as SetWantedFiles does, so a restart's metadata re-resolve reproduces this
// skip instead of falling back to mode "all".
func (e *Engine) SetFilePriorities(
	ctx context.Context,
	hash string,
	prios []FilePriority,
) error {
	if err := e.awaitRestore(ctx); err != nil {
		return err
	}
	t, err := e.torrent(hash)
	if err != nil {
		return err
	}
	if t.Info() == nil {
		return errors.New("torrent metadata not yet available")
	}
	files := t.Files()
	for _, p := range prios {
		if p.Index < 0 || p.Index >= len(files) {
			return fmt.Errorf("file index %d out of range", p.Index)
		}
		prio, err := parsePriority(p.Priority)
		if err != nil {
			return err
		}
		files[p.Index].SetPriority(prio)
	}

	wanted := make([]int, 0, len(files))
	for i, f := range files {
		if f.Priority() != types.PiecePriorityNone {
			wanted = append(wanted, i)
		}
	}
	if err := e.store.SetTorrentSessionSelection(
		ctx, hash, "explicit", wanted,
	); err != nil {
		return fmt.Errorf("persist torrent session selection: %w", err)
	}
	e.setState(hash, func(s *torrentState) {
		s.selectionMode = "explicit"
		s.wantedFiles = wanted
	})
	return nil
}

func parsePriority(name string) (types.PiecePriority, error) {
	switch name {
	case "skip":
		return types.PiecePriorityNone, nil
	case "normal":
		return types.PiecePriorityNormal, nil
	case "high":
		return types.PiecePriorityHigh, nil
	default:
		return 0, fmt.Errorf("unknown file priority %q", name)
	}
}

func priorityName(p types.PiecePriority) string {
	switch p {
	case types.PiecePriorityNone:
		return "skip"
	case types.PiecePriorityHigh:
		return "high"
	default:
		return "normal"
	}
}
