#!/usr/bin/env python3
import json
import os
import sys
from collections import defaultdict

import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt

VARIANTS = ["tracing_on", "tracing_off", "logging_extended", "logging_default"]
SUT_SERVICES = ["gateway", "auth", "accounts", "transactions", "postgres", "redis"]
APP_SERVICES = ["gateway", "auth", "accounts", "transactions"]
MON_SERVICES = ["prometheus", "cadvisor", "node-exporter", "grafana", "results-db", "tempo", "postgres-exporter"]

VARIANT_COLORS = {
    "tracing_on": "#1f77b4",
    "tracing_off": "#aec7e8",
    "logging_extended": "#d62728",
    "logging_default": "#ff9896",
}


def load_json(path: str) -> dict:
    if not os.path.exists(path):
        return {}
    with open(path, "r", encoding="utf-8") as f:
        return json.load(f)


def extract_k6_metrics(summary: dict) -> dict:
    m = summary.get("metrics", {})
    dur = m.get("http_req_duration", {}).get("values", {})
    reqs = m.get("http_reqs", {}).get("values", {})
    failed = m.get("http_req_failed", {}).get("values", {})
    return {
        "requests": int(reqs.get("count", 0)),
        "rps": float(reqs.get("rate", 0.0)),
        "error_rate_actual": float(failed.get("rate", 0.0)),
        "p50_ms": float(dur.get("p(50)", dur.get("med", 0.0))),
        "p75_ms": float(dur.get("p(75)", 0.0)),
        "p90_ms": float(dur.get("p(90)", 0.0)),
        "p95_ms": float(dur.get("p(95)", 0.0)),
        "p99_ms": float(dur.get("p(99)", 0.0)),
        "avg_ms": float(dur.get("avg", 0.0)),
    }


def collect_runs(batch_dir: str) -> list[dict]:
    runs = []
    for root, _, files in os.walk(batch_dir):
        if "run.json" not in files:
            continue
        run_meta = load_json(os.path.join(root, "run.json"))
        summary = load_json(os.path.join(root, "summary.json"))
        sut_res = load_json(os.path.join(root, "resources.json"))
        mon_res = load_json(os.path.join(root, "monitoring_resources.json"))
        if "postgres-exporter" in sut_res and "postgres-exporter" not in mon_res:
            mon_res["postgres-exporter"] = sut_res["postgres-exporter"]

        scenario = run_meta.get("scenario", "")
        err = float(run_meta.get("error_rate", 0.0))
        variant = run_meta.get("variant", "")
        k6 = extract_k6_metrics(summary)

        app_cpu_sec = sum(sut_res.get(s, {}).get("cpu_seconds_total", 0.0) for s in APP_SERVICES)
        app_ram_mean_mb = sum(sut_res.get(s, {}).get("ram_bytes", {}).get("mean", 0.0) for s in APP_SERVICES) / (1024 * 1024)
        sut_cpu_sec = sum(sut_res.get(s, {}).get("cpu_seconds_total", 0.0) for s in SUT_SERVICES)
        mon_cpu_sec = sum(mon_res.get(s, {}).get("cpu_seconds_total", 0.0) for s in MON_SERVICES)
        mon_ram_mean_mb = sum(mon_res.get(s, {}).get("ram_bytes", {}).get("mean", 0.0) for s in MON_SERVICES) / (1024 * 1024)

        runs.append({
            "testid": os.path.basename(root),
            "scenario_key": f"{scenario} (err={err:g})",
            "scenario": scenario,
            "error_rate": err,
            "variant": variant,
            "log_level": run_meta.get("log_level", ""),
            "otel_endpoint": run_meta.get("otel_endpoint", ""),
            "sut_log_bytes": int(run_meta.get("sut_log_bytes", 0)),
            "sut_log_lines": int(run_meta.get("sut_log_lines", 0)),
            "k6": k6,
            "app_cpu_seconds": app_cpu_sec,
            "app_ram_mean_mb": app_ram_mean_mb,
            "sut_cpu_seconds": sut_cpu_sec,
            "mon_cpu_seconds": mon_cpu_sec,
            "mon_ram_mean_mb": mon_ram_mean_mb,
            "cpu_ms_per_req": (app_cpu_sec * 1000.0 / k6["requests"]) if k6["requests"] > 0 else 0.0,
            "sut_resources": sut_res,
            "mon_resources": mon_res,
        })
    runs.sort(key=lambda r: (r["scenario"], r["error_rate"], VARIANTS.index(r["variant"]) if r["variant"] in VARIANTS else 99))
    return runs


