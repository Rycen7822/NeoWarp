package boards

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// MinBoardDockWidthPX is the minimum resizable width for the right Board dock.
	MinBoardDockWidthPX float32 = 280
	// DefaultBoardDockWidthPX is the default width for the right Board dock.
	DefaultBoardDockWidthPX float32 = 380
	// MaxBoardDockWidthPX is the maximum resizable width for the right Board dock.
	MaxBoardDockWidthPX float32 = 680

	boardViewGallery = "gallery"
	boardViewDetail  = "detail"
)

var boardOpenUILib = sync.OnceValue(openui.DefaultNeoWarpLibrary)

// ClampBoardDockWidth clamps w to [MinBoardDockWidthPX, MaxBoardDockWidthPX], defaulting when <= 0.
func ClampBoardDockWidth(w float32) float32 {
	if w <= 0 {
		return DefaultBoardDockWidthPX
	}
	if w < MinBoardDockWidthPX {
		return MinBoardDockWidthPX
	}
	if w > MaxBoardDockWidthPX {
		return MaxBoardDockWidthPX
	}
	return w
}

// RemoteChannelOption represents an enabled remote channel plugin available for board sync.
type RemoteChannelOption struct {
	ID             string
	DisplayName    string
	State          string
	HasBoundThread bool
}

// RemoteWatchInfo describes an active remote channel watch bound to a board.
type RemoteWatchInfo struct {
	WatchID          string
	ChannelID        string
	SourceID         string
	ExternalThreadID string
	RefreshSec       int
	Paused           bool
}

// BoardDockProps configures the global collapsible right-sidebar Board dock and warehouse modals.
type BoardDockProps struct {
	Tokens               kit.Tokens
	State                *DockState
	Open                 *ui.Signal[bool]
	Width                *ui.Signal[float32]
	Boards               *ui.Signal[[]bothome.BoardRecord]
	FeedStates           *ui.Signal[map[string]string]
	Warehouse            *ui.Signal[[]bothome.WarehouseSummary]
	RemoteChannels       *ui.Signal[[]RemoteChannelOption]
	RemoteWatches        *ui.Signal[[]RemoteWatchInfo]
	ToolHandler          openui.ToolHandlerCtx
	LivePolicy           ui.Reader[openui.LivePolicy]
	WindowPaused         ui.Reader[bool]
	PostUI               func(func())
	OnClose              func()
	OnResizeEnd          func(width float32)
	OnBoardVisibleChange func(board bothome.BoardRecord, visible bool)
	OnFeedToggle         func(board bothome.BoardRecord, start bool)
	OnEditInCanvas       func(board bothome.BoardRecord)
	OnUnpin              func(boardID string)
	OnBoardAction        func(board bothome.BoardRecord, ev openui.ActionEvent)
	OnBoardEdit          func(boardID, fieldKey string, value any, expectedRev int64)
	OnRemoteSyncStart    func(board bothome.BoardRecord, channelID, externalThreadID string)
	OnRemoteSyncStop     func(board bothome.BoardRecord, watchID, channelID string)
	OnOpenWarehouse      func(templateID string, pinDirectly bool)
	OnSaveWarehouse      func(id, name, desc string, tags []string, openuiSource string)
	OnDeleteWarehouse    func(templateID string)
}

type boardRuntimeEntry struct {
	rt         *openui.Runtime
	lastRev    int64
	lastSource string
	lastState  map[string]any
	doc        *openui.Document
}

type boardBodyKey struct {
	missing bool
	source  string
}

type boardCardView struct {
	missing            bool
	id                 string
	title              string
	subtitle           string
	feedSummary        string
	hasFeeds           bool
	feedState          string
	remoteWatchCount   int
	remoteSingleWatch  RemoteWatchInfo
	remoteSingleTarget RemoteChannelOption
	remoteChannelCount int
}

// DockSnapshot captures JSON-serializable Board dock UI and OpenUI runtime state.
type DockSnapshot struct {
	ViewMode       string                            `json:"view_mode,omitempty"`
	ActiveBoardID  string                            `json:"active_board_id,omitempty"`
	ScrollY        float32                           `json:"scroll_y,omitempty"`
	GalleryScrollY float32                           `json:"gallery_scroll_y,omitempty"`
	BoardStates    map[string]openui.RuntimeSnapshot `json:"board_states,omitempty"`
}

// DockState hoists Board dock view state and per-board OpenUI runtimes across remounts and hot swaps.
type DockState struct {
	mu                      sync.Mutex
	viewMode                *ui.Signal[string]
	activeBoardID           *ui.Signal[string]
	galleryScroll           *ui.ScrollState
	scroll                  *ui.ScrollState
	pendingGalleryScrollY   float32
	pendingDetailScrollY    float32
	hasPendingGalleryScroll bool
	hasPendingDetailScroll  bool
	runtimes                map[string]*boardRuntimeEntry
	pendingSnaps            map[string]openui.RuntimeSnapshot
	visibleTokens           map[string]map[uint64]struct{}
	nextVisToken            uint64
	mountSeq                uint64
	mounted                 bool
	openSig                 *ui.Signal[bool]
	boardsSig               *ui.Signal[[]bothome.BoardRecord]
	windowPaused            ui.Reader[bool]
	onBoardVisible          func(board bothome.BoardRecord, visible bool)
	postUI                  func(func())
}

// NewDockState creates an initialized DockState suitable for hoisting in Shell.
func NewDockState() *DockState {
	return &DockState{
		viewMode:      ui.NewSignal(boardViewGallery),
		activeBoardID: ui.NewSignal(""),
		galleryScroll: ui.NewScrollState(),
		scroll:        ui.NewScrollState(),
		runtimes:      make(map[string]*boardRuntimeEntry),
		pendingSnaps:  make(map[string]openui.RuntimeSnapshot),
		visibleTokens: make(map[string]map[uint64]struct{}),
	}
}

// OpenBoard switches the Board dock to the full-bleed detail view for boardID.
func (d *DockState) OpenBoard(boardID string) {
	if d == nil {
		return
	}
	clean := strings.TrimSpace(boardID)
	if clean == "" {
		d.BackToGallery()
		return
	}
	if d.activeBoardID != nil {
		d.activeBoardID.Set(clean)
	}
	if d.viewMode != nil {
		d.viewMode.Set(boardViewDetail)
	}
	if d.scroll != nil {
		d.scroll.ScrollTo(0, 0)
	}
}

// BackToGallery returns the Board dock from full-bleed detail view to the gallery.
func (d *DockState) BackToGallery() {
	if d == nil {
		return
	}
	if d.viewMode != nil {
		d.viewMode.Set(boardViewGallery)
	}
	if d.activeBoardID != nil {
		d.activeBoardID.Set("")
	}
}

// ActiveBoardID returns the currently opened detail board ID, or empty when in gallery view.
func (d *DockState) ActiveBoardID() string {
	if d == nil || d.viewMode == nil || d.activeBoardID == nil {
		return ""
	}
	if d.viewMode.Peek() != boardViewDetail {
		return ""
	}
	return strings.TrimSpace(d.activeBoardID.Peek())
}

// ExportSnapshot exports dock view mode, active board, scroll position, and per-board OpenUI runtime state.
func (d *DockState) ExportSnapshot() DockSnapshot {
	if d == nil {
		return DockSnapshot{}
	}
	snap := DockSnapshot{ViewMode: boardViewGallery}
	if d.viewMode != nil && d.viewMode.Peek() == boardViewDetail {
		snap.ViewMode = boardViewDetail
	}
	if d.activeBoardID != nil && snap.ViewMode == boardViewDetail {
		snap.ActiveBoardID = strings.TrimSpace(d.activeBoardID.Peek())
	}
	if snap.ViewMode == boardViewDetail && snap.ActiveBoardID == "" {
		snap.ViewMode = boardViewGallery
	}
	if d.galleryScroll != nil {
		snap.GalleryScrollY = ui.Untrack(func() float32 { return d.galleryScroll.Y() })
	}
	activeScroll := d.galleryScroll
	if snap.ViewMode == boardViewDetail {
		activeScroll = d.scroll
	}
	if activeScroll != nil {
		snap.ScrollY = ui.Untrack(func() float32 { return activeScroll.Y() })
	}
	d.mu.Lock()
	if snap.GalleryScrollY == 0 && d.hasPendingGalleryScroll && d.pendingGalleryScrollY > 0 {
		snap.GalleryScrollY = d.pendingGalleryScrollY
	}
	if snap.ViewMode == boardViewDetail {
		if snap.ScrollY == 0 && d.hasPendingDetailScroll && d.pendingDetailScrollY > 0 {
			snap.ScrollY = d.pendingDetailScrollY
		}
	} else if snap.ScrollY == 0 && snap.GalleryScrollY > 0 {
		snap.ScrollY = snap.GalleryScrollY
	}
	var states map[string]openui.RuntimeSnapshot
	if len(d.pendingSnaps) > 0 || len(d.runtimes) > 0 {
		states = make(map[string]openui.RuntimeSnapshot, len(d.pendingSnaps)+len(d.runtimes))
		for id, rtSnap := range d.pendingSnaps {
			states[id] = rtSnap
		}
		for id, entry := range d.runtimes {
			if entry != nil && entry.rt != nil {
				states[id] = entry.rt.ExportRuntimeSnapshot()
			}
		}
	}
	d.mu.Unlock()
	if len(states) > 0 {
		snap.BoardStates = states
	}
	return snap
}

