package files

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/egoist/mygo/ui"
)

const (
	// DefaultRowHeightDIP is the fixed logical row height for virtualized tree rows.
	DefaultRowHeightDIP float32 = 24
	// DefaultOverscanRows is the number of rows materialized beyond each viewport edge.
	DefaultOverscanRows = 4
)

var (
	// ErrInvalidRoot reports an empty or invalid root directory path.
	ErrInvalidRoot = errors.New("files: invalid root path")
	// ErrNodeNotFound reports a requested tree path that does not exist.
	ErrNodeNotFound = errors.New("files: node not found")
	// ErrWSLDirectScanForbidden rejects scanning \\wsl$ / \\wsl.localhost directly
	// from the Windows GUI process; WSL hosts must inject an in-distro DirReader.
	ErrWSLDirectScanForbidden = errors.New("files: direct \\\\wsl$ filesystem scan forbidden")
)

// DirEntry describes one direct child returned by a DirReader.
type DirEntry struct {
	Name  string
	IsDir bool
	Size  int64
}

// DirReader lists the direct children of a directory in the workspace host's
// path domain.
type DirReader interface {
	ReadDir(ctx context.Context, hostDir string) ([]DirEntry, error)
}

// DirReaderFunc adapts a function to DirReader.
type DirReaderFunc func(ctx context.Context, hostDir string) ([]DirEntry, error)

// ReadDir implements DirReader.
func (f DirReaderFunc) ReadDir(ctx context.Context, hostDir string) ([]DirEntry, error) {
	return f(ctx, hostDir)
}

// OSDirReader reads directories from the local operating system.
// It explicitly rejects \\wsl$ and \\wsl.localhost UNC paths so WSL workspaces
// never fall back to cross-boundary DrvFs/9P scans.
type OSDirReader struct{}

// ReadDir reads direct children of hostDir using os.ReadDir.
func (OSDirReader) ReadDir(ctx context.Context, hostDir string) ([]DirEntry, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if _, _, isWSLUNC := parseWSLUNC(hostDir); isWSLUNC {
		return nil, fmt.Errorf("%w: %q", ErrWSLDirectScanForbidden, hostDir)
	}
	entries, err := os.ReadDir(hostDir)
	if err != nil {
		return nil, err
	}
	out := make([]DirEntry, 0, len(entries))
	for _, ent := range entries {
		var size int64
		if !ent.IsDir() {
			if info, infoErr := ent.Info(); infoErr == nil {
				size = info.Size()
			}
		}
		out = append(out, DirEntry{
			Name:  ent.Name(),
			IsDir: ent.IsDir(),
			Size:  size,
		})
	}
	return out, nil
}

// StaticNode seeds an in-memory tree hierarchy (useful for snapshot hydration
// and large virtualized tree benchmarks without disk I/O).
type StaticNode struct {
	Name     string
	IsDir    bool
	Size     int64
	Expanded bool
	Children []StaticNode
}

// VisibleRow is a flattened, comparable tree row rendered by the virtualized view.
type VisibleRow struct {
	Path        string
	FullPath    string
	Name        string
	Depth       int
	IsDir       bool
	Expanded    bool
	HasChildren bool
	Category    FileCategory
}

// WindowSlice describes the bounded subset of rows visible in a viewport.
type WindowSlice struct {
	Start       int
	End         int
	Total       int
	TotalHeight float32
	OffsetY     float32
	Rows        []VisibleRow
}

// SyncAction describes how SyncFromOSC7 / SyncCWD updated the tree.
type SyncAction uint8

const (
	SyncNoop SyncAction = iota
	SyncSelected
	SyncRerooted
)

// SyncResult reports the outcome of an OSC 7 cwd synchronization.
type SyncResult struct {
	Action       SyncAction
	Root         string
	SelectedPath string
	CWD          string
}

// RefreshStats tracks incremental vs full watcher refreshes for diagnostics/tests.
type RefreshStats struct {
	IncrementalRefreshes int
	FullRefreshes        int
	LastRefreshedDirs    []string
}

