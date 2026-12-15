import base64
import csv
import http.client
import json
import os
import re
import shutil
import socket
import contextlib
import sqlite3
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import xml.etree.ElementTree as ET
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


ACCOUNT = "0123456789abcdef0123456789abcdef"
REMOTE_IDS = ["legacy-part-0", "legacy-part-1"]
USERNAME = "legacy-admin"
PASSWORD = "legacy-" + "fixture-only"
READY_TOKEN = "rust-smoke-ready"
PAYLOAD = b"abcdef"
PARTS = [PAYLOAD[:3], PAYLOAD[3:]]

def field(number, value):
    tag = number << 3 | 2
    size = len(value)
    prefix = bytearray()
    while size >= 128:
        prefix.append((size & 127) | 128)
        size >>= 7
    prefix.append(size)
    return bytes((tag,)) + bytes(prefix) + value



def varint(value):
    out = bytearray()
    while value >= 128:
        out.append((value & 127) | 128)
        value >>= 7
    out.append(value)
    return bytes(out)


def integer_field(number, value):
    return varint(number << 3) + varint(value)


def proto_fields(raw):
    fields = {}
    offset = 0
    while offset < len(raw):
        tag, offset = read_varint(raw, offset)
        number, kind = tag >> 3, tag & 7
        if kind == 0:
            value, offset = read_varint(raw, offset)
        elif kind == 2:
            length, offset = read_varint(raw, offset)
            value = raw[offset : offset + length]
            offset += length
        elif kind == 1:
            value = raw[offset : offset + 8]
            offset += 8
        elif kind == 5:
            value = raw[offset : offset + 4]
            offset += 4
        else:
            raise ValueError(f"unsupported protobuf wire type: {kind}")
        fields.setdefault(number, []).append((kind, value))
    return fields


def read_varint(raw, offset):
    value = 0
    shift = 0
    while offset < len(raw) and shift < 70:
        byte = raw[offset]
        offset += 1
        value |= (byte & 127) << shift
        if byte < 128:
            return value, offset
        shift += 7
    raise ValueError("invalid protobuf varint")


def proto_bytes(raw, number):
    values = proto_fields(raw).get(number, [])
    if len(values) != 1 or values[0][0] != 2:
        raise ValueError(f"expected one length-delimited protobuf field {number}")
    return values[0][1]

def download_response(origin, remote_id):
    path = f"{origin}/content/redirect1/{urllib.parse.quote(remote_id)}"
    return field(1, field(5, field(3, field(5, path.encode()))))


