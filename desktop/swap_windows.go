//go:build windows

package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
	"unsafe"

	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/egoist/mygo"
	"golang.org/x/sys/windows"
)

const (
	winSWHide          = 0
	winSWShowNormal    = 1
	winSWShowMinimized = 2
	winSWShowMaximized = 3
	winSWShowNoAct     = 4
	winSWShowMinNoAct  = 7

	winSWPNoSize        = 0x0001
	winSWPNoMove        = 0x0002
	winSWPNoZOrder      = 0x0004
	winSWPNoActivate    = 0x0010
	winSWPNoOwnerZOrder = 0x0200
)

type winPoint struct {
	X int32
	Y int32
}

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winWindowPlacement struct {
	Length         uint32
	Flags          uint32
	ShowCmd        uint32
	MinPosition    winPoint
	MaxPosition    winPoint
	NormalPosition winRect
}

var (
	swapUser32DLL             = windows.NewLazySystemDLL("user32.dll")
	procGetWindowPlacement    = swapUser32DLL.NewProc("GetWindowPlacement")
	procSetWindowPlacement    = swapUser32DLL.NewProc("SetWindowPlacement")
	procGetWindowRect         = swapUser32DLL.NewProc("GetWindowRect")
	procSetWindowPos          = swapUser32DLL.NewProc("SetWindowPos")
	procShowWindow            = swapUser32DLL.NewProc("ShowWindow")
	procGetDpiForWindow       = swapUser32DLL.NewProc("GetDpiForWindow")
	procAllowSetForegroundWin = swapUser32DLL.NewProc("AllowSetForegroundWindow")
	swapDwmapiDLL             = windows.NewLazySystemDLL("dwmapi.dll")
	procDwmFlush              = swapDwmapiDLL.NewProc("DwmFlush")
)

type winSwapListener struct {
	ln        *ipc.NamedPipeListener
	addr      string
	acceptCh  chan swapAcceptResult
	closeOnce sync.Once
	closed    chan struct{}
}

type swapAcceptResult struct {
	conn net.Conn
	err  error
}

func newSwapListener() (swapListener, error) {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("swap: rand pipe suffix: %w", err)
	}
	addr := fmt.Sprintf(`\\.\pipe\neowarp-swap-%d-%s`, os.Getpid(), hex.EncodeToString(raw[:]))
	ln, err := ipc.ListenNamedPipe(addr)
	if err != nil {
		return nil, err
	}
	w := &winSwapListener{
		ln:       ln,
		addr:     addr,
		acceptCh: make(chan swapAcceptResult, 1),
		closed:   make(chan struct{}),
	}
	go w.acceptLoop()
	return w, nil
}

func (w *winSwapListener) acceptLoop() {
	defer close(w.acceptCh)
	for {
		conn, err := w.ln.Accept()
		select {
		case w.acceptCh <- swapAcceptResult{conn: conn, err: err}:
		case <-w.closed:
			if conn != nil {
				_ = conn.Close()
			}
			return
		}
		if err != nil {
			return
		}
	}
}

func (w *winSwapListener) Address() string {
	if w == nil {
		return ""
	}
	return w.addr
}

func (w *winSwapListener) Accept(ctx context.Context) (net.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.closed:
		return nil, net.ErrClosed
	case res, ok := <-w.acceptCh:
		if !ok {
			return nil, net.ErrClosed
		}
		return res.conn, res.err
	}
}

func (w *winSwapListener) Close() error {
	var err error
	w.closeOnce.Do(func() {
		close(w.closed)
		if w.ln != nil {
			err = w.ln.Close()
		}
	})
	return err
}

func dialSwapEndpoint(ctx context.Context, addr string) (net.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	backoff := 5 * time.Millisecond
	const maxBackoff = 20 * time.Millisecond
	for {
		conn, err := ipc.DialNamedPipe(ctx, addr)
		if err == nil {
			return conn, nil
		}
		if !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func captureNativeWindowSnapshot(win *mygo.Window) swapWindowSnapshot {
	var snap swapWindowSnapshot
	if win == nil || win.IsDestroyed() {
		return snap
	}
	b := win.Bounds()
	snap.DIPX = b.X
	snap.DIPY = b.Y
	snap.DIPW = b.Width
	snap.DIPH = b.Height
	snap.Maximized = win.IsMaximized()
	snap.Minimized = win.IsMinimized()
	snap.FullScreen = win.IsFullScreen()
	snap.Focused = win.IsFocused()

	hwnd := win.NativeHandle()
	if hwnd == 0 {
		return snap
	}
	var rc winRect
	if r1, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); r1 != 0 {
		snap.PhysRect = &swapPhysRect{Left: rc.Left, Top: rc.Top, Right: rc.Right, Bottom: rc.Bottom}
	}
	wp := winWindowPlacement{Length: uint32(unsafe.Sizeof(winWindowPlacement{}))}
	if r1, _, _ := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp))); r1 != 0 {
		snap.NormalRect = &swapPhysRect{
			Left:   wp.NormalPosition.Left,
			Top:    wp.NormalPosition.Top,
			Right:  wp.NormalPosition.Right,
			Bottom: wp.NormalPosition.Bottom,
		}
		if wp.ShowCmd == winSWShowMaximized {
			snap.Maximized = true
		} else if wp.ShowCmd == winSWShowMinimized || wp.ShowCmd == winSWShowMinNoAct {
			snap.Minimized = true
		}
	}
	return snap
}

