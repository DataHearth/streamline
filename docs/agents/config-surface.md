# Config surface

> **Read before touching** `internal/config/`, the `/config/*` handlers, `api/config.schema.json`, or any config-backed resource CRUD.
>
> **Covers** — which sections are patchable at runtime and which are file-only (and why the trust boundary is file-only), the `/config/system` three-block case, the bounded-integer and duration guards, and the name-keyed YAML resources (media servers, download clients, indexers, quality profiles).
>
> **Load-bearing** — adding or removing a config field means `defaults()` **and** `api/config.schema.json`; `narrowUint8` and `checkDuration` must reject before conversion, since nothing validates a request body against the spec.

## Config file bootstrap
- **A missing config file is seeded, not an error.**
  `run` calls `config.Seed(path)` before `config.Load`: when nothing is at the `--config` path (`Lstat` says ENOENT — an empty file, a dangling symlink or an unreadable one is left for `Load` to report), it writes the `DumpDefaults` output there, `O_EXCL` and 0600, creating the directory 0700, and removes a half-written file.
  It exists for container templates (Unraid, Synology, TrueNAS) whose config volume starts empty: the image's `--config /etc/streamline/config.yaml` used to exit until someone ran `config init` by hand.
  A directory it cannot write is an error naming the uid/gid and `config init --output`, not koanf's bare ENOENT.
- **Only `seedEnvKeys` come from the environment** — `data_dir` and the six `library.*_path` keys, an allowlist.
  A template sets the library folders as `STREAMLINE_*` variables; seeded with defaults alone, the file named `/media/movies` under them, so `warnEnvShadowsFile` fired on every boot and dropping a variable moved the instance onto the default folder silently.
  Nothing that could be a secret may be added: an env-injected secret is how a container keeps it off the volume.
  Everything else matches `config init` byte for byte (a spec holds it there).
- **A write-back replaces the file, it never empties it** (`writeYAMLAtomic`).
  The bytes are staged in a hidden `.streamline-config-*.yaml` beside the config, synced and renamed over it; beside it because a rename only replaces a file on its own filesystem, and the config is always on a volume or a bind mount that `/tmp` is not.
  A staged file that cannot be written (a full volume) is an error with the config untouched.
  Only a directory that refuses a new entry, or a single-file bind mount a rename cannot replace (`EBUSY`), is overwritten in place (`overwriteConfig`), new bytes over old before the file is cut to length.
  The file is the only store of the indexers, clients, profiles, OIDC providers and the generated session secret.

## Runtime config surface (`/config/*`)
- Seven sections are readable and patchable: `/config/{auth,library,ffmpeg,download,metadata,system,transcoding}`, all admin-only, all partial-patch (a nil field is left alone), all echoing the section's new state.
  Everything else in the config is file-only and needs a restart.
  `docs/wiki/Configuration-Reference.md` holds the operator-facing table of which key lives on which settings page; keep it in step when a key moves in or out of this surface.
- **What is deliberately *not* here.**
  The trust boundary — `auth.mode`, `auth.trusted_networks`, `auth.trusted_role`, `server.trusted_proxies`, `server.cors_origins` — is file-only for the same reason `oidc[].allow_admin`/`email_linking` are: a key an attacker could reach through the API is a key the API can be made to grant.
  So are the seed-admin block, the session secret, every `*_file` path, and the whole `smtp` section (it carries the relay password, `password`/`password_file` read by `loadSecretFiles`; `tls: none` is refused by `checkInvariants` unless `host` is a loopback address).
  `data_dir` and server host/port are out because they decide what the process opened before it could serve a request.
- **`/config/system` is the one section spanning three config blocks** (`log`, `otel`, `events`) because it is one question — what the server records about itself — and none of the three is big enough to be its own endpoint.
  It also mixes hot and cold: `events.retention` is read per cleanup tick, while the log handlers and OTLP exporters are built once by `observability.Setup`.
  `UpdateConfigSystem` therefore compares `Log` and `OTel` **struct-wise** against the pre-update config and only then calls `restart.Mark()` — a retention-only patch must not ask for a restart it does not need.
  `LogConfig` is one all-optional schema serving both the view and the patch (like `ProbeConfig`), so `logPatchFromAPI` is what keeps a `{"log":{"app":{"level":...}}}` body from flattening its siblings.
