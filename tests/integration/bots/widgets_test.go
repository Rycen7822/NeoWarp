package bots_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/bots/home"
)

func TestWidgetsCRUDConflictSafeEditsAndPersistence(t *testing.T) {
	dir := t.TempDir()

	initial, err := home.LoadWidgets(dir)
	if err != nil || len(initial) != 0 {
		t.Fatalf("LoadWidgets(empty) = (%v, %v), want empty nil", initial, err)
	}

	deleted, err := home.DeleteWidget(dir, "missing")
	if err != nil || deleted {
		t.Fatalf("DeleteWidget(missing) = (%v, %v), want (false, nil)", deleted, err)
	}

	w1, err := home.UpsertWidget(dir, home.HomeWidgetRecord{
		ID:           "deploy-board",
		Title:        "Deploy Checklist",
		Subtitle:     "Release v1.4",
		OpenUISource: "Card(Text(\"Deploy\"))",
		SurfaceID:    "surf-deploy",
		State:        map[string]any{"env": "staging", "retries": 2},
		Pinned:       true,
		UpdatedAt:    "2026-12-22T01:00:00Z",
	})
	if err != nil {
		t.Fatalf("UpsertWidget(w1): %v", err)
	}
	if w1.Revision != 1 || w1.ID != "deploy-board" {
		t.Fatalf("unexpected w1 after create: %+v", w1)
	}

	w1.State["env"] = "mutated-by-caller"
	loaded, err := home.LoadWidgets(dir)
	if err != nil || len(loaded) != 1 || loaded[0].State["env"] != "staging" {
		t.Fatalf("LoadWidgets failed defensive isolation check: (%+v, %v)", loaded, err)
	}

	w2, err := home.UpsertWidget(dir, home.HomeWidgetRecord{
		Title:        "Scratch Counter",
		OpenUISource: "Card(Text(\"Counter\"))",
		SurfaceID:    "surf-counter",
		State:        map[string]any{"count": 0},
		Pinned:       false,
		UpdatedAt:    "2026-12-22T02:00:00Z",
	})
	if err != nil || w2.ID == "" || w2.Revision != 1 {
		t.Fatalf("UpsertWidget(w2 auto-ID) = (%+v, %v)", w2, err)
	}

	w2Refreshed, err := home.UpsertWidget(dir, home.HomeWidgetRecord{
		Title:        "Scratch Counter Updated",
		OpenUISource: "Card(Text(\"Counter v2\"))",
		SurfaceID:    "surf-counter",
		State:        map[string]any{"count": 0, "step": 5},
		Pinned:       false,
		UpdatedAt:    "2026-12-22T03:00:00Z",
	})
	if err != nil || w2Refreshed.ID != w2.ID || w2Refreshed.Revision != 2 {
		t.Fatalf("UpsertWidget by SurfaceID failed: (%+v, %v)", w2Refreshed, err)
	}

	wEmpty, err := home.UpsertWidget(dir, home.HomeWidgetRecord{
		ID:           "empty-state",
		Title:        "Empty v1",
		OpenUISource: "Card(Text(\"e\"))",
	})
	if err != nil || wEmpty.Revision != 1 {
		t.Fatalf("UpsertWidget(empty-state v1) = (%+v, %v)", wEmpty, err)
	}
	wEmpty2, err := home.UpsertWidget(dir, home.HomeWidgetRecord{
		ID:           "empty-state",
		Title:        "Empty v2",
		OpenUISource: "Card(Text(\"e2\"))",
	})
	if err != nil || wEmpty2.Revision != 2 {
		t.Fatalf("UpsertWidget(empty-state v2) = (%+v, %v)", wEmpty2, err)
	}
	wEmptyEdit, err := home.ApplyWidgetEdit(dir, "empty-state", "flag", true, 1)
	if err != nil || wEmptyEdit.Revision != 3 || wEmptyEdit.State["flag"] != true {
		t.Fatalf("ApplyWidgetEdit(empty-state stale rev 1 merge) = (%+v, %v)", wEmptyEdit, err)
	}
	if ok, err := home.DeleteWidget(dir, "empty-state"); err != nil || !ok {
		t.Fatalf("DeleteWidget(empty-state) = (%v, %v)", ok, err)
	}

	ordered, err := home.LoadWidgets(dir)
	if err != nil || len(ordered) != 2 || ordered[0].ID != "deploy-board" || ordered[1].ID != w2.ID {
		t.Fatalf("pinned widget must sort ahead of newer unpinned widget: %+v (%v)", ordered, err)
	}

	ed1, err := home.ApplyWidgetEdit(dir, "deploy-board", "retries", 3, 1)
	if err != nil || ed1.Revision != 2 || ed1.State["retries"] != float64(3) {
		t.Fatalf("ApplyWidgetEdit(exact rev) = (%+v, %v)", ed1, err)
	}

	edMerge, err := home.ApplyWidgetEdit(dir, "deploy-board", "env", "prod", 1)
	if err != nil || edMerge.Revision != 3 || edMerge.State["env"] != "prod" || edMerge.State["retries"] != float64(3) {
		t.Fatalf("ApplyWidgetEdit(disjoint stale rev merge) = (%+v, %v)", edMerge, err)
	}

	if _, err := home.ApplyWidgetEdit(dir, "deploy-board", "retries", 99, 1); !errors.Is(err, home.ErrWidgetRevisionConflict) {
		t.Fatalf("ApplyWidgetEdit(conflicting field stale rev) err = %v, want ErrWidgetRevisionConflict", err)
	}
	if _, err := home.ApplyWidgetEdit(dir, "deploy-board", "env", "dev", 0); !errors.Is(err, home.ErrWidgetRevisionConflict) {
		t.Fatalf("ApplyWidgetEdit(zero rev) err = %v, want ErrWidgetRevisionConflict", err)
	}
	if _, err := home.ApplyWidgetEdit(dir, "deploy-board", "env", "dev", 99); !errors.Is(err, home.ErrWidgetRevisionConflict) {
		t.Fatalf("ApplyWidgetEdit(future rev) err = %v, want ErrWidgetRevisionConflict", err)
	}
	if _, err := home.ApplyWidgetEdit(dir, "unknown-id", "env", "dev", 1); !errors.Is(err, home.ErrWidgetNotFound) {
		t.Fatalf("ApplyWidgetEdit(unknown) err = %v, want ErrWidgetNotFound", err)
	}
	if _, err := home.ApplyWidgetEdit(dir, "deploy-board", "   ", "dev", 3); !errors.Is(err, home.ErrInvalidWidgetField) {
		t.Fatalf("ApplyWidgetEdit(empty field) err = %v, want ErrInvalidWidgetField", err)
	}

	reloaded, err := home.LoadWidgets(dir)
	if err != nil || reloaded[0].Revision != 3 || reloaded[0].State["retries"] != float64(3) {
		t.Fatalf("conflicted edit mutated persisted state: %+v (%v)", reloaded, err)
	}

	okDel, err := home.DeleteWidget(dir, w2.ID)
	if err != nil || !okDel {
		t.Fatalf("DeleteWidget(w2) = (%v, %v), want (true, nil)", okDel, err)
	}
	afterDel, err := home.LoadWidgets(dir)
	if err != nil || len(afterDel) != 1 || afterDel[0].ID != "deploy-board" {
		t.Fatalf("unexpected widgets after delete: (%+v, %v)", afterDel, err)
	}
}

