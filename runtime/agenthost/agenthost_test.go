package agenthost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type fakeLiveSession struct {
	id         string
	instanceID int64
	cfg        adapters.SessionConfig

	mu              sync.Mutex
	closed          bool
	closeCount      int
	sentReqs        []adapters.PromptRequest
	interruptCount  int
	compactInstrs   []string
	models          [][2]string
	modes           []adapters.PermissionMode
	planModes       []bool
	reasonings      []string
	reverts         []string
	titles          []string
	commands        []adapters.SlashCommand
	liveModels      []catalog.ModelInfo
	sendFn          func(ctx context.Context, s *fakeLiveSession, req adapters.PromptRequest) error
	compactFn       func(ctx context.Context, s *fakeLiveSession, instructions string) error
	onCloseNotifyCh chan struct{}
}

func (f *fakeLiveSession) SessionID() string { return f.id }

func (f *fakeLiveSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	f.mu.Lock()
	f.sentReqs = append(f.sentReqs, req)
	fn := f.sendFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, f, req)
	}
	return nil
}

func (f *fakeLiveSession) Interrupt(_ context.Context) error {
	f.mu.Lock()
	f.interruptCount++
	f.mu.Unlock()
	return nil
}

func (f *fakeLiveSession) SetModel(_ context.Context, model, effort string) error {
	f.mu.Lock()
	f.models = append(f.models, [2]string{model, effort})
	f.mu.Unlock()
	return nil
}

func (f *fakeLiveSession) SetPermissionMode(_ context.Context, mode adapters.PermissionMode) error {
	f.mu.Lock()
	f.modes = append(f.modes, mode)
	f.mu.Unlock()
	return nil
}

func (f *fakeLiveSession) SetPlanMode(_ context.Context, enabled bool) error {
	f.mu.Lock()
	f.planModes = append(f.planModes, enabled)
	f.mu.Unlock()
	return nil
}

func (f *fakeLiveSession) SetReasoning(_ context.Context, effort string) error {
	f.mu.Lock()
	f.reasonings = append(f.reasonings, effort)
	f.mu.Unlock()
	return nil
}

func (f *fakeLiveSession) Compact(ctx context.Context, instructions string) error {
	f.mu.Lock()
	f.compactInstrs = append(f.compactInstrs, instructions)
	fn := f.compactFn
	f.mu.Unlock()
	if fn != nil {
		return fn(ctx, f, instructions)
	}
	return nil
}

func (f *fakeLiveSession) ListCommands(_ context.Context) ([]adapters.SlashCommand, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]adapters.SlashCommand(nil), f.commands...), nil
}

func (f *fakeLiveSession) ListModels(_ context.Context) ([]catalog.ModelInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]catalog.ModelInfo(nil), f.liveModels...), nil
}

func (f *fakeLiveSession) Revert(_ context.Context, turnID string) error {
	f.mu.Lock()
	f.reverts = append(f.reverts, turnID)
	f.mu.Unlock()
	return nil
}

func (f *fakeLiveSession) SetTitle(_ context.Context, title string) error {
	f.mu.Lock()
	f.titles = append(f.titles, title)
	f.mu.Unlock()
	return nil
}

func (f *fakeLiveSession) Close(_ context.Context) error {
	f.mu.Lock()
	f.closed = true
	f.closeCount++
	ch := f.onCloseNotifyCh
	f.onCloseNotifyCh = nil
	f.mu.Unlock()
	if ch != nil {
		close(ch)
	}
	return nil
}

func (f *fakeLiveSession) isClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

type minimalLiveSession struct {
	id         string
	lastModel  string
	lastEffort string
	lastMode   adapters.PermissionMode
	closed     atomic.Bool
}

func (m *minimalLiveSession) SessionID() string { return m.id }

func (m *minimalLiveSession) Send(_ context.Context, _ adapters.PromptRequest) error { return nil }

func (m *minimalLiveSession) Interrupt(_ context.Context) error { return nil }

func (m *minimalLiveSession) SetModel(_ context.Context, model, effort string) error {
	m.lastModel = model
	m.lastEffort = effort
	return nil
}

func (m *minimalLiveSession) SetPermissionMode(_ context.Context, mode adapters.PermissionMode) error {
	m.lastMode = mode
	return nil
}

func (m *minimalLiveSession) Close(_ context.Context) error {
	m.closed.Store(true)
	return nil
}

type funcAdapter struct {
	provider string
	openFn   func(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error)
}

func (a *funcAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "test-" + a.provider, Provider: a.provider}
}

func (a *funcAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return a.openFn(ctx, cfg)
}

