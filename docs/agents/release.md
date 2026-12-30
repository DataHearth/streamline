# Release

> **Read before touching** `.taskfiles/release.yaml`, `.goreleaser.yaml`, `cliff.toml`, `cliff.chart.toml`, `.github/workflows/{release,image,chart,pr-image,pr-image-cleanup}.yaml`, `.github/actions/release-notes`, `.github/scripts/pr-image/`.
>
> **Covers**: the app and chart release tasks, the changelogs, the artifacts, the PR images and the release notes.
>
> **Load-bearing**: the release tasks publish for real; the model that writes the notes is never load-bearing; nothing that deletes a PR image can reach a release tag.

- App and chart version independently, but they release the same way, so both live in one `release` namespace (`.taskfiles/release.yaml`).
  App: `task release:app VERSION=X.Y.Z`, which is `release:app:changelog` (regenerates the CHANGELOG **and rewrites `version ? "X.Y.Z"` in `nix/package.nix`** — `nix build` has no tag to read, so a nix install would otherwise report the previous release forever; `app:tag` refuses to tag until both are on main — commits them on their own revision and advances `main`) then `release:app:tag` (tags `main`, push fans out to `.github/workflows/{release,image}.yaml`).
  Chart: `task release:chart VERSION=X.Y.Z`, which is `release:chart:bump` (rewrites `version` in `deploy/helm/streamline/Chart.yaml`, regenerates `deploy/helm/streamline/CHANGELOG.md`, commits both, advances `main`) then `release:chart:tag` (tags `chart-vX.Y.Z`, triggers `.github/workflows/chart.yaml`); run the two apart to review the bump commit before the tag goes out.
  **A chart change lands without a bump**: only a `chart-v*` tag publishes and `release:chart:bump` writes the version it tags, so the version moves once, at release time, against the whole diff since the last chart tag. lint-helm refuses only a version *below* main's on a pull request (a stale branch overwriting `Chart.yaml`).
  Both take `VERSION` as bare semver; a leading `v` is accepted and stripped, so the same string works for either.
  The tag prefix is the task's business — `v` for the app, `chart-v` for the chart.
  The shared halves are `release:_changelog` and `release:_tag`, internal and the only place the jj-vs-git commit dance and the tag push are written.
  **`_changelog` fetches and cuts its revision from `main@origin`, never from `@`** — `jj new` on `@` sealed the empty working-copy commit into released history — and **`_tag` pushes `main` with the tag** (`jj git push --remote origin -b main --tag`): pushing the tag alone left `main` local, renovate moved origin's underneath it, and the next fetch made `main` conflicted.
  `_tag` is all-jj since jj 0.45 — the tags it writes are lightweight, not annotated, which nothing here reads.
- Artifacts come from goreleaser (`.goreleaser.yaml`): CGO-free binaries for linux/darwin/windows × amd64/arm64, archives carry `config.example.yaml`, `checksums.txt` is cosign-signed (bundle format), one SPDX SBOM per archive.
  Images are cosign-signed keyless + SBOM-attested + grype-scanned in `image.yaml`.
- **PR images live in their own package, `ghcr.io/datahearth/streamline-pr`**, so nothing that deletes them can reach a release tag.
  `pr-image.yaml` builds each same-repo, non-Renovate PR's **head** commit (not the merge commit) whenever the PR touches an image input.
  It builds `linux/amd64` only, with `provenance: false` and `sbom: false` so each push is one package version.
  It pushes `pr-<n>` and `pr-<n>-<sha7>`, each with a `-vaapi` twin.
  It reads main's build cache and never writes one, and grype only reports.
  `pr-image-cleanup.yaml` runs on `closed` and in a daily sweep.
  It uses `.github/scripts/pr-image/prune.sh` from the default branch: a version goes only when **every** tag on it is `pr-<n>` or starts with `pr-<n>-`, which is why each push also carries a commit tag (the next push moves `pr-<n>` off the old version).
  The sweep also deletes untagged versions older than a day.
  The script never deletes the package's last tagged version, which GHCR refuses.
  The two workflows share the concurrency group `pr-image-<n>`, so closing a PR cancels its running build.
  Fork PRs are deliberately unsupported: their `pull_request` token is read-only, and building under `pull_request_target` is ruled out.
  A new GHCR package is private, so `streamline-pr` has to be made public by hand once, after its first publish.
- Both tags publish a GitHub release, and both bodies come from `.github/actions/release-notes` (composite): it extracts the version's CHANGELOG section, pipes it to the Claude CLI to rewrite as operator-facing notes (installed from `claude.ai/install.sh`, run from `RUNNER_TEMP` with the section on stdin and no tool granted — no file writes, no repo access), then appends the caller's install/verify footer.
  **Both workflows run it in a separate `notes` job** (`contents: read`, `persist-credentials: false`, workflow-level `permissions: {}`) and hand the file to the publishing job as an artifact: the installer is an unpinned `curl | bash`, and in the publishing job it ran beside the checkout's persisted token, cosign's OIDC token and the tree GoReleaser signs.
  `anthropics/claude-code-action` is deliberately *not* used: it rejects `push` outright (`Unsupported event type: push`) and both release lines are tag-push triggered, so the step never once ran under it.
  **The model is never load-bearing**: the step is `continue-on-error` and skipped entirely without `CLAUDE_CODE_OAUTH_TOKEN`, and empty output falls back to the raw changelog section — which is exactly what shipped before.
  A *missing* changelog section still fails the release, since that is our mistake and not the model's.
  The chart release is created with `--latest=false` so it does not displace the app release on the releases page.
- `release:app` / `release:app:tag` / `release:chart` / `release:chart:tag` / `release:image` / `release:helm` publish for real and have no dry-run.
  Both end-to-end targets commit *before* they reach the half that pushes, so a dry check must be `task --dry`, never a real run with a deliberately bad VERSION.
  Never run one to "test" it — only exercise a precondition's failure path.

## Changelogs

- `CHANGELOG.md` — generated from conventional commits by git-cliff (`task release:app:changelog VERSION=X.Y.Z`); don't hand-write entries.
  Commits touching `deploy/helm/**` are excluded — those belong to `deploy/helm/streamline/CHANGELOG.md`, generated the same way but off `chart-v*` tags by `release:chart:bump` and packaged into the chart tarball.
  Two configs: `cliff.toml` (app) and `cliff.chart.toml` (chart).
  They exist separately only because `commit_parsers` differs and git-cliff exposes that neither as a flag nor as an env override — the chart promotes `chore(helm)` and `chore(deps)` into Changed, since a chart release is often nothing but those and cliff.toml's blanket chore skip produced a heading with nothing under it.
  The `chore(helm): chart vX.Y.Z` bump commit is skipped there, or it lands as an entry inside its own section.
  The templates are duplicated between the two files — keep them in sync.
  Path scope stays at each call site (`--exclude-path` for the app, `--include-path` for the chart), so a commit touching app *and* chart appears in both.
