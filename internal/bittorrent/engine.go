// Package bittorrent embeds a BitTorrent engine (anacrolix/torrent) exposed
// as the "builtin" download client. The torrent list survives restarts via
// the torrent_sessions table; piece completion lives in a bolt file under
// the download dir, so boot re-adds never re-download. A finished file is not
// re-hashed either; an unfinished one is (see checkingStored).
package bittorrent

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	antorrent "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/anacrolix/torrent/types"
	"go.opentelemetry.io/otel"
	"golang.org/x/time/rate"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
)

var tracer = otel.Tracer("github.com/datahearth/streamline/internal/bittorrent")

// sessionDirName holds engine-owned state (bolt piece completion) inside
// the download dir, so wiping the download dir also resets the engine.
const sessionDirName = ".streamline-session"

func sessionDir(downloadDir string) string {
	return filepath.Join(downloadDir, sessionDirName)
}

// PieceCompletionPath is the bolt file New keeps piece completion in for a
// builtin client downloading into downloadDir. Re-adding a torrent reads it
// for every piece.
func PieceCompletionPath(downloadDir string) string {
	return filepath.Join(sessionDir(downloadDir), ".torrent.bolt.db")
}

// torrentState mirrors the persisted per-torrent flags for cheap access on
// every status call.
type torrentState struct {
	paused      bool
	seedStopped bool
	completedAt time.Time
	addedAt     time.Time
	// uploadedBase is what prior processes uploaded. anacrolix's own counter
	// starts at zero every boot, so ratio has to be read off base + counter or
	// a restart silently forgives whatever the torrent already gave back.
	uploadedBase int64
	// uploadedPersisted is the last total written to TorrentSession. The
	// minute tick would otherwise rewrite the row for every torrent whether
	// or not it moved, and a torrent nobody leeches from uploads nothing —
	// 20 idle torrents cost ~28,800 no-op commits a day through the one
	// SQLite write connection every other write queues behind.
	uploadedPersisted int64
	// selectionMode and wantedFiles mirror the persisted file-selection
	// columns, consulted by applyFilePriorities every time startWhenReady
	// runs — including the metadata-resolve re-run after a restore, so a
	// restart can't erase a skip the way an unconditional bump would.
	selectionMode string
	wantedFiles   []int
	// watching is set while a completion watcher runs for the torrent, and
	// wake nudges it to look again: a resume changes status with no piece
	// changing state.
	watching bool
	wake     chan struct{}
	// prioritized records that the selection's priorities have been applied
	// at least once, and is what status reports StatusFetching against until
	// then. Every file starts at anacrolix's PiecePriorityNone, so before
	// that pass wantedBytes is 0 and so is wantedMissing — which the
	// completed branch reads as "nothing left to fetch". Raised only by
	// prioritize, and never persisted: a restart re-applies priorities from
	// the session row, so carrying it across one would claim a pass that has
	// not run yet.
	prioritized bool
	// closedSeeders are the seeders dropSeedersOnce closed, kept dialable for
	// SetWantedFiles to hand back. Never persisted: a restart re-announces.
	closedSeeders []antorrent.PeerInfo
	// queued is set while the torrent waits for a download slot. Never
	// persisted: every torrent with data to fetch queues again at boot.
	queued bool
	// slotSince is when a started torrent took its slot, slotReceived the
	// bytes it had received when last looked at, and slotActiveAt when that
	// count last moved.
	slotSince, slotActiveAt time.Time
	slotReceived            int64
}

