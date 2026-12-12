package workspace

import (
	"context"
	"fmt"
	"runtime"
	"testing"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

// TestWorkspace100RoundsTabOpenHideCloseZeroNativeHandleLeak exercises 100
// rounds of tab open -> mount -> output + key/mouse/gesture native encoder
// allocation -> hide (DetachView via tab switch) -> close (Close + budget
// release), asserting Diagnostics().ActiveNativeHandles == 0 on every closed
// terminal and zero package-wide libghostty-vt FFI handle drift.
func TestWorkspace100RoundsTabOpenHideCloseZeroNativeHandleLeak(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	ws := New(Config{ConnFactory: pipeConnFactory})
	defer func() { _ = ws.Close() }()

	tt := ui.NewTester(ws.View, 480, 240)
	defer tt.Close()

	for round := range 100 {
		tabA, err := ws.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
			CWD:  fmt.Sprintf(`D:\dev\round-%03d`, round),
		}, fmt.Sprintf("A-%03d", round))
		if err != nil {
			t.Fatalf("round %d: OpenTab A: %v", round, err)
		}
		termA := ws.TerminalForPane(tabA.ActivePaneID)
		if termA == nil {
			t.Fatalf("round %d: termA is nil", round)
		}

		// Optionally split Tab A every 3rd round to exercise multi-pane teardown.
		var termSplit *mygoterm.Terminal
		if round%3 == 0 {
			splitTab, err := ws.SplitPane(
				context.Background(),
				tabA.ActivePaneID,
				terminal.SplitHorizontal,
				terminal.SessionLaunchSpec{},
			)
			if err != nil {
				t.Fatalf("round %d: SplitPane: %v", round, err)
			}
			termSplit = ws.TerminalForPane(splitTab.ActivePaneID)
		}

		// Render and allocate native view encoders (key, mouse, gesture) on Tab A.
		termA.Feed([]byte("hello neowarp round\r\n"))
		tt.Frame()
		pt := ui.Point{X: 40, Y: 40}
		ptDrag := ui.Point{X: 72, Y: 40}
		tt.Press(pt, 0)
		tt.Release(pt)
		tt.Key(0, ui.KeyEnter) // allocates key encoder

		termA.Feed([]byte("\x1b[?1000h\x1b[?1006h"))
		tt.Frame()
		tt.Press(pt, 0) // allocates mouse encoder
		tt.Release(pt)

		termA.Feed([]byte("\x1b[?1000l"))
		tt.Frame()
		tt.Press(pt, 0) // allocates gesture recognizer
		tt.MoveTo(ptDrag)
		tt.Release(ptDrag)

		if round == 0 {
			stLive := termA.Diagnostics()
			if !stLive.ViewAttached ||
				stLive.ActiveKeyEncoders != 1 ||
				stLive.ActiveMouseEncoders != 1 ||
				stLive.ActiveGestures != 1 {
				t.Fatalf("round 0: expected mounted view with all 3 encoders live, got %+v", stLive)
			}
		}

		// Hide Tab A by opening/activating Tab B -> must detach Tab A immediately.
		tabB, err := ws.OpenTabWithTitle(context.Background(), terminal.SessionLaunchSpec{
			Host: terminal.HostLocal,
		}, fmt.Sprintf("B-%03d", round))
		if err != nil {
			t.Fatalf("round %d: OpenTab B: %v", round, err)
		}
		termB := ws.TerminalForPane(tabB.ActivePaneID)

		stHidden := termA.Diagnostics()
		if stHidden.ViewAttached ||
			stHidden.ActiveKeyEncoders != 0 ||
			stHidden.ActiveMouseEncoders != 0 ||
			stHidden.ActiveGestures != 0 {
			t.Fatalf("round %d: hidden Tab A retained view/encoders: %+v", round, stHidden)
		}
		if termSplit != nil {
			if stSplit := termSplit.Diagnostics(); stSplit.ViewAttached {
				t.Fatalf("round %d: hidden split pane remained attached: %+v", round, stSplit)
			}
		}

		// Feed background output to hidden Tab A while Tab B is active.
		termA.Feed([]byte("background output while hidden\r\n"))
		tt.Frame()

		// Close hidden Tab A -> must release every native handle and budget slot.
		if err := ws.CloseTab(tabA.ID); err != nil {
			t.Fatalf("round %d: CloseTab A: %v", round, err)
		}
		if dA := termA.Diagnostics(); dA.ActiveNativeHandles != 0 || !dA.Closed || dA.ViewAttached {
			t.Fatalf("round %d: Tab A handles remained after Close: %+v", round, dA)
		}
		if termSplit != nil {
			if dS := termSplit.Diagnostics(); dS.ActiveNativeHandles != 0 || !dS.Closed {
				t.Fatalf("round %d: split pane handles remained after Close: %+v", round, dS)
			}
		}

		// Close active Tab B -> must also leave zero handles and zero budget.
		if err := ws.CloseTab(tabB.ID); err != nil {
			t.Fatalf("round %d: CloseTab B: %v", round, err)
		}
		tt.Frame()
		if dB := termB.Diagnostics(); dB.ActiveNativeHandles != 0 || !dB.Closed || dB.ViewAttached {
			t.Fatalf("round %d: Tab B handles remained after Close: %+v", round, dB)
		}

		if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 0 || snap.ReservedScrollback != 0 {
			t.Fatalf("round %d: budget leaked after closing all tabs: %+v", round, snap)
		}
	}

	assertReactiveClean(t, tt)
	if err := ws.Close(); err != nil {
		t.Fatalf("final ws.Close: %v", err)
	}
	tt.Frame()

	after := mygoterm.NativeHandleStats()
	if after != base {
		t.Fatalf("native handle leak across 100 rounds: before=%+v after=%+v", base, after)
	}
}

