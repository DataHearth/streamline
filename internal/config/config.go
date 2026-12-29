package config

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/rawbytes"
	"github.com/knadh/koanf/v2"

	"github.com/datahearth/streamline/internal/cardigann"
	"github.com/datahearth/streamline/internal/cardigann/convert"
	"github.com/datahearth/streamline/internal/cardigann/definitions"
	"github.com/datahearth/streamline/internal/cardigann/engine"
	"github.com/datahearth/streamline/internal/quality"
)

type Config struct {
	Server ServerConfig `koanf:"server" validate:"required"`
	// Not tagged `dir`: ensureDataDir creates it at boot, and demanding it
	// already exist made Validate — which config.Update asks questions with,
	// about a config it may never store — depend on this host's filesystem.
	DataDir string `koanf:"data_dir" validate:"required"`
	// ReadOnly rejects every config.Update write-back with ErrReadOnly. For
	// declarative/GitOps deploys where config is mounted read-only and changes
	// flow through git, not the UI.
	ReadOnly    bool              `koanf:"read_only"`
	Auth        AuthConfig        `koanf:"auth"         validate:"required"`
	Library     LibraryConfig     `koanf:"library"      validate:"required"`
	Schedule    ScheduleConfig    `koanf:"schedules"    validate:"required"`
	Metadata    MetadataConfig    `koanf:"metadata"`
	Log         LogConfig         `koanf:"log"          validate:"required"`
	OTel        OTelConfig        `koanf:"otel"`
	MediaServer MediaServerConfig `koanf:"media_server"`
	Events      EventsConfig      `koanf:"events"       validate:"required"`
	FFmpeg      FFmpegConfig      `koanf:"ffmpeg"`
	Download    DownloadConfig    `koanf:"download"`
	Transcoding TranscodingConfig `koanf:"transcoding"`
	SMTP        SMTPConfig        `koanf:"smtp"`
	MCP         MCPConfig         `koanf:"mcp"`
	Backup      BackupConfig      `koanf:"backup"`
	Cardigann   CardigannConfig   `koanf:"cardigann"`
	// TorrentListenPort overrides the builtin download client's own
	// listen_port, and is a top-level scalar so the environment can reach it:
	// STREAMLINE_TORRENT_LISTEN_PORT lands here, while nothing in
	// download_clients[] is addressable that way — a single underscore is
	// literal, "__" is the path separator, and neither can name a list
	// element. That matters because the value it carries is authored by a VPN
	// tunnel rather than by git: a per-session forwarded port rotates on every
	// reconnect, so it cannot live in a read-only config file.
	TorrentListenPort uint16 `koanf:"torrent_listen_port" validate:"omitempty,port"`

	DownloadClients             []DownloadClientEntry `koanf:"download_clients"               validate:"unique=Name,dive"`
	Indexers                    []IndexerEntry        `koanf:"indexers"                       validate:"unique=Name,dive"`
	QualityProfiles             []QualityProfileEntry `koanf:"quality_profiles"               validate:"unique=Name,dive"`
	MovieQualityDefaultProfile  string                `koanf:"movie_quality_default_profile"`
	SeriesQualityDefaultProfile string                `koanf:"series_quality_default_profile"`
	CustomFormats               []CustomFormatEntry   `koanf:"custom_formats"                 validate:"unique=Name,dive"`

	MusicQualityProfiles       []MusicQualityProfileEntry `koanf:"music_quality_profiles"        validate:"unique=Name,dive"`
	MusicQualityDefaultProfile string                     `koanf:"music_quality_default_profile"`

	BookQualityProfiles        []BookQualityProfileEntry `koanf:"book_quality_profiles"         validate:"unique=Name,dive"`
	BookQualityDefaultProfiles BookQualityDefaults       `koanf:"book_quality_default_profiles"`

	Extensions []ExtensionEntry `koanf:"extensions" validate:"unique=Name,dive"`
}

// DatabasePath is the SQLite database location, derived from DataDir.
func (c Config) DatabasePath() string {
	return filepath.Join(c.DataDir, "streamline.db")
}

type ServerConfig struct {
	Host string `koanf:"host" validate:"required,ip|hostname"`
	Port uint16 `koanf:"port" validate:"required,port"`
	// TrustedProxies gates every X-Forwarded-* header: they are believed only
	// when the immediate TCP peer falls inside one of these CIDRs. Empty (the
	// default) trusts nothing, so the peer address is always the client — the
	// only safe assumption for a directly exposed port, where the headers are
	// entirely attacker-supplied.
	//
	// List the proxies themselves, as narrowly as possible — ideally a /32 or
	// /128 per proxy. Never a whole client subnet. Naming a range that clients
	// can also occupy (10.0.0.0/8, 192.168.0.0/16, a Kubernetes pod or node
	// CIDR) makes every host in it a proxy as far as this gate is concerned:
	// any of them may then send X-Forwarded-For naming an address inside
	// auth.trusted_networks and be handed the auth.trusted_role identity
	// without authenticating, on top of taking over another client's login
	// rate-limit budget and access-log identity.
	TrustedProxies []string `koanf:"trusted_proxies" validate:"dive,cidr"`
	// CORSOrigins are the browser origins, other than the server's own, whose
	// pages may read API and extension answers. Each is scheme://host[:port]
	// exactly as the browser sends it in Origin.
	CORSOrigins []string `koanf:"cors_origins"`
}

type AuthConfig struct {
	Mode              string   `koanf:"mode"                validate:"required,oneof=full trusted-network disabled"`
	TrustedNetworks   []string `koanf:"trusted_networks"    validate:"dive,cidr"`
	TrustedRole       string   `koanf:"trusted_role"        validate:"required,oneof=admin member request_only"`
	SessionSecret     string   `koanf:"session_secret"      validate:"excluded_with=SessionSecretFile"`
	SessionSecretFile string   `koanf:"session_secret_file" validate:"omitempty,excluded_with=SessionSecret,filepath"`
	SessionTTL        string   `koanf:"session_ttl"         validate:"required"`
	RegistrationMode  string   `koanf:"registration_mode"   validate:"required,oneof=disabled open invite"`
	// DefaultRole is the role a user is created with when they register
	// themselves: an anonymous POST /auth/register in open mode, and an OIDC
	// login provisioning a new account whose claims map to nothing. It is
	// only ever a fallback — an invite carries its own role, and a matched
	// claim outranks it.
	//
	// It is capped on both paths and neither cap is this key's to lift:
	// role.SelfRegistered clamps admin to member locally, and role.Federated
	// clamps it for a provider without allow_admin.
	//
	// auth.oidc_default_role is deliberately not an alias for it: a config
	// still naming that key loses the value and falls back to member.
	DefaultRole string        `koanf:"default_role" validate:"required,oneof=admin member request_only"`
	SeedAdmin   SeedAdminCfg  `koanf:"seed_admin"`
	OIDC        []OIDCConfig  `koanf:"oidc"         validate:"dive"`
	Lockout     LockoutConfig `koanf:"lockout"      validate:"required"`
}

// LockoutConfig governs the per-account login-failure lockout. Threshold is
// the failed-attempt count that locks the account; Window is the sliding
// window over which failures accumulate; Duration is how long the lockout
// holds before auto-expiry.
type LockoutConfig struct {
	Threshold uint8  `koanf:"threshold" validate:"required,min=1,max=255"`
	Window    string `koanf:"window"    validate:"required"`
	Duration  string `koanf:"duration"  validate:"required"`
}

type SeedAdminCfg struct {
	Email        string `koanf:"email"         validate:"omitempty,email"`
	Password     string `koanf:"password"      validate:"excluded_with=PasswordFile"`
	PasswordFile string `koanf:"password_file" validate:"omitempty,excluded_with=Password,filepath"`
}

type OIDCConfig struct {
	// ID identifies the provider (ProviderID). Name is its former spelling,
	// still read when ID is absent; Label is the text of its sign-in button.
	ID           string `koanf:"id"            validate:"required_without=Name"`
	Name         string `koanf:"name"          validate:"required_without=ID"`
	Label        string `koanf:"label"`
	Issuer       string `koanf:"issuer"        validate:"required,url"`
	ClientID     string `koanf:"client_id"     validate:"required"`
	ClientSecret string `koanf:"client_secret" validate:"required_without=ClientSecretFile,excluded_with=ClientSecretFile"`
	// ClientSecretFile, when set, is read into ClientSecret after validation.
	// Mutually exclusive with ClientSecret (set exactly one). Lets a GitOps
	// deploy mount the secret from a k8s Secret instead of inlining it.
	ClientSecretFile string `koanf:"client_secret_file" validate:"omitempty,excluded_with=ClientSecret,filepath"`
	// RoleClaim is the ID-token claim (e.g. "groups", "roles") consulted for
	// claim-based role mapping; RoleMapping maps a claim value to a Streamline
	// role. When both are set and a value matches, the mapped role is
	// authoritative — applied at signup and re-synced on every login of an
	// already-linked identity (the highest-privilege role wins if several
	// values map), subject to the AllowAdmin ceiling. Adopting an existing
	// local account by email is the one login that does not apply it, so
	// establishing a link can never also promote. Leave empty to give OIDC
	// users auth.default_role.
	//
	// RoleClaim may name a nested claim with a dotted path — Keycloak's roles
	// live at realm_access.roles, not at the top level. A claim whose literal
	// name contains a dot still wins over the path interpretation.
	RoleClaim   string            `koanf:"role_claim"`
	RoleMapping map[string]string `koanf:"role_mapping" validate:"omitempty,dive,oneof=admin member request_only"`
	// Scopes are requested on top of openid, email and profile, which every
	// authorization request carries. Dex, Authelia and Okta put a groups claim
	// in the ID token only when the groups scope is asked for, so a RoleClaim
	// of groups needs Scopes: [groups] there. It is per provider because a
	// provider that checks requested scopes (Google; Authelia for a client
	// whose scopes list lacks it) refuses the whole request with invalid_scope
	// on one it does not know. Each entry is an RFC 6749 scope-token, checked
	// by validate; duplicates are dropped when the request is built. File-only,
	// like RoleClaim and RoleMapping.
	Scopes []string `koanf:"scopes"`
	// EmailLinking decides whether a federated identity this provider has
	// never presented before (a new (provider, subject) pair) may be adopted
	// into an account that merely shares its email address. Enabling it makes
	// the provider's email claim proof of account ownership: any IdP where a
	// user can self-assert a verified address — Keycloak with open
	// self-registration, a misconfigured Authentik/Authelia — can then mint a
	// login for any local user, and with several providers configured the
	// weakest one speaks for accounts belonging to the strongest.
	//
	// It governs adoption and nothing else. Roles are AllowAdmin's business:
	// with one key meaning both, tightening the adoption tier could raise the
	// role ceiling (an account of federated origin adopted at non_admin would
	// become promotable the moment the operator set the provider back to
	// disabled), and loosening it could lower it. Two keys make each axis
	// monotone —
	// no move on one can add capability on the other.
	//
	// Empty is OIDCEmailLinkingDisabled, spelled out at load by
	// normalizeOIDCEmailLinking.
	EmailLinking string `koanf:"email_linking" validate:"omitempty,oneof=disabled non_admin all"`
	// AllowAdmin is the provider's admin ceiling: with it false — the default,
	// including for a provider added through the REST API, which does not
	// expose the key — no role this provider confers may be admin. That covers
	// every source, not just the claims: the claim-mapped role, the
	// auth.default_role a provisioning login falls back to, and the role
	// carried by an invite consumed through SSO.
	//
	// It reads no claim of the request being served, deliberately. A ceiling
	// that moved with the claims would be beaten by presenting the harmless set
	// first and the admin group one request later, once the link exists.
	AllowAdmin bool `koanf:"allow_admin"`
	// AutoProvision lets a first login through this provider create the
	// account without an invite while auth.registration_mode is invite, landing
	// on auth.default_role — the IdP is then the gate, so it is only as closed
	// as the IdP's own sign-up. An invite bound to the email is still consumed
	// and its role applied. registration_mode: disabled still refuses. Off by
	// default and not exposed through the REST API, like AllowAdmin.
	AutoProvision bool `koanf:"auto_provision"`
}

