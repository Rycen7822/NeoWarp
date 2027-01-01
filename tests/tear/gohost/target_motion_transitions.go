package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("motion_transitions", openMotionTransitionsTarget)
}

type mtSlideMatchKey struct{}

type mtTarget struct {
	bugMode       string
	tester        *ui.Tester
	ctx           *ui.Context
	motionMode    *ui.Signal[ui.MotionSetting]
	popoverTop    *ui.Signal[bool]
	popoverBottom *ui.Signal[bool]
	modalOpen     *ui.Signal[bool]
	sheetOpen     *ui.Signal[bool]
	floatOpen     *ui.Signal[bool]
	collapseOpen  *ui.Signal[bool]
	chevronOpen   *ui.Signal[bool]
	iconSwap      *ui.Signal[bool]
	activeSlide   *ui.Signal[int]
	slidePointer  *ui.Signal[bool]
	delayMount    *ui.Signal[bool]
	delayBusy     *ui.Signal[bool]
	delayShown    *ui.Signal[bool]
}

type mtAction struct {
	Op        string `json:"op"`
	Mode      string `json:"mode,omitempty"`
	AdvanceMS int    `json:"advanceMs,omitempty"`
	TargetIdx int    `json:"targetIdx,omitempty"`
	ByPointer bool   `json:"byPointer,omitempty"`
	Which     string `json:"which,omitempty"`
}

type mtReply struct {
	OK                      bool   `json:"ok"`
	Panicked                bool   `json:"panicked,omitempty"`
	Panic                   string `json:"panic,omitempty"`
	Error                   string `json:"error,omitempty"`
	AnimatingAfterToggle    bool   `json:"animatingAfterToggle"`
	AnimatingAfterSettle    bool   `json:"animatingAfterSettle"`
	DelayedPrematureFire    bool   `json:"delayedPrematureFire,omitempty"`
	DelayedFailedToReveal   bool   `json:"delayedFailedToReveal,omitempty"`
	DelayedLeakedTimer      bool   `json:"delayedLeakedTimer,omitempty"`
	WarmTooltipReplayed     bool   `json:"warmTooltipReplayed,omitempty"`
	WarmTooltipBaseReplayed bool   `json:"warmTooltipBaseReplayed,omitempty"`
	WarmTooltipMissing      bool   `json:"warmTooltipMissing,omitempty"`
	EscTooltipStuck         bool   `json:"escTooltipStuck,omitempty"`
	MatchedSlideDistinctOK  bool   `json:"matchedSlideDistinctOk,omitempty"`
	FlippedPopoverOriginOK  bool   `json:"flippedPopoverOriginOk"`
	ReducedSnappedPoseOK    bool   `json:"reducedSnappedPoseOk"`
	Detail                  string `json:"detail,omitempty"`
}

type mtSnap struct {
	MotionMode     string `json:"motionMode"`
	PopoverTopOpen bool   `json:"popoverTopOpen"`
	PopoverTopText bool   `json:"popoverTopText"`
	ModalOpen      bool   `json:"modalOpen"`
	ModalText      bool   `json:"modalText"`
	SheetOpen      bool   `json:"sheetOpen"`
	SheetText      bool   `json:"sheetText"`
	FloatOpen      bool   `json:"floatOpen"`
	FloatText      bool   `json:"floatText"`
	Animating      bool   `json:"animating"`
	Timers         int    `json:"timers"`
	ReactiveErrors int    `json:"reactiveErrors"`
	ReactiveDetail string `json:"reactiveDetail,omitempty"`
}

