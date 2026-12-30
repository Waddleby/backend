#!/usr/bin/env bash
# No credentials or network. This repository and its signing key are temporary.
set -euo pipefail
ci=$(cd "$(dirname "$0")" && pwd)
temp=$(mktemp -d)
trap 'rm -rf "$temp"' EXIT
reject() {
    if "$@" >/dev/null 2>&1; then echo "Expected rejection: $1" >&2; exit 1; fi
}
cd "$temp"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
unset APPROVED_COMMIT
git init --quiet --initial-branch=main
git config user.name Fixture
git config user.email test@example.invalid
git config gpg.format ssh
ssh-keygen -q -t ed25519 -N '' -f signer
git config user.signingkey "$temp/signer"
git -c commit.gpgsign=false commit -qm 'feat: first version' --allow-empty
base=$(git rev-parse HEAD)
git -c commit.gpgsign=false commit -qm 'fix(api)!: change response' --allow-empty
GITHUB_SHA=$(git rev-parse HEAD)
export GITHUB_SHA GITHUB_EVENT_PATH="$temp/event.json"
printf '{"pull_request":{"base":{"sha":"%s"},"head":{"sha":"%s"},"title":"fix(api)!: change response"}}' "$base" "$GITHUB_SHA" > "$GITHUB_EVENT_PATH"
python3 "$ci/conventional.py"
reject python3 "$ci/conventional.py" 'misc: patch'
reject python3 "$ci/conventional.py" 'feat(): no scope'
reject python3 "$ci/conventional.py" 'fix: '
reject python3 "$ci/conventional.py" 'Merge some changes'
cat >gh <<'EOF'
#!/usr/bin/env bash
[[ $2 == repos/example/backend/pulls/17 ]] || exit 1
printf '{"title":"%s"}' "$FIXTURE_TITLE"
EOF
chmod +x gh
export GITHUB_REPOSITORY=example/backend
echo '{"merge_group":{"head_ref":"refs/heads/gh-readonly-queue/main/pr-17-aabbcc"}}' > "$GITHUB_EVENT_PATH"
PATH="$temp:$PATH" FIXTURE_TITLE="fix(api): preserve drafts" python3 "$ci/conventional.py"
PATH="$temp:$PATH" FIXTURE_TITLE="renamed after review" reject python3 "$ci/conventional.py"

git update-ref refs/remotes/origin/main HEAD
export GITHUB_REF_TYPE=tag GITHUB_REF_NAME=v0.1.0-beta.1
export GITHUB_REF="refs/tags/$GITHUB_REF_NAME"
git tag -s "$GITHUB_REF_NAME" -m test
RELEASE_SIGNERS="fixture namespaces=\"git\" $(cat signer.pub)"
export RELEASE_SIGNERS
verify() { bash "$ci/verify-release.sh" "$@"; }
verify
reject verify --publish
APPROVED_COMMIT="$GITHUB_SHA" verify --publish
APPROVED_COMMIT="$base" reject verify --publish
RELEASE_SIGNERS='' reject verify
ssh-keygen -q -t ed25519 -N '' -f other
RELEASE_SIGNERS="fixture $(cat other.pub)" reject verify
git tag v1.0.0 HEAD
GITHUB_REF_NAME=v1.0.0 GITHUB_REF=refs/tags/v1.0.0 reject verify
git update-ref refs/tags/v1.1.0 "$GITHUB_REF"
GITHUB_REF_NAME=v1.1.0 GITHUB_REF=refs/tags/v1.1.0 reject verify
git update-ref refs/remotes/origin/main "$base"
reject verify

# Exercise both image names and real Bake configuration without publishing.
export BUILD_DATE=2026-01-01T00:00:00Z COMMIT="$GITHUB_SHA"
for version in "sha-$GITHUB_SHA" v1.2.3 v1.2.3-beta.1; do
    VERSION="$version" docker buildx bake -f "$ci/../../deploy/release.hcl" --print |
      jq -e --arg version "$version" --arg tag "${version#v}" '
        .target.chat.tags == ["ghcr.io/waddleby/backend:" + $tag] and
        .target.agent.tags == ["ghcr.io/waddleby/agent:" + $tag] and
        .target.browser.tags == ["ghcr.io/waddleby/browser:" + $tag] and
        .target["browser-control"].tags == ["ghcr.io/waddleby/browser-control:" + $tag] and
        all(.target[]; .args.VERSION == $version and (.platforms | sort) == ["linux/amd64","linux/arm64"])
      ' >/dev/null
