package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/sxs"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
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
func (f *fakeSwapTargetWindow) Show()         { f.visible = true; f.showCalls++ }
func (f *fakeSwapTargetWindow) ShowInactive() { f.visible = true; f.showInact++ }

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
