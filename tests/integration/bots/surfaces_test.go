package bots_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/openuilang"
)

func TestWarehouseBuiltinsMergeFilterAndCRUD(t *testing.T) {
	builtins := home.BuiltinWarehouseTemplates()
	wantIDs := []string{
		"live-train-monitor",
		"live-log-watch",
		"service-metrics",
		"architecture-explorer",
		"release-gate",
	}
	if len(builtins) != len(wantIDs) {
		t.Fatalf("BuiltinWarehouseTemplates() count = %d, want %d", len(builtins), len(wantIDs))
	}
	seenIDs := make(map[string]bool, len(builtins))
	for _, tpl := range builtins {
		seenIDs[tpl.ID] = true
		if tpl.Scope != "builtin" {
			t.Fatalf("builtin %q scope = %q, want builtin", tpl.ID, tpl.Scope)
		}
		if !openuilang.HasRoot(tpl.OpenUISource) {
			t.Fatalf("builtin %q lacks valid root statement", tpl.ID)
		}
		chunks, _ := openuilang.SplitStatements(openuilang.PrepareSource(tpl.OpenUISource), true)
		if len(chunks) == 0 {
			t.Fatalf("builtin %q split into 0 statements", tpl.ID)
		}
		for i, ch := range chunks {
			if _, ok := openuilang.ParseStatement(ch); !ok {
				t.Fatalf("builtin %q chunk %d failed ParseStatement: %q", tpl.ID, i, ch)
			}
		}
		names := openuilang.StatementNames(tpl.OpenUISource)
		if !slices.Contains(names, "root") {
			t.Fatalf("builtin %q statement names missing root: %v", tpl.ID, names)
		}
	}
	for _, id := range wantIDs {
		if !seenIDs[id] {
			t.Fatalf("missing required builtin template %q", id)
		}
	}

	dataDir := t.TempDir()
	botHome := t.TempDir()

	summaries, err := home.ListWarehouse(dataDir, botHome, "", "")
	if err != nil || len(summaries) != 5 {
		t.Fatalf("ListWarehouse(initial) = (%d, %v), want 5", len(summaries), err)
	}
	rawJSON, err := json.Marshal(summaries)
	if err != nil {
		t.Fatalf("marshal WarehouseSummary: %v", err)
	}
	if strings.Contains(string(rawJSON), "openui_source") {
		t.Fatalf("WarehouseSummary must never include openui_source: %s", string(rawJSON))
	}

	liveOnly, err := home.ListWarehouse(dataDir, botHome, "", "live")
	if err != nil || len(liveOnly) != 3 {
		t.Fatalf("ListWarehouse(tag=live) = (%+v, %v), want 3", liveOnly, err)
	}
	archQuery, err := home.ListWarehouse(dataDir, botHome, "DIAGRAM", "")
	if err != nil || len(archQuery) != 1 || archQuery[0].ID != "architecture-explorer" {
		t.Fatalf("ListWarehouse(query=DIAGRAM) = (%+v, %v)", archQuery, err)
	}

	if _, err := home.SaveWarehouseTemplate(dataDir, home.WarehouseTemplate{
		Name:         "No Root",
		OpenUISource: `card = Text("missing root")`,
	}); !errors.Is(err, home.ErrInvalidWarehouseTemplate) {
		t.Fatalf("SaveWarehouseTemplate(no root) err = %v, want ErrInvalidWarehouseTemplate", err)
	}
	if _, err := home.SaveWarehouseTemplate(dataDir, home.WarehouseTemplate{
		Name:         "",
		OpenUISource: `root = Text("hi")`,
	}); !errors.Is(err, home.ErrInvalidWarehouseTemplate) {
		t.Fatalf("SaveWarehouseTemplate(empty name) err = %v, want ErrInvalidWarehouseTemplate", err)
	}
	if _, err := home.SaveWarehouseTemplate(dataDir, home.WarehouseTemplate{
		ID:           "Bad_Slug!",
		Name:         "Bad Slug",
		OpenUISource: `root = Text("hi")`,
	}); !errors.Is(err, home.ErrInvalidWarehouseTemplate) {
		t.Fatalf("SaveWarehouseTemplate(bad slug) err = %v, want ErrInvalidWarehouseTemplate", err)
	}

	derived, err := home.SaveWarehouseTemplate(dataDir, home.WarehouseTemplate{
		Name:         "Custom Bench Monitor",
		Description:  "Benchmark dashboard",
		Tags:         []string{"bench", "live", "bench"},
		OpenUISource: `root = Card("Bench", [Text("ok")])`,
		UpdatedAt:    "2026-12-22T02:00:00Z",
	})
	if err != nil || derived.ID != "custom-bench-monitor" || derived.Scope != "global" || len(derived.Tags) != 2 {
		t.Fatalf("SaveWarehouseTemplate(derived) = (%+v, %v)", derived, err)
	}

	if _, err := home.SaveWarehouseTemplate(dataDir, home.WarehouseTemplate{
		ID:           "live-train-monitor",
		Name:         "Global Train Override",
		Description:  "Global override",
		Tags:         []string{"live"},
		OpenUISource: `root = Card("Global Train", [Text("v2")])`,
		UpdatedAt:    "2026-12-22T03:00:00Z",
	}); err != nil {
		t.Fatalf("SaveWarehouseTemplate(override builtin): %v", err)
	}
	gotGlobal, namesGlobal, err := home.GetWarehouseTemplate(dataDir, botHome, "live-train-monitor")
	if err != nil || gotGlobal.Scope != "global" || gotGlobal.Name != "Global Train Override" || len(namesGlobal) != 1 {
		t.Fatalf("GetWarehouseTemplate(global override) = (%+v, %v, %v)", gotGlobal, namesGlobal, err)
	}

	if _, err := home.SaveTemplate(botHome, home.SavedTemplate{
		ID:           "live-train-monitor",
		Name:         "Bot Train Override",
		Description:  "Bot local override",
		OpenUISource: "title = Text(\"bot\")\nroot = Card(\"Bot Train\", [title])",
		UpdatedAt:    "2026-12-22T04:00:00Z",
	}); err != nil {
		t.Fatalf("SaveTemplate(bot override): %v", err)
	}
	gotBot, namesBot, err := home.GetWarehouseTemplate(dataDir, botHome, "live-train-monitor")
	if err != nil || gotBot.Scope != "bot" || gotBot.Name != "Bot Train Override" ||
		!slices.Equal(namesBot, []string{"title", "root"}) {
		t.Fatalf("GetWarehouseTemplate(bot override) = (%+v, %v, %v)", gotBot, namesBot, err)
	}

	mergedList, err := home.ListWarehouse(dataDir, botHome, "", "")
	if err != nil || len(mergedList) != 6 {
		t.Fatalf("ListWarehouse(merged) count = %d, err = %v", len(mergedList), err)
	}
	var trainSummary home.WarehouseSummary
	for _, item := range mergedList {
		if item.ID == "live-train-monitor" {
			trainSummary = item
		}
	}
	if trainSummary.Scope != "bot" || trainSummary.Name != "Bot Train Override" {
		t.Fatalf("ListWarehouse precedence mismatch: %+v", trainSummary)
	}

	deleted, err := home.DeleteWarehouseTemplate(dataDir, "live-train-monitor")
	if err != nil || !deleted {
		t.Fatalf("DeleteWarehouseTemplate(global) = (%v, %v)", deleted, err)
	}
	gotFallback, _, err := home.GetWarehouseTemplate(dataDir, "", "live-train-monitor")
	if err != nil || gotFallback.Scope != "builtin" {
		t.Fatalf("GetWarehouseTemplate after global delete = (%+v, %v), want builtin", gotFallback, err)
	}
	if _, _, err := home.GetWarehouseTemplate(dataDir, botHome, "nonexistent"); !errors.Is(err, home.ErrWarehouseTemplateNotFound) {
		t.Fatalf("GetWarehouseTemplate(missing) err = %v, want ErrWarehouseTemplateNotFound", err)
	}
}

