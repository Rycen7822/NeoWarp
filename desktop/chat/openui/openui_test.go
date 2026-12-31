package openui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	gotoken "go/token"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/openuilang"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/diagram"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
)

func TestOpenUIConformanceFixtures10(t *testing.T) {
	fixturesDir := filepath.Join("..", "..", "..", "references", "openui", "spec", "fixtures", "1.0")
	libPath := filepath.Join(fixturesDir, "library.json")
	libBytes, err := os.ReadFile(libPath)
	if err != nil {
		t.Skipf("openui 1.0 reference fixtures not present at %s: %v", libPath, err)
	}
	lib, err := ParseLibrarySpecJSON(libBytes)
	if err != nil {
		t.Fatalf("ParseLibrarySpecJSON: %v", err)
	}
	if fn, ok := lib.LookupFunction("Upper"); ok {
		fn.Fn = func(args map[string]any) (any, error) {
			s, ok := args["text"].(string)
			if !ok {
				return nil, errors.New("text must be string")
			}
			return strings.ToUpper(s), nil
		}
	} else {
		lib.RegisterFunction(&FunctionSpec{
			Name: "Upper",
			Params: []PropSpec{
				{Name: "text", Type: "string", Required: true},
			},
			Fn: func(args map[string]any) (any, error) {
				s, ok := args["text"].(string)
				if !ok {
					return nil, errors.New("text must be string")
				}
				return strings.ToUpper(s), nil
			},
		})
	}

	categories := []string{"grammar", "entry", "streaming", "evaluation", "state", "actions", "editing", "errors"}
	totalCases := 0
	for _, cat := range categories {
		catDir := filepath.Join(fixturesDir, cat)
		entries, err := os.ReadDir(catDir)
		if err != nil {
			t.Fatalf("readdir %s: %v", catDir, err)
		}
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			caseDir := filepath.Join(catDir, ent.Name())
			caseName := cat + "/" + ent.Name()
			totalCases++
			t.Run(caseName, func(t *testing.T) {
				runConformanceCase(t, lib, caseName, caseDir)
			})
		}
	}
	if totalCases == 0 {
		t.Fatal("discovered zero conformance fixtures")
	}
}

func runConformanceCase(t *testing.T, lib *LibrarySpec, caseName, caseDir string) {
	t.Helper()
	expectedPath := filepath.Join(caseDir, "expected.json")
	var expected map[string]any
	if rawExp, err := os.ReadFile(expectedPath); err == nil {
		if err := json.Unmarshal(rawExp, &expected); err != nil {
			t.Fatalf("unmarshal expected.json: %v", err)
		}
	}

	executed := false
	if rawVal, err := os.ReadFile(filepath.Join(caseDir, "validation.json")); err == nil {
		executed = true
		var vf struct {
			Cases []struct {
				Rules map[string]any `json:"rules"`
				Value any            `json:"value"`
				Valid bool           `json:"valid"`
			} `json:"cases"`
		}
		if err := json.Unmarshal(rawVal, &vf); err != nil {
			t.Fatalf("unmarshal validation.json: %v", err)
		}
		for i, c := range vf.Cases {
			got, _ := ValidateField(c.Rules, c.Value)
			if got != c.Valid {
				t.Errorf("validation case #%d rules=%v value=%#v: got %v want %v", i, c.Rules, c.Value, got, c.Valid)
			}
		}
	}

	var doc *Document
	if rawChunks, err := os.ReadFile(filepath.Join(caseDir, "chunks.json")); err == nil {
		executed = true
		var chunks []string
		if err := json.Unmarshal(rawChunks, &chunks); err != nil {
			t.Fatalf("unmarshal chunks.json: %v", err)
		}
		sp := NewStreamParser(lib)
		for _, ch := range chunks {
			sp.WriteChunk(ch)
		}
		streamDoc := sp.End()
		batchDoc := ParseBatch(lib, strings.Join(chunks, ""))
		if expected != nil {
			assertDocumentMatchesExpected(t, "stream", streamDoc, expected)
			assertDocumentMatchesExpected(t, "batch", batchDoc, expected)
		}
		streamSum := normalizeJSONValue(t, streamDoc.Summarize())
		batchSum := normalizeJSONValue(t, batchDoc.Summarize())
		if !reflect.DeepEqual(streamSum, batchSum) {
			t.Errorf("stream != batch summary:\nstream=%#v\nbatch=%#v", streamSum, batchSum)
		}
		doc = streamDoc
	} else if rawInput, err := os.ReadFile(filepath.Join(caseDir, "input.oui")); err == nil {
		executed = true
		source := string(rawInput)
		if rawPatch, perr := os.ReadFile(filepath.Join(caseDir, "patch.oui")); perr == nil {
			merged, _ := MergePatch(source, string(rawPatch))
			doc = ParseBatch(lib, merged)
		} else {
			doc = ParseBatch(lib, source)
		}
		if expected != nil {
			assertDocumentMatchesExpected(t, "batch", doc, expected)
		}
		if strings.HasSuffix(caseName, "010-roundtrip-tree") && doc.Root != nil {
			serialized := SerializeTree(doc.Root, lib, doc.StateDefaults)
			rtDoc := ParseBatch(lib, serialized)
			origRoot := normalizeJSONValue(t, summarizeValue(doc.Root))
			rtRoot := normalizeJSONValue(t, summarizeValue(rtDoc.Root))
			if !reflect.DeepEqual(origRoot, rtRoot) {
				t.Errorf("roundtrip root mismatch:\nserialized:\n%s\norig=%#v\nrt=%#v", serialized, origRoot, rtRoot)
			}
		}
	}
	if !executed {
		t.Fatalf("fixture %s contained neither chunks.json, input.oui, nor validation.json", caseName)
	}

	if rawInter, err := os.ReadFile(filepath.Join(caseDir, "interactions.json")); err == nil {
		if doc == nil {
			t.Fatal("interactions.json without parsed document")
		}
		runInteractionsCase(t, doc, rawInter)
	}
}

func assertDocumentMatchesExpected(t *testing.T, mode string, doc *Document, expected map[string]any) {
	t.Helper()
	got := normalizeJSONValue(t, doc.Summarize()).(map[string]any)

	if wantRoot, ok := expected["root"]; ok {
		gotRoot := got["root"]
		if !reflect.DeepEqual(gotRoot, wantRoot) {
			gotJSON, _ := json.MarshalIndent(gotRoot, "", "  ")
			wantJSON, _ := json.MarshalIndent(wantRoot, "", "  ")
			t.Errorf("[%s] root mismatch:\ngot:\n%s\nwant:\n%s", mode, gotJSON, wantJSON)
		}
	}

	if wantIncomplete, ok := expected["incomplete"].(bool); ok {
		if got["incomplete"] != wantIncomplete {
			t.Errorf("[%s] incomplete: got %v want %v", mode, got["incomplete"], wantIncomplete)
		}
	}

	if wantUnres, ok := expected["unresolved"]; ok {
		assertStringSetEqual(t, mode+" unresolved", toStringSlice(got["unresolved"]), toStringSlice(wantUnres))
	}

	if wantOrph, ok := expected["orphans"]; ok {
		assertStringSetEqual(t, mode+" orphans", toStringSlice(got["orphans"]), toStringSlice(wantOrph))
	}

	if wantErrs, ok := expected["errors"]; ok {
		assertErrorMultisetMatches(t, mode+" errors", doc.Errors, toMapSlice(wantErrs))
	}

	if wantErrObjs, ok := expected["errorObjects"]; ok {
		assertErrorObjectsMatch(t, mode+" errorObjects", doc.Errors, toMapSlice(wantErrObjs))
	}

	if wantState, ok := expected["state"]; ok {
		gotState := got["state"]
		if !reflect.DeepEqual(gotState, wantState) {
			t.Errorf("[%s] state mismatch:\ngot=%#v\nwant=%#v", mode, gotState, wantState)
		}
	}

	if wantStmts, ok := expected["statements"]; ok {
		wantNames := toStringSlice(wantStmts)
		if !reflect.DeepEqual(doc.Order, wantNames) {
			t.Errorf("[%s] statements mismatch:\ngot=%v\nwant=%v", mode, doc.Order, wantNames)
		}
	}
}

func assertStringSetEqual(t *testing.T, label string, got, want []string) {
	t.Helper()
	g := slices.Clone(got)
	w := slices.Clone(want)
	slices.Sort(g)
	slices.Sort(w)
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s mismatch: got=%v want=%v", label, g, w)
	}
}

func assertErrorMultisetMatches(t *testing.T, label string, got []Diagnostic, want []map[string]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s count mismatch: got %d (%+v), want %d (%v)", label, len(got), got, len(want), want)
		return
	}
	used := make([]bool, len(got))
	for _, w := range want {
		wCode, _ := w["code"].(string)
		wStmt, hasStmt := w["statementId"].(string)
		matched := false
		for i, g := range got {
			if used[i] {
				continue
			}
			if g.Code != wCode {
				continue
			}
			if hasStmt && g.StatementID != wStmt {
				continue
			}
			used[i] = true
			matched = true
			break
		}
		if !matched {
			t.Errorf("%s missing expected error %v in got=%+v", label, w, got)
		}
	}
}

func assertErrorObjectsMatch(t *testing.T, label string, got []Diagnostic, want []map[string]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s count mismatch: got %d (%+v), want %d (%v)", label, len(got), got, len(want), want)
		return
	}
	used := make([]bool, len(got))
	for _, w := range want {
		matched := false
		for i, g := range got {
			if used[i] {
				continue
			}
			if diagMatchesPartial(g, w) {
				used[i] = true
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("%s missing expected errorObject %v in got=%+v", label, w, got)
		}
	}
}

func diagMatchesPartial(g Diagnostic, w map[string]any) bool {
	for k, wv := range w {
		ws, _ := wv.(string)
		switch k {
		case "source":
			if g.Source != ws {
				return false
			}
		case "code":
			if g.Code != ws {
				return false
			}
		case "statementId":
			if g.StatementID != ws {
				return false
			}
		case "component":
			if g.Component != ws {
				return false
			}
		case "path":
			if g.Path != ws {
				return false
			}
		case "toolName":
			if g.ToolName != ws {
				return false
			}
		case "severity":
			if g.Severity != ws {
				return false
			}
		}
	}
	return true
}

func runInteractionsCase(t *testing.T, doc *Document, raw []byte) {
	t.Helper()
	var spec struct {
		Interactions []map[string]any `json:"interactions"`
		Expected     struct {
			Events    []map[string]any `json:"events"`
			State     map[string]any   `json:"state"`
			ToolCalls []map[string]any `json:"toolCalls"`
		} `json:"expected"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatalf("unmarshal interactions.json: %v", err)
	}

	toolResults := make(map[string]any)
	for _, inter := range spec.Interactions {
		if toolName, ok := inter["tool"].(string); ok {
			toolResults[toolName] = inter["result"]
		}
	}

	calls := []ToolCallRecord{}
	rt := NewRuntime(func(tool string, args map[string]any) (any, error) {
		res, ok := toolResults[tool]
		if !ok {
			return nil, errors.New("tool not found: " + tool)
		}
		rec := ToolCallRecord{Tool: tool, Args: args}
		if len(calls) == 0 || calls[len(calls)-1].Tool != rec.Tool || !reflect.DeepEqual(calls[len(calls)-1].Args, rec.Args) {
			calls = append(calls, rec)
		}
		return res, nil
	})
	rt.SyncDocument(doc)

	var events []ActionEvent
	onEvent := func(ev ActionEvent) {
		events = append(events, ev)
	}

	for _, inter := range spec.Interactions {
		if pair, ok := inter["type"].([]any); ok && len(pair) == 2 {
			stmtID, _ := pair[0].(string)
			text, _ := pair[1].(string)
			liveDoc := rt.EvaluateCurrent()
			node, formName := findNodeByStatementID(liveDoc.Root, stmtID, "")
			if node == nil {
				t.Fatalf("type target %q not found in tree", stmtID)
			}
			fieldName := propString(node, "name")
			compType := strings.ToLower(node.Type)
			rt.SetFormField(formName, fieldName, text, compType)
			if br, ok := node.Props["value"].(BindingRef); ok {
				rt.SetState(br.Var, text)
			}
		}
		if stmtID, ok := inter["click"].(string); ok {
			liveDoc := rt.EvaluateCurrent()
			node, formName := findNodeByStatementID(liveDoc.Root, stmtID, "")
			if node == nil {
				t.Fatalf("click target %q not found in tree", stmtID)
			}
			if plan, ok := node.Props["action"].(*ActionPlan); ok {
				rt.DispatchAction(plan, formName, onEvent)
			} else if plan, ok := node.Props["share"].(*ActionPlan); ok {
				rt.DispatchAction(plan, formName, onEvent)
			} else {
				rt.DispatchAction(&ActionPlan{
					Actions: []ActionStep{{Action: "ToAssistant", Args: []any{propString(node, "label")}}},
				}, formName, onEvent)
			}
		}
	}

	if spec.Expected.Events != nil {
		if len(events) != len(spec.Expected.Events) {
			t.Errorf("events count mismatch: got %d (%+v), want %d (%+v)", len(events), events, len(spec.Expected.Events), spec.Expected.Events)
		} else {
			for i, wantEv := range spec.Expected.Events {
				gotMap := normalizeJSONValue(t, events[i]).(map[string]any)
				for k, wv := range wantEv {
					gv, exists := gotMap[k]
					if wv == nil {
						if exists && gv != nil && gv != "" {
							t.Errorf("event[%d].%s: got %#v want nil/absent", i, k, gv)
						}
						continue
					}
					if !reflect.DeepEqual(gv, wv) {
						t.Errorf("event[%d].%s mismatch:\ngot=%#v\nwant=%#v", i, k, gv, wv)
					}
				}
			}
		}
	}

	if spec.Expected.State != nil {
		gotState := normalizeJSONValue(t, rt.StateSnapshot()).(map[string]any)
		if !reflect.DeepEqual(gotState, spec.Expected.State) {
			t.Errorf("interaction state mismatch:\ngot=%#v\nwant=%#v", gotState, spec.Expected.State)
		}
	}

	if spec.Expected.ToolCalls != nil {
		gotCalls := normalizeJSONValue(t, calls)
		wantCalls := normalizeJSONValue(t, spec.Expected.ToolCalls)
		if !reflect.DeepEqual(gotCalls, wantCalls) {
			t.Errorf("toolCalls mismatch:\ngot=%#v\nwant=%#v", gotCalls, wantCalls)
		}
	}
}

func findNodeByStatementID(node *ComponentNode, stmtID, formName string) (*ComponentNode, string) {
	if node == nil {
		return nil, ""
	}
	if node.StatementID == stmtID {
		return node, formName
	}
	nextForm := formName
	if node.Type == "Form" {
		nextForm = propString(node, "name")
	}
	for _, v := range node.Props {
		switch x := v.(type) {
		case *ComponentNode:
			if found, fn := findNodeByStatementID(x, stmtID, nextForm); found != nil {
				return found, fn
			}
		case []any:
			for _, el := range x {
				if cn, ok := el.(*ComponentNode); ok {
					if found, fn := findNodeByStatementID(cn, stmtID, nextForm); found != nil {
						return found, fn
					}
				}
			}
		}
	}
	return nil, ""
}

func normalizeJSONValue(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("json unmarshal: %v", err)
	}
	return out
}

func toStringSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, el := range arr {
		if s, ok := el.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func toMapSlice(v any) []map[string]any {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, el := range arr {
		if m, ok := el.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func TestOpenUIGrammarEvalBuiltinsAndEditing(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		"```openui",
		"$filter = \"open\"",
		"rows = [{name: \"Alpha\", status: \"open\", cost: 10.4}, " +
			"{name: \"Beta\", status: \"closed\", cost: 25.6}, " +
			"{name: \"Gamma\", status: \"open\", cost: 15.2}]",
		"filtered = @Filter(rows, \"status\", \"==\", $filter)",
		"sorted = @Sort(filtered, \"cost\", \"desc\")",
		"root = Stack([title, metric, tbl])",
		"title = Heading(\"Tickets: \" + @Count(sorted), 2)",
		"metric = Stat(\"Total Cost\", @Round(@Sum(sorted.cost), 1), \"+12%\")",
		"tbl = Table([Col(\"Name\", sorted.name), Col(\"Cost\", sorted.cost)])",
		"```",
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", doc.Errors)
	}
	if doc.Root == nil || doc.Root.Type != "Stack" {
		t.Fatalf("expected Stack root, got %+v", doc.Root)
	}
	children := toNodeSlice(doc.Root.Props["children"])
	if len(children) != 3 {
		t.Fatalf("expected 3 children, got %d", len(children))
	}
	if got := propString(children[0], "text"); got != "Tickets: 2" {
		t.Fatalf("title got %q want %q", got, "Tickets: 2")
	}
	if got := children[1].Props["value"]; got != 25.6 {
		t.Fatalf("metric value got %#v want 25.6", got)
	}

	patched, _ := MergePatch(src, "root = Stack([title, metric])\ntbl = null\n")
	patchedDoc := ParseBatch(lib, patched)
	if slices.Contains(patchedDoc.Order, "tbl") {
		t.Fatalf("expected deleted statement tbl removed from order: %v", patchedDoc.Order)
	}
	if len(toNodeSlice(patchedDoc.Root.Props["children"])) != 2 {
		t.Fatalf("expected 2 children after patch")
	}

	checks := []struct {
		rules map[string]any
		val   any
		want  bool
	}{
		{map[string]any{"required": true}, "", false},
		{map[string]any{"email": true}, "dev@neowarp.dev", true},
		{map[string]any{"email": true}, "bad email", false},
		{map[string]any{"url": true}, "https://example.com/a", true},
		{map[string]any{"url": true}, "not-a-url", false},
		{map[string]any{"numeric": true}, "42px", true},
		{map[string]any{"minLength": float64(3), "maxLength": float64(5)}, "abcd", true},
		{map[string]any{"min": float64(2), "max": float64(10)}, float64(11), false},
		{map[string]any{"pattern": "^[A-Z]{2}\\d+$"}, "NW42", true},
	}
	for i, c := range checks {
		if ok, _ := ValidateField(c.rules, c.val); ok != c.want {
			t.Errorf("ValidateField[%d] got %v want %v", i, ok, c.want)
		}
	}
}

func TestOpenUIStreamParserPartialAndReconcile(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	chunks := []string{
		"Intro text\n```openui\nroot = Stack([hdr",
		", body])\nhdr = Header(\"Live\", \"Streaming\")\n",
		"body = Text(\"hello \\",
		"\"world\\\"\")\n```\n",
	}
	sp := NewStreamParser(lib)
	mid := sp.WriteChunk(chunks[0])
	if !mid.Incomplete {
		t.Fatalf("expected mid-stream snapshot to be incomplete")
	}
	if mid.Root == nil || mid.Root.Type != "Stack" {
		t.Fatalf("expected partial Stack root while streaming, got %+v", mid.Root)
	}
	for _, ch := range chunks[1:] {
		sp.WriteChunk(ch)
	}
	streamDoc := sp.End()
	batchDoc := ParseBatch(lib, strings.Join(chunks, ""))
	if !reflect.DeepEqual(normalizeJSONValue(t, streamDoc.Summarize()), normalizeJSONValue(t, batchDoc.Summarize())) {
		t.Fatalf("stream and batch outputs diverged")
	}

	deep := "root = Text(" + strings.Repeat("(", 200) + "\"ok\"" + strings.Repeat(")", 200) + ")"
	if _, ok := ParseStatement(deep); ok {
		t.Fatalf("expected deeply nested statement beyond maxParseDepth to fail safely")
	}
}

func TestOpenUINativeMyGoRendererAndReactiveState(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		"$query = \"\"",
		"$tab = \"overview\"",
		"$agree = false",
		"$open = true",
		"root = Stack([hdr, form, acts, status, branch, tabs, coll, alert, badge, stat, tbl, lst, code, diff, chart])",
		"hdr = Header(\"Dashboard\", \"Native MyGo\")",
		"form = Form(\"searchForm\", [FormControl(\"Filter\", qInput), notes, picker, agreeBox, toggleBox])",
		"qInput = Input(\"query\", \"Search...\", $query, {minLength: 2})",
		"notes = TextArea(\"notes\", \"Notes\", \"\")",
		"picker = Select(\"tier\", [SelectItem(\"free\", \"Free\"), SelectItem(\"pro\", \"Pro\")], \"pro\")",
		"agreeBox = Checkbox(\"agree\", \"Accept\", $agree)",
		"toggleBox = Toggle(\"live\", \"Live Mode\", $agree)",
		"status = Text(\"Searching for: \" + $query)",
		"branch = $query != \"\" ? Card(\"Match\", [Text(\"Hit: \" + $query)]) : Text(\"Idle\")",
		"tabs = Tabs([TabItem(\"overview\", \"Overview\", [Markdown(\"**Bold** text\")]), TabItem(\"raw\", \"Raw\", [Text(\"Raw tab\")])], $tab)",
		"coll = Collapsible(\"Details\", [Divider(\"Section\"), Heading(\"Sub\", 3)], $open)",
		"alert = Alert(\"Notice\", \"Ready\", \"success\")",
		"badge = Badge(\"v1\", \"accent\")",
		"stat = KPI(\"Throughput\", 99, \"+5%\")",
		"tbl = Table([Col(\"Service\", [\"API\", \"DB\"]), Col(\"Latency\", [12, 4])])",
		"lst = List([\"Item A\", \"Item B\"])",
		"code = Code(\"fmt.Println(1)\", \"go\")",
		"diff = Diff(\"main.go\", \"--- a/main.go\\n+++ b/main.go\\n@@ -1,1 +1,1 @@\\n-old\\n+new\\n\")",
		"chart = BarChart([\"Mon\", \"Tue\"], [Series(\"Load\", [40, 75])], \"CPU\")",
		"acts = Buttons([sendBtn, urlBtn, resetBtn])",
		"sendBtn = Button(\"Ask\", Action([@ToAssistant(\"Query \" + $query)]), \"primary\")",
		"urlBtn = Button(\"Docs\", Action([@OpenUrl(\"https://example.com\")]))",
		"resetBtn = Button(\"Reset\", Action([@Reset($query)]), \"danger\")",
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", doc.Errors)
	}

	rt := NewRuntime(nil)
	var events []ActionEvent

	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	tokens := kit.ResolveTokens(kit.Tokens{
		Palette: pal,
		Ruler:   theme.DefaultLayoutRuler(),
	})

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  tokens,
			Doc:     doc,
			Runtime: rt,
			OnAction: func(ev ActionEvent) {
				events = append(events, ev)
			},
		})
	}, 960, 1400)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Idle") {
		t.Fatalf("expected Idle branch initially, texts=%v", tt.Texts())
	}

	if err := tt.Focus("query"); err != nil {
		t.Fatalf("focus query input: %v", err)
	}
	tt.Type("a")
	tt.Frame()
	if !tt.Focused("query") {
		t.Fatal("Input lost focus on $state edit (remounted instead of fine-grained signal update)")
	}
	tt.Type("lpha")
	tt.Frame()
	if !tt.Focused("query") {
		t.Fatal("Input lost focus on second $state edit")
	}
	if got := rt.GetState("$query"); got != "alpha" {
		t.Fatalf("expected $query == alpha, got %#v", got)
	}
	if !tt.HasText("Searching for: alpha") || !tt.HasText("Hit: alpha") {
		t.Fatalf("expected reactive text and conditional branch updated, texts=%v", tt.Texts())
	}

	if err := tt.Click("Ask"); err != nil {
		t.Fatalf("click Ask: %v", err)
	}
	if err := tt.Click("Docs"); err != nil {
		t.Fatalf("click Docs: %v", err)
	}
	tt.Frame()
	if len(events) != 2 {
		t.Fatalf("expected 2 typed ActionEvents, got %d (%+v)", len(events), events)
	}
	if events[0].Type != "continue_conversation" || events[0].HumanFriendlyMessage != "Query alpha" {
		t.Fatalf("unexpected first event: %+v", events[0])
	}
	if events[1].Type != "open_url" || events[1].Params["url"] != "https://example.com" {
		t.Fatalf("unexpected second event: %+v", events[1])
	}

	if err := tt.Focus("query"); err != nil {
		t.Fatalf("refocus query: %v", err)
	}
	rt.ResetState("$query")
	tt.Frame()
	if got := rt.GetState("$query"); got != "" {
		t.Fatalf("expected $query reset to empty string, got %#v", got)
	}
	if !tt.Focused("query") {
		t.Fatal("Input lost focus on @Reset($query)")
	}
	if !tt.HasText("Idle") {
		t.Fatalf("expected Idle branch restored after reset, texts=%v", tt.Texts())
	}

	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUIEachButtonActionsAndFailedQueryNoSpam(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	tokens := kit.ResolveTokens(kit.Tokens{
		Palette: pal,
		Ruler:   theme.DefaultLayoutRuler(),
	})

	eachSrc := strings.Join([]string{
		"$picked = 0",
		"$tag = \"init\"",
		"rows = [{id: 1, label: \"Alpha\"}, {id: 2, label: \"Beta\"}]",
		"root = Stack([tagText, items])",
		"tagText = Text(\"Picked: \" + $picked)",
		"items = Stack(@Each(rows, \"row\", Row([Text(row.label + \": \" + $tag), " +
			"Button(\"Pick \" + row.label, Action([@Set($picked, row.id), " +
			"@ToAssistant(\"Pick \" + row.label + \" [\" + $tag + \"]\")])), " +
			"Button(\"Plain \" + row.label)])))",
	}, "\n")
	eachDoc := ParseBatch(lib, eachSrc)
	if len(eachDoc.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", eachDoc.Errors)
	}
	rtEach := NewRuntime(nil)
	var events []ActionEvent
	ttEach := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  tokens,
			Doc:     eachDoc,
			Runtime: rtEach,
			OnAction: func(ev ActionEvent) {
				events = append(events, ev)
			},
		})
	}, 960, 800)
	defer ttEach.Close()
	ttEach.Frame()

	rtEach.SetState("$tag", "live")
	ttEach.Frame()
	if !ttEach.HasText("Beta: live") {
		t.Fatalf("expected reactive @Each row text updated with loop local + live state, texts=%v", ttEach.Texts())
	}
	if err := ttEach.Click("Pick Beta"); err != nil {
		t.Fatalf("click Pick Beta: %v", err)
	}
	if err := ttEach.Click("Plain Beta"); err != nil {
		t.Fatalf("click Plain Beta: %v", err)
	}
	ttEach.Frame()

	if got := rtEach.GetState("$picked"); got != float64(2) {
		t.Fatalf("expected $picked == 2 from @Each button @Set, got %#v", got)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events from @Each buttons, got %d (%+v)", len(events), events)
	}
	if events[0].HumanFriendlyMessage != "Pick Beta [live]" {
		t.Fatalf("expected @Each @ToAssistant with loop local + live $tag, got %q", events[0].HumanFriendlyMessage)
	}
	if events[1].HumanFriendlyMessage != "Plain Beta" {
		t.Fatalf("expected @Each fallback button label preserved, got %q", events[1].HumanFriendlyMessage)
	}
	assertOpenUIReactiveClean(t, ttEach)

	querySrc := strings.Join([]string{
		"$filter = \"open\"",
		"$other = \"a\"",
		"q = Query(\"badTool\", {filter: $filter}, [])",
		"root = Stack([Text($other), Button(\"Retry\", Action([@Run(q)]))])",
	}, "\n")
	queryDoc := ParseBatch(lib, querySrc)
	if len(queryDoc.Errors) != 0 {
		t.Fatalf("unexpected query parse errors: %+v", queryDoc.Errors)
	}
	var queryMu sync.Mutex
	var callCount int
	var lastFilter string
	getQueryStats := func() (int, string) {
		queryMu.Lock()
		defer queryMu.Unlock()
		return callCount, lastFilter
	}
	rtQuery := NewRuntime(func(tool string, args map[string]any) (any, error) {
		queryMu.Lock()
		callCount++
		lastFilter, _ = args["filter"].(string)
		queryMu.Unlock()
		return nil, errors.New("upstream unavailable")
	})
	rtQuery.SyncDocument(queryDoc)
	if calls, _ := getQueryStats(); calls != 1 {
		t.Fatalf("expected 1 initial failing query call, got %d", calls)
	}

	ttQuery := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  tokens,
			Doc:     queryDoc,
			Runtime: rtQuery,
		})
	}, 640, 400)
	defer ttQuery.Close()
	ttQuery.Frame()
	if calls, _ := getQueryStats(); calls != 1 {
		t.Fatalf("failed query re-ran on mount: got %d calls, want 1", calls)
	}

	rtQuery.SetState("$other", "b")
	rtQuery.SetState("$other", "c")
	ttQuery.Frame()
	if calls, _ := getQueryStats(); calls != 1 {
		t.Fatalf("failed query spammed on unrelated $state updates: got %d calls, want 1", calls)
	}

	waitCalls := func(want int) (int, string) {
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			ttQuery.Frame()
			c, f := getQueryStats()
			if c >= want {
				return c, f
			}
			time.Sleep(5 * time.Millisecond)
		}
		return getQueryStats()
	}

	rtQuery.SetState("$filter", "closed")
	if calls, filt := waitCalls(2); calls != 2 || filt != "closed" {
		t.Fatalf("expected failed query to re-run once on arg change: calls=%d filter=%q", calls, filt)
	}

	if err := ttQuery.Click("Retry"); err != nil {
		t.Fatalf("click Retry: %v", err)
	}
	if calls, _ := waitCalls(3); calls != 3 {
		t.Fatalf("expected explicit @Run(q) to retry failed query once: got %d calls, want 3", calls)
	}
	assertOpenUIReactiveClean(t, ttQuery)
}

func assertOpenUIReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked signal reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned writes during render/effect: %v", got)
	}
	if got := tt.StoreWrites(); len(got) > 0 {
		t.Errorf("store writes during render/effect: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static effects detected: %v", got)
	}
}

func TestOpenUIZeroWebViewAndNoHardcodedColorsAST(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	fset := gotoken.NewFileSet()
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(raw)
		var codeLines []string
		for _, line := range strings.Split(src, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			codeLines = append(codeLines, line)
		}
		codeOnly := strings.Join(codeLines, "\n")
		for _, forbidden := range []string{"webview", "WebView", "wails", "s.RGB(", "s.RGBA(", ".Hex("} {
			if strings.Contains(codeOnly, forbidden) {
				t.Errorf("%s contains forbidden token %q", name, forbidden)
			}
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(strings.ToLower(path), "webview") || strings.Contains(path, "os/exec") || strings.Contains(path, "net/http") {
				t.Errorf("%s imports forbidden package %q", name, path)
			}
		}
	}
}

func TestOpenUISecurityAndParserEvalHardening(t *testing.T) {
	lib := DefaultNeoWarpLibrary()

	deepTernary := "root = Text(" + strings.Repeat("true ? ", 200) + "\"ok\"" + strings.Repeat(" : \"no\"", 200) + ")"
	if _, ok := ParseStatement(deepTernary); ok {
		t.Fatal("expected deeply nested ternary beyond maxParseDepth to fail safely")
	}
	deepUnary := "root = Text(" + strings.Repeat("!", 250) + "true)"
	if _, ok := ParseStatement(deepUnary); ok {
		t.Fatal("expected deeply nested unary beyond maxParseDepth to fail safely")
	}

	var deepExpr Expr = &LiteralExpr{Value: "leaf"}
	for range 200 {
		deepExpr = &UnaryExpr{Op: "!", Operand: deepExpr}
	}
	_ = openuilang.CollectExprRefs(deepExpr)
	_ = collectReactiveDeps(&Document{}, deepExpr)

	deepMap := map[string]any{"v": "leaf"}
	for range 200 {
		deepMap = map[string]any{"child": deepMap}
	}
	if got := serializeValue(deepMap, lib); got == "" {
		t.Fatal("expected bounded serializeValue output")
	}
	_ = summarizeValue(deepMap)

	var dagLines []string
	dagLines = append(dagLines, "s0 = Text(\"leaf\")")
	for i := 1; i <= 32; i++ {
		prev := fmt.Sprintf("s%d", i-1)
		dagLines = append(dagLines, fmt.Sprintf("s%d = Stack([%s, %s])", i, prev, prev))
	}
	dagLines = append(dagLines, "root = s32")
	start := time.Now()
	dagDoc := ParseBatch(lib, strings.Join(dagLines, "\n"))
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("diamond DAG evaluation took too long: %v", elapsed)
	}
	if dagDoc.Root == nil {
		t.Fatal("expected diamond DAG root evaluated with memoization")
	}

	arr120 := make([]string, 120)
	for i := range arr120 {
		arr120[i] = fmt.Sprintf("%d", i)
	}
	arrLit := "[" + strings.Join(arr120, ", ") + "]"
	nestedEachSrc := strings.Join([]string{
		"items = " + arrLit,
		"root = Stack(@Each(items, \"x\", Stack(@Each(items, \"y\", Text(x + y)))))",
	}, "\n")
	eachDoc := ParseBatch(lib, nestedEachSrc)
	hasBudgetErr := false
	for _, d := range eachDoc.Errors {
		if d.Code == "eval-budget-exceeded" || d.Code == "each-budget-exceeded" {
			hasBudgetErr = true
			break
		}
	}
	if !hasBudgetErr {
		t.Fatalf("expected nested @Each DoS to trip budget error, got errors=%+v", eachDoc.Errors)
	}

	splitSrc := strings.Join([]string{
		"$x = true",
		"$y = false",
		"a = $x ? $y ? \"one\" : \"two\" : \"three\"",
		"b = Text(a)",
		"root = Stack([b])",
	}, "\n")
	chunks, pending := SplitStatements(splitSrc, true)
	if pending != "" || len(chunks) != 5 {
		t.Fatalf("expected 5 split statements and empty pending, got len=%d pending=%q chunks=%v",
			len(chunks), pending, chunks)
	}
	splitDoc := ParseBatch(lib, splitSrc)
	if splitDoc.Root == nil || len(splitDoc.Errors) != 0 {
		t.Fatalf("expected nested then-branch ternary doc valid, errors=%+v", splitDoc.Errors)
	}

	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	tokens := kit.ResolveTokens(kit.Tokens{Palette: pal, Ruler: theme.DefaultLayoutRuler()})
	streamSrcSig := ui.NewSignal("$title = \"Hel\"\nroot = Text($title)\n")
	streamRT := NewRuntime(nil)
	ttStream := ui.NewTester(func() {
		ui.Dynamic(func() {
			sp := NewStreamParser(lib)
			doc := sp.WriteChunk(streamSrcSig.Get())
			RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: streamRT})
		})
	}, 640, 320)
	defer ttStream.Close()
	ttStream.Frame()
	if !ttStream.HasText("Hel") {
		t.Fatalf("expected initial streamed default Hel, texts=%v", ttStream.Texts())
	}
	streamSrcSig.Set("$title = \"Hello World\"\nroot = Text($title)\n")
	ttStream.Frame()
	if !ttStream.HasText("Hello World") {
		t.Fatalf("expected converged final $title default Hello World, texts=%v", ttStream.Texts())
	}
	assertOpenUIReactiveClean(t, ttStream)

	var urlEvents []ActionEvent
	rtAction := NewRuntime(nil)
	actionDoc := ParseBatch(lib, strings.Join([]string{
		"$val = \"init\"",
		"root = Text(\"ok\")",
	}, "\n"))
	rtAction.SyncDocument(actionDoc)
	rtAction.DispatchAction(&ActionPlan{
		Actions: []ActionStep{
			{Action: "OpenUrl", Args: []any{"javascript:alert(1)"}},
			{Action: "OpenUrl", Args: []any{"file:///C:/Windows/cmd.exe"}},
			{Action: "OpenUrl", Args: []any{"ms-msdt:/id"}},
			{Action: "OpenUrl", Args: []any{"https://neowarp.dev/docs"}},
			{Action: "Set", Args: []any{"$val", omitted}},
		},
	}, "", func(ev ActionEvent) {
		urlEvents = append(urlEvents, ev)
	})
	if len(urlEvents) != 1 || urlEvents[0].Params["url"] != "https://neowarp.dev/docs" {
		t.Fatalf("expected only https OpenUrl event emitted, got %+v", urlEvents)
	}
	if got := rtAction.GetState("$val"); got != nil {
		t.Fatalf("expected @Set with omitted normalized to nil, got %#v", got)
	}
}

func TestRuntimeSyncDocumentDoesNotDeadlockMountedSignal(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	doc1 := ParseBatch(lib, "$x = \"v1\"\n$y = \"init\"\nroot = Stack([Text(\"Val: \" + $x), Text(\"Y: \" + $y)])")
	doc2 := ParseBatch(lib, "$x = \"v2\"\n$y = \"next\"\nroot = Stack([Text(\"Val: \" + $x), Text(\"Y: \" + $y)])")
	rt := NewRuntime(nil)
	rt.SyncDocument(doc1)

	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	tokens := kit.ResolveTokens(kit.Tokens{Palette: pal, Ruler: theme.DefaultLayoutRuler()})
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  tokens,
			Doc:     doc1,
			Runtime: rt,
		})
	}, 480, 320)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("Val: v1") || !tt.HasText("Y: init") {
		t.Fatalf("expected initial state rendered, texts=%v", tt.Texts())
	}

	rt.SetState("$y", "user-edited")
	rt.SyncDocument(doc2)
	tt.Frame()
	if !tt.HasText("Val: v2") {
		t.Fatalf("expected untouched $x updated to v2, texts=%v", tt.Texts())
	}
	if !tt.HasText("Y: user-edited") {
		t.Fatalf("expected user-touched $y preserved across SyncDocument, texts=%v", tt.Texts())
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUIBudgetsDoSAndEvalBoundaries(t *testing.T) {
	lib := DefaultNeoWarpLibrary()

	strLines := make([]string, 0, 20)
	strLines = append(strLines, `s0 = "0123456789abcdef"`)
	for i := 1; i <= 18; i++ {
		strLines = append(strLines, fmt.Sprintf("s%d = s%d + s%d", i, i-1, i-1))
	}
	strLines = append(strLines, "root = Text(s18)")
	strDoc := ParseBatch(lib, strings.Join(strLines, "\n"))
	if !hasDiagCode(strDoc.Errors, "string-budget-exceeded") {
		t.Fatalf("expected string-budget-exceeded diagnostic, got %+v", strDoc.Errors)
	}
	strSum, err := json.Marshal(strDoc.Summarize())
	if err != nil || len(strSum) > 512*1024 {
		t.Fatalf("expected bounded JSON summary for string DoS, err=%v len=%d", err, len(strSum))
	}

	dagLines := make([]string, 0, 18)
	dagLines = append(dagLines, `n0 = Text("x")`)
	for i := 1; i <= 16; i++ {
		dagLines = append(dagLines, fmt.Sprintf("n%d = Stack([n%d, n%d])", i, i-1, i-1))
	}
	dagLines = append(dagLines, "root = n16")
	dagDoc := ParseBatch(lib, strings.Join(dagLines, "\n"))
	dagSum, err := json.Marshal(dagDoc.Summarize())
	if err != nil || len(dagSum) > 512*1024 {
		t.Fatalf("expected bounded Summarize for DAG, err=%v len=%d", err, len(dagSum))
	}
	dagSer := SerializeTree(dagDoc.Root, lib, dagDoc.StateDefaults)
	if len(dagSer) > 512*1024 {
		t.Fatalf("expected bounded SerializeTree for DAG, len=%d", len(dagSer))
	}
	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	tokens := kit.ResolveTokens(kit.Tokens{Palette: pal, Ruler: theme.DefaultLayoutRuler()})
	rtDag := NewRuntime(nil)
	rtDag.SyncDocument(dagDoc)
	ttDag := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: dagDoc, Runtime: rtDag})
	}, 640, 480)
	defer ttDag.Close()
	ttDag.Frame()
	if !ttDag.HasText("OpenUI render node budget exceeded") {
		t.Fatalf("expected DAG render to cap at node budget, texts_len=%d", len(ttDag.Texts()))
	}
	assertOpenUIReactiveClean(t, ttDag)

	mathLines := make([]string, 0, 19)
	mathLines = append(mathLines, "v0 = [-1]")
	for i := 1; i <= 16; i++ {
		mathLines = append(mathLines, fmt.Sprintf("v%d = [v%d, v%d]", i, i-1, i-1))
	}
	mathLines = append(mathLines, "res = @Abs(v16)", "root = List(res)")
	mathDoc := ParseBatch(lib, strings.Join(mathLines, "\n"))
	if !hasDiagCode(mathDoc.Errors, "eval-budget-exceeded") {
		t.Fatalf("expected eval-budget-exceeded for @Abs DAG, got %+v", mathDoc.Errors)
	}

	ones := make([]string, 200)
	for i := range ones {
		ones[i] = "1"
	}
	deepSumSrc := fmt.Sprintf("total = %s\nroot = Stat(\"Sum\", total)", strings.Join(ones, " + "))
	deepSumDoc := ParseBatch(lib, deepSumSrc)
	if !hasDiagCode(deepSumDoc.Errors, "eval-depth-exceeded") {
		t.Fatalf("expected eval-depth-exceeded for depth-200 left-deep sum, got %+v", deepSumDoc.Errors)
	}

	for _, tc := range []struct {
		src  string
		want float64
	}{
		{`root = Stat("R", @Round(1.5, 400))`, 1.5},
		{`root = Stat("R", @Round(1.5, -400))`, 0},
		{`root = Stat("R", @Round(1234, -2))`, 1200},
	} {
		rd := ParseBatch(lib, tc.src)
		if _, err := json.Marshal(rd.Summarize()); err != nil {
			t.Fatalf("Round summary marshal failed for %s: %v", tc.src, err)
		}
		if rd.Root == nil || rd.Root.Props["value"] != tc.want {
			t.Fatalf("%s: got %#v want %v", tc.src, rd.Root.Props["value"], tc.want)
		}
	}

	escSrc := "a = \"foo\\\n\"\nroot = Text(\"ok\")"
	escBatch := ParseBatch(lib, escSrc)
	if escBatch.Root == nil || propString(escBatch.Root, "text") != "ok" || len(escBatch.Errors) != 0 {
		t.Fatalf("expected escaped newline string to terminate cleanly, root=%+v errs=%+v", escBatch.Root, escBatch.Errors)
	}
	sp := NewStreamParser(lib)
	for _, ch := range []string{"a = \"foo\\", "\n\"\n", "root = Text(\"ok\")"} {
		sp.WriteChunk(ch)
	}
	escStream := sp.End()
	if !reflect.DeepEqual(normalizeJSONValue(t, escStream.Summarize()), normalizeJSONValue(t, escBatch.Summarize())) {
		t.Fatalf("stream != batch for trailing-backslash-newline string")
	}
}

func TestOpenUIQueryTopologicalOrderAndCycles(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$id = "1"`,
		`q2 = Query("fetchDetail", {id: $id, key: q1}, "none")`,
		`q1 = Query("fetchKey", {id: $id}, "init")`,
		`root = Text(q2)`,
	}, "\n")
	doc := ParseBatch(lib, src)
	var calls []string
	failKey := false
	rt := NewRuntime(func(tool string, args map[string]any) (any, error) {
		if tool == "fetchKey" {
			id := fmt.Sprintf("%v", args["id"])
			calls = append(calls, "fetchKey:"+id)
			if failKey {
				return nil, errors.New("upstream error")
			}
			return "k-" + id, nil
		}
		if tool == "fetchDetail" {
			id := fmt.Sprintf("%v", args["id"])
			key := fmt.Sprintf("%v", args["key"])
			calls = append(calls, "fetchDetail:"+id+":"+key)
			if key != "k-"+id {
				t.Errorf("stale dependency call: id=%s key=%s", id, key)
			}
			return "detail-" + id + "-" + key, nil
		}
		return nil, nil
	})
	rt.SyncDocument(doc)
	rt.SetState("$id", "2")
	wantCalls := []string{"fetchKey:1", "fetchDetail:1:k-1", "fetchKey:2", "fetchDetail:2:k-2"}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("query call order mismatch: got=%v want=%v", calls, wantCalls)
	}

	failKey = true
	rt.SetState("$id", "3")
	if len(calls) != 5 || calls[4] != "fetchKey:3" {
		t.Fatalf("expected downstream q2 blocked when upstream q1 fails, calls=%v", calls)
	}
	evalDoc := rt.EvaluateCurrent()
	if propString(evalDoc.Root, "text") != "detail-2-k-2" {
		t.Fatalf("expected latest successful result retained after failed re-run, got %q", propString(evalDoc.Root, "text"))
	}

	cycleSrc := strings.Join([]string{
		`qa = Query("tA", {b: qb}, "defA")`,
		`qb = Query("tB", {a: qa}, "defB")`,
		`qok = Query("tOK", {}, "defOK")`,
		`root = Stack([Text(qa), Text(qok)])`,
	}, "\n")
	cycleDoc := ParseBatch(lib, cycleSrc)
	var cycleCalls []string
	rtCycle := NewRuntime(func(tool string, _ map[string]any) (any, error) {
		cycleCalls = append(cycleCalls, tool)
		return "ok", nil
	})
	rtCycle.SyncDocument(cycleDoc)
	if !reflect.DeepEqual(cycleCalls, []string{"tOK"}) {
		t.Fatalf("expected only non-cyclic query to run, got calls=%v", cycleCalls)
	}
}

func hasDiagCode(diags []Diagnostic, code string) bool {
	for _, d := range diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func TestBotHostActionsSafeURLAndFormatActionMessage(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$note = "looks good"`,
		`root = Stack([`,
		`  Button("Open file", Action([@OpenFile("cmd/main.go", 42)])),`,
		`  Button("Review diff", Action([@OpenDiff("cmd/main.go")])),`,
		`  Button("Reply item", Action([@ReplyItem("item-7", $note)]))`,
		`])`,
	}, "\n")
	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 || doc.Root == nil {
		t.Fatalf("unexpected parse errors=%+v root=%v", doc.Errors, doc.Root)
	}
	rt := NewRuntime(nil)
	rt.SyncDocument(doc)

	var got []ActionEvent
	evalDoc := rt.EvaluateCurrent()
	kids, _ := evalDoc.Root.Props["children"].([]any)
	for _, raw := range kids {
		btn, ok := raw.(*ComponentNode)
		if !ok {
			continue
		}
		if act, ok := btn.Props["action"].(*ActionPlan); ok {
			rt.DispatchAction(act, "", func(ev ActionEvent) { got = append(got, ev) })
		}
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 host actions, got %+v", got)
	}
	if got[0].Type != "OpenFile" || got[0].Params["path"] != "cmd/main.go" || got[0].Params["line"] != float64(42) {
		t.Fatalf("unexpected OpenFile event: %+v", got[0])
	}
	if got[1].Type != "OpenDiff" || got[1].Params["path"] != "cmd/main.go" {
		t.Fatalf("unexpected OpenDiff event: %+v", got[1])
	}
	if got[2].Type != "ReplyItem" || got[2].Params["itemId"] != "item-7" || got[2].Params["answer"] != "looks good" {
		t.Fatalf("unexpected ReplyItem event: %+v", got[2])
	}

	if u, ok := SafeOpenURL("https://example.com/pr/1"); !ok || u != "https://example.com/pr/1" {
		t.Fatalf("expected https URL accepted, got (%q, %v)", u, ok)
	}
	for _, bad := range []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"https://",
		"https://:80/path",
		"https://example.com/foo bar",
		"https://example.com/a\u0085b",
		"https://example.com/a\u2028b",
		"ftp://example.com",
	} {
		if u, ok := SafeOpenURL(bad); ok {
			t.Fatalf("expected %q rejected, got %q", bad, u)
		}
	}

	formatted := FormatActionMessage(ActionEvent{
		Type:                 "continue_conversation",
		HumanFriendlyMessage: "Approve rollout",
		FormState: map[string]any{
			"target": "prod",
			"count":  float64(3),
			"$unset": nil,
			"$":      "ignored",
			"$empty": "stale",
			"empty":  map[string]any{"value": ""},
		},
		Params: map[string]any{"context": map[string]any{"env": "us"}},
	})
	want := "Approve rollout\n\n- count: 3\n- target: prod\n\nContext: {\"env\":\"us\"}"
	if formatted != want {
		t.Fatalf("FormatActionMessage mismatch:\ngot:\n%s\nwant:\n%s", formatted, want)
	}

	missingForm := FormatActionMessage(ActionEvent{
		Type:                 "continue_conversation",
		HumanFriendlyMessage: "Submit",
		FormName:             "deploy",
		FormState:            map[string]any{"otherForm": map[string]any{"secret": "s1"}},
	})
	if missingForm != "Submit" {
		t.Fatalf("missing named form must not dump sibling forms, got %q", missingForm)
	}
}