func openMotionTransitionsTarget(_ context.Context, req openRequest) (targetInstance, error) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	t := &mtTarget{
		bugMode:       req.Bug,
		motionMode:    ui.NewSignal(ui.MotionFull),
		popoverTop:    ui.NewSignal(false),
		popoverBottom: ui.NewSignal(false),
		modalOpen:     ui.NewSignal(false),
		sheetOpen:     ui.NewSignal(false),
		floatOpen:     ui.NewSignal(false),
		collapseOpen:  ui.NewSignal(false),
		chevronOpen:   ui.NewSignal(false),
		iconSwap:      ui.NewSignal(false),
		activeSlide:   ui.NewSignal(0),
		slidePointer:  ui.NewSignal(true),
		delayMount:    ui.NewSignal(true),
		delayBusy:     ui.NewSignal(false),
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		t.ctx = c
		c.SetTooltipStyle(kit.TooltipMotion())
		ui.Effect(func() {
			c.SetMotion(t.motionMode.Get())
		})

		ui.Column().Style(s.Size(560, 420), s.Padding(6), s.Gap(8)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
				topAnchor := ui.ButtonBase().Label("TopPopoverBtn").Tooltip("First warm tip").Style(
					s.Size(96, 28), s.Background(s.RGB(50, 50, 50)),
				)
				ui.PopoverBase(topAnchor, t.popoverTop, func(panel ui.Element) {
					panel.Style(
						s.Size(140, 60),
						s.Origin(0.5, 1),
						s.Background(s.RGB(38, 38, 38)),
						kit.PopoverMotion(ui.SideTop, s.Center),
					)
					ui.Text("TopPopoverBody")
				}, ui.Placement{Side: ui.SideTop, Align: s.Center, Offset: 4})

				ui.ButtonBase().Label("TipBtnTwo").Tooltip("Second warm tip").Style(
					s.Size(96, 28), s.Background(s.RGB(50, 50, 50)),
				)

				tipBaseAnchor := ui.ButtonBase().Label("TipBaseBtn").Style(
					s.Size(96, 28), s.Background(s.RGB(50, 50, 50)),
				)
				ui.TooltipBase(tipBaseAnchor, "Custom tip base", func(tip ui.Element) {
					tip.Style(s.Padding(4, 8), s.Background(s.RGB(32, 32, 32)), kit.TooltipMotion())
					ui.Text("CustomTipBody")
				})

				ui.Box().Label("MotionChevron").Style(
					s.Size(16),
					kit.ChevronMotion(),
					s.Dynamic(func() s.Attr {
						if t.chevronOpen.Get() {
							return s.Rotate(90)
						}
						return s.Rotate(0)
					}),
				)

				ui.Show(t.iconSwap, func() {
					ui.Box().Label("SwapIconA").Style(s.Size(16), kit.IconSwapMotion())
				}, func() {
					ui.Box().Label("SwapIconB").Style(s.Size(16), kit.IconSwapMotion())
				})
			})

			ui.Row().Style(s.Gap(6)).Children(func() {
				for i := 0; i < 3; i++ {
					idx := i
					ui.Box().Label(fmt.Sprintf("SlideSlot-%d", idx)).Style(
						s.Position(s.Relative), s.Size(70, 28),
					).Children(func() {
						ui.Show(func() bool { return t.activeSlide.Get() == idx }, func() {
							ui.Box().IgnoreInput(true).Style(
								s.Position(s.Absolute),
								s.Insets(0),
								s.Background(s.RGB(80, 120, 200)),
								kit.MatchedSlideFor(mtSlideMatchKey{}, fmt.Sprintf("slot-%d", idx), t.slidePointer.Peek()),
							)
						})
						ui.Text(fmt.Sprintf("Tab %d", idx))
					})
				}
			})

			ui.Show(t.floatOpen, func() {
				ui.Box().Label("FloatBanner").Style(
					s.Size(180, 28), s.Background(s.RGB(44, 44, 44)), kit.FloatMotion(8),
				).Children(func() {
					ui.Text("FloatBannerText")
				})
			})

			ui.Show(t.collapseOpen, func() {
				ui.Box().Label("CollapseBox").Style(
					s.Width(200), s.Height(40), s.Background(s.RGB(40, 40, 40)), kit.CollapseMotion(),
				).Children(func() {
					ui.Text("CollapseBodyText")
				})
			})

			ui.Show(t.delayMount, func() {
				shown := kit.BindDelayedBool(t.delayBusy.Get, kit.LoadingRevealDelay)
				t.delayShown = shown
				ui.Show(shown.Get, func() {
					ui.Text("DelayedSpinnerText")
				})
			})

			ui.Spacer()
			botAnchor := ui.ButtonBase().Label("BottomPopoverBtn").Style(
				s.Size(100, 28), s.Background(s.RGB(50, 50, 50)),
			)
			ui.PopoverBase(botAnchor, t.popoverBottom, func(panel ui.Element) {
				panel.Style(
					s.Size(140, 80),
					s.Background(s.RGB(38, 38, 38)),
					kit.PopoverMotion(ui.SideBottom, s.Start),
				)
				ui.Text("BottomPopoverBody")
			}, ui.Placement{Side: ui.SideBottom, Align: s.Start, Offset: 4})
		})

		ui.Show(t.modalOpen, func() {
			ui.Box().Style(
				s.Position(s.Absolute), s.Insets(0), s.ZIndex(10),
				s.Background(s.RGBA(0, 0, 0, 0.4)), kit.ModalBackdropMotion(),
			)
			ui.Box().Label("MotionModalPanel").Style(
				s.Position(s.Absolute), s.Top(80), s.Left(120), s.Size(260, 120), s.ZIndex(11),
				s.Background(s.RGB(36, 36, 36)), kit.ModalPanelMotion(),
			).Children(func() {
				ui.Text("ModalPanelText")
			})
		})

		ui.Show(t.sheetOpen, func() {
			ui.Box().Style(
				s.Position(s.Absolute), s.Insets(0), s.ZIndex(12),
				s.Background(s.RGBA(0, 0, 0, 0.35)), kit.ModalBackdropMotion(),
			)
			ui.Box().Label("MotionSheetPanel").Style(
				s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(0), s.Height(160), s.ZIndex(13),
				s.Background(s.RGB(34, 34, 34)), kit.SheetMotion(),
			).Children(func() {
				ui.Text("SheetPanelText")
			})
		})
	}, 560, 420)
	tt.Frame()
	t.tester = tt
	return t, nil
}