// Engine wraps one anacrolix torrent client. It implements download.Client
// (the "builtin" client_type) and Manager (the /api/v1/torrents surface).
type Engine struct {
	client      *antorrent.Client
	storageImpl storage.ClientImplCloser
	paths       *contentPaths
	removals    *dataRemovals
	store       db.Store
	downloadDir string
	seedRatio   float64
	seedTime    time.Duration
	// maxTorrents is the resolved max_torrents; AddTorrent reads it through
	// torrentCap, which treats 0 (an Engine not built by New) as the default.
	maxTorrents int
	// maxActiveDownloads is the resolved max_active_downloads, read through
	// downloadCap.
	maxActiveDownloads int
	// slotMu orders every decision to hold or start a torrent's download, so a
	// pause cannot land in the middle of assignSlots. Taken before mu.
	slotMu   sync.Mutex
	slotKick chan struct{}
	// bindAddr is the resolved interface/IP the engine actually bound to
	// (empty = all interfaces); surfaced in the download-client read view.
	bindAddr string
	// listener and packetConn are the engine's own peer sockets. Owning them
	// is what makes SetListenPort possible: anacrolix can neither retire a
	// listener nor change the port it announces.
	listener   *rebindableListener
	packetConn *rebindablePacketConn
	// entry and bindIP are what the client was built from; a magnet probe
	// builds its own client from the same two. probing lets one run at a time.
	entry   config.DownloadClientEntry
	bindIP  net.IP
	probing sync.Mutex

	mu    sync.Mutex
	state map[string]*torrentState
	// sample holds each torrent's rate history, written by sampleRates.
	sample map[string]*rateMonitor
	// peerReads holds the last read of each viewed torrent's connections,
	// written by Details (peerRates).
	peerReads map[string]*peerSnapshot
	// refusals maps the hash of a torrent the path guard refused to the reason,
	// kept after the torrent is dropped so GetTorrent can still tell the
	// download manager why it is gone.
	refusals map[string]string

	// restoring is closed once boot has re-added every persisted session.
	// Until then the client holds only some of them, and a missing torrent
	// reads as ErrTorrentNotFound, which the download manager takes for
	// "removed by hand" and purges the record: every method that looks a
	// torrent up waits on it (awaitRestore). nil means nothing to restore.
	restoring chan struct{}
	// restored is what the restore has to re-add and how far it got; the
	// torrent list answers from it while restoring is open.
	restored restoreState

	stop chan struct{}
	wg   sync.WaitGroup
	// completed is the OnCompleted hook, read by every completion watcher.
	completed  atomic.Pointer[func(hash string)]
	filesKnown atomic.Pointer[func(hash string)]
}

var errEngineClosed = errors.New("torrent engine closed")

