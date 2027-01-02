"""Initialize the dedicated host directory without replacing existing material."""
import argparse
import re
import json
import os
from pathlib import Path
import secrets

root = Path(__file__).resolve().parents[1]
os.umask(0o077)
# The containers run as other users. After a backup the shell still has umask 077,
# and then they cannot read what is unpacked. Caddy and the agent would not start.
skills = root / "skills"
for path in (root / "deploy/Caddyfile", root / "deploy/https.caddy", skills,
             *skills.glob("[!.]*"), *skills.glob("[!.]*/SKILL.md")):
    if path.exists() and not path.is_symlink():
        mode, need = path.stat().st_mode & 0o777, 0o555 if path.is_dir() else 0o444
        if mode & need != need:
            path.chmod(mode | need)
private = root / "private"
private.mkdir(mode=0o700, exist_ok=True)
if private.is_symlink() or private.stat().st_mode & 0o077:
    raise SystemExit("private/ must be a real directory accessible only to its owner")
parser = argparse.ArgumentParser()
parser.add_argument("--connector", action="append", default=[], help="Provision a scoped integration ID")
parser.add_argument("--apps", nargs="+", help="No longer needed, all apps are on the settings page")
args = parser.parse_args()

# These settings were removed. A zero paused work, so ignoring it would silently
# turn that work back on.
removed = {
    "WADDLEBY_DAILY_AI_RUNS": "Set WADDLEBY_SCHEDULED_AI=false to keep scheduled AI work paused",
    "WADDLEBY_DAILY_CONNECTOR_RUNS": "Set WADDLEBY_CONNECTOR_CHECKS=false to keep connector checks paused",
    "WADDLEBY_DAILY_UPDATES": "Pip now decides when to notify you, outside quiet hours",
}
env_path = root / ".env"
if env_path.is_file():
    for key, value in re.findall(r"(?m)^[ \t]*(?:export[ \t]+)?(WADDLEBY_DAILY_\w+)[ \t]*=[ \t]*[\"']?([^\"'\s#]*)", env_path.read_text()):
        if key not in removed:
            continue
        if re.fullmatch("0+", value):
            raise SystemExit(f"{key}=0 is no longer supported. {removed[key]}, then delete the old line from .env.")
        print(f"{key} is no longer used. You can delete it from .env.")
    # Ignoring a chosen model would silently change what runs and what it costs.
    for key, value in re.findall(r"(?m)^[ \t]*(?:export[ \t]+)?(WADDLEBY_(?:FAST|DEEP)_MODEL)[ \t]*=[ \t]*[\"']?([^\"'\s#]*)", env_path.read_text()):
        roles = ("PIP", "ROBIN", "OWL") if key == "WADDLEBY_FAST_MODEL" else ("KITE", "LARK")
        if value and value != "auto":
            names = ", ".join(f"WADDLEBY_MODELS_{role}_MODEL" for role in roles)
            raise SystemExit(f"{key} is no longer supported. Set {names} to the model you want, then delete the old line from .env.")
        print(f"{key} is no longer used. You can delete it from .env.")
    if re.search(r"(?m)^[ \t]*(?:export[ \t]+)?(?:COMPOSE_FILE[ \t]*=.*deploy/compose/lan\.yaml|WADDLEBY_LAN_\w+[ \t]*=)", env_path.read_text()):
        raise SystemExit("The LAN overlay is gone. Follow \"The LAN overlay\" in deploy/README.md to use Caddy, then delete the WADDLEBY_LAN_ lines from .env.")
    for key, value in re.findall(r"(?m)^[ \t]*(?:export[ \t]+)?(WADDLEBY_GOOGLE_(?:OAUTH|PUBSUB)_FILE)[ \t]*=[ \t]*[\"']?([^\"'\s#]*)", env_path.read_text()):
        path = private / ("google_" + key.split("_")[2].lower() + ".json")
        if value and (root / value).resolve() != path.resolve():
            raise SystemExit(f"{key} is no longer supported. Copy that file to private/{path.name}, then delete the old line from .env.")
        print(f"{key} is no longer used. You can delete it from .env.")
    if re.search(r"(?m)^[ \t]*(?:export[ \t]+)?WADDLEBY_APNS_TEAM[ \t]*=", env_path.read_text()):
        print("WADDLEBY_APNS_TEAM is now WADDLEBY_APPLE_TEAM. Rename it in .env.")

