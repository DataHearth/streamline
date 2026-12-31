package download

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/otelx"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// MaxTorrentFileSize caps a .torrent payload at 16 MiB — well above any
// real-world metainfo file but small enough that a misbehaving indexer can't
// stream us out of memory. Exported because the same ceiling has to hold for a
// .torrent an operator uploads through the API, which never passes through the
// fetch path below.
const MaxTorrentFileSize = 16 * 1024 * 1024

// Categorised download-client failures. Handlers map these to 422 with
// friendly messages; anything not matching is a 500 internal error.
var (
	ErrUnsupportedClient = errors.New("unsupported download client type")
	ErrUnreachable       = errors.New("download client unreachable")
	ErrUnauthorized      = errors.New("download client credentials rejected")
	ErrUnexpectedStatus  = errors.New("download client returned unexpected status")
	ErrBadResponse       = errors.New("download client returned malformed response")
	ErrTorrentNotFound   = errors.New("torrent not found in download client")
	ErrTorrentRefused    = errors.New("download client refused the torrent")
	ErrUntrustedSource   = errors.New(
		"download URL does not belong to a configured indexer",
	)
	// ErrTorrentAlreadyExists is returned by AddTorrent when the download
	// client refuses the add because the infohash is already present. The
	// caller treats this as a soft skip — no grab_failures increment, no
	// new DownloadRecord — since state has drifted, not a real failure.
	ErrTorrentAlreadyExists = errors.New("torrent already exists in download client")
	// ErrAlreadyDownloading refuses an automatic grab for a movie or an
	// episode that already has a download in flight. No strike: the release
	// is not at fault.
	ErrAlreadyDownloading = errors.New(
		"a download for this title is already in flight",
	)
	// ErrUnsafeTorrentName is returned when a client-supplied torrent name
	// would place the save path outside the configured download directory, or
	// on data another torrent owns.
	ErrUnsafeTorrentName = errors.New(
		"torrent name cannot be used in the download path",
	)
	// ErrRecordHeld is returned by the queue verbs for a record parked by
	// import verification. Its download is finished, so pause/resume/cancel
	// have nothing to act on — POST /downloads/{id}/resolve owns it.
	ErrRecordHeld = errors.New("download record is held for review")
	// ErrNotSupported is returned by ListFiles/SetWantedFiles on a download
	// client that has no notion of per-file selection.
	ErrNotSupported = errors.New("file selection not supported")
	// ErrNoWantedFiles is returned by grab when a selective download's
	// keep-set matches nothing: no file of an episode grab names a wanted
	// episode, or no folder of a discography pack matches a linked album that
	// still wants a track. Grabbing it would waste bandwidth on a torrent that
	// can never fill the gap. Raised before the download client is contacted.
	ErrNoWantedFiles = errors.New("release contains no wanted file")
	// ErrClientFull is returned by a download client that holds as many
	// torrents as it will take. The builtin engine is the one that says so.
	ErrClientFull = errors.New(
		"download client holds its maximum number of torrents",
	)
	// ErrNoSpace is returned by grab when the release would not fit on the
	// download client's disk beside what its active downloads still have to
	// write, keeping download.space_reserve_gb free.
	ErrNoSpace = errors.New("not enough space on the download disk")
	// ErrCueImage is returned by an album grab whose .torrent lists disc
	// images split by a CUE sheet, which the album importer refuses: grabbing it
	// would only download a release that cannot be imported.
	ErrCueImage = errors.New(library.CueImageReason)
)