func (t *mtTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a mtAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	if a.Op == "matched_slide_concurrent" {
		return t.opMatchedSlideConcurrent(), nil
	}

	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	switch a.Op {
	case "set_motion_mode":
		switch a.Mode {
		case "reduced":
			t.motionMode.Set(ui.MotionReduced)
		case "system":
			t.motionMode.Set(ui.MotionSystem)
		default:
			t.motionMode.Set(ui.MotionFull)
		}
		t.tester.Frame()
		return mtReply{OK: true, AnimatingAfterToggle: t.tester.Animating()}, nil

	case "toggle_overlay":
		switch a.Which {
		case "popover_top":
			t.popoverTop.Set(!t.popoverTop.Peek())
		case "popover_bottom":
			t.popoverBottom.Set(!t.popoverBottom.Peek())
		case "modal":
			t.modalOpen.Set(!t.modalOpen.Peek())
		case "sheet":
			t.sheetOpen.Set(!t.sheetOpen.Peek())
		case "float":
			t.floatOpen.Set(!t.floatOpen.Peek())
		case "collapse":
			t.collapseOpen.Set(!t.collapseOpen.Peek())
		case "icon_swap":
			t.iconSwap.Set(!t.iconSwap.Peek())
		}
		t.tester.Frame()
		animNow := t.tester.Animating()
		if a.AdvanceMS > 0 {
			t.tester.Advance(time.Duration(a.AdvanceMS) * time.Millisecond)
		}
		flipOK := true
		if a.Which == "popover_top" && t.popoverTop.Peek() {
			if aRect, okA := t.tester.Find("TopPopoverBtn"); okA {
				if pRect, okP := t.tester.Find("TopPopoverBody"); okP {
					if pRect.Y < aRect.Y+aRect.H-1 {
						flipOK = false
					}
				}
			}
		}
		return mtReply{
			OK:                     true,
			AnimatingAfterToggle:   animNow,
			AnimatingAfterSettle:   t.tester.Animating(),
			FlippedPopoverOriginOK: flipOK,
		}, nil

	case "chevron_toggle":
		t.tester.Advance(320 * time.Millisecond)
		t.chevronOpen.Set(!t.chevronOpen.Peek())
		t.tester.Frame()
		animNow := t.tester.Animating()
		reducedOK := t.motionMode.Peek() != ui.MotionReduced || !animNow
		if a.AdvanceMS > 0 {
			t.tester.Advance(time.Duration(a.AdvanceMS) * time.Millisecond)
		}
		return mtReply{
			OK:                   true,
			AnimatingAfterToggle: animNow,
			AnimatingAfterSettle: t.tester.Animating(),
			ReducedSnappedPoseOK: reducedOK,
			Detail:               fmt.Sprintf("mode=%v animNow=%v", t.motionMode.Peek(), animNow),
		}, nil

	case "slide_switch":
		t.slidePointer.Set(a.ByPointer)
		next := a.TargetIdx % 3
		if next < 0 {
			next = 0
		}
		if next == t.activeSlide.Peek() {
			next = (next + 1) % 3
		}
		t.activeSlide.Set(next)
		t.tester.Frame()
		animNow := t.tester.Animating()
		if t.motionMode.Peek() == ui.MotionReduced && animNow {
			t.tester.Advance(320 * time.Millisecond)
		} else if a.AdvanceMS > 0 {
			t.tester.Advance(time.Duration(a.AdvanceMS) * time.Millisecond)
		}
		return mtReply{
			OK:                   true,
			AnimatingAfterToggle: animNow,
			AnimatingAfterSettle: t.tester.Animating(),
			ReducedSnappedPoseOK: true,
		}, nil

	case "tooltip_elem_warm_and_esc":
		return t.opTooltipWarmAndEsc(false), nil

	case "tooltip_base_warm":
		return t.opTooltipWarmAndEsc(true), nil

	case "delayed_bool_sequence":
		return t.opDelayedBoolSequence(), nil

	case "press_escape":
		t.tester.Key(0, ui.KeyEscape)
		t.tester.Frame()
		return mtReply{OK: true, AnimatingAfterToggle: t.tester.Animating()}, nil

	case "settle":
		t.tester.Advance(400 * time.Millisecond)
		if t.bugMode == "planted_motion_bug" {
			return mtReply{OK: true, AnimatingAfterSettle: true, Detail: "planted stuck animation"}, nil
		}
		return mtReply{OK: true, AnimatingAfterSettle: t.tester.Animating()}, nil

	default:
		return nil, fmt.Errorf("unknown motion_transitions op %q", a.Op)
	}
}

