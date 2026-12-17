package main

import (
	"html/template"
	"os"
	"path/filepath"
)

type htmlReportData struct {
	Report       Report
	MaxVolLimit  float64
	MaxDiffLimit float64
	MaxBugsLimit float64
	Passed       bool
}

const halsteadHTMLTemplate = `<!DOCTYPE html>
<html lang="ru">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>Halstead Complexity Report — GoFlow Pay</title>
<style>
  :root { --bg: #0f172a; --card: #1e293b; --border: #334155; --text: #e2e8f0; --muted: #94a3b8; --ok: #22c55e; --bad: #ef4444; --accent: #38bdf8; }
  * { box-sizing: border-box; }
  body { margin: 0; font-family: system-ui, -apple-system, sans-serif; background: var(--bg); color: var(--text); padding: 24px; }
  h1 { margin: 0 0 16px; font-size: 22px; display: flex; align-items: center; gap: 12px; }
  .badge { padding: 4px 10px; border-radius: 999px; font-size: 12px; font-weight: 700; }
  .badge.ok { background: rgba(34,197,94,.18); color: var(--ok); border: 1px solid var(--ok); }
  .badge.bad { background: rgba(239,68,68,.18); color: var(--bad); border: 1px solid var(--bad); }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(170px, 1fr)); gap: 12px; margin-bottom: 20px; }
  .card { background: var(--card); border: 1px solid var(--border); border-radius: 10px; padding: 14px; }
  .card .label { color: var(--muted); font-size: 12px; margin-bottom: 6px; }
  .card .val { font-size: 22px; font-weight: 700; }
  .card .sub { color: var(--muted); font-size: 12px; margin-top: 4px; }
  .violations { background: rgba(239,68,68,.12); border: 1px solid var(--bad); border-radius: 10px; padding: 14px; margin-bottom: 20px; }
  .violations h2 { margin: 0 0 8px; font-size: 15px; color: var(--bad); }
  .violations ul { margin: 0; padding-left: 18px; font-size: 13px; }
  .controls { display: flex; gap: 12px; margin-bottom: 12px; align-items: center; }
  input[type="search"] { flex: 1; max-width: 420px; padding: 8px 12px; border-radius: 8px; border: 1px solid var(--border); background: var(--card); color: var(--text); font-size: 14px; }
  table { width: 100%; border-collapse: collapse; background: var(--card); border-radius: 10px; overflow: hidden; font-size: 13px; }
  th, td { padding: 9px 10px; border-bottom: 1px solid var(--border); text-align: left; }
  th { background: #0b1220; color: var(--muted); font-weight: 600; cursor: pointer; user-select: none; white-space: nowrap; }
  th:hover { color: var(--accent); }
  td.num, th.num { text-align: right; font-variant-numeric: tabular-nums; }
  tr:hover td { background: rgba(56,189,248,.06); }
  .warn { color: var(--bad); font-weight: 700; }
  .file { color: var(--muted); font-family: ui-monospace, monospace; font-size: 12px; }
  .fn { font-family: ui-monospace, monospace; }
</style>
</head>
<body>
  <h1>
    Halstead Complexity Report
    {{if .Passed}}<span class="badge ok">PASS</span>{{else}}<span class="badge bad">FAIL ({{len .Report.Violations}})</span>{{end}}
  </h1>

  <div class="grid">
    <div class="card"><div class="label">Files</div><div class="val">{{.Report.TotalFiles}}</div></div>
    <div class="card"><div class="label">Functions</div><div class="val">{{.Report.TotalFunctions}}</div></div>
    <div class="card"><div class="label">Avg Volume (V)</div><div class="val">{{printf "%.2f" .Report.AvgVolume}}</div></div>
    <div class="card"><div class="label">Max Volume (V)</div><div class="val">{{printf "%.2f" .Report.MaxVolume}}</div><div class="sub">limit: {{printf "%.0f" .MaxVolLimit}}</div></div>
    <div class="card"><div class="label">Max Difficulty (D)</div><div class="val">{{printf "%.2f" .Report.MaxDifficulty}}</div><div class="sub">limit: {{printf "%.0f" .MaxDiffLimit}}</div></div>
    <div class="card"><div class="label">Total Est. Bugs (B)</div><div class="val">{{printf "%.2f" .Report.TotalBugs}}</div><div class="sub">max/fn: {{printf "%.2f" .MaxBugsLimit}}</div></div>
  </div>

  {{if .Report.Violations}}
  <div class="violations">
    <h2>Threshold Violations</h2>
    <ul>{{range .Report.Violations}}<li>{{.}}</li>{{end}}</ul>
  </div>
  {{end}}

  <div class="controls">
    <input id="search" type="search" placeholder="Filter by function or file..." oninput="filterRows()">
    <span id="count" class="file"></span>
  </div>

  <table id="tbl">
    <thead>
      <tr>
        <th onclick="sortTable(0, false)">Function</th>
        <th onclick="sortTable(1, false)">File:Line</th>
        <th class="num" onclick="sortTable(2, true)">n1</th>
        <th class="num" onclick="sortTable(3, true)">n2</th>
        <th class="num" onclick="sortTable(4, true)">N1</th>
        <th class="num" onclick="sortTable(5, true)">N2</th>
        <th class="num" onclick="sortTable(6, true)">n</th>
        <th class="num" onclick="sortTable(7, true)">N</th>
        <th class="num" onclick="sortTable(8, true)">Volume</th>
        <th class="num" onclick="sortTable(9, true)">Difficulty</th>
        <th class="num" onclick="sortTable(10, true)">Effort</th>
        <th class="num" onclick="sortTable(11, true)">Time (s)</th>
        <th class="num" onclick="sortTable(12, true)">Bugs</th>
      </tr>
    </thead>
    <tbody>
      {{range .Report.Functions}}
      <tr>
        <td class="fn">{{.Function}}</td>
        <td class="file">{{.File}}:{{.Line}}</td>
        <td class="num">{{.DistinctOps}}</td>
        <td class="num">{{.DistinctOpnds}}</td>
        <td class="num">{{.TotalOps}}</td>
        <td class="num">{{.TotalOpnds}}</td>
        <td class="num">{{.Vocabulary}}</td>
        <td class="num">{{.Length}}</td>
        <td class="num{{if and (gt $.MaxVolLimit 0.0) (gt .Volume $.MaxVolLimit)}} warn{{end}}">{{printf "%.2f" .Volume}}</td>
        <td class="num{{if and (gt $.MaxDiffLimit 0.0) (gt .Difficulty $.MaxDiffLimit)}} warn{{end}}">{{printf "%.2f" .Difficulty}}</td>
        <td class="num">{{printf "%.1f" .Effort}}</td>
        <td class="num">{{printf "%.1f" .TimeSeconds}}</td>
        <td class="num{{if and (gt $.MaxBugsLimit 0.0) (gt .DeliveredBugs $.MaxBugsLimit)}} warn{{end}}">{{printf "%.4f" .DeliveredBugs}}</td>
      </tr>
      {{end}}
    </tbody>
  </table>

<script>
const tbody = document.querySelector('#tbl tbody');
const countEl = document.getElementById('count');
let sortCol = 8, sortAsc = false;
function filterRows() {
  const q = document.getElementById('search').value.toLowerCase();
  let visible = 0;
  for (const tr of tbody.rows) {
    const match = tr.cells[0].textContent.toLowerCase().includes(q) || tr.cells[1].textContent.toLowerCase().includes(q);
    tr.style.display = match ? '' : 'none';
    if (match) visible++;
  }
  countEl.textContent = visible + ' / ' + tbody.rows.length + ' functions';
}
function sortTable(col, numeric) {
  sortAsc = (sortCol === col) ? !sortAsc : !numeric;
  sortCol = col;
  const rows = Array.from(tbody.rows);
  rows.sort((a, b) => {
    const av = a.cells[col].textContent.trim();
    const bv = b.cells[col].textContent.trim();
    const cmp = numeric ? (parseFloat(av) - parseFloat(bv)) : av.localeCompare(bv);
    return sortAsc ? cmp : -cmp;
  });
  for (const r of rows) tbody.appendChild(r);
}
filterRows();
</script>
</body>
</html>
`

func writeHTMLReport(path string, rep Report, th thresholds) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmpl, err := template.New("halstead").Parse(halsteadHTMLTemplate)
	if err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	data := htmlReportData{
		Report:       rep,
		MaxVolLimit:  th.maxVolume,
		MaxDiffLimit: th.maxDifficulty,
		MaxBugsLimit: th.maxBugs,
		Passed:       len(rep.Violations) == 0,
	}
	return tmpl.Execute(f, data)
}
