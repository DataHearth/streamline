// Package sdk is the guest side of Streamline's extension contract, version 2.
// The types mirror internal/extension/contract.go field for field: the JSON tags
// are the wire.
package sdk

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/extism/go-pdk"
)

// APIVersion is the contract version this SDK speaks; a manifest's
// StreamlineAPI must name it.
const APIVersion = 2

type Manifest struct {
	Name          string        `json:"name"`
	Version       string        `json:"version"`
	StreamlineAPI int           `json:"streamline_api"`
	Mounts        []Mount       `json:"mounts"`
	Views         []string      `json:"views"`
	Folders       []string      `json:"folders"`
	Services      []string      `json:"services"`
	AccountCards  []AccountCard `json:"account_cards"`
	// Hooks are the calls the module wants from the host: POST /hooks/<name>
	// with an empty Mount and no Caller, which no client can produce. "library"
	// is sent when a movie, a series or an episode changed, with a
	// LibraryChange as its body. "settings" is sent to check the settings the
	// config file gives.
	Hooks []string `json:"hooks,omitempty"`
}

// HookLibrary is the hook name for library changes.
const HookLibrary = "library"

// HookSettings is the hook a manifest lists to check what the config file
// gives it. POST /hooks/settings carries Settings, Secrets and Hosts, before
// the extension starts and whenever they change. Any answer but a 2xx keeps
// the extension from running, with the body as the reason shown to the admin.
const HookSettings = "settings"

// LibraryChange is the body of the library hook: the folders to compare
// whole ("movies", "series"), and the ids of what changed. An id may be of a
// row that no longer exists.
type LibraryChange struct {
	Full     []string `json:"full,omitempty"`
	Movies   []uint32 `json:"movies,omitempty"`
	Series   []uint32 `json:"series,omitempty"`
	Episodes []uint32 `json:"episodes,omitempty"`
}

// Mount is a prefix the module answers, relative to the path the config
// serves it under: "/" is the whole of that path, "/rest" one segment below.
type Mount struct {
	Prefix string `json:"prefix"`
	Auth   string `json:"auth"`
}

// AccountCard.Mount is the address the account page shows for a credential
// card: what a user pastes into their app, relative to the extension's path
// like a Mount ("/" is /extensions/<name> itself). Name what the app expects
// to be given, never a path the app adds on its own: a Subsonic app appends
// /rest to its server address, so the Subsonic card is "/", and "/rest" would
// make it call /rest/rest.
type AccountCard struct {
	ID       string      `json:"id"`
	Kind     string      `json:"kind"`
	Title    string      `json:"title"`
	Mount    string      `json:"mount"`
	Username string      `json:"username"`
	Fields   []CardField `json:"fields,omitempty"`
}

const (
	CardCredential = "credential"
	CardSettings   = "settings"

	FieldSwitch = "switch"
	FieldNumber = "number"
)

// CardField is one control of a settings card. Min and Max bound a number and
// mean nothing on a switch.
type CardField struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Min   int64  `json:"min"`
	Max   int64  `json:"max"`
}

