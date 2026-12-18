package workspace

import (
	mygoterm "github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

const (
	defaultMinPaneDIP      float32 = 40
	activePaneTriangleSize float32 = 14
)

// View renders the active tab's binary SplitTree of native plugins/terminal
// views inside a MyGo ui.View tree. Switching tabs unmounts hidden views and
// mounts the newly active tab's tree; focus/OSC 133 updates repaint overlays
// without remounting live terminal views.
func (w *Workspace) View() {
	binding := &uiCtxBinding{ctx: ui.Current()}
	w.uiCtx.Store(binding)
	ui.OnCleanup(func() {
		w.uiCtx.CompareAndSwap(binding, nil)
	})
	if w.overlayDirty.Load() {
		w.bumpOverlayAsync()
	}

	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		ui.Dynamic(func() {
			_ = w.treeRev.Get()
			ui.Untrack(func() struct{} {
				w.renderActiveTab()
				return struct{}{}
			})
		})
	})
}

func (w *Workspace) renderActiveTab() {
	pal := w.Palette()
	ruler := w.Ruler()
	uiTheme := BuildWorkspaceUITheme(pal)

	ui.Themed(uiTheme).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(s.Palette.Background),
	).Children(func() {
		tab, ok := w.mgr.Tab(w.mgr.ActiveTabID())
		if !ok || tab.Root == nil {
			w.pruneSplitSignals(nil)
			w.prunePaneInputs(nil)
			w.prunePaneCovers(nil)
			ui.Box().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Background(s.Palette.Background),
			)
			return
		}
		w.pruneSplitSignals(tab.Root)
		keep := make(map[string]struct{})
		for _, t := range w.mgr.Tabs() {
			visitLeaves(t.Root, func(leaf *terminal.PaneNode) {
				keep[leaf.ID] = struct{}{}
			})
		}
		w.prunePaneInputs(keep)
		w.prunePaneCovers(keep)
		multiPane := !tab.Root.IsLeaf()
		w.renderNode(tab.Root, multiPane, pal, ruler)
	})
}

func (w *Workspace) renderNode(
	node *terminal.PaneNode,
	multiPane bool,
	pal theme.DerivedPalette,
	ruler theme.LayoutRuler,
) {
	if node == nil {
		return
	}
	if node.IsLeaf() {
		w.renderLeafPane(node, multiPane, pal, ruler)
		return
	}

	nodeID := node.ID
	pctSig := w.splitSignalFor(nodeID, node.Ratio)
	renderFirst := func() {
		w.renderNode(node.First, multiPane, pal, ruler)
	}
	renderSecond := func() {
		w.renderNode(node.Second, multiPane, pal, ruler)
	}

	var splitEl *ui.SplitElement
	if node.Direction == terminal.SplitVertical {
		splitEl = ui.SplitVerticalPercent(pctSig, renderFirst, renderSecond)
	} else {
		splitEl = ui.SplitPercent(pctSig, renderFirst, renderSecond)
	}
	splitEl.Limits(ui.SplitLimits{
		FirstMin:  defaultMinPaneDIP,
		SecondMin: defaultMinPaneDIP,
	}).Reset(session.DefaultSplitRatio*100).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	)

	// Persist user-dragged ratios back into the headless SplitTree (clamped to
	// [0.1, 0.9]) without mutating signals inside reactive observers.
	ui.Watch(pctSig.Get, func(pct, prev float32) {
		if pct == prev {
			return
		}
		_ = w.mgr.ResizeSplit(nodeID, session.ClampRatio(pct/100))
	})
}

