package files

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/egoist/mygo/ui"
)

const (
	DefaultRowHeightDIP float32 = 30
	DefaultOverscanRows         = 4
)

var (
	ErrInvalidRoot      = errors.New("files: invalid root path")
	ErrNodeNotFound     = errors.New("files: node not found")
	ErrInvalidEntryName = errors.New("files: invalid entry name")
	ErrAlreadyExists    = errors.New("files: entry already exists")
	ErrRootProtected    = errors.New("files: cannot modify root directory")
	// ErrWSLDirectScanForbidden rejects direct \\wsl$ scans; WSL hosts must inject an in-distro DirReader.
	ErrWSLDirectScanForbidden = errors.New("files: direct \\\\wsl$ filesystem scan forbidden")
	errStaleTreeGen           = errors.New("files: stale tree generation")
)

type FileOperator interface {
	CreateFile(ctx context.Context, hostPath string) error
	CreateDir(ctx context.Context, hostPath string) error
	Rename(ctx context.Context, oldHostPath, newHostPath string) error
	Delete(ctx context.Context, hostPath string, isDir bool) error
}

type OSFileOperator struct{}

func checkOSPathAllowed(ctx context.Context, hostPath string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if _, isWSLUNC := wspath.ParseWSLUNC(hostPath); isWSLUNC {
		return fmt.Errorf("%w: %q", ErrWSLDirectScanForbidden, hostPath)
	}
	return nil
}

func (OSFileOperator) CreateFile(ctx context.Context, hostPath string) error {
	if err := checkOSPathAllowed(ctx, hostPath); err != nil {
		return err
	}
	f, err := os.OpenFile(hostPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %q", ErrAlreadyExists, hostPath)
		}
		return err
	}
	return f.Close()
}

func (OSFileOperator) CreateDir(ctx context.Context, hostPath string) error {
	if err := checkOSPathAllowed(ctx, hostPath); err != nil {
		return err
	}
	if err := os.Mkdir(hostPath, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %q", ErrAlreadyExists, hostPath)
		}
		return err
	}
	return nil
}

func (OSFileOperator) Rename(ctx context.Context, oldHostPath, newHostPath string) error {
	if err := checkOSPathAllowed(ctx, oldHostPath); err != nil {
		return err
	}
	if err := checkOSPathAllowed(ctx, newHostPath); err != nil {
		return err
	}
	oldInfo, err := os.Lstat(oldHostPath)
	if err != nil {
		return err
	}
	if newInfo, statErr := os.Lstat(newHostPath); statErr == nil {
		if !(os.SameFile(oldInfo, newInfo) && strings.EqualFold(filepath.Clean(oldHostPath), filepath.Clean(newHostPath))) {
			return fmt.Errorf("%w: %q", ErrAlreadyExists, newHostPath)
		}
	}
	return os.Rename(oldHostPath, newHostPath)
}

func (OSFileOperator) Delete(ctx context.Context, hostPath string, isDir bool) error {
	if err := checkOSPathAllowed(ctx, hostPath); err != nil {
		return err
	}
	if isDir {
		return os.RemoveAll(hostPath)
	}
	return os.Remove(hostPath)
}

type DirEntry struct {
	Name  string
	IsDir bool
	Size  int64
}

type DirReader interface {
	ReadDir(ctx context.Context, hostDir string) ([]DirEntry, error)
}

type DirReaderFunc func(ctx context.Context, hostDir string) ([]DirEntry, error)

func (f DirReaderFunc) ReadDir(ctx context.Context, hostDir string) ([]DirEntry, error) {
	return f(ctx, hostDir)
}

// OSDirReader reads local OS directories and rejects \\wsl$ / \\wsl.localhost UNC paths.
type OSDirReader struct{}

func (OSDirReader) ReadDir(ctx context.Context, hostDir string) ([]DirEntry, error) {
	if err := checkOSPathAllowed(ctx, hostDir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(hostDir)
	if err != nil {
		return nil, err
	}
	out := make([]DirEntry, 0, len(entries))
	for _, ent := range entries {
		out = append(out, DirEntry{
			Name:  ent.Name(),
			IsDir: ent.IsDir(),
		})
	}
	return out, nil
}

type StaticNode struct {
	Name     string
	IsDir    bool
	Size     int64
	Expanded bool
	Children []StaticNode
}

type VisibleRow struct {
	Path        string
	FullPath    string
	Name        string
	Depth       int
	IsDir       bool
	Expanded    bool
	Loading     bool
	HasChildren bool
	Category    FileCategory
}

type WindowSlice struct {
	Start       int
	End         int
	Total       int
	TotalHeight float32
	OffsetY     float32
	Rows        []VisibleRow
}

type SyncAction uint8

const (
	SyncNoop SyncAction = iota
	SyncSelected
	SyncRerooted
)

type SyncResult struct {
	Action       SyncAction
	Root         string
	SelectedPath string
	CWD          string
}

type RefreshStats struct {
	IncrementalRefreshes int
	FullRefreshes        int
	LastRefreshedDirs    []string
}

type TreeConfig struct {
	Host     workspace.Host
	Mapper   workspace.PathMapper
	Reader   DirReader
	Operator FileOperator
	Watcher  workspace.FileWatcher
	OnCopy   func(text string) error
	OnChange func()
}

type treeNode struct {
	path          string
	fullPath      string
	name          string
	isDir         bool
	category      FileCategory
	loaded        bool
	expanded      bool
	lastStatMtime int64
	children      []*treeNode
}

type TreeModel struct {
	host     workspace.Host
	mapper   workspace.PathMapper
	reader   DirReader
	operator FileOperator
	watcher  workspace.FileWatcher
	onCopy   func(string) error
	onChange func()

	mu          sync.RWMutex
	rootGen     uint64
	rootPath    string
	rootPending bool
	cwd         string
	root        *treeNode
	byPath      map[string]*treeNode
	loadingDirs map[string]bool
	refreshing  bool
	flat        []VisibleRow
	selected    string
	filterQuery string
	stats       RefreshStats

	uiCtx kit.ContextBinder

	watchMu     sync.Mutex
	watchCancel context.CancelFunc
	watchSub    workspace.Subscription
	watchDone   chan struct{}

	rowsSig     *ui.Signal[[]VisibleRow]
	selectedSig *ui.Signal[string]
	rootSig     *ui.Signal[string]
	cwdSig      *ui.Signal[string]
}

func NewTreeModel(cfg TreeConfig) *TreeModel {
	host := cfg.Host
	if host.Kind == "" {
		host = workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	}
	reader := cfg.Reader
	if reader == nil {
		reader = OSDirReader{}
	}
	operator := cfg.Operator
	if operator == nil {
		operator = OSFileOperator{}
	}
	mapper := cfg.Mapper
	if mapper == nil {
		mapper = wspath.DefaultPathMapper(host)
	}
	return &TreeModel{
		host:        host,
		mapper:      mapper,
		reader:      reader,
		operator:    operator,
		watcher:     cfg.Watcher,
		onCopy:      cfg.OnCopy,
		onChange:    cfg.OnChange,
		byPath:      make(map[string]*treeNode),
		loadingDirs: make(map[string]bool),
		rowsSig:     ui.NewSignalFunc([]VisibleRow(nil), func(_, _ []VisibleRow) bool { return false }),
		selectedSig: ui.NewSignal(""),
		rootSig:     ui.NewSignal(""),
		cwdSig:      ui.NewSignal(""),
	}
}

type treeSnapshot struct {
	rows     []VisibleRow
	selected string
	root     string
	cwd      string
}

func (m *TreeModel) rootGeneration() uint64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rootGen
}

