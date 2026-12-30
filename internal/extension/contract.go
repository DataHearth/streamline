package extension

import (
	"context"
	"encoding/json"
	"time"
)

const APIVersion = 2

const (
	MemoryPages     = 1024 // 64 KiB each: 64 MiB per guest instance
	RequestTimeout  = 30 * time.Second
	SQLTimeout      = 5 * time.Second
	MaxResponseBody = 16 << 20
	MaxWasmBytes    = 32 << 20
	CacheBytes      = 1 << 30
	MaxFFmpegProcs  = 8
	MaxFFmpegStderr = 64 << 10
	// MaxMusicSearches is how many music_search calls one extension runs at
	// once: each holds a store connection for as long as MusicBrainz takes.
	MaxMusicSearches = 2
)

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
	// with an empty mount and no caller. A declaration, not a grant: a hook
	// hands the module nothing it could not already read.
	Hooks []string `json:"hooks,omitempty"`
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
	// Streamline works it out behind its trusted proxies.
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

// Caller is the signed-in user. KeyID and KeyName are the API key the request
// came with, both zero for a browser session: one key per device makes the
// key the device, and a revoked key stops arriving.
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
// "artists" (an artist MBID) or "albums" (a release-group MBID).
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

// FetchCall is one HTTP request a guest asks the host to make, through the
// http grant, to a host the entry's hosts list names.
type FetchCall struct {
	Method  string              `json:"method"`
	URL     string              `json:"url"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
}

// FetchResult is the answer as it came back, a redirect included. Error is
// set, and the rest empty, when the host made no request or got no answer.
type FetchResult struct {
	Status  int                 `json:"status"`
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
	Error   string              `json:"error,omitempty"`
}

// Scanner is the host's library scan, reached through the library_scan
// grant.
type Scanner interface {
	ScanStatus(ctx context.Context) (ScanStatus, error)
	// StartScan returns once the scan is running; one already running is not
	// an error. While the once jobs run at startup it returns
	// scheduler.ErrStarting: the extension surfaces it or retries.
	StartScan(ctx context.Context) error
}

type ScanStatus struct {
	Scanning bool       `json:"scanning"`
	Count    int64      `json:"count"`
	LastScan *time.Time `json:"last_scan"`
}

// ScanResult answers scan_status and scan_start. Error is set, and the status
// zero, when the host did not answer the call.
type ScanResult struct {
	ScanStatus
	Error string `json:"error,omitempty"`
}

// MusicRequests is Streamline's music search and request flow, reached
// through the music_requests grant. UserID is the extension's word: the host
// cannot tell who is really asking. An error of type *MusicError carries its
// Code onto the answer; any other error is MusicCodeFailed.
type MusicRequests interface {
	Search(
		ctx context.Context,
		userID uint32,
		query string,
	) (MusicSearchResult, error)
	// Info asks no provider and names no account.
	Info(ctx context.Context) (MusicInfoResult, error)
	// SearchGenre lists albums of the genre the library does not hold, most
	// listened first.
	SearchGenre(
		ctx context.Context,
		userID uint32,
		genre string,
	) (MusicSearchResult, error)
	Add(ctx context.Context, call MusicAddCall) (MusicAddResult, error)
	// State reads the database and nothing else.
	State(ctx context.Context, call MusicStateCall) (MusicStateResult, error)
}

// The codes a music_info, music_search, music_add or music_state answer carries.
const (
	MusicCodeDenied      = "denied"
	MusicCodeUnavailable = "unavailable"
	MusicCodeInvalid     = "invalid"
	MusicCodeUnknownUser = "unknown_user"
	MusicCodeLocked      = "locked"
	MusicCodeBusy        = "busy"
	MusicCodeFailed      = "failed"
)

// A title's state for the library, computed on every call and global: a
// request made by anyone counts.
const (
	MusicStateNone      = "none"
	MusicStateRequested = "requested"
	MusicStateLibrary   = "library"
)

// The outcomes of a music_add.
const (
	MusicOutcomeAdded     = "added"
	MusicOutcomeRequested = "requested"
)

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

// MusicSearchResult answers music_search. The three lists are always arrays.
// Failed names the searches that failed ("artists", "albums", "tracks").
// Error and Code are set, and the lists empty, when the host answered nothing.
type MusicSearchResult struct {
	Artists []MusicArtistHit `json:"artists"`
	Albums  []MusicAlbumHit  `json:"albums"`
	Tracks  []MusicTrackHit  `json:"tracks"`
	Failed  []string         `json:"failed,omitempty"`
	Error   string           `json:"error,omitempty"`
	Code    string           `json:"code,omitempty"`
}

// MusicAddCall asks for an artist, an album (a release group) or a track (a
// recording) in the name of UserID. The fields a kind does not use are
// ignored.
type MusicAddCall struct {
	UserID     uint32 `json:"user_id"`
	Kind       string `json:"kind"`
	MBID       string `json:"mbid"`
	AlbumMBID  string `json:"album_mbid,omitempty"`
	ArtistMBID string `json:"artist_mbid,omitempty"`
	ArtistName string `json:"artist_name,omitempty"`
	Title      string `json:"title"`
}

// MusicAddResult answers music_add: Outcome, or Error and Code.
type MusicAddResult struct {
	Outcome string `json:"outcome,omitempty"`
	Error   string `json:"error,omitempty"`
	Code    string `json:"code,omitempty"`
}

// MusicStateCall asks what the library makes of an artist, an album (a release
// group) or both, by MusicBrainz id. One of the two is required.
type MusicStateCall struct {
	UserID     uint32 `json:"user_id"`
	ArtistMBID string `json:"artist_mbid,omitempty"`
	AlbumMBID  string `json:"album_mbid,omitempty"`
}

// MusicInfoResult answers music_info: what this server's music calls can do.
type MusicInfoResult struct {
	// GenreSearch tells whether a MusicSearchCall may hold a Genre.
	GenreSearch bool   `json:"genre_search"`
	Error       string `json:"error,omitempty"`
	Code        string `json:"code,omitempty"`
}

// MusicStateResult answers music_state: a state for each id asked about, the
// other left empty, or Error and Code.
type MusicStateResult struct {
	Artist string `json:"artist,omitempty"`
	Album  string `json:"album,omitempty"`
	Error  string `json:"error,omitempty"`
	Code   string `json:"code,omitempty"`
}
