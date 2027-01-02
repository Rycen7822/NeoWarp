package review

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/core/domain"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	"github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

func campbellTokens() kit.Tokens {
	return kit.TokensFromTheme(
		theme.Campbell(),
		config.FontSpec{Size: config.DefaultUIFontSize},
		config.FontSpec{Family: config.DefaultTerminalFontFamily, Size: 14, LineHeight: 1.2},
	)
}

func lightTokens() kit.Tokens {
	return kit.TokensFromTheme(
		theme.Light(),
		config.FontSpec{Size: config.DefaultUIFontSize},
		config.FontSpec{Family: config.DefaultTerminalFontFamily, Size: 14, LineHeight: 1.2},
	)
}

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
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

func TestNoHardcodedHexOrRGBInReviewSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir review: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
	forbiddenCalls := []string{".Hex(", "s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB("}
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
		for _, bad := range forbiddenCalls {
			if strings.Contains(src, bad) {
				t.Errorf("%s contains hardcoded color constructor %q; must derive from DerivedPalette", name, bad)
			}
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color %q; must derive from DerivedPalette", name, match)
		}
	}
	if checked == 0 {
		t.Fatal("checked zero review source files")
	}
}

func TestDiffPaletteThemingDarkAndLight(t *testing.T) {
	darkToks := campbellTokens()
	darkColors := DiffColors(darkToks)
	wantDark := theme.DarkDiffPalette()
	if darkColors.AddedLine != kit.Color(wantDark.AddedLine) ||
		darkColors.AddedInline != kit.Color(wantDark.AddedInline) ||
		darkColors.RemovedLine != kit.Color(wantDark.RemovedLine) ||
		darkColors.RemovedInline != kit.Color(wantDark.RemovedInline) {
		t.Fatalf("dark DiffColors = %+v, want Codex dark palette %+v", darkColors, wantDark)
	}
	darkAdd, darkDel, _ := darkToks.Palette.DiffBadgeColors()
	darkEdTheme := BuildDiffEditorTheme(darkToks)
	if darkEdTheme.Added != kit.Color(darkAdd) ||
		darkEdTheme.Deleted != kit.Color(darkDel) {
		t.Fatalf("dark editor theme Added/Deleted = (%+v, %+v), want diff badge (%+v, %+v)",
			darkEdTheme.Added, darkEdTheme.Deleted, darkAdd, darkDel)
	}
	if darkEdTheme.Background != kit.ChatCanvas(darkToks.Palette) ||
		darkEdTheme.ActiveLine != kit.ChatSurface(darkToks.Palette) {
		t.Fatalf("dark diff editor Background/ActiveLine = (%+v, %+v), want ChatCanvas/ChatSurface (%+v, %+v)",
			darkEdTheme.Background, darkEdTheme.ActiveLine,
			kit.ChatCanvas(darkToks.Palette), kit.ChatSurface(darkToks.Palette))
	}

	lightToks := lightTokens()
	lightColors := DiffColors(lightToks)
	wantLight := theme.LightDiffPalette()
	if lightColors.AddedLine != kit.Color(wantLight.AddedLine) ||
		lightColors.AddedInline != kit.Color(wantLight.AddedInline) ||
		lightColors.RemovedLine != kit.Color(wantLight.RemovedLine) ||
		lightColors.RemovedInline != kit.Color(wantLight.RemovedInline) {
		t.Fatalf("light DiffColors = %+v, want Codex light palette %+v", lightColors, wantLight)
	}
	lightAdd, lightDel, _ := lightToks.Palette.DiffBadgeColors()
	lightEdTheme := BuildDiffEditorTheme(lightToks)
	if lightEdTheme.Added != kit.Color(lightAdd) ||
		lightEdTheme.Deleted != kit.Color(lightDel) {
		t.Fatalf("light editor theme Added/Deleted = (%+v, %+v), want diff badge (%+v, %+v)",
			lightEdTheme.Added, lightEdTheme.Deleted, lightAdd, lightDel)
	}
	if lightEdTheme.Background != kit.ChatCanvas(lightToks.Palette) ||
		lightEdTheme.ActiveLine != kit.ChatSurface(lightToks.Palette) {
		t.Fatalf("light diff editor Background/ActiveLine = (%+v, %+v), want ChatCanvas/ChatSurface (%+v, %+v)",
			lightEdTheme.Background, lightEdTheme.ActiveLine,
			kit.ChatCanvas(lightToks.Palette), kit.ChatSurface(lightToks.Palette))
	}

	st := NewPanelState("/repo", darkToks, git.DefaultSizeLimits())
	st.SetWorktreeDiffs([]workspace.FileDiff{{
		Path:      "a.go",
		Patch:     "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,1 @@\n-old\n+new\n",
		Additions: 1,
		Deletions: 1,
	}})
	ds := st.CardDiffState(ViewWorktreeTruth, "wt:a.go")
	if ds == nil || ds.Theme.Added != kit.Color(darkAdd) {
		t.Fatalf("initial DiffState theme = %+v, want dark diff badge", ds)
	}
	if ds.Indicators != editor.DiffSolidBars {
		t.Fatalf("DiffState indicators = %v, want editor.DiffSolidBars", ds.Indicators)
	}
	st.SetTokens(lightToks)
	if ds.Theme.Added != kit.Color(lightAdd) || ds.Theme.Deleted != kit.Color(lightDel) {
		t.Fatalf("re-themed DiffState = (%+v, %+v), want light diff badge", ds.Theme.Added, ds.Theme.Deleted)
	}
}

