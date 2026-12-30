# Agent docs

Subsystem knowledge that is too large to keep in `CLAUDE.md` but too expensive to
rediscover. Each file is the **detail behind a pointer stub** in `CLAUDE.md` — the stub
carries the shape and the invariants you must not break without reading further; the file
carries the rules and the reasons.

These are not tutorials and not user documentation (that is `docs/wiki/`). They are written
for whoever — human or agent — is about to change the code, and they exist because almost
every rule in them was paid for once already: a real release, a real library, a real
homelab failure. **Read the relevant file before editing its area; do not simplify a rule
without reading why it is shaped that way.**

| File | Read before touching |
|---|---|
| [`auth-and-oidc.md`](auth-and-oidc.md) | `internal/auth/`, `internal/role/`, auth middleware, `internal/server/web/auth.go`, anything writing a user's role |
| [`books.md`](books.md) | `internal/media/book/`, `internal/metadata/hardcover*`, `internal/db/book_shelf.go`, `internal/importer/book*.go`, `/books/*` handlers |
| [`build-and-ci.md`](build-and-ci.md) | `Taskfile.yaml`, `.taskfiles/`, `.github/workflows/ci.yaml`, `go.mod`, `renovate.json`, the generators' configs |
| [`bulk-import-matching.md`](bulk-import-matching.md) | `internal/library/` parsing & naming templates, `internal/library/bulkimport/`, rename services, TMDB/TVDB classifiers |
| [`cardigann.md`](cardigann.md) | `internal/cardigann/**`, the fetched catalog, the version each entry is pinned to and its updates |
| [`config-surface.md`](config-surface.md) | `internal/config/`, `/config/*` handlers, `api/config.schema.json`, config-backed resource CRUD |
| [`database.md`](database.md) | `internal/db/client.go`, `internal/db/router.go`, `ent/schema/`, `ent/migrate/`, `internal/db/migrations/`, `internal/dbbackup/`, `/backups` handlers |
| [`downloads-and-imports.md`](downloads-and-imports.md) | `internal/bittorrent/`, `internal/importer/`, `internal/download/adopt.go`, `internal/mediaserver/` |
| [`extensions.md`](extensions.md) | `internal/extension/`, `internal/db/extension_views.go`, `extensions/**`, the `extensions` config family, the `/extensions` handlers, `database-backup`'s extension pass |
| [`frontend.md`](frontend.md) | `web/app/**`, `web/static/**`, `routify.config.js`, `web/embed.go` |
| [`http-api.md`](http-api.md) | `internal/server/`, any `/api/v1` handler and its error answers, `internal/artwork/`, `api/openapi.yaml` |
| [`issue-triage.md`](issue-triage.md) | `.github/labels.yml`, `issue-triage.yaml`, `.github/scripts/triage/` |
| [`media-lifecycle.md`](media-lifecycle.md) | episode/movie status transitions, `internal/events/`, `internal/db` list queries, the `media-probe` job, re-identify, a one-time repair (`internal/jobs/once_*`, its naming rule), `internal/media/background/` and the media services' background goroutines |
| [`metadata-changes.md`](metadata-changes.md) | `internal/db/metadata_change.go`, `internal/media/*/changes.go`, `/metadata-changes` handlers, `web/app/lib/metadata-changes.ts`, `web/app/components/changes/` |
| [`multi-agent-fixes.md`](multi-agent-fixes.md) | a batch of fixes to split between several agents |
| [`music-tags.md`](music-tags.md) | `internal/library/audiotags/`, `internal/library/music_tags.go`, `internal/media/music/tags.go`, `internal/download/seeding.go`, the album importer's tagging, `library.music_tags` |
| [`music.md`](music.md) | `internal/media/music/`, `internal/metadata/musicbrainz.go`/`mblimiter.go`, `internal/importer/album*.go`/`pack.go`, `/music/*` handlers |
| [`nix.md`](nix.md) | `nix/**`, `flake.nix`, `nix/toolchains.json`, `renovate-pins.yaml`, the toolchain declarations in go.mod and `package.json` |
| [`quality-scoring.md`](quality-scoring.md) | `internal/quality/**`, `qualityctx`, RSS feed/missing-search scanners, profile & custom-format handlers |
| [`release.md`](release.md) | `.taskfiles/release.yaml`, `.goreleaser.yaml`, `cliff*.toml`, the release, image and chart workflows |
| [`selective-file-download.md`](selective-file-download.md) | `internal/download/manager.go`, `selection_pass.go`, `internal/bittorrent/` piece priorities, any client's `SetWantedFiles`/`ListFiles` |
| [`testing.md`](testing.md) | `.taskfiles/test.yaml`, `internal/testutil/`, `e2e/`, a suite file |
| [`transcoding.md`](transcoding.md) | `internal/transcoding/`, `internal/ffmpeg/`, `quality_profiles[].transcode`, `/transcoding/*` handlers |

## Upkeep

- A change to one of these subsystems updates its file **in the same change**, exactly as
  `CLAUDE.md` itself is kept.
- Keep the `CLAUDE.md` stub true. It states the shape and the load-bearing invariants; if a
  change moves those, the stub moves with it.
- One sentence per line in `CLAUDE.md` and in these files, however long the bullet: two PRs
  that edit different sentences then merge without a conflict. A sentence with several
  asides is better as two. A file that is hard-wrapped keeps its wrapping.
- New page = new row above **and** a stub in `CLAUDE.md`. A file nothing points at is a
  file nobody reads.
- Same bar as `CLAUDE.md`: record the ruling and why the obvious alternative is wrong.
  Rediscovery is the cost being avoided, so keep the evidence for anything that reads as
  arbitrary without it.
