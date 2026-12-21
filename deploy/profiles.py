#!/usr/bin/env python3
"""Check out private Markdown from the loopback owner API and apply one file at a time."""
import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import tempfile
from uuid import UUID, uuid4

PRIVATE = Path(__file__).resolve().parents[1] / "private"
ROOT = PRIVATE / "profiles"
FILES = {"communication": "SOUL.md", "about": "USER.md", "core": "MEMORY.md", "conventions": "AGENTS.md"}


def request(port, path, body=None):
    client = http.client.HTTPConnection("127.0.0.1", port, timeout=15)
    try:
        headers = {"Authorization": "Bearer " + (PRIVATE / "chat_token").read_text().strip(),
                   "X-Waddleby-Contract": "v1", "Content-Type": "application/json"}
        client.request("POST" if body else "GET", "/v1/chat" + path, json.dumps(body) if body else None, headers)
        response = client.getresponse()
        if response.status != 200:
            raise SystemExit(f"HTTP {response.status}. Check the connection or pull a fresh copy before retrying.")
        return json.load(response)
    finally:
        client.close()


def read(port, topic):
    suffix = "&scope=" + str(UUID(topic)) if topic else ""
    page = request(port, "?workspace=1&limit=1" + suffix)
    book = page.get("topicMemory" if topic else "memory")
    if not book or book["book"] != (topic or page["chatId"]):
        raise SystemExit("Notebook unavailable.")
    return page, book


def identity_text(identity, role=""):
    return f'Name: {identity["name"]}\nColor: {identity["color"]}' + ("\n\n" + role if role else "")


def digest(text):
    return hashlib.sha256(text.encode()).hexdigest()


def write(path, text):
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as out:
        out.write(text + "\n")
    os.replace(out.name, path)


def pull(port, topic):
    page, book = read(port, topic)
    root = Path(tempfile.mkdtemp(prefix="topic-" if topic else "main-", dir=ROOT))
    files = {}
    workspace = page["workspace"]
    index = ["# Notebook", "", "Open a file to edit it. Apply one change at a time. Review suggestions and skills in Waddleby.", ""]
    if not topic:
        identity = workspace["identity"]
        role = next((n for n in reversed(book["notes"]) if n["category"] == "identity"
                     and n["origin"] == "owner" and not n.get("disputed")), {})
        text = identity_text(identity, role.get("body", ""))
        write(root / "IDENTITY.md", text)
        if identity["rev"]:
            files["IDENTITY.md"] = dict(identityRev=identity["rev"], hash=digest(text),
                                        category="identity", id=role.get("id", str(uuid4())), rev=role.get("revision", 0))
        index.append(f'- IDENTITY.md · revision {identity["rev"]}')
    for n in reversed(book["notes"]):
        if not topic and n["id"] == role.get("id"):
            continue
        key = n["category"]
        canonical = FILES.get(key)
        editable = n["origin"] == "owner" and not n.get("disputed")
        area = n.get("area", "")
        if editable and canonical and canonical not in files and (topic or not area):
            name = canonical
        else:
            folder = "notes" if editable else "review"
            name = f'{folder}/{key}/{UUID(n["id"])}.md'
        write(root / name, n["body"])
        if editable:
            files[name] = dict(category=key, id=n["id"], rev=n["revision"], hash=digest(n["body"]))
        index.append(f'- {name} · {area or "unscoped"} · {n["origin"]} · revision {n["revision"]}')
    for key, name in FILES.items():
        if name not in files:
            write(root / name, "")
            files[name] = dict(category=key, id=str(uuid4()), rev=0, hash=digest(""))
            index.append(f"- {name} · empty")
    for skill in workspace.get("personalSkills", []):
        if skill["topicId"] == book["book"] and skill["state"] == "enabled":
            name = f'skills/{UUID(skill["id"])}/SKILL.md'
            write(root / name, skill["body"])
            index.append(f'- {name} · read only · revision {skill["rev"]}')
    write(root / "README.md", "\n".join(index))
    write(root / ".checkout.json", json.dumps(dict(files=files, chat=page["chatId"], topic=topic, version=book["version"])))
    return root