- **Every write logs a diff of what changed.**
  `config.Update` renders the flattened before/after (`changedKeys` in `internal/config/audit.go`) as `key: old → new` on the `config saved to disk` line.
  Who is free — `contextEnrichingHandler` attaches `user.id`/`user.email` — but *what* was recorded nowhere, so "who turned `download.selective_files` on last Tuesday, and what was it before" had no answer: the config file is typically not in version control.
  The diff is taken **before** `stripEnvLayerLocked` thins the write, so it describes what the admin asked for rather than what survived the env layer.
  Anything whose key contains `password`, `secret`, `api_key`, `token`, `.cardigann.settings` or `.cardigann.proxy` renders as `changed` with neither side printed — `secretKeyParts` in the same file, and it deliberately catches `session_secret_file` too.
- **`otel` carries `insecure`, `sample_ratio` and `environment` alongside `endpoint`.**
  All three are file-only and all three go through `defaults()` *and* `api/config.schema.json` like any other key.
  `sample_ratio` is validated `min=0,max=1`; `observability.Setup` skips its own `WithSampler` entirely when `OTEL_TRACES_SAMPLER` is set, because passing the option at all makes the SDK stop reading the standard variables.
- **`torrent_listen_port` is not on this surface and must not be added.**
  It is authored by a VPN tunnel, not by an operator: `PUT /torrents/listen-port` moves the running engine's sockets and persists nothing, so a restart falls back to `STREAMLINE_TORRENT_LISTEN_PORT`.
  The SPA affordance lives on the Torrents page (live engine state) rather than a settings form for exactly that reason — and it exists because gluetun's `VPN_PORT_FORWARDING_UP_COMMAND` fires once per rotation with no retry, so a partial move needs a human re-issue.
  - **`DownloadClient.listen_port_override` is what stops the builtin form from lying.**
    Three keys name the peer port, and `BuiltinDownloadClient` resolves `torrent_listen_port` over the entry's own `listen_port` — but `ListDownloadClients` converts the raw `c.DownloadClients` entries, so the form was showing, and saving with a 200, a value the engine never binds.
    On the deployment the override exists for.
    The view reports the override (builtin only, non-zero only) and the form goes read-only behind it.
    `port_bound` is a different signal and both are wanted: it is the live socket off `client.LocalPort()`, present only while the engine runs, while the override names the *cause* and survives the engine being down.
- **The file-only keys are reported read-only on `SystemInfo`, not left invisible.**
  `sysinfo.Snapshot` carries the trust boundary, the bootstrap block and the generated values so Settings → General can say what is in force — otherwise the only way to know is reading the YAML on the host, which a container deploy makes awkward.
  `GetSystemInfo` is already `roleAdmin`, which is what makes this safe; it must stay that way.
  Secrets are never reported as a value: the seed-admin password as a **source** (`sysinfo.secretSource` → file/config/unset, applied in `sysinfo.Collect`), the session and provider secrets as their `*_file` path or nothing.
  `fillFileOnlySettings` is the one place the Snapshot's file-only block reaches the API.
  The block also carries `OTelEndpoint`, `LogLevel` and `LogFormat` — the endpoint reported **even when empty**, since "export is off" is the answer to "why is nothing arriving in the collector" and omitting it hides the finding.
- **`library.{movie,series,music,ebook,audiobook,download}_path` are read-only in `LibraryConfigView` and absent from `LibraryConfigPatch`.**
  `config.LibraryPatch` still carries them because `pathmigrate` writes them — it rewrites every stored path in the DB and repoints the root afterwards.
  A second, plain-PATCH door would strand every path the library already recorded.
  The view carries them anyway so the settings page can show where the library lives and link to Advanced.