// ImportSnapshot restores dock view mode, active board, scroll offset, and per-board OpenUI runtime state.
func (d *DockState) ImportSnapshot(snap DockSnapshot) {
	if d == nil {
		return
	}
	activeID := strings.TrimSpace(snap.ActiveBoardID)
	mode := boardViewGallery
	if (snap.ViewMode == boardViewDetail || snap.ViewMode == "focused") && activeID != "" {
		mode = boardViewDetail
	} else {
		activeID = ""
	}
	if d.activeBoardID != nil {
		d.activeBoardID.Set(activeID)
	}
	if d.viewMode != nil {
		d.viewMode.Set(mode)
	}
	galleryY := snap.GalleryScrollY
	detailY := float32(0)
	if mode == boardViewDetail {
		detailY = snap.ScrollY
	} else if galleryY <= 0 && snap.ScrollY > 0 {
		galleryY = snap.ScrollY
	}
	d.mu.Lock()
	d.pendingGalleryScrollY = galleryY
	d.hasPendingGalleryScroll = galleryY > 0
	d.pendingDetailScrollY = detailY
	d.hasPendingDetailScroll = detailY > 0
	hasBoards := d.boardsSig != nil && len(d.boardsSig.Peek()) > 0
	d.mu.Unlock()
	if hasBoards {
		d.ApplyPendingScroll()
	} else {
		if galleryY > 0 && d.galleryScroll != nil {
			d.galleryScroll.ScrollTo(0, galleryY)
		}
		if detailY > 0 && d.scroll != nil {
			d.scroll.ScrollTo(0, detailY)
		}
	}
	if len(snap.BoardStates) == 0 {
		return
	}
	d.mu.Lock()
	if d.runtimes == nil {
		d.runtimes = make(map[string]*boardRuntimeEntry)
	}
	if d.pendingSnaps == nil {
		d.pendingSnaps = make(map[string]openui.RuntimeSnapshot)
	}
	var toApply []struct {
		entry *boardRuntimeEntry
		snap  openui.RuntimeSnapshot
	}
	for id, rtSnap := range snap.BoardStates {
		if id == "" {
			continue
		}
		if entry := d.runtimes[id]; entry != nil && entry.rt != nil {
			toApply = append(toApply, struct {
				entry *boardRuntimeEntry
				snap  openui.RuntimeSnapshot
			}{entry: entry, snap: rtSnap})
			delete(d.pendingSnaps, id)
		} else {
			d.pendingSnaps[id] = rtSnap
		}
	}
	d.mu.Unlock()
	for _, item := range toApply {
		item.entry.rt.ImportRuntimeSnapshot(item.snap)
		stateSnap := item.entry.rt.StateSnapshot()
		d.mu.Lock()
		item.entry.lastState = stateSnap
		d.mu.Unlock()
	}
}

// ApplyPendingScroll applies deferred hot-swap scroll offsets once board records are hydrated.
func (d *DockState) ApplyPendingScroll() {
	if d == nil {
		return
	}
	d.mu.Lock()
	galleryY, hasGallery := d.pendingGalleryScrollY, d.hasPendingGalleryScroll
	detailY, hasDetail := d.pendingDetailScrollY, d.hasPendingDetailScroll
	d.hasPendingGalleryScroll = false
	d.hasPendingDetailScroll = false
	d.pendingGalleryScrollY = 0
	d.pendingDetailScrollY = 0
	d.mu.Unlock()
	if hasGallery && galleryY > 0 && d.galleryScroll != nil {
		d.galleryScroll.ScrollTo(0, galleryY)
	}
	if hasDetail && detailY > 0 && d.scroll != nil {
		d.scroll.ScrollTo(0, detailY)
	}
}

// ReacquireVisibleFeedLeases re-notifies the currently opened full-bleed board with feeds to acquire daemon leases.
func (d *DockState) ReacquireVisibleFeedLeases() {
	if d == nil {
		return
	}
	d.mu.Lock()
	mounted := d.mounted
	openSig := d.openSig
	boardsSig := d.boardsSig
	windowPaused := d.windowPaused
	onVisible := d.onBoardVisible
	d.mu.Unlock()
	if !mounted || onVisible == nil || boardsSig == nil {
		return
	}
	if openSig != nil && !openSig.Peek() {
		return
	}
	if windowPaused != nil && ui.Untrack(func() bool { return windowPaused.Get() }) {
		return
	}
	activeID := d.ActiveBoardID()
	if activeID == "" {
		return
	}
	for _, rec := range boardsSig.Peek() {
		if rec.ID == activeID {
			if len(rec.Feeds) > 0 {
				onVisible(rec, true)
			}
			return
		}
	}
}

// RefreshBoard triggers a refresh on boardID's OpenUI runtime (must run on UI thread).
func (d *DockState) RefreshBoard(boardID string, forced bool) {
	if d == nil || strings.TrimSpace(boardID) == "" {
		return
	}
	d.mu.Lock()
	var rt *openui.Runtime
	if entry := d.runtimes[strings.TrimSpace(boardID)]; entry != nil {
		rt = entry.rt
	}
	postUI := d.postUI
	d.mu.Unlock()
	if rt == nil {
		return
	}
	if forced {
		rt.RefreshAllNowAsync(postUI)
		return
	}
	rt.RefreshActivePollingAsync(postUI)
}

func (d *DockState) allocVisibleToken() uint64 {
	if d == nil {
		return 0
	}
	d.mu.Lock()
	d.nextVisToken++
	tok := d.nextVisToken
	d.mu.Unlock()
	return tok
}

func (d *DockState) setCardVisible(boardID string, tok uint64, visible bool) (notify bool, nowVisible bool) {
	if d == nil || tok == 0 || strings.TrimSpace(boardID) == "" {
		return false, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.visibleTokens == nil {
		d.visibleTokens = make(map[string]map[uint64]struct{})
	}
	set := d.visibleTokens[boardID]
	prev := len(set)
	if visible {
		if set == nil {
			set = make(map[uint64]struct{})
			d.visibleTokens[boardID] = set
		}
		set[tok] = struct{}{}
		return prev == 0 && len(set) > 0, true
	}
	if set != nil {
		delete(set, tok)
		if len(set) == 0 {
			delete(d.visibleTokens, boardID)
		}
	}
	return prev > 0 && len(d.visibleTokens[boardID]) == 0, false
}

func (d *DockState) bindMount(
	openSig *ui.Signal[bool],
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	windowPaused ui.Reader[bool],
	onVisible func(board bothome.BoardRecord, visible bool),
	postUI func(func()),
) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.mountSeq++
	d.mounted = true
	d.openSig = openSig
	d.boardsSig = boardsSig
	d.windowPaused = windowPaused
	d.onBoardVisible = onVisible
	d.postUI = postUI
	return d.mountSeq
}

func isNonEmptyRuntimeSnapshot(snap openui.RuntimeSnapshot) bool {
	return len(snap.State) > 0 ||
		len(snap.FormState) > 0 ||
		len(snap.NamedForms) > 0 ||
		len(snap.WidgetStates) > 0 ||
		snap.LivePaused
}

