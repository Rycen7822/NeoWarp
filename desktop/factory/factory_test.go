package factory

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/diagram"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testFactoryTokens(dark bool, locale config.Locale) kit.Tokens {
	var th theme.Theme = theme.Campbell()
	if !dark {
		th = theme.Light()
	}
	toks := kit.TokensFromTheme(th, config.FontSpec{}, config.FontSpec{})
	toks.Locale = locale
	return toks
}

func assertFactoryReactiveClean(t *testing.T, tt *ui.Tester) {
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

func sampleFactoryState() *State {
	st := NewState()
	st.PluginConnected.Set(true)
	st.PluginState.Set(factoryv1.StateConnected)
	st.Factories.Set([]FactoryItem{
		{
			ID:                    "fac-core",
			Name:                  "Core Service",
			Status:                "active",
			RootDir:               "D:/repos/core-service",
			IssuePrefix:           "CORE",
			SafetyPreset:          factoryv1.SafetyBalanced,
			EffectiveSafetyPreset: factoryv1.SafetyBalanced,
			ActiveRuns:            1,
			PendingApprovals:      2,
		},
	})
	st.SelectedFactoryID.Set("fac-core")
	st.Runs.Set([]RunSummary{
		{
			RunID:           "run-0196abc001",
			FactoryID:       "fac-core",
			BlueprintName:   "bugfix-pipeline",
			BlueprintSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Status:          "running",
			CurrentStageKey: "implement",
			TotalVisits:     3,
		},
	})
	st.SelectedRunID.Set("run-0196abc001")
	snapJSON := json.RawMessage(`{
		"schema_version":"1.0.0",
		"factory_name":"bugfix-pipeline",
		"safety_preset":"balanced",
		"stage_order":["triage","implement","review","gate"],
		"stages":{
			"triage":{
				"key":"triage","display_name":"Triage","kind":"agent",
				"worker":"triage-bot","workspace_isolation":"readonly_shared",
				"transitions":[{"stage":"implement","unconditional":true}]
			},
			"implement":{
				"key":"implement","display_name":"Implement","kind":"agent",
				"worker":"coder","workspace_isolation":"isolated",
				"transitions":[{"stage":"review","unconditional":true}]
			},
			"review":{
				"key":"review","display_name":"L2 Review","kind":"agent",
				"worker":"reviewer","workspace_isolation":"readonly_shared",
				"transitions":[{"stage":"gate","unconditional":true}]
			},
			"gate":{
				"key":"gate","display_name":"Human Gate","kind":"human_gate",
				"goal_gate":true,"workspace_isolation":"readonly_shared"
			}
		}
	}`)
	st.ApplyRunDetailSnapshot(st.NextRunGen(), &RunDetail{
		RunSummary: RunSummary{
			RunID:           "run-0196abc001",
			FactoryID:       "fac-core",
			BlueprintName:   "bugfix-pipeline",
			BlueprintSHA256: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Status:          "running",
			CurrentStageKey: "implement",
		},
		BlueprintSnapshotJSON: snapJSON,
		Stages: []StageRunView{
			{
				StageRunID:         "sr-1",
				StageKey:           "triage",
				VisitNum:           1,
				AttemptNum:         1,
				Status:             "succeeded",
				Worker:             "triage-bot",
				WorkspaceIsolation: "readonly_shared",
				WeightedTokens:     4200,
				ElapsedMS:          12000,
				GitCommitSHA:       "1111111111111111111111111111111111111111",
				CanFork:            true,
				CanRewind:          true,
			},
			{
				StageRunID:         "sr-2",
				StageKey:           "implement",
				VisitNum:           1,
				AttemptNum:         2,
				Status:             "running",
				Worker:             "coder",
				WorkspaceIsolation: "isolated",
				ConversationID:     "sess-impl-99",
				LastDurableSeq:     42,
				WeightedTokens:     18500,
				ElapsedMS:          65000,
				GitCommitSHA:       "2222222222222222222222222222222222222222",
				DiffFilePath:       "pkg/worker.go",
				DiffPatch:          "--- a/pkg/worker.go\n+++ b/pkg/worker.go\n@@ -1,2 +1,3 @@\n package pkg\n+const Ready = true\n",
				L1StderrTail:       "FAIL pkg/worker_test.go:14 expected ready=true\nPASS after retry\n",
				L2PassedCount:      1,
				L2TotalCount:       2,
				L2Verdict:          "blocked",
				L2Findings: []ReviewFinding{
					{
						Reviewer: "claude-opus",
						Model:    "claude-opus",
						Severity: "high",
						File:     "pkg/worker.go",
						Line:     2,
						Message:  "guard concurrent ready mutation",
					},
				},
				FinalOutputJSON: `{"status":"ready","files":["pkg/worker.go"]}`,
				CanFork:         true,
				CanRewind:       true,
			},
		},
	})
	st.Quotas.Set([]QuotaScopeView{
		{
			ScopeType:                  factoryv1.ScopeFactory,
			ScopeID:                    "fac-core",
			WeightedTokensLimit:        100_000,
			WeightedTokensUsed:         72_000,
			WeightedTokensHeld:         12_000,
			TurnsLimit:                 100,
			TurnsUsed:                  40,
			TurnsHeld:                  5,
			DisplayUSDBudgetMicroCents: 20 * factoryv1.UnitsPerUSD,
			DisplayUSDUsedMicroCents:   425 * factoryv1.UnitsPerUSD / 100,
		},
	})
	nowMS := time.Now().UnixMilli()
	st.NowTick.Set(nowMS)
	st.Brake.Set(BrakeView{
		FactoryID:     "fac-core",
		State:         "open",
		Reason:        "failure rate 85%",
		NextProbeAtMS: nowMS + 42_000,
	})
	st.PRWatch.Set(PRWatchSummary{OpenPRs: 3, AttentionCount: 1, FixPushes: 2})
	return st
}

func TestNoHardcodedColorsOrForbiddenImportsAST(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir desktop/factory: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	forbiddenSubstrs := []string{
		"s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB(", "theme.RGBA{", ".Hex(", "s.Overflow(s.ScrollX)",
	}
	forbiddenImports := []string{
		"modernc.org/sqlite", "webview", "webkit", "wails", "net/http", "os/exec", "neowarp/plugins/",
	}
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		checked++
		data, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(data)
		for _, bad := range forbiddenSubstrs {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains forbidden pattern %q", name, bad)
			}
		}
		if m := hexLiteral.FindString(src); m != "" {
			t.Errorf("%s contains hardcoded hex color literal %q", name, m)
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
			if lit, ok := n.(*ast.CompositeLit); ok {
				if sel, ok := lit.Type.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "theme" && sel.Sel.Name == "RGBA" {
						t.Errorf("%s constructs hardcoded theme.RGBA literal", name)
					}
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("checked zero source files in desktop/factory")
	}
}

func TestRenderDarkLightENAndZhCNThemesAndLocales(t *testing.T) {
	cases := []struct {
		name   string
		dark   bool
		locale config.Locale
	}{
		{name: "dark-en", dark: true, locale: config.LocaleEN},
		{name: "light-en", dark: false, locale: config.LocaleEN},
		{name: "dark-zh", dark: true, locale: config.LocaleZhCN},
		{name: "light-zh", dark: false, locale: config.LocaleZhCN},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			toks := testFactoryTokens(tc.dark, tc.locale)
			st := sampleFactoryState()
			defer st.Close()

			tt := ui.NewTester(func() {
				ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
					ui.Box().Style(s.Width(260), s.Height(s.Fill), s.NoShrink(true)).Children(func() {
						RenderSidebar(SidebarProps{Tokens: toks, State: st})
					})
					ui.Box().Style(s.Grow(1), s.MinWidth(0), s.Height(s.Fill)).Children(func() {
						RenderPane(PaneProps{Tokens: toks, State: st})
					})
				})
			}, 1280, 800)
			defer tt.Close()
			tt.Frame()

			wantUSDDisclaimer := i18n.T(tc.locale, i18n.KeyFactoryQuotaUSDDisclaimer)
			wantBrakeOpen := i18n.T(tc.locale, i18n.KeyFactoryBrakeOpen)
			wantStop := i18n.T(tc.locale, i18n.KeyFactoryCancelRun)
			if !tt.HasText("Core Service") || !tt.HasText(wantUSDDisclaimer) ||
				!tt.HasText(wantBrakeOpen) || !tt.HasText(wantStop) {
				t.Fatalf("missing expected texts for %s: texts=%v", tc.name, tt.Texts())
			}
			assertFactoryReactiveClean(t, tt)
		})
	}
}

