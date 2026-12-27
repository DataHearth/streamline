package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/datahearth/streamline/internal/otelx"
)

// AuthPatch carries optional field updates to the auth section. Nil fields
// are left untouched so callers only need to populate keys the user actually
// changed.
type AuthPatch struct {
	RegistrationMode *string
	SessionTTL       *string
	DefaultRole      *string
	// Lockout is itself optional-partial: a nil Lockout leaves the whole
	// section untouched, and a non-nil one with a single field set leaves the
	// others alone.
	Lockout *LockoutPatch
}

// LockoutPatch carries optional field updates to the auth.lockout section.
// Nil fields are left untouched.
type LockoutPatch struct {
	Threshold *uint8
	Window    *string
	Duration  *string
}

// LibraryPatch carries optional field updates to the library section. Nil
// fields are left untouched.
type LibraryPatch struct {
	MonitorSpecials     *bool
	MusicMonitoredTypes *[]string
	BookLanguage        *string
	// The roots are pathmigrate's to write. It rewrites every stored
	// path first and repoints the root afterwards; a caller that sets one of
	// these on its own leaves the library pointing at the old prefix.
	MoviePath                  *string
	SeriesPath                 *string
	DownloadPath               *string
	MusicPath                  *string
	EbookPath                  *string
	AudiobookPath              *string
	MovieNaming                *string
	SeriesNaming               *string
	MusicNaming                *string
	EbookNaming                *string
	AudiobookNaming            *string
	BookSeriesNaming           *string
	ImportMode                 *string
	KeepTorrentSeeding         *bool
	ConvertWAV                 *bool
	NoMatchCooldown            *string
	MaxGrabFailures            *uint8
	ImportMaxAttempts          *uint8
	DriftGraceTicks            *uint8
	MissingFileRedownloadAfter *string
	AllowedDownloadRoots       *[]string
	// MusicTags is optional-partial like Probe.
	MusicTags *MusicTagsPatch
	// MusicEditions is optional-partial like Probe; each list it carries
	// replaces the stored one whole.
	MusicEditions *MusicEditionsPatch
	// Probe is itself optional-partial: a nil Probe leaves the whole section
	// untouched, and a non-nil Probe with only one field set leaves the
	// other alone.
	Probe *ProbePatch
}

// DownloadPatch carries optional field updates to the download section. Nil
// fields are left untouched.
type DownloadPatch struct {
	SelectiveFiles *bool
	SelectionGrace *string
	SpaceCheck     *bool
	SpaceReserveGB *uint8
	StallTimeout   *string
	// PathMappings replaces the whole list when non-nil. A pointer to an empty
	// slice is how the list is cleared; nil leaves it alone.
	PathMappings *[]PathMapping
}

// SystemPatch carries optional field updates to the server's own bookkeeping:
// logging, the OTLP endpoint, and event retention. Nil fields are left
// untouched.
type SystemPatch struct {
	Log             *LogPatch
	OTelEndpoint    *string
	EventsRetention *string
}

// LogPatch is optional-partial at every level: a nil App leaves the whole
// application-log section alone, and a non-nil App with one field set leaves
// its siblings alone.
type LogPatch struct {
	App  *AppLogPatch
	HTTP *HTTPLogPatch
}

type AppLogPatch struct {
	Enabled *bool
	Level   *string
	Format  *string
	Output  *string
	Rotate  *LogRotatePatch
}

type HTTPLogPatch struct {
	Enabled *bool
	Format  *string
	Output  *string
	Rotate  *LogRotatePatch
}

type LogRotatePatch struct {
	MaxSizeMB  *int
	MaxBackups *int
	MaxAgeDays *int
	Compress   *bool
}

// MetadataPatch carries optional field updates to the metadata section. A
// blank api key preserves the stored one — the UI never shows the current
// value, so blank means "unchanged."
type MetadataPatch struct {
	TMDBAPIKey *string
	TVDBAPIKey *string
	// HardcoverAPIKey is restart-required like the other two: wire.go builds
	// the Hardcover client once.
	HardcoverAPIKey     *string
	Language            *string
	TMDBRegion          *string
	MusicBrainzURL      *string
	MusicBrainzInterval *string
}

// ProbePatch carries optional field updates to the library.probe section.
// Nil fields are left untouched.
type ProbePatch struct {
	AlwaysAsk        *bool
	MinDurationRatio *float64
}

