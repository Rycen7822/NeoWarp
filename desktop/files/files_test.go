package files

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testTokens() kit.Tokens {
	return kit.TokensFromTheme(theme.Campbell(), config.FontSpec{}, config.FontSpec{})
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

func TestNoHardcodedHexColorsInFilesSource(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir files: %v", err)
	}
	hexLiteral := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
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
		if strings.Contains(src, "s.RGB(") || strings.Contains(src, "style.RGB(") ||
			strings.Contains(src, "theme.RGB(") || strings.Contains(src, ".Hex(") {
			t.Errorf("%s contains hardcoded RGB/Hex color constructor", name)
		}
		if match := hexLiteral.FindString(src); match != "" {
			t.Errorf("%s contains hardcoded hex color literal %q", name, match)
		}
	}
	if checked == 0 {
		t.Fatal("checked zero source files")
	}
}

func TestCategoryMappingAndIconsLookup(t *testing.T) {
	cases := []struct {
		name  string
		isDir bool
		want  FileCategory
	}{
		{"src", true, CategoryFolder},
		{"main.go", false, CategoryCode},
		{"component.tsx", false, CategoryCode},
		{"photo.webp", false, CategoryImage},
		{"diagram.png", false, CategoryImage},
		{"pyproject.toml", false, CategoryConfig},
		{"settings.json", false, CategoryConfig},
		{"deploy.sh", false, CategoryScript},
		{"build.ps1", false, CategoryScript},
		{"server.log", false, CategoryLog},
		{"metrics.jsonl", false, CategoryLog},
		{"results.csv", false, CategoryTable},
		{"automation.db", false, CategoryTable},
		{"bundle.tar.gz", false, CategoryArchive},
		{"release.zip", false, CategoryArchive},
		{"README.md", false, CategoryText},
	}

	pal := theme.Campbell().Palette()
	for _, tc := range cases {
		got := ClassifyFile(tc.name, tc.isDir)
		if got != tc.want {
			t.Errorf("ClassifyFile(%q, %v) = %q, want %q", tc.name, tc.isDir, got, tc.want)
		}
		svg, ok := IconSVG(got, false)
		if !ok || svg == nil {
			t.Errorf("IconSVG(%q, false) did not resolve in icons.Lookup", got)
		}
		if tc.isDir {
			openSVG, openOK := IconSVG(got, true)
			if !openOK || openSVG == nil {
				t.Errorf("IconSVG(%q, true) did not resolve in icons.Lookup", got)
			}
		}
		col := CategoryColor(pal, got)
		if col.A == 0 {
			t.Errorf("CategoryColor(%q) returned transparent RGBA", got)
		}
	}
}

func TestVirtualized10000EntryTreeWindowingAndRender(t *testing.T) {
	const totalEntries = 10000
	nodes := make([]StaticNode, totalEntries)
	for i := range totalEntries {
		nodes[i] = StaticNode{
			Name: fmt.Sprintf("file_%05d.go", i),
			Size: int64(i * 10),
		}
	}

	model := NewTreeModel(TreeConfig{
		Host: workspace.Host{Kind: workspace.HostLocal, ID: "local"},
	})
	if err := model.LoadStaticNodes(`D:\dev\big-repo`, nodes); err != nil {
		t.Fatalf("LoadStaticNodes: %v", err)
	}
	if got := model.VisibleCount(); got != totalEntries {
		t.Fatalf("VisibleCount = %d, want %d", got, totalEntries)
	}

	topWin := model.VisibleWindow(0, 480, 24, 4)
	if topWin.Start != 0 || topWin.End != 24 || len(topWin.Rows) != 24 {
		t.Fatalf("top window = [%d,%d) len=%d, want [0,24) len=24", topWin.Start, topWin.End, len(topWin.Rows))
	}
	if topWin.TotalHeight != float32(totalEntries)*24 {
		t.Fatalf("TotalHeight = %v, want %v", topWin.TotalHeight, float32(totalEntries)*24)
	}

	midWin := model.VisibleWindow(5000*24, 480, 24, 4)
	if midWin.Start != 4996 || midWin.End != 5024 || len(midWin.Rows) != 28 {
		t.Fatalf("mid window = [%d,%d) len=%d, want [4996,5024) len=28", midWin.Start, midWin.End, len(midWin.Rows))
	}
	if midWin.OffsetY != float32(4996*24) {
		t.Fatalf("mid OffsetY = %v, want %v", midWin.OffsetY, float32(4996*24))
	}
	if midWin.Rows[0].Name != "file_04996.go" {
		t.Fatalf("mid first row = %q, want file_04996.go", midWin.Rows[0].Name)
	}

	botWin := model.VisibleWindow(9995*24, 480, 24, 4)
	if botWin.End != totalEntries || botWin.Start != 9991 {
		t.Fatalf("bottom window = [%d,%d), want [9991,10000)", botWin.Start, botWin.End)
	}

	var mountedCount atomic.Int64
	tokens := testTokens()
	uiTheme := theme.ToUIThemeWithRuler(tokens.Palette, tokens.Ruler)
	tt := ui.NewTester(func() {
		ui.Themed(uiTheme).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Panel(PanelProps{
				Tokens:    tokens,
				Model:     model,
				RowHeight: 24,
				Overscan:  4,
				OnRowMounted: func(_ VisibleRow) {
					mountedCount.Add(1)
				},
			})
		})
	}, 320, 480)
	defer tt.Close()

	assertReactiveClean(t, tt)

	if got := mountedCount.Load(); got <= 0 || got > 60 {
		t.Fatalf("mounted rows for 10,000-entry tree = %d, want bounded viewport slice in (0, 60]", got)
	}

	headerRect, found := tt.Find("Files header")
	if !found {
		t.Fatal("Files header not found in rendered tree")
	}
	if headerRect.H != 42 {
		t.Fatalf("Files header height = %v, want 42", headerRect.H)
	}
}

