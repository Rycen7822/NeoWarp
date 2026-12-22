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
		"IconSwap":      IconSwapTransition,
		"Menu":          MenuTransition,
		"TrayFade":      TrayFadeTransition,
	}
	for name, tr := range uiTransitions {
		if tr.Animation.Duration <= 0 || tr.Animation.Duration > 300*time.Millisecond {
			t.Errorf("%s duration = %v, want in (0, 300ms]", name, tr.Animation.Duration)
		}
		if tr.ExitDuration > tr.Animation.Duration {
			t.Errorf("%s exit duration %v exceeds enter duration %v", name, tr.ExitDuration, tr.Animation.Duration)
		}
	}
	if !PopoverTransition.Flip || !TooltipTransition.Flip || !MenuTransition.Flip {
		t.Fatal("expected PopoverTransition, TooltipTransition, and MenuTransition to enable Flip")
	}
	if ListMoveAnimation.Duration != 160*time.Millisecond {
		t.Fatalf("ListMoveAnimation duration = %v, want 160ms", ListMoveAnimation.Duration)
	}
	if CopyConfirmDuration != 1500*time.Millisecond {
		t.Fatalf("CopyConfirmDuration = %v, want 1500ms", CopyConfirmDuration)
	}
	if MatchedSlide("same") != MatchedSlide("same") {
		t.Fatal("expected MatchedSlide to return cached attr for identical key")
	}
	if ProjectsActiveSlide() == BotsActiveSlide() {
		t.Fatal("expected ProjectsActiveSlide and BotsActiveSlide to use distinct Match keys")
	}
	if MenuMotion(nil) != nil {
		t.Fatal("expected MenuMotion(nil) to return nil")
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

func assertToggleAnimates(
	t *testing.T,
	name string,
	want bool,
	settle time.Duration,
	build func(open *ui.Signal[bool]),
) {
	t.Helper()
	open := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Size(400, 300)).Children(func() { build(open) })
	}, 400, 300)
	defer tt.Close()

	tt.Frame()
	tt.Advance(300 * time.Millisecond)
	open.Set(true)
	tt.Frame()
	if got := tt.Animating(); got != want {
		t.Fatalf("%s: Animating() = %v, want %v", name, got, want)
	}
	if settle > 0 {
		tt.Advance(settle)
		if tt.Animating() {
			t.Fatalf("%s: expected animation to settle after %v", name, settle)
		}
	}
}

func TestMotionStructuralEnterChevronAndSwapRules(t *testing.T) {
	assertToggleAnimates(t, "R1 direct Show child enters", true, 240*time.Millisecond, func(open *ui.Signal[bool]) {
		ui.Show(open.Get, func() {
			ui.Box().Style(s.Size(32), s.Background(s.RGB(60, 60, 60)), FloatMotion(8))
		})
	})
	assertToggleAnimates(t, "R1 wrapped child Enter is inert", false, 0, func(open *ui.Signal[bool]) {
		ui.Show(open.Get, func() {
			ui.Row().Style(s.Position(s.Absolute), s.Left(0), s.Right(0)).Children(func() {
				ui.Box().Style(s.Size(32), s.Background(s.RGB(60, 60, 60)), FloatMotion(8))
			})
		})
	})
	assertToggleAnimates(t, "R2 stable Box with s.Dynamic Rotate animates", true, 240*time.Millisecond, func(open *ui.Signal[bool]) {
		ui.Box().Style(s.Size(12), ChevronMotion(), s.Dynamic(func() s.Attr {
			if open.Get() {
				return s.Rotate(180)
			}
			return s.Rotate(0)
		}))
	})
	assertToggleAnimates(t, "R2 Dynamic-rebuilt baked Rotate is inert", false, 0, func(open *ui.Signal[bool]) {
		ui.Dynamic(func() {
			rot := float32(0)
			if open.Get() {
				rot = 180
			}
			ui.Box().Style(s.Size(12), s.Rotate(rot), ChevronMotion())
		})
	})
	assertToggleAnimates(t, "IconSwapMotion animates and settles", true, 220*time.Millisecond, func(open *ui.Signal[bool]) {
		ui.Show(open.Get, func() {
			ui.Box().Style(s.Size(14), IconSwapMotion())
		})
	})
	assertToggleAnimates(t, "TrayFadeMotion animates and settles", true, 220*time.Millisecond, func(open *ui.Signal[bool]) {
		ui.Show(open.Get, func() {
			ui.Box().Style(s.Size(200, 32), TrayFadeMotion())
		})
	})

	active := ui.NewSignal(0)
	byPointer := ui.NewSignal(false)
	type testSlideKey struct{}
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Size(200, 120)).Children(func() {
			for i := 0; i < 2; i++ {
				idx := i
				ui.Box().Style(s.Size(200, 32)).Children(func() {
					ui.Show(func() bool { return active.Get() == idx }, func() {
						ui.Box().Style(s.Size(200, 32), SlideMotionIf(testSlideKey{}, byPointer.Get()))
					})
				})
			}
		})
	}, 200, 120)
	defer tt.Close()

	tt.Frame()
	active.Set(1)
	tt.Frame()
	if tt.Animating() {
		t.Fatal("expected SlideMotionIf(false) to snap without animation")
	}

	byPointer.Set(true)
	active.Set(0)
	tt.Frame()
	active.Set(1)
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected SlideMotionIf(true) to glide when switching by pointer")
	}
	tt.Advance(220 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected SlideMotionIf(true) to settle cleanly")
	}

	busy := ui.NewSignal(false)
	var shown *ui.Signal[bool]
	dt := ui.NewTester(func() {
		shown = BindDelayedBool(busy.Get, LoadingRevealDelay)
		ui.Show(shown.Get, func() { ui.Text("Delayed loading") })
	}, 200, 80)
	defer dt.Close()
	dt.Frame()

	busy.Set(true)
	dt.Advance(80 * time.Millisecond)
	if dt.HasText("Delayed loading") {
		t.Fatal("expected BindDelayedBool to suppress sub-150ms loading flash")
	}
	busy.Set(false)
	dt.Advance(200 * time.Millisecond)
	if dt.HasText("Delayed loading") {
		t.Fatal("expected cancelled BindDelayedBool timer not to fire after reset")
	}

	busy.Set(true)
	dt.Advance(LoadingRevealDelay + 20*time.Millisecond)
	if !dt.HasText("Delayed loading") {
		t.Fatal("expected BindDelayedBool to reveal loading state after delay")
	}
}
