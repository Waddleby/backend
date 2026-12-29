"""Run the real installer in an isolated Compose project without provider sign-in."""
import argparse
from http.client import HTTPConnection
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import tempfile
import time


def exercise(directory, soak_minutes=0):
    # Ignore operator .env files, overrides, project names and provider settings.
    env = {key: os.environ[key] for key in ("HOME", "PATH", "DOCKER_CONFIG", "DOCKER_HOST", "DOCKER_CONTEXT") if key in os.environ}
    env.update(COMPOSE_PROJECT_NAME="wbinstall" + secrets.token_hex(8), WADDLEBY_PORT="0")

    def run(*args, **kwargs):
        return subprocess.run(args, cwd=directory, env=env, check=True, text=True, **kwargs)

    def compose(*args):
        try:
            return run("docker", "compose", *args, capture_output=True).stdout.strip()
        except subprocess.CalledProcessError as error:
            print(error.stderr, file=sys.stderr)
            raise

    def request(path, payload=None, *, session="", expected=200):
        address = compose("port", "chat", "8080")
        assert address.startswith("127.0.0.1:")
        conn = HTTPConnection(address, timeout=10)
        try:
            conn.request("GET" if payload is None else "POST", path,
                         json.dumps(payload) if payload is not None else None,
                         {"Content-Type": "application/json", "X-Waddleby-Contract": "v1",
                          "Authorization": "Bearer " + session})
            response = conn.getresponse()
            assert response.status == (204 if path == "/readyz" else expected), (path, response.status)
            if response.status == 200:
                return json.load(response)
        finally:
            conn.close()

    install = [sys.executable, "deploy/install.py"]
    try:
        run(*install)
        run(*install, "--check")
        # Exercise an optional connector without starting it or calling Google.
        run(sys.executable, "deploy/prepare.py", "--apps", "google")
        oauth = Path(directory) / "private/google_oauth.json"
        fixture = {"web": {"client_id": "test", "client_secret": "fixture-private-value", "redirect_uris": []}}
        oauth.write_text(json.dumps(fixture))
        env["COMPOSE_FILE"] = os.pathsep.join(["compose.yaml", "private/apps.json"])
        try:
            run(*install, "--check", capture_output=True)
        except subprocess.CalledProcessError as error:
            assert "http://127.0.0.1:8080/oauth/google/callback" in error.stderr
            assert "fixture-private-value" not in error.stderr + error.stdout
        else:
            raise AssertionError("Missing Google redirect was accepted")
        fixture["web"]["redirect_uris"].append("http://127.0.0.1:8080/oauth/google/callback")
        oauth.write_text(json.dumps(fixture))
        run(*install, "--check")
        config = json.loads(compose("config", "--format", "json"))
        gateway = config["services"]["gateway"]
        assert {item["source"] for item in gateway["secrets"]} == {"bus_gateway", "google_oauth"}
        assert not any(item["source"] == "google_oauth" for item in config["services"]["chat"]["secrets"])
        assert "db" not in gateway["networks"] and not gateway.get("ports")
        # The fictional account has no tool grants or automatic checks.
        run(sys.executable, "deploy/prepare.py", "--apps", "github")
        compose("up", "-d", "--no-deps", "--no-build", "--wait", "--wait-timeout", "90", "gateway")
        request("/readyz")
        login = "/v1/settings/login"
        assert request(login)["create"]
        # Keep all enrollment material in memory, out of CI logs.
        code = re.search(r"one-time password .*?: (\S+)", compose("logs", "--no-color", "chat"))
        assert code, "Fresh host did not offer enrollment"
        password = secrets.token_urlsafe(24)
        session = request(login, {"bootstrap": code[1], "password": password})["session"]
        settings = "/v1/settings"
        request(settings + "/gateway", expected=401)
        group = request(settings, session=session)["groups"]["github"]
        request(settings, dict(service="github", rev=group["rev"], formRev=group["formRev"],
                               entry=dict(name="Fixture", token=secrets.token_hex(32))), session=session, expected=204)
        before = compose("ps", "-q", "gateway")
        compose("restart", "chat")
        compose("up", "-d", "--no-build", "--wait", "--wait-timeout", "90")
        run(*install, "--status")
        assert not request(login)["create"]
        session = request(login, {"password": password})["session"]
        assert before == compose("ps", "-q", "gateway")
        assert request(settings, session=session)["groups"]["github"]["entries"][0]["name"] == "Fixture"
        compose("stop", "gateway")
        request("/readyz")
        request(settings + "/gateway", session=session, expected=503)
        compose("up", "-d", "--no-deps", "--no-build", "--wait", "--wait-timeout", "90", "gateway")
        request(settings + "/gateway", session=session)
        assert request(settings, session=session)["groups"]["github"]["entries"][0]["name"] == "Fixture"
        print("PASS independent API and gateway restarts, scoped credentials and account persistence")
        try:
            run(*install, capture_output=True)
        except subprocess.CalledProcessError as error:
            assert "Existing database volume" in error.stderr
        else:
            raise AssertionError("Installer accepted an existing database")
        print("PASS first sign-in, persisted owner, readiness and reinstall refusal")
        if soak_minutes:
            ids = compose("ps", "-q").splitlines()
            assert len(ids) == 6
            start = time.monotonic()
            for sample in range(4 * soak_minutes + 1):
                time.sleep(max(0, start + 15 * sample - time.monotonic()))
                stats = run("docker", "stats", "--no-stream", "--format",
                            "{{.Name}} {{.CPUPerc}} {{.MemUsage}} {{.PIDs}}", *ids,
                            capture_output=True)
                print(f"{sample * 15}s", stats.stdout.strip(), flush=True)
                for _ in range(10):
                    request("/readyz")
            assert set(compose("ps", "-q").splitlines()) == set(ids)
            restarts = run("docker", "inspect", "--format", "{{.RestartCount}}", *ids, capture_output=True)
            assert restarts.stdout.split() == ["0"] * len(ids)
            print("PASS sustained readiness without container replacements or restarts")
    finally:
        compose("down", "-v", "--rmi", "local", "--timeout", "10")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--soak-minutes", type=int, default=0, help="sample idle resources and readiness every 15 seconds")
    args = parser.parse_args()
    if args.soak_minutes < 0:
        parser.error("duration must be nonnegative")
    with tempfile.TemporaryDirectory() as work:
        subprocess.run(["git", "checkout-index", "--all", "--prefix=" + work + "/"],
                       check=True, cwd=Path(__file__).resolve().parents[1])
        exercise(work, args.soak_minutes)
