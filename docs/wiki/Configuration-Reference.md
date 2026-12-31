# Configuration Reference

Every configuration key, its default, and where it can be changed from.

- [Sources and precedence](#sources-and-precedence)
- [Environment variables](#environment-variables)
- [Secrets](#secrets)
- [What's editable at runtime](#whats-editable-at-runtime)
- [CLI](#cli)
- [Reference](#reference)
  - [Top level](#top-level) · [server](#server) · [auth](#auth) · [library](#library) · [schedules](#schedules) · [metadata](#metadata) · [ffmpeg](#ffmpeg) · [transcoding](#transcoding) · [log](#log) · [otel](#otel) · [smtp](#smtp) · [events](#events) · [backup](#backup) · [extensions](#extensions)
  - [media_server](#media_server) · [download](#download) · [download_clients](#download_clients) · [indexers](#indexers) · [quality_profiles](#quality_profiles) · [custom_formats](#custom_formats)

---

## Sources and precedence

Configuration is assembled by [koanf](https://github.com/knadh/koanf) from three layers, later overriding earlier:

1. **Built-in defaults** — every key has one
2. **The config file** — YAML, at `--config` / `-c`
3. **Environment variables** — `STREAMLINE_`-prefixed

Every key is optional. An unset key falls back to its default, so a minimal config file is legitimate — you only need to state what you're changing.

Generate a file containing every key at its default:

```bash
streamline config init --output ~/.config/streamline/config.yaml
```

Or let the server do it: when the file `--config` names does not exist, Streamline writes the same defaults there on start (mode 0600, creating the directory if it must) and boots on them. The library folders (`library.*_path`) and `data_dir` are written from their `STREAMLINE_` variables when those are set, so the file agrees with the environment that seeded it; no other variable, and never a secret, is written. An existing file is never touched, even an empty one, and a directory the process cannot write to stops the boot with a message saying so.

Validate one before restarting into it:

```bash
streamline config validate --config ~/.config/streamline/config.yaml
```

`config validate` also reads from stdin, which makes it usable in CI.

---

## Environment variables

Prefix `STREAMLINE_`. **A double underscore (`__`) is the path separator; a single underscore is literal.** That distinction is what keeps keys with underscores in their names reachable.

| Config key | Environment variable |
| --- | --- |
| `log.app.level` | `STREAMLINE_LOG__APP__LEVEL` |
| `auth.session_secret` | `STREAMLINE_AUTH__SESSION_SECRET` |
| `auth.seed_admin.password` | `STREAMLINE_AUTH__SEED_ADMIN__PASSWORD` |
| `metadata.tmdb_api_key` | `STREAMLINE_METADATA__TMDB_API_KEY` |
| `otel.endpoint` | `STREAMLINE_OTEL__ENDPOINT` |
| `library.import_mode` | `STREAMLINE_LIBRARY__IMPORT_MODE` |

Arrays (`indexers`, `download_clients`, `media_server.servers`, `auth.oidc`, `quality_profiles`, `custom_formats`, `extensions`) can't be expressed sensibly as environment variables. Put them in the file and use [`_file` secret references](#secrets) for the sensitive parts.

One variable that is not a config key is also read: **`STREAMLINE_PUBLIC_URL`** sets the canonical external base URL: the base of invite links, the fallback that marks the session cookie `Secure` when it is `https://`, and a host trusted for same-origin and trusted-network checks. Without it, Streamline derives a base from `http://<server.host>:<server.port>`. OIDC redirect URIs do not use it: each is built from the request.

Without `GOMEMLIMIT` in the environment, Streamline sets Go's memory limit to 80% of the container's or systemd unit's memory limit, when there is one. The standard `OTEL_*` variables are covered under [Observability and Logging](Observability-and-Logging#opentelemetry).

### torrent_listen_port

A top-level key that overrides the built-in download client's own `listen_port`:

```yaml
torrent_listen_port: 61847
```

It is top-level, rather than another field on the `download_clients` entry, so that the environment can reach it — a single underscore is literal and `__` is the path separator, so **`STREAMLINE_TORRENT_LISTEN_PORT`** names it exactly, while nothing *inside* `download_clients[]` is addressable at all.

That matters for one situation: peering through a commercial VPN that assigns a **forwarded port per session**. Such a port rotates on every reconnect or server change, so it cannot be written into a config file that git owns and mounts read-only.

Behaviour worth knowing:

- **It wins wherever it is set.** The entry's own `listen_port` is ignored — a forwarded port is the only value that can be right, and a file naming a different one is stale by construction. Leave it at `0` (the default) to use the entry's value.
- **It is read at startup, but that's only the initial bind.** `PUT /api/v1/torrents/listen-port` (admin) moves the running engine's peer sockets to a new port without a restart — it's the endpoint a gluetun sidecar should call on every port reassignment:

  ```yaml
  VPN_PORT_FORWARDING: "on"
  VPN_PORT_FORWARDING_UP_COMMAND: '/bin/sh -c "curl -sS --fail -X PUT -H \"X-API-Key: $API_KEY\" -H \"Content-Type: application/json\" -d \"{\\\"port\\\":{{PORT}}}\" http://streamline:8080/api/v1/torrents/listen-port"'
  ```

  An admin's API key works here, as long as its scope is `full`: keys are refused writes only on the endpoints that manage accounts, credentials, sign-in settings and extensions (see [API keys](Authentication-and-SSO#api-keys)), and this endpoint isn't one of them. The move is **not persisted**: it only changes what the running process is doing right now, so a restart re-reads `torrent_listen_port`/`STREAMLINE_TORRENT_LISTEN_PORT` from config as before. Keep the sidecar's `UP_COMMAND` as the source of truth for the *current* port; don't expect the config file to reflect it.
- **Peers find you again at different speeds.** A completed move immediately re-announces every public torrent to the DHT, which carries the new port straight away. A private torrent is never announced to the DHT. Trackers are not re-announced — there is no way to force that in the torrent library Streamline pins — so a tracker keeps advertising the old port until its next scheduled announce, which on a private tracker can be half an hour. Nothing is lost in the meantime; inbound connections to the old port simply fail until the announce catches up.
- **It is validated like any port.** A value outside 1–65535 fails config validation at boot rather than being silently ignored.
- **It applies to the built-in engine only.** External clients (qBittorrent, Transmission, Deluge) manage their own listening port; Streamline never sets it for them.

Without a forwarded port, peering is outbound-only: downloads work, uploads stay at zero because nothing can open a connection to you.

---

## Secrets

Every secret-bearing key has a `_file` twin that reads the value from a path instead. The file's contents are trimmed of surrounding whitespace. Each pair is mutually exclusive: setting both is a validation error at load.

| Inline | File |
| --- | --- |
| `auth.session_secret` | `auth.session_secret_file` |
| `auth.seed_admin.password` | `auth.seed_admin.password_file` |
| `auth.oidc[].client_secret` | `auth.oidc[].client_secret_file` |
| `metadata.tmdb_api_key` | `metadata.tmdb_api_key_file` |
| `metadata.tvdb_api_key` | `metadata.tvdb_api_key_file` |
| `metadata.hardcover_api_key` | `metadata.hardcover_api_key_file` |
| `indexers[].api_key` | `indexers[].api_key_file` |
| `indexers[].cardigann.settings.<name>` | `indexers[].cardigann.settings.<name>_file` |
| `download_clients[].password` | `download_clients[].password_file` |
| `download_clients[].api_key` | `download_clients[].api_key_file` |
| `media_server.servers[].api_key` | `media_server.servers[].api_key_file` |
| `smtp.password` | `smtp.password_file` |

This is what makes Streamline work cleanly with Docker secrets, SOPS, sealed-secrets and Vault Agent — the config file stays in git, the values arrive as mounted files.

### Values Streamline generates for itself

Two values are generated when they're empty and **written back into your config file**:

- **`auth.session_secret`** — the JWT HMAC signing key, generated on first boot. Regenerating it invalidates every session.
- **`media_server.plex_client_id`** — the `X-Plex-Client-Identifier` this instance presents, generated once a Plex server is configured (when one is added, or at boot).

`auth.seed_admin.password` is never written back: when no password is configured for the default `admin@streamline.local`, one is generated and printed once to stdout.

With no writable config file (a `:ro` mount, `read_only: true`, or no file at all) the session secret falls back to an **ephemeral** value, regenerated at every start.

> [!WARNING]
> An ephemeral session secret means everyone is logged out on every restart. For any deployment where the config isn't writable, supply `auth.session_secret` explicitly. See [GitOps and Kubernetes](GitOps-and-Kubernetes).

---

## What's editable at runtime

Some config is hot — changed through the UI or API, applied immediately, persisted back to the file. The rest requires an edit and a restart.

| Area | Runtime-editable? | Where in the UI |
| --- | --- | --- |
| Indexers, download clients, media servers | ✅ Full CRUD (the built-in download client applies at the next restart) | Settings → Indexers / Download clients / Media servers (the Connections group) |
| Quality profiles (movie/series, music, book), custom formats | ✅ Full CRUD | Settings → Quality profiles, Settings → Custom formats |
| `music_quality_default_profile`, `book_quality_default_profiles.*` | ✅ The star on a profile row (**Make default**; on a book profile, a menu of the book kinds) | Settings → Quality profiles |
| `movie_quality_default_profile`, `series_quality_default_profile` | ✅ The star on a profile row (**Make default for**: Movies, Series) | Settings → Quality profiles |
| Schedule intervals, pause/resume/run | ✅ Pause, resume and run for every job with a `schedules` key; the interval of [most](Scheduled-Jobs#driving-them), eight being file-only | Settings → Schedules |
| `auth.registration_mode`, `auth.session_ttl`, `auth.default_role` | ✅ | Settings → Authentication |
| `auth.lockout.{threshold,window,duration}` | ✅ | Settings → Authentication |
| `library.monitor_specials` | ✅ | Settings → Series |
| `library.music_monitored_types` | ✅ | Settings → Music |
| `library.music_tags.*` | ✅ | Settings → Music |
| `library.music_editions.*` | ✅ | Settings → Music |
| `library.convert_wav` | ✅ | Settings → Music |
| `library.probe.*` | ✅ Applies to the next import — see [Import verification](#import-verification) | Settings → Media probe |
| `library.{movie,series,music,ebook,audiobook,book_series}_naming` | ✅ Applies to the next import or rename | Settings → Library |
| `library.book_language` | ✅ Applies to books added from then on | Settings → Library (Books) |
| `library.import_mode`, `keep_torrent_seeding`, `import_max_attempts`, `allowed_download_roots` | ✅ | Settings → Library |
| `library.no_match_cooldown`, `max_grab_failures`, `drift_grace_ticks`, `missing_file_redownload_after` | ✅ | Settings → Library |
| `download.selective_files`, `download.selection_grace`, `download.space_check`, `download.space_reserve_gb`, `download.stall_timeout` | ✅ | Settings → Library |
| `download.path_mappings` | ✅ | The config file, or `PATCH /api/v1/config/download`; no settings page has it |
| `ffmpeg.enabled` | ✅ | Settings → Media probe |
| `ffmpeg.path` | ⚠️ Accepted immediately, but only picked up by the process's prober on the next restart | Settings → Media probe |
| `transcoding.{enabled,max_concurrent,max_failures,defer_seeding,hw_accel,hw_device,verify.*}` | ✅ Read on every worker tick — no restart | Settings → Transcoding |
| `quality_profiles[].transcode` | ✅ Set or changed in the profile form. **Removing** a policy is a file edit: the API has no way to delete one, so the form's switch stays on for a profile that already has one | Settings → Quality profiles |
| `events.retention` | ✅ Applies on the next cleanup run | Settings → General |
| `extensions[]`: adding and removing, `source`, `sha256`, `enabled`, `grants` | ✅ Applies at once; every other field is file-only | Settings → Extensions |
| `metadata.*` | ⚠️ Accepted immediately, but the TMDB, TVDB, Hardcover and MusicBrainz clients are built at boot — restart required | Settings → Metadata |
| `log.*`, `otel.endpoint` | ⚠️ Accepted immediately, but the log handlers and OTLP exporters are built at boot — restart required | Settings → Logs (`log.*`), Settings → General (`otel.endpoint`) |
| OIDC providers | ⚠️ CRUD works, but only loaded at startup — restart required | Settings → Single Sign-On |
| Everything else | ❌ File only, restart required | — |

Notably **not** runtime-editable: `data_dir`, server host/port, `server.trusted_proxies`, `server.cors_origins`, `auth.mode`, `auth.trusted_networks`, `auth.trusted_role`, `auth.seed_admin.*` and the session secrets.

> [!IMPORTANT]
> The trust-boundary keys are deliberately file-only — the same reason the [OIDC](Authentication-and-SSO) provider API never exposes `allow_admin` or `email_linking`.

They are all **shown** read-only under **Server & security** on Settings → General, so one screen can tell you what is in force without reading the YAML on the host. Secrets appear there as a source (`In the config file` / `From a file` / `Not set`), never as a value.

[![Settings — runtime snapshot](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/settings.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/settings.png)

**`torrent_listen_port` is its own thing.** It is not editable as config at all, because the value is authored by a VPN tunnel rather than by you: `PUT /api/v1/torrents/listen-port` moves the *running* engine's peer sockets and re-announces to DHT without writing anything, so a restart falls back to `STREAMLINE_TORRENT_LISTEN_PORT`. The normal caller is gluetun's `VPN_PORT_FORWARDING_UP_COMMAND` on every port rotation; **Move listening port** on the Torrents page is the manual re-issue for when that hook fails, since nothing retries it automatically.

**Three settings name the peer port; only one of them wins.** `download_clients[].listen_port` is what the builtin client's form edits, `torrent_listen_port` overrides it whenever it is non-zero (`BuiltinDownloadClient` resolves this), and the endpoint above moves the live socket without touching either. While an override is in force the form's **Listen port** field goes read-only and says so, because editing it there would save happily and change nothing — set the port through `STREAMLINE_TORRENT_LISTEN_PORT`, or move the running engine from the Torrents page.

**The library roots are a special case.** `library.movie_path`, `series_path`, `music_path`, `ebook_path`, `audiobook_path` and `download_path` show up read-only on Settings → Library and are changed through Settings → Advanced instead. That flow rewrites every stored path in the database and *then* repoints the config; a plain edit would leave every existing file recorded under the old prefix.

Setting `read_only: true` refuses every runtime write, turning every row into ❌ except pausing, resuming and running a schedule, which the database records rather than the config.

---

## CLI

```
streamline [global options] [command]

GLOBAL OPTIONS
  --config, -c <path>    path to config file
  --version, -v          print version
```

| Command | Purpose |
| --- | --- |
| `config init [--output <path>]` | Write a default config to stdout or a file |
| `config validate [--config <path>]` | Load a config (or stdin) and report errors |
| `auth unlock <email>` | Clear lockout state on an account |
| `auth list [--role <role>] [--limit <n>]` | List user accounts, oldest first |
| `auth set-role <email> <role>` | Change an account's role (`admin`, `member`, `request_only`). Refuses to demote the last admin |
| `auth set-password <email> --generate` \| `--password <pw>` | Set an account's password and revoke its sessions. `--generate` prints a random one once to stdout; `--password` lands in shell history. The recovery path for a lost admin password |
| `backup` | Back up the database into `<data_dir>/backups` and print the file's path. Works with the server running or stopped. See [Backups](GitOps-and-Kubernetes#backups) |
| `backup list` | List the backups, newest first |
| `restore <file> [--force]` | Replace the database with a backup (a path, or a name from `backup list`), keeping the one it replaces. **Stop the server first**. `--force` is only needed when `data_dir` holds no database yet |

Running `streamline` with no command starts the server; an unknown command is an error rather than a server start. The `auth` commands open the database directly, like `backup`.

---

## Reference

Defaults shown are the built-in ones, as emitted by `streamline config init`.

### Top level

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `data_dir` | string | `./data` | Runtime data (SQLite DB, posters, backups, built-in torrent state). Created (mode 0700) when the config loads if it is missing; a relative path resolves against the working directory, so pin it to an absolute path in containers. Keep it on local storage, never NFS or SMB |
| `read_only` | bool | `false` | Reject all runtime config write-backs. For GitOps deploys |
| `torrent_listen_port` | int | `0` | Overrides the builtin download client's `listen_port`. Top-level so `STREAMLINE_TORRENT_LISTEN_PORT` can reach it — see [torrent_listen_port](#torrent_listen_port) |
| `movie_quality_default_profile` | string | `default` | Profile used when a movie names none |
| `series_quality_default_profile` | string | `default` | Profile used when a series names none |
| `quality_default_profile` | string | unset | **Legacy (v1).** One default for both media. Still read: it fills whichever of the two keys above is not set itself, and is never written back |
| `music_quality_profiles` | list | one `default` profile (`tiers: [lossless, high]`, `preferred: lossless`, upgrades allowed) | Music quality profiles: `name`, `tiers` (non-empty, from `hires` `lossless` `high` `standard` `low`, any order, stored best first), `preferred` (one of `tiers`: the tier an upgrade stops at), `upgrade_allowed`. Edited through `/music/quality-profiles` or the file, never `/config/*` |
| `music_quality_default_profile` | string | `default` | Music profile used when an artist names none; must name an entry whenever the list has any. When none resolves (a file that empties the list), the next profile created through the API becomes the default |
| `book_quality_profiles` | list | one `default` profile (ebook `EPUB` `AZW3` `MOBI` `PDF` preferring `EPUB`, audiobook `M4B` `MP3` preferring `M4B`, no bit-rate floor, upgrades allowed) | Book quality profiles, one per entry for both slots: `name`, `upgrade_allowed`, `ebook` (`formats` from `EPUB` `AZW3` `MOBI` `PDF` `CBZ` `CBR`, `preferred` one of them) and `audiobook` (`formats` from `M4B` `MP3` `M4A` `FLAC`, `preferred` one of them, `min_bitrate` in kbps from `0` for no floor to `1024`). Formats are upper case. Edited through `/books/quality-profiles` or the file, never `/config/*` |
| `book_quality_default_profiles` | map | all four = `default` | The profile a book takes when it and its series name none, per book kind: `novel`, `bd`, `comic`, `manga`. Each must name an entry in `book_quality_profiles` whenever that list has any |

### server

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `server.host` | string | `0.0.0.0` | Bind address |
| `server.port` | int | `8080` | 1–65535 |
| `server.trusted_proxies` | []cidr | `[]` | CIDRs whose `X-Forwarded-*` headers are believed. Empty trusts none. List the proxies themselves, ideally a `/32` each — never a client subnet |
| `server.cors_origins` | []origin | `[]` | Other origins whose pages may call the API and extensions from a browser, each as `scheme://host[:port]` in lower case with no path (`https://player.example.com`). Empty allows none. Cookies are never accepted from another origin, so such a page signs in with an API key. Under `auth.mode: trusted-network`, a listed origin's page reads the API as `trusted_role` from any browser on a trusted network |

### auth

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `auth.mode` | enum | `full` | `full` \| `trusted-network` \| `disabled` — see [Authentication and SSO](Authentication-and-SSO#auth-modes) |
| `auth.trusted_networks` | []cidr | `[]` | CIDRs auto-authenticated when mode is `trusted-network` |
| `auth.trusted_role` | enum | `member` | Role granted to trusted-network requests |
| `auth.session_secret` | string | *generated* | JWT HMAC key. When set, at least 16 bytes |
| `auth.session_secret_file` | path | — | Mutually exclusive with the above. A missing or empty file, or one under 16 bytes, stops the start |
| `auth.session_ttl` | duration | `168h` | Session lifetime. At least `1s` |
| `auth.registration_mode` | enum | `disabled` | `disabled` \| `open` \| `invite` |
| `auth.default_role` | enum | `member` | Role a self-registering user lands on, local or SSO. Fallback only, and `admin` is clamped to `member` — see [Authentication and SSO](Authentication-and-SSO). `auth.oidc_default_role` is **not read at all**: rename it to this key |
| `auth.seed_admin.email` | string | `""` | Bootstrap admin. No-op once any user exists |
| `auth.seed_admin.password` | string | `""` | Generated and printed once to stdout if left empty (default email only); never persisted |
| `auth.seed_admin.password_file` | path | `""` | Mutually exclusive with `password` |
| `auth.lockout.threshold` | int | `10` | Failed logins before an account locks |
| `auth.lockout.window` | duration | `15m` | Window those failures are counted over. At least `1s` |
| `auth.lockout.duration` | duration | `15m` | How long the lock lasts. At least `1s` |
| `auth.oidc[]` | array | `[]` | See [Authentication and SSO](Authentication-and-SSO#oidc) |
| `auth.oidc[].scopes` | list | `[]` | Scopes requested on top of `openid email profile` — e.g. `[groups]` for an IdP that sends the groups claim only when asked. File-only. See [Role mapping](Authentication-and-SSO#role-mapping) |

Independently of `auth.lockout`, login, registration and the OIDC callback are rate-limited per IP at **5 attempts / 15 minutes**. Rejected credentials on `/api/v1` have a budget of their own, **20 / 15 minutes** per IP. Neither limit is configurable.

### library

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `library.movie_path` | path | `/media/movies` | Movie library root |
| `library.series_path` | path | `/media/series` | TV library root |
| `library.music_path` | path | `/media/music` | Music library root. File-only. Earlier releases defaulted to `/data/music`. A config file that never named the root follows the new default: set it explicitly if your library is still there |
| `library.music_naming` | template | `{Artist}/{Album} ({Year})/{Disc}{Track:02} - {Title} [{BitDepth}bit-{SampleRate}kHz].{ext}` | Editable at runtime, on Settings → Library. Tokens: [Music and book naming](Quality-Profiles-and-Naming#music-and-book-naming) |
| `library.ebook_path` | path | `/media/books` | Ebook library root. File-only. Earlier releases defaulted to `/data/books` |
| `library.ebook_naming` | template | `{Author}/{Title} ({Year})` | Also `{Language}`, `{Series}`, `{Volume}`; the extension is appended. Editable at runtime, on Settings → Library. Tokens: [Music and book naming](Quality-Profiles-and-Naming#music-and-book-naming) |
| `library.book_series_naming` | template | `{Author}/{Series}/{Series} - Vol. {Volume:02}` | Ebook volumes of a book series; audiobooks keep `audiobook_naming`. Not `library.series_naming`, which is the TV template. Editable at runtime, on Settings → Library |
| `library.book_language` | string | `en` | ISO 639-1 language a new book prefers; picks the edition of each slot. Editable at runtime, on Settings → Library |
| `library.audiobook_path` | path | `/media/audiobooks` | Audiobook library root. File-only. Earlier releases defaulted to `/data/audiobooks` |
| `library.audiobook_naming` | template | `{Author}/{Title} ({Year})` | Folder only; chapter files keep their names. Editable at runtime, on Settings → Library |
| `library.download_path` | path | `/downloads` | Where Streamline reads finished torrents from. Combined with the torrent name: `<download_path>/<torrent.Name>`. Two torrents with the same name share that folder; an import only takes the files its own torrent lists |
| `library.movie_naming` | template | `{title} ({year}) {tmdb-{tmdb_id}}/{title} ({year}) [{quality}].{ext}` | See [Quality Profiles and Naming](Quality-Profiles-and-Naming#file-naming) |
| `library.series_naming` | template | `{title} ({year})/Season {season}/{title} - S{season:2}E{episode:2} - {episode_title} [{quality}].{ext}` | |
| `library.import_mode` | enum | `hardlink` | `hardlink` \| `copy` \| `move`. `move` also removes the torrent from its client once the import lands, since it can no longer seed. Music copies instead of hardlinking only under `library.music_tags.seeding: copy` (with tagging on), and instead of moving while `keep_torrent_seeding` is on: tags are written into the library copy, which must not be the file the torrent is seeding |
| `library.monitor_specials` | bool | `false` | Whether season 0 is monitored: on a show that arrives without a monitoring option (an import, an approved request), on a season 0 a refresh discovers, and under the *All episodes*, *Future* and *Missing* options, which only monitor specials when this is on. **Runtime-editable** |
| `library.music_monitored_types` | list | `[album, ep, single]` | Release types an artist monitored for *all* or *future* releases monitors: any of `album`, `ep`, `single`, `live`, `compilation`, `other`. The rest are added unmonitored. Applies when a policy is applied (add, refresh, monitor change); Settings → Music can re-apply it to existing artists. **Runtime-editable** |
| `library.probe.always_ask` | bool | `false` | Hold every import for manual approval instead of importing straight away. Needs no ffprobe. **Runtime-editable** |
| `library.music_tags.mode` | string | `import` | `off` never writes into a music file; `import` writes each file once, when it is imported (or adopted with tagging on); `managed` also rewrites files whenever the library's data for them changes, and undoes edits made elsewhere to the tags Streamline owns. **Runtime-editable** |
| `library.music_tags.seeding` | string | `defer` | What a hardlinked music import does while its torrent seeds. `defer` keeps the hardlink (one copy on disk) and tags the file once the torrent is removed from the client; `copy` imports a copy and tags it at once (two copies while seeding). A file a torrent still serves from its own path is never written either way. **Runtime-editable** |
| `library.music_tags.embed_art` | bool | `true` | Write the album cover into each file as its front cover. **Runtime-editable** |
| `library.music_tags.art_max_px` | int | `1000` | Longest edge of an embedded cover, 256 to 3000. **Runtime-editable** |
| `library.music_tags.sidecar_art` | bool | `true` | Write `cover.jpg` into each album folder and `folder.jpg` into each artist folder, never replacing one Streamline did not write. **Runtime-editable** |
| `library.music_tags.strip` | list | `[COMMENT, ENCODEDBY, URL, FILEWEBPAGE, AUDIOSOURCEWEBPAGE, PAYMENTWEBPAGE, PUBLISHERWEBPAGE]` | Tags removed from every file Streamline writes, by MusicBrainz Picard's names. An entry ending in `*` matches every tag starting with it. **Runtime-editable** |
| `library.music_tags.preserve` | list | `[REPLAYGAIN_*, R128_*, LYRICS, UNSYNCEDLYRICS, ACOUSTID_*, BPM, INITIALKEY]` | Tags never written or removed, even when Streamline manages them or `strip` names them. **Runtime-editable** |
| `library.music_editions.formats` | list | `[]` | Format families an album follows an edition of when nobody picked one, preferred first: any of `digital`, `cd`, `vinyl`, `cassette`. An edition is of a family when all its audio discs are. Empty leaves the pick to the release dates. A change re-fetches every album without files that follows the automatic pick; an album holding files keeps its edition. **Runtime-editable** |
| `library.music_editions.lyrics` | string | `uncensored` | Which of a censored and an uncensored edition an album follows when nobody picked one, read from the release's MusicBrainz disambiguation (`clean`, `cleaned`, `edited` or `censored`): `uncensored` ranks a censored edition after every other, `censored` before, `any` alike. Ranked before the formats and countries; an instrumental or karaoke edition always comes after a sung one. **Runtime-editable** |
| `library.music_editions.countries` | list | `[]` | MusicBrainz release countries, preferred first, ranked after the formats: two-letter codes, `XW` for worldwide, `XE` for Europe. **Runtime-editable** |
| `library.probe.min_duration_ratio` | float | `0.5` | Hold an import when the probed duration falls below this share of the expected runtime — the check for sample clips and truncated remuxes. A ratio, not a percentage: `0.5` is half. Greater than 0, at most 1. **Runtime-editable** |
| `library.no_match_cooldown` | duration | `6h` | Quiet period after a search finds nothing acceptable |
| `library.max_grab_failures` | int | `3` | Failed grabs in a row before the scheduled missing search, and for episodes, albums and books the RSS feeds too, stop trying an item. A successful grab resets the count, and a manual search or a manual run of the job ignores it |
| `library.keep_torrent_seeding` | bool | `true` | Leave torrents seeding after import. Ignored under `import_mode: move`, music aside (it is copied, and its torrent left, while this is on): a moved torrent has nothing left to seed, so it is removed from the client, with any files the import left behind, as soon as its record imports |
| `library.convert_wav` | bool | `true` | Convert WAV files to FLAC when a music download or upload is imported. Needs `ffmpeg` and `ffprobe` found and `ffmpeg.enabled`; without them, or with this off, a WAV release is rejected at search. **Runtime-editable** |
| `library.import_max_attempts` | int | `3` | Import retries before giving up |
| `library.allowed_download_roots` | []path | `[]` | If non-empty, a torrent's save path must sit under one of these or import is refused. Security fence — empty disables the check |
| `library.drift_grace_ticks` | int | `3` | Consecutive `drift_check` ticks a file may be gone before it counts as missing from disk (1–20). At the default 15m interval, 3 ticks ≈ 45 minutes of tolerance for a flaky mount |
| `library.missing_file_redownload_after` | duration or `off` | `168h` | How long a file missing from disk keeps its record and its title's status before the title goes back to wanted. `0` is immediately and `off` is never. A value that cannot be read counts as never, and so does a boolean, which is what Helm turns an unquoted `off` into |

#### Import verification

When ffprobe is available (see [`ffmpeg`](#ffmpeg)), Streamline checks a finished
download against what the release claimed *before* moving anything into the
library. A file that fails is not imported and not discarded: the record moves
to `held` and waits for you in Activity → Queue, with one reason per failed
check.

| Check | Holds when |
| --- | --- |
| `corrupt` | ffprobe cannot read the file (reported alone — nothing else is knowable) |
| `resolution` | The probed resolution is *below* what the release name claimed. Either dimension can reach a class, so a 1920×800 scope film, a 1440×1080 4:3 film and a 1780×960 encode cropped on every side all count as 1080p. Higher than claimed never holds |
| `duration` | Probed duration is under `library.probe.min_duration_ratio` × the title's runtime. Skipped when the runtime is unknown |
| `codec` | The profile's `allowed_codecs` is non-empty and the probed video codec is not in it |
| `always_ask` | `library.probe.always_ask` is on and nothing else objected. Music and book imports too; a discography pack is held once, before any album |

Music and book downloads have checks of their own: `tier` (an album's measured tier is one its profile does not tick — a "FLAC" that is a lossy transcode), `album` (the files are tagged as another album), `track` (a file's title differs from its track or the file fits no track, such as another edition's bonus track; in a discography pack only when at least half the release's titles agree), `missing` (the import would leave some of the album's tracks empty), `folder` (a discography pack's folder names no album of the artist, or two name one), `format` (an audiobook mostly in an unticked format), `bitrate` (an audiobook under the profile's `min_bitrate`) and `metadata` (a book Hardcover has not delivered the details of yet, such as a series placeholder, which would otherwise be filed under a wrong name). See [Music and Books](Music-and-Books#searching-and-grabbing).

A season pack is verified whole: any bad file holds the entire pack before any
file is moved. Resolve a hold from the UI, or with
`POST /api/v1/downloads/{id}/resolve` — see
[REST API](REST-API#resolving-a-held-download).

With ffmpeg disabled or the binary missing, every check in the table but
`always_ask` is skipped, and so are `tier` and `bitrate`. The other music and
book checks read tags, names and metadata, and still hold.

### schedules

All values are Go duration strings of at least `10s`; a shorter, zero or negative one is refused when the config loads. Every job is pausable and runnable on demand, and [most intervals](Scheduled-Jobs#driving-them) are runtime-editable — see [Scheduled Jobs](Scheduled-Jobs).

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `schedules.download_monitor` | duration | `30s` | |
| `schedules.import_scan` | duration | `60s` | |
| `schedules.movie_rss_sync` | duration | `15m` | |
| `schedules.tv_rss_sync` | duration | `15m` | |
| `schedules.movie_missing_search` | duration | `12h` | |
| `schedules.tv_missing_search` | duration | `12h` | |
| `schedules.music_missing_search` | duration | `12h` | |
| `schedules.book_missing_search` | duration | `12h` | |
| `schedules.media_probe` | duration | `15m` | |
| `schedules.movie_orphan_scan` | duration | `6h` | |
| `schedules.tv_orphan_scan` | duration | `6h` | |
| `schedules.drift_check` | duration | `15m` | |
| `schedules.cleanup` | duration | `24h` | |
| `schedules.movie_metadata_refresh` | duration | `24h` | |
| `schedules.tv_metadata_refresh` | duration | `24h` | |
| `schedules.music_metadata_refresh` | duration | `24h` | |
| `schedules.book_metadata_refresh` | duration | `24h` | |
| `schedules.file_selection` | duration | `30s` | |
| `schedules.music_tag_sync` | duration | `30m` | The music tag writer: writes every file waiting for its tags, and retries the ones waiting on a torrent |
| `schedules.database_backup` | duration | `24h` | Backs the database up into `<data_dir>/backups`; see [`backup`](#backup) |
| `schedules.cardigann_update` | duration | `24h` | Built-in indexer definition update |

**Deprecated aliases**, still honoured with a warning at boot: `rss_sync` (→ `movie_rss_sync`), `orphan_scan` (→ both the `movie_*` and `tv_*` keys), `missing_search` and `metadata_refresh` (each → the `movie_*`, `tv_*`, `music_*` and `book_*` keys).

### metadata

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `metadata.tmdb_api_key` | string | `""` | **Required for movies.** No key, no movie search |
| `metadata.tvdb_api_key` | string | `""` | **Required for TV.** |
| `metadata.hardcover_api_key` | string | `""` | **Required for books.** Settable in Settings → Metadata (write-only, restart required) |
| `metadata.language` | BCP-47 | `en` | Empty lets the provider pick its own default |
| `metadata.tmdb_region` | ISO 3166-1 α-2 | `FR` | Uppercase. Drives which country's digital release dates feed the calendar and whose age rating a movie or series shows — set it to yours |
| `metadata.musicbrainz_url` | URL | `https://musicbrainz.org` | The MusicBrainz server root, without `/ws/2`. Point it at a [self-hosted mirror](https://musicbrainz.org/doc/MusicBrainz_Server/Setup) (e.g. `http://musicbrainz:5000`) to stop sharing musicbrainz.org's load shedding. Settable in Settings → Metadata, restart required |
| `metadata.musicbrainz_interval` | duration | `1s` | Least time between two MusicBrainz calls; background work (filling in tracks and credits) keeps twice that. `1s` is what musicbrainz.org allows; lower it, or set `0s` for no limit, **only** against your own mirror. Settable in Settings → Metadata, restart required |

All three API keys have `_file` twins.

### ffmpeg

The FFmpeg suite, two binaries that are each optional on their own. `ffprobe` backs the media probe: technical details (resolution, codecs, duration, bitrate, stream languages) read from your files and shown as `media_info` on movies and episodes. It also backs [import verification](#import-verification) and measured music and audiobook quality. `ffmpeg` backs the [transcoder](#transcoding). See [REST API](REST-API#media-probe) and [Optional: ffmpeg and ffprobe](Installation#optional-ffmpeg-and-ffprobe).

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `ffmpeg.enabled` | bool | `true` | `false` turns off everything both binaries back: probing, import verification and transcoding. **Runtime-editable** |
| `ffmpeg.path` | path | `""` | A **directory** holding the `ffmpeg`/`ffprobe` binaries — not a binary path. Empty resolves via `$PATH`. Read once at boot; changing it needs a restart |

Missing binaries (or `enabled: false`) degrade gracefully — imports and library scans still work, just without `media_info`. Nothing errors at boot. `GET /api/v1/system/info` surfaces `ffmpeg_warn: true` when probing is enabled but `ffprobe` wasn't found. A missing `ffmpeg` raises no `ffmpeg_warn`; see below. The official Docker image ships both binaries, so either case only bites custom builds or a `path` misconfiguration.

`ffmpeg.path` also supplies the binary the [transcoder](#transcoding) runs. Both binaries are resolved out of that one directory, so there is no separate `ffmpeg_path` to set — and `ffprobe` being found does not prove `ffmpeg` is: `GET /api/v1/config/ffmpeg` reports a `version` field only when `ffmpeg -version` actually answers.

### transcoding

Background re-encoding of imported media. The *rules* live on each quality profile (`quality_profiles[].transcode`, below); this block is only the master switch and the budget. Off by default.

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `transcoding.enabled` | bool | `false` | Master switch. While off nothing is claimed and every `/api/v1/transcoding/*` endpoint answers `409`. **Runtime-editable** |
| `transcoding.max_concurrent` | int | `1` | 1–8. How many encodes run at once. **Runtime-editable** |
| `transcoding.max_failures` | int | `3` | 1–10. Attempts a job gets before it parks as `failed`. A retry from the queue resets the counter. **Runtime-editable** |
| `transcoding.hw_accel` | string | `auto` | `auto`, `none` or `vaapi`. `auto` probes `hw_device` once and uses VAAPI when the probe passes and the policy's `to.video_codec` has a VAAPI encoder, software otherwise, decided per job; `none` forces software; `vaapi` requires the hardware — where `auto` would fall back, `vaapi` puts the job back on the queue for an hour instead (no attempt spent) and probes the device again on the next job, so a failed probe never silently turns into a CPU encode. Needs an ffmpeg built with libva: the default image has none, see [Hardware encoding](Installation#hardware-encoding-vaapi). Changing it re-probes on the next job. **Runtime-editable** |
| `transcoding.hw_device` | string | `/dev/dri/renderD128` | The render node VAAPI opens. Must be passed into a container and be writable by the process (the host's `render` group). Changing it re-probes on the next job. **Runtime-editable** |
| `transcoding.defer_seeding` | bool | `false` | Defer a transcoding job while the torrent that produced its file is still downloading or seeding in its download client. A file with no download record, or whose torrent has stopped seeding or left the client, is encoded right away. **Runtime-editable** |
| `transcoding.verify.max_size_percent` | int | `100` | 0–200. Reject a transcode whose output exceeds this share of the source size. Remuxes are exempt. `0` disables. **Runtime-editable** |
| `transcoding.verify.min_size_percent` | int | `5` | 0–100. Reject any output under this share of the source — a dropped stream or a truncated encode. `0` disables. Must stay below `max_size_percent`. **Runtime-editable** |
| `transcoding.verify.health_check` | bool | `false` | Fully decode the output before the swap. One extra decode pass per job. **Runtime-editable** |
| `transcoding.verify.min_vmaf` | int | `0` | 0–100. Reject a transcode whose mean VMAF over three 60 s windows falls below this. Needs an ffmpeg built with libvmaf; skipped with a log line otherwise. `0` disables. **Runtime-editable** |

A rejected encode lands on the queue as `rejected` with both sizes and the check that condemned it, and the original file is untouched. It is never retried on its own — the same encode gives the same file — and the scan skips it; **Retry** on the Transcoding page asks again after the band or the policy has changed.

None of these keys is read at boot, so a change needs no restart: `enabled` and `max_concurrent` are read at every worker tick, and `max_failures` when a job fails. Turning `enabled` off does not interrupt an encode already running; it stops the next one from starting. `hw_accel` and `hw_device` are probed the first time a job needs them and the result is kept until either key changes, so a fixed device passthrough takes effect on the next job with no restart — except under `hw_accel: vaapi`, where a job held back for the missing hardware also drops that result, so a device that comes back is picked up on the next job. The view reports `hw_status` (`off`, `ready` or `unavailable`) and, when unavailable, `hw_reason` with the probe's error.

The worker needs both binaries: `ffprobe` reads every source and checks every output, `ffmpeg` encodes. With `ffmpeg.enabled: false`, or with either one missing, the worker stays idle and **Scan library** refuses with a `409` rather than queueing rows nothing would ever drain. The official Docker image ships both binaries.

### log

Two independent loggers: `log.app` (application) and `log.http` (access log).

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `log.app.enabled` | bool | `true` | |
| `log.app.level` | enum | `info` | `debug` \| `info` \| `warn` \| `error` |
| `log.app.format` | enum | `text` | `text` \| `json` |
| `log.app.output` | string | `stderr` | `stderr`, an absolute path, or a path relative to `data_dir` |
| `log.http.enabled` | bool | `true` | |
| `log.http.format` | enum | `json` | `json` \| `combined` (combined uses RFC3339 timestamps, not the Apache format) |
| `log.http.output` | string | `stderr` | As above |

Both take a `rotate` block, applied when output is a file path:

| Key | Default |
| --- | --- |
| `rotate.max_size_mb` | `100` |
| `rotate.max_backups` | `5` |
| `rotate.max_age_days` | `30` |
| `rotate.compress` | `true` |

### otel

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `otel.endpoint` | string | `""` | OTLP endpoint. Empty disables export entirely |
| `otel.insecure` | bool | `false` | Send OTLP over plaintext HTTP. Required for an `http://` collector |
| `otel.sample_ratio` | number | `0.05` | Head sampling rate for root spans, `0`–`1`. Ignored when `OTEL_TRACES_SAMPLER` is set |
| `otel.environment` | string | `""` | Fills the `deployment.environment` resource attribute (e.g. `prod`, `staging`) |

The OTel SDK defaults to HTTPS. Set `otel.insecure: true` for a plaintext collector — `OTEL_EXPORTER_OTLP_INSECURE=true` still works and does the same thing. See [Observability and Logging](Observability-and-Logging).

`log.app.enabled: false` turns off the stderr log sink only. Traces, metrics and OTLP-exported logs keep flowing as long as `otel.endpoint` is set.

### smtp

File-only and read at startup: it is not reachable through the settings API, and changing it needs a restart. It powers [Send to Kindle](Send-to-Kindle); with `smtp.host` empty the feature is off.

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `smtp.host` | string | `""` | Mail server. Empty turns sending off |
| `smtp.port` | int | `587` | Use `465` with `tls: implicit` |
| `smtp.tls` | string | `starttls` | `starttls`, `implicit` or `none`. `none` is accepted only for a loopback host, so credentials never cross a network in clear. `starttls` fails if the server does not offer it |
| `smtp.username` | string | `""` | Login, when the server requires one |
| `smtp.password` | string | `""` | Excluded with `password_file` |
| `smtp.password_file` | string | `""` | Path to a file holding the password. Excluded with `password` |
| `smtp.from` | string | `""` | Sender address. Required when `host` is set; it is the address you approve on Amazon's side |
| `smtp.max_message_size_mb` | int | `25` | Raw attachment bytes per email, before base64 (1-65535) |

### events

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `events.retention` | duration | `2160h` | 90 days. How long activity events are kept. At least `1s`: zero is refused, it does not mean "keep forever" |

### backup

Database backups under `<data_dir>/backups` — see [Backups](GitOps-and-Kubernetes#backups). File-only.

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `backup.pre_migration` | bool | `true` | Back up the database at boot before applying pending migrations, and refuse to migrate when the backup fails. Turn off only for a database too large to copy on every upgrade |
| `backup.retention.scheduled` | int | `7` | Backups the `database-backup` job keeps, newest first. `0` keeps every one |
| `backup.retention.pre_migration` | int | `5` | Pre-migration backups kept. `0` keeps every one |
| `backup.retention.manual` | int | `10` | Manual backups kept, whether made in **Settings → Backups** or with `streamline backup`. `0` keeps every one |

A database replaced by `streamline restore` is kept as a `pre-restore` backup and never pruned.

### extensions

WebAssembly [extensions](Extensions). File-only to write by hand; also editable through `/api/v1/extensions` unless `read_only`. An API change applies at once; a file edit is read at the next start.

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `extensions[]` | array | `[]` | |

Per entry:

| Field | Required | Notes |
| --- | --- | --- |
| `name` | ✅ | Unique key, `^[a-z0-9][a-z0-9-]{0,31}$`; must equal the name inside the module |
| `source` | ✅ | An `https://` URL or an absolute path to a `.wasm` file |
| `sha256` | with a URL | The module's hex SHA-256; the download is refused when it differs |
| `enabled` | | `false` stops it and keeps the entry |
| `grants.mounts[]`, `grants.views[]`, `grants.services[]`, `grants.folders[]` | | What the module may use; must hold everything its manifest asks for, or it stays in `needs_approval`. See [Approving permissions](Extensions#approving-permissions), and read the warning there before granting the `ffmpeg` service |
| `hosts[]`, `store_bytes`, `settings`, `secret_files` | | File-only: the servers it may call, the size of its store folder, and the values and secrets handed to it. See [Adding an extension](Extensions#adding-an-extension) |

### media_server

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `media_server.plex_client_id` | string | *generated* | `X-Plex-Client-Identifier` |
| `media_server.servers[]` | array | `[]` | |

Per entry:

| Field | Required | Notes |
| --- | --- | --- |
| `name` | ✅ | Unique key; the API addresses servers by it |
| `server_type` | ✅ | `plex` \| `jellyfin` \| `emby` |
| `host` | ✅ | Base URL |
| `api_key` / `api_key_file` | | Plex uses the PIN flow instead |
| `enabled` | | |
| `library_section` | | Plex section key holding movies |
| `library_section_tv` | | Plex section key holding TV |
| `path_mappings[]` | | `{from, to}`: `from` a folder as Streamline sees it (absolute), `to` the same folder as the server sees it (absolute; a Windows path such as `D:\Movies` is accepted). First matching prefix wins |

Streamline asks a server to rescan only the folders a change touched, collecting changes for 30 seconds into one request. Each folder goes through `path_mappings` first; if one still lies outside every library the server reports, that request rescans the whole library instead (for Plex the configured section, else every section). A server with no library of the kind changed — no music library on a Plex that only holds films and series — is left alone. In Docker or Kubernetes the server usually sees the library elsewhere (Streamline's `/srv/streamline/movies` is Plex's `/data/movies`), so add a mapping per library root — see [Path mappings](First-Run-Setup#path-mappings).

Both section keys are Plex-only. Leave them unset and Streamline looks the section up by matching the folder (or, for a whole-library rescan, the mapped library root) against the paths Plex reports. When even that misses, Streamline falls back to rescanning **every** section: set the two keys to scope it. Settings → Media servers lists the available sections (`POST /api/v1/media-servers/discover`).

### download

Governs [selective file download](First-Run-Setup#selective-file-download) — grabbing an episode-scoped pack downloads only the files that episode needs, and an album or discography pack only the tracks and folders it is for — and the [free-space check](First-Run-Setup#free-space-check) on every grab.

| Key | Type | Default | Notes |
| --- | --- | --- | --- |
| `download.selective_files` | bool | `true` | Off is bit-for-bit the whole-torrent grab, and the rollback path. **Runtime-editable** |
| `download.selection_grace` | duration | `10m` | How long a magnet-sourced selection may sit unresolved before giving up and downloading the release whole |
| `download.space_check` | bool | `true` | Refuse a grab that would not fit on the download client's disk once its active downloads finish. **Runtime-editable** |
| `download.space_reserve_gb` | int (0–255) | `10` | Gigabytes (10^9 bytes) the space check always leaves free on the download disk, for grabs and uploads. **Runtime-editable** |
| `download.stall_timeout` | duration (at least `1h`) or `off` | `off` (`6h` in a new install's file) | How long a download an automatic search picked can receive nothing before its release is [blocked and replaced](Activity-and-Calendar#stalled-downloads). A file that does not name it means `off`; the file `config init`, a first start and the NixOS module write says `6h`. **Runtime-editable** |
| `download.path_mappings` | list of `{from, to}` | `[]` | Translates a save path your download client reports into one Streamline can open. First matching prefix wins. Both sides must be absolute. **Runtime-editable** |

#### Path mappings

Streamline never tells your download client where to save — it sets the torrent's category to `streamline` and nothing else. Where the files land is decided by that category's save path in the client, and Streamline expects to find them at `library.download_path/<torrent name>`.

That works as long as both processes see the same files at the same path. In Docker or Kubernetes they often don't: if qBittorrent mounts your media volume at `/data` and Streamline mounts it at `/srv`, every path qBittorrent reports is meaningless to Streamline. `path_mappings` closes that gap:

```yaml
download:
  path_mappings:
    - from: /data      # what the download client calls it
      to: /srv         # what Streamline calls it
```

This is only consulted when a torrent is **not** where Streamline expected it — a normal grab whose files land under `library.download_path` never needs it. When a finished download is not there, Streamline tries the save path the client reports, through these mappings, before it imports; a download found at neither is held rather than imported. This applies both to downloads Streamline grabbed and to torrents it adopts. See [Troubleshooting](Troubleshooting#a-finished-download-is-held-with-location).

### download_clients

| Field | Required | Notes |
| --- | --- | --- |
| `name` | ✅ | |
| `client_type` | ✅ | `qbittorrent` \| `transmission` \| `deluge` \| `builtin` |
| `host`, `port`, `auth_method` | ✅ unless `builtin` | `auth_method`: `password` \| `api_key` |
| `username`, `password`/`password_file`, `api_key`/`api_key_file` | | Per `auth_method` |
| `use_ssl` | | |
| `priority` | | 0–255. Every grab goes to the enabled client with the highest value (the first in the file on a tie); no other client is tried when it refuses |
| `enabled` | | |

Built-in engine only (ignored for external clients):

| Field | Required | Notes |
| --- | --- | --- |
| `download_dir` | ✅ for `builtin` | Where the engine writes |
| `listen_port` | | Incoming BitTorrent port. Overridden by [`torrent_listen_port`](#torrent_listen_port) when that is set — required if your VPN assigns a forwarded port per session, since such a port can't live in a file |
| `max_upload_kbps`, `max_download_kbps` | | `0` = unlimited |
| `max_peers_per_torrent` | | Peer connections per torrent. `0` = the default, **15**. Each connection costs about 160 KB of memory, and up to about 420 KB while seeding, so raise this only on a machine with memory to spare: ten torrents at 100 peers is about 1,000 connections |
| `max_unverified_mb` | | MiB of downloaded data not yet hash-checked. `0` = the default, **16**. It applies to each torrent separately and is counted in whole pieces, so a release with 16 MiB pieces fills the default on its own and then downloads one piece at a time. Raise it if large releases download slowly. It costs disk cache rather than process memory |
| `max_torrents` | | Torrents the engine holds at once. `0` = the default, **500**. Lowering it below what the engine already holds **removes the excess**: see below |
| `max_active_downloads` | | Torrents that download at once. `0` = the default, **20**. The others wait, first added first started, and start as slots free up: see below |
| `seed_ratio` | | Stop seeding at this ratio. Uploaded bytes are persisted per torrent and accumulate across restarts, so a restart doesn't hand a torrent back its ratio |
| `seed_time` | | Stop seeding after this duration, measured from the persisted completion time |
| `disable_dht` | | Turns off the distributed hash table. **Recommended on a small machine.** DHT keeps a routing table warm and answers queries from the wider network continuously, whether or not you are downloading — none of which an indexer-driven setup needs, since every torrent here arrives from a tracker that already knows its peers. Left on it costs memory and a steady trickle of background traffic for nothing. Turn it off unless you add magnets by hand and rely on public swarms to find them |
| `bind_interface` | | Bind to one interface — useful for a VPN tunnel |

`max_peers_per_torrent`, `max_unverified_mb`, `max_torrents` and `max_active_downloads` are read when the engine starts, so a change takes a restart, like every other built-in setting. The defaults of the first three keep the engine inside a 256 MB machine.

Once `seed_ratio` or `seed_time` is reached, the built-in engine stops uploading and streamline then removes that torrent **and deletes its files** — but only when the download was already imported into your library, which is the point at which the download copy is a second copy of a file you already have. A torrent still waiting on you (a held import, an adoption proposal) or one streamline never grabbed is left alone, and external clients keep their own ratio handling and their own files.

The engine holds at most `max_torrents` torrents (**500** by default):

- A grab that finds it full removes one imported torrent **and deletes its download copy** to make room (the library's own file stays): the one imported longest ago, and among torrents imported the same day the one with the highest ratio. Torrents still downloading, importing, held or added by hand are never removed this way; when nothing else is left the grab is refused with a message saying so. A torrent added by hand on the Torrents page is always refused at the limit.
- If you lower `max_torrents` below what it holds, the first `download-monitor` run after the restart that applies it (every 30 s by default, once every torrent is loaded again) removes the excess, in the same order and with the same exceptions. With too few imported torrents to remove, the engine stays over the limit and refuses grabs until the others finish and are imported. Check the number before you restart: `50` for `500` removes up to 450 seeding torrents.

A torrent waiting for one of the `max_active_downloads` slots shows as **Queued**, and is never counted as stalled. A torrent that has its files and only seeds takes no slot. Neither does one that has received nothing for a minute, so releases nobody seeds do not block the others; it stays connected, and waits its turn again if data comes back while every slot is taken. The queue is rebuilt at each start.

The built-in engine treats what a release names as untrusted:

- When a torrent is removed with its files and the files cannot be deleted (permissions, a storage hiccup), the torrent still leaves the engine and Streamline keeps trying: every minute and at each start, until the files are gone. The **Torrents** page shows a banner while any are left, with each folder and the last error. If the same release is grabbed again in the meantime, it takes the files over and nothing is deleted.
- It won't announce to a tracker, fetch a webseed or pull metadata from an address on the machine itself (loopback), on its link (link-local, which includes the `169.254.169.254` cloud metadata endpoint), or a multicast one. Private LAN addresses are fine, so a tracker on your homelab still works. Peer addresses and DHT nodes embedded in a magnet are ignored; the trackers and DHT find the swarm.
- It refuses a torrent whose name is empty, `.`, `..`, `.streamline-session`, contains a path separator, or is already used by another torrent it holds. Any of those would land on data that isn't the torrent's. It also refuses a torrent whose name is already on disk with files of different sizes, or with a half-finished `.part` download it doesn't own: that is another release's data. Re-adding the same torrent over its own complete files is fine.

### indexers

| Field | Required | Notes |
| --- | --- | --- |
| `name` | ✅ | |
| `protocol` | ✅ | `torznab` \| `prowlarr` \| `cardigann`. A `prowlarr` entry is searched but has no feed, so [RSS sync](Scheduled-Jobs#rss-sync-vs-missing-search) skips it |
| `host`, `port` | ✅ for `torznab` and `prowlarr` | |
| `path` | | Torznab endpoint path |
| `api_key` / `api_key_file` | ✅ for `torznab` and `prowlarr` | |
| `use_ssl` | | |
| `priority` | | 0–255, the higher the more preferred, as for a download client. Every enabled indexer is still asked. The priority decides between equals: the feeds read the higher-priority indexer first, a release two indexers both list is grabbed through the higher-priority one, and between two releases your profile scores alike the higher-priority indexer's is taken before the better-seeded one. It never buys a worse release: the score comes first |
| `enabled` | | |
| `private` | | Default `false`. Marks the tracker as private (invite-only, ratio-tracked); manual search shows it on every release from this indexer. A Torznab feed carries no such flag, so this is your word for it. On a Prowlarr entry it applies to every tracker behind it |
| `cardigann` | ✅ for `cardigann` | See below |

#### Built-in indexers (`protocol: cardigann`)

Streamline runs the tracker definitions Prowlarr and Jackett use itself, without Prowlarr or Jackett. It reads them from [Prowlarr/Indexers](https://github.com/Prowlarr/Indexers) on GitHub when it starts and every day after, so the server needs to reach `api.github.com` and `codeload.github.com`. The easy way to add one is Settings → Indexers → **Add built-in**: search the catalog, pick a tracker, fill in the form generated from its settings. Saving it pins the indexer to the Prowlarr/Indexers commit it was read at, and keeps that version of the definition in the data directory (`<data_dir>/cardigann/`), so the indexer keeps working the same way whether or not GitHub can be reached, until it moves to a newer version (see **Definition updates** below). On a fresh data directory, the pinned version is read from GitHub again the first time it is needed. In this file it looks like this:

| Field | Required | Notes |
| --- | --- | --- |
| `definition` | ✅ | The definition's file name in [Prowlarr/Indexers](https://github.com/Prowlarr/Indexers/tree/master/definitions) (`v12`, else `v11`) without `.yml` — `yts`, `nyaasi`, `thepiratebay` |
| `commit` | | The Prowlarr/Indexers commit the definition is read at. Settings → Indexers writes it for you; left out, the next definition update sets the latest one |
| `site` | | One of the definition's own links, when the first one is blocked or slow for you |
| `settings` | | The definition's settings by name. One you leave out takes its default; a checkbox is `"true"` or `"false"`, a select one of its option keys |
| `proxy` | | An `http://`, `https://` or `socks5://` proxy the tracker's requests go through — and the challenge solver's browser too (see below). A proxy that decrypts HTTPS sees your tracker credentials |

```yaml
indexers:
  - name: YTS
    protocol: cardigann
    enabled: true
    cardigann:
      definition: yts
      commit: 8b78ad64e4d1dfc531af697c236d570f77c1a22c
  - name: Nyaa
    protocol: cardigann
    enabled: true
    cardigann:
      definition: nyaasi
      settings:
        filter-id: "2"     # trusted uploads only
  - name: C411
    protocol: cardigann
    enabled: true
    cardigann:
      definition: c411
      settings:
        apikey_file: /etc/streamline/secrets/c411-apikey
```

**Settings from a file.** Any setting can be read from a file instead, like every other `*_file` secret: name it with `_file` after it (`apikey_file`, `password_file`) and give the file's path. The file's contents, trimmed, become the setting's value; Streamline reads it at start and refuses to start when it cannot. A setting is given one way or the other, never both; an empty path counts as not set. A `_file` setting can only be written in this file — the API refuses one, refuses a new value for a setting a file holds, and refuses to change the indexer's definition, or to move its `site`, its API host (an `apiurl` setting) or its `proxy` while a file holds one of its secrets (change those here too). The edit form shows a setting read from a file as its path.

Private trackers work too: give the definition's settings — usually `username` and `password`, sometimes a `cookie`, an API key or a passkey — and Streamline logs in when it needs to, keeps the session for 30 days and logs in again when the tracker says it expired. A login the tracker refuses is retried with a growing delay (one minute, then five, up to a day), so a wrong password cannot get your account banned; fix the settings and use **Log in** on the indexer's card to try at once. A tracker whose login form shows an image captcha is logged in from that card too: Streamline shows the captcha and you type it. A site behind a browser challenge (Cloudflare, DDoS-Guard) needs a challenge solver: run [trawl](https://github.com/germondai/trawl), [FlareSolverr](https://github.com/FlareSolverr/FlareSolverr) or Byparr and point `cardigann.solver_url` at it. When a tracker answers with a challenge page, Streamline has the solver open it in a real browser and reuses the cookies and browser identity it got through with until they expire. A clearance is only good for the address that earned it, so the solver must reach the internet from the same address as Streamline; if Streamline's tracker traffic leaves through a VPN, give the indexer that VPN's proxy as `proxy` — the solver is told to use it too.

| `cardigann.*` | Default | Notes |
| --- | --- | --- |
| `solver_url` | empty | FlareSolverr-compatible service, e.g. `http://trawl:8191`. Empty: a challenged search fails and says so |
| `solver_timeout` | `60s` | How long one solve may take |

**Definition updates.** The `cardigann-update` [scheduled job](Scheduled-Jobs) reads Prowlarr's latest definitions every day and moves each of your built-in indexers to the new version of its own, so a tracker that moved to a new domain keeps working. An update that would send one of your configured trackers to other domains, change how it logs in, or drop a setting you have set, is not applied by itself: Settings → Indexers shows it with the exact change, and you approve it or keep the version you have. Approving takes a dropped setting out of the indexer. A version you turn down is not offered again until Streamline restarts. A definition Prowlarr removes leaves your indexer on the version it has.

**Read-only configuration.** With `read_only: true` Streamline cannot write the file, so every update waits under Settings → Indexers: **Copy commit** puts the new version's commit on your clipboard, to set as the indexer's `commit` in your config, where you also remove what the update is listed as dropping, and redeploy. Adding one still works from the UI: **Add built-in** opens the usual form, and **Show YAML** turns what you filled in into the entry to paste under `indexers:`, pinned to the catalog's commit, with only the settings you changed. Secrets are written in it as you typed them; move each to a file with `<setting>_file` before the entry goes into git.

Streamline checks an indexer's definition when it loads (regexes compile, templates parse, settings and site match it); one that does not hold up logs a warning and stays unused, and the rest of Streamline starts as usual.

### quality_profiles

| Field | Required | Notes |
| --- | --- | --- |
| `name` | ✅ | Referenced by `movie_quality_default_profile`, `series_quality_default_profile` and per-title |
| `preferred_resolution` | ✅ | `720p` \| `1080p` \| `2160p` — hard ceiling of the accepted band |
| `min_resolution` | ✅ | Same set — hard floor |
| `upgrade_allowed` | | Whether a file already on disk can be replaced by a higher-scoring release. See [Quality Profiles and Naming](Quality-Profiles-and-Naming) |
| `allowed_codecs` | | ffprobe codec names (`hevc`, `av1`, `h264`, `vp9`, `mpeg2video`). Empty — the default — means any codec. A finished download whose video codec isn't listed is [held](#import-verification) for a decision rather than imported |
| `formats` | | `[{name, score}]` — custom formats (built-in or `custom_formats`) scored for this profile. See [Quality Profiles and Custom Formats](Quality-Profiles-and-Custom-Formats) |
| `min_score` | | Minimum total matched-format score a release needs to be grabbed. Default `0` |
| `upgrade_until_score` | | Stop upgrading once the current file's score reaches this value. `0` (default) means no cap |
| `transcode` | | Post-import re-encode rules for files on this profile. Absent — the default — means they are never re-encoded. Needs `transcoding.enabled`. Full reference: [Quality Profiles and Custom Formats](Quality-Profiles-and-Custom-Formats#transcoding-a-profiles-files) |

`transcode` is a nested `{if, to}` block:

| Field | Required | Notes |
| --- | --- | --- |
| `if.video_codecs` | | Codecs considered acceptable: `h264` `hevc` `av1` `vp9` `mpeg4` `mpeg2video` `vc1`. Empty means any |
| `if.containers` | | Containers considered acceptable: `mkv` `mp4` `avi` `mov` `ts` `m2ts` `webm` `wmv`. Empty means any |
| `if.max_video_bitrate` | | Ceiling as an ffmpeg-style rate — `8M`, `4500k`. Empty means no bitrate rule. Read off the video stream where the file records one, and otherwise off the **container's total bitrate**, which includes every audio track — mkv rarely records a per-stream rate, so that fallback is the usual case. Leave headroom for the audio, or files whose video is already under the ceiling get queued |
| `if.min_video_bitrate` | | Floor as an ffmpeg-style rate — `2M`, `1500k`. A source below it is exempt from the **codec** rule only: the ceiling and the container rule still apply. Constant-quality encoding is bitrate-blind, so re-encoding an already-lean h264 file usually makes it bigger — this is how you say "leave those alone". Read off the same figure as the ceiling, so on mkv it is the container total and the floor wants headroom too. Must be below `if.max_video_bitrate` when both are set. Empty means no floor |
| `to.container` | ✅ | `mkv` \| `mp4`. **mp4 keeps video and audio only** — subtitle streams and font attachments are dropped, because mp4 cannot carry SRT/ASS/PGS or attachments at all. `mkv` keeps everything |
| `to.video_codec` | ✅ | `h264` \| `hevc` \| `av1` |
| `to.crf` | | 0–51, lower is bigger and better. `0` (or omitted) leaves `-crf` out, so the encoder's default applies — libx264 23, libx265 28, libsvtav1 35 |
| `to.preset` | ✅ | `ultrafast` … `veryslow` — the usual x264/x265 ladder |
| `to.audio_codec` | ✅ | `aac` \| `opus` \| `ac3` \| `flac`. Applied only to tracks not covered by `audio_passthrough` |
| `to.audio_passthrough` | | Source audio codecs copied rather than re-encoded. Empty applies the built-in list: `truehd eac3 ac3 dts aac opus flac` |

A file failing **any** `if` rule is queued. HDR and Dolby Vision video is exempt from the codec and bitrate rules — it is never re-encoded — but a container remux still applies to it.

**The destination has to satisfy the test.** A `to.video_codec` missing from a non-empty `if.video_codecs`, or a `to.container` missing from a non-empty `if.containers`, is refused at load with a message naming both keys: the encode would land, the next pass would read its own output as non-compliant, and the file would be re-encoded forever with every job reporting success. The one loop that cannot be caught this way is a `crf` output that comes out above `max_video_bitrate` — set the ceiling with headroom, not at the rate you are aiming for.

**Do not combine a `transcode` block with a `formats` entry that scores a `size` condition's `min_gb` positively.** A transcode's whole point is a smaller file, and the row is re-probed from the encode — so the shrunk file scores below the release that produced it and looks upgradable to the RSS feed forever after.

One profile named `default` (1080p/1080p, upgrades allowed, no formats) ships out of the box.

> [!IMPORTANT]
> With *no* quality profiles configured at all, every release is rejected. Grabbing at an unknown quality bar is treated as worse than grabbing nothing.

### custom_formats

| Field | Required | Notes |
| --- | --- | --- |
| `name` | ✅ | Must not collide with a built-in format name |
| `description` | | Optional free text, shown on the format's row and as a hint wherever it's scored. No effect on matching |
| `conditions` | ✅ | At least one `{type, ...}` condition. Full type reference and matching semantics: [Quality Profiles and Custom Formats](Quality-Profiles-and-Custom-Formats) |

Ten formats (x265, x264, av1, remux, hdr, resolution tiers, multi-audio, dubbed) ship compiled into the binary and need no config entry — `custom_formats` is only for your own. They all *describe* a release and none of them judges one: group blocklists and rip-source opinions are preference, so they're yours to write here rather than ours to ship.
