package kit

import (
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TabItem is a comparable value type so ui.For diffs tabs cleanly without remounts.
type TabItem struct {
	ID         string
	Title      string
	Subtitle   string
	Icon       string
	Closable   bool
	Dirty      bool
	GroupID    string
	GroupLabel string
	GroupColor string
}

type tabEntry struct {
	item       TabItem
	groupStart bool
	groupEnd   bool
	groupColor s.Color
	hasColor   bool
}

type TabDropRect struct {
	ID         string
	GroupID    string
	GroupColor s.Color
	HasColor   bool
	X          float32
	W          float32
}

type TabDropResult struct {
	TargetIndex   int
	TargetGroupID string
	GroupColor    s.Color
	HasColor      bool
	IndicatorX    float32
	Valid         bool
}

func ComputeTabDropTarget(rects []TabDropRect, draggedID string, pointerX float32) TabDropResult {
	if draggedID == "" || len(rects) <= 1 {
		return TabDropResult{}
	}
	origIdx := -1
	for i, r := range rects {
		if r.ID == draggedID {
			origIdx = i
			break
		}
	}
	if origIdx < 0 {
		return TabDropResult{}
	}
	dragged := rects[origIdx]
	origGroupID := dragged.GroupID

	rest := make([]TabDropRect, 0, len(rects)-1)
	for i, r := range rects {
		if i != origIdx {
			rest = append(rest, r)
		}
	}

	var res TabDropResult
	matched := false
	for i, tab := range rest {
		if tab.W <= 0 {
			continue
		}
		endX := tab.X + tab.W
		inTab := pointerX >= tab.X && (pointerX < endX || (i == len(rest)-1 && pointerX <= endX))
		if !inTab {
			continue
		}
		matched = true
		mid := tab.X + tab.W/2
		if pointerX < mid {
			res.TargetIndex = i
			res.IndicatorX = tab.X
			if tab.GroupID != "" {
				sameLeft := (i > 0 && rest[i-1].GroupID == tab.GroupID) ||
					(i == origIdx && origGroupID == tab.GroupID)
				if sameLeft || pointerX >= tab.X+tab.W*0.25 {
					res.TargetGroupID = tab.GroupID
					res.GroupColor = tab.GroupColor
					res.HasColor = tab.HasColor
				}
			}
		} else {
			res.TargetIndex = i + 1
			res.IndicatorX = endX
			if tab.GroupID != "" {
				sameRight := (i+1 < len(rest) && rest[i+1].GroupID == tab.GroupID) ||
					(i+1 == origIdx && origGroupID == tab.GroupID)
				if sameRight || pointerX <= tab.X+tab.W*0.75 {
					res.TargetGroupID = tab.GroupID
					res.GroupColor = tab.GroupColor
					res.HasColor = tab.HasColor
				}
			}
		}
		break
	}

	if !matched {
		if dragged.W > 0 && pointerX >= dragged.X && pointerX <= dragged.X+dragged.W {
			return TabDropResult{}
		}
		lastRest := rest[len(rest)-1]
		if pointerX < rest[0].X {
			res.TargetIndex = 0
			res.IndicatorX = rects[0].X
		} else if pointerX > lastRest.X+lastRest.W {
			lastRect := rects[len(rects)-1]
			res.TargetIndex = len(rest)
			res.IndicatorX = lastRect.X + lastRect.W
		} else {
			for i := 0; i+1 < len(rest); i++ {
				if pointerX >= rest[i].X+rest[i].W && pointerX <= rest[i+1].X {
					res.TargetIndex = i + 1
					res.IndicatorX = rest[i+1].X
					if rest[i].GroupID != "" && rest[i].GroupID == rest[i+1].GroupID {
						res.TargetGroupID = rest[i].GroupID
						res.GroupColor = rest[i].GroupColor
						res.HasColor = rest[i].HasColor
					}
					break
				}
			}
		}
	}

	if res.TargetIndex == origIdx && res.TargetGroupID == origGroupID {
		return TabDropResult{}
	}
	res.Valid = true
	return res
}

// ComputeExternalTabDropTarget computes the drop slot for a tab dragged from another window.
func ComputeExternalTabDropTarget(rects []TabDropRect, pointerX, fallbackX float32) TabDropResult {
	if len(rects) == 0 {
		return TabDropResult{TargetIndex: 0, IndicatorX: fallbackX, Valid: true}
	}
	for i, tab := range rects {
		if tab.W <= 0 {
			continue
		}
		endX := tab.X + tab.W
		if pointerX < tab.X {
			return TabDropResult{TargetIndex: i, IndicatorX: tab.X, Valid: true}
		}
		if pointerX <= endX {
			mid := tab.X + tab.W/2
			if pointerX < mid {
				res := TabDropResult{TargetIndex: i, IndicatorX: tab.X, Valid: true}
				if tab.GroupID != "" && ((i > 0 && rects[i-1].GroupID == tab.GroupID) || pointerX >= tab.X+tab.W*0.25) {
					res.TargetGroupID = tab.GroupID
					res.GroupColor = tab.GroupColor
					res.HasColor = tab.HasColor
				}
				return res
			}
			res := TabDropResult{TargetIndex: i + 1, IndicatorX: endX, Valid: true}
			if tab.GroupID != "" && ((i+1 < len(rects) && rects[i+1].GroupID == tab.GroupID) || pointerX <= tab.X+tab.W*0.75) {
				res.TargetGroupID = tab.GroupID
				res.GroupColor = tab.GroupColor
				res.HasColor = tab.HasColor
			}
			return res
		}
	}
	last := rects[len(rects)-1]
	return TabDropResult{TargetIndex: len(rects), IndicatorX: last.X + last.W, Valid: true}
}

type tabDropOverlay struct {
	visible bool
	left    float32
	color   s.Color
}

// TabBarDropController exposes live tab-bar geometry and external cross-window drop feedback.
type TabBarDropController struct {
	mu              sync.RWMutex
	barBounds       func() ui.Rect
	leftOrigin      func() float32
	computeExternal func(pointerX float32) TabDropResult
	accentColor     s.Color
	externalOverlay *ui.Signal[tabDropOverlay]
	post            func(func())
}

func NewTabBarDropController() *TabBarDropController {
	return &TabBarDropController{}
}

func (c *TabBarDropController) bind(
	barBounds func() ui.Rect,
	leftOrigin func() float32,
	computeExternal func(float32) TabDropResult,
	accent s.Color,
	overlay *ui.Signal[tabDropOverlay],
	post func(func()),
) func() {
	if c == nil {
		return func() {}
	}
	c.mu.Lock()
	c.barBounds = barBounds
	c.leftOrigin = leftOrigin
	c.computeExternal = computeExternal
	c.accentColor = accent
	c.externalOverlay = overlay
	c.post = post
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		if c.externalOverlay == overlay {
			c.barBounds = nil
			c.leftOrigin = nil
			c.computeExternal = nil
			c.externalOverlay = nil
			c.post = nil
		}
		c.mu.Unlock()
	}
}

