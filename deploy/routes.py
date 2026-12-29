"""Write routes.json into Caddy, the chart and the proxy examples. --check only compares."""
import argparse
import json
from pathlib import Path
import re
import sys

here = Path(__file__).resolve().parent
routes = json.loads((here / "routes.json").read_text())
paths = routes["backend"]
if any(not re.fullmatch(r"/[a-z0-9]+(/\*)?", path) for path in paths):
    raise SystemExit("A path is /name for one address or /name/* for everything below it.")
# The examples are for a public address, which leaves these out.
public = [path for path in paths if path not in routes["loopbackOnly"]]
below = [path[1:-2] for path in public if path.endswith("/*")]
exact = [path[1:] for path in public if not path.endswith("/*")]
traefik = " || ".join([f"PathPrefix(`/{name}/`)" for name in below] + [f"Path(`/{name}`)" for name in exact])
blocks = {
    "caddy": " ".join(["@backend path", *paths]),
    "page": " ".join(["@page not path", *paths]),
    "traefik": f"traefik.http.routers.waddleby-api.rule: Host(`pip.example.com`) && ({traefik})",
    "nginx": f"location ~ ^/(({'|'.join(below)})/|({'|'.join(exact)})$) {{",
}


def fill(text):
    """Replace the line after each "routes.json: NAME" comment and keep its indent."""
    return re.sub(r"(?m)^(.*routes\.json: (\w+).*\n)([ \t]*).*$",
                  lambda m: m[1] + m[3] + blocks[m[2]], text)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    check = parser.parse_args().check
    want = {here / name: fill((here / name).read_text()) for name in ("Caddyfile", "web.md")}
    chart = here / "helm/waddleby/files"
    want[chart / "Caddyfile"] = want[here / "Caddyfile"]
    want[chart / "routes.json"] = (here / "routes.json").read_text()
    stale = [path for path, text in want.items() if not path.is_file() or path.read_text() != text]
    if check and stale:
        sys.exit("Run python3 deploy/routes.py. Out of date: " + ", ".join(str(p.relative_to(here)) for p in stale))
    for path in stale:
        path.parent.mkdir(exist_ok=True)
        path.write_text(want[path])


if __name__ == "__main__":
    main()
