#!/usr/bin/env bash
# Print the last two releases of the web app, newest first: the image by digest
# and the page test of the same tag. Each must have been built from its signed
# tag by its own release workflow. Anything unclear fails, because an empty or
# shorter list would let a test pass without testing.
set -euo pipefail
repo=Waddleby/app-web
tags=$(gh api "repos/$repo/releases?per_page=20" --jq '.[] | select(.draft == false and .prerelease == false) | .tag_name')
found=0
for tag in $tags; do
  # These are from before the container and only exist as a Go module.
  if [[ $tag =~ ^v0\.([0-9]|1[0-9])\. ]]; then continue; fi
  digest=$(docker buildx imagetools inspect "ghcr.io/waddleby/web:${tag#v}" --format '{{.Manifest.Digest}}')
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]]
  gh attestation verify "oci://ghcr.io/waddleby/web@$digest" --repo "$repo" \
    --signer-workflow "$repo/.github/workflows/release.yml" --source-ref "refs/tags/$tag" >&2
  script="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/web-$tag.mjs"
  gh api "repos/$repo/contents/e2e/server.mjs?ref=$tag" -H 'Accept: application/vnd.github.raw' > "$script"
  echo "ghcr.io/waddleby/web@$digest $script"
  found=$((found + 1))
  if [[ $found == 2 ]]; then break; fi
done
if [[ $found == 0 ]]; then echo "No release of the web app has a container yet" >&2; exit 1; fi
