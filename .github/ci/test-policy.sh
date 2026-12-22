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
        all(.target[]; .args.VERSION == $version and (.platforms | sort) == ["linux/amd64","linux/arm64"])
      ' >/dev/null
done

export GITHUB_REPOSITORY=Waddleby/backend RUNNER_TEMP="$temp" GITHUB_OUTPUT="$temp/output"
export CHAT_DIGEST="sha256:$(printf '%064d' 1)" AGENT_DIGEST="sha256:$(printf '%064d' 2)"
export GITHUB_REF=refs/heads/main GITHUB_REF_PROTECTED=true GITHUB_EVENT_NAME=push
export HEAD_SHA="$GITHUB_SHA" APPROVED_COMMIT="$GITHUB_SHA" VERSION=main
cat >gh <<'EOF'
#!/usr/bin/env bash
case "$2" in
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
        [[ $VERSION == "sha-$GITHUB_SHA" && $6 == "$RUNNER_TEMP/images.json" && $* == *contexts.binaries=bin/image ]]
        printf '{"chat":{"containerimage.digest":"%s"},"agent":{"containerimage.digest":"%s"}}\n' \
            "$CHAT_DIGEST" "$AGENT_DIGEST" > "$6" ;;
    'buildx imagetools create')
        [[ $4 == --tag ]]
        echo "$5 $6" >> promoted ;;
    'buildx imagetools inspect')
        [[ $4 == ghcr.io/waddleby/backend:* ]] && digest=$CHAT_DIGEST || digest=$AGENT_DIGEST
        printf '{"digest":"%s"}\n' "${ACTUAL_DIGEST:-$digest}" ;;
    *) exit 1 ;;
esac
EOF
chmod +x gh docker
export PATH="$temp:$PATH"
bash "$ci/publish.sh"
grep -Fxq "chat=$CHAT_DIGEST" output
grep -Fxq "agent=$AGENT_DIGEST" output
GITHUB_REF_PROTECTED=false reject bash "$ci/publish.sh"
GITHUB_EVENT_NAME=workflow_dispatch reject bash "$ci/publish.sh"
if VERSION=v2.0.0 GITHUB_REF=refs/tags/v2.0.0 GITHUB_EVENT_NAME=workflow_dispatch bash "$ci/publish.sh" > republish; then exit 1; fi
grep -Fq 'backend 2.0.0 is already published' republish

promote() { bash "$ci/promote-images.sh"; }
expect_pair() {
    printf 'ghcr.io/waddleby/backend:%s ghcr.io/waddleby/backend@%s\nghcr.io/waddleby/agent:%s ghcr.io/waddleby/agent@%s\n' \
        "$1" "$CHAT_DIGEST" "$1" "$AGENT_DIGEST" | cmp - promoted
    : > promoted
}
promote
expect_pair main
HEAD_SHA="$base" promote
AGENT_DIGEST=invalid reject promote
GITHUB_REF=refs/heads/other reject promote
export GITHUB_EVENT_NAME=workflow_dispatch
VERSION=v2.0.0 GITHUB_REF=refs/tags/v2.0.0 reject promote
VERSION=v1.11.0-beta.1 GITHUB_REF=refs/tags/v1.11.0-beta.1 promote
VERSION=v1.9.0 GITHUB_REF=refs/tags/v1.9.0 promote
[[ ! -s promoted ]]
export VERSION=v1.10.0 GITHUB_REF=refs/tags/v1.10.0
promote
expect_pair latest
ACTUAL_DIGEST="$AGENT_DIGEST" reject promote
echo 'PASS image tags, publication guards, stable ordering and alias digest checks'
