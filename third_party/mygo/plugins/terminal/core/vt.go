package core

import (
	"sync"

	"github.com/egoist/mygo/plugins/terminal/internal/vt"
)

// RGB is an 8-bit sRGB color with zero GUI dependencies.
type RGB struct{ R, G, B uint8 }

// Theme defines headless terminal default colors reported to programs asking
// via OSC 4/10/11/12 or CSI ? 996 n.
type Theme struct {
	Foreground RGB
	Background RGB
	Cursor     *RGB
	Palette    [16]RGB
}

// Dark reports whether the theme's background luminance is dark.
func (th *Theme) Dark() bool {
	if th == nil {
		return true
	}
	b := th.Background
	return 299*int(b.R)+587*int(b.G)+114*int(b.B) < 128*1000
}

func (th *Theme) palette256() *[256]vt.RGB {
	var p [256]vt.RGB
	for i, c := range th.Palette {
		p[i] = vt.RGB{R: c.R, G: c.G, B: c.B}
	}
	levels := [6]uint8{0, 95, 135, 175, 215, 255}
	for i := range 216 {
		p[16+i] = vt.RGB{R: levels[i/36], G: levels[i/6%6], B: levels[i%6]}
	}
	for i := range 24 {
		v := uint8(8 + 10*i)
		p[232+i] = vt.RGB{R: v, G: v, B: v}
	}
	return &p
}

func (th *Theme) apply(t *vt.Terminal) {
	if th == nil || t == nil {
		return
	}
	var cursor *vt.RGB
	if th.Cursor != nil {
		c := vt.RGB{R: th.Cursor.R, G: th.Cursor.G, B: th.Cursor.B}
		cursor = &c
	}
	t.SetColors(
		vt.RGB{R: th.Foreground.R, G: th.Foreground.G, B: th.Foreground.B},
		vt.RGB{R: th.Background.R, G: th.Background.G, B: th.Background.B},
		cursor,
		th.palette256(),
	)
}

// CursorStyle selects the default cursor shape.
type CursorStyle int

const (
	CursorBlock CursorStyle = iota
	CursorBar
	CursorUnderline
)

func toVTCursor(s CursorStyle) vt.CursorStyle {
	switch s {
	case CursorBar:
		return vt.CursorBar
	case CursorUnderline:
		return vt.CursorUnderline
	default:
		return vt.CursorBlock
	}
}

// VTCallbacks receives synchronous notifications invoked during VT.Write.
// Callbacks must not call VT.Write re-entrantly.
type VTCallbacks struct {
	WritePTY     func(p []byte)
	Bell         func()
	TitleChanged func()
	PwdChanged   func()
	RenderHold   func(held bool)
	Clipboard    func(text string, primary bool) bool
	Size         func() (cols, rows, cellWidth, cellHeight int)
	Dark         func() bool
	Notify       func(title, body string)
}

// VT is a clean headless wrapper around libghostty-vt's Terminal emulator.
// Callers serialize concurrent access (Session holds its own mutex).
type VT struct {
	raw      *vt.Terminal
	freeOnce sync.Once
}

// NewVT constructs a headless libghostty-vt terminal emulator of cols x rows.
// Load must succeed before calling NewVT.
func NewVT(cols, rows int, cb VTCallbacks) (*VT, error) {
	if !vt.Loaded() {
		return nil, ErrLibraryNotLoaded
	}
	raw, err := vt.NewTerminal(max(cols, 1), max(rows, 1), vt.Effects{
		WritePTY:     cb.WritePTY,
		Bell:         cb.Bell,
		TitleChanged: cb.TitleChanged,
		PwdChanged:   cb.PwdChanged,
		RenderHold:   cb.RenderHold,
		Clipboard:    cb.Clipboard,
		Size:         cb.Size,
		Dark:         cb.Dark,
		Notify:       cb.Notify,
	})
	if err != nil {
		return nil, err
	}
	liveHandles.vts.Add(1)
	return &VT{raw: raw}, nil
}

// Write feeds program output bytes into the VT emulator.
func (v *VT) Write(p []byte) {
	if v == nil || v.raw == nil || len(p) == 0 {
		return
	}
	v.raw.Write(p)
}