- **`download.path_mappings` translates a download client's filesystem view into streamline's**, for a deployment where the two mount the same volume at different roots (the homelab's qBittorrent has the media PVC at `/data`, streamline at `/srv`, so every path the client reports is unopenable verbatim).
  A list of `{from, to}` prefix pairs, runtime-editable, first match wins, empty — the default and the single-host case — is the identity.
  `download.MapClientPath` is the only reader, with two callers: `payloadPaths` (`internal/download/payload.go`), where the completion sweep and adoption look for a payload after the convention path, and the seeding listing (`internal/download/seeding.go`).
  Nothing in the grab path consumes a client-reported path, because streamline never sends a save path on add (`AddTorrent` sends `category: "streamline"` and nothing else), so where a torrent lands is the client's category configuration and the convention path is what streamline expects.
  `checkPathMappings` rejects an empty or relative side **before** the write — the translation is a `PathUnderRoot` containment test resolved against the daemon's working directory, so a relative prefix would match whatever it happened to be started from.
- **`library.music_tags` is a nested block on `/config/library`** (`LibraryPatch.MusicTags`, optional-partial like `probe`; one `MusicTagsConfig` schema serves view and patch).
  `musicTagsPatch` validates before conversion — the enums, `art_max_px` in 256–3000 (an `int` that would wrap through `uint16`), and each strip/preserve entry against `tagKeyRe`, upper-cased and deduplicated.
  After a successful write the handler calls `music.Manager.TagSettingsChanged(before, after)`, which under `managed` queues every file when mode, the key lists or the art settings moved.
  Semantics in `music-tags.md`.
- **`library.music_editions` is a nested block on `/config/library`** (`LibraryPatch.MusicEditions`, optional-partial; each list provided replaces the stored one; one `MusicEditionsConfig` schema serves view and patch).
  `musicEditionsPatch` checks before writing — `formats` against `config.MusicEditionFormats`, `countries` upper-cased and matched against `^[A-Z]{2}$`, `lyrics` against `uncensored|censored|any` (`config.MusicEditionLyricsValues`; the view sends `uncensored` for an empty stored value) — and drops repeats.
  After a successful write the handler calls `music.Manager.EditionSettingsChanged(before, after)`, which pins the albums holding files and re-queues the others when either list or `lyrics` moved.
  Semantics in `music.md`.
- **`narrowUint8` is the guard on every bounded counter** (`max_grab_failures`, `import_max_attempts` 1–255; `drift_grace_ticks`, `lockout.threshold` 1–20/255; transcoding's `max_concurrent`, `max_failures` 1–8/10), and `narrowUint8Range` the same guard where the floor is 0 (`space_reserve_gb`, `transcoding.verify.*`).
  Nothing validates a request body against the spec's `minimum`/`maximum` — there is no request-validation middleware — and `uint8(300)` is 44, a value the config's own `min=1` / `max=…` tags then happily accept.
  The narrowing has to reject before the conversion, not after.
- **`download.stall_timeout` is a Go duration of at least `1h` or `off`** (`checkStallTimeout`, in `checkInvariants` and the patch; read through `StallWait`).
  **Its default is `off` and a new file says `6h`**: `defaults()` is what an existing file without the key means, `newInstallKoanf` is what `DumpDefaults` and `Seed` write.
  The NixOS module adds the `6h` to the file it copies once (`mutableSettings`); the Helm chart and NixOS's store file are rendered again on every upgrade and cannot tell a new install, so they leave it out.
  An unquoted YAML 1.1 `off` arrives as `false` and is read back by `normalizeOff`.
- **`library.missing_file_redownload_after` is a Go duration (default `168h`) or `off`, through `checkMissingFileWait`**, which refuses a negative value too.
  It is read with `MissingFileWait`, never parsed by hand: a value that cannot be read means never, so a hand-edited file cannot delete rows.
- **`checkDuration` guards every Go-duration key** (`session_ttl`, `lockout.{window,duration}`, `no_match_cooldown`, `selection_grace`, `events.retention`, `metadata.musicbrainz_interval`, which also refuses a negative value).
  `Config.Validate` marks these `required`, which is only non-empty — it never parses one.
  A typo written through the API therefore lands on disk and surfaces much later, as a job silently falling back or not running at all.
- **A duration that parses but is too short to act on is refused by `checkDurations`**, in `checkInvariants`, so the file, `config validate` and every patch share one rule.
  `events.retention`, `auth.session_ttl` and `auth.lockout.*` take at least `1s`, a `schedules.*` at least `config.MinScheduleInterval` (10 s): a zero retention wipes the activity history, and a zero schedule panics its ticker at every boot.
- **`/config/metadata` writes are restart-required and the handler says so.**
  `metadata.NewTMDB`/`NewTVDB`/`NewHardcover`/`NewMusicBrainz` read these keys once, when `wire.go` constructs the clients, so `UpdateConfigMetadata` calls `restart.Mark()` on a real change (comparing the whole struct — re-sending stored values raises nothing) and the view reports `restart_required` off the same process-wide flag ffmpeg and OIDC use.
  Keys are write-only: the view carries `*_set` and `*_file_managed` booleans, a blank key preserves the stored one (so there is no way to *clear* a key over the API), and setting one inline while the matching `*_file` is configured returns `ErrSecretFileManaged` — mirroring `UpdateIndexer`.

## Config-backed resources
- The music profile family (`music_quality_profiles`, `music_quality_default_profile`) has no `/config/*` handler: its mutators are in `mutate_music_quality_profile.go`.
  `library.music_path` is in `LibraryPatch` for path migration alone, like the other roots.
  `library.music_naming` is on `/config/library` beside the movie and series templates.
  An entry is `{name, tiers, preferred, upgrade_allowed}`: `tiers` are drawn from `hires lossless high standard low` (any order in, stored best first by `canonical()`), `preferred` must be one of them.
  That cross-field rule lives in `MusicQualityProfileEntry.check()` and runs from the mutators **and** from `checkInvariants`, so a hand-edited file fails the way the API does; `checkInvariants` also requires a non-empty `music_quality_default_profile` to name an entry.
  `defaults()` seeds a stock `default` profile (lossless + high, preferring lossless) and points `music_quality_default_profile` at it, as books do, so a stock install can search for an album; `AddMusicQualityProfile` still makes a new profile the default when none resolves (a file that empties the list); `SetDefaultMusicQualityProfile` is the only way out of `DeleteMusicQualityProfile`'s 409.
  The REST CRUD is `/music/quality-profiles` (reads open to every authenticated user, writes admin, handlers in `handler_music_quality_profiles.go` calling the mutators directly).
- Books have **one** profile family, `book_quality_profiles` (`{name, upgrade_allowed, ebook: {formats, preferred}, audiobook: {formats, preferred, min_bitrate}}`; ladders `EPUB AZW3 MOBI PDF CBZ CBR` and `M4B MP3 M4A FLAC`, upper case everywhere — config, wire, `MediaFile.quality`; `quality.EbookLadder`/`AudiobookLadder` are the single definition and `config.EbookFormats`/`AudiobookFormats` alias them) with a default **per book kind**, `book_quality_default_profiles: {novel, bd, comic, manga}` (`BookQualityDefaults`, `For(kind)`, `config.BookKinds`).
  `defaults()` seeds a stock `default` profile and points all four kinds at it, so a stock install can add a book; the kind keys are flat dotted entries there (`book_quality_default_profiles.novel`), which is what the `DumpDefaults` coverage spec reads.
  `AudiobookSlot.MinBitrate` is a `uint16` validated `max=1024`, and `check()` repeats the bound for a value the mutators build directly.
  `AddBookQualityProfile` gives any kind with no resolvable default to the new profile; `SetDefaultBookQualityProfile(name, kind)` takes one kind and `DeleteBookQualityProfile` refuses (409) a profile that is any kind's default (`Config.BookDefaultFor`).
  `ResolveBookQualityProfile(name, kind)` is the one resolver; `library.{ebook,audiobook}_path` move only through the file or path migration; `library.{ebook,audiobook}_naming` and `library.book_series_naming` (default `{Author}/{Series}/{Series} - Vol. {Volume:02}`; **not** `library.series_naming`, the TV template) are on `/config/library` beside the movie and series templates, read at each import and rename, and `library.book_language` (ISO 639-1, default `en`, seeds `Book.preferred_language` at add; the *Books* section of `settings/library.svelte`, a select of common languages that always offers the stored code) is patched there too (`LibraryPatch.BookLanguage`, validated as two lower-case letters before it reaches the config).
  `metadata.hardcover_api_key` is patchable through `/config/metadata` like the TMDB/TVDB pair (`MetadataPatch.HardcoverAPIKey`, restart-required, write-only, refused with `ErrSecretFileManaged` while `hardcover_api_key_file` is set), and `loadSecretFiles` reads the `_file` form.
  `metadata.listenbrainz_token` (and `_file`) is file-only: `/config/metadata` neither reads nor patches it, and `wire.go` reads it once.
- Media servers, download clients, indexers, and quality profiles live in the YAML config (NOT ent/SQLite), name-keyed and hot-editable — mirroring `auth.oidc[]`.
  Top-level lists: `media_server.servers[]` (each with its own `path_mappings`, Streamline's prefix → the server's, replaced whole by a PATCH; `from` must be absolute here, `to` may be a Windows path), `download_clients[]`, `indexers[]`, `quality_profiles[]` + `movie_quality_default_profile` / `series_quality_default_profile` (movies and series each have their own default; the v1 `quality_default_profile` is a `renamedKeys` alias that fills both when the file/env sets neither, and is never written back).
  Global grab knobs live in `library.no_match_cooldown` / `library.max_grab_failures` (there is no `library.default_quality` block).
- Helpers in `internal/config/resources.go` (`Find*`/`Enabled*`/`PickDownloadClient`/`ResolveQualityProfile(media, name)` — the `config.Media` argument is mandatory so no caller can pick the wrong default) + per-family CRUD in `internal/config/mutate_*.go` (`Add*`/`Update*`/`Delete*`, secret-preserve on blank).
  **A blank secret is not preserved across a move**: when `UpdateMediaServer`/`UpdateDownloadClient`/`UpdateIndexer` (and `UpdateOIDCProvider` for its issuer, see `auth-and-oidc.md`) change the destination (`internal/config/destination.go` — scheme, host and port, the scheme's default port filled in, letter case, path and trailing slash ignored; the builtin engine has none) every stored secret goes through `guardMovedSecret`: one the patch supplies moves, a `*_file` one refuses the move (`ErrSecretFileDestination`, 403 `secret_file_managed` — the operator owns it, and the admin may not be able to read it), an inline one the entry sends refuses it (`ErrSecretRequired`, 422 `secret_required`), and an inline one the entry does not send (a qBittorrent password under `api_key` auth) is dropped, since a later auth switch would otherwise send it to the new address.
  Before this a blank key with a new host sent the stored Plex token, client password or indexer key to whatever address was typed.
  The SPA's three forms compare against the saved destination (`web/app/lib/destination.ts`, same reduction) and swap the "leave blank to keep" hint for "enter it again".
  REST handlers (`internal/server/restapi/handler_{download_clients,indexers,media_servers,quality_profiles}.go`) call config directly — no service CRUD; the indexer/download/mediaserver services keep only behavioral methods (`Test`/`TestByName`/`Grab`/`Feed`/`DiscoverSections`/Plex PIN).
  Read views hide secrets behind `api_key_set`/`password_set` booleans.
- Endpoints are name-keyed (`/api/v1/<resource>/{name}`); media-server update is `PATCH`, the others `PUT`.
  Movies reference a profile by `quality_profile` string (empty resolves to the default).
  DownloadRecord/Movie carry `download_client_name`/`indexer_name`/`quality_profile` string columns instead of FK edges.
- **`torrent_listen_port` is a top-level scalar that overrides the builtin entry's `listen_port`, resolved in `BuiltinDownloadClient()`.**
  Top-level *only* so the environment can reach it: the env layer maps `STREAMLINE_A__B` onto `a.b` with a single underscore staying literal, so `STREAMLINE_TORRENT_LISTEN_PORT` names it exactly, while nothing inside `download_clients[]` is addressable at all.
  It exists because the value is authored by a VPN tunnel rather than by git — a per-session forwarded port rotates on every reconnect, so a read-only ConfigMap cannot carry it and a `config.Update` write-back would fail `ErrReadOnly` anyway.
  Resolving it in config rather than in the engine keeps the engine reading nothing but `entry.ListenPort` (`newPeerSockets` binds it; `newClientConfig` leaves `cc.ListenPort` alone); the engine has no env awareness and no ctx plumbing for it.
  Read at wiring for the *initial* bind, but not the ceiling: `PUT /api/v1/torrents/listen-port` moves the running engine's peer sockets, because the engine owns them rather than letting anacrolix create them.
  The endpoint persists nothing — a rotation is authored by the tunnel, and these deployments run a read-only config where `config.Update` fails `ErrReadOnly` — so a restart falls back to `STREAMLINE_TORRENT_LISTEN_PORT`.
  A ProtonVPN tunnel rotates its forwarded port on roughly every reconnect, measured at about one per 2.5 days on the homelab.
  Builtin engine only; external clients own their own listening port.
  Adding it meant `defaults()` *and* `config.schema.json`, and the `DumpDefaults` spec fails loudly if the first is missed.


## Extensions

`extensions[]` is a name-keyed, file-or-API list like the media servers (`AddExtension`/`UpdateExtension`/`DeleteExtension`, `ErrExtensionExists`/`ErrExtensionNotFound`).
A name is `^[a-z0-9][a-z0-9-]{0,31}$`; `source` is an `https://` URL, which must carry `sha256`, or an absolute path, `http://` is refused, and `sha256` is 64 hex digits (`validateExtension`, on every API write).
**A file-loaded entry is held to its name alone** (`checkExtensions`: the name becomes a data directory): a bad source or checksum there is the extension manager's to report as a `failed` extension, never a failed boot.
`grants.{mounts,views,services,folders}` are free strings here: the view names are known to `internal/db`, which imports config, so the extension manager checks them, and the service and folder names with them.
`hosts`, `settings`, `secret_files` and `store_bytes` are written in the file alone: no request body carries them, and an update keeps what the entry has.
