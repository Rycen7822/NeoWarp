package kit

import (
	"errors"
	"math"
)

// Win32 WM_NCHITTEST constants shared across platforms for portable evaluation and tests.
const (
	HTClient    uintptr = 1
	HTMinButton uintptr = 8
	HTMaxButton uintptr = 9
	HTClose     uintptr = 20
)

var ErrSnapSubclassUnsupported = errors.New("kit: win32 maximize snap subclass is only supported on windows")

var ErrInvalidHWND = errors.New("kit: invalid window handle 0")

// RectPx is a half-open [Left, Right) x [Top, Bottom) physical client-pixel rect matching Win32 RECT.
type RectPx struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

func (r RectPx) Empty() bool {
	return r.Right <= r.Left || r.Bottom <= r.Top
}

func (r RectPx) Contains(x, y int32) bool {
	if r.Empty() {
		return false
	}
	return x >= r.Left && x < r.Right && y >= r.Top && y < r.Bottom
}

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

// EvaluateMaximizeHitTest promotes HTClient hits inside bounds to HTMaxButton for Win11 Snap Layouts.
func EvaluateMaximizeHitTest(baseHit uintptr, clientX, clientY int32, bounds RectPx) uintptr {
	if baseHit == HTClient && bounds.Contains(clientX, clientY) {
		return HTMaxButton
	}
	return baseHit
}

type SnapSubclassStats struct {
	HitMaxCount  int32
	NCMoveCount  int32
	NCClickCount int32
	Detached     bool
}