func (c *TabBarDropController) BarBounds() ui.Rect {
	if c == nil {
		return ui.Rect{}
	}
	c.mu.RLock()
	fn := c.barBounds
	c.mu.RUnlock()
	if fn == nil {
		return ui.Rect{}
	}
	return fn()
}

func (c *TabBarDropController) DropTargetAt(windowX float32) TabDropResult {
	if c == nil {
		return TabDropResult{}
	}
	c.mu.RLock()
	fn := c.computeExternal
	c.mu.RUnlock()
	if fn == nil {
		return TabDropResult{}
	}
	return fn(windowX)
}

func (c *TabBarDropController) SetExternalHover(windowX float32) TabDropResult {
	if c == nil {
		return TabDropResult{}
	}
	c.mu.RLock()
	fn := c.computeExternal
	leftFn := c.leftOrigin
	accent := c.accentColor
	overlay := c.externalOverlay
	post := c.post
	c.mu.RUnlock()
	if fn == nil || overlay == nil {
		return TabDropResult{}
	}
	res := fn(windowX)
	next := tabDropOverlay{}
	if res.Valid {
		col := accent
		if res.HasColor {
			col = res.GroupColor
		}
		var origin float32
		if leftFn != nil {
			origin = leftFn()
		}
		left := max(res.IndicatorX-origin-1.25, 0)
		next = tabDropOverlay{visible: true, left: left, color: col}
	}
	if post != nil {
		post(func() { overlay.Set(next) })
	} else {
		overlay.Set(next)
	}
	return res
}

func (c *TabBarDropController) ClearExternalHover() {
	if c == nil {
		return
	}
	c.mu.RLock()
	overlay := c.externalOverlay
	post := c.post
	c.mu.RUnlock()
	if overlay == nil {
		return
	}
	if post != nil {
		post(func() { overlay.Set(tabDropOverlay{}) })
	} else {
		overlay.Set(tabDropOverlay{})
	}
}

type tabDragController struct {
	dragTabID       *ui.Signal[string]
	dragSel         *ui.Selector[string]
	dragOffsetX     *ui.Signal[float32]
	settlingID      *ui.Signal[string]
	settlingSel     *ui.Selector[string]
	dropOverlay     *ui.Signal[tabDropOverlay]
	tabEls          map[string]ui.Element
	suppressClickID string
	computeDrop     func(draggedID string, pointerX float32) TabDropResult
	tabCount        func() int
	barBounds       func() ui.Rect
	leftOrigin      func() float32
	accentColor     s.Color
	post            func(func())
}