// FFmpegPatch carries optional field updates to the ffmpeg section. Nil
// fields are left untouched.
type FFmpegPatch struct {
	Enabled *bool
	Path    *string
}

// TranscodingPatch carries optional field updates to the transcoding
// section. Nil fields are left untouched.
type TranscodingPatch struct {
	Enabled       *bool
	MaxConcurrent *uint8
	MaxFailures   *uint8
	HWAccel       *string
	HWDevice      *string
	DeferSeeding  *bool
	Verify        TranscodeVerifyPatch
}

// TranscodeVerifyPatch carries optional field updates to the transcoding
// verify section. Nil fields are left untouched.
type TranscodeVerifyPatch struct {
	MaxSizePercent *uint8
	MinSizePercent *uint8
	HealthCheck    *bool
	MinVMAF        *uint8
}

// OIDCProviderPatch carries optional field updates to a single OIDC provider.
// A nil ClientSecret (or empty string) preserves the existing secret — the
// UI never shows the current value, so blank means "unchanged."
type OIDCProviderPatch struct {
	Issuer       *string
	ClientID     *string
	ClientSecret *string
}

// Named errors returned by the mutate layer. Handlers branch on these to
// decide between 404 / 409 / 422 responses.
var (
	ErrOIDCProviderExists   = errors.New("oidc provider name already exists")
	ErrOIDCProviderNotFound = errors.New("oidc provider not found")
	ErrOIDCDiscoveryFailed  = errors.New("oidc discovery failed")

	// ErrSecretFileManaged is returned when a UI/API edit tries to set a secret
	// inline while that field is sourced from a *_file path. The file is the
	// source of truth — change it (or git), not the UI.
	ErrSecretFileManaged = errors.New(
		"secret is file-managed; edit the file, not the UI",
	)

	// ErrCardigannChanged refuses to pin a built-in indexer edited since the
	// new version of its definition was judged against it.
	ErrCardigannChanged = errors.New("edited since this update was checked")

	// ErrSettingFileOnly refuses a built-in indexer setting ending
	// SettingFileSuffix from the API: a path it could write is a file the
	// server would read and send to a tracker.
	ErrSettingFileOnly = errors.New(
		"settings ending _file are written in the config file, not through the API",
	)

	// ErrOIDCTrustFileManaged refuses an issuer change on a provider the
	// config file trusts. allow_admin and email_linking are file-only, but
	// they belong to the provider entry, not to the issuer: re-pointing the
	// entry would hand that file-granted trust to an IdP the file never named.
	ErrOIDCTrustFileManaged = errors.New(
		"this provider's trust is set in the config file; change its issuer there, not through the API",
	)
)

// checkDuration rejects a patched Go duration string before it reaches the
// config, naming the key it came from. Nothing else would: Validate requires
// these fields to be non-empty and never parses one, so a typo written here
// lands on disk and surfaces as a job silently reverting to its fallback —
// or, for the ones with no fallback, not at all.
func checkDuration(key string, v *string) error {
	if v == nil {
		return nil
	}
	if _, err := time.ParseDuration(*v); err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	return nil
}

// checkMissingFileWait rejects what MissingFileWait would read as never without
// the operator having said so.
func checkMissingFileWait(v *string) error {
	if v == nil || *v == missingFileWaitOff {
		return nil
	}
	if err := checkDuration("missing_file_redownload_after", v); err != nil {
		return err
	}
	if wait, _ := time.ParseDuration(*v); wait < 0 {
		return fmt.Errorf("missing_file_redownload_after: %q is negative", *v)
	}
	return nil
}

// checkPathMappings rejects a mapping list before it is stored. Both sides
// must be absolute: the translation is a prefix containment test resolved
// against this process's working directory, so a relative prefix would match
// whatever the daemon happened to be started from.
func checkPathMappings(v *[]PathMapping) error {
	if v == nil {
		return nil
	}
	for i, m := range *v {
		for key, val := range map[string]string{"from": m.From, "to": m.To} {
			if strings.TrimSpace(val) == "" {
				return fmt.Errorf(
					"path_mappings[%d].%s: must not be empty", i, key,
				)
			}
			if !filepath.IsAbs(val) {
				return fmt.Errorf(
					"path_mappings[%d].%s: must be an absolute path, got %q",
					i, key, val,
				)
			}
		}
	}
	return nil
}