class GoogleFixture(BaseHTTPRequestHandler):
    def log_message(self, *_args):
        pass

    def reply(self, status, body=b"", content_type="application/x-protobuf", headers=None):
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        for name, value in (headers or {}).items():
            self.send_header(name, value)
        self.end_headers()
        if body:
            self.wfile.write(body)

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        request_body = self.rfile.read(length)
        if self.path == "/auth":
            body = f"Auth=smoke-bearer\nExpiry={int(time.time()) + 3600}\n".encode()
            self.reply(200, body, "text/plain")
            return
        if self.path == "/download":
            remote_id = proto_bytes(proto_bytes(proto_bytes(request_body, 1), 1), 1).decode()
            origin = f"http://{self.server.server_address[0]}:{self.server.server_address[1]}"
            self.reply(200, download_response(origin, remote_id))
            return
        if self.path == "/upload":
            self.server.upload_counter = getattr(self.server, "upload_counter", 0) + 1
            self.server.current_upload_id = f"smoke-upload-{self.server.upload_counter}"
            self.reply(200, headers={"X-GUploader-UploadID": self.server.current_upload_id})
            return
        if self.path == "/commit":
            remote_id = f"uploaded-object-{self.server.upload_counter}".encode()
            self.reply(200, field(1, field(3, field(1, remote_id))))
            return
        if self.path == "/create-album":
            self.reply(200, field(1, field(1, b"fixture-created-album")))
            return
        if self.path == "/add-to-album":
            self.reply(200)
            return
        self.send_error(404)

    def do_PUT(self):
        parsed = urllib.parse.urlsplit(self.path)
        if parsed.path != "/upload" or urllib.parse.parse_qs(parsed.query).get("upload_id") != [self.server.current_upload_id]:
            self.send_error(404)
            return
        length = int(self.headers.get("Content-Length", "0"))
        carrier = self.rfile.read(length)
        remote_id = f"uploaded-object-{self.server.upload_counter}"
        self.server.remote_carriers[remote_id] = carrier
        carrier_dir = getattr(self.server, "carrier_dir", "")
        if carrier_dir:
            Path(carrier_dir).mkdir(parents=True, exist_ok=True)
            (Path(carrier_dir) / remote_id).write_bytes(carrier)
        body = integer_field(1, 2) + field(2, b"finalized")
        self.reply(200, body)

    def do_GET(self):
        path = urllib.parse.urlsplit(self.path).path
        prefix = "/content/redirect1/"
        if path.startswith(prefix):
            remote_id = urllib.parse.unquote(path[len(prefix) :])
            self.send_response(302)
            self.send_header("Location", f"/content/redirect2/{urllib.parse.quote(remote_id)}")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        prefix = "/content/redirect2/"
        if path.startswith(prefix):
            remote_id = urllib.parse.unquote(path[len(prefix) :])
            self.send_response(302)
            self.send_header("Location", f"/content/remote/{urllib.parse.quote(remote_id)}")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        prefix = "/content/remote/"
        if not path.startswith(prefix):
            self.send_error(404)
            return
        remote_id = urllib.parse.unquote(path[len(prefix) :])
        carrier = self.server.remote_carriers.get(remote_id)
        if carrier is None:
            self.send_error(404)
            return
        requested = self.headers.get("Range")
        if requested:
            match = re.fullmatch(r"bytes=(\d+)-(\d+)", requested)
            if not match:
                self.send_error(416)
                return
            start, end = (int(value) for value in match.groups())
            if start < 0 or end < start or end >= len(carrier):
                self.send_error(416)
                return
            body = carrier[start : end + 1]
            status = 206
        else:
            body = carrier
            status = 200
        self.send_response(status)
        if requested:
            self.send_header("Content-Range", f"bytes {start}-{end}/{len(carrier)}")
        self.send_header("Content-Type", "image/bmp")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def make_fixture(root):
    schema_path = Path(__file__).resolve().parent / "fixtures" / "legacy-v3.sql"
    now = time.time_ns()
    carriers = [b"\x00" * 86 + part for part in PARTS]
    parts = []
    for index, (remote_id, payload, carrier) in enumerate(zip(REMOTE_IDS, PARTS, carriers)):
        parts.append(
            {
                "plan": {
                    "index": index,
                    "offset": index * len(payload),
                    "length": len(payload),
                    "kind": "bmp",
                    "budget": 150000000,
                },
                "carrier": {
                    "format": "guludrive-bmp-v2",
                    "sha1": "",
                    "size": len(carrier),
                    "payloadOffset": 86,
                    "payloadSize": len(payload),
                },
                "remote": {
                    "id": remote_id,
                    "accountID": ACCOUNT,
                    "dedupKey": f"legacy-dedup-{index}",
                    "sha1": "",
                    "size": len(carrier),
                },
                "uploadState": "confirmed",
                "albumState": "attached",
                "trashState": "",
            }
        )
    manifest = {
        "version": 1,
        "logicalSize": len(PAYLOAD),
        "policy": {"format": "bmp", "partSize": 150000000},
        "parts": parts,
        "albumStates": {"fixture-album": ["attached"] * len(parts)},
    }
    with sqlite3.connect(root / "store.db") as db:
        db.executescript(schema_path.read_text(encoding="utf-8"))
        db.execute(
            "INSERT INTO accounts(id,email,android_id,master_token) VALUES(?,?,?,?)",
            (ACCOUNT, "fixture@example.test", "01234567", "fixture-master-token"),
        )
        db.executemany(
            "INSERT INTO settings(key,value) VALUES(?,?)",
            [
                ("google.selected_account", ACCOUNT),
                ("admin.username", USERNAME),
                ("admin.password_hash", "$2b$04$P8DGBZQgd/zJBrtYJmHut.WZLlp9/XhIRe8fyOzs8Nji.0J05AmoC"),
            ],
        )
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
            (
                1,
                ACCOUNT,
                REMOTE_IDS[0],
                "legacy-dedup-0",
                "",
                len(carriers[0]),
                "guludrive-bmp-v2",
                86,
                len(PARTS[0]),
                0,
                "live",
                json.dumps(manifest, separators=(",", ":")),
            ),
        )
        db.execute(
            "INSERT INTO entries(id,parent,name,dir,object,size,mtime,content_type) VALUES(?,?,?,?,?,?,?,?)",
            (3, 2, "fixture.txt", 0, 1, len(PAYLOAD), now, "text/plain"),
        )
        benchmark_entries = int(os.environ.get("GULUDRIVE_PERF_ENTRIES", "0"))
        if benchmark_entries:
            db.execute(
                "INSERT INTO entries(id,parent,name,dir,mtime,content_type) VALUES(?,?,?,?,?,?)",
                (4, 2, "benchmark", 1, now, ""),
            )
            db.executemany(
                "INSERT INTO entries(id,parent,name,dir,size,mtime,content_type) VALUES(?,?,?,?,?,?,?)",
                (
                    (5 + index, 4, f"item-{index:05d}.bin", 0, 2 << 20, now, "application/octet-stream")
                    for index in range(benchmark_entries)
                ),
            )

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


