package boards

import (
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	gotoken "go/token"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testBoardTokens(locale config.Locale) kit.Tokens {
	toks := kit.TokensFromTheme(theme.Campbell(), config.FontSpec{}, config.FontSpec{})
	toks.Locale = locale
	return toks
}

func assertBoardsReactiveClean(t *testing.T, tt *ui.Tester) {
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

func waitForBoardCond(t *testing.T, timeout time.Duration, step func(), cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if step != nil {
			step()
		}
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestClampBoardDockWidth(t *testing.T) {
	cases := []struct {
		in   float32
		want float32
	}{
		{in: 0, want: DefaultBoardDockWidthPX},
		{in: -50, want: DefaultBoardDockWidthPX},
		{in: 120, want: MinBoardDockWidthPX},
		{in: 280, want: 280},
		{in: 440, want: 440},
		{in: 680, want: 680},
		{in: 999, want: MaxBoardDockWidthPX},
	}
	for _, tc := range cases {
		if got := ClampBoardDockWidth(tc.in); got != tc.want {
			t.Errorf("ClampBoardDockWidth(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestBoardDockEmptyStateAndWarehousePickerFlow(t *testing.T) {
	toks := testBoardTokens(config.LocaleEN)
	openSig := ui.NewSignal(true)
	widthSig := ui.NewSignal(DefaultBoardDockWidthPX)
	boardsSig := ui.NewSignalFunc[[]bothome.BoardRecord](nil, nil)
	warehouseSig := ui.NewSignalFunc([]bothome.WarehouseSummary{
		{
			ID:          "live-train-monitor",
			Name:        "Live Training Monitor",
			Description: "Real-time ML training loss and ETA.",
			Tags:        []string{"live", "ml", "training"},
			Scope:       "builtin",
		},
		{
			ID:          "custom-gpu-watch",
			Name:        "Custom GPU Watch",
			Description: "VRAM and utilization monitor.",
			Tags:        []string{"gpu", "ops"},
			Scope:       "global",
		},
	}, nil)

	type openReq struct {
		id  string
		pin bool
	}
	var opened []openReq
	var deleted []string

	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(s.Fill))
			RenderBoardDock(BoardDockProps{
				Tokens:    toks,
				Open:      openSig,
				Width:     widthSig,
				Boards:    boardsSig,
				Warehouse: warehouseSig,
				OnOpenWarehouse: func(templateID string, pinDirectly bool) {
					opened = append(opened, openReq{id: templateID, pin: pinDirectly})
				},
				OnDeleteWarehouse: func(templateID string) {
					deleted = append(deleted, templateID)
					cur := warehouseSig.Peek()
					next := make([]bothome.WarehouseSummary, 0, len(cur))
					for _, item := range cur {
						if item.ID != templateID {
							next = append(next, item)
						}
					}
					warehouseSig.Set(next)
				},
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("No pinned boards") || !tt.HasText("Warehouse") {
		t.Fatalf("expected empty state and Warehouse CTA, texts=%v", tt.Texts())
	}

	if err := tt.Click("Warehouse"); err != nil {
		t.Fatalf("open Warehouse Picker: %v", err)
	}
	tt.Frame()

	if !tt.HasText("Live Training Monitor") || !tt.HasText("live-train-monitor") || !tt.HasText("Built-in") {
		t.Fatalf("expected built-in template metadata in picker, texts=%v", tt.Texts())
	}
	if !tt.HasText("Custom GPU Watch") || !tt.HasText("custom-gpu-watch") || !tt.HasText("Custom") {
		t.Fatalf("expected custom template metadata in picker, texts=%v", tt.Texts())
	}
	if _, hasDelBuiltin := tt.Find("Delete live-train-monitor"); hasDelBuiltin {
		t.Fatal("builtin template must not render a Delete button")
	}
	if _, hasDelCustom := tt.Find("Delete custom-gpu-watch"); !hasDelCustom {
		t.Fatal("custom template must render a Delete button")
	}

	if err := tt.Focus("Search templates..."); err != nil {
		t.Fatalf("focus warehouse search: %v", err)
	}
	tt.Type("ml")
	tt.Frame()
	if !tt.HasText("Live Training Monitor") || tt.HasText("Custom GPU Watch") {
		t.Fatalf("expected tag search 'ml' to filter to training template, texts=%v", tt.Texts())
	}

	if err := tt.Click("Open in Canvas"); err != nil {
		t.Fatalf("click Open in Canvas: %v", err)
	}
	tt.Frame()
	if len(opened) != 1 || opened[0].id != "live-train-monitor" || opened[0].pin {
		t.Fatalf("unexpected Open in Canvas callback: %+v", opened)
	}

	if err := tt.Click("Warehouse"); err != nil {
		t.Fatalf("reopen Warehouse Picker: %v", err)
	}
	tt.Frame()

	if err := tt.Focus("Search templates..."); err != nil {
		t.Fatalf("focus search for unmatched query: %v", err)
	}
	tt.Type("nonexistent-xyz")
	tt.Frame()
	if !tt.HasText("No matching templates") {
		t.Fatalf("expected empty filtered state, texts=%v", tt.Texts())
	}

	if err := tt.Click("Close"); err != nil {
		t.Fatalf("close Warehouse Picker: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Warehouse"); err != nil {
		t.Fatalf("reopen Warehouse Picker for delete and pin: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Delete custom-gpu-watch"); err != nil {
		t.Fatalf("delete custom template: %v", err)
	}
	tt.Frame()
	if !slices.Equal(deleted, []string{"custom-gpu-watch"}) {
		t.Fatalf("unexpected deleted list: %v", deleted)
	}
	if tt.HasText("Custom GPU Watch") {
		t.Fatalf("deleted custom template should disappear from list, texts=%v", tt.Texts())
	}

	if err := tt.Click("Pin to Board"); err != nil {
		t.Fatalf("click Pin to Board: %v", err)
	}
	tt.Frame()
	if len(opened) != 2 || opened[1].id != "live-train-monitor" || !opened[1].pin {
		t.Fatalf("unexpected Pin to Board callback: %+v", opened)
	}

	assertBoardsReactiveClean(t, tt)
}

func TestBoardDockPinnedModesPauseCollapseActionsAndResize(t *testing.T) {
	toks := testBoardTokens(config.LocaleEN)
	openSig := ui.NewSignal(true)
	widthSig := ui.NewSignal(DefaultBoardDockWidthPX)
	windowPausedSig := ui.NewSignal(false)
	policySig := ui.NewSignal(openui.LivePolicy{
		MinRefreshSeconds:   1,
		IdleSlowdownSeconds: 30,
		AutoPauseInactive:   true,
		MaxPollingQueries:   8,
	})

	trainSource := strings.Join([]string{
		`$env = "staging"`,
		`m = Query("stream.parse", {id: "train"}, {v: 0}, 1)`,
		`picker = SegmentedControl([SelectItem("staging", "Staging"), SelectItem("prod", "Prod")], $env)`,
		`act = Button("Ping Bot", Action([@ToAssistant("ping " + $env)]), "secondary")`,
		`root = Stack([Text("TrainTick:" + m.v + " Env:" + $env), picker, act])`,
	}, "\n")
	metricsSource := strings.Join([]string{
		`svc = Query("http.get_local", {id: "svc"}, {hits: 0}, 2)`,
		`root = Text("SvcHits:" + svc.hits)`,
	}, "\n")

	boardsSig := ui.NewSignalFunc([]bothome.BoardRecord{
		{
			ID:           "b-train",
			Title:        "Train Board",
			Subtitle:     "GPU run",
			OpenUISource: trainSource,
			Revision:     1,
			State:        map[string]any{"env": "staging"},
			Order:        0,
		},
		{
			ID:           "b-metrics",
			Title:        "Metrics Board",
			OpenUISource: metricsSource,
			Revision:     1,
			Order:        1,
		},
	}, nil)

	var trainCalls atomic.Int32
	var svcCalls atomic.Int32
	toolHandler := func(_ context.Context, tool string, _ map[string]any) (any, error) {
		switch tool {
		case "stream.parse":
			n := trainCalls.Add(1)
			return map[string]any{"status": "live", "updated_at": fmt.Sprintf("12:00:%02d", n), "v": n}, nil
		case "http.get_local":
			n := svcCalls.Add(1)
			return map[string]any{"status": "live", "updated_at": fmt.Sprintf("12:01:%02d", n), "hits": n * 10}, nil
		default:
			return nil, fmt.Errorf("unexpected tool %s", tool)
		}
	}

	var mu sync.Mutex
	var editedBoardID, editedField string
	var editedVal any
	var editedRev int64
	var actionBoardID, actionMsg string
	var editCanvasBoard bothome.BoardRecord
	var unpinnedID string
	var closedCount int
	var resizedWidths []float32
	type savedPayload struct {
		id, name, desc, src string
		tags                []string
	}
	var saved []savedPayload

	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(s.Fill))
			RenderBoardDock(BoardDockProps{
				Tokens:       toks,
				Open:         openSig,
				Width:        widthSig,
				Boards:       boardsSig,
				ToolHandler:  toolHandler,
				LivePolicy:   policySig,
				WindowPaused: windowPausedSig,
				OnClose: func() {
					closedCount++
					openSig.Set(false)
				},
				OnResizeEnd: func(w float32) {
					resizedWidths = append(resizedWidths, w)
				},
				OnEditInCanvas: func(board bothome.BoardRecord) {
					editCanvasBoard = board
				},
				OnUnpin: func(boardID string) {
					unpinnedID = boardID
				},
				OnBoardAction: func(board bothome.BoardRecord, ev openui.ActionEvent) {
					mu.Lock()
					actionBoardID = board.ID
					actionMsg = ev.HumanFriendlyMessage
					mu.Unlock()
				},
				OnBoardEdit: func(boardID, fieldKey string, value any, expectedRev int64) {
					mu.Lock()
					editedBoardID = boardID
					editedField = fieldKey
					editedVal = value
					editedRev = expectedRev
					mu.Unlock()
				},
				OnSaveWarehouse: func(id, name, desc string, tags []string, openuiSource string) {
					saved = append(saved, savedPayload{
						id:   id,
						name: name,
						desc: desc,
						tags: tags,
						src:  openuiSource,
					})
				},
			})
		})
	}, 1024, 760)
	defer tt.Close()

	tt.Frame()
	if !tt.HasText("Train Board") || !tt.HasText("Metrics Board") {
		t.Fatalf("expected Gallery to list both showcase cards, texts=%v", tt.Texts())
	}
	if tt.HasText("TrainTick:") || tt.HasText("SvcHits:") || tt.Timers() != 0 {
		t.Fatalf("Gallery view must not mount full OpenUI pages or start polling timers=%d, texts=%v", tt.Timers(), tt.Texts())
	}

	if err := tt.Click("Train Board"); err != nil {
		t.Fatalf("open Train Board from gallery: %v", err)
	}
	waitForBoardCond(t, 2*time.Second, tt.Frame, func() bool {
		return trainCalls.Load() >= 1 &&
			tt.HasText("TrainTick:1 Env:staging") && !tt.HasText("SvcHits:") && tt.Timers() == 1
	}, "opened Train Board detail polling")

	if err := tt.Click("Prod"); err != nil {
		t.Fatalf("click Prod segment: %v", err)
	}
	tt.Frame()
	mu.Lock()
	gotEditID, gotEditField, gotEditVal, gotEditRev := editedBoardID, editedField, editedVal, editedRev
	mu.Unlock()
	if gotEditID != "b-train" || gotEditField != "env" || gotEditVal != "prod" || gotEditRev != 1 {
		t.Fatalf("unexpected OnBoardEdit: id=%q field=%q val=%v rev=%d",
			gotEditID, gotEditField, gotEditVal, gotEditRev)
	}

	if err := tt.Click("Ping Bot"); err != nil {
		t.Fatalf("click Ping Bot action: %v", err)
	}
	tt.Frame()
	mu.Lock()
	gotActID, gotActMsg := actionBoardID, actionMsg
	mu.Unlock()
	if gotActID != "b-train" || gotActMsg != "ping prod" {
		t.Fatalf("unexpected OnBoardAction: id=%q msg=%q", gotActID, gotActMsg)
	}

	patched := slices.Clone(boardsSig.Peek())
	patched[0].Title = "Train Board v2"
	patched[0].Revision = 2
	patched[0].State = map[string]any{"env": "prod"}
	boardsSig.Set(patched)
	tt.Frame()
	if !tt.HasText("Train Board v2") || !tt.HasText("TrainTick:1 Env:prod") {
		t.Fatalf("expected revision update to preserve live query value and state, texts=%v", tt.Texts())
	}

	sourcePatched := slices.Clone(boardsSig.Peek())
	sourcePatched[0].Revision = 3
	sourcePatched[0].OpenUISource = trainSource + "\n" + `note = Text("PatchedOk")` + "\n" +
		`root = Stack([Text("TrainTick:" + m.v + " Env:" + $env), note, picker, act])`
	boardsSig.Set(sourcePatched)
	tt.Frame()
	if !tt.HasText("PatchedOk") || !tt.HasText("TrainTick:1 Env:prod") {
		t.Fatalf("expected source patch to preserve live runtime query buffer and state, texts=%v", tt.Texts())
	}

	reordered := slices.Clone(boardsSig.Peek())
	reordered[0], reordered[1] = reordered[1], reordered[0]
	boardsSig.Set(reordered)
	tt.Frame()
	if !tt.HasText("PatchedOk") || !tt.HasText("TrainTick:1 Env:prod") || tt.Timers() != 1 {
		t.Fatalf("expected board reorder to preserve detail runtime and timers=%d, texts=%v", tt.Timers(), tt.Texts())
	}
	restored := slices.Clone(boardsSig.Peek())
	restored[0], restored[1] = restored[1], restored[0]
	boardsSig.Set(restored)
	tt.Frame()

	if err := tt.Click("Back to gallery"); err != nil {
		t.Fatalf("click Back to gallery: %v", err)
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	tt.Frame()
	if tt.HasText("TrainTick:1 Env:prod") || !tt.HasText("Train Board v2") || !tt.HasText("Metrics Board") {
		t.Fatalf("returning to gallery should hide detail body and show showcase cards, texts=%v", tt.Texts())
	}
	if tt.Timers() != 0 {
		next, ok := tt.NextTimer()
		t.Fatalf("expected 0 active timers in gallery, got %d (next=%v ok=%v)", tt.Timers(), next, ok)
	}
	trainBeforeGallery := trainCalls.Load()
	tt.Advance(6 * time.Second)
	tt.Frame()
	if trainCalls.Load() != trainBeforeGallery {
		t.Fatalf("board must not poll while in gallery: before=%d after=%d", trainBeforeGallery, trainCalls.Load())
	}

	if err := tt.Click("Metrics Board"); err != nil {
		t.Fatalf("open Metrics Board from gallery: %v", err)
	}
	waitForBoardCond(t, 2*time.Second, tt.Frame, func() bool {
		return svcCalls.Load() >= 1 && tt.HasText("SvcHits:10") && !tt.HasText("PatchedOk") && tt.Timers() == 1
	}, "opened Metrics Board detail active")
	trainWhileOtherOpen := trainCalls.Load()
	tt.Advance(4 * time.Second)
	tt.Frame()
	if trainCalls.Load() != trainWhileOtherOpen {
		t.Fatalf("non-active Train Board must not poll: before=%d after=%d", trainWhileOtherOpen, trainCalls.Load())
	}

	windowPausedSig.Set(true)
	tt.Frame()
	if tt.Timers() != 0 {
		t.Fatalf("expected 0 timers when WindowPaused=true, got %d", tt.Timers())
	}
	svcWhileWinPaused := svcCalls.Load()
	tt.Advance(6 * time.Second)
	tt.Frame()
	if svcCalls.Load() != svcWhileWinPaused {
		t.Fatalf("expected 0 polls when WindowPaused=true, before=%d after=%d", svcWhileWinPaused, svcCalls.Load())
	}
	windowPausedSig.Set(false)
	waitForBoardCond(t, 2*time.Second, tt.Frame, func() bool {
		return svcCalls.Load() > svcWhileWinPaused && tt.Timers() == 1
	}, "resume after WindowPaused=false")

	if err := tt.Click("Edit in Canvas"); err != nil {
		t.Fatalf("click Edit in Canvas: %v", err)
	}
	tt.Frame()
	if editCanvasBoard.ID != "b-metrics" {
		t.Fatalf("expected Edit in Canvas for b-metrics, got %+v", editCanvasBoard)
	}

	if err := tt.Click("Save to Warehouse"); err != nil {
		t.Fatalf("click Save to Warehouse: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Save to Warehouse") {
		t.Fatalf("expected Save to Warehouse modal open, texts=%v", tt.Texts())
	}
	if err := tt.Focus("Warehouse template ID"); err != nil {
		t.Fatalf("focus Template ID input: %v", err)
	}
	tt.Type("svc-monitor-v1")
	if err := tt.Focus("Warehouse template description"); err != nil {
		t.Fatalf("focus Description input: %v", err)
	}
	tt.Type("Live loopback service metrics")
	if err := tt.Focus("Warehouse template tags"); err != nil {
		t.Fatalf("focus Tags input: %v", err)
	}
	tt.Type("live, metrics, live")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("submit Save to Warehouse: %v", err)
	}
	tt.Frame()
	if len(saved) != 1 ||
		saved[0].id != "svc-monitor-v1" ||
		saved[0].name != "Metrics Board" ||
		saved[0].desc != "Live loopback service metrics" ||
		!slices.Equal(saved[0].tags, []string{"live", "metrics"}) ||
		saved[0].src != metricsSource {
		t.Fatalf("unexpected Save to Warehouse payload: %+v", saved)
	}

	if err := tt.Click("Unpin"); err != nil {
		t.Fatalf("click Unpin: %v", err)
	}
	tt.Frame()
	if unpinnedID != "b-metrics" {
		t.Fatalf("expected Unpin for b-metrics, got %q", unpinnedID)
	}

	handleRect, ok := tt.Find("Resize board dock")
	if !ok {
		t.Fatal("Resize board dock divider not found")
	}
	startPt := handleRect.Center()
	tt.Drag(startPt, ui.Point{X: startPt.X - 60, Y: startPt.Y})
	tt.Frame()
	if got := widthSig.Peek(); got != DefaultBoardDockWidthPX+60 {
		t.Fatalf("drag width = %v, want %v", got, DefaultBoardDockWidthPX+60)
	}
	if len(resizedWidths) == 0 || resizedWidths[len(resizedWidths)-1] != DefaultBoardDockWidthPX+60 {
		t.Fatalf("OnResizeEnd emissions = %v, want last %v", resizedWidths, DefaultBoardDockWidthPX+60)
	}

	if err := tt.Click("Close"); err != nil {
		t.Fatalf("click Close dock button: %v", err)
	}
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	if closedCount != 1 || openSig.Peek() || tt.Timers() != 0 {
		next, ok := tt.NextTimer()
		t.Fatalf("expected closed dock with 0 timers: closed=%d open=%v timers=%d next=%v(%v)",
			closedCount, openSig.Peek(), tt.Timers(), next, ok)
	}
	trainWhileClosed := trainCalls.Load()
	svcWhileClosed := svcCalls.Load()
	tt.Advance(6 * time.Second)
	tt.Frame()
	if trainCalls.Load() != trainWhileClosed || svcCalls.Load() != svcWhileClosed || tt.Timers() != 0 {
		t.Fatalf("expected 0 polls and 0 timers while dock closed: train=%d/%d svc=%d/%d timers=%d",
			trainWhileClosed, trainCalls.Load(), svcWhileClosed, svcCalls.Load(), tt.Timers())
	}

	assertBoardsReactiveClean(t, tt)
}

func TestSaveWarehouseDialogRequiresName(t *testing.T) {
	toks := testBoardTokens(config.LocaleEN)
	openSig := ui.NewSignal(true)
	submitted := false

	tt := ui.NewTester(func() {
		RenderSaveWarehouseDialog(SaveWarehouseProps{
			Tokens:       toks,
			Open:         openSig,
			OpenUISource: `root = Text("ok")`,
			OnSubmit: func(_, _, _ string, _ []string, _ string) {
				submitted = true
			},
		})
	}, 720, 560)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save with empty name: %v", err)
	}
	tt.Frame()
	if submitted || !openSig.Peek() || !tt.HasText("This field is required") {
		t.Fatalf("expected validation error on empty name, submitted=%v open=%v texts=%v",
			submitted, openSig.Peek(), tt.Texts())
	}

	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	tt.Frame()
	if openSig.Peek() {
		t.Fatal("expected Cancel to close SaveWarehouseDialog")
	}

	assertBoardsReactiveClean(t, tt)
}

func TestBoardsNoHardcodedColorsASTAndZhLocaleNoJiqiren(t *testing.T) {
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
		var codeLines []string
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			codeLines = append(codeLines, line)
		}
		codeOnly := strings.Join(codeLines, "\n")
		for _, forbidden := range []string{"webview", "WebView", "wails", "s.RGB(", "s.RGBA(", ".Hex(", "theme.RGBA{"} {
			if strings.Contains(codeOnly, forbidden) {
				t.Errorf("%s contains forbidden token %q", name, forbidden)
			}
		}
		f, err := parser.ParseFile(fset, name, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(strings.ToLower(path), "webview") ||
				strings.Contains(path, "os/exec") ||
				strings.Contains(path, "net/http") {
				t.Errorf("%s imports forbidden package %q", name, path)
			}
		}
	}

	zhToks := testBoardTokens(config.LocaleZhCN)
	openSig := ui.NewSignal(true)
	boardsSig := ui.NewSignalFunc[[]bothome.BoardRecord](nil, nil)
	warehouseSig := ui.NewSignalFunc([]bothome.WarehouseSummary{
		{
			ID:          "live-train-monitor",
			Name:        "训练监控",
			Description: "实时查看训练曲线与日志。",
			Tags:        []string{"live"},
			Scope:       "builtin",
		},
	}, nil)

	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(s.Fill))
			RenderBoardDock(BoardDockProps{
				Tokens:    zhToks,
				Open:      openSig,
				Boards:    boardsSig,
				Warehouse: warehouseSig,
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("展板") || !tt.HasText("暂无固定展板") || !tt.HasText("模板仓库") {
		t.Fatalf("expected zh-CN board dock empty state, texts=%v", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "机器人") {
			t.Fatalf("zh-CN board dock must never contain 机器人, got %q", txt)
		}
	}

	if err := tt.Click("模板仓库"); err != nil {
		t.Fatalf("open zh-CN Warehouse Picker: %v", err)
	}
	tt.Frame()
	if !tt.HasText("打开到画布") || !tt.HasText("固定到展板") || !tt.HasText("内置") {
		t.Fatalf("expected zh-CN warehouse picker labels, texts=%v", tt.Texts())
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "机器人") {
			t.Fatalf("zh-CN warehouse picker must never contain 机器人, got %q", txt)
		}
	}

	assertBoardsReactiveClean(t, tt)
}

func TestBoardFeedStatusAndVisibilityLease(t *testing.T) {
	openSig := ui.NewSignal(true)
	boardsSig := ui.NewSignalFunc([]bothome.BoardRecord{
		{
			ID:           "board-feed-1",
			Title:        "Live Feed Card",
			OpenUISource: `root = Text("ok")`,
			Revision:     1,
			Feeds: []bothome.FeedSpec{
				{ID: "b:board-feed-1:mon", Slug: "mon", Mode: "rpc", Command: []string{"python3", "m.py"}},
			},
		},
	}, nil)
	feedStatesSig := ui.NewSignalFunc(map[string]string{
		"b:board-feed-1:mon": "running",
	}, nil)

	var visEvents []bool
	var toggleEvents []bool
	tt := ui.NewTester(func() {
		toks := testBoardTokens(config.LocaleZhCN)
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			RenderBoardDock(BoardDockProps{
				Tokens:     toks,
				Open:       openSig,
				Boards:     boardsSig,
				FeedStates: feedStatesSig,
				OnBoardVisibleChange: func(_ bothome.BoardRecord, visible bool) {
					visEvents = append(visEvents, visible)
				},
				OnFeedToggle: func(_ bothome.BoardRecord, start bool) {
					toggleEvents = append(toggleEvents, start)
				},
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if len(visEvents) != 0 {
		t.Fatalf("expected Gallery view not to acquire feed leases initially, got %v", visEvents)
	}
	if !tt.HasText("运行中") {
		t.Fatalf("expected running feed pill on gallery card in zh-CN, texts=%v", tt.Texts())
	}
	if err := tt.Click("Live Feed Card"); err != nil {
		t.Fatalf("open Live Feed Card from gallery: %v", err)
	}
	tt.Frame()
	if !slices.Equal(visEvents, []bool{true}) {
		t.Fatalf("expected opening detail view to acquire feed lease [true], got %v", visEvents)
	}
	if err := tt.Click("停止数据源"); err != nil {
		t.Fatalf("click stop feed button in detail toolbar: %v", err)
	}
	tt.Frame()
	if len(toggleEvents) != 1 || toggleEvents[0] != false {
		t.Fatalf("toggleEvents = %v, want [false]", toggleEvents)
	}

	if err := tt.Click("返回展板"); err != nil {
		t.Fatalf("click back to gallery in zh-CN: %v", err)
	}
	tt.Frame()
	if !slices.Equal(visEvents, []bool{true, false}) {
		t.Fatalf("expected returning to gallery to release lease [true false], got %v", visEvents)
	}
	if err := tt.Click("Live Feed Card"); err != nil {
		t.Fatalf("reopen Live Feed Card: %v", err)
	}
	tt.Frame()
	if !slices.Equal(visEvents, []bool{true, false, true}) {
		t.Fatalf("expected reopening card to acquire lease [true false true], got %v", visEvents)
	}

	openSig.Set(false)
	tt.Frame()
	if !slices.Equal(visEvents, []bool{true, false, true, false}) {
		t.Fatalf("expected visibility [true false true false] when dock closed, got %v", visEvents)
	}
	openSig.Set(true)
	tt.Frame()
	if !slices.Equal(visEvents, []bool{true, false, true, false, true}) {
		t.Fatalf("expected visibility [true false true false true] when dock reopened, got %v", visEvents)
	}
	assertBoardsReactiveClean(t, tt)
}

func TestDockStateHoistedSnapshotAndLeaseReacquire(t *testing.T) {
	toks := testBoardTokens(config.LocaleEN)
	openSig := ui.NewSignal(true)
	boardsSig := ui.NewSignalFunc([]bothome.BoardRecord{
		{
			ID:           "b-live",
			Title:        "Live Board",
			Revision:     1,
			OpenUISource: `$filter = "all"` + "\n" + `root = Stack([TextContent($filter)])`,
			Feeds:        []bothome.FeedSpec{{ID: "feed-1"}},
		},
		{
			ID:           "b-other",
			Title:        "Other Board",
			Revision:     1,
			OpenUISource: `$filter = "none"` + "\n" + `root = Stack([TextContent($filter)])`,
			Feeds:        []bothome.FeedSpec{{ID: "feed-2"}},
		},
	}, nil)

	var acquired []string
	ds1 := NewDockState()
	tt1 := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			RenderBoardDock(BoardDockProps{
				Tokens: toks,
				State:  ds1,
				Open:   openSig,
				Boards: boardsSig,
				OnBoardVisibleChange: func(board bothome.BoardRecord, visible bool) {
					if visible {
						acquired = append(acquired, board.ID)
					}
				},
			})
		})
	}, 960, 720)
	defer tt1.Close()
	tt1.Frame()

	acquired = nil
	ds1.ReacquireVisibleFeedLeases()
	if len(acquired) != 0 {
		t.Fatalf("Gallery mode should not reacquire leases, got %v", acquired)
	}

	ds1.OpenBoard("b-live")
	tt1.Frame()
	if entry := ds1.runtimes["b-live"]; entry == nil || entry.rt == nil {
		t.Fatal("expected hoisted runtime for b-live")
	} else {
		entry.rt.SetState("$filter", "errors-only")
	}

	acquired = nil
	ds1.ReacquireVisibleFeedLeases()
	if !slices.Equal(acquired, []string{"b-live"}) {
		t.Fatalf("ReacquireVisibleFeedLeases = %v, want [b-live]", acquired)
	}

	openSig.Set(false)
	acquired = nil
	ds1.ReacquireVisibleFeedLeases()
	if len(acquired) != 0 {
		t.Fatalf("closed dock should not reacquire leases, got %v", acquired)
	}
	openSig.Set(true)

	snap := ds1.ExportSnapshot()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal DockSnapshot: %v", err)
	}
	var decoded DockSnapshot
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal DockSnapshot: %v", err)
	}

	ds2 := NewDockState()
	ds2.ImportSnapshot(decoded)

	tt2 := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			RenderBoardDock(BoardDockProps{
				Tokens: toks,
				State:  ds2,
				Open:   openSig,
				Boards: boardsSig,
			})
		})
	}, 960, 720)
	defer tt2.Close()
	tt2.Frame()

	if ds2.viewMode.Peek() != boardViewDetail || ds2.activeBoardID.Peek() != "b-live" {
		t.Fatalf("restored dock view state = (%q, %q), want (detail, b-live)", ds2.viewMode.Peek(), ds2.activeBoardID.Peek())
	}
	if !tt2.HasText("errors-only") {
		t.Fatalf("restored board runtime $filter not rendered, texts=%v", tt2.Texts())
	}
	assertBoardsReactiveClean(t, tt1)
	assertBoardsReactiveClean(t, tt2)
}

