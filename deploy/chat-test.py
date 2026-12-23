"""Client-side contract check inside chat-test.sh's disposable Compose project."""
from base64 import b64decode, b64encode
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from http.client import HTTPConnection
import json
from pathlib import Path
import sys
from uuid import uuid4

endpoint, output = sys.argv[1:3]
token = Path('private/chat_token').read_text().strip()


def request(path="", command=None, expected=200, authorized=True, tag=None, method=None):
    client = HTTPConnection(endpoint, timeout=12)
    headers = {'Content-Type': 'application/json', 'X-Waddleby-Contract': 'v1'}
    if authorized:
        headers['Authorization'] = 'Bearer ' + token
    if tag:
        headers['If-Match'] = tag
    try:
        data = json.dumps(command) if command else None
        client.request(method or ('POST' if command else 'GET'), '/v1/chat' + path, data, headers)
        response = client.getresponse()
        assert response.status == expected, (response.status, expected)
        return json.load(response)
    finally:
        client.close()


request(authorized=False, expected=401)
if sys.argv[3:] == ["memory"]:
    snapshot = request("?limit=1")["memory"]
    assert [item["body"] for item in snapshot["notes"]] == ["Train"]
    page = request("?workspace=1")
    archived = next(t for t in page["workspace"]["topics"] if t["title"] == "Japan")
    assert archived["archived"]
    history = request("?workspace=1&scope=" + archived["id"])["messages"]
    assert history and all(row["topicId"] == archived["id"] for row in history)
    command = dict(chatId=page["chatId"], mode="codex", commandId=str(uuid4()), action="create_task", title="Fallback")
    response = request("/work", command)
    assert response == request("/work", command)
    task = next(t for t in response["workspace"]["tasks"] if t["id"] == command["commandId"])
    assert task["state"] == "open"
    request("/work", dict(command, action="complete", target=task["id"], commandId=str(uuid4()), rev=task["rev"], title=""))
    print("PASS HTTP fallback, scoped topic history and command retry")
    print("PASS memory persisted across PostgreSQL and chat service restarts")
    sys.exit(0)
# A file is promoted atomically with its message. HTTP retries use the
# same part numbers as WebSocket and return the same bytes after restart.
content = b"Please review this itinerary.\n" * 3000
stride = 64 * 1024
if Path(output).exists():
    page = request()
    assert page == json.loads(Path(output).read_text())
    meta, = (row['file'] for row in page['messages'] if row.get('file'))
    read = dict(id=meta["id"], chatId=page["chatId"], topicId=meta["topicId"], part=0)
    request("/files/get", read, authorized=False, expected=401)
    recovered = b"".join(b64decode(request("/files/get", dict(read, part=i))["part"]["data"], validate=True)
                         for i in range((meta["size"] + stride - 1) // stride))
    assert content == recovered and sha256(recovered).hexdigest() == meta["digest"]
    print("PASS HTTP multipart file retry and download after restart")
    sys.exit(0)
first = request()
assert first["mode"] == "codex" and first["messages"] == []
base = first['chatId']
command = {'commandId': str(uuid4()), 'body': 'Train to Zürich 🚆'}
request(command=command, expected=428)
request(command=command, tag=f'"{base}:invalid"', expected=412)
request(command=command, tag=f'"{uuid4()}:codex"', expected=412)
assert not request()['messages']
tag = f'"{base}:codex"'
with ThreadPoolExecutor(max_workers=6) as pool:
    copies = list(pool.map(lambda _: request(command=command, tag=tag), range(10)))
    assert all(result == copies[0] for result in copies)
    commands = [{'commandId': str(uuid4()), 'body': f'Note {n}'} for n in range(20)]
    item = commands[0]
    item["file"] = dict(name="itinerary.txt", kind="text", size=len(content), digest=sha256(content).hexdigest())
    for i, start in enumerate(range(0, len(content), stride)):
        part = dict(id=item["commandId"], chatId=base, topicId=base, part=i,
                    data=b64encode(content[start:start + stride]).decode())
        request("/files/put", part, authorized=False, expected=401)
        ack = request("/files/put", part)
        assert ack == request("/files/put", part) and "data" not in ack["part"]
        if i == 0:
            request(command=item, tag=tag, expected=409)
    list(pool.map(lambda c: request(command=c, tag=tag), commands))
request(command={**command, "body": "different"}, tag=tag, expected=409)
# A picture can arrive before its call has a record. Deleting it is final.
pixels = (
    '/9j/2wCEAFA3PEY8MlBGQUZaVVBfeMiCeG5uePWvuZHI//////////////////////////////////////////////////8BVVpa'
    'eGl464KC6//////////////////////////////////////////////////////////////////////////AAAsIAAgACAEBEQD/'
    'xADSAAABBQEBAQEBAQAAAAAAAAAAAQIDBAUGBwgJCgsQAAIBAwMCBAMFBQQEAAABfQECAwAEEQUSITFBBhNRYQcicRQygZGhCCNC'
    'scEVUtHwJDNicoIJChYXGBkaJSYnKCkqNDU2Nzg5OkNERUZHSElKU1RVVldYWVpjZGVmZ2hpanN0dXZ3eHl6g4SFhoeIiYqSk5SV'
    'lpeYmZqio6Slpqeoqaqys7S1tre4ubrCw8TFxsfIycrS09TV1tfY2drh4uPk5ebn6Onq8fLz9PX29/j5+v/aAAgBAQAAPwClX//Z'
)
pictures = f"/calls/{uuid4()}/pictures"
shot = dict(id=str(uuid4()), chatId=base, startMs=1000, reason="asked", said="This is the router.", data=pixels)
request(pictures, shot, authorized=False, expected=401)
request(pictures, dict(shot, data="bm90IGEgcGljdHVyZQ=="), expected=422)
assert request(pictures, shot) == request(pictures, shot) == dict(id=shot["id"], state="stored")
listed = request(pictures)
assert [p["id"] for p in listed["pictures"]] == [shot["id"]] and listed["notes"] == []
assert request(f"{pictures}/{shot['id']}")["data"] == pixels
request(f"{pictures}/{shot['id']}", method="DELETE", authorized=False, expected=401)
for _ in range(2):
    request(f"{pictures}/{shot['id']}", method="DELETE")
assert request(pictures)["pictures"] == []
request(f"{pictures}/{shot['id']}", expected=409)
assert request(pictures, shot)["state"] == "deleted"
full = request()
rows = full["messages"]
assert len(rows) == 21 and not full["more"]
assert rows[0]['id'] == command['commandId'] and rows[0]['body'] == command['body']
assert all(row["state"] == "queued" for row in rows)
assert [r['seq'] for r in rows] == list(range(1, 22))
assert request('?after=0&limit=4')['messages'] == rows[:4]
assert request('?before=8&limit=4')['messages'] == rows[3:7]
assert request('?after=17')['messages'] == rows[17:]
assert request('?limit=4')['more']
Path(output).write_text(json.dumps(full))
