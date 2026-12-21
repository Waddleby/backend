"""Start a fresh Waddleby Compose install or check an existing one without changing it."""
import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
COMPOSE = ["docker", "compose"]


def capture(*command, hint):
    # Compose errors may quote .env lines. Only report the missing variable name.
    result = subprocess.run(command, capture_output=True, text=True)
    if result.returncode:
        missing = re.search(r"required variable (WADDLEBY_[A-Z0-9_]+)", result.stderr)
        if missing:
            raise SystemExit(f"Set {missing[1]} in the private .env file and retry.")
        raise SystemExit(hint)
    return result.stdout.strip()


def check(config, fresh):
    services = config["services"]
    if not {"chat", "gateway", "worker", "agent", "postgres", "nats", "migrate"} <= services.keys():
        raise SystemExit("Check COMPOSE_FILE. Start with the complete Waddleby stack.")
    if "lan" in services and "caddy" in services:
        raise SystemExit("Choose one HTTPS overlay, LAN or Caddy.")
    if "caddy" in services and services["chat"].get("ports"):
        raise SystemExit("Place the Caddy overlay last. Only the proxy should publish a port.")
    if any(p.get("host_ip") not in ("127.0.0.1", "::1") for p in services["chat"].get("ports", [])):
        raise SystemExit("Bind the HTTP port to loopback. Use the HTTPS overlay for remote access.")

    for name in (".env", "private"):
        path = Path(name)
        if path.is_symlink() or (path.exists() and path.stat().st_mode & 0o077):
            raise SystemExit(f"Keep {name} owner-only and do not use a symlink.")
    if services["gateway"].get("ports") or "db" in services["gateway"].get("networks", {}):
        raise SystemExit("Keep the gateway private and off the database network.")
    chat = services["chat"]["environment"]
    if any(key.startswith(("WADDLEBY_CONNECTIONS_", "WADDLEBY_GOOGLE_", "WADDLEBY_SLACK_",
                           "WADDLEBY_MEET_EVENTS_", "WADDLEBY_MCP_")) for key in chat):
        raise SystemExit("Refresh connector overlays with python3 deploy/prepare.py and move custom connector settings to gateway.")
    worker = services["worker"]["environment"]
    for name, spec in config.get("secrets", {}).items():
        if "file" not in spec:
            continue
        path = Path(spec["file"])
        if fresh and name in {"admin", "chat_token", "nats_conf", "runtime_db", "broker_db",
                              "dump_db", "chat_db", "bus_worker", "bus_gateway", "bus_api", "bus_agent", "bus_triage"}:
            if not path.exists() and path.parent == ROOT / "private" and not path.is_symlink():
                continue
        if path.is_symlink() or not path.is_file() or not path.stat().st_size:
            raise SystemExit(f"Missing or invalid {name} secret. Check the mount and deploy/prepare.py.")

        if name == "google_oauth":
            try:
                web = json.loads(path.read_text())["web"]
                if not web["client_id"] or not web["client_secret"] or services["gateway"]["environment"]["WADDLEBY_GOOGLE_REDIRECT_URI"] not in web["redirect_uris"]:
                    raise ValueError
            except (KeyError, TypeError, ValueError, OSError):
                raise SystemExit("Download the Google Web client JSON with the exact WADDLEBY_GOOGLE_REDIRECT_URI.") from None

    if chat.get("WADDLEBY_LIVE_VOICE") == "true" and not chat.get("WADDLEBY_LIVE_VOICE_API_KEY"):
        raise SystemExit("Set WADDLEBY_LIVE_VOICE_API_KEY or disable voice.")
    if "triage" in services:
        env = services["triage"]["environment"]
        if not env.get("WADDLEBY_TRIAGE_ENDPOINT") and not env.get("WADDLEBY_DECISIONS_API_KEY"):
            raise SystemExit("Set WADDLEBY_DECISIONS_API_KEY or disable hosted screening.")
    for key, low, high in (("DAILY_AI_RUNS", 0, 1000), ("DAILY_UPDATES", 0, 1000),
                           ("DAILY_CONNECTOR_RUNS", -1, 0), ("TRIAGE_MONTHLY_TOKENS", 0, 1000000000)):
        name = "WADDLEBY_" + key
        value = worker.get(name)
        if value is None:
            continue
        if key == "DAILY_CONNECTOR_RUNS" and value not in ("0", "-1"):
            raise SystemExit(f"Set {name} to 0 (paused) or -1 (uncapped). A positive value does not cap usage.")
        if not re.fullmatch("-?[0-9]{1,10}", value) or not low <= int(value) <= high:
            raise SystemExit(f"Set {name} between {low} and {high}.")
        print(f"{key}: {value if value != '-1' else 'uncapped'}")

    roles = [services[key] for key in ("chat", "gateway", "worker", "migrate", "agent", "triage") if key in services]
    source = all("build" in role for role in roles)
    if not source and not all("build" not in role and re.search(r"@sha256:[a-f0-9]{64}$", role.get("image", "")) for role in roles):
        raise SystemExit("Use matching source builds or the digest-pinned release bundle for all roles.")
    print("Configuration OK.", "Source build." if source else "Prebuilt release.")
    return source