func TestWidgetsManualJSONFailClosedAndConcurrentEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, home.WidgetsFileName)
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatalf("write corrupt widgets.json: %v", err)
	}
	if _, err := home.LoadWidgets(dir); err == nil {
		t.Fatal("LoadWidgets must fail closed on corrupt JSON")
	}

	manual := `[{"id":"m1","title":"Manual","openui_source":"Text(\"ok\")",` +
		`"revision":2,"state":{"a":1},"pinned":true,"updated_at":"2026-12-22T01:00:00Z"}]`
	if err := os.WriteFile(path, []byte(manual), 0o600); err != nil {
		t.Fatalf("write manual widgets.json: %v", err)
	}
	if _, err := home.ApplyWidgetEdit(dir, "m1", "b", 2, 1); !errors.Is(err, home.ErrWidgetRevisionConflict) {
		t.Fatalf("stale rev without field_revs must fail closed, got %v", err)
	}
	updated, err := home.ApplyWidgetEdit(dir, "m1", "b", 2, 2)
	if err != nil || updated.Revision != 3 || updated.State["b"] != float64(2) {
		t.Fatalf("exact rev on manual JSON failed: (%+v, %v)", updated, err)
	}

	concDir := t.TempDir()
	seed, err := home.UpsertWidget(concDir, home.HomeWidgetRecord{
		ID:           "shared",
		Title:        "Concurrent Widget",
		OpenUISource: "Card(Text(\"c\"))",
		Pinned:       true,
	})
	if err != nil {
		t.Fatalf("seed concurrent widget: %v", err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for i := 0; i < 8; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			field := fmt.Sprintf("k%d", idx)
			if _, e := home.ApplyWidgetEdit(concDir, "shared", field, idx, seed.Revision); e != nil {
				errCh <- e
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent disjoint ApplyWidgetEdit failed: %v", e)
	}
	got, err := home.LoadWidgets(concDir)
	if err != nil || len(got) != 1 || len(got[0].State) != 8 || got[0].Revision != 9 {
		t.Fatalf("concurrent widget state mismatch: %+v (%v)", got, err)
	}
}

func TestTemplatesCRUDOrderingAndCorruptHandling(t *testing.T) {
	dir := t.TempDir()

	empty, err := home.LoadTemplates(dir)
	if err != nil || len(empty) != 0 {
		t.Fatalf("LoadTemplates(empty) = (%v, %v), want nil", empty, err)
	}
	if ok, err := home.DeleteTemplate(dir, "none"); err != nil || ok {
		t.Fatalf("DeleteTemplate(missing) = (%v, %v), want (false, nil)", ok, err)
	}

	t1, err := home.SaveTemplate(dir, home.SavedTemplate{
		ID:              "kpi-grid",
		Name:            "KPI Grid",
		Description:     "Four executive metrics",
		DataDescription: "Array of {label, value, previous}",
		OpenUISource:    "Grid(KPI(\"Rev\", 10))",
		UpdatedAt:       "2026-12-22T01:00:00Z",
	})
	if err != nil || t1.ID != "kpi-grid" {
		t.Fatalf("SaveTemplate(t1) = (%+v, %v)", t1, err)
	}

	t2, err := home.SaveTemplate(dir, home.SavedTemplate{
		Name:         "Release Summary",
		OpenUISource: "Card(Text(\"Release\"))",
		UpdatedAt:    "2026-12-22T02:00:00Z",
	})
	if err != nil || t2.ID == "" {
		t.Fatalf("SaveTemplate(t2 auto-ID) = (%+v, %v)", t2, err)
	}

	t1Upd, err := home.SaveTemplate(dir, home.SavedTemplate{
		ID:              "kpi-grid",
		Name:            "KPI Grid v2",
		Description:     "Updated description",
		DataDescription: "Metrics JSON",
		OpenUISource:    "Grid(KPI(\"Rev\", 20))",
		UpdatedAt:       "2026-12-22T03:00:00Z",
	})
	if err != nil || t1Upd.Name != "KPI Grid v2" {
		t.Fatalf("SaveTemplate(update t1) = (%+v, %v)", t1Upd, err)
	}

	list, err := home.LoadTemplates(dir)
	if err != nil || len(list) != 2 || list[0].ID != "kpi-grid" || list[1].ID != t2.ID {
		t.Fatalf("unexpected template order: %+v (%v)", list, err)
	}

	ok, err := home.DeleteTemplate(dir, t2.ID)
	if err != nil || !ok {
		t.Fatalf("DeleteTemplate(t2) = (%v, %v), want (true, nil)", ok, err)
	}
	after, err := home.LoadTemplates(dir)
	if err != nil || len(after) != 1 || after[0].ID != "kpi-grid" {
		t.Fatalf("unexpected templates after delete: (%+v, %v)", after, err)
	}

	if err := os.WriteFile(filepath.Join(dir, home.TemplatesFileName), []byte("{bad"), 0o600); err != nil {
		t.Fatalf("write corrupt templates.json: %v", err)
	}
	if _, err := home.LoadTemplates(dir); err == nil {
		t.Fatal("LoadTemplates must fail closed on corrupt JSON")
	}
}

func TestFormatWidgetModelContextCapAndTurnSyncIntegration(t *testing.T) {
	dir, err := home.ReserveHome(t.TempDir(), "widget-bot")
	if err != nil {
		t.Fatalf("ReserveHome: %v", err)
	}
	cfg := home.BotConfig{ID: "bot-w", Slug: "widget-bot", Name: "WidgetBot", Agent: "codex"}
	if err := home.WriteHome(dir, cfg, "# Soul\n\nTrack dashboards.\n"); err != nil {
		t.Fatalf("WriteHome: %v", err)
	}

	if got := home.FormatWidgetModelContext(dir, 0); got != "" {
		t.Fatalf("expected empty context with no widgets, got %q", got)
	}

	for i := 0; i < 40; i++ {
		if _, err := home.UpsertWidget(dir, home.HomeWidgetRecord{
			ID:           fmt.Sprintf("w-%02d", i),
			Title:        fmt.Sprintf("面板 %02d Dashboard $deploy >>>>", i),
			Subtitle:     strings.Repeat("详情", 40),
			OpenUISource: "Card(Text(\"x\"))",
			State: map[string]any{
				"progress": i,
				"notes":    strings.Repeat("状态数据", 80),
				"tag":      "$secret_skill",
			},
			Pinned:    i < 3,
			UpdatedAt: fmt.Sprintf("2026-12-22T01:%02d:00Z", i),
		}); err != nil {
			t.Fatalf("UpsertWidget(%d): %v", i, err)
		}
	}

	ctxFull := home.FormatWidgetModelContext(dir, 999999)
	if len(ctxFull) == 0 || len(ctxFull) > home.MaxWidgetModelContextBytes || !utf8.ValidString(ctxFull) {
		t.Fatalf("FormatWidgetModelContext hard cap failed: len=%d validUTF8=%v", len(ctxFull), utf8.ValidString(ctxFull))
	}
	if !strings.Contains(ctxFull, "[pinned]") || !strings.Contains(ctxFull, "omitted") {
		t.Fatalf("expected pinned header and omitted summary in capped context:\n%s", ctxFull)
	}

	ctxSmall := home.FormatWidgetModelContext(dir, 140)
	if len(ctxSmall) == 0 || len(ctxSmall) > 140 || !utf8.ValidString(ctxSmall) {
		t.Fatalf("FormatWidgetModelContext small cap failed: len=%d validUTF8=%v", len(ctxSmall), utf8.ValidString(ctxSmall))
	}

	freshState := home.TurnSyncState{
		BotName: "WidgetBot",
		Agent:   "codex",
		BotCLI:  "neowarpd",
	}
	freshUpd, err := home.BuildTurnContextUpdates(dir, freshState, 0, "", true)
	if err != nil {
		t.Fatalf("BuildTurnContextUpdates(fresh): %v", err)
	}
	for _, n := range freshUpd.Notices {
		if strings.Contains(n, "HomeWidgets") {
			t.Fatalf("fresh reset turn must skip widget ModelContext injection, got:\n%s", n)
		}
	}
	if freshUpd.NextState.WidgetsSHA256 == "" {
		t.Fatal("fresh turn must record WidgetsSHA256 baseline")
	}

	unchangedUpd, err := home.BuildTurnContextUpdates(dir, freshUpd.NextState, 0, "", true)
	if err != nil || len(unchangedUpd.Notices) != 0 {
		t.Fatalf("unchanged turn should emit zero notices, got (%+v, %v)", unchangedUpd.Notices, err)
	}

	if _, err := home.ApplyWidgetEdit(dir, "w-00", "progress", 99, 1); err != nil {
		t.Fatalf("ApplyWidgetEdit: %v", err)
	}
	editedUpd, err := home.BuildTurnContextUpdates(dir, unchangedUpd.NextState, 0, "", true)
	if err != nil || len(editedUpd.Notices) != 1 {
		t.Fatalf("edited widget turn should emit 1 widget notice, got (%+v, %v)", editedUpd.Notices, err)
	}
	notice := editedUpd.Notices[0]
	if !strings.Contains(notice, "HomeWidgets") ||
		!strings.Contains(notice, "progress=99") ||
		!strings.Contains(notice, `\u0024deploy`) ||
		!strings.Contains(notice, "<<<<<") {
		t.Fatalf("unexpected widget ModelContext notice:\n%s", notice)
	}

	if _, err := home.ApplyWidgetEdit(dir, "w-00", "progress", 100, 2); err != nil {
		t.Fatalf("ApplyWidgetEdit(2): %v", err)
	}
	clearedState := editedUpd.NextState
	clearedState.ContextCleared = true
	clearedUpd, err := home.BuildTurnContextUpdates(dir, clearedState, 0, "", true)
	if err != nil {
		t.Fatalf("BuildTurnContextUpdates(ContextCleared): %v", err)
	}
	for _, n := range clearedUpd.Notices {
		if strings.Contains(n, "HomeWidgets") {
			t.Fatalf("ContextCleared turn must skip widget injection, got:\n%s", n)
		}
	}
	if clearedUpd.NextState.ContextCleared {
		t.Fatal("NextState.ContextCleared must reset to false")
	}

	compactUpd, err := home.BuildTurnContextUpdates(dir, clearedUpd.NextState, 1, "", false)
	if err != nil || !compactUpd.ForcedFullResend {
		t.Fatalf("compaction BuildTurnContextUpdates = (%+v, %v)", compactUpd, err)
	}
	hasWidgetNotice := false
	for _, n := range compactUpd.Notices {
		if strings.Contains(n, "HomeWidgets") && strings.Contains(n, "progress=100") {
			hasWidgetNotice = true
			break
		}
	}
	if !hasWidgetNotice {
		t.Fatalf("compaction resend must include live HomeWidgets state, notices=%+v", compactUpd.Notices)
	}
}