// TreeConfig configures a TreeModel.
type TreeConfig struct {
	Host    workspace.Host
	Mapper  workspace.PathMapper
	Reader  DirReader
	Watcher workspace.FileWatcher
	// OnCopy receives formatted clipboard text when CopyPath/CopySelectedPath runs.
	OnCopy func(text string) error
	// OnChange is invoked after tree rows or selection change (optional).
	OnChange func()
}

type treeNode struct {
	path     string // slash-separated relative path from root ("" for root)
	fullPath string
	name     string
	isDir    bool
	size     int64
	category FileCategory
	loaded   bool
	expanded bool
	children []*treeNode
}

// TreeModel holds the virtualized file tree hierarchy, expansion state,
// OSC 7 sync state, and incremental FileWatcher subscription.
type TreeModel struct {
	host     workspace.Host
	mapper   workspace.PathMapper
	reader   DirReader
	watcher  workspace.FileWatcher
	onCopy   func(string) error
	onChange func()

	mu       sync.RWMutex
	rootPath string
	cwd      string
	root     *treeNode
	byPath   map[string]*treeNode
	flat     []VisibleRow
	selected string
	stats    RefreshStats

	watchMu     sync.Mutex
	watchCancel context.CancelFunc
	watchSub    workspace.Subscription
	watchDone   chan struct{}

	// Reactive MyGo signals updated when rows, selection, or root change.
	rowsSig     *ui.Signal[[]VisibleRow]
	selectedSig *ui.Signal[string]
	rootSig     *ui.Signal[string]
	cwdSig      *ui.Signal[string]
}

// NewTreeModel constructs a TreeModel with safe defaults.
func NewTreeModel(cfg TreeConfig) *TreeModel {
	host := cfg.Host
	if host.Kind == "" {
		host = workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	}
	reader := cfg.Reader
	if reader == nil {
		reader = OSDirReader{}
	}
	return &TreeModel{
		host:        host,
		mapper:      resolveMapper(host, cfg.Mapper),
		reader:      reader,
		watcher:     cfg.Watcher,
		onCopy:      cfg.OnCopy,
		onChange:    cfg.OnChange,
		byPath:      make(map[string]*treeNode),
		rowsSig:     ui.NewSignalFunc([]VisibleRow(nil), func(_, _ []VisibleRow) bool { return false }),
		selectedSig: ui.NewSignal(""),
		rootSig:     ui.NewSignal(""),
		cwdSig:      ui.NewSignal(""),
	}
}

// SetRoot sets the workspace root, loads its direct children, and rebinds any
// configured FileWatcher subscription.
func (m *TreeModel) SetRoot(ctx context.Context, rawRoot string) error {
	normRoot, err := m.normalizeHostPath(rawRoot)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	entries, err := m.reader.ReadDir(ctx, normRoot)
	if err != nil {
		return err
	}

	rootNode := &treeNode{
		path:     "",
		fullPath: normRoot,
		name:     baseNameForHost(normRoot, m.host.Kind),
		isDir:    true,
		category: CategoryFolder,
		loaded:   true,
		expanded: true,
	}
	children := m.buildChildNodes("", normRoot, entries)
	rootNode.children = children

	m.mu.Lock()
	m.rootPath = normRoot
	if m.cwd == "" {
		m.cwd = normRoot
	}
	m.root = rootNode
	m.selected = ""
	m.rebuildIndexAndFlatLocked()
	rows := cloneRows(m.flat)
	cwd := m.cwd
	m.mu.Unlock()

	m.syncSignals(rows, "", normRoot, cwd)

	if m.watcher != nil {
		if err := m.BindWatcher(ctx, m.watcher); err != nil {
			return err
		}
	}
	m.notifyChange()
	return nil
}

