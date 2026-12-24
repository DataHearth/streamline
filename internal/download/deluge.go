package download

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/anacrolix/torrent/metainfo"

	"github.com/datahearth/streamline/internal/otelx"
)

// delugePrefetchTimeout is the deadline (seconds) core.prefetch_magnet_metadata
// itself enforces waiting on peers for the metadata exchange.
const delugePrefetchTimeout = 30

// delugeRPCPath is the Deluge Web UI JSON-RPC endpoint. streamline drives the
// Web UI (port 8112 by default), not the native daemon RPC — it matches the
// host/port/password config and is what *arr clients have always used.
const delugeRPCPath = "/json"

// Deluge talks the Deluge Web UI JSON-RPC protocol. Auth is the Web UI
// password (auth.login → session cookie); the Web UI must then be attached to
// a daemon (web.connect), which streamline ensures lazily.
type Deluge struct {
	baseURL   string
	password  string
	cookies   []*http.Cookie
	connected bool
	client    *http.Client
}

func NewDeluge(baseURL, password string) *Deluge {
	return &Deluge{
		baseURL:  strings.TrimRight(baseURL, "/"),
		password: password,
		client:   otelx.HTTPClient,
	}
}

type delugeError struct {
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func (e *delugeError) Error() string { return e.Message }

type delugeResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *delugeError    `json:"error"`
}

// rpc posts a raw JSON-RPC call. It does not bootstrap the session (login and
// connect use it directly); callers needing an authenticated daemon use call.
func (d *Deluge) rpc(
	ctx context.Context,
	method string,
	params ...any,
) (json.RawMessage, error) {
	if params == nil {
		params = []any{}
	}
	// id is constant: requests are sequential and the response id is unused.
	payload, err := json.Marshal(map[string]any{
		"method": method, "params": params, "id": 1,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, d.baseURL+delugeRPCPath, bytes.NewReader(payload),
	)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for _, c := range d.cookies {
		req.AddCookie(c)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	if cs := resp.Cookies(); len(cs) > 0 {
		d.cookies = cs
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: status %d", ErrUnexpectedStatus, resp.StatusCode)
	}
	var out delugeResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadResponse, err)
	}
	if out.Error != nil {
		return nil, out.Error
	}
	return out.Result, nil
}

func (d *Deluge) login(ctx context.Context) error {
	raw, err := d.rpc(ctx, "auth.login", d.password)
	if err != nil {
		return err
	}
	var ok bool
	if err := json.Unmarshal(raw, &ok); err != nil {
		return fmt.Errorf("%w: %w", ErrBadResponse, err)
	}
	if !ok {
		return fmt.Errorf("%w: deluge rejected password", ErrUnauthorized)
	}
	return nil
}

// ensureConnected attaches the Web UI to a daemon if it isn't already. A fresh
// Web UI session may not be connected; streamline connects to the first host.
func (d *Deluge) ensureConnected(ctx context.Context) error {
	raw, err := d.rpc(ctx, "web.connected")
	if err != nil {
		return err
	}
	var connected bool
	if err := json.Unmarshal(raw, &connected); err != nil {
		return fmt.Errorf("%w: %w", ErrBadResponse, err)
	}
	if connected {
		return nil
	}
	hraw, err := d.rpc(ctx, "web.get_hosts")
	if err != nil {
		return err
	}
	// web.get_hosts → [[host_id, host, port, status], ...]
	var hosts [][]any
	if err := json.Unmarshal(hraw, &hosts); err != nil {
		return fmt.Errorf("%w: %w", ErrBadResponse, err)
	}
	if len(hosts) == 0 || len(hosts[0]) == 0 {
		return fmt.Errorf("%w: no deluge daemon hosts", ErrUnexpectedStatus)
	}
	hostID, ok := hosts[0][0].(string)
	if !ok {
		return fmt.Errorf("%w: malformed deluge host id", ErrBadResponse)
	}
	_, err = d.rpc(ctx, "web.connect", hostID)
	return err
}

func (d *Deluge) ensureSession(ctx context.Context) error {
	if len(d.cookies) == 0 {
		if err := d.login(ctx); err != nil {
			return err
		}
	}
	if !d.connected {
		if err := d.ensureConnected(ctx); err != nil {
			return err
		}
		d.connected = true
	}
	return nil
}

