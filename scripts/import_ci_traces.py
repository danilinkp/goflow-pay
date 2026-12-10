#!/usr/bin/env python3
import base64
import glob
import json
import os
import sys
import urllib.request


def to_hex_id(val: str) -> str:
    if not val:
        return val
    if len(val) in (16, 32) and all(c in "0123456789abcdefABCDEF" for c in val):
        return val.lower()
    return base64.b64decode(val).hex()


def normalize_otlp(data: dict) -> dict:
    batches = data.get("batches") if "batches" in data else data.get("resourceSpans", [])
    for batch in batches:
        for ss in batch.get("scopeSpans", []):
            for span in ss.get("spans", []):
                for field in ("traceId", "spanId", "parentSpanId"):
                    if span.get(field):
                        span[field] = to_hex_id(span[field])
    return {"resourceSpans": batches}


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

    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    imported = 0
    for path in files:
        with open(path, "r", encoding="utf-8") as f:
            payload = normalize_otlp(json.load(f))
        req = urllib.request.Request(
            otlp_url,
            data=json.dumps(payload).encode("utf-8"),
            headers={"Content-Type": "application/json"},
            method="POST",
        )
        with opener.open(req, timeout=10) as resp:
            if resp.status >= 300:
                raise RuntimeError(f"{path}: HTTP {resp.status}")
        imported += 1

    print(f"Imported {imported} traces into {otlp_url}")
    print("Grafana Explore (Tempo): http://localhost:3000/explore")


if __name__ == "__main__":
    main()
