#!/usr/bin/env python3
import glob
import json
import os
import sys
import urllib.request


def main():
    traces_dir = sys.argv[1] if len(sys.argv) > 1 else "reports/traces"
    otlp_url = os.environ.get("TEMPO_OTLP_URL", "http://127.0.0.1:4318/v1/traces")

    files = sorted(
        p for p in glob.glob(os.path.join(traces_dir, "*.json"))
        if os.path.basename(p) != "index.json"
    )
    if not files:
        sys.stderr.write(f"No trace JSON files found in {traces_dir}\n")
        sys.exit(1)

    imported = 0
    for path in files:
        with open(path, "r", encoding="utf-8") as f:
            data = json.load(f)
        if "batches" in data and "resourceSpans" not in data:
            payload = {"resourceSpans": data["batches"]}
        else:
            payload = data
        req = urllib.request.Request(
            otlp_url,
            data=json.dumps(payload).encode("utf-8"),
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        with urllib.request.urlopen(req, timeout=10) as resp:
            if resp.status >= 300:
                raise RuntimeError(f"{path}: HTTP {resp.status}")
        imported += 1

    print(f"Imported {imported} traces into {otlp_url}")
    print("Grafana Explore (Tempo): http://localhost:3000/explore")


if __name__ == "__main__":
    main()