func TestBoardCardRemountMountBeforeCleanupPreservesFeedLease(t *testing.T) {
	openSig := ui.NewSignal(true)
	remountSig := ui.NewSignal(0)
	boardsSig := ui.NewSignalFunc([]bothome.BoardRecord{
		{
			ID:           "board-remount-1",
			Title:        "Remount Monitor",
			OpenUISource: `root = Text("live")`,
			Revision:     1,
			Feeds: []bothome.FeedSpec{
				{ID: "b:board-remount-1:mon", Slug: "mon", Mode: "rpc", Command: []string{"python3", "m.py"}},
			},
		},
	}, nil)
	ds := NewDockState()
	ds.OpenBoard("board-remount-1")
	var visEvents []bool

	tt := ui.NewTester(func() {
		toks := testBoardTokens(config.LocaleZhCN)
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = remountSig.Get()
				ui.Untrack(func() struct{} {
					RenderBoardPanel(BoardDockProps{
						Tokens: toks,
						State:  ds,
						Open:   openSig,
						Boards: boardsSig,
						OnBoardVisibleChange: func(_ bothome.BoardRecord, visible bool) {
							visEvents = append(visEvents, visible)
						},
					})
					return struct{}{}
				})
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if !slices.Equal(visEvents, []bool{true}) {
		t.Fatalf("initial visEvents = %v, want [true]", visEvents)
	}

	remountSig.Set(1)
	tt.Frame()
	remountSig.Set(2)
	tt.Frame()
	if !slices.Equal(visEvents, []bool{true}) {
		t.Fatalf("remount emitted spurious lease visibility transitions: %v, want [true]", visEvents)
	}

	openSig.Set(false)
	tt.Frame()
	if !slices.Equal(visEvents, []bool{true, false}) {
		t.Fatalf("closing dock visEvents = %v, want [true false]", visEvents)
	}
	assertBoardsReactiveClean(t, tt)
}

func TestBoardRemoteStateEditInvalidatesDerivedAndTriggersQueries(t *testing.T) {
	toks := testBoardTokens(config.LocaleEN)
	openSig := ui.NewSignal(true)
	src := strings.Join([]string{
		`$status = "running"`,
		`$filter = "all"`,
		`$live = false`,
		`lbl = "Status: " + $status`,
		`q = Query("feed.read", {filter: $filter}, {status: "live", v: 0}, $live ? 2 : 0)`,
		`root = Stack([Text(lbl), Text("Filter:" + $filter + " V:" + q.v)])`,
	}, "\n")
	boardsSig := ui.NewSignalFunc([]bothome.BoardRecord{
		{
			ID:           "b-remote",
			Title:        "Remote State Board",
			OpenUISource: src,
			Revision:     1,
			State:        map[string]any{"status": "running", "filter": "all", "live": false},
		},
	}, nil)

	var mu sync.Mutex
	var filters []string
	var editEchoes int
	toolHandler := func(_ context.Context, _ string, args map[string]any) (any, error) {
		mu.Lock()
		f, _ := args["filter"].(string)
		filters = append(filters, f)
		n := len(filters)
		mu.Unlock()
		return map[string]any{"status": "live", "v": n}, nil
	}

	ds := NewDockState()
	ds.OpenBoard("b-remote")
	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			RenderBoardDock(BoardDockProps{
				Tokens:      toks,
				State:       ds,
				Open:        openSig,
				Boards:      boardsSig,
				ToolHandler: toolHandler,
				OnBoardEdit: func(_, _ string, _ any, _ int64) {
					mu.Lock()
					editEchoes++
					mu.Unlock()
				},
			})
		})
	}, 960, 720)
	defer tt.Close()

	waitForBoardCond(t, 2*time.Second, tt.Frame, func() bool {
		return tt.HasText("Status: running") && tt.HasText("Filter:all V:1")
	}, "initial board detail render")
	if tt.Timers() != 0 {
		t.Fatalf("expected 0 timers before remote live toggle, got %d", tt.Timers())
	}

	sameState := slices.Clone(boardsSig.Peek())
	sameState[0].Title = "Remote State Board v2"
	sameState[0].Revision = 2
	boardsSig.Set(sameState)
	tt.Frame()
	mu.Lock()
	sameCount := len(filters)
	sameEchoes := editEchoes
	mu.Unlock()
	if sameCount != 1 || sameEchoes != 0 || tt.Timers() != 0 {
		t.Fatalf("unchanged remote state must not rerun queries/echo/timers: calls=%d echoes=%d timers=%d",
			sameCount, sameEchoes, tt.Timers())
	}

	remoteEdit := slices.Clone(boardsSig.Peek())
	remoteEdit[0].Revision = 3
	remoteEdit[0].State = map[string]any{"status": "done", "filter": "errors", "live": true}
	boardsSig.Set(remoteEdit)

	waitForBoardCond(t, 2*time.Second, tt.Frame, func() bool {
		return tt.HasText("Status: done") && tt.HasText("Filter:errors V:2") &&
			tt.Timers() == 1 && tt.HasText("Pause")
	}, "remote board.edit derived text, dependent query, and dynamic timer")

	mu.Lock()
	gotFilters := slices.Clone(filters)
	gotEchoes := editEchoes
	mu.Unlock()
	if !slices.Equal(gotFilters, []string{"all", "errors"}) {
		t.Fatalf("query filters after remote edit = %v, want [all errors]", gotFilters)
	}
	if gotEchoes != 0 {
		t.Fatalf("remote board.edit must not echo OnBoardEdit, got %d echoes", gotEchoes)
	}
	assertBoardsReactiveClean(t, tt)
}

