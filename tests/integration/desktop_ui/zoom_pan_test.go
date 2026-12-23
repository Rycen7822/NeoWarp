package desktop_ui_test

import (
	"math"
	"testing"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/egoist/mygo/ui"
)

func TestZoomPanCursorAnchoredZoomClampAndDragThreshold(t *testing.T) {
	const (
		viewW, viewH float32 = 400, 300
		anchorX      float32 = 300
		anchorY      float32 = 90
	)
	zp := kit.NewZoomPan(kit.ZoomPanConfig{})

	if zp.HandleScroll(ui.ScrollEvent{X: anchorX, Y: anchorY, DY: -40}, viewW, viewH, viewW, viewH) {
		t.Fatal("plain wheel without Ctrl/Cmd must not be consumed")
	}
	if zp.IsModified() {
		t.Fatalf("plain wheel mutated zoom state: %+v", zp.Value())
	}

	contentXBefore := (anchorX - (viewW/2 + zp.Value().X)) / zp.Value().Scale
	contentYBefore := (anchorY - (viewH/2 + zp.Value().Y)) / zp.Value().Scale

	if !zp.HandleScroll(ui.ScrollEvent{
		X: anchorX, Y: anchorY, DY: -80, Precise: true, Mods: ui.Ctrl,
	}, viewW, viewH, viewW, viewH) {
		t.Fatal("Ctrl+wheel must be consumed")
	}
	v1 := zp.Value()
	if v1.Scale <= 1.2 {
		t.Fatalf("expected scale > 1.2 after Ctrl+wheel zoom in, got %v", v1.Scale)
	}
	screenXAfter := viewW/2 + v1.X + contentXBefore*v1.Scale
	screenYAfter := viewH/2 + v1.Y + contentYBefore*v1.Scale
	if math.Abs(float64(screenXAfter-anchorX)) > 0.5 || math.Abs(float64(screenYAfter-anchorY)) > 0.5 {
		t.Fatalf("anchor drifted: got (%.2f, %.2f), want (%.2f, %.2f)", screenXAfter, screenYAfter, anchorX, anchorY)
	}

	zp.HandlePointer(ui.PointerEvent{Kind: ui.PointerPress, Button: 0, Clicks: 1, Window: ui.Point{X: 100, Y: 100}}, viewW, viewH, viewW, viewH)
	zp.HandlePointer(ui.PointerEvent{Kind: ui.PointerMove, Window: ui.Point{X: 102, Y: 101}}, viewW, viewH, viewW, viewH)
	zp.HandlePointer(ui.PointerEvent{Kind: ui.PointerRelease, Window: ui.Point{X: 102, Y: 101}}, viewW, viewH, viewW, viewH)
	if zp.ConsumeClickSuppression() {
		t.Fatal("micro movement under 4px threshold must not suppress click")
	}

	beforePan := zp.Value()
	zp.HandlePointer(ui.PointerEvent{Kind: ui.PointerPress, Button: 0, Clicks: 1, Window: ui.Point{X: 100, Y: 100}}, viewW, viewH, viewW, viewH)
	zp.HandlePointer(ui.PointerEvent{Kind: ui.PointerMove, Window: ui.Point{X: 140, Y: 125}}, viewW, viewH, viewW, viewH)
	zp.HandlePointer(ui.PointerEvent{Kind: ui.PointerRelease, Window: ui.Point{X: 140, Y: 125}}, viewW, viewH, viewW, viewH)
	if !zp.ConsumeClickSuppression() {
		t.Fatal("drag >= 4px must suppress click once")
	}
	if zp.ConsumeClickSuppression() {
		t.Fatal("click suppression must clear after consumption")
	}
	afterPan := zp.Value()
	if afterPan.X == beforePan.X && afterPan.Y == beforePan.Y {
		t.Fatalf("expected pan to change after drag, stayed %+v", afterPan)
	}
	maxX, maxY := kit.ZoomPanLimits(afterPan.Scale, viewW, viewH, viewW, viewH, 0)
	if math.Abs(float64(afterPan.X)) > float64(maxX)+0.01 || math.Abs(float64(afterPan.Y)) > float64(maxY)+0.01 {
		t.Fatalf("pan %+v exceeded bounds (%v, %v)", afterPan, maxX, maxY)
	}

	if !zp.HandlePointer(ui.PointerEvent{Kind: ui.PointerPress, Button: 0, Clicks: 2, Window: ui.Point{X: 100, Y: 100}}, viewW, viewH, viewW, viewH) {
		t.Fatal("double-click should report doubleClicked=true")
	}
	if zp.IsModified() || zp.Value().Scale != 1 || zp.Value().X != 0 || zp.Value().Y != 0 {
		t.Fatalf("double-click must reset zoom/pan to 100%%, got %+v", zp.Value())
	}
}
