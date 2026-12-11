//go:build windows

package kit

import (
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var (
	comctl32DLL              = syscall.NewLazyDLL("comctl32.dll")
	user32DLL                = syscall.NewLazyDLL("user32.dll")
	procSetWindowSubclass    = comctl32DLL.NewProc("SetWindowSubclass")
	procRemoveWindowSubclass = comctl32DLL.NewProc("RemoveWindowSubclass")
	procDefSubclassProc      = comctl32DLL.NewProc("DefSubclassProc")
	procScreenToClient       = user32DLL.NewProc("ScreenToClient")
	procSendMessageW         = user32DLL.NewProc("SendMessageW")
	procTrackMouseEvent      = user32DLL.NewProc("TrackMouseEvent")
)

const (
	wmNCDestroy       = 0x0082
	wmNCHitTest       = 0x0084
	wmNCMouseMove     = 0x00A0
	wmNCLButtonDown   = 0x00A1
	wmNCLButtonUp     = 0x00A2
	wmNCLButtonDblClk = 0x00A3
	wmMouseMove       = 0x0200
	wmLButtonDown     = 0x0201
	wmLButtonUp       = 0x0202
	wmLButtonDblClk   = 0x0203
	wmNCMouseLeave    = 0x02A2
	wmMouseLeave      = 0x02A3

	mkLButton    = 0x0001
	tmeLeave     = 0x00000002
	tmeNonClient = 0x00000010
)

type winPoint struct {
	X, Y int32
}

type trackMouseEventStruct struct {
	Size      uint32
	Flags     uint32
	HwndTrack uintptr
	HoverTime uint32
}

// MaximizeSnapSubclass attaches a pure-Go comctl32 window subclass to a Win32
// HWND so a custom-drawn maximize button returns HTMAXBUTTON on WM_NCHITTEST
// (triggering Windows 11 Snap Layouts) while forwarding non-client hover/click
// messages back to the client area.
type MaximizeSnapSubclass struct {
	id         uintptr
	hwnd       uintptr
	mu         sync.RWMutex
	bounds     RectPx
	hitMaxCnt  atomic.Int32
	ncMoveCnt  atomic.Int32
	ncClickCnt atomic.Int32
	detached   atomic.Bool
}

var (
	snapRegistryMu sync.RWMutex
	snapRegistry   = map[uintptr]*MaximizeSnapSubclass{}
	nextSnapSubID  atomic.Uintptr
	snapCallback   uintptr
)

func init() {
	snapCallback = syscall.NewCallback(maximizeSnapSubclassProc)
}

// AttachMaximizeSnapSubclass installs the Win32 subclass on hwnd for the given
// custom maximize button bounds in physical client pixels.
func AttachMaximizeSnapSubclass(hwnd uintptr, bounds RectPx) (*MaximizeSnapSubclass, error) {
	if hwnd == 0 {
		return nil, ErrInvalidHWND
	}
	id := nextSnapSubID.Add(1)
	st := &MaximizeSnapSubclass{id: id, hwnd: hwnd, bounds: bounds}
	snapRegistryMu.Lock()
	snapRegistry[id] = st
	snapRegistryMu.Unlock()

	ok, _, err := procSetWindowSubclass.Call(hwnd, snapCallback, id, id)
	if ok == 0 {
		snapRegistryMu.Lock()
		delete(snapRegistry, id)
		snapRegistryMu.Unlock()
		return nil, err
	}
	return st, nil
}

// SetBounds updates the maximize button hit-test rectangle in client pixels.
func (m *MaximizeSnapSubclass) SetBounds(r RectPx) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.bounds = r
	m.mu.Unlock()
}

// Bounds returns the current maximize button hit-test rectangle.
func (m *MaximizeSnapSubclass) Bounds() RectPx {
	if m == nil {
		return RectPx{}
	}
	m.mu.RLock()
	r := m.bounds
	m.mu.RUnlock()
	return r
}