// ReleaseIdleRuntimes frees idle parsed OpenUI documents and runtimes while keeping lightweight state snapshots.
func (d *DockState) ReleaseIdleRuntimes() {
	if d == nil {
		return
	}
	type detachedEntry struct {
		id string
		rt *openui.Runtime
	}
	d.mu.Lock()
	visibleOpen := d.mounted && (d.openSig == nil || d.openSig.Peek())
	activeID := ""
	if visibleOpen {
		activeID = d.ActiveBoardID()
	}
	var detached []detachedEntry
	for id, entry := range d.runtimes {
		if visibleOpen && (id == activeID || len(d.visibleTokens[id]) > 0) {
			continue
		}
		delete(d.runtimes, id)
		if entry != nil && entry.rt != nil {
			detached = append(detached, detachedEntry{id: id, rt: entry.rt})
		}
	}
	d.mu.Unlock()
	if len(detached) == 0 {
		return
	}
	snaps := make(map[string]openui.RuntimeSnapshot, len(detached))
	for _, item := range detached {
		item.rt.CancelInFlight()
		if snap := item.rt.ExportRuntimeSnapshot(); isNonEmptyRuntimeSnapshot(snap) {
			snaps[item.id] = snap
		}
	}
	if len(snaps) == 0 {
		return
	}
	d.mu.Lock()
	if d.pendingSnaps == nil {
		d.pendingSnaps = make(map[string]openui.RuntimeSnapshot, len(snaps))
	}
	for id, snap := range snaps {
		if d.runtimes[id] == nil {
			d.pendingSnaps[id] = snap
		}
	}
	d.mu.Unlock()
}

func (d *DockState) releaseMount(mountID uint64, clearRuntimes bool) {
	type detachedEntry struct {
		id string
		rt *openui.Runtime
	}
	d.mu.Lock()
	active := d.mountSeq == mountID
	if active {
		d.mounted = false
	}
	var detached []detachedEntry
	if active || clearRuntimes {
		for id, entry := range d.runtimes {
			if entry != nil && entry.rt != nil {
				detached = append(detached, detachedEntry{id: id, rt: entry.rt})
			}
		}
		clear(d.runtimes)
		if clearRuntimes {
			clear(d.pendingSnaps)
		}
	}
	d.mu.Unlock()
	if len(detached) == 0 {
		return
	}
	var snaps map[string]openui.RuntimeSnapshot
	for _, item := range detached {
		item.rt.CancelInFlight()
		if !clearRuntimes {
			if snap := item.rt.ExportRuntimeSnapshot(); isNonEmptyRuntimeSnapshot(snap) {
				if snaps == nil {
					snaps = make(map[string]openui.RuntimeSnapshot, len(detached))
				}
				snaps[item.id] = snap
			}
		}
	}
	if len(snaps) > 0 {
		d.mu.Lock()
		if d.pendingSnaps == nil {
			d.pendingSnaps = make(map[string]openui.RuntimeSnapshot, len(snaps))
		}
		for id, snap := range snaps {
			if d.runtimes[id] == nil {
				d.pendingSnaps[id] = snap
			}
		}
		d.mu.Unlock()
	}
}

func (d *DockState) ensureRuntime(
	toolHandler openui.ToolHandlerCtx,
	rec bothome.BoardRecord,
) *boardRuntimeEntry {
	d.mu.Lock()
	if d.runtimes == nil {
		d.runtimes = make(map[string]*boardRuntimeEntry)
	}
	entry, sourceChanged, hydrateState := ensureBoardRuntimeLocked(d.runtimes, toolHandler, rec)
	pending, hasPending := d.pendingSnaps[rec.ID]
	if hasPending {
		delete(d.pendingSnaps, rec.ID)
	}
	d.mu.Unlock()
	if entry != nil && entry.rt != nil {
		if sourceChanged {
			entry.rt.CancelInFlight()
		}
		if len(hydrateState) > 0 {
			hydrateBoardState(d, entry, hydrateState)
		}
		if hasPending {
			entry.rt.ImportRuntimeSnapshot(pending)
			stateSnap := entry.rt.StateSnapshot()
			d.mu.Lock()
			entry.lastState = stateSnap
			d.mu.Unlock()
		}
	}
	return entry
}

func (d *DockState) pruneRuntimes(active []bothome.BoardRecord) {
	d.mu.Lock()
	if len(d.runtimes) == 0 && len(d.pendingSnaps) == 0 {
		d.mu.Unlock()
		return
	}
	pruneBoardRuntimes(d.runtimes, active)
	if len(d.pendingSnaps) > 0 {
		keep := make(map[string]struct{}, len(active))
		for _, rec := range active {
			keep[rec.ID] = struct{}{}
		}
		for id := range d.pendingSnaps {
			if _, ok := keep[id]; !ok {
				delete(d.pendingSnaps, id)
			}
		}
	}
	d.mu.Unlock()
}

func (d *DockState) hasRuntime(boardID string) bool {
	d.mu.Lock()
	_, exists := d.runtimes[boardID]
	d.mu.Unlock()
	return exists
}

// RenderBoardDock mounts the collapsible, drag-resizable global right Board sidebar and its dialogs.
func RenderBoardDock(props BoardDockProps) ui.Element {
	return renderBoardDockInner(props, false)
}

func RenderBoardPanel(props BoardDockProps) ui.Element {
	return renderBoardDockInner(props, true)
}