// Accepted OIDCConfig.EmailLinking values. Disabled is the zero value, so a
// provider that never names the key — including one added through the REST
// API, which does not expose it — cannot adopt existing accounts by email.
//
// "Adopt" is a federated identity the provider has never presented before
// signing in as an existing account because the email addresses match:
//
//   - disabled — adopts nothing.
//   - non_admin — may adopt non-admin accounts. This is the migration setting:
//     turn it on, have everyone sign in once so their identities bind, then
//     turn it back off.
//   - all — adopts any account, admin included. The only way to migrate an
//     admin, at the cost of exposing the account that can rewrite the whole
//     config — prefer moving the admin over during a maintenance window.
//
// The tier gates the adoption, not what it leaves behind. An adopted identity
// stays linked, and the login that matches it consults no tier at all — so a
// provider back at disabled still signs in as every account it adopted while it
// was open, local-password accounts it never created included. Undoing that
// means deleting the user; there is no unlink.
//
// None of them says anything about roles; that is OIDCConfig.AllowAdmin.
const (
	OIDCEmailLinkingDisabled = "disabled"
	OIDCEmailLinkingNonAdmin = "non_admin"
	OIDCEmailLinkingAll      = "all"
)

type LibraryConfig struct {
	MoviePath       string `koanf:"movie_path"       validate:"required"`
	MovieNaming     string `koanf:"movie_naming"     validate:"required"`
	SeriesPath      string `koanf:"series_path"      validate:"required"`
	SeriesNaming    string `koanf:"series_naming"    validate:"required"`
	MusicPath       string `koanf:"music_path"       validate:"required"`
	MusicNaming     string `koanf:"music_naming"     validate:"required"`
	EbookPath       string `koanf:"ebook_path"       validate:"required"`
	EbookNaming     string `koanf:"ebook_naming"     validate:"required"`
	AudiobookPath   string `koanf:"audiobook_path"   validate:"required"`
	AudiobookNaming string `koanf:"audiobook_naming" validate:"required"`
	// BookSeriesNaming names the ebook volumes of a book series. It is not
	// SeriesNaming, which is the TV template.
	BookSeriesNaming string `koanf:"book_series_naming" validate:"required"`
	// BookLanguage (ISO 639-1) is the preferred language a book starts with.
	BookLanguage string `koanf:"book_language" validate:"required,len=2"`
	// MonitorSpecials opts season 0 into monitoring when a series is added or
	// a refresh discovers the season. Off by default: specials are usually
	// recaps and OVAs nobody wants grabbed automatically. Only applies at seed
	// time — flipping it never touches seasons already in the library.
	MonitorSpecials bool `koanf:"monitor_specials"`
	// MusicMonitoredTypes are the release types an artist's all and future
	// policies monitor; the others are added unmonitored. Album and EP by
	// default: singles mostly repeat an album's tracks, and live releases and
	// compilations are rarely what a discography is followed for. Applies when
	// a policy is applied — add, refresh, a monitor change — never on its own.
	MusicMonitoredTypes []string `koanf:"music_monitored_types" validate:"dive,oneof=album ep single compilation live other"`
	// DownloadPath is the host-side directory where streamline reads
	// completed torrents from. qBittorrent (or any other client) decides
	// its own save location; this only tells the importer where to look,
	// per-torrent content lives at <DownloadPath>/<torrent.Name>. The
	// directory is not validated at boot — it may be a bind-mount that
	// comes up after streamline; the importer surfaces a clear stat error
	// if the path is wrong.
	DownloadPath       string `koanf:"download_path"        validate:"required"`
	ImportMode         string `koanf:"import_mode"          validate:"required,oneof=hardlink copy move"`
	NoMatchCooldown    string `koanf:"no_match_cooldown"    validate:"required"`
	MaxGrabFailures    uint8  `koanf:"max_grab_failures"    validate:"required,min=1"`
	KeepTorrentSeeding bool   `koanf:"keep_torrent_seeding"`
	// ConvertWAV lets a music import convert WAV files to FLAC. Off, or
	// without ffmpeg, a WAV release is rejected at search.
	ConvertWAV           bool     `koanf:"convert_wav"`
	ImportMaxAttempts    uint8    `koanf:"import_max_attempts"    validate:"required,min=1"`
	AllowedDownloadRoots []string `koanf:"allowed_download_roots"`
	// DriftGraceTicks is the number of consecutive drift_check ticks a
	// MediaFile may be absent from disk before its row is deleted and the
	// owning movie reverts to "wanted". Bounded to give operators a knob
	// for noisy mounts without unbounded patience.
	DriftGraceTicks uint8 `koanf:"drift_grace_ticks" validate:"required,min=1,max=20"`
	// MissingFileRedownloadAfter is how long a file confirmed missing keeps its
	// row and its title's status: a Go duration, "0" for no wait, or "off" for
	// never. Read through MissingFileWait.
	MissingFileRedownloadAfter string `koanf:"missing_file_redownload_after" validate:"required"`
	// Probe governs import-time verification against ffprobe results, read by
	// the importer's verifier before a transfer.
	Probe ProbeConfig `koanf:"probe"`
	// MusicTags governs the tags Streamline writes into music files.
	MusicTags MusicTagsConfig `koanf:"music_tags"`
	// MusicEditions orders the editions an album follows when nobody picked
	// one.
	MusicEditions MusicEditionsConfig `koanf:"music_editions"`
}

// MusicEditionFormats are the format families an edition preference names,
// as MusicBrainz's medium formats fold into them.
var MusicEditionFormats = []string{"digital", "cd", "vinyl", "cassette"}

// MusicEditionLyrics are the values of library.music_editions.lyrics.
const (
	// MusicEditionLyricsUncensored ranks a release MusicBrainz marks clean,
	// edited or censored after every other one.
	MusicEditionLyricsUncensored = "uncensored"
	// MusicEditionLyricsCensored ranks such a release before every other one.
	MusicEditionLyricsCensored = "censored"
	// MusicEditionLyricsAny ranks both alike.
	MusicEditionLyricsAny = "any"
)

// MusicEditionLyricsValues are the values library.music_editions.lyrics takes.
var MusicEditionLyricsValues = []string{
	MusicEditionLyricsUncensored,
	MusicEditionLyricsCensored,
	MusicEditionLyricsAny,
}

// MusicEditionsConfig orders the releases of a release group the album
// follows when nobody picked one: an uncensored release before a censored
// one (Lyrics), then the earliest official release among those of the first
// format listed, then of the first country listed. Empty lists leave the
// pick to the release dates alone. Runtime-editable; an album holding files
// keeps the edition it follows.
type MusicEditionsConfig struct {
	// Lyrics says which of a censored and an uncensored release wins, read
	// from the release's MusicBrainz disambiguation; empty reads as
	// uncensored. It ranks before the formats.
	Lyrics string `koanf:"lyrics" validate:"omitempty,oneof=uncensored censored any"`
	// Formats are format families, preferred first: a release counts as one
	// when every audio medium it carries is of it.
	Formats []string `koanf:"formats" validate:"dive,oneof=digital cd vinyl cassette"`
	// Countries are MusicBrainz release countries, preferred first: ISO
	// 3166-1 codes, plus XW for worldwide and XE for Europe.
	Countries []string `koanf:"countries" validate:"dive,len=2,uppercase"`
}

// missingFileWaitOff is the missing_file_redownload_after value for never.
const missingFileWaitOff = "off"

// normalizeOff reads a boolean missing_file_redownload_after or stall_timeout
// as off. A YAML 1.1 parser, Helm's among them, reads an unquoted off as false,
// and the decoder would turn that into "0": for the missing files no wait at
// all, deleting the rows the operator asked to keep. It must run before every
// Unmarshal of file values.
func normalizeOff(k *koanf.Koanf) error {
	for key, off := range map[string]string{
		"library.missing_file_redownload_after": missingFileWaitOff,
		"download.stall_timeout":                stallOff,
	} {
		if _, isBool := k.Get(key).(bool); isBool {
			if err := k.Set(key, off); err != nil {
				return err
			}
		}
	}
	return nil
}

// MissingFileWait reads missing_file_redownload_after. A value it cannot read
// counts as never, since this setting decides whether rows get deleted and a
// hand-edited typo must not delete any.
func (c LibraryConfig) MissingFileWait() (time.Duration, bool) {
	if c.MissingFileRedownloadAfter == missingFileWaitOff {
		return 0, true
	}
	wait, err := time.ParseDuration(c.MissingFileRedownloadAfter)
	if err != nil || wait < 0 {
		return 0, true
	}
	return wait, false
}

// Music tag modes and seeding policies.
const (
	MusicTagsOff     = "off"
	MusicTagsImport  = "import"
	MusicTagsManaged = "managed"

	MusicTagsSeedingDefer = "defer"
	MusicTagsSeedingCopy  = "copy"
)

// MusicTagsConfig governs the tags Streamline writes into music files, all of
// it runtime-editable. The music-tag-sync job is the writer; the importer
// tags a file it copied itself inline.
type MusicTagsConfig struct {
	// Mode is off (never write), import (write each file once, when it is
	// imported or adopted with tagging on) or managed (also rewrite whenever
	// the library's data for it changes, and undo edits made elsewhere to
	// the keys Streamline owns).
	Mode string `koanf:"mode" validate:"required,oneof=off import managed"`
	// Seeding decides a hardlinked import: defer keeps the hardlink, one copy
	// on disk, and tags the file once its torrent is gone; copy imports a
	// copy and tags it at once, two copies while the torrent seeds. A file a
	// torrent itself still serves is never written either way.
	Seeding string `koanf:"seeding" validate:"required,oneof=defer copy"`
	// EmbedArt writes the album cover into each file as its front cover,
	// resized to ArtMaxPx on its longest edge.
	EmbedArt bool   `koanf:"embed_art"`
	ArtMaxPx uint16 `koanf:"art_max_px" validate:"required,min=256,max=3000"`
	// SidecarArt writes cover.jpg into each album folder and folder.jpg into
	// each artist folder, never replacing one Streamline did not write.
	SidecarArt bool `koanf:"sidecar_art"`
	// Strip names keys deleted from every file written; Preserve names keys
	// never written or deleted, which wins over both Strip and the keys
	// Streamline manages. An entry ending in * matches as a prefix.
	Strip    []string `koanf:"strip"    validate:"dive,required,max=64"`
	Preserve []string `koanf:"preserve" validate:"dive,required,max=64"`
}

