#!/usr/bin/env bash
# Is there a newer Chromium than the one that is published? Writes to
# GITHUB_OUTPUT what to build. An unreadable image counts as outdated, because
# building once too often does no harm.
set -euo pipefail
[[ $GITHUB_REPOSITORY == Waddleby/backend && $GITHUB_REF == refs/heads/main ]]
release=$(gh api "repos/$GITHUB_REPOSITORY/releases?per_page=20" --jq '[.[] | select(.draft == false)][0].tag_name')
[[ $release =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-(alpha|beta|rc)\.[0-9]+)?$ ]]
# One tag for each release, so nobody gets a browser from another release than their control part.
image=ghcr.io/waddleby/browser:${release#v}-chromium
# The test of an older release would build an image of its own instead of testing the new one.
if ! git show "refs/tags/$release:deploy/release.hcl" | grep '^target "browser" {' >/dev/null ||
  ! git show "refs/tags/$release:browser/service/test/live.sh" | grep BROWSER_IMAGE >/dev/null; then
  echo "$release has no browser image yet, or can't test a finished one."
  echo update=false >> "$GITHUB_OUTPUT"
  exit 0
fi
# Security fixes come first to Debian's own server, which this base image asks.
debian=$(docker run --rm "$(git show "refs/tags/$release:browser/chrome/Dockerfile" | sed -n 's/^FROM \(.*debian:.*\) AS browser$/\1/p')" \
  sh -c 'apt-get -qq update >&2 && apt-cache policy chromium' | awk '/Candidate:/ { print $2 }')
[[ $debian =~ ^[0-9]+(\.[0-9]+){3}-[0-9A-Za-z.~+]+$ ]]
version() {
  docker buildx imagetools inspect "$image" --format "{{json (index .SBOM \"linux/$1\").SPDX}}" |
    jq -r '.packages[] | select(.name == "chromium") | .versionInfo' | head -1
}
amd64=$(version amd64) || amd64=
arm64=$(version arm64) || arm64=
echo "Published for $release: ${amd64:-nothing} on AMD64, ${arm64:-nothing} on ARM64. Now: $debian."
if [[ $amd64 == "$debian" && $arm64 == "$debian" ]]; then update=false; else update=true; fi
printf 'update=%s\nrelease=%s\nchromium=%s\n' "$update" "$release" "$debian" >> "$GITHUB_OUTPUT"