type Request struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Query   string              `json:"query"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
	// Mount is the manifest mount the request arrived under and BasePath the
	// path the config serves the extension under, so the client asked for
	// BasePath+Mount+Path; both are empty for the extension's own /api and
	// /cards subtrees. Origin is the scheme and host the client used, as
	// Streamline works it out behind its trusted proxies: an absolute link
	// back to the extension is Origin+BasePath+Mount+...
	Mount    string `json:"mount,omitempty"`
	BasePath string `json:"base_path,omitempty"`
	Origin   string `json:"origin,omitempty"`
	// ClientIP is the client's address as Streamline resolves it behind its
	// trusted proxies; X-Forwarded-For in Headers is whatever the client sent.
	ClientIP string   `json:"client_ip,omitempty"`
	Caller   *Caller  `json:"caller,omitempty"`
	Folders  []Folder `json:"folders,omitempty"`
	// TargetUser is the account a settings card is read or written for: an
	// admin editing another user, so it can differ from Caller.
	TargetUser uint32 `json:"target_user,omitempty"`
	// Settings are the entry's settings in Streamline's config file, as given
	// there, and Secrets the contents of its secret_files, by name. Both are
	// empty when the file sets none.
	Settings map[string]json.RawMessage `json:"settings,omitempty"`
	Secrets  map[string]string          `json:"secrets,omitempty"`
	// Hosts is the entry's hosts list. Only the settings hook carries it.
	Hosts []string `json:"hosts,omitempty"`
}

// Folder is a granted directory as the guest sees it: HostPath is what the
// views report, GuestPath is where this call has it mounted.
type Folder struct {
	Name      string `json:"name"`
	HostPath  string `json:"host_path"`
	GuestPath string `json:"guest_path"`
	// ReadOnly is set on the store folder once it holds as much as the
	// config file allows: writes fail until the extension deletes something.
	ReadOnly bool `json:"read_only,omitempty"`
}

// Folder returns the granted folder of that name, when this call has it.
func (r Request) Folder(name string) (Folder, bool) {
	for _, f := range r.Folders {
		if f.Name == name {
			return f, true
		}
	}
	return Folder{}, false
}

// GuestPath maps a path a view reports (a file's host path) to where this
// call has it mounted.
func (r Request) GuestPath(hostPath string) (string, bool) {
	hostPath = path.Clean(hostPath)
	for _, f := range r.Folders {
		root := path.Clean(f.HostPath)
		if hostPath == root {
			return f.GuestPath, true
		}
		if rel, ok := strings.CutPrefix(hostPath, root+"/"); ok {
			return path.Join(f.GuestPath, rel), true
		}
	}
	return "", false
}

// Caller is the signed-in user. KeyID and KeyName are the API key the request
// came with, both zero for a browser session.
type Caller struct {
	ID      uint32 `json:"id"`
	Role    string `json:"role"`
	KeyID   uint32 `json:"key_id,omitempty"`
	KeyName string `json:"key_name,omitempty"`
}

type Response struct {
	Status       int                 `json:"status"`
	Headers      map[string][]string `json:"headers"`
	Body         []byte              `json:"body"`
	ServeFile    *ServeFile          `json:"serve_file,omitempty"`
	ServePoster  *ServePoster        `json:"serve_poster,omitempty"`
	SendFile     *SendFile           `json:"send_file,omitempty"`
	StreamFFmpeg *StreamFFmpeg       `json:"stream_ffmpeg,omitempty"`
	// ServeLookupArt needs the music_requests service.
	ServeLookupArt *ServeLookupArt `json:"serve_lookup_art,omitempty"`
}

// ServeLookupArt asks the host to serve the art of a title that may not be in
// the library, after the guest has returned: Streamline's lookup art. Kind is
// "artists" (an artist MBID) or "albums" (a release-group MBID). No art is a
// bare 404.
type ServeLookupArt struct {
	Kind string `json:"kind"`
	MBID string `json:"mbid"`
}

// SendFile asks the host to stream a file from a granted folder after the
// guest has returned. Path is a host path as the views and Folder.HostPath
// give it; the host finds the folder holding it.
type SendFile struct {
	Path        string `json:"path"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
}

type FFmpegCall struct {
	Tool string   `json:"tool"`
	Args []string `json:"args"`
}

// FFmpegResult is what a run left behind. Error is set, and the rest empty,
// when the host did not run the tool to completion.
type FFmpegResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   []byte `json:"stdout"`
	Stderr   []byte `json:"stderr"`
	Error    string `json:"error"`
}

// StreamFFmpeg asks the host to run ffmpeg after the guest has returned and
// stream its stdout as the response. Fallback is served instead when ffmpeg
// cannot start or fails before its first byte.
type StreamFFmpeg struct {
	Args        []string            `json:"args"`
	ContentType string              `json:"content_type"`
	Headers     map[string][]string `json:"headers"`
	Fallback    *SendFile           `json:"fallback,omitempty"`
}