var tabDragSettleMotion = ui.Animate(&ui.Transition{
	Pose:      true,
	Position:  true,
	Animation: ui.Animation{Spring: ui.SpringOptions{Duration: 220 * time.Millisecond}},
})

func ParseHexColor(raw string) (s.Color, bool) {
	hex := strings.TrimPrefix(strings.TrimSpace(raw), "#")
	if len(hex) != 6 {
		return s.Color{}, false
	}
	var nib [6]uint8
	for i := 0; i < 6; i++ {
		d, ok := hexNibble(hex[i])
		if !ok {
			return s.Color{}, false
		}
		nib[i] = d
	}
	return s.RGBA(nib[0]<<4|nib[1], nib[2]<<4|nib[3], nib[4]<<4|nib[5], 1), true
}

func hexNibble(ch byte) (uint8, bool) {
	switch {
	case ch >= '0' && ch <= '9':
		return ch - '0', true
	case ch >= 'a' && ch <= 'f':
		return ch - 'a' + 10, true
	case ch >= 'A' && ch <= 'F':
		return ch - 'A' + 10, true
	default:
		return 0, false
	}
}

// CustomWindowControls configures custom caption buttons when TitleBarHidden hides native buttons;
// the maximize button calls Element.MaximizeButton() for Win11 Snap Layouts.
type CustomWindowControls struct {
	Enabled        bool
	Maximized      func() bool
	OnMinimize     func()
	OnMaximize     func()
	OnClose        func()
	RenderMinimize func()
	RenderMaximize func(maximized bool)
	RenderClose    func()
}

type TitleTabBarProps struct {
	Tokens        Tokens
	Tabs          func() []TabItem
	ActiveID      func() string
	WindowFocused func() bool

	Leading        func()
	AfterNewTab    func()
	Trailing       func()
	RenderTabIcon  func(tab TabItem)
	RenderNewTab   func()
	RenderCloseTab func()

	Label       string
	NewTabLabel string

	OnSelect        func(id string)
	OnClose         func(id string)
	OnNewTab        func()
	OnDoubleClick   func()
	OnMoveTab       func(tabID string, targetIndex int, targetGroupID string)
	CanTearOutTab   func(tabID string) bool
	OnTearOutTab    func(tabID string, grabOffsetX float32, windowPt ui.Point)
	OnDragSingleTab func(tabID string, grabOffsetX float32, windowPt ui.Point)
	DropController  *TabBarDropController

	CustomControls *CustomWindowControls

	// IgnoreTitleBarInsets skips ui.Context.TitleBar() system caption cutout padding.
	IgnoreTitleBarInsets bool

	CloseButtonOnLeft bool

	HideTabIndicators bool
}

