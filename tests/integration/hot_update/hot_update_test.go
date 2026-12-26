package hot_update_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/store"
	"github.com/Rycen7822/NeoWarp/platform/sxs"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func TestHelperHotUpdateFeedWorker(t *testing.T) {
	if os.Getenv("NEOWARP_HOT_UPDATE_FEED_HELPER") != "1" {
		return
	}
	tag := os.Getenv("NEOWARP_HOT_UPDATE_FEED_TAG")
	sc := bufio.NewScanner(os.Stdin)
	w := bufio.NewWriter(os.Stdout)
	_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"method\":\"feed.ready\",\"params\":{\"protocol\":1}}\n")
	_, _ = fmt.Fprintf(
		w,
		"{\"jsonrpc\":\"2.0\",\"method\":\"feed.push\",\"params\":{\"seq\":1,\"status\":\"live\",\"metrics\":{\"tag\":%q,\"step\":1}}}\n",
		tag,
	)
	_ = w.Flush()

	seq := 1
	for sc.Scan() {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "feed.poll":
			seq++
			_, _ = fmt.Fprintf(
				w,
				"{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"seq\":%d,\"status\":\"live\",\"metrics\":{\"tag\":%q,\"step\":%d}}}\n",
				req.ID, seq, tag, seq,
			)
			_ = w.Flush()
		case "feed.shutdown":
			_, _ = fmt.Fprintf(w, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"ok\":true}}\n", req.ID)
			_ = w.Flush()
			os.Exit(0)
		}
	}
	os.Exit(0)
}

type fakeChatAdapter struct {
	openFn func(context.Context, adapters.SessionConfig) (adapters.LiveSession, error)
}

func (a *fakeChatAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{
		AdapterID: "codex",
		Provider:  "codex",
	}
}

func (a *fakeChatAdapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return a.openFn(ctx, cfg)
}

func (a *fakeChatAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

type fakeLiveSession struct {
	id     string
	sendFn func(context.Context, adapters.PromptRequest) error
}

func (s *fakeLiveSession) SessionID() string { return s.id }

func (s *fakeLiveSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	if s.sendFn != nil {
		return s.sendFn(ctx, req)
	}
	return nil
}

func (s *fakeLiveSession) Interrupt(context.Context) error                { return nil }
func (s *fakeLiveSession) SetModel(context.Context, string, string) error { return nil }
func (s *fakeLiveSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *fakeLiveSession) Close(context.Context) error { return nil }

type hotUpdateDaemonHarness struct {
	dataDir    string
	version    string
	binaryHash string
	features   []string
	ep         ipc.Endpoint
	store      *store.Store
	chatSvc    *chat.Service
	feedSup    *feeds.Supervisor
	srv        *ipc.Server
	cancel     context.CancelFunc
	serveDone  chan error

	mu              sync.Mutex
	connFeedClients map[*ipc.Conn]map[string]struct{}
	connChatUnsubs  map[*ipc.Conn][]func()
	nextSubID       atomic.Uint64
	draining        atomic.Bool
}

func newHotUpdateDaemonHarness(
	t *testing.T,
	openFn func(context.Context, adapters.SessionConfig) (adapters.LiveSession, error),
) *hotUpdateDaemonHarness {
	t.Helper()
	return newHotUpdateDaemonHarnessAt(t, t.TempDir(), openFn)
}

func newHotUpdateDaemonHarnessAt(
	t *testing.T,
	dataDir string,
	openFn func(context.Context, adapters.SessionConfig) (adapters.LiveSession, error),
) *hotUpdateDaemonHarness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())

	st, err := store.Open(ctx, store.OpenOptions{
		Path: filepath.Join(dataDir, "automation.db"),
	})
	if err != nil {
		cancel()
		t.Fatalf("store.Open: %v", err)
	}
	writerDB, err := st.WriterDB()
	if err != nil {
		_ = st.Close()
		cancel()
		t.Fatalf("WriterDB: %v", err)
	}

	var adapterFactory func(string) (adapters.Adapter, error)
	if openFn != nil {
		adapterFactory = func(string) (adapters.Adapter, error) {
			return &fakeChatAdapter{openFn: openFn}, nil
		}
	}
	chatSvc, err := chat.NewService(chat.ServiceOptions{
		DB:                 writerDB,
		AttachmentsDir:     filepath.Join(dataDir, "attachments"),
		EnableLiveAdapters: openFn != nil,
		AdapterFactory:     adapterFactory,
	})
	if err != nil {
		_ = st.Close()
		cancel()
		t.Fatalf("chat.NewService: %v", err)
	}

	feedSup := feeds.NewSupervisor(feeds.SupervisorOptions{
		DataDir:     dataDir,
		CanvasGrace: 150 * time.Millisecond,
		BoardGrace:  150 * time.Millisecond,
	})

	sum := sha256.Sum256([]byte("neowarpd-integration-binary-v1"))
	h := &hotUpdateDaemonHarness{
		dataDir:         dataDir,
		version:         "1.2.3-hot",
		binaryHash:      hex.EncodeToString(sum[:]),
		features:        []string{"hot_update", "live_snapshot", "feed_leases"},
		store:           st,
		chatSvc:         chatSvc,
		feedSup:         feedSup,
		cancel:          cancel,
		serveDone:       make(chan error, 1),
		connFeedClients: make(map[*ipc.Conn]map[string]struct{}),
		connChatUnsubs:  make(map[*ipc.Conn][]func()),
	}

	srv := ipc.NewServer(ipc.ServerConfig{
		ServerName:   "neowarpd",
		Version:      h.version,
		BinaryHash:   h.binaryHash,
		Features:     h.features,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		OnDisconnect: h.onDisconnect,
	})
	h.srv = srv
	h.registerHandlers()

	ep, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		h.close()
		t.Fatalf("DefaultEndpoint: %v", err)
	}
	ln, err := ipc.Listen(ep)
	if err != nil {
		h.close()
		t.Fatalf("ipc.Listen(%s): %v", ep.Address, err)
	}
	h.ep = ln.Endpoint()

	go func() {
		h.serveDone <- srv.Serve(ctx, ln)
	}()

	t.Cleanup(h.close)
	return h
}

