import base64
import json
import os
import re
import socket
import sqlite3
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


ACCOUNT = "0123456789abcdef0123456789abcdef"
REMOTE_ID = "remote-object"
USERNAME = "admin"
PASSWORD = "smoke-password-123"
READY_TOKEN = "rust-smoke-ready"
PAYLOAD = b"abcdef"
CARRIER = b"\x00" * 86 + PAYLOAD


def field(number, value):
    tag = number << 3 | 2
    size = len(value)
    prefix = bytearray()
    while size >= 128:
        prefix.append((size & 127) | 128)
        size >>= 7
    prefix.append(size)
    return bytes((tag,)) + bytes(prefix) + value


def download_response(origin):
    return field(1, field(5, field(3, field(5, origin + "/content/redirect1"))))


class GoogleFixture(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        self.rfile.read(length)
        if self.path == "/auth":
            body = f"Auth=smoke-bearer\nExpiry={int(time.time()) + 3600}\n".encode()
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        if self.path == "/download":
            origin = f"http://{self.server.server_address[0]}:{self.server.server_address[1]}"
            body = download_response(origin)
            self.send_response(200)
            self.send_header("Content-Type", "application/x-protobuf")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_error(404)

    def do_GET(self):
        if self.path == "/content/redirect1":
            self.send_response(302)
            self.send_header("Location", "/content/redirect2")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if self.path == "/content/redirect2":
            self.send_response(302)
            self.send_header("Location", "/content/remote")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if self.path != "/content/remote":
            self.send_error(404)
            return
        requested = self.headers.get("Range")
        if requested:
            match = re.fullmatch(r"bytes=(\d+)-(\d+)", requested)
            if not match:
                self.send_error(416)
                return
            start, end = (int(value) for value in match.groups())
            if start < 0 or end < start or end >= len(CARRIER):
                self.send_error(416)
                return
            body = CARRIER[start : end + 1]
            self.send_response(206)
            self.send_header("Content-Range", f"bytes {start}-{end}/{len(CARRIER)}")
        else:
            body = CARRIER
            self.send_response(200)
        self.send_header("Content-Type", "image/bmp")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def make_fixture(root):
    schema_path = Path(__file__).resolve().parents[1] / "src" / "schema.sql"
    schema = schema_path.read_text(encoding="utf-8")
    now = time.time_ns()
    manifest = {
        "version": 1,
        "logicalSize": len(PAYLOAD),
        "policy": {"format": "bmp", "partSize": 150000000},
        "parts": [
            {
                "plan": {"index": 0, "offset": 0, "length": len(PAYLOAD), "kind": "bmp", "budget": 150000000},
                "carrier": {
                    "format": "guludrive-bmp-v2",
                    "sha1": "",
                    "size": len(CARRIER),
                    "payloadOffset": 86,
                    "payloadSize": len(PAYLOAD),
                },
                "remote": {
                    "id": REMOTE_ID,
                    "accountID": ACCOUNT,
                    "dedupKey": "fixture-dedup",
                    "sha1": "",
                    "size": len(CARRIER),
                },
                "uploadState": "confirmed",
                "albumState": "attached",
                "trashState": "",
            }
        ],
    }
    db_path = root / "store.db"
    with sqlite3.connect(db_path) as db:
        db.executescript(schema)
        db.execute(
            "INSERT INTO accounts(id,email,android_id,master_token) VALUES(?,?,?,?)",
            (ACCOUNT, "fixture@example.test", "01234567", "fixture-master-token"),
        )
        db.execute("INSERT INTO settings(key,value) VALUES(?,?)", ("google.selected_account", ACCOUNT))
        db.execute(
            "INSERT INTO entries(id,parent,name,dir,mtime,content_type) VALUES(?,?,?,?,?,?)",
            (2, 1, "bucket", 1, now, ""),
        )
        db.execute(
            "INSERT INTO buckets(entry,album,account,created) VALUES(?,?,?,?)",
            (2, "fixture-album", ACCOUNT, now),
        )
        db.execute(
            "INSERT INTO objects(id,account,remote,dedup,sha1,size,format,off,length,unused_at,state,parts) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
            (1, ACCOUNT, REMOTE_ID, "fixture-dedup", "", len(CARRIER), "guludrive-bmp-v2", 86, len(PAYLOAD), 0, "live", json.dumps(manifest)),
        )
        db.execute(
            "INSERT INTO entries(id,parent,name,dir,object,size,mtime,content_type) VALUES(?,?,?,?,?,?,?,?)",
            (3, 2, "fixture.txt", 0, 1, len(PAYLOAD), now, "text/plain"),
        )
        db.commit()


def request(url, method="GET", data=None, headers=None):
    request = urllib.request.Request(url, method=method, data=data, headers=headers or {})
    return urllib.request.urlopen(request, timeout=5)


def json_request(url, payload, cookie=None):
    headers = {"Content-Type": "application/json", "X-GuluDrive-Request": "1"}
    if cookie:
        headers["Cookie"] = cookie
    return request(url, method="POST", data=json.dumps(payload).encode(), headers=headers)


def wait_ready(base, process):
    probe = urllib.request.Request(base + "/api/status", headers={"X-GuluDrive-Ready": READY_TOKEN})
    for _ in range(100):
        try:
            with urllib.request.urlopen(probe, timeout=1) as response:
                if response.status == 200:
                    return
        except (OSError, urllib.error.HTTPError):
            if process.poll() is not None:
                raise RuntimeError("Rust service exited before becoming ready")
        time.sleep(0.1)
    raise RuntimeError("Rust service did not become ready")


binary = Path(os.environ["GULUDRIVE_SERVICE_BIN"]).resolve()
with socket.socket() as sock:
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]

