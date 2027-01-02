package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	wscontract "github.com/Rycen7822/NeoWarp/core/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/desktop/approvals"
	"github.com/Rycen7822/NeoWarp/desktop/boards"
	botsui "github.com/Rycen7822/NeoWarp/desktop/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	swarmui "github.com/Rycen7822/NeoWarp/desktop/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/files"
	"github.com/Rycen7822/NeoWarp/desktop/review"
	settingsui "github.com/Rycen7822/NeoWarp/desktop/settings"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/sxs"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
	termshell "github.com/Rycen7822/NeoWarp/runtime/terminal/shell"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

func TestHotUpdateDaemonUpgradePollerRetriesOnBusyTOCTOUAndTransientError(t *testing.T) {
	loadGhosttyForTest(t)

	cases := []struct {
		name           string
		firstDrainBusy bool
		firstDrainErr  error
	}{
		{
			name:           "busy_toctou_race",
			firstDrainBusy: true,
		},
		{
			name:          "transient_drain_error",
			firstDrainErr: errors.New("transient drain failure"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var busyTurns atomic.Int32
			busyTurns.Store(1)
			var drainCalls atomic.Int32
			var curHash atomic.Value
			oldHash := strings.Repeat("a", 64)
			newHash := strings.Repeat("b", 64)
			curHash.Store(oldHash)

			var srvConnMu sync.Mutex
			var activeSrvConn net.Conn
			newSrv := func() *ipc.Server {
				s := ipc.NewServer(ipc.ServerConfig{
					Version:    "1.0.0",
					BinaryHash: curHash.Load().(string),
				})
				s.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"ok": true}, nil
				})
				s.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"ok": true}, nil
				})
				s.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"boards": []any{}}, nil
				})
				s.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
					return map[string]any{"templates": []any{}}, nil
				})
				s.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
					return rpcv1.DaemonStatusResult{
						BinaryHash:      curHash.Load().(string),
						ActiveChatTurns: int(busyTurns.Load()),
					}, nil
				})
				s.Register(rpcv1.MethodDaemonDrain, func(_ context.Context, _ json.RawMessage) (any, error) {
					call := drainCalls.Add(1)
					if call == 1 {
						if tc.firstDrainErr != nil {
							return nil, tc.firstDrainErr
						}
						if tc.firstDrainBusy {
							return rpcv1.DaemonDrainResult{
								DrainedCleanly:  false,
								Busy:            true,
								ActiveChatTurns: 1,
							}, nil
						}
					}
					curHash.Store(newHash)
					go func() {
						time.Sleep(15 * time.Millisecond)
						srvConnMu.Lock()
						if activeSrvConn != nil {
							_ = activeSrvConn.Close()
						}
						srvConnMu.Unlock()
					}()
					return rpcv1.DaemonDrainResult{
						DrainedCleanly:     true,
						WriterLockReleased: true,
					}, nil
				})
				return s
			}

			sh, err := NewShell(ShellConfig{
				AppVersion:  "1.0.0",
				DataDir:     t.TempDir(),
				ConnFactory: pipeConnFactory,
				DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
					return newFakeDaemonProc(nil), nil
				},
				DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
					cSide, sSide := net.Pipe()
					srvConnMu.Lock()
					activeSrvConn = sSide
					srvConnMu.Unlock()
					srvInst := newSrv()
					go func() {
						_ = srvInst.ServeConn(ctx, sSide)
					}()
					return ipc.NewClient(cSide, cfg), nil
				},
			})
			if err != nil {
				t.Fatalf("NewShell: %v", err)
			}
			defer func() { _ = sh.Close() }()

			hc := sh.HotUpdate()
			hc.mu.Lock()
			hc.daemonPollGap = 30 * time.Millisecond
			hc.stagedDaemonHash = func() (string, error) { return newHash, nil }
			hc.mu.Unlock()

			tt := ui.NewTester(sh.View, 1280, 720)
			tt.Frame()

			sh.ADE().ActivateProjects()
			ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-daemon-upgrade-retry-` + tc.name}
			if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
				t.Fatalf("ConnectDaemon: %v", err)
			}

			dl := time.Now().Add(3 * time.Second)
			for time.Now().Before(dl) {
				tt.Frame()
				if hc.daemonUpgradePending.Peek() {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if !hc.daemonUpgradePending.Peek() {
				t.Fatal("expected daemonUpgradePending=true while daemon is busy")
			}

			busyTurns.Store(0)
			dl = time.Now().Add(4 * time.Second)
			for time.Now().Before(dl) {
				tt.Frame()
				if drainCalls.Load() >= 2 && sh.ADE().DaemonBinaryHash() == newHash && !hc.daemonUpgradePending.Peek() {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if drainCalls.Load() < 2 || sh.ADE().DaemonBinaryHash() != newHash || hc.daemonUpgradePending.Peek() {
				t.Fatalf(
					"expected poller to stay alive and retry drain after %s: drains=%d hash=%q pending=%v",
					tc.name, drainCalls.Load(), sh.ADE().DaemonBinaryHash(), hc.daemonUpgradePending.Peek(),
				)
			}
		})
	}
}

type fakeSwapTargetWindow struct {
	visible      bool
	maximized    bool
	fullscreen   bool
	minimized    bool
	swallowFirst bool
	showCalls    int
	showInact    int
	maximizeCall int
	unmaxCall    int
	fsCalls      []bool
}

func (f *fakeSwapTargetWindow) IsDestroyed() bool     { return false }
func (f *fakeSwapTargetWindow) NativeHandle() uintptr { return 0 }
func (f *fakeSwapTargetWindow) IsVisible() bool       { return f.visible }
func (f *fakeSwapTargetWindow) IsMaximized() bool     { return f.maximized }
func (f *fakeSwapTargetWindow) IsFullScreen() bool    { return f.fullscreen }
func (f *fakeSwapTargetWindow) Minimize()             { f.minimized = true }
func (f *fakeSwapTargetWindow) Maximize()             { f.maximized = true; f.maximizeCall++ }
func (f *fakeSwapTargetWindow) Unmaximize()           { f.maximized = false; f.unmaxCall++ }
func (f *fakeSwapTargetWindow) SetFullScreen(v bool) {
	f.fullscreen = v
	f.fsCalls = append(f.fsCalls, v)
}
func (f *fakeSwapTargetWindow) Show() {
	f.showCalls++
	if f.swallowFirst && f.showCalls == 1 {
		return
	}
	f.visible = true
}
func (f *fakeSwapTargetWindow) ShowInactive() {
	f.showInact++
	if f.swallowFirst && f.showInact == 1 {
		return
	}
	f.visible = true
}

func TestShowSwappedWindowRestoresFullScreenAndAvoidsUnfocusedMaximizeFocusSteal(t *testing.T) {
	t.Run("fullscreen_focused", func(t *testing.T) {
		w := &fakeSwapTargetWindow{maximized: true}
		showSwappedWindowTarget(w, swapWindowSnapshot{FullScreen: true, Focused: true}, 0)
		if !w.fullscreen || w.showCalls != 1 || w.showInact != 0 {
			t.Fatalf("fullscreen focused state = %+v", w)
		}
	})

	t.Run("fullscreen_unfocused", func(t *testing.T) {
		w := &fakeSwapTargetWindow{}
		showSwappedWindowTarget(w, swapWindowSnapshot{FullScreen: true, Focused: false}, 0)
		if !w.fullscreen || w.showCalls != 0 || w.showInact != 1 {
			t.Fatalf("fullscreen unfocused must not steal focus: %+v", w)
		}
	})

	t.Run("maximized_unfocused", func(t *testing.T) {
		w := &fakeSwapTargetWindow{}
		showSwappedWindowTarget(w, swapWindowSnapshot{
			Maximized:  true,
			Focused:    false,
			NormalRect: &swapPhysRect{Left: 100, Top: 100, Right: 900, Bottom: 700},
		}, 0)
		if !w.maximized || w.showCalls != 0 || w.showInact != 1 {
			t.Fatalf("maximized unfocused must maximize without stealing focus: %+v", w)
		}
	})

	t.Run("retries_when_first_show_swallowed_by_inherited_hide", func(t *testing.T) {
		wFocused := &fakeSwapTargetWindow{swallowFirst: true}
		showSwappedWindowTarget(wFocused, swapWindowSnapshot{Focused: true}, 0)
		if !wFocused.visible || wFocused.showCalls != 2 {
			t.Fatalf("focused swap did not retry Show after swallowed first call: %+v", wFocused)
		}
		wUnfocused := &fakeSwapTargetWindow{swallowFirst: true}
		showSwappedWindowTarget(wUnfocused, swapWindowSnapshot{Focused: false}, 0)
		if !wUnfocused.visible || wUnfocused.showInact != 2 {
			t.Fatalf("unfocused swap did not retry ShowInactive after swallowed first call: %+v", wUnfocused)
		}
	})
}

func TestBuildSwapTargetCommandDoesNotHideGUIWindow(t *testing.T) {
	cmd := buildSwapTargetCommand("neowarp.exe", []string{"FOO=bar"})
	if cmd.SysProcAttr != nil {
		t.Fatalf("GUI hot-swap target command must not set SysProcAttr/HideWindow (swallows first ShowWindow): %+v", cmd.SysProcAttr)
	}
}

func TestFindBarIsolatesMultiPaneSearchAndIgnoresStaleCallbacks(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()

	pane1 := sh.Workspace().ActivePaneID()
	tab, err := sh.Workspace().SplitPane(ctx, pane1, termcontract.SplitHorizontal, termcontract.SessionLaunchSpec{})
	if err != nil {
		t.Fatalf("SplitPane: %v", err)
	}
	pane2 := tab.ActivePaneID
	if pane2 == pane1 {
		t.Fatalf("expected new split pane, got same %q", pane1)
	}
	if err := sh.Workspace().FocusPane(pane1); err != nil {
		t.Fatalf("FocusPane(pane1): %v", err)
	}

	sess1 := sh.Workspace().SessionForPane(pane1)
	sess2 := sh.Workspace().SessionForPane(pane2)
	term1 := sess1.Terminal()
	term2 := sess2.Terminal()
	term1.Feed([]byte("alpha needle one\r\nalpha needle two\r\n"))
	term2.Feed([]byte("beta needle only\r\n"))
	tt.Frame()

	sh.OpenFind()
	sh.SetFindQuery("needle")
	for range 40 {
		tt.Frame()
		if st := term1.SearchStatus(); !st.Searching && st.Total == 2 {
			break
		}
	}
	if st := term1.SearchStatus(); st.Total != 2 {
		t.Fatalf("pane1 SearchStatus = %+v, want Total=2", st)
	}

	sh.HandleSearchStatusForSession(sess2.ID(), terminal.SearchStatus{Text: "needle", Total: 99, Selected: 99})
	if m := sh.findState.Match.Peek(); m.Total == 99 {
		t.Fatalf("stale callback from inactive pane2 contaminated Match: %+v", m)
	}

	if err := sh.Workspace().FocusPane(pane2); err != nil {
		t.Fatalf("FocusPane(pane2): %v", err)
	}
	sh.HandleSearchStatusForSession(sess1.ID(), terminal.SearchStatus{Text: "needle", Total: 77, Selected: 77})
	if m := sh.findState.Match.Peek(); m.Total == 77 {
		t.Fatalf("callback from previous pane1 contaminated active pane2 Match: %+v", m)
	}

	sh.CloseFind()
	if st := term1.SearchStatus(); st != (terminal.SearchStatus{}) {
		t.Fatalf("CloseFind while focused on pane2 leaked pane1 search: %+v", st)
	}
	sh.HandleSearchStatusForSession(sess1.ID(), terminal.SearchStatus{Text: "needle", Total: 5, Selected: 1})
	if m := sh.findState.Match.Peek(); m.Total != 0 {
		t.Fatalf("callback while Find closed updated Match: %+v", m)
	}

	if err := sh.Workspace().FocusPane(pane1); err != nil {
		t.Fatalf("FocusPane(pane1): %v", err)
	}
	sh.OpenFind()
	sh.SetFindQuery("needle")
	for range 40 {
		tt.Frame()
		if st := term1.SearchStatus(); !st.Searching && st.Total == 2 {
			break
		}
	}
	if err := sh.Workspace().FocusPane(pane2); err != nil {
		t.Fatalf("FocusPane(pane2): %v", err)
	}
	sh.SyncFindActivePane()
	if st := term1.SearchStatus(); st != (terminal.SearchStatus{}) {
		t.Fatalf("SyncFindActivePane did not end previous pane1 search: %+v", st)
	}
	for range 40 {
		tt.Frame()
		if st := term2.SearchStatus(); !st.Searching && st.Total == 1 {
			break
		}
	}
	if st := term2.SearchStatus(); st.Total != 1 {
		t.Fatalf("SyncFindActivePane did not migrate search to pane2: %+v", st)
	}
	sh.CloseFind()
}

func TestBridgeTerminalSplitInheritsTargetPaneSpec(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()

	var mu sync.Mutex
	var specs []termcontract.SessionLaunchSpec
	capturingFactory := func(ctx context.Context, spec termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
		mu.Lock()
		specs = append(specs, spec.Clone())
		mu.Unlock()
		return pipeConnFactory(ctx, spec)
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		ConnFactory: capturingFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	wslSpec := termcontract.SessionLaunchSpec{
		Host:      termcontract.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		Shell:     termcontract.ShellBash,
		CWD:       "/home/dev/project",
	}
	tab, err := sh.Workspace().OpenTab(ctx, wslSpec)
	if err != nil {
		t.Fatalf("OpenTab(wsl): %v", err)
	}
	targetPane := tab.ActivePaneID

	bridge := &DesktopBridge{sh: sh}
	resAny, err := bridge.execTerminalSplit(ctx, rawObj{
		"pane_id":   json.RawMessage(`"` + targetPane + `"`),
		"direction": json.RawMessage(`"horizontal"`),
		"focus":     json.RawMessage(`false`),
	})
	if err != nil {
		t.Fatalf("execTerminalSplit: %v", err)
	}
	resMap, _ := resAny.(map[string]any)
	if resMap["pane_id"] == "" || resMap["pane_id"] == targetPane {
		t.Fatalf("unexpected split result: %+v", resMap)
	}

	mu.Lock()
	got := specs[len(specs)-1]
	mu.Unlock()
	if got.Host != termcontract.HostWSL || got.WSLDistro != "Ubuntu-24.04" ||
		got.Shell != termcontract.ShellBash || got.CWD != "/home/dev/project" {
		t.Fatalf("terminal.split did not inherit target pane spec: got %+v", got)
	}

	_, err = bridge.execTerminalSplit(ctx, rawObj{
		"pane_id":   json.RawMessage(`"` + targetPane + `"`),
		"direction": json.RawMessage(`"vertical"`),
		"cwd":       json.RawMessage(`"/home/dev/override"`),
		"focus":     json.RawMessage(`false`),
	})
	if err != nil {
		t.Fatalf("execTerminalSplit with cwd override: %v", err)
	}
	mu.Lock()
	gotOverride := specs[len(specs)-1]
	mu.Unlock()
	if gotOverride.Host != termcontract.HostWSL || gotOverride.WSLDistro != "Ubuntu-24.04" ||
		gotOverride.Shell != termcontract.ShellBash || gotOverride.CWD != "/home/dev/override" {
		t.Fatalf("terminal.split with cwd override lost inheritance: got %+v", gotOverride)
	}
}

func TestTriggerHotSwapSkipsGuardForHostedPTYAndGuardsUnhostedPTY(t *testing.T) {
	loadGhosttyForTest(t)

	t.Run("hosted_pty_bypasses_guard", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ep, err := ipc.NamedEndpoint(t.TempDir(), "pty-shell-guard")
		if err != nil {
			t.Fatalf("NamedEndpoint: %v", err)
		}
		ln, err := ipc.Listen(ep)
		if err != nil {
			t.Fatalf("ipc.Listen: %v", err)
		}
		srv := ptyhost.NewServer(ptyhost.ServerConfig{
			Version:      "test",
			BinaryHash:   strings.Repeat("d", 64),
			GraceTimeout: 5 * time.Second,
			IdleTimeout:  time.Minute,
		})
		defer srv.Close()
		srvDone := make(chan struct{})
		go func() {
			defer close(srvDone)
			_ = srv.IPCServer().Serve(ctx, ln)
		}()
		defer func() {
			cancel()
			_ = ln.Close()
			<-srvDone
		}()

		shellCmd := []string{"/bin/sh"}
		if runtime.GOOS == "windows" {
			shellCmd = []string{"cmd.exe"}
		}
		mgr := ptyhost.NewManager(ptyhost.ManagerConfig{DefaultEndpoint: &ep})
		defer mgr.Close()
		sh, err := NewShell(ShellConfig{
			DataDir:         t.TempDir(),
			PTYHost:         mgr,
			TerminalCommand: shellCmd,
			TerminalDir:     t.TempDir(),
		})
		if err != nil {
			t.Fatalf("NewShell: %v", err)
		}
		defer func() { _ = sh.Close() }()

		paneID := sh.Workspace().ActivePaneID()
		sh.Workspace().HandleOSC133(paneID, termcontract.OSC133Event{Kind: termcontract.OSC133CommandExecuted})

		var spawned atomic.Bool
		hc := sh.HotUpdate()
		hc.mu.Lock()
		hc.pendingTarget = &sxs.ResolvedTarget{Version: "2.0.0"}
		hc.spawnChild = func(_ string, _ []string) (<-chan swapChildExit, error) {
			spawned.Store(true)
			return nil, errors.New("stop-after-spawn")
		}
		hc.mu.Unlock()

		hc.TriggerHotSwap()
		if hc.terminalGuardOpen.Peek() {
			t.Fatal("hosted PTY running command should NOT open terminal activity guard")
		}
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) && !spawned.Load() {
			time.Sleep(10 * time.Millisecond)
		}
		if !spawned.Load() {
			t.Fatal("expected TriggerHotSwap to proceed immediately for hosted PTY")
		}
	})

	t.Run("unhosted_pty_opens_guard", func(t *testing.T) {
		sh, err := NewShell(ShellConfig{
			DataDir:     t.TempDir(),
			ConnFactory: pipeConnFactory,
		})
		if err != nil {
			t.Fatalf("NewShell: %v", err)
		}
		defer func() { _ = sh.Close() }()

		paneID := sh.Workspace().ActivePaneID()
		sh.Workspace().HandleOSC133(paneID, termcontract.OSC133Event{Kind: termcontract.OSC133CommandExecuted})

		hc := sh.HotUpdate()
		hc.mu.Lock()
		hc.pendingTarget = &sxs.ResolvedTarget{Version: "2.0.0"}
		hc.mu.Unlock()

		hc.TriggerHotSwap()
		if !hc.terminalGuardOpen.Peek() {
			t.Fatal("unhosted PTY running command must open terminal activity guard")
		}
	})
}

func TestHotUpdateSideBySideHandoffUpgradesDaemonMidTurnWithoutInterruptingStream(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()

	oldHash := strings.Repeat("a", 64)
	newHash := strings.Repeat("b", 64)
	primaryEP := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-ho-primary`}
	drainEP := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-ho-drain`}

	var curPrimaryHash atomic.Value
	curPrimaryHash.Store(oldHash)

	drainSrv := ipc.NewServer(ipc.ServerConfig{
		Version:    "1.0.0",
		BinaryHash: oldHash,
		Features:   []string{"side-by-side-handoff"},
	})
	var drainSubReady atomic.Bool
	var drainConnMu sync.Mutex
	var drainSubConn *ipc.Conn
	drainSrv.Register(rpcv1.MethodChatSubscribe, func(callCtx context.Context, _ json.RawMessage) (any, error) {
		drainConnMu.Lock()
		drainSubConn, _ = ipc.ConnFromContext(callCtx)
		drainConnMu.Unlock()
		drainSubReady.Store(true)
		return map[string]any{
			"ok": true,
			"live_snapshot": journal.WireEvent{
				Epoch:       "ep-1",
				TurnRunning: true,
			},
		}, nil
	})
	var stopSentToDrain atomic.Bool
	drainSrv.Register(rpcv1.MethodChatSessionStop, func(_ context.Context, _ json.RawMessage) (any, error) {
		stopSentToDrain.Store(true)
		return map[string]any{"ok": true}, nil
	})

	newPrimarySrv := func() *ipc.Server {
		h := curPrimaryHash.Load().(string)
		s := ipc.NewServer(ipc.ServerConfig{
			Version:    "1.0.0",
			BinaryHash: h,
			Features:   []string{"side-by-side-handoff"},
		})
		s.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"boards": []any{}}, nil
		})
		s.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"templates": []any{}}, nil
		})
		s.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
			turns := 0
			if curPrimaryHash.Load().(string) == oldHash {
				turns = 1
			}
			return rpcv1.DaemonStatusResult{
				BinaryHash:      curPrimaryHash.Load().(string),
				ActiveChatTurns: turns,
			}, nil
		})
		s.Register(rpcv1.MethodDaemonDrain, func(_ context.Context, raw json.RawMessage) (any, error) {
			var p rpcv1.DaemonDrainParams
			_ = json.Unmarshal(raw, &p)
			if p.Mode != "handoff" {
				return rpcv1.DaemonDrainResult{Busy: true, ActiveChatTurns: 1}, nil
			}
			curPrimaryHash.Store(newHash)
			return rpcv1.DaemonDrainResult{
				DrainedCleanly:          false,
				Busy:                    true,
				ActiveChatTurns:         1,
				HandoffAccepted:         true,
				DrainingSessionIDs:      []string{"sess-live"},
				DrainingEndpointKind:    string(drainEP.Kind),
				DrainingEndpointAddress: drainEP.Address,
			}, nil
		})
		return s
	}

	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return newFakeDaemonProc(nil), nil
		},
		DaemonDialer: func(_ context.Context, ep ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			if ep.Address == drainEP.Address {
				go func() { _ = drainSrv.ServeConn(ctx, sSide) }()
				return ipc.NewClient(cSide, cfg), nil
			}
			srv := newPrimarySrv()
			go func() { _ = srv.ServeConn(ctx, sSide) }()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	hc := sh.HotUpdate()
	hc.mu.Lock()
	hc.stagedDaemonHash = func() (string, error) { return newHash, nil }
	hc.mu.Unlock()

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()

	ade := sh.ADE()
	ade.OpenChatSession("sess-live", "Live Turn")
	ade.ActivateProjects()
	if _, err := ade.ConnectDaemon(ctx, &primaryEP); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	dl := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if ade.DaemonBinaryHash() == newHash && ade.IsSessionDraining("sess-live") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ade.DaemonBinaryHash() != newHash {
		t.Fatalf("expected immediate primary daemon upgrade to %q, got %q", newHash, ade.DaemonBinaryHash())
	}
	if hc.daemonUpgradePending.Peek() {
		t.Fatal("side-by-side handoff should clear daemonUpgradePending immediately")
	}
	if !ade.IsSessionDraining("sess-live") || !drainSubReady.Load() {
		t.Fatalf("expected sess-live pinned on draining daemon (draining=%v sub=%v)",
			ade.IsSessionDraining("sess-live"), drainSubReady.Load())
	}
	if ade.DaemonClientForSession("sess-live") == ade.DaemonClient() {
		t.Fatal("DaemonClientForSession(sess-live) must route to draining client while pinned")
	}
	if ade.DaemonClientForSession("sess-other") != ade.DaemonClient() {
		t.Fatal("DaemonClientForSession(sess-other) must route to new primary client")
	}

	if err := ade.DaemonClientForSession("sess-live").Call(
		ctx, rpcv1.MethodChatSessionStop, map[string]any{"session_id": "sess-live"}, nil,
	); err != nil {
		t.Fatalf("stop on draining session: %v", err)
	}
	if !stopSentToDrain.Load() {
		t.Fatal("expected stop RPC to reach draining daemon")
	}

	drainConnMu.Lock()
	subConn := drainSubConn
	drainConnMu.Unlock()
	if err := drainSrv.NotifyConn(subConn, rpcv1.MethodChatEvent, map[string]any{
		"session_id": "sess-live",
		"event": journal.WireEvent{
			Epoch:       "ep-1",
			TurnRunning: false,
		},
	}); err != nil {
		t.Fatalf("NotifyConn chat.event: %v", err)
	}
	dl = time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if !ade.IsSessionDraining("sess-live") && ade.DrainingSessionCount() == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ade.IsSessionDraining("sess-live") || ade.DrainingSessionCount() != 0 {
		t.Fatalf("expected sess-live to auto-unpin after !TurnRunning (draining=%v count=%d)",
			ade.IsSessionDraining("sess-live"), ade.DrainingSessionCount())
	}
	if ade.DaemonClientForSession("sess-live") != ade.DaemonClient() {
		t.Fatal("after unpin, DaemonClientForSession(sess-live) must route to new primary daemon")
	}
}

func makeTinyTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func TestHotSwapPreservesDrainingDaemonsAndFallbackLeaseScan(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()
	dataDir := t.TempDir()

	drainEP1 := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-drain-manifest-1`}
	drainEP2 := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-drain-lease-2`}
	primaryEP := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-primary-swap`}

	var manifestSessID, leaseSessID string
	newDrainSrv := func(matchFn func(string) bool) *ipc.Server {
		s := ipc.NewServer(ipc.ServerConfig{Version: "1.0.0", BinaryHash: strings.Repeat("d", 64)})
		s.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"active_chat_turns": 1}, nil
		})
		s.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(raw, &p)
			if matchFn(p.SessionID) {
				return map[string]any{"busy": true, "active_turn_item_id": "turn-1"}, nil
			}
			return map[string]any{"busy": false}, nil
		})
		s.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{
				"live_snapshot": journal.WireEvent{Epoch: "ep-1", TurnRunning: true},
			}, nil
		})
		return s
	}

	drainSrv1 := newDrainSrv(func(id string) bool { return id == manifestSessID })
	drainSrv2 := newDrainSrv(func(id string) bool { return id == leaseSessID })
	primarySrv := ipc.NewServer(ipc.ServerConfig{Version: "1.1.0", BinaryHash: strings.Repeat("e", 64)})
	primarySrv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	primarySrv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	primarySrv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []any{}}, nil
	})
	primarySrv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []any{}}, nil
	})
	primarySrv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{}, nil
	})

	dialer := func(_ context.Context, ep ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
		cSide, sSide := net.Pipe()
		switch ep.Address {
		case drainEP1.Address:
			go func() { _ = drainSrv1.ServeConn(ctx, sSide) }()
		case drainEP2.Address:
			go func() { _ = drainSrv2.ServeConn(ctx, sSide) }()
		default:
			go func() { _ = primarySrv.ServeConn(ctx, sSide) }()
		}
		return ipc.NewClient(cSide, cfg), nil
	}

	sh1, err := NewShell(ShellConfig{
		AppVersion:   "1.0.0",
		DataDir:      dataDir,
		ConnFactory:  pipeConnFactory,
		DaemonDialer: dialer,
	})
	if err != nil {
		t.Fatalf("NewShell v1: %v", err)
	}
	defer func() { _ = sh1.Close() }()

	tab1 := sh1.OpenChatTab("Manifest Session")
	tab2 := sh1.OpenChatTab("Lease Session")
	manifestSessID = sh1.ChatSessionForTab(tab1).SessionID
	leaseSessID = sh1.ChatSessionForTab(tab2).SessionID
	if _, err := sh1.ADE().ConnectDaemon(ctx, &primaryEP); err != nil {
		t.Fatalf("ConnectDaemon v1: %v", err)
	}
	if _, err := sh1.ADE().AttachDrainingDaemonWithMeta(ctx, drainEP1, []string{manifestSessID}, 4242, "hash-old"); err != nil {
		t.Fatalf("AttachDrainingDaemonWithMeta: %v", err)
	}
	if _, err := ipc.WriteHostLease(dataDir, ipc.HostLease{
		PID:             os.Getpid(),
		Role:            "neowarpd",
		BinaryHash:      "hash-lease",
		EndpointKind:    string(drainEP2.Kind),
		EndpointAddress: drainEP2.Address,
		Draining:        true,
	}); err != nil {
		t.Fatalf("WriteHostLease: %v", err)
	}

	manifest := sh1.captureHotSwapManifest()
	if len(manifest.DrainingDaemons) != 1 || manifest.DrainingDaemons[0].Endpoint.Address != drainEP1.Address {
		t.Fatalf("manifest.DrainingDaemons = %+v, want 1 entry for %s", manifest.DrainingDaemons, drainEP1.Address)
	}

	sh2, err := NewShell(ShellConfig{
		AppVersion:   "1.1.0",
		DataDir:      dataDir,
		ConnFactory:  pipeConnFactory,
		DaemonDialer: dialer,
		incomingSwap: &incomingHotSwap{manifest: manifest},
	})
	if err != nil {
		t.Fatalf("NewShell v2: %v", err)
	}
	defer func() { _ = sh2.Close() }()

	dl := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		if sh2.ADE().IsSessionDraining(manifestSessID) && sh2.ADE().IsSessionDraining(leaseSessID) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sh2.ADE().IsSessionDraining(manifestSessID) {
		t.Fatal("expected v2 to re-attach draining daemon from HotSwapManifest")
	}
	if !sh2.ADE().IsSessionDraining(leaseSessID) {
		t.Fatal("expected v2 fallback HostLease scan (role=neowarpd, draining=true) to attach lease session")
	}
}