func TestDAGNodeClickSelectionAndStageInspectorTabs(t *testing.T) {
	toks := testFactoryTokens(true, config.LocaleEN)
	st := sampleFactoryState()
	defer st.Close()

	var openedChat, openedDiff, forkedRun, rewoundRun string
	actions := Actions{
		OnOpenStageChat: func(stage StageRunView) { openedChat = stage.ConversationID },
		OnOpenStageDiff: func(stage StageRunView) { openedDiff = stage.DiffFilePath },
		OnForkStage:     func(runID, stageRunID, sha string) { forkedRun = runID + ":" + stageRunID + ":" + sha[:8] },
		OnRewindStage:   func(runID, stageRunID, sha string) { rewoundRun = runID + ":" + stageRunID + ":" + sha[:8] },
	}

	spec, nodeStates := ProjectBlueprintDAG(st.ActiveRun.Peek(), toks)
	if len(spec.Nodes) != 4 {
		t.Fatalf("expected 4 projected DAG nodes, got %d", len(spec.Nodes))
	}
	if nodeStates["implement"].Status != diagram.NodeStatusRunning || !nodeStates["implement"].Active {
		t.Fatalf("expected active running node state for implement, got %+v", nodeStates["implement"])
	}
	if nodeStates["implement"].ActiveEdge {
		t.Fatalf("running implement node must not pre-highlight outgoing edge, got %+v", nodeStates["implement"])
	}
	for _, n := range spec.Nodes {
		if n.ID == "implement" && n.Shape == diagram.ShapeDiamond {
			t.Fatalf("execution stage implement must use rounded rectangle, not diamond")
		}
	}
	if !strings.Contains(nodeStates["implement"].Detail, "Run 1 · Retry 1") ||
		!strings.Contains(nodeStates["implement"].Detail, "18.5k tok") {
		t.Fatalf("expected visit/retry and token stats in node detail, got %q", nodeStates["implement"].Detail)
	}
	if nodeStates["triage"].Badge != i18n.T(config.LocaleEN, i18n.KeyFactoryIsolationReadOnlyShared) {
		t.Fatalf("expected readonly isolation badge on triage, got %q", nodeStates["triage"].Badge)
	}

	tt := ui.NewTester(func() {
		RenderPane(PaneProps{Tokens: toks, State: st, Actions: actions})
	}, 1200, 820)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	diagState := st.DiagramState()
	if diagState == nil {
		t.Fatal("expected initialized DiagramState")
	}
	layout, err := diagState.Layout()
	if err != nil {
		t.Fatalf("diagram layout error: %v", err)
	}
	var implNode diagram.NodeLayout
	foundNode := false
	for _, n := range layout.Nodes {
		if n.ID == "implement" {
			implNode = n
			foundNode = true
			break
		}
	}
	if !foundNode {
		t.Fatal("missing implement node in diagram layout")
	}

	bounds, ok := tt.Find("Pipeline Flow Canvas")
	if !ok {
		t.Fatal("expected diagram canvas element")
	}
	scale := float32(1)
	if layout.Width > 0 && layout.Height > 0 && bounds.W > 0 && bounds.H > 0 {
		scale = min(float32(1), min(bounds.W/layout.Width, bounds.H/layout.Height))
	}
	offX := (bounds.W - layout.Width*scale) / 2
	offY := (bounds.H - layout.Height*scale) / 2
	clickX := bounds.X + offX + (implNode.Rect.X+implNode.Rect.W/2)*scale
	clickY := bounds.Y + offY + (implNode.Rect.Y+implNode.Rect.H/2)*scale
	tt.ClickAt(ui.Point{X: clickX, Y: clickY})
	tt.Frame()

	if got := st.SelectedStageKey.Peek(); got != "implement" {
		t.Fatalf("expected DAG click to select stage implement, got %q", got)
	}
	if !tt.HasText("Open Full Chat Tab") || !tt.HasText("42 AI messages recorded in this stage. Open the full chat tab to watch live or intervene.") {
		t.Fatalf("expected Chat tab with live session CTA, texts=%v", tt.Texts())
	}

	if err := tt.Click("Open Full Chat Tab"); err != nil {
		t.Fatalf("click Open Full Chat Tab: %v", err)
	}
	if openedChat != "sess-impl-99" {
		t.Fatalf("OnOpenStageChat got %q, want sess-impl-99", openedChat)
	}

	if err := tt.Click("Diff"); err != nil {
		t.Fatalf("switch to Diff tab: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Open in Diff Panel"); err != nil {
		t.Fatalf("click Open in Diff Panel: %v", err)
	}
	if openedDiff != "pkg/worker.go" {
		t.Fatalf("OnOpenStageDiff got %q, want pkg/worker.go", openedDiff)
	}

	if err := tt.Click("Test Logs"); err != nil {
		t.Fatalf("switch to Test Logs tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Last 8 KiB") || !tt.HasText("FAIL pkg/worker_test.go:14 expected ready=true\nPASS after retry") {
		t.Fatalf("expected L1 tail log in inspector, texts=%v", tt.Texts())
	}

	if err := tt.Click("Review"); err != nil {
		t.Fatalf("switch to Review tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Quorum 1/2 · blocked") || !tt.HasText("guard concurrent ready mutation") {
		t.Fatalf("expected L2 quorum findings in inspector, texts=%v", tt.Texts())
	}

	if err := tt.Click("Output"); err != nil {
		t.Fatalf("switch to Output tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("{\n  \"status\": \"ready\",\n  \"files\": [\n    \"pkg/worker.go\"\n  ]\n}") {
		t.Fatalf("expected pretty FinalOutput JSON, texts=%v", tt.Texts())
	}

	if err := tt.Click("Fork Here"); err != nil {
		t.Fatalf("click Fork Here: %v", err)
	}
	if err := tt.Click("Rewind Here"); err != nil {
		t.Fatalf("click Rewind Here: %v", err)
	}
	tt.Frame()
	if rewoundRun != "" {
		t.Fatalf("expected Rewind Here to await confirmation modal before firing, got %q", rewoundRun)
	}
	if st.ConfirmModal.Peek() == nil {
		t.Fatal("expected confirmation modal open for Rewind Here")
	}
	if err := tt.Click("Rewind Here"); err != nil {
		t.Fatalf("confirm Rewind Here in modal: %v", err)
	}
	tt.Frame()
	if forkedRun != "run-0196abc001:sr-2:22222222" || rewoundRun != "run-0196abc001:sr-2:22222222" {
		t.Fatalf("fork/rewind mismatch: fork=%q rewind=%q", forkedRun, rewoundRun)
	}
	assertFactoryReactiveClean(t, tt)
}

func TestEmergencyStopTwoStepConfirmationFlow(t *testing.T) {
	toks := testFactoryTokens(true, config.LocaleEN)
	st := sampleFactoryState()
	defer st.Close()

	var stoppedFID, stoppedReason string
	stopCalls := 0
	actions := Actions{
		OnEmergencyStop: func(factoryID, reason string) {
			stopCalls++
			stoppedFID = factoryID
			stoppedReason = reason
		},
	}

	tt := ui.NewTester(func() {
		RenderPane(PaneProps{Tokens: toks, State: st, Actions: actions})
	}, 1100, 760)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("open overflow menu: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Freeze Factory"); err != nil {
		t.Fatalf("click Freeze Factory trigger: %v", err)
	}
	tt.Frame()
	if st.EmergencyModal.Peek() == nil {
		t.Fatal("expected EmergencyModal open after step-1 click")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if st.EmergencyModal.Peek() != nil {
		t.Fatal("expected Esc dismissal to clear EmergencyModal state")
	}

	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("re-open overflow menu: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Freeze Factory"); err != nil {
		t.Fatalf("re-open Freeze Factory trigger: %v", err)
	}
	tt.Frame()
	if stopCalls != 0 {
		t.Fatalf("step 1 click must open modal without firing Emergency STOP, calls=%d", stopCalls)
	}
	if !tt.HasText("Confirm Freeze Factory") {
		t.Fatalf("expected confirmation modal title, texts=%v", tt.Texts())
	}

	_ = tt.Click("Freeze Now")
	tt.Frame()
	if stopCalls != 0 {
		t.Fatalf("execute button must remain disabled before step-2 confirmation checkbox, calls=%d", stopCalls)
	}

	if err := tt.Focus("Reason (optional) input"); err != nil {
		t.Fatalf("focus reason input: %v", err)
	}
	tt.Type("runaway loop")
	tt.Frame()

	if err := tt.Click("I confirm all running stages will be force-stopped immediately"); err != nil {
		t.Fatalf("click step-2 confirmation checkbox: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Freeze Now"); err != nil {
		t.Fatalf("click Freeze Now: %v", err)
	}
	tt.Frame()

	if stopCalls != 1 || stoppedFID != "fac-core" || stoppedReason != "runaway loop" {
		t.Fatalf("unexpected Emergency STOP dispatch: calls=%d fid=%q reason=%q", stopCalls, stoppedFID, stoppedReason)
	}
	assertFactoryReactiveClean(t, tt)
}

func TestQuotaBarBrakeResetAndPinToBoardOpenUI(t *testing.T) {
	toks := testFactoryTokens(false, config.LocaleEN)
	st := sampleFactoryState()
	defer st.Close()

	var resetFID, pinFID, pinTitle, pinSource string
	actions := Actions{
		OnResetBrake: func(factoryID string) { resetFID = factoryID },
		OnPinToBoard: func(factoryID, title, _, openUISource string) {
			pinFID = factoryID
			pinTitle = title
			pinSource = openUISource
		},
	}

	tt := ui.NewTester(func() {
		RenderQuotaBar(QuotaBarProps{Tokens: toks, State: st, Actions: actions})
	}, 1100, 320)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("~$4.25") || !tt.HasText("Estimated only") {
		t.Fatalf("expected USD display-only telemetry badge, texts=%v", tt.Texts())
	}
	if !tt.HasText("80% Warn") || !tt.HasText("100% Stop") {
		t.Fatalf("expected 80%%/100%% quota threshold indicators, texts=%v", tt.Texts())
	}
	if !tt.HasText("Guard: Paused") || !tt.HasText("Retry in 42s") {
		t.Fatalf("expected open brake badge and probe countdown, texts=%v", tt.Texts())
	}

	if err := tt.Click("Reset Guard"); err != nil {
		t.Fatalf("click Reset Guard: %v", err)
	}
	if resetFID != "fac-core" {
		t.Fatalf("OnResetBrake got %q, want fac-core", resetFID)
	}

	if err := tt.Click("Pin Summary to Board"); err != nil {
		t.Fatalf("click Pin Summary to Board: %v", err)
	}
	tt.Frame()
	if pinFID != "fac-core" || pinTitle != "Core Service" || pinSource == "" {
		t.Fatalf("unexpected Pin to Board callback: fid=%q title=%q len=%d", pinFID, pinTitle, len(pinSource))
	}

	doc := openui.ParseBatch(openui.DefaultNeoWarpLibrary(), pinSource)
	if doc == nil || doc.Root == nil {
		t.Fatalf("generated Pin-to-Board OpenUI failed to parse:\n%s", pinSource)
	}
	if len(doc.Errors) > 0 || len(doc.Unresolved) > 0 {
		t.Fatalf("generated Pin-to-Board OpenUI has errors=%+v unresolved=%+v:\n%s", doc.Errors, doc.Unresolved, pinSource)
	}
	assertFactoryReactiveClean(t, tt)
}

func TestBoardSummaryEscapesSpecialQuotesAndParsesCleanly(t *testing.T) {
	toks := testFactoryTokens(true, config.LocaleZhCN)
	src := BuildFactoryBoardSummary(BoardSummaryInput{
		Factory: FactoryItem{
			ID:               "fac-q",
			Name:             `Core "Alpha" \ Beta`,
			ActiveRuns:       2,
			PendingApprovals: 1,
		},
		Brake: BrakeView{State: "half_open", Reason: `probe "ok"`},
		Quotas: []QuotaScopeView{
			{
				ScopeType:                factoryv1.ScopeFactory,
				ScopeID:                  "fac-q",
				WeightedTokensLimit:      50_000,
				WeightedTokensUsed:       10_000,
				TurnsLimit:               20,
				TurnsUsed:                4,
				DisplayUSDUsedMicroCents: 150 * factoryv1.UnitsPerUSD / 100,
			},
		},
		PRWatch: PRWatchSummary{OpenPRs: 2, AttentionCount: 1},
	}, toks)

	doc := openui.ParseBatch(openui.DefaultNeoWarpLibrary(), src)
	if doc == nil || doc.Root == nil || len(doc.Errors) > 0 || len(doc.Unresolved) > 0 {
		t.Fatalf("escaped zh-CN OpenUI failed validation (errors=%+v unresolved=%+v):\n%s", doc.Errors, doc.Unresolved, src)
	}
}

func TestStateThreadSafeEventQueueAndGenerationGuards(t *testing.T) {
	st := NewState()
	defer st.Close()

	gen1 := st.NextFactoryGen()
	gen2 := st.NextFactoryGen()
	if st.ApplyFactoriesSnapshot(gen1, []FactoryItem{{ID: "stale"}}) {
		t.Fatal("stale generation snapshot must be rejected")
	}
	if !st.ApplyFactoriesSnapshot(gen2, []FactoryItem{{ID: "fresh", Name: "Fresh"}}) {
		t.Fatal("current generation snapshot must be applied")
	}
	if got := st.Factories.Peek(); len(got) != 1 || got[0].ID != "fresh" {
		t.Fatalf("unexpected factories after generation guard: %+v", got)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 80; j++ {
				st.EnqueueEvent(factoryv1.FactoryEventNotification{
					Kind:      factoryv1.EventPluginStatus,
					State:     factoryv1.StateConnected,
					FactoryID: "fresh",
					Summary:   "connected",
				})
				st.PostUpdate(func(s *State) {
					s.Notice.Set("synced")
				})
			}
		}(i)
	}
	wg.Wait()

	if st.DroppedEvents() == 0 {
		t.Fatal("expected bounded event queue to drop oldest overflow items above 256")
	}
	st.DrainNow()
	if !st.PluginConnected.Peek() || st.Notice.Peek() != "synced" {
		t.Fatalf("expected drained UI state updated cleanly: connected=%v notice=%q",
			st.PluginConnected.Peek(), st.Notice.Peek())
	}
}

func TestApplyStageLogsUTF8TailBoundary(t *testing.T) {
	st := NewState()
	defer st.Close()

	gen := st.NextStageGen()
	raw := "a" + strings.Repeat("中文日志测试行\n", 4000)
	if !st.ApplyStageLogs(gen, "stage-utf8", raw) {
		t.Fatal("ApplyStageLogs returned false")
	}
	got := st.StageLogsCache.Peek()["stage-utf8"]
	if len(got) > maxStageLogCacheBytes || len(got) == 0 {
		t.Fatalf("unexpected truncated log length: %d", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncated stage log broke UTF-8 boundary (first bytes=%x)", got[:min(8, len(got))])
	}
	if !strings.HasSuffix(got, "中文日志测试行\n") {
		t.Fatal("truncated stage log did not preserve tail suffix")
	}
}

func TestSetupModalStarterInitAndAsyncErrorRetention(t *testing.T) {
	toks := testFactoryTokens(true, config.LocaleEN)
	st := NewState()
	defer st.Close()
	st.PluginConnected.Set(true)

	repoDir := t.TempDir()
	var savedReqs []RegisterRequest
	failNext := true
	actions := Actions{
		OnSaveFactory: func(req RegisterRequest, done func(error)) {
			savedReqs = append(savedReqs, req)
			if failNext {
				failNext = false
				done(os.ErrPermission)
				return
			}
			done(nil)
		},
	}

	tt := ui.NewTester(func() {
		RenderPane(PaneProps{Tokens: toks, State: st, Actions: actions})
	}, 1100, 760)
	defer tt.Close()

	st.RegisterModal.Set(&RegisterModalState{
		DefaultAgent:       "agy",
		SkippedRemoteCount: 1,
		Projects:           []ProjectOption{{ID: "proj-1", Name: "my-app", Path: repoDir}},
	})
	tt.Frame()

	if !tt.HasText("has no factory.yaml yet.") {
		t.Fatalf("expected missing factory.yaml notice, texts=%v", tt.Texts())
	}
	if !tt.HasText("1 WSL/SSH project(s) hidden — Software Factory currently runs on local folders.") {
		t.Fatalf("expected skipped remote projects hint, texts=%v", tt.Texts())
	}
	if _, ok := tt.Find("Task Prefix (optional) input"); ok {
		t.Fatal("expected optional task prefix collapsed under Advanced options by default")
	}

	if err := tt.Click("Create Config & Connect"); err != nil {
		t.Fatalf("click Create Config & Connect (first attempt): %v", err)
	}
	tt.Frame()
	if st.RegisterModal.Peek() == nil {
		t.Fatal("expected modal to stay open on async save error")
	}
	if !tt.HasText(os.ErrPermission.Error()) {
		t.Fatalf("expected inline error inside modal, texts=%v", tt.Texts())
	}

	if err := tt.Click("Create Config & Connect"); err != nil {
		t.Fatalf("click Create Config & Connect (retry): %v", err)
	}
	tt.Frame()
	if st.RegisterModal.Peek() != nil {
		t.Fatal("expected modal to close after successful save")
	}
	if len(savedReqs) != 2 || !savedReqs[1].InitStarter || savedReqs[1].TemplateID != StarterTemplateStandard ||
		savedReqs[1].AgentID != "antigravity" || savedReqs[1].Name != "my-app" || savedReqs[1].RootDir != repoDir {
		t.Fatalf("unexpected saved request: %+v", savedReqs)
	}
	assertFactoryReactiveClean(t, tt)
}

func TestPanePreviewBlueprintStartRunModalAndConfirmations(t *testing.T) {
	toks := testFactoryTokens(true, config.LocaleEN)
	st := NewState()
	defer st.Close()
	st.PluginConnected.Set(true)
	st.Factories.Set([]FactoryItem{{
		ID:               "fac-demo",
		Name:             "Demo App",
		Status:           "active",
		RootDir:          t.TempDir(),
		PendingApprovals: 2,
	}})
	st.SelectedFactoryID.Set("fac-demo")
	st.ApplyPreviewBlueprint([]byte(`{
		"factory_name": "Demo App",
		"workers": {
			"foreman": {"name":"foreman","role":"foreman","harness":{"type":"antigravity"}}
		},
		"stage_order": ["plan", "implement", "review"],
		"stages": {
			"plan": {
				"key":"plan","display_name":"Plan","kind":"prompt","worker":"foreman",
				"workspace_isolation":"readonly_shared","max_visits":1,
				"prompt":"Outline changes.","transitions":[{"stage":"implement"}]
			},
			"implement": {
				"key":"implement","display_name":"Implement","kind":"agent","worker":"foreman",
				"max_visits":3,"prompt":"Write code and tests.","transitions":[{"stage":"review"}]
			},
			"review": {
				"key":"review","display_name":"Review","kind":"agent","worker":"foreman",
				"workspace_isolation":"readonly_shared","max_visits":1,"prompt":"Audit diff."
			}
		}
	}`))

	var launchedReq LaunchRunRequest
	var deletedFID, approvalsFID string
	actions := Actions{
		OnLaunchRun: func(req LaunchRunRequest, done func(error)) {
			launchedReq = req
			done(nil)
		},
		OnDeleteFactory: func(fid string) { deletedFID = fid },
		OnOpenApprovals: func(fid string) { approvalsFID = fid },
	}

	tt := ui.NewTester(func() {
		RenderPane(PaneProps{Tokens: toks, State: st, Actions: actions})
	}, 1240, 820)
	defer tt.Close()
	tt.Frame()

	if tt.HasText("Queued") {
		t.Fatalf("static preview must not display Queued status, texts=%v", tt.Texts())
	}
	if tt.HasText("Plan & Review are read-only") {
		t.Fatalf("preview explanation should stay hidden behind info button until clicked, texts=%v", tt.Texts())
	}
	if err := tt.Click("About Software Factory"); err != nil {
		t.Fatalf("click pane info button: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Plan & Review are read-only; Implement edits an isolated copy. When done, inspect the Diff and decide whether to merge.") {
		t.Fatalf("expected preview explanation inside info popover after click, texts=%v", tt.Texts())
	}
	if err := tt.Click("About Software Factory"); err != nil {
		t.Fatalf("close pane info popover: %v", err)
	}
	tt.Frame()
	if tt.HasText("80% Warn") {
		t.Fatalf("expected idle quota bar collapsed by default, texts=%v", tt.Texts())
	}
	if err := tt.Click("Details"); err != nil {
		t.Fatalf("expand idle quota details: %v", err)
	}
	tt.Frame()
	if !tt.HasText("80% Warn") {
		t.Fatalf("expected quota chart visible after clicking Details, texts=%v", tt.Texts())
	}

	if !tt.HasText("Single run (no retry)") {
		t.Fatalf("expected Single run (no retry) for plan stage max_visits=1, texts=%v", tt.Texts())
	}

	st.SelectedStageKey.Set("implement")
	tt.Frame()
	if !tt.HasText("Write code and tests.") || !tt.HasText("Antigravity") {
		t.Fatalf("expected preview stage inspector prompt & agent, texts=%v", tt.Texts())
	}

	if err := tt.Click("Open Approvals (2)"); err != nil {
		t.Fatalf("click Open Approvals shortcut: %v", err)
	}
	if approvalsFID != "fac-demo" {
		t.Fatalf("OnOpenApprovals = %q, want fac-demo", approvalsFID)
	}

	if err := tt.Click("Start Run"); err != nil {
		t.Fatalf("open Start Run modal: %v", err)
	}
	tt.Frame()
	if st.StartRunModal.Peek() == nil {
		t.Fatal("expected StartRunModal open")
	}
	if !tt.HasText("Stages: Plan → Implement → Review") {
		t.Fatalf("expected stage pipeline preview in Start Run modal, texts=%v", tt.Texts())
	}
	if err := tt.Focus("Task Objective input"); err != nil {
		t.Fatalf("focus task input: %v", err)
	}
	tt.Type("Add health check endpoint")
	if err := tt.Focus("Base Branch or Commit (optional) input"); err != nil {
		t.Fatalf("focus base ref input: %v", err)
	}
	tt.Type("main")
	tt.Frame()
	if err := tt.Click("Start Run"); err != nil {
		t.Fatalf("submit Start Run modal: %v", err)
	}
	tt.Frame()
	if launchedReq.Task != "Add health check endpoint" || launchedReq.BaseRef != "main" || !launchedReq.LocalOnly {
		t.Fatalf("unexpected default-safe launch payload: %+v", launchedReq)
	}

	if err := tt.Click("More actions"); err != nil {
		t.Fatalf("open header overflow menu: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Remove"); err != nil {
		t.Fatalf("click Remove factory in menu: %v", err)
	}
	tt.Frame()
	if deletedFID != "" {
		t.Fatalf("expected Remove confirmation before deleting, got %q", deletedFID)
	}
	if err := tt.Click("Remove"); err != nil {
		t.Fatalf("confirm Remove factory: %v", err)
	}
	tt.Frame()
	if deletedFID != "fac-demo" {
		t.Fatalf("OnDeleteFactory = %q, want fac-demo", deletedFID)
	}
	assertFactoryReactiveClean(t, tt)
}

func TestWriteStarterFactoryFilesTemplatesAndInspection(t *testing.T) {
	for _, tpl := range []string{StarterTemplateStandard, StarterTemplateQuickFix} {
		dir := t.TempDir()
		before := InspectFactoryDir(dir)
		if !before.Exists || !before.IsDir || before.HasFactoryYAML {
			t.Fatalf("unexpected pre-init inspection for %s: %+v", tpl, before)
		}
		created, err := WriteStarterFactoryFilesWithAgent(dir, "Demo Repo", tpl, "agy")
		if err != nil || !created {
			t.Fatalf("WriteStarterFactoryFilesWithAgent(%s) = (%v, %v)", tpl, created, err)
		}
		rawYAML, err := os.ReadFile(filepath.Join(dir, "factory.yaml"))
		if err != nil {
			t.Fatalf("read generated factory.yaml: %v", err)
		}
		if !strings.Contains(string(rawYAML), "type: antigravity") ||
			strings.Contains(string(rawYAML), "model: default") ||
			!strings.Contains(string(rawYAML), "workspaceIsolation: readonly_shared") {
			t.Fatalf("unexpected generated starter yaml:\n%s", string(rawYAML))
		}
		after := InspectFactoryDir(dir)
		if !after.HasFactoryYAML || after.FactoryNameHint != "Demo-Repo" {
			t.Fatalf("unexpected post-init inspection for %s: %+v", tpl, after)
		}
		again, err := WriteStarterFactoryFiles(dir, "Other", tpl)
		if err != nil || again {
			t.Fatalf("second WriteStarterFactoryFiles must not overwrite existing yaml: (%v, %v)", again, err)
		}
	}
	if got := formatCompactInt(500000); got != "500k" {
		t.Fatalf("formatCompactInt(500000) = %q, want 500k", got)
	}
	if got := formatCompactInt(1250000); got != "1.2M" && got != "1.3M" {
		t.Fatalf("formatCompactInt(1250000) = %q, want ~1.2M/1.3M", got)
	}
}

func TestSidebarEmptyInfoPopoverRevealsOnClick(t *testing.T) {
	toks := testFactoryTokens(true, config.LocaleEN)
	st := NewState()
	defer st.Close()
	st.PluginConnected.Set(true)

	tt := ui.NewTester(func() {
		RenderSidebar(SidebarProps{
			Tokens:     toks,
			State:      st,
			OnCollapse: func() {},
		})
	}, 320, 400)
	defer tt.Close()
	tt.Frame()

	desc := i18n.T(config.LocaleEN, i18n.KeyFactoryEmptyDesc)
	if tt.HasText(desc) {
		t.Fatalf("sidebar empty state must not show explanation text inline before clicking info button, texts=%v", tt.Texts())
	}
	if err := tt.Click("About Software Factory"); err != nil {
		t.Fatalf("click sidebar info button: %v", err)
	}
	tt.Frame()
	if !tt.HasText(desc) {
		t.Fatalf("expected explanation text inside popover after clicking info button, texts=%v", tt.Texts())
	}
	assertFactoryReactiveClean(t, tt)
}

func TestStarterWorktreeRemoteInferenceAndTargetValidation(t *testing.T) {
	base := t.TempDir()
	mainGit := filepath.Join(base, "repo", ".git")
	wtGitDir := filepath.Join(mainGit, "worktrees", "fac-wt")
	if err := os.MkdirAll(wtGitDir, 0o755); err != nil {
		t.Fatalf("mkdir wtGitDir: %v", err)
	}
	gitCfg := "[remote \"origin\"]\n\turl = https://github.com/acme/widget.git\n"
	if err := os.WriteFile(filepath.Join(mainGit, "config"), []byte(gitCfg), 0o600); err != nil {
		t.Fatalf("write main git config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatalf("write commondir: %v", err)
	}

	wtDir := filepath.Join(base, "repo-worktrees", "fac-wt")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatalf("mkdir wtDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(wtDir, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o600); err != nil {
		t.Fatalf("write worktree .git pointer: %v", err)
	}

	insp := InspectFactoryDir(wtDir)
	if !insp.IsGitRepo || insp.HasFactoryYAML {
		t.Fatalf("expected worktree detected as git repo without factory.yaml: %+v", insp)
	}
	created, err := WriteStarterFactoryFilesWithAgent(wtDir, "Widget", StarterTemplateStandard, "codex")
	if err != nil || !created {
		t.Fatalf("WriteStarterFactoryFilesWithAgent = (%v, %v)", created, err)
	}
	raw, err := os.ReadFile(filepath.Join(wtDir, "factory.yaml"))
	if err != nil {
		t.Fatalf("read factory.yaml: %v", err)
	}
	if !strings.Contains(string(raw), "owner: acme") || !strings.Contains(string(raw), "name: widget") {
		t.Fatalf("expected worktree remote owner/name inferred from commondir config:\n%s", string(raw))
	}

	repoDir := filepath.Join(base, "repo")
	def1 := DefaultWorktreePath(repoDir, "Widget")
	if !strings.HasSuffix(filepath.ToSlash(def1), "/repo-worktrees/factory-widget") {
		t.Fatalf("unexpected DefaultWorktreePath: %q", def1)
	}
	if err := os.MkdirAll(def1, 0o755); err != nil {
		t.Fatalf("mkdir def1: %v", err)
	}
	def2 := DefaultWorktreePath(repoDir, "Widget")
	if !strings.HasSuffix(filepath.ToSlash(def2), "/repo-worktrees/factory-widget-2") {
		t.Fatalf("expected collision suffix -2, got %q", def2)
	}

	emptyDir := filepath.Join(base, "empty-target")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatalf("mkdir emptyDir: %v", err)
	}
	if got := ResolveBrowsedWorktreeDir(emptyDir, repoDir, "Widget"); got != emptyDir {
		t.Fatalf("empty dir should be kept directly: got %q want %q", got, emptyDir)
	}
	nonEmptyParent := filepath.Join(base, "existing-parent")
	if err := os.MkdirAll(nonEmptyParent, 0o755); err != nil {
		t.Fatalf("mkdir nonEmptyParent: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyParent, "keep.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write keep.txt: %v", err)
	}
	resolvedChild := ResolveBrowsedWorktreeDir(nonEmptyParent, repoDir, "Widget")
	if filepath.Dir(resolvedChild) != nonEmptyParent || !strings.HasPrefix(filepath.Base(resolvedChild), "factory-widget") {
		t.Fatalf("non-empty parent must resolve to child worktree folder: got %q", resolvedChild)
	}

	if st := InspectWorktreeTarget(repoDir, repoDir); !st.SameAsRepo || st.Valid {
		t.Fatalf("repoDir as worktree target must fail SameAsRepo: %+v", st)
	}
	if st := InspectWorktreeTarget(repoDir, "relative/path"); !st.NotAbs || st.Valid {
		t.Fatalf("relative path must fail NotAbs: %+v", st)
	}
	if st := InspectWorktreeTarget(repoDir, nonEmptyParent); !st.NotEmptyDir || st.Valid {
		t.Fatalf("non-empty dir must fail NotEmptyDir: %+v", st)
	}
	if st := InspectWorktreeTarget(repoDir, emptyDir); !st.Valid {
		t.Fatalf("empty existing dir should be valid: %+v", st)
	}
	if st := InspectWorktreeTarget(repoDir, filepath.Join(base, "brand-new-wt")); !st.Valid {
		t.Fatalf("non-existent path should be valid: %+v", st)
	}
}

func TestSetupModalNewWorktreeModeAndValidation(t *testing.T) {
	toks := testFactoryTokens(true, config.LocaleEN)
	st := NewState()
	defer st.Close()
	st.PluginConnected.Set(true)

	base := t.TempDir()
	gitRepo := filepath.Join(base, "my-app")
	if err := os.MkdirAll(filepath.Join(gitRepo, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir git repo: %v", err)
	}
	nonEmptyPick := filepath.Join(base, "worktree-pool")
	if err := os.MkdirAll(nonEmptyPick, 0o755); err != nil {
		t.Fatalf("mkdir worktree-pool: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyPick, "readme.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("write readme: %v", err)
	}

	var saved []RegisterRequest
	actions := Actions{
		OnBrowseFolder: func(_ string, onPicked func(string)) {
			onPicked(nonEmptyPick)
		},
		OnSaveFactory: func(req RegisterRequest, done func(error)) {
			saved = append(saved, req)
			done(nil)
		},
	}

	tt := ui.NewTester(func() {
		RenderPane(PaneProps{Tokens: toks, State: st, Actions: actions})
	}, 1100, 820)
	defer tt.Close()

	st.RegisterModal.Set(&RegisterModalState{
		DefaultAgent: "codex",
		Projects:     []ProjectOption{{ID: "p1", Name: "my-app", Path: gitRepo}},
	})
	tt.Frame()

	if !tt.HasText("Current Directory") || !tt.HasText("New Worktree") {
		t.Fatalf("expected setup mode segmented toggle for git repo, texts=%v", tt.Texts())
	}
	if err := tt.Click("New Worktree"); err != nil {
		t.Fatalf("click New Worktree: %v", err)
	}
	tt.Frame()

	if !tt.HasText("Worktree Directory") || !tt.HasText("New Branch Name") || !tt.HasText("Create Worktree & Config") {
		t.Fatalf("expected worktree fields and primary CTA, texts=%v", tt.Texts())
	}
	if err := tt.Click("Worktree Directory Browse..."); err != nil {
		t.Fatalf("click worktree browse: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Create Worktree & Config"); err != nil {
		t.Fatalf("click Create Worktree & Config: %v", err)
	}
	tt.Frame()

	if len(saved) != 1 {
		t.Fatalf("expected 1 saved request, got %d", len(saved))
	}
	got := saved[0]
	if !got.CreateWorktree || !got.InitStarter || got.RootDir != gitRepo || got.WorktreeBranch != "factory/my-app" {
		t.Fatalf("unexpected worktree RegisterRequest: %+v", got)
	}
	if filepath.Dir(got.WorktreeDir) != nonEmptyPick || !strings.HasPrefix(filepath.Base(got.WorktreeDir), "factory-my-app") {
		t.Fatalf("expected browsed non-empty parent resolved to child worktree dir, got %q", got.WorktreeDir)
	}
	assertFactoryReactiveClean(t, tt)
}