def status(services):
    rows = capture(*COMPOSE, "ps", "--all", "--format", "json", hint="Cannot read Compose service health.")
    entries = json.loads(rows) if rows.startswith("[") else [json.loads(line) for line in rows.splitlines()]
    by_service = {item["Service"]: item for item in entries
                  if "com.docker.compose.oneoff=True" not in item.get("Labels", "")}
    problems = []
    for name in ("postgres", "migrate", "nats", "agent", "chat", "gateway", "worker", "triage", "caddy", "lan"):
        if name not in services:
            continue
        item = by_service.get(name, {})
        if name == "migrate":
            ok = item.get("State") == "exited" and item.get("ExitCode") == 0
        else:
            ok = item.get("State") == "running" and item.get("Health") in ("", "healthy", None)
        if not ok:
            problems.append(name)
    if problems:
        raise SystemExit("Not ready: " + ", ".join(problems) +
                         ". Inspect docker compose ps -a and service logs privately. Keep existing volumes.")
    print("Stack ready. Check /readyz for HTTP 204.")
    if "caddy" in services or "lan" in services:
        print("Open your configured HTTPS address.")
    else:
        address = capture(*COMPOSE, "port", "chat", "8080", hint="Check the HTTP port mapping.")
        print(f"Open http://{address}/ on the Docker host.")
    print("For first sign-in, read docker compose logs chat privately. The temporary password lasts 30 minutes.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--check", action="store_true", help="validate the prepared configuration only")
    mode.add_argument("--status", action="store_true", help="validate configuration and check the running stack")
    mode.add_argument("--skip-login", action="store_true", help="defer Codex login to the host operator")
    args = parser.parse_args()
    os.chdir(ROOT)
    version = capture(*COMPOSE, "version", "--short", hint="Install Docker Compose v2.24.4 or newer.")
    match = re.match(r"v?(\d+)\.(\d+)\.(\d+)", version)
    if not match or tuple(map(int, match.groups())) < (2, 24, 4):
        raise SystemExit("Install Docker Compose v2.24.4 or newer.")
    config = json.loads(capture(*COMPOSE, "config", "--format", "json",
                                hint="Cannot load Compose. Check COMPOSE_FILE, your app list and .env privately."))
    fresh = not (args.check or args.status)
    source = check(config, fresh)
    if args.check:
        return
    if capture("docker", "info", "--format", "{{.OSType}}", hint="Start Docker and check your Docker context.") != "linux":
        raise SystemExit("Select a Docker context that runs Linux containers.")
    if args.status:
        status(config["services"])
        return

    # Never provision new credentials or run migrations over an existing installation.
    volumes = capture("docker", "volume", "ls", "--format", "{{.Name}}", hint="Cannot check existing volumes.")
    existing = set(volumes.splitlines())
    if config["volumes"]["pgdata"]["name"] in existing:
        raise SystemExit("Existing database volume. Use --status or the documented upgrade and recovery procedure.")
    if any(vol["name"] in existing for vol in config["volumes"].values()):
        raise SystemExit("Existing project volumes. Check COMPOSE_PROJECT_NAME and use the recovery procedure.")
    subprocess.run([sys.executable, "deploy/prepare.py"], check=True)
    subprocess.run([*COMPOSE, "build" if source else "pull"], check=True)
    agent = config["services"]["agent"]["environment"]
    if not args.skip_login and agent.get("WADDLEBY_PROVIDER", "codex") == "codex":
        subprocess.run([*COMPOSE, "up", "-d", "--no-build", "--wait", "nats", "agent"], check=True)
        logged_in = subprocess.run([*COMPOSE, "exec", "-T", "agent", "codex", "login", "status"], capture_output=True)
        if logged_in.returncode:
            subprocess.run([*COMPOSE, "exec", "agent", "codex", "login", "--device-auth"], check=True)
    subprocess.run([*COMPOSE, "up", "-d", "--no-build", "--wait", "--wait-timeout", "180"], check=True)
    status(config["services"])


if __name__ == "__main__":
    try:
        main()
    except FileNotFoundError:
        sys.exit("Check that Docker and the complete installation files are present.")
    except subprocess.CalledProcessError:
        sys.exit("Setup stopped. Run python3 deploy/install.py --status and inspect the failed step privately.")
