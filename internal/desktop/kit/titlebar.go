package kit

import (
	"maps"
	"math"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TabItem describes one tab rendered inside TitleTabBar. It is a pure
// comparable value type so MyGo's ui.For diffs tabs cleanly without re-mounts.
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
	clusterGap bool
	groupColor s.Color
	hasColor   bool
}

// ParseHexColor parses a 6-digit sRGB hex string (#RRGGBB or RRGGBB) into an
// opaque MyGo style.Color.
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

// CustomWindowControls configures custom-drawn caption controls when the host
// window sets mygo.WindowOptions{TitleBarStyle: TitleBarHidden,
// HideWindowButtons: true}. The maximize button automatically calls
// Element.MaximizeButton() so Windows 11 Snap Layouts trigger natively.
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
	Tokens Tokens
	// Tabs returns the current ordered tab items (may read a ui.Signal).
	Tabs func() []TabItem
	// ActiveID returns the currently selected tab ID (may read a ui.Signal).
	ActiveID func() string
	// WindowFocused reports whether the host window is active; when false the
	// bar renders DerivedPalette.UnfocusedHeaderDim over its surface.
	WindowFocused func() bool

	Leading        func()
	AfterNewTab    func()
	Trailing       func()
	RenderTabIcon  func(tab TabItem)
	RenderNewTab   func()
	RenderCloseTab func()

	// Accessibility labels (filled with sensible defaults when empty).
	Label       string
	NewTabLabel string

	OnSelect      func(id string)
	OnClose       func(id string)
	OnNewTab      func()
	OnDoubleClick func()

	// CustomControls renders Minimize / Maximize (.MaximizeButton()) / Close
	// caption buttons on the right when Enabled is true.
	CustomControls *CustomWindowControls

	// IgnoreTitleBarInsets disables padding for ui.Context.TitleBar() system
	// caption cutouts (useful when embedding the bar inside an inner container).
	IgnoreTitleBarInsets bool

	CloseButtonOnLeft bool

	HideTabIndicators bool
}

// TitleTabBar renders a LayoutRuler-sized top chrome bar containing an optional
// leading slot, reactive tab strip, '+' new tab button, window drag region,
// optional trailing actions, and Win11 caption/MaximizeButton integration.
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
	dotSize := max(float32(r.ControlRadius), float32(r.PanelSeparatorWidth)*2)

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
			order    []string
			byID     map[string]tabEntry
			gapCount int
		}
		snapMemo := ui.NewMemoFunc(func() tabSnapshot {
			list := tabsFn()
			order := make([]string, len(list))
			byID := make(map[string]tabEntry, len(list))
			gapCount := 0
			prevGID := ""
			prevGrouped := false
			for i, it := range list {
				col, hasColor := ParseHexColor(it.GroupColor)
				gid := it.GroupID
				groupStart := gid != "" && (i == 0 || prevGID != gid)
				groupEnd := gid != "" && (i+1 == len(list) || list[i+1].GroupID != gid)
				curGrouped := gid != "" && hasColor
				clusterGap := i > 0 && ((curGrouped && gid != prevGID) || (prevGrouped && !curGrouped))
				if clusterGap {
					gapCount++
				}
				order[i] = it.ID
				byID[it.ID] = tabEntry{
					item:       it,
					groupStart: groupStart,
					groupEnd:   groupEnd,
					clusterGap: clusterGap,
					groupColor: col,
					hasColor:   hasColor,
				}
				prevGID = gid
				prevGrouped = curGrouped
			}
			return tabSnapshot{order: order, byID: byID, gapCount: gapCount}
		}, func(a, b tabSnapshot) bool {
			return a.gapCount == b.gapCount && slices.Equal(a.order, b.order) && maps.Equal(a.byID, b.byID)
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
			tabMinW       = float32(80)
			tabClusterGap = float32(4)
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
			return float32(n)*tabMinW+float32(snap.gapCount)*tabClusterGap > avail
		})

		leftGroup := ui.Row().Style(
			s.Align(s.Center),
			s.Gap(0),
			s.MinWidth(0),
			s.Grow(1),
			s.Shrink(1),
		)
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
						shouldScroll.Get,
						tabPreferredW,
						tabMinW,
						tabHeight,
						dotSize,
						tabClusterGap,
					)
				})
			})

			if hasNewTab {
				newTabEl = ui.Row().Style(
					s.Align(s.Center),
					s.Gap(0),
					s.Margin(0, 0, 0, gapSmall(r)),
					s.Radius(float32(r.ControlRadius)),
					s.Hover(s.Background(Color(p.Surface1))),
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

func renderTab(
	t Tokens,
	props TitleTabBarProps,
	tabID string,
	entryMemo *ui.Memo[tabEntry],
	activeSel *ui.Selector[string],
	firstSel *ui.Selector[string],
	scrollMode func() bool,
	preferredW float32,
	minW float32,
	tabHeight float32,
	dotSize float32,
	clusterGap float32,
) {
	r := t.Ruler
	p := t.Palette
	isActive := func() bool { return activeSel.Is(tabID) }
	closeSize := float32(20)

	item := ui.Row().
		Role(ui.RoleTab).
		Label(func() string { return entryMemo.Get().item.Title }).
		Tooltip(func() string {
			it := entryMemo.Get().item
			if it.GroupLabel == "" {
				return ""
			}
			if it.Subtitle != "" {
				return it.GroupLabel + " \u00b7 " + it.Subtitle
			}
			return it.GroupLabel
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
				padLeft, padRight = 10, 30
				if props.CloseButtonOnLeft {
					padLeft, padRight = 30, 10
				}
			}
			sep := float32(r.PanelSeparatorWidth)
			leftSep := float32(0)
			leftMargin := float32(0)
			if entry.clusterGap {
				leftMargin = clusterGap
				leftSep = sep
			} else if firstSel.Is(tabID) {
				leftSep = sep
			}
			widthAttr := s.Of(s.Width(preferredW), s.MinWidth(minW), s.Shrink(1))
			if scrollMode() {
				widthAttr = s.Of(s.Width(minW), s.MinWidth(minW), s.NoShrink(true))
			}
			return s.Of(
				s.Position(s.Relative),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(gapSmall(r)),
				s.Height(tabHeight),
				widthAttr,
				s.Margin(0, 0, 0, leftMargin),
				s.Padding(0, padRight, 0, padLeft),
				s.Radius(0),
				s.Background(bg),
				s.BorderWidth(0, sep, 0, leftSep),
				s.BorderColor(Color(p.Outline)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(hoverBg)),
			)
		}))
	if props.OnSelect != nil {
		item.OnClick(func() { props.OnSelect(tabID) })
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
					s.Height(2.5),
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
					s.Size(6),
					s.Radius(3),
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
					op := float32(0.55)
					if isActive() {
						op = 0.80
					}
					return s.Of(
						s.Position(s.Absolute),
						closePos,
						s.Top(closeTop),
						s.Size(closeSize),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Radius(float32(r.ControlRadius)),
						s.Cursor(s.CursorPointer),
						s.TextColor(Color(p.TextHint)),
						s.Opacity(op),
						s.Hover(s.Background(Color(p.ButtonHover)), s.TextColor(Color(p.TextMain)), s.Opacity(1)),
						s.Pressed(s.Background(Color(p.ButtonActive)), s.Opacity(1)),
						s.NoShrink(true),
					)
				})).
				OnClick(func() { props.OnClose(tabID) })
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