func (h *hotUpdateDaemonHarness) close() {
	h.cancel()
	if h.srv != nil {
		h.srv.CloseConnections()
	}
	select {
	case <-h.serveDone:
	case <-time.After(2 * time.Second):
	}
	if h.feedSup != nil {
		h.feedSup.Close()
	}
	if h.chatSvc != nil {
		h.chatSvc.Close()
	}
	if h.store != nil {
		_ = h.store.Close()
	}
}

func (h *hotUpdateDaemonHarness) dial(
	t *testing.T,
	ctx context.Context,
	onNotif func(method string, params json.RawMessage),
) *ipc.Client {
	t.Helper()
	cli, err := ipc.Dial(ctx, h.ep, ipc.ClientConfig{OnNotification: onNotif})
	if err != nil {
		t.Fatalf("ipc.Dial(%s): %v", h.ep.Address, err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

func (h *hotUpdateDaemonHarness) onDisconnect(conn *ipc.Conn) {
	if conn == nil {
		return
	}
	h.mu.Lock()
	cids := h.connFeedClients[conn]
	delete(h.connFeedClients, conn)
	unsubs := h.connChatUnsubs[conn]
	delete(h.connChatUnsubs, conn)

	var release []string
	for cid := range cids {
		stillHeld := false
		for _, other := range h.connFeedClients {
			if _, ok := other[cid]; ok {
				stillHeld = true
				break
			}
		}
		if !stillHeld {
			release = append(release, cid)
		}
	}
	h.mu.Unlock()

	for _, unsub := range unsubs {
		unsub()
	}
	for _, cid := range release {
		h.feedSup.ReleaseClient(cid, false)
	}
}

func (h *hotUpdateDaemonHarness) registerHandlers() {
	h.srv.Register(rpcv1.MethodDaemonStatus, func(_ context.Context, _ json.RawMessage) (any, error) {
		turns, subs, prompts := h.chatSvc.ActiveWorkStats()
		workers, leases := h.feedSup.Stats()
		return rpcv1.DaemonStatusResult{
			PID:               os.Getpid(),
			SchemaVersion:     1,
			Draining:          h.draining.Load(),
			ActiveTasks:       turns + prompts,
			ActiveLeases:      leases,
			DataDir:           h.dataDir,
			Version:           h.version,
			BinaryHash:        h.binaryHash,
			ActiveChatTurns:   turns,
			ActiveSubagents:   subs,
			ActiveOrchWorkers: 0,
			PendingPrompts:    prompts,
			ActiveFeedWorkers: workers,
			ActiveFeedLeases:  leases,
			AttachedClients:   h.srv.AttachedClients(),
		}, nil
	})

	h.srv.Register(rpcv1.MethodDaemonDrain, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params rpcv1.DaemonDrainParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &params); err != nil {
				return nil, err
			}
		}
		isForce := params.Force || strings.EqualFold(params.Mode, "force")
		turns, _, prompts := h.chatSvc.ActiveWorkStats()
		if !isForce && (turns+prompts > 0) {
			if params.Wait && params.TimeoutMs > 0 {
				deadline := time.Now().Add(time.Duration(params.TimeoutMs) * time.Millisecond)
				for time.Now().Before(deadline) {
					turns, _, prompts = h.chatSvc.ActiveWorkStats()
					if turns+prompts == 0 {
						break
					}
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(15 * time.Millisecond):
					}
				}
			}
			turns, _, prompts = h.chatSvc.ActiveWorkStats()
			if turns+prompts > 0 {
				return rpcv1.DaemonDrainResult{
					DrainedCleanly:     false,
					WriterLockReleased: false,
					Busy:               true,
					ActiveChatTurns:    turns,
					PendingPrompts:     prompts,
					Message:            "active AI work in progress",
				}, nil
			}
		}
		h.draining.Store(true)
		if err := h.store.ReleaseWriterLock(); err != nil {
			return nil, err
		}
		return rpcv1.DaemonDrainResult{
			DrainedCleanly:     true,
			WriterLockReleased: true,
			Message:            "drained cleanly",
		}, nil
	})

	h.srv.Register(rpcv1.MethodChatSessionCreate, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req chat.CreateSessionRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return h.chatSvc.CreateSession(ctx, req)
	})

	h.srv.Register(rpcv1.MethodChatSessionSend, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req chat.SendRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return h.chatSvc.Send(ctx, req)
	})

	h.srv.Register(rpcv1.MethodChatSubscribe, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params rpcv1.ChatSubscribeParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, err
		}
		subID := fmt.Sprintf("sub-%d", h.nextSubID.Add(1))
		topic := "chat:" + subID
		if err := h.srv.SubscribeConn(ctx, topic); err != nil {
			return nil, err
		}
		emit := func(ev chatjournal.WireEvent) {
			_ = h.srv.NotifyTopic(topic, rpcv1.MethodChatEvent, map[string]any{
				"session_id": params.SessionID,
				"event":      ev,
			})
		}
		var unsub func()
		var liveSnap *chatjournal.WireEvent
		if params.IncludeLiveSnapshot {
			unsub, liveSnap = h.chatSvc.SubscribeWireWithSnapshot(params.SessionID, subID, emit)
		} else {
			h.chatSvc.SubscribeWire(params.SessionID, subID, func(ev chatjournal.WireEvent) bool {
				emit(ev)
				return true
			})
			unsub = func() { h.chatSvc.UnsubscribeWire(params.SessionID, subID) }
		}
		if conn, ok := ipc.ConnFromContext(ctx); ok {
			h.mu.Lock()
			h.connChatUnsubs[conn] = append(h.connChatUnsubs[conn], unsub)
			h.mu.Unlock()
		}
		return map[string]any{
			"ok":            true,
			"live_snapshot": liveSnap,
		}, nil
	})

	h.srv.Register(rpcv1.MethodFeedLeaseAcquire, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req struct {
			FeedID   string `json:"feed_id"`
			ClientID string `json:"client_id"`
			OwnerID  string `json:"owner_id"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.ClientID == "" {
			req.ClientID = "desktop"
		}
		if conn, ok := ipc.ConnFromContext(ctx); ok {
			h.mu.Lock()
			m := h.connFeedClients[conn]
			if m == nil {
				m = make(map[string]struct{})
				h.connFeedClients[conn] = m
			}
			m[req.ClientID] = struct{}{}
			h.mu.Unlock()
		}
		return h.feedSup.AcquireLease(ctx, req.ClientID, feeds.LeaseOwner, req.OwnerID, req.FeedID)
	})

	h.srv.Register(rpcv1.MethodFeedRead, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req struct {
			FeedID string `json:"feed_id"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return h.feedSup.Read(ctx, req.FeedID, nil)
	})
}