ids = set(args.connector)
ids.update(p.name.removeprefix("bus_connector_") for p in private.glob("bus_connector_*"))
if any(not re.fullmatch("[a-z][a-z0-9_]{0,31}", key) for key in ids):
    raise SystemExit("Invalid connector ID")

# Apps and their keys are on the settings page now. An installation from before has
# private/apps.json in COMPOSE_FILE. It passes the old settings on, so that the next
# start can take them over. Keep the variable references literal, so credentials are
# resolved by Compose only at startup.
apps_path = private / "apps.json"
if args.apps:
    print("All apps are ready now. Add them in the web app under Settings.")
if apps_path.is_symlink():
    raise SystemExit("Refusing apps.json symlink")
overlay = None
if apps_path.exists():
    try:
        json.loads(apps_path.read_text())["x-waddleby-apps"]
    except (ValueError, KeyError, TypeError):
        raise SystemExit("Refusing to replace an unmanaged private/apps.json") from None
    carried = {
        "gateway": (["GOOGLE_REDIRECT_URI", "MEET_EVENTS_TOPIC", "MEET_EVENTS_SUBSCRIPTION",
                     "SLACK_REDIRECT_URI", "SLACK_CLIENT_ID", "SLACK_CLIENT_SECRET", "SLACK_APP_TOKEN",
                     "APPLE_TEAM", "APPLE_KEY_ID", "APPLE_WEATHER_SERVICE"],
                    {"google_oauth": "google_oauth.json", "google_pubsub": "google_pubsub.json", "apple_maps_key": "apple_maps_key"}),
        "chat": (["APPLE_TEAM", "APNS_TEAM", "APNS_KEY_ID", "APNS_TOPIC", "APNS_SANDBOX", "LIVE_VOICE_API_KEY"],
                 {"apns_key": "apns_key"}),
    }
    overlay = {"x-waddleby-apps": [], "services": {}, "secrets": {}}
    for role, (variables, files) in carried.items():
        found = {name: {"file": "./private/" + file} for name, file in files.items() if (private / file).is_file()}
        overlay["services"][role] = {
            "environment": {"WADDLEBY_" + name: "${WADDLEBY_" + name + ":-}" for name in variables},
            "secrets": list(found),
        }
        overlay["secrets"].update(found)

for name in (*("bus_connector_" + key for key in sorted(ids)), "admin", "broker_db", "dump_db", "chat_db", "chat_token", "runtime_db", "bus_api", "bus_worker", "bus_gateway", "bus_agent", "browser_token", "chrome_token"):
    path = private / name
    if path.is_symlink():
        raise SystemExit(f"Refusing secret symlink {path}")
    if path.exists():
        if not path.is_file() or not path.read_bytes().strip():
            raise SystemExit(f"Invalid secret file {path}")
        if path.stat().st_mode & 0o777 != 0o444:
            raise SystemExit(f"Expected mode 0444 on {path} inside owner-only private/")
        continue
    with path.open("x") as stream:
        stream.write(secrets.token_hex(32) + "\n")
    # Compose bind mounts retain file modes. The 0700 parent protects host access.
    path.chmod(0o444)