func renderBoardDockInner(props BoardDockProps, embedded bool) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	if sep <= 0 {
		sep = 1
	}

	openSig := props.Open
	if openSig == nil {
		openSig = ui.NewSignal(true)
	}
	widthSig := props.Width
	if widthSig == nil {
		widthSig = ui.NewSignal(DefaultBoardDockWidthPX)
	}
	boardsSig := props.Boards
	if boardsSig == nil {
		boardsSig = ui.NewSignalFunc[[]bothome.BoardRecord](nil, nil)
	}
	warehouseSig := props.Warehouse
	if warehouseSig == nil {
		warehouseSig = ui.NewSignalFunc[[]bothome.WarehouseSummary](nil, nil)
	}

	hoisted := props.State != nil
	dockState := props.State
	if dockState == nil {
		dockState = NewDockState()
	}
	mountID := dockState.bindMount(openSig, boardsSig, props.WindowPaused, props.OnBoardVisibleChange, props.PostUI)

	viewModeSig := dockState.viewMode
	activeBoardIDSig := dockState.activeBoardID
	pickerOpenSig := ui.NewSignal(false)
	saveOpenSig := ui.NewSignal(false)
	saveDraftSig := ui.NewSignalFunc(SaveWarehouseDraft{}, nil)
	remoteSyncOpenSig := ui.NewSignal(false)
	remoteSyncBoardSig := ui.NewSignal("")

	ui.Effect(func() {
		boards := boardsSig.Get()
		dockState.pruneRuntimes(boards)
		for _, rec := range boards {
			if dockState.hasRuntime(rec.ID) {
				dockState.ensureRuntime(props.ToolHandler, rec)
			}
		}
	})
	ui.Watch(openSig.Get, func(open, _ bool) {
		if !open {
			dockState.ReleaseIdleRuntimes()
		}
	})
	ui.OnCleanup(func() {
		dockState.releaseMount(mountID, !hoisted)
	})

	galleryIDs := ui.NewMemoFunc(func() []string {
		boards := boardsSig.Get()
		if len(boards) == 0 {
			return nil
		}
		ids := make([]string, len(boards))
		for i, b := range boards {
			ids[i] = b.ID
		}
		return ids
	}, slices.Equal)

	detailIDs := ui.NewMemoFunc(func() []string {
		if viewModeSig.Get() != boardViewDetail {
			return nil
		}
		target := strings.TrimSpace(activeBoardIDSig.Get())
		if target == "" {
			return nil
		}
		for _, b := range boardsSig.Get() {
			if b.ID == target {
				return []string{target}
			}
		}
		return nil
	}, slices.Equal)

	inDetail := ui.NewMemo(func() bool {
		return len(detailIDs.Get()) > 0
	})

	openPicker := func() {
		pickerOpenSig.Set(true)
	}
	openSaveDialog := func(board bothome.BoardRecord) {
		saveDraftSig.Set(SaveWarehouseDraft{
			Name:         strings.TrimSpace(board.Title),
			Description:  strings.TrimSpace(board.Subtitle),
			OpenUISource: board.OpenUISource,
		})
		saveOpenSig.Set(true)
	}
	openRemoteSyncDialog := func(boardID string) {
		remoteSyncBoardSig.Set(strings.TrimSpace(boardID))
		remoteSyncOpenSig.Set(true)
	}
	closeDock := func() {
		if props.OnClose != nil {
			props.OnClose()
			return
		}
		openSig.Set(false)
	}

	renderContent := func() {
		ui.Column().Style(
			s.Grow(1),
			s.Width(s.Fill),
			s.MinWidth(0),
			s.Height(s.Fill),
			s.MinHeight(0),
			s.Overflow(s.Clip),
		).Children(func() {
			ui.Show(inDetail, func() {
				ui.For(detailIDs, func(id string) string { return id }, func(boardID string) {
					renderBoardDetailView(
						t, sep, embedded, props, dockState, openSig, boardsSig,
						boardID, openSaveDialog, openRemoteSyncDialog, closeDock,
					)
				})
			}, func() {
				if embedded {
					renderBoardGalleryToolbar(t, sep, boardsSig, openPicker)
				} else {
					renderBoardDockHeader(t, sep, boardsSig, openPicker, closeDock)
				}
				ui.Column().Label("Board gallery body").TrackScroll(dockState.galleryScroll).Style(
					s.Width(s.Fill),
					s.Grow(1),
					s.MinHeight(0),
					s.Overflow(s.Scroll),
					s.Padding(12),
					s.Gap(10),
				).Children(func() {
					hasBoards := ui.NewMemo(func() bool {
						return len(galleryIDs.Get()) > 0
					})
					ui.Show(hasBoards, func() {
						ui.Row().Role(ui.RoleList).Label("Board gallery").Style(
							s.Width(s.Fill),
							s.Wrap(true),
							s.Align(s.Start),
							s.Gap(10),
						).Children(func() {
							ui.For(galleryIDs, func(id string) string { return id }, func(boardID string) {
								renderBoardGalleryCard(
									t, sep, props, dockState, boardsSig, boardID, openSaveDialog, openRemoteSyncDialog,
								)
							})
						})
					}, func() {
						renderBoardEmptyState(t, openPicker)
					})
				})
			})
		})
	}

	hostAttrs := []s.Attr{s.Height(s.Fill), s.MinHeight(0)}
	if embedded {
		hostAttrs = append(hostAttrs, s.Width(s.Fill), s.MinWidth(0))
	} else {
		hostAttrs = append(hostAttrs, s.NoShrink(true))
	}
	host := ui.Box().Style(hostAttrs...)
	host.Children(func() {
		if embedded {
			ui.Column().Role(ui.RoleRegion).Label(t.T(i18n.KeyBoardTitle)).Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.MinWidth(0),
				s.MinHeight(0),
				s.Background(kit.ChatCanvas(p)),
				s.Overflow(s.Clip),
			).Children(renderContent)
		} else {
			ui.Show(openSig, func() {
				var dragging bool
				var startScreenX float32
				var startWidth float32

				panel := ui.Row().Role(ui.RoleRegion).Label(t.T(i18n.KeyBoardTitle)).Style(
					s.Dynamic(func() s.Attr {
						return s.Width(ClampBoardDockWidth(widthSig.Get()))
					}),
					s.Height(s.Fill),
					s.MinHeight(0),
					s.NoShrink(true),
					s.Background(kit.ChatCanvas(p)),
					s.Overflow(s.Clip),
				)
				panel.Children(func() {
					divider := ui.Box().Role(ui.RoleSplitter).Label("Resize board dock").Style(
						s.Width(5),
						s.Height(s.Fill),
						s.NoShrink(true),
						s.Cursor(s.CursorResizeEW),
						s.BorderWidth(0, 0, 0, sep),
						s.BorderColor(kit.Color(p.Outline)),
						s.Hover(s.BorderColor(kit.AccentFill(p))),
					)
					divider.OnPointer(func(ev ui.PointerEvent) {
						switch ev.Kind {
						case ui.PointerPress:
							if ev.Button != 0 {
								return
							}
							if ev.Clicks == 2 {
								widthSig.Set(DefaultBoardDockWidthPX)
								if props.OnResizeEnd != nil {
									props.OnResizeEnd(DefaultBoardDockWidthPX)
								}
								return
							}
							dragging = true
							startScreenX = ev.Window.X
							startWidth = ClampBoardDockWidth(widthSig.Peek())
						case ui.PointerMove:
							if dragging {
								delta := startScreenX - ev.Window.X
								widthSig.Set(ClampBoardDockWidth(startWidth + delta))
							}
						case ui.PointerRelease, ui.PointerCancel:
							if dragging {
								dragging = false
								if props.OnResizeEnd != nil {
									props.OnResizeEnd(ClampBoardDockWidth(widthSig.Peek()))
								}
							}
						}
					})
					renderContent()
				})
			})
		}

		RenderWarehousePickerDialog(WarehousePickerProps{
			Tokens:    t,
			Open:      pickerOpenSig,
			Templates: warehouseSig,
			OnOpenCanvas: func(templateID string) {
				if props.OnOpenWarehouse != nil {
					props.OnOpenWarehouse(templateID, false)
				}
			},
			OnPinBoard: func(templateID string) {
				if props.OnOpenWarehouse != nil {
					props.OnOpenWarehouse(templateID, true)
				}
			},
			OnDelete: props.OnDeleteWarehouse,
		})

		RenderSaveWarehouseDialog(SaveWarehouseProps{
			Tokens:   t,
			Open:     saveOpenSig,
			Draft:    saveDraftSig,
			OnSubmit: props.OnSaveWarehouse,
		})

		renderBoardRemoteSyncDialog(t, sep, remoteSyncOpenSig, remoteSyncBoardSig, boardsSig, props)
	})

	return host
}

func renderBoardCountBadge(t kit.Tokens, boardsSig *ui.Signal[[]bothome.BoardRecord]) {
	ui.Dynamic(func() {
		count := len(boardsSig.Get())
		tone := kit.BadgeMuted
		if count > 0 {
			tone = kit.BadgeAccent
		}
		kit.Badge(kit.BadgeProps{
			Tokens:  t,
			Text:    strconv.Itoa(count),
			Tone:    tone,
			Tabular: true,
			Label:   "Pinned board count",
		})
	})
}

func renderBoardGalleryToolbar(
	t kit.Tokens,
	sep float32,
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	onOpenWarehouse func(),
) {
	p := t.Palette
	ui.Row().Role(ui.RoleToolbar).Label("Board toolbar").Style(
		s.Width(s.Fill),
		s.Height(34),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(0, 10),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
	).Children(func() {
		renderBoardCountBadge(t, boardsSig)
		ui.Spacer()
		renderCompactHeaderGhostButton(
			t,
			icons.Inbox,
			t.T(i18n.KeyWarehouseTitle),
			t.T(i18n.KeyWarehouseTitle),
			onOpenWarehouse,
		)
	})
}

func renderBoardDockHeader(
	t kit.Tokens,
	sep float32,
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	onOpenWarehouse func(),
	onClose func(),
) {
	p := t.Palette
	ui.Row().Role(ui.RoleBanner).Label(t.T(i18n.KeyBoardTitle)).Style(
		s.Width(s.Fill),
		s.Height(kit.HeaderHeight(t.Ruler)),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(0, 8, 0, 10),
		s.Background(kit.ChatCanvas(p)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Sidebar, kit.IconSizeMicro)
		})
		ui.Text(t.T(i18n.KeyBoardTitle)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
			s.NoShrink(true),
		)
		renderBoardCountBadge(t, boardsSig)
		ui.Spacer()
		renderCompactHeaderGhostButton(
			t,
			icons.Inbox,
			t.T(i18n.KeyWarehouseTitle),
			t.T(i18n.KeyWarehouseTitle),
			onOpenWarehouse,
		)
		kit.IconButton(kit.IconButtonProps{
			Tokens:   t,
			Label:    t.T(i18n.KeyCommonClose),
			Tooltip:  t.T(i18n.KeyCommonClose),
			Size:     kit.IconButtonCompact,
			Icon:     icons.Close,
			IconSize: kit.IconSizeMicro,
			HoverBg:  p.UIChatSurfaceHover(),
			OnClick:  onClose,
		})
	})
}