func (m *TreeModel) IsDirLoading(relPath string) bool {
	rel := cleanRel(relPath)
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.loadingDirs[rel]
}

func (m *TreeModel) bindContext(c *ui.Context) func() {
	unbind := m.uiCtx.Bind(c)
	return func() {
		unbind()
		if !m.uiCtx.Mounted() {
			m.mu.Lock()
			clear(m.loadingDirs)
			m.refreshing = false
			m.mu.Unlock()
		}
	}
}

func (m *TreeModel) uiPoster() func(func()) {
	if m.uiCtx.Live() != nil {
		return func(fn func()) {
			m.uiCtx.Post(fn)
		}
	}
	if cur := ui.Current(); cur != nil {
		return cur.Post
	}
	return nil
}

func (m *TreeModel) installRoot(normRoot string, children []*treeNode) treeSnapshot {
	m.mu.Lock()
	snap := m.installRootLocked(normRoot, children)
	m.mu.Unlock()
	return snap
}

func (m *TreeModel) installRootEntries(normRoot string, entries []DirEntry) treeSnapshot {
	m.mu.Lock()
	children := m.mergeChildNodes("", normRoot, entries, nil)
	snap := m.installRootLocked(normRoot, children)
	m.mu.Unlock()
	return snap
}

func (m *TreeModel) installRootLocked(normRoot string, children []*treeNode) treeSnapshot {
	rootNode := &treeNode{
		path:     "",
		fullPath: normRoot,
		name:     baseNameForHost(normRoot, m.host.Kind),
		isDir:    true,
		category: CategoryFolder,
		loaded:   true,
		expanded: true,
		children: children,
	}
	m.rootGen++
	clear(m.loadingDirs)
	m.refreshing = false
	m.rootPath = normRoot
	m.rootPending = false
	m.cwd = normRoot
	m.root = rootNode
	m.selected = ""
	return m.rebuildSnapshotLocked()
}

func (m *TreeModel) Host() workspace.Host {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.host
}

func (m *TreeModel) Mapper() workspace.PathMapper {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.mapper
}

func (m *TreeModel) SetHost(host workspace.Host, mapper workspace.PathMapper, reader DirReader) {
	if host.Kind == "" {
		host = workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	}
	if reader == nil {
		reader = OSDirReader{}
	}
	if mapper == nil {
		mapper = wspath.DefaultPathMapper(host)
	}
	m.stopWatcher()
	m.mu.Lock()
	m.rootGen++
	clear(m.loadingDirs)
	m.refreshing = false
	m.rootPending = false
	m.host = host
	m.mapper = mapper
	m.reader = reader
	if host.Kind == workspace.HostLocal {
		m.operator = OSFileOperator{}
	}
	m.mu.Unlock()
}

func (m *TreeModel) Clear(host workspace.Host, mapper workspace.PathMapper, reader DirReader) {
	if host.Kind == "" {
		host = workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	}
	if reader == nil {
		reader = OSDirReader{}
	}
	if mapper == nil {
		mapper = wspath.DefaultPathMapper(host)
	}
	m.stopWatcher()
	m.mu.Lock()
	m.rootGen++
	m.host = host
	m.mapper = mapper
	m.reader = reader
	if host.Kind == workspace.HostLocal {
		m.operator = OSFileOperator{}
	}
	m.rootPath = ""
	m.rootPending = false
	m.cwd = ""
	m.root = nil
	clear(m.byPath)
	clear(m.loadingDirs)
	m.refreshing = false
	m.flat = m.flat[:0]
	m.selected = ""
	m.filterQuery = ""
	m.stats = RefreshStats{}
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.publishSnapshot(snap)
}

func (m *TreeModel) SetOperator(op FileOperator) {
	if op == nil {
		op = OSFileOperator{}
	}
	m.mu.Lock()
	m.operator = op
	m.mu.Unlock()
}

func (m *TreeModel) FilterQuery() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.filterQuery
}

func (m *TreeModel) SetFilter(query string) {
	trimmed := strings.TrimSpace(query)
	m.mu.Lock()
	if m.filterQuery == trimmed {
		m.mu.Unlock()
		return
	}
	m.filterQuery = trimmed
	m.rebuildFlatOnlyLocked()
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.publishSnapshot(snap)
}

func (m *TreeModel) RowByPath(relPath string) (VisibleRow, bool) {
	rel := cleanRel(relPath)
	m.mu.RLock()
	defer m.mu.RUnlock()
	node := m.byPath[rel]
	if node == nil || rel == "" {
		return VisibleRow{}, false
	}
	return VisibleRow{
		Path:        node.path,
		FullPath:    node.fullPath,
		Name:        node.name,
		IsDir:       node.isDir,
		Expanded:    node.expanded,
		Loading:     node.isDir && m.loadingDirs[node.path],
		HasChildren: node.isDir && (!node.loaded || len(node.children) > 0),
		Category:    node.category,
	}, true
}

func (m *TreeModel) NormalizeRoot(rawRoot string) (string, error) {
	return m.normalizeHostPath(rawRoot)
}

func (m *TreeModel) ApplyRootEntries(rawRoot string, entries []DirEntry) error {
	normRoot, err := m.normalizeHostPath(rawRoot)
	if err != nil {
		return err
	}
	snap := m.installRootEntries(normRoot, entries)
	m.syncSignals(snap)
	m.notifyChange()
	return nil
}

// HasPendingRoot reports whether a deferred root path has not yet been read from disk.
func (m *TreeModel) HasPendingRoot() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rootPending && m.rootPath != ""
}

