#!/bin/sh
# Use the locally built agent and its model profiles, without using the worker.
set -eu
cd "$(dirname "$0")/.."
if [ "${1:-}" = week ]; then
    shift
    exec sh deploy/eval-week.sh "$@"
fi
exec docker compose -f compose.yaml -f deploy/eval.yaml run --rm --no-deps --pull never -T agent eval "$@"
