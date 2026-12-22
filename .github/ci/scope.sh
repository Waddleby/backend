#!/usr/bin/env bash
# Always create the checks. Skip expensive steps only for a known-safe diff.
set -euo pipefail
backend=true
chart=true
image=true
if [[ ${BASE_SHA:-} =~ ^[0-9a-f]{40}$ ]] && git cat-file -e "$BASE_SHA^{commit}" 2>/dev/null; then
    if git diff --quiet --no-renames "$BASE_SHA" HEAD -- . \
        ':(exclude)README.md' ':(exclude)AGENTS.md' ':(exclude)docs/*.md' \
        ':(exclude)deploy/*.md' ':(exclude)deploy/helm/**'; then
        backend=false
    fi
    if git diff --quiet --no-renames "$BASE_SHA" HEAD -- deploy/helm deploy/compose deploy/prepare.py deploy/install.py deploy/package.py deploy/release.hcl deploy/releases.md .github Dockerfile 'compose*.yaml'; then
        chart=false
    fi
    if git diff --quiet --no-renames "$BASE_SHA" HEAD -- go.mod go.sum Dockerfile .dockerignore .github bus cmd console gateway api compose.yaml deploy/prepare.py deploy/install.py deploy/install-test.py deploy/build.sh deploy/licenses.sh deploy/release.hcl contracts/codex.lock.json; then
        image=false
    fi
fi
full=$backend
if [[ ${PREFLIGHT:-false} == true ]]; then
    full=false
    image=false
fi
printf 'backend=%s\nchart=%s\nfull=%s\nimage=%s\n' "$backend" "$chart" "$full" "$image" >> "$GITHUB_OUTPUT"