func TestDualViewStrictIndependence(t *testing.T) {
	st := NewPanelState("/workspace/demo", campbellTokens(), git.DefaultSizeLimits())
	st.SetRepoStatus(workspace.RepoStatus{Branch: "main"})

	st.SetWorktreeDiffs([]workspace.FileDiff{
		{
			Path:      "git_only.go",
			Patch:     "diff --git a/git_only.go b/git_only.go\n--- a/git_only.go\n+++ b/git_only.go\n@@ -1,1 +1,2 @@\n a\n+b\n",
			Additions: 1,
			Deletions: 0,
		},
		{
			Path:      "shared.go",
			Patch:     "diff --git a/shared.go b/shared.go\n--- a/shared.go\n+++ b/shared.go\n@@ -1,1 +1,3 @@\n x\n+y\n+z\n",
			Additions: 2,
			Deletions: 0,
		},
	})

	st.SetToolChanges([]domain.ToolChange{
		{
			Path:      "tool_only.ts",
			Diff:      "-const a = 1;\n+const a = 2;\n",
			Additions: 1,
			Deletions: 1,
		},
		{
			Path:      "shared.go",
			Diff:      "-old1\n-old2\n+new1\n+new2\n+new3\n",
			Additions: 3,
			Deletions: 2,
		},
	})

	wt := st.WorktreeCards()
	if len(wt) != 2 || wt[0].Path != "git_only.go" || wt[1].Path != "shared.go" ||
		wt[1].Additions != 2 || wt[1].Deletions != 0 {
		t.Fatalf("WorktreeCards mutated by SetToolChanges: %+v", wt)
	}

	tc := st.ToolCards()
	if len(tc) != 2 || tc[0].Path != "tool_only.ts" || tc[1].Path != "shared.go" ||
		tc[1].Additions != 3 || tc[1].Deletions != 2 {
		t.Fatalf("ToolCards unexpected: %+v", tc)
	}

	st.SetViewMode(ViewToolClaimedEdits)
	st.ToggleAllActive()
	for _, c := range st.ToolCards() {
		if c.Expanded {
			t.Fatalf("expected tool card %s collapsed", c.ID)
		}
	}
	for _, c := range st.WorktreeCards() {
		if !c.Expanded {
			t.Fatalf("worktree card %s was unexpectedly collapsed by tool view ToggleAll", c.ID)
		}
	}

	st.SetWorktreeDiffs(nil)
	if len(st.ToolCards()) != 2 {
		t.Fatalf("clearing worktree diffs cleared tool cards: %+v", st.ToolCards())
	}

	st.SetWorktreeDiffs([]workspace.FileDiff{{
		Path:      "git_only.go",
		Patch:     "diff --git a/git_only.go b/git_only.go\n--- a/git_only.go\n+++ b/git_only.go\n@@ -1,1 +1,2 @@\n a\n+b\n",
		Additions: 1,
	}})
	st.SetViewMode(ViewWorktreeTruth)

	tt := ui.NewTester(func() {
		Panel(PanelProps{State: st})
	}, 720, 600)
	tt.Frame()

	if !tt.HasText("git_only.go") || tt.HasText("tool_only.ts") {
		t.Fatalf("WorktreeTruth rendered wrong files: texts=%v", tt.Texts())
	}

	if err := tt.Click("Review scope selector"); err != nil {
		t.Fatalf("open scope selector: %v", err)
	}
	if err := tt.Click("Tool Claimed Edits"); err != nil {
		t.Fatalf("click Tool Claimed Edits option: %v", err)
	}
	if st.ViewMode() != ViewToolClaimedEdits {
		t.Fatalf("ViewMode = %q, want %q", st.ViewMode(), ViewToolClaimedEdits)
	}
	if !tt.HasText("tool_only.ts") || tt.HasText("git_only.go") {
		t.Fatalf("ToolClaimedEdits rendered wrong files: texts=%v", tt.Texts())
	}

	if err := tt.Click("Review scope selector"); err != nil {
		t.Fatalf("reopen scope selector: %v", err)
	}
	if err := tt.Click("Worktree Truth"); err != nil {
		t.Fatalf("click Worktree Truth option: %v", err)
	}
	if !tt.HasText("git_only.go") || tt.HasText("tool_only.ts") {
		t.Fatalf("switching back to WorktreeTruth lost isolation: texts=%v", tt.Texts())
	}

	assertReactiveClean(t, tt)
}

func TestToolClaimedEditsPreservesSequentialOperationOrder(t *testing.T) {
	st := NewPanelState("/workspace/demo", campbellTokens(), git.DefaultSizeLimits())
	st.SetViewMode(ViewToolClaimedEdits)

	st.SetToolChanges([]domain.ToolChange{
		{Path: "z_first_op.go", Diff: "-a\n+b\n", Additions: 1, Deletions: 1},
		{Path: "a_second_op.go", Diff: "-x\n+y\n", Additions: 1, Deletions: 1},
		{Path: "z_first_op.go", Diff: "-b\n+a\n", Additions: 1, Deletions: 1},
	})
	st.AppendToolChange(domain.ToolChange{
		Path:      "m_fourth_op.go",
		Diff:      "-const v = 1;\n+const v = 2;\n" + ToolOperationSeparator + "\n-const v = 2;\n+const v = 1;\n",
		Additions: 2,
		Deletions: 2,
	})

	cards := st.ToolCards()
	wantPaths := []string{"z_first_op.go", "a_second_op.go", "z_first_op.go", "m_fourth_op.go"}
	if len(cards) != len(wantPaths) {
		t.Fatalf("ToolCards len = %d, want %d", len(cards), len(wantPaths))
	}
	for i, want := range wantPaths {
		if cards[i].Path != want {
			t.Fatalf("ToolCards[%d].Path = %q, want %q (full=%+v)", i, cards[i].Path, want, cards)
		}
	}

	ds := st.CardDiffState(ViewToolClaimedEdits, cards[3].ID)
	if ds == nil {
		t.Fatal("missing DiffState for multi-op tool change")
	}
	hunks := ds.Hunks()
	if len(hunks) != 2 {
		t.Fatalf("multi-op DiffState hunks = %+v, want 2 sequential non-cancelling hunks", hunks)
	}
	if hunks[0] != (editor.DiffHunk{OldStart: 0, OldEnd: 1, NewStart: 0, NewEnd: 1}) ||
		hunks[1] != (editor.DiffHunk{OldStart: 1, OldEnd: 2, NewStart: 1, NewEnd: 2}) {
		t.Fatalf("unexpected sequential hunk ranges: %+v", hunks)
	}
	if added, deleted := ds.Stats(); added != 2 || deleted != 2 {
		t.Fatalf("multi-op DiffState stats = +%d -%d, want +2 -2", added, deleted)
	}

	tt := ui.NewTester(func() {
		Panel(PanelProps{State: st})
	}, 720, 900)
	tt.Frame()

	var prevY float32 = -1
	for _, c := range cards {
		rect, ok := tt.Find("Diff card " + c.ID)
		if !ok {
			t.Fatalf("card %s not mounted in ui.Tester", c.ID)
		}
		if rect.Y <= prevY {
			t.Fatalf("card %s Y=%v is not below previous Y=%v (order violated)", c.ID, rect.Y, prevY)
		}
		prevY = rect.Y
	}
	assertReactiveClean(t, tt)
}

