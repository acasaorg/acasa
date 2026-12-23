"""Spike 2: talks to Immich like a phone would. Throwaway.

usage: client.py <address> fill <photos> | upload <photo> | list
"""

import hashlib
import json
import os
import pathlib
import sys
import urllib.error
import urllib.request

address, command = sys.argv[1], sys.argv[2]
login = {"email": "test@example.com", "password": os.environ["TEST_LOGIN"]}


def call(method, path, body=None, token=None, kind="application/json"):
    data = json.dumps(body).encode() if isinstance(body, dict) else body
    request = urllib.request.Request(address + "/api" + path, data, method=method)
    if data is not None:
        request.add_header("Content-Type", kind)
    if token:
        request.add_header("Authorization", "Bearer " + token)
    with urllib.request.urlopen(request, timeout=30) as answer:
        raw = answer.read()
    return json.loads(raw) if answer.headers.get_content_type() == "application/json" else raw


def upload(path, token):
    edge = "acasa-spike"
    fields = {"filename": path.name, "fileCreatedAt": "2026-12-01T10:00:00.000Z", "fileModifiedAt": "2026-12-01T10:00:00.000Z"}
    body = b"".join(
        f'--{edge}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'.encode() for k, v in fields.items()
    )
    body += f'--{edge}\r\nContent-Disposition: form-data; name="assetData"; filename="{path.name}"\r\nContent-Type: image/jpeg\r\n\r\n'.encode()
    body += path.read_bytes() + f"\r\n--{edge}--\r\n".encode()
    return call("POST", "/assets", body, token, f"multipart/form-data; boundary={edge}")["id"]


try:
    if command == "fill":
        call("POST", "/auth/admin-sign-up", login | {"name": "Test"})
    token = call("POST", "/auth/login", login)["accessToken"]
    if command == "fill":
        ids = [upload(p, token) for p in sorted(pathlib.Path(sys.argv[3]).iterdir())]
        call("POST", "/albums", {"albumName": "Summer", "assetIds": ids[:4]}, token)
        print("uploaded", len(ids))
    elif command == "upload":
        print("accepted", upload(pathlib.Path(sys.argv[3]), token))
    else:
        items = call("POST", "/search/metadata", {"size": 1000}, token)["assets"]["items"]
        for item in sorted(items, key=lambda i: i["originalFileName"]):
            original = call("GET", f"/assets/{item['id']}/original", token=token)
            print(item["id"], item["originalFileName"], hashlib.sha256(original).hexdigest())
        for album in call("GET", "/albums", token=token):
            print("album", album["albumName"], album["assetCount"])
except urllib.error.HTTPError as e:
    print("refused", e.code, e.read()[:200].decode(errors="replace"))
    sys.exit(1)
except OSError as e:
    print("refused", e)
    sys.exit(1)