func TestDrainingDaemonRegistersBridgeAndGuardsPrematureUnpin(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()

	var bridgeRegCount atomic.Int32
	var subTopicsMu sync.Mutex
	subTopics := make(map[string]int)
	var drainConnMu sync.Mutex
	var drainConn *ipc.Conn

	drainSrv1 := ipc.NewServer(ipc.ServerConfig{Version: "1.0.0"})
	drainSrv1.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		bridgeRegCount.Add(1)
		return map[string]any{"ok": true}, nil
	})
	drainSrv1.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		_ = json.Unmarshal(raw, &p)
		subTopicsMu.Lock()
		subTopics[p.Topic]++
		subTopicsMu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	drainSrv1.Register(rpcv1.MethodChatSubscribe, func(c context.Context, _ json.RawMessage) (any, error) {
		if sc, ok := ipc.ConnFromContext(c); ok && sc != nil {
			drainConnMu.Lock()
			drainConn = sc
			drainConnMu.Unlock()
		}
		return map[string]any{
			"live_snapshot": journal.WireEvent{Epoch: "ep-1", TurnRunning: true},
		}, nil
	})

	drainSrv2 := ipc.NewServer(ipc.ServerConfig{Version: "1.0.1"})
	drainSrv2.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		bridgeRegCount.Add(1)
		return map[string]any{"ok": true}, nil
	})
	drainSrv2.Register(rpcv1.MethodChatSubscribe, func(c context.Context, _ json.RawMessage) (any, error) {
		if sc, ok := ipc.ConnFromContext(c); ok && sc != nil {
			drainConnMu.Lock()
			drainConn = sc
			drainConnMu.Unlock()
		}
		return map[string]any{
			"live_snapshot": journal.WireEvent{Epoch: "ep-2", TurnRunning: true},
		}, nil
	})

	ep1 := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-bridge-drain-1`}
	ep2 := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-bridge-drain-2`}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonDialer: func(_ context.Context, ep ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			if ep.Address == ep2.Address {
				go func() { _ = drainSrv2.ServeConn(ctx, sSide) }()
			} else {
				go func() { _ = drainSrv1.ServeConn(ctx, sSide) }()
			}
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	ade := sh.ADE()
	ade.OpenChatSession("sess-guard", "Guard Session")

	cli1, err := ade.AttachDrainingDaemon(ctx, ep1, []string{"sess-guard"})
	if err != nil || cli1 == nil {
		t.Fatalf("AttachDrainingDaemon #1: %v", err)
	}
	if bridgeRegCount.Load() < 1 {
		t.Fatal("expected DesktopBridge desktop.register on draining client")
	}
	subTopicsMu.Lock()
	hasTopics := subTopics["approval"] > 0 && subTopics["feed"] > 0 && subTopics["swarm"] > 0
	subTopicsMu.Unlock()
	if !hasTopics {
		t.Fatalf("expected approval/feed/swarm subscriptions on draining client, got %+v", subTopics)
	}

	cli2, err := ade.AttachDrainingDaemon(ctx, ep2, []string{"sess-guard"})
	if err != nil || cli2 == nil {
		t.Fatalf("AttachDrainingDaemon #2: %v", err)
	}
	if !cli1.Closed() {
		t.Fatal("expected superseded draining client to be closed on chained update")
	}

	drainConnMu.Lock()
	sc := drainConn
	drainConnMu.Unlock()

	compTrue := true
	if err := drainSrv2.NotifyConn(sc, rpcv1.MethodChatEvent, map[string]any{
		"session_id": "sess-guard",
		"event": journal.WireEvent{
			Epoch:       "ep-2",
			TurnRunning: false,
			Compacting:  &compTrue,
		},
	}); err != nil {
		t.Fatalf("NotifyConn compacting: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if !ade.IsSessionDraining("sess-guard") {
		t.Fatal("session must remain pinned while Compacting=true even when TurnRunning=false")
	}

	compFalse := false
	if err := drainSrv2.NotifyConn(sc, rpcv1.MethodChatEvent, map[string]any{
		"session_id": "sess-guard",
		"event": journal.WireEvent{
			Epoch:       "ep-2",
			TurnRunning: false,
			Compacting:  &compFalse,
			Items: []journal.WireItem{
				{
					ItemID:         "prompt-1",
					Kind:           journal.ItemKindApproval,
					LifecycleState: "pending",
					PayloadJSON:    `{"prompt_id":"prompt-1","title":"Approve"}`,
				},
			},
		},
	}); err != nil {
		t.Fatalf("NotifyConn pending prompt: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if !ade.IsSessionDraining("sess-guard") {
		t.Fatal("session must remain pinned while an approval prompt is pending")
	}

	if err := drainSrv2.NotifyConn(sc, rpcv1.MethodChatEvent, map[string]any{
		"session_id": "sess-guard",
		"event": map[string]any{
			"epoch":           "ep-2",
			"turn_running":    false,
			"compacting":      false,
			"pending_prompts": 1,
		},
	}); err != nil {
		t.Fatalf("NotifyConn pending_prompts count: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if !ade.IsSessionDraining("sess-guard") {
		t.Fatal("session must remain pinned while wire pending_prompts > 0 even when TurnRunning=false")
	}

	if err := drainSrv2.NotifyConn(sc, rpcv1.MethodChatEvent, map[string]any{
		"session_id": "sess-guard",
		"event": journal.WireEvent{
			Epoch:       "ep-2",
			TurnRunning: false,
			Compacting:  &compFalse,
			Items: []journal.WireItem{
				{
					ItemID:         "prompt-1",
					Kind:           journal.ItemKindApproval,
					LifecycleState: "answered",
					PayloadJSON:    `{"prompt_id":"prompt-1","status":"answered"}`,
				},
			},
		},
	}); err != nil {
		t.Fatalf("NotifyConn answered prompt: %v", err)
	}
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		if !ade.IsSessionDraining("sess-guard") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if ade.IsSessionDraining("sess-guard") {
		t.Fatal("expected session to unpin once !TurnRunning && !Compacting && pending prompts cleared")
	}
}

func TestDrainingSessionScopedRPCsAndApprovalsFanOut(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()

	var drainHitsMu sync.Mutex
	drainHits := make(map[string]int)
	recordDrain := func(method string) {
		drainHitsMu.Lock()
		drainHits[method]++
		drainHitsMu.Unlock()
	}

	drainSrv := ipc.NewServer(ipc.ServerConfig{Version: "1.0.0"})
	drainSrv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	drainSrv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	drainSrv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"live_snapshot": journal.WireEvent{Epoch: "e1", TurnRunning: true}}, nil
	})
	drainSrv.Register(rpcv1.MethodChatSessionCompact, func(_ context.Context, _ json.RawMessage) (any, error) {
		recordDrain(rpcv1.MethodChatSessionCompact)
		return map[string]any{"supported": true, "compacted": true}, nil
	})
	drainSrv.Register(rpcv1.MethodChatSessionClear, func(_ context.Context, _ json.RawMessage) (any, error) {
		recordDrain(rpcv1.MethodChatSessionClear)
		return map[string]any{"divider_item_id": "div-1"}, nil
	})
	drainSrv.Register(rpcv1.MethodChatSessionRewind, func(_ context.Context, _ json.RawMessage) (any, error) {
		recordDrain(rpcv1.MethodChatSessionRewind)
		return map[string]any{"ok": true}, nil
	})
	drainSrv.Register(rpcv1.MethodChatSwarmWatch, func(_ context.Context, _ json.RawMessage) (any, error) {
		recordDrain(rpcv1.MethodChatSwarmWatch)
		return swarmcore.Snapshot{HasSwarm: true, Revision: 1, Title: "DrainSwarm"}, nil
	})
	drainSrv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		recordDrain(rpcv1.MethodChatQueueList)
		return map[string]any{"queue_revision": "r1", "cards": []any{}}, nil
	})
	drainSrv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"busy": true}, nil
	})
	drainSrv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"prompts": []map[string]any{
				{
					"prompt_id":  "drain-p1",
					"session_id": "sess-route",
					"status":     "pending",
					"title":      "Drain Prompt",
				},
			},
		}, nil
	})
	drainSrv.Register(rpcv1.MethodChatPromptResolve, func(_ context.Context, _ json.RawMessage) (any, error) {
		recordDrain(rpcv1.MethodChatPromptResolve)
		return map[string]any{"ok": true}, nil
	})
	drainSrv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"approvals": []any{}}, nil
	})

	primarySrv := ipc.NewServer(ipc.ServerConfig{Version: "1.1.0"})
	primarySrv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	primarySrv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	primarySrv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []any{}}, nil
	})
	primarySrv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []any{}}, nil
	})
	primarySrv.Register(rpcv1.MethodApprovalList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"approvals": []any{}}, nil
	})
	primarySrv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"prompts": []map[string]any{
				{
					"prompt_id":  "primary-p1",
					"session_id": "sess-other",
					"status":     "pending",
					"title":      "Primary Prompt",
				},
			},
		}, nil
	})
	primarySrv.Register(rpcv1.MethodChatPermissionRulesList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"rules": []any{}}, nil
	})

	drainEP := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-rpc-drain`}
	primaryEP := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-rpc-primary`}

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonDialer: func(_ context.Context, ep ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			if ep.Address == drainEP.Address {
				go func() { _ = drainSrv.ServeConn(ctx, sSide) }()
			} else {
				go func() { _ = primarySrv.ServeConn(ctx, sSide) }()
			}
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	ade := sh.ADE()
	tt := ui.NewTester(sh.View, 1280, 720)
	defer tt.Close()
	tt.Frame()
	sess := ade.OpenChatSession("sess-route", "Route Session")
	if _, err := ade.ConnectDaemon(ctx, &primaryEP); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	if _, err := ade.AttachDrainingDaemon(ctx, drainEP, []string{"sess-route"}); err != nil {
		t.Fatalf("AttachDrainingDaemon: %v", err)
	}

	sh.compactChatSessionAsync(sess, "", chatui.SendPayload{})
	sh.clearChatSessionAsync(sess)
	sh.rewindChatSessionWithModeAsync(sess, "msg-1", true)
	sh.ensureSwarmWatchAsync("sess-route")

	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		drainHitsMu.Lock()
		ok := drainHits[rpcv1.MethodChatSessionCompact] > 0 &&
			drainHits[rpcv1.MethodChatSessionClear] > 0 &&
			drainHits[rpcv1.MethodChatSessionRewind] > 0 &&
			drainHits[rpcv1.MethodChatSwarmWatch] > 0 &&
			drainHits[rpcv1.MethodChatQueueList] > 0
		drainHitsMu.Unlock()
		if ok {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	drainHitsMu.Lock()
	for _, m := range []string{
		rpcv1.MethodChatSessionCompact,
		rpcv1.MethodChatSessionClear,
		rpcv1.MethodChatSessionRewind,
		rpcv1.MethodChatSwarmWatch,
		rpcv1.MethodChatQueueList,
	} {
		if drainHits[m] == 0 {
			drainHitsMu.Unlock()
			t.Fatalf("expected %s routed to draining daemon, hits=%+v", m, drainHits)
		}
	}
	drainHitsMu.Unlock()

	appState := ade.ApprovalsState()
	if err := appState.SyncFromDaemon(ctx, ade.DaemonClient()); err != nil {
		t.Fatalf("SyncFromDaemon: %v", err)
	}
	tt.Frame()
	pending := appState.Pending.Peek()
	var foundDrain, foundPrimary bool
	var drainItem approvals.RequestItem
	for _, it := range pending {
		if it.RequestID == "drain-p1" {
			foundDrain = true
			drainItem = it
		}
		if it.RequestID == "primary-p1" {
			foundPrimary = true
		}
	}
	if !foundDrain || !foundPrimary {
		t.Fatalf("expected approvals fan-out to merge primary + draining prompts, got %+v", pending)
	}
	if err := appState.ResolveDaemonRequest(ctx, ade.DaemonClient(), drainItem, "approve", "once", "op", ""); err != nil {
		t.Fatalf("ResolveDaemonRequest(drain-p1): %v", err)
	}
	drainHitsMu.Lock()
	resolvedOnDrain := drainHits[rpcv1.MethodChatPromptResolve]
	drainHitsMu.Unlock()
	if resolvedOnDrain == 0 {
		t.Fatal("expected ResolveDaemonRequest for drain-p1 to route to draining daemon")
	}
}

func TestHotSwapDirectTargetEnvRollbackAcrossMultipleVersionsAndHealthStamp(t *testing.T) {
	loadGhosttyForTest(t)

	target := sxs.ResolvedTarget{
		AppRoot:       `D:\app`,
		Version:       "1.2.0",
		TargetExe:     `D:\app\versions\1.2.0\neowarp.exe`,
		GhosttyVTPath: `D:\app\versions\1.2.0\ghostty-vt.dll`,
		ConPTYPath:    `D:\app\versions\1.2.0\conpty.dll`,
	}
	base := []string{"PATH=C:\\bin", "MYGO_GPU=0", "MYGO_D3D11_MODE=warp"}
	gotEnv := buildSwapTargetEnv(base, target, true)
	envMap := make(map[string]string, len(gotEnv))
	for _, kv := range gotEnv {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	if envMap["MYGO_GHOSTTY_VT"] != target.GhosttyVTPath ||
		envMap["NEOWARP_CONPTY_DLL"] != target.ConPTYPath ||
		envMap[EnvAppRoot] != target.AppRoot ||
		envMap[EnvActiveVersion] != target.Version {
		t.Fatalf("buildSwapTargetEnv missing target vars: %+v", envMap)
	}
	if _, hasGPU := envMap["MYGO_GPU"]; hasGPU {
		t.Fatal("stripGPUEnv=true must strip MYGO_GPU")
	}
	if _, hasD3D := envMap["MYGO_D3D11_MODE"]; hasD3D {
		t.Fatal("stripGPUEnv=true must strip MYGO_D3D11_MODE")
	}

	appRoot := t.TempDir()
	stageFakeSxSVersion(t, appRoot, "1.0.0")
	stageFakeSxSVersion(t, appRoot, "1.1.0")
	stageFakeSxSVersion(t, appRoot, "1.2.0")

	dataDir := t.TempDir()
	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     dataDir,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	hc := sh.HotUpdate()
	hc.mu.Lock()
	hc.appRoot = appRoot
	hc.activeVersion = "1.0.0"
	hc.activeExeHashed = true
	hc.activeExeHash = strings.Repeat("1", 64)
	hc.swapTimeout = 500 * time.Millisecond
	hc.visualSettleFn = func() {}
	hc.spawnChild = func(_ string, _ []string) (<-chan swapChildExit, error) {
		ch := make(chan swapChildExit, 1)
		ch <- swapChildExit{code: 1}
		close(ch)
		return ch, nil
	}
	hc.mu.Unlock()

	if avail, err := hc.CheckNow(); err != nil || !avail {
		t.Fatalf("CheckNow() = (%v, %v), want (true, nil)", avail, err)
	}
	hc.StartHotSwap()
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		if hc.IsVersionFailed("1.2.0") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	ptr, err := sxs.ReadCurrentPointer(appRoot)
	if err != nil {
		t.Fatalf("ReadCurrentPointer after multi-version rollback: %v", err)
	}
	if ptr.Version != "1.0.0" {
		t.Fatalf("expected rollback to activeVer 1.0.0 even when PreviousVersion was 1.1.0, got %q", ptr.Version)
	}

	if err := writeGUIHealthStamp(dataDir, "1.2.0", true); err != nil {
		t.Fatalf("writeGUIHealthStamp: %v", err)
	}
	rawStamp, err := os.ReadFile(filepath.Join(dataDir, "run", "gui-health.json"))
	if err != nil {
		t.Fatalf("read gui-health.json: %v", err)
	}
	var stamp guiHealthStamp
	if err := json.Unmarshal(rawStamp, &stamp); err != nil || stamp.Version != "1.2.0" || !stamp.Swapped || stamp.PID <= 0 {
		t.Fatalf("unexpected guiHealthStamp: %+v (err=%v)", stamp, err)
	}

	if n := sh.workspace.ReattachOrphanPTYSessions(context.Background()); n != 0 {
		t.Fatalf("ReattachOrphanPTYSessions() on isolated test workspace = %d, want 0", n)
	}
}

func TestHotSwapUIFidelityDeferredScrollAttachmentThumbAndPanels(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()

	pngBytes := makeTinyTestPNG(t)
	diskImg := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(diskImg, pngBytes, 0o600); err != nil {
		t.Fatalf("WriteFile png: %v", err)
	}

	srcSess := chatui.NewSessionState("sess-ui", "UI Fidelity")
	srcSess.FollowingEnd.Set(false)
	srcSess.Scroll.ScrollTo(0, 240)
	srcSess.ActiveOutlineID.Set("row-anchor")
	srcSess.Attachments.Set([]chatui.Attachment{
		{ID: "att-disk", Name: "shot.png", Path: diskImg, MimeType: "image/png", RawPNG: pngBytes},
		{ID: "att-mem", Name: "clip.png", MimeType: "image/png", RawPNG: pngBytes},
	})
	promptReq := &chatui.PromptRequest{
		ID:   "wiz-1",
		Kind: "question",
		Questions: []chatui.PromptQuestion{
			{ID: "q1", Prompt: "Step 1", Options: []chatui.PromptOption{{ID: "opt-a", Label: "A"}}},
			{ID: "q2", Prompt: "Step 2", FreeText: true},
		},
	}
	card := srcSess.PromptCardStateFor(promptReq)
	card.PickOption(0)
	card.Step(1)
	card.CustomAnswers["q2"].Set("custom answer")
	card.DeclineFeedback.Set("wait")

	chatSnap := srcSess.ExportSessionSnapshot()
	if len(chatSnap.Attachments) != 2 || len(chatSnap.Attachments[0].RawPNG) != 0 || len(chatSnap.Attachments[1].RawPNG) == 0 {
		t.Fatalf("expected disk attachment RawPNG omitted and mem attachment kept: %+v", chatSnap.Attachments)
	}
	if chatSnap.PromptDraft == nil || chatSnap.PromptDraft.StepIndex != 1 || chatSnap.PromptDraft.CustomAnswers["q2"] != "custom answer" {
		t.Fatalf("unexpected PromptDraft: %+v", chatSnap.PromptDraft)
	}

	dstSess := chatui.NewSessionState("sess-ui", "UI Fidelity")
	dstSess.ApplySessionSnapshot(chatSnap)
	restoredAtts := dstSess.Attachments.Peek()
	if len(restoredAtts) != 2 || restoredAtts[0].Thumb == nil || restoredAtts[1].Thumb == nil {
		t.Fatalf("expected Thumb decoded for both disk and inline attachments: %+v", restoredAtts)
	}
	restoredCard := dstSess.PromptCardStateFor(promptReq)
	if restoredCard.StepIndex.Peek() != 1 || restoredCard.CustomAnswers["q2"].Peek() != "custom answer" ||
		restoredCard.DeclineFeedback.Peek() != "wait" {
		t.Fatalf("PromptCardState draft not restored: step=%d q2=%q decline=%q",
			restoredCard.StepIndex.Peek(), restoredCard.CustomAnswers["q2"].Peek(), restoredCard.DeclineFeedback.Peek())
	}
	dstSess.PrependHistory([]*chatui.MessageRow{
		chatui.NewMessageRow("row-1", "t1", chatui.RoleUser, "hi", false),
		chatui.NewMessageRow("row-anchor", "t1", chatui.RoleAssistant, "hello", false),
	}, false, "")
	if dstSess.FollowingEnd.Peek() {
		t.Fatal("expected FollowingEnd=false preserved after deferred PrependHistory restore")
	}

	dock1 := boards.NewDockState()
	dock1.ImportSnapshot(boards.DockSnapshot{ViewMode: "gallery", GalleryScrollY: 180})
	dockSnap := dock1.ExportSnapshot()
	if dockSnap.GalleryScrollY != 180 {
		t.Fatalf("dock GalleryScrollY = %v, want 180", dockSnap.GalleryScrollY)
	}
	dock2 := boards.NewDockState()
	dock2.ImportSnapshot(dockSnap)
	dock2.ApplyPendingScroll()

	filesRoot := t.TempDir()
	subDir := filepath.Join(filesRoot, "src")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	previewFile := filepath.Join(subDir, "main.go")
	if err := os.WriteFile(previewFile, []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("WriteFile previewFile: %v", err)
	}

	sh1, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		TerminalDir: filesRoot,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell sh1: %v", err)
	}
	defer func() { _ = sh1.Close() }()

	sh1.findState.CaseSensitive.Set(true)
	sh1.findState.UseRegex.Set(true)
	sh1.findState.SetOpen(true)
	sh1.findState.SetQuery("needle")

	if err := sh1.OpenPreviewPath(ctx, previewFile, filesRoot); err != nil {
		t.Fatalf("OpenPreviewPath: %v", err)
	}
	sh1.wb.previewState.SetZoom(1.4)
	sh1.wb.previewState.SetWordWrap(true)

	sh1.wb.reviewState.SetViewMode(review.ViewToolClaimedEdits)
	sh1.wb.reviewState.SetWrapLines(true)
	sh1.wb.reviewState.SetDiffLayout(editor.DiffSplit)

	if err := sh1.wb.filesModel.SetRoot(ctx, filesRoot); err != nil {
		t.Fatalf("filesModel.SetRoot: %v", err)
	}
	_ = sh1.wb.filesModel.SetExpanded(ctx, "src", true)
	sh1.wb.filesModel.SetFilter("main")
	sh1.wb.filesModel.Select("src/main.go")

	sh1.settingsState.Open.Set(true)
	sh1.settingsState.Section.Set(settingsui.SectionKeybindings)
	sh1.settingsState.Search.Set("gpu")
	sh1.settingsState.KBSearch.Set("tab")

	swSt := sh1.swarmStateFor("sess-sw")
	swSt.ActiveTab.Set(swarmui.TabBoard)
	swSt.BoardQuery.Set("worker")
	swSt.BoardBriefOnly.Set(true)

	m := sh1.captureHotSwapManifest()

	sh2, err := NewShell(ShellConfig{
		AppVersion:   "1.1.0",
		DataDir:      t.TempDir(),
		TerminalDir:  filesRoot,
		ConnFactory:  pipeConnFactory,
		incomingSwap: &incomingHotSwap{manifest: m},
	})
	if err != nil {
		t.Fatalf("NewShell sh2: %v", err)
	}
	defer func() { _ = sh2.Close() }()

	if !sh2.findState.IsOpen() || sh2.findState.Query.Peek() != "needle" ||
		!sh2.findState.CaseSensitive.Peek() || !sh2.findState.UseRegex.Peek() {
		t.Fatalf("FindBar state not restored: open=%v q=%q case=%v re=%v",
			sh2.findState.IsOpen(), sh2.findState.Query.Peek(),
			sh2.findState.CaseSensitive.Peek(), sh2.findState.UseRegex.Peek())
	}
	if sh2.wb.previewState.ZoomScale() != 1.4 || !sh2.wb.previewState.WordWrap() {
		t.Fatalf("Preview state not restored: zoom=%v wrap=%v",
			sh2.wb.previewState.ZoomScale(), sh2.wb.previewState.WordWrap())
	}
	if sh2.wb.reviewState.ViewMode() != review.ViewToolClaimedEdits ||
		!sh2.wb.reviewState.WrapLines() || sh2.wb.reviewState.DiffLayout() != editor.DiffSplit {
		t.Fatalf("Review state not restored: mode=%q wrap=%v layout=%v",
			sh2.wb.reviewState.ViewMode(), sh2.wb.reviewState.WrapLines(), sh2.wb.reviewState.DiffLayout())
	}
	if sh2.wb.filesModel.FilterQuery() != "main" || sh2.wb.filesModel.SelectedPath() != "src/main.go" {
		t.Fatalf("Files state not restored: filter=%q sel=%q",
			sh2.wb.filesModel.FilterQuery(), sh2.wb.filesModel.SelectedPath())
	}
	if sh2.settingsState.Section.Peek() != settingsui.SectionKeybindings ||
		sh2.settingsState.Search.Peek() != "gpu" || sh2.settingsState.KBSearch.Peek() != "tab" {
		t.Fatalf("Settings state not restored: sec=%q search=%q kb=%q",
			sh2.settingsState.Section.Peek(), sh2.settingsState.Search.Peek(), sh2.settingsState.KBSearch.Peek())
	}
	sw2 := sh2.swarmStateIfExists("sess-sw")
	if sw2 == nil || sw2.ActiveTab.Peek() != swarmui.TabBoard || sw2.BoardQuery.Peek() != "worker" || !sw2.BoardBriefOnly.Peek() {
		t.Fatalf("Swarm state not restored: %+v", sw2)
	}
}

func TestLiveKeymapDispatchAndDiskConfigThemeHotReload(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := config.NewFileStore(dataDir)
	if err != nil {
		t.Fatalf("NewFileStore: %v", err)
	}
	initial := config.DefaultSettings()
	if err := store.Save(ctx, initial); err != nil {
		t.Fatalf("store.Save initial: %v", err)
	}

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConfigStore: store,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.waitConfigWatcher()
	sh.configWatchMu.Lock()
	sh.configWatchPeriod = 20 * time.Millisecond
	sh.configWatchDebounce = 20 * time.Millisecond
	sh.configWatchMu.Unlock()
	sh.startConfigWatcher()
	sh.waitConfigWatcherReady()

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()

	if err := sh.UpdateKeybinding(config.ActionSettings, "Ctrl+Alt+K"); err != nil {
		t.Fatalf("UpdateKeybinding: %v", err)
	}
	if sh.handleTerminalKey(ui.Cmd, ui.KeyComma) {
		t.Fatal("old default Ctrl+, must not fire after rebinding ActionSettings to Ctrl+Alt+K")
	}
	if !sh.handleTerminalKey(ui.Ctrl|ui.Alt, ui.KeyK) || !sh.SettingsActive() {
		t.Fatal("expected rebound Ctrl+Alt+K to open Settings immediately")
	}
	sh.CloseSettings()

	if err := sh.UpdateKeybinding(config.ActionSettings, "unbound"); err != nil {
		t.Fatalf("UpdateKeybinding unbound: %v", err)
	}
	if sh.handleTerminalKey(ui.Ctrl|ui.Alt, ui.KeyK) {
		t.Fatal("unbound ActionSettings must not dispatch")
	}

	themePath := filepath.Join(dataDir, "custom-theme.json")
	writeTheme := func(bgHex string) {
		raw := `{"name":"LiveCustom","background":"` + bgHex + `","foreground":"#EEEEEE","cursor":"#FFFFFF","accent":"#3399FF"}`
		if err := os.WriteFile(themePath, []byte(raw), 0o600); err != nil {
			t.Fatalf("WriteFile theme: %v", err)
		}
	}
	writeTheme("#111111")

	updated := sh.Settings()
	updated.Locale = config.LocaleZhCN
	updated.UIZoom = 125
	updated.GraphicsBackend = config.GraphicsBackendCPU
	updated.Theme = config.ThemeRef{ID: "custom", CustomPath: themePath}
	updated.Keybindings = []config.Keybinding{{Action: config.ActionSettings, Chord: "Ctrl+Alt+L"}}
	if err := store.Save(ctx, updated); err != nil {
		t.Fatalf("external store.Save: %v", err)
	}

	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if sh.Settings().Locale == config.LocaleZhCN &&
			sh.uiZoomSig.Peek() == 1.25 &&
			sh.settingsState.GraphicsChanged.Peek() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if sh.Settings().Locale != config.LocaleZhCN || sh.uiZoomSig.Peek() != 1.25 || !sh.settingsState.GraphicsChanged.Peek() {
		t.Fatalf("external settings.json did not live-reload: locale=%q zoom=%v gfxChanged=%v",
			sh.Settings().Locale, sh.uiZoomSig.Peek(), sh.settingsState.GraphicsChanged.Peek())
	}
	if !sh.handleTerminalKey(ui.Ctrl|ui.Alt, ui.KeyL) || !sh.SettingsActive() {
		t.Fatal("expected externally reloaded keybinding Ctrl+Alt+L to work immediately")
	}

	time.Sleep(30 * time.Millisecond)
	writeTheme("#223344")
	dl = time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if strings.EqualFold(sh.Tokens().Palette.Raw.Background.Hex(), "#223344") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.EqualFold(sh.Tokens().Palette.Raw.Background.Hex(), "#223344") {
		t.Fatalf("custom theme disk edit did not live-reload: bg=%q want #223344",
			sh.Tokens().Palette.Raw.Background.Hex())
	}
}

func TestDeclarativePluginDirectoryHotReloadWatcher(t *testing.T) {
	loadGhosttyForTest(t)
	ctx := context.Background()

	t.Cleanup(func() {
		_, _ = i18n.LoadOverlays("")
		termshell.SetBootstrapOverlayDir("")
	})

	dataDir := t.TempDir()
	bootDir := filepath.Join(dataDir, "bootstrap")
	localesDir := filepath.Join(dataDir, "locales")
	themesDir := filepath.Join(dataDir, "themes")
	bootOverlayDir := filepath.Join(dataDir, "plugins", "bootstrap")
	acpOverlayDir := filepath.Join(dataDir, "plugins", "acp.d")
	for _, dir := range []string{localesDir, themesDir, bootOverlayDir, acpOverlayDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", dir, err)
		}
	}

	writeFile := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile %s: %v", path, err)
		}
	}
	writeFile(filepath.Join(localesDir, "en.json"), `{"app.name":"NeoWarp Startup Locale"}`)
	writeFile(filepath.Join(themesDir, "ocean-live.json"),
		`{"name":"Ocean Live","background":"#102030","foreground":"#EEEEEE","cursor":"#FFFFFF","accent":"#3399FF"}`)
	if _, err := termshell.StageBootstrapScripts(bootDir); err != nil {
		t.Fatalf("StageBootstrapScripts: %v", err)
	}

	var (
		reloadMu      sync.Mutex
		reloadReasons []string
	)
	daemonSrv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd", Version: "1.0.0-test"})
	daemonSrv.Register(rpcv1.MethodDaemonReloadConfig, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.DaemonReloadConfigParams
		_ = json.Unmarshal(raw, &p)
		reloadMu.Lock()
		reloadReasons = append(reloadReasons, p.Reason)
		reloadMu.Unlock()
		return rpcv1.DaemonReloadConfigResult{OK: true}, nil
	})
	daemonDialer := func(dctx context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
		cSide, sSide := net.Pipe()
		go func() { _ = daemonSrv.ServeConn(dctx, sSide) }()
		return ipc.NewClient(cSide, cfg), nil
	}

	var (
		writtenBuf  bytes.Buffer
		writtenLock sync.Mutex
	)
	st := config.DefaultSettings()
	st.Locale = config.LocaleEN
	st.Theme = config.ThemeRef{ID: "ocean_live"}

	sh, err := NewShell(ShellConfig{
		DataDir:      dataDir,
		BootstrapDir: bootDir,
		Settings:     &st,
		DaemonDialer: daemonDialer,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newTestTermPipeConn(&writtenBuf, &writtenLock), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if got := sh.T(i18n.KeyAppName); got != "NeoWarp Startup Locale" {
		t.Fatalf("startup i18n overlay not loaded: got %q", got)
	}
	if len(sh.CustomThemes()) != 1 || sh.CustomThemes()[0].ID != "ocean_live" {
		t.Fatalf("startup DiscoverCustomThemes mismatch: %+v", sh.CustomThemes())
	}
	if !strings.EqualFold(sh.Tokens().Palette.Raw.Background.Hex(), "#102030") {
		t.Fatalf("startup discovered theme not applied: bg=%q", sh.Tokens().Palette.Raw.Background.Hex())
	}

	daemonEP := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: "mock-reload-daemon"}
	if _, err := sh.wb.ade.ConnectDaemon(ctx, &daemonEP); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	sh.waitConfigWatcher()
	sh.configWatchMu.Lock()
	sh.configWatchPeriod = 20 * time.Millisecond
	sh.configWatchDebounce = 20 * time.Millisecond
	sh.configWatchMu.Unlock()
	sh.startConfigWatcher()
	sh.waitConfigWatcherReady()

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()

	writeFile(filepath.Join(localesDir, "en.json"), `{"app.name":"NeoWarp Live Locale"}`)
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if sh.T(i18n.KeyAppName) == "NeoWarp Live Locale" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := sh.T(i18n.KeyAppName); got != "NeoWarp Live Locale" {
		t.Fatalf("live locale overlay did not hot-reload: got %q", got)
	}

	writeFile(filepath.Join(themesDir, "ocean-live.json"),
		`{"name":"Ocean Live","background":"#445566","foreground":"#EEEEEE","cursor":"#FFFFFF","accent":"#3399FF"}`)
	dl = time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if strings.EqualFold(sh.Tokens().Palette.Raw.Background.Hex(), "#445566") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.EqualFold(sh.Tokens().Palette.Raw.Background.Hex(), "#445566") {
		t.Fatalf("live themes dir overlay did not hot-reload: bg=%q", sh.Tokens().Palette.Raw.Background.Hex())
	}

	paneID := sh.workspace.ActivePaneID()
	if paneID == "" {
		t.Fatal("expected initial active pane")
	}
	oldVer := termshell.ScriptVersion(termcontract.ShellBash)
	sh.workspace.HandleOSC133(paneID, termcontract.OSC133Event{Kind: termcontract.OSC133PromptStart})
	sh.workspace.HandleEnv(paneID, map[string]string{
		"NEOWARP_SHELL":                 "bash",
		"NEOWARP_SHELL_INTEGRATION_VER": oldVer,
	})
	tt.Frame()
	writtenLock.Lock()
	writtenBuf.Reset()
	writtenLock.Unlock()

	writeFile(filepath.Join(bootOverlayDir, "bash.sh"), "# live bash overlay __NEOWARP_SCRIPT_VER__\necho stageb\n")
	dl = time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		writtenLock.Lock()
		wroteReload := strings.Contains(writtenBuf.String(), "NW_RELOAD\r")
		writtenLock.Unlock()
		if termshell.ScriptVersion(termcontract.ShellBash) != oldVer && wroteReload {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if termshell.ScriptVersion(termcontract.ShellBash) == oldVer {
		t.Fatalf("bootstrap overlay did not update ScriptVersion (still %q)", oldVer)
	}
	stagedBytes, err := os.ReadFile(filepath.Join(bootDir, "bash.sh"))
	if err != nil || !strings.Contains(string(stagedBytes), "echo stageb") {
		t.Fatalf("bootstrap overlay not re-staged into %s: err=%v content=%q", bootDir, err, string(stagedBytes))
	}
	writtenLock.Lock()
	writtenStr := writtenBuf.String()
	writtenLock.Unlock()
	if !strings.Contains(writtenStr, "NW_RELOAD\r") {
		t.Fatalf("expected idle shell to receive NW_RELOAD after bootstrap overlay update, got %q", writtenStr)
	}

	writeFile(filepath.Join(acpOverlayDir, "live-acp.json"),
		`{"agent":"watch-cli","command":"watch-bin","base_args":["--acp"],`+
			`"model_discovery":"session","instructions":{"strategy":"session-meta","target":"systemPrompt"}}`)
	dl = time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		reloadMu.Lock()
		n := len(reloadReasons)
		reloadMu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	reloadMu.Lock()
	reasonsCopy := append([]string(nil), reloadReasons...)
	reloadMu.Unlock()
	if len(reasonsCopy) == 0 || reasonsCopy[0] != "plugins-updated" {
		t.Fatalf("expected daemon.reload_config(plugins-updated) on plugins/acp.d write, got %+v", reasonsCopy)
	}
}

type testTermPipeConn struct {
	r       *io.PipeReader
	w       *io.PipeWriter
	outBuf  *bytes.Buffer
	outLock *sync.Mutex
	closed  atomic.Bool
}

func newTestTermPipeConn(outBuf *bytes.Buffer, outLock *sync.Mutex) *testTermPipeConn {
	r, w := io.Pipe()
	return &testTermPipeConn{r: r, w: w, outBuf: outBuf, outLock: outLock}
}

func (c *testTermPipeConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func (c *testTermPipeConn) Write(p []byte) (int, error) {
	c.outLock.Lock()
	_, _ = c.outBuf.Write(p)
	c.outLock.Unlock()
	return len(p), nil
}

func (c *testTermPipeConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		_ = c.w.Close()
		_ = c.r.Close()
	}
	return nil
}

func stageFakeSxSVersionWithProto(t *testing.T, appRoot, ver string, ptyProto, agentProto int) sxs.CurrentPointer {
	t.Helper()
	verDir := filepath.Join(appRoot, sxs.VersionsDirName, ver)
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", verDir, err)
	}
	if err := os.WriteFile(filepath.Join(verDir, sxs.DefaultTargetExe), []byte("exe-"+ver), 0o755); err != nil {
		t.Fatalf("WriteFile exe: %v", err)
	}
	if err := os.WriteFile(filepath.Join(verDir, sxs.DefaultGhosttyVTDLL), []byte("vt-"+ver), 0o644); err != nil {
		t.Fatalf("WriteFile vt: %v", err)
	}
	ptr, err := sxs.SwitchVersion(appRoot, ver, sxs.SwitchOptions{
		PTYProtocolVersion:   ptyProto,
		AgentProtocolVersion: agentProto,
	})
	if err != nil {
		t.Fatalf("SwitchVersion(%s): %v", ver, err)
	}
	return ptr
}

