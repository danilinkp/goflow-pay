#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

SCENARIO="${1:-smoke}"
ERROR_RATE="${2:-0}"

# shellcheck source=/dev/null
source "${SCRIPT_DIR}/profiles.env"

echo "--> Подготовка сертификатов и мониторинга"
if [[ ! -f "${REPO_ROOT}/certs/private.pem" || ! -f "${REPO_ROOT}/certs/public.pem" ]]; then
    mkdir -p "${REPO_ROOT}/certs"
    openssl genpkey -algorithm RSA -out "${REPO_ROOT}/certs/private.pem" -pkeyopt rsa_keygen_bits:2048
    openssl rsa -pubout -in "${REPO_ROOT}/certs/private.pem" -out "${REPO_ROOT}/certs/public.pem"
fi

docker network inspect goflow-load >/dev/null 2>&1 || docker network create goflow-load
docker compose -p goflow-mon -f "${REPO_ROOT}/perf/monitoring/compose.yml" up -d --wait

echo "--> Сборка и запуск стенда SUT"
docker compose -p goflow-load -f "${SCRIPT_DIR}/compose.sut.yml" down -v
if [[ "${SKIP_BUILD:-0}" == "1" ]]; then
    docker compose -p goflow-load -f "${SCRIPT_DIR}/compose.sut.yml" up -d --no-build --wait
else
    docker compose -p goflow-load -f "${SCRIPT_DIR}/compose.sut.yml" up -d --build --wait
fi

echo "--> Ожидание готовности Gateway"
READY=0
for _ in $(seq 1 60); do
    if curl --fail --silent --output /dev/null "http://127.0.0.1:${LR4_GATEWAY_PORT:-8080}/ready"; then
        READY=1
        break
    fi
    sleep 1
done

if [[ "$READY" -ne 1 ]]; then
    echo "Gateway failed to respond with 200 within 60s" >&2
    docker compose -p goflow-load -f "${SCRIPT_DIR}/compose.sut.yml" logs >&2
    exit 1
fi

TIMESTAMP="$(date +%Y%m%d-%H%M%S)"
if [[ -n "${LR6_VARIANT:-}" ]]; then
    OUT_DIR_NAME="${LR6_VARIANT}-${SCENARIO}-err${ERROR_RATE}-${TIMESTAMP}"
else
    OUT_DIR_NAME="${SCENARIO}-err${ERROR_RATE}-${TIMESTAMP}"
fi
OUT_BASE="${OUT_BASE_DIR:-${REPO_ROOT}/perf/results/lr4}"
OUT="${OUT_BASE}/${OUT_DIR_NAME}"
mkdir -p "${OUT}"
chmod 777 "${OUT}"

PRE_WAIT="${PRE_LOAD_WAIT:-15}"
POST_WAIT="${POST_LOAD_WAIT:-30}"

echo "--> Сбор ${PRE_WAIT} с фона до нагрузки"
sleep "${PRE_WAIT}"

START_TIME="$(date +%s)"
FROM_MS=$(((START_TIME - 15) * 1000))

echo "--> Запуск генератора нагрузки k6 (сценарий: ${SCENARIO}, доля ошибок: ${ERROR_RATE})"
echo "--> Grafana в реальном времени: http://localhost:3000/d/lr4-live?var-testid=${OUT_DIR_NAME}&from=${FROM_MS}&to=now&refresh=5s"
set +e
docker run --rm --network goflow-load --cpuset-cpus "${CPUS_LOADGEN:-4,5}" --memory 1g \
  --label com.docker.compose.project=goflow-load \
  --label com.docker.compose.service=k6 \
  -v "${SCRIPT_DIR}/k6:/scripts:ro" \
  -v "${OUT}:/results" \
  -e K6_PROMETHEUS_RW_SERVER_URL=http://prometheus:9090/api/v1/write \
  -e K6_PROMETHEUS_RW_TREND_AS_NATIVE_HISTOGRAM=true \
  -e K6_PROMETHEUS_RW_STALE_MARKERS=true \
  -e K6_PROMETHEUS_RW_PUSH_INTERVAL=5s \
  -e K6_CSV_TIME_FORMAT=unix_milli \
  -e BASE_URL=http://gateway:8080 \
  -e SCENARIO="${SCENARIO}" \
  -e ERROR_RATE="${ERROR_RATE}" \
  -e SEED_COMPANIES="${SEED_COMPANIES}" \
  -e THINK_MIN="${THINK_MIN}" \
  -e THINK_MAX="${THINK_MAX}" \
  -e ACTIONS_PER_SESSION="${ACTIONS_PER_SESSION}" \
  -e RAMP_START_VUS="${RAMP_START_VUS}" \
  -e RAMP_STEP_VUS="${RAMP_STEP_VUS}" \
  -e RAMP_STEPS="${RAMP_STEPS}" \
  -e RAMP_TRANSITION_DURATION="${RAMP_TRANSITION_DURATION}" \
  -e RAMP_STEP_DURATION="${RAMP_STEP_DURATION}" \
  -e RAMP_GRACEFUL_STOP="${RAMP_GRACEFUL_STOP}" \
  -e NORMAL_VUS="${NORMAL_VUS}" \
  -e STRESS_VUS="${STRESS_VUS}" \
  -e STRESS_BASELINE="${STRESS_BASELINE}" \
  -e STRESS_SPIKE_RAMP="${STRESS_SPIKE_RAMP}" \
  -e STRESS_HOLD="${STRESS_HOLD}" \
  -e STRESS_RECOVERY="${STRESS_RECOVERY}" \
  -e SOAK_VUS="${SOAK_VUS}" \
  -e SOAK_DURATION="${SOAK_DURATION}" \
  -e SESSION_PAUSE_MIN="${SESSION_PAUSE_MIN}" \
  -e SESSION_PAUSE_MAX="${SESSION_PAUSE_MAX}" \
  grafana/k6:0.52.0 run --tag testid="${OUT_DIR_NAME}" \
    --out experimental-prometheus-rw \
    --out "csv=/results/k6.csv.gz" \
    /scripts/main.js