def benchmark_dav_listing(base, headers):
    samples = int(os.environ.get("GULUDRIVE_PERF_SAMPLES", "0"))
    if samples <= 0:
        return
    expected_entries = int(os.environ.get("GULUDRIVE_PERF_ENTRIES", "10000")) + 1
    output_path = os.environ.get("GULUDRIVE_RUST_DAV_PERF_RAW")
    output = open(output_path, "w", newline="", encoding="utf-8") if output_path else None
    writer = csv.writer(output) if output else None
    if writer:
        writer.writerow(["implementation", "iteration", "elapsed_ns", "response_bytes", "entries", "status"])
def benchmark_dav_listing(base, headers):
    samples = int(os.environ.get("GULUDRIVE_PERF_SAMPLES", "0"))
    if samples <= 0:
        return
    expected_entries = int(os.environ.get("GULUDRIVE_PERF_ENTRIES", "10000")) + 1
    output_path = os.environ.get("GULUDRIVE_RUST_DAV_PERF_RAW")
    output = open(output_path, "w", newline="", encoding="utf-8") if output_path else None
    writer = csv.writer(output) if output else None
    if writer:
        writer.writerow(["implementation", "iteration", "elapsed_ns", "response_bytes", "entries", "status"])
    errors = []
    parsed = urllib.parse.urlsplit(base)
    connection = http.client.HTTPConnection(parsed.hostname, parsed.port, timeout=30)
    try:
        for iteration in range(samples):
            started = time.perf_counter_ns()
            connection.request(
                "PROPFIND",
                "/dav/bucket/benchmark/",
                headers={**headers, "Depth": "1"},
            )
            response = connection.getresponse()
            body = response.read()
            status = response.status
            elapsed = time.perf_counter_ns() - started
            document = ET.fromstring(body)
            entry_count = sum(element.tag.endswith("}response") for element in document.iter())
            if status != 207 or entry_count != expected_entries:
                errors.append((iteration, status, entry_count))
            if writer:
                writer.writerow(["rust", iteration, elapsed, len(body), entry_count, status])
    finally:
        connection.close()
        if output:
            output.close()
    if errors:
        raise AssertionError(f"Rust DAV benchmark had invalid responses: {errors[:3]}")
    print(f"Rust DAV PROPFIND {samples} samples, {expected_entries} entries: all responses valid")