done
# A commit on main publishes no browser.
VERSION="sha-$GITHUB_SHA" docker buildx bake -f "$ci/../../deploy/release.hcl" main --print | jq -e '.target | keys == ["agent", "chat"]' >/dev/null

export GITHUB_REPOSITORY=Waddleby/backend RUNNER_TEMP="$temp" GITHUB_OUTPUT="$temp/output"
export CHAT_DIGEST="sha256:$(printf '%064d' 1)" AGENT_DIGEST="sha256:$(printf '%064d' 2)" WEB_DIGEST="sha256:$(printf '%064d' 4)"
export BROWSER_DIGEST="sha256:$(printf '%064d' 5)" CONTROL_DIGEST="sha256:$(printf '%064d' 6)"
export GITHUB_REF=refs/heads/main GITHUB_REF_PROTECTED=true GITHUB_EVENT_NAME=push
export HEAD_SHA="$GITHUB_SHA" APPROVED_COMMIT="$GITHUB_SHA" VERSION=main
cat >gh <<'EOF'
#!/usr/bin/env bash
if [[ "$1 $2" == 'attestation verify' ]]; then
    [[ $3 == "oci://ghcr.io/waddleby/web@$WEB_DIGEST" && $* == *'--repo Waddleby/app-web'*'--source-ref refs/tags/v0.20.0' && -z ${UNSIGNED:-} ]]
    exit
fi
case "$2" in
    # The older one is from before the web app had a container.
    repos/Waddleby/app-web/releases*) printf '%s\n' ${WEB_TAGS:-v0.20.0 v0.19.0} ;;
    repos/Waddleby/app-web/contents/e2e/server.mjs\?ref=v0.20.0) echo 'page test' ;;
    repos/Waddleby/backend/commits/main) echo "$HEAD_SHA" ;;
    repos/Waddleby/backend/releases) printf '%s\n' v1.9.0 v1.10.0 v1.8.2 ;;
    *) exit 1 ;;
esac
EOF
cat >docker <<'EOF'
#!/usr/bin/env bash
set -eu
case "$1 $2 ${3:-}" in
    'buildx bake -f')
        [[ $6 == "$RUNNER_TEMP/images.json" ]]
        if [[ $VERSION == "sha-$GITHUB_SHA" ]]; then
            [[ $* == *' main --push --set *.contexts.binaries=bin/image' ]]
        else
            # A release has no tag until it is signed, and never uses cached binaries.
            [[ $* == *'--set *.tags= '* && $* == *name=ghcr.io/waddleby/backend,push-by-digest=true,push=true* &&
               $* == *name=ghcr.io/waddleby/agent,push-by-digest=true,push=true* &&
               $* == *browser.output=type=image,name=ghcr.io/waddleby/browser,push-by-digest=true,push=true* &&
               $* == *browser-control.output=type=image,name=ghcr.io/waddleby/browser-control,push-by-digest=true,push=true && $* != *contexts* && $* != *--push* ]]
        fi
        printf '{"chat":{"containerimage.digest":"%s"},"agent":{"containerimage.digest":"%s"},"browser":{"containerimage.digest":"%s"},"browser-control":{"containerimage.digest":"%s"}}\n' \
            "$CHAT_DIGEST" "$AGENT_DIGEST" "$BROWSER_DIGEST" "$CONTROL_DIGEST" > "$6" ;;
    'buildx imagetools create')
        [[ $4 == --tag ]]
        echo "$5 $6" >> promoted ;;
    'buildx imagetools inspect')
        if [[ $6 == *SBOM* ]]; then
            echo '{"spdxVersion":"SPDX-2.3","packages":[{"name":"waddleby","versionInfo":"1.0.0"}]}'
            exit
        fi
        if [[ $4 == ghcr.io/waddleby/web:* ]]; then
            [[ $4 == *:0.20.0 ]] && echo "$WEB_DIGEST"
            exit
        fi
        case "$4" in
            ghcr.io/waddleby/backend:*) digest=$CHAT_DIGEST ;;
            ghcr.io/waddleby/agent:*) digest=$AGENT_DIGEST ;;
            ghcr.io/waddleby/browser:*) digest=$BROWSER_DIGEST ;;
            ghcr.io/waddleby/browser-control:*) digest=$CONTROL_DIGEST ;;
        esac
        printf '{"digest":"%s"}\n' "${ACTUAL_DIGEST:-$digest}" ;;
    *) exit 1 ;;
