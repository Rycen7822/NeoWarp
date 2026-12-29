package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/core/chat/termback"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/desktop/approvals"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
)

func TestNoHardcodedRGBOrWebViewInADEHost(t *testing.T) {
	hexRe := regexp.MustCompile(`#[0-9A-Fa-f]{3,8}\b`)
	for _, filename := range []string{"ade_host.go", "ade_daemon.go"} {
		data, err := os.ReadFile(filename)
		if err != nil {
			t.Fatalf("read %s: %v", filename, err)
		}
		src := string(data)
		if m := hexRe.FindString(src); m != "" {
			t.Fatalf("%s contains hardcoded hex color literal %q", filename, m)
		}
		for _, forbidden := range []string{".Hex(", "s.RGB(", "style.RGB(", "s.RGBA(", "style.RGBA(", "theme.RGB("} {
			if strings.Contains(src, forbidden) {
				t.Fatalf("%s contains forbidden color constructor %q", filename, forbidden)
			}
		}

		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filename, data, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", filename, err)
		}
		for _, imp := range file.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(strings.ToLower(p), "webview") || strings.Contains(strings.ToLower(p), "webkit") {
				t.Fatalf("%s imports forbidden webview package %q", filename, p)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if sel.Sel.Name == "WebView" || sel.Sel.Name == "NewWebView" {
					t.Fatalf("%s references forbidden selector .%s", filename, sel.Sel.Name)
				}
			}
			return true
		})
	}
}

func TestBasicTerminalStartupZeroOverhead(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	wsDir := t.TempDir()

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()
	assertReactiveClean(t, tt)

	ade := sh.ADE()
	if ade == nil {
		t.Fatal("Shell.ADE() returned nil")
	}

	diag := sh.ADEDiagnostics()
	if !diag.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true in basic terminal mode, got %+v", diag)
	}
	if diag.OptionalProcesses != 0 {
		t.Fatalf("expected 0 optional procs at startup, got optional=%d", diag.OptionalProcesses)
	}
	if diag.ActiveTimers != 0 {
		t.Fatalf("expected ActiveTimers=0, got timers=%d", diag.ActiveTimers)
	}
	if diag.SQLiteConnections != 0 || diag.PythonKernels != 0 ||
		diag.BrowserWorkers != 0 {
		t.Fatalf("expected zero heavy subsystems in basic mode, got %+v", diag)
	}
	if diag.DaemonConnected || ade.DaemonClient() != nil {
		t.Fatal("Daemon IPC client must remain nil/disconnected in basic terminal mode")
	}
	if diag.DeclarativeStreams != 0 {
		t.Fatalf("DeclarativeStreams = %d, want 0", diag.DeclarativeStreams)
	}
}

func TestADEHostLiveOnDemandActivationAndTeardown(t *testing.T) {
	loadGhosttyForTest(t)

	ctx := context.Background()
	dataDir := t.TempDir()
	wsDir := t.TempDir()

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeSplit,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	ade := sh.ADE()
	tt := ui.NewTester(sh.View, 1440, 860)
	tt.Frame()

	if d := sh.ADEDiagnostics(); !d.BasicModeClean || d.OptionalProcesses != 0 {
		t.Fatalf("expected clean baseline before activation, got %+v", d)
	}

	dh := sh.OpenDeclarativePane()
	if dh.Registry().ChartRenderer() == nil {
		t.Fatal("DeclarativeHost must register the P4 native ChartRenderer hook")
	}
	chartPayload, err := json.Marshal(viewsv1.ChartSpec{
		Type:  viewsv1.ChartLine,
		Title: "Training Loss vs Step",
		XAxis: viewsv1.AxisSpec{Label: "Step"},
		YAxis: viewsv1.AxisSpec{Label: "Loss", Unit: "nats"},
		Series: []viewsv1.ChartSeries{{
			Name:  "run-001",
			RunID: "run-001",
			Points: []viewsv1.ChartPoint{
				{X: 0, Y: 2.4},
				{X: 100, Y: 1.3},
				{X: 200, Y: 0.72},
			},
		}},
	})
	if err != nil {
		t.Fatalf("marshal ChartSpec: %v", err)
	}
	if err := dh.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "ade-chart-1",
		Kind:       viewsv1.KindChart,
		Title:      "Metrics Chart",
		Revision:   1,
		Payload:    chartPayload,
	}); err != nil {
		t.Fatalf("ApplyEnvelope(KindChart): %v", err)
	}
	tt.Frame()
	if dh.NativeChartRenderCount() == 0 {
		t.Fatal("expected P4 native chart renderer hook to render inside DeclarativeHost")
	}
	layout, layoutErr := dh.ChartState().Layout()
	if layoutErr != nil {
		t.Fatalf("native ChartState.Layout error: %v", layoutErr)
	}
	if len(layout.Lines) != 1 || len(layout.HitTargets) != 3 {
		t.Fatalf("unexpected P4 chart layout: lines=%d hitTargets=%d", len(layout.Lines), len(layout.HitTargets))
	}

	mdPayload, _ := json.Marshal(viewsv1.MarkdownSpec{
		Content:  "# Live Report\n",
		StreamID: "stream-ade-1",
	})
	if err := dh.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "ade-md-1",
		Kind:       viewsv1.KindMarkdown,
		Title:      "Streaming Report",
		Revision:   1,
		Payload:    mdPayload,
	}); err != nil {
		t.Fatalf("ApplyEnvelope(KindMarkdown): %v", err)
	}
	if err := dh.AppendStreamChunk(viewsv1.StreamChunk{
		StreamID: "stream-ade-1",
		Kind:     viewsv1.StreamKindMarkdown,
		ChunkSeq: 0,
		Data:     "Incremental token output.\n",
	}); err != nil {
		t.Fatalf("AppendStreamChunk: %v", err)
	}
	tt.Frame()
	if d := sh.ADEDiagnostics(); d.DeclarativeStreams != 1 {
		t.Fatalf("DeclarativeStreams = %d, want 1", d.DeclarativeStreams)
	}

	eng, err := ade.PolicyEngine()
	if err != nil {
		t.Fatalf("PolicyEngine: %v", err)
	}
	decApprove, err := eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:    "req-l2-push",
		RunID:        "run-ade-1",
		StepID:       "step-push",
		Action:       policy.ActionGitPushAutomationBranch,
		WorktreeRoot: wsDir,
		PlanDigest:   "plan-v1",
		PlanMaxLevel: policy.LevelL2,
		GitOp: &policy.GitOpSpec{
			Kind:         policy.GitOpPush,
			WorktreeRoot: wsDir,
			TargetBranch: "neowarp/ade-test",
			Remote:       "origin",
		},
	}, nil, policy.ApprovalPreview{
		Summary:        "Push automation branch neowarp/ade-test",
		CommandPreview: "git push origin neowarp/ade-test",
	})
	if err != nil || decApprove.Outcome != policy.DecisionRequireApproval {
		t.Fatalf("Evaluate L2 push = (%+v, %v), want RequireApproval", decApprove, err)
	}

	decDeny, err := eng.EvaluateWithPreview(ctx, policy.ActionRequest{
		RequestID:    "req-l3-merge",
		RunID:        "run-ade-1",
		StepID:       "step-merge",
		Action:       policy.ActionMergePR,
		WorktreeRoot: wsDir,
	}, nil, policy.ApprovalPreview{
		Summary:        "Merge pull request #42",
		CommandPreview: "gh pr merge 42 --merge",
	})
	if err != nil || decDeny.Outcome != policy.DecisionRequireApproval {
		t.Fatalf("Evaluate L3 merge = (%+v, %v), want RequireApproval", decDeny, err)
	}

	sh.OpenApprovalsPane()
	tt.Frame()
	if got := len(ade.ApprovalsState().Pending.Peek()); got != 2 {
		t.Fatalf("Approvals pending = %d, want 2", got)
	}

	ade.ApprovalsState().SelectRequest("req-l2-push")
	tt.Frame()
	if err := tt.Click("Approve"); err != nil {
		t.Fatalf("click Approve button in Approvals Panel: %v", err)
	}
	tt.Frame()
	ade.ApprovalsState().SelectRequest("req-l3-merge")
	tt.Frame()
	if err := tt.Click("Deny"); err != nil {
		t.Fatalf("click Deny button in Approvals Panel: %v", err)
	}
	tt.Frame()
	if got := len(eng.PendingApprovals()); got != 0 {
		t.Fatalf("policy.Engine pending after Approve+Deny = %d, want 0", got)
	}
	if got := len(eng.ActiveGrants("run-ade-1")); got != 1 {
		t.Fatalf("policy.Engine active grants = %d, want 1", got)
	}
	if got := len(ade.ApprovalsState().ActiveGrants.Peek()); got != 1 {
		t.Fatalf("ApprovalsPanel ActiveGrants = %d, want 1", got)
	}

	ipcEp, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		t.Fatalf("ipc.DefaultEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ipcEp)
	if err != nil {
		t.Fatalf("ipc.Listen(%s): %v", ipcEp.Address, err)
	}
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-test"})
	srvCtx, srvCancel := context.WithCancel(ctx)
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.Serve(srvCtx, ln)
	}()
	defer func() {
		srvCancel()
		_ = ln.Close()
		<-srvDone
	}()

	client, err := ade.ConnectDaemon(ctx, &ipcEp)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	hello, err := client.Hello(ctx, "neowarp-desktop", "1.0.0-test")
	if err != nil || hello.Server != "neowarpd-test" {
		t.Fatalf("daemon Hello = (%+v, %v), want server=neowarpd-test", hello, err)
	}
	if d := sh.ADEDiagnostics(); !d.DaemonConnected {
		t.Fatalf("expected DaemonConnected=true, got %+v", d)
	}

	assertReactiveClean(t, tt)

	if err := sh.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional: %v", err)
	}
	tt.Frame()
	assertReactiveClean(t, tt)

	after := sh.ADEDiagnostics()
	if !after.BasicModeClean {
		t.Fatalf("expected BasicModeClean=true after DeactivateAllOptional, got %+v", after)
	}
	if after.OptionalProcesses != 0 || after.ActiveTimers != 0 {
		t.Fatalf("expected zero procs/timers after teardown, got %+v", after)
	}
	if after.DaemonConnected || ade.DaemonClient() != nil {
		t.Fatalf("expected DaemonConnected=false after teardown, got %+v", after)
	}
	if after.DeclarativeStreams != 0 {
		t.Fatalf("expected DeclarativeStreams=0 after teardown, got %+v", after)
	}
}