// UpdateAuth validates the patch, merges it into the auth section, and
// persists via Update. Returns the resulting AuthConfig on success so callers
// can echo the new state back to the client without a second Get.
func UpdateAuth(ctx context.Context, patch AuthPatch) (AuthConfig, error) {
	var lockout LockoutPatch
	if patch.Lockout != nil {
		lockout = *patch.Lockout
	}
	if err := errors.Join(
		checkDuration("session_ttl", patch.SessionTTL),
		checkDuration("lockout.window", lockout.Window),
		checkDuration("lockout.duration", lockout.Duration),
	); err != nil {
		return AuthConfig{}, err
	}

	var out AuthConfig
	err := Update(ctx, func(c *Config) error {
		if patch.RegistrationMode != nil {
			c.Auth.RegistrationMode = *patch.RegistrationMode
		}
		if patch.SessionTTL != nil {
			c.Auth.SessionTTL = *patch.SessionTTL
		}
		if patch.DefaultRole != nil {
			c.Auth.DefaultRole = *patch.DefaultRole
		}
		if lockout.Threshold != nil {
			c.Auth.Lockout.Threshold = *lockout.Threshold
		}
		if lockout.Window != nil {
			c.Auth.Lockout.Window = *lockout.Window
		}
		if lockout.Duration != nil {
			c.Auth.Lockout.Duration = *lockout.Duration
		}
		out = c.Auth
		return nil
	})
	if err != nil {
		return AuthConfig{}, err
	}
	return out, nil
}

// MusicTagsPatch carries optional field updates to library.music_tags. Nil
// fields are left untouched.
type MusicTagsPatch struct {
	Mode       *string
	Seeding    *string
	EmbedArt   *bool
	ArtMaxPx   *uint16
	SidecarArt *bool
	Strip      *[]string
	Preserve   *[]string
}

func (p *MusicTagsPatch) apply(c *MusicTagsConfig) {
	if p.Mode != nil {
		c.Mode = *p.Mode
	}
	if p.Seeding != nil {
		c.Seeding = *p.Seeding
	}
	if p.EmbedArt != nil {
		c.EmbedArt = *p.EmbedArt
	}
	if p.ArtMaxPx != nil {
		c.ArtMaxPx = *p.ArtMaxPx
	}
	if p.SidecarArt != nil {
		c.SidecarArt = *p.SidecarArt
	}
	if p.Strip != nil {
		c.Strip = *p.Strip
	}
	if p.Preserve != nil {
		c.Preserve = *p.Preserve
	}
}

// MusicEditionsPatch carries optional field updates to library.music_editions.
// Nil fields are left untouched.
type MusicEditionsPatch struct {
	Formats   *[]string
	Countries *[]string
	Lyrics    *string
}

func (p *MusicEditionsPatch) apply(c *MusicEditionsConfig) {
	if p.Lyrics != nil {
		c.Lyrics = *p.Lyrics
	}
	if p.Formats != nil {
		c.Formats = *p.Formats
	}
	if p.Countries != nil {
		c.Countries = *p.Countries
	}
}

