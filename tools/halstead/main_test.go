package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalyzeFile_HalsteadMetrics(t *testing.T) {
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "sample.go")
	src := `package sample

func Add(a, b int) int {
	if a < 0 {
		return b
	}
	return a + b
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write sample: %v", err)
	}

	fset := token.NewFileSet()
	metrics, err := analyzeFile(fset, srcPath)
	if err != nil {
		t.Fatalf("analyzeFile: %v", err)
	}
	if len(metrics) != 1 {
		t.Fatalf("expected 1 function, got %d", len(metrics))
	}
	m := metrics[0]
	if m.Function != "Add" {
		t.Fatalf("expected Add, got %s", m.Function)
	}
	if m.DistinctOps == 0 || m.DistinctOpnds == 0 || m.Volume <= 0 || m.Difficulty <= 0 {
		t.Fatalf("expected positive Halstead metrics, got %+v", m)
	}
	if m.Vocabulary != m.DistinctOps+m.DistinctOpnds {
		t.Fatalf("vocabulary mismatch: %d != %d + %d", m.Vocabulary, m.DistinctOps, m.DistinctOpnds)
	}
	if m.Length != m.TotalOps+m.TotalOpnds {
		t.Fatalf("length mismatch: %d != %d + %d", m.Length, m.TotalOps, m.TotalOpnds)
	}
}

func TestCheckThresholds(t *testing.T) {
	m := FunctionMetrics{
		File:          "foo.go",
		Line:          10,
		Function:      "Heavy",
		Volume:        4000,
		Difficulty:    70,
		DeliveredBugs: 1.5,
	}
	viols := checkThresholds(m, thresholds{maxVolume: 3500, maxDifficulty: 65, maxBugs: 1.2})
	if len(viols) != 3 {
		t.Fatalf("expected 3 violations, got %d: %v", len(viols), viols)
	}

	noViols := checkThresholds(m, thresholds{maxVolume: 5000, maxDifficulty: 80, maxBugs: 2.0})
	if len(noViols) != 0 {
		t.Fatalf("expected 0 violations, got %v", noViols)
	}
}

func TestShouldIncludeFile(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"a/b/svc.go", true},
		{"a/b/svc_test.go", false},
		{"a/b/svc.pb.go", false},
		{"a/b/svc.gen.go", false},
		{"a/b/readme.md", false},
	}
	for _, tc := range cases {
		if got := shouldIncludeFile(tc.path); got != tc.want {
			t.Errorf("shouldIncludeFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
	_ = parser.AllErrors
	_ = token.NewFileSet()
}

func TestWriteHTMLReport(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "halstead.html")
	rep := Report{
		TotalFiles:     1,
		TotalFunctions: 1,
		MaxVolume:      123.45,
		MaxDifficulty:  6.78,
		AvgVolume:      123.45,
		TotalBugs:      0.0411,
		Functions: []FunctionMetrics{
			{
				File:          "pkg/demo.go",
				Line:          12,
				Function:      "Demo",
				DistinctOps:   4,
				DistinctOpnds: 5,
				TotalOps:      10,
				TotalOpnds:    12,
				Vocabulary:    9,
				Length:        22,
				Volume:        123.45,
				Difficulty:    6.78,
				Effort:        836.99,
				TimeSeconds:   46.5,
				DeliveredBugs: 0.0411,
			},
		},
	}
	if err := writeHTMLReport(outPath, rep, thresholds{maxVolume: 3500, maxDifficulty: 30, maxBugs: 1.2}); err != nil {
		t.Fatalf("writeHTMLReport: %v", err)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "Halstead Complexity Report") || !strings.Contains(content, "Demo") || !strings.Contains(content, "PASS") {
		t.Fatalf("unexpected HTML output")
	}
}
