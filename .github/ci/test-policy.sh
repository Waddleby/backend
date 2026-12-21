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