// UpdateLibrary merges the patch into the library section and persists it.
// Returns the resulting LibraryConfig so callers can echo the new state back.
func UpdateLibrary(ctx context.Context, patch LibraryPatch) (LibraryConfig, error) {
	if err := checkDuration(
		"no_match_cooldown", patch.NoMatchCooldown,
	); err != nil {
		return LibraryConfig{}, err
	}
	if err := checkMissingFileWait(patch.MissingFileRedownloadAfter); err != nil {
		return LibraryConfig{}, err
	}

	var out LibraryConfig
	err := Update(ctx, func(c *Config) error {
		if patch.MonitorSpecials != nil {
			c.Library.MonitorSpecials = *patch.MonitorSpecials
		}
		if patch.MusicMonitoredTypes != nil {
			c.Library.MusicMonitoredTypes = *patch.MusicMonitoredTypes
		}
		if patch.BookLanguage != nil {
			c.Library.BookLanguage = *patch.BookLanguage
		}
		if patch.MoviePath != nil {
			c.Library.MoviePath = *patch.MoviePath
		}
		if patch.SeriesPath != nil {
			c.Library.SeriesPath = *patch.SeriesPath
		}
		if patch.DownloadPath != nil {
			c.Library.DownloadPath = *patch.DownloadPath
		}
		if patch.MusicPath != nil {
			c.Library.MusicPath = *patch.MusicPath
		}
		if patch.EbookPath != nil {
			c.Library.EbookPath = *patch.EbookPath
		}
		if patch.AudiobookPath != nil {
			c.Library.AudiobookPath = *patch.AudiobookPath
		}
		if patch.MovieNaming != nil {
			c.Library.MovieNaming = *patch.MovieNaming
		}
		if patch.SeriesNaming != nil {
			c.Library.SeriesNaming = *patch.SeriesNaming
		}
		if patch.MusicNaming != nil {
			c.Library.MusicNaming = *patch.MusicNaming
		}
		if patch.EbookNaming != nil {
			c.Library.EbookNaming = *patch.EbookNaming
		}
		if patch.AudiobookNaming != nil {
			c.Library.AudiobookNaming = *patch.AudiobookNaming
		}
		if patch.BookSeriesNaming != nil {
			c.Library.BookSeriesNaming = *patch.BookSeriesNaming
		}
		if patch.ImportMode != nil {
			c.Library.ImportMode = *patch.ImportMode
		}
		if patch.KeepTorrentSeeding != nil {
			c.Library.KeepTorrentSeeding = *patch.KeepTorrentSeeding
		}
		if patch.ConvertWAV != nil {
			c.Library.ConvertWAV = *patch.ConvertWAV
		}
		if patch.NoMatchCooldown != nil {
			c.Library.NoMatchCooldown = *patch.NoMatchCooldown
		}
		if patch.MaxGrabFailures != nil {
			c.Library.MaxGrabFailures = *patch.MaxGrabFailures
		}
		if patch.ImportMaxAttempts != nil {
			c.Library.ImportMaxAttempts = *patch.ImportMaxAttempts
		}
		if patch.DriftGraceTicks != nil {
			c.Library.DriftGraceTicks = *patch.DriftGraceTicks
		}
		if patch.MissingFileRedownloadAfter != nil {
			c.Library.MissingFileRedownloadAfter = *patch.MissingFileRedownloadAfter
		}
		if patch.AllowedDownloadRoots != nil {
			c.Library.AllowedDownloadRoots = *patch.AllowedDownloadRoots
		}
		if patch.MusicTags != nil {
			patch.MusicTags.apply(&c.Library.MusicTags)
		}
		if patch.MusicEditions != nil {
			patch.MusicEditions.apply(&c.Library.MusicEditions)
		}
		if patch.Probe != nil {
			if patch.Probe.AlwaysAsk != nil {
				c.Library.Probe.AlwaysAsk = *patch.Probe.AlwaysAsk
			}
			if patch.Probe.MinDurationRatio != nil {
				c.Library.Probe.MinDurationRatio = *patch.Probe.MinDurationRatio
			}
		}
		out = c.Library
		return nil
	})
	if err != nil {
		return LibraryConfig{}, err
	}
	return out, nil
}

// UpdateFFmpeg merges the patch into the ffmpeg section and persists it.
// Returns the resulting FFmpegConfig so callers can echo the new state back.
//
// Path takes effect only on the next process start: the Prober handed to the
// importer, hygiene backfill job, and restapi Server is constructed once at
// boot from the old path, so a changed path here doesn't move what those
// already resolved.
func UpdateFFmpeg(ctx context.Context, patch FFmpegPatch) (FFmpegConfig, error) {
	var out FFmpegConfig
	err := Update(ctx, func(c *Config) error {
		if patch.Enabled != nil {
			c.FFmpeg.Enabled = *patch.Enabled
		}
		if patch.Path != nil {
			c.FFmpeg.Path = *patch.Path
		}
		out = c.FFmpeg
		return nil
	})
	if err != nil {
		return FFmpegConfig{}, err
	}
	return out, nil
}