// SetRootDeferred records rawRoot without walking the directory until EnsureRootLoaded or SetRoot runs.
func (m *TreeModel) SetRootDeferred(rawRoot string) error {
	normRoot, err := m.normalizeHostPath(rawRoot)
	if err != nil {
		return err
	}
	m.stopWatcher()
	m.mu.Lock()
	m.rootGen++
	clear(m.byPath)
	clear(m.loadingDirs)
	m.refreshing = false
	m.rootPath = normRoot
	m.rootPending = true
	m.cwd = normRoot
	m.root = nil
	m.flat = m.flat[:0]
	m.selected = ""
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.syncSignals(snap)
	return nil
}

// EnsureRootLoaded materializes a deferred root directory if pending.
func (m *TreeModel) EnsureRootLoaded(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	pending := m.rootPending
	root := m.rootPath
	m.mu.RUnlock()
	if !pending || root == "" {
		return nil
	}
	return m.SetRoot(ctx, root)
}

func (m *TreeModel) SetRoot(ctx context.Context, rawRoot string) error {
	normRoot, err := m.normalizeHostPath(rawRoot)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	m.mu.RLock()
	reader := m.reader
	m.mu.RUnlock()
	entries, err := reader.ReadDir(ctx, normRoot)
	if err != nil {
		return err
	}

	snap := m.installRootEntries(normRoot, entries)
	m.syncSignals(snap)

	if m.watcher != nil {
		if err := m.BindWatcher(ctx, m.watcher); err != nil {
			return err
		}
	}
	m.notifyChange()
	return nil
}

func (m *TreeModel) LoadStaticNodes(rawRoot string, children []StaticNode) error {
	normRoot, err := m.normalizeHostPath(rawRoot)
	if err != nil {
		return err
	}
	hostKind := m.Host().Kind
	snap := m.installRoot(normRoot, buildStaticChildren("", normRoot, children, hostKind))
	m.publishSnapshot(snap)
	return nil
}

func buildStaticChildren(parentRel, parentFull string, items []StaticNode, hostKind workspace.HostKind) []*treeNode {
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
		full := joinHostPath(parentFull, name, hostKind)
		node := &treeNode{
			path:     rel,
			fullPath: full,
			name:     name,
			isDir:    it.IsDir,
			category: ClassifyFile(name, it.IsDir),
			loaded:   it.IsDir && (it.Expanded || len(it.Children) > 0),
			expanded: it.IsDir && it.Expanded,
		}
		if it.IsDir && len(it.Children) > 0 {
			node.children = buildStaticChildren(rel, full, it.Children, hostKind)
		}
		out = append(out, node)
	}
	sortTreeNodes(out)
	return out
}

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
	reader := m.reader
	gen := m.rootGen
	m.mu.RUnlock()

	var loadedEntries []DirEntry
	if needLoad {
		var err error
		loadedEntries, err = reader.ReadDir(ctx, hostDir)
		if err != nil {
			return err
		}
	}

	m.mu.Lock()
	if m.rootGen != gen {
		m.mu.Unlock()
		return nil
	}
	node = m.byPath[rel]
	if node == nil {
		m.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrNodeNotFound, relPath)
	}
	if needLoad && !node.loaded {
		node.children = m.mergeChildNodes(node.path, node.fullPath, loadedEntries, nil)
		node.loaded = true
	}
	node.expanded = expanded
	snap := m.rebuildSnapshotLocked()
	m.mu.Unlock()

	m.publishSnapshot(snap)
	return nil
}

// SetExpandedAsync expands or collapses relPath without blocking the UI thread for remote hosts.
func (m *TreeModel) SetExpandedAsync(relPath string, expanded bool, postUI func(func()), onDone func(error)) {
	rel := cleanRel(relPath)
	m.mu.Lock()
	node := m.byPath[rel]
	if node == nil {
		m.mu.Unlock()
		if onDone != nil {
			onDone(fmt.Errorf("%w: %q", ErrNodeNotFound, relPath))
		}
		return
	}
	if !node.isDir {
		m.mu.Unlock()
		if onDone != nil {
			onDone(nil)
		}
		return
	}
	if !expanded || node.loaded {
		node.expanded = expanded
		snap := m.rebuildSnapshotLocked()
		m.mu.Unlock()
		m.publishSnapshot(snap)
		if onDone != nil {
			onDone(nil)
		}
		return
	}
	hostKind := m.host.Kind
	if hostKind == workspace.HostLocal || postUI == nil {
		m.mu.Unlock()
		err := m.SetExpanded(context.Background(), rel, true)
		if onDone != nil {
			onDone(err)
		}
		return
	}
	if m.loadingDirs[rel] {
		m.mu.Unlock()
		return
	}
	if m.loadingDirs == nil {
		m.loadingDirs = make(map[string]bool)
	}
	m.loadingDirs[rel] = true
	gen := m.rootGen
	hostDir := node.fullPath
	reader := m.reader
	snap := m.rebuildSnapshotLocked()
	m.mu.Unlock()
	m.publishSnapshot(snap)

	go func() {
		entries, err := reader.ReadDir(context.Background(), hostDir)
		if m.rootGeneration() != gen {
			return
		}
		postUI(func() {
			m.mu.Lock()
			if m.rootGen != gen {
				m.mu.Unlock()
				return
			}
			delete(m.loadingDirs, rel)
			if err != nil {
				snap := m.rebuildSnapshotLocked()
				m.mu.Unlock()
				m.publishSnapshot(snap)
				if onDone != nil {
					onDone(err)
				}
				return
			}
			node := m.byPath[rel]
			if node == nil || !node.isDir {
				snap := m.rebuildSnapshotLocked()
				m.mu.Unlock()
				m.publishSnapshot(snap)
				if onDone != nil {
					onDone(fmt.Errorf("%w: %q", ErrNodeNotFound, relPath))
				}
				return
			}
			if !node.loaded {
				node.children = m.mergeChildNodes(node.path, node.fullPath, entries, nil)
				node.loaded = true
			}
			node.expanded = true
			snap := m.rebuildSnapshotLocked()
			m.mu.Unlock()
			m.publishSnapshot(snap)
			if onDone != nil {
				onDone(nil)
			}
		})
	}()
}

// ToggleExpandAsync toggles relPath expansion, offloading unloaded remote directory reads off the UI thread.
func (m *TreeModel) ToggleExpandAsync(relPath string, postUI func(func()), onDone func(bool, error)) {
	rel := cleanRel(relPath)
	m.mu.RLock()
	node := m.byPath[rel]
	if node == nil {
		m.mu.RUnlock()
		if onDone != nil {
			onDone(false, fmt.Errorf("%w: %q", ErrNodeNotFound, relPath))
		}
		return
	}
	if !node.isDir {
		m.mu.RUnlock()
		if onDone != nil {
			onDone(false, nil)
		}
		return
	}
	if m.loadingDirs[rel] {
		m.mu.RUnlock()
		return
	}
	next := !node.expanded
	m.mu.RUnlock()
	m.SetExpandedAsync(rel, next, postUI, func(err error) {
		if onDone != nil {
			if err != nil {
				onDone(false, err)
				return
			}
			onDone(next, nil)
		}
	})
}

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