// downloadSavePath joins a client-supplied torrent name onto the configured
// download path. The name is attacker-controlled all the way from the tracker
// and the result is later used as an import *source*, so both the name and the
// joined result are checked: filepath.Join cleans as it joins, so a name like
// "../../etc" would otherwise collapse the download root away entirely.
func downloadSavePath(name string) (string, error) {
	if name == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, `/\`) {
		return "", fmt.Errorf("%w: %q", ErrUnsafeTorrentName, name)
	}
	root := config.Get().Library.DownloadPath
	path := filepath.Join(root, name)
	if !library.PathUnderRoot(path, root) {
		return "", fmt.Errorf("%w: %q", ErrUnsafeTorrentName, name)
	}
	return path, nil
}

// MapClientPath rewrites a path as a download client reported it into this
// process's view, per download.path_mappings. First matching prefix wins, and
// an unmatched path is returned unchanged — with no mappings configured (the
// single-host default) this is the identity.
func MapClientPath(p string) string {
	if p == "" {
		return p
	}
	for _, m := range config.Get().Download.PathMappings {
		if m.From == "" || m.To == "" || !library.PathUnderRoot(p, m.From) {
			continue
		}
		rel, err := filepath.Rel(m.From, p)
		if err != nil {
			continue
		}
		return filepath.Join(m.To, rel)
	}
	return p
}

var (
	tracer = otel.Tracer("github.com/datahearth/streamline/internal/download")
	meter  = otel.Meter("github.com/datahearth/streamline/internal/download")

	grabCounter      metric.Int64Counter
	grabDuration     metric.Float64Histogram
	statusCheckCount metric.Int64Counter
	completedCount   metric.Int64Counter
	testCounter      metric.Int64Counter
	orphanCounter    metric.Int64Counter
	// adoptCounter and selectionCounter cover the two sweeps that run on every
	// monitor tick. Span attributes alone are invisible unless that
	// particular tick happens to be sampled — so without these a flood of
	// unidentified adoptions (a misconfigured client category) or a run of
	// zero-match magnet drops would have no signal an alert could watch.
	adoptCounter     metric.Int64Counter
	adoptPruned      metric.Int64Counter
	selectionCounter metric.Int64Counter
	seedReapCounter  metric.Int64Counter
	rotationCounter  metric.Int64Counter
	trimCounter      metric.Int64Counter
)

func init() {
	grabCounter = otelx.Must(meter.Int64Counter(
		"streamline.download.grabs",
		metric.WithDescription("Number of torrent grab attempts"),
	))
	grabDuration = otelx.Must(meter.Float64Histogram(
		"streamline.download.grab.duration",
		metric.WithDescription("Torrent grab latency"),
		metric.WithUnit("s"),
	))
	statusCheckCount = otelx.Must(meter.Int64Counter(
		"streamline.download.status_checks",
		metric.WithDescription("Number of download status poll runs"),
	))
	completedCount = otelx.Must(meter.Int64Counter(
		"streamline.download.completed",
		metric.WithDescription(
			"Number of downloads transitioned to completed/importing",
		),
	))
	testCounter = otelx.Must(meter.Int64Counter(
		"streamline.download.tests",
		metric.WithDescription(
			"Download client connection-test invocations by outcome",
		),
	))
	orphanCounter = otelx.Must(meter.Int64Counter(
		"streamline.download.orphans_purged",
		metric.WithDescription("Number of orphaned download records purged"),
	))
	adoptCounter = otelx.Must(meter.Int64Counter(
		"streamline.download.adoptions",
		metric.WithDescription("Adopted untracked torrents by outcome"),
	))
	adoptPruned = otelx.Must(meter.Int64Counter(
		"streamline.download.adoption_proposals_pruned",
		metric.WithDescription(
			"Pending adoption proposals dropped because the torrent vanished",
		),
	))
	selectionCounter = otelx.Must(meter.Int64Counter(
		"streamline.download.selection_pass",
		metric.WithDescription(
			"Deferred file-selection resolutions by outcome",
		),
	))
	seedReapCounter = otelx.Must(meter.Int64Counter(
		"streamline.download.seed_complete_removals",
		metric.WithDescription(
			"Imported builtin torrents removed with their files "+
				"once their seed limit was reached",
		),
	))
	rotationCounter = otelx.Must(meter.Int64Counter(
		"streamline.download.rotation_removals",
		metric.WithDescription(
			"Imported builtin torrents removed with their files "+
				"to make room in a full engine",
		),
	))
	trimCounter = otelx.Must(meter.Int64Counter(
		"streamline.download.limit_removals",
		metric.WithDescription(
			"Imported builtin torrents removed with their files "+
				"to bring the engine back under max_torrents",
		),
	))

	// Prime instruments with 0 so series appear in the backend before the
	// first real event.
	ctx := context.Background()
	grabCounter.Add(ctx, 0)
	statusCheckCount.Add(ctx, 0)
	completedCount.Add(ctx, 0)
	testCounter.Add(ctx, 0)
	orphanCounter.Add(ctx, 0)
	seedReapCounter.Add(ctx, 0)
	rotationCounter.Add(ctx, 0)
	trimCounter.Add(ctx, 0)
	grabDuration.Record(ctx, 0)
}

// CompletedDownload pairs a finished download record with
// the local path where the torrent client saved the files.
type CompletedDownload struct {
	Record   *ent.DownloadRecord
	SavePath string
}

// Checker is the consumer-facing surface for polling completed downloads.
// jobs.DownloadMonitor accepts it so it can be driven by a fake in tests
// without pulling in the full Manager.
type Checker interface {
	CheckStatus(ctx context.Context) ([]CompletedDownload, error)
	ReconcileStrandedMedia(ctx context.Context) error
	RejectCueImages(ctx context.Context) error
	// SettleOwnerlessRecords dismisses the records still in flight for a
	// title that is gone.
	SettleOwnerlessRecords(ctx context.Context) error
}

// SelectionResolver is the consumer-facing surface for the file_selection
// scheduler job: resolving magnet-sourced selective grabs (selection_state
// pending) once the client reports the torrent's file list, or giving up
// past the selection grace window.
// The count it returns is how many pending records the pass found, which is
// what lets the job pace itself instead of polling at magnet-resolution speed
// on an install with no magnet in flight.
type SelectionResolver interface {
	RunSelectionPass(ctx context.Context) (int, error)
}

// SelectionNotifier tells whoever runs the selection pass that a grab just
// parked a record pending, so the pass can run at once rather than on its
// next tick.
type SelectionNotifier interface {
	OnSelectionPending(fn func())
}

// Downloader is the consumer-facing surface used by HTTP handlers and the
// scheduler. Implemented by the unexported download struct.
type Downloader interface {
	// Test and TestByName report whether the client answers, with a warning
	// when it does but its downloads would not be imported.
	Test(ctx context.Context, p TestParams) (*SaveWarning, error)
	TestByName(ctx context.Context, name string) (*SaveWarning, error)
	Grab(
		ctx context.Context,
		result indexer.SearchResult,
		movieID uint32,
	) (*ent.DownloadRecord, error)
	GrabEpisode(
		ctx context.Context,
		result indexer.SearchResult,
		episodeID uint32,
		wantedEpisodes []uint32,
	) (*ent.DownloadRecord, error)
	GrabAlbum(
		ctx context.Context,
		result indexer.SearchResult,
		albumID uint32,
		mode downloadrecord.ReplaceMode,
	) (*ent.DownloadRecord, error)
	// GrabArtistPack grabs a discography pack for the artist. The record is
	// filed under the artist and linked to every album of it that is
	// monitored, released, hydrated and wanted, paused or failed, which are
	// marked downloading; a pack with no such album is refused with ErrNoWantedFiles
	// before the client is contacted.
	GrabArtistPack(
		ctx context.Context,
		result indexer.SearchResult,
		artistID uint32,
		mode downloadrecord.ReplaceMode,
	) (*ent.DownloadRecord, error)
	GrabBook(
		ctx context.Context,
		result indexer.SearchResult,
		bookID uint32,
		kind mediafile.BookKind,
	) (*ent.DownloadRecord, error)
	CheckStatus(ctx context.Context) ([]CompletedDownload, error)
	ReconcileStrandedMedia(ctx context.Context) error
	RejectCueImages(ctx context.Context) error
	SettleOwnerlessRecords(ctx context.Context) error
	RemoveTorrent(
		ctx context.Context,
		downloadClientName string,
		torrentHash string,
		deleteFiles bool,
	) error
	// RemoveOwedTorrents removes the torrents of titles deleted with their
	// files, with their data, sparing any another title's record still names.
	RemoveOwedTorrents(ctx context.Context) error
	PurgeRecordForHash(ctx context.Context, torrentHash string) error
	// RejectRecordForHash is PurgeRecordForHash for a removal that also says
	// the release is not wanted: the record stays, rejected, so no automatic
	// pick takes that release for the title again.
	RejectRecordForHash(ctx context.Context, torrentHash string) error
	ListTorrentFiles(
		ctx context.Context,
		downloadClientName string,
		torrentHash string,
	) ([]TorrentFile, error)
	// TorrentStatus is what the named client currently reports for the
	// torrent; ErrTorrentNotFound once the client no longer has it.
	TorrentStatus(
		ctx context.Context,
		downloadClientName string,
		torrentHash string,
	) (TorrentStatus, error)
	Queue(ctx context.Context) (QueueSnapshot, error)
	// ForgetQueue has the next Queue read the records again whatever the age of
	// the snapshot, for a caller that just moved one: its own next read must not
	// show the download where it was.
	ForgetQueue()
	// SeedingTorrents is every torrent the enabled clients still list, which
	// the music tag writer must not write through.
	SeedingTorrents(ctx context.Context) SeedingSet
	// CancelQueueItem cancels a download. With blocklist its record stays, as
	// a rejected release the automatic picks skip for the title.
	CancelQueueItem(ctx context.Context, recordID uint32, blocklist bool) error
	PauseQueueItem(ctx context.Context, recordID uint32) error
	ResumeQueueItem(ctx context.Context, recordID uint32) error
	// ReleaseFiles lists the files of a release's .torrent without grabbing
	// it; ErrFileListUnavailable for a magnet.
	ReleaseFiles(
		ctx context.Context,
		result indexer.SearchResult,
	) ([]ReleaseFile, error)
}

const (
	// completedRecordRetention is how long completed download_records (with
	// imported_at set) are kept before cleanup deletes them.
	completedRecordRetention = 30 * 24 * time.Hour
	// failedRecordRetention is how long failed download_records are kept.
	failedRecordRetention = 14 * 24 * time.Hour
	// orphanGrace is how long a "downloading" record is spared before a
	// not-found torrent in the client is treated as orphaned — guards a
	// record grabbed shortly before a cleanup tick.
	orphanGrace = 1 * time.Hour
	// monitorOrphanGrace is the equivalent for the frequent download-monitor
	// pass: short enough to clear a download cancelled in the client within a
	// couple of minutes, long enough to ride out the gap between grabbing a
	// torrent and the client listing it.
	monitorOrphanGrace = 2 * time.Minute
)

// Cleaner is the consumer-facing surface for the cleanup scheduler job
// (jobs.Cleanup).
type Cleaner interface {
	PurgeOldRecords(ctx context.Context) error
	PurgeOrphanedTorrents(ctx context.Context) error
}

// SeedReaper removes builtin-engine torrents whose seed limit has been
// reached and whose download the importer already finished. Driven by the
// download monitor tick alongside the completion and adoption passes.
type SeedReaper interface {
	RemoveSeedCompleteTorrents(ctx context.Context) error
	// TrimOverLimitTorrents removes, with their files, the imported torrents
	// the builtin engine holds past its max_torrents.
	TrimOverLimitTorrents(ctx context.Context) error
}

// Adopter scans enabled download clients for untracked managed-category
// torrents and either auto-imports them (returning those record IDs for the
// caller to enqueue) or files a pending proposal. Driven by the download poll
// job after the completion pass.
type Adopter interface {
	AdoptManualTorrents(ctx context.Context) ([]uint32, error)
}

// download coordinates sending torrents to download clients and tracking
// their progress in the database.
type download struct {
	db      db.Store
	builtin Client // engine for client_type "builtin"; nil when not configured

	qmu   sync.Mutex
	qSnap []QueueEntry
	qAt   time.Time
	// qOld is set without qmu, which a refresh holds while it waits on clients.
	qOld atomic.Bool

	// reachable holds client name → last observed reachability, written by the
	// adoption sweep and read by the gauge in reachability.go.
	reachable  sync.Map
	gaugesOnce sync.Once

	idle     idleTracker
	grabbing hashLocks
	rotateMu sync.Mutex

	cueMu      sync.Mutex
	cueChecked map[uint32]struct{}

	selectionPending atomic.Pointer[func()]
}

// hashLocks serialises grabs of one info hash. The in-flight lookup and the
// record insert are separate statements, and AddTorrent on the builtin engine
// answers a held hash with success, so without it two concurrent grabs of one
// release both pass the lookup and both file a record.
type hashLocks struct {
	mu sync.Mutex
	m  map[string]*hashLock
}

type hashLock struct {
	mu   sync.Mutex
	refs int
}

func (l *hashLocks) lock(hash string) func() {
	l.mu.Lock()
	if l.m == nil {
		l.m = map[string]*hashLock{}
	}
	hl := l.m[hash]
	if hl == nil {
		hl = &hashLock{}
		l.m[hash] = hl
	}
	hl.refs++
	l.mu.Unlock()

	hl.mu.Lock()
	return func() {
		hl.mu.Unlock()
		l.mu.Lock()
		hl.refs--
		if hl.refs == 0 {
			delete(l.m, hash)
		}
		l.mu.Unlock()
	}
}

// New builds the download manager. builtin may be nil (no engine configured);
// callers must pass an untyped nil, not a typed-nil concrete pointer.
func New(store db.Store, builtin Client) Downloader {
	return &download{db: store, builtin: builtin}
}

const queueRefreshTTL = 2 * time.Second

// QueueEntry is one in-flight download enriched with live client telemetry.
type QueueEntry struct {
	RecordID uint32
	Status   string // downloading | importing | paused | error | held
	// HoldReasons is set only on a held entry: the checks import verification
	// failed, which is what the resolve dialog shows.
	HoldReasons  []schema.HoldReason
	Title        string
	Quality      string
	ReleaseGroup string
	Movie        *ent.Movie
	// Album is set for an album record (its artist eager-loaded), Artist for a
	// discography pack, Book for a book slot; each lets the activity page
	// title the row.
	Album *ent.Album
	// Track is set on a single-track upload, beside Album.
	Track  *ent.Track
	Artist *ent.Artist
	Book   *ent.Book
	// BookKind is the slot a book record fills: ebook or audiobook.
	BookKind string
	// PackAlbumIDs are the albums a discography pack is expected to cover,
	// PackAlbumTitles their titles in the same order.
	PackAlbumIDs []uint32
	// EpisodeCount is how many episodes a TV download is for.
	EpisodeCount    int
	PackAlbumTitles []string
	// Episode is set for TV download records (with season + show eager-loaded);
	// nil for movie records. With Scope it titles the row.
	Episode *ent.Episode
	// Scope mirrors download_record.scope: what a TV record covers, empty
	// when the record carries none.
	Scope          string
	Indexer        string
	DownloadClient string
	// TorrentHash is the record's info hash in DownloadClient, empty when it
	// has none; the activity page links it to the torrent's own details.
	TorrentHash string
	// Uploaded marks a record whose files were uploaded, not downloaded.
	Uploaded      bool
	Size          int64
	Progress      float64
	DownloadSpeed int64
	ETA           int64
	// Idle is how long the download has gone without receiving anything, the
	// time its client was not trying left out.
	Idle time.Duration
	// Replaceable is a download another release can take over from. NextStep
	// is what will become of a stalled one on its own, and NextStepAt when,
	// zero for a step that has no time. NextStepRelease is the silent
	// replacement a NextHold waits on.
	Replaceable     bool
	NextStep        NextStep
	NextStepAt      time.Time
	NextStepRelease string
	FailureReason   string
	CreatedAt       time.Time
	// SelectionState mirrors download_record.selection_state.
	SelectionState string
	// SelectedFiles is the kept indexes when SelectionState is "applied"; nil
	// otherwise.
	SelectedFiles []int
	SelectedBytes int64
}

// QueueSnapshot is the cached live-queue view with its capture time.
type QueueSnapshot struct {
	Items       []QueueEntry
	RefreshedAt time.Time
}

// queueClientTimeout bounds one client read of a queue refresh. The refresh
// runs under qmu, so every reader of the queue waits at most this long behind
// a client that does not answer. A variable so a spec can shorten it.
var queueClientTimeout = 2 * time.Second

// Restorer is implemented by a client that starts answering before it holds
// every torrent it had (the builtin engine re-adds its sessions in the
// background at boot, and each of its lookups waits for that to end). The
// queue refresh skips a restoring client instead of waiting on it.
type Restorer interface {
	Restoring() bool
}

// errClientRestoring is the queue refresh's reason for not reading a client
// that is still restoring. It is never ErrTorrentNotFound: the torrent may be
// one the client has yet to re-add.
var errClientRestoring = errors.New("download client is restoring its torrents")

// Queue returns the live download queue from a short-TTL cached snapshot.
// Concurrent callers collapse onto one refresh (double-checked under qmu);
// a failed refresh degrades to the last good snapshot instead of erroring.
func (d *download) Queue(ctx context.Context) (QueueSnapshot, error) {
	d.qmu.Lock()
	defer d.qmu.Unlock()

	// Cleared before the read, so a record moved while it runs asks for another.
	old := d.qOld.Swap(false)
	if old || d.qAt.IsZero() || time.Since(d.qAt) >= queueRefreshTTL {
		snap, err := d.refreshQueue(ctx, d.qSnap)
		if err != nil {
			if d.qAt.IsZero() {
				return QueueSnapshot{}, err
			}
			slog.WarnContext(ctx,
				"queue refresh failed; serving stale snapshot",
				"error", err, "stale.age", time.Since(d.qAt).String())
		} else {
			d.qSnap, d.qAt = snap, time.Now()
		}
	}
	return QueueSnapshot{Items: d.qSnap, RefreshedAt: d.qAt}, nil
}

func (d *download) ForgetQueue() { d.qOld.Store(true) }

// refreshQueue builds the queue from the active records and one bounded read
// of each downloading record's client. A client that is restoring, does not
// answer within queueClientTimeout or fails leaves its entry with the status
// and progress prev held for that record (the record's own status and no
// progress when prev has none); only a client answering that it does not have
// the torrent drops them. The snapshot is shared by every reader, so the
// client reads are detached from the triggering request's cancellation: a
// caller that hung up must not cache a queue without progress for the next.
func (d *download) refreshQueue(
	ctx context.Context,
	prev []QueueEntry,
) ([]QueueEntry, error) {
	ctx, span := tracer.Start(ctx, "download.queue")
	defer span.End()

	records, err := d.db.ListActiveDownloadRecords(ctx)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	last := make(map[uint32]QueueEntry, len(prev))
	for _, e := range prev {
		last[e.RecordID] = e
	}
	readCtx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx), queueClientTimeout)
	defer cancel()

	unproven := sync.OnceValue(func() *ent.DownloadRecord {
		return d.unprovenReplacement(readCtx, records)
	})
	entries := make([]QueueEntry, len(records))
	var (
		wg      sync.WaitGroup
		unread  atomic.Int64
		pending atomic.Int64
	)
	for i, rec := range records {
		entries[i] = baseQueueEntry(rec)
		if rec.Status == downloadrecord.StatusDownloading {
			entries[i].Idle = d.idle.get(rec)
			entries[i].Replaceable = Replaceable(rec)
		}
		dc, ok := config.FindDownloadClient(rec.DownloadClientName)
		if rec.Status != downloadrecord.StatusDownloading ||
			!ok || rec.TorrentHash == "" {
			continue
		}
		i, rec, dc := i, rec, dc
		wg.Go(func() {
			t, client, err := d.queueTorrent(readCtx, dc, rec.TorrentHash)
			if err != nil {
				if errors.Is(err, ErrTorrentNotFound) {
					slog.WarnContext(ctx,
						"queue: torrent gone from client",
						"hash", rec.TorrentHash, "error", err)
					return
				}
				slog.DebugContext(ctx,
					"queue: get torrent failed",
					"client", dc.Name, "hash", rec.TorrentHash,
					"error", err)
				unread.Add(1)
				if errors.Is(err, errClientRestoring) {
					pending.Add(1)
				}
				if e, ok := last[rec.ID]; ok && liveQueueEntry(e.Status) {
					entries[i].Progress = e.Progress
					entries[i].Status = e.Status
				}
				return
			}
			entries[i].Progress = t.Progress
			entries[i].DownloadSpeed = t.DownloadSpeed
			entries[i].ETA = t.ETA
			entries[i].Status = liveQueueStatus(t.Status)
			if entries[i].Status == "downloading" && !t.Halted &&
				t.DownloadSpeed == 0 && entries[i].Idle >= stalledAfter {
				entries[i].Status = "stalled"
			}
			if entries[i].Status == "stalled" {
				entries[i].NextStep, entries[i].NextStepAt = d.nextStep(
					readCtx, rec, entries[i].Idle,
					markStep(readCtx, dc, client, t), unproven(), time.Now())
				if entries[i].NextStep == NextHold {
					entries[i].NextStepRelease = unproven().Title
				}
			}
		})
	}
	wg.Wait()
	span.SetAttributes(
		attribute.Int("queue.entries", len(entries)),
		attribute.Int64("queue.unread", unread.Load()),
		attribute.Int64("queue.restoring", pending.Load()),
	)
	sortQueue(entries)
	return entries, nil
}

// queueTorrent is one client read of a queue refresh: no read at all of a
// client that is restoring, a read cut at ctx's deadline otherwise.
func (d *download) queueTorrent(
	ctx context.Context,
	dc config.DownloadClientEntry,
	hash string,
) (*Torrent, Client, error) {
	client, err := d.buildClient(dc)
	if err != nil {
		return nil, nil, fmt.Errorf("build client: %w", err)
	}
	if r, ok := client.(Restorer); ok && r.Restoring() {
		return nil, nil, errClientRestoring
	}
	t, err := client.GetTorrent(ctx, hash)
	return t, client, err
}

// liveQueueEntry reports whether status is one a client read gives a
// downloading record, the only ones an unread client's entry carries over.
func liveQueueEntry(status string) bool {
	switch status {
	case "downloading", "stalled", "queued", "paused", "error":
		return true
	}
	return false
}

// sortQueue orders the queue by how close an entry is to the library: an
// import first, then what waits on a person (held, error), then downloads
// that are moving, then stalled, queued and paused ones. Within a rank the
// furthest along comes first, then the newest. Newest first alone left a
// download about to finish anywhere in the list; sharing a rank with the
// active downloads scattered stalled rows between them by progress. Queued
// ones go oldest first whatever their progress: that is the order they start.
func sortQueue(entries []QueueEntry) {
	sort.SliceStable(entries, func(a, b int) bool {
		ea, eb := entries[a], entries[b]
		if ra, rb := queueRank(ea.Status), queueRank(eb.Status); ra != rb {
			return ra < rb
		}
		if ea.Status == "queued" {
			return ea.CreatedAt.Before(eb.CreatedAt)
		}
		if ea.Progress != eb.Progress {
			return ea.Progress > eb.Progress
		}
		return ea.CreatedAt.After(eb.CreatedAt)
	})
}

func queueRank(status string) int {
	switch status {
	case "importing":
		return 0
	case "held":
		return 1
	case "error":
		return 2
	case "downloading":
		return 3
	case "stalled":
		return 4
	case "queued":
		return 5
	default:
		return 6
	}
}

func baseQueueEntry(rec *ent.DownloadRecord) QueueEntry {
	e := QueueEntry{
		RecordID:       rec.ID,
		Status:         "downloading",
		Title:          rec.Title,
		Quality:        rec.Quality,
		ReleaseGroup:   rec.ReleaseGroup,
		Movie:          rec.Edges.Movie,
		Album:          rec.Edges.Album,
		Track:          rec.Edges.Track,
		Artist:         rec.Edges.Artist,
		Book:           rec.Edges.Book,
		BookKind:       string(rec.BookKind),
		Uploaded:       rec.Uploaded,
		Episode:        rec.Edges.AnchorEpisode,
		Scope:          string(rec.Scope),
		Size:           rec.Size,
		FailureReason:  rec.FailureReason,
		CreatedAt:      rec.CreateTime,
		SelectionState: string(rec.SelectionState),
		SelectedFiles:  rec.SelectedFiles,
		SelectedBytes:  rec.SelectedBytes,
	}
	switch rec.Status {
	case downloadrecord.StatusImporting:
		e.Status = "importing"
		e.Progress = 1.0
	case downloadrecord.StatusHeld:
		e.Status = "held"
		e.Progress = 1.0
		e.HoldReasons = rec.HoldReasons
	}
	albums := slices.Clone(rec.Edges.Albums)
	slices.SortFunc(
		albums,
		func(a, b *ent.Album) int { return cmp.Compare(a.ID, b.ID) },
	)
	for _, a := range albums {
		e.PackAlbumIDs = append(e.PackAlbumIDs, a.ID)
		e.PackAlbumTitles = append(e.PackAlbumTitles, a.Title)
	}
	e.EpisodeCount = len(rec.Edges.Episodes)
	e.Indexer = rec.IndexerName
	e.DownloadClient = rec.DownloadClientName
	e.TorrentHash = rec.TorrentHash
	return e
}

func liveQueueStatus(s TorrentStatus) string {
	switch s {
	case StatusPaused:
		return "paused"
	case StatusStalled:
		return "stalled"
	case StatusQueued:
		return "queued"
	case StatusError:
		return "error"
	default:
		return "downloading"
	}
}

// CancelQueueItem removes the torrent (and its partial files) from the
// client, deletes the record, and reverts what it was for at once: the movie
// to "wanted" when it has no file, and every episode, album and book slot the
// record left "downloading" through ReconcileStrandedMedia — the same pass
// PurgeRecordForHash runs, since a cancel issued through streamline is as
// final as a removal from the Torrents page. Without it those waited for the
// next download-monitor tick, reading as downloading with nothing in the
// queue and skipped by every search. A NotFound record propagates so the
// handler can 404, a held one yields ErrRecordHeld so it can 409.
func (d *download) CancelQueueItem(
	ctx context.Context,
	recordID uint32,
	blocklist bool,
) error {
	rec, err := d.db.FindActiveDownloadRecordByID(ctx, recordID)
	if err != nil {
		return err
	}
	if rec.Status == downloadrecord.StatusHeld {
		return ErrRecordHeld
	}
	if dc, ok := config.FindDownloadClient(
		rec.DownloadClientName,
	); ok &&
		rec.TorrentHash != "" {
		if client, berr := d.buildClient(dc); berr == nil {
			if rerr := client.RemoveTorrent(
				ctx, rec.TorrentHash, true); rerr != nil {
				slog.WarnContext(ctx, "cancel: remove torrent failed",
					"hash", rec.TorrentHash, "error", rerr)
			}
		}
	}
	if blocklist {
		// The cancellation below is the event this files.
		if err := d.db.RejectCancelledRecord(
			events.SuppressDownloadStatus(ctx), recordID, cancelledByHandReason,
		); err != nil {
			return fmt.Errorf("reject cancelled record: %w", err)
		}
	} else {
		if err := d.db.DeleteDownloadRecord(ctx, recordID); err != nil {
			return fmt.Errorf("delete download record: %w", err)
		}
		if m := rec.Edges.Movie; m != nil {
			if err := d.db.SettleMovieAfterDownload(ctx, m.ID); err != nil {
				return fmt.Errorf("revert movie: %w", err)
			}
		}
	}
	// The record is settled by now, so the cancel happened whatever this says: a
	// failure is logged, not returned, and the monitor's own pass retries it.
	if err := d.ReconcileStrandedMedia(ctx); err != nil {
		slog.WarnContext(
			ctx,
			"cancel: reverting the record's media failed, the monitor retries",
			"download_record.id",
			rec.ID,
			"error",
			err,
		)
	}
	if scope, id, ok := cancelledOwner(rec); ok {
		p := map[string]any{"release_title": rec.Title}
		if rec.BookKind != "" {
			p["book_kind"] = string(rec.BookKind)
		}
		if err := events.Record(
			ctx, nil, events.TypeDownloadCancelled, scope, id, p,
		); err != nil {
			slog.WarnContext(ctx, "record download cancellation event failed",
				"download_record.id", rec.ID, "error", err)
		}
	}
	return nil
}

// cancelledOwner names what a cancelled record's activity row is filed
// against, in the order the download-record hooks resolve owners: the movie,
// the anchor episode, the album, the book, then the artist of a discography
// pack. An adoption proposal matching nothing has none.
func cancelledOwner(rec *ent.DownloadRecord) (events.Scope, uint32, bool) {
	switch e := rec.Edges; {
	case e.Movie != nil:
		return events.ScopeMovie, e.Movie.ID, true
	case e.AnchorEpisode != nil:
		return events.ScopeEpisode, e.AnchorEpisode.ID, true
	case e.Album != nil:
		return events.ScopeAlbum, e.Album.ID, true
	case e.Book != nil:
		return events.ScopeBook, e.Book.ID, true
	case e.Artist != nil:
		return events.ScopeArtist, e.Artist.ID, true
	}
	return 0, 0, false
}

func (d *download) PauseQueueItem(ctx context.Context, recordID uint32) error {
	return d.queueClientAction(ctx, recordID, Client.PauseTorrent)
}

func (d *download) ResumeQueueItem(ctx context.Context, recordID uint32) error {
	return d.queueClientAction(ctx, recordID, Client.ResumeTorrent)
}

// queueClientAction loads an in-flight record and applies a torrent-level
// client verb (pause/resume) to it. NotFound propagates for the handler 404,
// ErrRecordHeld for its 409.
func (d *download) queueClientAction(
	ctx context.Context,
	recordID uint32,
	fn func(Client, context.Context, string) error,
) error {
	rec, err := d.db.FindActiveDownloadRecordByID(ctx, recordID)
	if err != nil {
		return err
	}
	if rec.Status == downloadrecord.StatusHeld {
		return ErrRecordHeld
	}
	dc, ok := config.FindDownloadClient(rec.DownloadClientName)
	if !ok || rec.TorrentHash == "" {
		return fmt.Errorf("download record %d has no torrent", recordID)
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return err
	}
	return fn(client, ctx, rec.TorrentHash)
}

type automaticKey struct{}

// Automatic marks ctx as an unattended pass (a feed scan, a missing search),
// whose grabs leave a movie or an episode with a download in flight alone.
func Automatic(ctx context.Context) context.Context {
	return context.WithValue(ctx, automaticKey{}, true)
}

// IsAutomatic reports whether ctx was marked by Automatic.
func IsAutomatic(ctx context.Context) bool {
	marked, _ := ctx.Value(automaticKey{}).(bool)
	return marked
}

// Grab picks the highest-priority enabled download client, sends the torrent,
// creates a DownloadRecord in "downloading" status, and flips the movie's status
// so UI + sync logic see the transition.
func (d *download) Grab(
	ctx context.Context,
	result indexer.SearchResult,
	movieID uint32,
) (*ent.DownloadRecord, error) {
	return d.grab(ctx, result, movieID, 0, 0, 0, "", nil)
}

type scopeKey struct{}

// Scoped marks ctx with what the TV release about to be grabbed covers: one
// episode, a season pack or a whole-series pack. GrabEpisode stores it on the
// record it creates, which is filed under one episode whatever it covers.
func Scoped(ctx context.Context, scope downloadrecord.Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope)
}

// ScopeOf is the scope ctx was marked with, empty when it carries none.
func ScopeOf(ctx context.Context) downloadrecord.Scope {
	scope, _ := ctx.Value(scopeKey{}).(downloadrecord.Scope)
	return scope
}

// GrabEpisode mirrors Grab for a TV episode. Episode status transitions are
// owned by the caller (the TV missing searcher), so this does not touch episode
// rows. wantedEpisodes is the set of episode IDs this release is grabbed to
// fill/replace — nil or empty means non-selective (grab everything). It
// gates the Flow A keep-set resolution in grab. The record takes the scope
// ctx carries (Scoped), and none when the caller set none.
func (d *download) GrabEpisode(
	ctx context.Context,
	result indexer.SearchResult,
	episodeID uint32,
	wantedEpisodes []uint32,
) (*ent.DownloadRecord, error) {
	return d.grab(ctx, result, 0, episodeID, 0, 0, "", wantedEpisodes)
}

// GrabAlbum mirrors Grab for a music album: one record for the album's
// tracks, created with the replace mode the importer will apply. Album status
// transitions are owned by the caller.
func (d *download) GrabAlbum(
	ctx context.Context,
	result indexer.SearchResult,
	albumID uint32,
	mode downloadrecord.ReplaceMode,
) (*ent.DownloadRecord, error) {
	return d.grabWith(
		ctx, result, 0, 0, albumID, 0, "", nil,
		grabTarget{replaceMode: mode},
	)
}

// GrabBook mirrors Grab for one slot of a book: the record carries the slot
// kind so the importer files the download into the right one. Slot status
// transitions are owned by the caller.
func (d *download) GrabBook(
	ctx context.Context,
	result indexer.SearchResult,
	bookID uint32,
	kind mediafile.BookKind,
) (*ent.DownloadRecord, error) {
	return d.grab(ctx, result, 0, 0, 0, bookID, kind, nil)
}

func (d *download) GrabArtistPack(
	ctx context.Context,
	result indexer.SearchResult,
	artistID uint32,
	mode downloadrecord.ReplaceMode,
) (*ent.DownloadRecord, error) {
	albums, err := d.db.ListPackAlbums(ctx, artistID)
	if err != nil {
		return nil, fmt.Errorf("list pack albums: %w", err)
	}
	if len(albums) == 0 {
		return nil, fmt.Errorf("%w: no album of the artist is waiting for %s",
			ErrNoWantedFiles, result.Title)
	}
	ids := make([]uint32, len(albums))
	for i, a := range albums {
		ids[i] = a.ID
	}
	rec, err := d.grabTarget(
		ctx,
		result,
		grabTarget{artistID: artistID, packAlbumIDs: ids, replaceMode: mode},
	)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err := d.db.SetAlbumStatus(
			ctx,
			id,
			[]album.Status{
				album.StatusWanted,
				album.StatusPaused,
				album.StatusFailed,
			},
			album.StatusDownloading,
		); err != nil {
			slog.WarnContext(ctx, "mark pack album downloading failed",
				"album.id", id, "error", err)
		}
	}
	return rec, nil
}

// pendingSelection carries Flow A's resolved keep-set from resolveTorrentSource
// through CreateDownloadRecord to the post-add SetWantedFiles confirmation.
type pendingSelection struct {
	files []int
	bytes int64
}

// episodeSelection is Flow A's keep-set for an episode grab. Nil means take the
// torrent whole; ErrNoWantedFiles means the release serves no wanted episode.
func (d *download) episodeSelection(
	ctx context.Context,
	files []metaFile,
	episodeID uint32,
	wantedEpisodes []uint32,
) (*pendingSelection, error) {
	show, err := d.db.TVShowForEpisode(ctx, episodeID)
	if err != nil {
		slog.DebugContext(ctx, "grab: tv show lookup failed; whole-torrent grab",
			"episode.id", episodeID, "error", err)
		return nil, nil
	}
	keep, keptBytes, matched := computeKeepSet(files, show, wantedEpisodes)
	switch {
	case matched == 0:
		return nil, ErrNoWantedFiles
	case len(keep) == len(files) || matched == countVideoCandidates(files):
		// Every candidate serves a wanted episode: not selective.
		return nil, nil
	}
	return &pendingSelection{files: keep, bytes: keptBytes}, nil
}

// musicSelection is Flow A's keep-set for an album or a discography pack grab.
// Nil means take the torrent whole; ErrNoWantedFiles means no folder of a pack
// matches a linked album that still wants a track. alb is the album grab's
// album, nil when it could not be loaded.
func (d *download) musicSelection(
	ctx context.Context,
	files []metaFile,
	t grabTarget,
	albumID uint32,
	alb *ent.Album,
) (*pendingSelection, error) {
	switch {
	case albumID != 0:
		if alb == nil {
			return nil, nil
		}
		return albumKeepSet(files, alb, t.replaceMode), nil
	case t.artistID != 0:
		albums := make([]*ent.Album, 0, len(t.packAlbumIDs))
		for _, id := range t.packAlbumIDs {
			alb, err := d.db.FindAlbumByID(ctx, id)
			if err != nil {
				slog.DebugContext(ctx,
					"grab: pack album lookup failed; whole-torrent grab",
					"album.id", id, "error", err)
				return nil, nil
			}
			albums = append(albums, alb)
		}
		sel, matched := packKeepSet(files, albums, t.replaceMode)
		if matched == 0 {
			return nil, ErrNoWantedFiles
		}
		return sel, nil
	}
	return nil, nil
}

// grabTarget carries what the positional ids of grab cannot: a discography
// pack's artist and the albums it links, and the replace mode the record is
// created with.
type grabTarget struct {
	artistID     uint32
	packAlbumIDs []uint32
	replaceMode  downloadrecord.ReplaceMode
}

// grabTarget is grab for a target the positional ids cannot name.
func (d *download) grabTarget(
	ctx context.Context,
	result indexer.SearchResult,
	t grabTarget,
) (*ent.DownloadRecord, error) {
	return d.grabWith(ctx, result, 0, 0, 0, 0, "", nil, t)
}

// grab is the shared torrent-grab path. Exactly one of
// movieID/episodeID/albumID/bookID is non-zero; it drives the span/log naming,
// which DownloadRecord edge links the record (albumID sets the album edge,
// bookID the book edge with bookKind as its slot), and (movies only) whether
// the Movie status is flipped.
func (d *download) grab(
	ctx context.Context,
	result indexer.SearchResult,
	movieID, episodeID, albumID, bookID uint32,
	bookKind mediafile.BookKind,
	wantedEpisodes []uint32,
) (*ent.DownloadRecord, error) {
	return d.grabWith(
		ctx, result, movieID, episodeID, albumID, bookID, bookKind,
		wantedEpisodes, grabTarget{},
	)
}

func (d *download) grabWith(
	ctx context.Context,
	result indexer.SearchResult,
	movieID, episodeID, albumID, bookID uint32,
	bookKind mediafile.BookKind,
	wantedEpisodes []uint32,
	target grabTarget,
) (*ent.DownloadRecord, error) {
	spanName, mediaAttr := "download.grab", attribute.Int64(
		"movie.id",
		int64(movieID),
	)
	if episodeID != 0 {
		spanName, mediaAttr = "download.grab_episode", attribute.Int64(
			"episode.id",
			int64(episodeID),
		)
	}
	if albumID != 0 {
		spanName, mediaAttr = "download.grab_album", attribute.Int64(
			"album.id",
			int64(albumID),
		)
	}
	if bookID != 0 {
		spanName, mediaAttr = "download.grab_book", attribute.Int64(
			"book.id",
			int64(bookID),
		)
	}
	if target.artistID != 0 {
		spanName, mediaAttr = "download.grab_artist_pack", attribute.Int64(
			"artist.id",
			int64(target.artistID),
		)
	}
	ctx, span := tracer.Start(ctx, spanName,
		trace.WithAttributes(
			attribute.String("release.title", result.Title),
			attribute.Int64("release.size", result.Size),
			mediaAttr,
		),
	)
	defer span.End()

	start := time.Now()
	outcome := "success"
	clientName := "unknown"
	defer func() {
		attrs := metric.WithAttributes(
			attribute.String("outcome", outcome),
			attribute.String("download_client.name", clientName),
		)
		grabDuration.Record(ctx, time.Since(start).Seconds(), attrs)
		grabCounter.Add(ctx, 1, attrs)
	}()

	if err := checkReleaseSource(result.Download); err != nil {
		outcome = "untrusted_source"
		return nil, otelx.RecordSpanError(span, err)
	}

	// An unattended pass picks from a list it read when it started, and
	// another pass may have grabbed for the same title since: a second
	// release of one episode would download beside the first. A person
	// grabbing by hand may want exactly that, so only automatic grabs stop.
	rep := replacingFrom(ctx)
	if rep == nil && IsAutomatic(ctx) && (movieID != 0 || episodeID != 0) {
		episodes := wantedEpisodes
		if episodeID != 0 {
			episodes = append(slices.Clone(episodes), episodeID)
		}
		live, err := d.db.VideoHasLiveRecord(ctx, movieID, episodes)
		if err != nil {
			outcome = "live_record_lookup_failed"
			return nil, otelx.RecordSpanError(span, err)
		}
		if live {
			outcome = "already_downloading"
			return nil, otelx.RecordSpanError(
				span, fmt.Errorf("%w: %s", ErrAlreadyDownloading, result.Title),
			)
		}
	}

	dc, ok := config.PickDownloadClient()
	if !ok {
		outcome = "no_client"
		return nil, otelx.RecordSpanError(
			span,
			fmt.Errorf("no enabled download client configured"),
		)
	}
	clientName = dc.Name
	span.SetAttributes(
		attribute.String("download_client.name", dc.Name),
		attribute.String("download_client.type", dc.ClientType),
	)

	client, err := d.buildClient(dc)
	if err != nil {
		outcome = "build_client_failed"
		return nil, otelx.RecordSpanError(span, err)
	}

	src, err := resolveTorrentSource(ctx, d.db, result.Download, result.Indexer)
	if err != nil {
		outcome = "fetch_torrent_failed"
		return nil, otelx.RecordSpanError(span, &fetchError{err})
	}

	localHash := localInfoHash(src)
	if localHash != "" {
		defer d.grabbing.lock(localHash)()
	}
	if rep != nil {
		if err := d.checkReplacement(ctx, client, rep, src, localHash); err != nil {
			outcome = "replacement_refused"
			return nil, otelx.RecordSpanError(
				span, fmt.Errorf("%w: %s", err, result.Title),
			)
		}
	}

	// The CUE check and the album keep-set both read the album: it is loaded
	// once, and only when one of them needs it. A lookup failure lets the grab
	// through whole, since the importer still checks the files.
	album := sync.OnceValue(func() *ent.Album {
		alb, err := d.db.FindAlbumByID(ctx, albumID)
		if err != nil {
			slog.WarnContext(ctx,
				"grab: album lookup failed; no CUE image check or keep-set",
				"album.id", albumID, "error", err)
			return nil
		}
		return alb
	})

	// A magnet's files are unknown until a client fetches them; the monitor's
	// RejectCueImages pass catches those once they are.
	if albumID != 0 && len(src.Bytes) > 0 {
		if files, ferr := decodeTorrentFiles(src.Bytes); ferr == nil {
			paths := make([]string, len(files))
			for i, f := range files {
				paths[i] = f.Path
			}
			if hasCueSheet(paths) {
				if alb := album(); alb != nil && cueImageFor(alb, paths) {
					outcome = "cue_image"
					return nil, otelx.RecordSpanError(
						span, fmt.Errorf("%w: %s", ErrCueImage, result.Title),
					)
				}
			}
		}
	}

	// spec §4.6: a re-grab landing on a hash already tracked by a live record
	// means "I also want these episodes", not "add a duplicate torrent" —
	// checked before any client contact, and before Flow A's own decode runs,
	// since a widen recomputes the keep-set itself over the union. With
	// selective_files off there is nothing to widen, and the in-flight lookup
	// below refuses a duplicate hash instead.
	if localHash := localInfoHash(src); config.Get().Download.SelectiveFiles &&
		localHash != "" {
		live, lerr := d.db.FindWidenableDownloadRecordByHash(ctx, localHash)
		if lerr != nil {
			// Not fatal, since the grab can go on, but silence here looks
			// exactly like "no record found", which is the wrong conclusion to
			// reach quietly.
			slog.DebugContext(ctx,
				"grab: widenable record lookup failed; whole-torrent grab",
				"hash", localHash, "error", lerr)
		}
		if live != nil {
			// Widening only ever applies to a record Flow A already put through
			// selective resolution (pending/applied) with something new actually
			// being asked for — every other combination (a plain whole-torrent
			// grab, an unsupported/skipped client) is an ordinary duplicate hit.
			// Gating on selection_state rather than "links any episodes" is what
			// keeps a record whose client never resolved a selection (its state
			// is skipped or unsupported) from reaching a widen at all; every
			// episode record links its episodes, so that says nothing about
			// whether a keep-set exists to widen. An album or a pack record
			// widens only for a grab on its own album or artist: the keep-set is
			// computed from that owner's tracks.
			var widen func() (*ent.DownloadRecord, error)
			switch {
			case live.SelectionState != downloadrecord.SelectionStatePending &&
				live.SelectionState != downloadrecord.SelectionStateApplied:
			case len(wantedEpisodes) > 0:
				widen = func() (*ent.DownloadRecord, error) {
					return d.widenSelection(ctx, live, wantedEpisodes)
				}
			case albumID != 0 && live.Edges.Album != nil &&
				live.Edges.Album.ID == albumID:
				widen = func() (*ent.DownloadRecord, error) {
					return d.widenAlbumSelection(ctx, live, target.replaceMode)
				}
			case target.artistID != 0 && live.Edges.Artist != nil &&
				live.Edges.Artist.ID == target.artistID:
				widen = func() (*ent.DownloadRecord, error) {
					return d.widenPackSelection(
						ctx, live, target.packAlbumIDs, target.replaceMode,
					)
				}
			}
			if widen != nil {
				rec, werr := widen()
				gone := errors.Is(werr, ErrTorrentNotFound) &&
					live.Status == downloadrecord.StatusCompleted
				switch {
				case werr == nil:
					outcome = "widened"
				case errors.Is(werr, ErrTorrentAlreadyExists):
					outcome = "already_exists"
				case gone:
					// Imported, then removed from its client: nothing holds the
					// bytes a widen would add to, so this is a grab like any other.
					slog.InfoContext(
						ctx,
						"the imported torrent is gone from its client, adding it again",
						"record.id",
						live.ID,
						"hash",
						localHash,
					)
				default:
					outcome = "widen_failed"
				}
				if !gone {
					return rec, werr
				}
			}
			if live.Status != downloadrecord.StatusCompleted {
				outcome = "already_exists"
				return nil, otelx.RecordSpanError(span, ErrTorrentAlreadyExists)
			}
			// Completed and not widened, ineligible or its torrent gone:
			// FindWidenableDownloadRecordByHash matches it but it is not "live"
			// for dedupe purposes — see that function's doc. Fall through to a
			// normal grab.
		}
	}

	// With selective_files on the pre-check above already refused an in-flight
	// hash; off, nothing else would: the builtin engine's AddTorrent answers a
	// held hash with success.
	if localHash != "" && !config.Get().Download.SelectiveFiles {
		inFlight, lerr := d.db.FindLiveDownloadRecordByHash(ctx, localHash)
		if lerr != nil {
			slog.DebugContext(ctx, "grab: in-flight record lookup failed",
				"hash", localHash, "error", lerr)
		}
		if inFlight != nil {
			outcome = "already_exists"
			return nil, otelx.RecordSpanError(span, ErrTorrentAlreadyExists)
		}
	}

	// Flow A (spec §4.2): resolve which files the release actually needs to
	// serve wantedEpisodes, or an album's or a pack's wanted tracks, before the
	// torrent is ever added. Decode/lookup errors fall through to a
	// whole-torrent grab — selection is an optimization, never the reason a
	// grab fails; only a zero match is (it means the release cannot fill the
	// gap at all, so grabbing it wastes bandwidth with zero client contact).
	var selection *pendingSelection
	selectivePending := false
	if config.Get().Download.SelectiveFiles &&
		(len(wantedEpisodes) > 0 || albumID != 0 || target.artistID != 0) {
		// A client that can resolve a magnet's metainfo without admitting the
		// torrent (spec §4.2) lets a selective magnet grab take the exact
		// .torrent path below instead of the pending fallback. Prefetch failure
		// is not fatal — it's the same "fall through to today's behavior" rule
		// as a decode failure just below.
		if len(src.Bytes) == 0 && src.Magnet != "" {
			if fetcher, ok := client.(MagnetMetadataFetcher); ok {
				fetched, ferr := fetcher.FetchMagnetMetadata(ctx, src.Magnet)
				if ferr != nil {
					slog.WarnContext(ctx,
						"grab: magnet metadata prefetch failed; pending selection",
						"title", result.Title, "error", ferr)
				} else {
					src.Bytes, src.Magnet = fetched, ""
				}
			}
		}
		switch {
		case len(src.Bytes) > 0:
			files, ferr := decodeTorrentFiles(src.Bytes)
			if ferr != nil {
				slog.DebugContext(
					ctx,
					"grab: decode torrent files failed; whole-torrent grab",
					"title",
					result.Title,
					"error",
					ferr,
				)
			} else {
				var serr error
				if len(wantedEpisodes) > 0 {
					selection, serr = d.episodeSelection(
						ctx, files, episodeID, wantedEpisodes,
					)
				} else {
					var alb *ent.Album
					if albumID != 0 {
						alb = album()
					}
					selection, serr = d.musicSelection(
						ctx,
						files,
						target,
						albumID,
						alb,
					)
				}
				if serr != nil {
					outcome = "no_wanted_files"
					return nil, otelx.RecordSpanError(span, fmt.Errorf(
						"%w: %s", serr, result.Title))
				}
				if selection != nil {
					src.WantedFiles, src.Selective = selection.files, true
				}
			}
		default:
			// Magnet: no bytes to inspect until the client resolves metadata,
			// so the keep-set can't be computed here. Mark the grab selective
			// (so no client starts pulling everything before that resolves)
			// and park the record pending — RunSelectionPass (spec §4.5) owns
			// the keep-set once the client's ListFiles has something to report.
			src.Selective = true
			selectivePending = true
		}
	}

	size := result.Size
	if selection != nil {
		size = selection.bytes
	}
	leaving := ""
	if rep != nil {
		leaving = rep.rec.TorrentHash
	}
	if err := checkFreeSpace(ctx, client, size, leaving); err != nil {
		outcome = "no_space"
		return nil, otelx.RecordSpanError(
			span,
			fmt.Errorf("%w: %s", err, result.Title),
		)
	}

	hash, err := d.addRotating(ctx, dc, client, src)
	if err != nil {
		if errors.Is(err, ErrTorrentAlreadyExists) {
			outcome = "already_exists"
			return nil, otelx.RecordSpanError(span, err)
		}
		outcome = "add_torrent_failed"
		return nil, otelx.RecordSpanError(span, fmt.Errorf("add torrent: %w", err))
	}
	span.SetAttributes(attribute.String("torrent.hash", hash))

	recordParams := db.CreateDownloadRecordParams{
		Title:              result.Title,
		Size:               result.Size,
		TorrentHash:        hash,
		Status:             downloadrecord.StatusDownloading,
		MovieID:            movieID,
		EpisodeID:          episodeID,
		AlbumID:            albumID,
		ArtistID:           target.artistID,
		ReplaceMode:        target.replaceMode,
		AlbumIDs:           target.packAlbumIDs,
		BookID:             bookID,
		BookKind:           downloadrecord.BookKind(bookKind),
		DownloadClientName: dc.Name,
		IndexerName:        result.Indexer,
		EpisodeIDs:         wantedEpisodes,
		Automatic:          IsAutomatic(ctx),
	}
	if episodeID != 0 {
		recordParams.Scope = ScopeOf(ctx)
	}
	switch {
	case selection != nil:
		recordParams.SelectionState = downloadrecord.SelectionStateApplied
		recordParams.SelectedFiles = selection.files
		recordParams.SelectedBytes = selection.bytes
	case selectivePending:
		recordParams.SelectionState = downloadrecord.SelectionStatePending
	}
	var record *ent.DownloadRecord
	if rep != nil {
		record, err = d.fileReplacement(ctx, client, rep, recordParams)
	} else {
		record, err = d.db.CreateDownloadRecord(ctx, recordParams)
	}
	if err != nil {
		outcome = "db_record_failed"
		return nil, otelx.RecordSpanError(
			span,
			fmt.Errorf("create download record: %w", err),
		)
	}
	if fn := d.selectionPending.Load(); selectivePending && fn != nil {
		(*fn)()
	}

	// Uniform post-add confirmation (spec §4.4). What this call *is* differs by
	// client: for qBittorrent it is the application itself (its API only takes
	// a file selection after the torrent is admitted), for the builtin engine,
	// Transmission and Deluge the selection already landed at add time and this
	// re-set is idempotent. ErrNotSupported flips the record so the SPA stops
	// promising a selective download the client can't honour; any other error
	// leaves it applied, with the keep-set the create already stored — the
	// selection pass's confirmation and a later widen both correct it.
	//
	// The outcome lands on the grab's own span as well as in the log. Without
	// it the span would report a clean grab while the selective download had
	// silently degraded to whole-torrent, and correlating the two would mean
	// finding an unlinked warning by hand.
	if selection != nil {
		switch serr := client.SetWantedFiles(ctx, hash, selection.files); {
		case errors.Is(serr, ErrNotSupported):
			span.SetAttributes(
				attribute.String("selection.confirm_outcome", "unsupported"),
			)
			if uerr := d.db.SetDownloadRecordSelection(
				ctx, record.ID, downloadrecord.SelectionStateUnsupported, nil, 0,
			); uerr != nil {
				slog.WarnContext(ctx, "grab: mark selection unsupported failed",
					"record.id", record.ID, "error", uerr)
			}
		case serr != nil:
			span.SetAttributes(
				attribute.String("selection.confirm_outcome", "failed"),
			)
			slog.WarnContext(ctx, "grab: confirm selected files failed",
				"record.id", record.ID, "hash", hash, "error", serr)
		default:
			span.SetAttributes(
				attribute.String("selection.confirm_outcome", "applied"),
			)
			if uerr := d.db.SetDownloadRecordSelection(
				ctx, record.ID, downloadrecord.SelectionStateApplied,
				selection.files, selection.bytes,
			); uerr != nil {
				slog.WarnContext(ctx, "grab: confirm selection failed",
					"record.id", record.ID, "error", uerr)
			}
		}
	}

	if movieID != 0 {
		if err := d.db.UpdateMovieStatus(
			ctx,
			movieID,
			movie.StatusDownloading,
		); err != nil {
			outcome = "movie_update_failed"
			return nil, otelx.RecordSpanError(
				span,
				fmt.Errorf("update movie status: %w", err),
			)
		}
	}

	logAttrs := []any{"title", result.Title, "hash", hash, "client", dc.Name}
	if episodeID != 0 {
		logAttrs = append(logAttrs, "episode.id", episodeID)
	}
	slog.InfoContext(ctx, "torrent grabbed", logAttrs...)
	return record, nil
}

// extractBtihFromMagnet pulls the btih infohash out of a magnet URI,
// as lowercase hex. Used both as qBittorrent's pre-2.15 AddTorrent fallback (its
// envelope-less "Ok." response carries no hash) and by localInfoHash below.
func extractBtihFromMagnet(magnet string) string {
	parts := strings.SplitAfter(magnet, "btih:")
	if len(parts) < 2 {
		return ""
	}
	btih, _, _ := strings.Cut(parts[1], "&")
	// A btih may be the 32-character base32 form; every client and every
	// stored torrent_hash is 40-character hex, so a base32 hash compared raw
	// matched nothing and slipped past the duplicate-grab lock.
	if len(btih) == 32 {
		if raw, err := base32.StdEncoding.DecodeString(
			strings.ToUpper(btih),
		); err == nil {
			return hex.EncodeToString(raw)
		}
	}
	return strings.ToLower(btih)
}

// localInfoHash derives a torrent's infohash from src without contacting the
// download client, lowercased to match how records store torrent_hash (every
// Client implementation lowercases the hash it returns from AddTorrent). A
// magnet's btih is read straight off the URI; bytes are parsed the same way
// qBittorrent's own pre-2.15 fallback does. A decode failure here yields ""
// rather than an error — like Flow A's own decode gate, the hash check is an
// optimization, never a reason to fail a grab that would otherwise succeed.
func localInfoHash(src TorrentSource) string {
	if src.Magnet != "" {
		return extractBtihFromMagnet(src.Magnet)
	}
	if len(src.Bytes) == 0 {
		return ""
	}
	mi, err := metainfo.Load(bytes.NewReader(src.Bytes))
	if err != nil {
		return ""
	}
	return strings.ToLower(mi.HashInfoBytes().HexString())
}

// unionIDs merges newIDs into existing, returning the deduplicated union
// (existing order preserved, new IDs appended) and the subset of newIDs not
// already present — the delta a widen marks downloading or links, since
// existing already ran that step at its original grab.
func unionIDs(existing, newIDs []uint32) ([]uint32, []uint32) {
	seen := make(map[uint32]bool, len(existing)+len(newIDs))
	union := append([]uint32(nil), existing...)
	var added []uint32
	for _, id := range existing {
		seen[id] = true
	}
	for _, id := range newIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		union = append(union, id)
		added = append(added, id)
	}
	return union, added
}

// widenListing reaches live's client and lists the torrent's files. A client
// that cannot list them answers ErrTorrentAlreadyExists: there is nothing to
// widen, and the grab reads as an ordinary duplicate. A client that no longer
// holds the torrent answers ErrTorrentNotFound.
func (d *download) widenListing(
	ctx context.Context,
	live *ent.DownloadRecord,
) (Client, []TorrentFile, error) {
	dc, ok := config.FindDownloadClient(live.DownloadClientName)
	if !ok {
		return nil, nil, fmt.Errorf(
			"download client %q not found", live.DownloadClientName,
		)
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return nil, nil, err
	}
	// ListFiles cannot tell: an unknown hash is an error to the builtin, a 404
	// to qBittorrent and an empty list to Transmission and Deluge, the last
	// read as metadata not yet known. GetTorrent is ErrTorrentNotFound in all.
	if _, err := client.GetTorrent(ctx, live.TorrentHash); err != nil {
		return nil, nil, fmt.Errorf("get torrent: %w", err)
	}
	// Validate before writing anything: a client that cannot report a file
	// list cannot be widened at all, and that has to be known before any DB
	// write commits the wider intent. The entry gate in grab already excludes
	// any record whose selection_state isn't pending/applied, so
	// ErrNotSupported here means that state went stale against what the client
	// really supports.
	files, err := client.ListFiles(ctx, live.TorrentHash)
	switch {
	case errors.Is(err, ErrNotSupported):
		return nil, nil, ErrTorrentAlreadyExists
	case err != nil:
		return nil, nil, fmt.Errorf("list files: %w", err)
	}
	return client, files, nil
}

// applyWiden hands the widened keep-set to the client and records where the
// selection landed. A completed record goes back to downloading, so the
// monitor imports what the new files bring once they are in.
func (d *download) applyWiden(
	ctx context.Context,
	client Client,
	live *ent.DownloadRecord,
	keep []int,
	keptBytes int64,
) error {
	switch serr := client.SetWantedFiles(ctx, live.TorrentHash, keep); {
	case errors.Is(serr, ErrNotSupported):
		if uerr := d.db.SetDownloadRecordSelection(
			ctx, live.ID, downloadrecord.SelectionStateUnsupported, nil, 0,
		); uerr != nil {
			slog.WarnContext(ctx, "widen: mark selection unsupported failed",
				"record.id", live.ID, "error", uerr)
		}
		live.SelectionState = downloadrecord.SelectionStateUnsupported
	case serr != nil:
		return fmt.Errorf("set wanted files: %w", serr)
	default:
		if uerr := d.db.SetDownloadRecordSelection(
			ctx, live.ID, downloadrecord.SelectionStateApplied, keep, keptBytes,
		); uerr != nil {
			slog.WarnContext(ctx, "widen: confirm selection failed",
				"record.id", live.ID, "error", uerr)
		}
		live.SelectionState = downloadrecord.SelectionStateApplied
		live.SelectedFiles, live.SelectedBytes = keep, keptBytes
	}

	// A widened record leaves the selection pass, which is what resumes a
	// magnet a client stopped on its metadata, and a finished torrent may sit
	// stopped at its share limit: either way the added files would never come.
	if err := client.ResumeTorrent(ctx, live.TorrentHash); err != nil {
		slog.WarnContext(ctx, "widen: resume torrent failed",
			"record.id", live.ID, "hash", live.TorrentHash, "error", err)
	}

	if live.Status == downloadrecord.StatusCompleted {
		if err := d.db.UpdateDownloadRecordStatus(
			ctx, live.ID, downloadrecord.StatusDownloading,
		); err != nil {
			return fmt.Errorf("revert record to downloading: %w", err)
		}
		live.Status = downloadrecord.StatusDownloading
	}
	return nil
}

// parkWidenPending leaves a record whose torrent lists no file yet to the
// selection pass, which computes the keep-set once the metadata is in.
func (d *download) parkWidenPending(
	ctx context.Context,
	live *ent.DownloadRecord,
) (*ent.DownloadRecord, error) {
	if err := d.db.SetDownloadRecordSelection(
		ctx, live.ID, downloadrecord.SelectionStatePending, nil, 0,
	); err != nil {
		return nil, fmt.Errorf("mark selection pending: %w", err)
	}
	live.SelectionState = downloadrecord.SelectionStatePending
	return live, nil
}

// widenSelection handles a re-grab that landed on a hash a live selective
// record already tracks (spec §4.6): instead of a duplicate torrent, it
// folds wantedEpisodes into the record's tracked set and asks the client for
// whatever those episodes' files add to the keep-set. Never bumps
// grab_failures — the release was found and the client already has (or will
// have) the bytes, so nothing here is a failure the caller should count.
func (d *download) widenSelection(
	ctx context.Context,
	live *ent.DownloadRecord,
	wantedEpisodes []uint32,
) (*ent.DownloadRecord, error) {
	ctx, span := tracer.Start(ctx, "download.widen_selection",
		trace.WithAttributes(
			attribute.Int64("download_record.id", int64(live.ID)),
		),
	)
	defer span.End()

	union, added := unionIDs(db.RecordEpisodeIDs(live), wantedEpisodes)

	client, clientFiles, err := d.widenListing(ctx, live)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}

	if len(clientFiles) == 0 {
		if err := d.db.AddDownloadRecordEpisodes(
			ctx, live.ID, added,
		); err != nil {
			return nil, otelx.RecordSpanError(
				span, fmt.Errorf("widen episodes: %w", err),
			)
		}
		rec, err := d.parkWidenPending(ctx, live)
		if err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		return rec, nil
	}

	// wantedEpisodes is non-empty (the caller's gate), so its first ID always
	// names an episode on the show this record belongs to.
	show, err := d.db.TVShowForEpisode(ctx, wantedEpisodes[0])
	if err != nil {
		return nil, otelx.RecordSpanError(
			span, fmt.Errorf("tv show lookup: %w", err),
		)
	}
	files := metaFilesOf(clientFiles)
	keep, keptBytes, matched := computeKeepSet(files, show, union)
	if matched == 0 {
		// The union matches nothing in the client's actual file list — never
		// apply a keep-set that deselects every video file. Pre-feature
		// behavior: treat this exactly like an ordinary duplicate hit, and
		// commit nothing.
		slog.WarnContext(ctx, "widen: keep-set matched no wanted episode",
			"record.id", live.ID, "hash", live.TorrentHash,
			"files", len(files), "episodes", union)
		return nil, otelx.RecordSpanError(span, ErrTorrentAlreadyExists)
	}

	if err := d.db.AddDownloadRecordEpisodes(
		ctx, live.ID, added,
	); err != nil {
		return nil, otelx.RecordSpanError(
			span, fmt.Errorf("widen episodes: %w", err),
		)
	}

	if err := d.applyWiden(ctx, client, live, keep, keptBytes); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}

	// added is the delta this grab contributed; the episodes the record
	// already linked were marked at their original grab. The guard
	// inside MarkEpisodeDownloading (moves only from "wanted") is what keeps
	// this safe for a replace target already sitting at "available".
	episodeSeasons := make(map[uint32]uint16)
	for _, se := range show.Edges.Seasons {
		for _, ep := range se.Edges.Episodes {
			episodeSeasons[ep.ID] = se.Number
		}
	}
	seenSeason := make(map[uint16]struct{})
	var widenedSeasons []uint16
	widened := 0
	for _, id := range added {
		if _, merr := d.db.MarkEpisodeDownloading(ctx, id); merr != nil {
			slog.WarnContext(ctx, "widen: mark episode downloading failed",
				"episode.id", id, "error", merr)
			continue
		}
		widened++
		if season, ok := episodeSeasons[id]; ok {
			if _, dup := seenSeason[season]; !dup {
				seenSeason[season] = struct{}{}
				widenedSeasons = append(widenedSeasons, season)
			}
		}
	}
	// A widen creates no new download record, so the grab hook never fires
	// for these — without this event, from the user's side a series starts
	// downloading more episodes and nothing says so.
	if widened > 0 {
		slices.Sort(widenedSeasons)
		if err := events.Record(
			ctx, nil, events.TypeGrabWidened, events.ScopeSeries, show.ID,
			map[string]any{
				"seasons":       widenedSeasons,
				"episodes":      widened,
				"release_title": live.Title,
			},
		); err != nil {
			slog.WarnContext(ctx, "record widen event failed",
				"tvshow.id", show.ID, "error", err)
		}
	}

	slog.InfoContext(ctx, "widened selective grab", "record.id", live.ID,
		"hash", live.TorrentHash, "added", len(added))
	return live, nil
}

// widenAlbumSelection is widenSelection for an album record: the keep-set for
// the tracks this grab is for, read with its replace mode, joins the stored
// one. A keep-set the album rule cannot narrow takes every file, as a fresh
// grab would; an album that wants no track has nothing to widen.
func (d *download) widenAlbumSelection(
	ctx context.Context,
	live *ent.DownloadRecord,
	mode downloadrecord.ReplaceMode,
) (*ent.DownloadRecord, error) {
	albumID := live.Edges.Album.ID
	ctx, span := tracer.Start(ctx, "download.widen_album_selection",
		trace.WithAttributes(
			attribute.Int64("download_record.id", int64(live.ID)),
			attribute.Int64("album.id", int64(albumID)),
		),
	)
	defer span.End()

	client, clientFiles, err := d.widenListing(ctx, live)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}

	if len(clientFiles) == 0 {
		if err := d.db.SetDownloadRecordReplaceMode(ctx, live.ID, mode); err != nil {
			return nil, otelx.RecordSpanError(
				span, fmt.Errorf("raise replace mode: %w", err),
			)
		}
		rec, err := d.parkWidenPending(ctx, live)
		if err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		return rec, nil
	}

	alb, err := d.db.FindAlbumByID(ctx, albumID)
	if err != nil {
		return nil, otelx.RecordSpanError(
			span, fmt.Errorf("load album: %w", err),
		)
	}
	if len(alb.Edges.Tracks) > 0 && len(albumWantedTracks(alb, mode)) == 0 {
		return nil, otelx.RecordSpanError(span, ErrTorrentAlreadyExists)
	}
	files := metaFilesOf(clientFiles)
	wasApplied := live.SelectionState == downloadrecord.SelectionStateApplied
	sel := albumKeepSet(files, alb, mode)
	keep, keptBytes, added := widenKeep(files, live.SelectedFiles, sel)

	if err := d.db.SetDownloadRecordReplaceMode(ctx, live.ID, mode); err != nil {
		return nil, otelx.RecordSpanError(
			span, fmt.Errorf("raise replace mode: %w", err),
		)
	}
	if err := d.applyWiden(ctx, client, live, keep, keptBytes); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}

	if len(added) > 0 {
		payload := map[string]any{"release_title": live.Title}
		// Only a narrowed keep-set over an applied selection adds new tracks alone.
		if wasApplied && sel != nil {
			payload["tracks"] = len(added)
		}
		if err := events.Record(
			ctx, nil, events.TypeGrabWidened, events.ScopeAlbum, albumID, payload,
		); err != nil {
			slog.WarnContext(ctx, "record widen event failed",
				"album.id", albumID, "error", err)
		}
	}

	slog.InfoContext(ctx, "widened selective album grab", "record.id", live.ID,
		"hash", live.TorrentHash, "files", len(added))
	return live, nil
}

// widenPackSelection is widenSelection for a discography pack record: the
// albums this grab is for that the record does not link yet are linked, and
// the pack keep-set over every linked album joins the stored one. A pack no
// folder of which matches a linked album has nothing to widen and writes
// nothing.
func (d *download) widenPackSelection(
	ctx context.Context,
	live *ent.DownloadRecord,
	packAlbumIDs []uint32,
	mode downloadrecord.ReplaceMode,
) (*ent.DownloadRecord, error) {
	artistID := live.Edges.Artist.ID
	ctx, span := tracer.Start(ctx, "download.widen_pack_selection",
		trace.WithAttributes(
			attribute.Int64("download_record.id", int64(live.ID)),
			attribute.Int64("artist.id", int64(artistID)),
		),
	)
	defer span.End()

	linked := make([]uint32, 0, len(live.Edges.Albums))
	for _, a := range live.Edges.Albums {
		linked = append(linked, a.ID)
	}
	union, added := unionIDs(linked, packAlbumIDs)

	client, clientFiles, err := d.widenListing(ctx, live)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}

	if len(clientFiles) == 0 {
		if err := d.linkWidenAlbums(ctx, live, added, mode); err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		rec, err := d.parkWidenPending(ctx, live)
		if err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		return rec, nil
	}

	albums := make([]*ent.Album, 0, len(union))
	for _, id := range union {
		alb, err := d.db.FindAlbumByID(ctx, id)
		if err != nil {
			return nil, otelx.RecordSpanError(
				span, fmt.Errorf("load pack album %d: %w", id, err),
			)
		}
		albums = append(albums, alb)
	}
	files := metaFilesOf(clientFiles)
	sel, matched := packKeepSet(files, albums, mode)
	if matched == 0 {
		slog.WarnContext(ctx, "widen: no pack folder matched a linked album",
			"record.id", live.ID, "hash", live.TorrentHash, "files", len(files))
		return nil, otelx.RecordSpanError(span, ErrTorrentAlreadyExists)
	}
	keep, keptBytes, addedFiles := widenKeep(files, live.SelectedFiles, sel)

	if err := d.linkWidenAlbums(ctx, live, added, mode); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	if err := d.applyWiden(ctx, client, live, keep, keptBytes); err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}

	if len(addedFiles) > 0 || len(added) > 0 {
		payload := map[string]any{"release_title": live.Title}
		if len(added) > 0 {
			payload["albums"] = len(added)
		}
		if err := events.Record(
			ctx, nil, events.TypeGrabWidened, events.ScopeArtist, artistID, payload,
		); err != nil {
			slog.WarnContext(ctx, "record widen event failed",
				"artist.id", artistID, "error", err)
		}
	}

	slog.InfoContext(ctx, "widened selective pack grab", "record.id", live.ID,
		"hash", live.TorrentHash, "albums", len(added), "files", len(addedFiles))
	return live, nil
}

// linkWidenAlbums links a pack widen's new albums and raises the record's
// replace mode.
func (d *download) linkWidenAlbums(
	ctx context.Context,
	live *ent.DownloadRecord,
	added []uint32,
	mode downloadrecord.ReplaceMode,
) error {
	if len(added) > 0 {
		if err := d.db.AddDownloadRecordAlbums(ctx, live.ID, added); err != nil {
			return fmt.Errorf("link pack albums: %w", err)
		}
	}
	if err := d.db.SetDownloadRecordReplaceMode(ctx, live.ID, mode); err != nil {
		return fmt.Errorf("raise replace mode: %w", err)
	}
	return nil
}

// widenKeep joins a music widen's keep-set to the files the record already
// selected, a nil keep-set standing for every file. It answers the sorted
// union, its size, and the files the union adds.
func widenKeep(
	files []metaFile,
	selected []int,
	sel *pendingSelection,
) ([]int, int64, []metaFile) {
	keep := make(map[int]bool, len(files))
	for _, i := range selected {
		keep[i] = true
	}
	var added []metaFile
	var union []int
	var size int64
	for _, f := range files {
		wanted := sel == nil || slices.Contains(sel.files, f.Index)
		if !keep[f.Index] && !wanted {
			continue
		}
		if !keep[f.Index] {
			added = append(added, f)
		}
		union = append(union, f.Index)
		size += f.Size
	}
	slices.Sort(union)
	return union, size, added
}

func metaFilesOf(clientFiles []TorrentFile) []metaFile {
	files := make([]metaFile, len(clientFiles))
	for i, f := range clientFiles {
		files[i] = metaFile{Index: f.Index, Path: f.Path, Size: f.Size}
	}
	return files
}

// CheckStatus polls download clients for all "downloading" records, and for
// the records held because their payload was not found, and returns the ones
// that are ready to import.
func (d *download) CheckStatus(ctx context.Context) ([]CompletedDownload, error) {
	ctx, span := tracer.Start(ctx, "download.check_status")
	defer span.End()

	records, err := d.db.ListDownloadingRecordsWithMovie(ctx)
	if err != nil {
		return nil, otelx.RecordSpanError(
			span,
			fmt.Errorf("query downloading records: %w", err),
		)
	}
	held, err := d.db.ListHeldRecordsByCheck(ctx, schema.HoldCheckLocation)
	if err != nil {
		return nil, otelx.RecordSpanError(
			span,
			fmt.Errorf("query location-held records: %w", err),
		)
	}
	span.SetAttributes(
		attribute.Int("tracked.count", len(records)),
		attribute.Int("location_held.count", len(held)),
	)
	tracked := make(map[uint32]struct{}, len(records))
	for _, record := range records {
		tracked[record.ID] = struct{}{}
	}
	d.idle.keep(tracked)
	offline := offlineRoots(ctx)
	records = append(records, held...)

	var (
		mu        sync.Mutex
		completed []CompletedDownload
		wg        sync.WaitGroup
	)

	for _, record := range records {
		dc, ok := config.FindDownloadClient(record.DownloadClientName)
		if !ok {
			slog.WarnContext(ctx,
				"download client missing for active record",
				"record.id", record.ID,
				"client", record.DownloadClientName)
			continue
		}

		wg.Go(func() {
			client, err := d.buildClient(dc)
			if err != nil {
				slog.WarnContext(ctx,
					"failed to build client",
					"client", dc.Name,
					"error", err,
				)
				return
			}

			torrent, err := client.GetTorrent(ctx, record.TorrentHash)
			if record.Status == downloadrecord.StatusHeld {
				if err != nil {
					slog.DebugContext(ctx,
						"failed to get torrent status for a held record",
						"record.id", record.ID, "hash", record.TorrentHash,
						"error", err)
					return
				}
				if c, ok := d.releaseLocated(ctx, record, torrent); ok {
					mu.Lock()
					completed = append(completed, c)
					mu.Unlock()
				}
				return
			}
			if err != nil {
				switch {
				case errors.Is(err, ErrTorrentRefused):
					d.failRefusedRecord(ctx, record, err)
				case errors.Is(err, ErrTorrentNotFound) &&
					time.Since(record.CreateTime) >= monitorOrphanGrace:
					// Cancelled/removed in the client: drop the orphaned record
					// so its media reverts instead of being stuck "downloading".
					d.purgeOrphanedRecord(ctx, record)
				case errors.Is(err, ErrTorrentNotFound):
					slog.WarnContext(ctx,
						"torrent gone from client (within grace)",
						"hash", record.TorrentHash)
				default:
					slog.DebugContext(ctx,
						"failed to get torrent status",
						"hash", record.TorrentHash, "error", err)
				}
				d.idle.interrupt(record.ID)
				return
			}

			pending := record.SelectionState ==
				downloadrecord.SelectionStatePending
			// A pending record has no keep-set yet, so a client scoping
			// progress to wanted files can report it complete with nothing
			// downloaded. Importing then would import an empty payload.
			// RunSelectionPass either resolves it or gives up, and the record
			// leaves pending either way.
			if pending ||
				(torrent.Status != StatusSeeding &&
					torrent.Status != StatusCompleted) {
				// Still in flight: mirror the torrent's paused state onto the
				// episode badges (paused vs downloading) so the UI reflects it.
				// A pending selection is never "paused" here even when the
				// client reports it stopped at metadata (spec §4.2) — that's
				// RunSelectionPass's window to resolve, not a state the user
				// paused.
				paused := torrent.Status == StatusPaused && !pending
				if serr := d.db.SyncDownloadStateForRecord(
					ctx, record.ID, paused,
				); serr != nil {
					slog.WarnContext(ctx, "sync paused episode state failed",
						"record.id", record.ID, "error", serr)
				}
				d.trackIdle(ctx, record, torrent, offline)
				return
			}

			loc, err := payloadPaths(*torrent)
			if err != nil {
				slog.WarnContext(ctx,
					"refusing torrent with unsafe name",
					"id", record.ID,
					"name", torrent.Name,
					"error", err,
				)
				return
			}
			contentPath, found := loc.locate()
			if !found {
				d.holdUnlocated(ctx, record, torrent, loc)
				return
			}

			err = d.db.UpdateDownloadRecordStatus(
				ctx,
				record.ID,
				downloadrecord.StatusImporting,
			)
			if err != nil {
				slog.WarnContext(ctx,
					"failed to update record",
					"id", record.ID,
					"error", err,
				)
				return
			}
			d.markMediaImporting(ctx, record)
			if err := d.db.SetDownloadRecordSavePath(
				ctx,
				record.ID,
				contentPath,
			); err != nil {
				slog.WarnContext(
					ctx,
					"persist save_path failed",
					"id",
					record.ID,
					"error",
					err,
				)
			}

			mu.Lock()
			completed = append(completed, CompletedDownload{
				Record:   record,
				SavePath: contentPath,
			})
			mu.Unlock()
		})
	}

	wg.Wait()
	span.SetAttributes(attribute.Int("completed.count", len(completed)))
	statusCheckCount.Add(ctx, 1)
	if len(completed) > 0 {
		completedCount.Add(ctx, int64(len(completed)))
	}
	return completed, nil
}

// failRefusedRecord finalizes a record whose torrent the client took and then
// refused for good (the builtin engine's path guard, once a magnet's info
// arrives). The record fails with the client's reason; its episodes are
// un-stranded by ReconcileStrandedMedia, and the anchor's grab_failures is
// bumped so the next search does not grab the same release straight back.
func (d *download) failRefusedRecord(
	ctx context.Context,
	rec *ent.DownloadRecord,
	cause error,
) {
	slog.WarnContext(ctx, "failing download record; client refused the torrent",
		"record.id", rec.ID, "hash", rec.TorrentHash, "error", cause)
	// The selection pass reads selection_state alone: a failed record left
	// pending would be listed, and its gone torrent looked up, every tick.
	if rec.SelectionState == downloadrecord.SelectionStatePending {
		if err := d.db.SetDownloadRecordSelection(
			ctx, rec.ID, downloadrecord.SelectionStateSkipped, nil, 0,
		); err != nil {
			slog.WarnContext(
				ctx,
				"fail refused record: mark selection skipped failed",
				"record.id",
				rec.ID,
				"error",
				err,
			)
		}
	}
	if err := d.db.FailDownloadRecord(ctx, rec.ID, cause.Error()); err != nil {
		slog.WarnContext(ctx, "fail refused record failed",
			"record.id", rec.ID, "error", err)
		return
	}
	if anchor := rec.Edges.AnchorEpisode; anchor != nil {
		if err := d.db.IncrementEpisodeGrabFailures(ctx, anchor.ID); err != nil {
			slog.WarnContext(ctx, "fail refused record: bump grab_failures failed",
				"episode.id", anchor.ID, "error", err)
		}
	}
	if m := rec.Edges.Movie; m != nil {
		if err := d.db.SettleMovieAfterDownload(ctx, m.ID); err != nil {
			slog.WarnContext(ctx, "fail refused record: revert movie failed",
				"movie.id", m.ID, "error", err)
		}
	}
}

// purgeOrphanedRecord drops a "downloading" record whose torrent has vanished
// from the client (cancelled out-of-band) and reverts its movie to wanted.
// Episode records are reconciled by ReconcileStrandedMedia instead, which
// also covers the season-pack siblings a single record can't reach.
func (d *download) purgeOrphanedRecord(
	ctx context.Context,
	rec *ent.DownloadRecord,
) {
	slog.WarnContext(ctx,
		"purging orphaned download record; torrent gone from client",
		"record.id", rec.ID, "hash", rec.TorrentHash)
	if err := d.db.DeleteDownloadRecord(ctx, rec.ID); err != nil {
		slog.WarnContext(ctx, "purge orphan: delete record failed",
			"record.id", rec.ID, "error", err)
		return
	}
	if m := rec.Edges.Movie; m != nil {
		if err := d.db.SettleMovieAfterDownload(ctx, m.ID); err != nil {
			slog.WarnContext(ctx, "purge orphan: revert movie failed",
				"movie.id", m.ID, "error", err)
		}
	}
}

// PurgeRecordForHash drops the live record tracking torrentHash, if any. It is
// the deliberate counterpart to the monitor's orphan sweep: that one waits out
// monitorOrphanGrace because a torrent missing from a client's listing may just
// be a client that hasn't caught up, while a removal issued through streamline
// itself is known to be final the moment it succeeds. No record for the hash is
// not an error — a torrent added out-of-band has none.
func (d *download) PurgeRecordForHash(
	ctx context.Context,
	torrentHash string,
) error {
	ctx, span := tracer.Start(ctx, "download.purge_record_for_hash")
	defer span.End()

	rec, err := d.db.FindLiveDownloadRecordByHash(ctx, torrentHash)
	if err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("find record for %s: %w", torrentHash, err),
		)
	}
	if rec == nil {
		return nil
	}
	d.purgeOrphanedRecord(ctx, rec)
	return d.ReconcileStrandedMedia(ctx)
}

const (
	removedByHandReason   = "removed and blocklisted by hand"
	cancelledByHandReason = "cancelled and blocklisted by hand"
)

func (d *download) RejectRecordForHash(
	ctx context.Context,
	torrentHash string,
) error {
	ctx, span := tracer.Start(ctx, "download.reject_record_for_hash")
	defer span.End()

	// Each write is filtered on the status the record was read in. One that
	// finds it moved on (the boot pass re-verifying a hold sends it to
	// importing) reads it again once and settles it by its new status.
	for attempt := 0; ; attempt++ {
		rec, err := d.db.FindLiveDownloadRecordByHash(ctx, torrentHash)
		if err != nil {
			return otelx.RecordSpanError(
				span, fmt.Errorf("find record for %s: %w", torrentHash, err),
			)
		}
		if rec == nil {
			return nil
		}
		switch rec.Status {
		case downloadrecord.StatusDownloading:
			err = d.db.RejectDownloadingRecord(
				ctx,
				rec.ID,
				downloadrecord.RejectedReasonByHand,
				removedByHandReason,
			)
		case downloadrecord.StatusHeld:
			err = d.db.FailHeldDownloadRecord(
				ctx,
				rec.ID,
				downloadrecord.RejectedReasonByHand,
				removedByHandReason,
				true,
			)
		default:
			// Importing: the importer owns the record, and its files may
			// already be in the library.
			if attempt > 0 {
				slog.WarnContext(
					ctx,
					"removed torrent's record purged, not blocklisted: the importer took it",
					"record.id",
					rec.ID,
					"hash",
					torrentHash,
				)
			}
			return otelx.RecordSpanError(
				span,
				d.PurgeRecordForHash(ctx, torrentHash),
			)
		}
		if ent.IsNotFound(err) && attempt == 0 {
			continue
		}
		if err != nil {
			return otelx.RecordSpanError(
				span, fmt.Errorf("reject record %d: %w", rec.ID, err),
			)
		}
		return otelx.RecordSpanError(span, d.ReconcileStrandedMedia(ctx))
	}
}

// ReconcileStrandedMedia reverts episodes, albums and book slots stranded in
// "downloading" with no active download record — chiefly the season-pack
// fan-out left behind when a pack's single record is cancelled or lost, and an
// album or book whose torrent the client refused or someone removed. Runs on the download-monitor tick
// so stuck rows self-heal rather than requiring a manual reset.
func (d *download) ReconcileStrandedMedia(ctx context.Context) error {
	ctx, span := tracer.Start(ctx, "download.reconcile_stranded_media")
	defer span.End()

	n, err := d.db.RevertOrphanedDownloadingEpisodes(ctx)
	if err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("revert orphaned downloading episodes: %w", err),
		)
	}
	span.SetAttributes(attribute.Int("episodes.reverted", n))
	if n > 0 {
		slog.InfoContext(ctx, "reconciled stranded downloading episodes",
			"reverted", n)
	}
	m, err := d.db.RevertOrphanedDownloadingAlbumsAndBooks(ctx)
	if err != nil {
		return otelx.RecordSpanError(
			span,
			fmt.Errorf("revert orphaned downloading albums and books: %w", err),
		)
	}
	span.SetAttributes(attribute.Int("albums_books.reverted", m))
	if m > 0 {
		slog.InfoContext(ctx, "reconciled stranded downloading albums and books",
			"reverted", m)
	}
	return nil
}

// PurgeOldRecords deletes completed records past completedRecordRetention,
// failed records past failedRecordRetention and dismissed records. The
// deletes run independently; one failing does not block the others. Errors
// are joined.
//
// A record whose torrent an enabled client still lists is kept however old it
// is. Without it the next adoption pass finds a managed torrent no record
// claims and files it as a proposal: a music or book torrent as
// "unidentified", for a title the library may already hold. A completed
// builtin record is also RemoveSeedCompleteTorrents' only permission to reap
// its torrent. When a client cannot be listed nothing is purged, since any of
// its torrents could be one of the records.
func (d *download) PurgeOldRecords(ctx context.Context) error {
	ctx, span := tracer.Start(ctx, "download.purge_old_records")
	defer span.End()

	live := d.SeedingTorrents(ctx)
	if !live.Complete {
		return otelx.RecordSpanError(span, errors.New(
			"a download client could not be listed; old records kept",
		))
	}
	keep := live.Hashes()
	now := time.Now()
	compN, compErr := d.db.DeleteCompletedDownloadRecordsBefore(
		ctx, now.Add(-completedRecordRetention), keep,
	)
	failN, failErr := d.db.DeleteFailedDownloadRecordsBefore(
		ctx, now.Add(-failedRecordRetention), keep,
	)
	// A dismissed record has no age to wait out: all it does is keep a
	// listed torrent out of the adoption pass.
	disN, disErr := d.db.DeleteDismissedDownloadRecords(ctx, keep)

	total := compN + failN + disN
	span.SetAttributes(attribute.Int("cleanup.deleted_count", total))
	if total > 0 {
		slog.InfoContext(ctx, "cleanup deleted download records",
			"completed", compN, "failed", failN, "dismissed", disN)
	}
	return otelx.RecordSpanError(span, errors.Join(compErr, failErr, disErr))
}

// PurgeOrphanedTorrents deletes "downloading" records whose torrent is no
// longer in the client (gone out-of-band) and older than orphanGrace,
// reverting the movie to "wanted" so it can be re-grabbed. Transient
// client errors never delete a record. Only a failure to list records is
// returned; per-record failures are logged and skipped.
func (d *download) PurgeOrphanedTorrents(ctx context.Context) error {
	ctx, span := tracer.Start(ctx, "download.purge_orphaned_torrents")
	defer span.End()

	records, err := d.db.ListDownloadingRecordsWithMovie(ctx)
	if err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("list downloading records: %w", err),
		)
	}

	purged := 0
	for _, rec := range records {
		dc, ok := config.FindDownloadClient(rec.DownloadClientName)
		if !ok || rec.TorrentHash == "" {
			continue
		}
		client, err := d.buildClient(dc)
		if err != nil {
			slog.DebugContext(ctx, "orphan scan: build client failed",
				"client", dc.Name, "error", err)
			continue
		}
		if _, err := client.GetTorrent(ctx, rec.TorrentHash); err != nil {
			if !errors.Is(err, ErrTorrentNotFound) {
				slog.DebugContext(ctx, "orphan scan: get torrent failed",
					"hash", rec.TorrentHash, "error", err)
				continue
			}
			if time.Since(rec.CreateTime) < orphanGrace {
				continue
			}
			slog.WarnContext(ctx,
				"orphaned download record; torrent gone from client",
				"record.id", rec.ID, "hash", rec.TorrentHash)
			if err := d.db.DeleteDownloadRecord(ctx, rec.ID); err != nil {
				slog.WarnContext(ctx, "orphan scan: delete record failed",
					"record.id", rec.ID, "error", err)
				continue
			}
			if m := rec.Edges.Movie; m != nil {
				if err := d.db.SettleMovieAfterDownload(
					ctx, m.ID,
				); err != nil {
					slog.WarnContext(ctx, "orphan scan: revert movie failed",
						"movie.id", m.ID, "error", err)
				}
			}
			purged++
		}
	}

	span.SetAttributes(attribute.Int("orphans.purged", purged))
	if purged > 0 {
		orphanCounter.Add(ctx, int64(purged))
		slog.InfoContext(ctx, "orphan scan purged records",
			"count", purged)
	}
	return nil
}

// RemoveSeedCompleteTorrents removes, with their files, the builtin engine's
// torrents that have finished seeding and whose download the importer already
// completed. The engine's limit enforcer only stops uploading — it holds no
// library state and cannot tell an imported torrent from one nothing was ever
// taken from — so under the default library.import_mode: hardlink plus
// keep_torrent_seeding: true the download copy would otherwise sit beside the
// library's copy for good.
//
// A record in any other state is left alone: held and pending have their own
// resolve and adoption flows waiting on those exact bytes, and a torrent with
// no record at all is not ours to reap.
//
// Builtin only by construction — seed limits are the engine's own feature, and
// an external client owns its ratio handling and the files under it. A
// per-torrent failure is logged and comes back on the next tick; only failing
// to reach the engine at all is returned.
func (d *download) RemoveSeedCompleteTorrents(ctx context.Context) error {
	ctx, span := tracer.Start(ctx, "download.remove_seed_complete_torrents")
	defer span.End()

	dc, ok := config.BuiltinDownloadClient()
	if !ok {
		return nil
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("build builtin client: %w", err),
		)
	}
	torrents, err := client.ListTorrents(ctx)
	if err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("list builtin torrents: %w", err),
		)
	}

	removed := 0
	for _, t := range torrents {
		if !t.SeedingStopped {
			continue
		}
		rec, err := d.db.FindImportedDownloadRecordByHash(ctx, t.Hash)
		if err != nil {
			slog.WarnContext(ctx,
				"looking up the record behind a finished torrent failed",
				"hash", t.Hash, "error", err)
			continue
		}
		if rec == nil {
			continue
		}
		if err := client.RemoveTorrent(ctx, t.Hash, true); err != nil {
			slog.WarnContext(ctx,
				"removing a torrent that finished seeding failed",
				"hash", t.Hash, "record.id", rec.ID, "error", err)
			continue
		}
		removed++
		slog.InfoContext(ctx,
			"seeding finished, removed the torrent and its files",
			"hash", t.Hash, "torrent", t.Name,
			"record.id", rec.ID, "client", dc.Name)
	}

	span.SetAttributes(attribute.Int("torrents.removed", removed))
	if removed > 0 {
		seedReapCounter.Add(ctx, int64(removed), metric.WithAttributes(
			attribute.String("download_client.name", dc.Name),
		))
	}
	return nil
}

// RemoveTorrent wraps the download client's remove call. Used by importer.Worker
// when KeepTorrentSeeding=false after a successful import, where deleteFiles is
// false — the library already holds the copy/hardlink and the torrent contents
// are the source. A rejected hold passes true: nothing was imported, so leaving
// the files behind would just orphan them.
func (d *download) RemoveTorrent(
	ctx context.Context,
	clientName string,
	hash string,
	deleteFiles bool,
) error {
	ctx, span := tracer.Start(ctx, "download.remove_torrent",
		trace.WithAttributes(attribute.String("torrent.hash", hash)))
	defer span.End()

	dc, ok := config.FindDownloadClient(clientName)
	if !ok {
		return otelx.RecordSpanError(
			span,
			fmt.Errorf("download client %q not found", clientName),
		)
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	return client.RemoveTorrent(ctx, hash, deleteFiles)
}

func (d *download) ListTorrentFiles(
	ctx context.Context,
	clientName string,
	hash string,
) ([]TorrentFile, error) {
	ctx, span := tracer.Start(ctx, "download.list_torrent_files",
		trace.WithAttributes(attribute.String("torrent.hash", hash)))
	defer span.End()

	dc, ok := config.FindDownloadClient(clientName)
	if !ok {
		return nil, otelx.RecordSpanError(
			span,
			fmt.Errorf("download client %q not found", clientName),
		)
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	files, err := client.ListFiles(ctx, hash)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	return files, nil
}

func (d *download) TorrentStatus(
	ctx context.Context,
	clientName string,
	hash string,
) (TorrentStatus, error) {
	ctx, span := tracer.Start(ctx, "download.torrent_status",
		trace.WithAttributes(attribute.String("torrent.hash", hash)))
	defer span.End()

	dc, ok := config.FindDownloadClient(clientName)
	if !ok {
		return "", otelx.RecordSpanError(
			span,
			fmt.Errorf("download client %q not found", clientName),
		)
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return "", otelx.RecordSpanError(span, err)
	}
	t, err := client.GetTorrent(ctx, hash)
	if err != nil {
		return "", otelx.RecordSpanError(span, err)
	}
	span.SetAttributes(attribute.String("torrent.status", string(t.Status)))
	return t.Status, nil
}

// buildBaseURL composes scheme://host:port for download client requests.
func buildBaseURL(host string, port uint16, useSSL bool) string {
	scheme := "http"
	if useSSL {
		scheme = "https"
	}
	return fmt.Sprintf("%s://%s:%d", scheme, host, port)
}

// checkReleaseSource rejects a release link that is neither a magnet nor an
// http(s) URL addressing a configured indexer. An empty link is not this
// function's concern — resolveTorrentSource reports that with its own error.
//
// Called both at the top of grab, so a client-supplied URL is refused before
// any other work, and inside resolveTorrentSource, so the guard also sits at
// the fetch it protects.
func checkReleaseSource(dl string) error {
	if dl == "" || strings.HasPrefix(dl, "magnet:") {
		return nil
	}
	u, err := url.Parse(dl)
	if err != nil {
		return fmt.Errorf("%w: unparseable URL", ErrUntrustedSource)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf(
			"%w: unsupported scheme %q", ErrUntrustedSource, u.Scheme,
		)
	}
	if !fromConfiguredIndexer(u) {
		return ErrUntrustedSource
	}
	return nil
}

// fromConfiguredIndexer reports whether u addresses one of the enabled
// indexers. The grab body is client-supplied, so without this check an
// authenticated caller picks any address the server can reach — LAN hosts,
// loopback, cloud metadata. Blocking private ranges is not usable as the guard
// here: in a self-hosted install the indexer is itself normally on a private
// address, so the configured set is the trust boundary instead.
func fromConfiguredIndexer(u *url.URL) bool {
	for _, ix := range config.EnabledIndexers() {
		// A cardigann entry's links point at its tracker's site, or at the
		// API host its searches go to.
		if ix.Protocol == "cardigann" {
			hosts, err := indexer.CardigannEndpoints(ix)
			if err != nil {
				continue
			}
			if slices.ContainsFunc(hosts, func(h *url.URL) bool {
				return indexer.SameOrigin(u, h)
			}) {
				return true
			}
			continue
		}
		if strings.EqualFold(u.Hostname(), ix.Host) &&
			indexer.PortOf(u) == strconv.Itoa(int(ix.Port)) {
			return true
		}
	}
	return false
}

// maxReleaseRedirects matches net/http's own default ceiling.
const maxReleaseRedirects = 10

func isRedirect(code int) bool {
	return code >= 300 && code < 400
}

// resolveTorrentSource turns an indexer download link into the payload
// Client.AddTorrent expects. magnet: links pass through; http(s) URLs are
// fetched in-process so download clients that can't reach the indexer
// (Docker/VPN sandboxes) still get the .torrent bytes.
func resolveTorrentSource(
	ctx context.Context,
	store db.Store,
	dl, indexerName string,
) (TorrentSource, error) {
	if dl == "" {
		return TorrentSource{}, fmt.Errorf("empty download URL")
	}
	if strings.HasPrefix(dl, "magnet:") {
		return TorrentSource{Magnet: dl}, nil
	}
	if err := checkReleaseSource(dl); err != nil {
		return TorrentSource{}, err
	}
	// A native tracker's link may be a release page its definition reads the
	// real link off; the indexer fetches it itself, through its own proxy,
	// solver, pacing and session.
	target, native, err := indexer.ResolveDownload(ctx, store, dl, indexerName)
	if err != nil {
		return TorrentSource{}, fmt.Errorf("resolve download: %w", err)
	}
	if native {
		if target.Magnet != "" {
			return TorrentSource{Magnet: target.Magnet}, nil
		}
		return torrentBody(target.Bytes)
	}
	// Both errors below render the release link, which authenticates the
	// download: Jackett puts a `jackett_apikey` query parameter on it and
	// Prowlarr an `apikey` (its X-Api-Key header covers the search API, not the
	// download links it hands back). grab records whatever comes out of here on
	// the download.grab span, so an unredacted one exports the key.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dl, nil)
	if err != nil {
		return TorrentSource{}, otelx.RedactTransportError(err)
	}
	// Every redirect hop is held to the same allowlist as the first: an
	// allowlisted indexer answering 302 to an arbitrary host otherwise turns
	// the fetch into a GET against anything the server can reach. A copy of
	// the shared client, per call, so a test swapping its transport still
	// reaches this one.
	client := *otelx.HTTPClient
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if next.URL.Scheme == "magnet" {
			return http.ErrUseLastResponse
		}
		if len(via) >= maxReleaseRedirects {
			return fmt.Errorf("stopped after %d redirects", maxReleaseRedirects)
		}
		return checkReleaseSource(next.URL.String())
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrUntrustedSource) {
			return TorrentSource{}, otelx.RedactTransportError(err)
		}
		return TorrentSource{}, fmt.Errorf(
			"%w: %w", ErrUnreachable, otelx.RedactTransportError(err),
		)
	}
	defer resp.Body.Close()
	// Magnet-only indexers answer the download link with a redirect to the
	// magnet itself, which a transport cannot follow.
	if loc := resp.Header.Get("Location"); isRedirect(resp.StatusCode) &&
		strings.HasPrefix(loc, "magnet:") {
		return TorrentSource{Magnet: loc}, nil
	}
	// A rate limit or a server error is the indexer not answering, which is
	// no strike against the release; any other status is its link being dead.
	if resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode >= http.StatusInternalServerError {
		return TorrentSource{}, fmt.Errorf(
			"%w: indexer returned status %d", ErrUnreachable, resp.StatusCode,
		)
	}
	if resp.StatusCode != http.StatusOK {
		return TorrentSource{}, fmt.Errorf(
			"indexer returned status %d", resp.StatusCode,
		)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxTorrentFileSize+1))
	if err != nil {
		return TorrentSource{}, fmt.Errorf("read torrent body: %w", err)
	}
	return torrentBody(body)
}

// torrentBody is a fetched .torrent as a source, held to the size cap.
func torrentBody(body []byte) (TorrentSource, error) {
	if int64(len(body)) > MaxTorrentFileSize {
		return TorrentSource{}, fmt.Errorf(
			"torrent file exceeds %d byte cap", MaxTorrentFileSize,
		)
	}
	if len(body) == 0 {
		return TorrentSource{}, fmt.Errorf("indexer returned empty body")
	}
	return TorrentSource{Bytes: body}, nil
}

// buildClient creates a download.Client from a config download-client entry.
// Transmission (HTTP Basic) and Deluge (Web UI password) authenticate by
// password only; qBittorrent additionally supports an API key.
func (d *download) buildClient(dc config.DownloadClientEntry) (Client, error) {
	baseURL := buildBaseURL(dc.Host, dc.Port, dc.UseSSL)
	switch dc.ClientType {
	case "qbittorrent":
		switch dc.AuthMethod {
		case "api_key":
			return NewQBittorrentAPIKey(
				baseURL,
				config.SecretValue(dc.APIKey, dc.APIKeyFile),
			), nil
		default:
			return NewQBittorrentPassword(
				baseURL,
				dc.Username,
				config.SecretValue(dc.Password, dc.PasswordFile),
			), nil
		}
	case "transmission":
		return NewTransmission(
			baseURL,
			dc.Username,
			config.SecretValue(dc.Password, dc.PasswordFile),
		), nil
	case "deluge":
		return NewDeluge(
			baseURL,
			config.SecretValue(dc.Password, dc.PasswordFile),
		), nil
	case "builtin":
		if d.builtin == nil {
			return nil, fmt.Errorf(
				"%w: builtin engine not running (restart required)",
				ErrUnsupportedClient,
			)
		}
		return d.builtin, nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedClient, dc.ClientType)
	}
}

// TestParams describes ad-hoc credentials for a connection test that has
// not yet been persisted as a config download-client entry.
type TestParams struct {
	ClientType string
	Host       string
	Port       uint16
	UseSSL     bool
	AuthMethod string
	Username   string
	Password   string
	APIKey     string
}

// Test runs a connection check against the supplied params without
// touching the database. Returns ErrUnsupportedClient when the type isn't
// implemented or one of the typed transport errors when the probe fails.
func (d *download) Test(ctx context.Context, p TestParams) (*SaveWarning, error) {
	ctx, span := tracer.Start(ctx, "download.test",
		trace.WithAttributes(
			attribute.String("download_client.type", p.ClientType),
			attribute.String("download_client.host", p.Host),
		),
	)
	defer span.End()

	record := func(outcome string) {
		testCounter.Add(ctx, 1, metric.WithAttributes(
			attribute.String("client_type", p.ClientType),
			attribute.String("outcome", outcome),
		))
	}

	client, err := d.buildClient(config.DownloadClientEntry{
		ClientType: p.ClientType,
		Host:       p.Host,
		Port:       p.Port,
		UseSSL:     p.UseSSL,
		AuthMethod: p.AuthMethod,
		Username:   p.Username,
		Password:   p.Password,
		APIKey:     p.APIKey,
	})
	if err != nil {
		record("unsupported")
		return nil, otelx.RecordSpanError(span, err)
	}
	if err := client.TestConnection(ctx); err != nil {
		record("error")
		return nil, otelx.RecordSpanError(span, err)
	}
	record("success")
	reporter, ok := client.(SaveFolderReporter)
	if !ok {
		return nil, nil
	}
	warning := checkSaveFolder(ctx, reporter)
	if warning != nil {
		span.SetAttributes(attribute.String(
			"download_client.save_warning", string(warning.Code),
		))
	}
	return warning, nil
}

// TestByName loads the named download client from config and runs Test
// against its credentials. Returns ErrDownloadClientNotFound when the entry
// is missing.
func (d *download) TestByName(
	ctx context.Context,
	name string,
) (*SaveWarning, error) {
	ctx, span := tracer.Start(ctx, "download.test_by_name",
		trace.WithAttributes(attribute.String("download_client.name", name)),
	)
	defer span.End()

	dc, ok := config.FindDownloadClient(name)
	if !ok {
		return nil, otelx.RecordSpanError(span, config.ErrDownloadClientNotFound)
	}
	return d.Test(ctx, TestParams{
		ClientType: dc.ClientType,
		Host:       dc.Host,
		Port:       dc.Port,
		UseSSL:     dc.UseSSL,
		AuthMethod: dc.AuthMethod,
		Username:   dc.Username,
		Password:   config.SecretValue(dc.Password, dc.PasswordFile),
		APIKey:     config.SecretValue(dc.APIKey, dc.APIKeyFile),
	})
}