func TestDeclarativeHostRejectedChartUpdatesLeaveStateUntouched(t *testing.T) {
	dh := declarative.NewDeclarativeHost(kit.Tokens{}, declarative.HostCallbacks{})
	tt := ui.NewTester(func() {
		dh.View(nil)
	}, 960, 640)
	tt.Frame()

	makeChartPayload := func(title string, pts []viewsv1.ChartPoint) json.RawMessage {
		raw, err := json.Marshal(viewsv1.ChartSpec{
			Type:  viewsv1.ChartLine,
			Title: title,
			XAxis: viewsv1.AxisSpec{Label: "Step"},
			YAxis: viewsv1.AxisSpec{Label: "Loss"},
			Series: []viewsv1.ChartSeries{{
				Name:   "s1",
				Points: pts,
			}},
		})
		if err != nil {
			t.Fatalf("marshal chart: %v", err)
		}
		return raw
	}

	if err := dh.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "c1",
		Kind:       viewsv1.KindChart,
		Title:      "Metrics",
		Revision:   1,
		Payload: makeChartPayload("Chart Rev 1", []viewsv1.ChartPoint{
			{X: 0, Y: 1.0}, {X: 1, Y: 0.8},
		}),
	}); err != nil {
		t.Fatalf("ApplyEnvelope rev 1: %v", err)
	}
	if err := dh.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "c1",
		Kind:         viewsv1.KindChart,
		BaseRevision: 1,
		Revision:     2,
		Payload: makeChartPayload("Chart Rev 2", []viewsv1.ChartPoint{
			{X: 0, Y: 1.0}, {X: 1, Y: 0.7}, {X: 2, Y: 0.4},
		}),
	}); err != nil {
		t.Fatalf("ApplyPatch rev 2: %v", err)
	}
	tt.Frame()

	assertChartRev2Intact := func(stage string) {
		t.Helper()
		layout, err := dh.ChartState().Layout()
		if err != nil {
			t.Fatalf("%s: ChartState.Layout error: %v", stage, err)
		}
		if layout.Title != "Chart Rev 2" || len(layout.HitTargets) != 3 {
			t.Fatalf("%s: chart mutated unexpectedly: title=%q targets=%d",
				stage, layout.Title, len(layout.HitTargets))
		}
		tt.Frame()
		if !tt.HasText("Chart Rev 2") {
			t.Fatalf("%s: rendered chart missing 'Chart Rev 2'", stage)
		}
		if tt.HasText("Stale Chart") || tt.HasText("Frozen Reject") {
			t.Fatalf("%s: rendered rejected chart title", stage)
		}
	}
	assertChartRev2Intact("baseline rev 2")

	err := dh.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "c1",
		Kind:         viewsv1.KindChart,
		BaseRevision: 1,
		Revision:     2,
		Payload: makeChartPayload("Stale Chart", []viewsv1.ChartPoint{
			{X: 0, Y: 99.0},
		}),
	})
	var revConflict *declarative.RevisionConflictError
	if !errors.As(err, &revConflict) {
		t.Fatalf("expected RevisionConflictError for stale patch, got %v", err)
	}
	assertChartRev2Intact("after stale patch")

	if err := dh.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "other-view",
		Kind:         viewsv1.KindChart,
		BaseRevision: 2,
		Revision:     3,
		Payload: makeChartPayload("Stale Chart", []viewsv1.ChartPoint{
			{X: 0, Y: 50.0},
		}),
	}); err == nil {
		t.Fatal("expected error for mismatched ViewID patch")
	}
	assertChartRev2Intact("after mismatched ViewID patch")

	dh.Controller().MarkCrashed("plugin crashed")
	if err := dh.ApplyPatch(viewsv1.ViewPatch{
		APIVersion:   viewsv1.APIVersion,
		ViewID:       "c1",
		Kind:         viewsv1.KindChart,
		BaseRevision: 2,
		Revision:     3,
		Payload: makeChartPayload("Frozen Reject", []viewsv1.ChartPoint{
			{X: 0, Y: 42.0},
		}),
	}); !errors.Is(err, declarative.ErrViewFrozen) {
		t.Fatalf("expected ErrViewFrozen for frozen patch, got %v", err)
	}
	assertChartRev2Intact("after frozen patch")

	if err := dh.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: viewsv1.APIVersion,
		ViewID:     "c1",
		Kind:       viewsv1.KindChart,
		Title:      "Bad",
		Revision:   4,
		Payload:    json.RawMessage(`{"type":"bogus","series":[]}`),
	}); err == nil {
		t.Fatal("expected error for invalid ChartSpec envelope")
	}
	assertChartRev2Intact("after invalid envelope")

	assertReactiveClean(t, tt)
}

type fakeIPCConn struct {
	closed   atomic.Bool
	closeCh  chan struct{}
	closeErr error
}

func newFakeIPCConn(closeErr error) *fakeIPCConn {
	return &fakeIPCConn{
		closeCh:  make(chan struct{}),
		closeErr: closeErr,
	}
}

func (f *fakeIPCConn) Read([]byte) (int, error) {
	<-f.closeCh
	return 0, io.EOF
}

func (f *fakeIPCConn) Write(p []byte) (int, error) {
	if f.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func (f *fakeIPCConn) Close() error {
	if f.closed.CompareAndSwap(false, true) {
		close(f.closeCh)
	}
	return f.closeErr
}

func TestADEHostConcurrentDeactivateDuringInFlightConnect(t *testing.T) {
	loadGhosttyForTest(t)

	ctx := context.Background()
	dataDir := t.TempDir()

	dialEntered := make(chan struct{})
	releaseDial := make(chan struct{})
	racingConn := newFakeIPCConn(nil)

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			close(dialEntered)
			<-releaseDial
			return ipc.NewClient(racingConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-race-test`}
	connectErrCh := make(chan error, 1)
	go func() {
		_, cerr := ade.ConnectDaemon(ctx, &ep)
		connectErrCh <- cerr
	}()

	<-dialEntered
	if err := ade.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional during dial: %v", err)
	}
	close(releaseDial)

	if cerr := <-connectErrCh; !errors.Is(cerr, ErrDeactivated) {
		t.Fatalf("ConnectDaemon after concurrent deactivate = %v, want ErrDeactivated", cerr)
	}
	if !racingConn.closed.Load() {
		t.Fatal("expected racing IPC connection to be closed immediately")
	}
	if d := ade.Diagnostics(); d.DaemonConnected || !d.BasicModeClean {
		t.Fatalf("expected DaemonConnected=false BasicModeClean=true after race, got %+v", d)
	}

	closeBoom := errors.New("simulated daemon disconnect close failure")
	errConn := newFakeIPCConn(closeBoom)
	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeSplit,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			return ipc.NewClient(errConn, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell partial-error test: %v", err)
	}
	defer func() { _ = sh.Close() }()

	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	sh.OpenApprovalsPane()
	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()
	if sh.Inspector() != PaneApprovals || !sh.ADEDiagnostics().ApprovalsActive {
		t.Fatalf("expected PaneApprovals active, inspector=%q diag=%+v", sh.Inspector(), sh.ADEDiagnostics())
	}

	if err := sh.DeactivateAllOptional(ctx); !errors.Is(err, closeBoom) {
		t.Fatalf("expected partial teardown error %v, got %v", closeBoom, err)
	}
	if sh.Inspector() != PaneEditor {
		t.Fatalf("expected inspector reset to PaneEditor even on partial error, got %q", sh.Inspector())
	}
	tt.Frame()
	if d := sh.ADEDiagnostics(); d.ApprovalsActive || !d.BasicModeClean {
		t.Fatalf("next frame re-opened Approvals after partial teardown error: %+v", d)
	}
	assertReactiveClean(t, tt)
}

type fakeDaemonProc struct {
	closed atomic.Bool
	done   chan struct{}
	onStop func()
}

func newFakeDaemonProc(onStop func()) *fakeDaemonProc {
	return &fakeDaemonProc{done: make(chan struct{}), onStop: onStop}
}

func (f *fakeDaemonProc) Done() <-chan struct{} {
	return f.done
}

func (f *fakeDaemonProc) Crash() {
	if f.closed.CompareAndSwap(false, true) {
		if f.onStop != nil {
			f.onStop()
		}
		close(f.done)
	}
}

func (f *fakeDaemonProc) Close() error {
	f.Crash()
	return nil
}

func TestADEHostBotsDisabledBasicModeClean(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	botDir := filepath.Join(dataDir, "bots", "planner")
	if err := os.MkdirAll(botDir, 0o755); err != nil {
		t.Fatalf("mkdir bots dir: %v", err)
	}
	soulPath := filepath.Join(botDir, "SOUL.md")
	const soulContent = "# Planner Bot\nKeep disk data intact.\n"
	if err := os.WriteFile(soulPath, []byte(soulContent), 0o600); err != nil {
		t.Fatalf("write SOUL.md: %v", err)
	}

	var suspendCalls atomic.Int32
	var suspendTrue atomic.Bool
	var shutdownCalls atomic.Int32
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Suspended bool `json:"suspended"`
		}
		_ = json.Unmarshal(raw, &p)
		suspendCalls.Add(1)
		suspendTrue.Store(p.Suspended)
		return map[string]any{"suspended": p.Suspended}, nil
	})
	srv.Register(rpcv1.MethodDaemonShutdown, func(_ context.Context, _ json.RawMessage) (any, error) {
		shutdownCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	var daemonUp atomic.Bool
	var spawnCount atomic.Int32
	var lastProc atomic.Pointer[fakeDaemonProc]

	newTestHost := func(keepAlive bool) *ADEHost {
		ade, err := NewADEHost(ADEHostConfig{
			DataDir:             dataDir,
			BotsKeepDaemonAlive: keepAlive,
			DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
				spawnCount.Add(1)
				daemonUp.Store(true)
				p := newFakeDaemonProc(func() { daemonUp.Store(false) })
				lastProc.Store(p)
				return p, nil
			},
			DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
				if !daemonUp.Load() {
					return nil, errors.New("daemon not running")
				}
				cSide, sSide := net.Pipe()
				go func() {
					_ = srv.ServeConn(ctx, sSide)
				}()
				return ipc.NewClient(cSide, cfg), nil
			},
		})
		if err != nil {
			t.Fatalf("NewADEHost: %v", err)
		}
		return ade
	}

	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-bots-clean-test`}
	ade := newTestHost(false)
	defer func() { _ = ade.Close(ctx) }()

	if d := ade.Diagnostics(); !d.BasicModeClean || d.OptionalProcesses != 0 ||
		d.BotsActive || d.ChatActive || d.BotsDaemonSpawned || d.DaemonConnected {
		t.Fatalf("startup diagnostics not clean: %+v", d)
	}
	if ade.BotsModule() != nil || spawnCount.Load() != 0 {
		t.Fatalf("expected lazy bots module and 0 spawns at startup")
	}

	if mod := ade.EnableBots(nil); mod == nil {
		t.Fatal("EnableBots returned nil")
	}
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}
	if spawnCount.Load() != 1 {
		t.Fatalf("spawnCount = %d, want 1", spawnCount.Load())
	}
	if d := ade.Diagnostics(); d.BasicModeClean || !d.BotsActive || !d.BotsDaemonSpawned ||
		!d.DaemonConnected || d.OptionalProcesses != 1 {
		t.Fatalf("expected active bots + spawned daemon diagnostics, got %+v", d)
	}
	proc1 := lastProc.Load()

	if err := ade.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots: %v", err)
	}
	if suspendCalls.Load() != 1 || !suspendTrue.Load() {
		t.Fatalf("expected bot.runtime.suspend(true), calls=%d suspended=%v",
			suspendCalls.Load(), suspendTrue.Load())
	}
	if shutdownCalls.Load() != 1 {
		t.Fatalf("expected daemon.shutdown on DisableBots, got %d", shutdownCalls.Load())
	}
	if !proc1.closed.Load() {
		t.Fatal("expected spawned daemon process handle closed on DisableBots")
	}
	if ade.BotsModule() != nil || ade.BotsEnabled() {
		t.Fatal("expected BotsModule nil and BotsEnabled false after DisableBots")
	}
	if d := ade.Diagnostics(); !d.BasicModeClean || d.OptionalProcesses != 0 ||
		d.BotsActive || d.BotsDaemonSpawned || d.DaemonConnected {
		t.Fatalf("expected BasicModeClean=true after DisableBots, got %+v", d)
	}
	gotSoul, err := os.ReadFile(soulPath)
	if err != nil || string(gotSoul) != soulContent {
		t.Fatalf("expected disk bot files preserved after DisableBots, got err=%v content=%q", err, string(gotSoul))
	}

	ade.SetBotsKeepDaemonAlive(true)
	_ = ade.EnableBots(nil)
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning keepAlive disable check: %v", err)
	}
	procDisableKA := lastProc.Load()
	if err := ade.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots with BotsKeepDaemonAlive=true: %v", err)
	}
	if !procDisableKA.closed.Load() {
		t.Fatal("expected DisableBots to stop daemon even when BotsKeepDaemonAlive=true")
	}
	if d := ade.Diagnostics(); !d.BasicModeClean || d.BotsDaemonSpawned || d.DaemonConnected {
		t.Fatalf("expected BasicModeClean=true after DisableBots with keepAlive=true, got %+v", d)
	}

	_ = ade.EnableBots(nil)
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning crash check: %v", err)
	}
	spawnsBeforeCrash := spawnCount.Load()
	procCrash := lastProc.Load()
	procCrash.Crash()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if d := ade.Diagnostics(); !d.BotsDaemonSpawned && !d.DaemonConnected {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d := ade.Diagnostics(); d.BotsDaemonSpawned || d.DaemonConnected {
		t.Fatalf("expected unexpected daemon exit to clear daemonProc/client, got %+v", d)
	}
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning respawn after crash: %v", err)
	}
	if spawnCount.Load() != spawnsBeforeCrash+1 {
		t.Fatalf("expected daemon respawn after crash, spawns=%d want=%d",
			spawnCount.Load(), spawnsBeforeCrash+1)
	}

	proc2 := lastProc.Load()
	prevShutdowns := shutdownCalls.Load()
	if err := ade.Close(ctx); err != nil {
		t.Fatalf("Close with BotsKeepDaemonAlive: %v", err)
	}
	if proc2.closed.Load() || shutdownCalls.Load() != prevShutdowns {
		t.Fatalf("expected spawned daemon preserved when BotsKeepDaemonAlive=true, closed=%v shutdowns=%d",
			proc2.closed.Load(), shutdownCalls.Load())
	}
	if ade.DaemonConnected() || ade.BotsModule() != nil {
		t.Fatal("expected local client disconnected and bots module cleared on Close")
	}
	_ = proc2.Close()

	adeShared := newTestHost(false)
	defer func() { _ = adeShared.Close(ctx) }()
	if sess := adeShared.OpenChatSession("chat-1", "Chat 1"); sess == nil {
		t.Fatal("OpenChatSession returned nil")
	}
	_ = adeShared.EnableBots(nil)
	if _, err := adeShared.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning shared: %v", err)
	}
	proc3 := lastProc.Load()
	if err := adeShared.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots while chat active: %v", err)
	}
	if !adeShared.DaemonConnected() || proc3.closed.Load() {
		t.Fatal("expected shared daemon preserved when Chat session is still active")
	}
	if adeShared.BotsEnabled() || adeShared.BotsModule() != nil {
		t.Fatal("expected Bots disabled even while Chat keeps daemon alive")
	}
	if err := adeShared.DeactivateAllOptional(ctx); err != nil {
		t.Fatalf("DeactivateAllOptional shared: %v", err)
	}
	if !proc3.closed.Load() {
		t.Fatal("expected spawned daemon closed after DeactivateAllOptional")
	}
	if d := adeShared.Diagnostics(); !d.BasicModeClean || d.ChatActive || d.BotsActive || d.DaemonConnected {
		t.Fatalf("expected BasicModeClean=true after DeactivateAllOptional, got %+v", d)
	}
}