fixture_server = ThreadingHTTPServer(("127.0.0.1", 0), GoogleFixture)
threading.Thread(target=fixture_server.serve_forever, daemon=True).start()
mock_origin = f"http://127.0.0.1:{fixture_server.server_address[1]}/"

with tempfile.TemporaryDirectory() as data_dir:
    root = Path(data_dir)
    make_fixture(root)
    env = os.environ.copy()
    env.update(
        GULUDRIVE_LISTEN=f"127.0.0.1:{port}",
        GULUDRIVE_DATA_DIR=data_dir,
        GULUDRIVE_READY_TOKEN=READY_TOKEN,
        GULUDRIVE_TEST_ORIGIN=mock_origin,
    )
    server = subprocess.Popen([str(binary)], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    base = f"http://127.0.0.1:{port}"
    try:
        wait_ready(base, server)

        with request(base + "/api/setup") as response:
            assert json.loads(response.read()) == {"initialized": False}
        with json_request(base + "/api/setup", {"username": USERNAME, "password": PASSWORD}) as response:
            assert json.loads(response.read()) == {"initialized": True}

        with json_request(base + "/api/session", {"username": USERNAME, "password": PASSWORD}) as response:
            cookie = response.headers["Set-Cookie"].split(";", 1)[0]
            assert json.loads(response.read())["username"] == USERNAME

        with request(base + "/api/status", headers={"Cookie": cookie}) as response:
            status = json.loads(response.read())
            assert response.status == 200 and status["gdirect"]["enabled"] is False
        with request(base + "/api/files?path=%2Fbucket", headers={"Cookie": cookie}) as response:
            listing = json.loads(response.read())
            assert listing["entry"]["name"] == "bucket"
            assert listing["entries"][0]["name"] == "fixture.txt"
        with request(base + "/api/file?path=%2Fbucket%2Ffixture.txt", headers={"Cookie": cookie}) as response:
            assert response.read() == PAYLOAD
        with request(base + "/api/file?path=%2Fbucket%2Ffixture.txt", headers={"Cookie": cookie, "Range": "bytes=1-3"}) as response:
            assert response.status == 206 and response.read() == b"bcd"
            assert response.headers["Content-Range"] == "bytes 1-3/6"

        try:
            request(base + "/api/file?path=%2Fbucket%2Ffixture.txt", headers={"Cookie": cookie, "Range": "bytes=99-"})
        except urllib.error.HTTPError as error:
            assert error.code == 416
            assert error.headers["Content-Range"] == "bytes */6"
        else:
            raise AssertionError("an unsatisfiable range must return 416")

        basic = base64.b64encode(f"{USERNAME}:{PASSWORD}".encode()).decode()
        dav_headers = {"Authorization": f"Basic {basic}"}
        with request(base + "/dav/", method="OPTIONS", headers=dav_headers) as response:
            assert response.status == 200 and "PROPFIND" in response.headers["Allow"]
        with request(base + "/dav/bucket/fixture.txt", method="PROPFIND", headers={**dav_headers, "Depth": "0"}) as response:
            assert response.status == 207 and b"fixture.txt" in response.read()
        with request(base + "/dav/bucket/fixture.txt", method="HEAD", headers=dav_headers) as response:
            assert response.status == 200 and response.headers["Content-Length"] == "6"
        with request(base + "/dav/bucket/fixture.txt", headers={**dav_headers, "Range": "bytes=-2"}) as response:
            assert response.status == 206 and response.read() == b"ef"
    finally:
        server.terminate()
        server.wait(timeout=10)

fixture_server.shutdown()
fixture_server.server_close()