// call wraps rpc with session bootstrap and a single re-auth retry when the
// daemon reports the session expired.
func (d *Deluge) call(
	ctx context.Context,
	method string,
	params ...any,
) (json.RawMessage, error) {
	if err := d.ensureSession(ctx); err != nil {
		return nil, err
	}
	raw, err := d.rpc(ctx, method, params...)
	if err != nil {
		var de *delugeError
		if errors.As(err, &de) &&
			strings.Contains(strings.ToLower(de.Message), "not authenticated") {
			d.cookies, d.connected = nil, false
			if serr := d.ensureSession(ctx); serr != nil {
				return nil, serr
			}
			return d.rpc(ctx, method, params...)
		}
		return nil, err
	}
	return raw, nil
}

func (d *Deluge) AddTorrent(
	ctx context.Context,
	src TorrentSource,
) (string, error) {
	if len(src.Bytes) == 0 && src.Magnet == "" {
		return "", fmt.Errorf("deluge add: empty torrent source")
	}
	var (
		raw json.RawMessage
		err error
	)
	if src.Magnet != "" {
		raw, err = d.call(
			ctx,
			"core.add_torrent_magnet",
			src.Magnet,
			map[string]any{},
		)
	} else {
		options := map[string]any{}
		if len(src.WantedFiles) > 0 {
			files, ferr := decodeTorrentFiles(src.Bytes)
			if ferr != nil {
				return "", fmt.Errorf("deluge add: %w", ferr)
			}
			options["file_priorities"] = delugeFilePriorities(
				len(files),
				src.WantedFiles,
			)
		}
		dump := base64.StdEncoding.EncodeToString(src.Bytes)
		raw, err = d.call(
			ctx,
			"core.add_torrent_file",
			"release.torrent",
			dump,
			options,
		)
	}
	if err != nil {
		var de *delugeError
		if errors.As(err, &de) &&
			strings.Contains(strings.ToLower(de.Message), "already") {
			return "", ErrTorrentAlreadyExists
		}
		return "", fmt.Errorf("deluge add: %w", err)
	}
	var hash string
	if uerr := json.Unmarshal(raw, &hash); uerr != nil || hash == "" {
		return "", fmt.Errorf("deluge add: no hash returned")
	}
	return strings.ToLower(hash), nil
}

// FetchMagnetMetadata resolves a magnet's metainfo via
// core.prefetch_magnet_metadata WITHOUT admitting the torrent into the
// session — the RPC returns a (torrent_id, base64) pair where the base64
// decodes to a bencoded info dict, not a full .torrent. It is wrapped, with
// the magnet's trackers, into a complete metainfo so the result can go
// through decodeTorrentFiles and AddTorrent like any other .torrent-bytes
// source.
func (d *Deluge) FetchMagnetMetadata(
	ctx context.Context,
	magnet string,
) ([]byte, error) {
	raw, err := d.call(
		ctx, "core.prefetch_magnet_metadata", magnet, delugePrefetchTimeout,
	)
	if err != nil {
		return nil, fmt.Errorf("deluge prefetch magnet metadata: %w", err)
	}
	var result [2]string
	if uerr := json.Unmarshal(raw, &result); uerr != nil {
		return nil, fmt.Errorf(
			"deluge prefetch magnet metadata: %w: %w", ErrBadResponse, uerr,
		)
	}
	// A short/empty array or a null result unmarshals into [2]string without
	// error, leaving result[1] at its zero value — json.Unmarshal treats a
	// missing array element as "leave it zeroed", not a decode failure.
	if result[1] == "" {
		return nil, fmt.Errorf(
			"%w: empty prefetch metadata response", ErrBadResponse,
		)
	}
	infoBytes, derr := base64.StdEncoding.DecodeString(result[1])
	if derr != nil {
		return nil, fmt.Errorf(
			"deluge prefetch magnet metadata: %w: %w", ErrBadResponse, derr,
		)
	}
	mi := metainfo.MetaInfo{InfoBytes: infoBytes}
	// The grab adds these bytes in place of the magnet, so the magnet's
	// trackers ride along as one tier, the way anacrolix reads a magnet.
	if m, perr := metainfo.ParseMagnetUri(magnet); perr == nil &&
		len(m.Trackers) > 0 {
		mi.AnnounceList = metainfo.AnnounceList{m.Trackers}
	}
	var buf bytes.Buffer
	if werr := mi.Write(&buf); werr != nil {
		return nil, fmt.Errorf("deluge prefetch magnet metadata: %w", werr)
	}
	return buf.Bytes(), nil
}

// delugeKeys are the get_torrent_status fields streamline reads.
var delugeKeys = []string{
	"name", "progress", "total_size", "save_path",
	"download_payload_rate", "eta", "state", "is_finished",
	"total_done",
}

