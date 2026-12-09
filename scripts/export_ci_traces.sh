#!/bin/sh
set -u

OUT_DIR="${1:-reports/traces}"
TEMPO_URL="${TEMPO_URL:-http://tempo:3200}"
NETWORK="${TEST_NETWORK:-goflow_test_network}"
IMAGE="${TRACE_EXPORTER_IMAGE:-goflow-test-runner:ci}"
NAME="trace-exporter-$$-$(date +%s)"

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

# Export via temporary container + docker cp so it works without host bind mounts in GitLab CI.
docker run --name "$NAME" --network "$NETWORK" \
  -e TEMPO_URL="$TEMPO_URL" \
  "$IMAGE" python3 - <<'PY'
import json
import os
import time
import urllib.error
import urllib.request

tempo = os.environ["TEMPO_URL"].rstrip("/")
out_dir = "/tmp/traces"
os.makedirs(out_dir, exist_ok=True)

time.sleep(3)

traces = []
for _ in range(10):
    try:
        with urllib.request.urlopen(f"{tempo}/api/search?limit=100", timeout=5) as r:
            data = json.load(r)
            traces = data.get("traces", [])
            if traces:
                break
    except Exception:
        pass
    time.sleep(1)

with open(os.path.join(out_dir, "index.json"), "w", encoding="utf-8") as f:
    json.dump({"traces": traces}, f, indent=2)

rows = []
for item in traces:
    tid = item.get("traceID", "")
    if not tid:
        continue
    services = set()
    span_count = 0
    try:
        with urllib.request.urlopen(f"{tempo}/api/traces/{tid}", timeout=5) as r:
            trace_data = json.load(r)
        with open(os.path.join(out_dir, f"{tid}.json"), "w", encoding="utf-8") as tf:
            json.dump(trace_data, tf, indent=2)
        for batch in trace_data.get("batches", []):
            svc = ""
            for attr in batch.get("resource", {}).get("attributes", []):
                if attr.get("key") == "service.name":
                    svc = attr.get("value", {}).get("stringValue", "")
            if svc:
                services.add(svc)
            for ss in batch.get("scopeSpans", []):
                span_count += len(ss.get("spans", []))
    except Exception:
        pass
    rows.append((
        tid,
        item.get("rootServiceName", ""),
        item.get("rootTraceName", ""),
        item.get("durationMs", 0),
        span_count,
        ", ".join(sorted(services)),
    ))

with open(os.path.join(out_dir, "traces-summary.md"), "w", encoding="utf-8") as sf:
    sf.write(f"# CI Trace Export ({len(rows)} traces)\n\n")
    sf.write("| Trace ID | Root Service | Root Span | Duration (ms) | Spans | Services |\n")
    sf.write("|---|---|---|---|---|---|\n")
    for tid, rsvc, rname, dur, cnt, svcs in rows:
        sf.write(f"| `{tid}` | {rsvc} | {rname} | {dur} | {cnt} | {svcs} |\n")

print(f"Exported {len(rows)} traces from {tempo}")
PY
STATUS=$?

docker cp "$NAME:/tmp/traces/." "$OUT_DIR/" >/dev/null 2>&1 || true
docker rm -f "$NAME" >/dev/null 2>&1 || true
exit $STATUS
