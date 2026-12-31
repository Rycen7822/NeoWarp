package desktop_ui_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/core/sqliteinspect"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/dataview"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/egoist/mygo/ui"
)

func dataviewTestTokens(dark bool) kit.Tokens {
	var th theme.Theme = theme.Campbell()
	if !dark {
		th = theme.Light()
	}
	return kit.TokensFromTheme(th, config.FontSpec{}, config.FontSpec{})
}

func dataviewAssertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned reactive writes: %v", got)
	}
	if got := tt.StoreWrites(); len(got) > 0 {
		t.Errorf("store writes outside update: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static reactive effects: %v", got)
	}
}

func TestNoForbiddenImportsOrHardcodedColorsAST(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "desktop", "declarative", "dataview")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir dataview: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	forbiddenSubstrs := []string{
		"s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB(", "theme.RGBA{", ".Hex(",
	}
	forbiddenImports := []string{"webview", "webkit", "wails", "net/http", "os/exec"}
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		for _, bad := range forbiddenSubstrs {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains forbidden hardcoded color pattern %q", name, bad)
			}
		}
		if m := hexLiteral.FindString(src); m != "" {
			t.Errorf("%s contains hardcoded hex literal %q", name, m)
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range file.Imports {
			p := strings.ToLower(strings.Trim(imp.Path.Value, `"`))
			for _, bad := range forbiddenImports {
				if p == bad || strings.Contains(p, bad) {
					t.Errorf("%s imports forbidden package %s", name, imp.Path.Value)
				}
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				if x.Sel.Name == "WebView" || x.Sel.Name == "NewWebView" {
					t.Errorf("%s references forbidden symbol .%s", name, x.Sel.Name)
				}
			case *ast.CompositeLit:
				if sel, ok := x.Type.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "theme" && sel.Sel.Name == "RGBA" {
						t.Errorf("%s constructs hardcoded theme.RGBA literal", name)
					}
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("checked zero dataview source files")
	}
}

func makeSmallPNGBase64(t *testing.T) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 12, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 12; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestParseAndRenderJupyterNotebook(t *testing.T) {
	pngB64 := makeSmallPNGBase64(t)
	payload := map[string]any{
		"nbformat":       4,
		"nbformat_minor": 5,
		"metadata": map[string]any{
			"kernelspec": map[string]any{
				"display_name": "Python 3",
				"name":         "python3",
				"language":     "python",
			},
		},
		"cells": []any{
			map[string]any{
				"cell_type": "markdown",
				"source":    []string{"# Analysis\n", "Inline energy $E=mc^2$ and block:\n", "$$\\frac{a}{b}$$"},
			},
			map[string]any{
				"cell_type":       "code",
				"execution_count": 3,
				"source":          []string{"print('ok')\n"},
				"outputs": []any{
					map[string]any{
						"output_type": "stream",
						"name":        "stdout",
						"text":        []string{"\x1b[32mok\x1b[0m\n"},
					},
					map[string]any{
						"output_type": "display_data",
						"data": map[string]any{
							"image/png":        pngB64,
							"image/svg+xml":    `<svg width="60" height="30" viewBox="0 0 60 30"><rect width="60" height="30" fill="currentColor"/></svg>`,
							"application/json": map[string]any{"status": "ready", "count": 4},
							"text/html":        "<script>alert(1)</script><div>unsafe</div>",
						},
					},
					map[string]any{
						"output_type": "display_data",
						"data": map[string]any{
							"text/html": "<script>onlyHtml()</script>",
						},
					},
					map[string]any{
						"output_type": "error",
						"ename":       "ValueError",
						"evalue":      "bad input",
						"traceback":   []string{"\x1b[1;31mTraceback:\x1b[0m line 1"},
					},
				},
			},
			map[string]any{
				"cell_type": "raw",
				"source":    "raw metadata block",
			},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	nb, err := dataview.ParseNotebook(raw)
	if err != nil {
		t.Fatalf("ParseNotebook: %v", err)
	}
	if nb.KernelName != "Python 3" || len(nb.Cells) != 3 {
		t.Fatalf("unexpected notebook metadata: kernel=%q cells=%d", nb.KernelName, len(nb.Cells))
	}
	codeOuts := nb.Cells[1].Outputs
	if len(codeOuts) != 4 {
		t.Fatalf("len(outputs) = %d, want 4", len(codeOuts))
	}
	if codeOuts[0].Text != "ok\n" {
		t.Fatalf("ANSI not stripped from stream: %q", codeOuts[0].Text)
	}
	if len(codeOuts[1].PNG) == 0 || codeOuts[1].SVG == "" || !strings.Contains(codeOuts[1].JSON, `"status": "ready"`) || !codeOuts[1].SkippedHTML {
		t.Fatalf("unexpected display_data decode: %+v", codeOuts[1])
	}
	if codeOuts[3].Traceback[0] != "Traceback: line 1" {
		t.Fatalf("ANSI not stripped from traceback: %q", codeOuts[3].Traceback[0])
	}

	tt := ui.NewTester(func() {
		dataview.NotebookView(dataview.NotebookProps{
			Tokens:   dataviewTestTokens(true),
			Notebook: nb,
			Title:    "Experiment.ipynb",
		})
	}, 800, 900)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Experiment.ipynb") || !tt.HasText("Python 3") || !tt.HasText("In [3]:") {
		t.Fatal("expected notebook header, kernel badge, and execution prompt")
	}
	if !tt.HasText("ValueError: bad input") || !tt.HasText("HTML output omitted") {
		t.Fatal("expected error output and skipped-HTML notice")
	}
	dataviewAssertReactiveClean(t, tt)

	if _, err := dataview.ParseNotebook([]byte("{bad")); !errors.Is(err, dataview.ErrInvalidNotebook) {
		t.Fatalf("bad notebook err = %v, want ErrInvalidNotebook", err)
	}
}

func TestParseDelimitedAutoChartTabularViewAndExporters(t *testing.T) {
	csvSrc := "date,revenue,cost\n2026-01-01,120.5,80\n2026-01-02,150.0,90\n2026-01-03,180.25,95\n"
	data, err := dataview.ParseDelimited(csvSrc, 100)
	if err != nil {
		t.Fatalf("ParseDelimited CSV: %v", err)
	}
	if data.Delimiter != ',' || len(data.Headers) != 3 || len(data.Rows) != 3 {
		t.Fatalf("unexpected CSV parse: delim=%q headers=%v rows=%d", data.Delimiter, data.Headers, len(data.Rows))
	}

	spec, ok := dataview.InferAutoChartSpec("Daily Revenue", data)
	if !ok {
		t.Fatal("expected InferAutoChartSpec to succeed for date + numeric CSV")
	}
	if len(spec.Series) != 2 || spec.Series[0].Kind != chart.SeriesLine {
		t.Fatalf("expected 2 line series for date CSV, got len=%d kind=%q", len(spec.Series), spec.Series[0].Kind)
	}

	tsvSrc := "module\terrors\nparser\t4\nlayout\t12\nrender\t2\n"
	tsvData, err := dataview.ParseDelimited(tsvSrc, 10)
	if err != nil {
		t.Fatalf("ParseDelimited TSV: %v", err)
	}
	if tsvData.Delimiter != '\t' {
		t.Fatalf("expected tab delimiter, got %q", tsvData.Delimiter)
	}

	multiLineCSV := "name,note,score\r\"Alice\",\"line1\nline2;still;quoted\",95\r\"Bob\",\"ok\",88\r"
	mlData, err := dataview.ParseDelimited(multiLineCSV, 10)
	if err != nil {
		t.Fatalf("ParseDelimited multi-line CR CSV: %v", err)
	}
	if mlData.Delimiter != ',' || len(mlData.Headers) != 3 || len(mlData.Rows) != 2 || mlData.Rows[0][1] != "line1\nline2;still;quoted" {
		t.Fatalf("unexpected multi-line CSV parse: delim=%q headers=%v rows=%+v", mlData.Delimiter, mlData.Headers, mlData.Rows)
	}
	barSpec, ok := dataview.InferAutoChartSpec("Errors", tsvData)
	if !ok || barSpec.Series[0].Kind != chart.SeriesBar {
		t.Fatalf("expected Bar auto chart for categorical TSV, got ok=%v", ok)
	}

	var exportedCSV string
	tt := ui.NewTester(func() {
		dataview.TabularView(dataview.TabularProps{
			Tokens:        dataviewTestTokens(false),
			Title:         "Metrics",
			Data:          data,
			ShowAutoChart: true,
			OnExportCSV:   func(out string) { exportedCSV = out },
		})
	}, 820, 620)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Sort revenue"); err != nil {
		t.Fatalf("click sort header: %v", err)
	}
	if err := tt.Click("Auto Chart"); err != nil {
		t.Fatalf("click Auto Chart: %v", err)
	}
	if err := tt.Click("Table"); err != nil {
		t.Fatalf("click Table: %v", err)
	}
	if err := tt.Click("Export CSV"); err != nil {
		t.Fatalf("click Export CSV: %v", err)
	}
	if !strings.Contains(exportedCSV, "2026-01-03,180.25,95") {
		t.Fatalf("unexpected exported CSV: %s", exportedCSV)
	}
	dataviewAssertReactiveClean(t, tt)

	md := dataview.ExportTabularMarkdown(data)
	if !strings.Contains(md, "| date | revenue | cost |") || !strings.Contains(md, "---:") {
		t.Fatalf("unexpected Markdown table export:\n%s", md)
	}
	chartCSV := dataview.ExportChartCSV(spec)
	if !strings.Contains(chartCSV, "date,revenue,cost") || !strings.Contains(chartCSV, "2026-01-02,150,90") {
		t.Fatalf("unexpected ExportChartCSV:\n%s", chartCSV)
	}
	svgRaw := `<svg width="80" height="40" viewBox="0 0 80 40"><script>x()</script><rect width="80" height="40" fill="currentColor"/></svg>`
	svgBytes, err := dataview.ExportSVGBytes(svgRaw)
	if err != nil || strings.Contains(string(svgBytes), "<script") {
		t.Fatalf("ExportSVGBytes failed: err=%v out=%s", err, string(svgBytes))
	}
	pngBytes, err := dataview.ExportSVGPNG(svgRaw, color.Black)
	if err != nil || len(pngBytes) == 0 {
		t.Fatalf("ExportSVGPNG failed: err=%v len=%d", err, len(pngBytes))
	}
}

func TestInspectSQLiteReadOnlyAndView(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "sample.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	stmts := []string{
		`CREATE TABLE metrics (id INTEGER PRIMARY KEY, day TEXT NOT NULL, latency REAL);`,
		`INSERT INTO metrics (day, latency) VALUES ('2026-02-01', 14.2), ('2026-02-02', 11.8), ('2026-02-03', 16.5);`,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, body TEXT);`,
		`INSERT INTO notes (body) VALUES ('hello');`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			_ = db.Close()
			t.Fatalf("exec %q: %v", stmt, err)
		}
	}
	_ = db.Close()

	beforeInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db: %v", err)
	}

	rawSnap, err := sqliteinspect.Inspect(context.Background(), dbPath, "metrics", 2)
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if len(rawSnap.Tables) != 2 || rawSnap.ActiveTable != "metrics" || len(rawSnap.Schema) != 3 {
		t.Fatalf("unexpected sqlite snapshot: tables=%v active=%q schema=%d", rawSnap.Tables, rawSnap.ActiveTable, len(rawSnap.Schema))
	}
	if rawSnap.Data == nil || len(rawSnap.Data.Rows) != 2 || rawSnap.Data.TotalRows != 3 || !rawSnap.Data.Truncated {
		t.Fatalf("unexpected sqlite row cap: %+v", rawSnap.Data)
	}

	afterInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db after: %v", err)
	}
	if afterInfo.Size() != beforeInfo.Size() || !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatal("read-only Inspect must not modify database file")
	}

	if _, err := sqliteinspect.Inspect(context.Background(), dbPath, "nonexistent", 10); !errors.Is(err, sqliteinspect.ErrTableNotFound) {
		t.Fatalf("missing table err = %v, want ErrTableNotFound", err)
	}
	if _, err := sqliteinspect.Inspect(
		context.Background(),
		filepath.Join(t.TempDir(), "does_not_exist.db"),
		"",
		10,
	); !errors.Is(err, sqliteinspect.ErrInvalidPath) {
		t.Fatalf("missing path err = %v, want ErrInvalidPath", err)
	}

	snap := &dataview.SQLiteSnapshot{
		Path:        rawSnap.Path,
		Tables:      rawSnap.Tables,
		ActiveTable: rawSnap.ActiveTable,
		Data: &dataview.TabularData{
			Delimiter: ',',
			Headers:   rawSnap.Data.Headers,
			Rows:      rawSnap.Data.Rows,
			TotalRows: rawSnap.Data.TotalRows,
			Truncated: rawSnap.Data.Truncated,
		},
	}
	for _, col := range rawSnap.Schema {
		snap.Schema = append(snap.Schema, dataview.SQLiteColumn{
			Name:       col.Name,
			Type:       col.Type,
			NotNull:    col.NotNull,
			PrimaryKey: col.PrimaryKey,
		})
	}

	var pickedTable string
	tt := ui.NewTester(func() {
		dataview.SQLiteView(dataview.SQLiteProps{
			Tokens:        dataviewTestTokens(true),
			Snapshot:      snap,
			OnSelectTable: func(tbl string) { pickedTable = tbl },
		})
	}, 860, 680)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("SQLite · Read-Only") || !tt.HasText("metrics") {
		t.Fatal("expected SQLite read-only badge and active table")
	}
	if err := tt.Click("Table notes"); err != nil {
		t.Fatalf("click Table notes: %v", err)
	}
	if pickedTable != "notes" {
		t.Fatalf("pickedTable = %q, want notes", pickedTable)
	}
	dataviewAssertReactiveClean(t, tt)
}