func TestDaemonHelloStatusAndActiveWorkDrainSafety(t *testing.T) {
	ctx := context.Background()
	var onEvent func(adapters.SessionEvent)
	var onInbound func(context.Context, adapters.InboundRequest) (adapters.InboundDecision, error)
	turnReady := make(chan struct{}, 1)

	h := newHotUpdateDaemonHarness(t, func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
		onEvent = cfg.OnEvent
		onInbound = cfg.OnInboundRequest
		return &fakeLiveSession{
			id: "live-busy",
			sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-1"})
				select {
				case turnReady <- struct{}{}:
				default:
				}
				return nil
			},
		}, nil
	})

	cli := h.dial(t, ctx, nil)
	hello, err := cli.Hello(ctx, "neowarp-desktop", "2.0.0")
	if err != nil {
		t.Fatalf("Hello: %v", err)
	}
	if hello.Version != h.version || hello.BinaryHash != h.binaryHash || len(hello.Features) != 3 {
		t.Fatalf("unexpected HelloResult: %+v", hello)
	}

	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, chat.CreateSessionRequest{
		ID:           "sess-drain",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, chat.SendRequest{
		SessionID: "sess-drain",
		MessageID: "msg-1",
		Text:      "hold turn",
	}, nil); err != nil {
		t.Fatalf("chat.session.send: %v", err)
	}
	<-turnReady

	promptDone := make(chan struct{})
	go func() {
		defer close(promptDone)
		_, _ = onInbound(ctx, adapters.InboundRequest{
			RequestID: "prompt-1",
			Kind:      "permission",
			ToolName:  "shell",
			Payload:   json.RawMessage(`{"command":"echo hi"}`),
		})
	}()
	deadline := time.Now().Add(2 * time.Second)
	var promptID string
	for time.Now().Before(deadline) {
		if ps, _ := h.chatSvc.ListPrompts(ctx, "sess-drain"); len(ps) == 1 {
			promptID = ps[0].PromptID
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if promptID == "" {
		t.Fatal("timed out waiting for pending prompt")
	}

	var st rpcv1.DaemonStatusResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonStatus, nil, &st); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	if st.Version != h.version || st.BinaryHash != h.binaryHash ||
		st.ActiveChatTurns != 1 || st.PendingPrompts != 1 || st.ActiveTasks != 2 || st.AttachedClients != 1 {
		t.Fatalf("unexpected busy daemon.status: %+v", st)
	}

	var drainBusy rpcv1.DaemonDrainResult
	if err := cli.Call(ctx, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
		TimeoutMs: 500,
		Mode:      "graceful",
	}, &drainBusy); err != nil {
		t.Fatalf("daemon.drain busy: %v", err)
	}
	if drainBusy.DrainedCleanly || !drainBusy.Busy || drainBusy.WriterLockReleased ||
		drainBusy.ActiveChatTurns != 1 || drainBusy.PendingPrompts != 1 {
		t.Fatalf("expected non-force busy drain rejection, got %+v", drainBusy)
	}

	onEvent(adapters.SessionEvent{Kind: adapters.EventTextDelta, TurnID: "turn-1", Delta: "still alive"})
	snap, err := h.chatSvc.GetSession(ctx, "sess-drain")
	if err != nil || !snap.Busy {
		t.Fatalf("live turn must remain running after busy drain: snap=%+v err=%v", snap, err)
	}

	if _, err := h.chatSvc.CancelPrompt(ctx, "sess-drain", promptID, "done"); err != nil {
		t.Fatalf("CancelPrompt: %v", err)
	}
	<-promptDone

	waitResCh := make(chan rpcv1.DaemonDrainResult, 1)
	waitErrCh := make(chan error, 1)
	go func() {
		var rep rpcv1.DaemonDrainResult
		err := cli.Call(ctx, rpcv1.MethodDaemonDrain, rpcv1.DaemonDrainParams{
			TimeoutMs: 2000,
			Wait:      true,
		}, &rep)
		if err != nil {
			waitErrCh <- err
			return
		}
		waitResCh <- rep
	}()
	time.Sleep(50 * time.Millisecond)
	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-1"})

	select {
	case err := <-waitErrCh:
		t.Fatalf("daemon.drain wait failed: %v", err)
	case rep := <-waitResCh:
		if !rep.DrainedCleanly || rep.Busy || !rep.WriterLockReleased {
			t.Fatalf("expected clean drain after turn finished, got %+v", rep)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for clean drain")
	}
}

