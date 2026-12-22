package kit

import (
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// CopyConfirmDuration is the shared feedback duration for copy confirmations.
const (
	CopyConfirmDuration = 1500 * time.Millisecond
	// LoadingRevealDelay prevents sub-150ms operations from flashing a loading cue.
	LoadingRevealDelay = 150 * time.Millisecond
)

// Shared architectural easing curves calibrated for crisp desktop feedback.
var (
	EaseOut    = ui.CubicBezier(0.23, 1, 0.32, 1)
	EaseInOut  = ui.CubicBezier(0.77, 0, 0.175, 1)
	EaseDrawer = ui.CubicBezier(0.32, 0.72, 0, 1)

	// ListMoveAnimation glides reordered or shifted virtual list rows cleanly.
	ListMoveAnimation = ui.Animation{Duration: 160 * time.Millisecond, Ease: EaseInOut}
)

// Reusable read-only transition singletons so styled widgets allocate zero
// extra transition structs per render pass.
var (
	PressTransition = &ui.Transition{
		Pose:      true,
		Colors:    true,
		Animation: ui.Animation{Duration: 130 * time.Millisecond, Ease: EaseOut},
	}
	HoverColorTransition = &ui.Transition{
		Colors:    true,
		Animation: ui.Animation{Duration: 120 * time.Millisecond, Ease: EaseOut},
	}
	HoverOpacityTransition = &ui.Transition{
		Opacity:   true,
		Animation: ui.Animation{Duration: 120 * time.Millisecond, Ease: EaseOut},
	}
	PopoverTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Flip:         true,
		Animation:    ui.Animation{Duration: 160 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 110 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	ModalBackdropTransition = &ui.Transition{
		Opacity:      true,
		Animation:    ui.Animation{Duration: 180 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 130 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	ModalPanelTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: 200 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 140 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	SheetTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: 260 * time.Millisecond, Ease: EaseDrawer},
		ExitDuration: 180 * time.Millisecond,
		ExitEase:     EaseDrawer,
	}
	CollapseTransition = &ui.Transition{
		Opacity:      true,
		Animation:    ui.Animation{Duration: 200 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 160 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	ChevronTransition = &ui.Transition{
		Pose:      true,
		Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: EaseInOut},
	}
	FloatTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: 180 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 130 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	ContentFadeTransition = &ui.Transition{
		Opacity:   true,
		Pose:      true,
		Animation: ui.Animation{Duration: 140 * time.Millisecond, Ease: EaseOut},
	}
	TooltipTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Flip:         true,
		Animation:    ui.Animation{Duration: 125 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 90 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	IconSwapTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: 150 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 100 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	MenuTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Flip:         true,
		Animation:    ui.Animation{Duration: 120 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 80 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	TrayFadeTransition = &ui.Transition{
		Opacity:      true,
		Animation:    ui.Animation{Duration: 150 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 100 * time.Millisecond,
		ExitEase:     EaseOut,
	}
)

var (
	pressMotionAttr        = ui.Animate(PressTransition)
	hoverColorMotionAttr   = ui.Animate(HoverColorTransition)
	hoverOpacityMotionAttr = ui.Animate(HoverOpacityTransition)
	chevronMotionAttr      = ui.Animate(ChevronTransition)
	modalBackdropMotion    = s.Of(
		s.Enter(s.Opacity(0)),
		s.Exit(s.Opacity(0)),
		ui.Animate(ModalBackdropTransition),
	)
	modalPanelMotion = s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.96), s.Translate(0, 6)),
		s.Exit(s.Opacity(0), s.Scale(0.97), s.Translate(0, 4)),
		ui.Animate(ModalPanelTransition),
	)
	sheetMotion = s.Of(
		s.Enter(s.TranslatePercent(0, 100)),
		s.Exit(s.TranslatePercent(0, 100)),
		ui.Animate(SheetTransition),
	)
	collapseMotion = s.Of(
		s.Enter(s.Collapse(true), s.Opacity(0)),
		s.Exit(s.Collapse(true), s.Opacity(0)),
		ui.Animate(CollapseTransition),
	)
	contentFadeMotion = s.Of(
		s.Enter(s.Opacity(0), s.Translate(0, 4)),
		ui.Animate(ContentFadeTransition),
	)
	tooltipMotion = s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.97), s.Translate(0, 3)),
		s.Exit(s.Opacity(0), s.Scale(0.98), s.Translate(0, 2)),
		ui.Animate(TooltipTransition),
	)
	iconSwapMotion = s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.8), s.Blur(2)),
		s.Exit(s.Opacity(0), s.Scale(0.8), s.Blur(2)),
		ui.Animate(IconSwapTransition),
	)
	menuMotion = s.Of(
		s.Enter(s.Opacity(0), s.Translate(0, -4)),
		s.Exit(s.Opacity(0), s.Translate(0, -3)),
		ui.Animate(MenuTransition),
	)
	trayFadeMotion = s.Of(
		s.Enter(s.Opacity(0)),
		s.Exit(s.Opacity(0)),
		ui.Animate(TrayFadeTransition),
	)
)