// ProbeConfig governs import-time verification against ffprobe results.
type ProbeConfig struct {
	// AlwaysAsk holds every import for a decision, even when every check
	// passes.
	AlwaysAsk bool `koanf:"always_ask"`
	// MinDurationRatio holds an import whose probed duration is less than
	// this share of the known runtime. A ratio in (0, 1] — a value typed as
	// a percentage (90) is rejected rather than silently stored.
	MinDurationRatio float64 `koanf:"min_duration_ratio" validate:"gt=0,lte=1"`
}

// ScheduleConfig carries one interval per registered job. Media-scoped jobs
// are keyed movie_*/tv_*/music_*/book_* to match their scheduler names; the
// rest are shared across every library and stay unprefixed.
type ScheduleConfig struct {
	MovieRSSSync         string `koanf:"movie_rss_sync"         validate:"required"`
	TVRSSSync            string `koanf:"tv_rss_sync"            validate:"required"`
	MovieMissingSearch   string `koanf:"movie_missing_search"   validate:"required"`
	TVMissingSearch      string `koanf:"tv_missing_search"      validate:"required"`
	MovieMetadataRefresh string `koanf:"movie_metadata_refresh" validate:"required"`
	TVMetadataRefresh    string `koanf:"tv_metadata_refresh"    validate:"required"`
	MusicMissingSearch   string `koanf:"music_missing_search"   validate:"required"`
	MusicMetadataRefresh string `koanf:"music_metadata_refresh" validate:"required"`
	BookMissingSearch    string `koanf:"book_missing_search"    validate:"required"`
	BookMetadataRefresh  string `koanf:"book_metadata_refresh"  validate:"required"`
	MovieOrphanScan      string `koanf:"movie_orphan_scan"      validate:"required"`
	TVOrphanScan         string `koanf:"tv_orphan_scan"         validate:"required"`
	DownloadMonitor      string `koanf:"download_monitor"       validate:"required"`
	ImportScan           string `koanf:"import_scan"            validate:"required"`
	Cleanup              string `koanf:"cleanup"                validate:"required"`
	DriftCheck           string `koanf:"drift_check"            validate:"required"`
	MediaProbe           string `koanf:"media_probe"            validate:"required"`
	FileSelection        string `koanf:"file_selection"         validate:"required"`
	MusicTagSync         string `koanf:"music_tag_sync"         validate:"required"`
	DatabaseBackup       string `koanf:"database_backup"        validate:"required"`
	// CardigannUpdate fetches upstream's built-in indexer definitions.
	CardigannUpdate string `koanf:"cardigann_update" validate:"required"`
}

// Field returns the interval a scheduled job is configured by, nil for a job
// no field carries (the system jobs, whose interval is fixed). A job's key is
// its name with underscores: "movie-rss-sync" is schedules.movie_rss_sync. Read
// off the struct so a job added to it is editable without a second list.
func (s *ScheduleConfig) Field(job string) *string {
	key := strings.ReplaceAll(job, "-", "_")
	v := reflect.ValueOf(s).Elem()
	for i := range v.NumField() {
		if v.Type().Field(i).Tag.Get("koanf") == key {
			return v.Field(i).Addr().Interface().(*string)
		}
	}
	return nil
}

// CardigannConfig is what every built-in indexer shares.
type CardigannConfig struct {
	// SolverURL is a FlareSolverr-compatible service (FlareSolverr, trawl,
	// Byparr) a built-in indexer asks to get past a browser challenge. Empty
	// fails a challenged request instead.
	SolverURL string `koanf:"solver_url" validate:"omitempty,http_url"`
	// SolverTimeout bounds one solve.
	SolverTimeout string `koanf:"solver_timeout" validate:"required"`
}

type MetadataConfig struct {
	TMDBAPIKey          string `koanf:"tmdb_api_key"           validate:"excluded_with=TMDBAPIKeyFile"`
	TMDBAPIKeyFile      string `koanf:"tmdb_api_key_file"      validate:"omitempty,excluded_with=TMDBAPIKey,filepath"`
	TVDBAPIKey          string `koanf:"tvdb_api_key"           validate:"excluded_with=TVDBAPIKeyFile"`
	TVDBAPIKeyFile      string `koanf:"tvdb_api_key_file"      validate:"omitempty,excluded_with=TVDBAPIKey,filepath"`
	HardcoverAPIKey     string `koanf:"hardcover_api_key"      validate:"excluded_with=HardcoverAPIKeyFile"`
	HardcoverAPIKeyFile string `koanf:"hardcover_api_key_file" validate:"omitempty,excluded_with=HardcoverAPIKey,filepath"`
	Language            string `koanf:"language"               validate:"omitempty,bcp47_language_tag"`
	TMDBRegion          string `koanf:"tmdb_region"            validate:"omitempty,len=2,uppercase"`
	// MusicBrainzURL is the server root, without /ws/2: a self-hosted mirror
	// is reached at its own address instead of musicbrainz.org.
	MusicBrainzURL string `koanf:"musicbrainz_url" validate:"required,http_url"`
	// MusicBrainzInterval is the least time between two MusicBrainz calls:
	// musicbrainz.org allows one a second, a mirror none ("0s").
	MusicBrainzInterval string `koanf:"musicbrainz_interval" validate:"required"`
}

// MusicBrainzIntervalDuration parses MusicBrainzInterval, falling back to the
// one second musicbrainz.org allows on an unparseable or negative value, so a
// typo never lifts the limit against the public server.
func (m MetadataConfig) MusicBrainzIntervalDuration() time.Duration {
	if d, err := time.ParseDuration(m.MusicBrainzInterval); err == nil && d >= 0 {
		return d
	}
	return time.Second
}

// EventsConfig governs the MediaEvent retention window. Old rows are deleted
// by the cleanup job after Retention.
type EventsConfig struct {
	Retention string `koanf:"retention" validate:"required"`
}

// BackupConfig governs the database snapshots under <data_dir>/backups. File-only
// and read where it is used: PreMigration at boot, before the migrations run,
// and the retention counts by each pass that writes a backup of that kind.
type BackupConfig struct {
	// PreMigration snapshots the database before applying pending migrations,
	// and refuses to migrate when the snapshot fails. Off only for a database
	// too large to copy on every upgrade, with a backup taken some other way.
	PreMigration bool            `koanf:"pre_migration"`
	Retention    BackupRetention `koanf:"retention"`
}

// BackupRetention is how many backups of each kind are kept, newest first; 0
// keeps every one. A database replaced by a restore is never pruned.
type BackupRetention struct {
	Scheduled    uint16 `koanf:"scheduled"`
	PreMigration uint16 `koanf:"pre_migration"`
	Manual       uint16 `koanf:"manual"`
}

// FFmpegConfig owns the ffmpeg-suite dependency: ffprobe for probing and
// ffmpeg for transcoding, each resolved and optional on its own.
// Enabled=false makes both inert. Path is a directory holding the binaries; empty resolves via $PATH.
// Enabled is runtime-toggleable through config.Update; Path is read at boot.
type FFmpegConfig struct {
	Enabled bool   `koanf:"enabled"`
	Path    string `koanf:"path"`
}

// DownloadConfig gates selective file download (spec §7; off is bit-for-bit
// the whole-torrent grab) and the free-space check on grab. Runtime-editable.
type DownloadConfig struct {
	SelectiveFiles bool   `koanf:"selective_files"`
	SelectionGrace string `koanf:"selection_grace" validate:"required"`
	// SpaceCheck refuses a grab that would leave less than SpaceReserveGB free
	// on the download client's disk once every active download has finished.
	SpaceCheck bool `koanf:"space_check"`
	// SpaceReserveGB is in gigabytes of 10^9 bytes, kept free by both the
	// grab check and uploads.
	SpaceReserveGB uint8 `koanf:"space_reserve_gb"`
	// StallTimeout is how long a download an automatic search picked can go
	// without receiving anything before its release is blocked and the next
	// best one takes its place: a Go duration of at least MinStallTimeout, or
	// "off". Off in a file that does not name it, so an upgrade never starts
	// replacing downloads by itself; a file written for a new install says
	// newInstallStallTimeout.
	StallTimeout string `koanf:"stall_timeout" validate:"required"`
	// PathMappings translate a save path a download client reports into one
	// streamline can open. Empty means both processes see the same paths,
	// which is the single-host case.
	PathMappings []PathMapping `koanf:"path_mappings" validate:"dive"`
}

// stallOff is the stall_timeout value for never.
const stallOff = "off"

// MinStallTimeout is the shortest stall_timeout. A swarm with few seeders goes
// quiet for minutes at a time.
const MinStallTimeout = time.Hour

// StallWait reads stall_timeout. A value it cannot read counts as off, since
// this setting removes downloads.
func (c DownloadConfig) StallWait() (wait time.Duration, off bool) {
	wait, err := time.ParseDuration(c.StallTimeout)
	if err != nil || wait < MinStallTimeout {
		return 0, true
	}
	return wait, false
}

// checkStallTimeout refuses what StallWait would read as off without the
// operator having said so.
func checkStallTimeout(v string) error {
	if v == stallOff {
		return nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fmt.Errorf("download.stall_timeout: %w", err)
	}
	if d < MinStallTimeout {
		return fmt.Errorf(
			"download.stall_timeout: %s is too short, the minimum is %s",
			v, MinStallTimeout,
		)
	}
	return nil
}

// PathMapping rewrites one prefix of a download client's view of the
// filesystem into streamline's. The two commonly disagree: a qBittorrent
// container mounting a volume at /data reports /data/streamline/downloads for
// what streamline, mounting that same volume at /srv, opens as
// /srv/streamline/downloads. Until it is translated, a path the client reports
// is not one this process can stat.
type PathMapping struct {
	// From is the prefix as the client reports it, To the local equivalent.
	From string `koanf:"from" validate:"required"`
	To   string `koanf:"to"   validate:"required"`
}

// SelectionGraceDuration parses SelectionGrace, falling back to 10 minutes
// on an unparseable value — the same default as the field itself, so a
// corrupted config never hangs a pending selection forever (spec §4.5).
func (c DownloadConfig) SelectionGraceDuration() time.Duration {
	if d, err := time.ParseDuration(c.SelectionGrace); err == nil {
		return d
	}
	return 10 * time.Minute
}

