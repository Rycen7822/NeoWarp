//go:build !windows

package kit

type MaximizeSnapSubclass struct {
	bounds RectPx
}

func AttachMaximizeSnapSubclass(hwnd uintptr, bounds RectPx) (*MaximizeSnapSubclass, error) {
	if hwnd == 0 {
		return nil, ErrInvalidHWND
	}
	return nil, ErrSnapSubclassUnsupported
}

func (m *MaximizeSnapSubclass) SetBounds(r RectPx) {
	if m != nil {
		m.bounds = r
	}
}

func (m *MaximizeSnapSubclass) Bounds() RectPx {
	if m == nil {
		return RectPx{}
	}
	return m.bounds
}

func (m *MaximizeSnapSubclass) Stats() SnapSubclassStats {
	return SnapSubclassStats{Detached: true}
}

func (m *MaximizeSnapSubclass) Detach() error {
	return nil
}