func (a *funcAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func startInProcessHost(
	t *testing.T,
	name string,
	cfg ServerConfig,
) (*Server, ipc.Endpoint, func()) {
	t.Helper()
	dir := t.TempDir()
	ep, err := ipc.NamedEndpoint(dir, name)
	if err != nil {
		t.Fatalf("NamedEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	cfg.Endpoint = ln.Endpoint()
	if cfg.Version == "" {
		cfg.Version = "1.0.0-test"
	}
	if cfg.BinaryHash == "" {
		cfg.BinaryHash = "abcdef0123456789"
	}
	ctx, cancel := context.WithCancel(context.Background())
	userIdle := cfg.OnIdleExit
	cfg.OnIdleExit = func() {
		if userIdle != nil {
			userIdle()
		}
		cancel()
	}
	srv := NewServer(cfg)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.IPCServer().Serve(ctx, ln)
	}()
	cleanup := func() {
		cancel()
		_ = ln.Close()
		srv.Close()
		<-done
	}
	return srv, ln.Endpoint(), cleanup
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestMidTurnStreamSurvivesDetachDisconnectAndRingReplayInExactOrder(t *testing.T) {
	const totalDeltas = 32
	part1Done := make(chan struct{})
	releaseDetachedBurst := make(chan struct{})
	detachedBurstDone := make(chan struct{})
	releaseFinalBurst := make(chan struct{})

	var sessInst *fakeLiveSession
	factory := func(provider string) (adapters.Adapter, error) {
		return &funcAdapter{
			provider: provider,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				s := &fakeLiveSession{
					id:         "prov-sess-stream-1",
					instanceID: 1,
					cfg:        cfg,
					sendFn: func(runCtx context.Context, fs *fakeLiveSession, _ adapters.PromptRequest) error {
						fs.cfg.OnEvent(adapters.SessionEvent{
							Kind:      adapters.EventTurnStarted,
							SessionID: fs.id,
							TurnID:    "turn-1",
						})
						for i := 1; i <= 5; i++ {
							fs.cfg.OnEvent(adapters.SessionEvent{
								Kind:      adapters.EventTextDelta,
								SessionID: fs.id,
								TurnID:    "turn-1",
								Delta:     fmt.Sprintf("tok-%02d", i),
							})
						}
						close(part1Done)

						select {
						case <-releaseDetachedBurst:
						case <-runCtx.Done():
							return runCtx.Err()
						}

						fs.cfg.OnEvent(adapters.SessionEvent{
							Kind:      adapters.EventCompactionStart,
							SessionID: fs.id,
							TurnID:    "turn-1",
						})
						for i := 6; i <= 20; i++ {
							fs.cfg.OnEvent(adapters.SessionEvent{
								Kind:      adapters.EventTextDelta,
								SessionID: fs.id,
								TurnID:    "turn-1",
								Delta:     fmt.Sprintf("tok-%02d", i),
							})
						}
						fs.cfg.OnEvent(adapters.SessionEvent{
							Kind:      adapters.EventCompaction,
							SessionID: fs.id,
							TurnID:    "turn-1",
							Detail:    "compacted",
						})
						fs.cfg.OnEvent(adapters.SessionEvent{
							Kind:      adapters.EventUsage,
							SessionID: fs.id,
							TurnID:    "turn-1",
							Usage: &adapters.TokenUsage{
								InputTokens:          100,
								OutputTokens:         50,
								PreserveContext:      true,
								AuthoritativeContext: true,
								TurnCumulative:       true,
							},
						})
						close(detachedBurstDone)

						select {
						case <-releaseFinalBurst:
						case <-runCtx.Done():
							return runCtx.Err()
						}

						for i := 21; i <= totalDeltas; i++ {
							fs.cfg.OnEvent(adapters.SessionEvent{
								Kind:      adapters.EventTextDelta,
								SessionID: fs.id,
								TurnID:    "turn-1",
								Delta:     fmt.Sprintf("tok-%02d", i),
							})
						}
						fs.cfg.OnEvent(adapters.SessionEvent{
							Kind:       adapters.EventTurnCompleted,
							SessionID:  fs.id,
							TurnID:     "turn-1",
							StopReason: "end_turn",
						})
						return nil
					},
				}
				sessInst = s
				return s, nil
			},
		}, nil
	}

	_, ep, cleanup := startInProcessHost(t, "agent-stream", ServerConfig{
		GraceTimeout:   10 * time.Second,
		IdleTimeout:    10 * time.Second,
		AdapterFactory: factory,
	})
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	mgr1 := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	cli1, err := mgr1.EnsureConnected(ctx)
	if err != nil {
		t.Fatalf("EnsureConnected: %v", err)
	}
	for _, feat := range []string{FeatureDetachV1, FeatureRingReplayV1, FeatureWarmIdleV1, FeatureReloadV1} {
		if !cli1.HasFeature(feat) {
			t.Fatalf("missing required hello feature %q", feat)
		}
	}

	var mu sync.Mutex
	var allEvents []adapters.SessionEvent
	recordEvent := func(ev adapters.SessionEvent) {
		mu.Lock()
		allEvents = append(allEvents, ev)
		mu.Unlock()
	}

	rs1, _, reused, err := mgr1.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "chat-sess-1",
		Provider:   "codex",
		Config:     adapters.SessionConfig{CWD: t.TempDir()},
		Hooks:      SessionHooks{OnEvent: recordEvent},
	})
	if err != nil || reused {
		t.Fatalf("OpenOrReattach initial: reused=%v err=%v", reused, err)
	}
	ref := rs1.HostRef()

	sendDone := make(chan error, 1)
	go func() {
		sendDone <- rs1.Send(ctx, adapters.PromptRequest{Text: "hello stream"})
	}()

	<-part1Done
	waitUntil(t, 3*time.Second, "client 1 to receive initial 6 events", func() bool {
		return rs1.LastSeq() >= 6
	})

	lastSeqBeforeDetach := rs1.LastSeq()
	if err := rs1.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	mgr1.Close()

	if sessInst.isClosed() {
		t.Fatal("underlying session was closed on detach")
	}

	close(releaseDetachedBurst)
	<-detachedBurstDone

	mgr2 := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr2.Close()

	close(releaseFinalBurst)

	rs2, attachRes, reused2, err := mgr2.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "chat-sess-1",
		Provider:   "codex",
		Ref:        &ref,
		AfterSeq:   lastSeqBeforeDetach,
		Hooks:      SessionHooks{OnEvent: recordEvent},
	})
	if err != nil || !reused2 {
		t.Fatalf("OpenOrReattach after detach: reused=%v err=%v", reused2, err)
	}
	if attachRes.HostedID != ref.HostedID {
		t.Fatalf("HostedID changed across reattach: got %q want %q", attachRes.HostedID, ref.HostedID)
	}

	const wantTotalEvents = 1 + totalDeltas + 3 + 1
	waitUntil(t, 5*time.Second, "client 2 to receive all events through turn_completed", func() bool {
		mu.Lock()
		n := len(allEvents)
		mu.Unlock()
		return n >= wantTotalEvents && rs2.LastSeq() == wantTotalEvents
	})

	mu.Lock()
	got := append([]adapters.SessionEvent(nil), allEvents...)
	mu.Unlock()

	if len(got) != wantTotalEvents {
		t.Fatalf("total events = %d, want %d", len(got), wantTotalEvents)
	}
	if got[0].Kind != adapters.EventTurnStarted {
		t.Fatalf("event[0] = %q, want turn_started", got[0].Kind)
	}
	if got[len(got)-1].Kind != adapters.EventTurnCompleted {
		t.Fatalf("last event = %q, want turn_completed", got[len(got)-1].Kind)
	}

	deltaIdx := 0
	var gotUsage *adapters.TokenUsage
	sawCompStart, sawCompEnd := false, false
	for _, ev := range got {
		switch ev.Kind {
		case adapters.EventTextDelta:
			deltaIdx++
			want := fmt.Sprintf("tok-%02d", deltaIdx)
			if ev.Delta != want {
				t.Fatalf("delta[%d] = %q, want %q", deltaIdx, ev.Delta, want)
			}
		case adapters.EventCompactionStart:
			sawCompStart = true
		case adapters.EventCompaction:
			sawCompEnd = true
		case adapters.EventUsage:
			gotUsage = ev.Usage
		}
	}
	if deltaIdx != totalDeltas {
		t.Fatalf("received %d text deltas, want %d", deltaIdx, totalDeltas)
	}
	if !sawCompStart || !sawCompEnd {
		t.Fatalf("compaction events lost: start=%v end=%v", sawCompStart, sawCompEnd)
	}
	if gotUsage == nil || !gotUsage.PreserveContext || !gotUsage.AuthoritativeContext || !gotUsage.TurnCumulative {
		t.Fatalf("TokenUsage non-JSON flags not preserved across IPC: %+v", gotUsage)
	}

	select {
	case <-sendDone:
	case <-time.After(2 * time.Second):
	}
}