// SMTPConfig is the outgoing mail relay for sending books to a device. File-only:
// it holds a secret, and secrets never go through /config/*.
type SMTPConfig struct {
	Host         string `koanf:"host"`
	Port         uint16 `koanf:"port"          validate:"omitempty,min=1"`
	TLS          string `koanf:"tls"           validate:"omitempty,oneof=starttls implicit none"`
	Username     string `koanf:"username"`
	Password     string `koanf:"password"      validate:"excluded_with=PasswordFile"`
	PasswordFile string `koanf:"password_file" validate:"omitempty,excluded_with=Password,filepath"`
	// From is checked in checkInvariants, not with the `email` tag: that tag
	// demands a dotted domain and refuses streamline@localhost, the natural
	// sender for a loopback relay.
	From string `koanf:"from" validate:"required_with=Host"`
	// MaxMessageSizeMB bounds the raw attachment bytes of one email, before
	// base64.
	MaxMessageSizeMB uint16 `koanf:"max_message_size_mb" validate:"min=1"`
}

func (c SMTPConfig) Enabled() bool { return c.Host != "" }

func (c SMTPConfig) MaxMessageBytes() int64 {
	return int64(c.MaxMessageSizeMB) << 20
}

// MCPConfig is the endpoint AI assistants connect to. File-only: whether an
// assistant may reach the server, and change anything on it, is the operator's
// decision and never the API's.
type MCPConfig struct {
	Enabled bool `koanf:"enabled"`
	// Writes lets assistants make changes at all. Off, every caller of /mcp is
	// held to reads, admins included.
	Writes bool `koanf:"writes"`
}

// TranscodingConfig is the global switch and budget for the post-import
// transcode worker. The binaries come from FFmpegConfig — one ffmpeg surface.
// All keys are runtime-editable through config.Update.
type TranscodingConfig struct {
	Enabled       bool   `koanf:"enabled"`
	MaxConcurrent uint8  `koanf:"max_concurrent" validate:"min=1,max=8"`
	MaxFailures   uint8  `koanf:"max_failures"   validate:"min=1,max=10"`
	HWAccel       string `koanf:"hw_accel"       validate:"required,oneof=auto none vaapi"`
	HWDevice      string `koanf:"hw_device"      validate:"required"`
	// DeferSeeding holds back a job while the torrent that produced its
	// file is still seeding in its download client, so disk never carries
	// the original and the encode at once during the seed window.
	DeferSeeding bool                  `koanf:"defer_seeding"`
	Verify       TranscodeVerifyConfig `koanf:"verify"`
}

// TranscodeVerifyConfig gates the swap: an encode failing any of these is
// rejected and the library file is left alone. Zero disables a bound.
type TranscodeVerifyConfig struct {
	MaxSizePercent uint8 `koanf:"max_size_percent" validate:"max=200"`
	MinSizePercent uint8 `koanf:"min_size_percent" validate:"max=100"`
	HealthCheck    bool  `koanf:"health_check"`
	MinVMAF        uint8 `koanf:"min_vmaf"         validate:"max=100"`
}

type LogConfig struct {
	App  AppLog  `koanf:"app"  validate:"required"`
	HTTP HTTPLog `koanf:"http" validate:"required"`
}

type AppLog struct {
	Enabled bool      `koanf:"enabled"`
	Level   string    `koanf:"level"   validate:"required,oneof=debug info warn error"`
	Format  string    `koanf:"format"  validate:"required,oneof=text json"`
	Output  string    `koanf:"output"  validate:"required"`
	Rotate  LogRotate `koanf:"rotate"  validate:"required"`
}

type HTTPLog struct {
	Enabled bool      `koanf:"enabled"`
	Output  string    `koanf:"output"  validate:"required"`
	Format  string    `koanf:"format"  validate:"required,oneof=json combined"`
	Rotate  LogRotate `koanf:"rotate"  validate:"required"`
}

type LogRotate struct {
	MaxSizeMB  int  `koanf:"max_size_mb"  validate:"min=0"`
	MaxBackups int  `koanf:"max_backups"  validate:"min=0"`
	MaxAgeDays int  `koanf:"max_age_days" validate:"min=0"`
	Compress   bool `koanf:"compress"`
}

type OTelConfig struct {
	Endpoint string `koanf:"endpoint"`
	// Insecure sends OTLP over plaintext HTTP. The SDK defaults to HTTPS, so a
	// collector reached over http:// is silently unreachable without it.
	Insecure bool `koanf:"insecure"`
	// SampleRatio is the head sampling rate for root spans. The DB driver is
	// instrumented, so 1.0 exports every SQL statement. Ignored when
	// OTEL_TRACES_SAMPLER is set — the SDK's own knob wins there.
	SampleRatio float64 `koanf:"sample_ratio" validate:"min=0,max=1"`
	// Environment fills deployment.environment on the resource. Two installs
	// exporting to one collector are otherwise indistinguishable.
	Environment string `koanf:"environment"`
}

// MediaServerConfig holds media-server integration identifiers. PlexClientID
// is generated and persisted the first time a Plex server is configured (see
// EnsurePlexClientID); required by the Plex PIN OAuth flow as the
// X-Plex-Client-Identifier header value.
type MediaServerConfig struct {
	PlexClientID string             `koanf:"plex_client_id"`
	Servers      []MediaServerEntry `koanf:"servers"        validate:"unique=Name,dive"`
}

// bindInterfacePattern constrains a builtin download client's bind_interface to
// an interface-name or literal-IP shape. Existence is checked at engine boot,
// not config load.
var bindInterfacePattern = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

// validOIDCScope reports whether s is an RFC 6749 §3.3 scope-token:
// 1*( %x21 / %x23-5B / %x5D-7E ). The scope parameter is these tokens joined
// by spaces, so a space inside one would split it into two scopes.
func validOIDCScope(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// normalizeOIDCEmailLinking spells out the zero value as the tier it already
// means. The write-back marshals the whole struct, zero fields included, so a
// provider that never named the key would otherwise be rewritten as
// `email_linking: ""` — which the Go loader accepts (omitempty) but
// api/config.schema.json rejects, leaving streamline emitting a config its own
// published schema fails. Writing the word also makes the file say which tier
// is in force instead of leaving it to the reader.
//
// Validate is where this hangs because it is the one funnel both entry points
// share: finalize calls it on load, and Update calls it on the clone before
// writeYAMLAtomic, which is what catches a provider added through the REST API
// (that path never revisits finalize).
func (c *Config) normalizeOIDCEmailLinking() {
	for i := range c.Auth.OIDC {
		if c.Auth.OIDC[i].EmailLinking == "" {
			c.Auth.OIDC[i].EmailLinking = OIDCEmailLinkingDisabled
		}
	}
}

// normalizeTranscodePolicies fills a profile's transcode.to.audio_passthrough
// with DefaultAudioPassthrough when the profile carries a policy but names
// none — TrueHD/E-AC-3/DTS(-HD) cannot be re-encoded losslessly, so a policy
// that never named an audio_passthrough list still needs one to keep those
// tracks intact. Hangs off the same funnel as normalizeOIDCEmailLinking:
// Validate runs on load and inside config.Update, so a policy added through
// the REST API gets the default too.
func (c *Config) normalizeTranscodePolicies() {
	for i := range c.QualityProfiles {
		p := c.QualityProfiles[i].Transcode
		if p != nil && len(p.To.AudioPassthrough) == 0 {
			p.To.AudioPassthrough = append([]string(nil), DefaultAudioPassthrough...)
		}
	}
}

// normalizeExtensionHosts lower-cases every extensions[].hosts entry. A host
// name is case-insensitive, the http service matches the URL's lower-cased
// host:port exactly, and validateExtension refuses an upper-case entry on
// every API write to the extension.
func (c *Config) normalizeExtensionHosts() {
	for i := range c.Extensions {
		for j, h := range c.Extensions[i].Hosts {
			c.Extensions[i].Hosts[j] = strings.ToLower(h)
		}
	}
}

// Validate reports whether these values are a config the process can run on.
// Beyond normalising the OIDC linking tier, the transcode policies and the
// extension hosts onto c, it only reads c. Creating
// directories is ensureDataDir's job, so a caller asking a question rather than
// booting — config.Update, deciding whether the file it is about to write would
// still load — leaves nothing behind on the filesystem when the answer is no.
//
// The answer carries every rule broken, joined: the struct tags and the
// invariants both, however many of each. Returning at the tags would read as
// a config with one flaw in it, and config.Update compares two of these
// answers to tell a flaw it is introducing from one it inherited — an install
// whose tags already fail would have every invariant it breaks hidden behind
// them, and the write would save.
//
// "However many" is across fields, not within one: validator stops at a
// field's first failing tag, so anything behind it — a dive into the
// elements, most of all — never evaluates. Two quality profiles sharing a
// name, one of them carrying a bad preferred_resolution, report the list's
// unique and the invariant and never the element's oneof; that oneof surfaces
// on the next answer, once the name clash is gone. The same shape reaches
// Update, which can only compare the reasons it was told about.
func (c *Config) Validate() error {
	c.normalizeOIDCEmailLinking()
	c.normalizeTranscodePolicies()
	c.normalizeExtensionHosts()
	return errors.Join(validator.New().Struct(c), c.checkInvariants())
}

// MinScheduleInterval is the shortest interval a scheduled job may be given,
// in the file or through the API.
const MinScheduleInterval = 10 * time.Second

// checkDurations refuses a duration that parses but is too short to mean
// anything. Each of these was accepted and then acted on: an events.retention
// of zero puts the purge cutoff at now and wipes the activity history, a zero
// or negative auth.session_ttl issues cookies and tokens that are already
// expired, and a zero or negative schedule panics its ticker, at every boot.
// One that does not parse is left to the code that reads it.
func (c *Config) checkDurations() []error {
	var errs []error
	atLeast := func(key, v string, floor time.Duration) {
		if d, err := time.ParseDuration(v); err == nil && d < floor {
			errs = append(errs, fmt.Errorf(
				"%s: %s is too short, the minimum is %s", key, v, floor))
		}
	}
	atLeast("events.retention", c.Events.Retention, time.Second)
	atLeast("auth.session_ttl", c.Auth.SessionTTL, time.Second)
	atLeast("auth.lockout.window", c.Auth.Lockout.Window, time.Second)
	atLeast("auth.lockout.duration", c.Auth.Lockout.Duration, time.Second)
	schedules := reflect.ValueOf(c.Schedule)
	for i := range schedules.NumField() {
		atLeast(
			"schedules."+schedules.Type().Field(i).Tag.Get("koanf"),
			schedules.Field(i).String(), MinScheduleInterval,
		)
	}
	return errs
}

// ParseBitrate reads a bitrate as ffmpeg's own CLI flags do: digits
// optionally suffixed with k/K (kilobits) or m/M (megabits, SI, not binary),
// or a bare bits-per-second count. Used to validate
// QualityProfileEntry.Transcode.If.MaxVideoBitrate before it reaches the
// rule evaluator.
func ParseBitrate(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("bitrate %q: empty", s)
	}
	multiplier := int64(1)
	numPart := s
	switch s[len(s)-1] {
	case 'k', 'K':
		multiplier = 1_000
		numPart = s[:len(s)-1]
	case 'm', 'M':
		multiplier = 1_000_000
		numPart = s[:len(s)-1]
	}
	n, err := strconv.ParseInt(numPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bitrate %q: %w", s, err)
	}
	if n <= 0 {
		return 0, fmt.Errorf("bitrate %q: must be positive", s)
	}
	return n * multiplier, nil
}

