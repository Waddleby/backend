"""Choose the web app of a Compose installation: python3 deploy/web.py [0.20.1]

Finds the newest release or the given one, checks that the release workflow of
the web app signed it, and writes its digest to .env. Starts nothing."""
import os
from pathlib import Path
import re
import subprocess
import sys

REPO = "Waddleby/app-web"
ENV = Path(__file__).resolve().parents[1] / ".env"


def ask(*command, hint):
    try:
        result = subprocess.run(command, capture_output=True, text=True)
    except FileNotFoundError:
        raise SystemExit(f"Install {command[0]} first. {hint}") from None
    if result.returncode:
        raise SystemExit(hint)
    return result.stdout.strip()


def choose(version=""):
    tag = "v" + version.removeprefix("v") if version else ask(
        "gh", "release", "view", "--repo", REPO, "--json", "tagName", "--jq", ".tagName",
        hint="The GitHub CLI finds and checks the web app. Sign in with gh auth login and retry.")
    if not re.fullmatch(r"v\d+\.\d+\.\d+(-(alpha|beta|rc)\.\d+)?", tag):
        raise SystemExit("Give a version such as 0.20.1.")
    digest = ask("docker", "buildx", "imagetools", "inspect", f"ghcr.io/waddleby/web:{tag[1:]}",
                 "--format", "{{.Manifest.Digest}}", hint=f"Cannot find a container of the web app {tag}. Up to v0.19 it is built into the server.")
    image = f"ghcr.io/waddleby/web@{digest}"
    ask("gh", "attestation", "verify", "oci://" + image, "--repo", REPO, "--signer-workflow",
        f"{REPO}/.github/workflows/release.yml", "--source-ref", f"refs/tags/{tag}",
        hint=f"The signature of the web app {tag} is missing or wrong. Nothing was changed.")
    return tag, image


def save(image, name="WADDLEBY_WEB_IMAGE"):
    if ENV.is_symlink():
        raise SystemExit("Keep .env a regular file.")
    lines = ENV.read_text().splitlines() if ENV.exists() else []
    lines = [line for line in lines if not re.match(rf"\s*(export\s+)?{name}\s*=", line)]
    draft = ENV.with_name(".env.new")
    with open(os.open(draft, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "w") as file:
        file.write("\n".join([*lines, f"{name}={image}"]) + "\n")
    draft.replace(ENV)


if __name__ == "__main__":
    if len(sys.argv) > 2 or sys.argv[1:] in (["-h"], ["--help"]):
        raise SystemExit(__doc__)
    tag, image = choose(*sys.argv[1:])
    save(image)
    print(f"Web app {tag}, signature checked. To use it now: docker compose up -d web")