func TestHotUpdateWatchLoopSub50msPokeDetection(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("OS directory notifications tested on windows/linux/darwin")
	}
	loadGhosttyForTest(t)
	t.Setenv(EnvAppRoot, "")
	t.Setenv(EnvActiveVersion, "")

	appRoot := t.TempDir()
	ptr100 := stageFakeSxSVersionWithProto(t, appRoot, "1.0.0", ptyhost.ProtocolVersion, 1)

	ver110Dir := filepath.Join(appRoot, sxs.VersionsDirName, "1.1.0")
	if err := os.MkdirAll(ver110Dir, 0o755); err != nil {
		t.Fatalf("MkdirAll 1.1.0: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ver110Dir, sxs.DefaultTargetExe), []byte("exe-1.1.0"), 0o755); err != nil {
		t.Fatalf("WriteFile 1.1.0 exe: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ver110Dir, sxs.DefaultGhosttyVTDLL), []byte("vt-1.1.0"), 0o644); err != nil {
		t.Fatalf("WriteFile 1.1.0 vt: %v", err)
	}

	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	hc := sh.HotUpdate()
	hc.mu.Lock()
	hc.appRoot = appRoot
	hc.activeVersion = "1.0.0"
	hc.activeExeHashed = true
	hc.activeExeHash = ptr100.TargetExeSHA256
	hc.pollPeriod = 10 * time.Second
	hc.debouncePeriod = 300 * time.Millisecond
	hc.mu.Unlock()

	hc.Start()
	hc.mu.Lock()
	ready := hc.watchReady
	hc.mu.Unlock()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("watchLoop did not become ready")
	}

	if ok, ver := hc.UpdateAvailable(); ok {
		t.Fatalf("expected no initial update, got %q", ver)
	}

	if _, err := sxs.SwitchVersion(appRoot, "1.1.0", sxs.SwitchOptions{
		PTYProtocolVersion: ptyhost.ProtocolVersion,
	}); err != nil {
		t.Fatalf("SwitchVersion 1.1.0: %v", err)
	}
	detectStart := time.Now()
	dl := time.Now().Add(50 * time.Millisecond)
	var detected bool
	var gotVer string
	for time.Now().Before(dl) {
		detected, gotVer = hc.UpdateAvailable()
		if detected && gotVer == "1.1.0" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !detected || gotVer != "1.1.0" {
		t.Fatalf("expected sub-50ms event detection of 1.1.0 (elapsed=%v), got detected=%v ver=%q",
			time.Since(detectStart), detected, gotVer)
	}
}

func TestHotUpdateTargetPTYProtocolVersionGuard(t *testing.T) {
	loadGhosttyForTest(t)
	t.Setenv(EnvAppRoot, "")
	t.Setenv(EnvActiveVersion, "")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ep, err := ipc.NamedEndpoint(t.TempDir(), "pty-proto-guard")
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("ipc.Listen: %v", err)
	}
	srv := ptyhost.NewServer(ptyhost.ServerConfig{
		Version:      "test",
		BinaryHash:   strings.Repeat("e", 64),
		GraceTimeout: 5 * time.Second,
		IdleTimeout:  time.Minute,
	})
	defer srv.Close()
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.IPCServer().Serve(ctx, ln)
	}()
	defer func() {
		cancel()
		_ = ln.Close()
		<-srvDone
	}()

	shellCmd := []string{"/bin/sh"}
	if runtime.GOOS == "windows" {
		shellCmd = []string{"cmd.exe"}
	}
	mgr := ptyhost.NewManager(ptyhost.ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()
	sh, err := NewShell(ShellConfig{
		DataDir:         t.TempDir(),
		PTYHost:         mgr,
		TerminalCommand: shellCmd,
		TerminalDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	paneID := sh.Workspace().ActivePaneID()
	sh.Workspace().HandleOSC133(paneID, termcontract.OSC133Event{Kind: termcontract.OSC133CommandExecuted})
	hc := sh.HotUpdate()

	t.Run("legacy_omitted_zero_falls_back_to_compiled_protocol", func(t *testing.T) {
		hc.mu.Lock()
		hc.pendingTarget = &sxs.ResolvedTarget{
			Version: "2.0.0",
			Pointer: sxs.CurrentPointer{Version: "2.0.0", PTYProtocolVersion: 0},
		}
		hc.mu.Unlock()
		if active := hc.HasInterruptibleTerminalWork(); len(active) != 0 {
			t.Fatalf("legacy omitted PTYProtocolVersion=0 false-triggered guard: %+v", active)
		}
	})

	t.Run("matching_protocol_version_never_false_triggers", func(t *testing.T) {
		hc.mu.Lock()
		hc.pendingTarget = &sxs.ResolvedTarget{
			Version: "2.0.1",
			Pointer: sxs.CurrentPointer{Version: "2.0.1", PTYProtocolVersion: ptyhost.ProtocolVersion},
		}
		hc.mu.Unlock()
		if active := hc.HasInterruptibleTerminalWork(); len(active) != 0 {
			t.Fatalf("matching PTYProtocolVersion=%d false-triggered guard: %+v", ptyhost.ProtocolVersion, active)
		}
	})

	t.Run("breaking_protocol_bump_triggers_terminal_activity_guard", func(t *testing.T) {
		var spawned atomic.Bool
		hc.mu.Lock()
		hc.pendingTarget = &sxs.ResolvedTarget{
			Version: "3.0.0",
			Pointer: sxs.CurrentPointer{Version: "3.0.0", PTYProtocolVersion: ptyhost.ProtocolVersion + 1},
		}
		hc.spawnChild = func(_ string, _ []string) (<-chan swapChildExit, error) {
			spawned.Store(true)
			return nil, errors.New("must-not-spawn")
		}
		hc.mu.Unlock()

		active := hc.HasInterruptibleTerminalWork()
		if len(active) != 1 || active[0].PaneID != paneID || active[0].SurvivesHotSwap {
			t.Fatalf("expected breaking PTY protocol bump to mark pane interruptible, got %+v", active)
		}
		shellSettingsHost{Shell: sh}.ToggleHotUpdateAutoSwap()
		hc.mu.Lock()
		hc.autoSwapGrace = 0
		hc.windowFocusedFn = func() bool { return false }
		hc.mu.Unlock()
		if hc.tryAutoSwapOnUI() {
			t.Fatal("silent auto-swap must defer when target PTY protocol version breaks hosted pane compatibility")
		}
		if hc.terminalGuardOpen.Peek() {
			t.Fatal("silent auto-swap deferral on PTY protocol mismatch must not pop terminalGuardOpen")
		}
		hc.TriggerHotSwap()
		if !hc.terminalGuardOpen.Peek() {
			t.Fatal("breaking PTY protocol bump must open terminalGuardOpen")
		}
		if spawned.Load() {
			t.Fatal("breaking PTY protocol bump must not spawn v2 before confirmation")
		}
		hc.terminalGuardOpen.Set(false)
	})
}

func TestHotUpdateSilentUnfocusedAutoSwapGatingAndCircuitBreaker(t *testing.T) {
	loadGhosttyForTest(t)
	t.Setenv(EnvAppRoot, "")
	t.Setenv(EnvActiveVersion, "")

	t.Run("gating_on_setting_grace_focus_dialogs_and_terminal_work", func(t *testing.T) {
		st := config.DefaultSettings()
		st.HotUpdateAutoSwap = false
		sh, err := NewShell(ShellConfig{
			AppVersion:  "1.0.0",
			DataDir:     t.TempDir(),
			Settings:    &st,
			ConnFactory: pipeConnFactory,
		})
		if err != nil {
			t.Fatalf("NewShell: %v", err)
		}
		defer func() { _ = sh.Close() }()

		tt := ui.NewTester(sh.View, 1280, 720)
		defer tt.Close()
		tt.Frame()
		tt.SetWindowActive(false)

		nowVal := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		var spawnCount atomic.Int32
		var gotManifestFocused atomic.Bool
		gotManifestFocused.Store(true)

		hc := sh.HotUpdate()
		hc.mu.Lock()
		hc.nowFn = func() time.Time { return nowVal }
		hc.autoSwapGrace = 2 * time.Second
		hc.swapTimeout = 5 * time.Second
		hc.visualSettleFn = func() {}
		hc.closeForSwapFn = func() error { return nil }
		hc.spawnChild = func(_ string, env []string) (<-chan swapChildExit, error) {
			spawnCount.Add(1)
			var pipeAddr, token string
			for _, kv := range env {
				if v, ok := strings.CutPrefix(kv, EnvSwapPipe+"="); ok {
					pipeAddr = v
				} else if v, ok := strings.CutPrefix(kv, EnvSwapToken+"="); ok {
					token = v
				}
			}
			go func() {
				conn, derr := dialSwapEndpoint(context.Background(), pipeAddr)
				if derr != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				_ = writeSwapJSONLine(conn, swapAuthRequest{Token: token, PID: os.Getpid()})
				var envMsg swapManifestEnvelope
				if readSwapJSONLine(bufio.NewReaderSize(conn, 64<<10), &envMsg) == nil && envMsg.OK {
					gotManifestFocused.Store(envMsg.Manifest.Window.Focused)
					_ = writeSwapJSONLine(conn, swapReadyAck{OK: true, PID: os.Getpid()})
				}
			}()
			ch := make(chan swapChildExit, 1)
			ch <- swapChildExit{code: 0}
			close(ch)
			return ch, nil
		}
		hc.mu.Unlock()

		hc.setPendingTarget(&sxs.ResolvedTarget{
			Version: "1.1.0",
			Pointer: sxs.CurrentPointer{Version: "1.1.0", TargetExeSHA256: strings.Repeat("a", 64)},
		})
		nowVal = nowVal.Add(5 * time.Second)

		if hc.tryAutoSwapOnUI() {
			t.Fatal("auto-swap must not run while HotUpdateAutoSwap=false")
		}

		shellSettingsHost{Shell: sh}.ToggleHotUpdateAutoSwap()
		if !sh.Settings().HotUpdateAutoSwap {
			t.Fatal("ToggleHotUpdateAutoSwap did not persist true")
		}

		hc.setPendingTarget(&sxs.ResolvedTarget{
			Version: "1.2.0",
			Pointer: sxs.CurrentPointer{Version: "1.2.0", TargetExeSHA256: strings.Repeat("b", 64)},
		})
		if hc.tryAutoSwapOnUI() {
			t.Fatal("auto-swap must respect 2s debounce grace after version detection")
		}

		nowVal = nowVal.Add(3 * time.Second)
		tt.SetWindowActive(true)
		if hc.tryAutoSwapOnUI() {
			t.Fatal("auto-swap must not run while window is focused")
		}

		tt.SetWindowActive(false)
		hc.terminalGuardOpen.Set(true)
		if hc.tryAutoSwapOnUI() {
			t.Fatal("auto-swap must not run while terminal guard dialog is active")
		}
		hc.terminalGuardOpen.Set(false)

		hc.daemonConfirmOpen.Set(true)
		if hc.tryAutoSwapOnUI() {
			t.Fatal("auto-swap must not run while daemon confirm dialog is active")
		}
		hc.daemonConfirmOpen.Set(false)

		sh.confirmCloseOpen.Set(true)
		if hc.tryAutoSwapOnUI() {
			t.Fatal("auto-swap must not run while confirm close dialog is active")
		}
		sh.confirmCloseOpen.Set(false)

		paneID := sh.Workspace().ActivePaneID()
		sh.Workspace().HandleOSC133(paneID, termcontract.OSC133Event{Kind: termcontract.OSC133CommandExecuted})
		if hc.tryAutoSwapOnUI() {
			t.Fatal("auto-swap must defer when interruptible terminal work exists")
		}
		if hc.terminalGuardOpen.Peek() {
			t.Fatal("silent auto-swap deferral must not open terminalGuardOpen dialog")
		}

		sh.Workspace().HandleOSC133(paneID, termcontract.OSC133Event{Kind: termcontract.OSC133CommandFinished})
		if !hc.tryAutoSwapOnUI() {
			t.Fatal("expected silent auto-swap to trigger once unfocused, idle, and past grace")
		}
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) && (spawnCount.Load() == 0 || gotManifestFocused.Load()) {
			time.Sleep(10 * time.Millisecond)
		}
		if spawnCount.Load() != 1 || gotManifestFocused.Load() {
			t.Fatalf("unexpected silent swap outcome: spawns=%d focused=%v",
				spawnCount.Load(), gotManifestFocused.Load())
		}
	})

	t.Run("failure_cooldown_and_circuit_breaker_prevent_loops", func(t *testing.T) {
		if runtime.GOOS != "windows" && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
			t.Skip("OS directory notifications tested on windows/linux/darwin")
		}
		appRoot := t.TempDir()
		ptr100 := stageFakeSxSVersionWithProto(t, appRoot, "1.0.0", ptyhost.ProtocolVersion, 1)

		st := config.DefaultSettings()
		st.HotUpdateAutoSwap = true
		sh, err := NewShell(ShellConfig{
			AppVersion:  "1.0.0",
			DataDir:     t.TempDir(),
			Settings:    &st,
			ConnFactory: pipeConnFactory,
		})
		if err != nil {
			t.Fatalf("NewShell: %v", err)
		}
		defer func() { _ = sh.Close() }()

		tt := ui.NewTester(sh.View, 1280, 720)
		defer tt.Close()
		tt.Frame()

		var fakeNow atomic.Int64
		fakeNow.Store(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC).UnixNano())
		advanceClock := func(d time.Duration) {
			fakeNow.Add(int64(d))
			hc := sh.HotUpdate()
			hc.mu.Lock()
			hc.wakeAutoSwapLocked()
			hc.mu.Unlock()
		}

		var spawnCount atomic.Int32
		hc := sh.HotUpdate()
		hc.mu.Lock()
		hc.appRoot = appRoot
		hc.activeVersion = "1.0.0"
		hc.activeExeHashed = true
		hc.activeExeHash = ptr100.TargetExeSHA256
		hc.nowFn = func() time.Time { return time.Unix(0, fakeNow.Load()).UTC() }
		hc.pollPeriod = 40 * time.Millisecond
		hc.autoSwapGrace = 0
		hc.autoSwapCooldown = 10 * time.Second
		hc.autoSwapMaxFailures = 2
		hc.swapTimeout = 500 * time.Millisecond
		hc.visualSettleFn = func() {}
		hc.rollbackRunner = func(string) error { return nil }
		hc.windowFocusedFn = func() bool { return false }
		hc.spawnChild = func(_ string, _ []string) (<-chan swapChildExit, error) {
			spawnCount.Add(1)
			ch := make(chan swapChildExit, 1)
			ch <- swapChildExit{code: 1}
			close(ch)
			return ch, nil
		}
		hc.mu.Unlock()

		pendingVersion := func() string {
			hc.mu.Lock()
			defer hc.mu.Unlock()
			if hc.pendingTarget == nil {
				return ""
			}
			return hc.pendingTarget.Version
		}

		hc.Start()
		hc.mu.Lock()
		ready := hc.watchReady
		hc.mu.Unlock()
		<-ready

		stageFakeSxSVersionWithProto(t, appRoot, "1.1.0", ptyhost.ProtocolVersion, 1)
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			tt.Frame()
			if spawnCount.Load() >= 1 && hc.IsVersionFailed("1.1.0") {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if spawnCount.Load() != 1 || !hc.IsVersionFailed("1.1.0") {
			t.Fatalf("expected first failed auto-swap for 1.1.0: spawns=%d failed=%v",
				spawnCount.Load(), hc.IsVersionFailed("1.1.0"))
		}

		stageFakeSxSVersionWithProto(t, appRoot, "1.2.0", ptyhost.ProtocolVersion, 1)
		dl = time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			tt.Frame()
			if pendingVersion() == "1.2.0" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if pendingVersion() != "1.2.0" {
			t.Fatalf("expected 1.2.0 detected during cooldown, got pending=%q", pendingVersion())
		}
		cooldownWindow := time.Now().Add(90 * time.Millisecond)
		for time.Now().Before(cooldownWindow) {
			tt.Frame()
			time.Sleep(15 * time.Millisecond)
		}
		if spawnCount.Load() != 1 {
			t.Fatalf("expected failure cooldown to suppress immediate retry of 1.2.0, got spawns=%d", spawnCount.Load())
		}

		advanceClock(11 * time.Second)
		dl = time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			tt.Frame()
			if spawnCount.Load() >= 2 && hc.IsVersionFailed("1.2.0") && hc.AutoSwapCircuitOpen() {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if spawnCount.Load() != 2 || !hc.IsVersionFailed("1.2.0") || !hc.AutoSwapCircuitOpen() {
			t.Fatalf("expected circuit breaker open after 2 failures: spawns=%d failed120=%v open=%v",
				spawnCount.Load(), hc.IsVersionFailed("1.2.0"), hc.AutoSwapCircuitOpen())
		}

		stageFakeSxSVersionWithProto(t, appRoot, "1.3.0", ptyhost.ProtocolVersion, 1)
		advanceClock(10 * time.Minute)
		dl = time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			tt.Frame()
			if pendingVersion() == "1.3.0" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		quietWindow := time.Now().Add(150 * time.Millisecond)
		for time.Now().Before(quietWindow) {
			tt.Frame()
			time.Sleep(20 * time.Millisecond)
		}
		if spawnCount.Load() != 2 {
			t.Fatalf("circuit breaker failed to stop looping on 1.3.0: spawns=%d", spawnCount.Load())
		}
	})
}

func TestStaleGUIWillNotDrainNewerDaemonAndResolvesCurrentBinary(t *testing.T) {
	loadGhosttyForTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	appRoot := t.TempDir()
	daemonName := "neowarpd"
	if runtime.GOOS == "windows" {
		daemonName = "neowarpd.exe"
	}
	stageVerWithDaemon := func(ver string) sxs.CurrentPointer {
		ptr := stageFakeSxSVersionWithProto(t, appRoot, ver, ptyhost.ProtocolVersion, 1)
		dPath := filepath.Join(appRoot, sxs.VersionsDirName, ver, daemonName)
		if err := os.WriteFile(dPath, []byte("fake-daemon-"+ver), 0o755); err != nil {
			t.Fatalf("write fake daemon %s: %v", ver, err)
		}
		return ptr
	}
	ptr100 := stageVerWithDaemon("1.0.0")
	stageVerWithDaemon("1.1.0")

	resolvedBin, err := resolveDaemonBinaryWithAppRoot(appRoot)
	if err != nil {
		t.Fatalf("resolveDaemonBinaryWithAppRoot: %v", err)
	}
	wantBin := filepath.Join(appRoot, sxs.VersionsDirName, "1.1.0", daemonName)
	wantReal, _ := filepath.EvalSymlinks(wantBin)
	gotReal, _ := filepath.EvalSymlinks(resolvedBin)
	if !strings.EqualFold(gotReal, wantReal) {
		t.Fatalf("resolveDaemonBinaryWithAppRoot = %q (real=%q), want %q", resolvedBin, gotReal, wantReal)
	}

	const (
		oldHash = "1111111111111111111111111111111111111111111111111111111111111111"
		newHash = "2222222222222222222222222222222222222222222222222222222222222222"
	)
	var (
		curHash       atomic.Value
		drainCalls    atomic.Int32
		srvConnMu     sync.Mutex
		activeSrvConn net.Conn
	)
	curHash.Store(newHash)

	newSrv := func() *ipc.Server {
		s := ipc.NewServer(ipc.ServerConfig{
			ServerName: "neowarpd-stale-guard",
			BinaryHash: curHash.Load().(string),
		})
		s.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
			return rpcv1.DaemonStatusResult{BinaryHash: curHash.Load().(string)}, nil
		})
		s.Register(rpcv1.MethodDaemonDrain, func(_ context.Context, _ json.RawMessage) (any, error) {
			drainCalls.Add(1)
			curHash.Store(oldHash)
			go func() {
				time.Sleep(10 * time.Millisecond)
				srvConnMu.Lock()
				if activeSrvConn != nil {
					_ = activeSrvConn.Close()
				}
				srvConnMu.Unlock()
			}()
			return rpcv1.DaemonDrainResult{DrainedCleanly: true, WriterLockReleased: true}, nil
		})
		return s
	}

	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return newFakeDaemonProc(nil), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			srvConnMu.Lock()
			activeSrvConn = sSide
			srvConnMu.Unlock()
			srvInst := newSrv()
			go func() { _ = srvInst.ServeConn(ctx, sSide) }()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	hc := sh.HotUpdate()
	hc.mu.Lock()
	hc.appRoot = appRoot
	hc.activeVersion = "1.0.0"
	hc.activeExeHashed = true
	hc.activeExeHash = ptr100.TargetExeSHA256
	hc.stagedDaemonHash = func() (string, error) { return oldHash, nil }
	hc.mu.Unlock()

	tt := ui.NewTester(sh.View, 1280, 720)
	defer tt.Close()
	tt.Frame()

	sh.ADE().ActivateProjects()
	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-stale-gui-guard`}
	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	hc.TriggerDaemonUpgrade(true)
	quiet := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(quiet) {
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if drainCalls.Load() != 0 {
		t.Fatalf("stale 1.0.0 GUI must not drain newer 1.1.0 neowarpd, got drainCalls=%d", drainCalls.Load())
	}
	if sh.ADE().DaemonBinaryHash() != newHash {
		t.Fatalf("daemon hash unexpectedly changed to %q", sh.ADE().DaemonBinaryHash())
	}

	if _, err := sxs.SwitchVersion(appRoot, "1.0.0", sxs.SwitchOptions{}); err != nil {
		t.Fatalf("SwitchVersion back to 1.0.0: %v", err)
	}
	hc.OnDaemonHello("1.1.0", newHash)
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if drainCalls.Load() >= 1 && sh.ADE().DaemonBinaryHash() == oldHash {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if drainCalls.Load() < 1 || sh.ADE().DaemonBinaryHash() != oldHash {
		t.Fatalf("expected active release 1.0.0 to drain mismatched daemon: drains=%d hash=%q",
			drainCalls.Load(), sh.ADE().DaemonBinaryHash())
	}
}

func TestProjectsCatalogRetriesTransientDisconnectAndRecoversOnDaemonReconnect(t *testing.T) {
	loadGhosttyForTest(t)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var (
		failOnce      atomic.Bool
		failAll       atomic.Bool
		catalogCalls  atomic.Int32
		srvConnMu     sync.Mutex
		activeSrvConn net.Conn
	)
	failOnce.Store(true)

	wantSnap := rpcv1.CatalogSnapshot{
		Projects: []rpcv1.Project{
			{ID: "proj-1", DisplayName: "NeoWarp", Kind: "git"},
		},
		Workspaces: []rpcv1.Workspace{
			{ID: "ws-1", ProjectID: "proj-1", EnvID: "local", Path: `D:\dev\NeoWarp`},
		},
	}

	newSrv := func() *ipc.Server {
		s := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-projects-retry"})
		s.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodEnvList, func(_ context.Context, _ json.RawMessage) (any, error) {
			return rpcv1.EnvListResult{}, nil
		})
		s.Register(rpcv1.MethodProjectCatalog, func(_ context.Context, _ json.RawMessage) (any, error) {
			catalogCalls.Add(1)
			if failOnce.CompareAndSwap(true, false) || failAll.Load() {
				srvConnMu.Lock()
				c := activeSrvConn
				srvConnMu.Unlock()
				if c != nil {
					_ = c.Close()
				}
				return nil, ipc.ErrClientClosed
			}
			return wantSnap, nil
		})
		return s
	}

	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return newFakeDaemonProc(nil), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if failAll.Load() {
				return nil, ipc.ErrClientClosed
			}
			cSide, sSide := net.Pipe()
			srvConnMu.Lock()
			activeSrvConn = sSide
			srvConnMu.Unlock()
			srvInst := newSrv()
			go func() { _ = srvInst.ServeConn(ctx, sSide) }()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.ADE().reconnectBaseBackoff = 40 * time.Millisecond
	sh.ADE().reconnectMaxBackoff = 120 * time.Millisecond

	tt := ui.NewTester(sh.View, 1280, 720)
	defer tt.Close()
	tt.Frame()

	sh.RefreshProjectsCatalog(false)
	dl := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if len(sh.ProjectsState().Catalog.Peek().Projects) == 1 && sh.ProjectsState().Error.Peek() == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := len(sh.ProjectsState().Catalog.Peek().Projects); got != 1 {
		t.Fatalf("expected transient ipc.ErrClientClosed retry to load 1 project, got %d (err=%q calls=%d)",
			got, sh.ProjectsState().Error.Peek(), catalogCalls.Load())
	}
	if catalogCalls.Load() < 2 {
		t.Fatalf("expected at least 2 project.catalog calls across retry, got %d", catalogCalls.Load())
	}

	failAll.Store(true)
	sh.ProjectsState().SetCatalog(rpcv1.CatalogSnapshot{})
	sh.RefreshProjectsCatalog(false)
	dl = time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if strings.Contains(sh.ProjectsState().Error.Peek(), ipc.ErrClientClosed.Error()) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(sh.ProjectsState().Error.Peek(), ipc.ErrClientClosed.Error()) {
		t.Fatalf("expected exhausted retries to surface ipc: client closed, got %q", sh.ProjectsState().Error.Peek())
	}

	failAll.Store(false)
	sh.ADE().TriggerReconnectWake()
	dl = time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if len(sh.ProjectsState().Catalog.Peek().Projects) == 1 && sh.ProjectsState().Error.Peek() == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got := len(sh.ProjectsState().Catalog.Peek().Projects); got != 1 || sh.ProjectsState().Error.Peek() != "" {
		t.Fatalf("expected daemon reconnect to auto-refresh projects and clear error: projects=%d err=%q",
			got, sh.ProjectsState().Error.Peek())
	}
}

func TestHotSwapPreservesProjectTabAccentBarWithSidebarClosed(t *testing.T) {
	loadGhosttyForTest(t)

	proj := rpcv1.Project{
		ID:          "proj-neowarp",
		DisplayName: "NeoWarp",
		BadgeColor:  "#7C6BF0",
	}
	ws := rpcv1.Workspace{
		ID:          "ws-main",
		ProjectID:   proj.ID,
		EnvID:       "env-local",
		Path:        t.TempDir(),
		Branch:      "main",
		IsMain:      true,
		DisplayName: "main",
	}
	env := rpcv1.Environment{ID: "env-local", Kind: "local", Label: "Local"}
	snap := rpcv1.CatalogSnapshot{
		Environments: []rpcv1.Environment{env},
		Projects:     []rpcv1.Project{proj},
		Workspaces:   []rpcv1.Workspace{ws},
	}

	sh1, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		TerminalDir: ws.Path,
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell sh1: %v", err)
	}
	defer func() { _ = sh1.Close() }()

	sh1.ProjectsState().SetCatalog(snap)
	sh1.wb.leftSidebar.SetOpen(false)
	termTabID, err := sh1.OpenTerminalTabForWorkspace(proj, ws, env, "")
	if err != nil {
		t.Fatalf("OpenTerminalTabForWorkspace: %v", err)
	}
	chatTabID := sh1.OpenChatTabForWorkspace(proj, ws, env, "codex", "", "", "")
	if chatTabID == "" {
		t.Fatal("OpenChatTabForWorkspace returned empty tab ID")
	}

	checkAccent := func(label string, sh *Shell) {
		t.Helper()
		var gotChat, gotTerm bool
		for _, tab := range sh.titleBarTabs() {
			if tab.ID == chatTabID {
				gotChat = true
				if tab.GroupID != proj.ID || tab.GroupLabel != proj.DisplayName || tab.GroupColor != proj.BadgeColor {
					t.Fatalf("%s: chat tab group = (%q, %q, %q), want (%q, %q, %q)",
						label, tab.GroupID, tab.GroupLabel, tab.GroupColor, proj.ID, proj.DisplayName, proj.BadgeColor)
				}
			}
			if tab.GroupID == proj.ID && tab.ID != chatTabID {
				gotTerm = true
				if tab.GroupLabel != proj.DisplayName || tab.GroupColor != proj.BadgeColor {
					t.Fatalf("%s: term tab group = (%q, %q), want (%q, %q)",
						label, tab.GroupLabel, tab.GroupColor, proj.DisplayName, proj.BadgeColor)
				}
			}
		}
		if !gotChat || !gotTerm {
			t.Fatalf("%s: missing project-bound tabs (chat=%v term=%v) in %+v (origTerm=%s)",
				label, gotChat, gotTerm, sh.titleBarTabs(), termTabID)
		}
	}
	checkAccent("v1-before-swap", sh1)

	rawManifest, err := json.Marshal(sh1.captureHotSwapManifest())
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	var m HotSwapManifest
	if err := json.Unmarshal(rawManifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}

	sh2, err := NewShell(ShellConfig{
		AppVersion:   "1.1.0",
		DataDir:      t.TempDir(),
		TerminalDir:  ws.Path,
		ConnFactory:  pipeConnFactory,
		incomingSwap: &incomingHotSwap{manifest: m},
	})
	if err != nil {
		t.Fatalf("NewShell sh2: %v", err)
	}
	defer func() { _ = sh2.Close() }()

	if sh2.wb.leftSidebar.IsOpen() {
		t.Fatal("expected left sidebar to remain closed after hot-swap")
	}
	checkAccent("v2-manifest-frame1", sh2)

	tt2 := ui.NewTester(sh2.View, 1280, 720)
	defer tt2.Close()
	tt2.Frame()
	tabRect, ok := tt2.Find("NeoWarp · main")
	if !ok {
		t.Fatalf("chat tab not found in rendered title bar")
	}
	img := tt2.Image()
	purpleTopPixels := 0
	for x := int(tabRect.X) + 4; x < int(tabRect.X+tabRect.W)-4; x++ {
		c := img.RGBAAt(x, int(tabRect.Y))
		if int(c.B) > int(c.G)+60 && int(c.R) > 70 {
			purpleTopPixels++
		}
	}
	if purpleTopPixels < 20 {
		t.Fatalf("expected rendered top project accent stripe on active tab, got only %d purple pixels", purpleTopPixels)
	}

	legacyManifest := m
	legacyManifest.ProjectsCatalog = nil

	srvCtx, srvCancel := context.WithCancel(context.Background())
	defer srvCancel()
	var catalogCalls atomic.Int32
	sh3, err := NewShell(ShellConfig{
		AppVersion:   "1.1.0",
		DataDir:      t.TempDir(),
		TerminalDir:  ws.Path,
		ConnFactory:  pipeConnFactory,
		incomingSwap: &incomingHotSwap{manifest: legacyManifest},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-hotswap-projects", Version: "1.1.0"})
			srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
				return map[string]any{"ok": true}, nil
			})
			srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
				return map[string]any{"ok": true}, nil
			})
			srv.Register(rpcv1.MethodProjectCatalog, func(_ context.Context, _ json.RawMessage) (any, error) {
				catalogCalls.Add(1)
				return snap, nil
			})
			srv.Register(rpcv1.MethodEnvList, func(_ context.Context, _ json.RawMessage) (any, error) {
				return rpcv1.EnvListResult{Environments: snap.Environments}, nil
			})
			cSide, sSide := net.Pipe()
			go func() { _ = srv.ServeConn(srvCtx, sSide) }()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell sh3: %v", err)
	}
	defer func() { _ = sh3.Close() }()

	tt3 := ui.NewTester(sh3.View, 1280, 720)
	defer tt3.Close()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		tt3.Frame()
		if len(sh3.ProjectsState().Catalog.Peek().Projects) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if catalogCalls.Load() == 0 {
		t.Fatal("expected legacy hot-swap with project-bound tabs to refresh project.catalog automatically")
	}
	checkAccent("v2-legacy-daemon-heal", sh3)
}

func TestDesktopShellStartupIdleAndReclamationOptimizations(t *testing.T) {
	loadGhosttyForTest(t)

	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, "app.go"), []byte("package app\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	gitSvc := &statsScriptedGitService{
		status: wscontract.RepoStatus{
			Branch:  "main",
			Entries: []wscontract.StatusEntry{{Path: "app.go", Worktree: 'M'}},
		},
		stats: wsgit.WorktreeDiffStats{Files: 1, Additions: 4, Deletions: 1},
		diffs: []wscontract.FileDiff{{
			Path:      "app.go",
			Additions: 4,
			Deletions: 1,
			Patch:     "--- a/app.go\n+++ b/app.go\n@@ -1 +1 @@\n-old\n+new\n",
		}},
	}
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		GitService:  gitSvc,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if sh.editorState != nil || sh.diffState != nil {
		t.Fatal("expected editorState and diffState lazily nil until accessed")
	}
	if !sh.wb.filesModel.HasPendingRoot() {
		t.Fatal("expected filesModel root deferred while left sidebar starts closed")
	}
	sh.wb.gitPollMu.Lock()
	bgPollerActive := sh.wb.gitPollCancel != nil
	sh.wb.gitPollMu.Unlock()
	if bgPollerActive {
		t.Fatal("expected no blind background git poller when Diff sidebar is closed")
	}

	sh.ToggleGitReview()
	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()
	if !waitUntilFrame(tt, 2*time.Second, func() bool {
		return len(sh.ReviewState().WorktreeCards()) == 1
	}) {
		t.Fatal("expected Diff sidebar open to populate worktree cards")
	}

	sh.SetRightSidebarOpen(false)
	tt.Frame()
	if len(sh.ReviewState().WorktreeCards()) != 0 {
		t.Fatalf("closing right sidebar retained %d review cards, want 0", len(sh.ReviewState().WorktreeCards()))
	}
	if filesCnt, add, del := sh.ReviewState().WorktreeSummary(); filesCnt != 1 || add != 4 || del != 1 {
		t.Fatalf("closing right sidebar lost badge summary = (%d,%d,%d), want (1,4,1)", filesCnt, add, del)
	}

	sh.OpenLeftPane(LeftFiles)
	tt.Frame()
	if sh.wb.filesModel.HasPendingRoot() || len(sh.wb.filesModel.VisibleRows()) == 0 {
		t.Fatalf("opening LeftFiles must materialize deferred root: pending=%v rows=%d",
			sh.wb.filesModel.HasPendingRoot(), len(sh.wb.filesModel.VisibleRows()))
	}

	var fileReads atomic.Int32
	sh.stopFilesAutoRefresh()
	sh.wb.filesModel.SetHost(sh.wb.host, sh.wb.mapper, files.DirReaderFunc(func(_ context.Context, _ string) ([]files.DirEntry, error) {
		fileReads.Add(1)
		return []files.DirEntry{{Name: "app.go"}}, nil
	}))
	if err := sh.wb.filesModel.SetRoot(context.Background(), wsDir); err != nil {
		t.Fatalf("filesModel.SetRoot: %v", err)
	}
	sh.wb.filesPollInterval = 25 * time.Millisecond
	sh.syncFilesAutoRefresh()
	if !waitUntilFrame(tt, 2*time.Second, func() bool { return fileReads.Load() >= 2 }) {
		t.Fatalf("files poller did not run while active: reads=%d", fileReads.Load())
	}
	sh.postWindowPausedUI(true)
	tt.Frame()
	time.Sleep(40 * time.Millisecond)
	pausedReads := fileReads.Load()
	time.Sleep(80 * time.Millisecond)
	if got := fileReads.Load(); got != pausedReads {
		t.Fatalf("files poller ran while windowPausedAtomic=true: before=%d after=%d", pausedReads, got)
	}
	sh.postWindowPausedUI(false)

	if sh.EditorState() == nil || sh.DiffState() == nil {
		t.Fatal("lazy EditorState/DiffState accessors must initialize on demand")
	}

	appRoot := t.TempDir()
	stageFakeSxSVersionWithProto(t, appRoot, "2.0.0", ptyhost.ProtocolVersion, 1)
	hc := sh.HotUpdate()
	hc.mu.Lock()
	hc.appRoot = appRoot
	hc.activeVersion = "1.0.0"
	hc.activeExeHashed = false
	hc.activeExeHash = ""
	hc.activeExePath = ""
	hc.mu.Unlock()
	avail, checkErr := hc.CheckNow()
	if checkErr != nil || !avail {
		t.Fatalf("CheckNow(2.0.0) = (%v, %v), want (true, nil)", avail, checkErr)
	}
	hc.mu.Lock()
	hashedOnVersionDiff := hc.activeExeHashed
	hc.mu.Unlock()
	if hashedOnVersionDiff {
		t.Fatal("CheckNow must not hash running exe when current.json version differs from activeVersion")
	}
}

func TestHotSwapManifestPreservesBotsListAndCollapsedState(t *testing.T) {
	sh1, err := NewShell(ShellConfig{
		AppVersion: "1.0.0",
		DataDir:    t.TempDir(),
		Settings:   &config.Settings{BotsEnabled: true},
	})
	if err != nil {
		t.Fatalf("NewShell sh1: %v", err)
	}
	t.Cleanup(func() { _ = sh1.Close() })

	mod1 := sh1.ensureBotsModule()
	if mod1 == nil {
		t.Fatal("expected sh1 bots module")
	}
	mod1.State.Bots.Set([]botsui.BotSummary{
		{
			ID: "bot-exp", Slug: "bot", Name: "Exp Monitor", Agent: "agy",
			Chats: []botsui.BotChatNode{
				{ID: "default", Title: "Main chat", IsDefault: true},
				{ID: "ch-feishu", Title: "Channel feishu"},
			},
		},
		{ID: "bot-test", Slug: "test", Name: "Test Bot", Agent: "agy", Paused: true},
	})
	mod1.State.SelectedBotID.Set("bot-exp")
	mod1.State.CollapsedBots.Set("bot-test", true)

	raw, err := json.Marshal(sh1.captureHotSwapManifest())
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	var m HotSwapManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}

	sh2, err := NewShell(ShellConfig{
		AppVersion: "1.1.0",
		DataDir:    t.TempDir(),
		Settings:   &config.Settings{BotsEnabled: true},
	})
	if err != nil {
		t.Fatalf("NewShell sh2: %v", err)
	}
	t.Cleanup(func() { _ = sh2.Close() })

	sh2.applyHotSwapManifest(context.Background(), m)

	mod2 := sh2.wb.ade.BotsModule()
	if mod2 == nil {
		t.Fatal("expected sh2 bots module restored synchronously")
	}
	got := mod2.State.Bots.Peek()
	if len(got) != 2 || got[0].ID != "bot-exp" || len(got[0].Chats) != 2 || got[1].ID != "bot-test" {
		t.Fatalf("restored Bots = %+v, want 2 bots with chats", got)
	}
	if mod2.State.SelectedBotID.Peek() != "bot-exp" {
		t.Fatalf("SelectedBotID = %q, want bot-exp", mod2.State.SelectedBotID.Peek())
	}
	if !mod2.State.CollapsedBots.Has("bot-test") || mod2.State.CollapsedBots.Has("bot-exp") {
		t.Fatal("CollapsedBots state not preserved across hot-swap")
	}
}

func TestHotSwapManifestRestoresFactoryMainTabAndMigratesLegacySplit(t *testing.T) {
	t.Setenv(EnvAppRoot, "")
	t.Setenv(EnvActiveVersion, "")

	mkSettings := func() *config.Settings {
		cfg := config.DefaultSettings()
		cfg.FactoryPlugin.Enabled = true
		return &cfg
	}
	sh1, err := NewShell(ShellConfig{
		AppVersion: "1.0.0",
		DataDir:    t.TempDir(),
		Settings:   mkSettings(),
	})
	if err != nil {
		t.Fatalf("NewShell sh1: %v", err)
	}
	t.Cleanup(func() { _ = sh1.Close() })

	sh1.OpenFactoryPane("fac-main")
	raw, err := json.Marshal(sh1.captureHotSwapManifest())
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	var m HotSwapManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if !m.FactoryTabOpen || !m.FactoryTabActive || m.FactorySelectedID != "fac-main" {
		t.Fatalf("manifest factory fields = open:%v active:%v id:%q",
			m.FactoryTabOpen, m.FactoryTabActive, m.FactorySelectedID)
	}

	sh2, err := NewShell(ShellConfig{
		AppVersion: "1.1.0",
		DataDir:    t.TempDir(),
		Settings:   mkSettings(),
	})
	if err != nil {
		t.Fatalf("NewShell sh2: %v", err)
	}
	t.Cleanup(func() { _ = sh2.Close() })
	sh2.applyHotSwapManifest(context.Background(), m)
	if !sh2.FactoryTabOpen() || !sh2.FactoryTabActive() || sh2.Mode() == ModeSplit || sh2.Inspector() == PaneFactory {
		t.Fatalf("restored factory main tab mismatch: open=%v active=%v mode=%q insp=%q",
			sh2.FactoryTabOpen(), sh2.FactoryTabActive(), sh2.Mode(), sh2.Inspector())
	}
	if got := sh2.FactoryState().SelectedFactoryID.Peek(); got != "fac-main" {
		t.Fatalf("restored SelectedFactoryID = %q, want fac-main", got)
	}

	sh3, err := NewShell(ShellConfig{
		AppVersion: "1.1.0",
		DataDir:    t.TempDir(),
		Settings:   mkSettings(),
	})
	if err != nil {
		t.Fatalf("NewShell sh3: %v", err)
	}
	t.Cleanup(func() { _ = sh3.Close() })
	sh3.applyHotSwapManifest(context.Background(), HotSwapManifest{
		SchemaVersion: 1,
		ViewMode:      ModeSplit,
		InspectorPane: PaneFactory,
	})
	if !sh3.FactoryTabOpen() || !sh3.FactoryTabActive() || sh3.Mode() == ModeSplit || sh3.Inspector() == PaneFactory {
		t.Fatalf("legacy PaneFactory migration failed: open=%v active=%v mode=%q insp=%q",
			sh3.FactoryTabOpen(), sh3.FactoryTabActive(), sh3.Mode(), sh3.Inspector())
	}
}

func TestDesktopBridgeHotSwapTriggerAndSchedule(t *testing.T) {
	appRoot := t.TempDir()
	stageFakeSxSVersionWithProto(t, appRoot, "1.0.0", ptyhost.ProtocolVersion, 1)

	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	t.Cleanup(func() { _ = sh.Close() })

	hc := sh.HotUpdate()
	var spawnCalls atomic.Int32
	spawnedCh := make(chan struct{}, 2)
	hc.mu.Lock()
	hc.appRoot = appRoot
	hc.activeVersion = "1.0.0"
	hc.activeExeHashed = true
	hc.activeExePath = ""
	hc.activeExeHash = ""
	hc.swapTimeout = 500 * time.Millisecond
	hc.visualSettleFn = func() {}
	hc.closeForSwapFn = func() error { return nil }
	hc.spawnChild = func(_ string, env []string) (<-chan swapChildExit, error) {
		spawnCalls.Add(1)
		select {
		case spawnedCh <- struct{}{}:
		default:
		}
		var pipeAddr, token string
		for _, entry := range env {
			if k, v, ok := strings.Cut(entry, "="); ok {
				switch k {
				case EnvSwapPipe:
					pipeAddr = v
				case EnvSwapToken:
					token = v
				}
			}
		}
		go func() {
			cli, err := dialSwapEndpoint(context.Background(), pipeAddr)
			if err != nil {
				return
			}
			defer func() { _ = cli.Close() }()
			_ = writeSwapJSONLine(cli, swapAuthRequest{Token: token, PID: os.Getpid()})
			reader := bufio.NewReader(cli)
			var envl swapManifestEnvelope
			_ = readSwapJSONLine(reader, &envl)
			_ = writeSwapJSONLine(cli, swapReadyAck{OK: true})
		}()
		ch := make(chan swapChildExit)
		return ch, nil
	}
	hc.mu.Unlock()

	tt := ui.NewTester(sh.View, 1280, 760)
	t.Cleanup(tt.Close)
	tt.Frame()

	callHotSwap := func(raw string) rpcv1.DesktopHotSwapResult {
		t.Helper()
		type resp struct {
			val any
			err error
		}
		ch := make(chan resp, 1)
		go func() {
			v, err := sh.bridge.handleRequest(context.Background(), rpcv1.MethodDesktopHotSwap, json.RawMessage(raw))
			ch <- resp{val: v, err: err}
		}()
		var out resp
		if !waitUntilFrame(tt, 3*time.Second, func() bool {
			select {
			case out = <-ch:
				return true
			default:
				return false
			}
		}) {
			t.Fatalf("timed out waiting for handleRequest(%s)", raw)
		}
		if out.err != nil {
			t.Fatalf("handleRequest(%s): %v", raw, out.err)
		}
		return out.val.(rpcv1.DesktopHotSwapResult)
	}

	curRes := callHotSwap(`{}`)
	if !curRes.OK || !curRes.AlreadyCurrent || curRes.Triggered {
		t.Fatalf("already current result = %+v", curRes)
	}

	stageFakeSxSVersionWithProto(t, appRoot, "2.0.0", ptyhost.ProtocolVersion, 1)
	schedRes := callHotSwap(`{"delay_ms":40}`)
	if !schedRes.OK || !schedRes.Triggered || !schedRes.Scheduled || schedRes.TargetVersion != "2.0.0" {
		t.Fatalf("scheduled result = %+v", schedRes)
	}

	dupRes := callHotSwap(`{}`)
	if !dupRes.OK || !dupRes.InFlight {
		t.Fatalf("duplicate result = %+v, want in_flight=true", dupRes)
	}

	if !waitUntilFrame(tt, 3*time.Second, func() bool {
		select {
		case <-spawnedCh:
			return true
		default:
			return spawnCalls.Load() > 0
		}
	}) {
		t.Fatal("timed out waiting for scheduled hot-swap to spawn child")
	}
	if got := spawnCalls.Load(); got != 1 {
		t.Fatalf("spawnCalls = %d, want 1", got)
	}
}

func TestHotSwapAndReconnectPreserveCompactingStartTimestamp(t *testing.T) {
	origStart := time.Now().UTC().Add(-35 * time.Second).Truncate(time.Millisecond)
	origStartWire := journal.FormatTime(origStart)

	sessV1 := chatui.NewSessionState("sess-cmp-swap", "Compact Swap")
	sessV1.SetCompactingWithStart(true, origStart)
	snap := sessV1.ExportSessionSnapshot()

	sessV2 := chatui.NewSessionState("sess-cmp-swap", "Compact Swap")
	sessV2.ApplySessionSnapshot(snap)
	if !sessV2.Compacting.Peek() || !sessV2.CompactingStartedAt.Peek().Equal(origStart) {
		t.Fatalf("v2 handoff snapshot lost compacting start: active=%v got=%v want=%v",
			sessV2.Compacting.Peek(), sessV2.CompactingStartedAt.Peek(), origStart)
	}

	compTrue := true
	applyPreparedWireEventUI(sessV2, preparedWireEvent{
		ev: journal.WireEvent{
			Type:       journal.WireEventSnapshot,
			Compacting: &compTrue,
		},
	})
	if !sessV2.Compacting.Peek() || !sessV2.CompactingStartedAt.Peek().Equal(origStart) {
		t.Fatalf("wire snapshot without timestamp reset compacting start: got=%v want=%v",
			sessV2.CompactingStartedAt.Peek(), origStart)
	}

	sessFresh := chatui.NewSessionState("sess-cmp-fresh", "Compact Fresh")
	applyPreparedWireEventUI(sessFresh, preparedWireEvent{
		ev: journal.WireEvent{
			Type:                journal.WireEventSnapshot,
			Compacting:          &compTrue,
			CompactingStartedAt: origStartWire,
		},
	})
	if !sessFresh.Compacting.Peek() || !sessFresh.CompactingStartedAt.Peek().Equal(origStart) {
		t.Fatalf("fresh reconnect did not adopt daemon compacting start: active=%v got=%v want=%v",
			sessFresh.Compacting.Peek(), sessFresh.CompactingStartedAt.Peek(), origStart)
	}

	ctx := context.Background()
	srv := ipc.NewServer(ipc.ServerConfig{})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"has_more_before": false, "items": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatPromptList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"prompts": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatQueueList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"queue_revision": "1", "cards": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatSessionGet, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.SessionID == "sess-rehydrate-active" {
			return map[string]any{
				"session":               map[string]any{"id": p.SessionID, "provider_kind": "agy"},
				"state":                 map[string]any{},
				"busy":                  true,
				"compacting":            true,
				"compacting_started_at": origStartWire,
			}, nil
		}
		return map[string]any{
			"session":    map[string]any{"id": p.SessionID, "provider_kind": "agy"},
			"state":      map[string]any{},
			"busy":       false,
			"compacting": false,
		}, nil
	})

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: t.TempDir(),
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(ctx, c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-cmp-rehydrate"}
	if _, err := ade.ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	sh := &Shell{wb: &workbench{ade: ade}}

	activeSess := chatui.NewSessionState("sess-rehydrate-active", "Active")
	sh.hydrateChatHistoryForBotWithTailAsync(activeSess, "", 0)
	sh.flushPendingChatUI(activeSess)
	if !activeSess.Compacting.Peek() || !activeSess.CompactingStartedAt.Peek().Equal(origStart) {
		t.Fatalf("rehydrate active compacting mismatch: active=%v got=%v want=%v",
			activeSess.Compacting.Peek(), activeSess.CompactingStartedAt.Peek(), origStart)
	}

	finishedSess := chatui.NewSessionState("sess-rehydrate-done", "Done")
	finishedSess.SetCompactingWithStart(true, origStart)
	sh.hydrateChatHistoryForBotWithTailAsync(finishedSess, "", 0)
	sh.flushPendingChatUI(finishedSess)
	if finishedSess.Compacting.Peek() || !finishedSess.CompactingStartedAt.Peek().IsZero() {
		t.Fatalf("rehydrate must clear compacting finished during swap: active=%v started=%v",
			finishedSess.Compacting.Peek(), finishedSess.CompactingStartedAt.Peek())
	}
}

func TestHandoffDaemonFastDetachPreservesRunningToolsWithoutFalseInterrupt(t *testing.T) {
	loadGhosttyForTest(t)
	t.Setenv(EnvAppRoot, "")
	t.Setenv(EnvActiveVersion, "")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	oldHash := strings.Repeat("1", 64)
	newHash := strings.Repeat("2", 64)
	var (
		phase          atomic.Int32
		srvConnMu      sync.Mutex
		activeSrvConn  net.Conn
		v2LiveReplayed atomic.Bool
	)
	phase.Store(1)
	v2SubEntered := make(chan struct{}, 1)
	releaseV2Sub := make(chan struct{})

	newSrv := func(ver int32) *ipc.Server {
		hash := oldHash
		if ver >= 2 {
			hash = newHash
		}
		s := ipc.NewServer(ipc.ServerConfig{
			ServerName: "neowarpd-fast-detach",
			BinaryHash: hash,
			Features:   []string{"side-by-side-handoff"},
		})
		s.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})
		s.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
			return rpcv1.DaemonStatusResult{BinaryHash: hash, ActiveChatTurns: 1}, nil
		})
		s.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
			if ver >= 2 {
				select {
				case v2SubEntered <- struct{}{}:
				default:
				}
				select {
				case <-releaseV2Sub:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				v2LiveReplayed.Store(true)
			}
			return map[string]any{
				"ok": true,
				"live_snapshot": journal.WireEvent{
					Type:        journal.WireEventSnapshot,
					TurnRunning: true,
					Items: []journal.WireItem{{
						ItemID:         "call-wf-fast",
						Kind:           journal.ItemKindToolCall,
						Role:           "tool",
						TurnItemID:     "turn-fast-1",
						LifecycleState: "running",
						ToolName:       "run_workflow",
						RawInput:       json.RawMessage(`{"Description":"Delphi Idea-Spark"}`),
					}},
				},
			}, nil
		})
		s.Register(rpcv1.MethodDaemonDrain, func(_ context.Context, _ json.RawMessage) (any, error) {
			phase.Store(2)
			go func() {
				time.Sleep(10 * time.Millisecond)
				srvConnMu.Lock()
				if activeSrvConn != nil {
					_ = activeSrvConn.Close()
				}
				srvConnMu.Unlock()
			}()
			return rpcv1.DaemonDrainResult{DrainedCleanly: true, WriterLockReleased: true}, nil
		})
		return s
	}

	sh, err := NewShell(ShellConfig{
		AppVersion:  "1.0.0",
		DataDir:     t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return newFakeDaemonProc(nil), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			srvConnMu.Lock()
			activeSrvConn = sSide
			srvConnMu.Unlock()
			srvInst := newSrv(phase.Load())
			go func() { _ = srvInst.ServeConn(ctx, sSide) }()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	ade := sh.ADE()
	ade.ActivateProjects()
	sess := ade.OpenChatSession("sess-fast-detach", "FastDetach")
	runRow := chatui.NewMessageRow("call-wf-fast", "turn-fast-1", chatui.RoleTool, "", true)
	runRow.SetTools([]chatui.ToolBlock{{
		ID:      "call-wf-fast",
		Name:    "run_workflow",
		Summary: "Delphi Idea-Spark",
		Status:  chatui.ToolStatusRunning,
	}})
	sess.AppendRow(runRow)
	sess.Busy.Set(true)

	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-fast-detach-handoff`}
	if _, err := ade.ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	hc := sh.HotUpdate()
	hc.mu.Lock()
	hc.stagedDaemonHash = func() (string, error) { return newHash, nil }
	hc.mu.Unlock()

	if !hc.handoffAndUpgradeDaemon() {
		t.Fatal("expected handoffAndUpgradeDaemon to succeed on fast-detach DrainedCleanly path")
	}
	select {
	case <-v2SubEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("expected v2 daemon resubscribe after fast-detach handoff")
	}
	sh.flushPendingChatUI(sess)
	if !sess.Busy.Peek() || !runRow.Streaming.Peek() || !runRow.CompletedAt.IsZero() ||
		runRow.Tools.Peek()[0].Status != chatui.ToolStatusRunning {
		t.Fatalf("fast-detach handoff falsely interrupted running tool before v2 snapshot: busy=%v stream=%v completed=%v tools=%+v",
			sess.Busy.Peek(), runRow.Streaming.Peek(), runRow.CompletedAt, runRow.Tools.Peek())
	}
	close(releaseV2Sub)
	dl := time.Now().Add(3 * time.Second)
	for time.Now().Before(dl) && !v2LiveReplayed.Load() {
		time.Sleep(15 * time.Millisecond)
	}
	if !v2LiveReplayed.Load() {
		t.Fatal("expected v2 daemon resubscribe snapshot after fast-detach handoff")
	}
	sh.flushPendingChatUI(sess)
	if !sess.Busy.Peek() {
		t.Fatal("session Busy must stay true across fast-detach daemon handoff")
	}
	gotTools := runRow.Tools.Peek()
	if len(gotTools) != 1 || gotTools[0].Status != chatui.ToolStatusRunning {
		t.Fatalf("running workflow tool must not flip to interrupted during fast-detach handoff: %+v", gotTools)
	}
	if !runRow.Streaming.Peek() || !runRow.CompletedAt.IsZero() {
		t.Fatalf("running workflow row must stay streaming with zero CompletedAt: stream=%v completedAt=%v",
			runRow.Streaming.Peek(), runRow.CompletedAt)
	}

	endFail := ade.BeginDaemonHandoff()
	srvConnMu.Lock()
	if activeSrvConn != nil {
		_ = activeSrvConn.Close()
	}
	srvConnMu.Unlock()
	discDL := time.Now().Add(2 * time.Second)
	for time.Now().Before(discDL) && ade.DaemonConnected() {
		time.Sleep(10 * time.Millisecond)
	}
	sh.flushPendingChatUI(sess)
	if !sess.Busy.Peek() || runRow.Tools.Peek()[0].Status != chatui.ToolStatusRunning {
		t.Fatal("disconnect while handoff is active must defer settlement until handoff ends")
	}
	endFail(false)
	sh.flushPendingChatUI(sess)
	if sess.Busy.Peek() || runRow.Tools.Peek()[0].Status != chatui.ToolStatusInterrupted {
		t.Fatalf("failed handoff after disconnect must settle session as interrupted: busy=%v tools=%+v",
			sess.Busy.Peek(), runRow.Tools.Peek())
	}
}