func TestOpenUIFormDefaultsResetExternalButtonValidationAndSchemaTolerance(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`badges = Row([Badge("OpenUI 1.0", "info"), Badge("OK", "success")], "sm")`,
		`kpis = Row([KPI("Coverage", "15+"), Stat("State", "OK")], "md")`,
		`tbl = Table([Col("Kind", ["Form"]), Col("Status", [Badge("Pass", "success")])])`,
		`form = Form("openui_demo", [`,
		`  Input("note", "Note", $note = "init-note", {minLength: 2}),`,
		`  Select("mode", [SelectItem("fast", "Fast"), SelectItem("ui", "UI")], $mode = "fast"),`,
		`  Toggle("verbose", "Verbose Echo", $verbose = false),`,
		`  Checkbox("confirmed", "Looks Good", $confirmed = false),`,
		`  Buttons([Button("Submit Inside", Action([@ToAssistant("Submitted form")]), "primary"),`,
		`    Button("Reset Form", Action([@Reset($note), @Reset($mode), @Reset($verbose), @Reset($confirmed)]), "secondary")])`,
		`])`,
		`extBtn = Button("Submit Outside", Action([@ToAssistant("External submit")]))`,
		`root = Card("Demo", [badges, kpis, tbl, form, extBtn])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("expected 0 diagnostics for info tone & string gaps & BindAssignExpr, got %+v", doc.Errors)
	}

	rt := NewRuntime(nil)
	var events []ActionEvent
	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	tokens := kit.ResolveTokens(kit.Tokens{Palette: pal, Ruler: theme.DefaultLayoutRuler()})

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:   tokens,
			Doc:      doc,
			Runtime:  rt,
			OnAction: func(ev ActionEvent) { events = append(events, ev) },
		})
	}, 960, 1200)
	defer tt.Close()
	tt.Frame()

	if tt.HasText("[Badge]") || !tt.HasText("Pass") {
		t.Fatalf("expected Table to render nested Badge component, texts=%v", tt.Texts())
	}

	if err := tt.Click("Submit Inside"); err != nil {
		t.Fatalf("click Submit Inside (untouched defaults): %v", err)
	}
	tt.Frame()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
	msg0 := FormatActionMessage(events[0])
	for _, want := range []string{"- confirmed: false", "- mode: fast", "- note: init-note", "- verbose: false"} {
		if !strings.Contains(msg0, want) {
			t.Fatalf("untouched submit missing %q in:\n%s", want, msg0)
		}
	}

	if err := tt.Click("UI"); err != nil {
		t.Fatalf("click UI chip: %v", err)
	}
	if err := tt.Click("Verbose Echo"); err != nil {
		t.Fatalf("click Verbose Echo toggle: %v", err)
	}
	if err := tt.Click("Looks Good"); err != nil {
		t.Fatalf("click Looks Good checkbox: %v", err)
	}
	rt.SetState("$note", "edited-note")
	tt.Frame()

	if err := tt.Click("Submit Outside"); err != nil {
		t.Fatalf("click Submit Outside: %v", err)
	}
	tt.Frame()
	if len(events) != 2 {
		t.Fatalf("expected 2 events after external submit, got %d", len(events))
	}
	msgExt := FormatActionMessage(events[1])
	for _, want := range []string{"- confirmed: true", "- mode: ui", "- note: edited-note", "- verbose: true"} {
		if !strings.Contains(msgExt, want) {
			t.Fatalf("external submit dropped form field %q:\n%s", want, msgExt)
		}
	}

	if err := tt.Click("Reset Form"); err != nil {
		t.Fatalf("click Reset Form: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Submit Inside"); err != nil {
		t.Fatalf("click Submit Inside after reset: %v", err)
	}
	tt.Frame()
	if len(events) != 3 {
		t.Fatalf("expected 3 events after post-reset submit, got %d", len(events))
	}
	msgReset := FormatActionMessage(events[2])
	for _, stale := range []string{"edited-note", "- mode: ui", "- verbose: true", "- confirmed: true"} {
		if strings.Contains(msgReset, stale) {
			t.Fatalf("post-reset submit resent stale value %q:\n%s", stale, msgReset)
		}
	}
	for _, restored := range []string{"- note: init-note", "- mode: fast", "- verbose: false", "- confirmed: false"} {
		if !strings.Contains(msgReset, restored) {
			t.Fatalf("post-reset submit missing restored default %q:\n%s", restored, msgReset)
		}
	}

	rt.SetState("$note", "x")
	tt.Frame()
	if err := tt.Click("Submit Inside"); err != nil {
		t.Fatalf("click Submit Inside with invalid short note: %v", err)
	}
	tt.Frame()
	if len(events) != 3 {
		t.Fatalf("invalid form submit must be blocked by ValidateField, got %d events", len(events))
	}

	assertOpenUIReactiveClean(t, tt)
}

func testOpenUITokens() kit.Tokens {
	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	return kit.ResolveTokens(kit.Tokens{Palette: pal, Ruler: theme.DefaultLayoutRuler()})
}

func TestOpenUIWave1ChartsPieDonutReactiveSwitchAndErrorBadge(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()
	src := strings.Join([]string{
		`$chartType = "pie"`,
		`dynChart = Chart("Module Share", $chartType, ["Core", "UI", "CLI"], [Series("Usage", [45, 35, 20])])`,
		`pieA = PieChart(["Go", "Rust"], [70, 30], "Langs", "donut")`,
		`pieB = PieChart([Slice("Pass", 18), Slice("Fail", 2)], null, "Checks", "pie")`,
		`area = AreaChart(["W1", "W2", "W3"], [Series("CPU", [20, 45, 38])], "Load", "stacked", 1)`,
		`hbar = HorizontalBarChart(["API", "DB"], [Series("ms", [12, 5])], "Latency")`,
		`radar = RadarChart(["Speed", "UX", "Safety"], [Series("v2", [90, 85, 95])], "Score")`,
		`radial = RadialChart(["Disk", "RAM"], [68, 52], "Resources")`,
		`gauge = Gauge("SLA", 99.4, 100, "%", "success")`,
		`spark = Sparkline([10, 14, 12, 18, 25], "accent", 24, 96)`,
		`ssb = SingleStackedBarChart([Slice("Code", 60), Slice("Test", 40)], "Split")`,
		`wf = WaterfallChart(["Start", "Gain", "Loss", "End"], [100, 35, -15, 120], "Cash", [3])`,
		`wfMask = WaterfallChart(["Start", "Gain", "End"], [100, 20, 120], "CashMask", [false, false, true])`,
		`fnl = FunnelChart(["Visit", "Trial", "Paid"], [1000, 260, 80], "Funnel")`,
		`hm = Heatmap(["Mon", "Tue"], ["AM", "PM"], [[10, 25], [18, null]], "Traffic")`,
		`gnt = Gantt([{label: "Design", start: 0, end: 4, progress: 1}, {label: "Build", start: 3, end: 9, progress: 0.5}], "Plan")`,
		`dist = DistributionChart([{label: "API", min: 5, q1: 10, median: 15, q3: 22, max: 35}], "Latency Dist")`,
		`dumb = DumbbellChart([{label: "P95", start: 42, end: 19}], "Before/After")`,
		`iv = IntervalsChart([{label: "Exp A", value: 12, low: 9, high: 15}], "CI")`,
		`stl = StatusTimeline([{label: "Gateway", cells: [{label: "D1", state: "ok"}, {label: "D2", state: "degraded"}]}], "Uptime")`,
		`lb = Leaderboard([{label: "Alpha", value: 92, delta: 4.5}, {label: "Beta", value: 78, delta: -1.2}], "Top", "pts")`,
		`ring = ChecksRing([{state: "pass", count: 12}, {state: "fail", count: 1}], 22, "CI")`,
		`root = Stack([dynChart, pieA, pieB, area, hbar, radar, radial, gauge, spark, ssb, wf, wfMask, fnl, hm, gnt, dist, dumb, iv, stl, lb, ring])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected wave 1 chart parse errors: %+v", doc.Errors)
	}
	rt := NewRuntime(nil)
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
	}, 1024, 2400)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("Module Share") || !tt.HasText("Langs") || !tt.HasText("Funnel") {
		t.Fatalf("expected rendered chart titles, texts=%v", tt.Texts())
	}

	rt.SetState("$chartType", "donut")
	tt.Frame()
	rt.SetState("$chartType", "3d_surface")
	tt.Frame()
	if !tt.HasText(`Unsupported chart type "3d_surface"`) {
		t.Fatalf("expected explicit error badge for unknown chart type, texts=%v", tt.Texts())
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUIWave2And3MathSVGAndDiagramInteractive(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()
	src := strings.Join([]string{
		`$r = 24`,
		`$picked = "none"`,
		`mBlock = Math("\\frac{-b \\pm \\sqrt{b^2 - 4ac}}{2a}")`,
		`mInline = Math("E = mc^2", true)`,
		`md = Markdown("Inline $x_i^2$ and:\n\n$$\\sum_{i=1}^n i$$\n\n` + "```svg" +
			`\n<svg viewBox=\"0 0 40 40\"><circle cx=\"20\" cy=\"20\" r=\"12\"/></svg>\n` + "```" + `")`,
		`vec = Svg([G([Rect(10, 10, 80, 40, 6, "accent", "border", 1), Circle(140, 30, $r, "success"), ` +
			`Ellipse(200, 30, 18, 10, "ramp-3"), Line(90, 30, 116, 30, "muted", 2, "4 2", "arrow"), ` +
			`Path("M 10 70 L 90 70", "none", "warning", 2), Polyline("10,90 40,80 70,90", "none", "info", 2), ` +
			`Polygon("100,80 120,95 95,95", "error"), SvgText(50, 34, "Core", 12, "fg", "middle", "600")])], "0 0 240 120", "Topology", 180)`,
		`diag = Diagram("System Flow", [` +
			`DiagramNode("web", "Web UI", "MyGo", "edge", "accent", "rounded", Action([@Set($picked, "web")])), ` +
			`DiagramNode("api", "API", "Go", "core", "success", "box", Action([@Set($picked, "api")])), ` +
			`DiagramNode("db", "SQLite", "WAL", "core", "info", "database")` +
			`], [DiagramEdge("web", "api", "RPC", "solid"), DiagramEdge("api", "db", "SQL", "dashed")], "LR", ` +
			`[DiagramGroup("edge", "Client", "accent"), DiagramGroup("core", "Backend", "info")])`,
		`status = Text("Selected: " + $picked)`,
		`root = Stack([mBlock, mInline, md, vec, diag, status])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected wave 2/3 parse errors: %+v", doc.Errors)
	}

	var lightboxTitles []string
	rt := NewRuntime(nil)
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  tokens,
			Doc:     doc,
			Runtime: rt,
			OnPreviewLightbox: func(title string, svgDoc *ui.SVG, rawPNG []byte, w, h float32) {
				if svgDoc != nil && len(rawPNG) > 0 && w > 0 && h > 0 {
					lightboxTitles = append(lightboxTitles, title)
				}
			},
		})
	}, 1024, 1600)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Topology") || !tt.HasText("System Flow") || !tt.HasText("Selected: none") {
		t.Fatalf("expected SVG, Diagram, and status rendered, texts=%v", tt.Texts())
	}

	if err := tt.Click("Zoom view"); err != nil {
		t.Fatalf("click Zoom view lightbox trigger: %v", err)
	}
	tt.Frame()
	if len(lightboxTitles) == 0 {
		t.Fatalf("expected OnPreviewLightbox callback fired with valid SVG & PNG")
	}

	canvasRect, ok := tt.Find("System Flow Canvas")
	if !ok {
		t.Fatalf("expected diagram canvas element labeled 'System Flow Canvas'")
	}
	diagLay, err := diagram.ComputeLayout(diagram.DiagramSpec{
		ID:        "openui-diagram-diag",
		Title:     "System Flow",
		Direction: diagram.DirectionLR,
		Nodes: []diagram.NodeSpec{
			{ID: "web", Label: "Web UI", Subtitle: "MyGo", Group: "edge", Tone: diagram.ToneAccent, Shape: diagram.ShapeRounded},
			{ID: "api", Label: "API", Subtitle: "Go", Group: "core", Tone: diagram.ToneSuccess, Shape: diagram.ShapeBox},
			{ID: "db", Label: "SQLite", Subtitle: "WAL", Group: "core", Tone: diagram.ToneInfo, Shape: diagram.ShapeDatabase},
		},
		Edges: []diagram.EdgeSpec{
			{From: "web", To: "api", Label: "RPC", Style: diagram.EdgeSolid},
			{From: "api", To: "db", Label: "SQL", Style: diagram.EdgeDashed},
		},
		Groups: []diagram.GroupSpec{
			{ID: "edge", Label: "Client", Tone: diagram.ToneAccent},
			{ID: "core", Label: "Backend", Tone: diagram.ToneInfo},
		},
	}, tokens.Palette)
	if err != nil {
		t.Fatalf("ComputeLayout for diagram hit test: %v", err)
	}
	webNode, foundWeb := diagLay.NodeByID("web")
	if !foundWeb {
		t.Fatal("missing web node in diagram layout")
	}
	webPt := ui.Point{
		X: canvasRect.X + webNode.Rect.X + webNode.Rect.W/2,
		Y: canvasRect.Y + webNode.Rect.Y + webNode.Rect.H/2,
	}
	tt.MoveTo(webPt)
	tt.ClickAt(webPt)
	tt.Frame()
	if got := rt.GetState("$picked"); got != "web" {
		t.Fatalf("expected clicking DiagramNode 'web' to set $picked=web, got %#v", got)
	}
	if !tt.HasText("Selected: web") {
		t.Fatalf("expected reactive status updated to 'Selected: web', texts=%v", tt.Texts())
	}

	rt.SetState("$r", 32.0)
	tt.Frame()

	evalDoc := rt.EvaluateCurrent()
	vecComp := evalDoc.Root.Props["children"].([]any)[3].(*ComponentNode)
	rawSVG := SerializeDeclarativeSVG(vecComp, tokens.Palette)
	if !strings.Contains(rawSVG, `r="32"`) || !strings.Contains(rawSVG, `marker-end="url(#arrow)"`) {
		t.Fatalf("expected reactive radius and arrow marker in serialized SVG: %s", rawSVG)
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUIWave4ControlsWidgetsAndPrivacyGate(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()
	src := strings.Join([]string{
		`$vol = 50`,
		`$lo = 10`,
		`$hi = 80`,
		`$qty = 3`,
		`$step = 2`,
		`$day = "2026-10-09"`,
		`$dStart = "2026-10-01"`,
		`$dEnd = "2026-10-09"`,
		`$stars = 4`,
		`$hex = "#0285ff"`,
		`$combo = "go"`,
		`$seg = "day"`,
		`$rad = "a"`,
		`$choice = ""`,
		`$tags = ["fast"]`,
		`$cards = "pro"`,
		`$cbg = ["x"]`,
		`$swg = ["s1"]`,
		`$detOpen = false`,
		`$hiddenVal = "kept-while-closed"`,
		`$treeSel = "n1"`,
		`$sec = 90`,
		`frm = Form("ctrl_form", [` +
			`Slider("vol", 0, 100, 5, $vol, "%", "Volume"), ` +
			`RangeSlider("band", 0, 100, 5, $lo, $hi, "ms", "Band"), ` +
			`NumberInput("qty", 1, 99, 1, $qty, "Qty", "Quantity"), ` +
			`Stepper("step", 0, 10, 1, $step, "Step"), ` +
			`DatePicker("day", $day, null, null, "Date"), ` +
			`DateRangePicker("span", $dStart, $dEnd, "Window"), ` +
			`Rating("stars", 5, $stars, "Score"), ` +
			`ColorPicker("tint", $hex, "Tint"), ` +
			`Combobox("lang", [SelectItem("go", "Go"), SelectItem("ts", "TypeScript")], $combo, "Pick", "Language"), ` +
			`SegmentedControl([SelectItem("day", "Day"), SelectItem("week", "Week")], $seg, "period"), ` +
			`RadioGroup("rad", [SelectItem("a", "Option A", "First"), SelectItem("b", "Option B")], $rad, true, "Radio"), ` +
			`Choice("plan", [SelectItem("std", "Standard", "Default"), SelectItem("ent", "Enterprise", "SLA")], $choice, true, false, "Plan"), ` +
			`Chips("tags", [SelectItem("fast", "Fast"), SelectItem("safe", "Safe")], $tags, true, "Tags"), ` +
			`OptionCards("tier", [SelectItem("free", "Free", "$0"), SelectItem("pro", "Pro", "$20")], $cards, false, "Tier"), ` +
			`CheckBoxGroup("cbg", [SelectItem("x", "Check X"), SelectItem("y", "Check Y")], $cbg, "Checks"), ` +
			`SwitchGroup("swg", [SelectItem("s1", "Switch 1")], $swg, "Switches"), ` +
			`Details("Advanced", [Input("secret_field", "Hidden", $hiddenVal)], $detOpen), ` +
			`Button("Submit Controls", Action([@ToAssistant("Done")]), "primary")` +
			`])`,
		`widgets = Stack([` +
			`Box([Text("Inside Box"), Spacer(6)], 8, "subtle", true, 6, "row", 6), ` +
			`Callout("Heads up", "Check quota", "warning"), ` +
			`Steps([StepItem("Plan", "done", "2s", "OK"), StepItem("Ship", "active", "", "Running")], "row"), ` +
			`Timeline([TimelineItem("Deploy", "10:00", "Green", "success")]), ` +
			`KeyValue([{key: "Host", value: "local"}, {key: "Port", value: 8080}]), ` +
			`Progress(10, 10, "Build Steps", "accent"), ` +
			`Quote("Simplicity is prerequisite for reliability.", "Dijkstra"), ` +
			`Tree([{id: "n1", label: "Root", children: [{id: "n2", label: "Leaf"}]}], $treeSel), ` +
			`Avatar("Ada Lovelace", null, 28), ` +
			`RelativeTime("2026-10-09T20:00:00Z"), ` +
			`EmptyState("Nothing here", "Try another query"), ` +
			`Skeleton("text", 2), ` +
			`Spinner("Loading"), ` +
			`Image("https://tracker.example.com/pixel.png", "Remote preview"), ` +
			`Carousel([Card("Slide 1", [Text("First")]), Card("Slide 2", [Text("Second")])]), ` +
			`Accordion([AccordionItem("FAQ", [Text("Answer")], true)]), ` +
			`FollowUpBlock(["Tell me more", {label: "Deep dive", prompt: "Explain details"}]), ` +
			`Timer($sec, "Countdown", false), ` +
			`Flashcard("What is 2+2?", "4", "Even number"), ` +
			`SourceNote("Internal metrics", "Last 30d", "Oct 9", "own-knowledge", "https://example.com"), ` +
			`KPI("Latency", 18, null, 24, "down", "number", [28, 25, 22, 18], "ms"), ` +
			`Goal("Coverage", 82, 100, "%", "accent", [60, 72, 82]), ` +
			`Breakdown([Slice("Eng", 1), Slice("Ops", 1), Slice("QA", 1)], "k", 10, "Budget"), ` +
			`FilterBar([Badge("US", "accent")]), ` +
			`Pressable([Icon("check", 14, "success"), ` +
			`IconButton("copy", "Copy", Action([@CopyToClipboard("ok")]), "secondary")], ` +
			`Action([@Set($qty, 5)]), true, "Press"), ` +
			`Wireframe("Mockup", [Phone("Mobile", [Screen("Home", [Text("App")], "https://app.local")])])` +
			`])`,
		`root = Stack([frm, widgets])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected wave 4 parse errors: %+v", doc.Errors)
	}
	rt := NewRuntime(nil)
	var events []ActionEvent
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:   tokens,
			Doc:      doc,
			Runtime:  rt,
			OnAction: func(ev ActionEvent) { events = append(events, ev) },
		})
	}, 1024, 3200)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("External image blocked for privacy") {
		t.Fatalf("expected external image held behind privacy gate, texts=%v", tt.Texts())
	}
	if tt.HasText("Show all") || tt.HasText("Show less") {
		t.Fatalf("large OpenUI documents must render unclipped without auto-fold controls, texts=%v", tt.Texts())
	}
	if err := tt.Click("Load image"); err != nil {
		t.Fatalf("click Load image: %v", err)
	}
	tt.Frame()
	if !tt.HasText("https://tracker.example.com/pixel.png") {
		t.Fatalf("expected external image URL revealed after explicit consent")
	}

	if !tt.HasText("Own knowledge") {
		t.Fatalf("expected SourceNote own-knowledge warning badge")
	}
	if !tt.HasText("-25.0%") {
		t.Fatalf("expected KPI client-computed delta -25.0%%, texts=%v", tt.Texts())
	}
	if !tt.HasText("1k (33.4%)") || !tt.HasText("1k (33.3%)") {
		t.Fatalf("expected Breakdown largest-remainder 100%% shares (33.4/33.3/33.3), texts=%v", tt.Texts())
	}

	if err := tt.Click("Submit Controls"); err != nil {
		t.Fatalf("click Submit Controls: %v", err)
	}
	tt.Frame()
	if len(events) == 0 {
		t.Fatalf("expected form submit event")
	}
	msg := FormatActionMessage(events[len(events)-1])
	if !strings.Contains(msg, "secret_field: kept-while-closed") {
		t.Fatalf("collapsed Details dropped nested form field value:\n%s", msg)
	}
	if got := rt.GetState("$qty"); got != float64(3) {
		t.Fatalf("NumberInput state must stay numeric float64, got %T (%#v)", got, got)
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUIWave4And5InteractiveTableEditableTableAndResilience(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()
	src := strings.Join([]string{
		`$region = "US"`,
		`sales = Query("get_sales", {region: $region}, [])`,
		`tbl = Table([` +
			`Col("Item", ["Beta", "Alpha", "Gamma"], "text", true), ` +
			`Col("Rev", [200, 100, 300], "bar", true, "sum"), ` +
			`Col("Delta", [12, -5, 8], "delta", true), ` +
			`Col("Trend", [[1, 2, 3], [3, 2, 1], [2, 3, 4]], "sparkline", false), ` +
			`Col("Done", [80, 40, 100], "progress", true), ` +
			`Col("State", ["success", "warning", "info"], "badge", false), ` +
			`Col("Doc", ["https://example.com/1", "https://example.com/2", "https://example.com/3"], "link", false)` +
			`], true, 2, null, true, false, "Sales Table")`,
		`ed = Form("edit_form", [` +
			`Tabs([TabItem("s1", "Step 1", [EditableTable("grid", ["Name", "Count"], [{Name: "CPU", Count: "4"}])]), ` +
			`TabItem("s2", "Step 2", [Button("Finish", Action([@ToAssistant("Finished")]), "primary")])], $step = "s1")` +
			`])`,
		`root = Stack([tbl, ed, Text(@Count(sales) + "")])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected wave 4/5 table parse errors: %+v", doc.Errors)
	}
	rt := NewRuntime(func(tool string, _ map[string]any) (any, error) {
		return []any{map[string]any{"ok": true}}, nil
	})
	var canvasCalls int
	var annotateCalls int
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:          tokens,
			Doc:             doc,
			Runtime:         rt,
			SourceText:      src,
			SurfaceID:       "surf-1",
			OnOpenCanvas:    func(_, _, _ string) { canvasCalls++ },
			OnQuoteAnnotate: func(_, _, _ string) { annotateCalls++ },
		})
	}, 1024, 1600)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Page 1/2") || !tt.HasText("600") {
		t.Fatalf("expected paginated table with totals row 600, texts=%v", tt.Texts())
	}
	if err := tt.Click("Item"); err != nil {
		t.Fatalf("click Item column header to sort: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Item ↑") {
		t.Fatalf("expected ascending sort indicator on Item header, texts=%v", tt.Texts())
	}
	if err := tt.Click("Auto chart"); err != nil {
		t.Fatalf("click Auto chart toggle: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Auto chart"); err != nil {
		t.Fatalf("click Auto chart toggle back to table: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Save changes"); err != nil {
		t.Fatalf("click EditableTable Save changes: %v", err)
	}
	if err := tt.Click("Reset changes"); err != nil {
		t.Fatalf("click EditableTable Reset changes: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Next step"); err != nil {
		t.Fatalf("click wizard tab Next step: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Finish") {
		t.Fatalf("expected wizard tab advanced to Step 2 with Finish button, texts=%v", tt.Texts())
	}

	if err := tt.Click("Open Canvas"); err != nil {
		t.Fatalf("click Open Canvas: %v", err)
	}
	tt.Frame()
	if canvasCalls != 1 {
		t.Fatalf("expected OnOpenCanvas called once, got %d", canvasCalls)
	}
	if err := tt.Click("Inspect sources"); err != nil {
		t.Fatalf("click Inspect sources: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Queries: sales") || !tt.HasText("State: $region") {
		t.Fatalf("expected provenance popover showing Queries: sales and State: $region, texts=%v", tt.Texts())
	}
	assertOpenUIReactiveClean(t, tt)
	_ = annotateCalls

	brokenDoc := ParseBatch(lib, `x = UnknownRootWidget("bad")`)
	var notDrawnDiags []Diagnostic
	rtBroken := NewRuntime(nil)
	ttBroken := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:           tokens,
			Doc:              brokenDoc,
			Runtime:          rtBroken,
			OnReportNotDrawn: func(diags []Diagnostic) { notDrawnDiags = append(notDrawnDiags, diags...) },
		})
	}, 640, 320)
	defer ttBroken.Close()
	ttBroken.Frame()
	if len(notDrawnDiags) == 0 {
		t.Fatalf("expected OnReportNotDrawn invoked for unrenderable document")
	}
	assertOpenUIReactiveClean(t, ttBroken)

	noTotalDoc := ParseBatch(lib, `root = Table([Col("Name", ["A", "B"]), Col("Val", [1, 2])], false, 0, null, true)`)
	rtNoTotal := NewRuntime(nil)
	ttNoTotal := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: noTotalDoc, Runtime: rtNoTotal})
	}, 640, 320)
	defer ttNoTotal.Close()
	ttNoTotal.Frame()
	if ttNoTotal.HasText("Total") {
		t.Fatalf("expected empty Total row skipped when no column specifies sum/avg, texts=%v", ttNoTotal.Texts())
	}
	assertOpenUIReactiveClean(t, ttNoTotal)
}

func waitForCondition(t *testing.T, timeout time.Duration, step func(), cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if step != nil {
			step()
		}
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestOpenUIAsyncLiveRefreshNonBlockingAndCascade(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()
	src := strings.Join([]string{
		`metrics = Query("stream.parse", {src: "train.log"}, {loss: "init"}, 1)`,
		`detail = Query("stream.detail", {loss: metrics.loss}, "pending")`,
		`root = Stack([Text("Loss: " + metrics.loss), Text("Detail: " + detail)])`,
	}, "\n")
	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", doc.Errors)
	}

	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var stepCount atomic.Int32
	var detailCalls atomic.Int32

	rt := NewRuntimeCtx(func(ctx context.Context, tool string, args map[string]any) (any, error) {
		if tool == "stream.parse" {
			n := stepCount.Add(1)
			if n == 1 {
				started <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return map[string]any{
				"status":     "live",
				"updated_at": fmt.Sprintf("12:00:0%d", n),
				"loss":       fmt.Sprintf("0.%d", n),
			}, nil
		}
		if tool == "stream.detail" {
			detailCalls.Add(1)
			return fmt.Sprintf("d-%v", args["loss"]), nil
		}
		return nil, nil
	})

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  tokens,
			Doc:     doc,
			Runtime: rt,
		})
	}, 720, 360)
	defer tt.Close()

	frameDone := make(chan struct{})
	go func() {
		tt.Frame()
		close(frameDone)
	}()
	select {
	case <-frameDone:
	case <-time.After(time.Second):
		t.Fatal("initial RenderDocument frame blocked on slow Query tool")
	}

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("expected initial async query goroutine to start")
	}
	if !tt.HasText("Loss: init") {
		t.Fatalf("expected fallback rendered while query in flight, texts=%v", tt.Texts())
	}

	close(release)
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return tt.HasText("Loss: 0.1") && tt.HasText("Detail: d-0.1") && tt.HasText("Live · 1s · 12:00:01")
	}, "async query result, dependent cascade, and live toolbar update")

	if got := detailCalls.Load(); got != 1 {
		t.Fatalf("expected dependent query cascaded once, got %d", got)
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUIAsyncSingleflightAndNeedsRefetch(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := `q = Query("stream.parse", {v: 1}, "init", 1)` + "\n" + `root = Text(q)`
	doc := ParseBatch(lib, src)

	firstStarted := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var active atomic.Int32
	var maxConcurrent atomic.Int32
	var calls atomic.Int32

	rt := NewRuntimeCtx(func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		cur := active.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer active.Add(-1)
		n := calls.Add(1)
		if n == 1 {
			firstStarted <- struct{}{}
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return map[string]any{"status": "live", "updated_at": fmt.Sprintf("10:00:0%d", n), "n": n}, nil
	})
	rt.bindDocumentQuiet(doc)

	uiCh := make(chan func(), 8)
	postUI := func(fn func()) { uiCh <- fn }
	drainUI := func() {
		for {
			select {
			case fn := <-uiCh:
				fn()
			default:
				return
			}
		}
	}

	rt.RefreshQueryAsync("q", postUI)
	select {
	case <-firstStarted:
	case <-time.After(time.Second):
		t.Fatal("first async query did not start")
	}

	rt.RefreshQueryAsync("q", postUI)
	rt.RefreshQueryAsync("q", postUI)
	rt.RefreshQueryAsync("q", postUI)

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected singleflight to hold concurrent refreshes at 1 call, got %d", got)
	}

	close(releaseFirst)
	waitForCondition(t, 2*time.Second, drainUI, func() bool {
		return calls.Load() == 2 && !rt.isQueryInFlight("q") && rt.QueryRevision().Peek() >= 3
	}, "coalesced needsRefetch execution")

	if maxC := maxConcurrent.Load(); maxC != 1 {
		t.Fatalf("expected max concurrency 1 per query, got %d", maxC)
	}
	if sum := rt.LiveSummary(DefaultLivePolicy()); sum.LastUpdated != "10:00:02" {
		t.Fatalf("expected latest refetch timestamp 10:00:02, got %+v", sum)
	}
}

func TestOpenUIHostPausedAndDynamicPolicyRescheduling(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()
	src := strings.Join([]string{
		`q = Query("stream.parse", {}, {v: 0}, 1)`,
		`root = Text("V: " + q.v)`,
	}, "\n")
	doc := ParseBatch(lib, src)

	var calls atomic.Int32
	rt := NewRuntimeCtx(func(_ context.Context, _ string, _ map[string]any) (any, error) {
		n := calls.Add(1)
		return map[string]any{"status": "live", "updated_at": fmt.Sprintf("11:00:0%d", n), "v": n}, nil
	})
	hostPaused := ui.NewSignal(false)
	policySig := ui.NewSignal(LivePolicy{
		MinRefreshSeconds:   1,
		IdleSlowdownSeconds: 30,
		AutoPauseInactive:   true,
		MaxPollingQueries:   8,
	})

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:     tokens,
			Doc:        doc,
			Runtime:    rt,
			HostPaused: hostPaused,
			Policy:     policySig,
		})
	}, 720, 320)
	defer tt.Close()

	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() >= 1 && tt.Timers() == 1
	}, "initial live query and 1s timer")

	if next, ok := tt.NextTimer(); !ok || next < 900*time.Millisecond || next > 1100*time.Millisecond {
		t.Fatalf("expected ~1s timer initially, got (%v, %v)", next, ok)
	}

	policySig.Set(LivePolicy{
		MinRefreshSeconds:   5,
		IdleSlowdownSeconds: 30,
		AutoPauseInactive:   true,
		MaxPollingQueries:   8,
	})
	tt.Frame()
	if next, ok := tt.NextTimer(); !ok || next < 4900*time.Millisecond || next > 5100*time.Millisecond {
		t.Fatalf("expected rescheduled ~5s timer after policy update, got (%v, %v)", next, ok)
	}
	if !tt.HasText("Live · 5s") {
		t.Fatalf("expected live status strip updated to 5s interval, texts=%v", tt.Texts())
	}

	hostPaused.Set(true)
	tt.Frame()
	if got := tt.Timers(); got != 0 {
		t.Fatalf("expected 0 timers when HostPaused=true, got %d", got)
	}
	if !tt.HasText("Paused") {
		t.Fatalf("expected Paused status when HostPaused=true, texts=%v", tt.Texts())
	}
	callsWhilePaused := calls.Load()
	tt.Advance(10 * time.Second)
	if calls.Load() != callsWhilePaused {
		t.Fatalf("expected 0 polls while HostPaused=true, before=%d after=%d", callsWhilePaused, calls.Load())
	}

	hostPaused.Set(false)
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() > callsWhilePaused && tt.Timers() == 1
	}, "immediate catch-up tick and resumed timer on unpause")

	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUIFinishedAutoStopErrorBackoffIdleAndPolicyCap(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()

	pNorm := (LivePolicy{MinRefreshSeconds: 0, IdleSlowdownSeconds: -5, MaxPollingQueries: 0}).Normalize()
	if pNorm.MinRefreshSeconds != 1 || pNorm.IdleSlowdownSeconds != 0 || pNorm.MaxPollingQueries != 8 {
		t.Fatalf("unexpected Normalize defaults: %+v", pNorm)
	}
	pClamp := (LivePolicy{MinRefreshSeconds: 9999, IdleSlowdownSeconds: 10, MaxPollingQueries: 50}).Normalize()
	if pClamp.MinRefreshSeconds != 3600 || pClamp.IdleSlowdownSeconds != 10 || pClamp.MaxPollingQueries != 16 {
		t.Fatalf("unexpected Normalize upper clamps: %+v", pClamp)
	}

	var capLines []string
	var refs []string
	for i := 1; i <= 10; i++ {
		name := fmt.Sprintf("q%d", i)
		capLines = append(capLines, fmt.Sprintf(`%s = Query("t", {}, 0, 1)`, name))
		refs = append(refs, fmt.Sprintf(`Text(%s)`, name))
	}
	capLines = append(capLines, "root = Stack(["+strings.Join(refs, ", ")+"])")
	capDoc := ParseBatch(lib, strings.Join(capLines, "\n"))
	rtCap := NewRuntime(nil)
	rtCap.bindDocumentQuiet(capDoc)
	if sec, ok := rtCap.EffectiveRefreshSeconds("q8", DefaultLivePolicy()); !ok || sec != 1 {
		t.Fatalf("expected q8 within cap 8, got (%d, %v)", sec, ok)
	}
	if sec, ok := rtCap.EffectiveRefreshSeconds("q9", DefaultLivePolicy()); ok || sec != 0 {
		t.Fatalf("expected q9 rejected by cap 8, got (%d, %v)", sec, ok)
	}
	if diag, exists := rtCap.QueryErrors()["q9"]; !exists || diag.Code != "polling-limit-exceeded" {
		t.Fatalf("expected polling-limit-exceeded diagnostic for q9, got %+v", rtCap.QueryErrors())
	}

	origNow := nowFunc
	var mu sync.Mutex
	fakeNow := time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return fakeNow
	}
	t.Cleanup(func() { nowFunc = origNow })

	src := `q = Query("stream.parse", {}, {v: 0}, 1)` + "\n" + `root = Text("Val: " + q.v)`
	doc := ParseBatch(lib, src)
	mode := "error"
	var calls atomic.Int32
	rt := NewRuntimeCtx(func(_ context.Context, _ string, _ map[string]any) (any, error) {
		calls.Add(1)
		mu.Lock()
		m := mode
		mu.Unlock()
		switch m {
		case "error":
			return nil, errors.New("temporary read error")
		case "idle":
			return map[string]any{"status": "idle", "updated_at": "18:00:05", "v": 1}, nil
		case "finished":
			return map[string]any{"status": "finished", "updated_at": "18:00:10", "v": 2}, nil
		default:
			return map[string]any{"status": "live", "updated_at": "18:00:08", "v": 3}, nil
		}
	})

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
	}, 720, 320)
	defer tt.Close()

	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() >= 1 && tt.HasText("Refresh error · 2s")
	}, "first error with 2s exponential backoff")
	if sec, ok := rt.EffectiveRefreshSeconds("q", DefaultLivePolicy()); !ok || sec != 2 {
		t.Fatalf("expected 2s backoff after 1 error, got (%d, %v)", sec, ok)
	}

	tt.Advance(2 * time.Second)
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() >= 2 && tt.HasText("Refresh error · 4s")
	}, "second error with 4s exponential backoff")
	if sec, ok := rt.EffectiveRefreshSeconds("q", DefaultLivePolicy()); !ok || sec != 4 {
		t.Fatalf("expected 4s backoff after 2 errors, got (%d, %v)", sec, ok)
	}

	mu.Lock()
	mode = "live"
	mu.Unlock()
	tt.Advance(4 * time.Second)
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() >= 3 && tt.HasText("Live · 1s · 18:00:08")
	}, "backoff reset to 1s on recovery")

	mu.Lock()
	mode = "idle"
	mu.Unlock()
	tt.Advance(time.Second)
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() >= 4 && tt.HasText("Live · 5s · 18:00:05")
	}, "idle tier-1 slowdown to 5s")
	mu.Lock()
	fakeNow = fakeNow.Add(35 * time.Second)
	mu.Unlock()
	if sec, ok := rt.EffectiveRefreshSeconds("q", DefaultLivePolicy()); !ok || sec != 15 {
		t.Fatalf("expected idle tier-2 slowdown to 15s after 35s, got (%d, %v)", sec, ok)
	}
	noSlowPol := LivePolicy{MinRefreshSeconds: 1, IdleSlowdownSeconds: 0, AutoPauseInactive: true, MaxPollingQueries: 8}
	if sec, ok := rt.EffectiveRefreshSeconds("q", noSlowPol); !ok || sec != 1 {
		t.Fatalf("expected idle slowdown disabled when IdleSlowdownSeconds=0, got (%d, %v)", sec, ok)
	}

	mu.Lock()
	mode = "finished"
	mu.Unlock()
	if err := tt.Click("Refresh"); err != nil {
		t.Fatalf("click Refresh for finished status: %v", err)
	}
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return tt.HasText("Finished · 18:00:10") && tt.Timers() == 0
	}, "auto-stop with 0 timers on status==finished")

	finishedCalls := calls.Load()
	tt.Advance(10 * time.Second)
	if calls.Load() != finishedCalls {
		t.Fatalf("expected 0 polls after status==finished, before=%d after=%d", finishedCalls, calls.Load())
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUILiveToolbarPauseResumeRefreshAndCleanupCancel(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()
	src := `q = Query("stream.parse", {}, {v: 0}, 2)` + "\n" + `root = Text("Tick: " + q.v)`
	doc := ParseBatch(lib, src)

	var calls atomic.Int32
	var canceled atomic.Bool
	blockNext := make(chan struct{}, 1)
	hold := make(chan struct{})
	var shouldBlock atomic.Bool

	rt := NewRuntimeCtx(func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		n := calls.Add(1)
		if shouldBlock.Load() {
			select {
			case blockNext <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				canceled.Store(true)
				return nil, ctx.Err()
			case <-hold:
			}
		}
		return map[string]any{"status": "live", "updated_at": fmt.Sprintf("19:00:0%d", n), "v": n}, nil
	})

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
	}, 720, 320)

	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() >= 1 && tt.HasText("Live · 2s · 19:00:01")
	}, "initial live toolbar render")

	if err := tt.Click("Pause"); err != nil {
		t.Fatalf("click Pause button: %v", err)
	}
	tt.Frame()
	if !rt.LivePaused().Peek() || tt.Timers() != 0 || !tt.HasText("Paused") || !tt.HasText("Resume") {
		t.Fatalf("expected paused state and Resume button, paused=%v timers=%d texts=%v",
			rt.LivePaused().Peek(), tt.Timers(), tt.Texts())
	}
	beforeManual := calls.Load()

	if err := tt.Click("Refresh"); err != nil {
		t.Fatalf("click Refresh button: %v", err)
	}
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() > beforeManual && tt.HasText("Tick: 2")
	}, "manual Refresh click while paused")

	beforeResume := calls.Load()
	if err := tt.Click("Resume"); err != nil {
		t.Fatalf("click Resume button: %v", err)
	}
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() > beforeResume && !rt.LivePaused().Peek() && tt.HasText("Live · 2s") && tt.Timers() == 1
	}, "Resume click catch-up tick and live cadence")

	assertOpenUIReactiveClean(t, tt)

	shouldBlock.Store(true)
	if err := tt.Click("Refresh"); err != nil {
		t.Fatalf("click Refresh before cleanup: %v", err)
	}
	select {
	case <-blockNext:
	case <-time.After(time.Second):
		t.Fatal("expected blocked query before cleanup")
	}
	tt.Close()
	waitForCondition(t, 2*time.Second, nil, func() bool {
		return canceled.Load()
	}, "OnCleanup canceling in-flight query context")
	close(hold)
}

func TestOpenUIInFlightRemovalMixedSummaryAndChurnResilience(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()

	var nilRT *Runtime
	if s := nilRT.LiveSummary(DefaultLivePolicy()); s.Status != "idle" || s.ActiveCount != 0 {
		t.Fatalf("nil runtime LiveSummary = %+v, want idle", s)
	}
	emptyRT := NewRuntime(nil)
	if s := emptyRT.LiveSummary(DefaultLivePolicy()); s.Status != "idle" || s.ActiveCount != 0 {
		t.Fatalf("empty runtime LiveSummary = %+v, want idle", s)
	}

	mixedSrc := strings.Join([]string{
		`q1 = Query("t1", {}, 0, 1)`,
		`q2 = Query("t2", {}, 0, 2)`,
		`root = Stack([Text(q1), Text(q2)])`,
	}, "\n")
	mixedDoc := ParseBatch(lib, mixedSrc)
	mixedRT := NewRuntime(func(tool string, _ map[string]any) (any, error) {
		if tool == "t1" {
			return map[string]any{"status": "finished", "updated_at": "12:00:01"}, nil
		}
		return map[string]any{"status": "idle", "updated_at": "12:00:02"}, nil
	})
	mixedRT.SyncDocument(mixedDoc)
	sum := mixedRT.LiveSummary(DefaultLivePolicy())
	if sum.Status != "idle" || sum.ActiveCount != 1 || sum.LastUpdated != "12:00:02" {
		t.Fatalf("finished+idle LiveSummary = %+v, want status=idle active=1 updated=12:00:02", sum)
	}

	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	docWithQ := ParseBatch(lib, `q = Query("stream.parse", {}, {v: 0}, 1)`+"\n"+`root = Text("V: " + q.v)`)
	docWithoutQ := ParseBatch(lib, `root = Text("No query")`)

	rt := NewRuntimeCtx(func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		n := calls.Add(1)
		if n == 1 {
			started <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return map[string]any{"status": "finished", "updated_at": fmt.Sprintf("20:00:0%d", n), "v": n}, nil
	})
	hostPaused := ui.NewSignal(false)
	policySig := ui.NewSignal(DefaultLivePolicy())

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:     tokens,
			Doc:        docWithQ,
			Runtime:    rt,
			HostPaused: hostPaused,
			Policy:     policySig,
		})
	}, 720, 320)
	defer tt.Close()
	tt.Frame()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("expected initial in-flight query")
	}

	rt.SyncDocument(docWithoutQ)
	tt.Frame()
	if tt.Timers() != 0 || rt.isQueryInFlight("q") {
		t.Fatalf("expected 0 timers and cleared inFlight after removing q, timers=%d inFlight=%v", tt.Timers(), rt.isQueryInFlight("q"))
	}
	close(release)

	rt.SyncDocument(docWithQ)
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return calls.Load() >= 2 && tt.HasText("Finished · 20:00:02") && tt.Timers() == 0
	}, "re-added query finishes cleanly without inFlight leak")

	finishedCalls := calls.Load()
	for _, p := range []int{2, 5, 1} {
		hostPaused.Set(true)
		tt.Frame()
		policySig.Set(LivePolicy{MinRefreshSeconds: p, IdleSlowdownSeconds: 30, AutoPauseInactive: true, MaxPollingQueries: 8})
		hostPaused.Set(false)
		tt.Frame()
	}
	if calls.Load() != finishedCalls || tt.Timers() != 0 {
		t.Fatalf("expected finished query to stay 0-poll across HostPaused/Policy churn: calls=%d->%d timers=%d",
			finishedCalls, calls.Load(), tt.Timers())
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUISyncExecPreemptsAsyncAndDependentPollingRespectsDeps(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()

	src := strings.Join([]string{
		`$filter = "old"`,
		`q = Query("search", {f: $filter}, "init", 1)`,
		`root = Text("Result: " + q)`,
	}, "\n")
	doc := ParseBatch(lib, src)

	oldStarted := make(chan struct{}, 1)
	releaseOld := make(chan struct{})
	var oldCanceled atomic.Bool
	rt := NewRuntimeCtx(func(ctx context.Context, _ string, args map[string]any) (any, error) {
		if args["f"] == "old" {
			oldStarted <- struct{}{}
			select {
			case <-ctx.Done():
				oldCanceled.Store(true)
			case <-releaseOld:
			}
			return "res-old", nil
		}
		return fmt.Sprintf("res-%v", args["f"]), nil
	})
	rt.bindDocumentQuiet(doc)

	rt.RefreshQueryAsync("q", nil)
	select {
	case <-oldStarted:
	case <-time.After(time.Second):
		t.Fatal("expected async query for old filter to start")
	}

	rt.SetState("$filter", "new")
	if got := rt.EvaluateCurrent().Root.Props["text"]; got != "Result: res-new" {
		t.Fatalf("after SetState got %#v, want Result: res-new", got)
	}
	close(releaseOld)
	waitForCondition(t, 2*time.Second, nil, func() bool {
		return oldCanceled.Load()
	}, "sync execQuery canceling stale async query")
	time.Sleep(25 * time.Millisecond)
	if got := rt.EvaluateCurrent().Root.Props["text"]; got != "Result: res-new" {
		t.Fatalf("stale async overwrote sync result: got %#v, want Result: res-new", got)
	}

	depSrc := strings.Join([]string{
		`q1 = Query("fetchRoot", {}, "UNLOADED_DEFAULT", 5)`,
		`q2 = Query("fetchDetail", {key: q1}, "pending", 1)`,
		`root = Stack([Text("R: " + q1), Text("D: " + q2)])`,
	}, "\n")
	depDoc := ParseBatch(lib, depSrc)
	var failRoot atomic.Bool
	failRoot.Store(true)
	var detailCalls atomic.Int32
	var seenKeys []string
	var keyMu sync.Mutex

	depRT := NewRuntimeCtx(func(_ context.Context, tool string, args map[string]any) (any, error) {
		if tool == "fetchRoot" {
			if failRoot.Load() {
				return nil, errors.New("root unavailable")
			}
			return "LIVE_KEY", nil
		}
		detailCalls.Add(1)
		keyMu.Lock()
		seenKeys = append(seenKeys, fmt.Sprint(args["key"]))
		keyMu.Unlock()
		return fmt.Sprintf("detail-%v", args["key"]), nil
	})
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: depDoc, Runtime: depRT})
	}, 720, 320)
	defer tt.Close()

	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		_, hasErr := depRT.QueryErrors()["q1"]
		return hasErr
	}, "q1 initial failure")

	depRT.RefreshQueryAsync("q2", nil)
	tt.Advance(3 * time.Second)
	tt.Frame()
	if got := detailCalls.Load(); got != 0 {
		t.Fatalf("expected dependent polling query q2 blocked while q1 failed, got %d calls (keys=%v)", got, seenKeys)
	}

	failRoot.Store(false)
	if err := tt.Click("Refresh"); err != nil {
		t.Fatalf("click Refresh after q1 recovery: %v", err)
	}
	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return detailCalls.Load() >= 1 && tt.HasText("D: detail-LIVE_KEY")
	}, "q2 cascading after q1 recovery")
	keyMu.Lock()
	for _, k := range seenKeys {
		if k == "UNLOADED_DEFAULT" {
			t.Fatalf("q2 executed with q1 unloaded default: keys=%v", seenKeys)
		}
	}
	keyMu.Unlock()
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUIObjectPropsForSVGAndReactiveState(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()
	src := strings.Join([]string{
		`$svgTone = "accent"`,
		`g1 = G([` +
			`Rect({x: 14, y: 12, width: 120, height: 48, rx: 6, fill: $svgTone, stroke: "border", "stroke-width": 1.5}), ` +
			`Circle({cx: 190, cy: 36, r: 20, fill: "info"}), ` +
			`Ellipse({cx: 260, cy: 36, rx: 22, ry: 12, fill: "success"}), ` +
			`Line({x1: 134, y1: 36, x2: 168, y2: 36, stroke: "accent", strokeWidth: 2, markerEnd: "arrow"})` +
			`], {transform: "translate(0, 4)"})`,
		`g2 = G({children: [` +
			`Path({d: "M 20 110 Q 90 80 160 110", stroke: "warning", strokeWidth: 2, markerEnd: "arrow"}), ` +
			`Polyline({points: "180,110 210,92 240,110", stroke: "info", strokeWidth: 2}), ` +
			`Polygon({points: "270,94 292,114 252,114", fill: "error"}), ` +
			`SvgText({x: 74, y: 40, text: "Node", fontSize: 12, fill: "fg", "text-anchor": "middle", fontWeight: "600"})` +
			`]})`,
		`vec = Svg({children: [g1, g2], viewBox: "0 0 450 174", title: "Object Props SVG", height: 180})`,
		`btn = Button({label: "Switch Warning", action: Action([@Set($svgTone, "warning")])})`,
		`root = Stack([btn, vec])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected parse errors for object-props SVG: %+v", doc.Errors)
	}
	stackChildren := toNodeSlice(doc.Root.Props["children"])
	if len(stackChildren) != 2 || stackChildren[1].Type != "Svg" {
		t.Fatalf("unexpected root children: %+v", stackChildren)
	}
	svgInitial := SerializeDeclarativeSVG(stackChildren[1], tokens.Palette)
	for _, want := range []string{
		`viewBox="0 0 450 174"`,
		`transform="translate(0, 4)"`,
		`<rect x="14" y="12" width="120" height="48" rx="6"`,
		`stroke-width="1.5"`,
		`<circle cx="190" cy="36" r="20"`,
		`<ellipse cx="260" cy="36" rx="22" ry="12"`,
		`<line x1="134" y1="36" x2="168" y2="36"`,
		`marker-end="url(#arrow-`,
		`<path d="M 20 110 Q 90 80 160 110"`,
		`<polyline points="180,110 210,92 240,110"`,
		`<polygon points="270,94 292,114 252,114"`,
		`<text x="74" y="40" font-size="12"`,
		`text-anchor="middle"`,
		`>Node</text>`,
	} {
		if !strings.Contains(svgInitial, want) {
			t.Fatalf("serialized SVG missing %q\ngot: %s", want, svgInitial)
		}
	}

	rt := NewRuntime(nil)
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
	}, 720, 460)
	defer tt.Close()
	tt.Frame()
	if !tt.HasText("Object Props SVG") {
		t.Fatalf("expected rendered SVG title, texts=%v", tt.Texts())
	}
	if err := tt.Click("Switch Warning"); err != nil {
		t.Fatalf("click Switch Warning: %v", err)
	}
	tt.Frame()
	if got := rt.StateSnapshot()["$svgTone"]; got != "warning" {
		t.Fatalf("$svgTone after click = %v, want warning", got)
	}
	assertOpenUIReactiveClean(t, tt)

	badDoc := ParseBatch(lib, `root = Svg([Rect({width: 100, height: 40})])`)
	hasMissing := false
	for _, d := range badDoc.Errors {
		if d.Code == "missing-required" && d.Component == "Rect" {
			hasMissing = true
			break
		}
	}
	if !hasMissing {
		t.Fatalf("expected missing-required diagnostic for Rect without x/y, got %+v", badDoc.Errors)
	}
}