func TestADEHostEnsureDaemonRunningRaceAndDisableBotsGen(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-ensure-race`}

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"suspended": true}, nil
	})
	defer srv.CloseConnections()

	var spawnCount atomic.Int32
	spawnEntered := make(chan struct{})
	releaseSpawn := make(chan struct{})
	var procPtr atomic.Pointer[fakeDaemonProc]
	var daemonUp atomic.Bool

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			if spawnCount.Add(1) == 1 {
				close(spawnEntered)
				<-releaseSpawn
			}
			daemonUp.Store(true)
			p := newFakeDaemonProc(func() { daemonUp.Store(false) })
			procPtr.Store(p)
			return p, nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !daemonUp.Load() {
				return nil, errors.New("not ready")
			}
			cSide, sSide := net.Pipe()
			go func() {
				_ = srv.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	_ = ade.EnableBots(nil)
	ctx1, cancel1 := context.WithCancel(ctx)
	errCh1 := make(chan error, 1)
	go func() {
		_, e := ade.EnsureDaemonRunning(ctx1, &ep)
		errCh1 <- e
	}()
	<-spawnEntered

	errCh2 := make(chan error, 1)
	cliCh2 := make(chan *ipc.Client, 1)
	go func() {
		c, e := ade.EnsureDaemonRunning(ctx, &ep)
		cliCh2 <- c
		errCh2 <- e
	}()
	time.Sleep(20 * time.Millisecond)

	cancel1()
	if err1 := <-errCh1; !errors.Is(err1, context.Canceled) {
		t.Fatalf("canceled caller1 err = %v, want context.Canceled", err1)
	}
	close(releaseSpawn)

	if err2 := <-errCh2; err2 != nil {
		t.Fatalf("caller2 EnsureDaemonRunning err = %v", err2)
	}
	if c2 := <-cliCh2; c2 == nil {
		t.Fatal("caller2 expected non-nil client")
	}
	if spawnCount.Load() != 1 {
		t.Fatalf("spawnCount = %d, want 1", spawnCount.Load())
	}
	if p := procPtr.Load(); p == nil || p.closed.Load() {
		t.Fatal("spawned daemon must remain open while caller2 succeeded")
	}
	if err := ade.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots: %v", err)
	}

	spawnEntered2 := make(chan struct{})
	releaseSpawn2 := make(chan struct{})
	var proc2 atomic.Pointer[fakeDaemonProc]
	ade2, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			close(spawnEntered2)
			<-releaseSpawn2
			p := newFakeDaemonProc(nil)
			proc2.Store(p)
			return p, nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, _ ipc.ClientConfig) (*ipc.Client, error) {
			return nil, errors.New("not running")
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost ade2: %v", err)
	}
	defer func() { _ = ade2.Close(ctx) }()

	_ = ade2.EnableBots(nil)
	inFlightErr := make(chan error, 1)
	go func() {
		_, e := ade2.EnsureDaemonRunning(ctx, &ep)
		inFlightErr <- e
	}()
	<-spawnEntered2
	if err := ade2.DisableBots(ctx); err != nil {
		t.Fatalf("DisableBots during in-flight spawn: %v", err)
	}
	close(releaseSpawn2)
	if err := <-inFlightErr; !errors.Is(err, ErrDeactivated) {
		t.Fatalf("in-flight EnsureDaemonRunning after DisableBots = %v, want ErrDeactivated", err)
	}
	if p := proc2.Load(); p == nil || !p.closed.Load() {
		t.Fatal("expected late-returned spawned process to be closed immediately")
	}
	if d := ade2.Diagnostics(); !d.BasicModeClean || d.DaemonConnected || d.BotsDaemonSpawned {
		t.Fatalf("expected BasicModeClean=true after DisableBots race, got %+v", d)
	}
}

func TestADEHostDisableBotsErrAndKeepAlive(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	wsDir := t.TempDir()
	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-keepalive-test`}

	var suspendShouldFail atomic.Bool
	var keepAliveCalls atomic.Int32
	var lastKeepAlive atomic.Bool

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		if suspendShouldFail.Load() {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: "suspend boom"}
		}
		return map[string]any{"suspended": true}, nil
	})
	srv.Register(rpcv1.MethodBotRuntimeKeepAlive, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpcv1.BotRuntimeKeepAliveParams
		_ = json.Unmarshal(raw, &p)
		keepAliveCalls.Add(1)
		lastKeepAlive.Store(p.KeepAlive)
		return map[string]any{"keep_alive": p.KeepAlive}, nil
	})
	srv.Register(rpcv1.MethodDaemonShutdown, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	defer srv.CloseConnections()

	var daemonUp atomic.Bool
	ade, err := NewADEHost(ADEHostConfig{
		DataDir:       dataDir,
		WorkspaceRoot: wsDir,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			daemonUp.Store(true)
			return newFakeDaemonProc(func() { daemonUp.Store(false) }), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !daemonUp.Load() {
				return nil, errors.New("not running")
			}
			cSide, sSide := net.Pipe()
			go func() {
				_ = srv.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	if d := ade.Diagnostics(); !d.BasicModeClean {
		t.Fatalf("NewADEHost must remain BasicModeClean, got %+v", d)
	}

	_ = ade.EnableBots(nil)
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}
	ade.SetBotsKeepDaemonAlive(true)
	if keepAliveCalls.Load() != 1 || !lastKeepAlive.Load() {
		t.Fatalf("SetBotsKeepDaemonAlive(true) mid-session did not push keep_alive RPC: calls=%d val=%v",
			keepAliveCalls.Load(), lastKeepAlive.Load())
	}

	suspendShouldFail.Store(true)
	if err := ade.DisableBots(ctx); err == nil {
		t.Fatal("expected DisableBots to surface bot.runtime.suspend error")
	}
	if d := ade.Diagnostics(); !d.BasicModeClean || d.DaemonConnected || d.BotsActive {
		t.Fatalf("DisableBots must still clean local state on suspend RPC error, got %+v", d)
	}
}

func TestADEHostStreamDecoderMismatchAndCrashReset(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-ade-stream-test"}

	var resyncCalls atomic.Int32
	var srvMu sync.Mutex
	var srvConns []net.Conn
	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-stream-test"})
	srv.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(rctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		_ = srv.SubscribeConn(rctx, "chat:"+p.SessionID)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		resyncCalls.Add(1)
		return map[string]any{
			"items": []map[string]any{{
				"item_id":         "m1",
				"kind":            string(journal.ItemKindMessage),
				"role":            "assistant",
				"lifecycle_state": "completed",
				"payload_json":    `{"text":"Hello world [resynced]"}`,
			}},
		}, nil
	})

	var allowDial atomic.Bool
	allowDial.Store(true)
	ade, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !allowDial.Load() {
				return nil, io.EOF
			}
			c1, c2 := net.Pipe()
			srvMu.Lock()
			srvConns = append(srvConns, c2)
			srvMu.Unlock()
			go func() {
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = ade.Close(ctx) }()

	sess := ade.OpenChatSession("c1", "Chat 1")
	client, err := ade.ConnectDaemon(ctx, &ep)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}
	if err := client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "c1"}, nil); err != nil {
		t.Fatalf("chat.subscribe: %v", err)
	}

	enc := journal.NewTextAppendEncoder(journal.TextAppendCaps{TextAppend: true, ToolOutputAppend: true})
	ev1 := enc.Encode(journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "m1",
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "running",
			Text:           "Hello ",
		}},
		TurnRunning: true,
	})
	_ = srv.NotifyTopic("chat:c1", rpcv1.MethodChatEvent, map[string]any{"session_id": "c1", "event": ev1})
	ev2 := enc.Encode(journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "m1",
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "running",
			Text:           "Hello world",
		}},
		TurnRunning: true,
	})
	_ = srv.NotifyTopic("chat:c1", rpcv1.MethodChatEvent, map[string]any{"session_id": "c1", "event": ev2})
	waitRowText := func(want string) string {
		readText := func() string {
			ade.chatApplyMu.Lock()
			defer ade.chatApplyMu.Unlock()
			if r := sess.Row("m1"); r != nil {
				return r.Text.Peek()
			}
			return ""
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if got := readText(); got == want {
				return want
			}
			time.Sleep(10 * time.Millisecond)
		}
		return readText()
	}
	if got := waitRowText("Hello world"); got != "Hello world" {
		t.Fatalf("row m1 text = %q, want %q", got, "Hello world")
	}

	badEv := journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "m1",
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "running",
			TextAppend:     &journal.TextAppend{From: 999, Text: "LOST"},
		}},
		TurnRunning: true,
	}
	_ = srv.NotifyTopic("chat:c1", rpcv1.MethodChatEvent, map[string]any{"session_id": "c1", "event": badEv})

	if got := waitRowText("Hello world [resynced]"); got != "Hello world [resynced]" {
		t.Fatalf("row m1 after mismatch/resync = %q, want resynced text", got)
	}
	if resyncCalls.Load() == 0 {
		t.Fatal("expected async chat.history.page resync on decoder mismatch")
	}

	srvMu.Lock()
	conns := srvConns
	srvConns = nil
	srvMu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && ade.DaemonConnected() {
		time.Sleep(10 * time.Millisecond)
	}
	if ade.DaemonConnected() || ade.DaemonClient() != nil {
		t.Fatal("expected external daemon disconnect to clear daemonClient")
	}

	client2, err := ade.ConnectDaemon(ctx, &ep)
	if err != nil {
		t.Fatalf("reconnect ConnectDaemon: %v", err)
	}
	_ = client2.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": "c1"}, nil)
	resyncBeforeStale := resyncCalls.Load()
	staleEv := journal.WireEvent{
		Type:  journal.WireEventBatch,
		Epoch: "ep-1",
		Items: []journal.WireItem{{
			ItemID:         "m1",
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "running",
			TextAppend:     &journal.TextAppend{From: len("Hello world"), Text: "STALE_STITCH"},
		}},
		TurnRunning: true,
	}
	_ = srv.NotifyTopic("chat:c1", rpcv1.MethodChatEvent, map[string]any{"session_id": "c1", "event": staleEv})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && resyncCalls.Load() == resyncBeforeStale {
		time.Sleep(10 * time.Millisecond)
	}
	if resyncCalls.Load() == resyncBeforeStale {
		t.Fatal("expected post-crash stale TextAppend to mismatch and trigger resync")
	}
	if r := sess.Row("m1"); r == nil || strings.Contains(r.Text.Peek(), "STALE_STITCH") || r.Text.Peek() == "" {
		t.Fatalf("post-crash append stitched onto stale base or wiped text: %v", r)
	}
}

