package download

import "context"

type TorrentStatus string

const (
	StatusDownloading TorrentStatus = "downloading"
	StatusSeeding     TorrentStatus = "seeding"
	StatusPaused      TorrentStatus = "paused"
	StatusCompleted   TorrentStatus = "completed"
	// StatusFetching (magnet metadata not yet resolved), StatusStalled
	// (downloading with no connected peers), StatusChecking (hashing data
	// already on disk) and StatusQueued (waiting for a download slot,
	// max_active_downloads) are only emitted by the builtin bittorrent engine;
	// external clients map their equivalents to StatusDownloading.
	StatusFetching TorrentStatus = "fetching"
	StatusStalled  TorrentStatus = "stalled"
	StatusChecking TorrentStatus = "checking"
	StatusQueued   TorrentStatus = "queued"
	StatusError    TorrentStatus = "error"
)

type Torrent struct {
	Hash     string
	Name     string
	Status   TorrentStatus
	Progress float64
	Size     int64
	SavePath string
	// Done is the bytes of the wanted files the client holds, checked.
	Done int64
	// Halted reports a torrent its client is not trying to download just now:
	// paused, queued, checking or moving data, or in error. Fetching a
	// magnet's metadata is trying.
	Halted bool
	// DownloadSpeed is bytes/sec (0 when idle/unknown). ETA is seconds to
	// completion; the qBittorrent ∞ sentinel (8640000) is normalized to 0.
	DownloadSpeed int64
	ETA           int64
	// SeedingStopped reports that the client has stopped seeding this torrent
	// because a configured seed_ratio/seed_time limit was reached. Only the
	// builtin engine sets it — the external clients enforce their own ratio
	// rules and expose no equivalent, so they always report false and the
	// seed-complete sweep never acts on them.
	SeedingStopped bool
	// Ratio is bytes uploaded over the torrent's size. Only the builtin
	// engine fills it; rotation at the engine's cap is its only reader.
	Ratio float64
	// Foreign marks a listed torrent that does not carry streamline's mark in
	// its client: Transmission's `streamline` label, or Deluge's Label-plugin
	// `streamline` label. It is somebody else's torrent, so adoption never
	// proposes, imports or removes it; the seeding set and the free-space
	// check still count it, since it holds files and disk all the same.
	// qBittorrent's ListTorrents and GetTorrent see its `streamline` category
	// alone, so only ListAllTorrents reports one there; the builtin engine
	// holds nothing else. Deluge's GetTorrent leaves it false.
	Foreign bool
}

// TorrentSource is what the manager hands to Client.AddTorrent.
// Exactly one of Bytes or Magnet must be set: the manager fetches http(s)
// .torrent URLs itself (so download clients in network-isolated containers
// don't need to reach the indexer) and passes magnet URIs straight through.
type TorrentSource struct {
	Bytes  []byte // raw .torrent file contents
	Magnet string // magnet:?xt=urn:btih:... URI
	// WantedFiles selects which files to download, by metainfo index. nil means
	// every file. Ignored for a magnet source.
	WantedFiles []int
	// Selective marks a grab carrying a wanted set even when WantedFiles is nil
	// (a magnet) — the signal not to start downloading everything (spec §4.3).
	Selective bool
}

// TorrentFile is one file inside a torrent. Index is the client's own
// ordering and is what SetWantedFiles addresses.
type TorrentFile struct {
	Index  int
	Path   string // path within the torrent, forward slashes
	Size   int64
	Wanted bool
}

// MagnetMetadataFetcher is an optional Client capability: resolve a magnet's
// metainfo without (or before) admitting the torrent, so a selective magnet
// grab can take the exact .torrent path instead of the pending fallback.
// Deluge implements it via core.prefetch_magnet_metadata (spec §4.2).
// Transmission does not. The builtin engine fetches a magnet's metainfo only
// for a person's file preview (ProbeMagnet), not through this interface: its
// probe starts a client of its own, a cost a grab should not pay.
type MagnetMetadataFetcher interface {
	FetchMagnetMetadata(ctx context.Context, magnet string) ([]byte, error)
}

type Client interface {
	AddTorrent(ctx context.Context, src TorrentSource) (string, error)
	GetTorrent(ctx context.Context, hash string) (*Torrent, error)
	ListTorrents(ctx context.Context) ([]Torrent, error)
	RemoveTorrent(ctx context.Context, hash string, deleteFiles bool) error
	PauseTorrent(ctx context.Context, hash string) error
	ResumeTorrent(ctx context.Context, hash string) error
	TestConnection(ctx context.Context) error
	// ListFiles returns the torrent's files. An empty slice with a nil error
	// means metadata is not yet available — the caller retries.
	ListFiles(ctx context.Context, hash string) ([]TorrentFile, error)
	// SetWantedFiles makes exactly `wanted` (indexes) downloaded and skips
	// every other file. ErrNotSupported flips the record to unsupported.
	SetWantedFiles(ctx context.Context, hash string, wanted []int) error
}

// FreeSpacer is an optional Client capability: the bytes free on the disk the
// client downloads to, as the client measures it, since it may run on another
// host. A client without it is never refused a grab for space.
type FreeSpacer interface {
	FreeSpace(ctx context.Context) (int64, error)
}

// AllLister is an optional Client capability: every torrent the client holds,
// for a client whose ListTorrents answers a part of them.
type AllLister interface {
	ListAllTorrents(ctx context.Context) ([]Torrent, error)
}

// MarkIgnorer is an optional Client capability: whether the client drops the
// mark streamline puts on the torrents it adds, so that a missing one says
// nothing about who a torrent belongs to.
type MarkIgnorer interface {
	IgnoresMark(ctx context.Context) (bool, error)
}

// TorrentLimiter is an optional Client capability: how many torrents the
// client holds at most, as it enforces it. The builtin engine is the one that
// has such a limit.
type TorrentLimiter interface {
	TorrentLimit() int
}

var (
	_ FreeSpacer = (*QBittorrent)(nil)
	_ FreeSpacer = (*Transmission)(nil)
	_ FreeSpacer = (*Deluge)(nil)
)
