"""Generate the Slack app import for this installation. No credentials needed."""
import argparse
import json
from pathlib import Path
from urllib.parse import urlsplit

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--origin", required=True, help="Waddleby HTTPS origin, e.g. https://pip.example.com")
args = parser.parse_args()
origin = urlsplit(args.origin)
if (not origin.hostname or origin.username is not None or origin.path not in ("", "/")
        or origin.query or origin.fragment or any(c.isspace() or c == chr(92) for c in args.origin)
        or origin.scheme != "https"):
    parser.error("Use an HTTPS origin without a path or credentials.")
try:
    if origin.port == 0:
        parser.error("Invalid port")
except ValueError:
    parser.error("Invalid port")
manifest = json.loads((Path(__file__).resolve().parents[1] / "console/slack-manifest.json").read_text())
manifest["oauth_config"]["redirect_urls"] = [origin.scheme + "://" + origin.netloc + "/oauth/slack/callback"]
print(json.dumps(manifest, indent=2))
