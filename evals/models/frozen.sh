#!/bin/sh
# Runs the comparison with the instructions, tools and graders of a stored run.
#   sh evals/models/frozen.sh 2026-12 try --model NAME --levels low,medium --price 40,2,200 --dir DIR
# It builds that commit in a temporary worktree. Your checkout stays as it is.
set -eu
run=$1
shift
cd "$(dirname "$0")/../.."
store=$PWD/evals/models
manifest=$store/results/$run/manifest.json
commit=$(sed -n 's/^ *"commit": *"\([0-9a-f]*\)".*/\1/p' "$manifest")
fetch=$(sed -n 's/^ *"fetch": *"\([A-Za-z0-9/._-]*\)".*/\1/p' "$manifest")
[ -n "$commit" ] || { echo "$manifest names no commit" >&2; exit 1; }
if ! git cat-file -e "$commit^{commit}" 2>/dev/null; then
  git fetch origin "${fetch:-$commit}"
fi
if ! git cat-file -e "$commit^{commit}" 2>/dev/null; then
  echo "Commit $commit is missing. In a shallow clone run: git fetch --unshallow" >&2
  exit 1
fi
work=$(mktemp -d)
trap 'git worktree remove --force "$work/source" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT INT TERM
git worktree add --quiet --detach "$work/source" "$commit"
(cd "$work/source" && go build -o "$work/waddleby" ./cmd/waddleby)
# The graders of that commit belong to its results.
WADDLEBY_EVALS_ROOT=$work/source "$work/waddleby" eval models "$@" --store "$store" --instructions frozen