# NATS reads one private configuration. Each application receives only its own password.
event_permissions = []
for lane in ("CRITICAL", "PRIORITY", "ROUTINE"):
    stream = "WADDLEBY_EVENTS_" + lane
    event_permissions.extend(f"$JS.API.STREAM.{verb}.{stream}" for verb in ("CREATE", "UPDATE", "INFO"))
    event_permissions += [f"$JS.API.CONSUMER.CREATE.{stream}.ingest",
                          f"$JS.API.CONSUMER.INFO.{stream}.ingest",
                          f"$JS.API.CONSUMER.MSG.NEXT.{stream}.ingest",
                          f"$JS.ACK.{stream}.ingest.>"]
permissions = {
    "api": (
        ["waddleby.v1.sync", "waddleby.v1.integration.control", "waddleby.v1.integration.control.cancel", "waddleby.v1.plan"],
        ["_WADDLEBY_LOGIN.*", "_WADDLEBY_CONTROL.*", "_INBOX.>", "waddleby.v1.sync", "waddleby.v1.preview.*"],
    ),
    "gateway": (
        ["_WADDLEBY_GATEWAY.*", "_WADDLEBY_CONTROL.*", "_WADDLEBY_SCREEN.*", "waddleby.v1.sync",
         "waddleby.v1.integration.state", "waddleby.v1.integration.state.cancel"],
        ["waddleby.v1.gateway", "waddleby.v1.integration.control", "waddleby.v1.integration.control.cancel",
         "_WADDLEBY_STATE.*", "waddleby.v1.triage"],
    ),
    "worker": (
        ["_WADDLEBY_STATE.*", "waddleby.v1.gateway", *event_permissions, "$JS.API.STREAM.CREATE.WADDLEBY_RESULT", "$JS.API.STREAM.UPDATE.WADDLEBY_RESULT",
         "$JS.API.STREAM.INFO.WADDLEBY_RESULT", "$JS.API.STREAM.MSG.GET.WADDLEBY_RESULT",
         "waddleby.v1.triage", "_WADDLEBY_CONNECTOR.>", "_WADDLEBY_AGENT.>", "waddleby.v1.sync", "waddleby.v1.infer.*", "waddleby.v1.control.*", "waddleby.v1.preview.*"],
        ["waddleby.v1.integration.state", "waddleby.v1.integration.state.cancel", "_WADDLEBY_GATEWAY.*", "_WADDLEBY_SCREEN.*", "_INBOX.>", "waddleby.v1.sync", "waddleby.v1.delta.*", "waddleby.v1.connector.*"],
    ),
    "agent": (["_WADDLEBY_LOGIN.*","_INBOX.>", "waddleby.v1.delta.*", "waddleby.v1.result.*"], ["waddleby.v1.plan","_INBOX.>", "_WADDLEBY_AGENT.>", "waddleby.v1.infer.*", "waddleby.v1.control.*"]),
}
for key in sorted(ids):
    permissions["connector_" + key] = (["waddleby.v1.connector." + key, "waddleby.events." + key + ".*"], ["_WADDLEBY_CONNECTOR." + key + ".>"])
users = []
for role, (publish, subscribe) in permissions.items():
    users.append(dict(user=role, password=(private / ("bus_" + role)).read_text().strip(),
                      permissions=dict(publish=publish, subscribe=subscribe)))
config = 'port: 4222\nmax_payload: 8388608\nhttp: 8222\njetstream { store_dir: "/data", max_file_store: 512MB }\nauthorization { users: ' + json.dumps(users) + ' }\n'
path = private / "nats.conf"
if path.is_symlink():
    raise SystemExit("Refusing NATS config symlink")
if not path.exists() or path.read_text() != config:
    temp = private / ("nats." + secrets.token_hex(8))
    with temp.open("x") as stream:
        stream.write(config)
    temp.chmod(0o444)
    temp.replace(path)

if overlay is not None:
    text = json.dumps(overlay, indent=2) + "\n"
    if not apps_path.exists() or apps_path.read_text() != text:
        temp = private / ("apps." + secrets.token_hex(8))
        temp.write_text(text)
        temp.replace(apps_path)