// ensureDataDir creates data_dir. Nothing else makes it: the poster cache
// mkdirs <data_dir>/posters, long after this. So any data_dir below its
// volume's mount point — `/data/streamline` on a fresh, empty PVC — would
// otherwise fail validation with a message naming a tag rather than the
// missing directory.
//
// A boot step, not a validation step: the database this process serves from is
// opened out of this directory once, at startup. A config.Update that changes
// data_dir writes the key and leaves the directory to the restart that will
// actually use it.
func ensureDataDir(c *Config) error {
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return fmt.Errorf("data_dir %q: %w", c.DataDir, err)
	}
	return nil
}

// checkInvariants holds the rules the struct tags cannot express: relations
// between fields, and formats the tags accept but the code cannot use.
//
// It reports all of them, joined, rather than stopping at the first. Update
// tells the reasons it is introducing from the ones it inherited by comparing
// two of these answers reason by reason, and an answer that stops early makes
// every rule behind the stopping one read the same on both sides — present
// nowhere, so introduced nowhere, so saved.
func (c *Config) checkInvariants() error {
	var errs []error
	// The proxy-trust gate compares peers with netip, which never matches a
	// v4-mapped prefix against a plain v4 peer. The `cidr` tag accepts that
	// form, so reject it here: it would otherwise look configured while
	// silently trusting nobody.
	for _, cidr := range c.Server.TrustedProxies {
		p, err := netip.ParsePrefix(cidr)
		if err != nil {
			errs = append(
				errs, fmt.Errorf("server.trusted_proxies %q: %w", cidr, err),
			)
			continue
		}
		if p.Addr().Is4In6() {
			errs = append(errs, fmt.Errorf(
				"server.trusted_proxies %q: write IPv4 ranges in plain IPv4 form",
				cidr,
			))
		}
	}
	if err := checkStallTimeout(c.Download.StallTimeout); err != nil {
		errs = append(errs, err)
	}
	for _, o := range c.Server.CORSOrigins {
		u, err := url.Parse(o)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
			u.Host == "" || o != u.Scheme+"://"+strings.ToLower(u.Host) {
			errs = append(errs, fmt.Errorf(
				"server.cors_origins %q: write scheme://host[:port] in lower case, with no path or trailing slash",
				o,
			))
		}
	}
	// The other name-keyed lists get this from a `unique=Name` tag; auth.oidc
	// is spelled out because a duplicate there is a privilege split rather than
	// a config typo, and the operator needs the offending name. The provider a
	// callback authenticates against is oidcManager's map entry — last write
	// wins — while every trust decision reads findOIDCProvider's first match,
	// so two entries sharing a name let a token minted by one issuer be capped
	// by the other's allow_admin.
	seenOIDC := map[string]bool{}
	for _, p := range c.Auth.OIDC {
		if p.ID != "" && p.Name != "" && p.ID != p.Name {
			errs = append(errs, fmt.Errorf(
				"auth.oidc %q: name %q differs from id; name is the former "+
					"spelling of id, keep one of the two",
				p.ID, p.Name,
			))
			continue
		}
		if p.ID != "" && !oidcProviderIDPattern.MatchString(p.ID) {
			errs = append(errs, fmt.Errorf(
				"auth.oidc %q: id may hold only a-z, 0-9, _ and -",
				p.ID,
			))
			continue
		}
		if seenOIDC[p.ProviderID()] {
			errs = append(
				errs,
				fmt.Errorf("auth.oidc: duplicate provider id %q", p.ProviderID()),
			)
			continue
		}
		seenOIDC[p.ProviderID()] = true
		for _, sc := range p.Scopes {
			if !validOIDCScope(sc) {
				errs = append(errs, fmt.Errorf(
					"auth.oidc %q: scope %q is not a valid scope token "+
						"(non-empty, printable ASCII, no space, quote or backslash)",
					p.ProviderID(), sc,
				))
			}
		}
	}
	if len(c.QualityProfiles) > 0 {
		for _, d := range []struct{ key, name string }{
			{"movie_quality_default_profile", c.MovieQualityDefaultProfile},
			{"series_quality_default_profile", c.SeriesQualityDefaultProfile},
		} {
			if !slices.ContainsFunc(
				c.QualityProfiles,
				func(p QualityProfileEntry) bool { return p.Name == d.name },
			) {
				errs = append(errs, fmt.Errorf(
					"%s %q names no profile in quality_profiles",
					d.key, d.name,
				))
			}
		}
	}
	errs = append(errs, c.checkMusicBookProfiles()...)
	errs = append(errs, c.checkIndexers()...)
	errs = append(errs, c.checkExtensions()...)
	errs = append(errs, c.checkDurations()...)
	if d, err := time.ParseDuration(
		c.Cardigann.SolverTimeout,
	); err != nil ||
		d <= 0 {
		errs = append(errs, fmt.Errorf(
			"cardigann.solver_timeout %q: want a positive duration",
			c.Cardigann.SolverTimeout,
		))
	}
	builtin := 0
	for _, dc := range c.DownloadClients {
		if dc.ClientType == "builtin" {
			builtin++
		}
		if dc.BindInterface != "" &&
			!bindInterfacePattern.MatchString(dc.BindInterface) {
			errs = append(errs, fmt.Errorf(
				"download client %q: invalid bind_interface %q",
				dc.Name, dc.BindInterface,
			))
		}
	}
	if builtin > 1 {
		errs = append(errs, fmt.Errorf(
			"at most one builtin download client is allowed, found %d", builtin,
		))
	}
	for _, e := range c.CustomFormats {
		if quality.IsBuiltinName(e.Name) {
			errs = append(errs, fmt.Errorf(
				"custom_formats %q: name collides with a built-in format",
				e.Name,
			))
		}
		if _, err := e.ToFormat(); err != nil {
			errs = append(errs, fmt.Errorf("custom_formats %q: %w", e.Name, err))
		}
	}
	for _, p := range c.QualityProfiles {
		// preferred_resolution is the band's hard ceiling (it becomes
		// quality.Profile.MaxResolution), so a min above it leaves an empty
		// band that rejects every release with a reason naming neither key.
		if quality.CompareResolutions(p.MinResolution, p.PreferredResolution) > 0 {
			errs = append(errs, fmt.Errorf(
				"quality profile %q: min_resolution %q is above "+
					"preferred_resolution %q, the band's ceiling — "+
					"no release can satisfy both",
				p.Name,
				p.MinResolution,
				p.PreferredResolution,
			))
		}
		for _, fs := range p.Formats {
			if quality.IsBuiltinName(fs.Name) {
				continue
			}
			if _, ok := findCustomFormatEntry(c.CustomFormats, fs.Name); ok {
				continue
			}
			errs = append(errs, fmt.Errorf(
				"quality profile %q: formats[].name %q names neither a built-in nor a user format",
				p.Name,
				fs.Name,
			))
		}
		if p.Transcode == nil {
			continue
		}
		var maxRate, minRate int64
		if p.Transcode.If.MaxVideoBitrate != "" {
			n, err := ParseBitrate(p.Transcode.If.MaxVideoBitrate)
			if err != nil {
				errs = append(errs, fmt.Errorf(
					"quality profile %q: transcode.if.max_video_bitrate %w",
					p.Name, err,
				))
			}
			maxRate = n
		}
		if p.Transcode.If.MinVideoBitrate != "" {
			n, err := ParseBitrate(p.Transcode.If.MinVideoBitrate)
			if err != nil {
				errs = append(errs, fmt.Errorf(
					"quality profile %q: transcode.if.min_video_bitrate %w",
					p.Name, err,
				))
			}
			minRate = n
		}
		// The floor exempts a source from the codec rule and the ceiling
		// queues it; a floor at or above the ceiling leaves the codec rule
		// firing only on files the ceiling already queues, so it never
		// decides anything on its own.
		if minRate > 0 && maxRate > 0 && minRate >= maxRate {
			errs = append(errs, fmt.Errorf(
				"quality profile %q: transcode.if.min_video_bitrate %q is at or "+
					"above max_video_bitrate %q — every source the codec rule "+
					"could still queue is one the ceiling queues anyway",
				p.Name,
				p.Transcode.If.MinVideoBitrate,
				p.Transcode.If.MaxVideoBitrate,
			))
		}
		// A destination its own `if` rejects is a loop: the encode lands,
		// the next pass reads the result as non-compliant, and the file is
		// re-encoded forever. Nothing downstream can catch it — every job
		// succeeds — so it has to be refused here.
		if len(p.Transcode.If.VideoCodecs) > 0 &&
			!slices.Contains(p.Transcode.If.VideoCodecs, p.Transcode.To.VideoCodec) {
			errs = append(errs, fmt.Errorf(
				"quality profile %q: transcode.to.video_codec %q is not in "+
					"transcode.if.video_codecs — the output would fail the "+
					"rule that produced it",
				p.Name, p.Transcode.To.VideoCodec,
			))
		}
		if len(p.Transcode.If.Containers) > 0 &&
			!slices.Contains(p.Transcode.If.Containers, p.Transcode.To.Container) {
			errs = append(errs, fmt.Errorf(
				"quality profile %q: transcode.to.container %q is not in "+
					"transcode.if.containers — the output would fail the "+
					"rule that produced it",
				p.Name, p.Transcode.To.Container,
			))
		}
	}
	// A floor at or above the ceiling is an empty band that rejects every encode.
	if v := c.Transcoding.Verify; v.MaxSizePercent != 0 &&
		v.MinSizePercent >= v.MaxSizePercent {
		errs = append(errs, fmt.Errorf(
			"transcoding.verify.min_size_percent %d must be below max_size_percent %d",
			v.MinSizePercent,
			v.MaxSizePercent,
		))
	}
	if c.SMTP.Enabled() && c.SMTP.TLS == "none" && !isLoopbackHost(c.SMTP.Host) {
		errs = append(errs, fmt.Errorf(
			"smtp.tls %q sends credentials in clear: only a loopback smtp.host may use it, not %q",
			c.SMTP.TLS,
			c.SMTP.Host,
		))
	}
	if c.MCP.Enabled && c.Auth.Mode == "disabled" {
		errs = append(errs, errors.New(
			"mcp.enabled needs accounts to act as, and auth.mode disabled has "+
				"none: set auth.mode to full or trusted-network",
		))
	}
	if from := c.SMTP.From; from != "" {
		if a, err := mail.ParseAddress(from); err != nil || a.Address != from {
			errs = append(errs, fmt.Errorf(
				"smtp.from %q must be a bare address like streamline@example.com",
				c.SMTP.From,
			))
		}
	}
	return errors.Join(errs...)
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.IsLoopback()
}