func TestOSC7CWDRootAndSelectionSyncLocalAndWSL(t *testing.T) {
	tmp := t.TempDir()
	subDir := filepath.Join(tmp, "pkg", "alpha")
	otherDir := t.TempDir()
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", subDir, err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "app.go"), []byte("package alpha\n"), 0o600); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(otherDir, "other.txt"), []byte("hi\n"), 0o600); err != nil {
		t.Fatalf("write other.txt: %v", err)
	}

	m := NewTreeModel(TreeConfig{
		Host: workspace.Host{Kind: workspace.HostLocal, ID: "local"},
	})
	defer m.Close()

	if err := m.SetRoot(context.Background(), tmp); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}

	res, err := m.SyncFromOSC7(context.Background(), terminal.OSC7Event{Path: subDir})
	if err != nil {
		t.Fatalf("SyncFromOSC7 inside: %v", err)
	}
	if res.Action != SyncSelected || res.SelectedPath != "pkg/alpha" {
		t.Fatalf("inside sync = %+v, want SyncSelected pkg/alpha", res)
	}
	if m.SelectedPath() != "pkg/alpha" {
		t.Fatalf("SelectedPath = %q, want pkg/alpha", m.SelectedPath())
	}

	res2, err := m.SyncFromOSC7(context.Background(), terminal.OSC7Event{Path: otherDir})
	if err != nil {
		t.Fatalf("SyncFromOSC7 outside: %v", err)
	}
	if res2.Action != SyncRerooted {
		t.Fatalf("outside sync action = %v, want SyncRerooted", res2.Action)
	}
	rows := m.VisibleRows()
	if len(rows) != 1 || rows[0].Name != "other.txt" {
		t.Fatalf("rows after reroot = %+v, want [other.txt]", rows)
	}

	wslTree := map[string][]DirEntry{
		"/home/dev/repo":     {{Name: "cmd", IsDir: true}, {Name: "README.md"}},
		"/home/dev/repo/cmd": {{Name: "neowarp", IsDir: true}},
	}
	wslModel := NewTreeModel(TreeConfig{
		Host: workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Reader: DirReaderFunc(func(_ context.Context, dir string) ([]DirEntry, error) {
			return wslTree[dir], nil
		}),
	})
	if err := wslModel.SetRoot(context.Background(), `\\wsl.localhost\Ubuntu\home\dev\repo`); err != nil {
		t.Fatalf("WSL SetRoot: %v", err)
	}
	if wslModel.Root() != "/home/dev/repo" {
		t.Fatalf("WSL Root = %q, want /home/dev/repo", wslModel.Root())
	}
	wslSync, err := wslModel.SyncFromOSC7(context.Background(), terminal.OSC7Event{
		Path: `\\?\UNC\wsl.localhost\Ubuntu\home\dev\repo\cmd\neowarp`,
	})
	if err != nil {
		t.Fatalf("WSL SyncFromOSC7: %v", err)
	}
	if wslSync.Action != SyncSelected || wslSync.SelectedPath != "cmd/neowarp" {
		t.Fatalf("WSL sync = %+v, want SyncSelected cmd/neowarp", wslSync)
	}
}

type fakeSubscription struct {
	mu      sync.Mutex
	events  chan struct{}
	pending workspace.FileChanges
	closed  atomic.Bool
}

func newFakeSubscription() *fakeSubscription {
	return &fakeSubscription{events: make(chan struct{}, 4)}
}

func (s *fakeSubscription) Push(ch workspace.FileChanges) {
	s.mu.Lock()
	s.pending.Full = s.pending.Full || ch.Full
	s.pending.GitChanged = s.pending.GitChanged || ch.GitChanged
	s.pending.Paths = append(s.pending.Paths, ch.Paths...)
	s.mu.Unlock()
	select {
	case s.events <- struct{}{}:
	default:
	}
}

func (s *fakeSubscription) Events() <-chan struct{} { return s.events }

func (s *fakeSubscription) TakeChanges() workspace.FileChanges {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.pending
	s.pending = workspace.FileChanges{}
	return out
}

func (s *fakeSubscription) Err() error { return nil }

func (s *fakeSubscription) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		close(s.events)
	}
	return nil
}

type fakeWatcher struct {
	mu    sync.Mutex
	roots []string
	subs  []*fakeSubscription
}

func (w *fakeWatcher) Watch(_ context.Context, root string, _ workspace.WatchScope) (workspace.Subscription, error) {
	sub := newFakeSubscription()
	w.mu.Lock()
	w.roots = append(w.roots, root)
	w.subs = append(w.subs, sub)
	w.mu.Unlock()
	return sub, nil
}