// UpdateTranscoding merges the patch into the transcoding section and
// persists it. Returns the resulting TranscodingConfig so callers can echo
// the new state back.
func UpdateTranscoding(
	ctx context.Context,
	patch TranscodingPatch,
) (TranscodingConfig, error) {
	var out TranscodingConfig
	err := Update(ctx, func(c *Config) error {
		if patch.Enabled != nil {
			c.Transcoding.Enabled = *patch.Enabled
		}
		if patch.MaxConcurrent != nil {
			c.Transcoding.MaxConcurrent = *patch.MaxConcurrent
		}
		if patch.MaxFailures != nil {
			c.Transcoding.MaxFailures = *patch.MaxFailures
		}
		if patch.HWAccel != nil {
			c.Transcoding.HWAccel = *patch.HWAccel
		}
		if patch.HWDevice != nil {
			c.Transcoding.HWDevice = *patch.HWDevice
		}
		if patch.DeferSeeding != nil {
			c.Transcoding.DeferSeeding = *patch.DeferSeeding
		}
		v := &c.Transcoding.Verify
		if patch.Verify.MaxSizePercent != nil {
			v.MaxSizePercent = *patch.Verify.MaxSizePercent
		}
		if patch.Verify.MinSizePercent != nil {
			v.MinSizePercent = *patch.Verify.MinSizePercent
		}
		if patch.Verify.HealthCheck != nil {
			v.HealthCheck = *patch.Verify.HealthCheck
		}
		if patch.Verify.MinVMAF != nil {
			v.MinVMAF = *patch.Verify.MinVMAF
		}
		out = c.Transcoding
		return nil
	})
	if err != nil {
		return TranscodingConfig{}, err
	}
	return out, nil
}

// UpdateDownload merges the patch into the download section and persists it.
// Returns the resulting DownloadConfig so callers can echo the new state back.
func UpdateDownload(
	ctx context.Context,
	patch DownloadPatch,
) (DownloadConfig, error) {
	if err := checkDuration(
		"selection_grace", patch.SelectionGrace,
	); err != nil {
		return DownloadConfig{}, err
	}
	if patch.StallTimeout != nil {
		if err := checkStallTimeout(*patch.StallTimeout); err != nil {
			return DownloadConfig{}, err
		}
	}
	if err := checkPathMappings(patch.PathMappings); err != nil {
		return DownloadConfig{}, err
	}

	var out DownloadConfig
	err := Update(ctx, func(c *Config) error {
		if patch.SelectiveFiles != nil {
			c.Download.SelectiveFiles = *patch.SelectiveFiles
		}
		if patch.SelectionGrace != nil {
			c.Download.SelectionGrace = *patch.SelectionGrace
		}
		if patch.SpaceCheck != nil {
			c.Download.SpaceCheck = *patch.SpaceCheck
		}
		if patch.SpaceReserveGB != nil {
			c.Download.SpaceReserveGB = *patch.SpaceReserveGB
		}
		if patch.StallTimeout != nil {
			c.Download.StallTimeout = *patch.StallTimeout
		}
		if patch.PathMappings != nil {
			c.Download.PathMappings = *patch.PathMappings
		}
		out = c.Download
		return nil
	})
	if err != nil {
		return DownloadConfig{}, err
	}
	return out, nil
}

// UpdateMetadata merges the patch into the metadata section and persists it.
// A blank api key preserves the stored one, and setting one inline while the
// matching *_file path is configured returns ErrSecretFileManaged — the file
// is the source of truth, and the loader would read straight past an inline
// value anyway (see SecretValue).
//
// The metadata clients read these keys once, when wire.go builds them, so a
// change applies at the next start; the movie service also reads
// tmdb_region on each lookup, so that one applies at once to movie release
// dates.
func UpdateMetadata(
	ctx context.Context,
	patch MetadataPatch,
) (MetadataConfig, error) {
	if err := checkDuration(
		"metadata.musicbrainz_interval", patch.MusicBrainzInterval,
	); err != nil {
		return MetadataConfig{}, err
	}
	if v := patch.MusicBrainzInterval; v != nil && strings.HasPrefix(*v, "-") {
		return MetadataConfig{}, errors.New(
			"metadata.musicbrainz_interval: must not be negative",
		)
	}
	var out MetadataConfig
	err := Update(ctx, func(c *Config) error {
		set := func(dst *string, file string, v *string) error {
			if v == nil || strings.TrimSpace(*v) == "" {
				return nil
			}
			if file != "" {
				return ErrSecretFileManaged
			}
			*dst = *v
			return nil
		}
		if err := set(
			&c.Metadata.TMDBAPIKey, c.Metadata.TMDBAPIKeyFile, patch.TMDBAPIKey,
		); err != nil {
			return err
		}
		if err := set(
			&c.Metadata.TVDBAPIKey, c.Metadata.TVDBAPIKeyFile, patch.TVDBAPIKey,
		); err != nil {
			return err
		}
		if err := set(
			&c.Metadata.HardcoverAPIKey,
			c.Metadata.HardcoverAPIKeyFile,
			patch.HardcoverAPIKey,
		); err != nil {
			return err
		}
		if patch.Language != nil {
			c.Metadata.Language = *patch.Language
		}
		if patch.TMDBRegion != nil {
			c.Metadata.TMDBRegion = *patch.TMDBRegion
		}
		if patch.MusicBrainzURL != nil {
			c.Metadata.MusicBrainzURL = *patch.MusicBrainzURL
		}
		if patch.MusicBrainzInterval != nil {
			c.Metadata.MusicBrainzInterval = *patch.MusicBrainzInterval
		}
		out = c.Metadata
		return nil
	})
	if err != nil {
		return MetadataConfig{}, err
	}
	return out, nil
}

