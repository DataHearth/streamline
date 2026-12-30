# Testing

> **Read before touching** a suite file, `.taskfiles/test.yaml`, `internal/testutil/`, `e2e/`, `.mockery.yaml`.
>
> **Covers**: the test tasks and how they split the packages, the e2e timeout and suite order, the container and upstream specs that skip themselves, suite files, background work and leak checks, and mocks.
>
> **Load-bearing**: keep `"e2e"` on the `Label(` line; a spec stops the background work of the service it builds.

- Framework: Ginkgo (Describe/Context/It/By) + Gomega assertions
- Mocks: Mockery (`go tool mockery`) — config in `.mockery.yaml`, generated to `internal/<pkg>/mocks/`
- Run tests: `task test:unit` / `task test:integration` / `task test:e2e` / `task test` / `task test:coverage` — all `go tool ginkgo run -r --keep-going`; the first three and `test:coverage` (`!e2e`) carry a label filter, `task test` (and `test:e2e`) build the frontend first (`build:js` + `build:css`, skipped when unchanged), then `task test` runs every spec exactly once in two passes over disjoint package sets with no label filter (`E2E_PACKAGES` first and alone, then `REST_PACKAGES`, every other package holding a spec; one JUnit file each under `JUNIT_DIR`), so its reports list as skipped only specs that skip themselves — a label-filtered pass would list every spec it filtered out as skipped, and the two-filter split reported 362 phantom skips; forward extra args via `CLI_ARGS`, narrow with `LABEL_FILTER=` (not on `task test`)
- `task test:e2e` is capped at `--timeout=1m15s` (`E2E_TIMEOUT` overrides it; CI's frontend-only path sets `4m` for a cold build cache) and points ginkgo only at the packages holding a spec whose `Label(` line names `"e2e"` (`E2E_PACKAGES`, derived by grep, so keep that label on the `Label(` line).
  The packages importing `e2e/containers` come last in that list: ryuk removes a suite's containers 10 s after it ends, and Chrome drops its in-flight requests when their interfaces go (`ERR_NETWORK_CHANGED`), which left a page of `e2e/web` blank until its spec timed out.
  A build counts against the timeout, and building every suite stalled the API suite's SQLite fsyncs until it failed in `BeforeSuite`.
  `CLI_ARGS` replaces the package list.
  `apptest.Start` also sets `TMPDIR` to `/dev/shm` where it exists, so the app's database and config are in memory: on disk, building the whole tree stalled a request past the e2e client's 10 s timeout.
  A browser click under the same load timed out too, which is why `task test` runs e2e apart from those builds.
- `task test:e2e:containers` — container-backed e2e (Docker + `STREAMLINE_E2E_CONTAINERS=1`, 5m timeout); hermetic `test:e2e` excludes `containers`-labeled specs.
  `task test` selects them and they skip themselves unless `STREAMLINE_E2E_CONTAINERS` is set and Docker answers; CI's `test` job sets it and installs ffmpeg (the `ffmpeg`/`transcoding` e2e specs skip without it on PATH), so on CI the only skips left are the upstream Cardigann specs (`STREAMLINE_CARDIGANN_UPSTREAM`, the weekly workflow) and the ones that need root.
- Run single suite: `task test:unit -- ./internal/metadata/...`
- Each Ginkgo suite has a dedicated `<pkg>_suite_test.go` (the three `internal/utils/*` packages inline it in their single test file) with `TestX` + `RunSpecs` + `BeforeSuite(func() { DeferCleanup(testutil.InstallSlog()) })` — `testutil.InstallSlog()` routes `slog.Default` to GinkgoWriter for the suite's lifetime.
- **A spec that builds a book, movie, series, music or bulk import service stops its background work before the spec's database, config and mocks go**: wrap the service in the package's `stopAfterSpec` (music: `newEnv`, which lists it in `built`), whose suite-level `AfterEach` calls `testutil.StopBackground`.
  Those suites and `internal/media/background`'s call `testutil.FailOnLeaks()` from a suite-level `BeforeEach`, so a spec that leaves a goroutine running fails itself; a fixture a `DeferCleanup` stops later needs an ignore at the stop call.
  Rules in `docs/agents/media-lifecycle.md`, "Background work of the media services".
- Mocks emit to `internal/<pkg>/mocks/mock_<Name>.go` — type `Mock<Name>`, constructor `NewMock<Name>(GinkgoT())`
- Regenerate mocks after interface changes: `go tool mockery`
- Span-instrumented funcs wrap ctx via `tracer.Start(...)`, breaking exact-ctx mock matchers.
  Use `mock.Anything` for the ctx param in `.EXPECT().Fn(mock.Anything, ...)` calls.