func TestWarmIdleSessionSurvivesDetachAndReusesExactUnderlyingInstance(t *testing.T) {
	var openCount atomic.Int64
	var mu sync.Mutex
	var created []*fakeLiveSession

	factory := func(provider string) (adapters.Adapter, error) {
		return &funcAdapter{
			provider: provider,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				n := openCount.Add(1)
				s := &fakeLiveSession{
					id:         fmt.Sprintf("prov-warm-%d", n),
					instanceID: n,
					cfg:        cfg,
					sendFn: func(_ context.Context, fs *fakeLiveSession, req adapters.PromptRequest) error {
						fs.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, SessionID: fs.id})
						fs.cfg.OnEvent(adapters.SessionEvent{
							Kind:      adapters.EventTextDelta,
							SessionID: fs.id,
							Delta:     fmt.Sprintf("inst=%d:%s", fs.instanceID, req.Text),
						})
						fs.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, SessionID: fs.id})
						return nil
					},
				}
				mu.Lock()
				created = append(created, s)
				mu.Unlock()
				return s, nil
			},
		}, nil
	}

	dataDir := t.TempDir()
	_, ep, cleanup := startInProcessHost(t, "agent-warm", ServerConfig{
		GraceTimeout:   10 * time.Second,
		IdleTimeout:    10 * time.Second,
		AdapterFactory: factory,
	})
	defer cleanup()

	leasePath, err := ipc.WriteHostLease(dataDir, ipc.HostLease{
		Role:            "agent",
		Version:         "1.0.0-test",
		BinaryHash:      "abcdef0123456789",
		ProtocolVersion: ProtocolVersion,
		EndpointKind:    string(ep.Kind),
		EndpointAddress: ep.Address,
	})
	if err != nil {
		t.Fatalf("WriteHostLease: %v", err)
	}
	defer ipc.RemoveHostLease(leasePath)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr1 := NewManager(ManagerConfig{DataDir: dataDir, DefaultEndpoint: &ep})
	var got1 []string
	var evMu sync.Mutex
	rs1, _, reused1, err := mgr1.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "warm-key-1",
		Provider:   "claude",
		Config:     adapters.SessionConfig{CWD: t.TempDir()},
		Hooks: SessionHooks{OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventTextDelta {
				evMu.Lock()
				got1 = append(got1, ev.Delta)
				evMu.Unlock()
			}
		}},
	})
	if err != nil || reused1 {
		t.Fatalf("initial open: reused=%v err=%v", reused1, err)
	}
	hostedID1 := rs1.HostedID()
	if err := rs1.Send(ctx, adapters.PromptRequest{Text: "turn1"}); err != nil {
		t.Fatalf("Send turn1: %v", err)
	}
	waitUntil(t, 3*time.Second, "turn1 complete", func() bool {
		return rs1.LastSeq() >= 3
	})
	seqAfterTurn1 := rs1.LastSeq()

	if err := rs1.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	mgr1.Close()

	mgr2 := NewManager(ManagerConfig{DataDir: dataDir})
	defer mgr2.Close()

	var got2 []string
	rs2, attachRes2, reused2, err := mgr2.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "warm-key-1",
		Provider:   "claude",
		AfterSeq:   seqAfterTurn1,
		Hooks: SessionHooks{OnEvent: func(ev adapters.SessionEvent) {
			if ev.Kind == adapters.EventTextDelta {
				evMu.Lock()
				got2 = append(got2, ev.Delta)
				evMu.Unlock()
			}
		}},
	})
	if err != nil || !reused2 {
		t.Fatalf("reattach warm idle session: reused=%v err=%v", reused2, err)
	}
	if rs2.HostedID() != hostedID1 || rs2.SessionID() != "prov-warm-1" {
		t.Fatalf("session identity mismatch: hosted=%q prov=%q", rs2.HostedID(), rs2.SessionID())
	}
	if attachRes2.Busy {
		t.Fatal("warm idle session should report Busy=false")
	}
	if openCount.Load() != 1 {
		t.Fatalf("openCount = %d, want 1 (zero cold restarts)", openCount.Load())
	}

	if err := rs2.Send(ctx, adapters.PromptRequest{Text: "turn2"}); err != nil {
		t.Fatalf("Send turn2: %v", err)
	}
	waitUntil(t, 3*time.Second, "turn2 output", func() bool {
		evMu.Lock()
		defer evMu.Unlock()
		return len(got2) == 1 && got2[0] == "inst=1:turn2"
	})
	if openCount.Load() != 1 {
		t.Fatalf("openCount after turn2 = %d, want 1", openCount.Load())
	}
}

func TestPendingInboundApprovalSurvivesDetachAndReattach(t *testing.T) {
	inboundTriggered := make(chan struct{})
	decisionResultCh := make(chan adapters.InboundDecision, 1)
	decisionErrCh := make(chan error, 1)

	factory := func(provider string) (adapters.Adapter, error) {
		return &funcAdapter{
			provider: provider,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				return &fakeLiveSession{
					id:         "prov-inb-1",
					instanceID: 1,
					cfg:        cfg,
					sendFn: func(runCtx context.Context, fs *fakeLiveSession, _ adapters.PromptRequest) error {
						fs.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, SessionID: fs.id})
						close(inboundTriggered)
						dec, err := fs.cfg.OnInboundRequest(runCtx, adapters.InboundRequest{
							RequestID:               "req-approve-42",
							Kind:                    "approval",
							ToolName:                "bash",
							ToolUseID:               "tu-1",
							RequiresUserInteraction: true,
							Payload:                 json.RawMessage(`{"cmd":"go test ./..."}`),
						})
						if err != nil {
							decisionErrCh <- err
							return err
						}
						decisionResultCh <- dec
						fs.cfg.OnEvent(adapters.SessionEvent{
							Kind:      adapters.EventTextDelta,
							SessionID: fs.id,
							Delta:     "approved-and-ran",
						})
						fs.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, SessionID: fs.id})
						return nil
					},
				}, nil
			},
		}, nil
	}

	_, ep, cleanup := startInProcessHost(t, "agent-inbound", ServerConfig{
		GraceTimeout:   10 * time.Second,
		IdleTimeout:    10 * time.Second,
		AdapterFactory: factory,
	})
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	mgr1 := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	client1SawPrompt := make(chan adapters.InboundRequest, 1)
	rs1, _, _, err := mgr1.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "inbound-sess-1",
		Provider:   "claude",
		Hooks: SessionHooks{
			OnInboundRequest: func(reqCtx context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
				client1SawPrompt <- req
				<-reqCtx.Done()
				return adapters.InboundDecision{}, reqCtx.Err()
			},
		},
	})
	if err != nil {
		t.Fatalf("OpenOrReattach client1: %v", err)
	}
	ref := rs1.HostRef()

	go func() {
		_ = rs1.Send(ctx, adapters.PromptRequest{Text: "run command"})
	}()

	<-inboundTriggered
	select {
	case req := <-client1SawPrompt:
		if req.RequestID != "req-approve-42" || req.ToolName != "bash" {
			t.Fatalf("unexpected inbound req on client1: %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for inbound request on client1")
	}

	seqBeforeDetach := rs1.LastSeq()
	if err := rs1.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	mgr1.Close()

	time.Sleep(80 * time.Millisecond)
	select {
	case err := <-decisionErrCh:
		t.Fatalf("inbound request was prematurely aborted on detach: %v", err)
	case dec := <-decisionResultCh:
		t.Fatalf("inbound request unexpectedly resolved while detached: %+v", dec)
	default:
	}

	mgr2 := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr2.Close()

	completedCh := make(chan struct{}, 1)
	client2SawPrompt := make(chan adapters.InboundRequest, 1)
	rs2, attachRes, reused, err := mgr2.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "inbound-sess-1",
		Provider:   "claude",
		Ref:        &ref,
		AfterSeq:   seqBeforeDetach,
		Hooks: SessionHooks{
			OnEvent: func(ev adapters.SessionEvent) {
				if ev.Kind == adapters.EventTurnCompleted {
					select {
					case completedCh <- struct{}{}:
					default:
					}
				}
			},
			OnInboundRequest: func(_ context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
				client2SawPrompt <- req
				return adapters.InboundDecision{
					Allow:           true,
					AllowForSession: true,
					OptionID:        "allow-once",
				}, nil
			},
		},
	})
	if err != nil || !reused {
		t.Fatalf("OpenOrReattach client2: reused=%v err=%v", reused, err)
	}
	defer func() { _ = rs2.Close(context.Background()) }()

	if len(attachRes.PendingInbound) != 1 || attachRes.PendingInbound[0].RequestID != "req-approve-42" {
		t.Fatalf("AttachResult.PendingInbound = %+v, want [req-approve-42]", attachRes.PendingInbound)
	}

	select {
	case req := <-client2SawPrompt:
		if req.RequestID != "req-approve-42" {
			t.Fatalf("unexpected inbound req on client2: %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for pending inbound replay on client2")
	}

	select {
	case err := <-decisionErrCh:
		t.Fatalf("adapter received inbound error: %v", err)
	case dec := <-decisionResultCh:
		if !dec.Allow || !dec.AllowForSession || dec.OptionID != "allow-once" {
			t.Fatalf("unexpected decision received by adapter: %+v", dec)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for adapter to receive approval decision")
	}

	select {
	case <-completedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn completion after inbound approval")
	}
}

func TestAgentCloseImmediatelyTearsDownSession(t *testing.T) {
	closedCh := make(chan struct{})
	var inst *fakeLiveSession
	factory := func(provider string) (adapters.Adapter, error) {
		return &funcAdapter{
			provider: provider,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				inst = &fakeLiveSession{
					id:              "prov-close-1",
					cfg:             cfg,
					onCloseNotifyCh: closedCh,
				}
				return inst, nil
			},
		}, nil
	}

	_, ep, cleanup := startInProcessHost(t, "agent-close", ServerConfig{
		GraceTimeout:   30 * time.Second,
		IdleTimeout:    30 * time.Second,
		AdapterFactory: factory,
	})
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()

	rs, _, _, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "close-sess-1",
		Provider:   "codex",
	})
	if err != nil {
		t.Fatalf("OpenOrReattach: %v", err)
	}
	ref := rs.HostRef()

	if err := rs.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("underlying LiveSession.Close was not called on agent.close")
	}

	cli, err := mgr.EnsureConnected(ctx)
	if err != nil {
		t.Fatalf("EnsureConnected: %v", err)
	}
	list, err := cli.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list.Sessions) != 0 {
		t.Fatalf("expected 0 sessions after agent.close, got %+v", list.Sessions)
	}
	if _, _, err := mgr.AttachExisting(ctx, ref, 0, SessionHooks{}); err == nil {
		t.Fatal("expected AttachExisting to fail after agent.close")
	}
}