// Resize updates the VT grid dimensions and pixel cell metrics.
func (v *VT) Resize(cols, rows, cellWidth, cellHeight int) error {
	if v == nil || v.raw == nil {
		return ErrLibraryNotLoaded
	}
	return v.raw.Resize(max(cols, 1), max(rows, 1), max(cellWidth, 1), max(cellHeight, 1))
}

// Size returns the VT grid dimensions in cells.
func (v *VT) Size() (cols, rows int) {
	if v == nil || v.raw == nil {
		return 0, 0
	}
	return v.raw.Size()
}

// Cursor returns the active screen cursor position (0-based column, row).
func (v *VT) Cursor() (x, y int) {
	if v == nil || v.raw == nil {
		return 0, 0
	}
	return v.raw.Cursor()
}

// Text returns the plain text of scrollback and screen with soft wraps joined.
func (v *VT) Text() string {
	if v == nil || v.raw == nil {
		return ""
	}
	return v.raw.Text()
}

// Snapshot returns VT escape sequences that reproduce the current terminal state.
func (v *VT) Snapshot() []byte {
	if v == nil || v.raw == nil {
		return nil
	}
	return v.raw.VT()
}

// Title returns the terminal title set via OSC 0/2.
func (v *VT) Title() string {
	if v == nil || v.raw == nil {
		return ""
	}
	return v.raw.Title()
}

// Pwd returns the raw OSC 7 working directory string.
func (v *VT) Pwd() string {
	if v == nil || v.raw == nil {
		return ""
	}
	return v.raw.Pwd()
}

// AltScreen reports whether the alternate screen buffer is active.
func (v *VT) AltScreen() bool {
	if v == nil || v.raw == nil {
		return false
	}
	return v.raw.AltScreen()
}

// ScrollbackRows returns the number of rows currently stored in scrollback.
func (v *VT) ScrollbackRows() int {
	if v == nil || v.raw == nil {
		return 0
	}
	return v.raw.ScrollbackRows()
}

// SetScrollback configures the approximate maximum scrollback bytes.
func (v *VT) SetScrollback(bytes int) {
	if v != nil && v.raw != nil {
		v.raw.SetScrollback(max(bytes, 0))
	}
}

// SetImageLimit configures the Kitty graphics byte budget (0 refuses images).
func (v *VT) SetImageLimit(bytes uint64) {
	if v != nil && v.raw != nil {
		v.raw.SetImageLimit(bytes)
	}
}

// SetDefaultCursor configures the default cursor style and blink state.
func (v *VT) SetDefaultCursor(style CursorStyle, blink bool) {
	if v != nil && v.raw != nil {
		v.raw.SetDefaultCursor(toVTCursor(style), blink)
	}
}

// SetResizePullBack configures whether resizing taller pulls rows from scrollback.
func (v *VT) SetResizePullBack(pull bool) {
	if v != nil && v.raw != nil {
		v.raw.SetResizePullBack(pull)
	}
}

// SetTerminfoName sets the terminfo name reported to XTGETTCAP TN queries.
func (v *VT) SetTerminfoName(name string) {
	if v != nil && v.raw != nil {
		v.raw.SetTerminfoName(name)
	}
}

// SetTheme applies theme colors as the terminal defaults.
func (v *VT) SetTheme(th *Theme) {
	if v != nil && v.raw != nil {
		th.apply(v.raw)
	}
}

// Reset performs a full terminal reset (RIS).
func (v *VT) Reset() {
	if v != nil && v.raw != nil {
		v.raw.Reset()
	}
}

// Compress compresses part of idle scrollback and reports whether more remains.
func (v *VT) Compress() bool {
	if v == nil || v.raw == nil {
		return false
	}
	return v.raw.Compress()
}

// Activity returns a token that changes when scrollback becomes compressible.
func (v *VT) Activity() uint64 {
	if v == nil || v.raw == nil {
		return 0
	}
	return v.raw.Activity()
}

// Free releases the native libghostty-vt terminal handle. Safe to call twice.
func (v *VT) Free() {
	if v == nil {
		return
	}
	v.freeOnce.Do(func() {
		if v.raw != nil {
			v.raw.Free()
			v.raw = nil
			liveHandles.vts.Add(-1)
		}
	})
}
