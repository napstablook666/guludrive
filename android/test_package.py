#!/usr/bin/env python3
"""Checks that the Android ZIP keeps its expected layout, modes and version."""

import stat
import subprocess
import sys
import tempfile
import unittest
import zipfile
from pathlib import Path

ANDROID = Path(__file__).resolve().parent
PACKAGER = ANDROID / "package.py"
TOP = "guludrive-android"

EXPECTED_MODES = {
    "guludrive": 0o755,
    "dnsfix": 0o755,
    "start.sh": 0o755,
    "stop.sh": 0o755,
    "status.sh": 0o755,
    "config.env.example": 0o644,
    "README.txt": 0o644,
    "dnsfix-src/main.go": 0o644,
    "dnsfix-src/go.mod": 0o644,
}


class PackageTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = Path(self.tmp.name)
        (root / "guludrive").write_bytes(b"guludrive-binary")
        (root / "dnsfix").write_bytes(b"dnsfix-binary")
        self.out = root / "out.zip"
        subprocess.run(
            [
                sys.executable,
                str(PACKAGER),
                "--guludrive", str(root / "guludrive"),
                "--dnsfix", str(root / "dnsfix"),
                "--version", "v9.9.9",
                "--out", str(self.out),
            ],
            check=True,
            capture_output=True,
            text=True,
        )

    def tearDown(self):
        self.tmp.cleanup()

    def test_layout_and_modes(self):
        with zipfile.ZipFile(self.out) as zf:
            modes = {
                info.filename: stat.S_IMODE(info.external_attr >> 16)
                for info in zf.infolist()
            }
        self.assertEqual(
            modes,
            {f"{TOP}/{name}": mode for name, mode in EXPECTED_MODES.items()},
        )

    def test_payload_content(self):
        with zipfile.ZipFile(self.out) as zf:
            self.assertEqual(zf.read(f"{TOP}/guludrive"), b"guludrive-binary")
            self.assertEqual(zf.read(f"{TOP}/dnsfix"), b"dnsfix-binary")
            readme = zf.read(f"{TOP}/README.txt")
            self.assertIn(b"v9.9.9", readme)
            self.assertNotIn(b"@VERSION@", readme)
            self.assertEqual(
                zf.read(f"{TOP}/dnsfix-src/main.go"),
                (ANDROID / "dnsfix" / "main.go").read_bytes(),
            )


if __name__ == "__main__":
    unittest.main()