func TestBoardDockReleasesIdleRuntimesOnCloseAndRebuildsWithState(t *testing.T) {
	toks := testBoardTokens(config.LocaleEN)
	openSig := ui.NewSignal(true)
	boardsSig := ui.NewSignalFunc([]bothome.BoardRecord{
		{
			ID:           "b-reclaim",
			Title:        "Reclaim Board",
			Revision:     1,
			OpenUISource: `$filter = "all"` + "\n" + `root = Stack([Text("Mode:" + $filter)])`,
		},
	}, nil)

	ds := NewDockState()
	ds.OpenBoard("b-reclaim")
	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			RenderBoardDock(BoardDockProps{
				Tokens: toks,
				State:  ds,
				Open:   openSig,
				Boards: boardsSig,
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	ds.mu.Lock()
	entry := ds.runtimes["b-reclaim"]
	ds.mu.Unlock()
	if entry == nil || entry.rt == nil || entry.doc == nil {
		t.Fatal("expected parsed OpenUI doc and runtime while board detail is open")
	}
	entry.rt.SetState("$filter", "errors")
	tt.Frame()
	if !tt.HasText("Mode:errors") {
		t.Fatalf("expected updated board state rendered, texts=%v", tt.Texts())
	}

	openSig.Set(false)
	tt.Frame()
	ds.mu.Lock()
	remaining := len(ds.runtimes)
	ds.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("closing board dock left %d idle runtimes in memory, want 0", remaining)
	}
	snap := ds.ExportSnapshot()
	if snap.BoardStates["b-reclaim"].State["$filter"] != "errors" {
		t.Fatalf("ExportSnapshot lost lightweight board state after release: %+v", snap.BoardStates)
	}

	openSig.Set(true)
	tt.Frame()
	if !tt.HasText("Mode:errors") {
		t.Fatalf("reopening board dock did not rebuild runtime with preserved state, texts=%v", tt.Texts())
	}
	assertBoardsReactiveClean(t, tt)
}

func TestBoardRemoteSyncControlsAndPicker(t *testing.T) {
	toks := testBoardTokens(config.LocaleEN)
	openSig := ui.NewSignal(true)
	boardsSig := ui.NewSignalFunc([]bothome.BoardRecord{
		{
			ID:           "b-sync",
			Title:        "Training Run",
			Revision:     1,
			OpenUISource: `root = Stack([Text("Loss 0.12")])`,
		},
	}, nil)
	channelsSig := ui.NewSignalFunc[[]RemoteChannelOption](nil, nil)
	watchesSig := ui.NewSignalFunc[[]RemoteWatchInfo](nil, nil)

	var started []struct{ boardID, channelID, threadID string }
	var stopped []struct{ boardID, watchID, channelID string }

	ds := NewDockState()
	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			RenderBoardDock(BoardDockProps{
				Tokens:         toks,
				State:          ds,
				Open:           openSig,
				Boards:         boardsSig,
				RemoteChannels: channelsSig,
				RemoteWatches:  watchesSig,
				OnRemoteSyncStart: func(board bothome.BoardRecord, channelID, threadID string) {
					started = append(started, struct{ boardID, channelID, threadID string }{board.ID, channelID, threadID})
				},
				OnRemoteSyncStop: func(board bothome.BoardRecord, watchID, channelID string) {
					stopped = append(stopped, struct{ boardID, watchID, channelID string }{board.ID, watchID, channelID})
				},
			})
		})
	}, 960, 720)
	defer tt.Close()
	tt.Frame()

	if _, ok := tt.Find(toks.T(i18n.KeyBoardRemoteSync)); ok {
		t.Fatal("remote sync button must be hidden when no channel plugins are enabled")
	}

	channelsSig.Set([]RemoteChannelOption{
		{ID: "relay-a", DisplayName: "Relay A", State: "connected", HasBoundThread: true},
	})
	tt.Frame()
	if err := tt.Click(toks.T(i18n.KeyBoardRemoteSync)); err != nil {
		t.Fatalf("click quick remote sync start: %v", err)
	}
	tt.Frame()
	if len(started) != 1 || started[0].boardID != "b-sync" || started[0].channelID != "relay-a" {
		t.Fatalf("started = %+v, want quick start for b-sync/relay-a", started)
	}

	watchesSig.Set([]RemoteWatchInfo{
		{WatchID: "w-1", ChannelID: "relay-a", SourceID: "b-sync", ExternalThreadID: "th-1"},
	})
	tt.Frame()
	if !tt.HasText(toks.T(i18n.KeyBoardRemoteSynced)) {
		t.Fatal("expected Synced badge when board has active remote watch")
	}
	if err := tt.Click(toks.T(i18n.KeyBoardRemoteSyncStop)); err != nil {
		t.Fatalf("click quick remote sync stop: %v", err)
	}
	tt.Frame()
	if len(stopped) != 1 || stopped[0].watchID != "w-1" || stopped[0].channelID != "relay-a" {
		t.Fatalf("stopped = %+v, want quick stop for w-1/relay-a", stopped)
	}

	watchesSig.Set(nil)
	channelsSig.Set([]RemoteChannelOption{
		{ID: "relay-a", DisplayName: "Relay A", State: "connected", HasBoundThread: true},
		{ID: "relay-b", DisplayName: "Relay B", State: "connected", HasBoundThread: true},
	})
	tt.Frame()
	if err := tt.Click(toks.T(i18n.KeyBoardRemoteSync)); err != nil {
		t.Fatalf("open remote sync picker: %v", err)
	}
	tt.Frame()
	if !tt.HasText(toks.T(i18n.KeyBoardRemoteSyncDialogTitle)) {
		t.Fatal("expected remote sync picker dialog when multiple channels are enabled")
	}
	if err := tt.Click("Select remote channel relay-b"); err != nil {
		t.Fatalf("select relay-b in picker: %v", err)
	}
	tt.Frame()
	if err := tt.Click(toks.T(i18n.KeyBoardRemoteSyncStart)); err != nil {
		t.Fatalf("submit remote sync picker: %v", err)
	}
	tt.Frame()
	if len(started) != 2 || started[1].channelID != "relay-b" {
		t.Fatalf("started = %+v, want relay-b from picker", started)
	}
	assertBoardsReactiveClean(t, tt)
}

func TestDockStatePruneRuntimesDropsOrphanedPendingSnapshots(t *testing.T) {
	dock := NewDockState()
	dock.mu.Lock()
	dock.pendingSnaps = map[string]openui.RuntimeSnapshot{
		"board-keep": {State: map[string]any{"k": 1}},
		"board-drop": {State: map[string]any{"k": 2}},
	}
	dock.mu.Unlock()

	dock.pruneRuntimes([]bothome.BoardRecord{{ID: "board-keep"}})

	dock.mu.Lock()
	_, hasKeep := dock.pendingSnaps["board-keep"]
	_, hasDrop := dock.pendingSnaps["board-drop"]
	dock.mu.Unlock()
	if !hasKeep {
		t.Fatal("expected active board pending snapshot to remain")
	}
	if hasDrop {
		t.Fatal("expected unpinned board pending snapshot to be pruned")
	}
}
