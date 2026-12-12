//go:build !windows

package kit

// MaximizeSnapSubclass is a cross-platform stub on non-Windows OSes where
// Windows 11 Snap Layouts WM_NCHITTEST subclassing does not apply.
type MaximizeSnapSubclass struct {
	bounds RectPx
}

// AttachMaximizeSnapSubclass returns ErrSnapSubclassUnsupported on non-Windows
// platforms.
func AttachMaximizeSnapSubclass(hwnd uintptr, bounds RectPx) (*MaximizeSnapSubclass, error) {
	if hwnd == 0 {
		return nil, ErrInvalidHWND
	}
	return nil, ErrSnapSubclassUnsupported
}

// SetBounds updates the stored rectangle on a stub handle.
func (m *MaximizeSnapSubclass) SetBounds(r RectPx) {
	if m != nil {
		m.bounds = r
	}
}

// Bounds returns the stored rectangle on a stub handle.
func (m *MaximizeSnapSubclass) Bounds() RectPx {
	if m == nil {
		return RectPx{}
	}
	return m.bounds
}

// Stats returns detached counters on non-Windows platforms.
func (m *MaximizeSnapSubclass) Stats() SnapSubclassStats {
	return SnapSubclassStats{Detached: true}
}

// Detach is a no-op on non-Windows platforms.
func (m *MaximizeSnapSubclass) Detach() error {
	return nil
}
