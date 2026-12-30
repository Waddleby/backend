"""Build the two installation archives from a clean backend checkout."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

import yaml

# Never glob the deployment root. Operators keep overrides and secrets there.
files = [
    "LICENSE", "NOTICE", "skills/README.md",
    "deploy/prepare.py", "deploy/install.py", "deploy/Caddyfile", "deploy/https.caddy", "deploy/routes.json", "deploy/web.py",
    "deploy/slack-manifest.py", "gateway/slack-manifest.json", "deploy/releases.md", "deploy/plan.md",
    "deploy/readiness.md", "deploy/content.md", "deploy/web.md", "deploy/README.md",
    "deploy/helm/waddleby/README.md", "deploy/helm/waddleby/values.yaml",
    "compose.yaml", "deploy/compose/apps.json", "deploy/browser.md", "deploy/browser.py", "deploy/browser/seccomp.json",
]
files += [f"deploy/compose/{name}.yaml" for name in (
    "browser", "caddy", "metrics", "metrics-triage", "model", "plan", "triage",
)]


def compose(root, images, version):
    # Named after the release, so the next one doesn't start an older browser from .env.
    browser_image = "WADDLEBY_BROWSER_" + re.sub(r"[.-]", "_", version[1:]).upper()
    for name in files:
        source = Path(name)
        dest = root / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        if source.is_symlink() or not source.is_file():
            raise ValueError(f"Expected a regular file at {name}")
        if name not in {"compose.yaml", "deploy/compose/triage.yaml", "deploy/compose/model.yaml", "deploy/compose/browser.yaml"}:
            shutil.copy(source, dest)
            continue
        config = yaml.safe_load(source.read_text())
        for service in config["services"].values():
            if build := service.pop("build", None):
                service["image"] = images[build["target"]]
        if web := config["services"].get("web"):
            # .env can name another release of the web app without a new backend.
            web["image"] = "${WADDLEBY_WEB_IMAGE:-" + images["web"] + "}"
        if browser := config["services"].get("browser"):
            # The same for a newer Chromium, see deploy/browser.py.
            browser["image"] = "${" + browser_image + ":-" + images["browser"] + "}"
        dest.write_text(yaml.safe_dump(config, sort_keys=False, width=4096))

    # Check the final Compose model, including Caddy's !reset and both triage choices.
    for overlay in ("triage", "model"):
        command = ["docker", "compose", "--env-file", "/dev/null", "-f", "compose.yaml",
                   "-f", f"deploy/compose/{overlay}.yaml", "-f", "deploy/compose/browser.yaml",
                   "-f", "deploy/compose/caddy.yaml",
                   "config", "--format", "json"]
        output = subprocess.check_output(command, cwd=root, env={
            "PATH": os.environ["PATH"], "HOME": os.environ["HOME"],
            "WADDLEBY_HOST": "example.test",
            "WADDLEBY_TRIAGE_ENDPOINT": "http://model.test", "WADDLEBY_TRIAGE_MODEL": "test",
        })
        services = json.loads(output)["services"]
        for role in ("chat", "worker", "gateway", "migrate", "agent", "triage", "browser", "browser-control", "browser-proxy"):
            expected = images.get(role, images["chat"])
            if "build" in services[role] or services[role].get("image") != expected:
                raise ValueError(f"Unexpected build or image for {role}")
        if services["web"].get("image") != images["web"]:
            raise ValueError("Unexpected image for web")
        if [role for role in services if services[role].get("ports")] != ["caddy"]:
            raise ValueError("Only Caddy should publish a port")


def chart(root, images, version, out):
    source = Path("deploy/helm/waddleby")
    # Include only version-controlled chart files, even in a developer checkout.
    for name in subprocess.check_output(["git", "ls-files", "--", source], text=True).splitlines():
        dest = root / Path(name).relative_to(source)
        dest.parent.mkdir(parents=True, exist_ok=True)
        if Path(name).is_symlink():
            raise ValueError(f"Unexpected chart symlink at {name}")
        shutil.copy(name, dest)
    path = root / "values.yaml"
    values = yaml.safe_load(path.read_text())
    values["images"].update(images, pullPolicy="IfNotPresent")
    path.write_text(yaml.safe_dump(values, sort_keys=False))
    subprocess.run(["helm", "lint", "--strict", root], check=True)
    subprocess.run(["helm", "package", root, "--version", version[1:], "--app-version", version,
                    "--destination", out], check=True)
    archive = out / f"waddleby-{version[1:]}.tgz"
    rendered = subprocess.check_output(["helm", "template", "pip", archive, "--set", "browser.enabled=true"], text=True)
    if not all(ref in rendered for ref in images.values()) or ":local" in rendered:
        raise ValueError("Packaged chart did not render the release images")
    return archive


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version")
    parser.add_argument("chat_digest")
    parser.add_argument("agent_digest")
    parser.add_argument("web_digest")
    parser.add_argument("browser_digest")
    parser.add_argument("control_digest")
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    number = r"(?:0|[1-9][0-9]*)"
    if not re.fullmatch(rf"v{number}\.{number}\.{number}(-(alpha|beta|rc)\.{number})?", args.version):
        parser.error("Expected vX.Y.Z or vX.Y.Z-(alpha|beta|rc).N")
    for digest in (args.chat_digest, args.agent_digest, args.web_digest, args.browser_digest, args.control_digest):
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
            parser.error("Expected an immutable sha256 image digest")
    images = {"chat": "ghcr.io/waddleby/backend@" + args.chat_digest,
              "agent": "ghcr.io/waddleby/agent@" + args.agent_digest,
              "web": "ghcr.io/waddleby/web@" + args.web_digest,
              "browser": "ghcr.io/waddleby/browser@" + args.browser_digest,
              "browser-control": "ghcr.io/waddleby/browser-control@" + args.control_digest}

    out = args.output
    out.mkdir()
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp) / f"waddleby-{args.version}"
        compose(root, images, args.version)
        bundle = out / f"{root.name}.tar.gz"
        with tarfile.open(bundle, "w:gz") as tar:
            tar.add(root, arcname=root.name)
        package = chart(Path(temp) / "waddleby", images, args.version, out)
    (out / "SHA256SUMS").write_text("".join(
        f"{hashlib.sha256(path.read_bytes()).hexdigest()}  {path.name}\n" for path in (bundle, package)
    ))


if __name__ == "__main__":
    main()