type delugeTorrent struct {
	Name                string  `json:"name"`
	Progress            float64 `json:"progress"` // 0-100
	TotalSize           int64   `json:"total_size"`
	SavePath            string  `json:"save_path"`
	DownloadPayloadRate float64 `json:"download_payload_rate"`
	Eta                 float64 `json:"eta"`
	State               string  `json:"state"`
	IsFinished          bool    `json:"is_finished"`
	TotalDone           int64   `json:"total_done"`
	// Label is the Label plugin's status field; absent without the plugin.
	Label string `json:"label"`
}

func (st delugeTorrent) toTorrent(hash string) Torrent {
	return Torrent{
		Hash:          hash,
		Name:          st.Name,
		Status:        mapDelugeState(st.State, st.IsFinished),
		Progress:      st.Progress / 100,
		Size:          st.TotalSize,
		Done:          st.TotalDone,
		Halted:        st.State != "Downloading",
		SavePath:      st.SavePath,
		DownloadSpeed: int64(st.DownloadPayloadRate),
		ETA:           max(int64(st.Eta), 0),
	}
}

func (d *Deluge) GetTorrent(
	ctx context.Context,
	hash string,
) (*Torrent, error) {
	raw, err := d.call(ctx, "core.get_torrent_status", hash, delugeKeys)
	if err != nil {
		return nil, fmt.Errorf("deluge status: %w", err)
	}
	var st delugeTorrent
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("deluge status: %w: %w", ErrBadResponse, err)
	}
	// Deluge returns an empty object {} for an unknown hash.
	if st.Name == "" && st.State == "" {
		return nil, fmt.Errorf("%w: %s", ErrTorrentNotFound, hash)
	}
	t := st.toTorrent(hash)
	return &t, nil
}

// delugeLabelPlugin is the bundled Label plugin's name as
// core.get_enabled_plugins reports it, and delugeLabelKey the status field it
// registers.
const (
	delugeLabelPlugin = "Label"
	delugeLabelKey    = "label"
)

// labelsEnabled reports whether the daemon runs the Label plugin. Asked on
// every listing rather than remembered: the operator can switch the plugin on
// or off at any time, and the status field is only requested from a daemon
// that registers it.
func (d *Deluge) labelsEnabled(ctx context.Context) (bool, error) {
	raw, err := d.call(ctx, "core.get_enabled_plugins")
	if err != nil {
		return false, err
	}
	var plugins []string
	if err := json.Unmarshal(raw, &plugins); err != nil {
		return false, fmt.Errorf("%w: %w", ErrBadResponse, err)
	}
	return slices.Contains(plugins, delugeLabelPlugin), nil
}

// ListTorrents returns every torrent in the daemon. Deluge has no built-in
// way to mark a torrent, and AddTorrent sets none: streamline knows its own
// grabs by their download record. So every torrent comes back Torrent.Foreign
// except one the operator gave the Label plugin's `streamline` label, which
// is the opt-in for adopting a torrent added by hand. Without the plugin
// nothing can be opted in and nothing is adopted.
//
// A failure to read the plugin list fails the listing: answering "all
// foreign" instead would have the adoption pass prune every open proposal.
func (d *Deluge) ListTorrents(ctx context.Context) ([]Torrent, error) {
	labels, err := d.labelsEnabled(ctx)
	if err != nil {
		return nil, fmt.Errorf("deluge list: %w", err)
	}
	keys := delugeKeys
	if labels {
		keys = append(slices.Clone(delugeKeys), delugeLabelKey)
	}
	raw, err := d.call(ctx, "core.get_torrents_status", map[string]any{}, keys)
	if err != nil {
		return nil, fmt.Errorf("deluge list: %w", err)
	}
	var m map[string]delugeTorrent
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("deluge list: %w: %w", ErrBadResponse, err)
	}
	torrents := make([]Torrent, 0, len(m))
	for hash, st := range m {
		t := st.toTorrent(hash)
		t.Foreign = st.Label != managedCategory
		torrents = append(torrents, t)
	}
	return torrents, nil
}

func (d *Deluge) RemoveTorrent(
	ctx context.Context,
	hash string,
	deleteFiles bool,
) error {
	if _, err := d.call(ctx, "core.remove_torrent", hash, deleteFiles); err != nil {
		return fmt.Errorf("deluge remove: %w", err)
	}
	return nil
}

// pause/resume pass a single-element list: Deluge 1.x requires a list and
// 2.x normalizes a non-list to one, so the list form works on both.
func (d *Deluge) PauseTorrent(ctx context.Context, hash string) error {
	if _, err := d.call(ctx, "core.pause_torrent", []string{hash}); err != nil {
		return fmt.Errorf("deluge pause: %w", err)
	}
	return nil
}

