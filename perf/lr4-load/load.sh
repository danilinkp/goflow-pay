#!/usr/bin/env bash
set -euo pipefail

RUN_DIR="${1:-}"
if [[ -z "${RUN_DIR}" || ! -d "${RUN_DIR}" ]]; then
    echo "Usage: $0 <run_dir>" >&2
    exit 1
fi

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
MON_COMPOSE="${REPO_ROOT}/perf/monitoring/compose.yml"
TESTID="$(basename "${RUN_DIR}")"
RUN_JSON="${RUN_DIR}/run.json"
CSV_GZ="${RUN_DIR}/k6.csv.gz"

if [[ ! -f "${RUN_JSON}" || ! -f "${CSV_GZ}" ]]; then
    echo "Required files (run.json, k6.csv.gz) not found in ${RUN_DIR}" >&2
    exit 1
fi

docker compose -p goflow-mon -f "${MON_COMPOSE}" exec -T results-db pg_isready -U results -d results >/dev/null 2>&1 || {
    echo "results-db is not ready" >&2
    exit 1
}

echo "--> Загрузка результатов ЛР4 (${TESTID}) в results-db"

read -r SCENARIO ERROR_RATE START_TS END_TS BASE_DUR SPIKE_RAMP_DUR HOLD_DUR REC_DUR RAMP_STAGE_DUR RAMP_START_VUS RAMP_STEP_VUS RAMP_STEPS < <(python3 -c "
import json, re, sys

def parse_dur(s):
    if not s:
        return 0.0
    s = str(s).strip()
    m = re.match(r'^(\d+(?:\.\d+)?)([smhd])$', s)
    if not m:
        return float(s)
    v, u = float(m.group(1)), m.group(2)
    return v * {'s': 1, 'm': 60, 'h': 3600, 'd': 86400}[u]

with open('${RUN_JSON}') as f:
    d = json.load(f)
p = d.get('profile', {})
print(d.get('scenario', 'smoke'),
      d.get('error_rate', 0),
      int(d.get('start', 0)),
      int(d.get('end', 0)),
      parse_dur(p.get('STRESS_BASELINE', '5m')),
      parse_dur(p.get('STRESS_SPIKE_RAMP', '30s')),
      parse_dur(p.get('STRESS_HOLD', '3m')),
      parse_dur(p.get('STRESS_RECOVERY', '10m')),
      parse_dur(p.get('RAMP_TRANSITION_DURATION', '10s')) + parse_dur(p.get('RAMP_STEP_DURATION', '60s')),
      int(p.get('RAMP_START_VUS', 10)),
      int(p.get('RAMP_STEP_VUS', 20)),
      int(p.get('RAMP_STEPS', 15)))
")

META_ESCAPED="$(sed "s/'/''/g" "${RUN_JSON}")"

{
    echo "BEGIN;"
    echo "DELETE FROM lr4_runs WHERE testid = '${TESTID}';"
    echo "INSERT INTO lr4_runs (testid, scenario, error_rate, started_at, finished_at, meta) VALUES ('${TESTID}', '${SCENARIO}', ${ERROR_RATE}, to_timestamp(${START_TS}), to_timestamp(${END_TS}), '${META_ESCAPED}'::jsonb);"
    echo "CREATE TEMP TABLE staging_k6 (metric_name text, timestamp double precision, metric_value double precision, \"check\" text, error text, error_code text, expected_response text, \"group\" text, method text, name text, proto text, scenario text, service text, status text, subproto text, tls_version text, url text, extra_tags text, metadata text) ON COMMIT DROP;"
    echo "\copy staging_k6 FROM stdin WITH (FORMAT csv, HEADER true);"
    gunzip -c "${CSV_GZ}"
    echo "\."
    cat <<EOF
WITH load_bounds AS (
    SELECT COALESCE(min(timestamp / 1000.0), ${START_TS}::double precision) AS load_start
    FROM staging_k6
    WHERE ("group" IS NULL OR "group" != '::setup')
      AND (extra_tags IS NULL OR extra_tags NOT LIKE '%phase=setup%')
      AND metric_name = 'http_req_duration'
)
INSERT INTO lr4_samples (testid, ts, metric, value, name, kind, phase, status, expected, variant)
SELECT
    '${TESTID}',
    to_timestamp(s.timestamp / 1000.0),
    s.metric_name,
    s.metric_value,
    NULLIF(s.name, ''),
    (regexp_match(s.extra_tags, '(?:^|&)kind=([^&]*)'))[1],
    CASE
        WHEN (regexp_match(s.extra_tags, '(?:^|&)phase=([^&]*)'))[1] IS NOT NULL
            THEN (regexp_match(s.extra_tags, '(?:^|&)phase=([^&]*)'))[1]
        WHEN '${SCENARIO}' = 'stress' THEN
            CASE
                WHEN (s.timestamp / 1000.0) - b.load_start < 10.0 THEN 'ramp_up'
                WHEN (s.timestamp / 1000.0) - b.load_start < 10.0 + ${BASE_DUR} THEN 'baseline'
                WHEN (s.timestamp / 1000.0) - b.load_start < 10.0 + ${BASE_DUR} + ${SPIKE_RAMP_DUR} THEN 'spike'
                WHEN (s.timestamp / 1000.0) - b.load_start < 10.0 + ${BASE_DUR} + ${SPIKE_RAMP_DUR} + ${HOLD_DUR} THEN 'hold'
                WHEN (s.timestamp / 1000.0) - b.load_start < 10.0 + ${BASE_DUR} + ${SPIKE_RAMP_DUR} + ${HOLD_DUR} + 10.0 THEN 'ramp_down'
                ELSE 'recovery'
            END
        WHEN '${SCENARIO}' = 'ramp' THEN
            CASE
                WHEN (s.timestamp / 1000.0) - b.load_start >= ${RAMP_STEPS} * ${RAMP_STAGE_DUR} THEN 'ramp_down'
                ELSE ((${RAMP_START_VUS} + floor(greatest(0.0, (s.timestamp / 1000.0) - b.load_start) / ${RAMP_STAGE_DUR}) * ${RAMP_STEP_VUS})::text || ' VU')
            END
        ELSE '${SCENARIO}'
    END,
    NULLIF(s.status, '')::int,
    CASE WHEN lower(s.expected_response) = 'true' THEN true WHEN lower(s.expected_response) = 'false' THEN false ELSE NULL END,
    (regexp_match(s.extra_tags, '(?:^|&)variant=([^&]*)'))[1]
FROM staging_k6 s
CROSS JOIN load_bounds b
WHERE s.metric_name IN ('http_req_duration', 'vus')
  AND (s."group" IS NULL OR s."group" != '::setup')
  AND (s.extra_tags IS NULL OR s.extra_tags NOT LIKE '%phase=setup%');

COMMIT;
EOF
} | docker compose -p goflow-mon -f "${MON_COMPOSE}" exec -T results-db psql -U results -d results -v ON_ERROR_STOP=1 >/dev/null

python3 - "${RUN_DIR}" "${TESTID}" <<'PY' | docker compose -p goflow-mon -f "${MON_COMPOSE}" exec -T results-db psql -U results -d results -v ON_ERROR_STOP=1 >/dev/null
import json, os, sys

run_dir, testid = sys.argv[1], sys.argv[2]
tid = testid.replace("'", "''")

print("""
CREATE TABLE IF NOT EXISTS lr6_resources (
  testid text references lr4_runs on delete cascade,
  group_name text,
  service text,
  cpu_min double precision,
  cpu_mean double precision,
  cpu_median double precision,
  cpu_p95 double precision,
  cpu_max double precision,
  cpu_seconds double precision,
  ram_min_mb double precision,
  ram_mean_mb double precision,
  ram_median_mb double precision,
  ram_p95_mb double precision,
  ram_max_mb double precision,
  disk_read_kbps double precision,
  disk_write_kbps double precision,
  net_rx_kbps double precision,
  net_tx_kbps double precision,
  primary key (testid, group_name, service)
);
BEGIN;
DELETE FROM lr6_resources WHERE testid = '%s';
""" % tid)

def emit(group_name, path, skip_services=set(), only_services=None):
    if not os.path.exists(path):
        return
    with open(path, "r", encoding="utf-8") as f:
        data = json.load(f)
    for svc, m in data.items():
        if svc in skip_services:
            continue
        if only_services is not None and svc not in only_services:
            continue
        c = m.get("cpu_cores", {})
        r = m.get("ram_bytes", {})
        dr = m.get("disk_read_Bps", {})
        dw = m.get("disk_write_Bps", {})
        nr = m.get("net_rx_Bps", {})
        nt = m.get("net_tx_Bps", {})
        s_esc = svc.replace("'", "''")
        print(
            f"INSERT INTO lr6_resources VALUES ('{tid}', '{group_name}', '{s_esc}', "
            f"{c.get('min',0)}, {c.get('mean',0)}, {c.get('median',0)}, {c.get('p95',0)}, {c.get('max',0)}, {m.get('cpu_seconds_total',0)}, "
            f"{r.get('min',0)/1048576.0}, {r.get('mean',0)/1048576.0}, {r.get('median',0)/1048576.0}, {r.get('p95',0)/1048576.0}, {r.get('max',0)/1048576.0}, "
            f"{dr.get('mean',0)/1024.0}, {dw.get('mean',0)/1024.0}, {nr.get('mean',0)/1024.0}, {nt.get('mean',0)/1024.0}) "
            f"ON CONFLICT (testid, group_name, service) DO NOTHING;"
        )

sut_path = os.path.join(run_dir, "resources.json")
mon_path = os.path.join(run_dir, "monitoring_resources.json")
emit("sut", sut_path, skip_services={"postgres-exporter"})
emit("monitoring", mon_path)
emit("monitoring", sut_path, only_services={"postgres-exporter"})
print("COMMIT;")
PY

FROM_MS=$(((START_TS - 15) * 1000))
TO_MS=$(((END_TS + 30) * 1000))
echo "--> Ссылка на дашборд ЛР4:"
echo "http://localhost:3000/d/lr4-load?var-testid=${TESTID}&from=${FROM_MS}&to=${TO_MS}"