// LoadStaticNodes populates the tree directly from an in-memory hierarchy.
func (m *TreeModel) LoadStaticNodes(rawRoot string, children []StaticNode) error {
	normRoot, err := m.normalizeHostPath(rawRoot)
	if err != nil {
		return err
	}
	rootNode := &treeNode{
		path:     "",
		fullPath: normRoot,
		name:     baseNameForHost(normRoot, m.host.Kind),
		isDir:    true,
		category: CategoryFolder,
		loaded:   true,
		expanded: true,
	}
	rootNode.children = m.buildStaticChildren("", normRoot, children)

	m.mu.Lock()
	m.rootPath = normRoot
	if m.cwd == "" {
		m.cwd = normRoot
	}
	m.root = rootNode
	m.selected = ""
	m.rebuildIndexAndFlatLocked()
	rows := cloneRows(m.flat)
	cwd := m.cwd
	m.mu.Unlock()

	m.syncSignals(rows, "", normRoot, cwd)
	m.notifyChange()
	return nil
}

func (m *TreeModel) buildStaticChildren(parentRel, parentFull string, items []StaticNode) []*treeNode {
	if len(items) == 0 {
		return nil
	}
	out := make([]*treeNode, 0, len(items))
	for _, it := range items {
		name := strings.TrimSpace(it.Name)
		if name == "" {
			continue
		}
		rel := joinRel(parentRel, name)
		full := joinHostPath(parentFull, name, m.host.Kind)
		node := &treeNode{
			path:     rel,
			fullPath: full,
			name:     name,
			isDir:    it.IsDir,
			size:     it.Size,
			category: ClassifyFile(name, it.IsDir),
			loaded:   it.IsDir && (it.Expanded || len(it.Children) > 0),
			expanded: it.IsDir && it.Expanded,
		}
		if it.IsDir && len(it.Children) > 0 {
			node.children = m.buildStaticChildren(rel, full, it.Children)
		}
		out = append(out, node)
	}
	sortTreeNodes(out)
	return out
}

// SetExpanded expands or collapses the directory at relPath, lazily loading its
// children when expanding for the first time.
func (m *TreeModel) SetExpanded(ctx context.Context, relPath string, expanded bool) error {
	rel := cleanRel(relPath)
	if ctx == nil {
		ctx = context.Background()
	}

	m.mu.RLock()
	node := m.byPath[rel]
	if node == nil {
		m.mu.RUnlock()
		return fmt.Errorf("%w: %q", ErrNodeNotFound, relPath)
	}
	if !node.isDir {
		m.mu.RUnlock()
		return nil
	}
	needLoad := expanded && !node.loaded
	hostDir := node.fullPath
	m.mu.RUnlock()

	var loadedEntries []DirEntry
	if needLoad {
		var err error
		loadedEntries, err = m.reader.ReadDir(ctx, hostDir)
		if err != nil {
			return err
		}
	}

	m.mu.Lock()
	node = m.byPath[rel]
	if node == nil {
		m.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrNodeNotFound, relPath)
	}
	if needLoad && !node.loaded {
		node.children = m.buildChildNodes(node.path, node.fullPath, loadedEntries)
		node.loaded = true
	}
	node.expanded = expanded
	m.rebuildIndexAndFlatLocked()
	rows := cloneRows(m.flat)
	sel := m.selected
	root := m.rootPath
	cwd := m.cwd
	m.mu.Unlock()

	m.syncSignals(rows, sel, root, cwd)
	m.notifyChange()
	return nil
}

// ToggleExpand flips the expansion state of the directory at relPath.
func (m *TreeModel) ToggleExpand(ctx context.Context, relPath string) (bool, error) {
	rel := cleanRel(relPath)
	m.mu.RLock()
	node := m.byPath[rel]
	if node == nil {
		m.mu.RUnlock()
		return false, fmt.Errorf("%w: %q", ErrNodeNotFound, relPath)
	}
	if !node.isDir {
		m.mu.RUnlock()
		return false, nil
	}
	next := !node.expanded
	m.mu.RUnlock()
	if err := m.SetExpanded(ctx, rel, next); err != nil {
		return false, err
	}
	return next, nil
}

// Select sets the selected tree entry by relative path.
func (m *TreeModel) Select(relPath string) {
	rel := cleanRel(relPath)
	m.mu.Lock()
	if rel != "" && m.byPath[rel] == nil {
		m.mu.Unlock()
		return
	}
	m.selected = rel
	m.mu.Unlock()
	m.selectedSig.Set(rel)
	m.notifyChange()
}