func (t *mtTarget) opMatchedSlideConcurrent() mtReply {
	distinct := kit.ProjectsActiveSlideFor("a", false) != kit.BotsActiveSlideFor("a", false)
	var wg sync.WaitGroup
	var mismatch atomic.Bool
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				key := fmt.Sprintf("k-%d", i%6)
				a1 := kit.MatchedSlideFor(key, "item-a", false)
				a2 := kit.MatchedSlideFor(key, "item-a", false)
				if a1 != a2 {
					mismatch.Store(true)
				}
				if kit.ProjectsActiveSlideFor("a", false) == kit.BotsActiveSlideFor("a", false) {
					mismatch.Store(true)
				}
				_ = kit.MatchedSlideFor(key, fmt.Sprintf("item-%d", (id+i)%2), (id+i)%2 == 0)
			}
		}(g)
	}
	wg.Wait()
	return mtReply{
		OK:                     true,
		MatchedSlideDistinctOK: distinct && !mismatch.Load(),
	}
}

func (t *mtTarget) opTooltipWarmAndEsc(includeBase bool) mtReply {
	t.popoverTop.Set(false)
	t.popoverBottom.Set(false)
	t.modalOpen.Set(false)
	t.sheetOpen.Set(false)
	t.tester.MoveTo(ui.Point{X: 540, Y: 400})
	t.tester.Advance(500 * time.Millisecond)

	b1, ok1 := t.tester.Find("TopPopoverBtn")
	b2, ok2 := t.tester.Find("TipBtnTwo")
	b3, ok3 := t.tester.Find("TipBaseBtn")
	if !ok1 || !ok2 || !ok3 {
		return mtReply{OK: false, Error: "tooltip buttons missing"}
	}

	t.tester.MoveTo(b1.Center())
	t.tester.Advance(700 * time.Millisecond)
	has1 := t.tester.HasText("First warm tip")
	t.tester.Advance(200 * time.Millisecond)

	t.tester.MoveTo(b2.Center())
	t.tester.Frame()
	has2 := t.tester.HasText("Second warm tip")
	elemReplayed := t.tester.Animating()

	has3 := true
	baseReplayed := false
	if includeBase {
		t.tester.MoveTo(b3.Center())
		t.tester.Frame()
		has3 = t.tester.HasText("CustomTipBody")
		baseReplayed = t.tester.Animating()
	}

	t.tester.Key(0, ui.KeyEscape)
	t.tester.Frame()
	escStuck := t.tester.HasText("CustomTipBody") || t.tester.HasText("Second warm tip") || t.tester.HasText("First warm tip")
	t.tester.Advance(200 * time.Millisecond)

	t.tester.MoveTo(ui.Point{X: 540, Y: 400})
	t.tester.Advance(200 * time.Millisecond)

	return mtReply{
		OK:                      true,
		WarmTooltipReplayed:     elemReplayed,
		WarmTooltipBaseReplayed: baseReplayed,
		WarmTooltipMissing:      !has1 || !has2 || !has3,
		EscTooltipStuck:         escStuck,
		AnimatingAfterSettle:    t.tester.Animating(),
		Detail: fmt.Sprintf("has1=%v has2=%v has3=%v elemReplayed=%v baseReplayed=%v escStuck=%v",
			has1, has2, has3, elemReplayed, baseReplayed, escStuck),
	}
}