// checkMusicBookProfiles checks each music and book profile's preferred entry
// against its own list, and that every non-empty default names a profile that
// exists. Like the video check, the default one only runs against a non-empty
// list: an empty list is how a stock install starts, and the first profile
// added becomes the default.
func (c *Config) checkMusicBookProfiles() []error {
	var errs []error
	for _, p := range c.MusicQualityProfiles {
		if err := p.check(); err != nil {
			errs = append(errs, err)
		}
	}
	for _, p := range c.BookQualityProfiles {
		if err := p.check(); err != nil {
			errs = append(errs, err)
		}
	}
	if len(c.MusicQualityProfiles) > 0 && c.MusicQualityDefaultProfile != "" &&
		!slices.ContainsFunc(
			c.MusicQualityProfiles,
			func(p MusicQualityProfileEntry) bool {
				return p.Name == c.MusicQualityDefaultProfile
			},
		) {
		errs = append(errs, fmt.Errorf(
			"music_quality_default_profile %q names no profile in music_quality_profiles",
			c.MusicQualityDefaultProfile,
		))
	}
	if len(c.BookQualityProfiles) > 0 {
		for _, k := range BookKinds {
			name := c.BookQualityDefaultProfiles.For(k)
			if name == "" {
				continue
			}
			if !slices.ContainsFunc(
				c.BookQualityProfiles,
				func(p BookQualityProfileEntry) bool { return p.Name == name },
			) {
				errs = append(errs, fmt.Errorf(
					"book_quality_default_profiles.%s %q names no profile in book_quality_profiles",
					k,
					name,
				))
			}
		}
	}
	return errs
}

// findCustomFormatEntry mirrors FindCustomFormat but reads from an explicit
// list rather than the singleton — checkInvariants runs on a *Config before
// it is stored, both at boot (finalize) and inside config.Update (a clone
// being validated before write-back), so Get() would answer with the
// previous config or nil.
func findCustomFormatEntry(
	formats []CustomFormatEntry,
	name string,
) (CustomFormatEntry, bool) {
	for _, e := range formats {
		if e.Name == name {
			return e, true
		}
	}
	return CustomFormatEntry{}, false
}

// defaults returns the canonical default values for all config keys.
// Keys use koanf's dotted notation.
func defaults() map[string]any {
	return map[string]any{
		"server.host":                           "0.0.0.0",
		"server.port":                           8080,
		"server.trusted_proxies":                []string{},
		"server.cors_origins":                   []string{},
		"data_dir":                              "./data",
		"read_only":                             false,
		"torrent_listen_port":                   0,
		"auth.mode":                             "full",
		"auth.trusted_networks":                 []string{},
		"auth.trusted_role":                     "member",
		"auth.session_secret":                   "",
		"auth.session_secret_file":              "",
		"auth.session_ttl":                      "168h",
		"auth.registration_mode":                "disabled",
		"auth.default_role":                     "member",
		"auth.seed_admin.email":                 "",
		"auth.seed_admin.password":              "",
		"auth.seed_admin.password_file":         "",
		"auth.oidc":                             []any{},
		"auth.lockout.threshold":                10,
		"auth.lockout.window":                   "15m",
		"auth.lockout.duration":                 "15m",
		"library.movie_path":                    "/media/movies",
		"library.series_path":                   "/media/series",
		"library.series_naming":                 "{title} ({year})/Season {season}/{title} - S{season:2}E{episode:2} - {episode_title} [{quality}].{ext}",
		"library.music_path":                    "/media/music",
		"library.music_naming":                  "{Artist}/{Album} ({Year})/{Disc}{Track:02} - {Title} [{BitDepth}bit-{SampleRate}kHz].{ext}",
		"library.ebook_path":                    "/media/books",
		"library.ebook_naming":                  "{Author}/{Title} ({Year})",
		"library.audiobook_path":                "/media/audiobooks",
		"library.audiobook_naming":              "{Author}/{Title} ({Year})",
		"library.book_series_naming":            "{Author}/{Series}/{Series} - Vol. {Volume:02}",
		"library.book_language":                 "en",
		"library.download_path":                 "/downloads",
		"library.movie_naming":                  "{title} ({year}) {tmdb-{tmdb_id}}/{title} ({year}) [{quality}].{ext}",
		"library.import_mode":                   "hardlink",
		"library.monitor_specials":              false,
		"library.music_monitored_types":         []string{"album", "ep", "single"},
		"library.keep_torrent_seeding":          true,
		"library.convert_wav":                   true,
		"library.import_max_attempts":           3,
		"library.allowed_download_roots":        []string{},
		"library.no_match_cooldown":             "6h",
		"library.max_grab_failures":             3,
		"schedules.movie_rss_sync":              "15m",
		"schedules.tv_rss_sync":                 "15m",
		"schedules.movie_missing_search":        "12h",
		"schedules.tv_missing_search":           "12h",
		"schedules.movie_metadata_refresh":      "24h",
		"schedules.tv_metadata_refresh":         "24h",
		"schedules.music_missing_search":        "12h",
		"schedules.music_metadata_refresh":      "24h",
		"schedules.book_missing_search":         "12h",
		"schedules.book_metadata_refresh":       "24h",
		"schedules.movie_orphan_scan":           "6h",
		"schedules.tv_orphan_scan":              "6h",
		"schedules.download_monitor":            "30s",
		"schedules.cleanup":                     "24h",
		"schedules.import_scan":                 "60s",
		"schedules.drift_check":                 "15m",
		"schedules.media_probe":                 "15m",
		"schedules.file_selection":              "30s",
		"schedules.music_tag_sync":              "30m",
		"schedules.cardigann_update":            "24h",
		"schedules.database_backup":             "24h",
		"library.drift_grace_ticks":             3,
		"library.missing_file_redownload_after": "168h",
		"library.probe.always_ask":              false,
		"library.probe.min_duration_ratio":      0.5,
		"library.music_tags.mode":               MusicTagsImport,
		"library.music_tags.seeding":            MusicTagsSeedingDefer,
		"library.music_tags.embed_art":          true,
		"library.music_tags.art_max_px":         1000,
		"library.music_tags.sidecar_art":        true,
		"library.music_tags.strip": []string{
			"COMMENT", "ENCODEDBY", "URL", "FILEWEBPAGE",
			"AUDIOSOURCEWEBPAGE", "PAYMENTWEBPAGE", "PUBLISHERWEBPAGE",
		},
		"library.music_tags.preserve": []string{
			"REPLAYGAIN_*", "R128_*", "LYRICS", "UNSYNCEDLYRICS",
			"ACOUSTID_*", "BPM", "INITIALKEY",
		},
		"library.music_editions.formats":   []string{},
		"library.music_editions.countries": []string{},
		"library.music_editions.lyrics":    MusicEditionLyricsUncensored,
		"metadata.tmdb_api_key":            "",
		"metadata.tmdb_api_key_file":       "",
		"metadata.tvdb_api_key":            "",
		"metadata.tvdb_api_key_file":       "",
		"metadata.hardcover_api_key":       "",
		"metadata.hardcover_api_key_file":  "",
		"metadata.language":                "en",
		"metadata.tmdb_region":             "FR",
		"metadata.musicbrainz_url":         "https://musicbrainz.org",
		"metadata.musicbrainz_interval":    "1s",
		"otel.endpoint":                    "",
		"otel.insecure":                    false,
		"otel.sample_ratio":                0.05,
		"otel.environment":                 "",
		"media_server.plex_client_id":      "",
		"media_server.servers":             []any{},
		"download_clients":                 []any{},
		"indexers":                         []any{},
		"extensions":                       []any{},
		"quality_profiles": []map[string]any{
			{
				"name":                 "default",
				"preferred_resolution": "1080p",
				"min_resolution":       "1080p",
				"upgrade_allowed":      true,
			},
		},
		"movie_quality_default_profile":  "default",
		"series_quality_default_profile": "default",
		"custom_formats":                 []any{},
		"music_quality_profiles": []map[string]any{
			{
				"name":            "default",
				"tiers":           []string{"lossless", "high"},
				"preferred":       "lossless",
				"upgrade_allowed": true,
			},
		},
		"music_quality_default_profile": "default",
		"book_quality_profiles": []map[string]any{
			{
				"name":            "default",
				"upgrade_allowed": true,
				"ebook": map[string]any{
					"formats":   []string{"EPUB", "AZW3", "MOBI", "PDF"},
					"preferred": "EPUB",
				},
				"audiobook": map[string]any{
					"formats":     []string{"M4B", "MP3"},
					"preferred":   "M4B",
					"min_bitrate": 0,
				},
			},
		},
		"book_quality_default_profiles.novel": "default",
		"book_quality_default_profiles.bd":    "default",
		"book_quality_default_profiles.comic": "default",
		"book_quality_default_profiles.manga": "default",
		"events.retention":                    "2160h",
		"backup.pre_migration":                true,
		"backup.retention.scheduled":          7,
		"backup.retention.pre_migration":      5,
		"backup.retention.manual":             10,
		"cardigann.solver_url":                "",
		"cardigann.solver_timeout":            "60s",
		"ffmpeg.enabled":                      true,
		"ffmpeg.path":                         "",
		"download.selective_files":            true,
		"download.selection_grace":            "10m",
		"download.space_check":                true,
		"download.space_reserve_gb":           10,
		"download.stall_timeout":              stallOff,
		"download.path_mappings":              []PathMapping{},
		"transcoding.enabled":                 false,
		"transcoding.max_concurrent":          1,
		"transcoding.max_failures":            3,
		"transcoding.hw_accel":                "auto",
		"transcoding.hw_device":               "/dev/dri/renderD128",
		"transcoding.defer_seeding":           false,
		"transcoding.verify.max_size_percent": 100,
		"transcoding.verify.min_size_percent": 5,
		"transcoding.verify.health_check":     false,
		"transcoding.verify.min_vmaf":         0,
		"smtp.host":                           "",
		"smtp.port":                           587,
		"smtp.tls":                            "starttls",
		"smtp.username":                       "",
		"smtp.password":                       "",
		"smtp.password_file":                  "",
		"smtp.from":                           "",
		"smtp.max_message_size_mb":            25,
		"mcp.enabled":                         false,
		"mcp.writes":                          false,
		"log.app.enabled":                     true,
		"log.app.level":                       "info",
		"log.app.format":                      "text",
		"log.app.output":                      "stderr",
		"log.app.rotate.max_size_mb":          100,
		"log.app.rotate.max_backups":          5,
		"log.app.rotate.max_age_days":         30,
		"log.app.rotate.compress":             true,
		"log.http.enabled":                    true,
		"log.http.output":                     "stderr",
		"log.http.format":                     "json",
		"log.http.rotate.max_size_mb":         100,
		"log.http.rotate.max_backups":         5,
		"log.http.rotate.max_age_days":        30,
		"log.http.rotate.compress":            true,
	}
}

// newInstallStallTimeout is the stall_timeout a new config file is written
// with. The built-in default is off, which is what a file from before the
// setting existed means by not naming it.
const newInstallStallTimeout = "6h"

