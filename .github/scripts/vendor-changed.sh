#!/usr/bin/env bash
# Prints `changed=true` when the Go packages `go mod vendor` copies for this
# tree differ from the ones it copies for the commit given as $1, else
# `changed=false`. Anything that keeps the comparison from being made (a base
# that cannot be fetched, a vendoring that fails) prints `changed=true`.
set -uo pipefail

base="${1:-}"
tmp="$(mktemp -d)"
trap 'git worktree remove --force "$tmp/base" >/dev/null 2>&1; rm -rf "$tmp"' EXIT

compare() {
  [ -n "$base" ] || return 2
  git cat-file -e "$base^{commit}" 2>/dev/null ||
    git fetch --quiet --no-tags --depth=1 origin "$base" || return 2
  git worktree add --quiet --detach "$tmp/base" "$base" || return 2
  go mod vendor -o "$tmp/head-vendor" || return 2
  (cd "$tmp/base" && go mod vendor -o "$tmp/base-vendor") || return 2
  diff "$tmp/base-vendor/modules.txt" "$tmp/head-vendor/modules.txt" >&2
}

compare >&2
case $? in
  0) echo "changed=false" ;;
  1) echo "changed=true" ;;
  *)
    echo "::warning::could not compare the vendored Go packages with ${base:-the base}" >&2
    echo "changed=true"
    ;;
esac
