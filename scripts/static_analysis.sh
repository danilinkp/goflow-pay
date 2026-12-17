#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

GO_MODULES=(
  "services/accounts"
  "services/auth"
  "services/gateway"
  "services/notifications"
  "services/transactions"
  "shared"
  "tools/cli"
  "tools/halstead"
)

run_gofmt_check() {
  echo "=== [1/3] Проверка форматирования (gofmt) ==="
  local unformatted
  unformatted=$(find services shared tools tests -type f -name '*.go' \
    ! -path '*/pkg/gen/*' \
    ! -path '*/internal/mocks/*' \
    ! -name '*.pb.go' \
    ! -name '*.gen.go' \
    -print0 | xargs -0 gofmt -l)

  if [ -n "$unformatted" ]; then
    echo "ОШИБКА: Следующие файлы не отформатированы (запустите gofmt -w):"
    echo "$unformatted"
    return 1
  fi
  echo "gofmt: OK"
}

generate_lint_reports() {
  local tmp_dir="$1"
  local status_file="$2"
  mkdir -p "$ROOT/reports"
  python3 - "$tmp_dir" "$status_file" "$ROOT/reports/gl-code-quality-report.json" "$ROOT/reports/lint-report.html" <<'PYEOF'
import html, json, os, sys

tmp_dir, status_file, cq_path, html_path = sys.argv[1:5]
issues = []
for name in sorted(os.listdir(tmp_dir)):
    if not name.endswith(".json"):
        continue
    p = os.path.join(tmp_dir, name)
    if os.path.getsize(p) == 0:
        continue
    with open(p, "r", encoding="utf-8") as f:
        data = json.load(f)
        if isinstance(data, list):
            issues.extend(data)

with open(cq_path, "w", encoding="utf-8") as f:
    json.dump(issues, f, ensure_ascii=False, indent=2)

modules = []
with open(status_file, "r", encoding="utf-8") as f:
    for line in f:
        line = line.strip()
        if not line:
            continue
        mod, code = line.split("\t", 1)
        modules.append((mod, int(code) == 0))

passed = len(issues) == 0 and all(ok for _, ok in modules)
badge = '<span class="badge ok">PASS</span>' if passed else f'<span class="badge bad">FAIL ({len(issues)} issues)</span>'

mod_rows = "\n".join(
    f'<tr><td class="mono">{html.escape(m)}</td><td>{"<span class=ok>PASS</span>" if ok else "<span class=bad>FAIL</span>"}</td></tr>'
    for m, ok in modules
)

issue_rows = "\n".join(
    f'<tr>'
    f'<td class="mono">{html.escape(str(it.get("location", {}).get("path", "")))}:{it.get("location", {}).get("lines", {}).get("begin", "")}</td>'
    f'<td class="mono">{html.escape(str(it.get("check_name", "")))}</td>'
    f'<td>{html.escape(str(it.get("severity", "")))}</td>'
    f'<td>{html.escape(str(it.get("description", "")))}</td>'
    f'</tr>'
    for it in issues
)
if not issue_rows:
    issue_rows = '<tr><td colspan="4" class="empty">Замечаний не обнаружено (0 issues).</td></tr>'

doc = f"""<!DOCTYPE html>
<html lang="ru">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>golangci-lint Report — GoFlow Pay</title>
<style>
  :root {{ --bg:#0f172a; --card:#1e293b; --border:#334155; --text:#e2e8f0; --muted:#94a3b8; --ok:#22c55e; --bad:#ef4444; }}
  body {{ margin:0; font-family:system-ui,-apple-system,sans-serif; background:var(--bg); color:var(--text); padding:24px; }}
  h1 {{ margin:0 0 16px; font-size:22px; display:flex; align-items:center; gap:12px; }}
  h2 {{ margin:20px 0 10px; font-size:16px; color:var(--muted); }}
  .badge {{ padding:4px 10px; border-radius:999px; font-size:12px; font-weight:700; }}
  .badge.ok {{ background:rgba(34,197,94,.18); color:var(--ok); border:1px solid var(--ok); }}
  .badge.bad {{ background:rgba(239,68,68,.18); color:var(--bad); border:1px solid var(--bad); }}
  .ok {{ color:var(--ok); font-weight:700; }}
  .bad {{ color:var(--bad); font-weight:700; }}
  table {{ width:100%; border-collapse:collapse; background:var(--card); border-radius:10px; overflow:hidden; font-size:13px; margin-bottom:16px; }}
  th, td {{ padding:9px 10px; border-bottom:1px solid var(--border); text-align:left; }}
  th {{ background:#0b1220; color:var(--muted); font-weight:600; }}
  .mono {{ font-family:ui-monospace,monospace; font-size:12px; }}
  .empty {{ text-align:center; color:var(--ok); padding:18px; }}
</style>
</head>
<body>
  <h1>golangci-lint Report (cyclop &le; 10) {badge}</h1>
  <h2>Модули ({len(modules)})</h2>
  <table><thead><tr><th>Module</th><th>Status</th></tr></thead><tbody>{mod_rows}</tbody></table>
  <h2>Замечания ({len(issues)})</h2>
  <table><thead><tr><th>Location</th><th>Linter</th><th>Severity</th><th>Message</th></tr></thead><tbody>{issue_rows}</tbody></table>
</body>
</html>"""

with open(html_path, "w", encoding="utf-8") as f:
    f.write(doc)
PYEOF
}