def apply(port, path, undo):
    path = path.absolute()
    if path.resolve() != ROOT.resolve() / path.relative_to(ROOT) or not path.is_file():
        raise SystemExit("Choose a regular file in a private checkout.")
    root = ROOT / path.relative_to(ROOT).parts[0]
    manifest = root / ".checkout.json"
    name = path.relative_to(root).as_posix()
    info = json.loads(manifest.read_text())
    entry = info["files"].get(name)
    if not entry:
        raise SystemExit("This file is read only. Use Waddleby to change it.")
    page, book = read(port, info["topic"])
    if page["chatId"] != info["chat"]:
        raise SystemExit("Workspace changed.")
    identity = name == "IDENTITY.md"
    current = next((n for n in book["notes"] if n["id"] == entry["id"]), {})
    old, rev = current.get("body", ""), current.get("revision", 0)
    if current.get("disputed") or current.get("origin", "owner") != "owner" or book["version"] != info["version"]:
        raise SystemExit("Notebook changed. Pull a new copy and review differences.")
    if identity:
        appearance = page["workspace"]["identity"]
        if appearance["rev"] != entry["identityRev"]:
            raise SystemExit("Identity changed. Pull a new copy and review differences.")
        old = identity_text(appearance, old)
    if rev != entry["rev"] or digest(old) != entry["hash"]:
        raise SystemExit("Revision changed. Pull a new copy and review differences.")
    text = path.read_text(encoding="utf-8").strip()
    if undo:
        if text != old or not entry.get("history"):
            raise SystemExit("Undo needs a clean file and a previous local revision.")
        text = (root / ".history" / str(UUID(entry["history"][-1])) / path.name).read_text().strip()
    elif not text:
        raise SystemExit("Use Forget in Waddleby to remove a memory.")
    if text == old:
        return
    if not undo:
        snapshot = str(uuid4())
        write(root / ".history" / snapshot / path.name, old)
        entry.setdefault("history", []).append(snapshot)
    body = text
    if identity:
        header, _, body = text.partition("\n\n")
        lines = header.splitlines()
        if len(lines) != 2 or not lines[0].startswith("Name: ") or not lines[1].startswith("Color: "):
            raise SystemExit("Keep the Name and Color lines. Use a #RRGGBB color or Lake, Moss or Ember.")
        body = body.strip()
        if header != identity_text(appearance):
            if body != current.get("body", ""):
                raise SystemExit("Apply appearance and role edits separately.")
            change = dict(action="set_identity", chatId=info["chat"], mode="codex", rev=appearance["rev"],
                          title=lines[0][6:].strip(), status=lines[1][7:].strip(), commandId=str(uuid4()))
            saved = request(port, "/work", change)["workspace"]["identity"]
            entry["identityRev"], text = saved["rev"], identity_text(saved, body)
        elif not body and not undo:
            raise SystemExit("Use Forget in Waddleby to remove the assistant role.")
        else:
            text = identity_text(appearance, body)
    if body != current.get("body", ""):
        action = "forget" if not body else "edit" if rev else "add"
        change = dict(action=action, chatId=info["chat"], version=book["version"], id=entry["id"])
        if info["topic"]:
            change["topicId"] = info["topic"]
        if body:
            change.update(body=body, category=entry["category"])
        changed = request(port, "/memory", change)["topicMemory" if info["topic"] else "memory"]
        info["version"] = changed["version"]
        entry["rev"] = changed["version"] if body else 0
    if undo:
        entry["history"].pop()
    entry["hash"] = digest(text)
    write(manifest, json.dumps(info))
    write(path, text)


if __name__ == "__main__":
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port", default=int(os.getenv("WADDLEBY_PORT", "8080")), type=int)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("pull").add_argument("--topic", type=UUID)
    for command in ["apply", "undo"]:
        commands.add_parser(command).add_argument("file", type=Path)
    args = parser.parse_args()
    if PRIVATE.is_symlink() or ROOT.is_symlink():
        raise SystemExit("Choose a local private directory.")
    ROOT.mkdir(mode=0o700, exist_ok=True)
    if args.command == "pull":
        print(pull(args.port, str(args.topic) if args.topic else None))
    else:
        apply(args.port, args.file, args.command == "undo")
