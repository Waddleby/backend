#!/usr/bin/env bash
set -euo pipefail

if [[ $GITHUB_REF_TYPE != tag ]]; then
    [[ -z ${APPROVED_COMMIT:-} && ${1:-} != --publish && $GITHUB_REF == refs/heads/main ]]
    exit 0
fi

number='(0|[1-9][0-9]*)'
[[ $GITHUB_REF_NAME =~ ^v$number\.$number\.$number(-(alpha|beta|rc)\.$number)?$ ]]
[[ $GITHUB_REF == "refs/tags/$GITHUB_REF_NAME" ]]
commit=$(git rev-parse HEAD)
[[ $commit == "$GITHUB_SHA" ]]
git merge-base --is-ancestor "$commit" origin/main
if [[ ${1:-} == --publish || -n ${APPROVED_COMMIT:-} ]]; then
    [[ $commit == "${APPROVED_COMMIT:?Enter the full reviewed commit SHA}" ]]
fi

# A signed object could be reused under another ref. Bind the internal tag
# name and direct target to this run, and trust only the repository key list.
object=$(git rev-parse --verify "$GITHUB_REF^{tag}")
header=$(git cat-file tag "$object" | sed -n '1,3p')
[[ $header == "$(printf 'object %s\ntype commit\ntag %s' "$commit" "$GITHUB_REF_NAME")" ]]
signers=$(mktemp)
trap 'rm -f "$signers"' EXIT
printf '%s\n' "${RELEASE_SIGNERS:?No trusted release signers configured}" > "$signers"
git -c gpg.ssh.allowedSignersFile="$signers" -c gpg.minTrustLevel=fully \
    -c gpg.openpgp.program=false -c gpg.x509.program=false verify-tag "$object"
