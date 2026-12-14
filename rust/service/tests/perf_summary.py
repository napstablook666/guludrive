import csv
import json
import math
import os
import platform
import subprocess
import sys
from pathlib import Path


def read_samples(path, implementation):
    with Path(path).open(newline="", encoding="utf-8") as source:
        rows = list(csv.DictReader(source))
    if not rows:
        raise SystemExit(f"no {implementation} DAV samples in {path}")
    if any(row["implementation"] != implementation for row in rows):
        raise SystemExit(f"unexpected implementation label in {path}")

    latencies = sorted(int(row["elapsed_ns"]) for row in rows)
    errors = sum(
        int(row["status"]) != 207 or int(row["entries"]) != 10001 for row in rows
    )
    return {
        "samples": len(rows),
        "p50_ms": latencies[math.ceil(0.50 * len(latencies)) - 1] / 1_000_000,
        "p95_ms": latencies[math.ceil(0.95 * len(latencies)) - 1] / 1_000_000,
        "throughput_requests_per_second": len(rows) / (sum(latencies) / 1_000_000_000),
        "error_rate": errors / len(rows),
        "response_entries": 10001,
        "response_bytes_median": sorted(int(row["response_bytes"]) for row in rows)[len(rows) // 2],
    }


def cpu_model():
    cpuinfo = Path("/proc/cpuinfo")
    if cpuinfo.exists():
        for line in cpuinfo.read_text(encoding="utf-8", errors="replace").splitlines():
            if line.lower().startswith(("model name", "hardware")):
                return line.split(":", 1)[-1].strip()
    return platform.processor()


def version(command):
    result = subprocess.run(command, check=True, capture_output=True, text=True)
    return result.stdout.strip()


def main():
    if len(sys.argv) != 4:
        raise SystemExit("usage: perf_summary.py GO.csv RUST.csv summary.json")

    go = read_samples(sys.argv[1], "go")
    rust = read_samples(sys.argv[2], "rust")
    report = {
        "workload": "DAV PROPFIND Depth 1, 10,000 files, 100 sequential requests per implementation",
        "percentiles": "nearest-rank",
        "method_note": "Same hosted runner and HTTP workload; Go uses the in-memory baseline filesystem, Rust uses the SQLite v3 fixture. Treat ratios as directional, not an isolated storage-engine benchmark.",
        "environment": {
            "platform": platform.platform(),
            "machine": platform.machine(),
            "cpu_model": cpu_model(),
            "runner_os": os.environ.get("RUNNER_OS", "unknown"),
            "runner_arch": os.environ.get("RUNNER_ARCH", "unknown"),
            "python": sys.version.split()[0],
            "go": version(["go", "version"]),
            "rustc": version(["rustc", "--version"]),
        },
        "go": go,
        "rust": rust,
        "rust_to_go_p95_ratio": rust["p95_ms"] / go["p95_ms"] if go["p95_ms"] else None,
        "rust_to_go_throughput_ratio": (
            rust["throughput_requests_per_second"] / go["throughput_requests_per_second"]
            if go["throughput_requests_per_second"]
            else None
        ),
    }
    Path(sys.argv[3]).write_text(json.dumps(report, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