// SelectedPath returns the currently selected relative path ("" if none).
func (m *TreeModel) SelectedPath() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.selected
}

// Root returns the current normalized workspace root path in the host domain.
func (m *TreeModel) Root() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rootPath
}

// ActiveCWD returns the most recent OSC 7 working directory synced to the tree.
func (m *TreeModel) ActiveCWD() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cwd
}

// SyncFromOSC7 synchronizes the tree root and selection with an OSC 7 working
// directory event emitted by the active terminal pane.
func (m *TreeModel) SyncFromOSC7(ctx context.Context, ev terminal.OSC7Event) (SyncResult, error) {
	if strings.TrimSpace(ev.Path) == "" {
		return SyncResult{Action: SyncNoop}, nil
	}
	return m.SyncCWD(ctx, ev.Path)
}

// SyncCWD synchronizes the tree with a working directory path:
//   - If cwd lies inside the current root, expands every ancestor directory and
//     selects the matching directory node without resetting the root.
//   - If cwd lies outside the current root (or no root is loaded), re-roots
//     the tree to cwd and rebinds the watcher subscription.
func (m *TreeModel) SyncCWD(ctx context.Context, rawCWD string) (SyncResult, error) {
	normCWD, err := m.normalizeHostPath(rawCWD)
	if err != nil {
		return SyncResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	m.mu.RLock()
	curRoot := m.rootPath
	hasRoot := m.root != nil && curRoot != ""
	m.mu.RUnlock()

	if !hasRoot {
		if err := m.SetRoot(ctx, normCWD); err != nil {
			return SyncResult{}, err
		}
		m.setCWD(normCWD)
		return SyncResult{Action: SyncRerooted, Root: normCWD, CWD: normCWD}, nil
	}

	rel, inside := relativeHostPath(curRoot, normCWD, m.host.Kind)
	if !inside {
		if err := m.SetRoot(ctx, normCWD); err != nil {
			return SyncResult{}, err
		}
		m.setCWD(normCWD)
		return SyncResult{Action: SyncRerooted, Root: normCWD, CWD: normCWD}, nil
	}

	m.setCWD(normCWD)
	if rel == "" {
		m.Select("")
		return SyncResult{Action: SyncSelected, Root: curRoot, SelectedPath: "", CWD: normCWD}, nil
	}

	// Expand every ancestor segment so the target directory is visible and selected.
	parts := strings.Split(rel, "/")
	prefix := ""
	for i, part := range parts {
		prefix = joinRel(prefix, part)
		if i < len(parts)-1 {
			if err := m.SetExpanded(ctx, prefix, true); err != nil {
				// Directory may be new on disk; refresh its parent incrementally once.
				parent := parentRel(prefix)
				_ = m.refreshDirs(ctx, []string{parent}, false)
				if retryErr := m.SetExpanded(ctx, prefix, true); retryErr != nil {
					return SyncResult{}, retryErr
				}
			}
		}
	}

	m.mu.RLock()
	_, exists := m.byPath[rel]
	m.mu.RUnlock()
	if !exists {
		_ = m.refreshDirs(ctx, []string{parentRel(rel)}, false)
	}
	m.Select(rel)

	return SyncResult{
		Action:       SyncSelected,
		Root:         curRoot,
		SelectedPath: rel,
		CWD:          normCWD,
	}, nil
}

func (m *TreeModel) setCWD(normCWD string) {
	m.mu.Lock()
	m.cwd = normCWD
	m.mu.Unlock()
	m.cwdSig.Set(normCWD)
}

// BindWatcher subscribes to watcher for the current root and processes
// coalesced invalidation events incrementally until Close or next BindWatcher.
func (m *TreeModel) BindWatcher(ctx context.Context, watcher workspace.FileWatcher) error {
	if watcher == nil {
		return nil
	}
	m.mu.RLock()
	root := m.rootPath
	m.mu.RUnlock()
	if root == "" {
		return ErrInvalidRoot
	}
	if ctx == nil {
		ctx = context.Background()
	}

	m.stopWatcher()

	watchCtx, cancel := context.WithCancel(context.Background())
	sub, err := watcher.Watch(ctx, root, workspace.WatchRepository)
	if err != nil {
		cancel()
		return err
	}
	m.startWatchLoop(watchCtx, cancel, sub)
	return nil
}

// AttachSubscription attaches an already-created workspace.Subscription to
// drive incremental refreshes.
func (m *TreeModel) AttachSubscription(sub workspace.Subscription) {
	m.stopWatcher()
	if sub == nil {
		return
	}
	watchCtx, cancel := context.WithCancel(context.Background())
	m.startWatchLoop(watchCtx, cancel, sub)
}

func (m *TreeModel) startWatchLoop(
	watchCtx context.Context,
	cancel context.CancelFunc,
	sub workspace.Subscription,
) {
	done := make(chan struct{})
	m.watchMu.Lock()
	m.watchCancel = cancel
	m.watchSub = sub
	m.watchDone = done
	m.watchMu.Unlock()

	go func() {
		defer close(done)
		events := sub.Events()
		for {
			select {
			case <-watchCtx.Done():
				return
			case _, ok := <-events:
				if !ok {
					return
				}
				changes := sub.TakeChanges()
				_ = m.ApplyChanges(watchCtx, changes)
			}
		}
	}()
}

func (m *TreeModel) stopWatcher() {
	m.watchMu.Lock()
	cancel := m.watchCancel
	sub := m.watchSub
	done := m.watchDone
	m.watchCancel = nil
	m.watchSub = nil
	m.watchDone = nil
	m.watchMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if sub != nil {
		_ = sub.Close()
	}
	if done != nil {
		<-done
	}
}

// ApplyChanges applies a coalesced workspace.FileChanges batch incrementally:
//   - Full=true refreshes only currently loaded/expanded directories.
//   - Paths refreshes only loaded parent directories affected by changed paths,
//     avoiding any scan of collapsed or unrelated subtrees.
func (m *TreeModel) ApplyChanges(ctx context.Context, changes workspace.FileChanges) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if changes.Full {
		dirs := m.loadedDirectories()
		return m.refreshDirs(ctx, dirs, true)
	}
	if len(changes.Paths) == 0 {
		return nil
	}

	dirSet := make(map[string]struct{}, len(changes.Paths))
	m.mu.RLock()
	for _, raw := range changes.Paths {
		rel := cleanRel(raw)
		if rel == "" {
			dirSet[""] = struct{}{}
			continue
		}
		if node := m.byPath[rel]; node != nil && node.isDir && node.loaded {
			dirSet[rel] = struct{}{}
		}
		parent := parentRel(rel)
		if pNode := m.byPath[parent]; pNode != nil && pNode.isDir && pNode.loaded {
			dirSet[parent] = struct{}{}
		} else if parent == "" && m.root != nil {
			dirSet[""] = struct{}{}
		}
	}
	m.mu.RUnlock()

	if len(dirSet) == 0 {
		return nil
	}
	dirs := make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	return m.refreshDirs(ctx, dirs, false)
}

