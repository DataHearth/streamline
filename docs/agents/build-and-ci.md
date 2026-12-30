# Build, code generation & CI

> **Read before touching** `Taskfile.yaml`, `.taskfiles/`, `.github/workflows/ci.yaml`, `go.mod`, `renovate.json`, `api/oapi-codegen.yaml`, `.mockery.yaml`, `web/icons/`, `e2e/demoshots/`.
>
> **Covers**: the generators and what each writes, the build, lint and format tasks, the tool directive and `go.sum`, the README screenshots, and how CI picks, orders and caches its jobs.
>
> **Load-bearing**: operations go through `task`; generated code is committed; a new CI job joins its stage's `needs`, the `!cancelled() && !failure()` guard and `ci-ok`.

## Code generation

- API: `go tool oapi-codegen --config api/oapi-codegen.yaml api/openapi.yaml` → `internal/server/restapi/gen.go` (package `restapi`) — regenerate after spec changes **and after a bump of the generator**.
  **A property the spec does not list as required is absent when it has no value, nullable or not**: `api/oapi-codegen.yaml`'s `struct-tags` template adds `omitempty` to every optional field, where oapi-codegen's own encodes an optional nullable one as `null`.
  Only a required nullable property is sent as `null`.
- ORM: `go generate ./ent` — regenerate after schema changes
- All codegen: `task generate` (runs `go tool oapi-codegen`, `go generate ./ent`, `go tool mockery`).
  `task generate:check` (CI's lint-go job) reruns it and fails when git then shows a change under `ent/` or `internal/` or in go.mod/go.sum, so run it on a committed tree.
  Versioned migrations: `task migrate:diff -- NAME` diffs the ent schema into a new migration.
- `web/app/lib/taglib.wasm` is the module `go.senan.xyz/taglib` embeds, committed so the upload sheet reads tags as the import does: `task generate:taglib` after bumping it, or an `audiotags` spec fails; on renovate's branches `renovate-pins.yaml` runs it.
- App icons: `task generate:icons` (`go run ./web/icons`, one file, filling through `golang.org/x/image/vector`; deliberately not part of `task generate`: run it only when the logo changes) renders every icon in `web/static/images` from `web/icons/logo.svg`.
  The outputs are committed, since `deploy/unraid/streamline.xml` links `favicon-512.png` on main by URL, and never edited by hand; the colours in `web/icons/main.go` are hardcoded copies of `--accent` and `--bg-deep`.
  Details in `design-system/MASTER.md` §8.
- After ent regen the LSP may report "undefined" for new fields/methods briefly; `task build:go` is the source of truth.

## Build

- Task runner: [Taskfile.yaml](../../Taskfile.yaml) — sole build orchestrator (no npm scripts).
- **Always** invoke operations via `task <target>`.
  Raw `go build`/`go test`/`ginkgo`/`golangci-lint`/`pnpm exec` bypass the Taskfile and drift from CI.
- Go tooling runs via the Go `tool` directive: `go tool {ginkgo,golangci-lint,oapi-codegen,mockery,air,govulncheck}` (`task vulncheck` runs the last, as CI does) — not system-installed; the flake devshell only ships `go`, `pnpm`, `go-task`, `biome`, etc.
- **A tool-directive module needs its full `h1:` in go.sum, and only the tool jobs notice when it doesn't.**
  `build`/`test`/`lint-go` never build those packages, so a `go.sum` carrying just the `/go.mod` hash resolves fine for them and fails in `vulncheck` (`go tool govulncheck`) and in `nix`, where the `streamline-lint` goModules derivation runs `go mod download` over the whole set — as a builder error inside a fixed-output derivation, which reads like broken code.
  `renovate.json` sets `postUpdateOptions: ["gomodTidy"]` so renovate can't open a PR in that state; a hand-edited go.mod needs `go mod tidy`, not `go get` alone.
- Full build: `task` (= `build:app` → `build:go`, which depends on `build:js` + `build:css` because assets are `//go:embed`-ed) → `go build -o streamline ./cmd`.
- Frontend: `task build:js` (Scalar docs bundle + Paraglide message compile + `routify build` + `vite build` for the SPA) and `task build:css` (TailwindCSS v4).
- Dev server: `task dev` — live reload via `go tool air` (`.air.toml`; rebuilds with `task build:app`, runs `streamline --config ./tmp/config.yaml`).
- Lint: `task lint` (`lint:go` golangci-lint + `lint:frontend` biome over the SPA and the static JS/CSS + `lint:ts` svelte-check).
  Format: `task fmt`, which is treefmt (configured in `flake.nix`): `golangci-lint fmt`, `biome format` over the static JS/CSS only — Biome's formatter changes what Svelte markup renders — and nixfmt.
  Biome, not prettier.
- Clean: `task clean`.
- README screenshots: `task docs:screenshots` (`e2e/demoshots`) boots a throwaway instance, seeds a demo library through a fake Torznab indexer and a fake qBittorrent with ffmpeg-made files, so imports and the held import are real, and shoots the twenty pages into `docs/assets/`.
  Only the calendar's release dates and the browser's view of `/system/info` (disk, public URL) are staged.
  Needs ffmpeg, a Chromium and the TMDB/TVDB/Hardcover keys; `CONTRIBUTING.md` has the usage.
- **CI runs a section only when its inputs change.**
  The `changes` job at the top of `.github/workflows/ci.yaml` holds one path filter per section (`go`, `frontend`, `biome`, `helm`, `chart`, `nix`), and every other job is skipped at the job level unless its filter matched.
  A frontend-only change runs the SPA jobs, `build`, the web e2e specs (`./e2e/web`) and the unit specs over the embedded assets (`./internal/server/web`), not the whole Go tree; `vulncheck` also runs on every push to main, since advisories arrive without a change.
  A new top-level file a section reads must be added to its filter, or a change to it runs nothing.
  **`nix` also runs when the vendored Go packages change**: `vendorHash` is over what `go mod vendor` copies, which a first import of a package from a module `go.sum` already names moves with no path to filter on, so `build` compares `modules.txt` with the base's (`.github/scripts/vendor-changed.sh`, a comparison it cannot make counting as a change) and `nix` runs on its filter or on that.
  **The jobs run in three stages, each waiting on the one before**: `vulncheck`, then the lints, `format` (`nix fmt -- --ci`, on every change, no filter) and `build`, then `test` and `nix`; a failure skips every later stage.
  Each later job's `if` starts `!cancelled() && !failure()`, so a job skipped by its own filter does not skip what follows it — a new job needs the same guard and the `needs` of its stage.
  **The Go jobs restore one cache that `build` and `test` save on main, under a key each** (`actions/cache/restore` in each job, `setup-go`'s own cache off): an entry is never rewritten once saved, and under `setup-go`'s shared key the first job to finish owned it, so `test` never got its modules or test binaries back.
  Every job asks for `test`'s entry first (every module, every test binary, saved after a whole-tree run), then `build`'s for the same `go.sum` set — saved a stage earlier and only while neither exists, which is what a run finds when the tests on main fail — then the newest `test` entry for that Go version and last the newest `build` one, so a PR that moves `go.sum` downloads only what it changed.
  The kind sits before the hash in the key (`go-<os>-<go version>-test-<hash>`) because keys match by prefix only.
  The key names the three `go.sum` files by path, never `**`, which would read `node_modules` after the pnpm install; a new Go module's `go.sum` goes in that list.
  **`ci-ok` is the one check branch protection requires**: a job skipped by its `if` reads as passing, and so does every job when `changes` itself fails, so it fails unless `changes` succeeded and every other job passed or was skipped — add a new job to its `needs`.
  CI and Helm E2E have **no concurrency group**: each CI run tests only its own diff, so a run cancelled or replaced by a newer one would leave its commit untested for good.
  The frontend-only path runs `task test:e2e E2E_TIMEOUT=4m`, since the timeout counts the build: on a 4-vCPU runner the web suite takes about 28s from a warm Go build cache and about 2m from a cold one, past the 1m15s default.
  `e2e/web` skips its whole suite when `CHROME_PATH` is unset; the `test` job points it at the runner's Chrome and fails when there is none.
  Biome runs at the version `biome.json`'s `$schema` names.