func (e *Engine) awaitRestore(ctx context.Context) error {
	if e.restoring == nil {
		return nil
	}
	select {
	case <-e.restoring:
		return nil
	case <-e.stop:
		return errEngineClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Restoring reports whether boot is still re-adding persisted sessions. A
// reader that can show a stale value asks this first and skips its read: any
// lookup would wait for the restore to end (awaitRestore).
func (e *Engine) Restoring() bool {
	if e.restoring == nil {
		return false
	}
	select {
	case <-e.restoring:
		return false
	default:
		return true
	}
}

// New starts the engine from the enabled builtin download-client config
// entry and re-adds every persisted torrent session in the background: with
// hundreds of sessions on network storage that takes minutes, and boot must
// not wait on it before it listens.
func New(ctx context.Context, store db.Store) (*Engine, error) {
	entry, ok := config.BuiltinDownloadClient()
	if !ok {
		return nil, errors.New("no enabled builtin download client configured")
	}
	var seedTime time.Duration
	if entry.SeedTime != "" {
		var err error
		seedTime, err = time.ParseDuration(entry.SeedTime)
		if err != nil {
			return nil, fmt.Errorf("parse seed_time: %w", err)
		}
	}
	// Resolve bind_interface before touching disk or the network: a bad value
	// must stop the engine rather than silently leak peer traffic elsewhere.
	bindIP, err := resolveBindIP(entry.BindInterface)
	if err != nil {
		return nil, err
	}
	stateDir := sessionDir(entry.DownloadDir)
	if err := os.MkdirAll(stateDir, 0o750); err != nil {
		return nil, fmt.Errorf("create session dir: %w", err)
	}
	sessions, err := store.ListTorrentSessions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list torrent sessions: %w", err)
	}
	live := make(map[string]bool, len(sessions))
	for _, s := range sessions {
		live[s.InfoHash] = true
	}
	if err := pruneCompletion(
		PieceCompletionPath(entry.DownloadDir),
		live,
	); err != nil {
		return nil, fmt.Errorf("prune piece completion: %w", err)
	}
	bolt, err := storage.NewBoltPieceCompletion(stateDir)
	if err != nil {
		return nil, fmt.Errorf("open piece completion: %w", err)
	}
	pc := settledCompletion{bolt}
	st, paths := newContentStorage(entry.DownloadDir, pc)

	peers, err := newPeerClient(ctx, entry, bindIP, st, entry.ListenPort)
	if err != nil {
		closeAndWarn(ctx, "torrent storage", st)
		return nil, err
	}
	client, listener, packetConn := peers.client, peers.listener, peers.packetConn
	var bindAddr string
	if bindIP != nil {
		bindAddr = bindIP.String()
	}
	e := &Engine{
		client:             client,
		storageImpl:        st,
		paths:              paths,
		removals:           newDataRemovals(store, paths),
		store:              store,
		downloadDir:        entry.DownloadDir,
		seedRatio:          entry.SeedRatio,
		seedTime:           seedTime,
		maxTorrents:        resolveBounds(entry).torrents,
		bindAddr:           bindAddr,
		listener:           listener,
		packetConn:         packetConn,
		entry:              entry,
		bindIP:             bindIP,
		state:              map[string]*torrentState{},
		sample:             map[string]*rateMonitor{},
		refusals:           map[string]string{},
		restoring:          make(chan struct{}),
		stop:               make(chan struct{}),
		slotKick:           make(chan struct{}, 1),
		maxActiveDownloads: resolveBounds(entry).activeDownloads,
	}
	paths.onRefuse = e.refuseTorrent
	if err := e.removals.load(ctx); err != nil {
		if cerr := e.Close(); cerr != nil {
			slog.WarnContext(ctx, "engine close after failed load", "error", cerr)
		}
		return nil, err
	}
	e.registerEngineGauges(ctx)
	e.restored.begin(sessions)
	e.wg.Go(e.assignSlotsLoop)
	e.wg.Go(func() {
		started := time.Now()
		if !e.restore(ctx, sessions) {
			return
		}
		e.finishRestore()
		slog.InfoContext(ctx, "torrent sessions restored",
			"sessions", len(sessions), "elapsed", time.Since(started))
		// After restore: a name a restored torrent claimed is that torrent's,
		// and the retry leaves its files alone. The enforcer retries every
		// minute, so it starts after this too.
		e.removals.retryAll(ctx)
		e.wg.Go(e.enforceSeedLimits)
		e.wg.Go(e.dropRedundantSeeders)
		e.wg.Go(e.sampleRates)
	})
	return e, nil
}

// peerClient is an anacrolix client and the peer sockets it rides. The sockets
// are the caller's to close, after the client.
type peerClient struct {
	client     *antorrent.Client
	listener   *rebindableListener
	packetConn *rebindablePacketConn
}

// newPeerClient starts an anacrolix client on its own peer sockets, bound to
// bindIP when one is set, with the TCP dialers the config leaves out.
func newPeerClient(
	ctx context.Context,
	entry config.DownloadClientEntry,
	bindIP net.IP,
	st storage.ClientImpl,
	port uint16,
) (*peerClient, error) {
	packetConn, listener, err := newPeerSockets(ctx, bindIP, port)
	if err != nil {
		return nil, err
	}

	cc := newClientConfig(entry, bindIP, st, packetConn)

	client, err := antorrent.NewClient(cc)
	if err != nil {
		closeAndWarn(ctx, "listener after client failure", listener)
		closeAndWarn(ctx, "packet conn after client failure", packetConn)
		return nil, fmt.Errorf("start torrent client: %w", err)
	}
	client.AddListener(listener)
	// cc.DisableTCP stops anacrolix from creating any TCP socket of its own,
	// and cl.dialers is populated only from sockets it created — so without a
	// dialer added here, nothing ever dials TCP and every outbound peer
	// connection is uTP-only. Both branches exist to supply the TCP dialer
	// anacrolix then does not; only the *binding* differs.
	if bindIP != nil {
		network := "tcp6"
		if bindIP.To4() != nil {
			network = "tcp4"
		}
		client.AddDialer(antorrent.NetworkDialer{
			Network: network,
			Dialer:  &net.Dialer{LocalAddr: &net.TCPAddr{IP: bindIP}},
		})
	} else {
		client.AddDialer(antorrent.NetworkDialer{
			Network: "tcp4",
			Dialer:  &net.Dialer{},
		})
		client.AddDialer(antorrent.NetworkDialer{
			Network: "tcp6",
			Dialer:  &net.Dialer{},
		})
	}
	return &peerClient{
		client: client, listener: listener, packetConn: packetConn,
	}, nil
}

// closeAndWarn closes a socket whose close is not the caller's outcome — a
// replacement being retired, or a partially built pair being unwound after
// some other failure. what names it in the message ("retired listener").
// Every such site logs and carries on, because the error the caller is
// already returning (or the success it is already committed to) is the one
// that matters.
func closeAndWarn(ctx context.Context, what string, c io.Closer) {
	if err := c.Close(); err != nil {
		slog.WarnContext(ctx, "closing "+what+" failed", "error", err)
	}
}

// maxPeerSocketBindAttempts bounds the retry newPeerSockets runs when the
// requested port is 0: the UDP port the OS hands out can already be taken on
// the independent TCP port space, so a collision is retried rather than
// failing the engine outright.
const maxPeerSocketBindAttempts = 5

// newPeerSockets binds the engine's UDP (uTP/DHT) and TCP (peer) sockets.
//
// Client.LocalPort reads only the first entry in cl.listeners — the uTP
// socket riding the packet conn — and that is the port every tracker
// announce carries. An inbound TCP peer dials whatever port the announce
// named, so the TCP listener has to answer on that same number or it is
// unreachable despite "working" from the engine's own point of view. A
// configured port binds both directly; port 0 asks the OS for a UDP port
// first and then binds TCP to the number it got, retrying the pair if that
// second bind loses a race for the port.
func newPeerSockets(
	ctx context.Context, bindIP net.IP, port uint16,
) (*rebindablePacketConn, *rebindableListener, error) {
	if port != 0 {
		pc, err := newRebindablePacketConn(bindIP, port)
		if err != nil {
			return nil, nil, err
		}
		ln, err := newRebindableListener(bindIP, port)
		if err != nil {
			closeAndWarn(ctx, "packet conn after listener failure", pc)
			return nil, nil, err
		}
		return pc, ln, nil
	}

	var lastErr error
	for range maxPeerSocketBindAttempts {
		pc, err := newRebindablePacketConn(bindIP, 0)
		if err != nil {
			lastErr = err
			continue
		}
		addr, ok := pc.LocalAddr().(*net.UDPAddr)
		if !ok {
			lastErr = fmt.Errorf(
				"unexpected packet conn local address type %T", pc.LocalAddr())
			closeAndWarn(ctx, "packet conn after address lookup failure", pc)
			continue
		}
		lnPort, ok := narrowPort(addr.Port)
		if !ok {
			lastErr = fmt.Errorf(
				"packet conn bound to out-of-range port %d",
				addr.Port,
			)
			closeAndWarn(ctx, "packet conn after port range failure", pc)
			continue
		}
		ln, err := newRebindableListener(bindIP, lnPort)
		if err != nil {
			lastErr = err
			closeAndWarn(ctx, "packet conn after listener retry failure", pc)
			continue
		}
		return pc, ln, nil
	}
	return nil, nil, fmt.Errorf(
		"bind matching peer sockets after %d attempts: %w",
		maxPeerSocketBindAttempts, lastErr)
}

// newClientConfig builds the anacrolix client config. A nil bindIP means "all
// interfaces"; a non-nil one only half-binds the client, and New must attach
// the matching source-bound dialer for it to reach peers at all.
func newClientConfig(
	entry config.DownloadClientEntry,
	bindIP net.IP,
	st storage.ClientImpl,
	pc *rebindablePacketConn,
) *antorrent.ClientConfig {
	cc := antorrent.NewDefaultClientConfig()
	cc.DataDir = entry.DownloadDir
	cc.DefaultStorage = st
	cc.Seed = true
	cc.NoDHT = entry.DisableDHT
	// The pion WebRTC/DTLS/ICE stack anacrolix links for webtorrent carries
	// real CVEs and a plain BitTorrent-over-TCP/uTP client never needs it. No
	// config key re-enables it; the only cost is that ws:// and wss:// trackers
	// in an announce list are skipped.
	cc.DisableWebtorrent = true
	cc.Slogger = engineSlogger()
	applyMemoryBounds(cc, resolveBounds(entry))
	// cc.ListenPort is deliberately left alone. It only reaches
	// listenAllWithListenFunc, whose one remaining network is served by the
	// ListenPacket closure below — which hands back a conn newPeerSockets
	// already bound to entry.ListenPort and ignores the address it is asked
	// for. Setting it read as though it decided a port; it decides nothing.
	//
	// The engine registers its own rebindable TCP listener and supplies the
	// uTP/DHT packet conn, so both report a port it can move. A socket
	// anacrolix created would sit at cl.listeners[0] — the entry LocalPort
	// reads, and the port every tracker announce carries — with no way to
	// retire it: AddListener only appends.
	cc.DisableTCP = true
	if pc != nil {
		cc.ListenPacket = func(string, string) (net.PacketConn, error) {
			return pc, nil
		}
		// The engine hands anacrolix one packet conn, so the client must be told
		// about exactly one UDP network, or listenAllRetry calls ListenPacket
		// once per network and builds two utp.Socket instances racing each other
		// to read the same pc. DisableIPv6 is how; its cost is that anacrolix
		// rejects every inbound IPv6 peer and skips udp6:// trackers, while the
		// tcp6 dialer added in New still dials IPv6 peers outbound.
		// IPv4-mapped remotes keep To4() != nil, so v4 traffic is unaffected.
		if bindIP == nil {
			cc.DisableIPv6 = true
		}
	}
	if entry.MaxUploadKbps > 0 {
		cc.UploadRateLimiter = rate.NewLimiter(
			rate.Limit(entry.MaxUploadKbps*1024), 256<<10,
		)
	}
	if entry.MaxDownloadKbps > 0 {
		cc.DownloadRateLimiter = rate.NewLimiter(
			rate.Limit(entry.MaxDownloadKbps*1024), 1<<20,
		)
	}
	if bindIP != nil {
		host := bindIP.String()
		cc.ListenHost = func(string) string { return host }
		// anacrolix pins uTP/DHT dials to the listen socket, but its TCP
		// dialer is not source-bound (dialTcpFromListenPort is compiled off).
		// Drop the default socket dialers so peer traffic can only leave
		// through the source-bound dialer New attaches to the client — this
		// config on its own leaves the client unable to dial peers at all, so
		// the two halves must stay together. Constrain listeners to the bound
		// address family so the mismatched family doesn't fail to bind.
		cc.DialForPeerConns = false
		if bindIP.To4() != nil {
			cc.DisableIPv6 = true
		} else {
			cc.DisableIPv4 = true
		}
		// UPnP discovery ignores every binding above: anacrolix multicasts an
		// SSDP M-SEARCH out of *each* multicast-capable interface and then asks
		// whichever IGD answers to open an inbound mapping for the host's real
		// WAN address. On a VPN-bound setup that both announces our presence on
		// the LAN and forwards a port around the tunnel, so the binding stops
		// being fail-closed. Peers reach a bound engine through the tunnel's own
		// forwarding, not the LAN router's.
		cc.NoDefaultPortForwarding = true
	}
	// Tracker announces (HTTP + UDP) and webseed/metainfo HTTP go through
	// these, never through the peer sockets. With bind_interface set they are
	// source-bound to it too — anacrolix's own dialers are unbound and would
	// leave via the host default route, leaking the real IP to trackers and
	// webseeds. Bound or not, they refuse internal addresses (egress.go).
	srcDialer := &net.Dialer{Control: refuseInternalDial}
	if bindIP != nil {
		srcDialer.LocalAddr = &net.TCPAddr{IP: bindIP}
	}
	cc.TrackerDialContext = srcDialer.DialContext
	cc.HTTPDialContext = srcDialer.DialContext
	cc.TrackerListenPacket = func(network, _ string) (net.PacketConn, error) {
		pc, err := net.ListenUDP(network, &net.UDPAddr{IP: bindIP})
		if err != nil {
			return nil, err
		}
		return egressPacketConn{pc}, nil
	}
	return cc
}

// resolveBindIP turns a bind_interface config value into the local IP the
// engine binds its listeners and dials to. Empty means "all interfaces"
// (nil, nil). A literal IP is used verbatim; otherwise the value is an
// interface name whose first usable unicast address (IPv4 preferred) is
// chosen. A missing interface, or one with no usable address, is an error so
// the engine refuses to start rather than leak traffic onto another interface.
func resolveBindIP(iface string) (net.IP, error) {
	if iface == "" {
		return nil, nil
	}
	if ip := net.ParseIP(iface); ip != nil {
		return ip, nil
	}
	ifi, err := net.InterfaceByName(iface)
	if err != nil {
		return nil, fmt.Errorf("resolve bind_interface %q: %w", iface, err)
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return nil, fmt.Errorf("read bind_interface %q addresses: %w", iface, err)
	}
	var v4, v6 net.IP
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		if ip.To4() != nil {
			if v4 == nil {
				v4 = ip
			}
		} else if v6 == nil {
			v6 = ip
		}
	}
	switch {
	case v4 != nil:
		return v4, nil
	case v6 != nil:
		return v6, nil
	default:
		return nil, fmt.Errorf(
			"bind_interface %q has no usable unicast address",
			iface,
		)
	}
}

