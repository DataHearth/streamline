# Issue triage

> **Read before touching** `.github/labels.yml`, `.github/workflows/labels.yaml`, `.github/workflows/issue-triage.yaml`, `.github/scripts/triage/`.
>
> **Covers**: the label file, the triage workflow and its limits, `needs-triage`, and why native issue types are not set.
>
> **Load-bearing**: labels change in `labels.yml`, never in the UI; the job holding the Claude token never gets repository write.

- `.github/labels.yml` is every label the repo carries, grouped `type | status | area | maintainer | renovate`; `labels.yaml` syncs it on push to main (create, update, rename an `aliases` entry in place — never delete).
  **Add or rename a label in that file, never through the UI**: the triage allowlist is derived from it, and a description doubles as Claude's guidance for when the label fits (100 characters max).
- `issue-triage.yaml` runs `claude -p` itself (Haiku, the CLI pinned by `CLAUDE_CODE_VERSION`, authenticated by workload identity federation: the job writes its GitHub OIDC token to `ANTHROPIC_IDENTITY_TOKEN_FILE`, refreshed every 4 minutes, and the CLI trades it through the Claude Console rule named by the four `ANTHROPIC_*` variables; no key is stored) on `issues: opened`, and on `workflow_dispatch` as a backfill (given numbers, or every issue).
  Anyone who can open an issue starts it, so the job holds an issues-only `GITHUB_TOKEN`, a `.github/`-only sparse checkout, and **no tool but three wrappers** in `.github/scripts/triage/`: `gh.sh` (read-only), `edit-issue.sh` (labels of the permitted groups only, at most two `area/*`, `needs-info` never on a maintainer's issue) and `comment-issue.sh` (one per run, new issue from an outside author only, no @-mention).
  Every limit comes from the event payload or `labels.yml`, never from an argument.
  A backfill touches `type` and `area` only and never comments.
  **Never move it back to `anthropics/claude-code-action`**: runs the action starts bill as Claude Code, which the Console's monthly API credits do not cover, and fail with "Credit balance is too low".
- `needs-triage` is the workflow's own marker: set at the start, cleared by `finish.sh` after a successful run — an issue still carrying it is one the run failed on.
  **Native Issue Types are not set**: they are an organization feature and this repository belongs to a personal account — the `type` update answers 200 and keeps nothing for the Actions token (with or without `contents: write`) and for the owner's token alike.
  The type labels carry it.
  Should the repo move to an organization, setting a type takes push access: give it its own job, **never** repository write in the job holding the Claude token.
