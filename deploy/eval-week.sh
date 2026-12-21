#!/bin/sh
# Disposable end-to-end evaluation. Never uses the installation DB, bus,
# push device, MCP servers or connector credentials.
set -eu
cd "$(dirname "$0")/.."
mode=scripted
case "$#:$*" in
    0:) ;;
    1:--live) mode=live ;;
    *) echo 'usage: sh deploy/eval-week.sh [--live]' >&2; exit 2 ;;
esac
umask 077
tmp=$(mktemp -d)
project="wbweek$(python3 -c 'import secrets;print(secrets.token_hex(6))')"
export WEEK_ROOT="$tmp" WEEK_MODE="$mode"
compose() { docker compose -p "$project" -f compose.yaml -f "$tmp/week.yaml" "$@"; }
cleanup() {
    if [ -f "$tmp/week.yaml" ]; then
        compose down --timeout 12 -v --rmi local >&2 || echo "Inspect disposable project $project" >&2
    fi
    python3 -c 'import shutil,sys;shutil.rmtree(sys.argv[1])' "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
mkdir "$tmp/deploy" "$tmp/skills"
cp deploy/prepare.py "$tmp/deploy"
python3 "$tmp/deploy/prepare.py" >&2
cat > "$tmp/week.yaml" <<'YAML'
secrets:
  admin: {file: "${WEEK_ROOT}/private/admin"}
  chat_db: {file: "${WEEK_ROOT}/private/chat_db"}
  runtime_db: {file: "${WEEK_ROOT}/private/runtime_db"}
  broker_db: {file: "${WEEK_ROOT}/private/broker_db"}
  dump_db: {file: "${WEEK_ROOT}/private/dump_db"}
  bus_agent: {file: "${WEEK_ROOT}/private/bus_agent"}
  bus_worker: {file: "${WEEK_ROOT}/private/bus_worker"}
  nats_conf: {file: "${WEEK_ROOT}/private/nats.conf"}
services:
  journey:
    volumes: [content:/var/lib/waddleby/content]
    build: {context: ., target: database-test}
    entrypoint: ["/bin/database-test"]
    networks: [db, bus]
    secrets: [chat_db, bus_worker, bus_agent]
    environment:
      WADDLEBY_TEST_DATABASE: disposable
      WADDLEBY_TEST_WEEK: "${WEEK_MODE}"
      WADDLEBY_FAST_MODEL: "${WADDLEBY_FAST_MODEL:-}"
      WADDLEBY_DEEP_MODEL: "${WADDLEBY_DEEP_MODEL:-}"
YAML
if [ "$mode" = live ]; then
    if [ "${WADDLEBY_PROVIDER:-codex}" = plan ]; then
        : "${WADDLEBY_PLAN_DIR:?Set the authorized local plan directory}"
        export WADDLEBY_PROVIDER
        cat >> "$tmp/week.yaml" <<'YAML'
  agent:
    environment:
      WADDLEBY_MCP_SERVERS: !reset null
      WADDLEBY_PROVIDER: plan
      WADDLEBY_PLAN_DIR: /var/lib/waddleby/plan
      WADDLEBY_PLAN_BACKGROUND: "true"
    volumes: !override
      - "${WADDLEBY_PLAN_DIR}:/var/lib/waddleby/plan"
      - "${WEEK_ROOT}/skills:/opt/waddleby/skills:ro"
YAML
    else
    # Use the same named sign-in volume as the ordinary isolated eval.
    WEEK_HOME=$(docker compose -f compose.yaml config --format json | python3 -c 'import json,sys;print(json.load(sys.stdin)["volumes"]["codex_home"]["name"])')
    export WEEK_HOME
    docker volume inspect "$WEEK_HOME" >/dev/null
    cat >> "$tmp/week.yaml" <<'YAML'
  agent:
    environment:
      WADDLEBY_MCP_SERVERS: !reset null
    volumes: !override
      - codex_home:/home/waddleby/.codex
      - "${WEEK_ROOT}/skills:/opt/waddleby/skills:ro"
volumes:
  codex_home: !override {external: true, name: "${WEEK_HOME}"}
YAML
    fi
fi
# The runner can reach only the internal DB and bus networks.
compose config --format json | python3 -c '
import json,os,sys
c=json.load(sys.stdin)
if set(c["services"]["journey"]["networks"])!={"db","bus"} or not all(c["networks"][k]["internal"] for k in ("db","bus")):sys.exit("unsafe evaluation network")
if os.environ["WEEK_MODE"]=="live" and ((os.environ.get("WADDLEBY_PROVIDER")!="plan" and not c["volumes"]["codex_home"].get("external")) or c["services"]["agent"]["environment"].get("WADDLEBY_MCP_SERVERS")):sys.exit("unsafe provider configuration")
'
compose build journey migrate >&2
compose up -d --wait --wait-timeout 90 postgres nats >&2
compose run --rm --no-deps -T migrate >&2
if [ "$mode" = live ]; then
    compose up --build -d --wait --wait-timeout 100 agent >&2
fi
code=0
compose run --rm --no-deps -T journey -test.timeout=16m -test.run '^TestAgentWeek$' -test.v >"$tmp/run" 2>&1 || code=$?
# Keep model content, credentials and transport logs out of the report.
python3 - "$tmp/run" <<'PY'
import json,sys
data = [s.removeprefix("WADDLEBY_WEEK ") for s in open(sys.argv[1]) if s.startswith("WADDLEBY_WEEK ")]
if len(data)!=1: sys.exit("The isolated week did not produce a report.")
json.dump(json.loads(data[0]),sys.stdout,indent=2)
print()
PY
exit "$code"