func TestFileRowLayoutOrderElisionAndActions(t *testing.T) {
	toks := campbellTokens()
	longPath := "internal/workspace/deeply/nested/component/very_long_component_header_layout_test.go"
	expanded := ui.NewSignal(true)
	var copiedPath, openedPath string
	toggles := 0

	tt := ui.NewTester(func() {
		FileRow(FileRowProps{
			Tokens:       toks,
			Path:         longPath,
			Additions:    42,
			Deletions:    7,
			PathMaxRunes: 36,
			Expanded:     expanded.Get,
			OnToggle: func() {
				toggles++
				expanded.Set(!expanded.Peek())
			},
			OnCopyPath: func(rel string) { copiedPath = rel },
			OnOpenFile: func(rel string) { openedPath = rel },
		})
	}, 420, 120)
	tt.Frame()

	rowRect, ok := tt.Find("File row " + longPath)
	if !ok {
		t.Fatal("FileRow not found")
	}
	chevRect, ok1 := tt.Find("Toggle " + longPath)
	pathRect, ok2 := tt.Find("Path " + longPath)
	statsRect, ok3 := tt.Find("Stats " + longPath)
	copyRect, ok4 := tt.Find("Copy path " + longPath)
	openRect, ok5 := tt.Find("Open file " + longPath)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		t.Fatalf("missing FileRow slots: chev=%v path=%v stats=%v copy=%v open=%v", ok1, ok2, ok3, ok4, ok5)
	}

	if !(pathRect.X+pathRect.W <= statsRect.X+0.5 &&
		statsRect.X+statsRect.W <= copyRect.X+0.5 &&
		copyRect.X+copyRect.W <= openRect.X+0.5 &&
		openRect.X+openRect.W <= chevRect.X+0.5) {
		t.Fatalf(
			"FileRow horizontal order violated: path=%+v stats=%+v copy=%+v open=%+v chev=%+v",
			pathRect, statsRect, copyRect, openRect, chevRect,
		)
	}
	if chevRect.X+chevRect.W > rowRect.X+rowRect.W+0.5 {
		t.Fatalf("right-pinned chevron overflowed FileRow: chev=%+v row=%+v", chevRect, rowRect)
	}

	wantName, wantDir := splitReviewPath(longPath, "", 36)
	if !strings.HasPrefix(wantName, "\u2026") || !strings.HasSuffix(wantName, "layout_test.go") || wantDir != "" {
		t.Fatalf("unexpected splitReviewPath output name=%q dir=%q", wantName, wantDir)
	}
	if !tt.HasText(wantName) {
		t.Fatalf("FileRow missing start-elided filename %q; texts=%v", wantName, tt.Texts())
	}
	if !tt.HasText("+42") || !tt.HasText("\u22127") {
		t.Fatalf("FileRow missing tabular diff stats +42 / −7; texts=%v", tt.Texts())
	}

	nestedName, nestedDir := splitReviewPath("code/v005b/rocoh/benchmarks/selfimprove_bench.py", "", 42)
	if nestedName != "selfimprove_bench.py" || !strings.HasPrefix(nestedDir, "\u2026") || !strings.HasSuffix(nestedDir, "benchmarks") {
		t.Fatalf("unexpected splitReviewPath nested output name=%q dir=%q", nestedName, nestedDir)
	}

	if err := tt.Click("Toggle " + longPath); err != nil {
		t.Fatalf("click chevron: %v", err)
	}
	if err := tt.Click("Path " + longPath); err != nil {
		t.Fatalf("click path: %v", err)
	}
	if err := tt.Click("Copy path " + longPath); err != nil {
		t.Fatalf("click copy: %v", err)
	}
	if err := tt.Click("Open file " + longPath); err != nil {
		t.Fatalf("click open: %v", err)
	}
	if toggles != 2 || !expanded.Peek() {
		t.Fatalf("toggle state toggles=%d expanded=%v, want 2/true", toggles, expanded.Peek())
	}
	if copiedPath != longPath || openedPath != longPath {
		t.Fatalf("action paths copied=%q opened=%q, want %q", copiedPath, openedPath, longPath)
	}

	assertReactiveClean(t, tt)
}

func runGitForReviewTest(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s: %v (%s)", strings.Join(args, " "), err, stderr.String())
	}
}

func TestPanelRenderEndToEndWithRealGitRepoAndEditorDiffView(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@neowarp.dev"},
		{"config", "user.name", "NeoWarp Test"},
		{"config", "commit.gpgsign", "false"},
		{"config", "core.autocrlf", "false"},
	} {
		runGitForReviewTest(t, root, args...)
	}

	writeFile := func(rel string, data []byte) {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(abs, data, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	writeFile("src/theme.go", []byte("package theme\nconst mode = \"dark\"\n"))
	writeFile("go.sum", []byte("mod v1 h1:aaa\n"))
	writeFile("logo.png", []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x01})
	runGitForReviewTest(t, root, "add", ".")
	runGitForReviewTest(t, root, "commit", "-m", "init")

	writeFile("src/theme.go", []byte("package theme\nconst mode = \"campbell\"\nconst ruler = 34\n"))
	writeFile("go.sum", []byte("mod v1 h1:aaa\nmod v2 h1:bbb\n"))
	writeFile("logo.png", []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x09})

	st := NewPanelState(root, campbellTokens(), git.DefaultSizeLimits())
	if err := st.LoadWorktree(ctx, git.NewLocalService()); err != nil {
		t.Fatalf("LoadWorktree: %v", err)
	}

	var refreshedModes []ViewMode
	var copied, opened string
	closed := false

	tt := ui.NewTester(func() {
		Panel(PanelProps{
			State:      st,
			OnRefresh:  func(m ViewMode) { refreshedModes = append(refreshedModes, m) },
			OnCopyPath: func(p string) { copied = p },
			OnOpenFile: func(p string) { opened = p },
			OnClose:    func() { closed = true },
		})
	}, 760, 720)
	tt.Frame()

	hdrRect, ok := tt.Find("Git Review Header")
	if !ok || hdrRect.H != 42 {
		t.Fatalf("Git Review Header rect = %+v (ok=%v), want height 42", hdrRect, ok)
	}
	toolbarRect, ok := tt.Find("Git Review Toolbar")
	if !ok {
		t.Fatal("Git Review Toolbar not found")
	}
	if toolbarRect.Y < hdrRect.Y-0.5 || toolbarRect.Y+toolbarRect.H > hdrRect.Y+hdrRect.H+0.5 {
		t.Fatalf("Git Review Toolbar should live inside single-row Header: toolbar=%+v header=%+v", toolbarRect, hdrRect)
	}
	if !tt.HasText("Uncommitted changes") {
		t.Fatalf("header missing Uncommitted changes selector text; texts=%v", tt.Texts())
	}

	listRect, ok := tt.Find("Review card list")
	if !ok {
		t.Fatal("Review card list not found")
	}
	cards := st.WorktreeCards()
	if len(cards) < 2 {
		t.Fatalf("expected at least 2 worktree cards, got %d", len(cards))
	}
	var prevRect ui.Rect
	for i, c := range cards {
		rect, found := tt.Find("Diff card " + c.Path)
		if !found {
			t.Fatalf("missing flat diff section for %s", c.Path)
		}
		if rect.X != listRect.X || rect.W != listRect.W {
			t.Fatalf("diff section %s should span full list width without card inset: card=%+v list=%+v", c.Path, rect, listRect)
		}
		if i > 0 {
			if gap := rect.Y - (prevRect.Y + prevRect.H); gap < -0.5 || gap > 0.5 {
				t.Fatalf("diff sections should stack flush with hairline divider (zero gap), got gap=%v between %s and %s",
					gap, cards[i-1].Path, c.Path)
			}
		}
		prevRect = rect
	}

	bodyRect, ok := tt.Find("Diff body src/theme.go")
	if !ok || bodyRect.H <= 0 || bodyRect.W <= 0 {
		t.Fatalf("expected expanded editor.DiffView for src/theme.go, got rect=%+v ok=%v", bodyRect, ok)
	}

	if _, expanded := tt.Find("Diff body go.sum"); expanded {
		t.Fatal("go.sum should start auto-collapsed")
	}
	if _, expanded := tt.Find("Card notice logo.png"); expanded {
		t.Fatal("logo.png should start auto-collapsed")
	}

	if err := tt.Click("Toggle go.sum"); err != nil {
		t.Fatalf("click Toggle go.sum: %v", err)
	}
	if _, ok := tt.Find("Diff body go.sum"); !ok {
		t.Fatal("expected go.sum DiffView after expanding")
	}
	if err := tt.Click("Toggle logo.png"); err != nil {
		t.Fatalf("click Toggle logo.png: %v", err)
	}
	if !tt.HasText("Binary file; open it in an external editor") {
		t.Fatalf("expected binary file notice for logo.png; texts=%v", tt.Texts())
	}

	if err := tt.Click("Toggle word wrap"); err != nil {
		t.Fatalf("click Toggle word wrap: %v", err)
	}
	if !st.WrapLines() {
		t.Fatal("expected WrapLines() == true after toggle")
	}
	if err := tt.Click("Refresh changes"); err != nil {
		t.Fatalf("click Refresh changes: %v", err)
	}
	if err := tt.Click("Copy path src/theme.go"); err != nil {
		t.Fatalf("click Copy path: %v", err)
	}
	if err := tt.Click("Open file src/theme.go"); err != nil {
		t.Fatalf("click Open file: %v", err)
	}
	if err := tt.Click("Toggle collapse all"); err != nil {
		t.Fatalf("click Toggle collapse all: %v", err)
	}
	if _, ok := tt.Find("Diff body src/theme.go"); ok {
		t.Fatal("expected all cards collapsed after Toggle collapse all")
	}
	if err := tt.Click("Close Git Review"); err != nil {
		t.Fatalf("click Close Git Review: %v", err)
	}

	if len(refreshedModes) != 1 || refreshedModes[0] != ViewWorktreeTruth {
		t.Fatalf("refreshedModes = %v, want [worktree_truth]", refreshedModes)
	}
	if copied != "src/theme.go" || opened != "src/theme.go" || !closed {
		t.Fatalf("callbacks copied=%q opened=%q closed=%v", copied, opened, closed)
	}

	st.SetComparisonMode(CompareMergeBase, "main")
	st.SetToolChanges([]domain.ToolChange{{Path: "omitted.go", Truncated: true}})
	tt.Frame()
	if err := tt.Click("Review scope selector"); err != nil {
		t.Fatalf("open scope selector for HEAD switch: %v", err)
	}
	if err := tt.Click("Worktree Truth"); err != nil {
		t.Fatalf("click Worktree Truth option: %v", err)
	}
	if st.ComparisonMode() != CompareHead {
		t.Fatalf("ComparisonMode = %q, want head", st.ComparisonMode())
	}
	if len(refreshedModes) != 2 || refreshedModes[1] != ViewWorktreeTruth {
		t.Fatalf("expected immediate refresh on scope switch, got refreshedModes=%v", refreshedModes)
	}
	if err := tt.Click("Review scope selector"); err != nil {
		t.Fatalf("open scope selector for Tool Edits: %v", err)
	}
	if err := tt.Click("Tool Claimed Edits"); err != nil {
		t.Fatalf("click Tool Claimed Edits option: %v", err)
	}
	if !strings.Contains(st.ToolSessionLabel(), "Some tool changes or diff lines were omitted") {
		t.Fatalf("ToolSessionLabel = %q, expected omitted warning", st.ToolSessionLabel())
	}

	assertReactiveClean(t, tt)
}

