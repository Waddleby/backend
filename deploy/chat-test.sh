#!/bin/sh
# No provider or host account. All writes land in a new Compose project.
set -eu
cd "$(dirname "$0")/.."
python3 deploy/prepare.py
export WADDLEBY_PORT=0
# Cross-repository integration is optional. Backend CI has no Apple checkout.
client="${WADDLEBY_APP_DIR:-$PWD/../apple}"
if [ -n "${WADDLEBY_APP_DIR:-}" ] && [ ! -f "$client/Tests/ChatComposeCheck.swift" ]; then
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
  check:
    volumes: [content:/var/lib/waddleby/content, content:/seed:ro]
    build: {context: ., target: database-test}
    networks: [db]
    environment: {WADDLEBY_TEST_DATABASE: disposable}
    secrets: [chat_db, bus_triage, bus_worker, bus_gateway, bus_agent, bus_api, bus_connector_demo, bus_connector_homeassistant]
  nats:
    image: docker.io/library/nats:alpine@sha256:558394a23dd3c36f2d3a64b51865fd09908010e80a542cea5e75c2af543ed62a
    networks: [db]
    command: ["-c", "/run/secrets/nats_conf"]
    secrets: [nats_conf]
    healthcheck:
      test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8222/healthz"]
      interval: 1s
      retries: 10
YAML
compose(){ docker compose -p "$project" -f compose.yaml -f "$tmp/test.yaml" "$@"; }
cleanup(){
    compose down -v --rmi local --timeout 10
    python3 -c 'import shutil,sys; shutil.rmtree(sys.argv[1])' "$tmp"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
compose build chat check migrate
compose up -d --wait --wait-timeout 90 chat
python3 deploy/chat-test.py "$(compose port chat 8080)" "$tmp/history"
compose restart postgres chat
compose up -d --wait --wait-timeout 90 chat
python3 deploy/chat-test.py "$(compose port chat 8080)" "$tmp/history"
if [ "$(uname -s)" = Darwin ] && [ -f "$client/Tests/ChatComposeCheck.swift" ]; then
    xcrun swiftc -swift-version 6 -default-isolation MainActor -parse-as-library \
        "$client/Sources/ChatAPI.swift" "$client/Sources/ServerChat.swift" "$client/Tests/ChatComposeCheck.swift" -o "$tmp/native-chat"
    "$tmp/native-chat" "$(compose port chat 8080)"
fi
# The transport test runs without a provider. Mark only its synthetic
# pending rows unsuccessful so the next suite can exercise a fresh claim.
compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U postgres -d assistant -c "UPDATE assistant.chat_entries SET state='failed' WHERE state='queued'"
# Exercise agent traffic after a broker restart using current permissions.
compose up -d --wait nats
compose up -d --wait --force-recreate nats
compose run --rm --no-deps -T --entrypoint /bin/bus-test check -test.run '^Test(ReconnectWithOpenSocket|GatewayBus|LongRequest|BrowserBus)$' -test.v
compose run --rm --no-deps -T check
# Reopen the same API without any live provider. Only memory and workspace mutations run here.
compose stop chat
compose restart postgres
compose up -d --wait --wait-timeout 90 chat
python3 deploy/chat-test.py "$(compose port chat 8080)" "$tmp/history" memory
if [ "$(uname -s)" = Darwin ] && [ -f "$client/Tests/ChatComposeCheck.swift" ]; then
    "$tmp/native-chat" "$(compose port chat 8080)" memory
fi
# Add the project fixtures after validating the previous 100-event Activity page.
compose run --rm --no-deps -T --entrypoint /bin/database-test check -test.run '^TestProjectLifecycle$' -test.v
if [ "$(uname -s)" = Darwin ] && [ -f "$client/Tests/ChatComposeCheck.swift" ]; then
    "$tmp/native-chat" "$(compose port chat 8080)" projects
fi
compose run --rm --no-deps -T --entrypoint /bin/database-test check -test.run '^TestRecordLifecycle$' -test.v
if [ "$(uname -s)" = Darwin ] && [ -f "$client/Tests/ChatComposeCheck.swift" ]; then
    "$tmp/native-chat" "$(compose port chat 8080)" records
fi
echo 'PASS concurrent sends, retry, paging, restart, durable queue and context isolation'
if [ "${WADDLEBY_KOTLIN_TEST:-0}" = 1 ]; then
    java -cp 'contracts/client/kotlin/build/*' ClientKt --disposable "http://$(compose port chat 8080)" private/chat_token
fi

# Only the test project's pairing and synthetic notes are used here.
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

# Migrate once for the remaining database-only suites. Clone both halves
# of the workspace so writes in one scenario cannot mask failures in another.
compose down -v --timeout 10
compose up -d --wait --wait-timeout 90 postgres
compose run --rm -T --no-deps migrate
for suite in Collection LocalData Poll PolledEvents PolledMeetings MemoryFreshness Earlier ResearchTeam Side Browser BrowserHelp UpdatesToday Timing BusyUpdates ScreeningScores Return Suggestions Dreamer Day DailyBrief BriefWithdrawal BriefSelection DayContext WorkVacation Linked QuietHours Matters Departures SentMail News Managed ExpiredWorkflow OutcomeReview SearchCheck MeetingRecap FollowTask Coding CallContext Presence; do
    name="fixture_$suite"
    # CREATE DATABASE copies contents but not database permissions or settings.
    compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U postgres -d postgres -v db="$name" <<'SQL'
CREATE DATABASE :"db" TEMPLATE assistant;
REVOKE ALL ON DATABASE :"db" FROM PUBLIC;
GRANT CONNECT ON DATABASE :"db" TO chat_login;
ALTER DATABASE :"db" SET search_path TO assistant,public;
SQL
    compose run --rm --no-deps -T -v /var/lib/waddleby/content -e WADDLEBY_TEST_CLONE="$name" \
        --entrypoint /bin/database-test check -test.run "^Test${suite}Database$" -test.v
done