def pct_delta(new_val: float, base_val: float) -> float:
    if base_val == 0:
        return 0.0
    return ((new_val - base_val) / base_val) * 100.0


def build_comparisons(runs: list[dict]) -> list[dict]:
    by_scen = defaultdict(dict)
    for r in runs:
        by_scen[r["scenario_key"]][r["variant"]] = r

    comps = []
    for scen_key, vmap in by_scen.items():
        item = {"scenario_key": scen_key}
        for pair_name, v_new, v_base in [
            ("tracing_overhead", "tracing_on", "tracing_off"),
            ("logging_overhead", "logging_extended", "logging_default"),
        ]:
            if v_new in vmap and v_base in vmap:
                a, b = vmap[v_new], vmap[v_base]
                item[pair_name] = {
                    "cpu_sec_diff": a["app_cpu_seconds"] - b["app_cpu_seconds"],
                    "cpu_sec_pct": pct_delta(a["app_cpu_seconds"], b["app_cpu_seconds"]),
                    "ram_mb_diff": a["app_ram_mean_mb"] - b["app_ram_mean_mb"],
                    "ram_mb_pct": pct_delta(a["app_ram_mean_mb"], b["app_ram_mean_mb"]),
                    "rps_pct": pct_delta(a["k6"]["rps"], b["k6"]["rps"]),
                    "p95_pct": pct_delta(a["k6"]["p95_ms"], b["k6"]["p95_ms"]),
                    "log_mb_diff": (a["sut_log_bytes"] - b["sut_log_bytes"]) / (1024 * 1024),
                    "log_ratio": (a["sut_log_bytes"] / b["sut_log_bytes"]) if b["sut_log_bytes"] > 0 else 0.0,
                }
        comps.append(item)
    return comps


def aggregate_monitoring(runs: list[dict]) -> dict:
    agg = {}
    for svc in MON_SERVICES:
        cpu_means, cpu_maxs, cpu_mins, ram_means, ram_maxs, ram_mins, disk_w, net_rx, net_tx = ([] for _ in range(9))
        for r in runs:
            s = r["mon_resources"].get(svc)
            if not s:
                continue
            cpu_mins.append(s["cpu_cores"]["min"])
            cpu_means.append(s["cpu_cores"]["mean"])
            cpu_maxs.append(s["cpu_cores"]["max"])
            ram_mins.append(s["ram_bytes"]["min"] / (1024 * 1024))
            ram_means.append(s["ram_bytes"]["mean"] / (1024 * 1024))
            ram_maxs.append(s["ram_bytes"]["max"] / (1024 * 1024))
            disk_w.append(s["disk_write_Bps"]["mean"] / 1024)
            net_rx.append(s["net_rx_Bps"]["mean"] / 1024)
            net_tx.append(s["net_tx_Bps"]["mean"] / 1024)
        if not cpu_means:
            continue
        agg[svc] = {
            "cpu_min": min(cpu_mins),
            "cpu_mean": sum(cpu_means) / len(cpu_means),
            "cpu_max": max(cpu_maxs),
            "ram_min_mb": min(ram_mins),
            "ram_mean_mb": sum(ram_means) / len(ram_means),
            "ram_max_mb": max(ram_maxs),
            "disk_write_kBps": sum(disk_w) / len(disk_w),
            "net_rx_kBps": sum(net_rx) / len(net_rx),
            "net_tx_kBps": sum(net_tx) / len(net_tx),
        }
    return agg


