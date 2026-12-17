package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FunctionMetrics holds Halstead complexity metrics for a single Go function.
type FunctionMetrics struct {
	File          string  `json:"file"`
	Line          int     `json:"line"`
	Function      string  `json:"function"`
	DistinctOps   int     `json:"n1"`
	DistinctOpnds int     `json:"n2"`
	TotalOps      int     `json:"N1"`
	TotalOpnds    int     `json:"N2"`
	Vocabulary    int     `json:"vocabulary"`
	Length        int     `json:"length"`
	Volume        float64 `json:"volume"`
	Difficulty    float64 `json:"difficulty"`
	Effort        float64 `json:"effort"`
	TimeSeconds   float64 `json:"time_seconds"`
	DeliveredBugs float64 `json:"delivered_bugs"`
}

// Report represents the full Halstead analysis output.
type Report struct {
	TotalFiles     int               `json:"total_files"`
	TotalFunctions int               `json:"total_functions"`
	MaxVolume      float64           `json:"max_volume"`
	MaxDifficulty  float64           `json:"max_difficulty"`
	MaxBugs        float64           `json:"max_bugs"`
	AvgVolume      float64           `json:"avg_volume"`
	TotalBugs      float64           `json:"total_bugs"`
	Violations     []string          `json:"violations,omitempty"`
	Functions      []FunctionMetrics `json:"functions"`
}

type thresholds struct {
	maxVolume     float64
	maxDifficulty float64
	maxBugs       float64
}

type counter struct {
	ops   map[string]int
	opnds map[string]int
	n1    int
	n2    int
}

func newCounter() *counter {
	return &counter{
		ops:   make(map[string]int),
		opnds: make(map[string]int),
	}
}

func (c *counter) addOp(op string) {
	c.ops[op]++
	c.n1++
}

func (c *counter) addOpnd(opnd string) {
	c.opnds[opnd]++
	c.n2++
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fsFlags := flag.NewFlagSet("halstead", flag.ContinueOnError)
	maxVol := fsFlags.Float64("max-volume", 3500, "maximum allowed Halstead volume per function (0 disables)")
	maxDiff := fsFlags.Float64("max-difficulty", 30, "maximum allowed Halstead difficulty per function (0 disables)")
	maxBugs := fsFlags.Float64("max-bugs", 1.2, "maximum allowed Halstead delivered bugs per function (0 disables)")
	jsonOut := fsFlags.String("json", "", "path to write JSON report")
	htmlOut := fsFlags.String("html", "", "path to write standalone HTML report")
	topN := fsFlags.Int("top", 15, "number of top complex functions to print")
	if err := fsFlags.Parse(args); err != nil {
		return 2
	}

	roots := fsFlags.Args()
	if len(roots) == 0 {
		roots = []string{"."}
	}

	files, err := collectGoFiles(roots)
	if err != nil {
		fmt.Fprintf(os.Stderr, "halstead: collect files: %v\n", err)
		return 1
	}

	th := thresholds{maxVolume: *maxVol, maxDifficulty: *maxDiff, maxBugs: *maxBugs}
	rep, err := analyzeFiles(files, th)
	if err != nil {
		fmt.Fprintf(os.Stderr, "halstead: analyze: %v\n", err)
		return 1
	}

	printReport(rep, *topN)
	if *jsonOut != "" {
		if err := writeJSONReport(*jsonOut, rep); err != nil {
			fmt.Fprintf(os.Stderr, "halstead: write json: %v\n", err)
			return 1
		}
	}
	if *htmlOut != "" {
		if err := writeHTMLReport(*htmlOut, rep, th); err != nil {
			fmt.Fprintf(os.Stderr, "halstead: write html: %v\n", err)
			return 1
		}
	}

	if len(rep.Violations) > 0 {
		return 1
	}
	return 0
}

