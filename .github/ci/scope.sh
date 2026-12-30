#!/usr/bin/env bash
# Always create the checks. Skip expensive steps only for a known-safe diff.
set -euo pipefail
backend=true
chart=true
if [[ ${BASE_SHA:-} =~ ^[0-9a-f]{40}$ ]] && git cat-file -e "$BASE_SHA^{commit}" 2>/dev/null; then
    if git diff --quiet --no-renames "$BASE_SHA" HEAD -- . \
        ':(exclude)README.md' ':(exclude)AGENTS.md' ':(exclude)docs/*.md' \
        ':(exclude)deploy/*.md' ':(exclude)deploy/helm/**'; then
        backend=false
    fi
    if git diff --quiet --no-renames "$BASE_SHA" HEAD -- deploy/helm deploy/compose deploy/Caddyfile deploy/https.caddy 'deploy/routes.*' deploy/web.py deploy/browser.py deploy/prepare.py deploy/install.py deploy/package.py deploy/release.hcl deploy/releases.md .github Dockerfile 'browser/*/Dockerfile' deploy/browser deploy/browser.md deploy/licenses.sh NOTICE 'compose*.yaml'; then
        chart=false
    fi
fi
full=$backend
if [[ ${PREFLIGHT:-false} == true ]]; then
    full=false
fi
printf 'backend=%s\nchart=%s\nfull=%s\n' "$backend" "$chart" "$full" >> "$GITHUB_OUTPUT"
