#!/usr/bin/env bash
# Release the backend from main. No pull request: the signed tag is the version.
# deploy/release.sh 0.1.0-beta.16 notes.txt
set -euo pipefail
version=v${1:?version, such as 0.1.0-beta.16} notes=${2:?file with the highlights and upgrade steps}
[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta|rc)\.[0-9]+)?$ && -s $notes ]] || { echo "Give a version and a file with notes." >&2; exit 1; }
repo=Waddleby/backend
git fetch --quiet origin main
commit=$(git rev-parse origin/main)
if git ls-remote --exit-code --tags origin "refs/tags/$version" >/dev/null; then echo "$version exists. Tags are permanent." >&2; exit 1; fi
last=$(gh release list --repo "$repo" --limit 1 --json tagName --jq '.[0].tagName')
echo "$repo $version from ${commit:0:7}, after $last:"
git log --oneline "$last..$commit" 2>/dev/null || true
echo "Migrations since then: $(git diff --name-only --diff-filter=A "$last" "$commit" -- 'migrations/*.sql' 2>/dev/null | wc -l | tr -d ' ')"
if [[ ${YES:-} != 1 ]]; then read -rp "Sign, rehearse and publish? [y/N] " answer; [[ $answer == y ]] || exit 1; fi
{ echo "Waddleby $version"; echo; cat "$notes"; } | git tag --sign "$version" "$commit" --cleanup=verbatim --file=-
git push origin "refs/tags/$version"

# Wait for the newest run of this tag that the given event started.
follow() {
  local run=
  for _ in {1..30}; do
    run=$(gh run list --repo "$repo" --workflow release.yml --branch "$version" --event "$1" --limit 1 --json databaseId --jq '.[0].databaseId // empty')
    if [[ -n $run ]]; then break; fi
    sleep 2
  done
  gh run watch "${run:?The workflow did not start}" --repo "$repo" --exit-status --interval 10 >/dev/null
}
echo "Rehearsing"; follow push
gh workflow run release.yml --repo "$repo" --ref "$version" -f "approved_commit=$commit"
echo "Publishing"; follow workflow_dispatch
gh release view "$version" --repo "$repo" --json url --jq .url