func TestADEHostSuspendRaceAndDemandAndClosedGuards(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	ep := ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: "inproc-ade-suspend-test"}

	var remoteSuspended atomic.Bool
	suspendStarted := make(chan struct{})
	releaseSuspend := make(chan struct{})
	var firstSuspend atomic.Bool

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-suspend-test"})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Suspended bool `json:"suspended"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Suspended && firstSuspend.CompareAndSwap(false, true) {
			close(suspendStarted)
			<-releaseSuspend
		}
		remoteSuspended.Store(p.Suspended)
		return map[string]any{"suspended": p.Suspended}, nil
	})
	defer srv.CloseConnections()

	ade, err := NewADEHost(ADEHostConfig{
		DataDir: dataDir,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() {
				_ = srv.ServeConn(context.Background(), c2)
			}()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}

	if _, err := ade.EnsureDaemonRunning(ctx, &ep); !errors.Is(err, ErrDeactivated) {
		t.Fatalf("EnsureDaemonRunning with no bots/chat = %v, want ErrDeactivated", err)
	}

	_ = ade.OpenChatSession("c1", "Chat 1")
	_ = ade.EnableBots(nil)
	if _, err := ade.EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = ade.DisableBots(ctx)
	}()
	<-suspendStarted

	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = ade.EnableBots(nil)
	}()
	time.Sleep(15 * time.Millisecond)
	close(releaseSuspend)
	wg.Wait()

	if !ade.BotsEnabled() {
		t.Fatal("expected BotsEnabled=true after concurrent DisableBots -> EnableBots")
	}
	if remoteSuspended.Load() {
		t.Fatal("remote daemon stuck in suspended=true after concurrent DisableBots -> EnableBots")
	}

	appState := ade.ApprovalsState()
	appState.SetPending([]approvals.RequestItem{{RequestID: "req-1", Summary: "Test"}})
	tt := ui.NewTester(func() {
		ade.RenderApprovalsPanel(kit.Tokens{}, "owner")
	}, 480, 320)
	defer tt.Close()
	tt.Frame()

	if err := ade.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	tt.Frame()
	if len(appState.Pending.Peek()) != 0 {
		t.Fatalf("expected ApprovalsState cleared via Post on Close, got %d", len(appState.Pending.Peek()))
	}
	assertReactiveClean(t, tt)

	if mod := ade.EnableBots(nil); mod != nil {
		t.Fatal("EnableBots must return nil after ADEHost.Close")
	}
	if sess := ade.OpenChatSession("c-after", "Closed"); sess != nil {
		t.Fatal("OpenChatSession must return nil after ADEHost.Close")
	}
	var dummy *chatui.SessionState
	if ade.ChatSession("c-after") != dummy {
		t.Fatal("closed ADEHost must not materialize chat sessions")
	}
	if d := ade.Diagnostics(); !d.BasicModeClean || d.BotsActive || d.ChatActive {
		t.Fatalf("closed ADEHost must remain BasicModeClean, got %+v", d)
	}
}

