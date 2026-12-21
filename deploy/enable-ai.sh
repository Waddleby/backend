#!/bin/sh
# Run from the owner console. Never capture the device code in a service log.
set -eu
cd "$(dirname "$0")/.."
compose() { docker compose "$@"; }

python3 deploy/prepare.py
compose build agent chat worker gateway migrate
# Preparation can replace the mounted file before this script runs. Recreate
# only the bus so it always starts with the current subject permissions.
compose up -d --wait --force-recreate nats
compose up -d --no-build --wait agent
if ! compose exec -T agent codex login status; then
    compose exec agent codex login --device-auth
    compose exec -T agent codex login status
fi

echo 'Checking one short Codex reply without reading or writing chat history…'
if ! compose run --rm -T --no-deps worker verify-agent; then
    echo 'The agent check failed. Check NATS, agent logs and Codex login status. Setup stopped before starting the worker.' >&2
    exit 1
fi
compose up -d --no-build --wait chat worker gateway
echo 'Main Chat is ready.'