func TestScopeDropdownBranchDiffAndTargetOrdering(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"config", "user.email", "test@neowarp.dev"},
		{"config", "user.name", "NeoWarp Test"},
		{"config", "commit.gpgsign", "false"},
		{"config", "core.autocrlf", "false"},
	} {
		runGitForReviewTest(t, root, args...)
	}

	writeFile := func(rel, content string) {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	writeFile("base.go", "package demo\nconst v = 1\n")
	runGitForReviewTest(t, root, "add", ".")
	runGitForReviewTest(t, root, "commit", "-m", "init")

	runGitForReviewTest(t, root, "checkout", "-b", "feature/branch-diff")
	writeFile("branch_only.go", "package demo\nconst feat = true\n")
	runGitForReviewTest(t, root, "add", ".")
	runGitForReviewTest(t, root, "commit", "-m", "feature commit")

	svc := git.NewLocalService()
	st := NewPanelState(root, campbellTokens(), git.DefaultSizeLimits())
	snap := FetchWorktreeSnapshot(ctx, root, CompareHead, "", svc)
	if !snap.HasBranches || !st.ApplyWorktreeSnapshot(snap) {
		t.Fatalf("expected initial snapshot with branches to apply: %+v", snap)
	}
	if len(st.WorktreeCards()) != 0 {
		t.Fatalf("expected clean working tree on feature branch, got %d cards", len(st.WorktreeCards()))
	}

	targets := st.BranchDiffTargets()
	if len(targets) == 0 || targets[0].Ref != "main" || targets[0].Kind != BranchTargetDefault {
		t.Fatalf("BranchDiffTargets = %+v, want main (default) first", targets)
	}

	tt := ui.NewTester(func() {
		Panel(PanelProps{
			State:    st,
			Embedded: true,
			OnRefresh: func(mode ViewMode) {
				if mode != ViewWorktreeTruth {
					return
				}
				next := FetchWorktreeSnapshot(ctx, root, st.ComparisonMode(), st.BaseRef(), svc)
				st.ApplyWorktreeSnapshot(next)
			},
		})
	}, 420, 560)
	tt.Frame()

	if err := tt.Click("Review scope selector"); err != nil {
		t.Fatalf("open scope selector: %v", err)
	}
	if err := tt.Click("Compare branch main"); err != nil {
		t.Fatalf("click Compare branch main: %v", err)
	}
	if st.ComparisonMode() != CompareMergeBase || st.BaseRef() != "main" {
		t.Fatalf("comparison = (%q, %q), want (merge_base, main)", st.ComparisonMode(), st.BaseRef())
	}
	if !tt.HasText("Branch \u00b7 main") {
		t.Fatalf("expected trigger label 'Branch · main'; texts=%v", tt.Texts())
	}
	if !tt.HasText("branch_only.go") {
		t.Fatalf("expected branch diff to show committed branch_only.go; texts=%v", tt.Texts())
	}

	staleHead := FetchWorktreeSnapshot(ctx, root, CompareHead, "", svc)
	if st.ApplyWorktreeSnapshot(staleHead) {
		t.Fatal("stale CompareHead snapshot must be rejected while in CompareMergeBase")
	}

	st.SetRepoStatus(workspace.RepoStatus{Branch: "main", Upstream: "origin/main"})
	st.SetBranches([]string{"main", "dev"}, "main")
	mainTargets := st.BranchDiffTargets()
	if len(mainTargets) != 2 || mainTargets[0].Ref != "origin/main" || mainTargets[0].Kind != BranchTargetUpstream || mainTargets[1].Ref != "dev" {
		t.Fatalf("on-main BranchDiffTargets = %+v, want [origin/main(upstream), dev(local)]", mainTargets)
	}

	assertReactiveClean(t, tt)
}

