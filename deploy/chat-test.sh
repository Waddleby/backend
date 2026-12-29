#!/bin/sh
# No provider or host account. All writes land in a new Compose project.
set -eu
cd "$(dirname "$0")/.."
python3 deploy/prepare.py
export WADDLEBY_PORT=0
if [ -n "${WADDLEBY_APP_DIR:-}" ] && [ ! -f "$WADDLEBY_APP_DIR/Tests/ChatComposeCheck.swift" ]; then
    echo 'WADDLEBY_APP_DIR must point to the Apple checkout' >&2
    exit 1
fi
project="waddlebychat$(python3 -c 'import secrets; print(secrets.token_hex(8))')"
tmp="$(mktemp -d)"
# Simulate an upgrade using a separate bus configuration and disposable users.
mkdir -p "$tmp/deploy/compose"
cp deploy/compose/apps.json "$tmp/deploy/compose/"
cp deploy/prepare.py "$tmp/deploy/"
python3 "$tmp/deploy/prepare.py" --connector demo --connector homeassistant --apps push github
WADDLEBY_APNS_TOPIC=test.bundle WADDLEBY_APPLE_TEAM=TEST WADDLEBY_APNS_KEY_ID=TEST \
  docker compose -p "$project" -f compose.yaml -f "$tmp/private/apps.json" config --quiet
# Re-running preparation must keep the opt-in list and leave other credentials absent.
python3 "$tmp/deploy/prepare.py"
python3 - "$tmp/private/apps.json" <<'PYTHON'
import json, sys
from pathlib import Path
config = json.loads(Path(sys.argv[1]).read_text())
assert set(config["services"]) == {"chat", "gateway"}
assert config["services"]["gateway"]["volumes"] == ["accounts_github:/var/lib/waddleby/settings/github"]
assert config["services"]["chat"]["volumes"] == []
assert config["services"]["chat"]["secrets"] == ["apns_key"]
assert list(config["volumes"]) == ["accounts_github"]
assert list(config["secrets"]) == ["apns_key"]
assert config["services"]["chat"]["environment"]["WADDLEBY_APNS_KEY_ID"].startswith("${WADDLEBY_APNS_KEY_ID:")
PYTHON
export WADDLEBY_TEST_BUS="$tmp/private"
cat > "$tmp/test.yaml" <<'YAML'
secrets:
  nats_conf: {file: "${WADDLEBY_TEST_BUS}/nats.conf"}
  bus_connector_homeassistant: {file: "${WADDLEBY_TEST_BUS}/bus_connector_homeassistant"}
  bus_connector_demo: {file: "${WADDLEBY_TEST_BUS}/bus_connector_demo"}
  bus_gateway: {file: "${WADDLEBY_TEST_BUS}/bus_gateway"}
  bus_api: {file: "${WADDLEBY_TEST_BUS}/bus_api"}
  bus_triage: {file: "${WADDLEBY_TEST_BUS}/bus_triage"}
  bus_worker: {file: "${WADDLEBY_TEST_BUS}/bus_worker"}
  bus_agent: {file: "${WADDLEBY_TEST_BUS}/bus_agent"}
services:
  postgres:
    cpus: 0
  check:
    volumes: [/var/lib/waddleby/content, "${WADDLEBY_TEST_BUS}/../seed:/seed:ro"]
    build: {context: ., target: database-test}
    networks: [db]
    environment: {WADDLEBY_TEST_DATABASE: disposable, WADDLEBY_TEST_TEMPLATE: template}
    secrets: [admin, chat_db, bus_triage, bus_worker, bus_gateway, bus_agent, bus_api, bus_connector_demo, bus_connector_homeassistant]
  broker:
    environment: {WADDLEBY_DATABASE_URL: "host=postgres dbname=replay connect_timeout=5 statement_timeout=30000"}
  nats:
    networks: [db]
YAML
# CI compiles outside Docker, where its compiler cache is.
prebuilt=
if [ "${WADDLEBY_PREBUILT:-0}" = 1 ]; then
    cat > "$tmp/prebuilt.yaml" <<'YAML'
services:
  broker: &prebuilt
    build:
      additional_contexts: {binaries: ./bin/image, testbinaries: ./bin/test}
  check: *prebuilt
YAML
    prebuilt="-f deploy/compose/prebuilt.yaml -f $tmp/prebuilt.yaml"