esac
EOF
chmod +x gh docker
export PATH="$temp:$PATH" RETRY_DELAY=0
bash "$ci/publish.sh"
grep -Fxq "chat=$CHAT_DIGEST" output
grep -Fxq "agent=$AGENT_DIGEST" output
GITHUB_REF_PROTECTED=false reject bash "$ci/publish.sh"
GITHUB_EVENT_NAME=workflow_dispatch reject bash "$ci/publish.sh"

# Run a release whose first chart upload and first read are lost by the registry.
cat >python <<'EOF'
#!/usr/bin/env bash
[[ "$5 $6 $7 $8" == "$WEB_DIGEST $BROWSER_DIGEST $CONTROL_DIGEST release" ]] || exit 1
mkdir release
echo bundle > "release/waddleby-$2.tar.gz"
echo chart > "release/waddleby-${2#v}.tgz"
(cd release && sha256sum ./* > SHA256SUMS)
EOF
cat >helm <<'EOF'
#!/usr/bin/env bash
echo "$1" >> helm-calls
if [[ $1 == push && $(grep -c push helm-calls) -lt ${HELM_WORKS_ON:-2} ]]; then
    echo 'Error: failed to perform "Tag" on destination: not found' >&2
    exit 1
fi
if [[ $1 == pull && $(grep -c pull helm-calls) -lt ${HELM_READS_ON:-2} ]]; then
    echo 'Error: failed to perform "FetchReference" on source: not found' >&2
    exit 1
fi
if [[ $1 == pull ]]; then cp release/waddleby-2.0.0.tgz "$RUNNER_TEMP/"; fi
echo "Digest: sha256:$(printf '%064d' 3)"
EOF
chmod +x python helm
release() {
    rm -rf release helm-calls
    VERSION=v2.0.0 GITHUB_REF=refs/tags/v2.0.0 GITHUB_EVENT_NAME=workflow_dispatch bash "$ci/publish.sh" > /dev/null 2>&1
}
release
grep -Fxq "chart=sha256:$(printf '%064d' 3)" output
grep -Fxq "browser=$BROWSER_DIGEST" output
grep -Fxq "control=$CONTROL_DIGEST" output
[[ $(paste -sd' ' helm-calls) == 'push push pull pull' ]]
if HELM_WORKS_ON=9 release; then exit 1; fi
[[ $(grep -c push helm-calls) == 4 ]]
if HELM_READS_ON=9 release; then exit 1; fi
# A web app without a signature, one that cannot be read and an empty list stop
# the release and the test of the web apps, instead of testing less.
[[ $(bash "$ci/web-images.sh") == "ghcr.io/waddleby/web@$WEB_DIGEST "*/web-v0.20.0.mjs ]]
for broken in UNSIGNED=1 WEB_TAGS=v0.21.0 WEB_TAGS=v0.19.0; do
    reject env "$broken" bash "$ci/web-images.sh"
done
if UNSIGNED=1 release; then exit 1; fi

# The browser is built again for a new Chromium or a new release, and only then.
mkdir browser-update
cat >browser-update/gh <<'EOF'
#!/usr/bin/env bash
echo "$RELEASE"
EOF
cat >browser-update/git <<'EOF'
#!/usr/bin/env bash
case "$2" in
    refs/tags/v1.0.0:*) echo 'group "default" {' ;;
    *:deploy/release.hcl) echo 'target "browser" {' ;;
    refs/tags/v1.5.0:browser/service/test/live.sh) echo 'docker build' ;;
    *:browser/service/test/live.sh) echo 'BROWSER_IMAGE' ;;
    *:browser/chrome/Dockerfile) printf 'FROM golang AS relay\nFROM docker.io/library/debian:trixie-slim@sha256:0 AS browser\n' ;;