func TestOrphanGraceTimeoutReapsDetachedSessionAndIdleExits(t *testing.T) {
	closedCh := make(chan struct{})
	var idleFired atomic.Bool

	factory := func(provider string) (adapters.Adapter, error) {
		return &funcAdapter{
			provider: provider,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				return &fakeLiveSession{
					id:              "prov-orphan-1",
					cfg:             cfg,
					onCloseNotifyCh: closedCh,
				}, nil
			},
		}, nil
	}

	_, ep, cleanup := startInProcessHost(t, "agent-orphan", ServerConfig{
		GraceTimeout:   120 * time.Millisecond,
		IdleTimeout:    120 * time.Millisecond,
		AdapterFactory: factory,
		OnIdleExit: func() {
			idleFired.Store(true)
		},
	})
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	rs, _, _, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "orphan-sess-1",
		Provider:   "codex",
	})
	if err != nil {
		t.Fatalf("OpenOrReattach: %v", err)
	}
	if err := rs.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	mgr.Close()

	select {
	case <-closedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("orphaned detached session was not reaped after grace timeout")
	}
	waitUntil(t, 3*time.Second, "server idle exit callback", func() bool {
		return idleFired.Load()
	})
}

func TestCapabilitiesErrorsReloadConfigAndMultiHostLeaseDiscovery(t *testing.T) {
	var fullInst *fakeLiveSession
	var minInst *minimalLiveSession
	var restoreFailOnce atomic.Bool
	restoreFailOnce.Store(true)

	factory := func(provider string) (adapters.Adapter, error) {
		return &funcAdapter{
			provider: provider,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				if provider == "restore-err" && restoreFailOnce.Swap(false) {
					return nil, fmt.Errorf("resume rejected: %w", adapters.ErrSessionRestoreFailed)
				}
				if provider == "minimal" {
					minInst = &minimalLiveSession{id: "min-1"}
					return minInst, nil
				}
				fullInst = &fakeLiveSession{
					id:  "full-1",
					cfg: cfg,
					commands: []adapters.SlashCommand{
						{Name: "/compact", Description: "Compact conversation"},
						{Name: "/review", Description: "Review diff"},
					},
					liveModels: []catalog.ModelInfo{
						{ID: "gemini-4-neon", DisplayName: "Gemini Neon", ContextWindow: 512000},
					},
				}
				return fullInst, nil
			},
		}, nil
	}

	dataDir := t.TempDir()
	acpDir := filepath.Join(dataDir, "plugins", "acp.d")
	if err := os.MkdirAll(acpDir, 0o755); err != nil {
		t.Fatalf("mkdir acp.d: %v", err)
	}
	if _, err := acp.SetOverlayDir(dataDir); err != nil {
		t.Fatalf("SetOverlayDir: %v", err)
	}
	t.Cleanup(func() { _, _ = acp.SetOverlayDir("") })

	var hookCalls atomic.Int32
	srvOld, epOld, cleanupOld := startInProcessHost(t, "agent-oldhash", ServerConfig{
		BinaryHash:     "111111111111aaaa",
		GraceTimeout:   15 * time.Second,
		IdleTimeout:    15 * time.Second,
		AdapterFactory: factory,
	})
	defer cleanupOld()
	srvOld.RegisterReloadHook("extplugin", func(_ context.Context) (int, error) {
		return int(hookCalls.Add(1)), nil
	})

	_, epNew, cleanupNew := startInProcessHost(t, "agent-newhash", ServerConfig{
		BinaryHash:     "222222222222bbbb",
		GraceTimeout:   15 * time.Second,
		IdleTimeout:    15 * time.Second,
		AdapterFactory: factory,
	})
	defer cleanupNew()

	leaseDir, err := ipc.HostLeaseDir(dataDir)
	if err != nil {
		t.Fatalf("HostLeaseDir: %v", err)
	}
	if err := os.MkdirAll(leaseDir, 0o700); err != nil {
		t.Fatalf("mkdir leaseDir: %v", err)
	}
	exePath, _ := os.Executable()
	now := time.Now().UTC()
	writeSyntheticLease := func(fileName, hash string, ep ipc.Endpoint) {
		t.Helper()
		raw, _ := json.Marshal(ipc.HostLease{
			PID:             os.Getpid(),
			Role:            "agent",
			Version:         "1.0.0-test",
			BinaryHash:      hash,
			ProtocolVersion: ProtocolVersion,
			EndpointKind:    string(ep.Kind),
			EndpointAddress: ep.Address,
			ExePath:         exePath,
			StartedAt:       now.Format(time.RFC3339Nano),
		})
		if err := os.WriteFile(filepath.Join(leaseDir, fileName), raw, 0o600); err != nil {
			t.Fatalf("write lease %s: %v", fileName, err)
		}
	}
	writeSyntheticLease("agent-old-1.json", "111111111111aaaa", epOld)
	writeSyntheticLease("agent-new-2.json", "222222222222bbbb", epNew)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgrOld := NewManager(ManagerConfig{DefaultEndpoint: &epOld})
	rsFull, _, _, err := mgrOld.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-on-old-host",
		Provider:   "codex",
	})
	if err != nil {
		t.Fatalf("open full session: %v", err)
	}

	if !rsFull.Capabilities().Compactor || !rsFull.Capabilities().CommandLister ||
		!rsFull.Capabilities().ModelLister ||
		!rsFull.Capabilities().Reverter || !rsFull.Capabilities().PlanModeSetter ||
		!rsFull.Capabilities().ReasoningSetter {
		t.Fatalf("unexpected capabilities: %+v", rsFull.Capabilities())
	}
	if err := rsFull.SetModel(ctx, "gpt-5", "high"); err != nil {
		t.Fatalf("SetModel: %v", err)
	}
	if err := rsFull.SetPermissionMode(ctx, adapters.PermissionAuto); err != nil {
		t.Fatalf("SetPermissionMode: %v", err)
	}
	if err := rsFull.SetPlanMode(ctx, true); err != nil {
		t.Fatalf("SetPlanMode: %v", err)
	}
	if err := rsFull.SetReasoning(ctx, "max"); err != nil {
		t.Fatalf("SetReasoning: %v", err)
	}
	if err := rsFull.Compact(ctx, "keep tests"); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if err := rsFull.Revert(ctx, "turn-9"); err != nil {
		t.Fatalf("Revert: %v", err)
	}
	if err := rsFull.Interrupt(ctx); err != nil {
		t.Fatalf("Interrupt: %v", err)
	}
	cmds, err := rsFull.ListCommands(ctx)
	if err != nil || len(cmds) != 2 || cmds[0].Name != "/compact" {
		t.Fatalf("ListCommands = (%+v, %v)", cmds, err)
	}
	listedModels, err := rsFull.ListModels(ctx)
	if err != nil || len(listedModels) != 1 || listedModels[0].DisplayName != "Gemini Neon" ||
		listedModels[0].ContextWindow != 512000 {
		t.Fatalf("ListModels = (%+v, %v)", listedModels, err)
	}

	fullInst.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-drain-old"})
	if err := rsFull.Detach(); err != nil {
		t.Fatalf("Detach full: %v", err)
	}
	mgrOld.Close()

	mgrNew := NewManager(ManagerConfig{DataDir: dataDir, DefaultEndpoint: &epNew})
	defer mgrNew.Close()

	_, _, _, restoreErr := mgrNew.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-restore-fail",
		Provider:   "restore-err",
	})
	if !errors.Is(restoreErr, adapters.ErrSessionRestoreFailed) {
		t.Fatalf("expected ErrSessionRestoreFailed across IPC, got %v", restoreErr)
	}

	rsMin, _, _, err := mgrNew.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-on-new-host",
		Provider:   "minimal",
	})
	if err != nil {
		t.Fatalf("open minimal session: %v", err)
	}
	if err := rsMin.Compact(ctx, ""); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("expected ErrUnsupportedCapability for Compact on minimal session, got %v", err)
	}
	if err := rsMin.Revert(ctx, "t1"); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("expected ErrUnsupportedCapability for Revert on minimal session, got %v", err)
	}
	if err := rsMin.SetPlanMode(ctx, true); !errors.Is(err, ErrUnsupportedCapability) {
		t.Fatalf("expected ErrUnsupportedCapability for SetPlanMode on minimal session, got %v", err)
	}
	if err := rsMin.SetReasoning(ctx, "medium"); err != nil {
		t.Fatalf("SetReasoning fallback to SetModel failed: %v", err)
	}
	if minInst.lastEffort != "medium" {
		t.Fatalf("minimal fallback effort = %q, want medium", minInst.lastEffort)
	}

	allLive, err := mgrNew.ListAllLiveSessions(ctx)
	if err != nil {
		t.Fatalf("ListAllLiveSessions: %v", err)
	}
	if len(allLive) != 2 {
		t.Fatalf("expected 2 live sessions across old+new hosts, got %d: %+v", len(allLive), allLive)
	}

	reattachedOld, _, reusedOld, err := mgrNew.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-on-old-host",
		Provider:   "codex",
	})
	if err != nil || !reusedOld {
		t.Fatalf("OpenOrReattach draining old-hash session: reused=%v err=%v", reusedOld, err)
	}
	if reattachedOld.Endpoint().Address != epOld.Address {
		t.Fatalf("reattached endpoint = %q, want old-hash endpoint %q", reattachedOld.Endpoint().Address, epOld.Address)
	}

	overlayJSON := `{"agent":"stagec-custom-acp","command":"echo","base_args":["acp"],` +
		`"model_discovery":"session","instructions":{"strategy":"session-meta","target":"systemPrompt"}}`
	if err := os.WriteFile(filepath.Join(acpDir, "custom.json"), []byte(overlayJSON), 0o600); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
	reloadResults, err := mgrNew.ReloadConfig(ctx)
	if err != nil {
		t.Fatalf("ReloadConfig: %v", err)
	}
	if len(reloadResults) != 2 || !reloadResults[0].OK || reloadResults[0].ACPOverlays != 1 {
		t.Fatalf("expected 2 OK host reload results with 1 ACP overlay, got %+v", reloadResults)
	}
	if hookCalls.Load() != 1 {
		t.Fatalf("expected reload hook invoked once, got %d", hookCalls.Load())
	}
	if _, ok := acp.LookupSpec("stagec-custom-acp"); !ok {
		t.Fatal("expected reloaded ACP overlay spec stagec-custom-acp to be visible")
	}

	cliNew, err := mgrNew.EnsureConnected(ctx)
	if err != nil {
		t.Fatalf("EnsureConnected: %v", err)
	}
	st, err := cliNew.Status(ctx, rsMin.HostedID())
	if err != nil || !st.OK || st.Session == nil || st.Session.HostedID != rsMin.HostedID() {
		t.Fatalf("Status(hosted_id) = (%+v, %v)", st, err)
	}
}