// Refresh reloads all currently loaded/expanded directories.
func (m *TreeModel) Refresh(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return m.refreshDirs(ctx, m.loadedDirectories(), true)
}

func (m *TreeModel) loadedDirectories() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.root == nil {
		return nil
	}
	var dirs []string
	var walk func(n *treeNode)
	walk = func(n *treeNode) {
		if !n.isDir || !n.loaded {
			return
		}
		dirs = append(dirs, n.path)
		for _, ch := range n.children {
			if ch.isDir && ch.loaded {
				walk(ch)
			}
		}
	}
	walk(m.root)
	sort.Strings(dirs)
	return dirs
}

func (m *TreeModel) refreshDirs(ctx context.Context, relDirs []string, isFull bool) error {
	if len(relDirs) == 0 {
		return nil
	}
	type dirSnapshot struct {
		rel      string
		hostPath string
	}
	targets := make([]dirSnapshot, 0, len(relDirs))
	m.mu.RLock()
	for _, rel := range relDirs {
		if node := m.byPath[rel]; node != nil && node.isDir {
			targets = append(targets, dirSnapshot{rel: rel, hostPath: node.fullPath})
		}
	}
	m.mu.RUnlock()
	if len(targets) == 0 {
		return nil
	}

	listings := make(map[string][]DirEntry, len(targets))
	refreshed := make([]string, 0, len(targets))
	var firstErr error
	for _, target := range targets {
		entries, err := m.reader.ReadDir(ctx, target.hostPath)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		listings[target.rel] = entries
		refreshed = append(refreshed, target.rel)
	}

	m.mu.Lock()
	for _, rel := range refreshed {
		node := m.byPath[rel]
		if node == nil || !node.isDir {
			continue
		}
		entries := listings[rel]
		prevByName := make(map[string]*treeNode, len(node.children))
		for _, old := range node.children {
			prevByName[old.name] = old
		}
		nextChildren := make([]*treeNode, 0, len(entries))
		for _, ent := range entries {
			name := strings.TrimSpace(ent.Name)
			if name == "" {
				continue
			}
			if existing, ok := prevByName[name]; ok && existing.isDir == ent.IsDir {
				existing.size = ent.Size
				nextChildren = append(nextChildren, existing)
				continue
			}
			childRel := joinRel(node.path, name)
			nextChildren = append(nextChildren, &treeNode{
				path:     childRel,
				fullPath: joinHostPath(node.fullPath, name, m.host.Kind),
				name:     name,
				isDir:    ent.IsDir,
				size:     ent.Size,
				category: ClassifyFile(name, ent.IsDir),
			})
		}
		sortTreeNodes(nextChildren)
		node.children = nextChildren
		node.loaded = true
	}

	m.rebuildIndexAndFlatLocked()
	if m.selected != "" && m.byPath[m.selected] == nil {
		m.selected = ""
	}
	if isFull {
		m.stats.FullRefreshes++
	} else {
		m.stats.IncrementalRefreshes++
	}
	m.stats.LastRefreshedDirs = append([]string(nil), refreshed...)

	rows := cloneRows(m.flat)
	sel := m.selected
	root := m.rootPath
	cwd := m.cwd
	m.mu.Unlock()

	m.syncSignals(rows, sel, root, cwd)
	m.notifyChange()
	return firstErr
}