func TestOpenUIReferenceDocCoversEveryCatalogComponentAndFunction(t *testing.T) {
	files := home.OpenUISkillFiles()
	if len(files) < 6 {
		t.Fatalf("expected modular declarative-generative-ui skill + 5 reference files, got %d", len(files))
	}
	var merged strings.Builder
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasPrefix(rel, "references/") {
			continue
		}
		merged.WriteString(files[rel])
		merged.WriteByte('\n')
	}
	ref := merged.String()
	lib := DefaultNeoWarpLibrary()
	for name, spec := range lib.Components {
		sigPrefix := "`" + name + "("
		rest := ref
		matched := false
		for {
			idx := strings.Index(rest, sigPrefix)
			if idx < 0 {
				break
			}
			after := rest[idx+len(sigPrefix):]
			end := strings.IndexByte(after, ')')
			if end < 0 {
				break
			}
			sigParams := after[:end]
			allProps := true
			for _, ps := range spec.Props {
				if !strings.Contains(sigParams, ps.Name) {
					allProps = false
					break
				}
			}
			if allProps {
				matched = true
				break
			}
			rest = after[end+1:]
		}
		if !matched {
			t.Fatalf("skills/declarative-generative-ui/references/*.md missing complete signature for %s", name)
		}
	}
	for _, fnName := range StdlibFunctionNames() {
		sigPrefix := "`@" + fnName + "("
		if !strings.Contains(ref, sigPrefix) {
			t.Fatalf("skills/declarative-generative-ui/references/functions.md missing explicit @Function signature %q", sigPrefix)
		}
	}
}

func TestOpenUIAsyncInteractionsAndReactiveWidgetsAndContrast(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := kit.ResolveTokensOrDefault(kit.Tokens{})

	asyncSrc := strings.Join([]string{
		`$q = "init"`,
		`data = Query("search", {q: $q}, [])`,
		`mut = Mutation("save", {q: $q})`,
		`root = Stack([Input("q", "query", $q), Button("Save", Action([@Run(mut)]))])`,
	}, "\n")
	asyncDoc := ParseBatch(lib, asyncSrc)
	var calls atomic.Int32
	rtAsync := NewRuntimeCtx(func(_ context.Context, _ string, _ map[string]any) (any, error) {
		calls.Add(1)
		time.Sleep(80 * time.Millisecond)
		return []any{"ok"}, nil
	})
	rtAsync.SyncDocument(asyncDoc)
	ttAsync := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: asyncDoc, Runtime: rtAsync})
	}, 720, 480)
	defer ttAsync.Close()
	ttAsync.Frame()
	if err := ttAsync.Focus("q"); err != nil {
		t.Fatalf("focus q: %v", err)
	}
	t0 := time.Now()
	ttAsync.Type("x")
	if dur := time.Since(t0); dur > 40*time.Millisecond {
		t.Fatalf("SetState via typing blocked UI thread for %v", dur)
	}
	t1 := time.Now()
	if err := ttAsync.Click("Save"); err != nil {
		t.Fatalf("click Save: %v", err)
	}
	if dur := time.Since(t1); dur > 40*time.Millisecond {
		t.Fatalf("@Run(mut) blocked UI thread for %v", dur)
	}
	assertOpenUIReactiveClean(t, ttAsync)

	widgetSrc := strings.Join([]string{
		`$val = 100`,
		`$sel = "a"`,
		`$sec = 30`,
		`$share = 20`,
		`$tick = 1`,
		`$opts = [{value: "a", label: "OptA"}, {value: "b", label: "OptB"}]`,
		`root = Stack([`,
		`  KPI("Revenue", $val, "", 50, "up", "currency"),`,
		`  Goal("Target", $val, 200),`,
		`  Timer($sec, "Countdown", false),`,
		`  Breakdown([{label: "A", value: $share}, {label: "B", value: 80}], "%", 100, "Split"),`,
		`  OptionCards("opt", $opts, $sel),`,
		`  Table([Col("Name", ["Alpha", "Beta", "Gamma"]), Col("Tick", [$tick, $tick+1, $tick+2])], true, 2),`,
		`  Button("UpdateAll", Action([@Set($val, 250), @Set($sel, "b"), @Set($sec, 90), @Set($share, 80), @Set($tick, 2)]))`,
		`])`,
	}, "\n")
	widgetDoc := ParseBatch(lib, widgetSrc)
	rtW := NewRuntime(nil)
	rtW.SyncDocument(widgetDoc)
	ttW := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: widgetDoc, Runtime: rtW})
	}, 800, 720)
	defer ttW.Close()
	ttW.Frame()

	if err := ttW.Focus("Search table"); err != nil {
		t.Fatalf("focus Search table: %v", err)
	}
	ttW.Type("Gamma")
	ttW.Frame()
	if err := ttW.Click("UpdateAll"); err != nil {
		t.Fatalf("click UpdateAll: %v", err)
	}
	ttW.Frame()
	if !ttW.HasText("$250.00") || !ttW.HasText("250 / 200") || !ttW.HasText("1:30") || !ttW.HasText("80% (50.0%)") {
		t.Fatalf("reactive KPI/Goal/Timer/Breakdown failed to update: texts=%v", ttW.Texts())
	}
	if !ttW.HasText("Gamma") || ttW.HasText("Alpha") {
		t.Fatalf("reactive Table update wiped search filter: texts=%v", ttW.Texts())
	}
	snap := rtW.FormStateSnapshot("")
	if optEntry, ok := snap["opt"].(map[string]any); !ok || optEntry["value"] != "b" {
		t.Fatalf("OptionCards form field stale after $sel update: %+v", snap["opt"])
	}
	assertOpenUIReactiveClean(t, ttW)

	hostPaused := ui.NewSignal(false)
	timerDoc := ParseBatch(lib, `root = Timer(10, "Tick", true)`)
	rtT := NewRuntime(nil)
	rtT.SyncDocument(timerDoc)
	ttT := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: tokens, Doc: timerDoc, Runtime: rtT, HostPaused: hostPaused})
	}, 400, 200)
	ttT.Frame()
	hostPaused.Set(true)
	ttT.Frame()
	if ttT.Timers() != 0 {
		t.Fatalf("Timer kept ticking while HostPaused=true: timers=%d", ttT.Timers())
	}
	ttT.Close()

	for _, id := range []string{theme.LightThemeID, theme.DarkThemeID} {
		th := theme.ResolveBuiltin(id)
		ot := resolveOpenUITokens(kit.Tokens{Palette: th.Palette()})
		card := theme.RGBA{R: ot.cardBG.R, G: ot.cardBG.G, B: ot.cardBG.B, A: 255}
		for name, col := range map[string]theme.RGBA{
			"bodyInk":    {R: ot.bodyInk.R, G: ot.bodyInk.G, B: ot.bodyInk.B, A: 255},
			"mutedInk":   {R: ot.mutedInk.R, G: ot.mutedInk.G, B: ot.mutedInk.B, A: 255},
			"hintInk":    {R: ot.hintInk.R, G: ot.hintInk.G, B: ot.hintInk.B, A: 255},
			"warnInk":    {R: ot.warnInk.R, G: ot.warnInk.G, B: ot.warnInk.B, A: 255},
			"errorInk":   {R: ot.errorInk.R, G: ot.errorInk.G, B: ot.errorInk.B, A: 255},
			"successInk": {R: ot.successInk.R, G: ot.successInk.G, B: ot.successInk.B, A: 255},
			"infoInk":    {R: ot.infoInk.R, G: ot.infoInk.G, B: ot.infoInk.B, A: 255},
		} {
			if ratio := theme.ContrastRatio(col, card); ratio < theme.MinContrastText {
				t.Fatalf("theme=%s %s contrast %.2f < %.1f", id, name, ratio, theme.MinContrastText)
			}
		}
		errInk := theme.RGBA{R: ot.errorInk.R, G: ot.errorInk.G, B: ot.errorInk.B, A: 255}
		dangerBG := theme.Blend(card, theme.RGBA{R: ot.errorTint.R, G: ot.errorTint.G, B: ot.errorTint.B, A: ot.errorTint.A})
		if ratio := theme.ContrastRatio(errInk, dangerBG); ratio < theme.MinContrastText {
			t.Fatalf("theme=%s danger button contrast %.2f < %.1f", id, ratio, theme.MinContrastText)
		}
	}
}

