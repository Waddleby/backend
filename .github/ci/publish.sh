#!/usr/bin/env bash
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/retry.sh"
export COMMIT="$GITHUB_SHA"
if [[ $GITHUB_REF == refs/heads/main ]]; then
  [[ $GITHUB_EVENT_NAME == push && $GITHUB_REF_PROTECTED == true && $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]]
  export VERSION="sha-$GITHUB_SHA"
  # main-binaries.sh compiled these with a warm cache. Releases compile in Docker from scratch.
  source=(main --push --set "*.contexts.binaries=bin/image")
else
  # The release job has already checked the tag signature and target.
  [[ $GITHUB_EVENT_NAME == workflow_dispatch && $GITHUB_REF == "refs/tags/$VERSION" && $APPROVED_COMMIT == "$GITHUB_SHA" ]]
  # Push by digest. promote-images.sh adds the version tag after signing, so an
  # interrupted release leaves nothing under that version and can run again.
  source=(--set '*.tags=')
  for target in chat:backend agent:agent browser:browser browser-control:browser-control; do
    source+=(--set "${target%:*}.output=type=image,name=ghcr.io/waddleby/${target#*:},push-by-digest=true,push=true")
  done
fi
BUILD_DATE=$(git show -s --format=%cI HEAD)
export BUILD_DATE
meta="$RUNNER_TEMP/images.json"
docker buildx bake -f deploy/release.hcl --metadata-file "$meta" --sbom=true --provenance=mode=max "${source[@]}"
chat=$(jq -er '.chat["containerimage.digest"]' "$meta")
agent=$(jq -er '.agent["containerimage.digest"]' "$meta")
printf 'chat=%s\nagent=%s\n' "$chat" "$agent" >> "$GITHUB_OUTPUT"
if [[ $GITHUB_REF == refs/heads/main ]]; then exit 0; fi
browser=$(jq -er '.browser["containerimage.digest"]' "$meta")
control=$(jq -er '.["browser-control"]["containerimage.digest"]' "$meta")
printf 'browser=%s\ncontrol=%s\n' "$browser" "$control" >> "$GITHUB_OUTPUT"

# The newest web app that this commit was tested with. Installations can change it on their own.
web=$(bash "$(dirname "${BASH_SOURCE[0]}")/web-images.sh")
web=${web%% *}
python deploy/package.py "$VERSION" "$chat" "$agent" "${web#*@}" "$browser" "$control" release

# Read from the immutable index, even if someone moves a registry tag mid-run.
for image in "backend@$chat" "agent@$agent" "browser@$browser" "browser-control@$control"; do
  for arch in amd64 arm64; do
    docker buildx imagetools inspect "ghcr.io/waddleby/$image" \
      --format "{{ json (index .SBOM \"linux/$arch\").SPDX }}" |
      jq -e 'select(.spdxVersion and (.packages | length > 0))' > "release/${image%@*}-linux-$arch.spdx.json"
  done
done
(cd release && sha256sum ./*.spdx.json >> SHA256SUMS && sha256sum --check SHA256SUMS)

push_chart() { helm push "release/waddleby-${VERSION#v}.tgz" oci://ghcr.io/waddleby/charts 2>&1 | tee "$RUNNER_TEMP/chart.log"; }
pull_chart() {
  helm pull oci://ghcr.io/waddleby/charts/waddleby --version "${VERSION#v}" \
    --destination "$RUNNER_TEMP" 2>&1 | tee "$RUNNER_TEMP/pull.log"
}
retry push_chart
chart=$(awk '/^Digest: / { print $2 }' "$RUNNER_TEMP/chart.log")
[[ $chart =~ ^sha256:[a-f0-9]{64}$ ]]
retry pull_chart
[[ $chart == "$(awk '/^Digest: / { print $2 }' "$RUNNER_TEMP/pull.log")" ]]
cmp "release/waddleby-${VERSION#v}.tgz" "$RUNNER_TEMP/waddleby-${VERSION#v}.tgz"
printf 'chart=%s\n' "$chart" >> "$GITHUB_OUTPUT"

# The signed tag message carries the highlights and upgrade steps.
git for-each-ref "refs/tags/$VERSION" --format='%(contents:body)' > "$RUNNER_TEMP/notes.md"
cat >> "$RUNNER_TEMP/notes.md" <<NOTES

[Installation, verification and rollback](https://github.com/$GITHUB_REPOSITORY/blob/$GITHUB_SHA/deploy/releases.md)

Download **waddleby-$VERSION.tar.gz** for Docker Compose or **waddleby-${VERSION#v}.tgz** for Helm.
Both pin the Linux AMD64 and ARM64 image indexes. Each platform has an SPDX inventory.

~~~
ghcr.io/waddleby/backend@$chat
ghcr.io/waddleby/agent@$agent
$web
ghcr.io/waddleby/browser@$browser
ghcr.io/waddleby/browser-control@$control
oci://ghcr.io/waddleby/charts/waddleby@$chart
~~~
NOTES
