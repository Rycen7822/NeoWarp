//go:build !windows

package desktop

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

type unixSwapListener struct {
	ln        net.Listener
	dir       string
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
	dir, err := os.MkdirTemp(os.TempDir(), fmt.Sprintf("nw-swap-%d-", os.Getpid()))
	if err != nil {
		return nil, fmt.Errorf("swap: create socket dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("swap: chmod socket dir: %w", err)
	}
	sockPath := filepath.Join(dir, "swap.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("swap: listen unix: %w", err)
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("swap: chmod socket: %w", err)
	}
	u := &unixSwapListener{
		ln:       ln,
		dir:      dir,
		addr:     sockPath,
		acceptCh: make(chan swapAcceptResult, 1),
		closed:   make(chan struct{}),
	}
	go u.acceptLoop()
	return u, nil
}

func (u *unixSwapListener) acceptLoop() {
	defer close(u.acceptCh)
	for {
		conn, err := u.ln.Accept()
		select {
		case u.acceptCh <- swapAcceptResult{conn: conn, err: err}:
		case <-u.closed:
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

func (u *unixSwapListener) Address() string {
	if u == nil {
		return ""
	}
	return u.addr
}

func (u *unixSwapListener) Accept(ctx context.Context) (net.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-u.closed:
		return nil, net.ErrClosed
	case res, ok := <-u.acceptCh:
		if !ok {
			return nil, net.ErrClosed
		}
		return res.conn, res.err
	}
}

func (u *unixSwapListener) Close() error {
	var err error
	u.closeOnce.Do(func() {
		close(u.closed)
		if u.ln != nil {
			err = u.ln.Close()
		}
		_ = os.Remove(u.addr)
		if u.dir != "" {
			_ = os.RemoveAll(u.dir)
		}
	})
	return err
}

func dialSwapEndpoint(ctx context.Context, addr string) (net.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", addr)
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

func applyNativeWindowSnapshot(_ *mygo.Window, _ swapWindowSnapshot, _ uintptr) {}

func showSwappedWindow(win *mygo.Window, snap swapWindowSnapshot, v1HWND uintptr) {
	if win == nil {
		return
	}
	showSwappedWindowTarget(win, snap, v1HWND)
}

func showSwappedWindowTarget(win swapTargetWindow, snap swapWindowSnapshot, _ uintptr) {
	if win == nil || win.IsDestroyed() {
		return
	}
	if snap.Minimized {
		win.Minimize()
		return
	}
	if snap.FullScreen {
		if !win.IsFullScreen() {
			win.SetFullScreen(true)
		}
		if snap.Focused {
			win.Show()
		} else {
			win.ShowInactive()
		}
		return
	}
	if snap.Maximized {
		win.Maximize()
	}
	if snap.Focused {
		win.Show()
		return
	}
	win.ShowInactive()
}

func allowForegroundForPID(_ int) {}

func waitSwapVisualSettle() {
	time.Sleep(32 * time.Millisecond)
}

func shimExecutableName() string {
	return "neowarp"
}

func daemonExecutableName() string {
	return "neowarpd"
}