func TitleTabBar(props TitleTabBarProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	c := ui.Current()
	barInsets := c.TitleBar()

	barLabel := props.Label
	if barLabel == "" {
		barLabel = "Title tab bar"
	}
	newTabLabel := props.NewTabLabel
	if newTabLabel == "" {
		newTabLabel = "New tab"
	}
	tabsFn := props.Tabs
	if tabsFn == nil {
		tabsFn = func() []TabItem { return nil }
	}
	activeIDFn := props.ActiveID
	if activeIDFn == nil {
		activeIDFn = func() string { return "" }
	}

	customCaption := props.CustomControls != nil && props.CustomControls.Enabled
	tabHeight := float32(r.TabBarHeight - r.PanelSeparatorWidth)
	dotSize := float32(6)

	bar := ui.Row().DragWindow().Role(ui.RoleTabList).Label(barLabel)
	if props.OnDoubleClick != nil {
		bar.OnWindowDoubleClick(props.OnDoubleClick)
	}
	bar.Style(s.Dynamic(func() s.Attr {
		baseH := float32(r.TabBarHeight)
		padLeft := gapMedium(r) * 2
		padRight := gapMedium(r)
		if !props.IgnoreTitleBarInsets {
			b := barInsets.Get()
			if b.Height > baseH {
				baseH = b.Height
			}
			if b.Left > padLeft {
				padLeft = b.Left
			}
			if !customCaption {
				padRight = b.Right + gapMedium(r)
			}
		}
		if customCaption {
			padRight = gapSmall(r)
		}
		barBg := p.Raw.Background
		if p.Raw.IsLight {
			barBg = p.Surface1
		}
		return s.Of(
			s.Position(s.Relative),
			s.Width(s.Fill),
			s.Height(baseH),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(0),
			s.Padding(0, padRight, 0, padLeft),
			s.Background(Color(barBg)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(Color(p.Outline)),
		)
	}))

	bar.Children(func() {
		if props.Leading != nil {
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(gapSmall(r)),
				s.Margin(0, gapMedium(r), 0, 0),
				s.NoShrink(true),
			).Children(props.Leading)
		}

		type tabSnapshot struct {
			order []string
			byID  map[string]tabEntry
		}
		snapMemo := ui.NewMemoFunc(func() tabSnapshot {
			list := tabsFn()
			order := make([]string, len(list))
			byID := make(map[string]tabEntry, len(list))
			prevGID := ""
			for i, it := range list {
				col, hasColor := ParseHexColor(it.GroupColor)
				gid := it.GroupID
				groupStart := gid != "" && (i == 0 || prevGID != gid)
				groupEnd := gid != "" && (i+1 == len(list) || list[i+1].GroupID != gid)
				order[i] = it.ID
				byID[it.ID] = tabEntry{
					item:       it,
					groupStart: groupStart,
					groupEnd:   groupEnd,
					groupColor: col,
					hasColor:   hasColor,
				}
				prevGID = gid
			}
			return tabSnapshot{order: order, byID: byID}
		}, func(a, b tabSnapshot) bool {
			return slices.Equal(a.order, b.order) && maps.Equal(a.byID, b.byID)
		})
		orderMemo := ui.NewMemoFunc(func() []string {
			return snapMemo.Get().order
		}, slices.Equal)
		firstIDMemo := ui.NewMemo(func() string {
			order := orderMemo.Get()
			if len(order) == 0 {
				return ""
			}
			return order[0]
		})
		activeIDMemo := ui.NewMemo(activeIDFn)
		activeSel := ui.NewSelector[string](activeIDMemo)
		firstSel := ui.NewSelector[string](firstIDMemo)
		const (
			tabPreferredW = float32(184)
			tabMinW       = float32(104)
		)
		availW := ui.NewSignal[float32](0)
		alive := true
		ui.OnCleanup(func() { alive = false })
		var lastAvail float32
		hasNewTab := props.OnNewTab != nil || props.AfterNewTab != nil
		var newTabEl ui.Element

		shouldScroll := ui.NewMemo(func() bool {
			snap := snapMemo.Get()
			n := len(snap.order)
			if n <= 1 {
				return false
			}
			avail := availW.Get()
			if avail <= 0 {
				return false
			}
			return float32(n)*tabMinW > avail
		})

		leftGroup := ui.Row().Style(
			s.Position(s.Relative),
			s.Align(s.Center),
			s.Gap(0),
			s.MinWidth(0),
			s.Grow(1),
			s.Shrink(1),
		)
		var dragCtl *tabDragController
		externalDropOverlay := ui.NewSignal(tabDropOverlay{})
		tabEls := make(map[string]ui.Element)
		collectTabDropRects := func() []TabDropRect {
			snap := snapMemo.Peek()
			rects := make([]TabDropRect, 0, len(snap.order))
			for _, id := range snap.order {
				el, ok := tabEls[id]
				if !ok {
					continue
				}
				b := el.LayoutBounds()
				if b.W <= 0 {
					continue
				}
				ent := snap.byID[id]
				rects = append(rects, TabDropRect{
					ID:         id,
					GroupID:    ent.item.GroupID,
					GroupColor: ent.groupColor,
					HasColor:   ent.hasColor,
					X:          b.X,
					W:          b.W,
				})
			}
			return rects
		}
		safePost := func(fn func()) {
			c.Post(func() {
				if alive {
					fn()
				}
			})
		}
		if props.DropController != nil {
			unbind := props.DropController.bind(
				func() ui.Rect { return bar.LayoutBounds() },
				func() float32 { return leftGroup.LayoutBounds().X },
				func(pointerX float32) TabDropResult {
					return ComputeExternalTabDropTarget(collectTabDropRects(), pointerX, leftGroup.LayoutBounds().X)
				},
				Color(p.UIAccentFill()),
				externalDropOverlay,
				safePost,
			)
			ui.OnCleanup(unbind)
		}
		if props.OnMoveTab != nil || props.OnTearOutTab != nil || props.OnDragSingleTab != nil {
			dragTabID := ui.NewSignal("")
			dragOffsetX := ui.NewSignal[float32](0)
			settlingID := ui.NewSignal("")
			dropOverlay := ui.NewSignal(tabDropOverlay{})
			dragCtl = &tabDragController{
				dragTabID:   dragTabID,
				dragSel:     ui.NewSelector[string](dragTabID),
				dragOffsetX: dragOffsetX,
				settlingID:  settlingID,
				settlingSel: ui.NewSelector[string](settlingID),
				dropOverlay: dropOverlay,
				tabEls:      tabEls,
				accentColor: Color(p.UIAccentFill()),
				barBounds:   func() ui.Rect { return bar.LayoutBounds() },
				leftOrigin:  func() float32 { return leftGroup.LayoutBounds().X },
				tabCount:    func() int { return len(snapMemo.Peek().order) },
				post:        safePost,
				computeDrop: func(draggedID string, pointerX float32) TabDropResult {
					return ComputeTabDropTarget(collectTabDropRects(), draggedID, pointerX)
				},
			}
		}
		leftGroup.DrawOver(func(_ *ui.Painter, bounds ui.Rect) {
			avail := bounds.W
			if hasNewTab {
				if nw := newTabEl.LayoutBounds().W; nw > 0 {
					avail -= nw + gapSmall(r)
				}
			}
			if avail < tabMinW {
				avail = tabMinW
			}
			if math.Abs(float64(avail-lastAvail)) > 0.5 {
				lastAvail = avail
				next := avail
				c.Post(func() {
					if alive {
						availW.Set(next)
					}
				})
			}
		})
		leftGroup.Children(func() {
			ui.Row().Style(s.Dynamic(func() s.Attr {
				ov := s.ClipX
				if shouldScroll.Get() {
					ov = s.ScrollX
				}
				return s.Of(
					s.Align(s.Center),
					s.Gap(0),
					s.MinWidth(0),
					s.Shrink(1),
					s.Overflow(ov),
				)
			})).Children(func() {
				ui.For(orderMemo.Get, func(id string) string { return id }, func(tabID string) {
					entryMemo := ui.NewMemo(func() tabEntry {
						return snapMemo.Get().byID[tabID]
					})
					renderTab(
						t,
						props,
						tabID,
						entryMemo,
						activeSel,
						firstSel,
						dragCtl,
						shouldScroll.Get,
						tabPreferredW,
						tabMinW,
						tabHeight,
						dotSize,
					)
				})
			})

			activeDropOverlay := func() tabDropOverlay {
				if dragCtl != nil {
					if ov := dragCtl.dropOverlay.Get(); ov.visible {
						return ov
					}
				}
				return externalDropOverlay.Get()
			}
			if dragCtl != nil || props.DropController != nil {
				ui.Show(func() bool { return activeDropOverlay().visible }, func() {
					ui.Box().IgnoreInput(true).Label("Tab drop indicator").Style(s.Dynamic(func() s.Attr {
						ov := activeDropOverlay()
						return s.Of(
							s.Position(s.Absolute),
							s.Top(0),
							s.Left(ov.left),
							s.Width(2.5),
							s.Height(tabHeight),
							s.Radius(1.25),
							s.ZIndex(4),
							s.Background(ov.color),
						)
					}))
				})
			}

			if hasNewTab {
				newTabEl = ui.Row().Style(
					s.Align(s.Center),
					s.Gap(0),
					s.Margin(0, 0, 0, gapSmall(r)),
					s.Radius(RadiusSM),
					s.NoShrink(true),
				)
				newTabEl.Children(func() {
					if props.OnNewTab != nil {
						IconButton(IconButtonProps{
							Tokens:  t,
							Label:   newTabLabel,
							OnClick: props.OnNewTab,
							Content: func() {
								if props.RenderNewTab != nil {
									props.RenderNewTab()
									return
								}
								ui.Text("+").Style(
									ApplyUIFont(t.UIFont),
									s.TextColor(Color(p.TextMain)),
									s.NoWrap(true),
								)
							},
						})
					}
					if props.AfterNewTab != nil {
						props.AfterNewTab()
					}
				})
			}

			ui.Spacer()
		})

		if props.Trailing != nil {
			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(gapSmall(r)),
				s.NoShrink(true),
			).Children(props.Trailing)
		}

		if customCaption {
			renderCustomWindowControls(t, props.CustomControls)
		}

		if props.WindowFocused != nil {
			ui.Show(func() bool { return !props.WindowFocused() }, func() {
				ui.Box().IgnoreInput(true).Style(
					s.Position(s.Absolute),
					s.Insets(0),
					s.ZIndex(1),
					s.Background(Color(p.UnfocusedHeaderDim)),
				)
			})
		}
	})

	return bar
}