// CopyPath formats the absolute path of relPath (or the workspace root when
// relPath is empty) via PathMapper.ClipboardForm and invokes OnCopy if set.
// On WSL hosts, ClipboardForm guarantees Linux absolute paths (never \\wsl$).
func (m *TreeModel) CopyPath(relPath string) (string, error) {
	rel := cleanRel(relPath)
	m.mu.RLock()
	var raw string
	if rel == "" {
		raw = m.rootPath
	} else if node := m.byPath[rel]; node != nil {
		raw = node.fullPath
	}
	m.mu.RUnlock()

	if raw == "" {
		return "", fmt.Errorf("%w: %q", ErrNodeNotFound, relPath)
	}
	formatted := m.mapper.ClipboardForm(raw)
	if m.onCopy != nil {
		if err := m.onCopy(formatted); err != nil {
			return formatted, err
		}
	}
	return formatted, nil
}

// CopySelectedPath copies the selected entry's path (or the workspace root when
// nothing is selected) using PathMapper.ClipboardForm.
func (m *TreeModel) CopySelectedPath() (string, error) {
	return m.CopyPath(m.SelectedPath())
}

// CopyRelativePath passes a repository-relative path through ClipboardForm
// (which leaves PathOther values untouched per BITTER_LESSON.md) and calls OnCopy.
func (m *TreeModel) CopyRelativePath(relPath string) (string, error) {
	rel := cleanRel(relPath)
	if rel == "" {
		return "", fmt.Errorf("%w: empty relative path", ErrNodeNotFound)
	}
	m.mu.RLock()
	_, ok := m.byPath[rel]
	m.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrNodeNotFound, relPath)
	}
	formatted := m.mapper.ClipboardForm(rel)
	if m.onCopy != nil {
		if err := m.onCopy(formatted); err != nil {
			return formatted, err
		}
	}
	return formatted, nil
}

// VisibleCount returns the total number of currently visible flattened rows.
func (m *TreeModel) VisibleCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.flat)
}