// newInstallKoanf is what a new config file holds: the defaults, and the
// settings a new install starts with on.
func newInstallKoanf() *koanf.Koanf {
	k := newDefaultsKoanf()
	_ = k.Set("download.stall_timeout", newInstallStallTimeout)
	return k
}

// DumpDefaults writes the configuration of a new install as YAML to w.
// Output is a ready-to-use config file; running `config validate` on it
// should succeed as is, since config load creates a missing data_dir.
func DumpDefaults(w io.Writer) error {
	k := newInstallKoanf()
	out, err := k.Marshal(yaml.Parser())
	if err != nil {
		return err
	}
	_, err = w.Write(out)
	return err
}

// LoadReader reads YAML config from r, overlays env vars, validates, and
// stores the resulting Config in the singleton (access via Get).
func LoadReader(r io.Reader) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	k := newDefaultsKoanf()
	fileK := koanf.New(".")
	if len(raw) > 0 {
		if err := fileK.Load(rawbytes.Provider(raw), yaml.Parser()); err != nil {
			return err
		}
		if err := k.Merge(fileK); err != nil {
			return err
		}
	}
	cfg, layer, err := finalize(k, fileK)
	if err != nil {
		return err
	}
	store(cfg, "", k, layer)
	return nil
}

func newDefaultsKoanf() *koanf.Koanf {
	k := koanf.New(".")
	for key, val := range defaults() {
		_ = k.Set(key, val)
	}
	return k
}

// renamedKeys maps each deprecated config key to the keys that replaced it.
//
// The entries are the pre-media-split schedules names: missing_search,
// metadata_refresh and orphan_scan each drove both the movie and the TV job,
// and the first two music and books as well (the movie job carried them under
// the old names), so a value set under the old name has to land on every
// replacement or the operator's cadence silently changes for one library.
//
// quality_default_profile was one default for both media; a v1 file carrying
// it seeds both new keys.
//
// auth.oidc_default_role is deliberately not here: its rename to
// auth.default_role is a clean break, so an old config's value is ignored
// rather than carried over. The map stays general because the next rename
// should not have to rebuild the mechanism.
var renamedKeys = map[string][]string{
	"quality_default_profile": {
		"movie_quality_default_profile",
		"series_quality_default_profile",
	},
	"schedules.rss_sync": {"schedules.movie_rss_sync"},
	"schedules.missing_search": {
		"schedules.movie_missing_search",
		"schedules.tv_missing_search",
		"schedules.music_missing_search",
		"schedules.book_missing_search",
	},
	"schedules.metadata_refresh": {
		"schedules.movie_metadata_refresh",
		"schedules.tv_metadata_refresh",
		"schedules.music_metadata_refresh",
		"schedules.book_metadata_refresh",
	},
	"schedules.orphan_scan": {
		"schedules.movie_orphan_scan",
		"schedules.tv_orphan_scan",
	},
}

// applyRenamedKeys copies a value still set under a deprecated key onto its
// replacements, skipping any replacement the operator already set themselves,
// and returns the replacements it actually wrote keyed by the deprecated key
// they came from. Without it an old config keeps parsing — koanf drops keys the
// struct does not have — while every renamed job silently reverts to its
// default interval.
//
// "Already set themselves" is read as "carries a value that differs from the
// default", which covers both layer shapes this runs against: the merged koanf,
// where the defaults are always present, and the file-only koanf, where a key
// the operator did not write is simply absent.
//
// The cost is that a replacement set explicitly to its own default value is
// indistinguishable from an unset one, so a legacy key present alongside it
// overwrites it.
func applyRenamedKeys(k *koanf.Koanf) (map[string][]string, error) {
	d := defaults()
	applied := map[string][]string{}
	for old, replacements := range renamedKeys {
		if !k.Exists(old) {
			continue
		}
		val := k.String(old)
		for _, key := range replacements {
			if def, _ := d[key].(string); k.Exists(key) && k.String(key) != def {
				continue
			}
			if err := k.Set(key, val); err != nil {
				return nil, err
			}
			applied[old] = append(applied[old], key)
		}
	}
	return applied, nil
}

// loadEnv reads every STREAMLINE_* variable as a config key.
//
// Double-underscore is the path separator; a single underscore is literal
// so keys with underscore segments (data_dir, session_secret, tmdb_api_key)
// stay reachable: STREAMLINE_AUTH__SESSION_SECRET -> auth.session_secret.
func loadEnv() (*koanf.Koanf, error) {
	envProvider := env.Provider(".", env.Opt{
		Prefix: "STREAMLINE_",
		TransformFunc: func(k, v string) (string, any) {
			key := strings.ToLower(strings.TrimPrefix(k, "STREAMLINE_"))
			return strings.ReplaceAll(key, "__", "."), v
		},
	})
	envK := koanf.New(".")
	if err := envK.Load(envProvider, nil); err != nil {
		return nil, err
	}
	return envK, nil
}

func finalize(k, fileK *koanf.Koanf) (*Config, *envLayer, error) {
	envK, err := loadEnv()
	if err != nil {
		return nil, nil, err
	}
	if err := k.Merge(envK); err != nil {
		return nil, nil, err
	}

	// The file layer gets the same expansion, so a file that still names a
	// deprecated key owns the replacement too and keeps its own value when
	// write-back reverts an environment-supplied one.
	if _, err := applyRenamedKeys(fileK); err != nil {
		return nil, nil, err
	}
	applied, err := applyRenamedKeys(k)
	if err != nil {
		return nil, nil, err
	}
	envKeys := envK.Keys()
	for old, written := range applied {
		slog.WarnContext(
			context.Background(),
			"config: key was renamed; still honouring the old one",
			"deprecated.key", old,
			"replacement.keys", strings.Join(written, ", "),
			"value", k.String(old),
		)
		// The alias lands environment data on a key the environment never
		// named. Unless the replacement joins the env key set, write-back reads
		// it as the file's own and copies it to disk.
		if envK.Exists(old) {
			envKeys = append(envKeys, written...)
		}
	}

	if err := normalizeOff(k); err != nil {
		return nil, nil, err
	}
	var cfg Config
	if err := k.Unmarshal("", &cfg); err != nil {
		return nil, nil, err
	}

	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	if err := ensureDataDir(&cfg); err != nil {
		return nil, nil, err
	}
	m, err := loadSecretFiles(&cfg)
	if err != nil {
		return nil, nil, err
	}
	if err := cfg.checkSessionSecret(m); err != nil {
		return nil, nil, err
	}
	secretFiles.Store(&m)

	structK, err := flatten(&cfg)
	if err != nil {
		return nil, nil, err
	}
	envKeys = configKeys(envKeys, structK)

	announceEnvLayer(envKeys)
	warnDefaultedKeys(&cfg, k, fileK, envK)
	warnEnvShadowsFile(fileK, envK)
	warnFileNeedsEnv(fileK)
	warnDatabaseElsewhere(&cfg, fileK, envK)
	return &cfg, &envLayer{file: fileK, keys: envKeys}, nil
}

// configKeys drops the STREAMLINE_* variables that name no config key at all —
// STREAMLINE_PUBLIC_URL, the hidden e2e seams, anything else in the process
// environment that happens to share the prefix — then sorts and dedupes what
// is left.
//
// Write-back already ignores them, since they never reach the struct-shaped
// koanf it strips. This is about what Load claims out loud, and what the
// withheld-keys warning lists: "these settings come from the environment" has
// to be true of every key it names, in the same order on every run. Ranging
// over the environment map gave neither.
func configKeys(keys []string, structK *koanf.Koanf) []string {
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if structK.Exists(key) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// announceEnvLayer names, once per boot, the settings this process took from
// the environment. Write-back never records their values (see envLayer), so
// this line — from the boot where they still hold — is what an operator has to
// compare against when a setting silently changes after a variable is dropped.
// Keys only: several of them are secrets.
func announceEnvLayer(envKeys []string) {
	if len(envKeys) == 0 {
		return
	}
	slog.InfoContext(
		context.Background(),
		"these settings come from the environment and are never written to the config file",
		"config.env.keys",
		strings.Join(envKeys, ", "),
	)
}

// provenanceWatchKeys are the settings whose built-in default silently
// redirects real work instead of failing closed: where the database, the
// library and the downloads live, whether imports are fenced to known roots,
// where telemetry goes, how long a session lasts. Losing
// STREAMLINE_LIBRARY__MOVIE_PATH does not stop the importer — it starts filing
// films into /media/movies instead, and nothing else in the process has a word
// to say about it.
//
// Keys whose default fails closed stay off the list on purpose:
// auth.trusted_networks and server.trusted_proxies revert to trusting nobody,
// which surfaces as an outage rather than as data going quietly to the wrong
// place. So does the rest of the config — a defaulted log format or schedule
// interval is not a loss worth a warning every boot.
//
// Nothing here is a secret, so these warnings may print values.
var provenanceWatchKeys = []string{
	"auth.session_ttl",
	"data_dir",
	"library.allowed_download_roots",
	"library.download_path",
	"library.movie_path",
	"library.series_path",
	"otel.endpoint",
}

// warnDefaultedKeys fires on a boot where a watched key came from neither the
// file nor the environment, so the built-in default decides.
//
// Nothing else catches this. data_dir's default is a relative path, Validate
// creates it, and SQLite opens a fresh empty database inside it without
// complaint — an install whose STREAMLINE_DATA_DIR went away comes up looking
// wiped. That boot is where the loss lands, so that is where it has to be
// audible: the withheld-keys warning at write-back happens long before, on a
// run that is still working.
//
// It stays a warning and the boot continues, so an operator running at
// log.app.level: error sees nothing. That is the accepted cost. Refusing to
// start is not available — running on the defaults is a supported
// configuration, and the shipped config.example.yaml is DumpDefaults output
// naming every one of these keys, so only an under-specified install reaches
// this line at all. Raising it to error would cry wolf on every one of those
// installs. The write path returns errors where it can instead of logging —
// ErrEnvOwned for a change the environment would discard, and
// ErrWriteBackUnloadable for one that would leave the file unloadable — but
// not for a file that already needed the environment before the update, which
// Update states its reasons for saving anyway.
func warnDefaultedKeys(c *Config, merged, fileK, envK *koanf.Koanf) {
	var pairs []string
	defaultedDataDir := false
	for _, key := range provenanceWatchKeys {
		if fileK.Exists(key) || envK.Exists(key) {
			continue
		}
		pairs = append(pairs, fmt.Sprintf("%s=%v", key, merged.Get(key)))
		if key == "data_dir" {
			defaultedDataDir = true
		}
	}
	if len(pairs) == 0 {
		return
	}
	attrs := []any{"config.defaulted", strings.Join(pairs, ", ")}
	if defaultedDataDir {
		attrs = append(attrs, "database.path", c.DatabasePath())
	}
	slog.WarnContext(
		context.Background(),
		"these settings are named in neither the config file nor the environment, so the built-in default decides where this instance reads and writes — if one of them used to come from the environment, it is looking somewhere else now",
		attrs...,
	)
}

// warnEnvShadowsFile fires on a boot where the environment overrides a watched
// key the config file also sets, naming the value the file would fall back to.
//
// Only this boot can see it. With the variable gone the next one reads the
// file's value and is indistinguishable from an install that was always
// configured that way, so warnDefaultedKeys has nothing to catch: dropping
// STREAMLINE_DATA_DIR moves the process onto whatever data_dir the file names —
// a different, probably empty database — in silence.
func warnEnvShadowsFile(fileK, envK *koanf.Koanf) {
	var pairs []string
	for _, key := range provenanceWatchKeys {
		if !fileK.Exists(key) || !envK.Exists(key) {
			continue
		}
		if slices.Equal(
			settingValues(fileK.Get(key)),
			settingValues(envK.Get(key)),
		) {
			continue
		}
		pairs = append(pairs, fmt.Sprintf("%s=%v", key, fileK.Get(key)))
	}
	if len(pairs) == 0 {
		return
	}
	slog.WarnContext(
		context.Background(),
		"the environment is overriding settings the config file also names — drop those variables and this instance moves to the file's values",
		"config.file.shadowed",
		strings.Join(pairs, ", "),
	)
}

// settingValues renders a koanf value as the list of values the setting
// resolves to, so two layers can be compared for what they mean rather than
// for how they print. An environment variable is always one string while the
// file holds a list as []any, and every scalar arrives typed on one side and
// as text on the other: rendering both whole reported
// library.allowed_download_roots: ["/downloads"] as shadowed by
// STREAMLINE_LIBRARY__ALLOWED_DOWNLOAD_ROOTS=/downloads, which is the same
// setting.
func settingValues(v any) []string {
	switch t := v.(type) {
	case nil:
		return nil
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			out = append(out, fmt.Sprint(e))
		}
		return out
	case []string:
		return t
	default:
		return []string{fmt.Sprint(v)}
	}
}