type swapTargetWindow interface {
	IsDestroyed() bool
	NativeHandle() uintptr
	IsVisible() bool
	IsMaximized() bool
	IsFullScreen() bool
	Minimize()
	Maximize()
	Unmaximize()
	SetFullScreen(bool)
	Show()
	ShowInactive()
}

func applyNativeWindowSnapshot(win *mygo.Window, snap swapWindowSnapshot, v1HWND uintptr) {
	if win == nil {
		return
	}
	applyNativeWindowSnapshotTarget(win, snap, v1HWND)
}

func windowDPI(hwnd uintptr) uint32 {
	if hwnd == 0 || procGetDpiForWindow.Find() != nil {
		return 0
	}
	dpi, _, _ := procGetDpiForWindow.Call(hwnd)
	return uint32(dpi)
}

func setWindowPhysRect(hwnd, insertAfter uintptr, rc *swapPhysRect, flags uintptr) {
	if hwnd == 0 || rc == nil {
		return
	}
	w := rc.Right - rc.Left
	h := rc.Bottom - rc.Top
	if w <= 0 || h <= 0 {
		return
	}
	dpiBefore := windowDPI(hwnd)
	_, _, _ = procSetWindowPos.Call(
		hwnd, insertAfter,
		uintptr(int32(rc.Left)),
		uintptr(int32(rc.Top)),
		uintptr(w), uintptr(h), flags,
	)
	dpiAfter := windowDPI(hwnd)
	if dpiBefore != 0 && dpiAfter != 0 && dpiAfter != dpiBefore {
		_, _, _ = procSetWindowPos.Call(
			hwnd, insertAfter,
			uintptr(int32(rc.Left)),
			uintptr(int32(rc.Top)),
			uintptr(w), uintptr(h), flags,
		)
	}
}

func applyNativeWindowSnapshotTarget(win swapTargetWindow, snap swapWindowSnapshot, _ uintptr) {
	if win == nil || win.IsDestroyed() {
		return
	}
	hwnd := win.NativeHandle()
	if hwnd == 0 {
		return
	}
	if snap.Maximized && !snap.FullScreen && snap.NormalRect != nil {
		wp := winWindowPlacement{
			Length:  uint32(unsafe.Sizeof(winWindowPlacement{})),
			ShowCmd: winSWHide,
			NormalPosition: winRect{
				Left:   snap.NormalRect.Left,
				Top:    snap.NormalRect.Top,
				Right:  snap.NormalRect.Right,
				Bottom: snap.NormalRect.Bottom,
			},
		}
		_, _, _ = procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
		return
	}
	if snap.PhysRect != nil && (!snap.Maximized || snap.FullScreen) && !snap.Minimized {
		flags := uintptr(winSWPNoZOrder | winSWPNoActivate | winSWPNoOwnerZOrder)
		setWindowPhysRect(hwnd, 0, snap.PhysRect, flags)
	}
}

func showSwappedWindow(win *mygo.Window, snap swapWindowSnapshot, v1HWND uintptr) {
	if win == nil {
		return
	}
	showSwappedWindowTarget(win, snap, v1HWND)
}