func (t *mtTarget) opDelayedBoolSequence() mtReply {
	t.delayBusy.Set(false)
	t.delayMount.Set(true)
	t.tester.Frame()

	t.delayBusy.Set(true)
	t.tester.Advance(80 * time.Millisecond)
	premature := t.tester.HasText("DelayedSpinnerText")

	t.delayBusy.Set(false)
	t.tester.Advance(20 * time.Millisecond)
	if t.tester.HasText("DelayedSpinnerText") {
		premature = true
	}

	t.delayBusy.Set(true)
	t.tester.Advance(100 * time.Millisecond)
	if t.tester.HasText("DelayedSpinnerText") {
		premature = true
	}

	t.tester.Advance(80 * time.Millisecond)
	failedReveal := !t.tester.HasText("DelayedSpinnerText")

	t.delayBusy.Set(false)
	t.tester.Frame()
	if t.tester.HasText("DelayedSpinnerText") {
		premature = true
	}

	timersBefore := t.tester.Timers()
	t.delayBusy.Set(true)
	t.tester.Advance(40 * time.Millisecond)
	t.delayMount.Set(false)
	t.tester.Frame()
	t.tester.Advance(200 * time.Millisecond)
	leakedTimer := t.tester.Timers() > timersBefore || t.tester.HasText("DelayedSpinnerText")

	t.delayBusy.Set(false)
	t.delayMount.Set(true)
	t.tester.Frame()

	return mtReply{
		OK:                    true,
		DelayedPrematureFire:  premature,
		DelayedFailedToReveal: failedReveal,
		DelayedLeakedTimer:    leakedTimer,
		Detail:                fmt.Sprintf("premature=%v failedReveal=%v leakedTimer=%v", premature, failedReveal, leakedTimer),
	}
}

func (t *mtTarget) Observe(_ context.Context) (any, error) {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()

	reParts := collectReactiveErrors(t.tester)
	modeName := "full"
	switch t.motionMode.Peek() {
	case ui.MotionReduced:
		modeName = "reduced"
	case ui.MotionSystem:
		modeName = "system"
	}
	return mtSnap{
		MotionMode:     modeName,
		PopoverTopOpen: t.popoverTop.Peek(),
		PopoverTopText: t.tester.HasText("TopPopoverBody"),
		ModalOpen:      t.modalOpen.Peek(),
		ModalText:      t.tester.HasText("ModalPanelText"),
		SheetOpen:      t.sheetOpen.Peek(),
		SheetText:      t.tester.HasText("SheetPanelText"),
		FloatOpen:      t.floatOpen.Peek(),
		FloatText:      t.tester.HasText("FloatBannerText"),
		Animating:      t.tester.Animating(),
		Timers:         t.tester.Timers(),
		ReactiveErrors: len(reParts),
		ReactiveDetail: strings.Join(reParts, "; "),
	}, nil
}

func (t *mtTarget) Close() error {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	return nil
}
