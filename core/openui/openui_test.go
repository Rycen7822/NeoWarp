package openui

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeadlessEvalStateAndActions(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`]]>openui:content`,
		`$filter = "all"`,
		`$count = 1`,
		`save = Mutation("save_cfg", {filter: $filter, count: $count})`,
		`root = Stack([`,
		`  Text("Filter=" + $filter + " Count=" + $count),`,
		`  Button("Bump", Action([@Set($count, $count + 1), @Run(save)]), "primary"),`,
		`  Button("Ask", @ToAssistant("Check " + $filter, {count: $count})),`,
		`  Button("Open", @OpenUrl("https://example.com/run")),`,
		`  Button("BadUrl", @OpenUrl("javascript:alert(1)")),`,
		`  Button("File", @OpenFile("train.py", 42))`,
		`])`,
		`]]>openui:context`,
		`{"$filter": "gpu"}`,
		`]]>openui:end`,
	}, "\n")

	doc := ParseBatchWithContext(lib, src)
	if doc == nil || doc.Root == nil {
		t.Fatalf("expected valid parsed document, errors=%+v", doc.Errors)
	}
	if doc.ContextJSON == "" {
		t.Fatal("expected ContextJSON to be extracted")
	}

	var mutCalls int
	rt := NewHeadlessRuntimeCtx(func(_ context.Context, tool string, args map[string]any) (any, error) {
		if tool == "save_cfg" {
			mutCalls++
			return map[string]any{"saved": true, "args": args}, nil
		}
		return nil, errors.New("unexpected tool")
	})
	rt.SyncDocument(doc)

	evalDoc := rt.EvaluateCurrent()
	children, _ := evalDoc.Root.Props["children"].([]any)
	if len(children) < 6 {
		t.Fatalf("expected 6 root children, got %d", len(children))
	}
	txtNode := children[0].(*ComponentNode)
	if got := txtNode.Props["text"]; got != "Filter=gpu Count=1" {
		t.Fatalf("unexpected initial evaluated text: %v", got)
	}

	bumpBtn := children[1].(*ComponentNode)
	rt.DispatchAction(bumpBtn.Props["action"].(*ActionPlan), "", nil)
	if mutCalls != 1 {
		t.Fatalf("expected 1 mutation call, got %d", mutCalls)
	}
	if got := rt.GetState("$count"); got != float64(2) {
		t.Fatalf("expected $count=2 after @Set, got %#v", got)
	}
	if status, _, _, ok := rt.ReadMutation("save"); !ok || status != "success" {
		t.Fatalf("expected save mutation status=success, got ok=%v status=%q", ok, status)
	}

	var events []ActionEvent
	onEv := func(ev ActionEvent) { events = append(events, ev) }
	rt.DispatchAction(children[2].(*ComponentNode).Props["action"].(*ActionPlan), "", onEv)
	rt.DispatchAction(children[3].(*ComponentNode).Props["action"].(*ActionPlan), "", onEv)
	rt.DispatchAction(children[4].(*ComponentNode).Props["action"].(*ActionPlan), "", onEv)
	rt.DispatchAction(children[5].(*ComponentNode).Props["action"].(*ActionPlan), "", onEv)

	if len(events) != 3 {
		t.Fatalf("expected 3 host events (unsafe javascript url blocked), got %d: %+v", len(events), events)
	}
	if events[0].Type != "continue_conversation" || events[0].HumanFriendlyMessage != "Check gpu" {
		t.Fatalf("unexpected ToAssistant event: %+v", events[0])
	}
	if events[1].Type != "open_url" || events[1].Params["url"] != "https://example.com/run" {
		t.Fatalf("unexpected OpenUrl event: %+v", events[1])
	}
	if events[2].Type != "OpenFile" || events[2].Params["path"] != "train.py" {
		t.Fatalf("unexpected OpenFile event: %+v", events[2])
	}

	if !rt.SyncState(map[string]any{"$filter": "loss"}) {
		t.Fatal("expected SyncState to report change")
	}
	if rt.SyncState(map[string]any{"$filter": "loss"}) {
		t.Fatal("expected identical SyncState to report no change")
	}
	rt.ResetState("$count")
	if got := rt.GetState("$count"); got != float64(1) {
		t.Fatalf("expected ResetState to restore $count=1, got %#v", got)
	}

	sp := NewStreamParser(lib)
	sp.WriteChunk("root = Stack([\n  Text(\"hello\")")
	sp.WriteChunk("\n])")
	streamDoc := sp.End()
	if streamDoc == nil || streamDoc.Root == nil || streamDoc.Incomplete {
		t.Fatalf("expected complete stream document, got %+v", streamDoc)
	}
}