func TestCanvasesCreatePatchFailClosedHistoryAndUndo(t *testing.T) {
	homeDir := t.TempDir()

	base := "header = Text(\"v1\")\nbody = Text(\"initial\")\nroot = Card(\"Monitor\", [header, body])"
	created, err := home.CreateCanvas(homeDir, home.CanvasRecord{
		BotID:        "bot-1",
		SessionID:    "sess-1",
		Title:        "Live Run",
		TemplateID:   "live-train-monitor",
		OpenUISource: base,
		State:        map[string]any{"tab": "loss"},
	}, `body = Text("patched-on-create")`)
	if err != nil {
		t.Fatalf("CreateCanvas: %v", err)
	}
	if created.ID == "" || !strings.HasPrefix(created.ID, "canvas-") || created.Revision != 1 {
		t.Fatalf("unexpected created canvas: %+v", created)
	}
	if !strings.Contains(created.OpenUISource, "patched-on-create") {
		t.Fatalf("CreateCanvas patch not applied: %s", created.OpenUISource)
	}

	if _, err := home.CreateCanvas(homeDir, home.CanvasRecord{
		Title:        "Broken",
		OpenUISource: `body = Text("no root")`,
	}, ""); !errors.Is(err, home.ErrInvalidCanvasPatch) {
		t.Fatalf("CreateCanvas(no root) err = %v, want ErrInvalidCanvasPatch", err)
	}

	if _, err := home.PatchCanvas(homeDir, created.ID, "   ", "", 1); !errors.Is(err, home.ErrInvalidCanvasPatch) {
		t.Fatalf("PatchCanvas(empty) err = %v, want ErrInvalidCanvasPatch", err)
	}
	if _, err := home.PatchCanvas(homeDir, created.ID, "root = null", "", 1); !errors.Is(err, home.ErrInvalidCanvasPatch) {
		t.Fatalf("PatchCanvas(delete root) err = %v, want ErrInvalidCanvasPatch", err)
	}
	if _, err := home.PatchCanvas(homeDir, created.ID, `body = Text("stale")`, "", 99); !errors.Is(err, home.ErrCanvasRevisionConflict) {
		t.Fatalf("PatchCanvas(stale rev) err = %v, want ErrCanvasRevisionConflict", err)
	}

	afterBad, names, err := home.GetCanvas(homeDir, created.ID)
	if err != nil || afterBad.Revision != 1 || !strings.Contains(afterBad.OpenUISource, "patched-on-create") {
		t.Fatalf("bad patch mutated persisted canvas: (%+v, %v)", afterBad, err)
	}
	if !slices.Equal(names, []string{"header", "body", "root"}) {
		t.Fatalf("GetCanvas statement names = %v", names)
	}

	var cur home.CanvasRecord = afterBad
	for i := 1; i <= home.MaxCanvasHistory+2; i++ {
		patch := fmt.Sprintf(`body = Text("step-%d")`, i)
		cur, err = home.PatchCanvas(homeDir, created.ID, patch, fmt.Sprintf("Run v%d", i), cur.Revision)
		if err != nil {
			t.Fatalf("PatchCanvas(%d): %v", i, err)
		}
	}
	if len(cur.History) != home.MaxCanvasHistory {
		t.Fatalf("History length = %d, want capped %d", len(cur.History), home.MaxCanvasHistory)
	}
	if cur.Revision != int64(home.MaxCanvasHistory+3) || cur.Title != fmt.Sprintf("Run v%d", home.MaxCanvasHistory+2) {
		t.Fatalf("unexpected patched canvas metadata: %+v", cur)
	}

	summaries, err := home.ListCanvases(homeDir)
	if err != nil || len(summaries) != 1 || !summaries[0].CanUndo || summaries[0].Revision != cur.Revision {
		t.Fatalf("ListCanvases = (%+v, %v)", summaries, err)
	}

	undone, err := home.UndoCanvas(homeDir, created.ID)
	if err != nil {
		t.Fatalf("UndoCanvas: %v", err)
	}
	if undone.Revision != cur.Revision+1 || len(undone.History) != home.MaxCanvasHistory-1 {
		t.Fatalf("unexpected UndoCanvas metadata: %+v", undone)
	}
	if !strings.Contains(undone.OpenUISource, fmt.Sprintf("step-%d", home.MaxCanvasHistory+1)) {
		t.Fatalf("UndoCanvas did not restore prior snapshot: %s", undone.OpenUISource)
	}

	fresh, err := home.CreateCanvas(homeDir, home.CanvasRecord{
		ID:           "fresh-canvas",
		Title:        "Fresh",
		OpenUISource: `root = Text("fresh")`,
	}, "")
	if err != nil || fresh.Revision != 1 {
		t.Fatalf("CreateCanvas(fresh) = (%+v, %v)", fresh, err)
	}
	if _, err := home.UndoCanvas(homeDir, "fresh-canvas"); !errors.Is(err, home.ErrCanvasNoUndo) {
		t.Fatalf("UndoCanvas(empty history) err = %v, want ErrCanvasNoUndo", err)
	}

	updatedExisting, err := home.CreateCanvas(homeDir, home.CanvasRecord{
		ID:           "fresh-canvas",
		OpenUISource: `root = Text("replaced")`,
	}, "")
	if err != nil || updatedExisting.Revision != 2 || len(updatedExisting.History) != 1 {
		t.Fatalf("CreateCanvas(overwrite existing) = (%+v, %v)", updatedExisting, err)
	}

	ok, err := home.DeleteCanvas(homeDir, "fresh-canvas")
	if err != nil || !ok {
		t.Fatalf("DeleteCanvas = (%v, %v)", ok, err)
	}
	if _, _, err := home.GetCanvas(homeDir, "fresh-canvas"); !errors.Is(err, home.ErrCanvasNotFound) {
		t.Fatalf("GetCanvas(deleted) err = %v, want ErrCanvasNotFound", err)
	}
}