func renderCompactHeaderGhostButton(t kit.Tokens, iconName, text, tooltip string, onClick func()) {
	p := t.Palette
	btn := ui.Row().Role(ui.RoleButton).Label(text).Tooltip(tooltip).Focusable().Style(
		s.MinHeight(kit.IconButtonCompact),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(4),
		s.Padding(3, 7),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.TextColor(kit.Color(p.TextSub)),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
		s.Hover(
			s.Background(kit.ChatSurfaceHover(p)),
			s.TextColor(kit.Color(p.TextMain)),
		),
		s.Pressed(s.Background(kit.Color(p.Surface3)), s.Scale(0.97)),
		kit.ButtonPressMotion(),
		kit.FocusRing(t),
	)
	if onClick != nil {
		btn.OnClick(onClick)
	}
	btn.Children(func() {
		if iconName != "" {
			icons.Render(iconName, kit.IconSizeMicro)
		}
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
			s.FontWeight(s.Medium),
			s.NoWrap(true),
		)
	})
}

func renderBoardEmptyState(t kit.Tokens, onOpenWarehouse func()) {
	ui.Column().Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(10),
		s.Padding(12, 8),
	).Children(func() {
		kit.EmptyState(kit.EmptyStateProps{
			Tokens:      t,
			Icon:        icons.Sidebar,
			Title:       t.T(i18n.KeyBoardEmptyTitle),
			Description: t.T(i18n.KeyBoardEmptyDesc),
			Centered:    true,
		})
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyWarehouseTitle),
			Label:   t.T(i18n.KeyWarehouseTitle),
			Icon:    icons.Inbox,
			Variant: kit.ButtonPrimary,
			Compact: true,
			OnClick: onOpenWarehouse,
		})
	})
}

func lookupBoardRecord(list []bothome.BoardRecord, boardID string) (bothome.BoardRecord, bool) {
	for _, b := range list {
		if b.ID == boardID {
			return b, true
		}
	}
	return bothome.BoardRecord{}, false
}

func boardRemoteWatchesFor(watches []RemoteWatchInfo, boardID string) []RemoteWatchInfo {
	if len(watches) == 0 || strings.TrimSpace(boardID) == "" {
		return nil
	}
	var out []RemoteWatchInfo
	for _, w := range watches {
		if w.SourceID == boardID {
			out = append(out, w)
		}
	}
	return out
}

func boardCardViewFor(
	t kit.Tokens,
	rec bothome.BoardRecord,
	stateMap map[string]string,
	channels []RemoteChannelOption,
	watches []RemoteWatchInfo,
) boardCardView {
	bw := boardRemoteWatchesFor(watches, rec.ID)
	cv := boardCardView{
		id:                 rec.ID,
		title:              boardDisplayTitle(t, rec),
		subtitle:           strings.TrimSpace(rec.Subtitle),
		feedSummary:        boardFeedSummaryText(rec.Feeds),
		hasFeeds:           len(rec.Feeds) > 0,
		feedState:          aggregateBoardFeedState(rec.Feeds, stateMap),
		remoteWatchCount:   len(bw),
		remoteChannelCount: len(channels),
	}
	if len(bw) == 1 {
		cv.remoteSingleWatch = bw[0]
	}
	if len(channels) == 1 {
		cv.remoteSingleTarget = channels[0]
	}
	return cv
}

func boardFeedSummaryText(specs []bothome.FeedSpec) string {
	if len(specs) == 0 {
		return ""
	}
	first := strings.TrimSpace(specs[0].Slug)
	if first == "" {
		first = strings.TrimSpace(specs[0].ID)
	}
	if len(specs) == 1 {
		return first
	}
	return first + " +" + strconv.Itoa(len(specs)-1)
}

func newBoardCardViewMemo(
	t kit.Tokens,
	props BoardDockProps,
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	boardID string,
) ui.Reader[boardCardView] {
	return ui.NewMemo(func() boardCardView {
		rec, ok := lookupBoardRecord(boardsSig.Get(), boardID)
		if !ok {
			return boardCardView{missing: true}
		}
		var stateMap map[string]string
		if props.FeedStates != nil {
			stateMap = props.FeedStates.Get()
		}
		var channels []RemoteChannelOption
		if props.RemoteChannels != nil {
			channels = props.RemoteChannels.Get()
		}
		var watches []RemoteWatchInfo
		if props.RemoteWatches != nil {
			watches = props.RemoteWatches.Get()
		}
		return boardCardViewFor(t, rec, stateMap, channels, watches)
	})
}

func renderBoardGalleryCard(
	t kit.Tokens,
	sep float32,
	props BoardDockProps,
	dockState *DockState,
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	boardID string,
	onSave func(bothome.BoardRecord),
	onOpenRemoteSync func(boardID string),
) {
	p := t.Palette
	cardMemo := newBoardCardViewMemo(t, props, boardsSig, boardID)

	ui.Column().Role(ui.RoleListItem).Label("Board card "+boardID).Style(
		s.Grow(1),
		s.Basis(s.Percent(31)),
		s.MinWidth(260),
		s.MaxWidth(460),
		s.Radius(kit.RadiusMD),
		s.Background(kit.ChatSurface(p)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Dynamic(func() {
			cv := cardMemo.Get()
			if cv.missing {
				return
			}
			mainBtn := ui.Column().Role(ui.RoleButton).Label(cv.title).Focusable().Style(
				s.Width(s.Fill),
				s.Padding(12, 14),
				s.Gap(6),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.ChatSurfaceHover(p))),
				s.Pressed(s.Background(kit.Color(p.Surface3))),
				kit.HoverColorMotion(),
				kit.FocusRing(t),
			)
			mainBtn.OnClick(func() {
				dockState.OpenBoard(boardID)
			})
			mainBtn.Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					ui.Text(cv.title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(t.UIFont.Size),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
						s.Grow(1),
						s.MinWidth(0),
						s.SingleLine(true),
						s.Ellipsis("\u2026"),
					)
					if cv.remoteWatchCount > 0 {
						renderBoardRemoteSyncedBadge(t)
					}
					if cv.hasFeeds {
						renderBoardFeedStatusPill(t, cv.feedState)
					}
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.ChevronRight, 13)
					})
				})
				desc := cv.subtitle
				descColor := kit.Color(p.TextSub)
				if desc == "" && cv.feedSummary != "" {
					desc = cv.feedSummary
				}
				if desc == "" {
					desc = t.T(i18n.KeyBoardInteractiveView)
					descColor = kit.Color(p.TextHint)
				}
				ui.Text(desc).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
					s.TextColor(descColor),
					s.SingleLine(true),
					s.Ellipsis("\u2026"),
				)
			})

			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(2),
				s.Padding(4, 8, 4, 14),
				s.BorderWidth(sep, 0, 0, 0),
				s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
			).Children(func() {
				if cv.subtitle != "" && cv.feedSummary != "" {
					ui.Text(cv.feedSummary).Style(
						kit.MonoMicroAttrs(t, cv.feedSummary),
						s.TextColor(kit.Color(p.TextHint)),
						s.SingleLine(true),
						s.Ellipsis("\u2026"),
					)
				}
				ui.Spacer()
				renderBoardRemoteSyncButton(t, props, boardsSig, cv, onOpenRemoteSync)
				renderBoardActionButtons(t, props, boardsSig, boardID, onSave)
			})
		})
	})
}