func (w *Workspace) renderLeafPane(
	leaf *terminal.PaneNode,
	multiPane bool,
	pal theme.DerivedPalette,
	ruler theme.LayoutRuler,
) {
	paneID := leaf.ID
	sess := w.SessionForPane(paneID)
	inputState := w.inputStateFor(paneID)

	paneBox := ui.Column().Label("Pane "+paneID).Style(
		s.Position(s.Relative),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Overflow(s.Clip),
		s.Background(s.Palette.Background),
	)

	paneBox.OnPressInside(func() {
		_ = w.FocusPane(paneID)
	})
	if multiPane {
		paneBox.OnHover(func(in bool) {
			if in && w.TerminalPrefs().FocusFollowsMouse && w.activePaneID() != paneID {
				_ = w.FocusPane(paneID)
			}
		})
	}

	paneBox.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if sess != nil && sess.Terminal() != nil && !w.HasPaneCover(paneID) {
			alt := sess.Terminal().AltScreen()
			if alt != inputState.altScreen.Peek() {
				ps, hasPS := w.mgr.PanePrompt(paneID)
				if !alt || !hasPS || ps.Phase == session.PromptPhaseRunning || ps.Phase == session.PromptPhaseUnknown {
					nextAlt := alt
					w.postUI(func() {
						w.setPaneAltScreen(paneID, inputState, nextAlt)
					})
				}
			}
		}
		if multiPane {
			if w.activePaneID() == paneID {
				accent := ToStyleColor(pal.Raw.Accent)
				for row := float32(0); row < activePaneTriangleSize; row++ {
					p.Fill(ui.Rect{
						X: r.X,
						Y: r.Y + row,
						W: activePaneTriangleSize - row,
						H: 1,
					}, accent, 0)
				}
			} else if w.TerminalPrefs().DimInactivePanes {
				p.Fill(r, ToStyleColor(pal.InactivePaneOverlay), 0)
			}
		}
		if w.ShowPromptIndicator() && !w.HasPaneCover(paneID) {
			if st, ok := w.mgr.PanePrompt(paneID); ok {
				if col := PromptIndicatorColor(pal, st); col.A > 0 {
					bar := ui.Rect{X: r.X, Y: r.Y, W: r.W, H: 1}
					p.Fill(bar, ToStyleColor(col), 0)
				}
			}
		}
	})

	ui.Effect(func() {
		_ = w.overlayRev.Get()
		paneBox.Repaint()
	})

	prefs := w.TerminalPrefs()
	padV := float32(prefs.Padding)
	padH := float32(prefs.Padding * 2)
	inputTop := prefs.InputPosition == config.InputPositionTop

	paneBox.Children(func() {
		if multiPane {
			w.renderSplitPaneHeader(paneID, inputState, pal, ruler)
		}
		if coverFn := w.paneCoverFor(paneID); coverFn != nil {
			ui.Box().Label("Pane cover "+paneID).Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.MinWidth(0),
				s.MinHeight(0),
				s.Overflow(s.Clip),
				s.Background(s.Palette.Background),
			).Children(func() {
				_ = coverFn()
			})
			if multiPane {
				w.renderSplitPaneMenuPopover(paneID, inputState, pal, ruler)
			}
			return
		}
		if inputTop {
			w.renderWarpInputDock(paneID, inputState, pal, ruler)
		}
		if sess == nil || sess.Terminal() == nil {
			ui.Box().Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.MinHeight(0),
				s.Background(s.Palette.Background),
			)
		} else {
			ui.Box().Style(
				s.Grow(1),
				s.Width(s.Fill),
				s.MinHeight(0),
				s.Padding(padV, padH),
				s.Background(s.Palette.Background),
			).Children(func() {
				tv := mygoterm.View(sess.Terminal()).Style(
					s.Width(s.Fill),
					s.Height(s.Fill),
					s.MinWidth(0),
					s.MinHeight(0),
				)
				focusTermFn := func() { tv.Focus() }
				inputState.focusTerm = focusTermFn
				ui.OnCleanup(func() {
					inputState.focusTerm = nil
				})
			})
		}
		if !inputTop {
			w.renderWarpInputDock(paneID, inputState, pal, ruler)
		}
		if multiPane {
			w.renderSplitPaneMenuPopover(paneID, inputState, pal, ruler)
		}
	})
}