func collectGoFiles(roots []string) ([]string, error) {
	var files []string
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				if shouldSkipDir(path, d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if shouldIncludeFile(path) {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(files)
	return files, nil
}

func shouldSkipDir(path, name string) bool {
	if name == "vendor" || name == ".git" || name == "mocks" || name == "gen" {
		return true
	}
	slashed := filepath.ToSlash(path)
	return strings.Contains(slashed, "pkg/gen") || strings.Contains(slashed, "internal/mocks")
}

func shouldIncludeFile(path string) bool {
	if !strings.HasSuffix(path, ".go") {
		return false
	}
	if strings.HasSuffix(path, "_test.go") {
		return false
	}
	if strings.HasSuffix(path, ".pb.go") || strings.HasSuffix(path, ".gen.go") {
		return false
	}
	return true
}

func analyzeFiles(files []string, th thresholds) (Report, error) {
	fset := token.NewFileSet()
	var all []FunctionMetrics

	for _, file := range files {
		metrics, err := analyzeFile(fset, file)
		if err != nil {
			return Report{}, err
		}
		all = append(all, metrics...)
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].Volume > all[j].Volume
	})

	rep := buildReport(len(files), all, th)
	return rep, nil
}

func analyzeFile(fset *token.FileSet, path string) ([]FunctionMetrics, error) {
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	var results []FunctionMetrics
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		m := measureFunc(fset, path, fn)
		results = append(results, m)
	}
	return results, nil
}

func measureFunc(fset *token.FileSet, path string, fn *ast.FuncDecl) FunctionMetrics {
	c := newCounter()
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		inspectNode(c, n)
		return true
	})

	n1 := len(c.ops)
	n2 := len(c.opnds)
	vocab := n1 + n2
	length := c.n1 + c.n2

	var vol, diff, effort, timeSec, bugs float64
	if vocab > 1 {
		vol = float64(length) * math.Log2(float64(vocab))
	}
	if n2 > 0 {
		diff = (float64(n1) / 2.0) * (float64(c.n2) / float64(n2))
	}
	effort = diff * vol
	timeSec = effort / 18.0
	bugs = vol / 3000.0

	pos := fset.Position(fn.Pos())
	return FunctionMetrics{
		File:          filepath.ToSlash(path),
		Line:          pos.Line,
		Function:      formatFuncName(fn),
		DistinctOps:   n1,
		DistinctOpnds: n2,
		TotalOps:      c.n1,
		TotalOpnds:    c.n2,
		Vocabulary:    vocab,
		Length:        length,
		Volume:        round2(vol),
		Difficulty:    round2(diff),
		Effort:        round2(effort),
		TimeSeconds:   round2(timeSec),
		DeliveredBugs: round4(bugs),
	}
}

func formatFuncName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := exprName(fn.Recv.List[0].Type)
	return fmt.Sprintf("(%s).%s", recv, fn.Name.Name)
}

func exprName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + exprName(t.X)
	case *ast.IndexExpr:
		return exprName(t.X)
	default:
		return "recv"
	}
}

func inspectNode(c *counter, n ast.Node) {
	if inspectExprOp(c, n) || inspectLeaf(c, n) || inspectSimpleStmt(c, n) {
		return
	}
	inspectControlStmt(c, n)
}

func inspectExprOp(c *counter, n ast.Node) bool {
	switch x := n.(type) {
	case *ast.BinaryExpr:
		c.addOp(x.Op.String())
	case *ast.UnaryExpr:
		c.addOp("unary_" + x.Op.String())
	case *ast.CallExpr:
		c.addOp("()")
	case *ast.IndexExpr:
		c.addOp("[]")
	case *ast.SelectorExpr:
		c.addOp(".")
	case *ast.TypeAssertExpr:
		c.addOp(".(type)")
	case *ast.CompositeLit:
		c.addOp("{}")
	default:
		return false
	}
	return true
}

func inspectLeaf(c *counter, n ast.Node) bool {
	switch x := n.(type) {
	case *ast.Ident:
		if x.Name != "_" {
			c.addOpnd(x.Name)
		}
	case *ast.BasicLit:
		c.addOpnd(x.Value)
	default:
		return false
	}
	return true
}