fi
# shellcheck disable=SC2086
compose(){ docker compose -p "$project" -f compose.yaml -f deploy/compose/checks.yaml -f deploy/compose/replay.yaml -f "$tmp/test.yaml" $prebuilt "$@"; }
cleanup(){
    # GitHub discards the whole machine.
    if [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ]; then return; fi
    compose down -v --rmi local --timeout 10
    python3 -c 'import shutil,sys; shutil.rmtree(sys.argv[1])' "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
compose build chat check migrate broker
compose up -d --wait --wait-timeout 90 postgres nats
admin(){ compose exec -T postgres psql -X -q -v ON_ERROR_STOP=1 -U postgres -d postgres; }
# Nothing here outlives the project, so skip the disk syncs.
admin <<'SQL'
ALTER SYSTEM SET fsync = off;
ALTER SYSTEM SET full_page_writes = off;
ALTER SYSTEM SET synchronous_commit = off;
SELECT pg_reload_conf() \g /dev/null
SQL
# The scenarios copy a database and files that no service has touched.
compose run --rm --no-deps -T migrate
mkdir "$tmp/seed"
compose run --rm --no-deps -T archive | tar -C "$tmp/seed" -xf -
chmod -R a+rX "$tmp/seed"
admin <<'SQL'
CREATE DATABASE template TEMPLATE assistant;
CREATE DATABASE replay TEMPLATE template;
REVOKE ALL ON DATABASE replay FROM PUBLIC;
GRANT CONNECT ON DATABASE replay TO broker_login;
ALTER DATABASE replay SET search_path TO assistant,public;
SQL
# An API that announces changes would disturb these.
compose run --rm --no-deps -T --entrypoint /bin/bus-test check -test.v

compose up -d --wait --wait-timeout 90 chat
python3 deploy/chat-test.py "$(compose port chat 8080)" "$tmp/history"
compose restart chat
compose up -d --no-deps --wait --wait-timeout 90 chat
python3 deploy/chat-test.py "$(compose port chat 8080)" "$tmp/history"
if [ "${WADDLEBY_KOTLIN_TEST:-0}" = 1 ]; then
    java -cp 'contracts/client/kotlin/build/*' ClientKt --disposable "http://$(compose port chat 8080)" private/chat_token
fi

# Parallel scenarios need more connections than one service. Migration sets the limit.
echo 'ALTER ROLE chat_login CONNECTION LIMIT 40;' | admin

# Ask the binary for its scenarios. A new or renamed one cannot be left out.
mkdir "$tmp/logs"
compose run --rm --no-deps -T check -test.list 'Database$' | grep '^Test' > "$tmp/scenarios"
cat > "$tmp/lane" <<LANE
#!/bin/sh
log="$tmp/logs/\$1"
docker compose -p "$project" -f compose.yaml -f deploy/compose/replay.yaml -f "$tmp/test.yaml" run --rm --no-deps -T check \\
    -test.v -test.run "^(\$(echo "\$*" | tr ' ' '|'))\$" >"\$log" 2>&1 || { cat "\$log"; exit 1; }
grep -e '^--- ' "\$log"
LANE
xargs -n 4 -P "${WADDLEBY_TEST_LANES:-4}" sh "$tmp/lane" < "$tmp/scenarios" &
lanes=$!

# Two brokers publish the same supplier week. Both must read the reference back.
broker(){ compose run --rm --no-deps -T broker "$@"; }
broker replay > "$tmp/first" &
first=$!
broker replay > "$tmp/second"
wait "$first"
broker activity > "$tmp/after"
for trace in first second after; do cmp "$tmp/$trace" contracts/supplier-week.json; done
echo 'PASS concurrent supplier week'

# Set the assistant up behind the running API, then edit its profile as files.
# The API has no worker here, so retire the messages that wait for one.
echo "UPDATE assistant.chat_entries SET state='failed' WHERE state='queued'" | compose exec -T postgres psql -X -q -v ON_ERROR_STOP=1 -U postgres -d assistant
compose run --rm --no-deps -T -v "${project}_content:/var/lib/waddleby/content" -e WADDLEBY_TEST_TEMPLATE= check -test.v -test.run '^TestIdentityDatabase$' >"$tmp/identity" 2>&1 || { cat "$tmp/identity"; exit 1; }
python3 -B - "$(compose port chat 8080)" <<'PY'
import sys
from pathlib import Path
from tempfile import TemporaryDirectory
sys.path.insert(0, "deploy")
import profiles

port = int(sys.argv[1].split(":")[-1])
with TemporaryDirectory() as d:
    profiles.ROOT = Path(d)
    root = profiles.pull(port, None)
    stale = profiles.pull(port, None)
    identity = root / "IDENTITY.md"
    original = identity.read_text()
    assert "prepare for meetings" in original
    # The newest communication revision is canonical. Prior instructions
    # stay individually editable and the private writing sample is absent.
    style = (root / "SOUL.md").read_text()
    assert "Explain the impact. Offer practical alternatives." in style
    habits = (root / "AGENTS.md").read_text()
    assert "Track commitments I make in conversations and meetings." in habits
    assert all("prepare for meetings" not in text and "The train arrives" not in text and "Anything I promised" not in text for text in [style, habits])
    identity.write_text(original.replace("Name: Fin", "Name: Indigo").replace("Color: Lake", "Color: Ember"))
    profiles.apply(port, identity, False)
    assert profiles.read(port, None)[0]["workspace"]["identity"]["name"] == "Indigo"
    profiles.apply(port, identity, True)
    assert identity.read_text() == original
    identity.write_text(original.replace("prepare for meetings", "Be my planning partner"))
    profiles.apply(port, identity, False)
    assert "Be my planning partner" in (profiles.pull(port, None) / "IDENTITY.md").read_text()
    profiles.apply(port, identity, True)
    assert identity.read_text() == original
    about = root / "USER.md"
    about.write_text("I work with ceramics.\n")
    profiles.apply(port, about, False)
    assert any(n["body"] == "I work with ceramics." for n in profiles.read(port, None)[1]["notes"])
    stale_file = stale / "USER.md"
    stale_file.write_text("This device was offline.")
    try:
        profiles.apply(port, stale_file, False)
    except SystemExit as e:
        assert "Notebook changed" in str(e)
    else:
        raise AssertionError("overwrote newer note")
    profiles.apply(port, about, True)
    assert not any(n["body"] == "I work with ceramics." for n in profiles.read(port, None)[1]["notes"])
print("PASS Markdown checkout, apply, undo and stale notebook refusal")
PY

wait "$lanes"
passed=$(cat "$tmp"/logs/* | grep -c '^--- PASS: ')
if [ "$passed" != "$(wc -l < "$tmp/scenarios" | tr -d ' ')" ]; then
    echo "Only $passed scenarios passed" >&2
    exit 1
fi
echo "PASS $passed database scenarios"

# The Apple client against this API. Not in CI, which has no Apple checkout.
# Its projects mode is left out. The scenarios that made its data are gone.
if [ -n "${WADDLEBY_APP_DIR:-}" ]; then
    app="$WADDLEBY_APP_DIR/Sources"
    xcrun swiftc -swift-version 6 -default-isolation MainActor -parse-as-library \
        "$app/ChatAPI.swift" "$app/ServerChat.swift" "$app/ChatModels.swift" "$app/WidgetClock.swift" "$app/ImageMarker.swift" \
        "$WADDLEBY_APP_DIR/Tests/ChatComposeCheck.swift" -o "$tmp/native-chat"
    compose stop chat
    admin <<'SQL'
DROP DATABASE assistant WITH (FORCE);
CREATE DATABASE assistant TEMPLATE template;
REVOKE ALL ON DATABASE assistant FROM PUBLIC;
GRANT CONNECT ON DATABASE assistant TO chat_login;
ALTER DATABASE assistant SET search_path TO assistant,public;
SQL
    compose up -d --no-deps --wait --wait-timeout 90 chat
    native(){ "$tmp/native-chat" "$(compose port chat 8080)" "$@"; }
    fill(){ compose run --rm --no-deps -T -v "${project}_content:/var/lib/waddleby/content" -e WADDLEBY_TEST_TEMPLATE= check -test.v -test.run "^$1\$"; }
    native
    echo "UPDATE assistant.chat_entries SET state='failed' WHERE state='queued'" | compose exec -T postgres psql -X -q -v ON_ERROR_STOP=1 -U postgres -d assistant
    fill TestDatabase
    fill TestRolesDatabase
    native memory
    fill TestRecordsDatabase
    native records
fi
