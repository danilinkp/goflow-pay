import json
import os
import sys
import urllib.parse
import urllib.request

STEP_SECONDS = 5


def build_queries(project: str) -> dict[str, str]:
    flt = f'container_label_com_docker_compose_project="{project}",container_label_com_docker_compose_service!=""'
    return {
        "cpu_cores": f'sum by (svc) (label_replace(rate(container_cpu_usage_seconds_total{{{flt}}}[15s]), "svc", "$1", "container_label_com_docker_compose_service", "(.*)"))',
        "ram_bytes": f'sum by (svc) (label_replace(last_over_time(container_memory_working_set_bytes{{{flt}}}[15s]), "svc", "$1", "container_label_com_docker_compose_service", "(.*)"))',
        "disk_read_Bps": f'sum by (svc) (label_replace(rate(container_blkio_device_usage_total{{operation="Read",{flt}}}[15s]), "svc", "$1", "container_label_com_docker_compose_service", "(.*)"))',
        "disk_write_Bps": f'sum by (svc) (label_replace(rate(container_blkio_device_usage_total{{operation="Write",{flt}}}[15s]), "svc", "$1", "container_label_com_docker_compose_service", "(.*)"))',
        "net_rx_Bps": f'sum by (svc) (label_replace(rate(container_network_receive_bytes_total{{{flt}}}[15s]), "svc", "$1", "container_label_com_docker_compose_service", "(.*)"))',
        "net_tx_Bps": f'sum by (svc) (label_replace(rate(container_network_transmit_bytes_total{{{flt}}}[15s]), "svc", "$1", "container_label_com_docker_compose_service", "(.*)"))',
    }


def series_stats(vals: list[float]) -> dict[str, float]:
    if not vals:
        return {"min": 0.0, "max": 0.0, "mean": 0.0, "median": 0.0, "p95": 0.0}
    s = sorted(vals)
    n = len(s)
    median = s[n // 2] if n % 2 == 1 else (s[n // 2 - 1] + s[n // 2]) / 2.0
    idx95 = int(round(0.95 * (n - 1)))
    return {
        "min": float(s[0]),
        "max": float(s[-1]),
        "mean": float(sum(s) / n),
        "median": float(median),
        "p95": float(s[min(idx95, n - 1)]),
    }


def query_prom(base_url: str, query: str, start: float, end: float) -> list[dict]:
    params = urllib.parse.urlencode({"query": query, "start": f"{start:.3f}", "end": f"{end:.3f}", "step": f"{STEP_SECONDS}s"})
    url = f"{base_url.rstrip('/')}/api/v1/query_range?{params}"
    req = urllib.request.Request(url, headers={"User-Agent": "lr4-resources"})
    try:
        with urllib.request.urlopen(req, timeout=15) as resp:
            data = json.loads(resp.read().decode("utf-8"))
            if data.get("status") == "success":
                return data.get("data", {}).get("result", [])
    except Exception as e:
        sys.stderr.write(f"Prometheus query error: {e}\n")
    return []


def collect_project_resources(prom_url: str, project: str, start_t: float, end_t: float) -> dict:
    queries = build_queries(project)
    metrics_by_svc: dict[str, dict[str, list[float]]] = {}
    for metric_name, query in queries.items():
        for item in query_prom(prom_url, query, start_t, end_t):
            svc = item.get("metric", {}).get("svc", "default")
            vals = [float(v[1]) for v in item.get("values", [])]
            if svc not in metrics_by_svc:
                metrics_by_svc[svc] = {k: [] for k in queries}
            metrics_by_svc[svc][metric_name] = vals

    result = {}
    for svc in sorted(metrics_by_svc.keys()):
        entry = {m: series_stats(metrics_by_svc[svc].get(m, [])) for m in queries}
        entry["cpu_seconds_total"] = float(sum(metrics_by_svc[svc].get("cpu_cores", [])) * STEP_SECONDS)
        result[svc] = entry
    return result


def main():
    if len(sys.argv) < 2:
        sys.stderr.write("Usage: resources.py <run_dir>\n")
        sys.exit(1)
    run_dir = sys.argv[1]
    with open(os.path.join(run_dir, "run.json"), "r", encoding="utf-8") as f:
        run_data = json.load(f)
    start_t = float(run_data["start"]) - 15.0
    end_t = float(run_data["end"]) + 30.0
    prom_url = os.environ.get("PROMETHEUS_URL", "http://127.0.0.1:9090")

    sut_res = collect_project_resources(prom_url, "goflow-load", start_t, end_t)
    with open(os.path.join(run_dir, "resources.json"), "w", encoding="utf-8") as f:
        json.dump(sut_res, f, indent=2)

    mon_res = collect_project_resources(prom_url, "goflow-mon", start_t, end_t)
    with open(os.path.join(run_dir, "monitoring_resources.json"), "w", encoding="utf-8") as f:
        json.dump(mon_res, f, indent=2)


if __name__ == "__main__":
    main()