func (m *TreeModel) SelectedPath() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.selected
}

func (m *TreeModel) Root() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rootPath
}

func (m *TreeModel) ActiveCWD() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cwd
}

func (m *TreeModel) SyncFromOSC7(ctx context.Context, ev terminal.OSC7Event) (SyncResult, error) {
	if strings.TrimSpace(ev.Path) == "" {
		return SyncResult{Action: SyncNoop}, nil
	}
	return m.SyncCWD(ctx, ev.Path)
}

// SyncCWD expands and selects cwd if inside the current root, or re-roots and rebinds the watcher otherwise.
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
	hostKind := m.host.Kind
	m.mu.RUnlock()

	var rel string
	var inside bool
	if hasRoot {
		rel, inside = relativeHostPath(curRoot, normCWD, hostKind)
	}
	if !hasRoot || !inside {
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

	parts := strings.Split(rel, "/")
	prefix := ""
	for i, part := range parts {
		prefix = joinRel(prefix, part)
		if i < len(parts)-1 {
			if err := m.SetExpanded(ctx, prefix, true); err != nil {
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

// BindWatcher watches the current root until Close or the next BindWatcher call.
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

// ApplyChanges refreshes only loaded/expanded directories affected by changes (never collapsed subtrees).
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

func (m *TreeModel) Refresh(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return m.refreshDirs(ctx, m.loadedDirectories(), true)
}

func (m *TreeModel) RefreshDir(ctx context.Context, relDir string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return m.refreshDirs(ctx, []string{cleanRel(relDir)}, false)
}

func (m *TreeModel) ReadLoadedDirs(ctx context.Context) (map[string][]DirEntry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	listings, _, _, err := m.readDirSnapshots(ctx, m.loadedDirectories())
	if err != nil && ctx.Err() == nil {
		if _, rootOK := listings[""]; rootOK {
			return listings, nil
		}
	}
	return listings, err
}

func (m *TreeModel) ReadLoadedDirsIfChanged(ctx context.Context) (map[string][]DirEntry, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	relDirs := m.loadedDirectories()
	if len(relDirs) == 0 {
		return nil, false, nil
	}
	m.mu.RLock()
	_, isOS := m.reader.(OSDirReader)
	if !isOS {
		_, isOS = m.reader.(*OSDirReader)
	}
	type dirStatCheck struct {
		rel      string
		fullPath string
		prevMT   int64
	}
	var checks []dirStatCheck
	if isOS {
		checks = make([]dirStatCheck, 0, len(relDirs))
		for _, rel := range relDirs {
			if node := m.byPath[rel]; node != nil && node.isDir {
				checks = append(checks, dirStatCheck{
					rel:      rel,
					fullPath: node.fullPath,
					prevMT:   node.lastStatMtime,
				})
			}
		}
	}
	m.mu.RUnlock()

	var statMtimes map[string]int64
	if isOS && len(checks) > 0 {
		statMtimes = make(map[string]int64, len(checks))
		anyChanged := false
		for _, ck := range checks {
			info, err := os.Stat(ck.fullPath)
			if err != nil {
				anyChanged = true
				continue
			}
			mt := info.ModTime().UnixNano()
			statMtimes[ck.rel] = mt
			if ck.prevMT == 0 || ck.prevMT != mt {
				anyChanged = true
			}
		}
		if !anyChanged {
			return nil, false, nil
		}
	}

	listings, err := m.ReadLoadedDirs(ctx)
	if len(statMtimes) > 0 {
		m.mu.Lock()
		for rel, mt := range statMtimes {
			if node := m.byPath[rel]; node != nil && node.isDir {
				node.lastStatMtime = mt
			}
		}
		m.mu.Unlock()
	}
	if len(listings) == 0 {
		return nil, false, err
	}
	if !m.wouldChangeLoadedDirs(listings) {
		return nil, false, err
	}
	return listings, true, err
}

func (m *TreeModel) wouldChangeLoadedDirs(listings map[string][]DirEntry) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for rel, entries := range listings {
		node := m.byPath[rel]
		if node == nil || !node.isDir {
			continue
		}
		if !dirEntriesMatchNodes(entries, node.children) {
			return true
		}
	}
	return false
}

func compareNodeOrder(aIsDir bool, aName string, bIsDir bool, bName string) int {
	if aIsDir != bIsDir {
		if aIsDir {
			return -1
		}
		return 1
	}
	if cmp := compareFoldName(aName, bName); cmp != 0 {
		return cmp
	}
	return strings.Compare(aName, bName)
}

func findSortedNode(nodes []*treeNode, isDir bool, name string) int {
	lo, hi := 0, len(nodes)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		cmp := compareNodeOrder(nodes[mid].isDir, nodes[mid].name, isDir, name)
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(nodes) && nodes[lo].isDir == isDir && nodes[lo].name == name {
		return lo
	}
	return -1
}

func dirEntriesMatchNodes(entries []DirEntry, prev []*treeNode) bool {
	validCount := 0
	for _, ent := range entries {
		name := strings.TrimSpace(ent.Name)
		if name == "" || name == "." || name == ".." {
			continue
		}
		validCount++
	}
	if validCount != len(prev) {
		return false
	}
	if validCount == 0 {
		return true
	}
	numDirs := 0
	for numDirs < len(prev) && prev[numDirs].isDir {
		numDirs++
	}
	var stackSeen [512]bool
	var seen []bool
	if len(prev) <= len(stackSeen) {
		seen = stackSeen[:len(prev)]
	} else {
		seen = make([]bool, len(prev))
	}
	dirCursor := 0
	fileCursor := numDirs
	for _, ent := range entries {
		name := strings.TrimSpace(ent.Name)
		if name == "" || name == "." || name == ".." {
			continue
		}
		idx := -1
		if ent.IsDir {
			if dirCursor < numDirs && prev[dirCursor].name == name && !seen[dirCursor] {
				idx = dirCursor
				dirCursor++
			} else {
				idx = findSortedNode(prev[:numDirs], true, name)
			}
		} else {
			if fileCursor < len(prev) && prev[fileCursor].name == name && !seen[fileCursor] {
				idx = fileCursor
				fileCursor++
			} else if relIdx := findSortedNode(prev[numDirs:], false, name); relIdx >= 0 {
				idx = numDirs + relIdx
			}
		}
		if idx < 0 || seen[idx] {
			return false
		}
		seen[idx] = true
	}
	return true
}

func hasChildDir(entries []DirEntry, name string) bool {
	for _, ent := range entries {
		if ent.IsDir && strings.TrimSpace(ent.Name) == name {
			return true
		}
	}
	return false
}

func (m *TreeModel) readDirSnapshots(ctx context.Context, relDirs []string) (map[string][]DirEntry, []string, uint64, error) {
	if len(relDirs) == 0 {
		return nil, nil, 0, nil
	}
	type dirSnapshot struct {
		rel      string
		hostPath string
	}
	targets := make([]dirSnapshot, 0, len(relDirs))
	m.mu.RLock()
	reader := m.reader
	gen := m.rootGen
	for _, rel := range relDirs {
		if node := m.byPath[rel]; node != nil && node.isDir {
			targets = append(targets, dirSnapshot{rel: rel, hostPath: node.fullPath})
		}
	}
	m.mu.RUnlock()
	if len(targets) == 0 {
		return nil, nil, gen, nil
	}
	listings := make(map[string][]DirEntry, len(targets))
	refreshed := make([]string, 0, len(targets))
	pruned := make(map[string]bool)
	var firstErr error
	for _, target := range targets {
		if target.rel != "" {
			parent := parentRel(target.rel)
			if pruned[parent] {
				pruned[target.rel] = true
				continue
			}
			if parentEntries, ok := listings[parent]; ok && !hasChildDir(parentEntries, path.Base(target.rel)) {
				pruned[target.rel] = true
				continue
			}
		}
		entries, err := reader.ReadDir(ctx, target.hostPath)
		if err != nil {
			if ctx.Err() != nil {
				if firstErr == nil {
					firstErr = err
				}
				break
			}
			if target.rel != "" && errors.Is(err, os.ErrNotExist) {
				pruned[target.rel] = true
				_, rootOK := listings[""]
				_, parentOK := listings[parentRel(target.rel)]
				if rootOK || parentOK {
					continue
				}
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		listings[target.rel] = entries
		refreshed = append(refreshed, target.rel)
	}
	return listings, refreshed, gen, firstErr
}

func (m *TreeModel) ApplyLoadedDirs(listings map[string][]DirEntry) bool {
	if len(listings) == 0 {
		return false
	}
	m.mu.Lock()
	changed := false
	for rel, entries := range listings {
		node := m.byPath[rel]
		if node == nil || !node.isDir {
			continue
		}
		next := m.mergeChildNodes(node.path, node.fullPath, entries, node.children)
		if !treeNodeSlicesEqual(node.children, next) {
			node.children = next
			changed = true
		}
		node.loaded = true
	}
	if !changed {
		m.mu.Unlock()
		return false
	}
	m.rebuildIndexAndFlatLocked()
	if m.selected != "" && m.byPath[m.selected] == nil {
		m.selected = ""
	}
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.publishSnapshot(snap)
	return true
}

func treeNodeSlicesEqual(a, b []*treeNode) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].name != b[i].name || a[i].isDir != b[i].isDir {
			return false
		}
	}
	return true
}

func ValidateEntryName(name string, hostKind workspace.HostKind) (string, error) {
	clean := strings.TrimSpace(name)
	if clean == "" || clean == "." || clean == ".." {
		return "", fmt.Errorf("%w: empty or reserved name", ErrInvalidEntryName)
	}
	if strings.ContainsAny(clean, `/\`+"\x00\r\n") {
		return "", fmt.Errorf("%w: %q contains path separator or control byte", ErrInvalidEntryName, name)
	}
	if hostKind == workspace.HostLocal && strings.ContainsAny(clean, `:*?"<>|`) {
		return "", fmt.Errorf("%w: %q contains invalid filename character", ErrInvalidEntryName, name)
	}
	return clean, nil
}

type childMutationFn func(
	ctx context.Context,
	op FileOperator,
	reader DirReader,
	parentFull string,
	hostKind workspace.HostKind,
) ([]DirEntry, error)

func (m *TreeModel) runChildOpSync(
	ctx context.Context,
	parentRel, selectRel string,
	expandParent bool,
	fn childMutationFn,
) (VisibleRow, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	parent := cleanRel(parentRel)
	m.mu.RLock()
	pNode := m.byPath[parent]
	hostKind := m.host.Kind
	op := m.operator
	reader := m.reader
	var pFull string
	if pNode != nil && pNode.isDir {
		pFull = pNode.fullPath
	}
	m.mu.RUnlock()
	if pFull == "" {
		return VisibleRow{}, fmt.Errorf("%w: %q", ErrNodeNotFound, parentRel)
	}
	entries, err := fn(ctx, op, reader, pFull, hostKind)
	if err != nil {
		return VisibleRow{}, err
	}
	return m.applyDirRefreshAndSelect(parent, entries, selectRel, expandParent)
}

func makeCreateMutation(cleanName string, isDir bool) childMutationFn {
	return func(ctx context.Context, op FileOperator, reader DirReader, pFull string, hk workspace.HostKind) ([]DirEntry, error) {
		target := joinHostPath(pFull, cleanName, hk)
		var err error
		if isDir {
			err = op.CreateDir(ctx, target)
		} else {
			err = op.CreateFile(ctx, target)
		}
		if err != nil {
			return nil, err
		}
		return reader.ReadDir(ctx, pFull)
	}
}

func (m *TreeModel) prepareRename(relPath, newName string) (parent, cleanName, oldFull string, noop bool, err error) {
	rel := cleanRel(relPath)
	if rel == "" {
		return "", "", "", false, ErrRootProtected
	}
	m.mu.RLock()
	node := m.byPath[rel]
	hostKind := m.host.Kind
	var oldName string
	if node != nil {
		oldFull = node.fullPath
		oldName = node.name
	}
	m.mu.RUnlock()
	if node == nil {
		return "", "", "", false, fmt.Errorf("%w: %q", ErrNodeNotFound, relPath)
	}
	cleanName, err = ValidateEntryName(newName, hostKind)
	if err != nil {
		return "", "", "", false, err
	}
	if cleanName == oldName {
		return parentRel(rel), cleanName, oldFull, true, nil
	}
	return parentRel(rel), cleanName, oldFull, false, nil
}

func (m *TreeModel) prepareDelete(relPath string) (parent, targetFull string, isDir bool, err error) {
	rel := cleanRel(relPath)
	if rel == "" {
		return "", "", false, ErrRootProtected
	}
	m.mu.RLock()
	node := m.byPath[rel]
	if node != nil {
		targetFull = node.fullPath
		isDir = node.isDir
	}
	m.mu.RUnlock()
	if node == nil {
		return "", "", false, fmt.Errorf("%w: %q", ErrNodeNotFound, relPath)
	}
	return parentRel(rel), targetFull, isDir, nil
}

func (m *TreeModel) CreateFile(ctx context.Context, parentRel, name string) (VisibleRow, error) {
	return m.createChild(ctx, parentRel, name, false)
}

func (m *TreeModel) CreateDir(ctx context.Context, parentRel, name string) (VisibleRow, error) {
	return m.createChild(ctx, parentRel, name, true)
}

func (m *TreeModel) createChild(ctx context.Context, parentRel, name string, isDir bool) (VisibleRow, error) {
	parent := cleanRel(parentRel)
	cleanName, err := ValidateEntryName(name, m.Host().Kind)
	if err != nil {
		return VisibleRow{}, err
	}
	return m.runChildOpSync(ctx, parent, joinRel(parent, cleanName), true, makeCreateMutation(cleanName, isDir))
}

func (m *TreeModel) Rename(ctx context.Context, relPath, newName string) (VisibleRow, error) {
	parent, cleanName, oldFull, noop, err := m.prepareRename(relPath, newName)
	if err != nil {
		return VisibleRow{}, err
	}
	if noop {
		row, _ := m.RowByPath(cleanRel(relPath))
		return row, nil
	}
	return m.runChildOpSync(ctx, parent, joinRel(parent, cleanName), false,
		func(ctx context.Context, op FileOperator, reader DirReader, pFull string, hk workspace.HostKind) ([]DirEntry, error) {
			if err := op.Rename(ctx, oldFull, joinHostPath(pFull, cleanName, hk)); err != nil {
				return nil, err
			}
			return reader.ReadDir(ctx, pFull)
		})
}

func (m *TreeModel) Delete(ctx context.Context, relPath string) error {
	parent, targetFull, isDir, err := m.prepareDelete(relPath)
	if err != nil {
		return err
	}
	_, err = m.runChildOpSync(ctx, parent, "", false,
		func(ctx context.Context, op FileOperator, reader DirReader, pFull string, _ workspace.HostKind) ([]DirEntry, error) {
			if err := op.Delete(ctx, targetFull, isDir); err != nil {
				return nil, err
			}
			return reader.ReadDir(ctx, pFull)
		})
	return err
}

func (m *TreeModel) applyDirRefreshAndSelect(
	parentRel string,
	entries []DirEntry,
	selectRel string,
	expandParent bool,
) (VisibleRow, error) {
	return m.applyDirRefreshAndSelectIfGen(0, false, parentRel, entries, selectRel, expandParent)
}

func (m *TreeModel) applyDirRefreshAndSelectIfGen(
	wantGen uint64,
	checkGen bool,
	parentRel string,
	entries []DirEntry,
	selectRel string,
	expandParent bool,
) (VisibleRow, error) {
	m.mu.Lock()
	if checkGen && m.rootGen != wantGen {
		m.mu.Unlock()
		return VisibleRow{}, errStaleTreeGen
	}
	pNode := m.byPath[parentRel]
	if pNode == nil || !pNode.isDir {
		m.mu.Unlock()
		return VisibleRow{}, fmt.Errorf("%w: %q", ErrNodeNotFound, parentRel)
	}
	pNode.children = m.mergeChildNodes(pNode.path, pNode.fullPath, entries, pNode.children)
	pNode.loaded = true
	if expandParent {
		pNode.expanded = true
	}
	m.rebuildIndexAndFlatLocked()
	if selectRel != "" && m.byPath[selectRel] != nil {
		m.selected = selectRel
	} else if m.selected != "" && m.byPath[m.selected] == nil {
		m.selected = ""
	}
	var outRow VisibleRow
	if selectRel != "" {
		if n := m.byPath[selectRel]; n != nil {
			outRow = VisibleRow{
				Path:        n.path,
				FullPath:    n.fullPath,
				Name:        n.name,
				IsDir:       n.isDir,
				Expanded:    n.expanded,
				Loading:     n.isDir && m.loadingDirs[n.path],
				HasChildren: n.isDir && (!n.loaded || len(n.children) > 0),
				Category:    n.category,
			}
		}
	}
	snap := m.snapshotLocked()
	m.mu.Unlock()
	m.publishSnapshot(snap)
	return outRow, nil
}

func (m *TreeModel) runChildOpAsync(
	parentRel string,
	selectRel string,
	expandParent bool,
	postUI func(func()),
	opFn func(ctx context.Context, op FileOperator, reader DirReader, pNodeFull string, hostKind workspace.HostKind) ([]DirEntry, error),
	onDone func(VisibleRow, error),
) {
	parent := cleanRel(parentRel)
	m.mu.RLock()
	pNode := m.byPath[parent]
	hostKind := m.host.Kind
	op := m.operator
	reader := m.reader
	gen := m.rootGen
	var pNodeFull string
	if pNode != nil {
		pNodeFull = pNode.fullPath
	}
	m.mu.RUnlock()
	if pNode == nil || !pNode.isDir {
		if onDone != nil {
			onDone(VisibleRow{}, fmt.Errorf("%w: %q", ErrNodeNotFound, parentRel))
		}
		return
	}
	if hostKind == workspace.HostLocal || postUI == nil {
		entries, err := opFn(context.Background(), op, reader, pNodeFull, hostKind)
		if err != nil {
			if onDone != nil {
				onDone(VisibleRow{}, err)
			}
			return
		}
		row, applyErr := m.applyDirRefreshAndSelectIfGen(gen, true, parent, entries, selectRel, expandParent)
		if errors.Is(applyErr, errStaleTreeGen) {
			return
		}
		if onDone != nil {
			onDone(row, applyErr)
		}
		return
	}
	go func() {
		entries, err := opFn(context.Background(), op, reader, pNodeFull, hostKind)
		if m.rootGeneration() != gen {
			return
		}
		postUI(func() {
			if m.rootGeneration() != gen {
				return
			}
			if err != nil {
				if onDone != nil {
					onDone(VisibleRow{}, err)
				}
				return
			}
			row, applyErr := m.applyDirRefreshAndSelectIfGen(gen, true, parent, entries, selectRel, expandParent)
			if errors.Is(applyErr, errStaleTreeGen) {
				return
			}
			if onDone != nil {
				onDone(row, applyErr)
			}
		})
	}()
}

func (m *TreeModel) CreateChildAsync(
	parentRel, name string,
	isDir bool,
	postUI func(func()),
	onDone func(VisibleRow, error),
) {
	parent := cleanRel(parentRel)
	cleanName, err := ValidateEntryName(name, m.Host().Kind)
	if err != nil {
		if onDone != nil {
			onDone(VisibleRow{}, err)
		}
		return
	}
	m.runChildOpAsync(parent, joinRel(parent, cleanName), true, postUI, makeCreateMutation(cleanName, isDir), onDone)
}

func (m *TreeModel) RenameAsync(relPath, newName string, postUI func(func()), onDone func(VisibleRow, error)) {
	parent, cleanName, oldFull, noop, err := m.prepareRename(relPath, newName)
	if err != nil {
		if onDone != nil {
			onDone(VisibleRow{}, err)
		}
		return
	}
	if noop {
		if onDone != nil {
			row, _ := m.RowByPath(cleanRel(relPath))
			onDone(row, nil)
		}
		return
	}
	m.runChildOpAsync(parent, joinRel(parent, cleanName), false, postUI,
		func(ctx context.Context, op FileOperator, reader DirReader, pFull string, hk workspace.HostKind) ([]DirEntry, error) {
			if err := op.Rename(ctx, oldFull, joinHostPath(pFull, cleanName, hk)); err != nil {
				return nil, err
			}
			return reader.ReadDir(ctx, pFull)
		}, onDone)
}

func (m *TreeModel) DeleteAsync(relPath string, postUI func(func()), onDone func(error)) {
	parent, targetFull, isDir, err := m.prepareDelete(relPath)
	if err != nil {
		if onDone != nil {
			onDone(err)
		}
		return
	}
	m.runChildOpAsync(parent, "", false, postUI,
		func(ctx context.Context, op FileOperator, reader DirReader, pFull string, _ workspace.HostKind) ([]DirEntry, error) {
			if err := op.Delete(ctx, targetFull, isDir); err != nil {
				return nil, err
			}
			return reader.ReadDir(ctx, pFull)
		}, func(_ VisibleRow, err error) {
			if onDone != nil {
				onDone(err)
			}
		})
}

// RefreshAsync refreshes loaded directories asynchronously for remote hosts with deduplication and generation guard.
func (m *TreeModel) RefreshAsync(postUI func(func()), onDone func(error)) {
	m.mu.Lock()
	hostKind := m.host.Kind
	if hostKind == workspace.HostLocal || postUI == nil {
		m.mu.Unlock()
		err := m.Refresh(context.Background())
		if onDone != nil {
			onDone(err)
		}
		return
	}
	if m.refreshing {
		m.mu.Unlock()
		return
	}
	m.refreshing = true
	gen := m.rootGen
	m.mu.Unlock()

	dirs := m.loadedDirectories()
	go func() {
		listings, refreshed, readGen, firstErr := m.readDirSnapshots(context.Background(), dirs)
		if readGen != gen || m.rootGeneration() != gen {
			return
		}
		postUI(func() {
			m.mu.Lock()
			if m.rootGen != gen {
				m.mu.Unlock()
				return
			}
			m.refreshing = false
			if len(listings) == 0 && firstErr == nil {
				m.mu.Unlock()
				if onDone != nil {
					onDone(nil)
				}
				return
			}
			for _, rel := range refreshed {
				node := m.byPath[rel]
				if node == nil || !node.isDir {
					continue
				}
				node.children = m.mergeChildNodes(node.path, node.fullPath, listings[rel], node.children)
				node.loaded = true
			}
			m.rebuildIndexAndFlatLocked()
			if m.selected != "" && m.byPath[m.selected] == nil {
				m.selected = ""
			}
			m.stats.FullRefreshes++
			m.stats.LastRefreshedDirs = append([]string(nil), refreshed...)
			snap := m.snapshotLocked()
			m.mu.Unlock()
			m.publishSnapshot(snap)
			if onDone != nil {
				onDone(firstErr)
			}
		})
	}()
}

func (m *TreeModel) RefreshDirAsync(relDir string, postUI func(func()), onDone func(error)) {
	m.runChildOpAsync(relDir, "", false, postUI,
		func(ctx context.Context, _ FileOperator, reader DirReader, pFull string, _ workspace.HostKind) ([]DirEntry, error) {
			return reader.ReadDir(ctx, pFull)
		}, func(_ VisibleRow, err error) {
			if onDone != nil {
				onDone(err)
			}
		})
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
	listings, refreshed, gen, firstErr := m.readDirSnapshots(ctx, relDirs)
	if len(listings) == 0 && firstErr == nil {
		return nil
	}

	m.mu.Lock()
	if m.rootGen != gen {
		m.mu.Unlock()
		return nil
	}
	for _, rel := range refreshed {
		node := m.byPath[rel]
		if node == nil || !node.isDir {
			continue
		}
		node.children = m.mergeChildNodes(node.path, node.fullPath, listings[rel], node.children)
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

	snap := m.snapshotLocked()
	m.mu.Unlock()

	m.publishSnapshot(snap)
	return firstErr
}

// CopyPath formats relPath (or root when empty) via PathMapper.ClipboardForm (Linux paths on WSL) and calls OnCopy.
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
	return m.copyFormatted(raw)
}

func (m *TreeModel) CopySelectedPath() (string, error) {
	return m.CopyPath(m.SelectedPath())
}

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
	return m.copyFormatted(rel)
}

func (m *TreeModel) copyFormatted(raw string) (string, error) {
	formatted := m.Mapper().ClipboardForm(raw)
	if m.onCopy != nil {
		if err := m.onCopy(formatted); err != nil {
			return formatted, err
		}
	}
	return formatted, nil
}

func (m *TreeModel) VisibleCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.flat)
}