K6_EXIT=$?
set -e

END_TIME="$(date +%s)"
echo "--> Сбор ${POST_WAIT} с метрик восстановления после нагрузки (k6 exit: ${K6_EXIT})"
sleep "${POST_WAIT}"

GIT_COMMIT="$(git -C "${REPO_ROOT}" rev-parse HEAD 2>/dev/null || echo "unknown")"
python3 -c "
import json, os
data = {
    'scenario': '${SCENARIO}',
    'error_rate': float('${ERROR_RATE}'),
    'start': int('${START_TIME}'),
    'end': int('${END_TIME}'),
    'profile': {
        'SEED_COMPANIES': '${SEED_COMPANIES}',
        'THINK_MIN': '${THINK_MIN}',
        'THINK_MAX': '${THINK_MAX}',
        'ACTIONS_PER_SESSION': '${ACTIONS_PER_SESSION}',
        'RAMP_START_VUS': '${RAMP_START_VUS}',
        'RAMP_STEP_VUS': '${RAMP_STEP_VUS}',
        'RAMP_STEPS': '${RAMP_STEPS}',
        'RAMP_TRANSITION_DURATION': '${RAMP_TRANSITION_DURATION}',
        'RAMP_STEP_DURATION': '${RAMP_STEP_DURATION}',
        'RAMP_GRACEFUL_STOP': '${RAMP_GRACEFUL_STOP}',
        'LR4_GATEWAY_GRPC_TIMEOUT': os.getenv('LR4_GATEWAY_GRPC_TIMEOUT') or '3s',
        'LR4_GATEWAY_HTTP_TIMEOUT': os.getenv('LR4_GATEWAY_HTTP_TIMEOUT') or '4s',
        'NORMAL_VUS': '${NORMAL_VUS}',
        'STRESS_VUS': '${STRESS_VUS}',
        'STRESS_BASELINE': '${STRESS_BASELINE}',
        'STRESS_SPIKE_RAMP': '${STRESS_SPIKE_RAMP}',
        'STRESS_HOLD': '${STRESS_HOLD}',
        'STRESS_RECOVERY': '${STRESS_RECOVERY}',
        'SOAK_VUS': '${SOAK_VUS}',
        'SOAK_DURATION': '${SOAK_DURATION}',
        'SESSION_PAUSE_MIN': '${SESSION_PAUSE_MIN}',
        'SESSION_PAUSE_MAX': '${SESSION_PAUSE_MAX}',
    },
    'git_commit': '${GIT_COMMIT}'
}
with open('${OUT}/run.json', 'w') as f:
    json.dump(data, f, indent=2)
"

echo "--> Остановка стенда и выгрузка логов"
docker compose -p goflow-load -f "${SCRIPT_DIR}/compose.sut.yml" logs > "${OUT}/sut.log"
docker compose -p goflow-load -f "${SCRIPT_DIR}/compose.sut.yml" down -v

SUT_LOG_BYTES="$(wc -c < "${OUT}/sut.log" | tr -d ' ')"
SUT_LOG_LINES="$(wc -l < "${OUT}/sut.log" | tr -d ' ')"
python3 -c "
import json
p = '${OUT}/run.json'
with open(p, 'r', encoding='utf-8') as f:
    d = json.load(f)
d['variant'] = '${LR6_VARIANT:-}'
d['batch_id'] = '${LR6_BATCH_ID:-}'
d['otel_endpoint'] = '${LR6_OTEL_ENDPOINT:-}'
d['log_level'] = '${LR6_LOG_LEVEL:-warn}'
d['app_mem_limit'] = '${LR4_APP_MEM_LIMIT:-64m}'
d['sut_log_bytes'] = int('${SUT_LOG_BYTES}')
d['sut_log_lines'] = int('${SUT_LOG_LINES}')
with open(p, 'w', encoding='utf-8') as f:
    json.dump(d, f, indent=2)
"

echo "--> Загрузка результатов ЛР4 и сбор ресурсов"
python3 "${SCRIPT_DIR}/resources.py" "${OUT}"
"${SCRIPT_DIR}/load.sh" "${OUT}"
exit "${K6_EXIT}"