def exercise_dav_mount(base, preserve_data, dav_headers):
    if os.environ.get("GULUDRIVE_DAVFS_MOUNT") != "1":
        return
    # conf= is a mount option; secrets/use_locks are davfs2 config directives.
    # Passing the latter to -o silently ignores them and prompts on an empty
    # stdin, where davfs2's user_input() aborts. Keep the client outside the
    # service's private data root so its unprivileged daemon can reach it.
    work = Path(tempfile.mkdtemp(prefix="guludrive-davfs-"))
    work.chmod(0o755)
    bucket = work / "mount"
    secrets = work / "secrets"
    config = work / "davfs2.conf"
    bucket.mkdir(mode=0o755)
    secrets.write_text(f"{base}/dav/ {USERNAME} {PASSWORD}\n", encoding="utf-8")
    secrets.chmod(0o600)
    config.write_text(
        f"secrets {secrets}\nask_auth 0\nuse_locks 0\ndelay_upload 0\n",
        encoding="utf-8",
    )
    mounted = False
    try:
        subprocess.run(
            ["sudo", "-n", "chown", "0:0", str(secrets)],
            check=True,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=10,
        )
        result = subprocess.run(
            [
                "sudo", "-n", "mount.davfs",
                "-o",
                f"conf={config},uid={os.getuid()},gid={os.getgid()},file_mode=0600,dir_mode=0700",
                f"{base}/dav/",
                str(bucket),
            ],
            stdin=subprocess.DEVNULL,
            capture_output=True,
            text=True,
            timeout=60,
        )
        if result.returncode != 0:
            raise RuntimeError(f"could not mount Rust DAV service with davfs2 (exit {result.returncode}): {result.stderr.strip() or result.stdout.strip()}")
        mounted = True
        if not os.path.ismount(bucket):
            raise AssertionError("davfs2 exited successfully without mounting a filesystem")
        remote = bucket / "bucket"
        source = remote / "mount-source.txt"
        target = remote / "mount-created.txt"
        source.write_text("mounted-write-readback", encoding="utf-8")
        source.rename(target)
        if target.read_text(encoding="utf-8") != "mounted-write-readback":
            raise AssertionError("DAV-mounted file readback mismatch")
        deadline = time.monotonic() + 30
        while True:
            try:
                with request(base + "/dav/bucket/mount-created.txt", headers=dav_headers) as response:
                    if response.read() != b"mounted-write-readback":
                        raise AssertionError("DAV-mounted upload was not readable through the service")
                break
            except urllib.error.HTTPError as error:
                if error.code != 404 or time.monotonic() >= deadline:
                    raise
                time.sleep(0.1)
        if not preserve_data:
            target.unlink()
        print("davfs2 filesystem mounted: write, rename and local/remote readback passed")
    finally:
        if mounted:
            result = subprocess.run(
                ["sudo", "-n", "umount", str(bucket)],
                stdin=subprocess.DEVNULL,
                capture_output=True,
                text=True,
                timeout=30,
            )
            if result.returncode != 0:
                raise RuntimeError(f"could not unmount Rust DAV test mount: {result.stderr.strip()}")
        shutil.rmtree(work)


binary = Path(os.environ["GULUDRIVE_SERVICE_BIN"]).resolve()
with socket.socket() as sock:
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]

fixture_server = ThreadingHTTPServer(("127.0.0.1", 0), GoogleFixture)
fixture_server.remote_carriers = {
    remote_id: b"\x00" * 86 + part for remote_id, part in zip(REMOTE_IDS, PARTS)
}
threading.Thread(target=fixture_server.serve_forever, daemon=True).start()
mock_origin = f"http://127.0.0.1:{fixture_server.server_address[1]}"

fixture_server.carrier_dir = os.environ.get("GULUDRIVE_ROLLBACK_CARRIER_DIR") or os.environ.get("GULUDRIVE_CARRIER_DIR", "")
if fixture_server.carrier_dir:
    carrier_dir = Path(fixture_server.carrier_dir)
    carrier_dir.mkdir(parents=True, exist_ok=True)
    for remote_id, carrier in fixture_server.remote_carriers.items():
        (carrier_dir / remote_id).write_bytes(carrier)

rollback_data_dir = os.environ.get("GULUDRIVE_ROLLBACK_DATA_DIR", "")
if rollback_data_dir:
    Path(rollback_data_dir).mkdir(parents=True, exist_ok=True)
