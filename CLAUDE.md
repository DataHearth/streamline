# Streamline

Unified media management platform replacing the *arr stack (Radarr, Sonarr, Lidarr, Readarr) and Seerr.
Single self-hosted binary with a slick web UI, REST API for mobile developers, multi-user support with SSO, built-in request system, and automatic media organization.
Supports Torznab and Prowlarr indexers, torrent download clients (qBittorrent, Transmission, Deluge, or the built-in engine), and media server notifications (Plex, Jellyfin, Emby).
Movies, TV, music and books are all shipped; Usenet and a player are planned (`docs/wiki/Roadmap.md`).

## Stack
- Go monolith: chi + oapi-codegen (OpenAPI → server) + ent ORM + modernc.org/sqlite (CGO-free)
- Config: koanf (file + env + flags, STREAMLINE_ prefix)
- Logging/Observability: slog + OpenTelemetry (traces, metrics, logs via OTel bridge)
- Frontend: Svelte 5 SPA (TypeScript) — Routify v3 file-routing, TailwindCSS v4, TanStack Query + TanStack Form, valibot schemas; bundled by Vite into per-route chunks, embedded via go:embed

## Frontend

Svelte 5 SPA in `web/app/` (TypeScript everywhere), Routify v3 file-routing over `web/app/routes/`, TanStack Query + Form, valibot, TailwindCSS v4, bundled by Vite into one chunk per route (each page's translations with it) and `//go:embed`-ed; the entry `spa.min.js` is linked by its bare URL, never `?v=`, and `static/dist` is embedded with `all:` because chunk names can start with `_`.
Workers go to `dist/workers/`, the one folder served under another policy than the app's (`workerCSP`: WebAssembly, and nothing else); never relax the page's own.
A section's wrapping layout MUST be `_module.svelte` — `_layout.svelte` renders as a sibling route, not a wrapper.
Both library lists paginate server-side, and their toolbars read **faceted** counts — each facet counted against the *other* filters, each with its own `*_total` "all" row.
Detail-page tabs swipe on touch screens below `lg` (`lib/swipe-tabs.ts`).
On a touch screen and below `md` search is a page (`/search`), not an overlay, so Back closes it; from `md` a mouse's search bar (CSS `pointer-fine`, never a JS check) and Ctrl/⌘+K on any pointer open the command palette; and Back/Forward restore `#main`'s scroll (`lib/scroll-restore.ts`).
A page's filters, search, sort and tab live in its query string through one helper, `syncRouteQuery` (`lib/url-state.svelte.ts`), with one parameter vocabulary across pages and old names still read.
Every bottom sheet and full-screen layer calls `closeOnBack` (`lib/close-on-back.svelte.ts`): Android's Back closes the topmost one through `CloseWatcher`, and any open layer closes when the route's path changes.
Settings pages pick save-per-control **or** one TanStack form, never both on a page, and either way the page must call `markConfigForm()` or nothing on it locks on a read-only instance.

**Conventions, the dropped facets, search folding, the PWA surface and the bundling pipeline: [`docs/agents/frontend.md`](docs/agents/frontend.md) — read it before touching `web/app/**` or `web/embed.go`.**

## Logging
- No `*slog.Logger` plumbing.
  `cmd/main.go` calls `observability.Setup` then `slog.SetDefault`; every package logs via `slog.XContext(ctx, ...)` (top-level) — never hold a logger field.
- `observability.Setup` returns one `slog.Handler` = `contextEnrichingHandler(multiHandler{stderr, otelslog.Handler})`. stderr is pretty text/json from `log.app.{level,format}`; otelslog bridges to the OTLP logs pipeline (traces/metrics/logs all batch-exported to `otel.endpoint`).
- **`log.app.enabled` gates the stderr sink only**; the OTel pipeline is gated on `otel.endpoint` alone.
  It used to return early with a `DiscardHandler`, so quieting local logs silently stopped traces and metrics as well — an instance exporting nothing, for a reason nowhere near the OTel config.
- `contextEnrichingHandler` auto-attaches `request_id` (chi), `user.id`/`user.email`/`user.roles` (auth claims, OTel semconv v1.40.0), `http.route` (chi route pattern).
  Trace/span IDs come from otelslog.
  Use `slog.XContext` so ctx flows through.
- On an authenticated request `user.*` is therefore the **caller**.
  A log line about another account (admin CRUD, unlock, session revoke) names it `target.user.*` — writing `user.id` there emits the key twice, target and actor, and a filter on `user.id` matches both people.
- `observability.LevelCritical` (= `slog.LevelError + 4`, rendered `CRITICAL`) for panics, invariant violations, unrecoverable conditions.
  Call via `slog.LogAttrs(ctx, observability.LevelCritical, ...)`.
- OTel semconv pinned at v1.40.0 — use `semconv.<Key>Key` constants (e.g. `semconv.HTTPRouteKey`) over string literals; keep versions aligned across files.

## Observability
- `internal/otelx` is the leaf OTel helper package.
  Holds `HTTPClient` (otelhttp-wrapped — use for every outbound HTTP call; never `http.DefaultClient`; every response body is capped at `MaxResponseBody` inflated bytes, a backstop against a hostile remote's gzip bomb, so a caller streaming something larger needs its own client; a call that knows its answer is small decodes through `otelx.DecodeJSON(body, max, out)` with a per-package ceiling) and `RecordSpanError(span, err) error` (inline: `return ..., otelx.RecordSpanError(span, err)` — no named returns).
  Must stay dependency-free; `internal/observability` imports `internal/auth`, so anything auth transitively uses must live in `otelx` not `observability`.
- Per-package tracer: `var tracer = otel.Tracer("github.com/datahearth/streamline/internal/<pkg>")`.
  Span names `<pkg>.<op>` (e.g. `download.grab`, `rss.process_movie`, `indexer.query`).
- DB auto-instrumented via `otelsql.Open` + `RegisterDBStatsMetrics` in `internal/db/client.go`.
  Add business-logic spans in service methods + `span.SetAttributes` for domain context.
- Prefer semconv helper funcs (`semconv.UserEmail`, `semconv.UserRoles`, `semconv.UserID`, `semconv.DBSystemNameSQLite`) over raw `attribute.String("user.email", …)`.
- **Never put a row id in a metric attribute** — `movie.id`, `episode.id`, a request path with an id in it.
  That is one time series per row in the library.
  Ids belong in the log line and on the span; a metric attribute is a low-cardinality dimension (`outcome`, `kind`, `status`, an indexer or client *name*).
- **A span that can fail must record the failure.**
  Every terminal path funnels its error through `otelx.RecordSpanError` or, where a helper owns the exits, through one choke point (`transcoding.record`, `scheduler.executeJob`).
  A span left untouched by its own failure paths reports OK, and filtering a backend for error spans then finds nothing wrong.
- **Every goroutine started with `go` defers `observability.RecoverPanic(ctx, what, onPanic)`.**
  `middleware.Recoverer` covers the request path and nothing else; an unrecovered panic in a background worker takes the whole process down.
  `onPanic` is the caller's policy — a scheduled job records `errJobPanicked` and retries next tick, a transcode fails terminally, a boot goroutine calls `stop()` for a clean shutdown.
- Sampling is `otel.sample_ratio` (default `0.05`), overridden by `OTEL_TRACES_SAMPLER` — `Setup` skips its own `WithSampler` when that variable is set, because passing the option at all makes the SDK ignore the env.
  `otel.insecure` is needed for an `http://` collector; `otel.environment` fills `deployment.environment`.
- `otel.SetErrorHandler` routes SDK export failures into the stderr handler **only** — never the full handler, or a failing log exporter is fed its own error records.

## HTTP routes & API conventions

- Beside the REST API (`restapi.Mount`), the server answers `/health`, `/api/docs`, `/static/*` and `/posters/*`; a path no route matches gets the SPA shell, which owns its own 404.
- The paths auth skips are `authExcludePaths` in `internal/server/wire.go`: one ending in `/` matches as a prefix, any other exactly.
- **An error answer whose message is a diagnostic carries a `code`** (`grab_rejected`, `connection_failed`, `indexers_unavailable`, `no_quality_profile`, …), or the SPA drops the message and shows its generic line, which blames the request body.
- **No request-validation middleware exists**: a bound in the spec holds only if the handler enforces it.
  Every list endpoint answers `400` to a `limit` outside `[1, 100]` (200 for activity) through `limitOr`, never a silent clamp.
- **No answer carries an indexer's key**: a search result's `download_url` is a sealed handle (`release_handle.go`), and `info_url` goes through `otelx.RedactURL`.
- A change to the files of an offline library root is `409 library_offline`, and a release search no indexer answered is `502`/`504 indexers_unavailable`, never an empty `200`: the handler returns the error and `responseError` builds the answer.
- `/posters/lookup/…` is the only proxy for art of a title outside the library, and the client never supplies a URL or a name to it.
- The listener cuts a write after 2 minutes, so an endpoint that streams or sends a large body moves the deadline on its own connection.
- Cross-origin access is the file-only `server.cors_origins` and nothing else, and it never sends `Access-Control-Allow-Credentials`.

**Every route outside the spec, poster and artwork lookup, schedule events, removals, CORS and the full list of error codes: [`docs/agents/http-api.md`](docs/agents/http-api.md). Read it before touching `internal/server/`, a `/api/v1` handler or `internal/artwork/`.**

## Extensions

WebAssembly modules (Extism on wazero) loaded from `extensions[]` in the config and managed by `internal/extension`.
Each is served under `/extensions/<name>`, reads a granted slice of core through **temp views** over a read-only `ATTACH`, reads granted folders, and owns `<data_dir>/extensions/<name>/data.db`.
A fresh guest instance handles every request, so nothing survives in memory.

- **A failed extension never fails the boot**; the states are `running | disabled | needs_approval | failed`.
- **Grants must cover the manifest**, or the entry is `needs_approval` and does not run.
- **`hosts`, `settings`, `secret_files` and `store_bytes` are file-only**, never a grant and never set through the API; `hosts` is all the `http` service reaches.
- **The `ffmpeg` service is full trust**: it runs Streamline's own ffmpeg with the guest's arguments, uncaged.
- **A view's SQL (`db.ExtensionViews()`) changes in the same commit as the migration that moves its columns.**
  No view exposes a secret, an email outside `user_logins`, or a file path other than `music_files.path` and `video_files.path`.
- The credential headers never reach a guest on a non-`self` mount, and everything a guest serves carries a host-set CSP and `private` caching, never `public`.
- An API key writes nothing under `/api/v1/extensions` but an extension's own `/api` subtree.
- Core holds no column, table or view for one extension: OPDS lives in its own repository, and this one keeps the guest SDK (`extensions/sdk`) and the echo fixture (`testutil.EchoModule`).

**The connection setup order, the result caps, the `count(*)` rule, grants, folders, the ffmpeg, library scan and music requests services, hooks, settings from the config file, mounts, account and settings cards, backups and the view/migration contract: [`docs/agents/extensions.md`](docs/agents/extensions.md) — read it before touching `internal/extension/`, `internal/db/extension_views.go`, `extensions/**` or the `/extensions` handlers.**

## Stats

`GET /stats?range=7d|30d|90d` (admin, `db.GetStats`) is computed on demand from existing tables, with no table of its own, and the SPA polls it every 5 minutes.
`library` is always now; the range bounds the pipeline and the requests, and `previous` is the same totals over the stretch before.
Two figures are read rather than recorded: **`failures` classifies the free-text `failure_reason`** (`failureCode`: `stalled`, `verification`, `no_match`, `tracker`, `no_space`, `unpack`, else `other`), and **the two request medians read `update_time`**, so an approved request that later went available loses its decision time.
`hdr` is the probe's `MediaFile.dynamic_range`, never the path: renaming drops the release's HDR tag, and `unknown` is a file the backfill has not reached.
Each of the largest files shows the resolution the probe measured, else what the import recorded.
The pipeline leaves out an `imported` event whose source is an adoption (`wizard`, `orphan`, `bulk_import`), which has no grab behind it.
Days are UTC.
User docs: "Stats" in `docs/wiki/Activity-and-Calendar.md`.

## Auth, sessions & OIDC

The middleware splits transport by path prefix: `/api/v1/*` takes Bearer, `X-API-Key`, or a same-origin `streamline_session` cookie; everything else is cookie-only and 302s to `/login`.
API keys are read-only on the identity band and refused on all of `/api/v1/backups`, reads included (`sessionOnly`), and each carries a `scope` (`read` keys send GET/HEAD only, refused in the middleware before RBAC, so no role widens them) and an optional `expires_at` (an expired key gets the unknown-key 401; the `purge-api-keys` system job drops it a week later).
OIDC is multi-provider, and provider trust is **two independent axes** — `email_linking` (which accounts it may adopt) and `allow_admin` (whether it may grant admin).

`role.Federated` in `internal/role/` is the single admin ceiling, enforced by a package boundary that makes skipping it a compile error, plus type-resolved specs over package `auth`.
**Never merge the two trust keys, never export the role field, never move the type back into `auth`** — four rounds of weaker guards were each bypassed.

**Linking policy, the API-key denial list, seed admin, registration modes and what the guards deliberately do not cover: [`docs/agents/auth-and-oidc.md`](docs/agents/auth-and-oidc.md) — read it before touching `internal/auth/`, `internal/role/`, or the auth middleware.**

## Config surface

Seven sections are readable and patchable at runtime (`/config/{auth,library,ffmpeg,download,metadata,system,transcoding}`, admin-only, partial-patch); everything else is file-only and needs a restart.
The trust boundary (`auth.mode`, trusted networks and proxies, CORS), the session secret, every `*_file` path and `smtp` are deliberately file-only — a key the API can reach is a key the API can be made to grant.
Media servers, download clients, indexers and quality profiles live in the YAML config, name-keyed and hot-editable, not in ent/SQLite.
A blank secret on their update keeps the stored one **unless the update moves the entry to another scheme, host or port**: then the secret must be sent again (422 `secret_required`; a `*_file` secret refuses the move, 403 `secret_file_managed`).

A missing `--config` file is written at boot from `config init`'s defaults (`config.Seed`), with only `data_dir` and the library paths taken from `STREAMLINE_*` — never a secret.

**Adding or removing a config field means `defaults()` AND `api/config.schema.json`.**
Bounded ints go through `narrowUint8` and durations through `checkDuration` — both must reject *before* conversion, since nothing validates a request body against the spec.
A duration that parses but is too short to act on (zero or negative `events.retention`, `auth.session_ttl`, `auth.lockout.*`, a `schedules.*` under `config.MinScheduleInterval`) is refused by `checkDurations` in `checkInvariants`, so the file, `config validate` and every patch share one rule.

**The full section-by-section rules and the resource CRUD contract: [`docs/agents/config-surface.md`](docs/agents/config-surface.md) — read it before touching `internal/config/` or the `/config/*` handlers.**

## Database

- `db.Open` returns one ent client over **two pools**: one connection for every write and transaction, four `query_only` ones for plain `SELECT`s, so a read never queues behind a write.
  **While a transaction is open, read through it**, never through the client.
- **Let `task migrate:diff -- NAME` write a migration whenever it can**, down step included, and hand-write only what a schema diff cannot carry (a backfill, moved rows), then rehash `atlas.sum`.
  Every down is run by the specs, so one that cannot run fails CI.
- Prefer the narrowest integer type on an ent field (`field.Uint8` for a bounded counter).
- `internal/dbbackup` owns every copy of the database and imports neither `config` nor `db`.
  **A pending migration is preceded by a snapshot, and a failed snapshot fails the boot with nothing migrated.**
- A backup holds every hash, so `/api/v1/backups` takes an admin session only, never an API key.
- `streamline backup` never goes through `db.Open`, which would migrate.

**Connection routing, the boot prewarm, the migration generator and its down check, retention, restore and the Backups page: [`docs/agents/database.md`](docs/agents/database.md). Read it before touching `internal/db/client.go`, `internal/db/router.go`, `ent/schema/`, `ent/migrate/` or `internal/dbbackup/`.**

## Downloads, imports & adoption

**The builtin engine**

- Its peer and memory limits (`bounds.go`) default to a 256 MB host, and pieces are read past the page cache (`uncachedPiece`), since mmap reads let seeding evict the database.
- Its limit enforcer only stops uploading: removing a seed-complete torrent **with its files** is the download manager's call, and only once the importer completed its record.
- **A removal with files never loses them to a failed delete**: a `TorrentDataRemoval` row is written before the torrent is dropped, and the delete is retried until it is done.
- **A full engine rotates out an imported torrent, files included** (`download.addRotating`), and one over its `max_torrents` is trimmed on the monitor tick (`TrimOverLimitTorrents`): only a hash with a completed record and no unfinished one.

**Records**

- A record is filed under one `anchor_episode` and links every episode it is for through `episodes`; its `scope` is its own, never read from the anchor.
  **Every status write over that set filters on the status it moves from**, and every grab path links every episode it marks `downloading`, or the orphan sweep takes it back.
- **A record outlives its title**: no owner edge cascades, since its hash keeps the torrent out of adoption and lets the builtin engine reap it.
  Deleting a title **with its files** also removes its torrents, sparing a hash another title's record names.
- **Its `save_path` is resolved on disk, never sent to the client.**
  A completed grab and an adoption both stat the payload before the import starts (`payloadPaths` + `locate`); when it is nowhere, the grab is `held` and the adoption files a `pending` proposal.
- An import keeps only the files the record's own torrent lists (`Worker.sourceFilter`): two torrents named alike share a folder.
- `POST /activity/history/{id}/retry` is the only exit from `failed`; `resolve` takes `held` only.

**Grabs**

- **Every automatic pick, all four verticals, drops what the blocklist matches before choosing** (`db.RejectedReleases`); a manual grab never consults it.
- **Every unattended pass marks its context with `download.Automatic`**: a movie or episode with a download in flight is then refused, and only such a record is replaced on its own when it stalls (`download.stall_timeout`, `internal/failover`).
- Every grab checks free space first (`download.space_check`); a check that cannot be made lets the grab through.
- Adoption touches only torrents carrying streamline's category or label; on Transmission and Deluge the rest are flagged `Torrent.Foreign`.

**Around the import**

- The importer verifies a probed source against the release claim before any transfer, and parks a failing record `held` without counting an attempt.
- Uploads are client-less `uploaded` records, always imported by `copy`, whatever `library.import_mode` says.
- **Every import, bulk-import commit, transcode swap, rename and file delete dispatches a media-server refresh** naming the paths it changed (a bulk-import commit asks for the whole library); from a request path, through `mediaserver.RefreshInBackground`.

**Engine internals, port rebinding, hold/resolve semantics, the free-space check, uploaded records and their staging sweep, the adoption proposal lifecycle, the retry contract and Plex section discovery: [`docs/agents/downloads-and-imports.md`](docs/agents/downloads-and-imports.md) — read it before touching `internal/bittorrent/`, `internal/importer/`, `adopt.go`, or `internal/mediaserver/`.**

## Selective file download

`download.selective_files` (default **true**, runtime-toggleable) gates grabbing only the files a release is wanted *for* (episodes, an album's tracks, a discography pack's album folders; never books); off is bit-for-bit the whole-torrent grab.
Two flows — a `.torrent` decodes the metainfo before add, a magnet parks the record `selection_state: pending` until `RunSelectionPass` resolves it, which the grab and the builtin engine learning the magnet's files both kick to run at once.
`replace_mode` decides the wanted set; `selection_mode` on `TorrentSession` is what survives a restart.

**Flow rules, per-client quirks and the widen semantics: [`docs/agents/selective-file-download.md`](docs/agents/selective-file-download.md) — read it before touching `internal/download/manager.go`, `selection_pass.go`, or any client's `SetWantedFiles`.**

## Quality scoring

`internal/quality` is the pure scoring engine (no config/db imports); context builders live in `internal/quality/qualityctx`.
A release is gated by resolution **band** first (`preferred_resolution` is a hard ceiling), then by summed custom-format score against `min_score`.
`quality.ReplacesFile` is the single predicate deciding whether one release replaces one file.
Builtins describe a release and never judge one — opinionated rules belong in `custom_formats`.

Every `indexer.Manager` search takes **two name sets**: `titles` is queried (one request per title per indexer) and `aliases` is only matched against.
`Movie.aliases`/`TVShow.aliases` hold the providers' translated and alternative titles, which is what stops a library holding a work under its localized title from discarding every release named in another language.
**Never pass an alias list as `titles`** — that multiplies every search by its length against rate-limited trackers.

**Condition semantics, the release-vs-file evidence asymmetry, indexer result filtering, profile assembly and the upgrade paths: [`docs/agents/quality-scoring.md`](docs/agents/quality-scoring.md) — read it before touching `internal/quality/**`, the RSS scanners, or the profile/custom-format handlers.**

## Native indexers (Cardigann definitions)

`internal/cardigann` reads the Cardigann YAML definitions Prowlarr and Jackett describe trackers in: a converter (`convert`), a catalog fetched from upstream at run time and kept in memory, and the engine that runs a definition (`engine`).
Nothing of upstream ships in the binary or the repository.

- **An entry is pinned to the upstream commit of its definition** (`cardigann.commit`, set by the API, never taken from a request).
  `definitions.Pinned` never reaches the network; a caller that pins or edits an entry calls `definitions.Resolve` or `Keep` first.
- **An update that changes a definition's hosts or login, or drops a setting or `site` the entry has, is held for an admin**; on a read-only config every change is.
- **A definition an entry can no longer run is a warning at `Load` and a failed search, never a failed boot.**
- **Secret settings never leave the API**, and an edit that moves where they are sent (`site`, API host, `proxy`) asks for them again.
  A `<name>_file` setting is file-only; read settings through `CardigannIndexer.Resolved()`.
- **The engine runs a login, `internal/indexer` decides when**: never during a failure's backoff, since a wrong password retried per RSS tick bans the account.
- **Every request to a tracker goes through the engine**, the torrent fetch included (`indexer.ResolveDownload`), never the shared client: it holds the proxy, the solver, the pacing and the session.
- **Compiling on RE2 is not the bar, meaning the same as in .NET is**: a pattern RE2 cannot express goes to regexp2 at conversion, never by trial at runtime.
- `convert.Version` moves with any change to what the converter emits.
- Templates take `.Config` and `.Result` as maps, and dates go through `cardigann.ParseDate`, never bare `time.Parse`.
- `task test` never needs the network: the whole upstream catalog runs only in the weekly `cardigann-upstream` workflow.

**Fetching and updates, the regex/date/template rewrites, secret flagging and the licensing basis: [`docs/agents/cardigann.md`](docs/agents/cardigann.md) — read it before touching `internal/cardigann/**`.**

## Media lifecycle & library queries

- **A migration adding a probe column to `MediaFile` nulls `probed_at` in the same file**: stamped means every probe column was recorded.
- `MediaEvent` has exactly one of its seven owner edges set; an album import is one event on the album, never one per track.
- **Every path that grabs marks its episodes** (`episode.status`), adoption included, which lands at `importing` and has its own mover: the series list derives its states from it in SQL, so an unmarked episode is a show missing from those filters.
- An episode with no air date is **unaired, never missing**, and specials (season 0) are out of every show-level number: the places that count them must agree.
- Cast is written inside the title's transaction, the person biography fetch after the commit, once ever per person; `internal/db` depends on no provider, and no failure there fails the import.
- **A library root that looks gone costs nothing** (`internal/library/roothealth`): scans, tag sync, transcoding, imports and automatic grabs leave it alone, and a change by hand to its files answers `409 library_offline`.
- **A file gone from disk keeps its row** until `library.missing_file_redownload_after`, and one that returns heals.
  Every question of "does this title hold a file" goes through `db.PresentFiles`.
- **A title deleted with its files owes them until they are gone** (`internal/library/removal`): a `FileRemoval` row per file is written in the delete's transaction, and a file that is not the one recorded is never deleted.
- **A goroutine of a media or bulk import service that outlives its call starts through the service's `background.Group`**, never a bare `go`, and still defers `observability.RecoverPanic`.

**Probe semantics, the event hooks, cast ingest and person enrichment, re-identify ordering, the in-flight marking paths, the list push-down and the services' background work: [`docs/agents/media-lifecycle.md`](docs/agents/media-lifecycle.md) — read it before touching status transitions, `internal/events/`, `internal/db` list queries, or `internal/media/background/`.**

## Metadata changes

A metadata refresh writes what it can on its own and **asks an admin before anything that would change what an item's files are matched against, or take it out of the library**.
Those become `MetadataChange` rows, listed under Activity › Metadata changes; "Keep as is" is remembered per fingerprint, so the same change is not asked again and a different one is.
An item without files follows the provider silently.
Following goes through each service's `FollowChange`, and leaves on disk the files of what it removes, unless `delete_files=true` asks otherwise.
**A MusicBrainz merge is a 301 the client follows on its own configured server**, never on the host `Location` names.

**Detection per type, the row's contract, following and the SPA surfaces: [`docs/agents/metadata-changes.md`](docs/agents/metadata-changes.md) — read it before touching `internal/db/metadata_change.go`, `internal/media/*/changes.go` or the `/metadata-changes` handlers.**

## Music

Third vertical, mirroring TV: `Artist → Album → Track`, `MediaFile.track` the file edge.
Metadata is MusicBrainz and an album is a **release-group**, one album however many artists it credits (`Album.artist` the owner, `co_artists` the rest).

- One limiter (`metadata/mblimiter.go`) serves three classes, interactive first, then `metadata.Prefetch`, then `metadata.Background`.
- **`Add` is two-phase**: stubs first, a worker fills the tracks, and **`metadata_fetched_at` NULL is the one "tracks not here yet" marker**; an unhydrated or unreleased album is never searched.
- `Artist.monitor` is a policy and `Album.monitored` the only flag searches read.
  An album is complete when every **monitored** track holds a file (`completeAlbum`), and one with tracks always keeps a monitored one.
- An album holding files keeps the edition it follows until an admin decides (see Metadata changes); `library.music_editions` ranks the automatic pick for the others.
- Every status write filters on the status it moves from, and a terminal import failure parks an album `failed`, never re-grabbed automatically.
- Music profiles are their own config family (`/music/quality-profiles`), and audio tiers are classified only in `internal/quality/audio.go`.
- A WAV converts to FLAC at import, and a CUE disc image is refused before it is downloaded wherever the name or file list says so.

**Covers, adoption, acquisition, hydration and the canonical edition, shared albums, the monitor policy, photos and overviews, searches and packs: [`docs/agents/music.md`](docs/agents/music.md) — read it before touching `internal/media/music/`, the album and pack importers, or any `/music/*` handler.**

## Music tags

Streamline writes what the library knows into every music file through TagLib; only `internal/library/audiotags` imports it.

- `audiotags.Write` **never modifies a file in place**: it writes a sibling copy, reads it back and renames it over the original.
- **Every change to an album's track files (tag write, import transfer, rename, delete) holds `library.LockAlbumFiles(albumID)`**, or a copy taken before an upgrade is renamed back over it.
- It replaces only the keys it is given, deletes `library.music_tags.strip`, and never touches `preserve`, which wins over everything.
- **The `music-tag-sync` job is the only writer after an import**, and on its own Streamline re-queues only albums with `Album.tags_managed`.
- **A file a listed torrent serves is never written**, nor under `seeding: defer` a hardlink whose torrent is still listed.
- **Artwork ownership is a SHA-256 on the row**, never a picture description, so art Streamline did not write is never replaced.
- The tag panel compares through `audiotags.Compare`, which shares the writer's own `plan`; `tag_overrides` layer hand-set tags over the library's.

**The write contract, the key mapping and where each value comes from, the tag state, the job and its triggers, the seeding guard, `albumImportMode`, the artwork rules, the panel, overrides and the edit check: [`docs/agents/music-tags.md`](docs/agents/music-tags.md) — read it before touching `internal/library/audiotags/`, `internal/media/music/tags.go`, the album importer's tagging, or `library.music_tags`.**

## Books

Fourth vertical, **book-first**: `Book` is a shelf item alone or a volume of a `BookSeries`; `Author` rows join through `BookContribution` and there is no author-follow.
A book has two independent **slots**, ebook and audiobook, each pointing at a `BookEdition`; the slot state on the wire (`book.SlotState`) and the shelf SQL derive it the same way — change one and the other.
A refresh fills a slot with no edition but never re-points one.
Metadata is Hardcover (key optional: without it the handlers answer `503 hardcover_not_configured`), called in **batches of twenty** under a 5,000/day budget whose scan reserve every background pass stops at.
**Series add is two-phase** and a stub volume is never searched, grabbed or imported.
The shelf (`GET /books`) is one raw-SQL `UNION ALL`, faceted like the other lists.
Nothing is ever written into a book file; the OPDS extension serves ebooks only.

**Slots and editions, the Hardcover budget and batch query, series lookup and add, the shelf, acquisition, import, adoption, requests and send to device: [`docs/agents/books.md`](docs/agents/books.md) — read it before touching `internal/media/book/`, `internal/metadata/hardcover*`, `internal/db/book_shelf.go`, the book importer, or any `/books/*` handler.**

## Transcoding

`transcoding: {enabled, max_concurrent, max_failures, hw_accel, hw_device, defer_seeding, verify}` is the global surface, all runtime-editable with no restart; the **policy** lives on the quality profile (`quality_profiles[].transcode`), not globally — edited in the profile form, though only a profile that has none can be switched off there, since the API cannot remove one.
A job is created in the same call as the `MediaFile` row.
Encode → verify → atomic swap beside the original; a verified-worse output is `rejected` (terminal, retryable by hand), a failure retries to `max_failures`.

**Job lifecycle, verification rules, boot recovery, VAAPI/hardware notes and the deliberate non-features: [`docs/agents/transcoding.md`](docs/agents/transcoding.md) — read it before touching `internal/transcoding/`, `internal/ffmpeg/`, or the `/transcoding/*` handlers.**

## Release-name parsing & bulk import matching

`library.Parse` and friends turn a release name into facts; `internal/library/bulkimport/` classifies scanned folders against TMDB/TVDB and commits them.
Nearly every rule in this area exists because a specific real-world release broke the obvious implementation — do not simplify one without reading why it is shaped that way.

**Parser rules, title normalization, classifier ranking, commit-time re-resolution and the naming-template/path-sanitizing contract: [`docs/agents/bulk-import-matching.md`](docs/agents/bulk-import-matching.md) — read it before touching `internal/library/` parsing, the rename services, or the metadata classifiers.**

## Testing
- Ginkgo + Gomega, mocks by mockery in `internal/<pkg>/mocks/` (`NewMock<Name>(GinkgoT())`).
- `task test:unit`, `test:integration`, `test:e2e` and `test:e2e:containers` select by label, `task test` runs everything; one suite is `task test:unit -- ./internal/metadata/...`, and `LABEL_FILTER=` narrows.
- **Every top-level `Describe` carries `Label("unit"|"integration"|"e2e")`**, or those tasks skip it silently; `"e2e"` stays on the `Label(` line, where a grep finds the packages to run.
- Each package has one `<pkg>_suite_test.go`, whose `BeforeSuite` installs `testutil.InstallSlog()`.
- **A spec that builds a book, movie, series, music or bulk import service wraps it in the package's `stopAfterSpec`** (music: `newEnv`), so its background work ends before the database and mocks go.
- A function that starts a span wraps its ctx, so a mock matches it with `mock.Anything`.

**How the tasks split the packages, the e2e timeout and suite order, what skips itself and where, leak checks: [`docs/agents/testing.md`](docs/agents/testing.md). Read it before touching `.taskfiles/test.yaml`, `internal/testutil/`, `e2e/` or a suite file.**

## Multi-agent fix workflows
- Group the findings by file ownership first: two agents never edit one file.
- One agent per finding, in its own worktree, committing on its own branch: commits, never patch files.
- A fresh worktree cannot compile anything importing `web` until the four gitignored `go:embed` inputs are copied in: `web/static/css/style.css`, `web/static/css/docs.min.css`, `web/static/js/docs.min.js`, `web/static/dist/`.
- Agents never write to the main working copy, never rewrite history, never push, never run `task release:*`.
- The main session integrates one group at a time, runs codegen once at the end, verifies the merged result, then removes the worktrees.

**The whole convention and its reasons: [`docs/agents/multi-agent-fixes.md`](docs/agents/multi-agent-fixes.md). Read it before splitting a batch of fixes between agents.**

## Nix
- `nix/` holds the package (`package.nix`, a buildGoModule over a `frontend` derivation running the same pipeline as `build:js`+`build:css`), the toolchain pins (`go.nix`, `node.nix`, `pnpm.nix`, hashes in `toolchains.json`), the NixOS and home-manager modules and a VM test; flake outputs `packages.streamline`, `overlays.default`, `nixosModules.streamline`, `homeModules.streamline`, `checks.{build,nixos,home-manager,lint}`.
- **`pnpmDeps.hash`, `vendorHash` and `toolchains.json` are derived, never written by hand** (`renovate-pins.yaml` on renovate's branches); renovate's dockerfile manager writes the golang and node images' digests with their tags, so both stay literal in each `FROM`; `version ? "X.Y.Z"` is rewritten by `release:app:changelog`.
  Toolchain lines come from the declarations (go.mod, `engines.node`, `packageManager`) and throw when the locked nixpkgs lacks one; a `packageManager` bump needs the lockfile regenerated with it.
- User-facing docs: `docs/wiki/NixOS.md`.
  Format with `task fmt` (treefmt from `flake.nix`, nixfmt for the Nix files).

**Derived hashes and FOD naming, toolchain overrides, renovate's managers, `GOTOOLCHAIN`, the source fileset, config mutability, ffmpeg, `ReadWritePaths` and the lint check: [`docs/agents/nix.md`](docs/agents/nix.md) — read it before touching `nix/**`, `flake.nix`, `renovate-pins.yaml` or any toolchain declaration.**

## Docs & Spec Upkeep
- Any change to `/api/v1` behavior — routes, auth/authz, status codes, security schemes, request/response shapes — updates `api/openapi.yaml` in the same change, then `task generate` (the spec is served from `api/embed.go`'s `//go:embed openapi.yaml`).
  A handler and its spec entry must never disagree.
- When a feature or behavior changes, update the affected CLAUDE.md section — **or the `docs/agents/` file its stub points at, when the change lands in one of those subsystems** — **and the wiki** (`docs/wiki/` — user-facing pages like `REST-API.md`, `Authentication-and-SSO.md`) in the same change — stale docs are worse than none.
- `docs/agents/` holds the subsystem detail — one file per area, each behind a `##` stub.
  `docs/agents/README.md` is the index and states the upkeep rule.
  A stub and its file must never disagree: the stub carries the shape and the load-bearing invariants, the file carries the rules and the reasons.
- One sentence per line, here and in `docs/agents/`.
- **A code comment describes the code as it is, never as a diff against what it replaced.**
  "No longer", "used to", "instead of X", "not `total`" only make sense to someone who saw the earlier version, and the next reader did not: the comment says what the code does and why it has to, and how it got there belongs in the commit message and the PR.
- **A change an operator must act on when upgrading** — a renamed or removed key, a default that changed, an API field or path that moved — adds an entry to `docs/wiki/Upgrading.md` in the same change, under an `## Unreleased` heading that is renamed to the version when it ships.
  That page is the one place upgrade notes live; feature pages describe current behaviour and link to it, never carry their own "upgrade impact" callout.
- `docs/wiki/` is the source of truth for the GitHub wiki; `.github/workflows/wiki.yaml` mirrors it to `DataHearth/streamline.wiki.git` on every push to `main` touching it.
  Filename = page title (dashes become spaces), `_Sidebar.md` is the nav.
  Never edit through the wiki UI — the next sync overwrites it.

## Code Generation
- `task generate` runs every generator (oapi-codegen, ent, mockery): after a change to `api/openapi.yaml`, `ent/schema/` or a mocked interface, and after a bump of a generator.
  Its output is committed, and CI's `task generate:check` fails when it is stale.
- **A property the spec does not list as required is absent when it has no value**, nullable or not; only a required nullable one is sent as `null`.
- `web/app/lib/taglib.wasm` (`task generate:taglib`) and the app icons (`task generate:icons`) are generated and committed too, never edited by hand.
- After an ent regeneration the LSP may report "undefined" for a while; `task build:go` is the source of truth.

## Build
- **Always go through `task <target>`** ([Taskfile.yaml](Taskfile.yaml), no npm scripts): raw `go build`, `go test`, `ginkgo`, `golangci-lint` or `pnpm exec` drift from CI.
- `task` builds everything, `task build:go` the binary with its embedded frontend, `task dev` reloads live, `task lint` runs golangci-lint, biome and svelte-check, `task fmt` is treefmt (biome, not prettier).
- Go tools run through the `tool` directive (`go tool ginkgo`, …), never installed.
  **A hand-edited go.mod needs `go mod tidy`**: a missing `h1:` in go.sum fails only in `vulncheck` and `nix`.
- **CI runs a section only when its inputs change**: a new top-level file a section reads goes in its filter in `ci.yaml`.
  A new job needs the `needs` of its stage, the `!cancelled() && !failure()` guard and a place in `ci-ok`'s `needs`, the one check branch protection requires.

**What each generator writes, `go.sum` and the tool directive, the README screenshots, CI's filters, stages, caches and guards: [`docs/agents/build-and-ci.md`](docs/agents/build-and-ci.md). Read it before touching `Taskfile.yaml`, `.taskfiles/`, `.github/workflows/ci.yaml` or `renovate.json`.**

## Issue triage
- **Add or rename a label in `.github/labels.yml`, never through the UI**: the triage allowlist is derived from it.
- Anyone who can open an issue starts `issue-triage.yaml`, so its job holds an issues-only token and no tool but the three wrappers in `.github/scripts/triage/`; **never give it repository write, and never move it to `anthropics/claude-code-action`**.

**The workflow, its limits, the backfill, `needs-triage` and issue types: [`docs/agents/issue-triage.md`](docs/agents/issue-triage.md). Read it before touching `.github/labels.yml`, `issue-triage.yaml` or `.github/scripts/triage/`.**

## Release
- App and chart version independently: `task release:app VERSION=X.Y.Z` and `task release:chart VERSION=X.Y.Z`, each a changelog or bump commit, then a tag whose push publishes.
- **These tasks, `release:image` and `release:helm` publish for real and have no dry-run**: never run one to test it, use `task --dry`.
- **A chart change lands without a version bump**: `release:chart:bump` writes it at release time.
- PR images live in their own package, `ghcr.io/datahearth/streamline-pr`, so nothing that deletes them can reach a release tag.
- The Claude CLI only rewrites the release notes, in a job of its own with no write token; without it the raw changelog section ships.

**The task halves and the jj rules, signing and SBOMs, PR image clean-up, release notes and the two git-cliff configs: [`docs/agents/release.md`](docs/agents/release.md). Read it before touching `.taskfiles/release.yaml`, `.goreleaser.yaml`, `cliff*.toml` or the release and image workflows.**

## Version Control
- Repository uses jj (Jujutsu) with a git backend.
  Commit a task with `jj new -m "msg"` (creates empty child, auto-snapshots subsequent work).
  Seal a task by starting the next with `jj new -m "..."`.
- Don't re-run `jj describe` on a commit you're already working in — message is set once per task.
- If working copy holds unrelated leftover edits (e.g. settings.json), describe them into their own commit *before* `jj new` for feature work.
- Abandon empty working-copy commits after no-artifact steps (smoke tests, manual verification): `jj abandon @`.
- Commit messages: Conventional Commits `type(scope): msg` — add a `(scope)` where it clarifies, omit it when it doesn't.
  Bundle related changes; avoid single-file revisions.

## Project Structure
- `api/openapi.yaml` — OpenAPI spec (source of truth for REST API)
- `internal/` — all application code
- `ent/schema/` — ent ORM schemas
- `web/app/` — Svelte 5 SPA (`routes/`, `components/`, `lib/`); `web/static/` — CSS/JS/fonts/images; `web/embed.go` `//go:embed`s the built assets + SPA shell
- `docs/superpowers/{specs,plans}/` — design docs and plans (gitignored, local only; `docs/plans/` is the legacy location)
- `docs/wiki/Roadmap.md` — public, user-facing feature status (Shipped / In progress / Planned).
  Not an internal phase list; update it when a feature ships or starts.
- `CHANGELOG.md` and `deploy/helm/streamline/CHANGELOG.md` are generated from conventional commits by git-cliff; don't hand-write entries.
- `deploy/` — Dockerfile + Helm charts + `compose.yaml` (local test stack: gluetun VPN + qBittorrent + Prowlarr + Plex, builds from source — *not* a user deployment template)
- `deploy/unraid/streamline.xml` — Unraid Community Applications template (`--user 99:100`, library paths as `STREAMLINE_LIBRARY__*_PATH`); `deploy/lxc/` — Proxmox LXC install/update script (`streamline.sh`) plus the same install in the Proxmox VE Helper-Scripts layout (`community-scripts/`), kept in step; each directory's README says why it is shaped that way.
- `deploy/helm/streamline/` — streamline chart (installs to `streamline` ns).
  Optional subchart `charts/observability/` installs upstream alloy/VM/VL/VT/grafana into `observability` ns via `namespaceOverride`.
- `deploy/helm/streamline/kubeconfig.yaml` — kind cluster kubeconfig (auto-exported by `task helm:kind:up`; flake devshell sets `KUBECONFIG` to this path).
- `nix/` — package, NixOS + home-manager modules, VM test (see **Nix** above and `docs/agents/nix.md`)

## Helm Gotchas
- VM/VL/VT charts: at v0.35/0.12/0.0.7 the selector used `app: server` but the template labels dropped it, so `server.podLabels.app: server` is set in each subchart's values.
  The charts pinned in `charts/observability/Chart.yaml` derive pod labels from the selector labels, so the workaround is likely removable — verify against a rendered template before dropping it.
- Cross-namespace k8s DNS requires FQDN: `<svc>.<ns>.svc.cluster.local`.
  Streamline→alloy uses `alloy.observability.svc.cluster.local:4318`.
- OTel SDK defaults to HTTPS.
  The chart renders `otel.insecure: true` into the config for the subchart's Alloy (plain HTTP), and for any `config.otel.endpoint` written as `http://…` — it strips the scheme, since the exporters take `host:port` via `WithEndpoint`.
- The Grafana dashboard is rendered by the **parent** chart (`templates/grafana-dashboard.yaml`) for both the subchart's Grafana and `grafanaDashboard.enabled` (an existing Grafana's sidecar) — a subchart can't read its parent's files.
  `task helm:prep` copies `deploy/grafana/dashboards/streamline.json` into `deploy/helm/streamline/dashboards/` (gitignored).
  Panels use `$datasource`/`$logs` variables, never a datasource uid; the logs panel's plugin type and query are picked at render time (`grafanaDashboard.logs.type`), since a datasource variable is bound to one plugin type.