// ButtonPressMotion returns the tactile press transition attribute for buttons.
func ButtonPressMotion() s.Attr { return pressMotionAttr }

// HoverColorMotion returns a subtle color transition for interactive chrome.
func HoverColorMotion() s.Attr { return hoverColorMotionAttr }

// HoverOpacityMotion returns a crisp opacity transition for hover-revealed controls.
func HoverOpacityMotion() s.Attr { return hoverOpacityMotionAttr }

// ChevronMotion returns the smooth rotation transition for disclosure chevrons.
func ChevronMotion() s.Attr { return chevronMotionAttr }

// ModalBackdropMotion returns fade enter/exit motion for modal and sheet scrims.
func ModalBackdropMotion() s.Attr { return modalBackdropMotion }

// ModalPanelMotion returns centered scale+fade enter/exit motion for modals.
func ModalPanelMotion() s.Attr { return modalPanelMotion }

// SheetMotion returns bottom-edge slide enter/exit motion for overlay sheets.
func SheetMotion() s.Attr { return sheetMotion }

// CollapseMotion returns clip-height enter/exit motion for disclosures (reflows parent layout per frame).
func CollapseMotion() s.Attr { return collapseMotion }

// ContentFadeMotion returns a crisp enter-only fade+lift for swapped detail panes.
func ContentFadeMotion() s.Attr { return contentFadeMotion }

// TooltipMotion returns subtle enter/exit motion for window tooltips.
func TooltipMotion() s.Attr { return tooltipMotion }

// IconSwapMotion returns an in-place scale+blur crossfade for swapped icons.
func IconSwapMotion() s.Attr { return iconSwapMotion }

// TrayFadeMotion returns a lightweight opacity enter/exit transition for docked trays.
func TrayFadeMotion() s.Attr { return trayFadeMotion }

// MenuMotion attaches lightweight popover enter/exit motion to drawn menus.
func MenuMotion(m *ui.Menu) *ui.Menu {
	if m != nil {
		m.Style(menuMotion)
	}
	return m
}

// FloatMotion returns directional fade+scale enter/exit motion for floating
// controls and banners (positive dy rises from below; negative drops from above).
func FloatMotion(dy float32) s.Attr {
	exitDY := dy * 0.75
	return s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.97), s.Translate(0, dy)),
		s.Exit(s.Opacity(0), s.Scale(0.98), s.Translate(0, exitDY)),
		ui.Animate(FloatTransition),
	)
}

// PopoverMotion returns trigger-anchored fade+scale+translate enter/exit motion
// with Flip enabled so overlays mirror smoothly when flipped across their anchor.
func PopoverMotion(side ui.Side, _ s.Alignment) s.Attr {
	var dx, dy float32
	switch side {
	case ui.SideTop:
		dy = 4
	case ui.SideLeft:
		dx = 4
	case ui.SideRight:
		dx = -4
	default:
		dy = -4
	}
	return s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.96), s.Translate(dx, dy)),
		s.Exit(s.Opacity(0), s.Scale(0.97), s.Translate(dx*0.75, dy*0.75)),
		ui.Animate(PopoverTransition),
	)
}