func TestOpenUICycle2AsyncQueriesWidgetScopeAndReactiveEmptyComponents(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()

	t.Run("launchQueryAsync-cancels-stale-inflight-on-reverted-args", func(t *testing.T) {
		src := strings.Join([]string{
			`$filter = "a"`,
			`q = Query("search", {f: $filter}, "loading")`,
			`root = Stack([`,
			`  Text(q),`,
			`  Button("ToB", Action([@Set($filter, "b")])),`,
			`  Button("ToA", Action([@Set($filter, "a")]))`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		gateB := make(chan struct{})
		bStarted := make(chan struct{}, 1)
		rt := NewRuntimeCtx(func(ctx context.Context, _ string, args map[string]any) (any, error) {
			if args["f"] == "b" {
				select {
				case bStarted <- struct{}{}:
				default:
				}
				select {
				case <-gateB:
					return "RESULT_B", nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return "RESULT_A", nil
		})
		rt.SyncDocument(doc)
		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
		}, 600, 300)
		defer tt.Close()
		waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
			return tt.HasText("RESULT_A")
		}, "initial RESULT_A")

		if err := tt.Click("ToB"); err != nil {
			t.Fatalf("click ToB: %v", err)
		}
		tt.Frame()
		select {
		case <-bStarted:
		case <-time.After(time.Second):
			t.Fatal("query b never started")
		}
		if err := tt.Click("ToA"); err != nil {
			t.Fatalf("click ToA: %v", err)
		}
		tt.Frame()
		close(gateB)
		time.Sleep(40 * time.Millisecond)
		tt.Frame()
		if !tt.HasText("RESULT_A") || tt.HasText("RESULT_B") {
			t.Fatalf("stale query B overwrote reverted filter A: texts=%v", tt.Texts())
		}
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("run-query-action-plan-inflight-dependents-and-cancel", func(t *testing.T) {
		srcA := strings.Join([]string{
			`$done = "no"`,
			`q = Query("fetch", {}, "init")`,
			`root = Stack([Text($done), Button("Go", Action([@Run(q), @Set($done, "yes")]))])`,
		}, "\n")
		docA := ParseBatch(lib, srcA)
		gate := make(chan struct{})
		started := make(chan struct{}, 2)
		var callNum atomic.Int32
		rtA := NewRuntimeCtx(func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			n := callNum.Add(1)
			if n == 1 {
				started <- struct{}{}
				select {
				case <-gate:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return fmt.Sprintf("v%d", n), nil
		})
		ttA := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: docA, Runtime: rtA})
		}, 600, 300)
		defer ttA.Close()
		ttA.Frame()
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("initial query never started")
		}
		if err := ttA.Click("Go"); err != nil {
			t.Fatalf("click Go: %v", err)
		}
		ttA.Frame()
		close(gate)
		waitForCondition(t, 2*time.Second, ttA.Frame, func() bool {
			return rtA.GetState("$done") == "yes" && callNum.Load() >= 2
		}, "in-flight @Run(q) continuation after refetch")

		srcB := strings.Join([]string{
			`parent = Query("p", {}, "p0")`,
			`child1 = Query("c1", {p: parent}, "c10")`,
			`child2 = Query("c2", {p: parent}, "c20")`,
			`root = Stack([Text(child1), Text(child2), Button("Send", Action([@Run(parent), @ToAssistant("sent")]))])`,
		}, "\n")
		docB := ParseBatch(lib, srcB)
		rtB := NewRuntimeCtx(func(_ context.Context, tool string, _ map[string]any) (any, error) {
			return tool + "_ok", nil
		})
		rtB.SyncDocument(docB)
		var eventsB atomic.Int32
		ttB := ui.NewTester(func() {
			RenderDocument(RenderProps{
				Tokens:  tokens,
				Doc:     docB,
				Runtime: rtB,
				OnAction: func(ev ActionEvent) {
					if ev.Type == "continue_conversation" {
						eventsB.Add(1)
					}
				},
			})
		}, 600, 300)
		defer ttB.Close()
		waitForCondition(t, 2*time.Second, ttB.Frame, func() bool {
			return ttB.HasText("c1_ok") && ttB.HasText("c2_ok")
		}, "dependent queries initial load")
		if err := ttB.Click("Send"); err != nil {
			t.Fatalf("click Send: %v", err)
		}
		waitForCondition(t, 2*time.Second, ttB.Frame, func() bool {
			return eventsB.Load() == 1
		}, "@ToAssistant fired once")
		for range 8 {
			time.Sleep(15 * time.Millisecond)
			ttB.Frame()
		}
		if got := eventsB.Load(); got != 1 {
			t.Fatalf("@Run(parent) with dependents fired @ToAssistant %d times, want 1", got)
		}

		srcC := strings.Join([]string{
			`q = Query("fetch", {}, "init")`,
			`root = Stack([Text(q), Button("Go", Action([@Run(q), @ToAssistant("after-cancel")]))])`,
		}, "\n")
		docC := ParseBatch(lib, srcC)
		var callsC atomic.Int32
		gateC := make(chan struct{})
		secondStarted := make(chan struct{}, 1)
		rtC := NewRuntimeCtx(func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			if callsC.Add(1) >= 2 {
				select {
				case secondStarted <- struct{}{}:
				default:
				}
				select {
				case <-gateC:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return "ok", nil
		})
		var eventsC atomic.Int32
		ttC := ui.NewTester(func() {
			RenderDocument(RenderProps{
				Tokens:  tokens,
				Doc:     docC,
				Runtime: rtC,
				OnAction: func(ev ActionEvent) {
					if ev.Type == "continue_conversation" {
						eventsC.Add(1)
					}
				},
			})
		}, 600, 300)
		defer ttC.Close()
		waitForCondition(t, 2*time.Second, ttC.Frame, func() bool {
			return ttC.HasText("ok")
		}, "initial ok")
		if err := ttC.Click("Go"); err != nil {
			t.Fatalf("click Go: %v", err)
		}
		ttC.Frame()
		select {
		case <-secondStarted:
		case <-time.After(time.Second):
			t.Fatal("second query never started")
		}
		rtC.CancelInFlight()
		close(gateC)
		for range 8 {
			time.Sleep(15 * time.Millisecond)
			ttC.Frame()
		}
		if got := eventsC.Load(); got != 0 {
			t.Fatalf("cancelled @Run(q) fired @ToAssistant %d times, want 0", got)
		}
	})

	t.Run("scoped-widget-keys-preserve-state-and-prune-on-sync", func(t *testing.T) {
		src := strings.Join([]string{
			`side = Collapsible("Details", [Text("Outer Details")], false)`,
			`tabs = Tabs([`,
			`  TabItem("a", "Tab A", [Collapsible("Details", [Text("Inner A")], false)]),`,
			`  TabItem("b", "Tab B", [Collapsible("Details", [Text("Inner B")], false)])`,
			`], "a")`,
			`root = Stack([tabs, side])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		rt := NewRuntime(nil)
		rt.SyncDocument(doc)
		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
		}, 600, 400)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Details"); err != nil {
			t.Fatalf("click Details: %v", err)
		}
		tt.Frame()
		if !tt.HasText("Inner A") || tt.HasText("Outer Details") {
			t.Fatalf("expected only Inner A expanded: texts=%v", tt.Texts())
		}
		rt.mu.RLock()
		countBefore := len(rt.widgetStates)
		rt.mu.RUnlock()

		for range 3 {
			if err := tt.Click("Tab Tab B"); err != nil {
				t.Fatalf("click Tab B: %v", err)
			}
			tt.Frame()
			if err := tt.Click("Tab Tab A"); err != nil {
				t.Fatalf("click Tab A: %v", err)
			}
			tt.Frame()
		}
		if !tt.HasText("Inner A") {
			t.Fatalf("Tab switch wiped Collapsible state: texts=%v", tt.Texts())
		}
		rt.mu.RLock()
		countAfter := len(rt.widgetStates)
		rt.mu.RUnlock()
		if countAfter > countBefore+1 {
			t.Fatalf("widgetStates leaked across tab switches: before=%d after=%d", countBefore, countAfter)
		}

		trimmedDoc := ParseBatch(lib, `root = Text("Replaced")`)
		rt.SyncDocument(trimmedDoc)
		tt.Frame()
		rt.mu.RLock()
		remaining := len(rt.widgetStates)
		rt.mu.RUnlock()
		if remaining != 0 {
			t.Fatalf("SyncDocument failed to prune removed statement widgetStates: remaining=%d", remaining)
		}
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("reactive-empty-table-segmented-grid-and-editable-table", func(t *testing.T) {
		src := strings.Join([]string{
			`$ready = false`,
			`$items = []`,
			`$rows = []`,
			`$ping = 0`,
			`cols = $ready ? [Col("Name", ["Alice", "Bob"])] : []`,
			`cards = @Each($items, "it", Text("Card:" + it))`,
			`root = Form("f1", [`,
			`  Table(cols),`,
			`  SegmentedControl($items, "s1", "seg"),`,
			`  Grid(cards, 2),`,
			`  EditableTable("tbl", ["Name"], $rows),`,
			`  Button("Load", Action([@Set($ready, true), @Set($items, ["One", "Two"]), @Set($rows, [{Name: "Alice"}])])),`,
			`  Button("Ping", Action([@Set($ping, 1), @Set($rows, [{Name: "ServerOverwrite"}])]))`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		rt := NewRuntime(nil)
		rt.SyncDocument(doc)
		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
		}, 700, 600)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Load"); err != nil {
			t.Fatalf("click Load: %v", err)
		}
		tt.Frame()
		if !tt.HasText("Alice") || !tt.HasText("One") || !tt.HasText("Card:One") || !tt.HasText("Card:Two") {
			t.Fatalf("reactive initially-empty components stayed blank: texts=%v", tt.Texts())
		}
		snap := rt.FormStateSnapshot("f1")
		f1 := snap["f1"].(map[string]any)
		tbl := f1["tbl"].(map[string]any)
		rows := tbl["value"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["Name"] != "Alice" {
			t.Fatalf("EditableTable form snapshot stale after load: %+v", tbl)
		}

		cellRect, ok := tt.Find("tbl[0].Name")
		if !ok {
			t.Fatalf("missing EditableTable input cell")
		}
		tt.ClickAt(ui.Point{X: cellRect.X + 8, Y: cellRect.Y + cellRect.H/2})
		tt.Type("Edited")
		tt.Frame()
		if err := tt.Click("Ping"); err != nil {
			t.Fatalf("click Ping: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Save changes"); err != nil {
			t.Fatalf("click Save changes: %v", err)
		}
		tt.Frame()
		snap2 := rt.FormStateSnapshot("f1")
		rows2 := snap2["f1"].(map[string]any)["tbl"].(map[string]any)["value"].([]any)
		gotName, _ := rows2[0].(map[string]any)["Name"].(string)
		if !strings.Contains(gotName, "Edited") {
			t.Fatalf("EditableTable unsaved edit lost on reactive update: got %q", gotName)
		}
		assertOpenUIReactiveClean(t, tt)
	})
}

func TestOpenUICycle3Regressions(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := kit.Tokens{Palette: theme.ResolveBuiltin(theme.DarkThemeID).Palette()}

	t.Run("unrelated-state-change-preserves-inflight-forced-refresh", func(t *testing.T) {
		src := strings.Join([]string{
			`$filter = "a"`,
			`$note = "init"`,
			`q = Query("fetch", {f: $filter}, "loading")`,
			`root = Stack([`,
			`  Text(q),`,
			`  Button("RefreshAndSend", Action([@Run(q), @ToAssistant("SENT:" + q)])),`,
			`  Button("TouchNote", Action([@Set($note, "edited")]))`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		var calls atomic.Int32
		gate2 := make(chan struct{})
		call2Started := make(chan struct{}, 1)
		var call2Cancelled atomic.Bool
		rt := NewRuntimeCtx(func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			if calls.Add(1) == 1 {
				return "V1", nil
			}
			select {
			case call2Started <- struct{}{}:
			default:
			}
			select {
			case <-gate2:
				return "V2", nil
			case <-ctx.Done():
				call2Cancelled.Store(true)
				return nil, ctx.Err()
			}
		})
		rt.SyncDocument(doc)

		var events []ActionEvent
		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{
				Tokens:   tokens,
				Doc:      doc,
				Runtime:  rt,
				OnAction: func(ev ActionEvent) { events = append(events, ev) },
			})
		}, 600, 400)
		defer tt.Close()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if tt.HasText("V1") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !tt.HasText("V1") {
			t.Fatalf("initial V1 did not load: texts=%v", tt.Texts())
		}
		if err := tt.Click("RefreshAndSend"); err != nil {
			t.Fatalf("click RefreshAndSend: %v", err)
		}
		tt.Frame()
		select {
		case <-call2Started:
		case <-time.After(2 * time.Second):
			t.Fatal("forced refresh did not start")
		}
		if err := tt.Click("TouchNote"); err != nil {
			t.Fatalf("click TouchNote: %v", err)
		}
		tt.Frame()
		close(gate2)
		deadline = time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if len(events) > 0 && tt.HasText("V2") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if call2Cancelled.Load() || len(events) != 1 || events[0].HumanFriendlyMessage != "SENT:V2" {
			t.Fatalf("unrelated state change disrupted forced refresh: cancelled=%v events=%+v", call2Cancelled.Load(), events)
		}
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("execquery-clears-stale-async-querydone-callbacks", func(t *testing.T) {
		src := strings.Join([]string{
			`$x = 1`,
			`q = Query("fetch", {x: $x}, "init")`,
			`root = Stack([`,
			`  Text(q),`,
			`  Button("RunAndSend", Action([@Run(q), @ToAssistant("STALE_ACTION")]))`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		var callNum atomic.Int32
		gateRun := make(chan struct{})
		runStarted := make(chan struct{}, 1)
		rt := NewRuntimeCtx(func(ctx context.Context, _ string, _ map[string]any) (any, error) {
			n := callNum.Add(1)
			if n == 1 {
				return "INIT", nil
			}
			if n == 2 {
				select {
				case runStarted <- struct{}{}:
				default:
				}
				select {
				case <-gateRun:
					return "RUN2", nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return fmt.Sprintf("V%d", n), nil
		})
		rt.SyncDocument(doc)

		var events []ActionEvent
		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{
				Tokens:   tokens,
				Doc:      doc,
				Runtime:  rt,
				OnAction: func(ev ActionEvent) { events = append(events, ev) },
			})
		}, 500, 300)
		defer tt.Close()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Frame()
			if tt.HasText("INIT") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := tt.Click("RunAndSend"); err != nil {
			t.Fatalf("click RunAndSend: %v", err)
		}
		tt.Frame()
		select {
		case <-runStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("async @Run(q) did not start")
		}
		rt.RefreshQuery("q")
		close(gateRun)
		time.Sleep(30 * time.Millisecond)
		tt.Frame()
		rt.RefreshQueryAsync("q", nil)
		time.Sleep(50 * time.Millisecond)
		tt.Frame()
		if len(events) != 0 {
			t.Fatalf("stale queryDone callback replayed after sync execQuery cancellation: events=%+v", events)
		}
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("lazy-panels-preserve-state-and-reset-render-budget", func(t *testing.T) {
		collapsibleSrc := strings.Join([]string{
			`t1 = TabItem("a", "TabA", [Text("CONTENT_A")])`,
			`t2 = TabItem("b", "TabB", [Text("CONTENT_B")])`,
			`root = Collapsible("More", [Tabs([t1, t2])], false)`,
		}, "\n")
		doc := ParseBatch(lib, collapsibleSrc)
		rt := NewRuntime(nil)
		rt.SyncDocument(doc)
		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
		}, 600, 400)
		tt.Frame()
		for _, lbl := range []string{"More", "Tab TabB", "More", "More"} {
			if err := tt.Click(lbl); err != nil {
				tt.Close()
				t.Fatalf("click %q: %v", lbl, err)
			}
			tt.Frame()
		}
		if !tt.HasText("CONTENT_B") {
			tt.Close()
			t.Fatalf("Collapsible reopen lost inner Tabs state: texts=%v", tt.Texts())
		}
		assertOpenUIReactiveClean(t, tt)
		tt.Close()

		modalPopSrc := strings.Join([]string{
			`$openM = false`,
			`$openP = false`,
			`m1 = TabItem("a", "MTabA", [Text("MOD_A")])`,
			`m2 = TabItem("b", "MTabB", [Text("MOD_B")])`,
			`p1 = TabItem("a", "PTabA", [Text("POP_A")])`,
			`p2 = TabItem("b", "PTabB", [Text("POP_B")])`,
			`root = Stack([`,
			`  Button("OpenModal", Action([@Set($openM, true)])),`,
			`  Modal("Details", [Tabs([m1, m2])], $openM),`,
			`  Popover(Text("TriggerPop"), [Tabs([p1, p2])], $openP)`,
			`])`,
		}, "\n")
		docMP := ParseBatch(lib, modalPopSrc)
		rtMP := NewRuntime(nil)
		rtMP.SyncDocument(docMP)
		ttMP := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: docMP, Runtime: rtMP})
		}, 700, 500)
		ttMP.Frame()
		for _, lbl := range []string{"OpenModal", "Tab MTabB", "Close modal", "OpenModal"} {
			if err := ttMP.Click(lbl); err != nil {
				ttMP.Close()
				t.Fatalf("modal click %q: %v", lbl, err)
			}
			ttMP.Frame()
		}
		if !ttMP.HasText("MOD_B") {
			ttMP.Close()
			t.Fatalf("Modal reopen lost inner Tabs state: texts=%v", ttMP.Texts())
		}
		if err := ttMP.Click("Close modal"); err != nil {
			ttMP.Close()
			t.Fatalf("Close modal: %v", err)
		}
		ttMP.Frame()
		for _, lbl := range []string{"Popover trigger", "Tab PTabB"} {
			if err := ttMP.Click(lbl); err != nil {
				ttMP.Close()
				t.Fatalf("popover click %q: %v", lbl, err)
			}
			ttMP.Frame()
		}
		rtMP.SetState("$openP", false)
		ttMP.Frame()
		rtMP.SetState("$openP", true)
		ttMP.Frame()
		if !ttMP.HasText("POP_B") {
			ttMP.Close()
			t.Fatalf("Popover reopen lost inner Tabs state: texts=%v", ttMP.Texts())
		}
		assertOpenUIReactiveClean(t, ttMP)
		ttMP.Close()

		var b strings.Builder
		b.WriteString(`root = Collapsible("Panel", [`)
		for i := 0; i < 120; i++ {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, `Text("item-%d")`, i)
		}
		b.WriteString(`], false)`)
		docC := ParseBatch(lib, b.String())
		rtC := NewRuntime(nil)
		rtC.SyncDocument(docC)
		ttC := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: docC, Runtime: rtC})
		}, 600, 600)
		ttC.Frame()
		for i := 0; i < 20; i++ {
			if err := ttC.Click("Panel"); err != nil {
				ttC.Close()
				t.Fatalf("collapsible open #%d: %v", i, err)
			}
			ttC.Frame()
			if i < 19 {
				if err := ttC.Click("Panel"); err != nil {
					ttC.Close()
					t.Fatalf("collapsible close #%d: %v", i, err)
				}
				ttC.Frame()
			}
		}
		if !ttC.HasText("item-119") {
			ttC.Close()
			t.Fatalf("Collapsible toggle exhausted render budget: texts tail=%v", ttC.Texts()[max(0, len(ttC.Texts())-5):])
		}
		ttC.Close()

		var kids []string
		var choices []string
		for i := 0; i < 120; i++ {
			kids = append(kids, fmt.Sprintf(`{id: "c%d", label: "Child %d"}`, i, i))
			choices = append(choices, fmt.Sprintf(`{value: "v%d", label: "Opt %d"}`, i, i))
		}
		treeSrc := fmt.Sprintf(`root = Tree([{id: "p", label: "Parent", children: [%s]}])`, strings.Join(kids, ", "))
		docT := ParseBatch(lib, treeSrc)
		rtT := NewRuntime(nil)
		rtT.SyncDocument(docT)
		ttT := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: docT, Runtime: rtT})
		}, 600, 600)
		ttT.Frame()
		for i := 0; i < 20; i++ {
			if err := ttT.Click("Parent"); err != nil {
				ttT.Close()
				t.Fatalf("tree collapse #%d: %v", i, err)
			}
			ttT.Frame()
			if err := ttT.Click("Parent"); err != nil {
				ttT.Close()
				t.Fatalf("tree expand #%d: %v", i, err)
			}
			ttT.Frame()
		}
		if !ttT.HasText("Child 119") {
			ttT.Close()
			t.Fatalf("Tree toggle exhausted render budget: texts tail=%v", ttT.Texts()[max(0, len(ttT.Texts())-5):])
		}
		ttT.Close()

		choiceSrc := fmt.Sprintf(`root = Choice("pick", [%s])`, strings.Join(choices, ", "))
		docCh := ParseBatch(lib, choiceSrc)
		rtCh := NewRuntime(nil)
		rtCh.SyncDocument(docCh)
		ttCh := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: docCh, Runtime: rtCh})
		}, 600, 600)
		ttCh.Frame()
		for i := 0; i < 20; i++ {
			if err := ttCh.Click("Opt 0"); err != nil {
				ttCh.Close()
				t.Fatalf("choice select #%d: %v", i, err)
			}
			ttCh.Frame()
			if err := ttCh.Click("Change"); err != nil {
				ttCh.Close()
				t.Fatalf("choice change #%d: %v", i, err)
			}
			ttCh.Frame()
		}
		if !ttCh.HasText("Opt 119") {
			ttCh.Close()
			t.Fatalf("Choice toggle exhausted render budget: texts tail=%v", ttCh.Texts()[max(0, len(ttCh.Texts())-5):])
		}
		ttCh.Close()
	})

	t.Run("editable-table-save-seed-and-reset-row-count", func(t *testing.T) {
		srcSave := strings.Join([]string{
			`$rows = [{name: "orig"}]`,
			`$tick = 0`,
			`root = Stack([`,
			`  EditableTable("ed", ["name"], $tick >= 0 ? $rows : []),`,
			`  Button("UpdateSeed", Action([@Set($rows, [{name: "server_v2"}])])),`,
			`  Button("BumpTick", Action([@Set($tick, $tick + 1)]))`,
			`])`,
		}, "\n")
		docS := ParseBatch(lib, srcSave)
		rtS := NewRuntime(nil)
		rtS.SyncDocument(docS)
		ttS := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: docS, Runtime: rtS})
		}, 600, 400)
		ttS.Frame()
		if err := ttS.Click("ed[0].name"); err != nil {
			ttS.Close()
			t.Fatalf("focus cell: %v", err)
		}
		ttS.Key(ui.Ctrl, ui.KeyA)
		ttS.Type("my_saved_edit")
		ttS.Frame()
		for _, btn := range []string{"UpdateSeed", "Save changes", "BumpTick"} {
			if err := ttS.Click(btn); err != nil {
				ttS.Close()
				t.Fatalf("click %q: %v", btn, err)
			}
			ttS.Frame()
		}
		snap := rtS.FormStateSnapshot("")
		if !strings.Contains(fmt.Sprintf("%+v", snap["ed"]), "my_saved_edit") {
			ttS.Close()
			t.Fatalf("EditableTable Save wiped on next render: %+v", snap["ed"])
		}
		assertOpenUIReactiveClean(t, ttS)
		ttS.Close()

		srcReset := strings.Join([]string{
			`$rows = [{name: "r1"}, {name: "r2"}]`,
			`root = Stack([`,
			`  EditableTable("ed", ["name"], $rows),`,
			`  Button("ShrinkTo1", Action([@Set($rows, [{name: "only1"}])])),`,
			`  Button("GrowTo3", Action([@Set($rows, [{name: "g1"}, {name: "g2"}, {name: "g3"}])]))`,
			`])`,
		}, "\n")
		docR := ParseBatch(lib, srcReset)
		rtR := NewRuntime(nil)
		rtR.SyncDocument(docR)
		ttR := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: docR, Runtime: rtR})
		}, 600, 400)
		ttR.Frame()
		if err := ttR.Click("ed[0].name"); err != nil {
			ttR.Close()
			t.Fatalf("focus ed[0].name: %v", err)
		}
		ttR.Type("_mod")
		ttR.Frame()
		for _, btn := range []string{"ShrinkTo1", "Reset changes"} {
			if err := ttR.Click(btn); err != nil {
				ttR.Close()
				t.Fatalf("click %q: %v", btn, err)
			}
			ttR.Frame()
		}
		if _, ghost := ttR.Find("ed[1].name"); ghost {
			ttR.Close()
			t.Fatal("Reset after shrink left ghost row ed[1].name")
		}
		if err := ttR.Click("ed[0].name"); err != nil {
			ttR.Close()
			t.Fatalf("refocus ed[0].name: %v", err)
		}
		ttR.Type("_dirty")
		ttR.Frame()
		for _, btn := range []string{"GrowTo3", "Reset changes"} {
			if err := ttR.Click(btn); err != nil {
				ttR.Close()
				t.Fatalf("click %q: %v", btn, err)
			}
			ttR.Frame()
		}
		if _, ok := ttR.Find("ed[2].name"); !ok {
			ttR.Close()
			t.Fatal("Reset after grow omitted new row ed[2].name")
		}
		assertOpenUIReactiveClean(t, ttR)
		ttR.Close()
	})
}

func TestCycle4OpenUIRemountValidationPollingAndStaticTable(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()

	t.Run("render-document-dynamic-remount-preserves-inflight-query-and-mutation", func(t *testing.T) {
		src := strings.Join([]string{
			`$after = "pending"`,
			`q = Query("fetch_status", {}, {label: "loading"})`,
			`m = Mutation("apply_status", {})`,
			`root = Stack([`,
			`  Text("Q:" + q.label),`,
			`  Text("A:" + $after),`,
			`  Button("RunMut", Action([@Run(m), @Set($after, "mut-done")]))`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		qStarted := make(chan struct{})
		qRelease := make(chan struct{})
		mStarted := make(chan struct{})
		mRelease := make(chan struct{})
		var qOnce, mOnce sync.Once
		var qCalls, mCalls atomic.Int32

		rt := NewRuntimeCtx(func(ctx context.Context, tool string, _ map[string]any) (any, error) {
			if tool == "fetch_status" {
				n := qCalls.Add(1)
				if n == 1 {
					qOnce.Do(func() { close(qStarted) })
					select {
					case <-qRelease:
						return map[string]any{"label": "loaded-v1"}, nil
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return map[string]any{"label": fmt.Sprintf("loaded-v%d", n)}, nil
			}
			mCalls.Add(1)
			mOnce.Do(func() { close(mStarted) })
			select {
			case <-mRelease:
				return map[string]any{"ok": true}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})

		scaleSig := ui.NewSignal(100)
		tt := ui.NewTester(func() {
			ui.Dynamic(func() {
				_ = scaleSig.Get()
				RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
			})
		}, 600, 300)
		defer tt.Close()
		tt.Frame()

		select {
		case <-qStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("initial query did not start")
		}
		if err := tt.Click("RunMut"); err != nil {
			t.Fatalf("click RunMut: %v", err)
		}
		tt.Frame()
		select {
		case <-mStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("mutation did not start")
		}

		scaleSig.Set(110)
		tt.Frame()

		close(qRelease)
		close(mRelease)
		waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
			return len(rt.QueryLoading()) == 0 && tt.HasText("Q:loaded-v1") && tt.HasText("A:mut-done")
		}, "in-flight query and mutation commit after ui.Dynamic remount")

		rt.RefreshQueryAsync("q", nil)
		waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
			return qCalls.Load() >= 2 && tt.HasText("Q:loaded-v2") && len(rt.QueryLoading()) == 0
		}, "post-remount query refresh succeeds")
		if mCalls.Load() != 1 {
			t.Fatalf("expected 1 mutation call, got %d", mCalls.Load())
		}
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("form-validator-survives-doc-revision-and-cleans-up-on-removal", func(t *testing.T) {
		srcRequired := strings.Join([]string{
			`$email = ""`,
			`root = Form("signup", [`,
			`  Input("email", "you@example.com", $email, {required: true}),`,
			`  Button("Submit", Action([@ToAssistant("submitted")]))`,
			`])`,
		}, "\n")
		srcNoField := `root = Form("signup", [Button("Submit", Action([@ToAssistant("submitted")]))])`

		doc1 := ParseBatch(lib, srcRequired)
		rt := NewRuntime(nil)
		rt.SyncDocument(doc1)
		scaleSig := ui.NewSignal(100)
		var actions []ActionEvent
		tt := ui.NewTester(func() {
			ui.Dynamic(func() {
				_ = scaleSig.Get()
				RenderDocument(RenderProps{
					Tokens:  tokens,
					Doc:     doc1,
					Runtime: rt,
					OnAction: func(ev ActionEvent) {
						actions = append(actions, ev)
					},
				})
			})
		}, 600, 300)
		defer tt.Close()
		tt.Frame()

		if rt.ValidateForm("signup") {
			t.Fatal("expected initial ValidateForm to fail for empty required email")
		}

		rt.SyncDocument(ParseBatch(lib, srcRequired))
		tt.Frame()
		scaleSig.Set(110)
		tt.Frame()

		if rt.ValidateForm("signup") {
			t.Fatal("form validator wiped after SyncDocument / ui.Dynamic remount")
		}
		if err := tt.Click("Submit"); err != nil {
			t.Fatalf("click Submit: %v", err)
		}
		tt.Frame()
		if len(actions) != 0 {
			t.Fatalf("expected invalid form submit to be blocked, got actions=%+v", actions)
		}

		rt.SyncDocument(ParseBatch(lib, srcNoField))
		tt.Frame()
		if !rt.ValidateForm("signup") {
			t.Fatal("expected removed field validator to be cleaned up")
		}
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("polling-query-resumes-after-reverted-arg-cancel", func(t *testing.T) {
		src := strings.Join([]string{
			`$env = "prod"`,
			`q = Query("poll_metrics", {env: $env}, {v: 0}, 1)`,
			`root = Text("val=" + q.v)`,
		}, "\n")
		doc := ParseBatch(lib, src)
		var mu sync.Mutex
		var calls []string
		blockStage := make(chan struct{})
		stageStarted := make(chan struct{})
		var stageOnce sync.Once

		rt := NewRuntimeCtx(func(ctx context.Context, _ string, args map[string]any) (any, error) {
			env, _ := args["env"].(string)
			mu.Lock()
			calls = append(calls, env)
			n := len(calls)
			mu.Unlock()
			if env == "stage" {
				stageOnce.Do(func() { close(stageStarted) })
				select {
				case <-blockStage:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return map[string]any{"v": float64(n)}, nil
		})
		rt.SyncDocument(doc)

		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
		}, 600, 300)
		defer tt.Close()
		tt.Frame()

		waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
			return tt.HasText("val=1")
		}, "initial prod query")

		rt.SetState("$env", "stage")
		tt.Frame()
		select {
		case <-stageStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("stage query did not start")
		}

		tt.Advance(2 * time.Second)
		tt.Frame()

		rt.SetState("$env", "prod")
		tt.Frame()
		close(blockStage)

		mu.Lock()
		beforeAdvance := len(calls)
		mu.Unlock()

		for range 3 {
			tt.Advance(time.Second)
			tt.Frame()
			time.Sleep(15 * time.Millisecond)
		}
		waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(calls) > beforeAdvance
		}, "polling timer re-armed after reverting in-flight args")
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("static-editable-table-reset-rebuilds-after-row-count-change", func(t *testing.T) {
		srcV1 := `root = EditableTable("ed", ["name"], [{name: "r1"}, {name: "r2"}])`
		srcV2 := `root = EditableTable("ed", ["name"], [{name: "only1"}])`
		srcV3 := `root = EditableTable("ed", ["name"], [{name: "g1"}, {name: "g2"}, {name: "g3"}])`

		docV1 := ParseBatch(lib, srcV1)
		rt := NewRuntime(nil)
		rt.SyncDocument(docV1)

		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{Tokens: tokens, Doc: docV1, Runtime: rt})
		}, 600, 400)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("ed[0].name"); err != nil {
			t.Fatalf("focus ed[0].name: %v", err)
		}
		tt.Type("_dirty")
		tt.Frame()

		rt.SyncDocument(ParseBatch(lib, srcV2))
		tt.Frame()
		if err := tt.Click("Reset changes"); err != nil {
			t.Fatalf("click Reset changes (shrink): %v", err)
		}
		tt.Frame()
		if _, ghost := tt.Find("ed[1].name"); ghost {
			t.Fatalf("static EditableTable Reset left ghost row ed[1].name: texts=%v", tt.Texts())
		}

		if err := tt.Click("ed[0].name"); err != nil {
			t.Fatalf("refocus ed[0].name: %v", err)
		}
		tt.Type("_dirty2")
		tt.Frame()

		rt.SyncDocument(ParseBatch(lib, srcV3))
		tt.Frame()
		if err := tt.Click("Reset changes"); err != nil {
			t.Fatalf("click Reset changes (grow): %v", err)
		}
		tt.Frame()
		if _, ok := tt.Find("ed[2].name"); !ok {
			t.Fatalf("static EditableTable Reset omitted grown row ed[2].name: texts=%v", tt.Texts())
		}
		assertOpenUIReactiveClean(t, tt)
	})
}

func TestCycle5UnboundFormHydrationAndIconButtonValidation(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()

	t.Run("unbound-controls-survive-scale-doc-and-tab-rebuilds", func(t *testing.T) {
		src := strings.Join([]string{
			`root = Form("signup", [`,
			`  Tabs([`,
			`    TabItem("step1", "Step 1", [`,
			`      Input("email", "you@example.com", "", {required: true}),`,
			`      Select("tier", [SelectItem("pro", "Pro"), SelectItem("free", "Free")], "pro"),`,
			`      Checkbox("agree", "Agree", false),`,
			`      RadioGroup("env", [SelectItem("prod", "Prod"), SelectItem("dev", "Dev")], "prod", true, "Env"),`,
			`      Button("Submit", Action([@ToAssistant("submitted")]))`,
			`    ]),`,
			`    TabItem("step2", "Step 2", [Text("Summary")])`,
			`  ], "step1")`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		rt := NewRuntime(nil)
		rt.SyncDocument(doc)
		scaleSig := ui.NewSignal(100)
		var actions []ActionEvent

		tt := ui.NewTester(func() {
			ui.Dynamic(func() {
				_ = scaleSig.Get()
				RenderDocument(RenderProps{
					Tokens:  tokens,
					Doc:     doc,
					Runtime: rt,
					OnAction: func(ev ActionEvent) {
						actions = append(actions, ev)
					},
				})
			})
		}, 700, 520)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("email"); err != nil {
			t.Fatalf("focus email: %v", err)
		}
		tt.Type("alice@example.com")
		tt.Frame()
		if err := tt.Click("Free"); err != nil {
			t.Fatalf("click Free: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Agree"); err != nil {
			t.Fatalf("click Agree: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Dev"); err != nil {
			t.Fatalf("click Dev: %v", err)
		}
		tt.Frame()

		scaleSig.Set(110)
		tt.Frame()
		rt.SyncDocument(ParseBatch(lib, src))
		tt.Frame()

		if err := tt.Click("Step 2"); err != nil {
			t.Fatalf("click Step 2: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Step 1"); err != nil {
			t.Fatalf("click Step 1: %v", err)
		}
		tt.Frame()

		if !rt.ValidateForm("signup") {
			t.Fatalf("ValidateForm failed for hydrated unbound required Input")
		}
		if err := tt.Click("email"); err != nil {
			t.Fatalf("refocus email after rebuild: %v", err)
		}
		tt.Type("!")
		tt.Frame()
		if err := tt.Click("Agree"); err != nil {
			t.Fatalf("click Agree after rebuild: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Dev"); err != nil {
			t.Fatalf("click Dev to deselect after rebuild: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Submit"); err != nil {
			t.Fatalf("click Submit: %v", err)
		}
		tt.Frame()
		if len(actions) != 1 {
			t.Fatalf("expected 1 submit action after rebuilds, got %d (%+v)", len(actions), actions)
		}
		snap, _ := actions[0].FormState["signup"].(map[string]any)
		if got, _ := snap["email"].(map[string]any)["value"].(string); !strings.Contains(got, "alice@example.com") || !strings.Contains(got, "!") {
			t.Fatalf("hydrated Input should retain alice@example.com when edited after rebuild, got %q", got)
		}
		if got := snap["tier"].(map[string]any)["value"]; got != "free" {
			t.Fatalf("submitted tier=%v want free", got)
		}
		if got := snap["agree"].(map[string]any)["value"]; got != false {
			t.Fatalf("hydrated Checkbox should toggle true->false on click after rebuild, got %v", got)
		}
		if got := snap["env"].(map[string]any)["value"]; got != "" {
			t.Fatalf("hydrated RadioGroup should deselect dev->\"\" on click after rebuild, got %v", got)
		}
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("icon-button-without-action-validates-form", func(t *testing.T) {
		src := strings.Join([]string{
			`$email = ""`,
			`root = Form("signup", [`,
			`  Input("email", "you@example.com", $email, {required: true}),`,
			`  IconButton("send", "Send", null, "primary")`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		rt := NewRuntime(nil)
		rt.SyncDocument(doc)
		var actions []ActionEvent

		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{
				Tokens:  tokens,
				Doc:     doc,
				Runtime: rt,
				OnAction: func(ev ActionEvent) {
					actions = append(actions, ev)
				},
			})
		}, 600, 320)
		defer tt.Close()
		tt.Frame()

		if err := tt.Click("Send"); err != nil {
			t.Fatalf("click Send (invalid): %v", err)
		}
		tt.Frame()
		if len(actions) != 0 {
			t.Fatalf("IconButton bypassed form validation on empty required field: actions=%+v", actions)
		}

		if err := tt.Click("email"); err != nil {
			t.Fatalf("focus email: %v", err)
		}
		tt.Type("ok@example.com")
		tt.Frame()
		if err := tt.Click("Send"); err != nil {
			t.Fatalf("click Send (valid): %v", err)
		}
		tt.Frame()
		if len(actions) != 1 || actions[0].Type != "continue_conversation" {
			t.Fatalf("expected valid IconButton submit to emit continue_conversation, got %+v", actions)
		}
		assertOpenUIReactiveClean(t, tt)
	})
}

func TestCycle6UnnamedSegmentedAndBreakdownHydration(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	tokens := testOpenUITokens()

	t.Run("unnamed-sibling-segmented-controls-independent", func(t *testing.T) {
		src := strings.Join([]string{
			`root = Form("prefs", [`,
			`  Tabs([`,
			`    TabItem("t1", "General", [`,
			`      SegmentedControl(["Day", "Week"]),`,
			`      SegmentedControl(["USD", "EUR"], "EUR")`,
			`    ]),`,
			`    TabItem("t2", "Other", [TextContent("Second tab")])`,
			`  ])`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		rt := NewRuntime(nil)
		rt.SyncDocument(doc)
		scaleSig := ui.NewSignal(100)

		tt := ui.NewTester(func() {
			ui.Dynamic(func() {
				_ = scaleSig.Get()
				RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
			})
		}, 640, 400)
		defer tt.Close()
		tt.Frame()

		sampleChipBG := func(label string) [4]uint8 {
			r, ok := tt.Find(label)
			if !ok {
				t.Fatalf("missing segmented chip %q in texts=%v", label, tt.Texts())
			}
			px := tt.Image().RGBAAt(int(r.X+4), int(r.Y+4))
			return [4]uint8{px.R, px.G, px.B, px.A}
		}

		dayBG, weekBG := sampleChipBG("Day"), sampleChipBG("Week")
		usdBG, eurBG := sampleChipBG("USD"), sampleChipBG("EUR")
		if dayBG == weekBG {
			t.Fatalf("expected Day active and Week inactive on Frame 1, both=%v", dayBG)
		}
		if eurBG != dayBG || usdBG != weekBG {
			t.Fatalf("unnamed sibling SegmentedControl clobbered EUR initial value: Day=%v Week=%v USD=%v EUR=%v",
				dayBG, weekBG, usdBG, eurBG)
		}
		if snap, _ := rt.FormStateSnapshot("prefs")["prefs"].(map[string]any); len(snap) != 0 {
			t.Fatalf("unnamed SegmentedControls should not pollute formFields: %+v", snap)
		}

		if err := tt.Click("Week"); err != nil {
			t.Fatalf("click Week: %v", err)
		}
		tt.Frame()
		if err := tt.Click("USD"); err != nil {
			t.Fatalf("click USD: %v", err)
		}
		tt.Frame()

		scaleSig.Set(110)
		tt.Frame()
		if err := tt.Click("Other"); err != nil {
			t.Fatalf("click Other tab: %v", err)
		}
		tt.Frame()
		if err := tt.Click("General"); err != nil {
			t.Fatalf("click General tab: %v", err)
		}
		tt.Frame()

		if got := sampleChipBG("Week"); got != dayBG {
			t.Fatalf("Week lost active state after rebuild/tab switch: got=%v want=%v", got, dayBG)
		}
		if got := sampleChipBG("Day"); got != weekBG {
			t.Fatalf("Day unexpectedly active after rebuild/tab switch: got=%v want=%v", got, weekBG)
		}
		if got := sampleChipBG("USD"); got != dayBG {
			t.Fatalf("USD lost active state after rebuild/tab switch: got=%v want=%v", got, dayBG)
		}
		if got := sampleChipBG("EUR"); got != weekBG {
			t.Fatalf("EUR unexpectedly active after rebuild/tab switch: got=%v want=%v", got, weekBG)
		}
		assertOpenUIReactiveClean(t, tt)
	})

	t.Run("unbound-breakdown-survives-tabs-and-rebuilds", func(t *testing.T) {
		src := strings.Join([]string{
			`root = Form("budget", [`,
			`  Tabs([`,
			`    TabItem("t1", "Alloc", [`,
			`      Breakdown([Slice("Rent", 40), Slice("Food", 30), Slice("Fun", 30)], "%", 100, "Budget")`,
			`    ]),`,
			`    TabItem("t2", "Notes", [TextContent("Notes tab")])`,
			`  ])`,
			`])`,
		}, "\n")
		doc := ParseBatch(lib, src)
		rt := NewRuntime(nil)
		rt.SyncDocument(doc)
		scaleSig := ui.NewSignal(100)

		tt := ui.NewTester(func() {
			ui.Dynamic(func() {
				_ = scaleSig.Get()
				RenderDocument(RenderProps{Tokens: tokens, Doc: doc, Runtime: rt})
			})
		}, 680, 480)
		defer tt.Close()
		tt.Frame()

		if !tt.HasText("40% (40.0%)") {
			t.Fatalf("missing initial Breakdown Rent text: texts=%v", tt.Texts())
		}
		slider, ok := tt.AccessByRole(ui.RoleSlider, "Rent")
		if !ok {
			t.Fatalf("missing Breakdown Rent slider in accessibility tree")
		}
		tt.ClickAt(ui.Point{X: slider.Bounds.X + slider.Bounds.W*0.60, Y: slider.Bounds.Y + slider.Bounds.H/2})
		tt.Frame()
		sliderAfter, ok := tt.AccessByRole(ui.RoleSlider, "Rent")
		if !ok || sliderAfter.Now <= 40 {
			t.Fatalf("Rent slider did not move past 40: ok=%v now=%v texts=%v", ok, sliderAfter.Now, tt.Texts())
		}
		wantVal := sliderAfter.Now
		wantPrefix := fmt.Sprintf("%.0f%% (", wantVal)
		if !tt.HasText(wantPrefix) {
			t.Fatalf("Rent text missing updated value %q: texts=%v", wantPrefix, tt.Texts())
		}

		scaleSig.Set(110)
		tt.Frame()
		if err := tt.Click("Notes"); err != nil {
			t.Fatalf("click Notes tab: %v", err)
		}
		tt.Frame()
		if err := tt.Click("Alloc"); err != nil {
			t.Fatalf("click Alloc tab: %v", err)
		}
		tt.Frame()

		if !tt.HasText(wantPrefix) {
			t.Fatalf("unbound Breakdown reverted visually across rebuild/tab switch (want %q): texts=%v", wantPrefix, tt.Texts())
		}
		if rebuilt, ok := tt.AccessByRole(ui.RoleSlider, "Rent"); !ok || rebuilt.Now != wantVal {
			t.Fatalf("unbound Breakdown slider reverted across rebuild/tab switch: ok=%v got=%v want=%v", ok, rebuilt.Now, wantVal)
		}
		formSnap, _ := rt.FormStateSnapshot("budget")["budget"].(map[string]any)
		if entry, ok := formSnap["Rent"].(map[string]any); !ok || entry["value"] != wantVal {
			t.Fatalf("Breakdown form field Rent got %+v want %v", formSnap["Rent"], wantVal)
		}
		assertOpenUIReactiveClean(t, tt)
	})
}

func evalOpenUIValue(t *testing.T, lib *LibrarySpec, exprSrc string) (any, *Document) {
	t.Helper()
	src := "val = " + exprSrc + "\nroot = KPI(\"v\", val)"
	doc := ParseBatch(lib, src)
	if doc.Root == nil {
		return nil, doc
	}
	return doc.Root.Props["value"], doc
}

func assertFloatNear(t *testing.T, name string, got any, want, tol float64) {
	t.Helper()
	f, ok := got.(float64)
	if !ok {
		t.Fatalf("%s: expected float64, got %T (%#v)", name, got, got)
	}
	if math.Abs(f-want) > tol {
		t.Fatalf("%s: got %.8f, want %.8f (tol %.8f)", name, f, want, tol)
	}
}

func TestStdlibFunctionRegistryCountAndListFunctions(t *testing.T) {
	names := StdlibFunctionNames()
	if len(names) != 60 {
		t.Fatalf("expected exactly 60 stdlib functions, got %d: %v", len(names), names)
	}
	required := []string{
		"Append", "Prepend", "Concat", "Remove", "RemoveAt", "Update", "Toggle",
		"Includes", "Find", "IndexOf", "Take", "Slice", "Unique", "Reverse",
		"Range", "Pick", "Shuffle", "Flatten", "Chunk",
		"Pow", "Sqrt", "Random", "Clamp", "Percent", "Lerp", "Allocate", "Payment", "Convert",
		"Format", "Join", "Plural", "Pad", "Upper", "Lower", "Trim", "Capitalize",
		"Split", "Replace", "Duration", "Default",
		"Now", "Today", "FormatDate", "AddDays", "AddMonths", "DaysBetween",
		"MonthsBetween", "StartOf", "DateRange",
		"GroupBy", "Pivot", "Top", "Between", "Bucket", "Cumulative", "MovingAvg",
		"Change", "Histogram", "Stats", "MixColor",
	}
	for _, fn := range required {
		if !HasStdlibFunction(fn) {
			t.Errorf("missing required stdlib function %q", fn)
		}
	}

	lib := DefaultNeoWarpLibrary()
	cases := []struct {
		name string
		expr string
		want any
	}{
		{"Append", `@Append([1, 2], 3)`, []any{1.0, 2.0, 3.0}},
		{"Prepend", `@Prepend([2, 3], 1)`, []any{1.0, 2.0, 3.0}},
		{"Concat", `@Concat([1, 2], [3, 4])`, []any{1.0, 2.0, 3.0, 4.0}},
		{"RemoveScalar", `@Remove([1, 2, 3, 2], "", 2)`, []any{1.0, 3.0}},
		{"RemoveField", `@Remove([{id: 1}, {id: 2}], "id", "1")`, []any{map[string]any{"id": 2.0}}},
		{"RemoveAtNeg", `@RemoveAt(["a", "b", "c"], -1)`, []any{"a", "b"}},
		{"Update", `@Update([{id: 1, done: false}, {id: 2, done: false}], "id", 2, "done", true)`,
			[]any{map[string]any{"id": 1.0, "done": false}, map[string]any{"id": 2.0, "done": true}}},
		{"ToggleAdd", `@Toggle(["a", "b"], "c")`, []any{"a", "b", "c"}},
		{"ToggleRemove", `@Toggle(["a", "b"], "a")`, []any{"b"}},
		{"IncludesList", `@Includes([1, 2, 3], "2")`, true},
		{"IncludesString", `@Includes("NeoWarp", "Warp")`, true},
		{"FindHit", `@Find([{id: 1, n: "A"}, {id: 2, n: "B"}], "id", 2)`, map[string]any{"id": 2.0, "n": "B"}},
		{"FindMiss", `@Find([{id: 1}], "id", 9)`, nil},
		{"IndexOfHit", `@IndexOf(["x", "y", "z"], "y")`, 1.0},
		{"IndexOfMiss", `@IndexOf(["x", "y"], "q")`, -1.0},
		{"TakePos", `@Take([10, 20, 30, 40], 2)`, []any{10.0, 20.0}},
		{"TakeNeg", `@Take([10, 20, 30, 40], -2)`, []any{30.0, 40.0}},
		{"SliceList", `@Slice([10, 20, 30, 40], 1, -1)`, []any{20.0, 30.0}},
		{"SliceString", `@Slice("hello", 1, 4)`, "ell"},
		{"Unique", `@Unique([1, "1", 2, {a: 1, b: 2}, {b: 2, a: 1}])`, []any{1.0, 2.0, map[string]any{"a": 1.0, "b": 2.0}}},
		{"Reverse", `@Reverse([1, 2, 3])`, []any{3.0, 2.0, 1.0}},
		{"RangeDefault", `@Range(0, 4)`, []any{0.0, 1.0, 2.0, 3.0}},
		{"RangeFrac", `@Range(0, 0.5, 0.1)`, []any{0.0, 0.1, 0.2, 0.3, 0.4}},
		{"RangeNegStep", `@Range(3, 0, -1)`, []any{3.0, 2.0, 1.0}},
		{"Flatten", `@Flatten([[1, 2], 3, [4]])`, []any{1.0, 2.0, 3.0, 4.0}},
		{"Chunk", `@Chunk([1, 2, 3, 4, 5], 2)`, []any{[]any{1.0, 2.0}, []any{3.0, 4.0}, []any{5.0}}},
		{"ExistingCoreCount", `@Count(@Append([1, 2], 3))`, 3.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, doc := evalOpenUIValue(t, lib, tc.expr)
			if len(doc.Errors) != 0 && tc.want != nil {
				t.Fatalf("unexpected errors: %+v", doc.Errors)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}

	pickEmpty, _ := evalOpenUIValue(t, lib, `@Pick([])`)
	if pickEmpty != nil {
		t.Fatalf("Pick([]) expected nil, got %#v", pickEmpty)
	}
	pick1, _ := evalOpenUIValue(t, lib, `@Pick(["a", "b", "c", "d"], "seed-1")`)
	pick2, _ := evalOpenUIValue(t, lib, `@Pick(["a", "b", "c", "d"], "seed-1")`)
	if pick1 != pick2 || pick1 == nil {
		t.Fatalf("seeded Pick not deterministic: %#v vs %#v", pick1, pick2)
	}
	shuf1, _ := evalOpenUIValue(t, lib, `@Shuffle([1, 2, 3, 4, 5, 6], 42)`)
	shuf2, _ := evalOpenUIValue(t, lib, `@Shuffle([1, 2, 3, 4, 5, 6], 42)`)
	if !reflect.DeepEqual(shuf1, shuf2) {
		t.Fatalf("seeded Shuffle not deterministic: %#v vs %#v", shuf1, shuf2)
	}
	shufUnseeded, _ := evalOpenUIValue(t, lib, `@Shuffle([1, 2, 3, 4])`)
	if arr, ok := shufUnseeded.([]any); !ok || len(arr) != 4 {
		t.Fatalf("unseeded Shuffle expected length 4, got %#v", shufUnseeded)
	}

	_, badRange := evalOpenUIValue(t, lib, `@Range(0, 5, 0)`)
	if !hasDiagCode(badRange.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for Range step=0, got %+v", badRange.Errors)
	}
	_, badChunk := evalOpenUIValue(t, lib, `@Chunk([1, 2], 0)`)
	if !hasDiagCode(badChunk.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for Chunk size=0, got %+v", badChunk.Errors)
	}
}

func TestStdlibMathFinanceAndUnitFunctions(t *testing.T) {
	lib := DefaultNeoWarpLibrary()

	val, _ := evalOpenUIValue(t, lib, `@Pow(2, 10)`)
	assertFloatNear(t, "Pow", val, 1024, 1e-9)

	val, _ = evalOpenUIValue(t, lib, `@Sqrt(81)`)
	assertFloatNear(t, "Sqrt", val, 9, 1e-9)

	negSqrt, negDoc := evalOpenUIValue(t, lib, `@Sqrt(-4)`)
	if negSqrt != nil || hasDiagCode(negDoc.Errors, "runtime-error") {
		t.Fatalf("Sqrt(-4) should return nil without runtime error, got %#v errs=%+v", negSqrt, negDoc.Errors)
	}

	r1, _ := evalOpenUIValue(t, lib, `@Random(1, 6, true, "dice")`)
	r2, _ := evalOpenUIValue(t, lib, `@Random(1, 6, true, "dice")`)
	if r1 != r2 {
		t.Fatalf("seeded Random not deterministic: %#v vs %#v", r1, r2)
	}
	if rf, ok := r1.(float64); !ok || rf < 1 || rf > 6 || math.Trunc(rf) != rf {
		t.Fatalf("Random integer out of range: %#v", r1)
	}
	rFloat, _ := evalOpenUIValue(t, lib, `@Random(10, 20)`)
	if rf, ok := rFloat.(float64); !ok || rf < 10 || rf > 20 {
		t.Fatalf("Random float out of range: %#v", rFloat)
	}

	val, _ = evalOpenUIValue(t, lib, `@Clamp(15, 0, 10)`)
	assertFloatNear(t, "Clamp", val, 10, 1e-9)
	val, _ = evalOpenUIValue(t, lib, `@Percent(3, 4)`)
	assertFloatNear(t, "Percent", val, 75, 1e-9)
	val, _ = evalOpenUIValue(t, lib, `@Percent(3, 0)`)
	assertFloatNear(t, "PercentZero", val, 0, 1e-9)
	val, _ = evalOpenUIValue(t, lib, `@Lerp(10, 20, 0.25)`)
	assertFloatNear(t, "Lerp", val, 12.5, 1e-9)

	alloc, doc := evalOpenUIValue(t, lib, `@Allocate(100, [1, 1, 1])`)
	if len(doc.Errors) != 0 || !reflect.DeepEqual(alloc, []any{33.34, 33.33, 33.33}) {
		t.Fatalf("Allocate cent-exact failed: got %#v errs=%+v", alloc, doc.Errors)
	}
	allocNeg, _ := evalOpenUIValue(t, lib, `@Allocate(-100, [1, 1, 1])`)
	if !reflect.DeepEqual(allocNeg, []any{-33.34, -33.33, -33.33}) {
		t.Fatalf("Allocate negative failed: got %#v", allocNeg)
	}
	allocZeroW, _ := evalOpenUIValue(t, lib, `@Allocate(100, [0, 0])`)
	if !reflect.DeepEqual(allocZeroW, []any{0.0, 0.0}) {
		t.Fatalf("Allocate zero weights failed: got %#v", allocZeroW)
	}

	pmt, _ := evalOpenUIValue(t, lib, `@Payment(400000, 6.5 / 12, 360)`)
	assertFloatNear(t, "PaymentPercent", pmt, 2528.272094, 1e-4)
	pmtDec, _ := evalOpenUIValue(t, lib, `@Payment(400000, 0.065 / 12, 360, "decimal")`)
	assertFloatNear(t, "PaymentDecimal", pmtDec, 2528.272094, 1e-4)
	pmtZero, _ := evalOpenUIValue(t, lib, `@Payment(1200, 0, 12)`)
	assertFloatNear(t, "PaymentZeroRate", pmtZero, 100, 1e-9)
	_, badPmt := evalOpenUIValue(t, lib, `@Payment(1000, 5, 0)`)
	if !hasDiagCode(badPmt.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for Payment periods=0")
	}

	convCases := []struct {
		expr string
		want float64
		tol  float64
	}{
		{`@Convert(1000, "m", "km")`, 1, 1e-9},
		{`@Convert(1, "mi", "km")`, 1.609344, 1e-6},
		{`@Convert(1, "lb", "g")`, 453.59237, 1e-4},
		{`@Convert(1, "gal", "l")`, 3.785411784, 1e-6},
		{`@Convert(36, "km/h", "m/s")`, 10, 1e-9},
		{`@Convert(1, "ha", "m2")`, 10000, 1e-9},
		{`@Convert(100, "c", "f")`, 212, 1e-9},
		{`@Convert(32, "f", "k")`, 273.15, 1e-9},
	}
	for _, tc := range convCases {
		got, doc := evalOpenUIValue(t, lib, tc.expr)
		if len(doc.Errors) != 0 {
			t.Fatalf("%s errors: %+v", tc.expr, doc.Errors)
		}
		assertFloatNear(t, tc.expr, got, tc.want, tc.tol)
	}
	_, badConv := evalOpenUIValue(t, lib, `@Convert(1, "m", "kg")`)
	if !hasDiagCode(badConv.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for mismatched unit conversion")
	}
}

func TestStdlibTextAndLocaleFunctions(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	cases := []struct {
		name string
		expr string
		want any
	}{
		{"FormatNumber", `@Format(12345.678, "number")`, "12,345.68"},
		{"FormatNumberTrim", `@Format(600, "number", 2)`, "600"},
		{"FormatCurrencyUSD", `@Format(12345.678, "currency", 2, "USD")`, "$12,345.68"},
		{"FormatCurrencyEUR", `@Format(-1234.5, "currency", 2, "EUR")`, "-€1,234.50"},
		{"FormatCurrencyJPY", `@Format(12345, "currency", null, "JPY")`, "¥12,345"},
		{"FormatPercent", `@Format(45, "percent")`, "45%"},
		{"FormatNegZero", `@Format(-0.0001, "percent", 1)`, "0%"},
		{"FormatCompact", `@Format(1200000, "compact")`, "1.2M"},
		{"FormatCompactCurr", `@Format(1200000, "compact", 1, "USD")`, "$1.2M"},
		{"JoinDefault", `@Join(["a", null, "b", "c"])`, "a, b, c"},
		{"JoinField", `@Join([{n: "X"}, {n: "Y"}], " | ", "n")`, "X | Y"},
		{"PluralOne", `@Plural(1, "guest")`, "1 guest"},
		{"PluralMany", `@Plural(3, "guest")`, "3 guests"},
		{"PluralCustom", `@Plural(2, "person", "people")`, "2 people"},
		{"Pad", `@Pad(7, 2)`, "07"},
		{"PadCustom", `@Pad("hi", 5, ".")`, "...hi"},
		{"Upper", `@Upper("hello")`, "HELLO"},
		{"Lower", `@Lower("HeLLo")`, "hello"},
		{"Trim", `@Trim("  hi  ")`, "hi"},
		{"Capitalize", `@Capitalize("new york-city (us)")`, "New York-City (Us)"},
		{"Split", `@Split("a, b,,c")`, []any{"a", "b", "c"}},
		{"Replace", `@Replace("foo bar foo", "foo", "baz")`, "baz bar baz"},
		{"DurationShortH", `@Duration(4800)`, "1h 20m"},
		{"DurationShortM", `@Duration(245)`, "4m 05s"},
		{"DurationShortS", `@Duration(45)`, "45s"},
		{"DurationClockH", `@Duration(4800, "clock")`, "1:20:00"},
		{"DurationClockM", `@Duration(245, "clock")`, "4:05"},
		{"DefaultEmpty", `@Default("", 42)`, 42.0},
		{"DefaultNull", `@Default(null, "fallback")`, "fallback"},
		{"DefaultPresent", `@Default(0, 99)`, 0.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, doc := evalOpenUIValue(t, lib, tc.expr)
			if len(doc.Errors) != 0 {
				t.Fatalf("unexpected errors: %+v", doc.Errors)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestStdlibDateAndRangeFunctions(t *testing.T) {
	origNow := nowFunc
	nowFunc = func() time.Time {
		return time.Date(2026, time.October, 9, 21, 30, 0, 0, time.UTC)
	}
	t.Cleanup(func() { nowFunc = origNow })

	lib := DefaultNeoWarpLibrary()
	cases := []struct {
		name string
		expr string
		want any
	}{
		{"Now", `@Now()`, "2026-10-09T21:30:00.000Z"},
		{"Today", `@Today()`, "2026-10-09"},
		{"FormatShort", `@FormatDate("2026-10-09", "short")`, "Oct 9"},
		{"FormatMedium", `@FormatDate("2026-10-09", "medium")`, "Oct 9, 2026"},
		{"FormatLong", `@FormatDate("2026-10-09", "long")`, "Friday, October 9, 2026"},
		{"FormatISO", `@FormatDate("2026-10-09T21:30:00Z", "iso")`, "2026-10-09"},
		{"FormatMonthDay", `@FormatDate("2026-10-09", "monthDay")`, "Oct 9"},
		{"FormatWeekday", `@FormatDate("2026-10-09", "weekday")`, "Fri"},
		{"FormatTime", `@FormatDate("2026-10-09T21:30:00Z", "time")`, "9:30 PM"},
		{"FormatMonthYear", `@FormatDate("2026-10-09", "monthYear")`, "Oct 2026"},
		{"AddDays", `@AddDays("2026-10-09", 5)`, "2026-10-14"},
		{"AddDaysNeg", `@AddDays("2026-10-09", -10)`, "2026-09-29"},
		{"AddMonthsClamp", `@AddMonths("2026-01-31", 1)`, "2026-02-28"},
		{"AddMonthsLeap", `@AddMonths("2024-01-31", 1)`, "2024-02-29"},
		{"DaysBetween", `@DaysBetween("2026-10-01", "2026-10-09")`, 8.0},
		{"MonthsBetween", `@MonthsBetween("2025-01-15", "2026-03-10")`, 13.0},
		{"StartOfWeek", `@StartOf("2026-10-09", "week")`, "2026-10-05"},
		{"StartOfMonth", `@StartOf("2026-10-09", "month")`, "2026-10-01"},
		{"StartOfYear", `@StartOf("2026-10-09", "year")`, "2026-01-01"},
		{"DateRange7d", `@DateRange("7d")`, map[string]any{
			"start": "2026-10-03", "end": "2026-10-09", "days": 7.0,
			"previousStart": "2026-09-26", "previousEnd": "2026-10-02",
		}},
		{"DateRange30d", `@DateRange("30d")`, map[string]any{
			"start": "2026-09-10", "end": "2026-10-09", "days": 30.0,
			"previousStart": "2026-08-11", "previousEnd": "2026-09-09",
		}},
		{"DateRange90d", `@DateRange("90d")`, map[string]any{
			"start": "2026-07-12", "end": "2026-10-09", "days": 90.0,
			"previousStart": "2026-04-13", "previousEnd": "2026-07-11",
		}},
		{"DateRangeYTD", `@DateRange("ytd")`, map[string]any{
			"start": "2026-01-01", "end": "2026-10-09", "days": 282.0,
			"previousStart": "2025-03-25", "previousEnd": "2025-12-31",
		}},
		{"DateRangeCustom", `@DateRange("2026-10-01..2026-10-31")`, map[string]any{
			"start": "2026-10-01", "end": "2026-10-31", "days": 31.0,
			"previousStart": "2026-08-31", "previousEnd": "2026-09-30",
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, doc := evalOpenUIValue(t, lib, tc.expr)
			if len(doc.Errors) != 0 {
				t.Fatalf("unexpected errors: %+v", doc.Errors)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}

	_, badDate := evalOpenUIValue(t, lib, `@DateRange("2026-02-30..2026-03-01")`)
	if !hasDiagCode(badDate.Errors, "runtime-error") {
		t.Fatalf("expected runtime-error for invalid calendar date")
	}
}

func TestStdlibDataAnalyticsAndMixColor(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	rowsDecl := `rows = [` +
		`{cat: "A", region: "US", date: "2026-10-01", v: 10}, ` +
		`{cat: "B", region: "EU", date: "2026-10-01", v: 20}, ` +
		`{cat: "A", region: "EU", date: "2026-10-03", v: 30}]`

	evalWithRows := func(expr string) (any, *Document) {
		doc := ParseBatch(lib, rowsDecl+"\nres = "+expr+"\nroot = KPI(\"r\", res)")
		if doc.Root == nil {
			return nil, doc
		}
		return doc.Root.Props["value"], doc
	}

	gb, doc := evalWithRows(`@GroupBy(rows, "cat", "v", "sum")`)
	if len(doc.Errors) != 0 || !reflect.DeepEqual(gb, []any{
		map[string]any{"key": "A", "value": 40.0},
		map[string]any{"key": "B", "value": 20.0},
	}) {
		t.Fatalf("GroupBy mismatch: got %#v errs=%+v", gb, doc.Errors)
	}

	pv, _ := evalWithRows(`@Pivot(rows, "cat", "region", "v", "sum")`)
	if !reflect.DeepEqual(pv, []any{
		map[string]any{"key": "A", "US": 10.0, "EU": 30.0},
		map[string]any{"key": "B", "US": 0.0, "EU": 20.0},
	}) {
		t.Fatalf("Pivot mismatch: got %#v", pv)
	}

	top, _ := evalWithRows(`@Top(rows, "v", 2)`)
	topArr, _ := top.([]any)
	if len(topArr) != 2 || topArr[0].(map[string]any)["v"] != 30.0 || topArr[1].(map[string]any)["v"] != 20.0 {
		t.Fatalf("Top mismatch: got %#v", top)
	}

	btw, _ := evalWithRows(`@Between(rows, "date", "2026-10-02", "2026-10-05")`)
	if arr, ok := btw.([]any); !ok || len(arr) != 1 || arr[0].(map[string]any)["v"] != 30.0 {
		t.Fatalf("Between date mismatch: got %#v", btw)
	}

	bktDay, _ := evalWithRows(`@Bucket(rows, "date", "day", "v", "sum")`)
	if !reflect.DeepEqual(bktDay, []any{
		map[string]any{"key": "2026-10-01", "value": 30.0},
		map[string]any{"key": "2026-10-02", "value": 0.0},
		map[string]any{"key": "2026-10-03", "value": 30.0},
	}) {
		t.Fatalf("Bucket day zero-fill mismatch: got %#v", bktDay)
	}

	bktMonth, _ := evalOpenUIValue(t, lib, `@Bucket([{d: "2026-01-15", v: 5}, {d: "2026-03-02", v: 7}], "d", "month", "v")`)
	if !reflect.DeepEqual(bktMonth, []any{
		map[string]any{"key": "2026-01", "value": 5.0},
		map[string]any{"key": "2026-02", "value": 0.0},
		map[string]any{"key": "2026-03", "value": 7.0},
	}) {
		t.Fatalf("Bucket month zero-fill mismatch: got %#v", bktMonth)
	}

	cum, _ := evalOpenUIValue(t, lib, `@Cumulative([10, 20, 30], "")`)
	if !reflect.DeepEqual(cum, []any{10.0, 30.0, 60.0}) {
		t.Fatalf("Cumulative mismatch: got %#v", cum)
	}

	mavg, _ := evalOpenUIValue(t, lib, `@MovingAvg([10, 20, 30, 40], "", 2)`)
	if !reflect.DeepEqual(mavg, []any{10.0, 15.0, 25.0, 35.0}) {
		t.Fatalf("MovingAvg mismatch: got %#v", mavg)
	}

	chg, _ := evalOpenUIValue(t, lib, `@Change(120, 100)`)
	assertFloatNear(t, "Change", chg, 20, 1e-9)
	chgZero, chgDoc := evalOpenUIValue(t, lib, `@Change(10, 0)`)
	if chgZero != nil || hasDiagCode(chgDoc.Errors, "runtime-error") {
		t.Fatalf("Change(10, 0) should be nil with no error, got %#v errs=%+v", chgZero, chgDoc.Errors)
	}

	hist, _ := evalOpenUIValue(t, lib, `@Histogram([0, 1, 2, 8, 9, 10], 2, 0, 10)`)
	if !reflect.DeepEqual(hist, []any{
		map[string]any{"key": "0", "value": 3.0},
		map[string]any{"key": "5", "value": 3.0},
	}) {
		t.Fatalf("Histogram mismatch: got %#v", hist)
	}

	stats, _ := evalOpenUIValue(t, lib, `@Stats([2, 4, 4, 4, 5, 5, 7, 9])`)
	sm, ok := stats.(map[string]any)
	if !ok {
		t.Fatalf("Stats expected map, got %#v", stats)
	}
	assertFloatNear(t, "Stats.count", sm["count"], 8, 1e-9)
	assertFloatNear(t, "Stats.min", sm["min"], 2, 1e-9)
	assertFloatNear(t, "Stats.max", sm["max"], 9, 1e-9)
	assertFloatNear(t, "Stats.mean", sm["mean"], 5, 1e-9)
	assertFloatNear(t, "Stats.median", sm["median"], 4.5, 1e-9)
	assertFloatNear(t, "Stats.stdev", sm["stdev"], 2, 1e-9)

	mixHex, _ := evalOpenUIValue(t, lib, `@MixColor("#ffffff", "#0285ff", 0.5)`)
	if mixHex != "#81c2ff" {
		t.Fatalf("MixColor hex got %#v want #81c2ff", mixHex)
	}
	mixSem, _ := evalOpenUIValue(t, lib, `@MixColor("surface", "accent", 0.4)`)
	if mixSem != "mix(surface, accent, 0.40)" {
		t.Fatalf("MixColor semantic got %#v want mix(surface, accent, 0.40)", mixSem)
	}
}

func TestRuntimeCopyToClipboardContextAndQueryStatus(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	rawEnvelope, err := FormatOpenUIContext(
		strings.Join([]string{
			`$query = "default"`,
			`qFast = Query("fetchMetrics", {q: $query}, [], 15)`,
			`qStatic = Query("fetchStatic", {}, [])`,
			`btn = Button("Copy", Action([@CopyToClipboard("Copied: " + $query)]))`,
			`root = Stack([Text($query), btn])`,
		}, "\n"),
		map[string]any{"$query": "restored"},
		true,
	)
	if err != nil {
		t.Fatalf("FormatOpenUIContext: %v", err)
	}

	parsedCtx, rawCtx, ok := ParseOpenUIContext(rawEnvelope)
	if !ok || rawCtx == "" {
		t.Fatalf("ParseOpenUIContext failed: ok=%v raw=%q", ok, rawCtx)
	}
	if m, ok := parsedCtx.(map[string]any); !ok || m["$query"] != "restored" {
		t.Fatalf("unexpected decoded context: %#v", parsedCtx)
	}

	doc := ParseBatchWithContext(lib, rawEnvelope)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", doc.Errors)
	}
	if doc.ContextJSON != rawCtx {
		t.Fatalf("Document.ContextJSON mismatch: got %q want %q", doc.ContextJSON, rawCtx)
	}

	var loadingDuringExec []string
	failMetrics := true
	calls := 0
	var rt *Runtime
	rt = NewRuntime(func(tool string, args map[string]any) (any, error) {
		calls++
		if tool == "fetchMetrics" {
			loadingDuringExec = rt.QueryLoading()
			if failMetrics {
				return nil, errors.New("metrics timeout")
			}
			return []any{map[string]any{"ok": true, "q": args["q"]}}, nil
		}
		return []any{"static"}, nil
	})
	rt.SyncDocument(doc)

	if got := rt.GetState("$query"); got != "restored" {
		t.Fatalf("expected ContextJSON to hydrate $query=restored, got %#v", got)
	}
	if !slices.Equal(loadingDuringExec, []string{"qFast"}) {
		t.Fatalf("expected qFast reported in QueryLoading during execution, got %v", loadingDuringExec)
	}
	if len(rt.QueryLoading()) != 0 {
		t.Fatalf("expected QueryLoading empty after completion, got %v", rt.QueryLoading())
	}
	errs := rt.QueryErrors()
	if diag, exists := errs["qFast"]; !exists || diag.ToolName != "fetchMetrics" || !strings.Contains(diag.Message, "timeout") {
		t.Fatalf("expected qFast error diagnostic, got %+v", errs)
	}
	if len(rt.QueryErrorList()) != 1 {
		t.Fatalf("expected 1 entry in QueryErrorList, got %+v", rt.QueryErrorList())
	}
	sched := rt.RefreshScheduleSeconds()
	if !reflect.DeepEqual(sched, map[string]float64{"qFast": 15}) {
		t.Fatalf("RefreshScheduleSeconds mismatch: got %+v", sched)
	}

	failMetrics = false
	if !rt.RefreshDueQueries() {
		t.Fatalf("expected RefreshDueQueries to execute qFast")
	}
	if len(rt.QueryErrors()) != 0 {
		t.Fatalf("expected qFast error cleared after successful refresh, got %+v", rt.QueryErrors())
	}

	evalDoc := rt.EvaluateCurrent()
	if evalDoc.ContextJSON != rawCtx {
		t.Fatalf("EvaluateCurrent dropped ContextJSON: got %q want %q", evalDoc.ContextJSON, rawCtx)
	}
	kids := evalDoc.Root.Props["children"].([]any)
	btnNode := kids[1].(*ComponentNode)
	plan := btnNode.Props["action"].(*ActionPlan)
	var events []ActionEvent
	rt.DispatchAction(plan, "", func(ev ActionEvent) { events = append(events, ev) })
	if len(events) != 1 || events[0].Type != "copy_to_clipboard" || events[0].Params["text"] != "Copied: restored" {
		t.Fatalf("unexpected CopyToClipboard event: %+v", events)
	}
}

func TestRepairOpenUISourceAndStreamingSettling(t *testing.T) {
	lib := DefaultNeoWarpLibrary()

	unclosed := "root = Stack([Card(\"Sales\", [Text(\"Q4\"),"
	repaired, hints := RepairOpenUISource(unclosed)
	if repaired != "root = Stack([Card(\"Sales\", [Text(\"Q4\")])])" {
		t.Fatalf("unclosed repair mismatch: got %q", repaired)
	}
	if len(hints) == 0 {
		t.Fatalf("expected repair hint for unclosed delimiters")
	}
	if doc := ParseBatch(lib, repaired); doc.Root == nil || len(doc.Errors) != 0 {
		t.Fatalf("repaired source failed to parse cleanly: root=%v errs=%+v", doc.Root, doc.Errors)
	}

	unclosedQuote := "t = Text(\"Hello)\nroot = Stack([t])"
	repQ, hintsQ := RepairOpenUISource(unclosedQuote)
	if repQ != "t = Text(\"Hello\")\nroot = Stack([t])" {
		t.Fatalf("unclosed quote repair mismatch: got %q", repQ)
	}
	if len(hintsQ) == 0 {
		t.Fatalf("expected quote repair hint")
	}

	strayQuote := "root = Text(\"Hello\")\""
	repStray, hintsStray := RepairOpenUISource(strayQuote)
	if repStray != "root = Text(\"Hello\")" || len(hintsStray) == 0 {
		t.Fatalf("stray quote repair mismatch: got %q hints=%v", repStray, hintsStray)
	}

	curly := "root = Text(\u201cHello\u201d)"
	repCurly, hintsCurly := RepairOpenUISource(curly)
	if repCurly != `root = Text("Hello")` || len(hintsCurly) == 0 {
		t.Fatalf("curly quote repair mismatch: got %q hints=%v", repCurly, hintsCurly)
	}

	named := `root = Card(title="Sales", subtitle="Q4")`
	_, namedHints := RepairOpenUISource(named)
	if len(namedHints) != 2 || !strings.Contains(namedHints[0], "title=") || !strings.Contains(namedHints[0], "positional") {
		t.Fatalf("expected named-argument hints, got %v", namedHints)
	}

	validBind := `root = Input("q", "Search", $q = "init")`
	_, bindHints := RepairOpenUISource(validBind)
	if len(bindHints) != 0 {
		t.Fatalf("valid $binding assignment triggered false hint: %v", bindHints)
	}

	fenced := "```openui\nroot = Stack([Text(\"Hi\")\n```"
	repFenced, _ := RepairOpenUISource(fenced)
	if repFenced != "```openui\nroot = Stack([Text(\"Hi\")])\n```" {
		t.Fatalf("fenced repair broke fence boundary: %q", repFenced)
	}

	if got := SettleStreamingValue(42.0, false); got != 42.0 {
		t.Fatalf("SettleStreamingValue(streaming=false) altered value: %#v", got)
	}
	if got := SettleStreamingValue(42.0, true); got != nil {
		t.Fatalf("SettleStreamingValue(float, true) should withhold, got %#v", got)
	}
	if got := SettleStreamingValue("12.", true); got != nil {
		t.Fatalf("SettleStreamingValue partial number text should withhold, got %#v", got)
	}
	if got := SettleStreamingValue("Revenue", true); got != "Revenue" {
		t.Fatalf("SettleStreamingValue normal string should pass through, got %#v", got)
	}
	if got := SettleStreamingValue([]any{10.0, 20.0, 3.0}, true); !reflect.DeepEqual(got, []any{10.0, 20.0}) {
		t.Fatalf("SettleStreamingValue numeric slice mismatch: %#v", got)
	}

	rows := []any{
		map[string]any{"name": "A", "v": 10.0},
		map[string]any{"name": "B", "v": 20.0},
		map[string]any{"name": "C", "v": 3.0},
	}
	if got := SettleStreamingRows(rows, false); len(got) != 3 {
		t.Fatalf("SettleStreamingRows(false) expected 3 rows, got %d", len(got))
	}
	if got := SettleStreamingRows(rows, true); len(got) != 2 {
		t.Fatalf("SettleStreamingRows(true) expected 2 settled rows, got %d", len(got))
	}
	if got := SettleStreamingRows(rows[:1], true); len(got) != 0 {
		t.Fatalf("SettleStreamingRows(1 row, true) expected 0 settled rows, got %d", len(got))
	}
}

func TestTraceDataSourcesProvenance(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$region = "US"`,
		`$suffix = "USD"`,
		`sales = Query("get_sales", {region: $region}, [])`,
		`detail = Query("get_detail", {sales: sales}, [])`,
		`saveMut = Mutation("save_note", {region: $region})`,
		`filtered = @Filter(sales, "active", "==", true)`,
		`total = @Sum(filtered.amount)`,
		`kpi = KPI("Revenue", total)`,
		`row = Text("unrelated")`,
		`listBox = Stack(@Each(detail, "row", Text(row.name + $suffix)))`,
		`btn = Button("Save", Action([@Set($region, "EU"), @Run(saveMut)]))`,
		`root = Stack([kpi, listBox, btn])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("unexpected parse errors: %+v", doc.Errors)
	}
	prov := TraceDataSources(doc)

	kpiProv, ok := prov["kpi"]
	if !ok {
		t.Fatalf("missing kpi provenance")
	}
	if kpiProv.Component != "KPI" ||
		!slices.Equal(kpiProv.Queries, []string{"sales"}) ||
		!slices.Equal(kpiProv.StateVars, []string{"$region"}) ||
		!slices.Equal(kpiProv.Formulas, []string{"filtered", "total"}) {
		t.Fatalf("unexpected kpi provenance: %+v", kpiProv)
	}
	if kpiProv.FormulaText["total"] != "@Sum(filtered.amount)" {
		t.Fatalf("unexpected FormulaText for total: %+v", kpiProv.FormulaText)
	}

	listProv := prov["listBox"]
	if !slices.Equal(listProv.Queries, []string{"detail", "sales"}) ||
		!slices.Equal(listProv.StateVars, []string{"$region", "$suffix"}) ||
		len(listProv.Children) != 0 {
		t.Fatalf("unexpected listBox provenance (Each shadowing failed?): %+v", listProv)
	}

	btnProv := prov["btn"]
	if len(btnProv.Queries) != 0 || len(btnProv.StateVars) != 0 || len(btnProv.Formulas) != 0 {
		t.Fatalf("Action expressions must not pollute button provenance: %+v", btnProv)
	}

	rootProv := prov["root"]
	if !slices.Equal(rootProv.Queries, []string{"detail", "sales"}) ||
		!slices.Equal(rootProv.StateVars, []string{"$region", "$suffix"}) ||
		!slices.Equal(rootProv.Children, []string{"btn", "kpi", "listBox"}) {
		t.Fatalf("unexpected root provenance: %+v", rootProv)
	}

	cycleDoc := ParseBatch(lib, "a = b\nb = a\nroot = Text(\"ok\")")
	if got := TraceDataSources(cycleDoc); len(got) == 0 {
		t.Fatalf("expected cycle document provenance to terminate cleanly")
	}
	if got := TraceDataSources(nil); len(got) != 0 {
		t.Fatalf("expected empty map for nil doc")
	}
}

func TestBucketPeriodLimitAllModesAndReplaceBudgetUpfront(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	for _, mode := range []string{"sum", "count", "avg", "min", "max"} {
		src := `root = Text("" + @Count(@Bucket([{d: 0, v: 1}, {d: 86400000000000, v: 2}], "d", "day", "v", "` + mode + `")))`
		t0 := time.Now()
		doc := ParseBatch(lib, src)
		if len(doc.Errors) == 0 {
			t.Fatalf("@Bucket mode=%s bypassed maxStdlibItems period limit", mode)
		}
		if dur := time.Since(t0); dur > 50*time.Millisecond {
			t.Fatalf("@Bucket mode=%s took %v, expected immediate upfront rejection", mode, dur)
		}
	}

	replSrc := strings.Join([]string{
		`s1 = @Pad("a", 1000, "a")`,
		`s2 = @Pad("b", 1000, "b")`,
		`s3 = s2 + s2 + s2 + s2 + s2 + s2 + s2 + s2 + s2 + s2`,
		`s4 = s3 + s3 + s3 + s3 + s3 + s3 + s3 + s3 + s3 + s3`,
		`boom = @Replace(s1, "a", s4)`,
		`root = Text(boom)`,
	}, "\n")
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)
	doc := ParseBatch(lib, replSrc)
	runtime.ReadMemStats(&mAfter)
	if len(doc.Errors) == 0 || doc.Errors[0].Code != "string-budget-exceeded" {
		t.Fatalf("expected string-budget-exceeded from @Replace, got %+v", doc.Errors)
	}
	if allocMB := float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / (1024 * 1024); allocMB > 10 {
		t.Fatalf("@Replace allocated %.1f MB before budget rejection", allocMB)
	}
}

func TestPivotCellBudgetAndChunkOverflowSafety(t *testing.T) {
	lib := DefaultNeoWarpLibrary()

	pivotSrc := strings.Join([]string{
		`xs = @Range(0, 2000)`,
		`p = @Pivot(xs, "", "", "")`,
		`root = Text("" + @Count(p))`,
	}, "\n")
	var mBefore, mAfter runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&mBefore)
	doc := ParseBatch(lib, pivotSrc)
	runtime.ReadMemStats(&mAfter)
	if len(doc.Errors) == 0 || !strings.Contains(doc.Errors[0].Message, "pivot cell count") {
		t.Fatalf("expected upfront pivot cell-count error, got %+v", doc.Errors)
	}
	if allocMB := float64(mAfter.TotalAlloc-mBefore.TotalAlloc) / (1024 * 1024); allocMB > 15 {
		t.Fatalf("@Pivot allocated %.1f MB before budget rejection", allocMB)
	}

	smallPivot, smallDoc := evalOpenUIValue(t, lib, `@Pivot([{r: "a", c: "x", v: 2}, {r: "a", c: "y", v: 3}], "r", "c", "v", "sum")`)
	if len(smallDoc.Errors) != 0 {
		t.Fatalf("small @Pivot failed unexpectedly: %+v", smallDoc.Errors)
	}
	if rows, ok := smallPivot.([]any); !ok || len(rows) != 1 {
		t.Fatalf("small @Pivot unexpected result: %#v", smallPivot)
	}

	chunkSrc := strings.Join([]string{
		`xs = @Range(0, 2000)`,
		`c = @Chunk(xs, 9223372036854774784)`,
		`root = Text("" + @Count(c))`,
	}, "\n")
	chunkDoc := ParseBatch(lib, chunkSrc)
	if len(chunkDoc.Errors) != 0 || chunkDoc.Root == nil || chunkDoc.Root.Props["text"] != "1" {
		t.Fatalf("large @Chunk failed: root=%+v errs=%+v", chunkDoc.Root, chunkDoc.Errors)
	}
	emptyChunk, emptyDoc := evalOpenUIValue(t, lib, `@Chunk([], 9223372036854774784)`)
	if len(emptyDoc.Errors) != 0 {
		t.Fatalf("empty @Chunk failed: %+v", emptyDoc.Errors)
	}
	if arr, ok := emptyChunk.([]any); !ok || len(arr) != 0 {
		t.Fatalf("empty @Chunk got %#v, want []", emptyChunk)
	}
}

func TestMemoizedReactivePollingPreservesUpdatesAndBoundsToolCalls(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`m = Query("feed.read", {id: "b:test:mon"}, {status: "live", data: {clock: "00:00", score: 1, alert: false, items: ["a"], rows: ["r1"]}}, 1)`,
		`d = @Default(m.data, {})`,
		`clock_txt = Text("T=" + @Default(d.clock, "--"))`,
		`kpi = KPI("Score", @Default(d.score, 0))`,
		`flag = @Default(d.alert, false) ? Alert("Warn", "High temp", "warning") : Text("OK")`,
		`grid = Grid(@Each(@Default(d.items, []), "it", Badge(it, "info")), 2, "sm")`,
		`tbl = Table([Col("Name", @Default(d.rows, []), "text", false)], false, 10, null, false, false, "Rows")`,
		`root = Card("Live", [clock_txt, kpi, flag, grid, tbl])`,
	}, "\n")

	var step atomic.Int32
	rt := NewRuntime(func(tool string, args map[string]any) (any, error) {
		n := step.Add(1)
		if n <= 2 {
			return map[string]any{
				"status": "live",
				"data": map[string]any{
					"clock": fmt.Sprintf("00:0%d", n),
					"score": 10,
					"alert": false,
					"items": []any{"gpu0"},
					"rows":  []any{"run-1"},
				},
			}, nil
		}
		return map[string]any{
			"status": "live",
			"data": map[string]any{
				"clock": "00:09",
				"score": 42,
				"alert": true,
				"items": []any{"gpu0", "gpu1"},
				"rows":  []any{"run-1", "run-2"},
			},
		}, nil
	})
	doc := ParseBatch(lib, src)
	rt.SyncDocument(doc)

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{Tokens: testOpenUITokens(), Doc: doc, Runtime: rt})
	}, 720, 640)
	defer tt.Close()

	waitForCondition(t, 2*time.Second, tt.Frame, func() bool {
		return tt.HasText("T=00:01") && tt.HasText("10") && tt.HasText("gpu0") && tt.HasText("run-1")
	}, "initial poll render")

	rt.RefreshQuery("m")
	tt.Frame()
	if !tt.HasText("T=00:02") || !tt.HasText("10") || !tt.HasText("OK") || !tt.HasText("gpu0") || !tt.HasText("run-1") {
		t.Fatalf("partial clock-only tick lost memoized content: texts=%v", tt.Texts())
	}

	rt.RefreshQuery("m")
	tt.Frame()
	if !tt.HasText("T=00:09") || !tt.HasText("42") || !tt.HasText("High temp") ||
		!tt.HasText("gpu1") || !tt.HasText("run-2") {
		t.Fatalf("changed props failed to invalidate memoized widgets: texts=%v", tt.Texts())
	}

	for i := range maxToolCallRecords + 40 {
		rt.recordToolCall("feed.read", map[string]any{"n": i % 2})
	}
	if got := len(rt.ToolCalls()); got > maxToolCallRecords {
		t.Fatalf("ToolCalls grew beyond cap: got %d, want <= %d", got, maxToolCallRecords)
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestRuntimeSnapshotRoundTrip(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	rt1 := NewRuntime(nil)
	rt1.SetState("$filter", "gpu")
	rt1.SetState("$limit", 25.0)
	rt1.SetFormField("", "draftNote", "keep me", "textarea")
	rt1.SetFormField("deployForm", "branch", "release/v2", "input")
	rt1.SetLivePaused(true)

	getOrCreateWidgetState(rt1, "s1:tabs", func() *ui.Signal[string] { return ui.NewSignal("metrics") })
	getOrCreateWidgetState(rt1, "s2:open", func() *ui.Signal[bool] { return ui.NewSignal(true) })
	getOrCreateWidgetState(rt1, "s3:idx", func() *ui.Signal[int] { return ui.NewSignal(2) })
	getOrCreateWidgetState(rt1, "s4:tbl", func() *tableWidgetState {
		return &tableWidgetState{
			searchSig:    ui.NewSignal("err"),
			sortSig:      ui.NewSignal(tableSortState{col: 1, dir: -1}),
			pageSig:      ui.NewSignal(3),
			chartModeSig: ui.NewSignal(true),
		}
	})
	getOrCreateWidgetState(rt1, "s5:timer", func() *timerWidgetState {
		return &timerWidgetState{
			secSig:     ui.NewSignal(45),
			runningSig: ui.NewSignal(true),
		}
	})
	getOrCreateWidgetState(rt1, "s6:card", func() *flashcardWidgetState {
		return &flashcardWidgetState{
			flipped:  ui.NewSignal(true),
			showHint: ui.NewSignal(true),
		}
	})

	snap := rt1.ExportRuntimeSnapshot()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal RuntimeSnapshot: %v", err)
	}
	var decoded RuntimeSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal RuntimeSnapshot: %v", err)
	}

	var calls atomic.Int32
	rt2 := NewRuntime(func(tool string, args map[string]any) (any, error) {
		calls.Add(1)
		return map[string]any{"tool": tool, "filter": args["q"]}, nil
	})
	rt2.ImportRuntimeSnapshot(decoded)
	if calls.Load() != 0 {
		t.Fatalf("ImportRuntimeSnapshot without doc should not run queries, got %d", calls.Load())
	}
	if !rt2.LivePaused().Peek() {
		t.Fatal("LivePaused not restored")
	}
	if got := rt2.GetState("$filter"); got != "gpu" {
		t.Fatalf("$filter = %v, want gpu", got)
	}
	if got := rt2.GetState("$limit"); got != 25.0 {
		t.Fatalf("$limit = %v, want 25", got)
	}
	if val, ok := rt2.ExistingFormFieldValue("", "draftNote"); !ok || val != "keep me" {
		t.Fatalf("page field draftNote = (%v, %v), want (keep me, true)", val, ok)
	}
	if val, ok := rt2.ExistingFormFieldValue("deployForm", "branch"); !ok || val != "release/v2" {
		t.Fatalf("named form field branch = (%v, %v), want (release/v2, true)", val, ok)
	}

	tabSig := getOrCreateWidgetState(rt2, "s1:tabs", func() *ui.Signal[string] { return ui.NewSignal("fallback") })
	if tabSig.Peek() != "metrics" {
		t.Fatalf("tab widget state = %q, want metrics", tabSig.Peek())
	}
	openSig := getOrCreateWidgetState(rt2, "s2:open", func() *ui.Signal[bool] { return ui.NewSignal(false) })
	if !openSig.Peek() {
		t.Fatal("bool widget state not restored")
	}
	idxSig := getOrCreateWidgetState(rt2, "s3:idx", func() *ui.Signal[int] { return ui.NewSignal(0) })
	if idxSig.Peek() != 2 {
		t.Fatalf("int widget state = %d, want 2", idxSig.Peek())
	}
	tbl := getOrCreateWidgetState(rt2, "s4:tbl", func() *tableWidgetState { return &tableWidgetState{} })
	if tbl.searchSig.Peek() != "err" || tbl.sortSig.Peek() != (tableSortState{col: 1, dir: -1}) ||
		tbl.pageSig.Peek() != 3 || !tbl.chartModeSig.Peek() {
		t.Fatalf("table widget state mismatch: search=%q sort=%+v page=%d chart=%v",
			tbl.searchSig.Peek(), tbl.sortSig.Peek(), tbl.pageSig.Peek(), tbl.chartModeSig.Peek())
	}
	tm := getOrCreateWidgetState(rt2, "s5:timer", func() *timerWidgetState { return &timerWidgetState{} })
	if tm.secSig.Peek() != 45 || !tm.runningSig.Peek() {
		t.Fatalf("timer widget state mismatch: sec=%d running=%v", tm.secSig.Peek(), tm.runningSig.Peek())
	}
	fc := getOrCreateWidgetState(rt2, "s6:card", func() *flashcardWidgetState { return &flashcardWidgetState{} })
	if !fc.flipped.Peek() || !fc.showHint.Peek() {
		t.Fatalf("flashcard widget state mismatch: flipped=%v hint=%v", fc.flipped.Peek(), fc.showHint.Peek())
	}

	doc := ParseBatch(lib, `
$filter = "default-filter"
q = Query("metrics.list", {q: $filter}, {})
root = Stack([TextContent($filter)])
`)
	rt2.SyncDocument(doc)
	if got := rt2.GetState("$filter"); got != "gpu" {
		t.Fatalf("SyncDocument overwrote user-touched imported $filter: got %v, want gpu", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("SyncDocument query calls = %d, want 1", calls.Load())
	}

	rt2.ImportRuntimeSnapshot(RuntimeSnapshot{State: map[string]any{"$filter": "cpu"}})
	if calls.Load() != 2 {
		t.Fatalf("ImportRuntimeSnapshot with loaded doc should re-run query on state change, got %d calls", calls.Load())
	}
}

func TestLiveStatusStripAndForcedRefreshContextForManagedFeeds(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := `m = Query("feed.read", {id: "b:test:mon"}, {status: "stopped", data: {v: 0}}, 3)
btn = Button("ManualRun", Action([@Run(m)]))
root = Stack([btn, Text(@Default(m.status, "none"))])`
	doc := ParseBatch(lib, src)

	var (
		mu          sync.Mutex
		forcedFlags []bool
		curStatus   = "stopped"
		curUpdated  = "16:48:25"
	)
	rt := NewRuntimeCtx(func(ctx context.Context, _ string, _ map[string]any) (any, error) {
		mu.Lock()
		forcedFlags = append(forcedFlags, IsForcedRefresh(ctx))
		st := curStatus
		ts := curUpdated
		mu.Unlock()
		return map[string]any{
			"status":     st,
			"updated_at": ts,
			"data":       map[string]any{"v": 1},
		}, nil
	})
	rt.SyncDocument(doc)

	if sum := rt.LiveSummary(DefaultLivePolicy()); sum.Status != "stopped" || sum.LastUpdated != "16:48:25" {
		t.Fatalf("stopped feed LiveSummary = %+v, want status=stopped updated=16:48:25", sum)
	}

	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  testOpenUITokens(),
			Doc:     doc,
			Runtime: rt,
			Policy:  ui.NewSignal(DefaultLivePolicy()),
		})
	}, 900, 600)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Idle · 16:48:25") {
		t.Fatalf("expected stopped feed status strip 'Idle · 16:48:25', texts=%v", tt.Texts())
	}
	if tt.HasText("Live · 3s") {
		t.Fatalf("stopped feed must not show 'Live · 3s', texts=%v", tt.Texts())
	}

	mu.Lock()
	forcedFlags = nil
	curStatus = "error"
	mu.Unlock()
	if err := tt.Click("Refresh"); err != nil {
		t.Fatalf("click Refresh: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if rt.LiveSummary(DefaultLivePolicy()).Status == "error" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sum := rt.LiveSummary(DefaultLivePolicy()); sum.Status != "error" {
		t.Fatalf("error feed LiveSummary = %+v, want status=error", sum)
	}
	mu.Lock()
	if len(forcedFlags) == 0 || !forcedFlags[len(forcedFlags)-1] {
		mu.Unlock()
		t.Fatalf("toolbar Refresh must pass IsForcedRefresh=true, got %v", forcedFlags)
	}
	forcedFlags = nil
	curStatus = "running"
	mu.Unlock()

	if err := tt.Click("ManualRun"); err != nil {
		t.Fatalf("click ManualRun: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if rt.LiveSummary(DefaultLivePolicy()).Status == "live" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if len(forcedFlags) == 0 || !forcedFlags[len(forcedFlags)-1] {
		mu.Unlock()
		t.Fatalf("@Run(query) must pass IsForcedRefresh=true, got %v", forcedFlags)
	}
	forcedFlags = nil
	mu.Unlock()

	rt.RefreshActivePollingAsync(nil)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		mu.Lock()
		n := len(forcedFlags)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if len(forcedFlags) == 0 || forcedFlags[0] {
		mu.Unlock()
		t.Fatalf("RefreshActivePollingAsync must pass IsForcedRefresh=false, got %v", forcedFlags)
	}
	mu.Unlock()
}

func TestOpenUISurfaceNestingPressableUnwrapAndClickableCard(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$picked = "none"`,
		`$count = 1`,
		`tile = Pressable([Card("Run 01", [Badge("OK", "success"), Text("count=" + $count, "muted")])], ` +
			`Action([@Set($picked, "run-01")]), $picked == "run-01", "Run 01 Tile")`,
		`direct = Card("Direct Click", [Text("Tap me")], "Subtitle", "subtle", Action([@Set($picked, "direct")]))`,
		`flatCard = Card("Flat Section", [KPI("Latency", $count, null, null, "neutral", "number", null, "ms")], "", "flat")`,
		`deep = Card("Outer", [Card("Inner", [Card("Deepest", [Text("leaf")])])])`,
		`ch = LineChart(["T1", "T2"], [Series("Loss", [10, 5])], "Loss")`,
		`logs = Code("line1\nline2", "log")`,
		`root = Card("Board Root", [tile, direct, flatCard, deep, ch, logs])`,
	}, "\n")
	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("parse errors: %+v", doc.Errors)
	}
	for _, dark := range []bool{true, false} {
		th := theme.Campbell()
		if !dark {
			th = theme.Light()
		}
		toks := kit.ResolveTokensOrDefault(kit.Tokens{Palette: th.Palette()})
		rt := NewRuntime(nil)
		tt := ui.NewTester(func() {
			RenderDocument(RenderProps{
				Tokens:   toks,
				Doc:      doc,
				Runtime:  rt,
				Embedded: true,
			})
		}, 900, 1200)
		tt.Frame()
		if !tt.HasText("Board Root") || !tt.HasText("Run 01") || !tt.HasText("Direct Click") || !tt.HasText("Deepest") {
			tt.Close()
			t.Fatalf("dark=%v missing expected nested card texts: %v", dark, tt.Texts())
		}
		if err := tt.Click("Run 01 Tile"); err != nil {
			tt.Close()
			t.Fatalf("dark=%v click unwrapped Pressable([Card]): %v", dark, err)
		}
		tt.Frame()
		if got := rt.GetState("$picked"); got != "run-01" {
			tt.Close()
			t.Fatalf("dark=%v picked after Pressable click = %v, want run-01", dark, got)
		}
		if err := tt.Click("Card Direct Click"); err != nil {
			tt.Close()
			t.Fatalf("dark=%v click Card with action: %v", dark, err)
		}
		tt.Frame()
		if got := rt.GetState("$picked"); got != "direct" {
			tt.Close()
			t.Fatalf("dark=%v picked after Card click = %v, want direct", dark, got)
		}
		rt.SetState("$count", 42)
		tt.Frame()
		if !tt.HasText("count=42") || !tt.HasText("42 ms") {
			tt.Close()
			t.Fatalf("dark=%v reactive update inside nested cards failed, texts=%v", dark, tt.Texts())
		}
		tt.Close()
	}
}

func TestDynamicQueryRefreshExprPausesAndResumes(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$paused = false`,
		`m = Query("feed.read", {id: "b:1:demo"}, {status: "running"}, $paused ? 0 : 2)`,
		`root = Text(m.status)`,
	}, "\n")
	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("parse errors: %+v", doc.Errors)
	}
	rt := NewRuntime(nil)
	rt.bindDocumentQuiet(doc)
	if sec, ok := rt.EffectiveRefreshSeconds("m", DefaultLivePolicy()); !ok || sec != 2 {
		t.Fatalf("unpaused EffectiveRefreshSeconds = (%d, %v), want (2, true)", sec, ok)
	}
	rt.SetState("$paused", true)
	if sec, ok := rt.EffectiveRefreshSeconds("m", DefaultLivePolicy()); ok || sec != 0 {
		t.Fatalf("paused EffectiveRefreshSeconds = (%d, %v), want (0, false)", sec, ok)
	}
	if sched := rt.RefreshScheduleSeconds(); len(sched) != 0 {
		t.Fatalf("paused RefreshScheduleSeconds = %v, want empty", sched)
	}
	rt.SetState("$paused", false)
	if sec, ok := rt.EffectiveRefreshSeconds("m", DefaultLivePolicy()); !ok || sec != 2 {
		t.Fatalf("resumed EffectiveRefreshSeconds = (%d, %v), want (2, true)", sec, ok)
	}
}

func TestDynamicQueryRefreshExprDirectStateAndStartFromZero(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	directSrc := strings.Join([]string{
		`$interval = 2`,
		`q = Query("feed.read", {}, {status: "live", v: 0}, $interval)`,
		`root = Text("v=" + q.v)`,
	}, "\n")
	directDoc := ParseBatch(lib, directSrc)
	if len(directDoc.Errors) != 0 {
		t.Fatalf("parse errors: %+v", directDoc.Errors)
	}
	if directDoc.Queries["q"] == nil || directDoc.Queries["q"].RefreshSeconds != 2 {
		t.Fatalf("initial RefreshSeconds = %v, want 2", directDoc.Queries["q"])
	}
	directRT := NewRuntime(nil)
	directRT.bindDocumentQuiet(directDoc)
	if sec, ok := directRT.EffectiveRefreshSeconds("q", DefaultLivePolicy()); !ok || sec != 2 {
		t.Fatalf("direct EffectiveRefreshSeconds = (%d, %v), want (2, true)", sec, ok)
	}
	if sum := directRT.LiveSummary(DefaultLivePolicy()); sum.ActiveCount != 1 || sum.IntervalSec != 2 {
		t.Fatalf("direct LiveSummary = %+v, want ActiveCount=1 IntervalSec=2", sum)
	}
	directRT.SetState("$interval", 5)
	if sec, ok := directRT.EffectiveRefreshSeconds("q", DefaultLivePolicy()); !ok || sec != 5 {
		t.Fatalf("updated EffectiveRefreshSeconds = (%d, %v), want (5, true)", sec, ok)
	}
	directRT.SetState("$interval", 0)
	if sec, ok := directRT.EffectiveRefreshSeconds("q", DefaultLivePolicy()); ok || sec != 0 {
		t.Fatalf("zero EffectiveRefreshSeconds = (%d, %v), want (0, false)", sec, ok)
	}
	if sum := directRT.LiveSummary(DefaultLivePolicy()); sum.ActiveCount != 0 {
		t.Fatalf("zero LiveSummary = %+v, want ActiveCount=0", sum)
	}

	dynSrc := strings.Join([]string{
		`$live = false`,
		`$interval = 2`,
		`q = Query("feed.read", {}, {status: "live", v: 0}, $live ? $interval : 0)`,
		`root = Text("v=" + q.v)`,
	}, "\n")
	dynDoc := ParseBatch(lib, dynSrc)
	if len(dynDoc.Errors) != 0 {
		t.Fatalf("parse dynSrc errors: %+v", dynDoc.Errors)
	}
	var calls atomic.Int32
	rt := NewRuntimeCtx(func(_ context.Context, _ string, _ map[string]any) (any, error) {
		n := calls.Add(1)
		return map[string]any{"status": "live", "v": n}, nil
	})
	toks := kit.ResolveTokensOrDefault(kit.Tokens{Palette: theme.Campbell().Palette()})
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  toks,
			Doc:     dynDoc,
			Runtime: rt,
		})
	}, 900, 600)
	defer tt.Close()

	waitCond := func(cond func() bool, desc string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			tt.Frame()
			if cond() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s (calls=%d timers=%d texts=%v)", desc, calls.Load(), tt.Timers(), tt.Texts())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	waitCond(func() bool { return calls.Load() == 1 && tt.HasText("v=1") }, "initial one-shot query load")
	if tt.Timers() != 0 {
		t.Fatalf("expected 0 timers when refresh starts at 0, got %d", tt.Timers())
	}
	if tt.HasText("Pause") || tt.HasText("Refresh") {
		t.Fatalf("expected live toolbar hidden while refresh=0, texts=%v", tt.Texts())
	}
	rt.RefreshActivePollingAsync(nil)
	tt.Frame()
	if calls.Load() != 1 {
		t.Fatalf("RefreshActivePollingAsync must skip query when refresh=0, calls=%d", calls.Load())
	}

	rt.SetState("$live", true)
	waitCond(func() bool {
		return tt.Timers() == 1 && tt.HasText("Pause") && tt.HasText("Refresh") && tt.HasText("Live · 2s")
	}, "dynamic live toolbar and 2s timer after toggling $live=true")
	if sec, ok := rt.EffectiveRefreshSeconds("q", DefaultLivePolicy()); !ok || sec != 2 {
		t.Fatalf("enabled EffectiveRefreshSeconds = (%d, %v), want (2, true)", sec, ok)
	}
	if sum := rt.LiveSummary(DefaultLivePolicy()); sum.ActiveCount != 1 || sum.IntervalSec != 2 {
		t.Fatalf("enabled LiveSummary = %+v, want ActiveCount=1 IntervalSec=2", sum)
	}

	tt.Advance(2 * time.Second)
	waitCond(func() bool { return calls.Load() >= 2 && tt.HasText("v=2") }, "dynamic polling tick at 2s")

	rt.SetState("$interval", 5)
	waitCond(func() bool { return tt.HasText("Live · 5s") }, "live status strip update to 5s")
	if sec, ok := rt.EffectiveRefreshSeconds("q", DefaultLivePolicy()); !ok || sec != 5 {
		t.Fatalf("5s EffectiveRefreshSeconds = (%d, %v), want (5, true)", sec, ok)
	}

	beforeActive := calls.Load()
	rt.RefreshActivePollingAsync(nil)
	waitCond(func() bool { return calls.Load() > beforeActive }, "RefreshActivePollingAsync while dynamic polling active")

	rt.SetState("$live", false)
	waitCond(func() bool {
		return tt.Timers() == 0 && !tt.HasText("Pause") && !tt.HasText("Refresh")
	}, "timer stop and live toolbar hide after toggling $live=false")
	assertOpenUIReactiveClean(t, tt)

	noRightSrc := strings.Join([]string{
		`$live = false`,
		`q = Query("feed.read", {}, {status: "live"}, $live ? 2 : 0)`,
		`root = Text("static")`,
	}, "\n")
	noRightDoc := ParseBatch(lib, noRightSrc)
	if len(noRightDoc.Errors) != 0 {
		t.Fatalf("parse noRightSrc errors: %+v", noRightDoc.Errors)
	}
	noRightRT := NewRuntimeCtx(func(_ context.Context, _ string, _ map[string]any) (any, error) {
		return map[string]any{"status": "live"}, nil
	})
	ttNoRight := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  toks,
			Doc:     noRightDoc,
			Runtime: noRightRT,
		})
	}, 900, 600)
	defer ttNoRight.Close()
	ttNoRight.Frame()
	if ttNoRight.HasText("Pause") || ttNoRight.Timers() != 0 {
		t.Fatalf("no-right doc started with live UI or timer: timers=%d texts=%v", ttNoRight.Timers(), ttNoRight.Texts())
	}
	noRightRT.SetState("$live", true)
	deadline := time.Now().Add(2 * time.Second)
	for {
		ttNoRight.Frame()
		if ttNoRight.Timers() == 1 && ttNoRight.HasText("Pause") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for toolbar to appear without right controls: timers=%d texts=%v",
				ttNoRight.Timers(), ttNoRight.Texts())
		}
		time.Sleep(5 * time.Millisecond)
	}
	assertOpenUIReactiveClean(t, ttNoRight)
}

