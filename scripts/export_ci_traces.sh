#!/bin/sh
set -u

OUT_DIR="${1:-reports/traces}"
TEMPO_URL="${TEMPO_URL:-http://tempo:3200}"
NETWORK="${TEST_NETWORK:-goflow_test_network}"
IMAGE="${TRACE_EXPORTER_IMAGE:-goflow-test-runner:ci}"
NAME="trace-exporter-$$-$(date +%s)"

rm -rf "$OUT_DIR"
mkdir -p "$OUT_DIR"

PY_SCRIPT='
import json, os, sys, time, urllib.request

tempo = os.environ["TEMPO_URL"].rstrip("/")
out_dir = "/tmp/traces"
os.makedirs(out_dir, exist_ok=True)

traces = []
last_err = ""
for _ in range(15):
    try:
        with urllib.request.urlopen(f"{tempo}/api/search?limit=100", timeout=5) as r:
            traces = json.load(r).get("traces", [])
            if traces:
                break
    except Exception as e:
        last_err = str(e)
    time.sleep(1)

with open(os.path.join(out_dir, "index.json"), "w", encoding="utf-8") as f:
    json.dump({"traces": traces}, f, indent=2)

exported = 0
for item in traces:
    tid = item.get("traceID", "")
    if not tid:
        continue
    try:
        with urllib.request.urlopen(f"{tempo}/api/traces/{tid}", timeout=5) as r:
            trace_data = json.load(r)
        with open(os.path.join(out_dir, f"{tid}.json"), "w", encoding="utf-8") as tf:
            json.dump(trace_data, tf, indent=2)
        exported += 1
    except Exception as e:
        sys.stderr.write(f"Failed to fetch trace {tid}: {e}\n")

print(f"Exported {exported} traces from {tempo}" + (f" (last_err={last_err})" if exported == 0 and last_err else ""))
if exported == 0:
    sys.exit(1)
'

# Export via temporary container + docker cp so it works without host bind mounts in GitLab CI.
docker run --name "$NAME" --network "$NETWORK" \
  -e TEMPO_URL="$TEMPO_URL" \
  "$IMAGE" python3 -c "$PY_SCRIPT"
STATUS=$?

docker cp "$NAME:/tmp/traces/." "$OUT_DIR/" || STATUS=1
docker rm -f "$NAME" >/dev/null 2>&1 || true
exit $STATUS