def plot_charts(runs: list[dict], mon_agg: dict, charts_dir: str) -> None:
    os.makedirs(charts_dir, exist_ok=True)
    by_scen = defaultdict(dict)
    for r in runs:
        by_scen[r["scenario_key"]][r["variant"]] = r
    scenarios = list(by_scen.keys())
    if not scenarios:
        return

    x = list(range(len(scenarios)))
    w = 0.2

    # 1. SUT CPU seconds & RAM MB
    fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(12, 4.5))
    for i, v in enumerate(VARIANTS):
        cpus = [by_scen[s].get(v, {}).get("app_cpu_seconds", 0.0) for s in scenarios]
        rams = [by_scen[s].get(v, {}).get("app_ram_mean_mb", 0.0) for s in scenarios]
        pos = [xi + (i - 1.5) * w for xi in x]
        ax1.bar(pos, cpus, width=w, label=v, color=VARIANT_COLORS[v])
        ax2.bar(pos, rams, width=w, label=v, color=VARIANT_COLORS[v])
    ax1.set_title("App CPU (s)")
    ax1.set_xticks(x)
    ax1.set_xticklabels(scenarios, rotation=20, ha="right", fontsize=8)
    ax1.grid(axis="y", alpha=0.3)
    ax2.set_title("App RAM mean (MB)")
    ax2.set_xticks(x)
    ax2.set_xticklabels(scenarios, rotation=20, ha="right", fontsize=8)
    ax2.grid(axis="y", alpha=0.3)
    ax2.legend(fontsize=8)
    fig.tight_layout()
    fig.savefig(os.path.join(charts_dir, "sut_cpu_ram_compare.png"), dpi=140)
    plt.close(fig)

    # 2. Latency p95 & RPS
    fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(12, 4.5))
    for i, v in enumerate(VARIANTS):
        p95s = [by_scen[s].get(v, {}).get("k6", {}).get("p95_ms", 0.0) for s in scenarios]
        rpss = [by_scen[s].get(v, {}).get("k6", {}).get("rps", 0.0) for s in scenarios]
        pos = [xi + (i - 1.5) * w for xi in x]
        ax1.bar(pos, p95s, width=w, label=v, color=VARIANT_COLORS[v])
        ax2.bar(pos, rpss, width=w, label=v, color=VARIANT_COLORS[v])
    ax1.set_title("HTTP Latency p95 (ms)")
    ax1.set_xticks(x)
    ax1.set_xticklabels(scenarios, rotation=20, ha="right", fontsize=8)
    ax1.grid(axis="y", alpha=0.3)
    ax2.set_title("Throughput (RPS)")
    ax2.set_xticks(x)
    ax2.set_xticklabels(scenarios, rotation=20, ha="right", fontsize=8)
    ax2.grid(axis="y", alpha=0.3)
    ax2.legend(fontsize=8)
    fig.tight_layout()
    fig.savefig(os.path.join(charts_dir, "latency_rps_compare.png"), dpi=140)
    plt.close(fig)

    # 3. Log volume MB
    fig, ax = plt.subplots(figsize=(9, 4))
    for i, v in enumerate(VARIANTS):
        logs_mb = [by_scen[s].get(v, {}).get("sut_log_bytes", 0) / (1024 * 1024) for s in scenarios]
        pos = [xi + (i - 1.5) * w for xi in x]
        ax.bar(pos, logs_mb, width=w, label=v, color=VARIANT_COLORS[v])
    ax.set_title("SUT Log Volume (MB)")
    ax.set_xticks(x)
    ax.set_xticklabels(scenarios, rotation=20, ha="right", fontsize=8)
    ax.grid(axis="y", alpha=0.3)
    ax.legend(fontsize=8)
    fig.tight_layout()
    fig.savefig(os.path.join(charts_dir, "logging_volume_io.png"), dpi=140)
    plt.close(fig)

    # 4. Monitoring stack resources
    if mon_agg:
        svcs = list(mon_agg.keys())
        mx = list(range(len(svcs)))
        fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(12, 4.5))
        ax1.bar(mx, [mon_agg[s]["cpu_mean"] for s in svcs], color="#4c78a8", label="mean")
        ax1.scatter(mx, [mon_agg[s]["cpu_max"] for s in svcs], color="#e45756", zorder=3, label="max")
        ax1.set_title("Monitoring CPU (cores)")
        ax1.set_xticks(mx)
        ax1.set_xticklabels(svcs, rotation=20, ha="right", fontsize=8)
        ax1.grid(axis="y", alpha=0.3)
        ax1.legend(fontsize=8)

        ax2.bar(mx, [mon_agg[s]["ram_mean_mb"] for s in svcs], color="#72b7b2", label="mean")
        ax2.scatter(mx, [mon_agg[s]["ram_max_mb"] for s in svcs], color="#e45756", zorder=3, label="max")
        ax2.set_title("Monitoring RAM (MB)")
        ax2.set_xticks(mx)
        ax2.set_xticklabels(svcs, rotation=20, ha="right", fontsize=8)
        ax2.grid(axis="y", alpha=0.3)
        ax2.legend(fontsize=8)
        fig.tight_layout()
        fig.savefig(os.path.join(charts_dir, "monitoring_resources.png"), dpi=140)
        plt.close(fig)