data_context = contextlib.nullcontext(rollback_data_dir) if rollback_data_dir else tempfile.TemporaryDirectory()
with data_context as data_dir:
    root = Path(data_dir)
    make_fixture(root)
    env = os.environ.copy()
    env.update(
        GULUDRIVE_LISTEN=f"127.0.0.1:{port}",
        GULUDRIVE_DATA_DIR=data_dir,
        GULUDRIVE_READY_TOKEN=READY_TOKEN,
        GULUDRIVE_TEST_ORIGIN=mock_origin,
        GULUDRIVE_ROLLBACK_CARRIER_DIR=fixture_server.carrier_dir,
    )
    server = subprocess.Popen([str(binary)], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    base = f"http://127.0.0.1:{port}"
    try:
        wait_ready(base, server)

        with request(base + "/") as response:
            home = response.read().decode()
            assert "<title>GuluDrive</title>" in home
            assert "assets/" in home
            asset_paths = re.findall(r'(?:src|href)="([^"]*assets/[^"]+)"', home)
            assert asset_paths
            asset_url = urllib.parse.urljoin(base + "/", asset_paths[0])
            with request(asset_url) as asset_response:
                assert asset_response.status == 200 and asset_response.read()
            with request(base + "/account") as route_response:
                assert route_response.status == 200 and "<title>GuluDrive</title>" in route_response.read().decode()
        with request(base + "/api/setup") as response:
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
            assert any(entry["name"] == "fixture.txt" for entry in listing["entries"])
        with request(base + "/api/file?path=%2Fbucket%2Ffixture.txt", headers={"Cookie": cookie}) as response:
            assert response.read() == PAYLOAD
        with request(base + "/api/file?path=%2Fbucket%2Ffixture.txt", headers={"Cookie": cookie, "Range": "bytes=2-4"}) as response:
            assert response.status == 206 and response.read() == b"cde"
            assert response.headers["Content-Range"] == "bytes 2-4/6"

        try:
            request(base + "/api/file?path=%2Fbucket%2Ffixture.txt", headers={"Cookie": cookie, "Range": "bytes=99-"})
        except urllib.error.HTTPError as error:
            assert error.code == 416
            assert error.headers["Content-Range"] == "bytes */6"
        else:
            raise AssertionError("an unsatisfiable range must return 416")

        basic = base64.b64encode(f"{USERNAME}:{PASSWORD}".encode()).decode()
        dav_headers = {"Authorization": f"Basic {basic}", "Origin": base}
        with request(base + "/dav/", method="OPTIONS", headers=dav_headers) as response:
            assert response.status == 200 and "PROPFIND" in response.headers["Allow"]
        with request(base + "/dav/bucket/fixture.txt", headers=dav_headers) as response:
            assert response.status == 200 and response.read() == PAYLOAD
        with request(base + "/dav/bucket/fixture.txt", method="HEAD", headers=dav_headers) as response:
            assert response.status == 200 and response.headers["Content-Length"] == "6"
        with request(base + "/dav/bucket/fixture.txt", method="PROPFIND", headers={**dav_headers, "Depth": "0"}) as response:
            assert response.status == 207 and b"fixture.txt" in response.read()
        with request(base + "/dav/bucket/fixture.txt", headers={**dav_headers, "Range": "bytes=-2"}) as response:
            assert response.status == 206 and response.read() == b"ef"
        with request(base + "/dav/bucket", method="PROPFIND", headers={**dav_headers, "Depth": "1"}) as response:
            body = response.read()
            assert response.status == 207 and b"fixture.txt" in body
        with request(base + "/dav/", method="PROPFIND", headers={**dav_headers, "Depth": "infinity"}) as response:
            body = response.read()
            assert response.status == 207 and b"fixture.txt" in body

        try:
            request(base + "/dav/bucket/fixture.txt", headers={**dav_headers, "If": "([etag])"})
        except urllib.error.HTTPError as error:
            assert error.code == 501
            assert json.loads(error.read())["code"] == "dav_if_not_implemented"
        else:
            raise AssertionError("DAV If conditions must fail closed with 501")
        with request(base + "/dav/bucket/new-folder", method="MKCOL", headers=dav_headers) as response:
            assert response.status == 201
        with request(
            base + "/dav/bucket/fixture.txt",
            method="COPY",
            headers={**dav_headers, "Destination": base + "/dav/bucket/copied.txt", "Depth": "0"},
        ) as response:
            assert response.status == 201
        with request(
            base + "/dav/bucket/copied.txt",
            method="MOVE",
            headers={**dav_headers, "Destination": base + "/dav/bucket/moved.txt"},
        ) as response:
            assert response.status == 201
        with request(base + "/dav/bucket/moved.txt", headers=dav_headers) as response:
            assert response.read() == PAYLOAD

        upload = b"new-payload-readback"
        with request(
            base + "/dav/bucket/uploaded.txt",
            method="PUT",
            data=upload,
            headers={**dav_headers, "Content-Type": "text/plain"},
        ) as response:
            assert response.status == 201
        with request(base + "/api/file?path=%2Fbucket%2Fuploaded.txt", headers={"Cookie": cookie}) as response:
            assert response.read() == upload
        if not rollback_data_dir:
            with request(base + "/dav/bucket/uploaded.txt", method="DELETE", headers=dav_headers) as response:
                assert response.status == 204
            try:
                request(base + "/api/file?path=%2Fbucket%2Fuploaded.txt", headers={"Cookie": cookie})
            except urllib.error.HTTPError as error:
                assert error.code == 404
            else:
                raise AssertionError("deleted upload must not remain readable")
        benchmark_dav_listing(base, dav_headers)
        exercise_dav_mount(base, bool(rollback_data_dir), dav_headers)
    finally:
        server.terminate()
        server.wait(timeout=10)

fixture_server.shutdown()
fixture_server.server_close()