func TestRuntimeSyncStateInvalidatesDerivedMemoAndRerunsQueries(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$status = "running"`,
		`$filter = "all"`,
		`lbl = "Status: " + $status`,
		`q = Query("items.list", {filter: $filter}, {n: 0})`,
		`root = Stack([Text(lbl), Text("n=" + q.n)])`,
	}, "\n")
	doc := ParseBatch(lib, src)
	if len(doc.Errors) != 0 {
		t.Fatalf("parse errors: %+v", doc.Errors)
	}
	var mu sync.Mutex
	var filters []string
	rt := NewRuntimeCtx(func(_ context.Context, _ string, args map[string]any) (any, error) {
		mu.Lock()
		f, _ := args["filter"].(string)
		filters = append(filters, f)
		n := len(filters)
		mu.Unlock()
		return map[string]any{"n": n}, nil
	})
	toks := kit.ResolveTokensOrDefault(kit.Tokens{Palette: theme.Campbell().Palette()})
	tt := ui.NewTester(func() {
		RenderDocument(RenderProps{
			Tokens:  toks,
			Doc:     doc,
			Runtime: rt,
		})
	}, 900, 600)
	defer tt.Close()

	waitCond := func(cond func() bool, desc string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			tt.Frame()
			if cond() {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s (texts=%v)", desc, tt.Texts())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	waitCond(func() bool { return tt.HasText("Status: running") && tt.HasText("n=1") }, "initial derived label and query")

	revBefore := rt.Revision().Peek()
	if changed := rt.SyncState(map[string]any{"$status": "running", "$filter": "all"}); changed {
		t.Fatal("SyncState with unchanged values must return false")
	}
	tt.Frame()
	if rt.Revision().Peek() != revBefore {
		t.Fatalf("unchanged SyncState bumped Revision from %d to %d", revBefore, rt.Revision().Peek())
	}

	if changed := rt.SyncState(map[string]any{"$status": "done", "$filter": "errors"}); !changed {
		t.Fatal("SyncState with changed values must return true")
	}
	waitCond(func() bool { return tt.HasText("Status: done") && tt.HasText("n=2") }, "updated derived label and dependent query")

	mu.Lock()
	gotFilters := slices.Clone(filters)
	mu.Unlock()
	if !slices.Equal(gotFilters, []string{"all", "errors"}) {
		t.Fatalf("query filters = %v, want [all errors]", gotFilters)
	}
	assertOpenUIReactiveClean(t, tt)
}

func TestOpenUISurfacesMatchChatCanvasHierarchy(t *testing.T) {
	darkTheme := theme.Dark()
	darkPal := darkTheme.Palette()
	darkToks := kit.TokensFromTheme(darkTheme, kit.Tokens{}.UIFont, kit.Tokens{}.TerminalFont)
	ot := resolveOpenUITokens(darkToks)
	if ot.cardBG != kit.ChatSurface(darkPal) || ot.nestedBG != kit.ChatSurfaceHover(darkPal) || ot.wellBG != kit.ChatCanvas(darkPal) {
		t.Fatalf("dark OpenUI surfaces mismatch Chat hierarchy: card=%+v nested=%+v well=%+v",
			ot.cardBG, ot.nestedBG, ot.wellBG)
	}
	if got := resolveSVGColorToken("bg", darkPal); got != formatThemeRGB(darkPal.UIChatCanvas()) {
		t.Fatalf("SVG bg token = %q, want %q", got, formatThemeRGB(darkPal.UIChatCanvas()))
	}
	if got := resolveSVGColorToken("card", darkPal); got != formatThemeRGB(darkPal.UIChatSurface()) {
		t.Fatalf("SVG card token = %q, want %q", got, formatThemeRGB(darkPal.UIChatSurface()))
	}

	lightTheme := theme.Light()
	lightPal := lightTheme.Palette()
	lightToks := kit.TokensFromTheme(lightTheme, kit.Tokens{}.UIFont, kit.Tokens{}.TerminalFont)
	lot := resolveOpenUITokens(lightToks)
	if lot.cardBG != kit.ChatSurface(lightPal) || lot.wellBG != kit.ChatSurfaceHover(lightPal) {
		t.Fatalf("light OpenUI surfaces mismatch Chat hierarchy: card=%+v well=%+v", lot.cardBG, lot.wellBG)
	}
}