func TestIncrementalRefreshFromFileWatcherOnlyTouchesDirtyDirs(t *testing.T) {
	var readMu sync.Mutex
	readCounts := make(map[string]int)
	fsState := map[string][]DirEntry{
		"/repo":        {{Name: "src", IsDir: true}, {Name: "docs", IsDir: true}, {Name: "vendor", IsDir: true}},
		"/repo/src":    {{Name: "a.go"}},
		"/repo/docs":   {{Name: "guide.md"}},
		"/repo/vendor": {{Name: "huge.go"}},
	}

	watcher := &fakeWatcher{}
	changedCh := make(chan struct{}, 8)
	model := NewTreeModel(TreeConfig{
		Host: workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Reader: DirReaderFunc(func(_ context.Context, dir string) ([]DirEntry, error) {
			readMu.Lock()
			defer readMu.Unlock()
			readCounts[dir]++
			return append([]DirEntry(nil), fsState[dir]...), nil
		}),
		Watcher: watcher,
		OnChange: func() {
			select {
			case changedCh <- struct{}{}:
			default:
			}
		},
	})
	defer model.Close()

	if err := model.SetRoot(context.Background(), "/repo"); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	if err := model.SetExpanded(context.Background(), "src", true); err != nil {
		t.Fatalf("expand src: %v", err)
	}
	if err := model.SetExpanded(context.Background(), "docs", true); err != nil {
		t.Fatalf("expand docs: %v", err)
	}

	readMu.Lock()
	readCounts = make(map[string]int)
	fsState["/repo/src"] = append(fsState["/repo/src"], DirEntry{Name: "b.go"})
	readMu.Unlock()

	for len(changedCh) > 0 {
		<-changedCh
	}

	watcher.subs[0].Push(workspace.FileChanges{
		Paths: []string{"src/b.go", "vendor/ignored.go"},
	})

	select {
	case <-changedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for watcher incremental refresh")
	}

	readMu.Lock()
	srcReads := readCounts["/repo/src"]
	docsReads := readCounts["/repo/docs"]
	vendorReads := readCounts["/repo/vendor"]
	readMu.Unlock()

	if srcReads != 1 {
		t.Fatalf("src read count = %d, want 1", srcReads)
	}
	if docsReads != 0 {
		t.Fatalf("untouched docs read count = %d, want 0", docsReads)
	}
	if vendorReads != 0 {
		t.Fatalf("collapsed vendor read count = %d, want 0", vendorReads)
	}

	foundB := false
	for _, r := range model.VisibleRows() {
		if r.Path == "src/b.go" {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("expected src/b.go in visible rows after incremental refresh")
	}

	stats := model.Stats()
	if stats.IncrementalRefreshes != 1 || stats.FullRefreshes != 0 {
		t.Fatalf("stats = %+v, want 1 incremental / 0 full", stats)
	}

	if err := model.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !watcher.subs[0].closed.Load() {
		t.Fatal("expected Close() to close underlying FileWatcher subscription")
	}
}

type spyPathMapper struct {
	workspace.PathMapper
	clipboardCalls []string
}

func (s *spyPathMapper) ClipboardForm(p string) string {
	s.clipboardCalls = append(s.clipboardCalls, p)
	return s.PathMapper.ClipboardForm(p)
}

func TestCopyPathHonorsPathMapperClipboardForm(t *testing.T) {
	wslHost := workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}
	spy := &spyPathMapper{PathMapper: wspath.DefaultPathMapper(wslHost)}

	var copied []string
	m := NewTreeModel(TreeConfig{
		Host:   wslHost,
		Mapper: spy,
		OnCopy: func(text string) error {
			copied = append(copied, text)
			return nil
		},
	})
	if err := m.LoadStaticNodes(`\\wsl$\Ubuntu\home\me\proj`, []StaticNode{
		{Name: "src", IsDir: true, Expanded: true, Children: []StaticNode{{Name: "main.go"}}},
	}); err != nil {
		t.Fatalf("LoadStaticNodes: %v", err)
	}

	m.Select("src/main.go")
	got, err := m.CopySelectedPath()
	if err != nil {
		t.Fatalf("CopySelectedPath: %v", err)
	}
	if got != "/home/me/proj/src/main.go" {
		t.Fatalf("WSL CopySelectedPath = %q, want /home/me/proj/src/main.go", got)
	}
	if len(copied) != 1 || copied[0] != "/home/me/proj/src/main.go" {
		t.Fatalf("OnCopy recorded %v, want [/home/me/proj/src/main.go]", copied)
	}
	if len(spy.clipboardCalls) != 1 {
		t.Fatalf("PathMapper.ClipboardForm called %d times, want 1", len(spy.clipboardCalls))
	}

	rel, err := m.CopyRelativePath("src/main.go")
	if err != nil {
		t.Fatalf("CopyRelativePath: %v", err)
	}
	if rel != "src/main.go" {
		t.Fatalf("CopyRelativePath = %q, want src/main.go", rel)
	}
	if gotURI := spy.ClipboardForm("file:///home/me/proj/src/main.go"); gotURI != "file:///home/me/proj/src/main.go" {
		t.Fatalf("ClipboardForm(file URI) = %q, want untouched", gotURI)
	}
	if gotUNC := spy.ClipboardForm(`\\?\UNC\wsl.localhost\Ubuntu\home\me\proj\a.py`); gotUNC != "/home/me/proj/a.py" {
		t.Fatalf("ClipboardForm(extended UNC) = %q, want /home/me/proj/a.py", gotUNC)
	}
}