func (w *Workspace) renderSplitPaneHeader(
	paneID string,
	st *paneInputState,
	pal theme.DerivedPalette,
	ruler theme.LayoutRuler,
) {
	headerH := float32(ruler.PanelHeaderHeight)
	if headerH <= 0 {
		headerH = 34
	}
	sep := float32(ruler.PanelSeparatorWidth)
	if sep <= 0 {
		sep = 1
	}
	btnSz := float32(ruler.IconButtonSize)
	if btnSz <= 0 {
		btnSz = 24
	}
	iconSz := float32(ruler.IconGlyphSize) - 2
	if iconSz <= 0 {
		iconSz = 14
	}

	ui.Row().Role(ui.RoleBanner).Label("Pane header "+paneID).Style(
		s.Position(s.Relative),
		s.Width(s.Fill),
		s.Height(headerH),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(0, 8, 0, 18),
		s.Background(ToStyleColor(pal.Raw.Background)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(ToStyleColor(pal.Outline)),
	).Children(func() {
		ui.Row().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(6),
			s.Overflow(s.ClipX),
		).Children(func() {
			ui.Box().Style(s.TextColor(ToStyleColor(pal.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Terminal, iconSz-1)
			})
			ui.Text(func() string {
				if cwd := st.cwdSig.Get(); cwd != "" {
					return cwd
				}
				return paneID
			}).TruncateStart().Style(
				s.FontSize(w.uiFontSpec().Size),
				s.TextColor(ToStyleColor(pal.TextSub)),
				s.SingleLine(true),
				s.MinWidth(0),
			)
		})

		ui.Row().Style(
			s.Align(s.Center),
			s.Gap(2),
			s.NoShrink(true),
		).Children(func() {
			ui.ButtonBase().Label("Pane menu "+paneID).OnClick(func() {
				_ = w.FocusPane(paneID)
				st.menuOpen.Set(!st.menuOpen.Peek())
			}).Style(
				s.Size(btnSz),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(float32(ruler.ControlRadius)),
				s.TextColor(ToStyleColor(pal.TextSub)),
				s.Hover(s.Background(ToStyleColor(pal.Surface2))),
				s.Cursor(s.CursorPointer),
			).Children(func() {
				icons.Render(icons.MoreVertical, iconSz-1)
			})
			ui.ButtonBase().Label("Close pane "+paneID).OnClick(func() {
				_ = w.ClosePane(paneID)
			}).Style(
				s.Size(btnSz),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(float32(ruler.ControlRadius)),
				s.TextColor(ToStyleColor(pal.TextSub)),
				s.Hover(s.Background(ToStyleColor(pal.Surface2))),
				s.Cursor(s.CursorPointer),
			).Children(func() {
				icons.Render(icons.Close, iconSz-2)
			})
		})
	})
}

func (w *Workspace) activePaneID() string {
	tab, ok := w.mgr.Tab(w.mgr.ActiveTabID())
	if !ok {
		return ""
	}
	return tab.ActivePaneID
}

func (w *Workspace) splitSignalFor(nodeID string, ratio float32) *ui.Signal[float32] {
	pct := session.ClampRatio(ratio) * 100
	w.splitMu.Lock()
	defer w.splitMu.Unlock()
	if sig, ok := w.splitSignals[nodeID]; ok {
		return sig
	}
	sig := ui.NewSignal(pct)
	w.splitSignals[nodeID] = sig
	return sig
}

func (w *Workspace) pruneSplitSignals(root *terminal.PaneNode) {
	keep := make(map[string]struct{})
	var collect func(*terminal.PaneNode)
	collect = func(n *terminal.PaneNode) {
		if n == nil || n.IsLeaf() {
			return
		}
		keep[n.ID] = struct{}{}
		collect(n.First)
		collect(n.Second)
	}
	collect(root)

	w.splitMu.Lock()
	for id := range w.splitSignals {
		if _, ok := keep[id]; !ok {
			delete(w.splitSignals, id)
		}
	}
	w.splitMu.Unlock()
}