func (m *TreeModel) VisibleRows() []VisibleRow {
	if m.HasPendingRoot() {
		_ = m.EnsureRootLoaded(context.Background())
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneRows(m.flat)
}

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

func (m *TreeModel) Stats() RefreshStats {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := m.stats
	out.LastRefreshedDirs = append([]string(nil), m.stats.LastRefreshedDirs...)
	return out
}

func (m *TreeModel) Close() error {
	m.stopWatcher()
	m.mu.Lock()
	m.rootGen++
	m.rootPath = ""
	m.rootPending = false
	m.cwd = ""
	m.root = nil
	clear(m.byPath)
	clear(m.loadingDirs)
	m.refreshing = false
	m.flat = nil
	m.selected = ""
	m.filterQuery = ""
	m.mu.Unlock()
	return nil
}

func (m *TreeModel) mergeChildNodes(
	parentRel, parentFull string,
	entries []DirEntry,
	prev []*treeNode,
) []*treeNode {
	if len(entries) == 0 {
		return nil
	}
	var prevByName map[string]*treeNode
	if len(prev) > 0 {
		prevByName = make(map[string]*treeNode, len(prev))
		for _, old := range prev {
			prevByName[old.name] = old
		}
	}
	out := make([]*treeNode, 0, len(entries))
	for _, ent := range entries {
		name := strings.TrimSpace(ent.Name)
		if name == "" || name == "." || name == ".." {
			continue
		}
		if existing, ok := prevByName[name]; ok && existing.isDir == ent.IsDir {
			out = append(out, existing)
			continue
		}
		out = append(out, &treeNode{
			path:     joinRel(parentRel, name),
			fullPath: joinHostPath(parentFull, name, m.host.Kind),
			name:     name,
			isDir:    ent.IsDir,
			category: ClassifyFile(name, ent.IsDir),
		})
	}
	sortTreeNodes(out)
	return out
}

func (m *TreeModel) snapshotLocked() treeSnapshot {
	return treeSnapshot{
		rows:     cloneRows(m.flat),
		selected: m.selected,
		root:     m.rootPath,
		cwd:      m.cwd,
	}
}

func (m *TreeModel) rebuildSnapshotLocked() treeSnapshot {
	m.rebuildIndexAndFlatLocked()
	return m.snapshotLocked()
}

func (m *TreeModel) rebuildIndexAndFlatLocked() {
	if m.byPath == nil {
		m.byPath = make(map[string]*treeNode, max(len(m.flat)+1, 16))
	} else {
		clear(m.byPath)
	}
	m.flat = m.flat[:0]
	if m.root == nil {
		return
	}
	m.byPath[""] = m.root
	m.walkAndBuildLocked(true)
}

func (m *TreeModel) rebuildFlatOnlyLocked() {
	m.flat = m.flat[:0]
	if m.root == nil {
		return
	}
	if m.byPath == nil {
		m.byPath = make(map[string]*treeNode, 16)
		m.byPath[""] = m.root
	}
	m.walkAndBuildLocked(false)
}

func (m *TreeModel) walkAndBuildLocked(indexAll bool) {
	queryLower := strings.ToLower(m.filterQuery)
	if queryLower == "" {
		var walk func(nodes []*treeNode, depth int)
		walk = func(nodes []*treeNode, depth int) {
			for _, n := range nodes {
				if indexAll {
					m.byPath[n.path] = n
				}
				m.flat = append(m.flat, VisibleRow{
					Path:        n.path,
					FullPath:    n.fullPath,
					Name:        n.name,
					Depth:       depth,
					IsDir:       n.isDir,
					Expanded:    n.expanded,
					Loading:     n.isDir && m.loadingDirs[n.path],
					HasChildren: n.isDir && (!n.loaded || len(n.children) > 0),
					Category:    n.category,
				})
				if n.isDir && n.expanded && len(n.children) > 0 {
					walk(n.children, depth+1)
				}
			}
		}
		walk(m.root.children, 0)
		return
	}
	queryASCII := isASCII(queryLower)
	var walkFiltered func(nodes []*treeNode, depth int) bool
	walkFiltered = func(nodes []*treeNode, depth int) bool {
		anyMatch := false
		for _, n := range nodes {
			if indexAll {
				m.byPath[n.path] = n
			} else if _, ok := m.byPath[n.path]; !ok {
				m.byPath[n.path] = n
			}
			selfMatch := containsFold(n.path, queryLower, queryASCII)
			insertAt := len(m.flat)
			m.flat = append(m.flat, VisibleRow{
				Path:        n.path,
				FullPath:    n.fullPath,
				Name:        n.name,
				Depth:       depth,
				IsDir:       n.isDir,
				Expanded:    n.isDir && len(n.children) > 0,
				Loading:     n.isDir && m.loadingDirs[n.path],
				HasChildren: n.isDir && (!n.loaded || len(n.children) > 0),
				Category:    n.category,
			})
			childMatch := false
			if n.isDir && len(n.children) > 0 {
				childMatch = walkFiltered(n.children, depth+1)
			}
			if selfMatch || childMatch {
				anyMatch = true
			} else {
				m.flat = m.flat[:insertAt]
			}
		}
		return anyMatch
	}
	walkFiltered(m.root.children, 0)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func containsFold(s, lowerNeedle string, needleASCII bool) bool {
	n := len(lowerNeedle)
	if n == 0 {
		return true
	}
	if !needleASCII {
		if strings.Contains(s, lowerNeedle) {
			return true
		}
		return strings.Contains(strings.ToLower(s), lowerNeedle)
	}
	if len(s) < n {
		return false
	}
	first := lowerNeedle[0]
	limit := len(s) - n
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			sc := s[i+j]
			if sc >= 'A' && sc <= 'Z' {
				sc += 'a' - 'A'
			}
			if sc != lowerNeedle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func (m *TreeModel) syncSignals(snap treeSnapshot) {
	m.rowsSig.Set(snap.rows)
	m.selectedSig.Set(snap.selected)
	m.rootSig.Set(snap.root)
	m.cwdSig.Set(snap.cwd)
}

func (m *TreeModel) publishSnapshot(snap treeSnapshot) {
	m.syncSignals(snap)
	m.notifyChange()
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
	m.mu.RLock()
	hostKind := m.host.Kind
	mapper := m.mapper
	m.mu.RUnlock()
	switch hostKind {
	case workspace.HostWSL, workspace.HostRemote:
		linuxPath, err := mapper.ToLinux(p)
		if err != nil {
			return "", err
		}
		return path.Clean(linuxPath), nil
	default:
		switch workspace.ClassifyPath(p) {
		case workspace.PathWindowsNative:
			return cleanWindowsPath(p), nil
		case workspace.PathWindowsExtendedUNC:
			if len(p) >= 7 && (p[4]|0x20) >= 'a' && (p[4]|0x20) <= 'z' && p[5] == ':' {
				return cleanWindowsPath(p[4:]), nil
			}
		}
		return filepath.Clean(p), nil
	}
}

func sortTreeNodes(nodes []*treeNode) {
	slices.SortFunc(nodes, func(a, b *treeNode) int {
		return compareNodeOrder(a.isDir, a.name, b.isDir, b.name)
	})
}

func compareFoldName(a, b string) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		ca, cb := a[i], b[i]
		if ca >= 0x80 || cb >= 0x80 {
			la, lb := strings.ToLower(a), strings.ToLower(b)
			if la < lb {
				return -1
			}
			if la > lb {
				return 1
			}
			return 0
		}
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			if ca < cb {
				return -1
			}
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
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
