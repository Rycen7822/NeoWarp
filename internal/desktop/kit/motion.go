package kit

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Shared architectural easing curves calibrated for crisp desktop feedback.
var (
	EaseOut    = ui.CubicBezier(0.23, 1, 0.32, 1)
	EaseInOut  = ui.CubicBezier(0.77, 0, 0.175, 1)
	EaseDrawer = ui.CubicBezier(0.32, 0.72, 0, 1)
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
		s.Origin(0.5, 1),
		s.Enter(s.Opacity(0), s.Scale(0.97), s.Translate(0, 3)),
		s.Exit(s.Opacity(0), s.Scale(0.98), s.Translate(0, 2)),
		ui.Animate(TooltipTransition),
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

// CollapseMotion returns zero-reflow clip-height enter/exit motion for disclosures.
func CollapseMotion() s.Attr { return collapseMotion }

// ContentFadeMotion returns a crisp enter-only fade+lift for swapped detail panes.
func ContentFadeMotion() s.Attr { return contentFadeMotion }

// TooltipMotion returns subtle enter/exit motion for window tooltips.
func TooltipMotion() s.Attr { return tooltipMotion }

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
func PopoverMotion(side ui.Side, align s.Alignment) s.Attr {
	var ox, oy float32 = 0.5, 0.5
	var dx, dy float32
	alignFrac := func(a s.Alignment) float32 {
		switch a {
		case s.Start:
			return 0.15
		case s.End:
			return 0.85
		default:
			return 0.5
		}
	}
	switch side {
	case ui.SideTop:
		ox, oy = alignFrac(align), 1
		dy = 4
	case ui.SideLeft:
		ox, oy = 1, alignFrac(align)
		dx = 4
	case ui.SideRight:
		ox, oy = 0, alignFrac(align)
		dx = -4
	default:
		ox, oy = alignFrac(align), 0
		dy = -4
	}
	return s.Of(
		s.Origin(ox, oy),
		s.Enter(s.Opacity(0), s.Scale(0.96), s.Translate(dx, dy)),
		s.Exit(s.Opacity(0), s.Scale(0.97), s.Translate(dx*0.75, dy*0.75)),
		ui.Animate(PopoverTransition),
	)
}

type (
	segmentedActiveMatch string
	sidebarActiveMatch   struct{}
)

// SidebarActiveSlide returns the shared matched-geometry glide for single-active
// rows across the workbench left sidebar (Projects worktrees, chats, and Bots).
func SidebarActiveSlide() s.Attr { return MatchedSlide(sidebarActiveMatch{}) }

// MatchedSlide returns a matched-geometry glide transition (e.g. toggle thumbs,
// active segmented pills, and tab underlines) using EaseInOut over 160ms.
func MatchedSlide(key any) s.Attr {
	return ui.Animate(&ui.Transition{
		Colors:    true,
		Pose:      true,
		Position:  true,
		Size:      true,
		Match:     key,
		Animation: ui.Animation{Duration: 160 * time.Millisecond, Ease: EaseInOut},
	})
}