func TestOSDirReaderRejectsDirectWSLUNCScanAndPanelClickReachable(t *testing.T) {
	if _, err := (OSDirReader{}).ReadDir(context.Background(), `\\wsl$\Ubuntu\home\me`); err == nil {
		t.Fatal("OSDirReader allowed direct \\\\wsl$ scan, want rejection")
	}
	if _, err := (OSDirReader{}).ReadDir(context.Background(), `\\wsl.localhost\Ubuntu\home\me`); err == nil {
		t.Fatal("OSDirReader allowed direct \\\\wsl.localhost scan, want rejection")
	}

	wslHost := workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}
	var copied, opened string
	model := NewTreeModel(TreeConfig{
		Host:   wslHost,
		OnCopy: func(text string) error { copied = text; return nil },
	})
	if err := model.LoadStaticNodes(`/home/dev/app`, []StaticNode{
		{Name: "main.go"},
	}); err != nil {
		t.Fatalf("LoadStaticNodes: %v", err)
	}

	tokens := testTokens()
	uiTheme := theme.ToUIThemeWithRuler(tokens.Palette, tokens.Ruler)
	tt := ui.NewTester(func() {
		ui.Themed(uiTheme).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Panel(PanelProps{
				Tokens:     tokens,
				Model:      model,
				OnOpenFile: func(row VisibleRow) { opened = row.Path },
			})
		})
	}, 320, 300)
	defer tt.Close()

	if err := tt.Click("main.go"); err != nil {
		t.Fatalf("Click main.go: %v", err)
	}
	if opened != "main.go" || model.SelectedPath() != "main.go" {
		t.Fatalf("row click opened=%q selected=%q, want main.go", opened, model.SelectedPath())
	}
	if err := tt.Click("Copy path"); err != nil {
		t.Fatalf("Click Copy path: %v", err)
	}
	if copied != "/home/dev/app/main.go" {
		t.Fatalf("header Copy path copied %q, want /home/dev/app/main.go", copied)
	}
	assertReactiveClean(t, tt)
}