func setupBridgeTestServer(t *testing.T) (*ipc.Server, *sync.Mutex, *[]map[string]any) {
	t.Helper()
	var notifyMu sync.Mutex
	var notifications []map[string]any

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-bridge-test"})
	srv.Register(rpcv1.MethodDesktopRegister, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			HostID       string   `json:"host_id"`
			Capabilities []string `json:"capabilities"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
		if _, err := srv.RegisterDesktop(ctx, p.HostID, p.Capabilities); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "host_id": p.HostID, "capabilities": p.Capabilities}, nil
	})
	srv.Register(rpcv1.MethodDesktopUnregister, func(ctx context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true, "unregistered": srv.UnregisterDesktop(ctx)}, nil
	})
	srv.Register(rpcv1.MethodEventNotify, func(_ context.Context, raw json.RawMessage) (any, error) {
		var ev map[string]any
		_ = json.Unmarshal(raw, &ev)
		notifyMu.Lock()
		notifications = append(notifications, ev)
		notifyMu.Unlock()
		return map[string]any{"ok": true}, nil
	})
	t.Cleanup(func() { srv.CloseConnections() })
	return srv, &notifyMu, &notifications
}

func callDesktopWithUI(
	t *testing.T,
	tt *ui.Tester,
	srv *ipc.Server,
	ctx context.Context,
	method string,
	params any,
	out any,
) error {
	t.Helper()
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.CallDesktop(ctx, method, params, out)
	}()
	for {
		tt.Frame()
		select {
		case err := <-errCh:
			tt.Frame()
			return err
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
}

func TestDesktopBridgeEndToEndAndZeroGhostTimeout(t *testing.T) {
	loadGhosttyForTest(t)

	dataDir := t.TempDir()
	wsDir := t.TempDir()
	sampleFile := filepath.Join(wsDir, "hello.txt")
	if err := os.WriteFile(sampleFile, []byte("line 1\nline 2\nline 3\n"), 0o600); err != nil {
		t.Fatalf("write sample file: %v", err)
	}

	srv, notifyMu, notifications := setupBridgeTestServer(t)

	var dialCount atomic.Int32
	st := config.DefaultSettings()
	st.AgentSelfControlPluginEnabled = false
	st.BotsEnabled = false

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			dialCount.Add(1)
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1280, 760)
	defer tt.Close()
	tt.Frame()
	assertReactiveClean(t, tt)

	diag := sh.ADEDiagnostics()
	if !diag.BasicModeClean {
		t.Fatalf("fresh Shell must have BasicModeClean=true, got %+v", diag)
	}
	if sh.ToastHost().HasActiveTimer() {
		t.Fatal("fresh Shell ToastHost must have zero idle timers")
	}

	time.Sleep(40 * time.Millisecond)
	if err := ipc.SignalUIWake(dataDir); err != nil {
		t.Fatalf("SignalUIWake (disabled): %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if dialCount.Load() != 0 || srv.HasDesktop() {
		t.Fatalf("wake must not dial when disabled: dials=%d hasDesktop=%v", dialCount.Load(), srv.HasDesktop())
	}
	if !sh.ADEDiagnostics().BasicModeClean {
		t.Fatal("BasicModeClean must remain true after ignored wake")
	}

	sh.mu.Lock()
	sh.settings.AgentSelfControlPluginEnabled = true
	sh.mu.Unlock()
	if err := ipc.SignalUIWake(dataDir); err != nil {
		t.Fatalf("SignalUIWake (enabled): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for i := 0; time.Now().Before(deadline) && !srv.HasDesktop(); i++ {
		if i > 0 && i%4 == 0 {
			_ = ipc.SignalUIWake(dataDir)
		}
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if !srv.HasDesktop() {
		t.Fatalf("expected D1 wake to connect & register DesktopBridge (dials=%d)", dialCount.Load())
	}
	info, ok := srv.DesktopInfo()
	if !ok || info.HostID == "" || len(info.Capabilities) == 0 {
		t.Fatalf("unexpected DesktopInfo: ok=%v info=%+v", ok, info)
	}

	ctx := context.Background()
	initialTabID := sh.Workspace().ActiveTabID()

	var fileReceipt control.UIActionReceipt
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, control.UIActionRequest{
		Kind:         control.UIActionFileOpen,
		WorktreeRoot: wsDir,
		Path:         "hello.txt",
		Line:         2,
		Focus:        false,
	}, &fileReceipt); err != nil {
		t.Fatalf("file.open failed: %v", err)
	}
	if fileReceipt.Focused {
		t.Fatal("file.open with focus=false must report Focused=false")
	}
	if len(fileReceipt.Opened) != 1 || filepath.Base(fileReceipt.Opened[0]) != "hello.txt" {
		t.Fatalf("unexpected file.open receipt: %+v", fileReceipt)
	}
	if sh.Mode() != ModeTerminal {
		t.Fatalf("background file.open must not switch ModeTerminal, got %q", sh.Mode())
	}

	var listRes struct {
		Panes        []desktopTerminalPaneInfo `json:"panes"`
		ActivePaneID string                    `json:"active_pane_id"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op": "terminal.list",
	}, &listRes); err != nil {
		t.Fatalf("terminal.list failed: %v", err)
	}
	if len(listRes.Panes) != 1 || listRes.ActivePaneID == "" {
		t.Fatalf("unexpected initial terminal.list: %+v", listRes)
	}
	paneID := listRes.ActivePaneID

	term := sh.Workspace().TerminalForPane(paneID)
	if term == nil {
		t.Fatal("expected live terminal for initial pane")
	}
	term.Feed([]byte("alpha-line\r\nbeta-ready\r\n"))

	var readRes struct {
		PaneID string `json:"pane_id"`
		Text   string `json:"text"`
		Lines  int    `json:"lines"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   "terminal.read",
		"args": map[string]any{"pane_id": paneID, "lines": 10},
	}, &readRes); err != nil {
		t.Fatalf("terminal.read failed: %v", err)
	}
	if !strings.Contains(readRes.Text, "beta-ready") {
		t.Fatalf("terminal.read text missing expected VT output: %q", readRes.Text)
	}

	var waitRes struct {
		Matched bool `json:"matched"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   "terminal.wait",
		"args": map[string]any{"pane_id": paneID, "pattern": "beta-ready", "timeout_ms": 500},
	}, &waitRes); err != nil || !waitRes.Matched {
		t.Fatalf("terminal.wait failed: matched=%v err=%v", waitRes.Matched, err)
	}

	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   "terminal.send",
		"args": map[string]any{"pane_id": paneID, "input": ""},
	}, nil); err == nil {
		t.Fatal("expected empty terminal.send input to fail")
	}

	var splitRes struct {
		PaneID  string `json:"pane_id"`
		Focused bool   `json:"focused"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   "terminal.split",
		"args": map[string]any{"pane_id": paneID, "direction": "horizontal", "focus": false},
	}, &splitRes); err != nil {
		t.Fatalf("terminal.split failed: %v", err)
	}
	if splitRes.PaneID == "" || splitRes.PaneID == paneID || splitRes.Focused {
		t.Fatalf("unexpected background split result: %+v", splitRes)
	}
	if sh.Workspace().ActivePaneID() != paneID || sh.Workspace().ActiveTabID() != initialTabID {
		t.Fatalf("background terminal.split stole focus: activePane=%q activeTab=%q",
			sh.Workspace().ActivePaneID(), sh.Workspace().ActiveTabID())
	}

	var toastRes struct {
		ToastID string `json:"toast_id"`
		Visible int    `json:"visible"`
		Focused bool   `json:"focused"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
		"op": "ui.toast",
		"params": map[string]any{
			"title":   "Agent Ready",
			"message": "Background build finished",
			"level":   "success",
		},
	}, &toastRes); err != nil {
		t.Fatalf("ui.toast failed: %v", err)
	}
	if toastRes.ToastID == "" || toastRes.Visible != 1 || toastRes.Focused {
		t.Fatalf("unexpected ui.toast result: %+v", toastRes)
	}
	assertReactiveClean(t, tt)
	if !tt.HasText("Agent Ready") || !tt.HasText("Background build finished") {
		t.Fatal("expected rendered toast in Shell view")
	}

	var statusRes1, statusRes2 struct {
		Changed bool `json:"changed"`
		Deduped bool `json:"deduped"`
	}
	statusPayload := map[string]any{
		"op": "ui.status.set",
		"params": map[string]any{
			"workspace_id": "ws-1",
			"key":          "agent",
			"label":        "Running tests",
			"tone":         "info",
			"priority":     5,
		},
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopStatusUpdate, statusPayload, &statusRes1); err != nil {
		t.Fatalf("ui.status.set (1) failed: %v", err)
	}
	if !statusRes1.Changed || statusRes1.Deduped {
		t.Fatalf("first ui.status.set expected changed=true deduped=false, got %+v", statusRes1)
	}
	revAfterFirst := sh.StatusPills().Rev().Peek()

	if err := srv.CallDesktop(ctx, rpcv1.MethodDesktopStatusUpdate, statusPayload, &statusRes2); err != nil {
		t.Fatalf("ui.status.set (2) failed: %v", err)
	}
	if statusRes2.Changed || !statusRes2.Deduped {
		t.Fatalf("identical ui.status.set expected changed=false deduped=true, got %+v", statusRes2)
	}
	if sh.StatusPills().Rev().Peek() != revAfterFirst {
		t.Fatal("identical ui.status.set must not trigger redraw/rev bump")
	}
	tt.Frame()
	assertReactiveClean(t, tt)
	if !tt.HasText("Running tests") {
		t.Fatal("expected status pill rendered in Shell view")
	}

	mdSpec1, _ := json.Marshal(viewsv1.MarkdownSpec{Content: "# Hello v1"})
	var openViewRes struct {
		ViewID   string `json:"view_id"`
		Revision uint64 `json:"revision"`
		Active   bool   `json:"active"`
		Focused  bool   `json:"focused"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewOpen,
		"params": map[string]any{
			"view_id": "v-bridge",
			"kind":    "markdown",
			"title":   "Agent Plan",
			"spec":    json.RawMessage(mdSpec1),
		},
	}, &openViewRes); err != nil {
		t.Fatalf("view.open failed: %v", err)
	}
	if openViewRes.ViewID != "v-bridge" || openViewRes.Revision != 1 || !openViewRes.Active || openViewRes.Focused {
		t.Fatalf("unexpected view.open result: %+v", openViewRes)
	}
	if sh.Mode() != ModeTerminal {
		t.Fatalf("background view.open must not steal focus, mode=%q", sh.Mode())
	}

	mdSpec2, _ := json.Marshal(viewsv1.MarkdownSpec{Content: "# Hello v2"})
	var patchViewRes struct {
		Revision uint64 `json:"revision"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewPatch,
		"params": map[string]any{
			"view_id":       "v-bridge",
			"base_revision": 1,
			"patch":         json.RawMessage(mdSpec2),
		},
	}, &patchViewRes); err != nil {
		t.Fatalf("view.patch failed: %v", err)
	}
	if patchViewRes.Revision != 2 {
		t.Fatalf("view.patch revision = %d, want 2", patchViewRes.Revision)
	}

	sh.ADE().DeclarativeHost().Controller().TriggerAction("approve-step", map[string]any{"step": 1})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		notifyMu.Lock()
		n := len(*notifications)
		notifyMu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	notifyMu.Lock()
	if len(*notifications) == 0 {
		notifyMu.Unlock()
		t.Fatal("expected user-triggered view action to relay event.notify to neowarpd")
	}
	ev0 := (*notifications)[0]
	notifyMu.Unlock()
	if ev0["source"] != "desktop" || ev0["event_type"] != rpcv1.MethodViewAction {
		t.Fatalf("unexpected relayed event.notify payload: %+v", ev0)
	}

	beforeToasts := len(sh.ToastHost().Visible())
	sh.DesktopBridge().SetUITimeout(40 * time.Millisecond)
	shortCtx, shortCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer shortCancel()

	timeoutErr := srv.CallDesktop(shortCtx, rpcv1.MethodDesktopStatusUpdate, map[string]any{
		"op": "ui.toast",
		"params": map[string]any{
			"title":   "Ghost Toast",
			"message": "Must never appear after timeout",
		},
	}, nil)
	if timeoutErr == nil {
		t.Fatal("expected timeout error when UI thread is stalled")
	}
	var rpcErr *rpcv1.Error
	if !errors.As(timeoutErr, &rpcErr) || rpcErr.Code != rpcv1.CodeTimeout {
		t.Fatalf("expected rpcv1.CodeTimeout, got %v", timeoutErr)
	}

	tt.Frame()
	tt.Frame()
	if got := len(sh.ToastHost().Visible()); got != beforeToasts {
		t.Fatalf("ghost side effect detected: toast count changed %d -> %d", beforeToasts, got)
	}
	if tt.HasText("Ghost Toast") {
		t.Fatal("ghost toast must never render after bounded UI hop timeout")
	}

	sh.DesktopBridge().SetUITimeout(defaultBridgeUITimeout)

	var bgTab control.UIActionReceipt
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind":     "tab.create",
		"tab_kind": "terminal",
		"title":    "BG Shell",
		"focus":    false,
	}, &bgTab); err != nil {
		t.Fatalf("tab.create background failed: %v", err)
	}
	if bgTab.TabID == "" || bgTab.TabID == initialTabID || bgTab.Focused {
		t.Fatalf("unexpected background tab.create receipt: %+v", bgTab)
	}
	if sh.Workspace().ActiveTabID() != initialTabID {
		t.Fatalf("background tab.create stole active tab: got %q want %q", sh.Workspace().ActiveTabID(), initialTabID)
	}

	var tabList struct {
		Tabs        []desktopTabInfo `json:"tabs"`
		ActiveTabID string           `json:"active_tab_id"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind": "tab.list",
	}, &tabList); err != nil || len(tabList.Tabs) < 2 {
		t.Fatalf("tab.list failed: tabs=%d err=%v", len(tabList.Tabs), err)
	}

	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind":   "tab.focus",
		"tab_id": bgTab.TabID,
	}, nil); err != nil || sh.Workspace().ActiveTabID() != bgTab.TabID {
		t.Fatalf("tab.focus failed: active=%q want %q err=%v", sh.Workspace().ActiveTabID(), bgTab.TabID, err)
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopUIExecute, map[string]any{
		"kind":   "tab.close",
		"tab_id": bgTab.TabID,
	}, nil); err != nil {
		t.Fatalf("tab.close failed: %v", err)
	}

	var progRes1, progRes2 struct {
		Changed bool `json:"changed"`
		Deduped bool `json:"deduped"`
	}
	progPayload := map[string]any{
		"op": "ui.progress.set",
		"params": map[string]any{
			"workspace_id": "ws-1",
			"key":          "agent",
			"value":        0.5,
			"label":        "Indexing",
		},
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopStatusUpdate, progPayload, &progRes1); err != nil || !progRes1.Changed {
		t.Fatalf("ui.progress.set (1) failed: res=%+v err=%v", progRes1, err)
	}
	if err := srv.CallDesktop(ctx, rpcv1.MethodDesktopStatusUpdate, progPayload, &progRes2); err != nil || !progRes2.Deduped {
		t.Fatalf("ui.progress.set (2) dedupe failed: res=%+v err=%v", progRes2, err)
	}

	var snapRes struct {
		Active   bool   `json:"active"`
		Revision uint64 `json:"revision"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op":     rpcv1.MethodViewSnapshot,
		"params": map[string]any{"view_id": "v-bridge"},
	}, &snapRes); err != nil || !snapRes.Active || snapRes.Revision != 2 {
		t.Fatalf("view.snapshot failed: res=%+v err=%v", snapRes, err)
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op":     rpcv1.MethodViewClose,
		"params": map[string]any{"view_id": "v-bridge"},
	}, nil); err != nil || sh.ADE().DeclarativeHost().Active() {
		t.Fatalf("view.close failed: active=%v err=%v", sh.ADE().DeclarativeHost().Active(), err)
	}

	srv.CloseConnections()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && sh.DesktopBridge().Registered() {
		time.Sleep(10 * time.Millisecond)
	}
	if sh.DesktopBridge().Registered() {
		t.Fatal("expected server disconnect to clear DesktopBridge.Registered()")
	}
}