func TestRingBufferTruncationBound(t *testing.T) {
	var inst *fakeLiveSession
	factory := func(provider string) (adapters.Adapter, error) {
		return &funcAdapter{
			provider: provider,
			openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				inst = &fakeLiveSession{id: "ring-1", cfg: cfg}
				return inst, nil
			},
		}, nil
	}

	_, ep, cleanup := startInProcessHost(t, "agent-ring", ServerConfig{
		MaxRingEvents:  16,
		MaxRingBytes:   1 << 20,
		GraceTimeout:   10 * time.Second,
		IdleTimeout:    10 * time.Second,
		AdapterFactory: factory,
	})
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()

	rs, _, _, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "ring-sess",
		Provider:   "codex",
	})
	if err != nil {
		t.Fatalf("OpenOrReattach: %v", err)
	}
	ref := rs.HostRef()
	if err := rs.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}

	for i := 1; i <= 40; i++ {
		inst.cfg.OnEvent(adapters.SessionEvent{
			Kind:  adapters.EventTextDelta,
			Delta: fmt.Sprintf("e-%02d", i),
		})
	}

	rs2, attachRes, err := mgr.AttachExisting(ctx, ref, 0, SessionHooks{})
	if err != nil {
		t.Fatalf("AttachExisting: %v", err)
	}
	defer func() { _ = rs2.Close(context.Background()) }()

	if !attachRes.RingTruncated {
		t.Fatal("expected RingTruncated=true after 40 events in 16-slot ring")
	}
	if len(attachRes.Events) != 16 || attachRes.OldestSeq != 25 || attachRes.LastSeq != 40 {
		t.Fatalf("ring snapshot = len:%d oldest:%d last:%d, want 16/25/40",
			len(attachRes.Events), attachRes.OldestSeq, attachRes.LastSeq)
	}
}

func TestManagerColdStartZeroProcInvariant(t *testing.T) {
	var dialed atomic.Int32
	mgr := NewManager(ManagerConfig{
		DataDir:    t.TempDir(),
		BinaryPath: filepath.Join(t.TempDir(), "missing-neowarp-agent"),
		Dialer: func(ctx context.Context, ep ipc.Endpoint) (*Client, error) {
			dialed.Add(1)
			return Dial(ctx, ep)
		},
	})
	defer mgr.Close()

	if mgr.Available() {
		t.Fatal("expected Available() == false when binary is missing")
	}
	if dialed.Load() != 0 {
		t.Fatalf("NewManager/Available must never dial or spawn (dialed=%d)", dialed.Load())
	}
	res, err := mgr.ReloadConfig(context.Background())
	if err != nil || len(res) != 0 {
		t.Fatalf("ReloadConfig on empty dataDir = (%+v, %v), want empty/nil", res, err)
	}
	if dialed.Load() != 0 {
		t.Fatalf("ReloadConfig with zero live leases must not dial or spawn (dialed=%d)", dialed.Load())
	}
}