type fakeSubdirGitService struct {
	topRoot string
	status  workspace.RepoStatus
	diffs   []workspace.FileDiff
	err     error
}

func (f *fakeSubdirGitService) ResolveRepoRoot(_ context.Context, _ string) (string, error) {
	return f.topRoot, f.err
}

func (f *fakeSubdirGitService) Status(_ context.Context, _ string) (workspace.RepoStatus, error) {
	if f.err != nil {
		return workspace.RepoStatus{}, f.err
	}
	return f.status, nil
}

func (f *fakeSubdirGitService) DiffWorktree(_ context.Context, _ string) ([]workspace.FileDiff, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.diffs, nil
}

func (f *fakeSubdirGitService) MergeBase(_ context.Context, _, _ string) (string, error) {
	return "", nil
}

func (f *fakeSubdirGitService) DiffMergeBase(_ context.Context, _, _ string) ([]workspace.FileDiff, error) {
	return f.diffs, f.err
}

func (f *fakeSubdirGitService) ShowBlob(_ context.Context, _, _ string) ([]byte, error) {
	return nil, nil
}

func TestFetchAndApplyWorktreeSnapshotResolvesSubdirTopLevel(t *testing.T) {
	const subdir = "/workspace/repo/desktop/sub"
	const topRoot = "/workspace/repo"
	svc := &fakeSubdirGitService{
		topRoot: topRoot,
		status: workspace.RepoStatus{
			Branch:  "main",
			Entries: []workspace.StatusEntry{{Path: "desktop/sub/a.go", Worktree: 'M'}},
		},
		diffs: []workspace.FileDiff{{
			Path:      "desktop/sub/a.go",
			Additions: 1,
			Patch:     "--- a/desktop/sub/a.go\n+++ b/desktop/sub/a.go\n@@ -1 +1,2 @@\n a\n+b\n",
		}},
	}

	st := NewPanelState(subdir, campbellTokens(), git.DefaultSizeLimits())
	if got := st.EffectiveRepoRoot(); got != subdir {
		t.Fatalf("initial EffectiveRepoRoot() = %q, want %q", got, subdir)
	}

	statusSnap := FetchWorktreeStatusOnly(context.Background(), subdir, svc)
	if statusSnap.ResolvedRoot != topRoot {
		t.Fatalf("FetchWorktreeStatusOnly ResolvedRoot = %q, want %q", statusSnap.ResolvedRoot, topRoot)
	}
	if !st.ApplyWorktreeSnapshot(statusSnap) {
		t.Fatal("expected status snapshot to apply")
	}
	if st.RepoRoot() != subdir {
		t.Fatalf("RepoRoot() mutated to %q, want %q", st.RepoRoot(), subdir)
	}
	if st.EffectiveRepoRoot() != topRoot {
		t.Fatalf("EffectiveRepoRoot() = %q, want %q", st.EffectiveRepoRoot(), topRoot)
	}

	fullSnap := FetchWorktreeSnapshot(context.Background(), subdir, CompareHead, "", svc)
	if fullSnap.ResolvedRoot != topRoot {
		t.Fatalf("FetchWorktreeSnapshot ResolvedRoot = %q, want %q", fullSnap.ResolvedRoot, topRoot)
	}
	if !st.ApplyWorktreeSnapshot(fullSnap) {
		t.Fatal("expected full snapshot to apply")
	}
	if st.EffectiveRepoRoot() != topRoot {
		t.Fatalf("EffectiveRepoRoot() after full snapshot = %q, want %q", st.EffectiveRepoRoot(), topRoot)
	}

	st.SetRepoRoot("/workspace/other")
	if st.EffectiveRepoRoot() != "/workspace/other" {
		t.Fatalf("EffectiveRepoRoot() after SetRepoRoot = %q, want /workspace/other", st.EffectiveRepoRoot())
	}

	st.SetRepoRoot(subdir)
	if err := st.LoadWorktree(context.Background(), svc); err != nil {
		t.Fatalf("LoadWorktree: %v", err)
	}
	if st.EffectiveRepoRoot() != topRoot {
		t.Fatalf("EffectiveRepoRoot() after LoadWorktree = %q, want %q", st.EffectiveRepoRoot(), topRoot)
	}
}

type fakeSplitErrGitService struct {
	topRoot   string
	status    workspace.RepoStatus
	diffs     []workspace.FileDiff
	statusErr error
	diffErr   error
}

func (f *fakeSplitErrGitService) ResolveRepoRoot(_ context.Context, _ string) (string, error) {
	return f.topRoot, nil
}

func (f *fakeSplitErrGitService) Status(_ context.Context, _ string) (workspace.RepoStatus, error) {
	if f.statusErr != nil {
		return workspace.RepoStatus{}, f.statusErr
	}
	return f.status, nil
}

func (f *fakeSplitErrGitService) DiffWorktree(_ context.Context, _ string) ([]workspace.FileDiff, error) {
	if f.diffErr != nil {
		return nil, f.diffErr
	}
	return f.diffs, nil
}

func (f *fakeSplitErrGitService) MergeBase(_ context.Context, _, _ string) (string, error) {
	return "", nil
}

func (f *fakeSplitErrGitService) DiffMergeBase(_ context.Context, _, _ string) ([]workspace.FileDiff, error) {
	if f.diffErr != nil {
		return nil, f.diffErr
	}
	return f.diffs, nil
}

func (f *fakeSplitErrGitService) ShowBlob(_ context.Context, _, _ string) ([]byte, error) {
	return nil, nil
}