// VisibleRows returns a copy of all currently expanded visible rows.
func (m *TreeModel) VisibleRows() []VisibleRow {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneRows(m.flat)
}

// VisibleWindow computes the O(window) virtualized row slice for a viewport at
// scrollY with height viewportHeight, fixed rowHeight, and overscan rows.
func (m *TreeModel) VisibleWindow(
	scrollY, viewportHeight, rowHeight float32,
	overscan int,
) WindowSlice {
	if rowHeight <= 0 {
		rowHeight = DefaultRowHeightDIP
	}
	if overscan < 0 {
		overscan = 0
	}
	if scrollY < 0 {
		scrollY = 0
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	total := len(m.flat)
	totalH := float32(total) * rowHeight
	if total == 0 || viewportHeight <= 0 {
		return WindowSlice{Total: total, TotalHeight: totalH}
	}

	firstVisible := int(math.Floor(float64(scrollY) / float64(rowHeight)))
	visibleCount := int(math.Ceil(float64(viewportHeight) / float64(rowHeight)))
	start := max(0, firstVisible-overscan)
	end := min(total, firstVisible+visibleCount+overscan)
	if start > end {
		start = end
	}

	rows := make([]VisibleRow, end-start)
	copy(rows, m.flat[start:end])

	return WindowSlice{
		Start:       start,
		End:         end,
		Total:       total,
		TotalHeight: totalH,
		OffsetY:     float32(start) * rowHeight,
		Rows:        rows,
	}
}

// Stats returns incremental/full watcher refresh statistics.
func (m *TreeModel) Stats() RefreshStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := m.stats
	out.LastRefreshedDirs = append([]string(nil), m.stats.LastRefreshedDirs...)
	return out
}

// Close releases any active FileWatcher subscription and background goroutine.
func (m *TreeModel) Close() error {
	m.stopWatcher()
	return nil
}

func (m *TreeModel) buildChildNodes(parentRel, parentFull string, entries []DirEntry) []*treeNode {
	if len(entries) == 0 {
		return nil
	}
	out := make([]*treeNode, 0, len(entries))
	for _, ent := range entries {
		name := strings.TrimSpace(ent.Name)
		if name == "" || name == "." || name == ".." {
			continue
		}
		rel := joinRel(parentRel, name)
		out = append(out, &treeNode{
			path:     rel,
			fullPath: joinHostPath(parentFull, name, m.host.Kind),
			name:     name,
			isDir:    ent.IsDir,
			size:     ent.Size,
			category: ClassifyFile(name, ent.IsDir),
		})
	}
	sortTreeNodes(out)
	return out
}

func (m *TreeModel) rebuildIndexAndFlatLocked() {
	m.byPath = make(map[string]*treeNode)
	m.flat = m.flat[:0]
	if m.root == nil {
		return
	}
	m.byPath[""] = m.root
	var walk func(nodes []*treeNode, depth int)
	walk = func(nodes []*treeNode, depth int) {
		for _, n := range nodes {
			m.byPath[n.path] = n
			m.flat = append(m.flat, VisibleRow{
				Path:        n.path,
				FullPath:    n.fullPath,
				Name:        n.name,
				Depth:       depth,
				IsDir:       n.isDir,
				Expanded:    n.expanded,
				HasChildren: n.isDir && (!n.loaded || len(n.children) > 0),
				Category:    n.category,
			})
			if n.isDir && n.expanded && len(n.children) > 0 {
				walk(n.children, depth+1)
			}
		}
	}
	walk(m.root.children, 0)
}

func (m *TreeModel) syncSignals(rows []VisibleRow, sel, root, cwd string) {
	m.rowsSig.Set(rows)
	m.selectedSig.Set(sel)
	m.rootSig.Set(root)
	m.cwdSig.Set(cwd)
}

func (m *TreeModel) notifyChange() {
	if m.onChange != nil {
		m.onChange()
	}
}