func tabTooltipText(it TabItem) string {
	parts := make([]string, 0, 3)
	if it.GroupLabel != "" && !strings.EqualFold(it.GroupLabel, it.Title) {
		parts = append(parts, it.GroupLabel)
	}
	if it.Title != "" {
		parts = append(parts, it.Title)
	}
	if it.Subtitle != "" {
		parts = append(parts, it.Subtitle)
	}
	return strings.Join(parts, " \u00b7 ")
}

func renderTab(
	t Tokens,
	props TitleTabBarProps,
	tabID string,
	entryMemo *ui.Memo[tabEntry],
	activeSel *ui.Selector[string],
	firstSel *ui.Selector[string],
	dragCtl *tabDragController,
	scrollMode func() bool,
	preferredW float32,
	minW float32,
	tabHeight float32,
	dotSize float32,
) {
	r := t.Ruler
	p := t.Palette
	isActive := func() bool { return activeSel.Is(tabID) }
	closeSize := float32(26)
	var closeBtnEl ui.Element

	item := ui.Row().
		Role(ui.RoleTab).
		Label(func() string { return entryMemo.Get().item.Title }).
		Tooltip(func() string {
			return tabTooltipText(entryMemo.Get().item)
		}).
		AccessSelected(isActive).
		Style(s.Dynamic(func() s.Attr {
			entry := entryMemo.Get()
			bg := s.Transparent
			hoverBg := Color(p.Surface1)
			if p.Raw.IsLight {
				hoverBg = Color(p.Surface2)
			}
			if isActive() {
				if p.Raw.IsLight {
					bg = Color(p.Raw.Background)
					hoverBg = Color(p.Raw.Background)
				} else {
					bg = Color(p.Surface2)
					hoverBg = Color(p.Surface2)
				}
			}
			padLeft, padRight := float32(12), float32(12)
			if entry.item.Closable && props.OnClose != nil {
				padLeft, padRight = 10, 34
				if props.CloseButtonOnLeft {
					padLeft, padRight = 34, 10
				}
			}
			sep := float32(r.PanelSeparatorWidth)
			leftSep := float32(0)
			if firstSel.Is(tabID) {
				leftSep = sep
			}
			widthAttr := s.Of(s.Width(preferredW), s.MinWidth(minW), s.Shrink(1))
			if scrollMode() {
				widthAttr = s.Of(s.Width(minW), s.MinWidth(minW), s.NoShrink(true))
			}
			opacity := float32(1)
			extraAttr := s.Of()
			if dragCtl != nil && dragCtl.dragSel.Is(tabID) {
				opacity = 0.92
				extraAttr = s.Of(s.X(dragCtl.dragOffsetX.Get()), s.ZIndex(5))
			} else if dragCtl != nil && dragCtl.settlingSel.Is(tabID) {
				extraAttr = s.Of(s.ZIndex(3), tabDragSettleMotion)
			}
			return s.Of(
				s.Position(s.Relative),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(gapSmall(r)),
				s.Height(tabHeight),
				widthAttr,
				s.Padding(0, padRight, 0, padLeft),
				s.Radius(0),
				s.Background(bg),
				s.Opacity(opacity),
				s.BorderWidth(0, sep, 0, leftSep),
				s.BorderColor(Color(p.Outline)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(hoverBg)),
				extraAttr,
			)
		}))
	if dragCtl != nil {
		dragCtl.tabEls[tabID] = item
		ui.OnCleanup(func() {
			if dragCtl.tabEls[tabID] == item {
				delete(dragCtl.tabEls, tabID)
			}
			if dragCtl.dragTabID.Peek() == tabID {
				dragCtl.dragTabID.Set("")
				dragCtl.dragOffsetX.Set(0)
				dragCtl.dropOverlay.Set(tabDropOverlay{})
			}
			if dragCtl.settlingID.Peek() == tabID {
				dragCtl.settlingID.Set("")
			}
		})
		const (
			dragThreshold            = float32(6)
			tearOutVerticalThreshold = float32(36)
			tearOutBarMargin         = float32(24)
		)
		var pressed, dragging bool
		var pressX, pressY, grabOffsetX float32
		var lastDrop TabDropResult
		cancelLocalDrag := func(settle bool) {
			pressed = false
			dragging = false
			lastDrop = TabDropResult{}
			if settle {
				dragCtl.settlingID.Set(tabID)
			}
			dragCtl.dragOffsetX.Set(0)
			dragCtl.dragTabID.Set("")
			dragCtl.dropOverlay.Set(tabDropOverlay{})
		}
		suppressNextClick := func() {
			dragCtl.suppressClickID = tabID
			dragCtl.post(func() {
				if dragCtl.suppressClickID == tabID {
					dragCtl.suppressClickID = ""
				}
			})
		}
		item.OnPointer(func(ev ui.PointerEvent) {
			if ev.Button != 0 && (ev.Kind == ui.PointerPress || ev.Kind == ui.PointerMove) {
				return
			}
			switch ev.Kind {
			case ui.PointerPress:
				if cb := closeBtnEl.LayoutBounds(); cb.W > 0 && cb.Contains(ev.Window) {
					return
				}
				dragCtl.suppressClickID = ""
				dragCtl.settlingID.Set("")
				pressed = true
				dragging = false
				pressX = ev.Window.X
				pressY = ev.Window.Y
				grabOffsetX = ev.X
				lastDrop = TabDropResult{}
			case ui.PointerMove:
				if !pressed {
					return
				}
				dx := ev.Window.X - pressX
				dy := ev.Window.Y - pressY
				absDX, absDY := dx, dy
				if absDX < 0 {
					absDX = -absDX
				}
				if absDY < 0 {
					absDY = -absDY
				}
				tabCount := dragCtl.tabCount()
				if tabCount <= 1 && props.OnDragSingleTab != nil {
					if dx*dx+dy*dy < dragThreshold*dragThreshold {
						return
					}
					cancelLocalDrag(false)
					dragCtl.suppressClickID = tabID
					props.OnDragSingleTab(tabID, grabOffsetX, ev.Window)
					return
				}
				if !dragging {
					if absDX < dragThreshold && absDY < dragThreshold {
						return
					}
					dragging = true
					dragCtl.dragTabID.Set(tabID)
				}
				canTearOut := props.OnTearOutTab != nil && tabCount > 1 &&
					(props.CanTearOutTab == nil || props.CanTearOutTab(tabID))
				if canTearOut {
					barB := dragCtl.barBounds()
					outsideBarY := barB.H > 0 &&
						(ev.Window.Y < barB.Y-tearOutBarMargin || ev.Window.Y > barB.Y+barB.H+tearOutBarMargin)
					if outsideBarY || absDY >= tearOutVerticalThreshold {
						cancelLocalDrag(false)
						dragCtl.suppressClickID = tabID
						props.OnTearOutTab(tabID, grabOffsetX, ev.Window)
						return
					}
				}
				dragCtl.dragOffsetX.Set(dx)
				res := dragCtl.computeDrop(tabID, ev.Window.X)
				lastDrop = res
				if res.Valid {
					col := dragCtl.accentColor
					if res.HasColor {
						col = res.GroupColor
					}
					left := max(res.IndicatorX-dragCtl.leftOrigin()-1.25, 0)
					dragCtl.dropOverlay.Set(tabDropOverlay{
						visible: true,
						left:    left,
						color:   col,
					})
				} else {
					dragCtl.dropOverlay.Set(tabDropOverlay{})
				}
			case ui.PointerRelease:
				if !pressed {
					return
				}
				wasDragging := dragging
				res := lastDrop
				if wasDragging {
					res = dragCtl.computeDrop(tabID, ev.Window.X)
				}
				cancelLocalDrag(wasDragging)
				if wasDragging {
					suppressNextClick()
					if res.Valid && props.OnMoveTab != nil {
						props.OnMoveTab(tabID, res.TargetIndex, res.TargetGroupID)
					}
				}
			case ui.PointerCancel:
				if pressed || dragging {
					cancelLocalDrag(dragging)
				}
			}
		})
	}
	if props.OnSelect != nil {
		item.OnClick(func() {
			if dragCtl != nil && dragCtl.suppressClickID == tabID {
				dragCtl.suppressClickID = ""
				return
			}
			props.OnSelect(tabID)
		})
	}

	item.Children(func() {
		ui.Show(func() bool { return entryMemo.Get().hasColor }, func() {
			ui.Box().IgnoreInput(true).Style(s.Dynamic(func() s.Attr {
				entry := entryMemo.Get()
				accent := entry.groupColor
				if !isActive() {
					accent = accent.Alpha(0.38)
				}
				rightInset := float32(0)
				if entry.item.GroupID != "" && !entry.groupEnd {
					rightInset = -float32(r.PanelSeparatorWidth)
				}
				return s.Of(
					s.Position(s.Absolute),
					s.Top(0),
					s.Left(0),
					s.Right(rightInset),
					s.Height(2),
					s.Background(accent),
				)
			}))
		})

		ui.Show(func() bool {
			e := entryMemo.Get()
			return e.groupStart && e.hasColor
		}, func() {
			ui.Box().IgnoreInput(true).Style(s.Dynamic(func() s.Attr {
				dotColor := entryMemo.Get().groupColor
				if !isActive() {
					dotColor = dotColor.Alpha(0.8)
				}
				return s.Of(
					s.Size(dotSize),
					s.Radius(dotSize/2),
					s.Background(dotColor),
					s.NoShrink(true),
				)
			}))
		})

		if props.RenderTabIcon != nil {
			iconMemo := ui.NewMemo(func() string { return entryMemo.Get().item.Icon })
			ui.Box().Style(s.Dynamic(func() s.Attr {
				fg := p.TextHint
				if isActive() {
					fg = p.TextSub
				}
				return s.Of(s.TextColor(Color(fg)), s.NoShrink(true))
			})).Children(func() {
				ui.Dynamic(func() {
					_ = iconMemo.Get()
					props.RenderTabIcon(ui.Untrack(func() TabItem { return entryMemo.Get().item }))
				})
			})
		}

		ui.Text(func() string { return entryMemo.Get().item.Title }).Style(s.Dynamic(func() s.Attr {
			fg := p.TextSub
			weight := s.Regular
			if isActive() {
				fg = p.TextMain
				weight = s.Medium
			}
			return s.Of(
				ApplyUIFont(t.UIFont),
				s.FontWeight(weight),
				s.TextColor(Color(fg)),
				s.SingleLine(true),
				s.MinWidth(0),
				s.Shrink(1),
			)
		}))

		ui.Show(func() bool { return entryMemo.Get().item.Subtitle != "" }, func() {
			ui.Text(func() string { return entryMemo.Get().item.Subtitle }).Style(
				ApplyUIFont(t.UIFont),
				s.FontSize(CompactFontSize(t.UIFont)),
				s.TextColor(Color(p.TextHint)),
				s.NoWrap(true),
			)
		})

		ui.Show(func() bool { return entryMemo.Get().item.Dirty && !props.HideTabIndicators }, func() {
			ui.Box().Style(
				s.Size(dotSize),
				s.Radius(dotSize/2),
				s.Background(AccentFill(p)),
				s.NoShrink(true),
			)
		})

		ui.Show(func() bool { return entryMemo.Get().item.Closable && props.OnClose != nil }, func() {
			closeTop := max((tabHeight-closeSize)/2, 0)
			closePos := s.Right(6)
			if props.CloseButtonOnLeft {
				closePos = s.Left(6)
			}
			closeBtn := ui.Row().
				Role(ui.RoleButton).
				Label(func() string { return "Close " + entryMemo.Get().item.Title }).
				Style(s.Dynamic(func() s.Attr {
					op := float32(0.75)
					if isActive() {
						op = 0.88
					}
					return s.Of(
						s.Position(s.Absolute),
						closePos,
						s.Top(closeTop),
						s.Size(closeSize),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(RadiusSM),
						s.Cursor(s.CursorPointer),
						s.TextColor(Color(p.TextHint)),
						s.Opacity(op),
						s.Hover(s.Background(Color(p.ButtonHover)), s.TextColor(Color(p.TextMain)), s.Opacity(1)),
						s.Pressed(s.Background(Color(p.ButtonActive)), s.Opacity(1)),
						s.NoShrink(true),
					)
				})).
				OnClick(func() { props.OnClose(tabID) })
			closeBtnEl = closeBtn
			ui.OnCleanup(func() {
				if closeBtnEl == closeBtn {
					closeBtnEl = ui.Element{}
				}
			})
			closeBtn.Children(func() {
				if props.RenderCloseTab != nil {
					props.RenderCloseTab()
					return
				}
				ui.Text("\u00d7").Style(
					ApplyUIFont(t.UIFont),
					s.NoWrap(true),
				)
			})
		})
	})
}

