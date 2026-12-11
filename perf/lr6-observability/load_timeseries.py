#!/usr/bin/env python3
import json
import os
import subprocess
import sys
import urllib.parse
import urllib.request

QUERIES = {
    "app_cpu_pct": 'sum(rate(container_cpu_usage_seconds_total{container_label_com_docker_compose_project="goflow-load",container_label_com_docker_compose_service=~"gateway|auth|accounts|transactions"}[15s])) * 100',
    "app_ram_bytes": 'sum(last_over_time(container_memory_working_set_bytes{container_label_com_docker_compose_project="goflow-load",container_label_com_docker_compose_service=~"gateway|auth|accounts|transactions"}[15s]))',
    "pg_cpu_pct": 'sum(rate(container_cpu_usage_seconds_total{container_label_com_docker_compose_project="goflow-load",container_label_com_docker_compose_service="postgres"}[15s])) * 100',
    "pg_ram_bytes": 'sum(last_over_time(container_memory_working_set_bytes{container_label_com_docker_compose_project="goflow-load",container_label_com_docker_compose_service="postgres"}[15s]))',
    "tempo_cpu_pct": 'sum(rate(container_cpu_usage_seconds_total{container_label_com_docker_compose_project="goflow-mon",container_label_com_docker_compose_service="tempo"}[15s])) * 100',
    "tempo_ram_bytes": 'sum(last_over_time(container_memory_working_set_bytes{container_label_com_docker_compose_project="goflow-mon",container_label_com_docker_compose_service="tempo"}[15s]))',
    "prom_cpu_pct": 'sum(rate(container_cpu_usage_seconds_total{container_label_com_docker_compose_project="goflow-mon",container_label_com_docker_compose_service="prometheus"}[15s])) * 100',
    "prom_ram_bytes": 'sum(last_over_time(container_memory_working_set_bytes{container_label_com_docker_compose_project="goflow-mon",container_label_com_docker_compose_service="prometheus"}[15s]))',
    "grafana_ram_bytes": 'sum(last_over_time(container_memory_working_set_bytes{container_label_com_docker_compose_project="goflow-mon",container_label_com_docker_compose_service="grafana"}[15s]))',
    "cadvisor_cpu_pct": 'sum(rate(container_cpu_usage_seconds_total{container_label_com_docker_compose_project="goflow-mon",container_label_com_docker_compose_service="cadvisor"}[15s])) * 100',
}


def query_prom(opener, base_url: str, query: str, start: float, end: float) -> list[tuple[float, float]]:
    params = urllib.parse.urlencode({"query": query, "start": f"{start:.3f}", "end": f"{end:.3f}", "step": "5s"})
    url = f"{base_url.rstrip('/')}/api/v1/query_range?{params}"
    with opener.open(url, timeout=15) as resp:
        data = json.loads(resp.read().decode("utf-8"))
    res = data.get("data", {}).get("result", [])
    if not res:
        return []
    return [(float(ts), float(val)) for ts, val in res[0].get("values", [])]


def main():
    batch_dir = os.path.realpath(sys.argv[1] if len(sys.argv) > 1 else "perf/results/lr6/latest")
    prom_url = os.environ.get("PROMETHEUS_URL", "http://127.0.0.1:9090")
    mon_compose = os.path.realpath(os.path.join(os.path.dirname(__file__), "..", "monitoring", "compose.yml"))
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    sql_lines = [
        """
CREATE TABLE IF NOT EXISTS lr6_timeseries (
  testid text references lr4_runs on delete cascade,
  t_sec int,
  metric text,
  value double precision,
  primary key (testid, t_sec, metric)
);
CREATE INDEX IF NOT EXISTS idx_lr6_ts_testid_metric ON lr6_timeseries (testid, metric, t_sec);
BEGIN;
"""
    ]

    count_runs = 0
    count_pts = 0
    for root, _, files in os.walk(batch_dir):
        if "run.json" not in files:
            continue
        rj = json.load(open(os.path.join(root, "run.json"), encoding="utf-8"))
        testid = os.path.basename(root)
        tid = testid.replace("'", "''")
        start_t = float(rj["start"])
        end_t = float(rj["end"])

        sql_lines.append(f"DELETE FROM lr6_timeseries WHERE testid = '{tid}';")
        for metric, q in QUERIES.items():
            pts = query_prom(opener, prom_url, q, start_t, end_t)
            for ts, val in pts:
                t_sec = int(round(ts - start_t))
                if t_sec < 0:
                    continue
                sql_lines.append(
                    f"INSERT INTO lr6_timeseries VALUES ('{tid}', {t_sec}, '{metric}', {val:.6f}) "
                    f"ON CONFLICT (testid, t_sec, metric) DO UPDATE SET value = EXCLUDED.value;"
                )
                count_pts += 1
        count_runs += 1

    sql_lines.append("COMMIT;")
    sql = "\n".join(sql_lines)
    proc = subprocess.run(
        ["docker", "compose", "-p", "goflow-mon", "-f", mon_compose, "exec", "-T", "results-db", "psql", "-U", "results", "-d", "results", "-v", "ON_ERROR_STOP=1"],
        input=sql.encode("utf-8"),
        stdout=subprocess.DEVNULL,
        check=True,
    )
    print(f"Loaded {count_pts} timeseries points across {count_runs} runs from {os.path.basename(batch_dir)}")


if __name__ == "__main__":
    main()
