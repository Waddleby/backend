"""Run the real installer in an isolated Compose project without provider sign-in."""
import argparse
import hashlib
import io
from http.client import HTTPConnection
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import tarfile
import tempfile
import time


def web_versions(request, compose, env, directory, password):
    """Each supported release of the web app on this server, while the server keeps running."""
    if "WADDLEBY_WEB_IMAGES" not in os.environ:
        return
    versions = [line.split() for line in os.environ["WADDLEBY_WEB_IMAGES"].splitlines()]
    assert versions, "No web app to test"
    # A named assistant skips the setup, which needs a real ChatGPT plan.
    body = "Name: Pip\nColor: #7A5CFF\n".encode()
    key = f"identity/{hashlib.sha256(body).hexdigest()}.md"
    archive = io.BytesIO()
    with tarfile.open(fileobj=archive, mode="w") as tar:
        info = tarfile.TarInfo(key)
        info.size, info.uid, info.gid = len(body), 10001, 10001
        tar.addfile(info, io.BytesIO(body))
    subprocess.run(["docker", "compose", "run", "--rm", "-T", "--no-deps", "archive", "-xf", "-"],
                   cwd=directory, env=env, input=archive.getvalue(), check=True)
    compose("exec", "-T", "postgres", "psql", "-qX", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "assistant",
            "-c", f"UPDATE assistant.chat_automation SET identity_key='{key}',identity_rev=1")
    before = compose("ps", "-q", "chat", "caddy")
    # Below node_modules, so the test of each release finds its browser library.
    script = Path(__file__).resolve().parents[1] / "node_modules/.cache/web-test.mjs"
    script.parent.mkdir(parents=True, exist_ok=True)
    for image, test in versions:
        script.write_bytes(Path(test).read_bytes())
        env["WADDLEBY_WEB_IMAGE"] = image
        compose("up", "-d", "--no-build", "--wait", "--wait-timeout", "60", "web")
        address = "http://" + compose("port", "caddy", "8080")
        # The script comes from another repository, so it gets no token. The password
        # is not an argument, because a failure prints the command.
        needed = {key: os.environ[key] for key in ("PATH", "HOME", "CI") if key in os.environ}
        result = subprocess.run(["node", script, address], env={**needed, "WADDLEBY_TEST_PASSWORD": password},
                                stdout=subprocess.PIPE, text=True, check=True)
        assert "PASS web" in result.stdout, "The page test of the web app did not run"
        print(result.stdout.strip())
    assert before == compose("ps", "-q", "chat", "caddy"), "Updating the web app restarted something else"


def exercise(directory, soak_minutes=0):
    # Ignore operator .env files, overrides, project names and provider settings.
    env = {key: os.environ[key] for key in ("HOME", "PATH", "DOCKER_CONFIG", "DOCKER_HOST", "DOCKER_CONTEXT") if key in os.environ}
    env.update(COMPOSE_PROJECT_NAME="wbinstall" + secrets.token_hex(8), WADDLEBY_PORT="0")
    if web := os.environ.get("WADDLEBY_WEB_IMAGES", "").split():
        env["WADDLEBY_WEB_IMAGE"] = web[0]

    def run(*args, **kwargs):
        return subprocess.run(args, cwd=directory, env=env, check=True, text=True, **kwargs)

    def compose(*args):
        try:
            return run("docker", "compose", *args, capture_output=True).stdout.strip()
        except subprocess.CalledProcessError as error:
            print(error.stderr, file=sys.stderr)
            raise

    def request(path, payload=None, *, session="", expected=200):
        address = compose("port", "caddy", "8080")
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
        # An installation from before still has its Google app in a file. Google is not called.
        oauth = Path(directory) / "private/google_oauth.json"
        fixture = {"web": {"client_id": "test", "client_secret": "fixture-private-value", "redirect_uris": []}}
        oauth.write_text(json.dumps(fixture))
        oauth.chmod(0o444)
        (Path(directory) / "private/apps.json").write_text('{"x-waddleby-apps": ["google"]}')
        run(sys.executable, "deploy/prepare.py")
        env["COMPOSE_FILE"] = os.pathsep.join(["compose.yaml", "private/apps.json"])
        try:
            run(*install, "--check", capture_output=True)
        except subprocess.CalledProcessError as error:
            assert "http://127.0.0.1:8080/oauth/google/callback" in error.stderr
            assert "fixture-private-value" not in error.stderr + error.stdout
        else:
            raise AssertionError("Missing Google redirect was accepted")
        fixture["web"]["redirect_uris"].append("http://127.0.0.1:8080/oauth/google/callback")
        oauth.chmod(0o644)
        oauth.write_text(json.dumps(fixture))
        run(*install, "--check")
        config = json.loads(compose("config", "--format", "json"))
        gateway = config["services"]["gateway"]
        assert {item["source"] for item in gateway["secrets"]} == {"bus_gateway", "google_oauth"}
        assert not any(item["source"] == "google_oauth" for item in config["services"]["chat"]["secrets"])
        assert "db" not in gateway["networks"] and not gateway.get("ports")
        # Compose merges networks with the same name, also those of an overlay.
        merged = json.loads(compose("-f", "compose.yaml", "-f", "deploy/compose/browser.yaml",
                                    "config", "--no-interpolate", "--format", "json"))
        assert merged["networks"]["pages"]["internal"]
        assert {name for name, service in merged["services"].items() if "pages" in service.get("networks", {})} == {"web", "caddy"}
        # The fictional account has no tool grants or automatic checks.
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
        server = request(settings + "/server", session=session)
        assert "fixture-private-value" not in json.dumps(server) and not server.get("missing"), server.get("missing")
        assert [entry["name"] for group in server["groups"] if group["id"] == "google" for entry in group["entries"]] == ["Google"]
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
        web_versions(request, compose, env, directory, password)
        print("PASS first sign-in, persisted owner, readiness and reinstall refusal")
        if soak_minutes:
            ids = compose("ps", "-q").splitlines()
            assert len(ids) == 8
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
    # As in a shell that just made a backup. The containers run as other users.
    os.umask(0o077)
    with tempfile.TemporaryDirectory() as work:
        subprocess.run(["git", "checkout-index", "--all", "--prefix=" + work + "/"],
                       check=True, cwd=Path(__file__).resolve().parents[1])
        skill = Path(work, "skills/exhibition/SKILL.md")
        skill.parent.mkdir()
        skill.write_text("---\nname: exhibition\ndescription: Plan a visit\n---\nCheck the opening hours.\n")
        exercise(work, args.soak_minutes)