func TestApplyWorktreeSnapshotStatusOnlyClearsStaleCardsOnCleanOrChangedEntries(t *testing.T) {
	const root = "/workspace/repo"
	st := NewPanelState(root, campbellTokens(), git.DefaultSizeLimits())
	dirtyStatus := workspace.RepoStatus{
		Branch: "main",
		Entries: []workspace.StatusEntry{
			{Path: "a.go", Worktree: 'M'},
			{Path: "b.go", Worktree: 'M'},
		},
	}
	dirtyDiffs := []workspace.FileDiff{
		{Path: "a.go", Additions: 30, Deletions: 10, Patch: "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"},
		{Path: "b.go", Additions: 20, Deletions: 10, Patch: "--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-old\n+new\n"},
	}

	if !st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, Status: dirtyStatus, Diffs: dirtyDiffs}) {
		t.Fatal("expected initial full snapshot to apply")
	}
	if count, add, del := st.ActiveTotals(); count != 2 || add != 50 || del != 20 {
		t.Fatalf("initial totals = (%d, %d, %d), want (2, 50, 20)", count, add, del)
	}

	if st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, Status: dirtyStatus, StatusOnly: true}) {
		t.Fatal("identical status-only snapshot should be a no-op")
	}
	if count, add, del := st.ActiveTotals(); count != 2 || add != 50 || del != 20 {
		t.Fatalf("unchanged status-only mutated totals = (%d, %d, %d)", count, add, del)
	}

	changedStatus := workspace.RepoStatus{
		Branch:  "main",
		Entries: []workspace.StatusEntry{{Path: "c.go", Worktree: 'M'}},
	}
	revBefore := st.revision.Peek()
	if !st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, Status: changedStatus, StatusOnly: true}) {
		t.Fatal("status-only snapshot with changed entries should apply")
	}
	if len(st.WorktreeCards()) != 0 || len(st.worktree.lastDiffs) != 0 {
		t.Fatalf("changed status-only left stale cards=%d lastDiffs=%d", len(st.WorktreeCards()), len(st.worktree.lastDiffs))
	}
	if st.revision.Peek() <= revBefore {
		t.Fatal("expected revision bump when stale cards cleared")
	}

	newDiffs := []workspace.FileDiff{
		{Path: "c.go", Additions: 5, Deletions: 1, Patch: "--- a/c.go\n+++ b/c.go\n@@ -1 +1 @@\n-x\n+y\n"},
	}
	if !st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, Status: changedStatus, Diffs: newDiffs}) {
		t.Fatal("full snapshot after status-only must not be skipped")
	}
	if count, add, del := st.ActiveTotals(); count != 1 || add != 5 || del != 1 {
		t.Fatalf("repopulated totals = (%d, %d, %d), want (1, 5, 1)", count, add, del)
	}

	cleanStatus := workspace.RepoStatus{Branch: "main"}
	if !st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, Status: cleanStatus, StatusOnly: true}) {
		t.Fatal("clean status-only snapshot should apply")
	}
	if len(st.WorktreeCards()) != 0 || len(st.worktree.lastDiffs) != 0 {
		t.Fatalf("clean status-only left stale cards=%d lastDiffs=%d", len(st.WorktreeCards()), len(st.worktree.lastDiffs))
	}
	if count, add, del := st.ActiveTotals(); count != 0 || add != 0 || del != 0 {
		t.Fatalf("clean totals = (%d, %d, %d), want (0, 0, 0)", count, add, del)
	}
	if st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, Status: cleanStatus, StatusOnly: true}) {
		t.Fatal("repeated clean status-only snapshot should be a no-op")
	}

	revBeforeDirty := st.revision.Peek()
	if !st.ApplyWorktreeSnapshot(WorktreeSnapshot{
		RepoRoot:   root,
		Status:     changedStatus,
		Stats:      git.WorktreeDiffStats{Files: 1, Additions: 4, Deletions: 1},
		HasStats:   true,
		StatusOnly: true,
	}) {
		t.Fatal("clean-to-dirty status-only snapshot should apply")
	}
	if st.revision.Peek() <= revBeforeDirty {
		t.Fatal("expected revision bump on clean-to-dirty status-only transition")
	}
}

func TestLoadWorktreeClearsStaleStateOnErrorAndSyncsAppliedMetadata(t *testing.T) {
	const root = "/workspace/repo"
	svc := &fakeSplitErrGitService{
		topRoot: root,
		status: workspace.RepoStatus{
			Branch:  "main",
			Entries: []workspace.StatusEntry{{Path: "a.go", Worktree: 'M'}},
		},
		diffs: []workspace.FileDiff{{
			Path:      "a.go",
			Additions: 4,
			Deletions: 2,
			Patch:     "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n",
		}},
	}
	st := NewPanelState(root, campbellTokens(), git.DefaultSizeLimits())
	if err := st.LoadWorktree(context.Background(), svc); err != nil {
		t.Fatalf("LoadWorktree: %v", err)
	}
	if !st.worktree.hasApplied || st.worktree.lastStatusOnly || len(st.worktree.lastDiffs) != 1 {
		t.Fatalf("LoadWorktree metadata = hasApplied:%v lastStatusOnly:%v lastDiffs:%d",
			st.worktree.hasApplied, st.worktree.lastStatusOnly, len(st.worktree.lastDiffs))
	}
	if st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, ResolvedRoot: root, Status: svc.status, Diffs: svc.diffs}) {
		t.Fatal("identical ApplyWorktreeSnapshot after LoadWorktree should be a no-op")
	}

	svc.statusErr = errors.New("not a git repository")
	if err := st.LoadWorktree(context.Background(), svc); err == nil {
		t.Fatal("expected status error")
	}
	if len(st.WorktreeCards()) != 0 || len(st.worktree.lastDiffs) != 0 ||
		st.RepoStatus().Branch != "" || len(st.RepoStatus().Entries) != 0 ||
		st.worktree.resolvedRoot != "" || !strings.Contains(st.worktree.errMsg, "not a git repository") {
		t.Fatalf("status error left stale state: cards=%d diffs=%d status=%+v resolved=%q err=%q",
			len(st.WorktreeCards()), len(st.worktree.lastDiffs), st.RepoStatus(), st.worktree.resolvedRoot, st.worktree.errMsg)
	}

	svc.statusErr = nil
	if err := st.LoadWorktree(context.Background(), svc); err != nil {
		t.Fatalf("LoadWorktree recovery: %v", err)
	}
	svc.diffErr = errors.New("diff failed")
	if err := st.LoadWorktree(context.Background(), svc); err == nil {
		t.Fatal("expected diff error")
	}
	if len(st.WorktreeCards()) != 0 || len(st.worktree.lastDiffs) != 0 ||
		st.RepoStatus().Branch != "" || len(st.RepoStatus().Entries) != 0 ||
		st.worktree.resolvedRoot != "" || !strings.Contains(st.worktree.errMsg, "diff failed") {
		t.Fatalf("diff error left stale state: cards=%d diffs=%d status=%+v resolved=%q err=%q",
			len(st.WorktreeCards()), len(st.worktree.lastDiffs), st.RepoStatus(), st.worktree.resolvedRoot, st.worktree.errMsg)
	}
}

type fakeStatsGitService struct {
	topRoot       string
	status        workspace.RepoStatus
	stats         git.WorktreeDiffStats
	diffs         []workspace.FileDiff
	statsCalls    int
	fullDiffCalls int
}

func (f *fakeStatsGitService) ResolveRepoRoot(_ context.Context, _ string) (string, error) {
	return f.topRoot, nil
}

func (f *fakeStatsGitService) Status(_ context.Context, _ string) (workspace.RepoStatus, error) {
	return f.status, nil
}

func (f *fakeStatsGitService) DiffWorktree(_ context.Context, _ string) ([]workspace.FileDiff, error) {
	f.fullDiffCalls++
	return f.diffs, nil
}

func (f *fakeStatsGitService) DiffMergeBase(_ context.Context, _, _ string) ([]workspace.FileDiff, error) {
	f.fullDiffCalls++
	return f.diffs, nil
}

func (f *fakeStatsGitService) ShowBlob(_ context.Context, _, _ string) ([]byte, error) {
	return nil, nil
}

func (f *fakeStatsGitService) DiffWorktreeStats(
	_ context.Context,
	_ string,
	_ workspace.RepoStatus,
) (git.WorktreeDiffStats, error) {
	f.statsCalls++
	return f.stats, nil
}

func (f *fakeStatsGitService) DiffMergeBaseStats(
	_ context.Context,
	_, _ string,
	_ workspace.RepoStatus,
) (git.WorktreeDiffStats, error) {
	f.statsCalls++
	return f.stats, nil
}