func inspectSimpleStmt(c *counter, n ast.Node) bool {
	switch x := n.(type) {
	case *ast.AssignStmt:
		c.addOp(x.Tok.String())
	case *ast.IncDecStmt:
		c.addOp(x.Tok.String())
	case *ast.ReturnStmt:
		c.addOp("return")
	case *ast.BranchStmt:
		c.addOp(x.Tok.String())
	case *ast.DeferStmt:
		c.addOp("defer")
	case *ast.GoStmt:
		c.addOp("go")
	case *ast.SendStmt:
		c.addOp("<-")
	default:
		return false
	}
	return true
}

func inspectControlStmt(c *counter, n ast.Node) {
	switch n.(type) {
	case *ast.IfStmt:
		c.addOp("if")
	case *ast.ForStmt:
		c.addOp("for")
	case *ast.RangeStmt:
		c.addOp("range")
	case *ast.SwitchStmt:
		c.addOp("switch")
	case *ast.TypeSwitchStmt:
		c.addOp("type_switch")
	case *ast.SelectStmt:
		c.addOp("select")
	case *ast.CaseClause:
		c.addOp("case")
	}
}

func buildReport(fileCount int, funcs []FunctionMetrics, th thresholds) Report {
	rep := Report{
		TotalFiles:     fileCount,
		TotalFunctions: len(funcs),
		Functions:      funcs,
	}

	var sumVol float64
	for _, m := range funcs {
		sumVol += m.Volume
		rep.TotalBugs += m.DeliveredBugs
		if m.Volume > rep.MaxVolume {
			rep.MaxVolume = m.Volume
		}
		if m.Difficulty > rep.MaxDifficulty {
			rep.MaxDifficulty = m.Difficulty
		}
		if m.DeliveredBugs > rep.MaxBugs {
			rep.MaxBugs = m.DeliveredBugs
		}
		rep.Violations = append(rep.Violations, checkThresholds(m, th)...)
	}

	if len(funcs) > 0 {
		rep.AvgVolume = round2(sumVol / float64(len(funcs)))
	}
	rep.TotalBugs = round4(rep.TotalBugs)
	return rep
}

func checkThresholds(m FunctionMetrics, th thresholds) []string {
	var v []string
	loc := fmt.Sprintf("%s:%d %s", m.File, m.Line, m.Function)
	if th.maxVolume > 0 && m.Volume > th.maxVolume {
		v = append(v, fmt.Sprintf("%s: volume %.2f > %.2f", loc, m.Volume, th.maxVolume))
	}
	if th.maxDifficulty > 0 && m.Difficulty > th.maxDifficulty {
		v = append(v, fmt.Sprintf("%s: difficulty %.2f > %.2f", loc, m.Difficulty, th.maxDifficulty))
	}
	if th.maxBugs > 0 && m.DeliveredBugs > th.maxBugs {
		v = append(v, fmt.Sprintf("%s: delivered_bugs %.4f > %.4f", loc, m.DeliveredBugs, th.maxBugs))
	}
	return v
}

func printReport(rep Report, topN int) {
	fmt.Printf("Halstead Complexity: files=%d functions=%d avg_volume=%.2f max_volume=%.2f max_difficulty=%.2f total_bugs=%.4f\n",
		rep.TotalFiles, rep.TotalFunctions, rep.AvgVolume, rep.MaxVolume, rep.MaxDifficulty, rep.TotalBugs)

	limit := topN
	if limit > len(rep.Functions) {
		limit = len(rep.Functions)
	}
	if limit > 0 {
		fmt.Printf("Top %d functions by Halstead Volume:\n", limit)
		for i := 0; i < limit; i++ {
			m := rep.Functions[i]
			fmt.Printf("  %2d. %-55s V=%7.1f D=%5.1f E=%9.1f B=%.3f (%s:%d)\n",
				i+1, m.Function, m.Volume, m.Difficulty, m.Effort, m.DeliveredBugs, m.File, m.Line)
		}
	}

	for _, viol := range rep.Violations {
		fmt.Fprintf(os.Stderr, "HALSTEAD VIOLATION: %s\n", viol)
	}
}

func writeJSONReport(path string, rep Report) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}