func renderCustomWindowControls(t Tokens, ctl *CustomWindowControls) {
	r := t.Ruler
	p := t.Palette
	btnW := float32(r.TabBarHeight + r.PanelRadius)
	btnH := float32(r.TabBarHeight - r.PanelSeparatorWidth)

	captionBtn := func(
		label string,
		hoverBg, pressBg, hoverFg s.Color,
		isMax bool,
		onClick func(),
		content func(),
	) {
		btn := ui.Row().Role(ui.RoleButton).Label(label)
		if isMax {
			btn.MaximizeButton()
		}
		hoverAttrs := []s.Attr{s.Background(hoverBg)}
		pressAttrs := []s.Attr{s.Background(pressBg)}
		if hoverFg.IsSet() {
			hoverAttrs = append(hoverAttrs, s.TextColor(hoverFg))
			pressAttrs = append(pressAttrs, s.TextColor(hoverFg))
		}
		btn.Style(
			s.Width(btnW),
			s.Height(btnH),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.TextColor(Color(p.TextMain)),
			s.Hover(hoverAttrs...),
			s.Pressed(pressAttrs...),
			s.NoShrink(true),
		)
		if onClick != nil {
			btn.OnClick(onClick)
		}
		btn.Children(content)
	}

	ui.Row().Style(s.Align(s.Center), s.NoShrink(true)).Children(func() {
		captionBtn("Minimize", Color(p.Surface2), Color(p.Surface3), s.Color{}, false, ctl.OnMinimize, func() {
			if ctl.RenderMinimize != nil {
				ctl.RenderMinimize()
				return
			}
			ui.Text("\u2212").Style(ApplyUIFont(t.UIFont))
		})

		captionBtn("Maximize", Color(p.Surface2), Color(p.Surface3), s.Color{}, true, ctl.OnMaximize, func() {
			if ctl.RenderMaximize != nil {
				if ctl.Maximized != nil {
					ui.Dynamic(func() {
						ctl.RenderMaximize(ctl.Maximized())
					})
					return
				}
				ctl.RenderMaximize(false)
				return
			}
			glyph := func() string {
				if ctl.Maximized != nil && ctl.Maximized() {
					return "\u2750"
				}
				return "\u25a1"
			}
			ui.Text(glyph).Style(ApplyUIFont(t.UIFont))
		})

		captionBtn(
			"Close window",
			Color(p.StatusError),
			Color(p.StatusError),
			Color(p.UIOnDangerFill()),
			false,
			ctl.OnClose,
			func() {
				if ctl.RenderClose != nil {
					ctl.RenderClose()
					return
				}
				ui.Text("\u00d7").Style(ApplyUIFont(t.UIFont))
			},
		)
	})
}
