#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
python3 deploy/prepare.py
tmp=$(mktemp -d)
project="waddlebyreplay$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
compose() { docker compose -p "$project" -f compose.yaml -f deploy/compose/replay.yaml "$@"; }
cleanup() {
    compose down -v --rmi local --timeout 15
    python3 -c 'import shutil,sys; shutil.rmtree(sys.argv[1])' "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
compose build broker migrate
compose up -d --wait postgres
compose run --rm -T --no-deps migrate
broker() { compose run --rm -T --no-deps broker "$@"; }
broker doctor
broker replay > "$tmp/first" &
pid=$!
broker replay > "$tmp/second"
wait "$pid"
cmp "$tmp/first" "$tmp/second"
compose restart postgres
compose up -d --wait postgres
broker activity > "$tmp/after"
cmp "$tmp/first" "$tmp/after"
cmp "$tmp/after" contracts/supplier-week.json
if [ -n "${WADDLEBY_APP_DIR:-}" ]; then
    cmp "$tmp/after" "$WADDLEBY_APP_DIR/Tests/SupplierWeek.json"
fi
python3 - "$tmp/after" <<'PY'
import json, sys
with open(sys.argv[1]) as f:
    rows = json.load(f)
assert len({row['at'] for row in rows}) == len(rows) == 14
assert sum(row['outcome'] == 'brief' for row in rows) == 7
assert sum(row['outcome'] == 'silent' for row in rows) == 6
assert rows[5]['reason'] == 'coverage_restored' and rows[5]['outcome'] == 'record'
assert sum(row['assessed'] for row in rows) == 3
assert rows[4]['coverage'] == 'partial' and 'unverified' in rows[4]['summary']
print("PASS concurrent supplier week, 14 durable decisions after restart")
PY
