"""Read-only preflight. No image pulls, auth, service startup or provider traffic."""
import argparse
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys

root = Path(__file__).resolve().parents[1]
parser = argparse.ArgumentParser()
parser.add_argument("--offline", action="store_true", help="check the specimen without credentials or daemon")
parser.add_argument("--running", action="store_true", help="also check health of the live local stack")
args = parser.parse_args()
if args.offline and args.running:
    parser.error("select one mode")
failed = []


def check(name, result):
    print(("PASS " if result else "FAIL ") + name)
    if not result:
        failed.append(name)


def run(*argv):
    return subprocess.check_output(argv, cwd=root, text=True, env=env, timeout=20,
                                   stderr=subprocess.DEVNULL).strip()


env = os.environ.copy()
for key in list(env):
    if key.startswith(("ASSISTANT_", "COMPOSE_")):
        env.pop(key)
images = json.loads((root / "images.lock.json").read_text())
if args.offline:
    # Parser inputs only. They cannot be used to run the product.
    env.update(ASSISTANT_IMAGE=images["node"], ASSISTANT_AGENT_IMAGE=images["debian"],
               ASSISTANT_PUBLIC_URL="https://fixture.invalid")
try:
    cmd = ["docker", "compose", "--env-file", ".env.example" if args.offline else ".env",
           "-f", "compose.yaml"]
    data = json.loads(run(*cmd, "--profile", "*", "config", "--no-env-resolution", "--format", "json"))
    services = data["services"]
    check("core and optional services", set(services) == set("postgres migrate app broker worker egress agent dump tailscale".split()))
    check("tag and digest pins", all(re.fullmatch(r".+:[\w.-]+@sha256:[0-9a-f]{64}", s["image"]) for s in services.values()))
    check("upstream image lock", all(services[n]["image"] == images["postgres"] for n in ("postgres","dump","migrate"))
          and services["tailscale"]["image"] == images["tailscale"])
    check("restricted containers", all(s.get("read_only") and s["user"].split(":")[0] not in ("0","root")
          and "ALL" in s.get("cap_drop", []) and s.get("mem_limit") and s.get("pids_limit")
          and "no-new-privileges:true" in s.get("security_opt",[]) for s in services.values()))
    ports = [(n,p.get("host_ip"),int(p["published"])) for n,s in services.items() for p in s.get("ports",[])]
    check("only loopback app published", ports == [("app","127.0.0.1",8080)])
    check("worker has IPC only", services["worker"].get("network_mode") == "none"
          and not any(services["worker"].get(k) for k in ("secrets","env_file","ports")))
    check("isolated model and data planes", all(data["networks"][n].get("internal") for n in ("db","model"))
          and set(services["agent"]["networks"]) == {"model"}
          and set(services["postgres"]["networks"]) == {"db"})
    check("migration gates broker startup", services["broker"]["depends_on"]["migrate"]["condition"] == "service_completed_successfully")
    if not args.offline:
        if platform.system() != "Linux":
            raise SystemExit("Host checks require the dedicated Linux server. Use --offline for the specimen.")
        check("dedicated Linux host", platform.system()=="Linux" and platform.machine() in ("x86_64","aarch64"))
        release = platform.freedesktop_os_release()
        check("tested distro family", (release.get("ID"),release.get("VERSION_ID")) in (("debian","13"),("ubuntu","26.04")))
        check("kernel baseline", tuple(map(int,platform.release().split(".")[:2])) >= (6,12))
        check("cgroup v2", Path("/sys/fs/cgroup/cgroup.controllers").is_file())
        check("clock synchronized", run("timedatectl","show","-p","NTPSynchronized","--value")=="yes")
        check("host disk headroom", shutil.disk_usage(root).free > 10*1024**3)
        check("backup target", Path("/var/backups/assistant").is_dir())
        check("Docker server", bool(run("docker","version","--format","{{.Server.Version}}")))
        server = json.loads(run("docker","info","--format","{{json .}}"))
        check("Docker cgroup controller", str(server.get("CgroupVersion")) == "2")
        features = ",".join(server.get("SecurityOptions", []))
        check("seccomp enabled", "seccomp" in features)
        check("standard daemon", "rootless" not in features)
        check("docker enabled after boot", run("systemctl","is-enabled","docker") == "enabled")
        storage = Path(server["DockerRootDir"])
        for mount in (storage, Path("/var/backups/assistant")):
            disk = shutil.disk_usage(mount)
            check("disk reserve " + str(mount), disk.free >= max(10*1024**3, disk.total//10))
        slots = Path("/proc/sys/user/max_user_namespaces")
        print("INFO user namespace ceiling", slots.read_text().strip() if slots.exists() else "unknown")
        lsm = Path("/sys/kernel/security/lsm")
        print("INFO active LSMs",lsm.read_text().strip() if lsm.exists() else "unknown")
        print("INFO optional runsc", "runsc" in server.get("Runtimes",{}), "KVM", Path("/dev/kvm").exists())
        print("INFO host Tailscale installed", bool(shutil.which("tailscale")))
        print("INFO firewall and nested Codex probes require live doctor")
        check("private directory", not (root / "private").stat().st_mode & 0o077)
        for name in ("admin","app_db","broker_db","work_db","queue_db","dump_db","broker_key"):
            check("secret exists " + name, (root / "private" / name).stat().st_size >= 32)
        check("release images", all(services[n]["image"] not in images.values() for n in ("agent","app")))
        check("private URL configured", not services["app"]["environment"]["ASSISTANT_PUBLIC_URL"].endswith(".invalid"))
        if args.running:
            check("backup timer", run("systemctl","is-active","assistant-backup.timer") == "active")
            rows = run(*cmd, "ps", "--format","json").splitlines()
            healthy = {r["Service"] for r in map(json.loads, rows) if r.get("Health")=="healthy"}
            check("all core health checks", set("app worker broker agent egress postgres".split()) <= healthy)
except (OSError, subprocess.SubprocessError, KeyError, ValueError) as err:
    print("Preflight unavailable.", type(err).__name__, "Check Docker Compose and the selected env file.", file=sys.stderr)
    sys.exit(2)
sys.exit(int(bool(failed)))
