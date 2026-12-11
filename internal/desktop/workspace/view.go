package workspace

import (
	mygoterm "github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

const defaultMinPaneDIP float32 = 40

// View renders the active tab's binary SplitTree of native plugins/terminal
// views inside a MyGo ui.View tree. Switching tabs unmounts hidden views and
// mounts the newly active tab's tree; focus/OSC 133 updates repaint overlays
// without remounting live terminal views.
func (w *Workspace) View() {
	c := ui.Current()
	w.uiCtx.Store(c)
	ui.OnCleanup(func() {
		w.uiCtx.CompareAndSwap(c, nil)
	})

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
			ui.Box().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Background(s.Palette.Background),
			)
			return
		}
		w.pruneSplitSignals(tab.Root)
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
		w.renderLeafPane(node, multiPane, pal)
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
) {
	paneID := leaf.ID
	sess := w.SessionForPane(paneID)

	paneBox := ui.Box().Label("Pane "+paneID).Style(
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

	// Paint inactive pane dimming (DerivedPalette.InactivePaneOverlay) and
	// optional subtle 1px OSC 133 top indicator over the terminal canvas without
	// intercepting pointer or keyboard events.
	paneBox.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if multiPane && w.activePaneID() != paneID {
			p.Fill(r, ToStyleColor(pal.InactivePaneOverlay), 0)
		}
		if w.ShowPromptIndicator() {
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

	paneBox.Children(func() {
		if sess == nil || sess.Terminal() == nil {
			ui.Box().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Background(s.Palette.Background),
			)
			return
		}
		tv := mygoterm.View(sess.Terminal()).Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.MinWidth(0),
			s.MinHeight(0),
		)
		w.registerFocusFn(paneID, func() { tv.Focus() })
		ui.OnCleanup(func() { w.unregisterFocusFn(paneID) })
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

func (w *Workspace) registerFocusFn(paneID string, fn func()) {
	w.focusMu.Lock()
	w.focusFns[paneID] = fn
	w.focusMu.Unlock()
}

func (w *Workspace) unregisterFocusFn(paneID string) {
	w.focusMu.Lock()
	delete(w.focusFns, paneID)
	w.focusMu.Unlock()
}