// TestWorkspaceForegroundPTYJobObjectLifecycle verifies that opening a real
// foreground terminal without a custom ConnFactory attaches a per-session OS
// ProcessJob (Windows Job Object / Unix PGID) and reaps it cleanly on CloseTab.
func TestWorkspaceForegroundPTYJobObjectLifecycle(t *testing.T) {
	loadGhostty(t)
	base := mygoterm.NativeHandleStats()

	cmd := []string{"/bin/sh", "-c", "sleep 30"}
	if runtime.GOOS == "windows" {
		cmd = []string{"cmd.exe", "/C", "ping -n 30 127.0.0.1 >nul"}
	}

	ws := New(Config{})
	defer func() { _ = ws.Close() }()

	tab, err := ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:    terminal.HostLocal,
		Command: cmd,
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatalf("OpenTab foreground PTY: %v", err)
	}
	sess := ws.SessionForPane(tab.ActivePaneID)
	if sess == nil {
		t.Fatal("foreground session is nil")
	}
	job := sess.Job()
	if job == nil {
		t.Fatal("expected foreground PTY session to own a ProcessJob")
	}
	if job.Closed() {
		t.Fatal("ProcessJob prematurely closed while tab is open")
	}
	term := sess.Terminal()

	if err := ws.CloseTab(tab.ID); err != nil {
		t.Fatalf("CloseTab foreground PTY: %v", err)
	}
	if !job.Closed() {
		t.Fatal("ProcessJob was not closed when tab closed")
	}
	if d := term.Diagnostics(); d.ActiveNativeHandles != 0 || !d.Closed {
		t.Fatalf("foreground PTY terminal retained handles after CloseTab: %+v", d)
	}
	if snap := ws.Budget().Snapshot(); snap.ActiveSessions != 0 || snap.ReservedScrollback != 0 {
		t.Fatalf("budget not released after foreground PTY CloseTab: %+v", snap)
	}
	if after := mygoterm.NativeHandleStats(); after != base {
		t.Fatalf("native handle leak after foreground PTY CloseTab: before=%+v after=%+v", base, after)
	}
}
