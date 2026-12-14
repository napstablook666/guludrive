
import os
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

binary = Path(os.environ["GULUDRIVE_SERVICE_BIN"]).resolve()
with socket.socket() as sock:
    sock.bind(("127.0.0.1", 0))
    port = sock.getsockname()[1]

with tempfile.TemporaryDirectory() as data_dir:
    (Path(data_dir) / "dir").mkdir()
    (Path(data_dir) / "dir" / "nested.txt").write_text("nested", encoding="utf-8")
    env = os.environ.copy()
    env.update(GULUDRIVE_LISTEN=f"127.0.0.1:{port}", GULUDRIVE_DATA_DIR=data_dir)
    server = subprocess.Popen([str(binary)], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    base = f"http://127.0.0.1:{port}"
    try:
        for _ in range(100):
            try:
                urllib.request.urlopen(base + "/api/status", timeout=1).read()
                break
            except OSError:
                if server.poll() is not None:
                    raise RuntimeError("Rust service exited before becoming ready")
                time.sleep(0.1)
        else:
            raise RuntimeError("Rust service did not become ready")

        request = urllib.request.Request(base + "/dav/fixture.txt", data=b"abcdef", method="PUT")
        urllib.request.urlopen(request).read()
        request = urllib.request.Request(base + "/dav/fixture.txt", headers={"Range": "bytes=1-3"})
        with urllib.request.urlopen(request) as response:
            assert response.status == 206 and response.read() == b"bcd"
            assert response.headers["Content-Range"] == "bytes 1-3/6"
        request = urllib.request.Request(base + "/dav/fixture.txt", headers={"Range": "bytes=-2"})
        with urllib.request.urlopen(request) as response:
            assert response.status == 206 and response.read() == b"ef"
        request = urllib.request.Request(base + "/dav/fixture.txt", method="HEAD")
        with urllib.request.urlopen(request) as response:
            assert response.status == 200 and response.headers["Content-Length"] == "6"
        request = urllib.request.Request(base + "/dav/fixture.txt", method="PROPFIND", headers={"Depth": "1"})
        with urllib.request.urlopen(request) as response:
            assert response.status == 207 and b"fixture.txt" in response.read()
        request = urllib.request.Request(base + "/dav/dir", method="PROPFIND", headers={"Depth": "1"})
        with urllib.request.urlopen(request) as response:
            listing = response.read()
            assert response.status == 207 and b"nested.txt" in listing

        try:
            urllib.request.urlopen(urllib.request.Request(base + "/dav/fixture.txt", headers={"Range": "bytes=99-"}))
            raise AssertionError("out-of-bounds range unexpectedly succeeded")
        except urllib.error.HTTPError as error:
            assert error.code == 416
        request = urllib.request.Request(base + "/api/file?path=fixture.txt")
        with urllib.request.urlopen(request) as response:
            assert response.status == 200 and response.read() == b"abcdef"
    finally:
        server.terminate()
        server.wait(timeout=10)