func TestMultiClientManagedFeedOverlapLeaseAndDisconnect(t *testing.T) {
	ctx := context.Background()
	h := newHotUpdateDaemonHarness(t, nil)

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	evCh := make(chan feeds.Event, 16)
	unsub := h.feedSup.Subscribe(func(ev feeds.Event) {
		select {
		case evCh <- ev:
		default:
		}
	})
	defer unsub()

	spec := bothome.FeedSpec{
		ID:         bothome.ScopedBoardKey("board-overlap", "metrics"),
		Slug:       "metrics",
		Mode:       bothome.FeedModeRPC,
		Command:    []string{exe, "-test.run=^TestHelperHotUpdateFeedWorker$"},
		IntervalMS: 5000,
		EnvVars: map[string]string{
			"NEOWARP_HOT_UPDATE_FEED_HELPER": "1",
			"NEOWARP_HOT_UPDATE_FEED_TAG":    "hot-overlap",
		},
	}
	if _, err := h.feedSup.Register("bot-1", feeds.ScopeBoard, "board-overlap", spec); err != nil {
		t.Fatalf("Register feed: %v", err)
	}

	cli1 := h.dial(t, ctx, nil)
	cli2 := h.dial(t, ctx, nil)

	if err := cli1.Call(ctx, rpcv1.MethodFeedLeaseAcquire, map[string]any{
		"feed_id":   spec.ID,
		"client_id": "desktop-1-a",
		"owner_id":  "board-overlap",
	}, nil); err != nil {
		t.Fatalf("cli1 feed.lease.acquire: %v", err)
	}

	readyDeadline := time.After(4 * time.Second)
	for {
		select {
		case ev := <-evCh:
			if ev.Type == "snapshot" && ev.FeedID == spec.ID && ev.Snapshot != nil && ev.Snapshot.Seq >= 1 {
				goto feedReady
			}
		case <-readyDeadline:
			t.Fatal("timed out waiting for initial RPC feed snapshot")
		}
	}
feedReady:
	st1, err := h.feedSup.Status(spec.ID)
	if err != nil || st1.PID == 0 || st1.State != feeds.StateRunning {
		t.Fatalf("unexpected feed status after v1 acquire: st=%+v err=%v", st1, err)
	}
	origPID := st1.PID

	if err := cli2.Call(ctx, rpcv1.MethodFeedLeaseAcquire, map[string]any{
		"feed_id":   spec.ID,
		"client_id": "desktop-2-b",
		"owner_id":  "board-overlap",
	}, nil); err != nil {
		t.Fatalf("cli2 feed.lease.acquire: %v", err)
	}

	var daemonSt rpcv1.DaemonStatusResult
	if err := cli2.Call(ctx, rpcv1.MethodDaemonStatus, nil, &daemonSt); err != nil {
		t.Fatalf("daemon.status: %v", err)
	}
	if daemonSt.ActiveFeedWorkers != 1 || daemonSt.ActiveFeedLeases != 2 {
		t.Fatalf("expected 1 worker and 2 leases during overlap, got %+v", daemonSt)
	}

	stOverlap, err := h.feedSup.Status(spec.ID)
	if err != nil || stOverlap.PID != origPID {
		t.Fatalf("worker restarted during overlap: got PID=%d want %d (err=%v)", stOverlap.PID, origPID, err)
	}

	_ = cli1.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := cli2.Call(ctx, rpcv1.MethodDaemonStatus, nil, &daemonSt); err == nil && daemonSt.ActiveFeedLeases == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if daemonSt.ActiveFeedLeases != 1 || daemonSt.ActiveFeedWorkers != 1 {
		t.Fatalf("disconnecting desktop-1-a must release only its lease: %+v", daemonSt)
	}

	stAfterV1, err := h.feedSup.Status(spec.ID)
	if err != nil || stAfterV1.State != feeds.StateRunning || stAfterV1.PID != origPID {
		t.Fatalf("worker must remain running with same PID after v1 disconnect: got %+v (want PID=%d, err=%v)",
			stAfterV1, origPID, err)
	}

	var snap feeds.Snapshot
	if err := cli2.Call(ctx, rpcv1.MethodFeedRead, map[string]any{"feed_id": spec.ID}, &snap); err != nil {
		t.Fatalf("v2 feed.read failed: %v", err)
	}
	if snap.Seq < 1 || snap.Status != string(feeds.StateRunning) || snap.Metrics["tag"] != "hot-overlap" {
		t.Fatalf("v2 Frame-1 cached snapshot mismatch: %+v", snap)
	}

	_ = cli2.Close()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, leases := h.feedSup.Stats()
		if leases == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	stGrace, err := h.feedSup.Status(spec.ID)
	if err != nil || stGrace.State != feeds.StateIdleGrace {
		t.Fatalf("expected idle_grace after final disconnect, got (%+v, %v)", stGrace, err)
	}
}

