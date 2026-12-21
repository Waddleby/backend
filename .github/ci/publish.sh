#!/usr/bin/env bash
set -euo pipefail
export COMMIT="$GITHUB_SHA"
BUILD_DATE=$(git show -s --format=%cI HEAD)
export BUILD_DATE
meta="$RUNNER_TEMP/images.json"
docker buildx bake -f deploy/release.hcl --metadata-file "$meta" --sbom=true --provenance=mode=max --push
chat=$(jq -er '.chat["containerimage.digest"]' "$meta")
agent=$(jq -er '.agent["containerimage.digest"]' "$meta")
python deploy/package.py "$VERSION" "$chat" "$agent" release

# Read from the immutable index, even if someone moves a registry tag mid-run.
for image in "backend@$chat" "agent@$agent"; do
  for arch in amd64 arm64; do
    docker buildx imagetools inspect "ghcr.io/waddleby/$image" \
      --format "{{ json (index .SBOM \"linux/$arch\").SPDX }}" |
      jq -e 'select(.spdxVersion and (.packages | length > 0))' > "release/${image%@*}-linux-$arch.spdx.json"
  done
done
jq -es --arg version "$(jq -er '.version' contracts/codex.lock.json)" '
  all(.[]; any(.packages[]; .name == "@openai/codex" and (.versionInfo | startswith($version + "-linux-"))))
' release/agent-linux-*.spdx.json >/dev/null
(cd release && sha256sum ./*.spdx.json >> SHA256SUMS && sha256sum --check SHA256SUMS)

helm push "release/waddleby-${VERSION#v}.tgz" oci://ghcr.io/waddleby/charts 2>&1 | tee "$RUNNER_TEMP/chart.log"
chart=$(awk '/^Digest: / { print $2 }' "$RUNNER_TEMP/chart.log")
[[ $chart =~ ^sha256:[a-f0-9]{64}$ ]]
helm pull oci://ghcr.io/waddleby/charts/waddleby --version "${VERSION#v}" \
  --destination "$RUNNER_TEMP" 2>&1 | tee "$RUNNER_TEMP/pull.log"
[[ $chart == "$(awk '/^Digest: / { print $2 }' "$RUNNER_TEMP/pull.log")" ]]
cmp "release/waddleby-${VERSION#v}.tgz" "$RUNNER_TEMP/waddleby-${VERSION#v}.tgz"
printf 'chat=%s\nagent=%s\nchart=%s\n' "$chat" "$agent" "$chart" >> "$GITHUB_OUTPUT"

cat > "$RUNNER_TEMP/notes.md" <<NOTES
[Installation, verification and rollback](https://github.com/$GITHUB_REPOSITORY/blob/$GITHUB_SHA/deploy/releases.md)

Download **waddleby-$VERSION.tar.gz** for Docker Compose or **waddleby-${VERSION#v}.tgz** for Helm.
Both pin the Linux AMD64 and ARM64 image indexes. Each platform has an SPDX inventory.

~~~
ghcr.io/waddleby/backend@$chat
ghcr.io/waddleby/agent@$agent
oci://ghcr.io/waddleby/charts/waddleby@$chart
~~~
NOTES