func TestFilesContextMenuCRUDFilterRevealAndOpenExternal(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write app.go: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# demo\n"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}

	var copied, revealed, openedExt string
	model := NewTreeModel(TreeConfig{
		OnCopy: func(text string) error { copied = text; return nil },
	})
	if err := model.SetRoot(context.Background(), root); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	if err := model.SetExpanded(context.Background(), "src", true); err != nil {
		t.Fatalf("SetExpanded(src): %v", err)
	}

	model.SetFilter("app")
	filtered := model.VisibleRows()
	if len(filtered) != 2 || filtered[0].Path != "src" || filtered[1].Path != "src/app.go" {
		t.Fatalf("filtered rows = %+v, want [src, src/app.go]", filtered)
	}
	model.SetFilter("")

	tokens := testTokens()
	uiTheme := theme.ToUIThemeWithRuler(tokens.Palette, tokens.Ruler)
	tt := ui.NewTester(func() {
		ui.Themed(uiTheme).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Panel(PanelProps{
				Tokens:             tokens,
				Model:              model,
				HideHeader:         true,
				OnOpenExternal:     func(row VisibleRow) { openedExt = row.Path },
				OnRevealInExplorer: func(row VisibleRow) { revealed = row.Path },
			})
		})
	}, 420, 480)
	defer tt.Close()
	tt.Frame()

	if err := tt.RightClick("README.md"); err != nil {
		t.Fatalf("RightClick README.md: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Open with default app"); err != nil {
		t.Fatalf("Click Open with default app: %v", err)
	}
	if openedExt != "README.md" {
		t.Fatalf("openedExt = %q, want README.md", openedExt)
	}

	if err := tt.RightClick("README.md"); err != nil {
		t.Fatalf("RightClick README.md for reveal: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Reveal in File Explorer"); err != nil {
		t.Fatalf("Click Reveal in File Explorer: %v", err)
	}
	if revealed != "README.md" {
		t.Fatalf("revealed = %q, want README.md", revealed)
	}

	if err := tt.RightClick("src"); err != nil {
		t.Fatalf("RightClick src: %v", err)
	}
	tt.Frame()
	if err := tt.Click("New file..."); err != nil {
		t.Fatalf("Click New file...: %v", err)
	}
	tt.Frame()
	if err := tt.Click("File or folder name"); err != nil {
		t.Fatalf("focus File or folder name: %v", err)
	}
	tt.Type("util.go")
	tt.Frame()
	if err := tt.Click("Confirm create file"); err != nil {
		t.Fatalf("Click Confirm create file: %v", err)
	}
	tt.Frame()
	if _, err := os.Stat(filepath.Join(root, "src", "util.go")); err != nil {
		t.Fatalf("created util.go missing: %v", err)
	}

	if err := tt.RightClick("util.go"); err != nil {
		t.Fatalf("RightClick util.go: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Copy relative path"); err != nil {
		t.Fatalf("Click Copy relative path: %v", err)
	}
	if copied != "src/util.go" {
		t.Fatalf("copied relative path = %q, want src/util.go", copied)
	}

	if err := tt.RightClick("util.go"); err != nil {
		t.Fatalf("RightClick util.go for rename: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Rename..."); err != nil {
		t.Fatalf("Click Rename...: %v", err)
	}
	tt.Frame()
	if _, err := model.Rename(context.Background(), "src/util.go", "helper.go"); err != nil {
		t.Fatalf("Rename util.go -> helper.go: %v", err)
	}
	if err := tt.Click("Cancel file operation"); err != nil {
		t.Fatalf("Cancel rename dialog: %v", err)
	}
	tt.Frame()
	if _, err := os.Stat(filepath.Join(root, "src", "helper.go")); err != nil {
		t.Fatalf("renamed helper.go missing: %v", err)
	}

	if err := tt.RightClick("helper.go"); err != nil {
		t.Fatalf("RightClick helper.go for delete: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Delete..."); err != nil {
		t.Fatalf("Click Delete...: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm delete file"); err != nil {
		t.Fatalf("Click Confirm delete file: %v", err)
	}
	tt.Frame()
	if _, err := os.Stat(filepath.Join(root, "src", "helper.go")); !os.IsNotExist(err) {
		t.Fatalf("deleted helper.go still exists: %v", err)
	}
	assertReactiveClean(t, tt)
}

func TestReadAndApplyLoadedDirsDetectsExternalDeletionAndSkipsNoop(t *testing.T) {
	root := t.TempDir()
	metisDir := filepath.Join(root, "metis")
	if err := os.MkdirAll(metisDir, 0o755); err != nil {
		t.Fatalf("mkdir metis: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}

	changes := 0
	model := NewTreeModel(TreeConfig{
		OnChange: func() { changes++ },
	})
	if err := model.SetRoot(context.Background(), root); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	changes = 0

	listings, err := model.ReadLoadedDirs(context.Background())
	if err != nil {
		t.Fatalf("ReadLoadedDirs(noop): %v", err)
	}
	if model.ApplyLoadedDirs(listings) || changes != 0 {
		t.Fatalf("expected unchanged directory listing to skip UI update; changes=%d", changes)
	}

	if err := os.RemoveAll(metisDir); err != nil {
		t.Fatalf("remove external dir: %v", err)
	}
	listings, err = model.ReadLoadedDirs(context.Background())
	if err != nil {
		t.Fatalf("ReadLoadedDirs(after delete): %v", err)
	}
	if !model.ApplyLoadedDirs(listings) || changes != 1 {
		t.Fatalf("expected external deletion to update tree once; changes=%d", changes)
	}
	if _, ok := model.RowByPath("metis"); ok {
		t.Fatal("externally deleted metis directory still present in tree")
	}
}

func TestRemoteAsyncChildOpsDiscardStaleCallbacksAcrossWorkspaceSwitch(t *testing.T) {
	ws1Started := make(chan struct{})
	ws1Release := make(chan struct{})
	ws1Host := workspace.Host{Kind: workspace.HostRemote, ID: "ssh:ws1"}
	ws2Host := workspace.Host{Kind: workspace.HostRemote, ID: "ssh:ws2"}

	ws1Reader := DirReaderFunc(func(_ context.Context, hostDir string) ([]DirEntry, error) {
		if hostDir == "/remote/ws1/src" {
			close(ws1Started)
			<-ws1Release
			return []DirEntry{{Name: "stale_from_ws1.go"}}, nil
		}
		return []DirEntry{{Name: "src", IsDir: true}}, nil
	})
	ws2Reader := DirReaderFunc(func(_ context.Context, hostDir string) ([]DirEntry, error) {
		if hostDir == "/remote/ws2/src" {
			return []DirEntry{{Name: "ws2_fresh.go"}}, nil
		}
		return []DirEntry{{Name: "src", IsDir: true}}, nil
	})

	model := NewTreeModel(TreeConfig{
		Host:   ws1Host,
		Reader: ws1Reader,
	})
	if err := model.ApplyRootEntries("/remote/ws1", []DirEntry{{Name: "src", IsDir: true}}); err != nil {
		t.Fatalf("ApplyRootEntries ws1: %v", err)
	}

	uiQueue := make(chan func(), 8)
	postUI := func(fn func()) { uiQueue <- fn }

	var staleDone atomic.Int64
	model.RefreshDirAsync("src", postUI, func(_ error) {
		staleDone.Add(1)
	})

	select {
	case <-ws1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for ws1 RefreshDirAsync ReadDir")
	}

	model.SetHost(ws2Host, nil, ws2Reader)
	if err := model.ApplyRootEntries("/remote/ws2", []DirEntry{{Name: "src", IsDir: true}}); err != nil {
		t.Fatalf("ApplyRootEntries ws2: %v", err)
	}
	if err := model.SetExpanded(context.Background(), "src", true); err != nil {
		t.Fatalf("SetExpanded ws2 src: %v", err)
	}

	close(ws1Release)
	drainDeadline := time.After(200 * time.Millisecond)
	for {
		select {
		case fn := <-uiQueue:
			fn()
		case <-drainDeadline:
			goto checked
		}
	}
checked:
	if staleDone.Load() != 0 {
		t.Fatalf("stale RefreshDirAsync callback fired %d times, want 0", staleDone.Load())
	}
	if _, ok := model.RowByPath("src/stale_from_ws1.go"); ok {
		t.Fatal("stale ws1 entry overwrote ws2 src directory")
	}
	if _, ok := model.RowByPath("src/ws2_fresh.go"); !ok {
		t.Fatal("ws2 src/ws2_fresh.go missing after stale ws1 callback")
	}
}

func TestRemoteFolderExpandAndRefreshAreNonBlockingWithDedupAndGenGuard(t *testing.T) {
	wslHost := workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}

	var srcCalls atomic.Int64
	srcStarted := make(chan struct{}, 4)
	srcRelease := make(chan struct{})

	var rootRefreshCalls atomic.Int64
	refreshStarted := make(chan struct{}, 4)
	refreshRelease := make(chan struct{})
	var refreshGate atomic.Bool

	var pkgStarted = make(chan struct{}, 4)
	var pkgRelease = make(chan struct{})

	reader := DirReaderFunc(func(_ context.Context, hostDir string) ([]DirEntry, error) {
		switch hostDir {
		case "/home/dev/repo/src":
			srcCalls.Add(1)
			select {
			case srcStarted <- struct{}{}:
			default:
			}
			<-srcRelease
			return []DirEntry{{Name: "app.go"}}, nil
		case "/home/dev/repo/pkg":
			select {
			case pkgStarted <- struct{}{}:
			default:
			}
			<-pkgRelease
			return []DirEntry{{Name: "stale_pkg.go"}}, nil
		case "/home/dev/repo":
			if refreshGate.Load() {
				rootRefreshCalls.Add(1)
				select {
				case refreshStarted <- struct{}{}:
				default:
				}
				<-refreshRelease
				return []DirEntry{
					{Name: "src", IsDir: true},
					{Name: "pkg", IsDir: true},
					{Name: "added.txt"},
				}, nil
			}
			return []DirEntry{{Name: "src", IsDir: true}, {Name: "pkg", IsDir: true}}, nil
		default:
			return nil, nil
		}
	})

	model := NewTreeModel(TreeConfig{
		Host:   wslHost,
		Reader: reader,
	})
	if err := model.ApplyRootEntries("/home/dev/repo", []DirEntry{
		{Name: "src", IsDir: true},
		{Name: "pkg", IsDir: true},
	}); err != nil {
		t.Fatalf("ApplyRootEntries: %v", err)
	}

	tokens := testTokens()
	uiTheme := theme.ToUIThemeWithRuler(tokens.Palette, tokens.Ruler)
	tt := ui.NewTester(func() {
		ui.Themed(uiTheme).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Panel(PanelProps{
				Tokens: tokens,
				Model:  model,
			})
		})
	}, 360, 420)
	defer tt.Close()
	tt.Frame()

	clickDone := make(chan error, 1)
	go func() {
		clickDone <- tt.Click("src")
	}()
	select {
	case err := <-clickDone:
		if err != nil {
			t.Fatalf("Click src: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("Click on remote folder blocked the UI thread")
	}

	select {
	case <-srcStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("async ReadDir for src did not start")
	}

	if !model.IsDirLoading("src") {
		t.Fatal("expected IsDirLoading(src) == true while ReadDir is in flight")
	}
	if row, ok := model.RowByPath("src"); !ok || !row.Loading {
		t.Fatalf("expected VisibleRow.Loading == true, got row=%+v ok=%v", row, ok)
	}

	if err := tt.Click("src"); err != nil {
		t.Fatalf("second Click src: %v", err)
	}
	if got := srcCalls.Load(); got != 1 {
		t.Fatalf("dedup failed: src ReadDir calls = %d, want 1", got)
	}

	close(srcRelease)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if _, ok := model.RowByPath("src/app.go"); ok && !model.IsDirLoading("src") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, ok := model.RowByPath("src/app.go"); !ok {
		t.Fatalf("src/app.go missing after async expand; rows=%+v", model.VisibleRows())
	}
	if model.IsDirLoading("src") {
		t.Fatal("IsDirLoading(src) remained true after expand finished")
	}

	refreshGate.Store(true)
	refreshClickDone := make(chan error, 1)
	go func() {
		refreshClickDone <- tt.Click("Refresh files")
	}()
	select {
	case err := <-refreshClickDone:
		if err != nil {
			t.Fatalf("Click Refresh files: %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("Click Refresh files blocked the UI thread on remote host")
	}
	select {
	case <-refreshStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("async Refresh files ReadDir did not start")
	}
	if err := tt.Click("Refresh files"); err != nil {
		t.Fatalf("second Click Refresh files: %v", err)
	}
	if got := rootRefreshCalls.Load(); got != 1 {
		t.Fatalf("refresh dedup failed: root refresh calls = %d, want 1", got)
	}
	close(refreshRelease)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if _, ok := model.RowByPath("added.txt"); ok {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, ok := model.RowByPath("added.txt"); !ok {
		t.Fatalf("added.txt missing after async refresh; rows=%+v", model.VisibleRows())
	}

	if err := tt.Click("pkg"); err != nil {
		t.Fatalf("Click pkg: %v", err)
	}
	select {
	case <-pkgStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("async ReadDir for pkg did not start")
	}
	if err := model.ApplyRootEntries("/home/dev/other", []DirEntry{{Name: "pkg", IsDir: true}}); err != nil {
		t.Fatalf("ApplyRootEntries other: %v", err)
	}
	close(pkgRelease)
	for range 10 {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if _, ok := model.RowByPath("pkg/stale_pkg.go"); ok {
		t.Fatal("stale async expand leaked pkg/stale_pkg.go into new workspace")
	}
	assertReactiveClean(t, tt)
}

func TestTreeModelClearResetsStateInPlaceAndIsThreadSafe(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	watcher := &fakeWatcher{}
	var changes atomic.Int64
	model := NewTreeModel(TreeConfig{
		Host:     workspace.Host{Kind: workspace.HostLocal, ID: "local"},
		Watcher:  watcher,
		OnChange: func() { changes.Add(1) },
	})
	defer model.Close()

	if err := model.SetRoot(context.Background(), root); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	if err := model.SetExpanded(context.Background(), "src", true); err != nil {
		t.Fatalf("SetExpanded: %v", err)
	}
	model.Select("src/main.go")
	model.SetFilter("main")

	tokens := testTokens()
	uiTheme := theme.ToUIThemeWithRuler(tokens.Palette, tokens.Ruler)
	tt := ui.NewTester(func() {
		ui.Themed(uiTheme).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Panel(PanelProps{Tokens: tokens, Model: model})
		})
	}, 320, 320)
	defer tt.Close()
	tt.Frame()

	changes.Store(0)
	wslHost := workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"}
	customReader := DirReaderFunc(func(_ context.Context, _ string) ([]DirEntry, error) {
		return nil, nil
	})

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = model.Host()
				_ = model.Root()
				_ = model.VisibleRows()
				_, _ = model.ReadLoadedDirs(context.Background())
			}
		}
	}()

	model.Clear(wslHost, nil, customReader)
	close(stop)
	wg.Wait()
	tt.Frame()

	if model.Host() != wslHost {
		t.Fatalf("Host after Clear = %+v, want %+v", model.Host(), wslHost)
	}
	if model.Root() != "" || model.ActiveCWD() != "" || model.SelectedPath() != "" || model.FilterQuery() != "" {
		t.Fatalf("Clear left stale fields: root=%q cwd=%q sel=%q filter=%q",
			model.Root(), model.ActiveCWD(), model.SelectedPath(), model.FilterQuery())
	}
	if model.VisibleCount() != 0 {
		t.Fatalf("VisibleCount after Clear = %d, want 0", model.VisibleCount())
	}
	if len(model.loadedDirectories()) != 0 {
		t.Fatalf("loadedDirectories after Clear = %v, want empty", model.loadedDirectories())
	}
	if changes.Load() == 0 {
		t.Fatal("Clear did not notify OnChange listener")
	}
	if !watcher.subs[0].closed.Load() {
		t.Fatal("Clear did not stop active watcher")
	}
	assertReactiveClean(t, tt)
}

func TestReadLoadedDirsSurvivesDeletedExpandedSubdirAndPrunesTree(t *testing.T) {
	root := t.TempDir()
	nestedDir := filepath.Join(root, "build", "nested")
	srcDir := filepath.Join(root, "src")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nestedDir, "out.bin"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write out.bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	model := NewTreeModel(TreeConfig{})
	if err := model.SetRoot(context.Background(), root); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}
	if err := model.SetExpanded(context.Background(), "build", true); err != nil {
		t.Fatalf("SetExpanded(build): %v", err)
	}
	if err := model.SetExpanded(context.Background(), "build/nested", true); err != nil {
		t.Fatalf("SetExpanded(build/nested): %v", err)
	}
	if err := model.SetExpanded(context.Background(), "src", true); err != nil {
		t.Fatalf("SetExpanded(src): %v", err)
	}

	if err := os.RemoveAll(filepath.Join(root, "build")); err != nil {
		t.Fatalf("remove build: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "extra.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("write extra.go: %v", err)
	}

	listings, err := model.ReadLoadedDirs(context.Background())
	if err != nil {
		t.Fatalf("ReadLoadedDirs after external subdir delete returned err = %v, want nil", err)
	}
	if !model.ApplyLoadedDirs(listings) {
		t.Fatal("ApplyLoadedDirs returned false, want true")
	}
	if _, ok := model.RowByPath("build"); ok {
		t.Fatal("deleted expanded subdir build still present in tree")
	}
	if _, ok := model.RowByPath("build/nested"); ok {
		t.Fatal("deleted nested subdir build/nested still present in tree")
	}
	if _, ok := model.RowByPath("src/extra.go"); !ok {
		t.Fatal("sibling expanded subdir src/extra.go was not refreshed")
	}

	var ghostReads atomic.Int64
	raceReader := DirReaderFunc(func(_ context.Context, hostDir string) ([]DirEntry, error) {
		switch hostDir {
		case "/repo":
			return []DirEntry{{Name: "ghost", IsDir: true}, {Name: "src", IsDir: true}}, nil
		case "/repo/ghost":
			ghostReads.Add(1)
			return nil, os.ErrNotExist
		case "/repo/src":
			return []DirEntry{{Name: "app.go"}}, nil
		default:
			return nil, os.ErrNotExist
		}
	})
	wslModel := NewTreeModel(TreeConfig{
		Host:   workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Reader: raceReader,
	})
	if err := wslModel.LoadStaticNodes("/repo", []StaticNode{
		{Name: "ghost", IsDir: true, Expanded: true, Children: []StaticNode{{Name: "old.txt"}}},
		{Name: "src", IsDir: true, Expanded: true, Children: []StaticNode{{Name: "init.go"}}},
	}); err != nil {
		t.Fatalf("LoadStaticNodes: %v", err)
	}
	raceListings, err := wslModel.ReadLoadedDirs(context.Background())
	if err != nil {
		t.Fatalf("ReadLoadedDirs(race ENOENT subdir) err = %v, want nil", err)
	}
	if ghostReads.Load() != 1 {
		t.Fatalf("expected 1 read attempt on ghost, got %d", ghostReads.Load())
	}
	if len(raceListings["src"]) != 1 || raceListings["src"][0].Name != "app.go" {
		t.Fatalf("expected sibling src listing preserved, got %+v", raceListings["src"])
	}

	failRootModel := NewTreeModel(TreeConfig{
		Host: workspace.Host{Kind: workspace.HostWSL, ID: "Ubuntu", Distro: "Ubuntu"},
		Reader: DirReaderFunc(func(_ context.Context, _ string) ([]DirEntry, error) {
			return nil, os.ErrNotExist
		}),
	})
	if err := failRootModel.LoadStaticNodes("/missing-root", []StaticNode{{Name: "a.go"}}); err != nil {
		t.Fatalf("LoadStaticNodes failRoot: %v", err)
	}
	if _, err := failRootModel.ReadLoadedDirs(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadLoadedDirs(root ENOENT) err = %v, want os.ErrNotExist", err)
	}
}

func TestOSFileOperatorAndTreeModelCaseOnlyRename(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "readme.md"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write readme.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "other.md"), []byte("other"), 0o644); err != nil {
		t.Fatalf("write other.md: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatalf("mkdir docs: %v", err)
	}

	model := NewTreeModel(TreeConfig{})
	if err := model.SetRoot(context.Background(), root); err != nil {
		t.Fatalf("SetRoot: %v", err)
	}

	row, err := model.Rename(context.Background(), "readme.md", "README.md")
	if err != nil {
		t.Fatalf("case-only Rename file failed: %v", err)
	}
	if row.Name != "README.md" || row.Path != "README.md" {
		t.Fatalf("renamed row = %+v, want README.md", row)
	}
	if _, ok := model.RowByPath("README.md"); !ok {
		t.Fatal("README.md missing from tree after case-only rename")
	}
	if _, ok := model.RowByPath("readme.md"); ok {
		t.Fatal("stale readme.md still present in tree after case-only rename")
	}

	dirRow, err := model.Rename(context.Background(), "docs", "DOCS")
	if err != nil {
		t.Fatalf("case-only Rename dir failed: %v", err)
	}
	if dirRow.Name != "DOCS" {
		t.Fatalf("renamed dir row = %+v, want DOCS", dirRow)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("ReadDir root: %v", err)
	}
	names := make(map[string]bool, len(entries))
	for _, ent := range entries {
		names[ent.Name()] = true
	}
	if !names["README.md"] || names["readme.md"] {
		t.Fatalf("on-disk file names = %v, want README.md without readme.md", names)
	}
	if !names["DOCS"] || names["docs"] {
		t.Fatalf("on-disk dir names = %v, want DOCS without docs", names)
	}

	if _, err := model.Rename(context.Background(), "README.md", "other.md"); !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("Rename onto distinct existing file err = %v, want ErrAlreadyExists", err)
	}
}

func TestTreeModelSetRootDeferredSkipsWalkUntilLoaded(t *testing.T) {
	root := t.TempDir()
	var reads atomic.Int32
	model := NewTreeModel(TreeConfig{
		Reader: DirReaderFunc(func(_ context.Context, _ string) ([]DirEntry, error) {
			reads.Add(1)
			return []DirEntry{{Name: "hello.go"}}, nil
		}),
	})
	if err := model.SetRootDeferred(root); err != nil {
		t.Fatalf("SetRootDeferred: %v", err)
	}
	if reads.Load() != 0 {
		t.Fatalf("SetRootDeferred invoked ReadDir %d times, want 0", reads.Load())
	}
	if !model.HasPendingRoot() || model.Root() == "" {
		t.Fatalf("expected pending root recorded, pending=%v root=%q", model.HasPendingRoot(), model.Root())
	}
	if err := model.EnsureRootLoaded(context.Background()); err != nil {
		t.Fatalf("EnsureRootLoaded: %v", err)
	}
	if reads.Load() != 1 || model.HasPendingRoot() || len(model.VisibleRows()) != 1 {
		t.Fatalf("after EnsureRootLoaded: reads=%d pending=%v rows=%d",
			reads.Load(), model.HasPendingRoot(), len(model.VisibleRows()))
	}
}

func TestTreeModelCloseReleasesTreeState(t *testing.T) {
	model := NewTreeModel(TreeConfig{})
	if err := model.LoadStaticNodes(t.TempDir(), []StaticNode{
		{Name: "src", IsDir: true, Expanded: true, Children: []StaticNode{{Name: "main.go"}}},
	}); err != nil {
		t.Fatalf("LoadStaticNodes: %v", err)
	}
	if model.VisibleCount() != 2 {
		t.Fatalf("VisibleCount before Close = %d, want 2", model.VisibleCount())
	}
	if err := model.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if model.VisibleCount() != 0 || model.Root() != "" {
		t.Fatalf("after Close: count=%d root=%q", model.VisibleCount(), model.Root())
	}
	if _, ok := model.RowByPath("src/main.go"); ok {
		t.Fatal("expected RowByPath empty after Close")
	}
}