func TestBotChatInlineDeclarativeViewExpandAndRegularChatOptOut(t *testing.T) {
	loadGhosttyForTest(t)

	srv, _, _ := setupBridgeTestServer(t)
	dataDir := t.TempDir()
	wsDir := t.TempDir()
	st := config.DefaultSettings()
	st.BotsEnabled = true

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		TerminalDir: wsDir,
		Settings:    &st,
		ConnFactory: pipeConnFactory,
		InitialMode: ModeTerminal,
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			c1, c2 := net.Pipe()
			go func() { _ = srv.ServeConn(context.Background(), c2) }()
			return ipc.NewClient(c1, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(sh.View, 1440, 860)
	defer tt.Close()
	tt.Frame()

	for _, item := range sh.commandItems() {
		if item.ID == "ade.views" {
			t.Fatal("command palette must not expose standalone right-hand ade.views entry")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ipc.SignalUIWake(dataDir); err != nil {
		t.Fatalf("SignalUIWake: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for i := 0; time.Now().Before(deadline) && !srv.HasDesktop(); i++ {
		if i > 0 && i%4 == 0 {
			_ = ipc.SignalUIWake(dataDir)
		}
		tt.Frame()
		time.Sleep(15 * time.Millisecond)
	}
	if !srv.HasDesktop() {
		t.Fatal("DesktopBridge did not register")
	}

	regTabID := sh.OpenChatTab("Regular Chat")
	regSessID := strings.TrimPrefix(regTabID, chatTabPrefix)
	regSess := sh.ADE().ChatSession(regSessID)
	if regSess == nil || regSess.EnableOpenUI {
		t.Fatalf("regular chat must remain opt-out of generative UI, sess=%+v", regSess)
	}

	botTabID := sh.OpenBotChatTab("atlas", "main", "Atlas", true)
	botSessID := strings.TrimPrefix(botTabID, chatTabPrefix)
	botSess := sh.ADE().ChatSession(botSessID)
	if botSess == nil || !botSess.EnableOpenUI {
		t.Fatalf("bot chat must enable generative UI, sess=%+v", botSess)
	}
	tt.Frame()

	spec1, _ := json.Marshal(viewsv1.MarkdownSpec{Content: "## Inline Report v1\n\nBot analysis output."})
	var openBot struct {
		ViewID    string `json:"view_id"`
		Revision  uint64 `json:"revision"`
		Inline    bool   `json:"inline"`
		Focused   bool   `json:"focused"`
		SessionID string `json:"session_id"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewOpen,
		"params": map[string]any{
			"view_id":    "v-inline-1",
			"session_id": botSessID,
			"kind":       "markdown",
			"title":      "Atlas Report",
			"spec":       json.RawMessage(spec1),
			"focus":      true,
		},
	}, &openBot); err != nil {
		t.Fatalf("bot view.open failed: %v", err)
	}
	if !openBot.Inline || openBot.SessionID != botSessID || openBot.Revision != 1 || !openBot.Focused {
		t.Fatalf("expected inline bot attachment, got %+v", openBot)
	}
	if sh.Mode() == ModeSplit && sh.inspector.Peek() == PaneDeclarative {
		t.Fatal("view.open must render inline inside Bot chat, not open right-hand PaneDeclarative")
	}
	tt.Frame()
	if !tt.HasText("Atlas Report") || !tt.HasText("Bot analysis output.") {
		t.Fatal("expected inline declarative view title and body rendered inside Bot chat stream")
	}

	spec2, _ := json.Marshal(viewsv1.MarkdownSpec{Content: "## Inline Report v2\n\nUpdated inline body."})
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewPatch,
		"params": map[string]any{
			"view_id":       "v-inline-1",
			"base_revision": 1,
			"patch":         json.RawMessage(spec2),
		},
	}, nil); err != nil {
		t.Fatalf("bot view.patch failed: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Updated inline body.") {
		t.Fatal("expected patched inline declarative content to update inside Bot chat")
	}

	var openReg struct {
		Inline bool `json:"inline"`
	}
	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op": rpcv1.MethodViewOpen,
		"params": map[string]any{
			"view_id":    "v-reg-blocked",
			"session_id": regSessID,
			"kind":       "markdown",
			"title":      "Should Not Attach",
			"spec":       json.RawMessage(spec1),
		},
	}, &openReg); err != nil {
		t.Fatalf("regular chat view.open dispatch failed: %v", err)
	}
	if openReg.Inline || len(regSess.Rows.Peek()) != 0 {
		t.Fatalf("regular chat must never receive inline declarative cards: inline=%v rows=%d", openReg.Inline, len(regSess.Rows.Peek()))
	}

	if err := tt.Click("Expand to side panel"); err != nil {
		t.Fatalf("clicking inline Expand button failed: %v", err)
	}
	tt.Frame()
	if sh.Mode() != ModeSplit || sh.inspector.Peek() != PaneDeclarative {
		t.Fatalf("explicit Expand click must open PaneDeclarative, got mode=%q pane=%q", sh.Mode(), sh.inspector.Peek())
	}

	if err := callDesktopWithUI(t, tt, srv, ctx, rpcv1.MethodDesktopViewDispatch, map[string]any{
		"op":     rpcv1.MethodViewClose,
		"params": map[string]any{"view_id": "v-inline-1"},
	}, nil); err != nil {
		t.Fatalf("view.close v-inline-1 failed: %v", err)
	}
	tt.Frame()
	assertReactiveClean(t, tt)
}

func TestADEHostClientIDHelloPrepareForHotSwapAndFeedRouting(t *testing.T) {
	loadGhosttyForTest(t)

	ctx := context.Background()
	dataDir := t.TempDir()
	wantVer := "0.9.9-test"
	wantHash := strings.Repeat("a", 64)

	var shutdownCalls atomic.Int32
	var suspendCalls atomic.Int32
	var subTopicsMu sync.Mutex
	subTopics := make(map[string]int)

	srv := ipc.NewServer(ipc.ServerConfig{
		Version:    wantVer,
		BinaryHash: wantHash,
		Features:   []string{"hot-swap"},
	})
	srv.Register(rpcv1.MethodDaemonShutdown, func(_ context.Context, _ json.RawMessage) (any, error) {
		shutdownCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBotRuntimeSuspend, func(_ context.Context, _ json.RawMessage) (any, error) {
		suspendCalls.Add(1)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(callCtx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		_ = json.Unmarshal(raw, &p)
		subTopicsMu.Lock()
		subTopics[p.Topic]++
		subTopicsMu.Unlock()
		_ = srv.SubscribeConn(callCtx, p.Topic)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []bothome.BoardRecord{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []bothome.WarehouseSummary{}}, nil
	})

	var procClosed atomic.Bool
	fakeProc := newFakeDaemonProc(func() { procClosed.Store(true) })

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConnFactory: pipeConnFactory,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return fakeProc, nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			go func() {
				_ = srv.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	cid := sh.ADE().ClientID()
	if !strings.HasPrefix(cid, "desktop-") {
		t.Fatalf("ClientID = %q, want desktop-<pid>-<rand4>", cid)
	}
	if gotBridge := sh.DesktopBridge().HostID(); gotBridge != cid {
		t.Fatalf("DesktopBridge.HostID() = %q, want shared ClientID %q", gotBridge, cid)
	}
	ade2, err := NewADEHost(ADEHostConfig{DataDir: dataDir})
	if err != nil {
		t.Fatalf("NewADEHost 2: %v", err)
	}
	defer func() { _ = ade2.Close(ctx) }()
	if ade2.ClientID() == cid {
		t.Fatalf("expected unique ClientIDs across ADEHost instances, both got %q", cid)
	}

	tt := ui.NewTester(sh.View, 1280, 720)
	tt.Frame()

	sh.ADE().EnableBots(nil)
	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-wp3-hello-test`}
	if _, err := sh.ADE().EnsureDaemonRunning(ctx, &ep); err != nil {
		t.Fatalf("EnsureDaemonRunning: %v", err)
	}
	if sh.ADE().DaemonVersion() != wantVer || sh.ADE().DaemonBinaryHash() != wantHash {
		t.Fatalf("Hello metadata mismatch: version=%q hash=%q", sh.ADE().DaemonVersion(), sh.ADE().DaemonBinaryHash())
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		subTopicsMu.Lock()
		ok := subTopics["approval"] > 0 && subTopics["feed"] > 0
		subTopicsMu.Unlock()
		if ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	subTopicsMu.Lock()
	gotApprovalSub, gotFeedSub := subTopics["approval"], subTopics["feed"]
	subTopicsMu.Unlock()
	if gotApprovalSub == 0 || gotFeedSub == 0 {
		t.Fatalf("expected approval & feed subscriptions on connect, got approval=%d feed=%d", gotApprovalSub, gotFeedSub)
	}

	if _, err := srv.PublishEvent("feed", rpcv1.MethodFeedEvent, map[string]any{
		"feed_id": "feed-gpu-1",
		"state":   "running",
	}); err != nil {
		t.Fatalf("PublishEvent(feed): %v", err)
	}

	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if states := sh.feedStatesSig.Peek(); states["feed-gpu-1"] == "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := sh.feedStatesSig.Peek()["feed-gpu-1"]; got != "running" {
		t.Fatalf("feedStatesSig[feed-gpu-1] = %q, want running", got)
	}

	if sh.IsClosingForHotSwap() {
		t.Fatal("IsClosingForHotSwap should be false before CloseForHotSwap")
	}
	sh.ADE().PrepareForHotSwap()
	if !sh.ADE().IsDrainingForSwap() {
		t.Fatal("expected IsDrainingForSwap=true after PrepareForHotSwap")
	}
	if sh.ADE().DaemonConnected() {
		t.Fatal("expected IPC client detached after PrepareForHotSwap")
	}
	if shutdownCalls.Load() != 0 || suspendCalls.Load() != 0 || procClosed.Load() {
		t.Fatalf("PrepareForHotSwap must not stop daemon/bots: shutdown=%d suspend=%d procClosed=%v",
			shutdownCalls.Load(), suspendCalls.Load(), procClosed.Load())
	}
}

func TestADEHostAutoReconnectBackoffAndWakeFastPath(t *testing.T) {
	loadGhosttyForTest(t)

	ctx := context.Background()
	dataDir := t.TempDir()

	var registerCount atomic.Int32
	var historyHydrateCount atomic.Int32
	var dialCount atomic.Int32
	var serverOnline atomic.Bool
	serverOnline.Store(true)

	var srvConnMu sync.Mutex
	var activeSrvConn net.Conn

	srv := ipc.NewServer(ipc.ServerConfig{
		Version:    "1.0.0",
		BinaryHash: strings.Repeat("b", 64),
	})
	srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		registerCount.Add(1)
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []bothome.BoardRecord{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []bothome.WarehouseSummary{}}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		historyHydrateCount.Add(1)
		return map[string]any{"items": []any{}}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     dataDir,
		ConnFactory: pipeConnFactory,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return newFakeDaemonProc(nil), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			dialCount.Add(1)
			if !serverOnline.Load() {
				return nil, errors.New("daemon offline")
			}
			cSide, sSide := net.Pipe()
			srvConnMu.Lock()
			activeSrvConn = sSide
			srvConnMu.Unlock()
			go func() {
				_ = srv.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.ADE().mu.Lock()
	sh.ADE().reconnectBaseBackoff = 50 * time.Millisecond
	sh.ADE().reconnectMaxBackoff = 200 * time.Millisecond
	sh.ADE().mu.Unlock()

	tabID := sh.OpenChatTab("Reconnect Chat")
	if tabID == "" {
		t.Fatal("OpenChatTab failed")
	}

	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-wp3-reconnect-test`}
	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	waitCond := func(desc string, pred func() bool) {
		t.Helper()
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			if pred() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}
	waitCond("initial DesktopBridge register", func() bool { return registerCount.Load() >= 1 })

	serverOnline.Store(false)
	srvConnMu.Lock()
	if activeSrvConn != nil {
		_ = activeSrvConn.Close()
	}
	srvConnMu.Unlock()

	waitCond("disconnect detected", func() bool { return !sh.ADE().DaemonConnected() })
	serverOnline.Store(true)
	sh.ADE().TriggerReconnectWake()

	waitCond("auto-reconnect restored connection", func() bool { return sh.ADE().DaemonConnected() })
	waitCond("DesktopBridge re-registered", func() bool { return registerCount.Load() >= 2 })
	waitCond("open Chat re-hydrated after reconnect", func() bool { return historyHydrateCount.Load() >= 1 })
}

type fakeWSLPathMapper struct {
	root string
}

func (m fakeWSLPathMapper) ToNative(p string) (string, error) {
	rel := strings.TrimPrefix(strings.TrimSpace(p), "/")
	return filepath.Join(m.root, filepath.FromSlash(rel)), nil
}

func (m fakeWSLPathMapper) ToLinux(p string) (string, error) {
	return p, nil
}

func (m fakeWSLPathMapper) ClipboardForm(p string) string {
	return p
}

func TestSwarmEventIgnoredAfterCloseAndRewatchedOnDaemonReconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var serverOnline atomic.Bool
	serverOnline.Store(true)

	var watchMu sync.Mutex
	watchCounts := make(map[string]int)
	var srvConnMu sync.Mutex
	var activeSrvConn net.Conn

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-swarm-reconnect"})
	defer srv.CloseConnections()

	srv.Register(rpcv1.MethodDesktopRegister, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodBoardList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"boards": []bothome.BoardRecord{}}, nil
	})
	srv.Register(rpcv1.MethodWarehouseList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"templates": []bothome.WarehouseSummary{}}, nil
	})
	srv.Register(rpcv1.MethodChatSubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatUnsubscribe, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatHistoryPage, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"items": []any{}}, nil
	})
	srv.Register(rpcv1.MethodChatSwarmUnwatch, func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	})
	srv.Register(rpcv1.MethodChatSwarmWatch, func(_ context.Context, raw json.RawMessage) (any, error) {
		var req struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &req)
		watchMu.Lock()
		watchCounts[req.SessionID]++
		watchMu.Unlock()
		return swarmcore.Snapshot{HasSwarm: true, Status: swarmcore.StatusLive, Title: "Live Swarm"}, nil
	})

	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
		DaemonSpawner: func(_ context.Context, _ string, _ ipc.Endpoint) (io.Closer, error) {
			return newFakeDaemonProc(nil), nil
		},
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			if !serverOnline.Load() {
				return nil, errors.New("daemon offline")
			}
			cSide, sSide := net.Pipe()
			srvConnMu.Lock()
			activeSrvConn = sSide
			srvConnMu.Unlock()
			go func() {
				_ = srv.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	sh.ADE().mu.Lock()
	sh.ADE().reconnectBaseBackoff = 50 * time.Millisecond
	sh.ADE().reconnectMaxBackoff = 200 * time.Millisecond
	sh.ADE().mu.Unlock()

	openTabID := sh.OpenChatTab("Open Agy")
	closeTabID := sh.OpenChatTab("Closed Agy")
	openSess := sh.ChatSessionForTab(openTabID)
	closeSess := sh.ChatSessionForTab(closeTabID)
	if openSess == nil || closeSess == nil {
		t.Fatal("expected chat sessions for open and close tabs")
	}
	openSess.AgentID.Set("agy")
	closeSess.AgentID.Set("agy")
	openSID := openSess.SessionID
	closedSID := closeSess.SessionID

	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-swarm-reconnect-test`}
	if _, err := sh.ADE().ConnectDaemon(ctx, &ep); err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	watchCount := func(sid string) int {
		watchMu.Lock()
		defer watchMu.Unlock()
		return watchCounts[sid]
	}
	waitCond := func(desc string, pred func() bool) {
		t.Helper()
		dl := time.Now().Add(3 * time.Second)
		for time.Now().Before(dl) {
			if pred() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	waitCond("initial swarm watch for open session", func() bool { return watchCount(openSID) >= 1 })
	waitCond("initial swarm watch for closing session", func() bool { return watchCount(closedSID) >= 1 })

	if !sh.CloseChatTab(closeTabID) {
		t.Fatal("CloseChatTab failed")
	}
	closedWatchesBefore := watchCount(closedSID)
	sh.handleSwarmEvent(closedSID, swarmcore.Snapshot{HasSwarm: true, Status: swarmcore.StatusLive, Title: "Zombie"})
	if sh.swarmStateIfExists(closedSID) != nil {
		t.Fatal("handleSwarmEvent resurrected swarmStates for closed session")
	}
	sh.swarmMu.Lock()
	resurrectedWatch := sh.swarmWatched[closedSID]
	sh.swarmMu.Unlock()
	if resurrectedWatch {
		t.Fatal("handleSwarmEvent resurrected swarmWatched for closed session")
	}
	if got := watchCount(closedSID); got != closedWatchesBefore {
		t.Fatalf("closed session watch count grew from %d to %d after handleSwarmEvent", closedWatchesBefore, got)
	}

	openWatchesBeforeReconnect := watchCount(openSID)
	serverOnline.Store(false)
	srvConnMu.Lock()
	if activeSrvConn != nil {
		_ = activeSrvConn.Close()
	}
	srvConnMu.Unlock()

	waitCond("daemon disconnect detected", func() bool { return !sh.ADE().DaemonConnected() })
	serverOnline.Store(true)
	sh.ADE().TriggerReconnectWake()

	waitCond("daemon reconnect restored", func() bool { return sh.ADE().DaemonConnected() })
	waitCond("open Antigravity session re-watched after reconnect", func() bool {
		return watchCount(openSID) > openWatchesBeforeReconnect
	})
	if got := watchCount(closedSID); got != closedWatchesBefore {
		t.Fatalf("closed session unexpectedly re-watched on reconnect: got=%d want=%d", got, closedWatchesBefore)
	}
}

func TestTermBackBuildResolveOptionsWSL(t *testing.T) {
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	wslTab, err := sh.workspace.OpenTabWithTitle(context.Background(), termcontract.SessionLaunchSpec{
		Host:      termcontract.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		CWD:       "/home/alice/repo",
		Env:       []string{"CODEX_SESSION_ID=sess-codex-1"},
	}, "WSL")
	if err != nil {
		t.Fatalf("OpenTabWithTitle: %v", err)
	}
	paneID := wslTab.ActivePaneID
	ctrl := newPaneTermBackController(sh, chatui.NewSessionState("tb-wsl", "WSL"), paneID, "codex")
	defer ctrl.Close()

	optsInferred := ctrl.buildResolveOptions("/home/alice/repo", "codex")
	if optsInferred.WSLDistro != "Ubuntu-24.04" || optsInferred.HostOnly {
		t.Fatalf("unexpected WSL distro/HostOnly: %+v", optsInferred)
	}
	if optsInferred.Home != "/home/alice" {
		t.Fatalf("inferred WSL Home = %q, want /home/alice", optsInferred.Home)
	}
	if optsInferred.AntigravityRootDir != "/home/alice/.gemini/antigravity-cli" {
		t.Fatalf("inferred AntigravityRootDir = %q, want /home/alice/.gemini/antigravity-cli", optsInferred.AntigravityRootDir)
	}
	if optsInferred.PathMapper == nil {
		t.Fatal("expected non-nil WSL PathMapper")
	}

	codexFakeRoot := t.TempDir()
	codexTranscript := filepath.Join(
		codexFakeRoot, "home", "alice", ".codex", "sessions", "2026", "12", "26", "rollout-sess-codex-1.jsonl",
	)
	if err := os.MkdirAll(filepath.Dir(codexTranscript), 0o755); err != nil {
		t.Fatal(err)
	}
	codexHdr := `{"type":"session_meta","payload":{"id":"sess-codex-1","cwd":"/home/alice/repo","timestamp":"2026-12-26T10:00:00Z"}}` + "\n"
	if err := os.WriteFile(codexTranscript, []byte(codexHdr), 0o600); err != nil {
		t.Fatal(err)
	}
	optsInferred.PathMapper = fakeWSLPathMapper{root: codexFakeRoot}
	optsInferred.WSLChecker = termback.WSLRunningCheckerFunc(func(_ context.Context, distro string) (bool, error) {
		return distro == "Ubuntu-24.04", nil
	})
	foundCodex, err := termback.ResolveTranscriptPath(context.Background(), optsInferred)
	if err != nil || foundCodex != codexTranscript {
		t.Fatalf("ResolveTranscriptPath(codex WSL) = (%q, %v), want %q", foundCodex, err, codexTranscript)
	}

	sh.workspace.HandleEnv(paneID, map[string]string{
		"HOME":                   "/home/liveuser",
		"GEMINI_DIR":             "/home/liveuser/.gemini-work",
		"NEOWARP_CLI_SESSION_ID": "agy-conv-99",
	})
	optsLive := ctrl.buildResolveOptions("~/proj", "antigravity")
	if optsLive.Home != "/home/liveuser" {
		t.Fatalf("live env WSL Home = %q, want /home/liveuser", optsLive.Home)
	}
	if optsLive.CWD != "/home/liveuser/proj" {
		t.Fatalf("expanded WSL CWD = %q, want /home/liveuser/proj", optsLive.CWD)
	}
	if optsLive.AntigravityRootDir != "/home/liveuser/.gemini-work/antigravity-cli" {
		t.Fatalf("GEMINI_DIR AntigravityRootDir = %q, want /home/liveuser/.gemini-work/antigravity-cli", optsLive.AntigravityRootDir)
	}
	if optsLive.SessionID != "agy-conv-99" {
		t.Fatalf("live env SessionID = %q, want agy-conv-99", optsLive.SessionID)
	}

	fakeRoot := t.TempDir()
	agyTranscript := filepath.Join(
		fakeRoot, "home", "liveuser", ".gemini-work", "antigravity-cli",
		"brain", "agy-conv-99", ".system_generated", "logs", "transcript.jsonl",
	)
	if err := os.MkdirAll(filepath.Dir(agyTranscript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agyTranscript, []byte(`{"step_index":1,"content":"hi"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	optsLive.PathMapper = fakeWSLPathMapper{root: fakeRoot}
	optsLive.WSLChecker = termback.WSLRunningCheckerFunc(func(_ context.Context, distro string) (bool, error) {
		return distro == "Ubuntu-24.04", nil
	})
	found, err := termback.ResolveTranscriptPath(context.Background(), optsLive)
	if err != nil || found != agyTranscript {
		t.Fatalf("ResolveTranscriptPath(antigravity WSL) = (%q, %v), want %q", found, err, agyTranscript)
	}

	rootTab, err := sh.workspace.OpenTabWithTitle(context.Background(), termcontract.SessionLaunchSpec{
		Host:      termcontract.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		CWD:       "/root/src",
	}, "WSL Root")
	if err != nil {
		t.Fatalf("OpenTabWithTitle(root): %v", err)
	}
	rootCtrl := newPaneTermBackController(sh, chatui.NewSessionState("tb-root", "Root"), rootTab.ActivePaneID, "claude")
	defer rootCtrl.Close()
	optsRoot := rootCtrl.buildResolveOptions("/root/src", "claude")
	if optsRoot.Home != "/root" || optsRoot.AntigravityRootDir != "/root/.gemini/antigravity-cli" {
		t.Fatalf("root WSL opts = Home:%q Agy:%q, want /root and /root/.gemini/antigravity-cli",
			optsRoot.Home, optsRoot.AntigravityRootDir)
	}
}

func TestPaneSwarmWSLWorkerGuardAndDiscoveryCancelOnClose(t *testing.T) {
	sh, err := NewShell(ShellConfig{
		DataDir:     t.TempDir(),
		TerminalDir: t.TempDir(),
		ConnFactory: pipeConnFactory,
	})
	if err != nil {
		t.Fatalf("NewShell: %v", err)
	}
	defer func() { _ = sh.Close() }()

	tt := ui.NewTester(func() {
		sh.uiCtx.Bind(ui.Current())
	}, 200, 100)
	tt.Frame()

	origFactory := termBackWSLCheckerFactory
	defer func() { termBackWSLCheckerFactory = origFactory }()

	var checkedDistro atomic.Value
	termBackWSLCheckerFactory = func() termback.WSLRunningChecker {
		return termback.WSLRunningCheckerFunc(func(_ context.Context, distro string) (bool, error) {
			checkedDistro.Store(distro)
			return false, nil
		})
	}

	wslTab, err := sh.workspace.OpenTabWithTitle(context.Background(), termcontract.SessionLaunchSpec{
		Host:      termcontract.HostWSL,
		WSLDistro: "Ubuntu-24.04",
		CWD:       "/home/dev/repo",
	}, "WSL Pane")
	if err != nil {
		t.Fatalf("OpenTabWithTitle: %v", err)
	}
	paneID := wslTab.ActivePaneID
	key := paneSwarmKey(paneID)

	st := sh.swarmStateFor(key)
	st.Snapshot.Set(swarmcore.Snapshot{
		HasSwarm: true,
		Status:   swarmcore.StatusLive,
		Members: []swarmcore.Member{{
			Name:           "worker-a",
			ConversationID: "conv-w1",
			Role:           "worker",
		}},
	})
	st.SelectedWorker.Set("worker-a")
	sh.swarmMu.Lock()
	if sh.paneSwarmWatchers == nil {
		sh.paneSwarmWatchers = make(map[string]*paneSwarmEntry)
	}
	sh.paneSwarmWatchers[key] = &paneSwarmEntry{
		appDataRoot:       `\\wsl.localhost\Ubuntu-24.04\home\dev\.gemini\antigravity-cli`,
		providerSessionID: "coord-1",
	}
	sh.swarmMu.Unlock()

	sh.fetchPaneSwarmWorkerTranscriptAsync(paneID, "worker-a")
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		tt.Frame()
		if st.WorkerError.Peek() != "" && !st.WorkerLoading.Peek() {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if got, _ := checkedDistro.Load().(string); got != "Ubuntu-24.04" {
		t.Fatalf("WSL checker distro = %q, want Ubuntu-24.04", got)
	}
	if errMsg := st.WorkerError.Peek(); !strings.Contains(errMsg, "stopped") {
		t.Fatalf("expected stopped-distro WorkerError, got %q", errMsg)
	}

	sh.stopPaneSwarm(paneID)

	probeStarted := make(chan struct{}, 1)
	probeCancelled := make(chan struct{}, 1)
	termBackWSLCheckerFactory = func() termback.WSLRunningChecker {
		return termback.WSLRunningCheckerFunc(func(ctx context.Context, _ string) (bool, error) {
			select {
			case probeStarted <- struct{}{}:
			default:
			}
			<-ctx.Done()
			select {
			case probeCancelled <- struct{}{}:
			default:
			}
			return false, ctx.Err()
		})
	}

	sh.ensurePaneSwarmDiscoveryAsync(paneID)
	select {
	case <-probeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for pane swarm discovery probe to start")
	}
	sh.stopPaneSwarm(paneID)
	select {
	case <-probeCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("stopPaneSwarm did not cancel in-flight ensurePaneSwarmDiscoveryAsync context")
	}

	if err := sh.CloseTab(wslTab.ID); err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
	root := t.TempDir()
	trPath := filepath.Join(root, "brain", "closed-swarm-1", ".system_generated", "logs", "transcript.jsonl")
	sh.attachPaneSwarmFromTranscript(paneID, trPath)
	sh.ensurePaneSwarmDiscoveryAsync(paneID)
	if sh.swarmStateIfExists(key) != nil {
		t.Fatal("attachPaneSwarmFromTranscript created state for closed pane")
	}
	sh.swarmMu.Lock()
	leakedEntry := sh.paneSwarmWatchers[key]
	sh.swarmMu.Unlock()
	if leakedEntry != nil {
		t.Fatal("ensurePaneSwarmDiscoveryAsync/attach leaked watcher entry for closed pane")
	}
}

func TestChannelHostRPCAndStatusEvent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := ipc.NewServer(ipc.ServerConfig{ServerName: "neowarpd-channel-test"})
	defer srv.CloseConnections()

	var gotConfigure ChannelConfigureParams
	var gotTest ChannelTestParams
	var gotWatchStart ChannelWatchStartParams
	var gotWatchStop ChannelWatchStopParams

	srv.Register(MethodChannelList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return ChannelListResult{
			Channels: []ChannelSummary{
				{
					ID:          "relay-1",
					DisplayName: "Relay One",
					Enabled:     true,
					State:       "connected",
					LatencyMs:   15,
					ConfigSchema: []ChannelConfigField{
						{Key: "endpoint", Type: "string", Required: true, LabelKey: "Endpoint"},
						{Key: "token", Type: "secret", Required: true, LabelKey: "Token"},
					},
					Settings:          map[string]any{"endpoint": "https://relay.example"},
					ConfiguredSecrets: []string{"token"},
					AllowedSenders:    []string{"user-1"},
					ActiveWatches:     1,
				},
			},
		}, nil
	})
	srv.Register(MethodChannelConfigure, func(_ context.Context, raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &gotConfigure); err != nil {
			return nil, err
		}
		return ChannelConfigureResult{OK: true, State: "connected", Message: "saved"}, nil
	})
	srv.Register(MethodChannelTest, func(_ context.Context, raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &gotTest); err != nil {
			return nil, err
		}
		return ChannelTestResult{OK: true, LatencyMs: 21, Message: "ok"}, nil
	})
	srv.Register(MethodChannelPairingCreate, func(_ context.Context, raw json.RawMessage) (any, error) {
		var p ChannelPairingCreateParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		return ChannelPairingCreateResult{Code: "123456", ExpiresAt: "2026-12-30T02:00:00Z"}, nil
	})
	srv.Register(MethodChannelWatchStart, func(_ context.Context, raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &gotWatchStart); err != nil {
			return nil, err
		}
		return ChannelWatchStartResult{WatchID: "watch-1", ExternalThreadID: "th-9", Active: true}, nil
	})
	srv.Register(MethodChannelWatchStop, func(_ context.Context, raw json.RawMessage) (any, error) {
		if err := json.Unmarshal(raw, &gotWatchStop); err != nil {
			return nil, err
		}
		return ChannelWatchStopResult{OK: true, Stopped: 1}, nil
	})
	srv.Register(MethodChannelWatchList, func(_ context.Context, _ json.RawMessage) (any, error) {
		return ChannelWatchListResult{
			Watches: []ChannelWatchSummary{
				{
					WatchID:          "watch-1",
					ChannelID:        "relay-1",
					SourceKind:       "board",
					SourceID:         "board-1",
					ExternalThreadID: "th-9",
					RefreshSec:       5,
				},
			},
		}, nil
	})
	srv.Register(rpcv1.MethodEventSubscribe, func(callCtx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Topic string `json:"topic"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Topic != "" {
			_ = srv.SubscribeConn(callCtx, p.Topic)
		}
		return map[string]any{"ok": true}, nil
	})

	host, err := NewADEHost(ADEHostConfig{
		DataDir: t.TempDir(),
		DaemonDialer: func(_ context.Context, _ ipc.Endpoint, cfg ipc.ClientConfig) (*ipc.Client, error) {
			cSide, sSide := net.Pipe()
			go func() {
				_ = srv.ServeConn(ctx, sSide)
			}()
			return ipc.NewClient(cSide, cfg), nil
		},
	})
	if err != nil {
		t.Fatalf("NewADEHost: %v", err)
	}
	defer func() { _ = host.Close(context.Background()) }()

	statusCh := make(chan ChannelStatusEvent, 2)
	host.SetChannelStatusHook(func(ev ChannelStatusEvent) {
		select {
		case statusCh <- ev:
		default:
		}
	})

	ep := ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: `\\.\pipe\neowarp-channel-rpc-test`}
	cli, err := host.ConnectDaemon(ctx, &ep)
	if err != nil {
		t.Fatalf("ConnectDaemon: %v", err)
	}

	channels, err := host.ListChannels(ctx, false)
	if err != nil || len(channels) != 1 || channels[0].ID != "relay-1" {
		t.Fatalf("ListChannels = (%+v, %v)", channels, err)
	}
	cfgRes, err := host.ConfigureChannel(ctx, ChannelConfigureParams{
		ChannelID:      "relay-1",
		Enabled:        true,
		Settings:       map[string]any{"endpoint": "https://relay.example"},
		Secrets:        map[string]string{"token": "sec-1"},
		AllowedSenders: []string{"user-1"},
	})
	if err != nil || !cfgRes.OK || gotConfigure.Secrets["token"] != "sec-1" {
		t.Fatalf("ConfigureChannel = (%+v, %v), params=%+v", cfgRes, err, gotConfigure)
	}
	testRes, err := host.TestChannel(ctx, ChannelTestParams{
		ChannelID: "relay-1",
		Settings:  map[string]any{"endpoint": "https://relay.example"},
	})
	if err != nil || !testRes.OK || testRes.LatencyMs != 21 || gotTest.ChannelID != "relay-1" {
		t.Fatalf("TestChannel = (%+v, %v)", testRes, err)
	}
	pairRes, err := host.CreateChannelPairing(ctx, "relay-1")
	if err != nil || pairRes.Code != "123456" {
		t.Fatalf("CreateChannelPairing = (%+v, %v)", pairRes, err)
	}
	startRes, err := host.StartChannelWatch(ctx, ChannelWatchStartParams{
		ChannelID:        "relay-1",
		SourceKind:       "board",
		SourceID:         "board-1",
		ExternalThreadID: "th-9",
	})
	if err != nil || !startRes.Active || startRes.WatchID != "watch-1" || gotWatchStart.SourceID != "board-1" {
		t.Fatalf("StartChannelWatch = (%+v, %v)", startRes, err)
	}
	watches, err := host.ListChannelWatches(ctx, ChannelWatchListParams{SourceKind: "board"}, false)
	if err != nil || len(watches) != 1 || watches[0].WatchID != "watch-1" {
		t.Fatalf("ListChannelWatches = (%+v, %v)", watches, err)
	}
	stopRes, err := host.StopChannelWatch(ctx, ChannelWatchStopParams{WatchID: "watch-1", ChannelID: "relay-1"})
	if err != nil || !stopRes.OK || stopRes.Stopped != 1 || gotWatchStop.WatchID != "watch-1" {
		t.Fatalf("StopChannelWatch = (%+v, %v)", stopRes, err)
	}

	if err := cli.Call(ctx, rpcv1.MethodEventSubscribe, map[string]any{"topic": ChannelEventTopic}, nil); err != nil {
		t.Fatalf("event.subscribe channel: %v", err)
	}
	srv.NotifyTopic(ChannelEventTopic, "channel.action", map[string]any{
		"channel_id": "relay-1",
		"action_id":  "refresh",
	})
	srv.NotifyTopic(ChannelEventTopic, MethodChannelStatusEvent, ChannelStatusEvent{
		ChannelID:     "relay-1",
		State:         "error",
		StatusMessage: "auth expired",
		LatencyMs:     0,
	})
	select {
	case ev := <-statusCh:
		if ev.ChannelID != "relay-1" || ev.State != "error" || ev.StatusMessage != "auth expired" {
			t.Fatalf("unexpected channel status event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for channel.status event")
	}
	select {
	case extra := <-statusCh:
		t.Fatalf("unexpected extra channel status event from channel.action: %+v", extra)
	case <-time.After(50 * time.Millisecond):
	}
}