func TestFetchAndApplyWorktreeSummaryUpdatesStatsWithoutFullDiff(t *testing.T) {
	const root = "/workspace/repo"
	svc := &fakeStatsGitService{
		topRoot: root,
		status: workspace.RepoStatus{
			Branch:  "main",
			Entries: []workspace.StatusEntry{{Path: "a.go", Worktree: 'M'}},
		},
		stats: git.WorktreeDiffStats{Files: 1, Additions: 10, Deletions: 2},
		diffs: []workspace.FileDiff{{
			Path:      "a.go",
			Additions: 10,
			Deletions: 2,
			Patch:     "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n",
		}},
	}

	st := NewPanelState(root, campbellTokens(), git.DefaultSizeLimits())
	snap1 := FetchWorktreeSummary(context.Background(), root, CompareHead, "", svc)
	if !snap1.StatusOnly || !snap1.HasStats || snap1.Stats != svc.stats {
		t.Fatalf("snap1 = %+v, want StatusOnly+HasStats=%+v", snap1, svc.stats)
	}
	if svc.statsCalls != 1 || svc.fullDiffCalls != 0 {
		t.Fatalf("FetchWorktreeSummary calls = stats:%d full:%d, want 1/0", svc.statsCalls, svc.fullDiffCalls)
	}
	if !st.ApplyWorktreeSnapshot(snap1) {
		t.Fatal("expected initial summary snapshot to apply")
	}
	if len(st.WorktreeCards()) != 0 {
		t.Fatalf("summary snapshot should not build cards, got %d", len(st.WorktreeCards()))
	}
	if files, add, del := st.WorktreeSummary(); files != 1 || add != 10 || del != 2 {
		t.Fatalf("WorktreeSummary() = (%d, %d, %d), want (1, 10, 2)", files, add, del)
	}
	if st.ApplyWorktreeSnapshot(snap1) {
		t.Fatal("identical summary snapshot should be a no-op")
	}

	fullSnap := FetchWorktreeSnapshot(context.Background(), root, CompareHead, "", svc)
	if !st.ApplyWorktreeSnapshot(fullSnap) {
		t.Fatal("full snapshot after summary must apply")
	}
	if len(st.WorktreeCards()) != 1 {
		t.Fatalf("WorktreeCards = %d, want 1", len(st.WorktreeCards()))
	}

	svc.stats = git.WorktreeDiffStats{Files: 1, Additions: 18, Deletions: 5}
	snap2 := FetchWorktreeSummary(context.Background(), root, CompareHead, "", svc)
	if !st.ApplyWorktreeSnapshot(snap2) {
		t.Fatal("summary snapshot with changed line stats on same file must apply")
	}
	if len(st.WorktreeCards()) != 0 {
		t.Fatalf("stale cards should clear when line stats change, got %d", len(st.WorktreeCards()))
	}
	if files, add, del := st.WorktreeSummary(); files != 1 || add != 18 || del != 5 {
		t.Fatalf("updated WorktreeSummary() = (%d, %d, %d), want (1, 18, 5)", files, add, del)
	}

	svc.status = workspace.RepoStatus{Branch: "feature"}
	svc.stats = git.WorktreeDiffStats{Files: 2, Additions: 30, Deletions: 4}
	svc.diffs = []workspace.FileDiff{
		{Path: "x.go", Additions: 20, Deletions: 1, Patch: "--- a/x.go\n+++ b/x.go\n@@ -1 +1 @@\n-a\n+b\n"},
		{Path: "y.go", Additions: 10, Deletions: 3, Patch: "--- a/y.go\n+++ b/y.go\n@@ -1 +1 @@\n-c\n+d\n"},
	}
	st.SetComparisonMode(CompareMergeBase, "main")
	mbFull := FetchWorktreeSnapshot(context.Background(), root, CompareMergeBase, "main", svc)
	if !st.ApplyWorktreeSnapshot(mbFull) {
		t.Fatal("expected merge-base full snapshot to apply")
	}
	mbSum := FetchWorktreeSummary(context.Background(), root, CompareMergeBase, "main", svc)
	if st.ApplyWorktreeSnapshot(mbSum) {
		t.Fatal("unchanged merge-base summary on clean worktree should be a no-op")
	}
	if len(st.WorktreeCards()) != 2 {
		t.Fatalf("merge-base cards should stay intact on unchanged summary, got %d", len(st.WorktreeCards()))
	}
	if files, add, del := st.WorktreeSummary(); files != 2 || add != 30 || del != 4 {
		t.Fatalf("merge-base WorktreeSummary() = (%d, %d, %d), want (2, 30, 4)", files, add, del)
	}
}

func TestReleaseDiffBuffersPreservesSummaryAndAllowsReload(t *testing.T) {
	const root = "/workspace/reclaim-repo"
	status := workspace.RepoStatus{
		Branch:  "main",
		Entries: []workspace.StatusEntry{{Path: "a.go", Worktree: 'M'}},
	}
	diffs := []workspace.FileDiff{{
		Path:      "a.go",
		Additions: 12,
		Deletions: 3,
		Patch:     "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n",
	}}
	st := NewPanelState(root, campbellTokens(), git.DefaultSizeLimits())
	if !st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, ResolvedRoot: root, Status: status, Diffs: diffs}) {
		t.Fatal("initial full snapshot did not apply")
	}
	if len(st.WorktreeCards()) != 1 || st.CardDiffState(ViewWorktreeTruth, "wt:a.go") == nil {
		t.Fatalf("expected populated diff card before release, got %d", len(st.WorktreeCards()))
	}

	st.ReleaseDiffBuffers()
	if len(st.WorktreeCards()) != 0 {
		t.Fatalf("WorktreeCards after ReleaseDiffBuffers = %d, want 0", len(st.WorktreeCards()))
	}
	if files, add, del := st.WorktreeSummary(); files != 1 || add != 12 || del != 3 {
		t.Fatalf("WorktreeSummary after ReleaseDiffBuffers = (%d, %d, %d), want (1, 12, 3)", files, add, del)
	}
	if !st.ApplyWorktreeSnapshot(WorktreeSnapshot{RepoRoot: root, ResolvedRoot: root, Status: status, Diffs: diffs}) {
		t.Fatal("full snapshot reload after ReleaseDiffBuffers must rebuild cards")
	}
	if len(st.WorktreeCards()) != 1 {
		t.Fatalf("WorktreeCards after reload = %d, want 1", len(st.WorktreeCards()))
	}
}

