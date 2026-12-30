"""Choose the newest Chromium for a Compose installation: python3 deploy/browser.py

Checks that the update workflow of Waddleby signed the image, and writes its
digest to .env. Starts nothing."""
import re
import sys
from pathlib import Path

from web import ask, save

REPO = "Waddleby/backend"


def release():
    """The setting of this release in the download, and its version."""
    text = (Path(__file__).parent / "compose/browser.yaml").read_text()
    if not (found := re.search(r"WADDLEBY_BROWSER_(\d+)_(\d+)_(\d+)(?:_([A-Z]+)_(\d+))?(?=:-)", text)):
        raise SystemExit("This works in the download of a release. From source, build the browser again.")
    major, minor, patch, kind, number = found.groups()
    return found[0], f"{major}.{minor}.{patch}" + (f"-{kind.lower()}.{number}" if kind else "")


if __name__ == "__main__":
    if len(sys.argv) > 1:
        raise SystemExit(__doc__)
    name, version = release()
    tag = f"ghcr.io/waddleby/browser:{version}-chromium"
    digest = ask("docker", "buildx", "imagetools", "inspect", tag,
                 "--format", "{{.Manifest.Digest}}", hint="Cannot find a newer Chromium for this release. The one you have stays.")
    ask("gh", "attestation", "verify", f"oci://ghcr.io/waddleby/browser@{digest}", "--repo", REPO, "--signer-workflow",
        f"{REPO}/.github/workflows/browser-update.yml", "--source-ref", "refs/heads/main",
        hint="The signature of the browser is missing or wrong, or the GitHub CLI is not signed in. Nothing was changed.")
    save(f"{tag}@{digest}", name)
    print("Newest Chromium, signature checked. To use it now, with your usual files: docker compose up -d browser")