func renderBoardActionButtons(
	t kit.Tokens,
	props BoardDockProps,
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	boardID string,
	onSave func(bothome.BoardRecord),
) {
	hoverBg := t.Palette.UIChatSurfaceHover()
	kit.IconButton(kit.IconButtonProps{
		Tokens:   t,
		Label:    t.T(i18n.KeyBoardEditInCanvas),
		Tooltip:  t.T(i18n.KeyBoardEditInCanvas),
		Size:     kit.IconButtonCompact,
		Icon:     icons.FileEdit,
		IconSize: 13,
		HoverBg:  hoverBg,
		OnClick: func() {
			if props.OnEditInCanvas != nil {
				if rec, ok := lookupBoardRecord(boardsSig.Peek(), boardID); ok {
					props.OnEditInCanvas(rec)
				}
			}
		},
	})
	kit.IconButton(kit.IconButtonProps{
		Tokens:   t,
		Label:    t.T(i18n.KeyChatCanvasSaveWarehouse),
		Tooltip:  t.T(i18n.KeyChatCanvasSaveWarehouse),
		Size:     kit.IconButtonCompact,
		Icon:     icons.Download,
		IconSize: 13,
		HoverBg:  hoverBg,
		OnClick: func() {
			if onSave != nil {
				if rec, ok := lookupBoardRecord(boardsSig.Peek(), boardID); ok {
					onSave(rec)
				}
			}
		},
	})
	kit.IconButton(kit.IconButtonProps{
		Tokens:   t,
		Label:    t.T(i18n.KeyBoardUnpin),
		Tooltip:  t.T(i18n.KeyBoardUnpin),
		Size:     kit.IconButtonCompact,
		Icon:     icons.Trash,
		IconSize: 13,
		HoverBg:  hoverBg,
		OnClick: func() {
			if props.OnUnpin != nil {
				props.OnUnpin(boardID)
			}
		},
	})
}

func renderBoardDetailView(
	t kit.Tokens,
	sep float32,
	embedded bool,
	props BoardDockProps,
	dockState *DockState,
	openSig *ui.Signal[bool],
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	boardID string,
	onSave func(bothome.BoardRecord),
	onOpenRemoteSync func(boardID string),
	onClose func(),
) {
	p := t.Palette
	headerMemo := newBoardCardViewMemo(t, props, boardsSig, boardID)

	bodyKeyMemo := ui.NewMemo(func() boardBodyKey {
		rec, ok := lookupBoardRecord(boardsSig.Get(), boardID)
		if !ok {
			return boardBodyKey{missing: true}
		}
		return boardBodyKey{source: rec.OpenUISource}
	})

	hostPaused := ui.NewMemo(func() bool {
		if !openSig.Get() {
			return true
		}
		if props.WindowPaused != nil && props.WindowPaused.Get() {
			return true
		}
		_, ok := lookupBoardRecord(boardsSig.Get(), boardID)
		return !ok
	})

	if props.OnBoardVisibleChange != nil {
		feedSigMemo := ui.NewMemo(func() string {
			rec, ok := lookupBoardRecord(boardsSig.Get(), boardID)
			if !ok {
				return ""
			}
			return boardFeedIDsKey(rec.Feeds)
		})
		visTok := dockState.allocVisibleToken()
		visibleActive := false
		var lastRec bothome.BoardRecord
		lastFeedsKey := ""
		releaseVisible := func() {
			if !visibleActive {
				return
			}
			visibleActive = false
			rec := lastRec
			if cur, ok := lookupBoardRecord(boardsSig.Peek(), boardID); ok {
				rec = cur
			}
			lastRec = bothome.BoardRecord{}
			lastFeedsKey = ""
			if notify, nowVis := dockState.setCardVisible(boardID, visTok, false); notify && len(rec.Feeds) > 0 {
				props.OnBoardVisibleChange(rec, nowVis)
			}
		}
		ui.Effect(func() {
			visible := !hostPaused.Get()
			feedsKey := feedSigMemo.Get()
			if !visible {
				releaseVisible()
				return
			}
			rec, ok := lookupBoardRecord(boardsSig.Peek(), boardID)
			if !ok {
				releaseVisible()
				return
			}
			if !visibleActive {
				visibleActive = true
				lastRec = rec
				lastFeedsKey = feedsKey
				if notify, nowVis := dockState.setCardVisible(boardID, visTok, true); notify && len(rec.Feeds) > 0 {
					props.OnBoardVisibleChange(rec, nowVis)
				}
				return
			}
			if feedsKey != lastFeedsKey {
				prevRec := lastRec
				lastRec = rec
				lastFeedsKey = feedsKey
				if removed := diffBoardFeeds(prevRec.Feeds, rec.Feeds); len(removed) > 0 {
					dropRec := prevRec
					dropRec.Feeds = removed
					props.OnBoardVisibleChange(dropRec, false)
				}
				if added := diffBoardFeeds(rec.Feeds, prevRec.Feeds); len(added) > 0 {
					addRec := rec
					addRec.Feeds = added
					props.OnBoardVisibleChange(addRec, true)
				}
				return
			}
			lastRec = rec
		})
		ui.OnCleanup(releaseVisible)
	}

	barH := float32(34)
	barBG := kit.ChatCanvas(p)
	if !embedded {
		barH = kit.HeaderHeight(t.Ruler)
		barBG = kit.ChatSurface(p)
	}

	ui.Column().Role(ui.RoleGroup).Label("Board "+boardID).Style(
		s.Grow(1),
		s.Width(s.Fill),
		s.MinWidth(0),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Overflow(s.Clip),
	).Children(func() {
		ui.Dynamic(func() {
			hv := headerMemo.Get()
			if hv.missing {
				return
			}
			ui.Row().Role(ui.RoleToolbar).Label("Board detail toolbar").Style(
				s.Width(s.Fill),
				s.Height(barH),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(0, 10),
				s.Background(barBG),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
				s.Overflow(s.Clip),
			).Children(func() {
				ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Text(hv.title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.Ellipsis("\u2026"),
					)
					if hv.subtitle != "" {
						ui.Text(hv.subtitle).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
							s.TextColor(kit.Color(p.TextSub)),
							s.SingleLine(true),
							s.Ellipsis("\u2026"),
						)
					}
				})

				ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
					if hv.remoteWatchCount > 0 {
						renderBoardRemoteSyncedBadge(t)
					}
					if hv.hasFeeds {
						renderBoardFeedControls(t, hv.feedState, func(start bool) {
							if props.OnFeedToggle != nil {
								if rec, ok := lookupBoardRecord(boardsSig.Peek(), boardID); ok {
									props.OnFeedToggle(rec, start)
								}
							}
						})
					}
					renderBoardRemoteSyncButton(t, props, boardsSig, hv, onOpenRemoteSync)
					renderBoardActionButtons(t, props, boardsSig, boardID, onSave)
					ui.Box().Style(
						s.Width(sep),
						s.Height(14),
						s.Background(kit.Color(p.Outline)),
						s.NoShrink(true),
					)
					renderCompactHeaderGhostButton(
						t,
						icons.ChevronLeft,
						t.T(i18n.KeyBoardBackToGallery),
						t.T(i18n.KeyBoardBackToGallery),
						dockState.BackToGallery,
					)
					if !embedded {
						kit.IconButton(kit.IconButtonProps{
							Tokens:   t,
							Label:    t.T(i18n.KeyCommonClose),
							Tooltip:  t.T(i18n.KeyCommonClose),
							Size:     kit.IconButtonCompact,
							Icon:     icons.Close,
							IconSize: kit.IconSizeMicro,
							OnClick:  onClose,
						})
					}
				})
			})
		})

		ui.Column().Label("Board detail body").TrackScroll(dockState.scroll).Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Overflow(s.Scroll),
			s.Padding(10, 12),
			s.Background(kit.ChatCanvas(p)),
		).Children(func() {
			ui.Dynamic(func() {
				bk := bodyKeyMemo.Get()
				if bk.missing {
					return
				}
				rec, ok := lookupBoardRecord(boardsSig.Peek(), boardID)
				if !ok {
					return
				}
				entry := dockState.ensureRuntime(props.ToolHandler, rec)

				openui.RenderDocument(openui.RenderProps{
					Tokens:     t,
					Doc:        entry.doc,
					Runtime:    entry.rt,
					HostPaused: hostPaused,
					Policy:     props.LivePolicy,
					OnAction: func(ev openui.ActionEvent) {
						if props.OnBoardAction != nil {
							cur, ok := lookupBoardRecord(boardsSig.Peek(), boardID)
							if !ok {
								cur = rec
							}
							props.OnBoardAction(cur, ev)
						}
					},
					SourceText: rec.OpenUISource,
					SurfaceID:  "board:" + boardID,
					Embedded:   true,
				})

				if props.OnBoardEdit != nil {
					ui.Watch(
						func() uint64 { return entry.rt.Revision().Get() },
						func(_, prev uint64) {
							snap := entry.rt.StateSnapshot()
							dockState.mu.Lock()
							if prev == 0 || entry.lastState == nil {
								entry.lastState = snap
								dockState.mu.Unlock()
								return
							}
							type stateEdit struct {
								key string
								val any
							}
							var edits []stateEdit
							for _, k := range slices.Sorted(maps.Keys(snap)) {
								val := snap[k]
								if prevVal, existed := entry.lastState[k]; existed && reflect.DeepEqual(prevVal, val) {
									continue
								}
								entry.lastState[k] = val
								edits = append(edits, stateEdit{key: k, val: val})
							}
							dockState.mu.Unlock()
							if len(edits) == 0 {
								return
							}
							cur, ok := lookupBoardRecord(boardsSig.Peek(), boardID)
							if !ok {
								cur = rec
							}
							for _, ed := range edits {
								fieldKey := strings.TrimPrefix(ed.key, "$")
								if _, hadDollar := cur.State[ed.key]; hadDollar {
									fieldKey = ed.key
								}
								props.OnBoardEdit(boardID, fieldKey, ed.val, cur.Revision)
							}
						},
					)
				}
			})
		})
	})
}