func TestBoardsPinPatchEditMetaOrderAndUnpin(t *testing.T) {
	dataDir := t.TempDir()

	if _, err := home.PinBoard(dataDir, home.BoardRecord{
		Title:        "No Root",
		OpenUISource: `a = Text("x")`,
	}); !errors.Is(err, home.ErrInvalidCanvasPatch) {
		t.Fatalf("PinBoard(no root) err = %v, want ErrInvalidCanvasPatch", err)
	}

	b1, err := home.PinBoard(dataDir, home.BoardRecord{
		ID:             "board-train",
		Title:          "Training Board",
		BotID:          "bot-1",
		SourceCanvasID: "canvas-1",
		TemplateID:     "live-train-monitor",
		OpenUISource:   "hdr = Text(\"v1\")\nroot = Card(\"Train\", [hdr])",
		State:          map[string]any{"env": "staging", "retries": 1},
		Order:          2,
		UpdatedAt:      "2026-12-22T01:00:00Z",
	})
	if err != nil || b1.Revision != 1 {
		t.Fatalf("PinBoard(b1) = (%+v, %v)", b1, err)
	}

	b2, err := home.PinBoard(dataDir, home.BoardRecord{
		Title:        "Metrics Board",
		OpenUISource: `root = Card("Metrics", [Text("ok")])`,
		Order:        1,
		UpdatedAt:    "2026-12-22T01:00:00Z",
	})
	if err != nil || b2.ID == "" || !strings.HasPrefix(b2.ID, "board-") {
		t.Fatalf("PinBoard(b2 auto-ID) = (%+v, %v)", b2, err)
	}

	loaded, err := home.LoadBoards(dataDir)
	if err != nil || len(loaded) != 2 || loaded[0].ID != b2.ID || loaded[1].ID != b1.ID {
		t.Fatalf("LoadBoards sort order mismatch: %+v (%v)", loaded, err)
	}

	if _, err := home.PatchBoard(dataDir, b1.ID, "root = null", "", 1); !errors.Is(err, home.ErrInvalidCanvasPatch) {
		t.Fatalf("PatchBoard(delete root) err = %v, want ErrInvalidCanvasPatch", err)
	}
	if _, err := home.PatchBoard(dataDir, b1.ID, `hdr = Text("v2")`, "", 99); !errors.Is(err, home.ErrBoardRevisionConflict) {
		t.Fatalf("PatchBoard(stale rev) err = %v, want ErrBoardRevisionConflict", err)
	}

	patched, err := home.PatchBoard(dataDir, b1.ID, `hdr = Text("v2")`, "Training Board v2", 1)
	if err != nil || patched.Revision != 2 || patched.Title != "Training Board v2" ||
		!strings.Contains(patched.OpenUISource, `"v2"`) {
		t.Fatalf("PatchBoard = (%+v, %v)", patched, err)
	}

	ed1, err := home.ApplyBoardEdit(dataDir, b1.ID, "retries", 3, 2)
	if err != nil || ed1.Revision != 3 || ed1.State["retries"] != float64(3) {
		t.Fatalf("ApplyBoardEdit(exact rev) = (%+v, %v)", ed1, err)
	}
	edMerge, err := home.ApplyBoardEdit(dataDir, b1.ID, "env", "prod", 2)
	if err != nil || edMerge.Revision != 4 || edMerge.State["env"] != "prod" || edMerge.State["retries"] != float64(3) {
		t.Fatalf("ApplyBoardEdit(disjoint stale merge) = (%+v, %v)", edMerge, err)
	}
	if _, err := home.ApplyBoardEdit(dataDir, b1.ID, "retries", 9, 2); !errors.Is(err, home.ErrBoardRevisionConflict) {
		t.Fatalf("ApplyBoardEdit(conflicting field) err = %v, want ErrBoardRevisionConflict", err)
	}

	newTitle := "Pinned Train"
	collapsed := true
	newOrder := 0
	meta, err := home.UpdateBoardMeta(dataDir, b1.ID, &newTitle, &collapsed, &newOrder)
	if err != nil || meta.Title != "Pinned Train" || !meta.Collapsed || meta.Order != 0 || meta.Revision != 5 {
		t.Fatalf("UpdateBoardMeta = (%+v, %v)", meta, err)
	}

	edAfterMeta, err := home.ApplyBoardEdit(dataDir, b1.ID, "note", "still-merges", 4)
	if err != nil || edAfterMeta.Revision != 6 || edAfterMeta.State["note"] != "still-merges" {
		t.Fatalf("ApplyBoardEdit after UpdateBoardMeta failed: (%+v, %v)", edAfterMeta, err)
	}

	reordered, err := home.LoadBoards(dataDir)
	if err != nil || len(reordered) != 2 || reordered[0].ID != b1.ID {
		t.Fatalf("LoadBoards after order update: %+v (%v)", reordered, err)
	}

	got, names, err := home.GetBoard(dataDir, b1.ID)
	if err != nil || got.ID != b1.ID || !slices.Equal(names, []string{"hdr", "root"}) {
		t.Fatalf("GetBoard = (%+v, %v, %v)", got, names, err)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 6)
	for i := 0; i < 6; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := home.ApplyBoardEdit(dataDir, b1.ID, fmt.Sprintf("c%d", idx), idx, edAfterMeta.Revision); e != nil {
				errCh <- e
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent disjoint ApplyBoardEdit failed: %v", e)
	}

	unpinned, err := home.UnpinBoard(dataDir, b2.ID)
	if err != nil || !unpinned {
		t.Fatalf("UnpinBoard = (%v, %v)", unpinned, err)
	}
	if _, _, err := home.GetBoard(dataDir, b2.ID); !errors.Is(err, home.ErrBoardNotFound) {
		t.Fatalf("GetBoard(unpinned) err = %v, want ErrBoardNotFound", err)
	}

	if err := os.WriteFile(filepath.Join(dataDir, home.BoardsFileName), []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt boards.json: %v", err)
	}
	if _, err := home.LoadBoards(dataDir); err == nil {
		t.Fatal("LoadBoards must fail closed on corrupt JSON")
	}

	badIDs := []string{
		"../evil", "a/b", `a\b`, "CON", "nul", "-lead", "bad id",
		"Bad_Upper", "evil\nrev=999]", strings.Repeat("a", 129),
	}
	canvasDir := t.TempDir()
	boardDir := t.TempDir()
	for _, bad := range badIDs {
		if _, err := home.CreateCanvas(canvasDir, home.CanvasRecord{
			ID: bad, Title: "Bad", OpenUISource: `root = Text("x")`,
		}, ""); !errors.Is(err, home.ErrInvalidSlug) {
			t.Fatalf("CreateCanvas(%q) err = %v, want ErrInvalidSlug", bad, err)
		}
		if _, err := home.PinBoard(boardDir, home.BoardRecord{
			ID: bad, Title: "Bad", OpenUISource: `root = Text("x")`,
		}); !errors.Is(err, home.ErrInvalidSlug) {
			t.Fatalf("PinBoard(%q) err = %v, want ErrInvalidSlug", bad, err)
		}
	}

	cSub, err := home.CreateCanvas(canvasDir, home.CanvasRecord{
		ID: "sub-c", Title: "T1", Subtitle: "KeepMe", OpenUISource: `root = Text("v1")`,
	}, "")
	if err != nil {
		t.Fatalf("CreateCanvas(sub-c): %v", err)
	}
	cSub2, err := home.CreateCanvas(canvasDir, home.CanvasRecord{
		ID: cSub.ID, OpenUISource: `root = Text("v2")`,
	}, "")
	if err != nil || cSub2.Subtitle != "KeepMe" {
		t.Fatalf("CreateCanvas update lost subtitle: (%+v, %v)", cSub2, err)
	}
	if _, err := home.PatchCanvas(canvasDir, cSub.ID, `root = Text("v3")`, "", -1); !errors.Is(err, home.ErrCanvasRevisionConflict) {
		t.Fatalf("PatchCanvas(neg rev) err = %v, want ErrCanvasRevisionConflict", err)
	}
	bSub, err := home.PinBoard(boardDir, home.BoardRecord{
		ID:           "sub-b",
		Title:        "B1",
		Subtitle:     "KeepBoardSub",
		OpenUISource: `root = Text("v1")`,
		State:        map[string]any{"filter": "errors"},
		Order:        5,
		Collapsed:    true,
	})
	if err != nil {
		t.Fatalf("PinBoard(sub-b): %v", err)
	}
	bSub2, err := home.PinBoard(boardDir, home.BoardRecord{
		ID: bSub.ID, OpenUISource: `root = Text("v2")`,
	})
	if err != nil || bSub2.Subtitle != "KeepBoardSub" || bSub2.Order != 5 ||
		!bSub2.Collapsed || bSub2.State["filter"] != "errors" {
		t.Fatalf("PinBoard update lost preserved fields: (%+v, %v)", bSub2, err)
	}
	if _, err := home.PatchBoard(boardDir, bSub.ID, `root = Text("v3")`, "", -1); !errors.Is(err, home.ErrBoardRevisionConflict) {
		t.Fatalf("PatchBoard(neg rev) err = %v, want ErrBoardRevisionConflict", err)
	}
}