func TestToolChangesReuseDiffStateAndReleaseWithSummary(t *testing.T) {
	st := NewPanelState("/workspace/repo", campbellTokens(), git.DefaultSizeLimits())
	st.SetViewMode(ViewToolClaimedEdits)

	first := []domain.ToolChange{
		{Path: ".work/note.md", Diff: "-a\n+b\n", Additions: 1, Deletions: 1},
		{Path: "AGENTS.md", Diff: "-x\n+y\n", Additions: 1, Deletions: 1},
	}
	st.SetToolChanges(first)
	cards1 := st.ToolCards()
	if len(cards1) != 2 || st.ToolSummaryCount() != 2 {
		t.Fatalf("initial tool cards=%d summary=%d, want 2/2", len(cards1), st.ToolSummaryCount())
	}
	ds0 := st.CardDiffState(ViewToolClaimedEdits, cards1[0].ID)
	revAfterFirst := st.revision.Peek()

	st.SetToolChanges(first)
	if st.revision.Peek() != revAfterFirst {
		t.Fatal("identical SetToolChanges must be a zero-bump no-op")
	}

	st.ToggleCard(cards1[0].ID)
	updated := append(append([]domain.ToolChange(nil), first...), domain.ToolChange{
		Path: "scratch.txt", Diff: "+hello\n", Additions: 1,
	})
	st.SetToolChanges(updated)
	cards2 := st.ToolCards()
	if len(cards2) != 3 || st.CardDiffState(ViewToolClaimedEdits, cards2[0].ID) != ds0 {
		t.Fatal("unchanged tool file must reuse existing DiffState")
	}
	if cards2[0].Expanded != !cards1[0].Expanded {
		t.Fatal("reused tool card must preserve user toggle state")
	}

	st.ReleaseDiffBuffers()
	if len(st.ToolCards()) != 0 || st.ToolSummaryCount() != 3 {
		t.Fatalf("after ReleaseDiffBuffers: cards=%d summary=%d, want 0/3", len(st.ToolCards()), st.ToolSummaryCount())
	}

	st.SetToolSummaryCount(5)
	if len(st.ToolCards()) != 0 || st.ToolSummaryCount() != 5 {
		t.Fatalf("SetToolSummaryCount(5): cards=%d summary=%d, want 0/5", len(st.ToolCards()), st.ToolSummaryCount())
	}
}

func TestWorktreeDiffLazyMaterializeAndReuseUnchanged(t *testing.T) {
	lim := git.DefaultSizeLimits()
	lim.AutoCollapseLines = 3
	st := NewPanelState("/workspace/repo", campbellTokens(), lim)

	small := workspace.FileDiff{
		Path:      "small.go",
		Additions: 1,
		Deletions: 1,
		Patch:     "--- a/small.go\n+++ b/small.go\n@@ -1,2 +1,2 @@\n-a\n+b\n",
	}
	large := workspace.FileDiff{
		Path:      "large.go",
		Additions: 4,
		Deletions: 4,
		Patch:     "--- a/large.go\n+++ b/large.go\n@@ -1,4 +1,4 @@\n-1\n-2\n-3\n-4\n+a\n+b\n+c\n+d\n",
	}

	st.SetWorktreeDiffs([]workspace.FileDiff{small, large})
	if st.worktree.cards[0].diffState == nil {
		t.Fatal("expanded worktree card should materialize DiffState eagerly")
	}
	if st.worktree.cards[1].diffState != nil {
		t.Fatal("auto-collapsed worktree card should defer DiffState until expanded or queried")
	}

	smallDS := st.CardDiffState(ViewWorktreeTruth, "wt:small.go")
	largeModified := large
	largeModified.Patch += "+e\n"
	largeModified.Additions = 5
	st.SetWorktreeDiffs([]workspace.FileDiff{small, largeModified})
	if st.CardDiffState(ViewWorktreeTruth, "wt:small.go") != smallDS {
		t.Fatal("unchanged worktree card must reuse existing DiffState pointer")
	}
	if st.worktree.cards[1].diffState != nil {
		t.Fatal("modified auto-collapsed card should remain lazy until expanded")
	}
	if !st.ToggleCard("wt:large.go") {
		t.Fatal("expected ToggleCard to expand auto-collapsed card")
	}
	if st.worktree.cards[1].diffState == nil {
		t.Fatal("expanding auto-collapsed card must materialize DiffState")
	}

	st.SetCardExpanded("wt:large.go", false)
	st.SetToolChanges([]domain.ToolChange{{
		Path:      "tool.go",
		Additions: 1,
		Deletions: 1,
		Diff:      "--- a/tool.go\n+++ b/tool.go\n@@ -1,2 +1,2 @@\n-old\n+new\n",
	}})
	st.SetViewMode(ViewToolClaimedEdits)
	st.SetCardExpanded(st.toolEdits.cards[0].id, false)
	st.TrimIdleDiffs()
	if st.worktree.cards[0].diffState == nil {
		t.Fatal("TrimIdleDiffs must keep DiffState on expanded worktree card")
	}
	if st.worktree.cards[1].diffState != nil {
		t.Fatal("TrimIdleDiffs must release DiffState on collapsed worktree card")
	}
	if st.toolEdits.cards[0].diffState != nil {
		t.Fatal("TrimIdleDiffs must release DiffState on collapsed tool card")
	}
	st.SetViewMode(ViewWorktreeTruth)
	if !st.ToggleCard("wt:large.go") || st.worktree.cards[1].diffState == nil {
		t.Fatal("re-expanding trimmed card must lazily rebuild DiffState")
	}
}

func TestFocusFileMatchesWorktreeAndFallsBackToToolChanges(t *testing.T) {
	st := NewPanelState(`D:\dev\NeoWarp`, campbellTokens(), git.DefaultSizeLimits())
	st.SetWorktreeDiffs([]workspace.FileDiff{{
		Path:      "desktop/workbench.go",
		Additions: 2,
		Deletions: 1,
		Patch:     "--- a/desktop/workbench.go\n+++ b/desktop/workbench.go\n@@ -1,2 +1,3 @@\n-a\n+b\n+c\n",
	}})
	st.SetCardExpanded("wt:desktop/workbench.go", false)
	st.SetToolChanges([]domain.ToolChange{{
		Path:      "desktop/factory/sidebar.go",
		Additions: 1,
		Deletions: 1,
		Diff:      "--- a/desktop/factory/sidebar.go\n+++ b/desktop/factory/sidebar.go\n@@ -1,2 +1,2 @@\n-x\n+y\n",
	}})
	st.SetViewMode(ViewToolClaimedEdits)
	st.SetCardExpanded(st.toolEdits.cards[0].id, false)

	if !st.FocusFile(`D:\dev\NeoWarp\desktop\workbench.go`) {
		t.Fatal("expected FocusFile to match worktree file from Windows absolute path")
	}
	if st.ViewMode() != ViewWorktreeTruth || !st.WorktreeCards()[0].Expanded {
		t.Fatalf("expected ViewWorktreeTruth with expanded card, mode=%q cards=%+v", st.ViewMode(), st.WorktreeCards())
	}

	if !st.FocusFile("D:/dev/NeoWarp/desktop/factory/sidebar.go") {
		t.Fatal("expected FocusFile to fall back to tool changes when worktree has no match")
	}
	if st.ViewMode() != ViewToolClaimedEdits || !st.ToolCards()[0].Expanded {
		t.Fatalf("expected ViewToolClaimedEdits with expanded card, mode=%q cards=%+v", st.ViewMode(), st.ToolCards())
	}
}