func boardFeedIDsKey(specs []bothome.FeedSpec) string {
	if len(specs) == 0 {
		return ""
	}
	ids := make([]string, 0, len(specs))
	for _, f := range specs {
		if id := strings.TrimSpace(f.ID); id != "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return strings.Join(ids, "\x00")
}

func diffBoardFeeds(src, exclude []bothome.FeedSpec) []bothome.FeedSpec {
	if len(src) == 0 {
		return nil
	}
	skip := make(map[string]struct{}, len(exclude))
	for _, f := range exclude {
		if id := strings.TrimSpace(f.ID); id != "" {
			skip[id] = struct{}{}
		}
	}
	var out []bothome.FeedSpec
	for _, f := range src {
		id := strings.TrimSpace(f.ID)
		if id == "" {
			continue
		}
		if _, found := skip[id]; !found {
			out = append(out, f)
		}
	}
	return out
}

func boardDisplayTitle(t kit.Tokens, board bothome.BoardRecord) string {
	if title := strings.TrimSpace(board.Title); title != "" {
		return title
	}
	if id := strings.TrimSpace(board.ID); id != "" {
		return id
	}
	return t.T(i18n.KeyBoardTitle)
}

func pruneBoardRuntimes(runtimes map[string]*boardRuntimeEntry, active []bothome.BoardRecord) {
	if len(runtimes) == 0 {
		return
	}
	keep := make(map[string]bool, len(active))
	for _, b := range active {
		keep[b.ID] = true
	}
	for id, entry := range runtimes {
		if !keep[id] {
			if entry != nil && entry.rt != nil {
				entry.rt.CancelInFlight()
			}
			delete(runtimes, id)
		}
	}
}

func ensureBoardRuntimeLocked(
	runtimes map[string]*boardRuntimeEntry,
	toolHandler openui.ToolHandlerCtx,
	rec bothome.BoardRecord,
) (entry *boardRuntimeEntry, sourceChanged bool, hydrateState map[string]any) {
	entry, ok := runtimes[rec.ID]
	if !ok {
		doc := parseBoardDocument(rec)
		entry = &boardRuntimeEntry{
			rt:         openui.NewRuntimeCtx(toolHandler),
			lastRev:    rec.Revision,
			lastSource: rec.OpenUISource,
			doc:        doc,
		}
		runtimes[rec.ID] = entry
		return entry, false, nil
	}
	entry.rt.SetToolHandlerCtx(toolHandler)
	sourceChanged = rec.OpenUISource != entry.lastSource || entry.doc == nil
	revChanged := rec.Revision != entry.lastRev
	if sourceChanged {
		entry.doc = parseBoardDocument(rec)
		entry.lastSource = rec.OpenUISource
	}
	if revChanged {
		entry.lastRev = rec.Revision
		hydrateState = rec.State
		if entry.doc != nil {
			entry.doc.ContextJSON = formatBoardContextJSON(rec.State)
		}
	}
	return entry, sourceChanged, hydrateState
}

func parseBoardDocument(rec bothome.BoardRecord) *openui.Document {
	doc := openui.ParseBatch(boardOpenUILib(), rec.OpenUISource)
	if doc != nil {
		if ctxJSON := formatBoardContextJSON(rec.State); ctxJSON != "" {
			doc.ContextJSON = ctxJSON
		}
	}
	return doc
}

func normalizeBoardStateMap(state map[string]any) map[string]any {
	if len(state) == 0 {
		return nil
	}
	out := make(map[string]any, len(state))
	for _, rawKey := range slices.Sorted(maps.Keys(state)) {
		normKey := normalizeBoardStateKey(rawKey)
		if normKey == "" {
			continue
		}
		out[normKey] = state[rawKey]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func hydrateBoardState(d *DockState, entry *boardRuntimeEntry, state map[string]any) {
	if entry == nil || entry.rt == nil || len(state) == 0 {
		return
	}
	norm := normalizeBoardStateMap(state)
	if len(norm) == 0 {
		return
	}
	snap := entry.rt.StateSnapshot()
	if d != nil {
		d.mu.Lock()
	}
	if entry.lastState == nil {
		entry.lastState = snap
	}
	for k, val := range norm {
		entry.lastState[k] = val
	}
	if d != nil {
		d.mu.Unlock()
	}
	entry.rt.SyncState(norm)
}

func normalizeBoardStateKey(key string) string {
	clean := strings.TrimSpace(key)
	if clean == "" {
		return ""
	}
	if !strings.HasPrefix(clean, "$") {
		return "$" + clean
	}
	return clean
}

func formatBoardContextJSON(state map[string]any) string {
	if len(state) == 0 {
		return ""
	}
	normalized := make(map[string]any, len(state))
	for k, v := range state {
		clean := normalizeBoardStateKey(k)
		if clean == "" {
			continue
		}
		normalized[clean] = v
	}
	if len(normalized) == 0 {
		return ""
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		return ""
	}
	return string(raw)
}

func aggregateBoardFeedState(specs []bothome.FeedSpec, stateMap map[string]string) string {
	if len(specs) == 0 {
		return ""
	}
	best := "stopped"
	for _, f := range specs {
		st := strings.TrimSpace(stateMap[f.ID])
		switch st {
		case "error":
			return "error"
		case "wsl_stopped":
			best = "wsl_stopped"
		case "running", "starting":
			if best != "wsl_stopped" {
				best = "running"
			}
		case "idle_grace":
			if best == "stopped" {
				best = "idle_grace"
			}
		}
	}
	return best
}

func renderBoardFeedStatusPill(t kit.Tokens, state string) bool {
	p := t.Palette
	dotColor := kit.Color(p.TextSub)
	label := t.T(i18n.KeyBoardFeedIdle)
	isRunning := false
	switch state {
	case "running", "starting":
		dotColor = kit.Color(p.StatusGreen)
		label = t.T(i18n.KeyBoardFeedRunning)
		isRunning = true
	case "wsl_stopped":
		dotColor = kit.Color(p.StatusWarning)
		label = t.T(i18n.KeyBoardFeedWSLStopped)
	case "error":
		dotColor = kit.Color(p.StatusError)
		label = t.T(i18n.KeyBoardFeedError)
	}
	ui.Row().Role(ui.RoleStatus).Label(label).Tooltip(label).Style(
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(2, 6),
		s.Radius(kit.RadiusXS),
		s.Background(kit.ChatSurfaceHover(p)),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Width(6),
			s.Height(6),
			s.Radius(3),
			s.Background(dotColor),
			s.NoShrink(true),
		)
		ui.Text(label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(max(kit.CompactFontSize(t.UIFont)-2, kit.MicroFontMinSize)),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
	return isRunning
}

func renderBoardFeedControls(t kit.Tokens, state string, onToggle func(start bool)) {
	isRunning := renderBoardFeedStatusPill(t, state)
	toggleIcon := icons.Play
	toggleLabel := t.T(i18n.KeyBoardFeedStart)
	if isRunning {
		toggleIcon = icons.Stop
		toggleLabel = t.T(i18n.KeyBoardFeedStop)
	}
	kit.IconButton(kit.IconButtonProps{
		Tokens:   t,
		Label:    toggleLabel,
		Tooltip:  toggleLabel,
		Size:     kit.IconButtonCompact,
		Icon:     toggleIcon,
		IconSize: 12,
		HoverBg:  t.Palette.UIChatSurfaceHover(),
		OnClick: func() {
			if onToggle != nil {
				onToggle(!isRunning)
			}
		},
	})
}

func renderBoardRemoteSyncedBadge(t kit.Tokens) {
	kit.Badge(kit.BadgeProps{
		Tokens: t,
		Text:   t.T(i18n.KeyBoardRemoteSynced),
		Tone:   kit.BadgeSuccess,
		Label:  t.T(i18n.KeyBoardRemoteSynced),
		RenderIcon: func() {
			icons.Render(icons.Globe, 11)
		},
	})
}

func renderBoardRemoteSyncButton(
	t kit.Tokens,
	props BoardDockProps,
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	cv boardCardView,
	onOpenDialog func(boardID string),
) {
	if cv.remoteChannelCount == 0 && cv.remoteWatchCount == 0 {
		return
	}
	quickStop := cv.remoteWatchCount == 1 && cv.remoteChannelCount <= 1
	label := t.T(i18n.KeyBoardRemoteSync)
	if quickStop {
		label = t.T(i18n.KeyBoardRemoteSyncStop)
	}
	btn := kit.IconButton(kit.IconButtonProps{
		Tokens:   t,
		Label:    label,
		Tooltip:  label,
		Size:     kit.IconButtonCompact,
		Icon:     icons.Globe,
		IconSize: 13,
		Active:   cv.remoteWatchCount > 0,
		HoverBg:  t.Palette.UIChatSurfaceHover(),
		OnClick: func() {
			rec, ok := lookupBoardRecord(boardsSig.Peek(), cv.id)
			if !ok {
				return
			}
			if quickStop {
				if props.OnRemoteSyncStop != nil {
					props.OnRemoteSyncStop(rec, cv.remoteSingleWatch.WatchID, cv.remoteSingleWatch.ChannelID)
				}
				return
			}
			if cv.remoteWatchCount == 0 && cv.remoteChannelCount == 1 && cv.remoteSingleTarget.HasBoundThread {
				if props.OnRemoteSyncStart != nil {
					props.OnRemoteSyncStart(rec, cv.remoteSingleTarget.ID, "")
				}
				return
			}
			if onOpenDialog != nil {
				onOpenDialog(cv.id)
			}
		},
	})
	if cv.remoteWatchCount > 0 {
		btn.Style(s.Background(kit.ChatSurfaceHover(t.Palette)))
	}
}

func resolveRemoteChannelID(selected string, channels []RemoteChannelOption) string {
	if cid := strings.TrimSpace(selected); cid != "" {
		return cid
	}
	if len(channels) > 0 {
		return channels[0].ID
	}
	return ""
}

func renderBoardRemoteSyncDialog(
	t kit.Tokens,
	sep float32,
	openSig *ui.Signal[bool],
	boardIDSig *ui.Signal[string],
	boardsSig *ui.Signal[[]bothome.BoardRecord],
	props BoardDockProps,
) {
	if openSig == nil {
		return
	}
	p := t.Palette
	closeModal := func() {
		openSig.Set(false)
	}

	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		kit.StyleDialog(t, backdrop, panel, t.T(i18n.KeyBoardRemoteSyncDialogTitle), 480)
		backdrop.Style(s.ZIndex(64))

		initialChannel := ""
		if props.RemoteChannels != nil {
			initialChannel = resolveRemoteChannelID("", props.RemoteChannels.Peek())
		}
		selectedChannelSig := ui.NewSignal(initialChannel)
		threadIDSig := ui.NewSignal("")

		kit.DialogHeader(t, icons.Globe, t.T(i18n.KeyBoardRemoteSyncDialogTitle), t.T(i18n.KeyCommonClose), closeModal)

		ui.Dynamic(func() {
			bid := strings.TrimSpace(boardIDSig.Get())
			rec, ok := lookupBoardRecord(boardsSig.Get(), bid)
			if !ok {
				return
			}
			var channels []RemoteChannelOption
			if props.RemoteChannels != nil {
				channels = props.RemoteChannels.Get()
			}
			var watches []RemoteWatchInfo
			if props.RemoteWatches != nil {
				watches = boardRemoteWatchesFor(props.RemoteWatches.Get(), bid)
			}

			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				if len(watches) > 0 {
					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						kit.MicroLabel(t, t.T(i18n.KeyBoardRemoteSyncActiveList))
						for _, w := range watches {
							watch := w
							ui.Row().Style(
								s.Width(s.Fill),
								s.Padding(6, 10),
								s.Align(s.Center),
								s.Justify(s.SpaceBetween),
								s.Gap(8),
								s.Radius(kit.RadiusSM),
								s.Background(kit.ChatSurface(p)),
								s.BorderWidth(sep),
								s.BorderColor(kit.Color(p.Outline)),
							).Children(func() {
								label := watch.ChannelID
								if watch.ExternalThreadID != "" {
									label = label + " · " + watch.ExternalThreadID
								}
								ui.Text(label).Style(
									kit.MonoMicroAttrs(t, label),
									s.TextColor(kit.Color(p.TextMain)),
									s.Grow(1),
									s.MinWidth(0),
									s.SingleLine(true),
									s.Ellipsis("\u2026"),
								)
								kit.Button(kit.ButtonProps{
									Tokens:  t,
									Text:    t.T(i18n.KeyBoardRemoteSyncStop),
									Label:   "Stop watch " + watch.WatchID,
									Variant: kit.ButtonDanger,
									Compact: true,
									OnClick: func() {
										if props.OnRemoteSyncStop != nil {
											props.OnRemoteSyncStop(rec, watch.WatchID, watch.ChannelID)
										}
										closeModal()
									},
								})
							})
						}
					})
				}

				if len(channels) > 0 {
					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						kit.MicroLabel(t, t.T(i18n.KeyBoardRemoteSyncChannel))
						opts := make([]kit.SegmentedOption, len(channels))
						for i, ch := range channels {
							name := strings.TrimSpace(ch.DisplayName)
							if name == "" {
								name = ch.ID
							}
							opts[i] = kit.SegmentedOption{
								ID:    ch.ID,
								Label: name,
								A11y:  "Select remote channel " + ch.ID,
							}
						}
						ui.Dynamic(func() {
							sel := resolveRemoteChannelID(selectedChannelSig.Get(), channels)
							kit.SegmentedControl(kit.SegmentedProps{
								Tokens:   t,
								Label:    t.T(i18n.KeyBoardRemoteSyncChannel),
								Selected: sel,
								Compact:  true,
								Options:  opts,
								OnSelect: func(id string) { selectedChannelSig.Set(id) },
							})
						})
					})

					ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
						kit.MicroLabel(t, t.T(i18n.KeyBoardRemoteSyncThread))
						inputBg := kit.ChatCanvas(p)
						if p.Raw.IsLight {
							inputBg = kit.ElevatedSurface(p)
						}
						in := ui.TextInput(threadIDSig).Placeholder(t.T(i18n.KeyBoardRemoteSyncThreadPlaceholder))
						in.Label(t.T(i18n.KeyBoardRemoteSyncThread)).FocusRing(false).Style(
							s.Width(s.Fill),
							s.Height(kit.ControlHeight),
							s.Padding(0, 10),
							s.Radius(kit.RadiusMD),
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.Background(inputBg),
							s.BorderWidth(sep),
							s.BorderColor(kit.Color(p.Outline)),
							s.Focused(s.BorderColor(kit.AccentFill(p))),
							s.TextColor(kit.Color(p.TextMain)),
						)
					})
				}
			})

			kit.DialogFooter(t, nil, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyCommonCancel),
					Label:   t.T(i18n.KeyCommonCancel),
					Variant: kit.ButtonGhost,
					OnClick: closeModal,
				})
				if len(channels) > 0 {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyBoardRemoteSyncStart),
						Label:   t.T(i18n.KeyBoardRemoteSyncStart),
						Icon:    icons.Globe,
						Variant: kit.ButtonPrimary,
						OnClick: func() {
							cid := resolveRemoteChannelID(selectedChannelSig.Peek(), channels)
							if cid != "" && props.OnRemoteSyncStart != nil {
								props.OnRemoteSyncStart(rec, cid, strings.TrimSpace(threadIDSig.Peek()))
							}
							closeModal()
						},
					})
				}
			})
		})
	})
}