func TestHandleOpenCtxSurvivesRPCReturnAndSendFailureResetsBusy(t *testing.T) {
	var (
		mu         sync.Mutex
		openCtxs   []context.Context
		openCount  int
		failMode   string
		lastClosed chan struct{}
	)

	factory := func(provider string) (adapters.Adapter, error) {
		return &funcAdapter{
			provider: provider,
			openFn: func(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
				mu.Lock()
				openCount++
				idx := openCount
				openCtxs = append(openCtxs, ctx)
				closedCh := make(chan struct{})
				lastClosed = closedCh
				mu.Unlock()
				var fs *fakeLiveSession
				fs = &fakeLiveSession{
					id:              fmt.Sprintf("prov-life-%d", idx),
					cfg:             cfg,
					onCloseNotifyCh: closedCh,
					sendFn: func(_ context.Context, _ *fakeLiveSession, req adapters.PromptRequest) error {
						mu.Lock()
						mode := failMode
						mu.Unlock()
						cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-" + req.Text})
						switch mode {
						case "rpc":
							return errors.New("provider rejected prompt")
						case "transport":
							return fmt.Errorf("%w: write |1: The pipe has been ended", adapters.ErrTransportClosed)
						default:
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-" + req.Text, Delta: "ok:" + req.Text})
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-" + req.Text})
							return nil
						}
					},
				}
				return fs, nil
			},
		}, nil
	}

	_, ep, cleanup := startInProcessHost(t, "agent-open-life", ServerConfig{
		GraceTimeout:   10 * time.Second,
		IdleTimeout:    10 * time.Second,
		AdapterFactory: factory,
	})
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()

	rs, _, _, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-life",
		Provider:   "antigravity",
	})
	if err != nil {
		t.Fatalf("OpenOrReattach: %v", err)
	}

	mu.Lock()
	ctx1 := openCtxs[0]
	mu.Unlock()
	if err := ctx1.Err(); err != nil {
		t.Fatalf("Open ctx was cancelled after agent.open RPC returned: %v", err)
	}

	mu.Lock()
	failMode = "rpc"
	mu.Unlock()
	if err := rs.Send(ctx, adapters.PromptRequest{Text: "bad"}); err == nil {
		t.Fatal("expected non-transport Send error")
	}

	cli, err := mgr.EnsureConnected(ctx)
	if err != nil {
		t.Fatalf("EnsureConnected: %v", err)
	}
	listed, err := cli.List(ctx)
	if err != nil || len(listed.Sessions) != 1 {
		t.Fatalf("List after RPC error = (%+v, %v), want 1 live session", listed, err)
	}
	if listed.Sessions[0].Busy {
		t.Fatalf("failed Send must reset Busy=false, got %+v", listed.Sessions[0])
	}

	mu.Lock()
	failMode = ""
	mu.Unlock()
	if err := rs.Send(ctx, adapters.PromptRequest{Text: "good"}); err != nil {
		t.Fatalf("Send good: %v", err)
	}
	if err := rs.Detach(); err != nil {
		t.Fatalf("Detach: %v", err)
	}

	var replayed []adapters.SessionEvent
	var repMu sync.Mutex
	rsReuse, attachRes, reused, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-life",
		Provider:   "antigravity",
		Hooks: SessionHooks{
			OnEvent: func(ev adapters.SessionEvent) {
				repMu.Lock()
				replayed = append(replayed, ev)
				repMu.Unlock()
			},
		},
	})
	if err != nil || !reused {
		t.Fatalf("OpenOrReattach idle reuse = (reused=%v, err=%v)", reused, err)
	}
	if len(attachRes.Events) != 0 {
		t.Fatalf("idle reuse with AfterSeq=0 must not replay historical turn events, got %d", len(attachRes.Events))
	}
	repMu.Lock()
	if len(replayed) != 0 {
		repMu.Unlock()
		t.Fatalf("idle reuse delivered %d stale events", len(replayed))
	}
	repMu.Unlock()

	mu.Lock()
	failMode = "transport"
	closedCh1 := lastClosed
	mu.Unlock()
	sendErr := rsReuse.Send(ctx, adapters.PromptRequest{Text: "broken"})
	if !errors.Is(sendErr, adapters.ErrTransportClosed) {
		t.Fatalf("transport-broken Send = %v, want adapters.ErrTransportClosed", sendErr)
	}
	select {
	case <-closedCh1:
	case <-time.After(2 * time.Second):
		t.Fatal("transport-broken hosted session was not closed and evicted")
	}
	if ctx1.Err() == nil {
		t.Fatal("evicted hosted session must cancel its session/open ctx")
	}
	listedAfter, err := cli.List(ctx)
	if err != nil || len(listedAfter.Sessions) != 0 {
		t.Fatalf("List after transport eviction = (%+v, %v), want 0 sessions", listedAfter, err)
	}
}