func (m *TreeModel) normalizeHostPath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || strings.IndexByte(p, 0) >= 0 {
		return "", ErrInvalidRoot
	}
	switch m.host.Kind {
	case workspace.HostWSL, workspace.HostRemote:
		linuxPath, err := m.mapper.ToLinux(p)
		if err != nil {
			return "", err
		}
		return path.Clean(linuxPath), nil
	default:
		if workspace.ClassifyPath(p) == workspace.PathWindowsNative {
			return cleanWindowsPath(p), nil
		}
		if workspace.ClassifyPath(p) == workspace.PathWindowsExtendedUNC &&
			len(p) >= 7 && (p[4]|0x20) >= 'a' && (p[4]|0x20) <= 'z' && p[5] == ':' {
			return cleanWindowsPath(p[4:]), nil
		}
		return filepath.Clean(p), nil
	}
}

func sortTreeNodes(nodes []*treeNode) {
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].isDir != nodes[j].isDir {
			return nodes[i].isDir
		}
		li, lj := strings.ToLower(nodes[i].name), strings.ToLower(nodes[j].name)
		if li != lj {
			return li < lj
		}
		return nodes[i].name < nodes[j].name
	})
}

func cleanRel(rel string) string {
	s := strings.TrimSpace(strings.ReplaceAll(rel, `\`, "/"))
	s = strings.Trim(s, "/")
	if s == "" || s == "." {
		return ""
	}
	cleaned := path.Clean(s)
	if cleaned == "." || cleaned == "/" {
		return ""
	}
	return cleaned
}

func joinRel(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "/" + name
}

func parentRel(rel string) string {
	idx := strings.LastIndexByte(rel, '/')
	if idx < 0 {
		return ""
	}
	return rel[:idx]
}

func joinHostPath(parent, name string, kind workspace.HostKind) string {
	if kind == workspace.HostWSL || kind == workspace.HostRemote {
		return path.Join(parent, name)
	}
	if workspace.ClassifyPath(parent) == workspace.PathWindowsNative {
		trimmed := strings.TrimRight(parent, `\/`)
		return trimmed + `\` + name
	}
	return filepath.Join(parent, name)
}

func baseNameForHost(p string, kind workspace.HostKind) string {
	if kind == workspace.HostWSL || kind == workspace.HostRemote {
		return path.Base(p)
	}
	slash := strings.ReplaceAll(p, `\`, "/")
	slash = strings.TrimRight(slash, "/")
	if slash == "" {
		return p
	}
	return path.Base(slash)
}

func cleanWindowsPath(p string) string {
	slash := strings.ReplaceAll(p, `\`, "/")
	drive := strings.ToUpper(slash[:2])
	rest := path.Clean("/" + strings.TrimLeft(slash[2:], "/"))
	if rest == "/" {
		return drive + `\`
	}
	return drive + strings.ReplaceAll(rest, "/", `\`)
}

func relativeHostPath(root, target string, kind workspace.HostKind) (string, bool) {
	if kind == workspace.HostWSL || kind == workspace.HostRemote {
		r := path.Clean(root)
		t := path.Clean(target)
		if t == r {
			return "", true
		}
		prefix := r
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if strings.HasPrefix(t, prefix) {
			return strings.TrimPrefix(t, prefix), true
		}
		return "", false
	}

	rSlash := strings.TrimRight(strings.ReplaceAll(root, `\`, "/"), "/")
	tSlash := strings.TrimRight(strings.ReplaceAll(target, `\`, "/"), "/")
	caseInsensitive := workspace.ClassifyPath(root) == workspace.PathWindowsNative ||
		workspace.ClassifyPath(target) == workspace.PathWindowsNative

	if caseInsensitive {
		if strings.EqualFold(rSlash, tSlash) {
			return "", true
		}
		prefix := strings.ToLower(rSlash) + "/"
		if strings.HasPrefix(strings.ToLower(tSlash), prefix) {
			return tSlash[len(rSlash)+1:], true
		}
		return "", false
	}

	if rSlash == tSlash {
		return "", true
	}
	if strings.HasPrefix(tSlash, rSlash+"/") {
		return tSlash[len(rSlash)+1:], true
	}
	return "", false
}

func cloneRows(in []VisibleRow) []VisibleRow {
	if len(in) == 0 {
		return nil
	}
	out := make([]VisibleRow, len(in))
	copy(out, in)
	return out
}