type ServeFile struct {
	FileID      uint32 `json:"file_id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
}

type ServePoster struct {
	Kind string `json:"kind"`
	ID   uint32 `json:"id"`
}

type SQLCall struct {
	SQL  string `json:"sql"`
	Args []any  `json:"args"`
}

type SQLResult struct {
	Columns      []string `json:"columns"`
	Rows         [][]any  `json:"rows"`
	RowsAffected int64    `json:"rows_affected"`
	LastInsertID int64    `json:"last_insert_id"`
	Error        string   `json:"error"`
}

// WriteManifest is the body of the guest's `manifest` export.
func WriteManifest(m Manifest) int32 {
	if err := pdk.OutputJSON(m); err != nil {
		pdk.SetError(err)
		return 1
	}
	return 0
}

// Dispatch is the body of the guest's `handle` export.
func Dispatch(h func(Request) Response) int32 {
	var req Request
	if err := pdk.InputJSON(&req); err != nil {
		pdk.SetError(err)
		return 1
	}
	if err := pdk.OutputJSON(h(req)); err != nil {
		pdk.SetError(err)
		return 1
	}
	return 0
}

// Query runs a read statement. A statement the database rejects comes back in
// SQLResult.Error with a nil error; the error is for a failed host call.
func Query(
	sql string,
	args ...any,
) (SQLResult, error) {
	return call(hostSQLQuery, sql, args)
}

// Exec runs a write statement against the extension's own database.
func Exec(
	sql string,
	args ...any,
) (SQLResult, error) {
	return call(hostSQLExec, sql, args)
}

// Log writes one line to the host's log, tagged with the extension's name.
// kv is alternating keys and values.
func Log(level, msg string, kv ...any) {
	b, err := json.Marshal(struct {
		Level   string `json:"level"`
		Message string `json:"msg"`
		KV      []any  `json:"kv"`
	}{level, msg, kv})
	if err != nil {
		return
	}
	mem := pdk.AllocateBytes(b)
	defer mem.Free()
	hostLog(mem.Offset())
}

func call(fn func(uint64) uint64, sql string, args []any) (SQLResult, error) {
	in, err := json.Marshal(SQLCall{SQL: sql, Args: args})
	if err != nil {
		return SQLResult{}, err
	}
	mem := pdk.AllocateBytes(in)
	defer mem.Free()
	off := fn(mem.Offset())
	if off == 0 {
		return SQLResult{}, fmt.Errorf("sdk: host call failed")
	}
	out := pdk.FindMemory(off)
	defer out.Free()
	var res SQLResult
	if err := json.Unmarshal(out.ReadBytes(), &res); err != nil {
		return SQLResult{}, err
	}
	return res, nil
}

// FFmpeg runs ffmpeg or ffprobe (tool) with args as given, no shell, in the
// extension's cache folder. A run the host refused or cut short comes back in
// FFmpegResult.Error with a nil error; the error is for a failed host call.
func FFmpeg(tool string, args ...string) (FFmpegResult, error) {
	in, err := json.Marshal(FFmpegCall{Tool: tool, Args: args})
	if err != nil {
		return FFmpegResult{}, err
	}
	mem := pdk.AllocateBytes(in)
	defer mem.Free()
	off := hostFFmpegRun(mem.Offset())
	if off == 0 {
		return FFmpegResult{}, fmt.Errorf("sdk: host call failed")
	}
	out := pdk.FindMemory(off)
	defer out.Free()
	var res FFmpegResult
	if err := json.Unmarshal(out.ReadBytes(), &res); err != nil {
		return FFmpegResult{}, err
	}
	return res, nil
}

// ScanInfo is the host's library scan as ScanStatus reports it; the host
// names the type ScanStatus.
type ScanInfo struct {
	Scanning bool       `json:"scanning"`
	Count    int64      `json:"count"`
	LastScan *time.Time `json:"last_scan"`
}

type scanResult struct {
	ScanInfo
	Error string `json:"error,omitempty"`
}

// ScanStatus reports the library scan: whether one is running, how many
// tracks hold a file on disk and when the last one finished. It needs the
// library_scan service.
func ScanStatus() (ScanInfo, error) { return scan(hostScanStatus) }

// StartScan starts a library scan and returns at once; one already running is
// not an error. While the host runs its one-time startup jobs it returns an
// error for a short while: surface it or retry later. It needs the
// library_scan service.
func StartScan() error {
	_, err := scan(hostScanStart)
	return err
}

func scan(fn func(uint64) uint64) (ScanInfo, error) {
	mem := pdk.AllocateBytes([]byte("{}"))
	defer mem.Free()
	off := fn(mem.Offset())
	if off == 0 {
		return ScanInfo{}, fmt.Errorf("sdk: host call failed")
	}
	out := pdk.FindMemory(off)
	defer out.Free()
	var res scanResult
	if err := json.Unmarshal(out.ReadBytes(), &res); err != nil {
		return ScanInfo{}, err
	}
	if res.Error != "" {
		return ScanInfo{}, errors.New(res.Error)
	}
	return res.ScanInfo, nil
}

// FetchRequest is one HTTP request the host makes for the extension.
type FetchRequest struct {
	Method  string              `json:"method"`
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
}

type FetchResponse struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
	Error   string              `json:"error,omitempty"`
}

// Fetch sends req through the host and returns the answer as it came back: a
// redirect is not followed and a status of 400 or more is not an error. It
// needs the http service, and the URL's host:port must be in the hosts list
// the admin wrote for this extension. The answer is at most 16 MiB.
func Fetch(req FetchRequest) (FetchResponse, error) {
	in, err := json.Marshal(req)
	if err != nil {
		return FetchResponse{}, err
	}
	mem := pdk.AllocateBytes(in)
	defer mem.Free()
	off := hostHTTPRequest(mem.Offset())
	if off == 0 {
		return FetchResponse{}, fmt.Errorf("sdk: host call failed")
	}
	out := pdk.FindMemory(off)
	defer out.Free()
	var res FetchResponse
	if err := json.Unmarshal(out.ReadBytes(), &res); err != nil {
		return FetchResponse{}, err
	}
	if res.Error != "" {
		return FetchResponse{}, errors.New(res.Error)
	}
	return res, nil
}

// The codes a MusicError carries.
const (
	// MusicCodeDenied: the extension does not hold the music_requests service.
	MusicCodeDenied = "denied"
	// MusicCodeUnavailable: the host has no music service, or a genre search on
	// a server whose MusicInfo says it has none.
	MusicCodeUnavailable = "unavailable"
	// MusicCodeInvalid: a bad query or genre length, kind, MBID or field, or
	// "Various Artists".
	MusicCodeInvalid     = "invalid"
	MusicCodeUnknownUser = "unknown_user"
	MusicCodeLocked      = "locked"
	// MusicCodeBusy: MusicSearch and MusicSearchGenre only, two searches of
	// this extension are already running.
	MusicCodeBusy = "busy"
	// MusicCodeFailed: every search failed, or the request could not be made.
	MusicCodeFailed = "failed"
)

// A title's state for the library. Anything but none cannot be asked for.
const (
	MusicStateNone      = "none"
	MusicStateRequested = "requested"
	MusicStateLibrary   = "library"
)

// The outcomes of a MusicAdd.
const (
	MusicOutcomeAdded     = "added"
	MusicOutcomeRequested = "requested"
)

// MusicError is a music call the host refused or could not answer; test its
// Code with errors.As.
type MusicError struct {
	Code    string
	Message string
}

func (e *MusicError) Error() string { return e.Message }

// MusicSearchCall holds either a Query or a Genre, never both.
type MusicSearchCall struct {
	UserID uint32 `json:"user_id"`
	Query  string `json:"query"`
	Genre  string `json:"genre,omitempty"`
}

type MusicArtistRef struct {
	MBID  string `json:"mbid"`
	Name  string `json:"name"`
	State string `json:"state"`
}

type MusicAlbumRef struct {
	MBID  string `json:"mbid"`
	Title string `json:"title"`
	// Type is album, ep, single, compilation, live or other.
	Type string `json:"type"`
	// Year is the first release year, 0 when unknown.
	Year  uint16 `json:"year,omitempty"`
	State string `json:"state"`
}

type MusicArtistHit struct {
	MBID           string `json:"mbid"`
	Name           string `json:"name"`
	Disambiguation string `json:"disambiguation,omitempty"`
	State          string `json:"state"`
}

type MusicAlbumHit struct {
	MusicAlbumRef
	Artist MusicArtistRef `json:"artist"`
}

// MusicTrackHit is a recording, with the one release group picked for it.
type MusicTrackHit struct {
	MBID     string         `json:"mbid"`
	Title    string         `json:"title"`
	Duration uint32         `json:"duration,omitempty"` // seconds
	State    string         `json:"state"`
	Album    MusicAlbumRef  `json:"album"`
	Artist   MusicArtistRef `json:"artist"`
}

// MusicSearchResult answers MusicSearch. The three lists are always arrays.
// Failed names the searches that failed ("artists", "albums", "tracks").
type MusicSearchResult struct {
	Artists []MusicArtistHit `json:"artists"`
	Albums  []MusicAlbumHit  `json:"albums"`
	Tracks  []MusicTrackHit  `json:"tracks"`
	Failed  []string         `json:"failed,omitempty"`
	Error   string           `json:"error,omitempty"`
	Code    string           `json:"code,omitempty"`
}

// MusicAddCall asks for an artist (MBID and Title, its name), an album (a
// release-group MBID, Title, ArtistMBID and ArtistName) or a track (a
// recording MBID, Title, AlbumMBID, ArtistMBID and ArtistName).
type MusicAddCall struct {
	UserID     uint32 `json:"user_id"`
	Kind       string `json:"kind"`
	MBID       string `json:"mbid"`
	AlbumMBID  string `json:"album_mbid,omitempty"`
	ArtistMBID string `json:"artist_mbid,omitempty"`
	ArtistName string `json:"artist_name,omitempty"`
	Title      string `json:"title"`
}

type MusicAddResult struct {
	Outcome string `json:"outcome,omitempty"`
	Error   string `json:"error,omitempty"`
	Code    string `json:"code,omitempty"`
}

// MusicInfoResult answers MusicInfo, or holds Error and Code.
type MusicInfoResult struct {
	// GenreSearch tells whether MusicSearchGenre can answer: the server's
	// admin gave Streamline a ListenBrainz token.
	GenreSearch bool   `json:"genre_search"`
	Error       string `json:"error,omitempty"`
	Code        string `json:"code,omitempty"`
}

// MusicInfo tells what the music calls can do on this server. It asks nobody
// else and names no account, so it can run before anyone signs in. It needs
// the music_requests service.
func MusicInfo() (MusicInfoResult, error) {
	var res MusicInfoResult
	if err := musicCall(hostMusicInfo, struct{}{}, &res); err != nil {
		return MusicInfoResult{}, err
	}
	if res.Code != "" {
		return MusicInfoResult{}, &MusicError{Code: res.Code, Message: res.Error}
	}
	return res, nil
}

// MusicSearch searches MusicBrainz for artists, albums and tracks in the name
// of userID, each with its state for the library. The host runs at most two
// at once per extension: a third is a MusicError with MusicCodeBusy. It
// needs the music_requests service.
func MusicSearch(userID uint32, query string) (MusicSearchResult, error) {
	return musicSearch(MusicSearchCall{UserID: userID, Query: query})
}

// MusicSearchGenre lists at most 30 studio albums and soundtracks of a genre
// ("Hip Hop") that the library does not hold, two per artist; Artists and
// Tracks are empty. They come from a random sample of the genre's more
// listened recordings on ListenBrainz, the albums with the most listeners
// first: a very popular album can be missing, and the list changes from day to
// day. It shares MusicSearch's limit of two at once and needs the same service.
// On a server where MusicInfo's GenreSearch is false it is a MusicError with
// MusicCodeUnavailable.
func MusicSearchGenre(userID uint32, genre string) (MusicSearchResult, error) {
	return musicSearch(MusicSearchCall{UserID: userID, Genre: genre})
}

func musicSearch(c MusicSearchCall) (MusicSearchResult, error) {
	var res MusicSearchResult
	if err := musicCall(hostMusicSearch, c, &res); err != nil {
		return MusicSearchResult{}, err
	}
	if res.Code != "" {
		return MusicSearchResult{}, &MusicError{Code: res.Code, Message: res.Error}
	}
	return res, nil
}

// MusicAdd asks for the music in the name of c.UserID. An admin's or a
// member's ask is added at once (MusicOutcomeAdded); a request-only account's
// waits for approval (MusicOutcomeRequested), and so does anything already
// requested. It needs the music_requests service.
func MusicAdd(c MusicAddCall) (MusicAddResult, error) {
	var res MusicAddResult
	if err := musicCall(hostMusicAdd, c, &res); err != nil {
		return MusicAddResult{}, err
	}
	if res.Code != "" {
		return MusicAddResult{}, &MusicError{Code: res.Code, Message: res.Error}
	}
	return res, nil
}

// MusicStateCall asks what the library makes of an artist, an album (a release
// group) or both, by MusicBrainz id. One of the two is required.
type MusicStateCall struct {
	UserID     uint32 `json:"user_id"`
	ArtistMBID string `json:"artist_mbid,omitempty"`
	AlbumMBID  string `json:"album_mbid,omitempty"`
}

// MusicStateResult answers MusicState: a state for each id asked about, the
// other left empty, or Error and Code.
type MusicStateResult struct {
	Artist string `json:"artist,omitempty"`
	Album  string `json:"album,omitempty"`
	Error  string `json:"error,omitempty"`
	Code   string `json:"code,omitempty"`
}

// MusicState tells what the library makes of an artist, an album or both, in
// the states MusicSearch gives its hits: an id Streamline does not know is
// MusicStateNone. It reads Streamline's database and never asks MusicBrainz.
// It needs the music_requests service.
func MusicState(c MusicStateCall) (MusicStateResult, error) {
	var res MusicStateResult
	if err := musicCall(hostMusicState, c, &res); err != nil {
		return MusicStateResult{}, err
	}
	if res.Code != "" {
		return MusicStateResult{}, &MusicError{Code: res.Code, Message: res.Error}
	}
	return res, nil
}

func musicCall(fn func(uint64) uint64, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	mem := pdk.AllocateBytes(b)
	defer mem.Free()
	off := fn(mem.Offset())
	if off == 0 {
		return fmt.Errorf("sdk: host call failed")
	}
	res := pdk.FindMemory(off)
	defer res.Free()
	return json.Unmarshal(res.ReadBytes(), out)
}