func TestMidTurnChatSubscribeLiveSnapshotContinuity(t *testing.T) {
	ctx := context.Background()
	var onEvent func(adapters.SessionEvent)
	turnReady := make(chan struct{}, 1)

	h := newHotUpdateDaemonHarness(t, func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
		onEvent = cfg.OnEvent
		return &fakeLiveSession{
			id: "mid-turn-sess",
			sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-mid-1"})
				select {
				case turnReady <- struct{}{}:
				default:
				}
				return nil
			},
		}, nil
	})

	cli1 := h.dial(t, ctx, nil)
	if err := cli1.Call(ctx, rpcv1.MethodChatSessionCreate, chat.CreateSessionRequest{
		ID:           "sess-mid",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if err := cli1.Call(ctx, rpcv1.MethodChatSessionSend, chat.SendRequest{
		SessionID: "sess-mid",
		MessageID: "msg-mid-1",
		Text:      "stream mid-turn",
	}, nil); err != nil {
		t.Fatalf("chat.session.send: %v", err)
	}
	<-turnReady

	onEvent(adapters.SessionEvent{
		Kind:     adapters.EventToolStart,
		TurnID:   "turn-mid-1",
		ItemID:   "tool-main-1",
		ToolName: "shell",
		Delta:    "compiling...\n",
	})
	onEvent(adapters.SessionEvent{
		Kind:     adapters.EventToolStart,
		TurnID:   "turn-mid-1",
		ItemID:   "tool-sub-1",
		ToolName: "subagent",
		Delta:    "spawned worker\n",
	})
	onEvent(adapters.SessionEvent{
		Kind:              adapters.EventToolStart,
		TurnID:            "turn-mid-1",
		ItemID:            "tool-child-1",
		ToolName:          "read_file",
		ProducerAgentID:   "worker-1",
		ProducerParentRef: "tool-sub-1",
		Delta:             "child output\n",
	})
	onEvent(adapters.SessionEvent{
		Kind:              adapters.EventTextDelta,
		TurnID:            "turn-mid-1",
		ItemID:            "sub-text-1",
		ProducerAgentID:   "worker-1",
		ProducerParentRef: "tool-sub-1",
		Delta:             "sub partial ",
	})
	onEvent(adapters.SessionEvent{
		Kind:   adapters.EventTextDelta,
		TurnID: "turn-mid-1",
		Delta:  "Step 1: ",
	})
	onEvent(adapters.SessionEvent{Kind: adapters.EventCompactionStart})
	h.chatSvc.FlushStream("sess-mid")

	type chatNotif struct {
		SessionID string                `json:"session_id"`
		Event     chatjournal.WireEvent `json:"event"`
	}
	evCh := make(chan chatNotif, 32)
	cli2 := h.dial(t, ctx, func(method string, params json.RawMessage) {
		if method != rpcv1.MethodChatEvent {
			return
		}
		var n chatNotif
		if json.Unmarshal(params, &n) == nil {
			evCh <- n
		}
	})

	var subResp struct {
		OK           bool                   `json:"ok"`
		LiveSnapshot *chatjournal.WireEvent `json:"live_snapshot"`
	}
	if err := cli2.Call(ctx, rpcv1.MethodChatSubscribe, rpcv1.ChatSubscribeParams{
		SessionID:           "sess-mid",
		IncludeLiveSnapshot: true,
	}, &subResp); err != nil {
		t.Fatalf("chat.subscribe: %v", err)
	}
	if !subResp.OK || subResp.LiveSnapshot == nil || subResp.LiveSnapshot.Type != chatjournal.WireEventSnapshot {
		t.Fatalf("expected WireEventSnapshot in subscribe response, got %+v", subResp)
	}
	if subResp.LiveSnapshot.Compacting == nil || !*subResp.LiveSnapshot.Compacting {
		t.Fatalf("expected compacting=true on live snapshot, got %+v", subResp.LiveSnapshot.Compacting)
	}

	onEvent(adapters.SessionEvent{
		Kind:   adapters.EventTextDelta,
		TurnID: "turn-mid-1",
		Delta:  "done!",
	})
	onEvent(adapters.SessionEvent{
		Kind:              adapters.EventTextDelta,
		TurnID:            "turn-mid-1",
		ItemID:            "sub-text-1",
		ProducerAgentID:   "worker-1",
		ProducerParentRef: "tool-sub-1",
		Delta:             "complete.",
	})
	h.chatSvc.FlushStream("sess-mid")
	onEvent(adapters.SessionEvent{
		Kind:   adapters.EventToolUpdate,
		TurnID: "turn-mid-1",
		ItemID: "tool-main-1",
		Delta:  "ok\n",
	})
	onEvent(adapters.SessionEvent{Kind: adapters.EventCompaction})
	onEvent(adapters.SessionEvent{Kind: adapters.EventToolEnd, TurnID: "turn-mid-1", ItemID: "tool-child-1"})
	onEvent(adapters.SessionEvent{Kind: adapters.EventToolEnd, TurnID: "turn-mid-1", ItemID: "tool-sub-1"})
	onEvent(adapters.SessionEvent{Kind: adapters.EventToolEnd, TurnID: "turn-mid-1", ItemID: "tool-main-1"})
	h.chatSvc.FlushStream("sess-mid")
	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-mid-1"})

	dec := chatjournal.NewTextAppendDecoder(chatjournal.TextAppendCaps{
		TextAppend:       true,
		ToolOutputAppend: true,
	})
	firstFrame := true
	sawSnapshot := false
	sawSnapCompacting := false
	sawSnapMainTool := false
	sawSnapSubTool := false
	sawSnapChildTool := false
	sawBatch := false
	sawTextAppend := false
	turnDone := false
	itemsByID := make(map[string]chatjournal.WireItem)

	timeout := time.After(4 * time.Second)
	for !turnDone {
		select {
		case n := <-evCh:
			for _, rawIt := range n.Event.Items {
				if rawIt.TextAppend != nil {
					sawTextAppend = true
				}
			}
			decoded, derr := dec.Decode(n.Event)
			if derr != nil {
				t.Fatalf("Decode failed (possible ErrTextAppendMismatch): %v (event=%+v)", derr, n.Event)
			}
			if firstFrame {
				firstFrame = false
				if decoded.Type != chatjournal.WireEventSnapshot {
					t.Fatalf("first notification must be snapshot, got %s", decoded.Type)
				}
				sawSnapshot = true
				sawSnapCompacting = decoded.Compacting != nil && *decoded.Compacting
				for _, it := range decoded.Items {
					switch it.ItemID {
					case "tool-main-1":
						sawSnapMainTool = it.OutputHead == "compiling...\n"
					case "tool-sub-1":
						sawSnapSubTool = it.ToolName == "subagent"
					case "tool-child-1":
						sawSnapChildTool = it.ProducerAgentID == "worker-1" && it.ProducerParentRef == "tool-sub-1"
					}
				}
			} else if decoded.Type == chatjournal.WireEventBatch {
				sawBatch = true
			}
			for _, it := range decoded.Items {
				itemsByID[it.ItemID] = it
			}
			if !decoded.TurnRunning && decoded.Type == chatjournal.WireEventBatch {
				turnDone = true
			}
		case <-timeout:
			t.Fatalf("timed out waiting for mid-turn completion (sawSnapshot=%v sawBatch=%v)", sawSnapshot, sawBatch)
		}
	}

	if !sawSnapshot || !sawSnapCompacting || !sawSnapMainTool || !sawSnapSubTool || !sawSnapChildTool || !sawBatch || !sawTextAppend {
		t.Fatalf(
			"incomplete snapshot continuity (snap=%v compact=%v main=%v sub=%v child=%v batch=%v append=%v)",
			sawSnapshot, sawSnapCompacting, sawSnapMainTool, sawSnapSubTool, sawSnapChildTool, sawBatch, sawTextAppend,
		)
	}

	if got := itemsByID["tool-main-1"].OutputHead; got != "compiling...\nok\n" {
		t.Fatalf("tool-main-1 output = %q, want %q", got, "compiling...\nok\n")
	}
	foundMainReply := false
	foundSubReply := false
	for _, it := range itemsByID {
		if it.Kind != chatjournal.ItemKindMessage || it.Role != "assistant" {
			continue
		}
		if it.ProducerAgentID == "" && it.Text == "Step 1: done!" {
			foundMainReply = true
		}
		if it.ProducerAgentID == "worker-1" && it.Text == "sub partial complete." {
			foundSubReply = true
		}
	}
	if !foundMainReply || !foundSubReply {
		t.Fatalf("missing reconstructed replies (main=%v sub=%v)", foundMainReply, foundSubReply)
	}

	page, err := h.chatSvc.HistoryPage(ctx, chat.HistoryPageRequest{SessionID: "sess-mid", Limit: 50})
	if err != nil {
		t.Fatalf("HistoryPage: %v", err)
	}
	seenIDs := make(map[string]int)
	for _, row := range page.Items {
		seenIDs[row.ItemID]++
		if seenIDs[row.ItemID] > 1 {
			t.Fatalf("duplicate persisted row ID %q in history page", row.ItemID)
		}
	}
}

func stageSXSVersionFixture(
	t *testing.T,
	appRoot, version string,
	exeBytes, vtBytes, conptyBytes []byte,
) sxs.CurrentPointer {
	t.Helper()
	verDir := filepath.Join(appRoot, sxs.VersionsDirName, version)
	if err := os.MkdirAll(verDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", verDir, err)
	}
	exePath := filepath.Join(verDir, sxs.DefaultTargetExe)
	vtPath := filepath.Join(verDir, sxs.DefaultGhosttyVTDLL)
	conptyPath := filepath.Join(verDir, sxs.DefaultConPTYDLL)
	if err := os.WriteFile(exePath, exeBytes, 0o755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	if err := os.WriteFile(vtPath, vtBytes, 0o644); err != nil {
		t.Fatalf("write vt: %v", err)
	}
	if err := os.WriteFile(conptyPath, conptyBytes, 0o644); err != nil {
		t.Fatalf("write conpty: %v", err)
	}

	exeHash, err := sxs.FileSHA256(exePath)
	if err != nil {
		t.Fatalf("hash exe: %v", err)
	}
	vtHash, err := sxs.FileSHA256(vtPath)
	if err != nil {
		t.Fatalf("hash vt: %v", err)
	}
	conptyHash, err := sxs.FileSHA256(conptyPath)
	if err != nil {
		t.Fatalf("hash conpty: %v", err)
	}

	sums := strings.Join([]string{
		exeHash + "  " + sxs.DefaultTargetExe,
		vtHash + "  " + sxs.DefaultGhosttyVTDLL,
		conptyHash + "  " + sxs.DefaultConPTYDLL,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(verDir, sxs.ChecksumsFileName), []byte(sums), 0o644); err != nil {
		t.Fatalf("write SHA256SUMS.txt: %v", err)
	}

	return sxs.CurrentPointer{
		SchemaVersion:   sxs.PointerSchemaVersion,
		Version:         version,
		TargetExe:       sxs.DefaultTargetExe,
		TargetExeSHA256: exeHash,
		GhosttyVTDLL:    sxs.DefaultGhosttyVTDLL,
		GhosttyVTSHA256: vtHash,
		ConPTYDLL:       sxs.DefaultConPTYDLL,
		ConPTYDLLSHA256: conptyHash,
		UpdatedAt:       "2026-12-24T00:00:00Z",
	}
}

func findRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func TestSXSSwitchRollbackAndShimDrainHandoffDeferredBusy(t *testing.T) {
	appRoot := t.TempDir()
	ptr1 := stageSXSVersionFixture(t, appRoot, "1.0.0", []byte("exe-v1"), []byte("vt-v1"), []byte("conpty-v1"))
	_ = stageSXSVersionFixture(t, appRoot, "2.0.0", []byte("exe-v2"), []byte("vt-v2"), []byte("conpty-v2"))
	_ = stageSXSVersionFixture(t, appRoot, "3.0.0", []byte("exe-v3"), []byte("vt-v3"), []byte("conpty-v3"))

	if err := sxs.WriteCurrentPointerAtomic(appRoot, ptr1); err != nil {
		t.Fatalf("WriteCurrentPointerAtomic v1: %v", err)
	}
	fixedNow := func() time.Time { return time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC) }

	ptr2, err := sxs.SwitchVersion(appRoot, "2.0.0", sxs.SwitchOptions{Now: fixedNow})
	if err != nil {
		t.Fatalf("SwitchVersion 2.0.0: %v", err)
	}
	if ptr2.Version != "2.0.0" || ptr2.PreviousVersion != "1.0.0" {
		t.Fatalf("SwitchVersion 2.0.0 pointer = %+v", ptr2)
	}
	if _, err := sxs.ResolveFastOrVerify(appRoot, ptr2); err != nil {
		t.Fatalf("ResolveFastOrVerify 2.0.0: %v", err)
	}

	v3VT := filepath.Join(appRoot, sxs.VersionsDirName, "3.0.0", sxs.DefaultGhosttyVTDLL)
	if err := os.WriteFile(v3VT, []byte("corrupted-v3-vt"), 0o644); err != nil {
		t.Fatalf("corrupt v3: %v", err)
	}
	if _, err := sxs.SwitchVersion(appRoot, "3.0.0", sxs.SwitchOptions{Now: fixedNow}); err == nil {
		t.Fatal("expected SwitchVersion to reject SHA256SUMS.txt mismatch")
	}
	stillV2, err := sxs.ReadCurrentPointer(appRoot)
	if err != nil || stillV2.Version != "2.0.0" || stillV2.PreviousVersion != "1.0.0" {
		t.Fatalf("current.json mutated after failed switch: ptr=%+v err=%v", stillV2, err)
	}

	v2Exe := filepath.Join(appRoot, sxs.VersionsDirName, "2.0.0", sxs.DefaultTargetExe)
	if err := os.WriteFile(v2Exe, []byte("tampered-v2-exe"), 0o755); err != nil {
		t.Fatalf("tamper v2 exe: %v", err)
	}
	if _, err := sxs.ResolveAndVerify(appRoot, stillV2); err == nil {
		t.Fatal("expected ResolveAndVerify to reject tampered v2 exe")
	}

	rolled, err := sxs.RollbackVersion(appRoot, fixedNow)
	if err != nil {
		t.Fatalf("RollbackVersion: %v", err)
	}
	if rolled.Version != "1.0.0" || rolled.PreviousVersion != "2.0.0" {
		t.Fatalf("unexpected rollback pointer: %+v", rolled)
	}
	if _, err := sxs.ResolveAndVerify(appRoot, rolled); err != nil {
		t.Fatalf("ResolveAndVerify after rollback: %v", err)
	}

	if runtime.GOOS != "windows" {
		return
	}

	repoRoot := findRepoRoot(t)
	shimBin := filepath.Join(t.TempDir(), "neowarp-shim.exe")
	buildCmd := exec.Command("go", "build", "-tags", "mygo_nowebview", "-o", shimBin, "./cmd/neowarp-shim")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build neowarp-shim: %v\n%s", err, string(out))
	}

	ctx := context.Background()
	var onEvent func(adapters.SessionEvent)
	turnReady := make(chan struct{}, 1)
	h := newHotUpdateDaemonHarness(t, func(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
		onEvent = cfg.OnEvent
		return &fakeLiveSession{
			id: "shim-drain-live",
			sendFn: func(_ context.Context, _ adapters.PromptRequest) error {
				cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnStarted, TurnID: "turn-shim-1"})
				select {
				case turnReady <- struct{}{}:
				default:
				}
				return nil
			},
		}, nil
	})

	cli := h.dial(t, ctx, nil)
	if err := cli.Call(ctx, rpcv1.MethodChatSessionCreate, chat.CreateSessionRequest{
		ID:           "sess-shim",
		WorkspaceDir: t.TempDir(),
		ProviderKind: "codex",
	}, nil); err != nil {
		t.Fatalf("chat.session.create: %v", err)
	}
	if err := cli.Call(ctx, rpcv1.MethodChatSessionSend, chat.SendRequest{
		SessionID: "sess-shim",
		MessageID: "msg-shim-1",
		Text:      "busy turn for shim",
	}, nil); err != nil {
		t.Fatalf("chat.session.send: %v", err)
	}
	<-turnReady

	runShimDrain := func() map[string]any {
		t.Helper()
		cmd := exec.Command(
			shimBin,
			"--drain-handoff",
			"--app-root", appRoot,
			"--target-version", "2.0.0",
			"--pipe", h.ep.Address,
			"--timeout", "3s",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("neowarp-shim --drain-handoff failed: %v\n%s", err, string(out))
		}
		var doc map[string]any
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatalf("parse shim drain output %q: %v", string(out), err)
		}
		return doc
	}

	busyDoc := runShimDrain()
	if busyDoc["status"] != "deferred_busy" || busyDoc["busy"] != true || busyDoc["active_chat_turns"] != float64(1) {
		t.Fatalf("expected shim deferred_busy result, got %+v", busyDoc)
	}

	onEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, TurnID: "turn-shim-1"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		turns, _, _ := h.chatSvc.ActiveWorkStats()
		if turns == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	drainedDoc := runShimDrain()
	if drainedDoc["status"] != "drained" {
		t.Fatalf("expected shim drained result after turn completed, got %+v", drainedDoc)
	}

	portableRoot := t.TempDir()
	portableDataDir := filepath.Join(portableRoot, "data")
	if err := os.MkdirAll(portableDataDir, 0o755); err != nil {
		t.Fatalf("mkdir portable data: %v", err)
	}
	portableHarness := newHotUpdateDaemonHarnessAt(t, portableDataDir, nil)

	portableCmd := exec.Command(
		shimBin,
		"--drain-handoff",
		"--app-root", portableRoot,
		"--target-version", "2.0.0",
		"--timeout", "3s",
	)
	var cleanEnv []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, "NEOWARP_ADE_DATA_DIR") {
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}
	portableCmd.Env = cleanEnv
	portableOut, err := portableCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("portable neowarp-shim --drain-handoff failed: %v\n%s", err, string(portableOut))
	}
	var portableDoc map[string]any
	if err := json.Unmarshal(portableOut, &portableDoc); err != nil {
		t.Fatalf("parse portable shim drain output %q: %v", string(portableOut), err)
	}
	if portableDoc["status"] != "drained" {
		t.Fatalf("expected portable shim status=drained, got %+v", portableDoc)
	}
	if portableDoc["pipe_name"] != portableHarness.ep.Address {
		t.Fatalf("portable pipe_name = %v, want %q", portableDoc["pipe_name"], portableHarness.ep.Address)
	}
}