func (d *Deluge) ResumeTorrent(ctx context.Context, hash string) error {
	if _, err := d.call(ctx, "core.resume_torrent", []string{hash}); err != nil {
		return fmt.Errorf("deluge resume: %w", err)
	}
	return nil
}

func (d *Deluge) TestConnection(ctx context.Context) error {
	return d.ensureSession(ctx)
}

// FreeSpace measures the daemon's default download location.
func (d *Deluge) FreeSpace(ctx context.Context) (int64, error) {
	raw, err := d.call(ctx, "core.get_free_space")
	if err != nil {
		return 0, fmt.Errorf("deluge free space: %w", err)
	}
	var free int64
	if err := json.Unmarshal(raw, &free); err != nil {
		return 0, fmt.Errorf("deluge free space: %w: %w", ErrBadResponse, err)
	}
	// Deluge 1.3 answers -1 for a path it cannot stat rather than raising.
	if free < 0 {
		return 0, fmt.Errorf("deluge free space: %w: %d", ErrBadResponse, free)
	}
	return free, nil
}

// delugeFilePriorities builds the full positional array core.add_torrent_file
// and core.set_torrent_options expect: libtorrent values, 4 (normal) for a
// wanted index, 0 (skip) for everything else.
func delugeFilePriorities(total int, wanted []int) []int {
	keep := make(map[int]bool, len(wanted))
	for _, idx := range wanted {
		keep[idx] = true
	}
	priorities := make([]int, total)
	for i := range priorities {
		if keep[i] {
			priorities[i] = 4
		}
	}
	return priorities
}

type delugeFile struct {
	Index int    `json:"index"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
}

func (d *Deluge) ListFiles(
	ctx context.Context,
	hash string,
) ([]TorrentFile, error) {
	raw, err := d.call(
		ctx, "core.get_torrent_status", hash, []string{"files", "file_priorities"},
	)
	if err != nil {
		return nil, fmt.Errorf("deluge files: %w", err)
	}
	var st struct {
		Files          []delugeFile `json:"files"`
		FilePriorities []int        `json:"file_priorities"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("deluge files: %w: %w", ErrBadResponse, err)
	}
	// A magnet whose metadata hasn't resolved yet reports an empty files
	// array — same "not ready" outcome as an unknown hash.
	if len(st.Files) == 0 {
		return []TorrentFile{}, nil
	}
	files := make([]TorrentFile, 0, len(st.Files))
	for _, f := range st.Files {
		wanted := true
		if f.Index < len(st.FilePriorities) {
			wanted = st.FilePriorities[f.Index] != 0
		}
		files = append(files, TorrentFile{
			Index:  f.Index,
			Path:   f.Path,
			Size:   f.Size,
			Wanted: wanted,
		})
	}
	return files, nil
}

// SetWantedFiles makes wanted downloaded and skips everything else.
// Skip-everything is refused up front, before any RPC. ListFiles runs first
// and its result sizes the priorities array: torrent.py's set_file_priorities
// silently succeeds against pre-metadata torrents and downloads everything,
// so an empty listing must never reach set_torrent_options.
func (d *Deluge) SetWantedFiles(
	ctx context.Context,
	hash string,
	wanted []int,
) error {
	if len(wanted) == 0 {
		return fmt.Errorf(
			"deluge set wanted files: refusing to skip every file",
		)
	}

	files, err := d.ListFiles(ctx, hash)
	if err != nil {
		return fmt.Errorf("deluge set wanted files: %w", err)
	}
	if len(files) == 0 {
		return fmt.Errorf(
			"deluge set wanted files: no files reported yet",
		)
	}

	priorities := delugeFilePriorities(len(files), wanted)
	if _, err := d.call(
		ctx, "core.set_torrent_options",
		[]string{hash}, map[string]any{"file_priorities": priorities},
	); err != nil {
		return fmt.Errorf("deluge set wanted files: %w", err)
	}
	return nil
}

// mapDelugeState maps a Deluge state string to a TorrentStatus. A finished
// torrent that is paused (seeding disabled) reports Completed so the monitor
// still imports it, and one that is queued is waiting for a seeding slot, not
// for data: it is Seeding. is_finished is read for those two states only. A
// finished torrent Deluge is still Moving has part of its data at neither
// place and must stay Downloading.
func mapDelugeState(state string, isFinished bool) TorrentStatus {
	switch state {
	case "Seeding":
		return StatusSeeding
	case "Paused":
		if isFinished {
			return StatusCompleted
		}
		return StatusPaused
	case "Queued":
		if isFinished {
			return StatusSeeding
		}
		return StatusDownloading
	case "Error":
		return StatusError
	default: // Downloading, Checking, Allocating, Moving
		return StatusDownloading
	}
}
