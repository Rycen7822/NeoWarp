package kit

import (
	"errors"
	"math"
)

// Win32 WM_NCHITTEST hit-test result constants shared across platforms so
// hit-test evaluation and tests remain portable.
const (
	HTClient    uintptr = 1
	HTMinButton uintptr = 8
	HTMaxButton uintptr = 9
	HTClose     uintptr = 20
)

// ErrSnapSubclassUnsupported is returned by AttachMaximizeSnapSubclass on
// non-Windows platforms where Win32 Snap Layouts subclassing is unnecessary.
var ErrSnapSubclassUnsupported = errors.New("kit: win32 maximize snap subclass is only supported on windows")

// ErrInvalidHWND is returned when AttachMaximizeSnapSubclass receives HWND 0.
var ErrInvalidHWND = errors.New("kit: invalid window handle 0")

// RectPx defines an axis-aligned rectangle in physical client pixels
// ([Left, Right) x [Top, Bottom)), matching Win32 RECT semantics.
type RectPx struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

// Empty reports whether r has non-positive width or height.
func (r RectPx) Empty() bool {
	return r.Right <= r.Left || r.Bottom <= r.Top
}

// Contains reports whether client pixel coordinate (x, y) lies inside r.
func (r RectPx) Contains(x, y int32) bool {
	if r.Empty() {
		return false
	}
	return x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
}

// RectPxFromDIPs converts a logical DIP rectangle and display scale factor
// (e.g. 1.0, 1.25, 1.5, 2.0) into physical client pixel bounds.
func RectPxFromDIPs(x, y, w, h, scale float32) RectPx {
	if scale <= 0 {
		scale = 1
	}
	if w <= 0 || h <= 0 {
		return RectPx{}
	}
	left := int32(math.Round(float64(x * scale)))
	top := int32(math.Round(float64(y * scale)))
	right := int32(math.Round(float64((x + w) * scale)))
	bottom := int32(math.Round(float64((y + h) * scale)))
	return RectPx{Left: left, Top: top, Right: right, Bottom: bottom}
}

// EvaluateMaximizeHitTest applies the Win11 Snap Layouts hit-test override:
// when the default handler returns HTClient and (clientX, clientY) falls inside
// bounds, it promotes the result to HTMaxButton so Windows 11 displays Snap
// Layouts on hover. All other hit-test results are preserved unchanged.
func EvaluateMaximizeHitTest(baseHit uintptr, clientX, clientY int32, bounds RectPx) uintptr {
	if baseHit == HTClient && bounds.Contains(clientX, clientY) {
		return HTMaxButton
	}
	return baseHit
}

// SnapSubclassStats exposes runtime counters for diagnostics and tests.
type SnapSubclassStats struct {
	HitMaxCount  int32
	NCMoveCount  int32
	NCClickCount int32
	Detached     bool
}