func showSwappedWindowTarget(win swapTargetWindow, snap swapWindowSnapshot, v1HWND uintptr) {
	if win == nil || win.IsDestroyed() {
		return
	}
	hwnd := win.NativeHandle()
	if snap.Minimized {
		if hwnd != 0 {
			if snap.NormalRect != nil {
				wp := winWindowPlacement{
					Length:  uint32(unsafe.Sizeof(winWindowPlacement{})),
					ShowCmd: winSWShowMinNoAct,
					NormalPosition: winRect{
						Left:   snap.NormalRect.Left,
						Top:    snap.NormalRect.Top,
						Right:  snap.NormalRect.Right,
						Bottom: snap.NormalRect.Bottom,
					},
				}
				_, _, _ = procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
			} else {
				_, _, _ = procShowWindow.Call(hwnd, winSWShowMinNoAct)
			}
			return
		}
		win.Minimize()
		return
	}
	if snap.FullScreen {
		if win.IsMaximized() {
			win.Unmaximize()
		}
		if !win.IsFullScreen() {
			win.SetFullScreen(true)
		}
		if snap.Focused {
			showWindowEnsureVisible(win, true)
			return
		}
		orderSwappedBehindV1(hwnd, v1HWND)
		showWindowEnsureVisible(win, false)
		orderSwappedBehindV1(hwnd, v1HWND)
		return
	}
	if snap.Maximized {
		if snap.Focused {
			if hwnd != 0 && snap.NormalRect != nil {
				wp := winWindowPlacement{
					Length:  uint32(unsafe.Sizeof(winWindowPlacement{})),
					ShowCmd: winSWShowMaximized,
					NormalPosition: winRect{
						Left:   snap.NormalRect.Left,
						Top:    snap.NormalRect.Top,
						Right:  snap.NormalRect.Right,
						Bottom: snap.NormalRect.Bottom,
					},
				}
				_, _, _ = procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
			} else {
				win.Maximize()
			}
			showWindowEnsureVisible(win, true)
			return
		}
		if hwnd != 0 {
			if snap.NormalRect != nil && !win.IsVisible() {
				wp := winWindowPlacement{
					Length:  uint32(unsafe.Sizeof(winWindowPlacement{})),
					ShowCmd: winSWHide,
					NormalPosition: winRect{
						Left:   snap.NormalRect.Left,
						Top:    snap.NormalRect.Top,
						Right:  snap.NormalRect.Right,
						Bottom: snap.NormalRect.Bottom,
					},
				}
				_, _, _ = procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
			}
			if snap.PhysRect != nil {
				flags := uintptr(winSWPNoActivate | winSWPNoOwnerZOrder)
				insertAfter := v1HWND
				if insertAfter == 0 {
					flags |= winSWPNoZOrder
				}
				setWindowPhysRect(hwnd, insertAfter, snap.PhysRect, flags)
			} else {
				orderSwappedBehindV1(hwnd, v1HWND)
			}
			showWindowEnsureVisible(win, false)
			orderSwappedBehindV1(hwnd, v1HWND)
			return
		}
		if !win.IsVisible() && !win.IsMaximized() {
			win.Maximize()
		}
		orderSwappedBehindV1(hwnd, v1HWND)
		showWindowEnsureVisible(win, false)
		orderSwappedBehindV1(hwnd, v1HWND)
		return
	}
	if snap.Focused {
		if hwnd != 0 && snap.PhysRect != nil {
			flags := uintptr(winSWPNoZOrder | winSWPNoActivate | winSWPNoOwnerZOrder)
			setWindowPhysRect(hwnd, 0, snap.PhysRect, flags)
		}
		showWindowEnsureVisible(win, true)
		return
	}
	if hwnd != 0 && v1HWND != 0 {
		if snap.PhysRect != nil {
			flags := uintptr(winSWPNoActivate | winSWPNoOwnerZOrder)
			setWindowPhysRect(hwnd, v1HWND, snap.PhysRect, flags)
		} else {
			orderSwappedBehindV1(hwnd, v1HWND)
		}
		showWindowEnsureVisible(win, false)
		orderSwappedBehindV1(hwnd, v1HWND)
		return
	}
	showWindowEnsureVisible(win, false)
}

func orderSwappedBehindV1(hwnd, v1HWND uintptr) {
	if hwnd == 0 || v1HWND == 0 {
		return
	}
	flags := uintptr(winSWPNoMove | winSWPNoSize | winSWPNoActivate | winSWPNoOwnerZOrder)
	_, _, _ = procSetWindowPos.Call(hwnd, v1HWND, 0, 0, 0, 0, flags)
}

func allowForegroundForPID(pid int) {
	if pid <= 0 {
		return
	}
	_, _, _ = procAllowSetForegroundWin.Call(uintptr(uint32(pid)))
}

func waitSwapVisualSettle() {
	start := time.Now()
	ok := true
	for range 2 {
		hr, _, _ := procDwmFlush.Call()
		if hr != 0 {
			ok = false
			break
		}
	}
	if !ok || time.Since(start) < 8*time.Millisecond {
		time.Sleep(32 * time.Millisecond)
	}
}

func shimExecutableName() string {
	return "neowarp.exe"
}

func daemonExecutableName() string {
	return "neowarpd.exe"
}