func TestHeadlessRuntimeQueriesAndPolicy(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$step = 1`,
		`q1 = Query("run.meta", {step: $step}, {run_id: "none"}, 2)`,
		`q2 = Query("run.metrics", {run_id: q1.run_id}, {loss: 0}, 3)`,
		`root = Stack([`,
		`  Stat("Run", q1.run_id),`,
		`  Stat("Loss", q2.loss)`,
		`])`,
	}, "\n")
	doc := ParseBatch(lib, src)

	var order []string
	var forcedCount atomic.Int32
	var q2Status atomic.Value
	q2Status.Store("live")
	var failQ2 atomic.Bool

	rt := NewHeadlessRuntimeCtx(func(ctx context.Context, tool string, args map[string]any) (any, error) {
		if IsForcedRefresh(ctx) {
			forcedCount.Add(1)
		}
		order = append(order, tool)
		switch tool {
		case "run.meta":
			return map[string]any{
				"run_id": "exp-" + ToStringJS(args["step"]),
				"status": "live",
			}, nil
		case "run.metrics":
			if failQ2.Load() {
				return nil, errors.New("metrics backend unavailable")
			}
			return map[string]any{
				"loss":   0.42,
				"status": q2Status.Load().(string),
			}, nil
		default:
			return nil, errors.New("unknown tool")
		}
	})
	rt.SetPolicy(LivePolicy{
		MinRefreshSeconds:   3,
		IdleSlowdownSeconds: 30,
		AutoPauseInactive:   true,
		MaxPollingQueries:   2,
	})
	rt.SyncDocument(doc)

	if len(order) != 2 || order[0] != "run.meta" || order[1] != "run.metrics" {
		t.Fatalf("expected topological query order [run.meta run.metrics], got %v", order)
	}
	evalDoc := rt.EvaluateCurrent()
	ch := evalDoc.Root.Props["children"].([]any)
	if ch[0].(*ComponentNode).Props["value"] != "exp-1" {
		t.Fatalf("expected q1 value exp-1, got %v", ch[0].(*ComponentNode).Props["value"])
	}
	if ch[1].(*ComponentNode).Props["value"] != 0.42 {
		t.Fatalf("expected q2 value 0.42, got %v", ch[1].(*ComponentNode).Props["value"])
	}

	sec1, ok1 := rt.EffectiveRefreshSeconds("q1", rt.Policy())
	if !ok1 || sec1 != 3 {
		t.Fatalf("expected q1 clamped to MinRefreshSeconds=3, got (%d, %v)", sec1, ok1)
	}
	sum := rt.LiveSummary(rt.Policy())
	if sum.Status != "live" || sum.ActiveCount != 2 || sum.ErrorCount != 0 {
		t.Fatalf("unexpected live summary: %+v", sum)
	}

	if !rt.RefreshQuery("q2") {
		t.Fatal("expected manual RefreshQuery(q2) to succeed")
	}
	if forcedCount.Load() != 1 {
		t.Fatalf("expected IsForcedRefresh on manual RefreshQuery, got %d", forcedCount.Load())
	}

	failQ2.Store(true)
	if !rt.RefreshDueQueries("q2") {
		t.Fatal("expected RefreshDueQueries(q2) to execute")
	}
	if errs := rt.QueryErrorList(); len(errs) != 1 || errs[0].StatementID != "q2" {
		t.Fatalf("expected q2 query error diagnostic, got %+v", errs)
	}
	if s := rt.LiveSummary(rt.Policy()); s.Status != "error" || s.ErrorCount == 0 {
		t.Fatalf("expected error live summary, got %+v", s)
	}
	if secBackoff, ok := rt.EffectiveRefreshSeconds("q2", rt.Policy()); !ok || secBackoff <= 3 {
		t.Fatalf("expected error backoff > 3s, got (%d, %v)", secBackoff, ok)
	}

	failQ2.Store(false)
	q2Status.Store("finished")
	if !rt.RefreshQuery("q2") {
		t.Fatal("expected recovery refresh of q2 to succeed")
	}
	if _, active := rt.EffectiveRefreshSeconds("q2", rt.Policy()); active {
		t.Fatal("expected finished query to auto-pause when AutoPauseInactive is true")
	}

	rt.SetLivePaused(true)
	if s := rt.LiveSummary(rt.Policy()); s.Status != "paused" || !s.Paused {
		t.Fatalf("expected paused summary, got %+v", s)
	}
}

func TestExtractSurfaceMetricsProgressMarkdownAndCollapsible(t *testing.T) {
	origNow := NowFunc
	NowFunc = func() time.Time { return time.Date(2026, 12, 30, 1, 2, 3, 0, time.UTC) }
	t.Cleanup(func() { NowFunc = origNow })

	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$logsOpen = true`,
		`root = Stack([`,
		`  Header("Training Run #42", "ResNet-50 on RTX 4090"),`,
		`  Row([`,
		`    Stat("Loss", 0.25, null, 0.50, "down"),`,
		`    KPI("GPU Util", 94, "+4%", null, "up", "number", null, "%"),`,
		`    Metric("Step", 1200)`,
		`  ]),`,
		`  Progress(60, 100, "Epoch 6/10", "success"),`,
		`  Goal("Target Acc", 88, 95, "%", "info"),`,
		`  Alert("VRAM High", "Using 22.1 / 24 GB", "warning"),`,
		`  Callout("Hidden Note", "Should not render", "info", false),`,
		`  Steps([StepItem("Load Data", "done", "12s", "50k images"), StepItem("Train", "running", "8m", "epoch 6")]),`,
		`  Details("Recent Logs", [Code("step=1200 loss=0.25", "log")], $logsOpen)`,
		`])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	rt := NewHeadlessRuntime(nil)
	rt.SyncDocument(doc)

	model := ExtractSurface(rt.EvaluateCurrent(), rt, "board-42", "", "")
	if model.SurfaceID != "board-42" || model.Title != "Training Run #42" || model.Subtitle != "ResNet-50 on RTX 4090" {
		t.Fatalf("unexpected surface metadata: %+v", model)
	}
	if model.Status != "ok" || model.UpdatedAt != "2026-12-30T01:02:03Z" || model.ContentHash == "" {
		t.Fatalf("unexpected status/timestamp/hash: %+v", model)
	}

	var (
		gotMetrics     []SurfaceMetric
		gotProgress    []*SurfaceProgress
		gotMarkdowns   []string
		gotCollapsible *SurfaceCollapsible
	)
	for _, blk := range model.Blocks {
		switch blk.Kind {
		case BlockMetricRow:
			gotMetrics = append(gotMetrics, blk.Metrics...)
		case BlockProgress:
			gotProgress = append(gotProgress, blk.Progress)
		case BlockMarkdown:
			gotMarkdowns = append(gotMarkdowns, blk.Markdown)
		case BlockCollapsible:
			gotCollapsible = blk.Collapsible
		}
	}

	if len(gotMetrics) != 3 {
		t.Fatalf("expected 3 coalesced metrics, got %d: %+v", len(gotMetrics), gotMetrics)
	}
	if gotMetrics[0].Label != "Loss" || gotMetrics[0].Delta != "-50.0%" || gotMetrics[0].Tone != "success" {
		t.Fatalf("unexpected first metric: %+v", gotMetrics[0])
	}
	if gotMetrics[1].Value != "94%" {
		t.Fatalf("expected formatted GPU Util with unit, got %+v", gotMetrics[1])
	}
	if len(gotProgress) != 2 || gotProgress[0].Percent != 60 || gotProgress[1].Max != 95 {
		t.Fatalf("unexpected progress blocks: %+v", gotProgress)
	}
	joinedMD := strings.Join(gotMarkdowns, "\n")
	if !strings.Contains(joinedMD, "VRAM High") || strings.Contains(joinedMD, "Should not render") {
		t.Fatalf("unexpected markdown output: %q", joinedMD)
	}
	if !strings.Contains(joinedMD, "Load Data") {
		t.Fatalf("expected Steps content in markdown, got %q", joinedMD)
	}
	if gotCollapsible == nil || gotCollapsible.Title != "Recent Logs" || !gotCollapsible.Expanded {
		t.Fatalf("unexpected collapsible block: %+v", gotCollapsible)
	}
	if len(gotCollapsible.Children) != 1 || gotCollapsible.Children[0].Kind != BlockMarkdown ||
		!strings.Contains(gotCollapsible.Children[0].Markdown, "step=1200 loss=0.25") {
		t.Fatalf("unexpected collapsible children: %+v", gotCollapsible.Children)
	}
}

func TestExtractSurfaceChartsTablesFormsActionsAndFallbacks(t *testing.T) {
	lib := DefaultNeoWarpLibrary()
	src := strings.Join([]string{
		`$lr = 0.001`,
		`$opt = "adamw"`,
		`stopRun = Mutation("run.stop", {id: "exp-1"})`,
		`root = Stack([`,
		`  LineChart(["e1", "e2", "e3"], [Series("Train", [1.2, 0.7, 0.4]), Series("Val", [1.3, 0.8, 0.5])], "Loss Curve"),`,
		`  PieChart(["Train", "Eval"], [80, 20], "Split", "donut"),`,
		`  Gauge("GPU Temp", 72, 100, "C", "warning"),`,
		`  Heatmap(["r1"], ["c1"], [[0.9]], "Attention Map"),`,
		`  Svg([SvgText(10, 20, "Encoder"), Rect(0, 0, 100, 40)], "0 0 100 40", "Arch Diagram"),`,
		`  Diagram("Pipeline", [DiagramNode("a", "Ingest"), DiagramNode("b", "Train")], [DiagramEdge("a", "b")]),`,
		`  Math("\\mathcal{L} = -\\sum y \\log p"),`,
		`  Table([Col("Metric", ["Loss", "Acc"]), Col("Value", [0.4, 92.5], "number")], false, 10, null, false, false, "Summary"),`,
		`  Form("hyperparams", [`,
		`    FormControl("Learning Rate", NumberInput("lr", 0.0001, 0.1, 0.0001, $lr)),`,
		`    FormControl("Optimizer", Select("opt", [SelectItem("adamw", "AdamW"), SelectItem("sgd", "SGD")], $opt)),`,
		`    Checkbox("fp16", "Use FP16", true),`,
		`    Button("Apply", @ToAssistant("Apply hyperparams"), "primary")`,
		`  ]),`,
		`  Buttons([`,
		`    Button("Refresh", @Set($opt, "sgd"), "secondary"),`,
		`    Button("Stop Run", @Run(stopRun), "danger")`,
		`  ])`,
		`])`,
	}, "\n")

	doc := ParseBatch(lib, src)
	rt := NewHeadlessRuntime(nil)
	rt.SyncDocument(doc)
	rt.SetFormField("hyperparams", "fp16", false, "checkbox")

	model1 := ExtractSurface(rt.EvaluateCurrent(), rt, "exp-board", "Experiment", "")
	if len(model1.Blocks) == 0 {
		t.Fatal("expected non-empty extracted blocks")
	}

	var (
		charts    []*SurfaceChart
		fallbacks []*SurfaceVisualFallback
		tables    []*SurfaceTable
		forms     []*SurfaceForm
		actions   []SurfaceAction
	)
	for _, blk := range model1.Blocks {
		if blk.NodeID == "" {
			t.Fatalf("every SurfaceBlock must have a non-empty NodeID: %+v", blk)
		}
		switch blk.Kind {
		case BlockChart:
			charts = append(charts, blk.Chart)
		case BlockVisualFallback:
			fallbacks = append(fallbacks, blk.Visual)
		case BlockTable:
			tables = append(tables, blk.Table)
		case BlockForm:
			forms = append(forms, blk.Form)
		case BlockActions:
			actions = append(actions, blk.Actions...)
		}
	}

	if len(charts) != 3 {
		t.Fatalf("expected 3 supported charts (line, donut, gauge), got %d: %+v", len(charts), charts)
	}
	if charts[0].ChartType != "line" || len(charts[0].Series) != 2 || len(charts[0].Series[0].Points) != 3 {
		t.Fatalf("unexpected line chart: %+v", charts[0])
	}
	if *charts[0].Series[0].Points[2].Y != 0.4 || charts[0].Series[0].Points[2].Label != "e3" {
		t.Fatalf("unexpected line chart point: %+v", charts[0].Series[0].Points[2])
	}
	if charts[1].ChartType != "donut" || len(charts[1].Series[0].Points) != 2 {
		t.Fatalf("unexpected pie/donut chart: %+v", charts[1])
	}
	if charts[2].ChartType != "gauge" || *charts[2].Series[0].Points[0].Y != 72 {
		t.Fatalf("unexpected gauge chart: %+v", charts[2])
	}

	if len(fallbacks) != 4 {
		t.Fatalf("expected 4 visual fallbacks (heatmap/svg/diagram/math), got %d: %+v", len(fallbacks), fallbacks)
	}
	wantFallbackKinds := []string{"openui", "svg", "diagram", "math"}
	for i, want := range wantFallbackKinds {
		if fallbacks[i].Kind != want || fallbacks[i].SourceHash == "" {
			t.Fatalf("fallback[%d] = %+v, want kind=%q with hash", i, fallbacks[i], want)
		}
	}
	if !strings.Contains(fallbacks[1].TextSummary, "Encoder") {
		t.Fatalf("expected svg fallback summary to include SvgText, got %q", fallbacks[1].TextSummary)
	}
	if !strings.Contains(fallbacks[2].TextSummary, "Ingest -> Train") {
		t.Fatalf("expected diagram fallback summary to include nodes, got %q", fallbacks[2].TextSummary)
	}

	if len(tables) != 1 || tables[0].TotalRows != 2 || len(tables[0].Columns) != 2 {
		t.Fatalf("unexpected table: %+v", tables)
	}
	if tables[0].Rows[1]["Metric"] != "Acc" || tables[0].Rows[1]["Value"] != 92.5 {
		t.Fatalf("unexpected table row[1]: %+v", tables[0].Rows[1])
	}

	if len(forms) != 1 || forms[0].Name != "hyperparams" || len(forms[0].Fields) != 3 {
		t.Fatalf("unexpected form: %+v", forms)
	}
	if forms[0].SubmitLabel != "Apply" || forms[0].SubmitAction == "" {
		t.Fatalf("expected Apply submit action on form, got %+v", forms[0])
	}
	if forms[0].Fields[0].Value != 0.001 || forms[0].Fields[1].Value != "adamw" || len(forms[0].Fields[1].Options) != 2 {
		t.Fatalf("unexpected form fields: %+v", forms[0].Fields)
	}
	if forms[0].Fields[2].Value != false {
		t.Fatalf("expected live runtime override fp16=false, got %#v", forms[0].Fields[2].Value)
	}

	if len(actions) != 2 {
		t.Fatalf("expected 2 standalone actions, got %d: %+v", len(actions), actions)
	}
	if actions[0].RequiresConfirm {
		t.Fatalf("expected Refresh not to require confirm: %+v", actions[0])
	}
	if !actions[1].RequiresConfirm || actions[1].Style != "danger" {
		t.Fatalf("expected Stop Run danger/mutation to require confirm: %+v", actions[1])
	}

	origNow := NowFunc
	NowFunc = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { NowFunc = origNow })
	model2 := ExtractSurface(rt.EvaluateCurrent(), rt, "exp-board", "Experiment", "")
	if model1.ContentHash != model2.ContentHash {
		t.Fatalf("expected deterministic ContentHash across timestamps: %s != %s", model1.ContentHash, model2.ContentHash)
	}
	rt.SetState("$lr", 0.002)
	model3 := ExtractSurface(rt.EvaluateCurrent(), rt, "exp-board", "Experiment", "")
	if model3.ContentHash == model1.ContentHash {
		t.Fatal("expected ContentHash to change when evaluated state changes")
	}
}