def write_markdown(batch_dir: str, runs: list[dict], comps: list[dict], mon_agg: dict) -> None:
    lines = [
        "# Отчёт по ЛР №6 (ТИОПО): трассировка, логирование и ресурсы мониторинга",
        "",
        "## 1. Конфигурация стенда и вариации",
        "- CPU pinning: `postgres` (`CPUS_DB=0,1`), `auth/accounts/transactions/gateway/redis` (`CPUS_APP=2,3`), `k6` (`CPUS_LOADGEN=4,5`), `prometheus/cadvisor/node-exporter/grafana/results-db/tempo/postgres-exporter` (`CPUS_MON=6,7`).",
        "- Вариации: `tracing_on` (OTLP->Tempo, `warn`), `tracing_off` (off, `warn`), `logging_extended` (off, `debug`), `logging_default` (off, `warn`).",
        "",
        "## 2. Сводная таблица прогонов",
        "",
        "| Сценарий | Вариация | RPS | Err % | p50 мс | p75 мс | p90 мс | p95 мс | p99 мс | App CPU (s) | CPU ms/req | App RAM (MB) | Логи (MB) |",
        "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for r in runs:
        k = r["k6"]
        lines.append(
            f"| {r['scenario_key']} | `{r['variant']}` | {k['rps']:.2f} | {k['error_rate_actual']*100:.2f} | "
            f"{k['p50_ms']:.1f} | {k['p75_ms']:.1f} | {k['p90_ms']:.1f} | {k['p95_ms']:.1f} | {k['p99_ms']:.1f} | "
            f"{r['app_cpu_seconds']:.2f} | {r['cpu_ms_per_req']:.2f} | {r['app_ram_mean_mb']:.1f} | {r['sut_log_bytes']/(1024*1024):.2f} |"
        )

    lines += [
        "",
        "## 3. Накладные расходы трассировки (`tracing_on` vs `tracing_off`)",
        "",
        "| Сценарий | Δ App CPU (s) | Δ App CPU % | Δ App RAM (MB) | Δ App RAM % | Δ RPS % | Δ p95 % |",
        "|---|---:|---:|---:|---:|---:|---:|",
    ]
    for c in comps:
        t = c.get("tracing_overhead")
        if not t:
            continue
        lines.append(
            f"| {c['scenario_key']} | {t['cpu_sec_diff']:+.2f} | {t['cpu_sec_pct']:+.1f}% | "
            f"{t['ram_mb_diff']:+.1f} | {t['ram_mb_pct']:+.1f}% | {t['rps_pct']:+.1f}% | {t['p95_pct']:+.1f}% |"
        )

    lines += [
        "",
        "## 4. Накладные расходы расширенного логирования (`logging_extended` vs `logging_default`)",
        "",
        "| Сценарий | Δ App CPU (s) | Δ App CPU % | Δ App RAM (MB) | Δ Логи (MB) | Кратность логов | Δ RPS % | Δ p95 % |",
        "|---|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for c in comps:
        l = c.get("logging_overhead")
        if not l:
            continue
        lines.append(
            f"| {c['scenario_key']} | {l['cpu_sec_diff']:+.2f} | {l['cpu_sec_pct']:+.1f}% | "
            f"{l['ram_mb_diff']:+.1f} | {l['log_mb_diff']:+.2f} | x{l['log_ratio']:.1f} | {l['rps_pct']:+.1f}% | {l['p95_pct']:+.1f}% |"
        )

    lines += [
        "",
        "## 5. Ресурсы средств мониторинга (`goflow-mon` + `postgres-exporter`)",
        "",
        "| Компонент | CPU min (cores) | CPU mean (cores) | CPU max (cores) | RAM min (MB) | RAM mean (MB) | RAM max (MB) | Disk W (KB/s) | Net RX/TX (KB/s) |",
        "|---|---:|---:|---:|---:|---:|---:|---:|---:|",
    ]
    tot_cpu_mean = 0.0
    tot_ram_mean = 0.0
    for svc, s in mon_agg.items():
        tot_cpu_mean += s["cpu_mean"]
        tot_ram_mean += s["ram_mean_mb"]
        lines.append(
            f"| `{svc}` | {s['cpu_min']:.4f} | {s['cpu_mean']:.4f} | {s['cpu_max']:.4f} | "
            f"{s['ram_min_mb']:.1f} | {s['ram_mean_mb']:.1f} | {s['ram_max_mb']:.1f} | "
            f"{s['disk_write_kBps']:.1f} | {s['net_rx_kBps']:.1f} / {s['net_tx_kBps']:.1f} |"
        )
    lines.append(f"| **Итого мониторинг** | — | **{tot_cpu_mean:.4f}** | — | — | **{tot_ram_mean:.1f}** | — | — | — |")

    lines += [
        "",
        "## 6. Графики",
        "![SUT CPU and RAM](charts/sut_cpu_ram_compare.png)",
        "![Latency and RPS](charts/latency_rps_compare.png)",
        "![Log Volume](charts/logging_volume_io.png)",
        "![Monitoring Resources](charts/monitoring_resources.png)",
        "",
    ]

    with open(os.path.join(batch_dir, "REPORT.md"), "w", encoding="utf-8") as f:
        f.write("\n".join(lines))


def main():
    if len(sys.argv) < 2:
        sys.stderr.write("Usage: report.py <batch_dir>\n")
        sys.exit(1)
    batch_dir = os.path.abspath(sys.argv[1])
    runs = collect_runs(batch_dir)
    if not runs:
        sys.stderr.write(f"No runs found in {batch_dir}\n")
        sys.exit(1)

    comps = build_comparisons(runs)
    mon_agg = aggregate_monitoring(runs)
    plot_charts(runs, mon_agg, os.path.join(batch_dir, "charts"))
    write_markdown(batch_dir, runs, comps, mon_agg)

    report = {
        "batch_dir": batch_dir,
        "runs": runs,
        "comparisons": comps,
        "monitoring_summary": mon_agg,
    }
    with open(os.path.join(batch_dir, "report.json"), "w", encoding="utf-8") as f:
        json.dump(report, f, indent=2)


if __name__ == "__main__":
    main()
