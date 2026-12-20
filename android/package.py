#!/usr/bin/env python3
"""Assemble the GulUDrive Android arm64 ZIP release asset.

Only packages existing artifacts: the caller (GitHub Actions) builds
dist/guludrive-no-ui-linux-arm64 and the dnsfix helper first.
"""

import argparse
import stat
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent
PAYLOAD = ROOT / "payload"
DNSFIX_SRC = ROOT / "dnsfix"
TOP = "guludrive-android"

EXECUTABLES = {
    "guludrive": None,
    "dnsfix": None,
    "start.sh": PAYLOAD / "start.sh",
    "stop.sh": PAYLOAD / "stop.sh",
    "status.sh": PAYLOAD / "status.sh",
}
PLAIN = {
    "config.env.example": PAYLOAD / "config.env.example",
    "README.txt": PAYLOAD / "README.txt",
    "dnsfix-src/main.go": DNSFIX_SRC / "main.go",
    "dnsfix-src/go.mod": DNSFIX_SRC / "go.mod",
}


def writable(zf, name, data, mode):
    info = zipfile.ZipInfo(f"{TOP}/{name}", date_time=(2020, 1, 1, 0, 0, 0))
    info.create_system = 3
    info.external_attr = (stat.S_IFREG | mode) << 16
    info.compress_type = zipfile.ZIP_DEFLATED
    zf.writestr(info, data)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--guludrive", required=True, help="path to guludrive-no-ui-linux-arm64")
    ap.add_argument("--dnsfix", required=True, help="path to dnsfix-linux-arm64")
    ap.add_argument("--version", default="dev")
    ap.add_argument("--out", required=True)
    args = ap.parse_args()

    binaries = {"guludrive": Path(args.guludrive), "dnsfix": Path(args.dnsfix)}
    for name, path in binaries.items():
        if not path.is_file():
            raise SystemExit(f"missing {name} binary: {path}")

    out = Path(args.out)
    out.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(out, "w") as zf:
        for name in EXECUTABLES:
            path = binaries[name] if name in binaries else EXECUTABLES[name]
            writable(zf, name, path.read_bytes(), 0o755)
        for name, path in PLAIN.items():
            data = path.read_bytes()
            if name == "README.txt":
                data = data.replace(b"@VERSION@", args.version.encode())
            writable(zf, name, data, 0o644)
    print(out)


if __name__ == "__main__":
    main()
