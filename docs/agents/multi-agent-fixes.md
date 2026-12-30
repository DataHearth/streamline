# Multi-agent fix workflows

> **Read before** splitting a batch of fixes between several agents.
>
> **Covers**: grouping findings, seeding worktrees, commits as the handover, integration, codegen, verification and clean-up.
>
> **Load-bearing**: two agents never edit one file; agents commit on their own branch and publish nothing; codegen and verification are the main session's.

Convention for landing a batch of independent fixes (audit findings, review comments, a bug list).
Iterate on this as we learn.

- **Group findings by file ownership first.**
  Two agents editing one file is the failure mode; disjoint file domains are what make the rest safe.
  One group per domain (e.g. `restapi/`, `download+importer`, `middleware+web`, `auth+db+ent`).
- **One workflow per group, one agent per finding.**
  Each fix agent runs with `isolation: 'worktree'` so it can never see or clobber another's tree.
  Agents fix *only* their assigned finding — no drive-by refactors, no fixing things they notice.
- **Seed every worktree before the agents build.**
  A fresh worktree cannot compile *anything* importing `web`: all four `go:embed` inputs are gitignored — `web/static/css/style.css`, `web/static/css/docs.min.css`, `web/static/js/docs.min.js`, `web/static/dist/`.
  The failure reads `pattern static/css/docs.min.css: no matching files found`, which looks like broken code and is not.
  Copy them in from the main checkout right after launch (they stay gitignored, so they never pollute a patch); re-run the copy as assemble-phase worktrees appear.
  Building them per-worktree instead costs a full pnpm+vite+tailwind cycle per agent.
- **Agents commit; they do not emit patches.**
  Every fix agent ends by committing its work on its worktree's own branch, one commit per finding, with a real Conventional Commits subject.
  Integration is then a merge/cherry-pick against a shared ancestor — a proper 3-way merge that understands moved and adjacent hunks.
  Patch files were the earlier convention and they mangle exactly this: a flat diff has no base, so two agents editing neighbouring lines of one file produce hunks that apply cleanly in isolation and silently mis-stack when combined.
  Commits carry the base; diffs don't.
  - Inside a harness worktree the agent uses `git commit` (the worktree is a git worktree, not a jj workspace — this is the "raw git plumbing" exception, not a licence to use git elsewhere).
    The integrating session brings the work across with jj, which sees those commits after its automatic import.
  - If a patch file is ever unavoidable, generate it with `git diff --no-ext-diff`: this machine sets `diff.external = difft`, so a bare `git diff > x.patch` writes difftastic's *rendered* output — diff-shaped, no `---`/`+++`/`@@`, and `git apply` rejects it with "No valid patches in input".
    Applying is unaffected; only generation.
- **Agents never write to the main working copy.**
  A per-workflow assemble agent merges the group's commits in its own worktree, resolves intra-group overlap, verifies `task build:go`, and leaves a single reviewable branch.
- **The main session integrates.**
  Workflows finish in any order; the session reviews each group's commits, brings them into the working copy, and verifies — serialized, so nothing races on the tree.
  Never let a workflow write to main itself.
- **Codegen runs once, at the end, in the main tree.**
  `task generate` / `task migrate:diff` rewrite `ent/*` and `internal/*/mocks/*`; per-workflow codegen produces conflicting generated files against a partial tree.
  Agents may run it inside their worktree to compile-check, but must keep generated output out of the commits they hand over.
  Migrations from `task migrate:diff` *are* handed over, unedited.
- **Verification is the session's, after integration** — `task build:go`, `task lint:go`, `task test:unit` over the merged result.
  A group that passed alone can still break the merge.
- **Clean up after integration.**
  Remove each group's worktrees and their `worktree-*` branches once its work is in and verified.
  They live under `.claude/worktrees/` *inside* the repo, so until they go the editor/LSP indexes every half-finished agent tree and reports its errors as if they were yours.
- Agents get no history rewriting and no publishing: no `jj`, no rebase/amend of anything they did not create, no push, no `task dev`, no `task release:*`.