run_golangci_lint() {
  echo "=== [2/3] Проверка code style, типов и цикломатической сложности <= 10 (golangci-lint) ==="
  if ! command -v golangci-lint >/dev/null 2>&1; then
    echo "ОШИБКА: golangci-lint не найден в PATH"
    return 1
  fi

  local tmp_dir status_file overall=0
  tmp_dir=$(mktemp -d)
  status_file="$tmp_dir/modules.status"
  : > "$status_file"

  for mod in "${GO_MODULES[@]}"; do
    echo "  -> $mod"
    local safe_mod="${mod//\//_}"
    local rc=0
    (cd "$ROOT/$mod" && golangci-lint run -c "$ROOT/.golangci.yml" \
      --path-prefix="$mod" \
      --output.text.path=stdout \
      --output.code-climate.path="$tmp_dir/${safe_mod}.json" ./...) || rc=$?
    printf '%s\t%d\n' "$mod" "$rc" >> "$status_file"
    if [ "$rc" -ne 0 ]; then
      overall=1
    fi
  done

  echo "  -> tests/e2e (tag: e2e)"
  local rc_e2e=0
  (cd "$ROOT/tests/e2e" && golangci-lint run -c "$ROOT/.golangci.yml" --build-tags=e2e \
    --path-prefix="tests/e2e" \
    --output.text.path=stdout \
    --output.code-climate.path="$tmp_dir/tests_e2e.json" ./...) || rc_e2e=$?
  printf '%s\t%d\n' "tests/e2e" "$rc_e2e" >> "$status_file"
  if [ "$rc_e2e" -ne 0 ]; then
    overall=1
  fi

  generate_lint_reports "$tmp_dir" "$status_file"
  rm -rf "$tmp_dir"
  echo "Lint reports saved: reports/lint-report.html, reports/gl-code-quality-report.json"

  if [ "$overall" -ne 0 ]; then
    return 1
  fi
  echo "golangci-lint: OK"
}

run_halstead() {
  echo "=== [3/3] Анализ сложности по Холстеду (Halstead Complexity) ==="
  mkdir -p "$ROOT/reports"
  go run ./tools/halstead \
    -json "$ROOT/reports/halstead-report.json" \
    -html "$ROOT/reports/halstead-report.html" \
    services shared tools
  echo "Halstead reports saved: reports/halstead-report.json, reports/halstead-report.html"
}

MODE="${1:-all}"
case "$MODE" in
  lint)
    run_gofmt_check
    run_golangci_lint
    ;;
  halstead)
    run_halstead
    ;;
  all)
    run_gofmt_check
    run_golangci_lint
    run_halstead
    ;;
  *)
    echo "Usage: $0 [all|lint|halstead]"
    exit 2
    ;;
esac