esac
EOF
cat >browser-update/docker <<'EOF'
#!/usr/bin/env bash
case "$*" in
    'run --rm docker.io/library/debian:trixie-slim@sha256:0 '*) printf 'chromium:\n  Installed: (none)\n  Candidate: %s\n' "$DEBIAN" ;;
    *'browser:2.1.0-chromium '*) exit 1 ;;
    *SBOM*arm64*) [[ -n ${ARM:-${PUBLISHED:-}} ]] && printf '{"packages":[{"name":"chromium","versionInfo":"%s"}]}' "${ARM:-$PUBLISHED}" ;;
    *SBOM*) [[ -n ${PUBLISHED:-} ]] && printf '{"packages":[{"name":"chromium-common","versionInfo":"1"},{"name":"chromium","versionInfo":"%s"}]}' "$PUBLISHED" ;;
    *) exit 1 ;;
esac
EOF
chmod +x browser-update/*
browser_update() {
    : > updates
    env PATH="$temp/browser-update:$PATH" GITHUB_REF=refs/heads/main GITHUB_OUTPUT="$temp/updates" "$@" bash "$ci/browser-update.sh" >/dev/null 2>&1
    grep -E '^update=' updates
}
new=156.0.8078.170-1~deb13u1 old=156.0.8078.159-1~deb13u1
[[ $(browser_update RELEASE=v2.0.0 DEBIAN=$new PUBLISHED=$new) == update=false ]]
[[ $(browser_update RELEASE=v2.0.0 DEBIAN=$new PUBLISHED=$old) == update=true ]]
[[ $(browser_update RELEASE=v2.1.0 DEBIAN=$new PUBLISHED=$new) == update=true ]]
[[ $(browser_update RELEASE=v2.0.0 DEBIAN=$new) == update=true ]]
[[ $(browser_update RELEASE=v2.0.0 DEBIAN=$new PUBLISHED=$new ARM=$old) == update=true ]]
[[ $(browser_update RELEASE=v1.0.0 DEBIAN=$new) == update=false ]]
# This release tests an image that it builds itself.
[[ $(browser_update RELEASE=v1.5.0 DEBIAN=$new) == update=false ]]
reject browser_update RELEASE=v2.0.0 DEBIAN='(none)' PUBLISHED=$old

# A new path has to reach the packaging checks.
git clone --quiet "$ci/../.." scoped
(cd scoped && base=$(git rev-parse HEAD) && echo ' ' >> deploy/routes.json && git -c user.name=Fixture -c user.email=test@example.invalid -c commit.gpgsign=false commit -qam 'feat: path' && BASE_SHA=$base GITHUB_OUTPUT=scope bash .github/ci/scope.sh && grep -Fxq chart=true scope)

promote() { bash "$ci/promote-images.sh" "$@"; }
# Every commit publishes two images, a release also those of the browser.
expect_images() {
    local tag=$1 image
    shift
    for image in "$@"; do echo "ghcr.io/waddleby/${image%@*}:$tag ghcr.io/waddleby/$image"; done | cmp - promoted
    : > promoted
}
server=("backend@$CHAT_DIGEST" "agent@$AGENT_DIGEST")
all=("${server[@]}" "browser@$BROWSER_DIGEST" "browser-control@$CONTROL_DIGEST")
promote
expect_images main "${server[@]}"
HEAD_SHA="$base" promote
AGENT_DIGEST=invalid reject promote
GITHUB_REF=refs/heads/other reject promote
export GITHUB_EVENT_NAME=workflow_dispatch
VERSION=v2.0.0 GITHUB_REF=refs/tags/v2.0.0 reject promote
VERSION=v1.11.0-beta.1 GITHUB_REF=refs/tags/v1.11.0-beta.1 promote
VERSION=v1.9.0 GITHUB_REF=refs/tags/v1.9.0 promote
[[ ! -s promoted ]]
VERSION=v1.11.0-beta.1 GITHUB_REF=refs/tags/v1.11.0-beta.1 promote version
expect_images 1.11.0-beta.1 "${all[@]}"
BROWSER_DIGEST='' VERSION=v1.11.0-beta.1 GITHUB_REF=refs/tags/v1.11.0-beta.1 reject promote version
export VERSION=v1.10.0 GITHUB_REF=refs/tags/v1.10.0
promote
expect_images latest "${all[@]}"
ACTUAL_DIGEST="$AGENT_DIGEST" reject promote
echo 'PASS image tags, publication guards, stable ordering and alias digest checks'