// warnFileNeedsEnv fires when the config file, on its own, is not a config
// this process would start on — the environment is filling a gap in it, and
// the boot that loses that variable stops here instead of running.
//
// The write-back reports the same thing (see config.Update), but only when
// something saves, and only to whoever reads the response. This is the boot
// that can still be fixed before a restart proves it.
func warnFileNeedsEnv(fileK *koanf.Koanf) {
	if len(fileK.Keys()) == 0 {
		return
	}
	err := checkLoadable(fileK)
	if err == nil {
		return
	}
	slog.WarnContext(
		context.Background(),
		"the config file does not load without the environment — with these variables gone, the next boot stops here instead of starting",
		"error",
		err,
	)
}

// warnDatabaseElsewhere fires when the data_dir this boot resolved holds no
// database while another data_dir the same config names does. That is the boot
// where an instance comes up looking wiped, and the one that can still say so:
// the write-back warnings all happened on the previous run, whose logs went
// with the container that was replaced.
//
// It only sees the data_dirs this config names — the file's, the
// environment's, the built-in default. A variable that pointed somewhere else
// entirely and was then dropped leaves nothing here to compare against; that
// direction is warnEnvShadowsFile's to announce, one boot early.
func warnDatabaseElsewhere(c *Config, fileK, envK *koanf.Koanf) {
	if _, err := os.Stat(c.DatabasePath()); err == nil {
		return
	}
	configured := filepath.Clean(c.DataDir)
	seen := map[string]bool{configured: true}
	var found []string
	for _, dir := range []string{
		fileK.String("data_dir"),
		envK.String("data_dir"),
		fmt.Sprint(defaults()["data_dir"]),
	} {
		if dir == "" || seen[filepath.Clean(dir)] {
			continue
		}
		seen[filepath.Clean(dir)] = true
		db := filepath.Join(dir, "streamline.db")
		if _, err := os.Stat(db); err == nil {
			found = append(found, db)
		}
	}
	if len(found) == 0 {
		return
	}
	slog.WarnContext(
		context.Background(),
		"this instance is starting on an empty database while a database sits under a data_dir this config also names — check data_dir before anything writes to the new one",
		"database.missing",
		c.DatabasePath(),
		"database.elsewhere",
		strings.Join(found, ", "),
	)
}

// secretFiles caches the trimmed contents of every *_file secret reference,
// keyed by path. Rebuilt on each Load; lock-free reads via atomic.Pointer.
var secretFiles atomic.Pointer[map[string]string]

// SecretValue returns the effective secret for an inline/file pair: the cached
// contents of file when a *_file path is set, otherwise the inline value. The
// pair is validated mutually exclusive (excluded_with), so at most one is ever
// set. Use this instead of reading the inline field directly so file-backed
// secrets resolve.
func SecretValue(inline, file string) string {
	if file == "" {
		return inline
	}
	if m := secretFiles.Load(); m != nil {
		return (*m)[file]
	}
	return ""
}

// loadSecretFiles reads every *_file path referenced by c into a path->content
// map. A path it could not read is absent from the map and named in the
// joined error.
//
// It reports every unreadable path rather than the first, so an operator
// materialising secrets learns about all of them in one boot — and so
// config.Update can tell a path this update broke from one that was already
// broken, which it cannot do when a single failure stands for the whole set.
func loadSecretFiles(c *Config) (map[string]string, error) {
	m := map[string]string{}
	seen := map[string]bool{}
	var errs []error
	read := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		//nolint:gosec // path is an operator-configured *_file secret location
		b, err := os.ReadFile(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("read secret file %q: %w", path, err))
			return
		}
		m[path] = strings.TrimSpace(string(b))
	}

	read(c.Auth.SessionSecretFile)
	read(c.Metadata.TMDBAPIKeyFile)
	read(c.Metadata.TVDBAPIKeyFile)
	read(c.Metadata.HardcoverAPIKeyFile)
	read(c.SMTP.PasswordFile)
	for _, o := range c.Auth.OIDC {
		read(o.ClientSecretFile)
	}
	for _, x := range c.Indexers {
		read(x.APIKeyFile)
		if x.Cardigann != nil {
			for k, v := range x.Cardigann.Settings {
				if strings.HasSuffix(k, SettingFileSuffix) {
					read(v)
				}
			}
		}
	}
	for _, d := range c.DownloadClients {
		read(d.PasswordFile)
		read(d.APIKeyFile)
	}
	for _, s := range c.MediaServer.Servers {
		read(s.APIKeyFile)
	}
	return m, errors.Join(errs...)
}

func Load(cfgFile string) (*Config, error) {
	k := newDefaultsKoanf()
	fileK := koanf.New(".")

	if cfgFile != "" {
		if err := fileK.Load(file.Provider(cfgFile), yaml.Parser()); err != nil {
			return nil, err
		}
		if err := k.Merge(fileK); err != nil {
			return nil, err
		}
	}
	cfg, layer, err := finalize(k, fileK)
	if err != nil {
		return nil, err
	}
	store(cfg, cfgFile, k, layer)
	cfg.warnUnusableCardigann()
	return cfg, nil
}

// checkIndexers holds each indexer to what its protocol needs: an API key for
// a Torznab or Prowlarr endpoint, and for a cardigann entry a definition name
// and a well-formed proxy. Whether the definition still runs with the entry's
// settings is not a validation matter (CheckCardigann): the definitions move
// under a running instance — the update job, an approved hold, a new binary's
// snapshot, a custom file — and a drifted one must leave that indexer unusable,
// not keep the whole process from starting. The API checks it on every write;
// Load warns.
func (c *Config) checkIndexers() []error {
	var errs []error
	for _, ix := range c.Indexers {
		if ix.Protocol != "cardigann" {
			if ix.APIKey == "" && ix.APIKeyFile == "" {
				errs = append(errs, fmt.Errorf(
					"indexers %q: api_key or api_key_file is required", ix.Name,
				))
			}
			if ix.Cardigann != nil {
				errs = append(errs, fmt.Errorf(
					"indexers %q: a cardigann block needs protocol cardigann",
					ix.Name,
				))
			}
			continue
		}
		if ix.Cardigann == nil || ix.Cardigann.Definition == "" {
			errs = append(errs, fmt.Errorf(
				"indexers %q: cardigann.definition is required", ix.Name,
			))
			continue
		}
		if err := CheckCardigannProxy(ix.Cardigann.Proxy); err != nil {
			errs = append(errs, fmt.Errorf("indexers %q: %w", ix.Name, err))
		}
		for k := range ix.Cardigann.Settings {
			name, ok := strings.CutSuffix(k, SettingFileSuffix)
			if !ok {
				continue
			}
			_, inline := ix.Cardigann.Settings[name]
			if _, file := ix.Cardigann.SettingFile(name); file && inline {
				errs = append(errs, fmt.Errorf(
					"indexers %q: cardigann.settings %q and %q are both set",
					ix.Name, name, k,
				))
			}
		}
	}
	return errs
}

// warnUnusableCardigann names every cardigann entry the engine cannot run
// with the definition it carries — one written by hand, or by an older
// engine — so it is in the boot log rather than only in each failed search.
func (c *Config) warnUnusableCardigann() {
	for _, ix := range c.Indexers {
		if ix.Protocol != "cardigann" {
			continue
		}
		if err := c.CheckCardigann(ix); err != nil &&
			!errors.Is(err, definitions.ErrNotKept) {
			slog.WarnContext(
				context.Background(),
				"built-in indexer cannot run until its definition or settings are fixed",
				"indexer.name",
				ix.Name,
				"error",
				err,
			)
		}
	}
}

// CheckCardigannProxy accepts an empty proxy or an http, https or socks5 URL.
func CheckCardigannProxy(proxy string) error {
	if proxy == "" {
		return nil
	}
	u, err := url.Parse(proxy)
	if err != nil || u.Host == "" ||
		!slices.Contains([]string{"http", "https", "socks5", "socks5h"}, u.Scheme) {
		return errors.New("cardigann.proxy wants an http, https or socks5 URL")
	}
	return nil
}

// CardigannDefinition is the version a cardigann entry is pinned to, as
// kept under the data directory (definitions.ErrNotKept when it is not:
// definitions.Resolve fetches it).
func (c *Config) CardigannDefinition(
	ix IndexerEntry,
) (*cardigann.Definition, error) {
	if ix.Cardigann == nil || ix.Cardigann.Definition == "" {
		return nil, errors.New("cardigann.definition is required")
	}
	b, err := definitions.Pinned(
		c.DataDir, ix.Cardigann.Definition, ix.Cardigann.Commit,
	)
	if err != nil {
		return nil, err
	}
	return definitions.Decode(b)
}

// CheckCardigann reports whether the engine can run a cardigann entry's
// definition with its settings.
func (c *Config) CheckCardigann(ix IndexerEntry) error {
	def, err := c.CardigannDefinition(ix)
	if err != nil {
		return err
	}
	if err := convert.Check(def); err != nil {
		return fmt.Errorf("cardigann.definition: %w", err)
	}
	if _, err := engine.Site(def, ix.Cardigann.Site); err != nil {
		return err
	}
	_, err = engine.Config(def, ix.Cardigann.Resolved())
	return err
}