func TestStaleHostRolloverIdleEvictBusyReattachAndCurrentJSON(t *testing.T) {
	var (
		mu       sync.Mutex
		oldInsts = make(map[string]*fakeLiveSession)
		oldClose = make(map[string]chan struct{})
		newOpens = make(map[string]int)
	)
	makeFactory := func(hostTag string) AdapterFactory {
		return func(provider string) (adapters.Adapter, error) {
			return &funcAdapter{
				provider: provider,
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					key := cfg.CWD
					closedCh := make(chan struct{})
					fs := &fakeLiveSession{
						id:              hostTag + "-" + filepath.Base(key),
						cfg:             cfg,
						onCloseNotifyCh: closedCh,
					}
					mu.Lock()
					if hostTag == "old" {
						oldInsts[key] = fs
						oldClose[key] = closedCh
					} else {
						newOpens[key]++
					}
					mu.Unlock()
					return fs, nil
				},
			}, nil
		}
	}

	dataDir := t.TempDir()
	_, epOld, cleanupOld := startInProcessHost(t, "agent-stale-old", ServerConfig{
		BinaryHash:     "aaaaaaaaaaaaaaaa",
		GraceTimeout:   15 * time.Second,
		IdleTimeout:    15 * time.Second,
		AdapterFactory: makeFactory("old"),
	})
	defer cleanupOld()

	_, epNew, cleanupNew := startInProcessHost(t, "agent-stale-new", ServerConfig{
		BinaryHash:     "bbbbbbbbbbbbbbbb",
		GraceTimeout:   15 * time.Second,
		IdleTimeout:    15 * time.Second,
		AdapterFactory: makeFactory("new"),
	})
	defer cleanupNew()

	leaseDir, err := ipc.HostLeaseDir(dataDir)
	if err != nil {
		t.Fatalf("HostLeaseDir: %v", err)
	}
	if err := os.MkdirAll(leaseDir, 0o700); err != nil {
		t.Fatalf("mkdir leaseDir: %v", err)
	}
	exePath, _ := os.Executable()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	writeLease := func(name, hash string, ep ipc.Endpoint) {
		raw, _ := json.Marshal(ipc.HostLease{
			PID:             os.Getpid(),
			Role:            "agent",
			Version:         "1.0.0-test",
			BinaryHash:      hash,
			ProtocolVersion: ProtocolVersion,
			EndpointKind:    string(ep.Kind),
			EndpointAddress: ep.Address,
			ExePath:         exePath,
			StartedAt:       now,
		})
		if err := os.WriteFile(filepath.Join(leaseDir, name), raw, 0o600); err != nil {
			t.Fatalf("write lease %s: %v", name, err)
		}
	}
	writeLease("agent-old.json", "aaaaaaaaaaaaaaaa", epOld)
	writeLease("agent-new.json", "bbbbbbbbbbbbbbbb", epNew)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mgrOld := NewManager(ManagerConfig{DataDir: dataDir, DefaultEndpoint: &epOld})
	idleDir := filepath.Join(dataDir, "ws-idle")
	busyDir := filepath.Join(dataDir, "ws-busy")
	refDir := filepath.Join(dataDir, "ws-ref")

	rsIdleOld, _, _, err := mgrOld.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-idle",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: idleDir},
	})
	if err != nil {
		t.Fatalf("open idle on old: %v", err)
	}
	rsBusyOld, _, _, err := mgrOld.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-busy",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: busyDir},
	})
	if err != nil {
		t.Fatalf("open busy on old: %v", err)
	}
	rsRefOld, _, _, err := mgrOld.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-ref-idle",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: refDir},
	})
	if err != nil {
		t.Fatalf("open ref-idle on old: %v", err)
	}
	staleIdleRef := rsRefOld.HostRef()
	staleEmptyHashRef := staleIdleRef
	staleEmptyHashRef.BinaryHash = ""

	mu.Lock()
	busyInst := oldInsts[busyDir]
	idleClosedCh := oldClose[idleDir]
	refClosedCh := oldClose[refDir]
	mu.Unlock()
	busyInst.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-active"})

	_ = rsIdleOld.Detach()
	_ = rsBusyOld.Detach()
	_ = rsRefOld.Detach()
	mgrOld.Close()

	mgrNew := NewManager(ManagerConfig{DataDir: dataDir, DefaultEndpoint: &epNew})
	defer mgrNew.Close()

	if !mgrNew.IsHostHashStale("aaaaaaaaaaaaaaaa") || mgrNew.IsHostHashStale("bbbbbbbbbbbbbbbb") {
		t.Fatalf("unexpected IsHostHashStale results for old/new hashes")
	}

	rsIdleNew, _, reusedIdle, err := mgrNew.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-idle",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: idleDir},
	})
	if err != nil || reusedIdle || rsIdleNew.Endpoint().Address != epNew.Address {
		t.Fatalf("idle stale rollover = (reused=%v ep=%q err=%v), want reused=false ep=%q",
			reusedIdle, rsIdleNew.Endpoint().Address, err, epNew.Address)
	}
	select {
	case <-idleClosedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("stale idle hosted session on old host was not closed")
	}

	rsRefNew, _, reusedRef, err := mgrNew.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-ref-idle",
		Provider:   "antigravity",
		Ref:        &staleEmptyHashRef,
		Config:     adapters.SessionConfig{CWD: refDir},
	})
	if err != nil || reusedRef || rsRefNew.Endpoint().Address != epNew.Address {
		t.Fatalf("explicit empty-hash ref idle stale rollover = (reused=%v ep=%q err=%v), want reused=false ep=%q",
			reusedRef, rsRefNew.Endpoint().Address, err, epNew.Address)
	}
	select {
	case <-refClosedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("stale explicit-ref idle session on old host was not closed")
	}

	rsBusyReattached, _, reusedBusy, err := mgrNew.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-busy",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: busyDir},
	})
	if err != nil || !reusedBusy || rsBusyReattached.Endpoint().Address != epOld.Address {
		t.Fatalf("busy stale session must reattach on old host: reused=%v ep=%q err=%v",
			reusedBusy, rsBusyReattached.Endpoint().Address, err)
	}
	_ = rsBusyReattached.Close(ctx)

	appRoot := t.TempDir()
	binName := "neowarp-agent"
	if filepath.Ext(exePath) == ".exe" {
		binName = "neowarp-agent.exe"
	}
	v1Path := filepath.Join(appRoot, "versions", "1.0.0-v1", binName)
	v2Path := filepath.Join(appRoot, "versions", "1.0.0-v2", binName)
	if err := os.MkdirAll(filepath.Dir(v1Path), 0o755); err != nil {
		t.Fatalf("mkdir v1: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(v2Path), 0o755); err != nil {
		t.Fatalf("mkdir v2: %v", err)
	}
	if err := os.WriteFile(v1Path, []byte("agent-binary-v1"), 0o755); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	if err := os.WriteFile(v2Path, []byte("agent-binary-v2-updated"), 0o755); err != nil {
		t.Fatalf("write v2: %v", err)
	}
	ptrPath := filepath.Join(appRoot, "current.json")
	if err := os.WriteFile(ptrPath, []byte(`{"schema_version":1,"version":"1.0.0-v1"}`), 0o600); err != nil {
		t.Fatalf("write current.json v1: %v", err)
	}
	t.Setenv("NEOWARP_ADE_APP_ROOT", appRoot)

	mgrDataDir := filepath.Join(appRoot, "data")
	mgrPtr := NewManager(ManagerConfig{DataDir: mgrDataDir})
	defer mgrPtr.Close()
	h1, err := mgrPtr.BinaryHash()
	if err != nil || h1 == "" {
		t.Fatalf("BinaryHash v1 = (%q, %v)", h1, err)
	}
	wantEP1, err := ipc.NamedEndpoint(mgrDataDir, "agent-"+h1[:12])
	if err != nil {
		t.Fatalf("NamedEndpoint v1: %v", err)
	}
	ep1, err := mgrPtr.DefaultEndpoint()
	if err != nil || ep1 != wantEP1 {
		t.Fatalf("DefaultEndpoint v1 = (%+v, %v), want %+v", ep1, err, wantEP1)
	}
	if mgrPtr.IsHostHashStale(h1) {
		t.Fatal("v1 hash must not be stale when current.json points to v1")
	}

	if err := os.WriteFile(ptrPath, []byte(`{"schema_version":1,"version":"1.0.0-v2"}`), 0o600); err != nil {
		t.Fatalf("write current.json v2: %v", err)
	}
	h2, err := mgrPtr.BinaryHash()
	if err != nil || h2 == "" || h2 == h1 {
		t.Fatalf("BinaryHash after current.json flip = (%q, %v), want distinct from %q", h2, err, h1)
	}
	if !mgrPtr.IsHostHashStale(h1) || mgrPtr.IsHostHashStale(h2) {
		t.Fatalf("expected h1 stale and h2 fresh after current.json flip")
	}
	wantEP2, err := ipc.NamedEndpoint(mgrDataDir, "agent-"+h2[:12])
	if err != nil {
		t.Fatalf("NamedEndpoint v2: %v", err)
	}
	ep2, err := mgrPtr.DefaultEndpoint()
	if err != nil || ep2 != wantEP2 || ep2.Address == ep1.Address {
		t.Fatalf("DefaultEndpoint v2 = (%+v, %v), want %+v distinct from %+v", ep2, err, wantEP2, ep1)
	}
}

func TestAgentSendOutlivesServerDefaultCallTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var slowRelease = make(chan struct{})
	_, ep, cleanup := startInProcessHost(t, "agent-long-send", ServerConfig{
		Version:      "1.0.0-long",
		BinaryHash:   "longsendhash01",
		GraceTimeout: 5 * time.Second,
		IdleTimeout:  5 * time.Second,
		CallTimeout:  60 * time.Millisecond,
		AdapterFactory: func(provider string) (adapters.Adapter, error) {
			return &funcAdapter{
				provider: provider,
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					return &fakeLiveSession{
						id:  "long-1",
						cfg: cfg,
						sendFn: func(_ context.Context, _ *fakeLiveSession, req adapters.PromptRequest) error {
							<-slowRelease
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "t-long"})
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "t-long", Delta: "done:" + req.Text})
							cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "t-long"})
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	defer cleanup()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()

	rs, _, _, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-long",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: t.TempDir()},
	})
	if err != nil {
		t.Fatalf("OpenOrReattach: %v", err)
	}
	defer func() { _ = rs.Close(ctx) }()

	go func() {
		time.Sleep(160 * time.Millisecond)
		close(slowRelease)
	}()

	if err := rs.Send(ctx, adapters.PromptRequest{Text: "watch-ci"}); err != nil {
		t.Fatalf("long-running Send must outlive server CallTimeout: %v", err)
	}
}