type (
	segmentedActiveMatch string
	projectsActiveMatch  struct{}
	botsActiveMatch      struct{}
	matchedCacheKey      struct {
		key     any
		pose    bool
		instant bool
	}
)

var (
	matchedSlideCache     sync.Map
	projectsActiveSlide   = cachedMatchedSlide(projectsActiveMatch{}, true, false)
	projectsActiveInstant = cachedMatchedSlide(projectsActiveMatch{}, true, true)
	botsActiveSlide       = cachedMatchedSlide(botsActiveMatch{}, true, false)
	botsActiveInstant     = cachedMatchedSlide(botsActiveMatch{}, true, true)
)

// ProjectsActiveSlide returns the matched-geometry glide for Projects sidebar active rows.
func ProjectsActiveSlide() s.Attr { return projectsActiveSlide }

// ProjectsActiveSlideIf returns ProjectsActiveSlide when byPointer is true, or an instant match otherwise.
func ProjectsActiveSlideIf(byPointer bool) s.Attr {
	if byPointer {
		return projectsActiveSlide
	}
	return projectsActiveInstant
}

// BotsActiveSlide returns the matched-geometry glide for Bots sidebar active rows.
func BotsActiveSlide() s.Attr { return botsActiveSlide }

// BotsActiveSlideIf returns BotsActiveSlide when byPointer is true, or an instant match otherwise.
func BotsActiveSlideIf(byPointer bool) s.Attr {
	if byPointer {
		return botsActiveSlide
	}
	return botsActiveInstant
}

// MatchedSlide returns a cached matched-geometry glide transition using EaseInOut over 160ms.
func MatchedSlide(key any) s.Attr { return cachedMatchedSlide(key, true, false) }

// MatchedSlideNoPose returns a cached matched-geometry transition that leaves Pose un-animated.
func MatchedSlideNoPose(key any) s.Attr { return cachedMatchedSlide(key, false, false) }

// SlideMotionIf returns MatchedSlide when byPointer is true, or an instant non-gliding match otherwise.
func SlideMotionIf(key any, byPointer bool) s.Attr {
	return cachedMatchedSlide(key, true, !byPointer)
}

// BindDelayedBool returns a signal that flips true only after src stays true
// continuously for delay, resetting immediately when src becomes false.
func BindDelayedBool(src func() bool, delay time.Duration) *ui.Signal[bool] {
	out := ui.NewSignal(false)
	c := ui.Current()
	var cancel func()
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	}
	schedule := func(on bool) {
		stop()
		if !on {
			if out.Peek() {
				out.Set(false)
			}
			return
		}
		if c == nil || delay <= 0 {
			out.Set(true)
			return
		}
		cancel = c.After(delay, func() {
			cancel = nil
			if src() {
				out.Set(true)
			}
		})
	}
	schedule(ui.Untrack(src))
	ui.Watch(src, func(on, _ bool) { schedule(on) })
	ui.OnCleanup(stop)
	return out
}

func cachedMatchedSlide(key any, pose, instant bool) s.Attr {
	ck := matchedCacheKey{key: key, pose: pose, instant: instant}
	if cached, ok := matchedSlideCache.Load(ck); ok {
		return cached.(s.Attr)
	}
	dur := 160 * time.Millisecond
	if instant {
		dur = -1
	}
	attr := ui.Animate(&ui.Transition{
		Colors:    true,
		Pose:      pose,
		Position:  true,
		Size:      true,
		Match:     key,
		Animation: ui.Animation{Duration: dur, Ease: EaseInOut},
	})
	actual, _ := matchedSlideCache.LoadOrStore(ck, attr)
	return actual.(s.Attr)
}