// UpdateSystem merges the patch into the log, otel and events sections and
// persists it. Returns the whole Config so callers can echo every section
// back — the three do not share a struct.
//
// Only events.retention applies to this process: the cleanup job reads it per
// tick. The log handlers are built once by observability.Setup and the OTLP
// exporters once alongside them, so a logging or telemetry change is a
// restart-required one and the handler flags it.
func UpdateSystem(ctx context.Context, patch SystemPatch) (*Config, error) {
	if err := checkDuration(
		"events.retention", patch.EventsRetention,
	); err != nil {
		return nil, err
	}

	var out Config
	err := Update(ctx, func(c *Config) error {
		if patch.Log != nil {
			applyLogPatch(&c.Log, patch.Log)
		}
		if patch.OTelEndpoint != nil {
			c.OTel.Endpoint = *patch.OTelEndpoint
		}
		if patch.EventsRetention != nil {
			c.Events.Retention = *patch.EventsRetention
		}
		out = *c
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func applyLogPatch(dst *LogConfig, p *LogPatch) {
	if p.App != nil {
		if p.App.Enabled != nil {
			dst.App.Enabled = *p.App.Enabled
		}
		if p.App.Level != nil {
			dst.App.Level = *p.App.Level
		}
		if p.App.Format != nil {
			dst.App.Format = *p.App.Format
		}
		if p.App.Output != nil {
			dst.App.Output = *p.App.Output
		}
		applyRotatePatch(&dst.App.Rotate, p.App.Rotate)
	}
	if p.HTTP != nil {
		if p.HTTP.Enabled != nil {
			dst.HTTP.Enabled = *p.HTTP.Enabled
		}
		if p.HTTP.Format != nil {
			dst.HTTP.Format = *p.HTTP.Format
		}
		if p.HTTP.Output != nil {
			dst.HTTP.Output = *p.HTTP.Output
		}
		applyRotatePatch(&dst.HTTP.Rotate, p.HTTP.Rotate)
	}
}

func applyRotatePatch(dst *LogRotate, p *LogRotatePatch) {
	if p == nil {
		return
	}
	if p.MaxSizeMB != nil {
		dst.MaxSizeMB = *p.MaxSizeMB
	}
	if p.MaxBackups != nil {
		dst.MaxBackups = *p.MaxBackups
	}
	if p.MaxAgeDays != nil {
		dst.MaxAgeDays = *p.MaxAgeDays
	}
	if p.Compress != nil {
		dst.Compress = *p.Compress
	}
}

// AddOIDCProvider probes the issuer's discovery document, then appends the
// provider to the auth.oidc list. Returns ErrOIDCProviderExists if the name
// is already a provider's ID or ErrOIDCDiscoveryFailed if the issuer is
// unreachable.
//
// Discovery runs against the caller's ctx (with a 5s timeout) so slow remotes
// can't hold the config lock — Update is called only after the probe returns.
func AddOIDCProvider(ctx context.Context, p OIDCConfig) error {
	cur := Get()
	if cur != nil {
		for _, existing := range cur.Auth.OIDC {
			if existing.ProviderID() == p.ProviderID() {
				slog.WarnContext(
					ctx,
					"oidc provider name already in use",
					"name",
					p.Name,
				)
				return ErrOIDCProviderExists
			}
		}
	}

	if err := discoverOIDC(ctx, p.Issuer); err != nil {
		slog.WarnContext(
			ctx,
			"oidc discovery failed",
			"issuer",
			p.Issuer,
			"error",
			err,
		)
		return fmt.Errorf("%w: %w", ErrOIDCDiscoveryFailed, err)
	}

	return Update(ctx, func(c *Config) error {
		for _, existing := range c.Auth.OIDC {
			if existing.ProviderID() == p.ProviderID() {
				return ErrOIDCProviderExists
			}
		}
		c.Auth.OIDC = append(c.Auth.OIDC, p)
		return nil
	})
}

// UpdateOIDCProvider merges the patch into the named provider. An empty/nil
// ClientSecret is treated as "keep existing", except across an issuer change:
// the secret is presented to the issuer's token endpoint at the next login, so
// keeping it would hand it to an IdP it was never issued by (ErrSecretRequired,
// or ErrSecretFileDestination for a client_secret_file). When Issuer is patched
// the new URL is probed before the Update is written.
func UpdateOIDCProvider(
	ctx context.Context,
	name string,
	patch OIDCProviderPatch,
) error {
	if patch.Issuer != nil {
		if err := discoverOIDC(ctx, *patch.Issuer); err != nil {
			slog.WarnContext(
				ctx,
				"oidc discovery failed",
				"issuer",
				*patch.Issuer,
				"error",
				err,
			)
			return fmt.Errorf("%w: %w", ErrOIDCDiscoveryFailed, err)
		}
	}

	return Update(ctx, func(c *Config) error {
		idx := -1
		for i, p := range c.Auth.OIDC {
			if p.ProviderID() == name {
				idx = i
				break
			}
		}
		if idx < 0 {
			slog.WarnContext(ctx, "oidc provider not found", "name", name)
			return ErrOIDCProviderNotFound
		}
		p := c.Auth.OIDC[idx]
		if p.ClientSecretFile != "" && patch.ClientSecret != nil &&
			strings.TrimSpace(*patch.ClientSecret) != "" {
			return ErrSecretFileManaged
		}
		if patch.Issuer != nil && *patch.Issuer != p.Issuer {
			if p.AllowAdmin ||
				(p.EmailLinking != "" && p.EmailLinking != OIDCEmailLinkingDisabled) {
				return ErrOIDCTrustFileManaged
			}
			p.Issuer = *patch.Issuer
		}
		if patch.ClientID != nil {
			p.ClientID = *patch.ClientID
		}
		var secret *string
		if patch.ClientSecret != nil &&
			strings.TrimSpace(*patch.ClientSecret) != "" {
			p.ClientSecret = *patch.ClientSecret
			secret = patch.ClientSecret
		}
		if issuerDestination(
			p.Issuer,
		) != issuerDestination(
			c.Auth.OIDC[idx].Issuer,
		) {
			if err := guardMovedSecret(
				&p.ClientSecret, p.ClientSecretFile, secret, true,
			); err != nil {
				return err
			}
		}
		c.Auth.OIDC[idx] = p
		return nil
	})
}

// DeleteOIDCProvider removes the named provider from auth.oidc. Returns
// ErrOIDCProviderNotFound if no provider carries that name.
func DeleteOIDCProvider(ctx context.Context, name string) error {
	return Update(ctx, func(c *Config) error {
		found := false
		next := make([]OIDCConfig, 0, len(c.Auth.OIDC))
		for _, p := range c.Auth.OIDC {
			if p.ProviderID() == name {
				found = true
				continue
			}
			next = append(next, p)
		}
		if !found {
			slog.WarnContext(ctx, "oidc provider not found", "name", name)
			return ErrOIDCProviderNotFound
		}
		c.Auth.OIDC = next
		return nil
	})
}

// discoverOIDC fetches the issuer's well-known discovery document over the
// OTel-instrumented HTTP client. Returns the underlying error on transport
// failure or a synthesized error on non-200 status.
func discoverOIDC(ctx context.Context, issuer string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	url := strings.TrimRight(issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := otelx.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("discovery status %d", resp.StatusCode)
	}
	return nil
}
