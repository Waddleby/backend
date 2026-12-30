#!/usr/bin/env bash
# Tag images only after their platform indexes have been signed.
# "version" adds the release tag. Without it, update main or latest.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/retry.sh"

[[ $GITHUB_REPOSITORY == Waddleby/backend && $GITHUB_SHA =~ ^[0-9a-f]{40}$ ]]
[[ $CHAT_DIGEST =~ ^sha256:[0-9a-f]{64}$ && $AGENT_DIGEST =~ ^sha256:[0-9a-f]{64}$ ]]

case "$GITHUB_REF" in
  refs/heads/main)
    [[ $GITHUB_EVENT_NAME == push && $GITHUB_REF_PROTECTED == true ]]
    # A rerun of an old workflow must not roll back the branch alias.
    head=$(gh api "repos/$GITHUB_REPOSITORY/commits/main" --jq .sha)
    [[ $head =~ ^[0-9a-f]{40}$ ]]
    if [[ $head != "$GITHUB_SHA" ]]; then
      echo 'Main has advanced. Keeping the commit tags only.'
      exit 0
    fi
    alias=main
    ;;
  refs/tags/v*)
    [[ $GITHUB_EVENT_NAME == workflow_dispatch && $GITHUB_REF == "refs/tags/$VERSION" && $APPROVED_COMMIT == "$GITHUB_SHA" ]]
    [[ $BROWSER_DIGEST =~ ^sha256:[0-9a-f]{64}$ && $CONTROL_DIGEST =~ ^sha256:[0-9a-f]{64}$ ]]
    if [[ ${1:-} == version ]]; then
      alias=${VERSION#v}
    elif [[ $VERSION == *-* ]]; then
      exit 0
    else
      [[ $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
      # A stable backport can be published after a newer release.
      releases=$(gh api "repos/$GITHUB_REPOSITORY/releases" --paginate \
        --jq '.[] | select(.draft == false and .prerelease == false) | .tag_name')
      grep -Fxq "$VERSION" <<<"$releases"
      newest=$(printf '%s\n' "$releases" | grep -Ex 'v[0-9]+\.[0-9]+\.[0-9]+' | sort -V | tail -1)
      if [[ $newest != "$VERSION" ]]; then
        echo "Keeping latest on $newest."
        exit 0
      fi
      alias=latest
    fi
    ;;
  *) exit 1 ;;
esac

points_to() {
  docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' |
    jq -e --arg digest "$2" '.digest == $digest' >/dev/null
}
promote() {
  local repo="ghcr.io/waddleby/$1" digest=$2
  retry docker buildx imagetools create --tag "$repo:$alias" "$repo@$digest"
  retry points_to "$repo:$alias" "$digest"
}

promote backend "$CHAT_DIGEST"
promote agent "$AGENT_DIGEST"
if [[ $GITHUB_REF == refs/tags/* ]]; then
  promote browser "$BROWSER_DIGEST"
  promote browser-control "$CONTROL_DIGEST"
fi
