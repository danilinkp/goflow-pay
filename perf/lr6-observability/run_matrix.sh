#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
LR4_DIR="${REPO_ROOT}/perf/lr4-load"
MODE="${1:-smoke}"
if [[ "${MODE}" == "soak" ]]; then
    export SOAK_VUS="${SOAK_VUS:-220}"
    export SOAK_DURATION="${SOAK_DURATION:-40s}"
    export ACTIONS_PER_SESSION="${ACTIONS_PER_SESSION:-15}"
    export THINK_MIN="${THINK_MIN:-0.2}"
    export THINK_MAX="${THINK_MAX:-0.5}"
    export SESSION_PAUSE_MIN="${SESSION_PAUSE_MIN:-0.5}"
    export SESSION_PAUSE_MAX="${SESSION_PAUSE_MAX:-1}"
    export LR4_APP_MEM_LIMIT="${LR4_APP_MEM_LIMIT:-256m}"
    export LR4_GATEWAY_GRPC_TIMEOUT="${LR4_GATEWAY_GRPC_TIMEOUT:-15s}"
    export LR4_GATEWAY_HTTP_TIMEOUT="${LR4_GATEWAY_HTTP_TIMEOUT:-20s}"
fi

# shellcheck source=/dev/null
source "${SCRIPT_DIR}/profiles.env"

BATCH_ID="${BATCH_ID:-$(date +%Y%m%d-%H%M%S)-${MODE}}"
BATCH_DIR="${REPO_ROOT}/perf/results/lr6/${BATCH_ID}"
mkdir -p "${BATCH_DIR}"

docker network inspect goflow-load >/dev/null 2>&1 || docker network create goflow-load
docker compose -p goflow-mon -f "${REPO_ROOT}/perf/monitoring/compose.yml" up -d --wait

echo "--> Сборка единого набора SUT-образов для серии ЛР6"
docker compose -p goflow-load -f "${LR4_DIR}/compose.sut.yml" build

if [[ "${MODE}" == "smoke" ]]; then
    SCENARIOS=("smoke:0.1")
elif [[ "${MODE}" == "soak" ]]; then
    SCENARIOS=("soak:0")
else
    SCENARIOS=("ramp:0" "stress:0" "soak:0")
fi

VARIANTS=(
    "tracing_off||warn"
    "logging_default||warn"
    "logging_extended||debug"
    "tracing_on|http://tempo:4318|warn"
    "tracing_and_logging|http://tempo:4318|debug"
)

TRACES_CHECKED=0
for spec in "${SCENARIOS[@]}"; do
    SCENARIO="${spec%%:*}"
    ERR_RATE="${spec##*:}"
    for vspec in "${VARIANTS[@]}"; do
        IFS='|' read -r VARIANT OTEL_EP LOG_LVL <<< "${vspec}"
        echo ""
        echo "======================================================================"
        echo " ЛР6 прогон: scenario=${SCENARIO} err=${ERR_RATE} variant=${VARIANT}"
        echo "======================================================================"

        export OUT_BASE_DIR="${BATCH_DIR}/${VARIANT}"
        export LR6_BATCH_ID="${BATCH_ID}"
        export LR6_VARIANT="${VARIANT}"
        export LR6_OTEL_ENDPOINT="${OTEL_EP}"
        export LR6_LOG_LEVEL="${LOG_LVL}"
        export SKIP_BUILD=1

        set +e
        "${LR4_DIR}/run.sh" "${SCENARIO}" "${ERR_RATE}"
        RC=$?
        set -e
        if [[ "${RC}" -ne 0 ]]; then
            echo "WARN: run.sh exited with ${RC} (scenario=${SCENARIO}, variant=${VARIANT})"
        fi

        if [[ "${VARIANT}" == "tracing_on" && "${TRACES_CHECKED}" -eq 0 ]]; then
            TRACES_CHECKED=1
            python3 - <<'PY' || true
import json, urllib.request
try:
    with urllib.request.urlopen("http://127.0.0.1:3200/api/search?limit=20", timeout=5) as r:
        cnt = len(json.load(r).get("traces", []))
    print(f"--> Tempo check: found {cnt} traces")
except Exception as e:
    print(f"--> Tempo check failed: {e}")
PY
        fi
    done
done

python3 - <<PY
import json, os, time
batch_dir = "${BATCH_DIR}"
runs = []
for root, _, files in os.walk(batch_dir):
    if "run.json" in files:
        with open(os.path.join(root, "run.json"), "r", encoding="utf-8") as f:
            d = json.load(f)
        runs.append({
            "testid": os.path.basename(root),
            "variant": d.get("variant", ""),
            "scenario": d.get("scenario", ""),
            "error_rate": d.get("error_rate", 0),
            "path": os.path.relpath(root, batch_dir),
        })
runs.sort(key=lambda x: (x["scenario"], x["error_rate"], x["variant"]))
with open(os.path.join(batch_dir, "batch.json"), "w", encoding="utf-8") as f:
    json.dump({"batch_id": "${BATCH_ID}", "mode": "${MODE}", "created_at": int(time.time()), "runs": runs}, f, indent=2)
PY

python3 "${SCRIPT_DIR}/load_timeseries.py" "${BATCH_DIR}"
ln -sfn "${BATCH_ID}" "${REPO_ROOT}/perf/results/lr6/latest"
python3 - "${BATCH_DIR}" "${BATCH_ID}" "${MODE}" <<'PY'
import json, os, sys
batch_dir, batch_id, mode = sys.argv[1], sys.argv[2], sys.argv[3]
starts, durs = [], []
for root, _, files in os.walk(batch_dir):
    if "run.json" in files:
        rj = json.load(open(os.path.join(root, "run.json")))
        starts.append(int(rj["start"]))
        durs.append(int(rj["end"]) - int(rj["start"]))
if starts:
    t0 = min(starts)
    t1 = t0 + max(durs) + 10
    uid = "lr6-soak" if mode == "soak" else "lr6-compare"
    print(f"--> Отчёт ЛР6 в Grafana: http://localhost:3000/d/{uid}?var-batch={batch_id}&from={(t0-5)*1000}&to={t1*1000}")
PY