// Close stops background loops and shuts the torrent client down. Resume
// state is already on disk (bolt piece completion + ent rows).
func (e *Engine) Close() error {
	start := time.Now()
	close(e.stop)
	e.wg.Wait()
	// Snapshot before closing: client.Close empties the torrent set.
	torrents := e.client.Torrents()
	e.flushUploaded(context.Background())
	errs := e.client.Close()
	waitPieceMarks(torrents)
	// Closing the completion store writes every mark it buffered, which can
	// outlast the pod's termination grace; the two lines date each half.
	slog.InfoContext(
		context.Background(),
		"torrent clients closed, saving piece completion",
		"elapsed",
		time.Since(start),
	)
	// A custom DefaultStorage is not closed by client.Close (only the
	// fallback file storage is); close it explicitly.
	if err := e.storageImpl.Close(); err != nil {
		errs = append(errs, err)
	}
	slog.InfoContext(context.Background(), "piece completion saved",
		"elapsed", time.Since(start))
	// client.Close only closes sockets it created itself; a listener
	// registered via AddListener is ours to close (anacrolix's own doc on
	// AddListener says so).
	if err := e.listener.Close(); err != nil {
		errs = append(errs, err)
	}
	if err := e.packetConn.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// pieceMarkPollInterval paces the shutdown wait below. anacrolix publishes
// piece-state changes over a pubsub that Torrent.close tears down
// (torrent.go:1136), so a mark finishing after the client closed can only be
// observed by polling.
const pieceMarkPollInterval = 500 * time.Microsecond

// waitPieceMarks blocks until every piece-completion mark anacrolix committed
// to before the client closed has finished writing.
//
// A mark runs with the client lock released and outside the per-torrent
// storage lock, on a hasher goroutine Client.Close does not await — see
// drainingStorage for the full trace — so closing the completion store as soon
// as Client.Close returns can cut a mark off mid-write and cost the piece its
// persisted completion. PieceState.Marking is the fence: pieceHashed raises it
// under the client lock (torrent.go:2635) right after the same critical
// section decided the torrent was still open (:2619), and lowers it from a
// defer once the mark has returned (:2637-2640). Client.Close sets that closed
// flag under the same lock (torrent.go:1103 via client.go:542-553), so once it
// has returned every mark that will ever run is already flagged, and waiting
// the flags out is a terminating wait rather than a grace period.
func waitPieceMarks(torrents []*antorrent.Torrent) {
	for _, t := range torrents {
		if t.Info() == nil {
			continue
		}
		for pieceMarkInFlight(t) {
			time.Sleep(pieceMarkPollInterval)
		}
	}
}

func pieceMarkInFlight(t *antorrent.Torrent) bool {
	for _, run := range t.PieceStateRuns() {
		if run.Marking {
			return true
		}
	}
	return false
}

// restore re-adds every persisted torrent session and reports whether it got
// through all of them; it stops early, returning false, once the engine is
// closing. Unrestorable rows are skipped with a warning rather than failing
// boot.
//
// A row whose stored source no longer parses is deleted: it fails the same way
// on every boot, and no API can reach a torrent that never goes live. A failed
// re-add keeps its row — that can be transient, a download mount not ready
// yet, and deleting on it would lose the torrent for good.
func (e *Engine) restore(ctx context.Context, sessions []*ent.TorrentSession) bool {
	for i, s := range sessions {
		select {
		case <-e.stop:
			return false
		default:
		}
		// Every session before this one is settled: re-added, or skipped.
		e.restored.done.Store(int64(i))
		spec, _, _, err := specFromSource(download.TorrentSource{
			Magnet: s.SourceMagnet,
			Bytes:  s.SourceTorrent,
		})
		if err != nil {
			slog.WarnContext(
				ctx,
				"dropping a torrent session whose source no longer parses",
				"info_hash",
				s.InfoHash,
				"error",
				err,
			)
			if err := e.store.DeleteTorrentSessionByHash(
				ctx,
				s.InfoHash,
			); err != nil {
				slog.WarnContext(
					ctx,
					"could not drop the unrestorable torrent session",
					"info_hash",
					s.InfoHash,
					"error",
					err,
				)
			}
			continue
		}
		// Same guard as the add path, and it matters more here: the panic an
		// unusable announce URL triggers would land on the boot goroutine,
		// and a magnet stored before that guard existed is replayed on every
		// start.
		if trackers, dropped := dropUnusableTrackers(spec.Trackers); dropped > 0 {
			spec.Trackers = trackers
			slog.WarnContext(ctx, "ignoring unusable announce URLs",
				"info_hash", s.InfoHash, "dropped", dropped,
				"remaining", len(trackers))
		}
		e.paths.trust(spec.InfoHash)
		t, _, err := e.client.AddTorrentSpec(spec)
		if err != nil {
			slog.WarnContext(ctx, "failed to re-add torrent",
				"info_hash", s.InfoHash, "error", err)
			continue
		}
		st := &torrentState{
			paused:            s.Paused,
			seedStopped:       s.SeedStopped,
			addedAt:           s.CreateTime,
			uploadedBase:      s.Uploaded,
			uploadedPersisted: s.Uploaded,
			selectionMode:     string(s.SelectionMode),
			wantedFiles:       s.WantedFiles,
		}
		if s.CompletedAt != nil {
			st.completedAt = *s.CompletedAt
		}
		e.mu.Lock()
		e.state[s.InfoHash] = st
		e.mu.Unlock()
		if s.Paused {
			t.DisallowDataDownload()
			t.DisallowDataUpload()
		}
		// Arm the metadata watcher even for paused sessions: a magnet re-adds
		// with Info()==nil, and the default file prioritization must fire once
		// metadata resolves so a subsequent resume isn't stuck with no wanted
		// pieces. Data stays gated by the Disallow calls above until resumed.
		e.startWhenReady(t, s.SeedStopped, s.SourceMagnet != "")
	}
	e.restored.done.Store(int64(len(sessions)))
	return true
}

// startWhenReady begins downloading once torrent metadata is known. Magnet
// adds resolve info asynchronously, so this must not block the caller.
func (e *Engine) startWhenReady(t *antorrent.Torrent, seedStopped, magnet bool) {
	e.wg.Go(func() {
		select {
		case <-t.GotInfo():
		case <-t.Closed(): // events.Done is <-chan struct{}
			return
		case <-e.stop:
			return
		}
		if seedStopped {
			t.DisallowDataUpload()
		}
		hash := t.InfoHash().HexString()
		st := e.getState(hash)
		e.selectFiles(t, st.selectionMode, st.wantedFiles)
		e.watchCompletion(t, hash)
		if fn := e.filesKnown.Load(); st.selectionMode == "pending" && fn != nil {
			(*fn)(hash)
		}
		if err := e.store.SetTorrentSessionName(
			context.Background(), hash, t.Name(),
		); err != nil {
			slog.WarnContext(context.Background(),
				"persisting resolved torrent name failed",
				"info_hash", hash, "error", err)
		}
		if magnet {
			e.keepMetainfo(t, hash)
		}
	})
}

// keepMetainfo stores what a magnet resolved to as the session's source, so
// the next boot re-adds it with its files known instead of waiting on the
// swarm for the metadata again.
func (e *Engine) keepMetainfo(t *antorrent.Torrent, hash string) {
	raw, err := encodeMetainfo(t)
	if err != nil {
		slog.WarnContext(context.Background(),
			"encoding a resolved magnet's metainfo failed",
			"info_hash", hash, "error", err)
		return
	}
	// restore drops a session whose source it cannot parse, and specFromSource
	// refuses anything over this cap: such a torrent stays a magnet.
	if len(raw) > download.MaxTorrentFileSize {
		return
	}
	if err := e.store.SetTorrentSessionSource(
		context.Background(), hash, raw,
	); err != nil {
		slog.WarnContext(context.Background(),
			"persisting a resolved magnet's metainfo failed",
			"info_hash", hash, "error", err)
	}
}

// prioritize is the only way file priorities are ever applied. It runs
// applyFilePriorities and then raises the state's prioritized flag, so the
// window between a torrent being registered with the client and its
// selection taking effect has exactly one closing point — the window status
// reports as StatusFetching rather than letting an all-None torrent read as
// seeding.
func (e *Engine) prioritize(t *antorrent.Torrent, mode string, wanted []int) {
	applyFilePriorities(t, mode, wanted)
	e.setState(t.InfoHash().HexString(), func(st *torrentState) {
		st.prioritized = true
	})
}

// applyFilePriorities sets every file's priority from the persisted
// selection, and runs every time startWhenReady does — including the
// metadata-resolve re-run after a restore. File priorities are the engine's
// single demand source — never DownloadAll, whose piece-level demand is
// max()-merged and can't be retracted by a later per-file skip — so this is
// the only place demand is decided.
//
// mode "all" (also the zero value, so an unrecorded state behaves exactly
// like a session created before selection existed) bumps every
// still-unprioritized file from anacrolix's None default to Normal, and
// leaves a file the user already prioritized untouched. mode "pending" is a
// selective grab whose keep-set isn't known yet: bump nothing, so a magnet
// fetches metadata (priority-independent) but no data piece. mode "explicit"
// wants exactly wanted's indexes and skips the rest — unconditionally,
// unlike "all", so a repeat run (a restart's metadata re-resolve) reproduces
// the same skip instead of an unconditional bump erasing it.
func applyFilePriorities(t *antorrent.Torrent, mode string, wanted []int) {
	switch mode {
	case "pending":
	case "explicit":
		keep := make(map[int]struct{}, len(wanted))
		for _, i := range wanted {
			keep[i] = struct{}{}
		}
		for i, f := range t.Files() {
			if _, ok := keep[i]; ok {
				if f.Priority() == types.PiecePriorityNone {
					f.SetPriority(types.PiecePriorityNormal)
				}
			} else {
				f.SetPriority(types.PiecePriorityNone)
			}
		}
	default: // "all"
		for _, f := range t.Files() {
			if f.Priority() == types.PiecePriorityNone {
				f.SetPriority(types.PiecePriorityNormal)
			}
		}
	}
}

func (e *Engine) setState(hash string, mut func(*torrentState)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	st, ok := e.state[hash]
	if !ok {
		st = &torrentState{}
		e.state[hash] = st
	}
	mut(st)
}

func (e *Engine) getState(hash string) torrentState {
	e.mu.Lock()
	defer e.mu.Unlock()
	if st, ok := e.state[hash]; ok {
		return *st
	}
	return torrentState{}
}

// parseHash validates a 40-char hex infohash. Bad input maps to
// download.ErrTorrentNotFound so callers get uniform not-found semantics.
func parseHash(s string) (metainfo.Hash, error) {
	var h metainfo.Hash
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != len(h) {
		return h, fmt.Errorf("%w: %q", download.ErrTorrentNotFound, s)
	}
	copy(h[:], b)
	return h, nil
}

// torrent resolves a hex infohash to the live torrent.
func (e *Engine) torrent(hash string) (*antorrent.Torrent, error) {
	h, err := parseHash(hash)
	if err != nil {
		return nil, err
	}
	t, ok := e.client.Torrent(h)
	if !ok {
		return nil, fmt.Errorf("%w: %s", download.ErrTorrentNotFound, hash)
	}
	return t, nil
}