func TestAgentIdleRingCompactionAndOpenLocksPruned(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srv, ep, cleanup := startInProcessHost(t, "agent-compact-ring", ServerConfig{
		GraceTimeout: 10 * time.Second,
		IdleTimeout:  10 * time.Second,
		AdapterFactory: func(provider string) (adapters.Adapter, error) {
			return &funcAdapter{
				provider: provider,
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					return &fakeLiveSession{
						id:  "compact-1",
						cfg: cfg,
						sendFn: func(_ context.Context, fs *fakeLiveSession, _ adapters.PromptRequest) error {
							fs.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, SessionID: fs.id})
							bigDelta := string(make([]byte, 8192))
							for i := 0; i < 120; i++ {
								fs.cfg.OnEvent(adapters.SessionEvent{
									Kind:      adapters.EventTextDelta,
									SessionID: fs.id,
									Delta:     bigDelta,
								})
							}
							fs.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, SessionID: fs.id})
							return nil
						},
					}, nil
				},
			}, nil
		},
	})
	defer cleanup()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()

	rs, _, _, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-compact-ring",
		Provider:   "codex",
		Config:     adapters.SessionConfig{CWD: t.TempDir()},
	})
	if err != nil {
		t.Fatalf("OpenOrReattach: %v", err)
	}

	srv.mu.Lock()
	openLocksAfterOpen := len(srv.openLocks)
	hs := srv.sessions[rs.HostedID()]
	srv.mu.Unlock()
	if openLocksAfterOpen != 0 {
		t.Fatalf("openLocks leaked after handleOpen completed: len=%d", openLocksAfterOpen)
	}

	if err := rs.Send(ctx, adapters.PromptRequest{Text: "burst"}); err != nil {
		t.Fatalf("Send: %v", err)
	}

	hs.mu.Lock()
	ringLen := hs.ringLen
	ringCap := cap(hs.ring)
	ringBytes := hs.ringBytes
	hs.mu.Unlock()

	if ringLen > idleMaxRingEvents || ringBytes > idleMaxRingBytes {
		t.Fatalf("idle ring not compacted: len=%d bytes=%d (max %d / %d)",
			ringLen, ringBytes, idleMaxRingEvents, idleMaxRingBytes)
	}
	if ringCap > idleMaxRingEvents*2 {
		t.Fatalf("idle ring backing array leaked capacity: cap=%d len=%d", ringCap, ringLen)
	}

	if err := rs.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestAgentHostTitleSetterAndEventTitlePassthrough(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var fakeSess *fakeLiveSession
	_, ep, cleanup := startInProcessHost(t, "agent-title-sync", ServerConfig{
		GraceTimeout: 5 * time.Second,
		AdapterFactory: func(provider string) (adapters.Adapter, error) {
			if provider == "minimal" {
				return &funcAdapter{
					provider: "minimal",
					openFn: func(_ context.Context, _ adapters.SessionConfig) (adapters.LiveSession, error) {
						return &minimalLiveSession{id: "min-1"}, nil
					},
				}, nil
			}
			return &funcAdapter{
				provider: provider,
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					fakeSess = &fakeLiveSession{
						id:  "codex-title-host-1",
						cfg: cfg,
					}
					return fakeSess, nil
				},
			}, nil
		},
	})
	defer cleanup()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()

	titleCh := make(chan string, 4)
	rs, _, _, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-title-host",
		Provider:   "codex",
		Config: adapters.SessionConfig{
			CWD: t.TempDir(),
			OnEvent: func(ev adapters.SessionEvent) {
				if ev.Kind == adapters.EventTitle {
					titleCh <- ev.Detail
				}
			},
		},
	})
	if err != nil {
		t.Fatalf("OpenOrReattach: %v", err)
	}
	defer func() { _ = rs.Close(ctx) }()

	if !rs.Capabilities().TitleSetter {
		t.Fatal("expected Capabilities().TitleSetter=true for TitleSetter adapter")
	}
	if err := rs.SetTitle(ctx, "Hosted Renamed Title"); err != nil {
		t.Fatalf("RemoteSession.SetTitle: %v", err)
	}
	fakeSess.mu.Lock()
	gotTitles := append([]string(nil), fakeSess.titles...)
	fakeSess.mu.Unlock()
	if len(gotTitles) != 1 || gotTitles[0] != "Hosted Renamed Title" {
		t.Fatalf("forwarded titles = %v, want [Hosted Renamed Title]", gotTitles)
	}

	fakeSess.cfg.OnEvent(adapters.SessionEvent{
		Kind:      adapters.EventTitle,
		SessionID: fakeSess.id,
		Detail:    "Harness Generated Title",
	})
	select {
	case got := <-titleCh:
		if got != "Harness Generated Title" {
			t.Fatalf("forwarded EventTitle = %q, want Harness Generated Title", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarded EventTitle")
	}

	minRS, _, _, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "sess-min-title",
		Provider:   "minimal",
		Config:     adapters.SessionConfig{CWD: t.TempDir()},
	})
	if err != nil {
		t.Fatalf("OpenOrReattach minimal: %v", err)
	}
	defer func() { _ = minRS.Close(ctx) }()
	if minRS.Capabilities().TitleSetter {
		t.Fatal("expected Capabilities().TitleSetter=false for minimalLiveSession")
	}
	if err := minRS.SetTitle(ctx, "Nope"); !errors.Is(err, adapters.ErrTitleSyncUnsupported) {
		t.Fatalf("minimal SetTitle err = %v, want ErrTitleSyncUnsupported", err)
	}
}

func TestOpenOrReattachRollsOverIdleSessionOnMCPFingerprintChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var opens atomic.Int32
	_, ep, cleanup := startInProcessHost(t, "agent-mcp-fp", ServerConfig{
		GraceTimeout: 5 * time.Second,
		AdapterFactory: func(provider string) (adapters.Adapter, error) {
			return &funcAdapter{
				provider: provider,
				openFn: func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
					n := opens.Add(1)
					return &fakeLiveSession{
						id:  fmt.Sprintf("agy-mcp-%d", n),
						cfg: cfg,
					}, nil
				},
			}, nil
		},
	})
	defer cleanup()

	mgr := NewManager(ManagerConfig{DefaultEndpoint: &ep})
	defer mgr.Close()

	mcpV1 := []adapters.MCPServerSpec{{
		Name:    "neowarp",
		URL:     "http://127.0.0.1:56112/ade/mcp",
		Headers: map[string]string{"Authorization": "Bearer tok-1"},
	}}
	rs1, _, reused1, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "bot-b1-default",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: t.TempDir(), MCPServers: mcpV1},
	})
	if err != nil || reused1 || opens.Load() != 1 {
		t.Fatalf("first OpenOrReattach = (reused=%v opens=%d err=%v)", reused1, opens.Load(), err)
	}

	mcpV1RotatedToken := []adapters.MCPServerSpec{{
		Name:    "neowarp",
		URL:     "http://127.0.0.1:56112/ade/mcp",
		Headers: map[string]string{"Authorization": "Bearer tok-2"},
	}}
	rs2, _, reused2, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "bot-b1-default",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: t.TempDir(), MCPServers: mcpV1RotatedToken},
	})
	if err != nil || !reused2 || opens.Load() != 1 {
		t.Fatalf("rotated bearer token alone must reuse hosted session: reused=%v opens=%d err=%v", reused2, opens.Load(), err)
	}
	_ = rs1.Detach()
	_ = rs2.Detach()

	mcpV2 := append(append([]adapters.MCPServerSpec(nil), mcpV1RotatedToken...), adapters.MCPServerSpec{
		Name:    "agy-app-bridge",
		URL:     "http://127.0.0.1:56112/mcp-processes/botplug_agy-app-bridge/mcp?normalize=array-items",
		Headers: map[string]string{"Authorization": "Bearer tok-plug", "X-NeoWarp-Bot-Id": "b1"},
	})
	rs3, _, reused3, err := mgr.OpenOrReattach(ctx, OpenOrReattachParams{
		SessionKey: "bot-b1-default",
		Provider:   "antigravity",
		Config:     adapters.SessionConfig{CWD: t.TempDir(), MCPServers: mcpV2},
	})
	if err != nil || reused3 || opens.Load() != 2 {
		t.Fatalf("added MCP server must roll over idle hosted session: reused=%v opens=%d err=%v", reused3, opens.Load(), err)
	}
	_ = rs3.Close(ctx)
}