// Stats returns observed hit-test and non-client forwarding counters.
func (m *MaximizeSnapSubclass) Stats() SnapSubclassStats {
	if m == nil {
		return SnapSubclassStats{Detached: true}
	}
	return SnapSubclassStats{
		HitMaxCount:  m.hitMaxCnt.Load(),
		NCMoveCount:  m.ncMoveCnt.Load(),
		NCClickCount: m.ncClickCnt.Load(),
		Detached:     m.detached.Load(),
	}
}

// Detach removes the window subclass cleanly. It is safe to call repeatedly.
func (m *MaximizeSnapSubclass) Detach() error {
	if m == nil || m.detached.Swap(true) {
		return nil
	}
	snapRegistryMu.Lock()
	delete(snapRegistry, m.id)
	snapRegistryMu.Unlock()
	ok, _, err := procRemoveWindowSubclass.Call(m.hwnd, snapCallback, m.id)
	if ok == 0 {
		return err
	}
	return nil
}

func lookupSnapSubclass(id uintptr) *MaximizeSnapSubclass {
	snapRegistryMu.RLock()
	st := snapRegistry[id]
	snapRegistryMu.RUnlock()
	return st
}

func clientPointFromLParam(hwnd, lparam uintptr) (winPoint, bool) {
	pt := winPoint{
		X: int32(int16(uint16(lparam & 0xFFFF))),
		Y: int32(int16(uint16((lparam >> 16) & 0xFFFF))),
	}
	ok, _, _ := procScreenToClient.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
	return pt, ok != 0
}

func packPointLParam(pt winPoint) uintptr {
	return uintptr(uint16(pt.X)) | (uintptr(uint16(pt.Y)) << 16)
}

func maximizeSnapSubclassProc(hwnd, msg, wparam, lparam, id, refData uintptr) uintptr {
	st := lookupSnapSubclass(refData)
	if st == nil {
		r, _, _ := procDefSubclassProc.Call(hwnd, msg, wparam, lparam)
		return r
	}
	bounds := st.Bounds()

	switch uint32(msg) {
	case wmNCHitTest:
		res, _, _ := procDefSubclassProc.Call(hwnd, msg, wparam, lparam)
		if res == HTClient {
			if pt, ok := clientPointFromLParam(hwnd, lparam); ok {
				next := EvaluateMaximizeHitTest(res, pt.X, pt.Y, bounds)
				if next == HTMaxButton {
					st.hitMaxCnt.Add(1)
					return HTMaxButton
				}
			}
		}
		return res

	case wmNCMouseMove:
		if wparam == HTMaxButton {
			st.ncMoveCnt.Add(1)
			if pt, ok := clientPointFromLParam(hwnd, lparam); ok {
				_, _, _ = procSendMessageW.Call(hwnd, wmMouseMove, 0, packPointLParam(pt))
				tme := trackMouseEventStruct{
					Size:      uint32(unsafe.Sizeof(trackMouseEventStruct{})),
					Flags:     tmeLeave | tmeNonClient,
					HwndTrack: hwnd,
				}
				_, _, _ = procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			}
		}

	case wmNCMouseLeave:
		_, _, _ = procSendMessageW.Call(hwnd, wmMouseLeave, 0, 0)

	case wmNCLButtonDown, wmNCLButtonUp, wmNCLButtonDblClk:
		if wparam == HTMaxButton {
			st.ncClickCnt.Add(1)
			if pt, ok := clientPointFromLParam(hwnd, lparam); ok {
				clientMsg := uintptr(wmLButtonDown)
				wp := uintptr(mkLButton)
				switch uint32(msg) {
				case wmNCLButtonUp:
					clientMsg = wmLButtonUp
					wp = 0
				case wmNCLButtonDblClk:
					clientMsg = wmLButtonDblClk
				}
				r, _, _ := procSendMessageW.Call(hwnd, clientMsg, wp, packPointLParam(pt))
				return r
			}
		}

	case wmNCDestroy:
		st.detached.Store(true)
		snapRegistryMu.Lock()
		delete(snapRegistry, id)
		snapRegistryMu.Unlock()
		_, _, _ = procRemoveWindowSubclass.Call(hwnd, snapCallback, id)
	}

	r, _, _ := procDefSubclassProc.Call(hwnd, msg, wparam, lparam)
	return r
}
