package kit

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestMotionTokenBudgetsAndCurves(t *testing.T) {
	for name, ease := range map[string]ui.Easing{
		"EaseOut":    EaseOut,
		"EaseInOut":  EaseInOut,
		"EaseDrawer": EaseDrawer,
	} {
		if ease(0) != 0 || ease(1) != 1 {
			t.Errorf("%s endpoints = (%v, %v), want (0, 1)", name, ease(0), ease(1))
		}
		if mid := ease(0.5); mid <= 0 || mid >= 1 {
			t.Errorf("%s(0.5) = %v, want strictly inside (0, 1)", name, mid)
		}
	}
	if EaseOut(0.25) <= 0.5 {
		t.Errorf("EaseOut(0.25) = %v, want fast-start > 0.5", EaseOut(0.25))
	}

	uiTransitions := map[string]*ui.Transition{
		"Press":         PressTransition,
		"HoverColor":    HoverColorTransition,
		"HoverOpacity":  HoverOpacityTransition,
		"Popover":       PopoverTransition,
		"ModalBackdrop": ModalBackdropTransition,
		"ModalPanel":    ModalPanelTransition,
		"Sheet":         SheetTransition,
		"Collapse":      CollapseTransition,
		"Chevron":       ChevronTransition,
		"Float":         FloatTransition,
		"Tooltip":       TooltipTransition,
	}
	for name, tr := range uiTransitions {
		if tr.Animation.Duration <= 0 || tr.Animation.Duration > 300*time.Millisecond {
			t.Errorf("%s duration = %v, want in (0, 300ms]", name, tr.Animation.Duration)
		}
		if tr.ExitDuration > tr.Animation.Duration {
			t.Errorf("%s exit duration %v exceeds enter duration %v", name, tr.ExitDuration, tr.Animation.Duration)
		}
	}
	if !PopoverTransition.Flip || !TooltipTransition.Flip {
		t.Fatal("expected PopoverTransition and TooltipTransition to enable Flip")
	}
}

func TestPopoverAndModalMotionAnimateAndSettleCleanly(t *testing.T) {
	open := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Size(400, 300)).Children(func() {
			anchor := ui.ButtonBase().Label("Open").Style(s.Size(80, 30))
			ui.PopoverBase(anchor, open, func(panel ui.Element) {
				panel.Style(
					s.Size(160, 80),
					s.Background(s.RGB(38, 38, 38)),
					PopoverMotion(ui.SideBottom, s.Start),
				)
				ui.Text("Menu item")
			}, ui.Placement{Side: ui.SideBottom, Align: s.Start, Offset: 4})
		})
	}, 400, 300)
	defer tt.Close()

	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected idle state before popover opens")
	}

	open.Set(true)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected popover enter transition to animate")
	}
	tt.Advance(250 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected popover enter transition to settle with zero idle animation")
	}

	open.Set(false)
	tt.Frame()
	if tt.HasText("Menu item") {
		t.Fatal("exiting popover content must be hidden from immediate text queries")
	}
	if !tt.Animating() {
		t.Fatal("expected popover exit transition to animate")
	}
	tt.Advance(200 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected popover exit transition to settle with zero idle animation")
	}

	tt.SetReduceMotion(true)
	open.Set(true)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected popover enter under ReduceMotion to settle cleanly")
	}
}

func TestSegmentedControlAndDialogMotionSettleCleanly(t *testing.T) {
	sel := ui.NewSignal("a")
	dlgOpen := ui.NewSignal(false)
	toks := ResolveTokens(Tokens{})
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Size(480, 360), s.Padding(16)).Children(func() {
			ui.Dynamic(func() {
				SegmentedControl(SegmentedProps{
					Tokens:   toks,
					Label:    "Mode",
					Selected: sel.Get(),
					Options: []SegmentedOption{
						{ID: "a", Label: "Alpha"},
						{ID: "b", Label: "Beta"},
					},
					OnSelect: func(id string) { sel.Set(id) },
				})
			})
			ui.DialogBase(dlgOpen, func(backdrop, panel ui.Element) {
				StyleDialog(toks, backdrop, panel, "Test dialog", 320)
				ui.Text("Dialog body")
			})
		})
	}, 480, 360)
	defer tt.Close()

	tt.Frame()
	sel.Set("b")
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected SegmentedControl matched-geometry pill to animate on selection switch")
	}
	tt.Advance(240 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected SegmentedControl pill animation to settle")
	}

	dlgOpen.Set(true)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected StyleDialog enter animation to run")
	}
	tt.Advance(280 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected StyleDialog enter animation to settle")
	}

	dlgOpen.Set(false)
	tt.Frame()
	if tt.HasText("Dialog body") {
		t.Fatal("exiting dialog content must be hidden from immediate text queries")
	}
	tt.Advance(220 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected StyleDialog exit animation to settle")
	}
}
