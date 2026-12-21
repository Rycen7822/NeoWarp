package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/desktop/approvals"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type daemonStartFlight struct {
	done     chan struct{}
	refs     int
	gen      uint64
	deactGen uint64
	cancel   context.CancelFunc
	err      error
}

// ConnectDaemon connects on demand to a running local neowarpd IPC endpoint
// (Named Pipe on Windows, 0700 Unix socket on Linux/macOS). Basic terminal mode
// NEVER invokes ConnectDaemon automatically.
func (h *ADEHost) ConnectDaemon(ctx context.Context, ep *ipc.Endpoint) (*ipc.Client, error) {
	return h.connectDaemonWithGen(ctx, ep, false, 0, 0)
}

func (h *ADEHost) daemonDemandActiveLocked() bool {
	return h.botsEnabled || len(h.chatSessions) > 0 || h.projectsActive
}

func (h *ADEHost) clearDaemonClientStateLocked() {
	h.daemonClient = nil
	h.chatDecoders = nil
	h.botsDaemonSuspended = false
	h.botsSuspendSynced = false
	h.botsSuspendedGen = 0
}

func (h *ADEHost) liveDaemonClientLocked() *ipc.Client {
	if h.daemonClient == nil {
		return nil
	}
	if h.daemonClient.Closed() {
		h.clearDaemonClientStateLocked()
		return nil
	}
	return h.daemonClient
}

func (h *ADEHost) detachDaemonLocked(keepProc bool) (*ipc.Client, io.Closer) {
	client := h.daemonClient
	h.clearDaemonClientStateLocked()
	var proc io.Closer
	if keepProc {
		h.daemonProc = nil
	} else {
		proc = h.daemonProc
		h.daemonProc = nil
	}
	return client, proc
}

func (h *ADEHost) watchDaemonClient(client *ipc.Client) {
	if client == nil {
		return
	}
	doneCh := client.Done()
	go func() {
		<-doneCh
		h.mu.Lock()
		if h.daemonClient == client {
			h.clearDaemonClientStateLocked()
		}
		stillConnected := h.liveDaemonClientLocked() != nil
		appState := h.approvalsState
		h.mu.Unlock()
		if !stillConnected {
			if appState != nil {
				appState.SetDaemonClient(nil, "")
			}
			h.notifyDaemonDisconnected()
		}
	}()
}

func (h *ADEHost) daemonFlightErrLocked(deactGen, daemonGen uint64, requireDemand bool) error {
	if h.closed {
		return ipc.ErrClientClosed
	}
	if h.deactivateGen != deactGen || h.daemonGen != daemonGen {
		return ErrDeactivated
	}
	if requireDemand && !h.daemonDemandActiveLocked() {
		return ErrDeactivated
	}
	return nil
}

func (h *ADEHost) cancelDaemonFlightLocked() context.CancelFunc {
	h.daemonGen++
	if h.daemonFlight == nil {
		return nil
	}
	cancel := h.daemonFlight.cancel
	h.daemonFlight = nil
	return cancel
}

func resolveDaemonEndpoint(ep *ipc.Endpoint, dataDir string) (ipc.Endpoint, error) {
	if ep != nil {
		return *ep, nil
	}
	target, err := ipc.DefaultEndpoint(dataDir)
	if err != nil {
		return ipc.Endpoint{}, fmt.Errorf("desktop: resolve daemon ipc endpoint: %w", err)
	}
	return target, nil
}

func (h *ADEHost) connectDaemonWithGen(
	ctx context.Context,
	ep *ipc.Endpoint,
	hasExpected bool,
	expectedDeactGen, expectedDaemonGen uint64,
) (*ipc.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	if hasExpected {
		if err := h.daemonFlightErrLocked(expectedDeactGen, expectedDaemonGen, true); err != nil {
			h.mu.Unlock()
			return nil, err
		}
	} else if h.closed {
		h.mu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	if c := h.liveDaemonClientLocked(); c != nil {
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	}
	gen := h.deactivateGen
	dGen := h.daemonGen
	if hasExpected {
		gen = expectedDeactGen
		dGen = expectedDaemonGen
	}
	dataDir := h.dataDir
	dialer := h.cfg.DaemonDialer
	clientCfg := h.cfg.DaemonClientConfig
	h.mu.Unlock()

	origNotif := clientCfg.OnNotification
	clientCfg.OnNotification = func(method string, params json.RawMessage) {
		if origNotif != nil {
			origNotif(method, params)
		}
		h.handleDaemonNotification(method, params)
	}

	target, err := resolveDaemonEndpoint(ep, dataDir)
	if err != nil {
		return nil, err
	}
	if dialer == nil {
		dialer = ipc.Dial
	}
	client, err := dialer(ctx, target, clientCfg)
	if err != nil {
		return nil, fmt.Errorf("desktop: dial neowarpd %s: %w", target.Address, err)
	}
	if client.Closed() {
		_ = client.Close()
		return nil, ipc.ErrClientClosed
	}

	h.mu.Lock()
	if err := h.daemonFlightErrLocked(gen, dGen, hasExpected); err != nil {
		h.mu.Unlock()
		_ = client.Close()
		return nil, err
	}
	if existing := h.liveDaemonClientLocked(); existing != nil {
		h.mu.Unlock()
		_ = client.Close()
		return existing, nil
	}
	h.clearDaemonClientStateLocked()
	h.daemonClient = client
	var appState *approvals.State
	if h.approvalsActive {
		appState = h.approvalsState
	}
	wsRoot := h.workspaceRoot
	h.mu.Unlock()
	if appState != nil {
		appState.SetDaemonClient(client, wsRoot)
		go func() {
			_ = appState.SyncFromDaemon(context.Background(), client)
		}()
	}
	h.notifyDaemonConnected(client)
	h.watchDaemonClient(client)
	return client, nil
}

func (h *ADEHost) DaemonClient() *ipc.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.liveDaemonClientLocked()
}

func (h *ADEHost) DaemonConnected() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.liveDaemonClientLocked() != nil
}

// SetBotsKeepDaemonAlive configures whether an on-demand spawned neowarpd
// survives ADEHost.Close and DisableBots.
func (h *ADEHost) SetBotsKeepDaemonAlive(keep bool) {
	h.mu.Lock()
	h.keepDaemonAlive = keep
	client := h.liveDaemonClientLocked()
	h.mu.Unlock()
	_ = callDaemonBounded(nil, client, rpcv1.MethodBotRuntimeKeepAlive, rpcv1.BotRuntimeKeepAliveParams{KeepAlive: keep})
}

func (h *ADEHost) BotsKeepDaemonAlive() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.keepDaemonAlive
}

// EnsureDaemonRunning connects to an existing local neowarpd or spawns one on
// demand via procutil.HideWindow (never called automatically in basic mode).
func (h *ADEHost) EnsureDaemonRunning(ctx context.Context, ep *ipc.Endpoint) (*ipc.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, ipc.ErrClientClosed
	}
	if !h.daemonDemandActiveLocked() {
		h.mu.Unlock()
		return nil, ErrDeactivated
	}
	if c := h.liveDaemonClientLocked(); c != nil {
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	}
	target, err := resolveDaemonEndpoint(ep, h.dataDir)
	if err != nil {
		h.mu.Unlock()
		return nil, err
	}

	flight := h.daemonFlight
	if flight != nil {
		flight.refs++
		h.mu.Unlock()
	} else {
		flightCtx, cancel := context.WithCancel(context.Background())
		flight = &daemonStartFlight{
			done:     make(chan struct{}),
			refs:     1,
			gen:      h.daemonGen,
			deactGen: h.deactivateGen,
			cancel:   cancel,
		}
		h.daemonFlight = flight
		dataDir := h.dataDir
		spawner := h.cfg.DaemonSpawner
		keepAlive := h.keepDaemonAlive
		h.mu.Unlock()
		go h.runDaemonStartFlight(flight, flightCtx, dataDir, target, spawner, keepAlive)
	}

	select {
	case <-flight.done:
		h.releaseDaemonFlight(flight, false)
		if flight.err != nil {
			return nil, flight.err
		}
		h.mu.Lock()
		if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
			h.mu.Unlock()
			return nil, err
		}
		c := h.liveDaemonClientLocked()
		needUnsuspend := h.botsEnabled && h.botsDaemonSuspended
		h.mu.Unlock()
		if c == nil {
			return nil, ErrDeactivated
		}
		if needUnsuspend {
			_ = h.reconcileBotsSuspend(ctx, c)
		}
		return c, nil
	case <-ctx.Done():
		h.releaseDaemonFlight(flight, true)
		return nil, ctx.Err()
	}
}

func (h *ADEHost) releaseDaemonFlight(flight *daemonStartFlight, cancelIfEmpty bool) {
	var cancelFn context.CancelFunc
	h.mu.Lock()
	if flight.refs > 0 {
		flight.refs--
	}
	if cancelIfEmpty && flight.refs == 0 {
		if h.daemonFlight == flight {
			h.daemonFlight = nil
		}
		cancelFn = flight.cancel
	}
	h.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
}

func (h *ADEHost) finishDaemonFlight(flight *daemonStartFlight, err error) {
	h.mu.Lock()
	if h.daemonFlight == flight {
		h.daemonFlight = nil
	}
	h.mu.Unlock()
	flight.err = err
	close(flight.done)
	flight.cancel()
}

func (h *ADEHost) runDaemonStartFlight(
	flight *daemonStartFlight,
	ctx context.Context,
	dataDir string,
	target ipc.Endpoint,
	spawner DaemonSpawnFunc,
	keepAlive bool,
) {
	if _, err := h.connectDaemonWithGen(ctx, &target, true, flight.deactGen, flight.gen); err == nil {
		h.finishDaemonFlight(flight, nil)
		return
	} else if errors.Is(err, ErrDeactivated) || errors.Is(err, ipc.ErrClientClosed) || ctx.Err() != nil {
		h.finishDaemonFlight(flight, err)
		return
	}

	if spawner == nil {
		spawner = func(sctx context.Context, dir string, endpoint ipc.Endpoint) (io.Closer, error) {
			return defaultSpawnDaemon(sctx, dir, endpoint, keepAlive)
		}
	}

	h.mu.Lock()
	if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
		h.mu.Unlock()
		h.finishDaemonFlight(flight, err)
		return
	}
	alreadySpawned := h.daemonProc != nil
	h.mu.Unlock()

	var spawned io.Closer
	if !alreadySpawned {
		proc, err := spawner(ctx, dataDir, target)
		if err != nil {
			h.finishDaemonFlight(flight, fmt.Errorf("desktop: spawn neowarpd: %w", err))
			return
		}
		h.mu.Lock()
		if err := h.daemonFlightErrLocked(flight.deactGen, flight.gen, true); err != nil {
			h.mu.Unlock()
			if proc != nil {
				_ = proc.Close()
			}
			h.finishDaemonFlight(flight, err)
			return
		}
		if h.daemonProc == nil {
			h.daemonProc = proc
			spawned = proc
			h.watchSpawnedDaemonLocked(proc)
			h.mu.Unlock()
		} else {
			h.mu.Unlock()
			if proc != nil {
				_ = proc.Close()
			}
		}
	}

	var lastErr error
	backoff := 20 * time.Millisecond
	for attempt := 0; attempt < 25; attempt++ {
		_, err := h.connectDaemonWithGen(ctx, &target, true, flight.deactGen, flight.gen)
		if err == nil {
			h.finishDaemonFlight(flight, nil)
			return
		}
		lastErr = err
		if errors.Is(err, ErrDeactivated) || errors.Is(err, ipc.ErrClientClosed) || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			lastErr = ctx.Err()
			goto dialFailed
		case <-timer.C:
		}
		if backoff < 100*time.Millisecond {
			backoff += 20 * time.Millisecond
		}
	}

dialFailed:
	if spawned != nil {
		h.mu.Lock()
		if h.daemonProc == spawned {
			h.daemonProc = nil
		}
		h.mu.Unlock()
		_ = spawned.Close()
	}
	h.finishDaemonFlight(flight, lastErr)
}

type daemonExitNotifier interface {
	Done() <-chan struct{}
}

func (h *ADEHost) watchSpawnedDaemonLocked(proc io.Closer) {
	notifier, ok := proc.(daemonExitNotifier)
	if !ok {
		return
	}
	doneCh := notifier.Done()
	if doneCh == nil {
		return
	}
	go func() {
		<-doneCh
		h.mu.Lock()
		var staleClient *ipc.Client
		var appState *approvals.State
		if h.daemonProc == proc {
			h.daemonProc = nil
			staleClient = h.daemonClient
			h.clearDaemonClientStateLocked()
			appState = h.approvalsState
		}
		stillConnected := h.liveDaemonClientLocked() != nil
		h.mu.Unlock()
		if staleClient != nil {
			_ = staleClient.Close()
			if !stillConnected {
				if appState != nil {
					appState.SetDaemonClient(nil, "")
				}
				h.notifyDaemonDisconnected()
			}
		}
	}()
}

type spawnedDaemonHandle struct {
	cmd  *exec.Cmd
	done chan struct{}
	once sync.Once
}

func (s *spawnedDaemonHandle) Done() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.done
}

func (s *spawnedDaemonHandle) Close() error {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return nil
	}
	var err error
	s.once.Do(func() {
		select {
		case <-s.done:
			return
		case <-time.After(250 * time.Millisecond):
		}
		err = s.cmd.Process.Kill()
		<-s.done
	})
	return err
}

func defaultSpawnDaemon(_ context.Context, dataDir string, ep ipc.Endpoint, keepAlive bool) (io.Closer, error) {
	bin, err := resolveDaemonBinary()
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, 6)
	if strings.TrimSpace(dataDir) != "" {
		args = append(args, "-data-dir", dataDir)
	}
	if strings.TrimSpace(ep.Address) != "" {
		if ep.Kind == ipc.TransportNamedPipe {
			args = append(args, "-pipe", ep.Address)
		} else if ep.Kind == ipc.TransportUnixSocket {
			args = append(args, "-socket", ep.Address)
		}
	}
	if keepAlive {
		args = append(args, "-keep-alive")
	}
	cmd := exec.Command(bin, args...)
	procutil.HideWindow(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return &spawnedDaemonHandle{cmd: cmd, done: done}, nil
}

func resolveDaemonBinary() (string, error) {
	name := "neowarpd"
	if runtime.GOOS == "windows" {
		name = "neowarpd.exe"
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), name)
		if info, statErr := os.Stat(cand); statErr == nil && !info.IsDir() {
			return cand, nil
		}
	}
	return exec.LookPath(name)
}

func (h *ADEHost) stopIdleDaemonLocked(removed bool) func() {
	if !removed || h.botsEnabled || h.botsMod != nil || h.projectsActive {
		return nil
	}
	flightCancel := h.cancelDaemonFlightLocked()
	client, proc := h.detachDaemonLocked(false)
	appState := h.approvalsState
	return func() {
		if flightCancel != nil {
			flightCancel()
		}
		_ = closeDetachedDaemon(context.Background(), client, proc)
		if client != nil && !h.DaemonConnected() {
			if appState != nil {
				appState.SetDaemonClient(nil, "")
			}
			h.notifyDaemonDisconnected()
		}
	}
}

func (h *ADEHost) reconcileBotsSuspend(ctx context.Context, client *ipc.Client) error {
	if client == nil || client.Closed() {
		return nil
	}
	h.botsSuspendMu.Lock()
	defer h.botsSuspendMu.Unlock()

	var lastErr error
	for range 8 {
		h.mu.Lock()
		curClient := h.liveDaemonClientLocked()
		if curClient == nil || curClient != client {
			h.mu.Unlock()
			return lastErr
		}
		desiredSuspended := !h.botsEnabled
		gen := h.botsToggleGen
		if h.botsSuspendSynced && h.botsDaemonSuspended == desiredSuspended && h.botsSuspendedGen == gen {
			h.mu.Unlock()
			return nil
		}
		h.mu.Unlock()

		err := suspendDaemonBots(ctx, client, desiredSuspended)
		h.mu.Lock()
		stillSame := h.liveDaemonClientLocked() == client
		changed := h.botsToggleGen != gen
		if err == nil && stillSame {
			h.botsDaemonSuspended = desiredSuspended
			h.botsSuspendSynced = true
			h.botsSuspendedGen = gen
			if !changed {
				h.mu.Unlock()
				return nil
			}
			h.mu.Unlock()
			continue
		}
		if err != nil {
			if stillSame || !errors.Is(err, ipc.ErrClientClosed) {
				lastErr = err
			}
		}
		if !stillSame || !changed {
			h.mu.Unlock()
			return lastErr
		}
		h.mu.Unlock()
	}
	return lastErr
}

func closeDetachedDaemon(ctx context.Context, client *ipc.Client, proc io.Closer) error {
	var errs []error
	if proc != nil {
		_ = callDaemonBounded(ctx, client, rpcv1.MethodDaemonShutdown, nil)
	}
	if client != nil {
		if err := client.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if proc != nil {
		if err := proc.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func suspendDaemonBots(ctx context.Context, client *ipc.Client, suspended bool) error {
	return callDaemonBounded(ctx, client, rpcv1.MethodBotRuntimeSuspend, rpcv1.BotRuntimeSuspendParams{
		Suspended: &suspended,
	})
}

func callDaemonBounded(ctx context.Context, client *ipc.Client, method string, params any) error {
	if client == nil {
		return nil
	}
	rpcCtx, cancel := boundedRPCCtx(ctx, 2*time.Second)
	defer cancel()
	return client.Call(rpcCtx, method, params, nil)
}

func boundedRPCCtx(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		return context.WithTimeout(context.Background(), d)
	}
	if _, hasDeadline := parent.Deadline(); hasDeadline {
		return parent, func() {}
	}
	return context.WithTimeout(parent, d)
}

func (h *ADEHost) refreshApprovalsFromDaemonAsync() {
	h.mu.Lock()
	var appState *approvals.State
	if h.approvalsActive {
		appState = h.approvalsState
	}
	client := h.liveDaemonClientLocked()
	wsRoot := h.workspaceRoot
	h.mu.Unlock()
	if appState == nil || client == nil {
		return
	}
	appState.SetDaemonClient(client, wsRoot)
	go func() {
		_ = appState.SyncFromDaemon(context.Background(), client)
	}()
}

func (h *ADEHost) handleDaemonNotification(method string, params json.RawMessage) {
	if len(params) == 0 {
		return
	}
	if method == rpcv1.MethodChatEvent {
		h.handleChatEventNotification(params)
		return
	}
	if method == rpcv1.MethodEventNotify {
		h.refreshApprovalsFromDaemonAsync()
		return
	}
	if h.botEvents == nil {
		return
	}
	if method == rpcv1.MethodHostBotsEvent {
		var ev struct {
			Topic   string `json:"topic"`
			BotID   string `json:"botId"`
			BotIDSn string `json:"bot_id"`
			Payload any    `json:"payload"`
		}
		if json.Unmarshal(params, &ev) != nil || strings.TrimSpace(ev.Topic) == "" {
			return
		}
		botID := firstNonEmptyString(ev.BotID, ev.BotIDSn)
		_, _ = h.botEvents.PublishBotEvent(ev.Topic, botID, ev.Payload)
		return
	}
	var topic string
	switch {
	case strings.HasPrefix(method, "bot.item."):
		topic = "items"
	case strings.HasPrefix(method, "bot.group."):
		topic = "groups"
	case strings.HasPrefix(method, "bot.orchestration."):
		topic = "workers"
	case strings.HasPrefix(method, "bot.skill."):
		topic = "proposals"
	case strings.HasPrefix(method, "bot.message."):
		topic = "messages"
	default:
		return
	}
	var rawMap map[string]any
	if json.Unmarshal(params, &rawMap) != nil {
		return
	}
	botID, _ := rawMap["bot_id"].(string)
	if botID == "" {
		botID, _ = rawMap["botId"].(string)
	}
	_, _ = h.botEvents.PublishBotEvent(topic, botID, rawMap)
}

func (h *ADEHost) handleChatEventNotification(params json.RawMessage) {
	var msg struct {
		SessionID string            `json:"session_id"`
		Event     journal.WireEvent `json:"event"`
	}
	if json.Unmarshal(params, &msg) != nil || strings.TrimSpace(msg.SessionID) == "" {
		return
	}
	sessID := strings.TrimSpace(msg.SessionID)
	h.mu.Lock()
	sess := h.chatSessions[sessID]
	if sess == nil {
		h.mu.Unlock()
		return
	}
	if h.chatDecoders == nil {
		h.chatDecoders = make(map[string]*journal.TextAppendDecoder)
	}
	dec := h.chatDecoders[sessID]
	if dec == nil {
		dec = journal.NewTextAppendDecoder(journal.TextAppendCaps{
			TextAppend:       true,
			ToolOutputAppend: true,
		})
		h.chatDecoders[sessID] = dec
	}
	decoded, err := dec.Decode(msg.Event)
	if err != nil {
		delete(h.chatDecoders, sessID)
		client := h.liveDaemonClientLocked()
		shouldResync := client != nil && !h.chatResyncInFlight[sessID]
		if shouldResync {
			if h.chatResyncInFlight == nil {
				h.chatResyncInFlight = make(map[string]bool)
			}
			h.chatResyncInFlight[sessID] = true
		}
		h.mu.Unlock()
		if shouldResync {
			go h.resyncChatSessionFromHistory(sessID, sess, client)
		}
		return
	}
	h.mu.Unlock()
	h.applyWireEventToChatSession(sess, decoded)
}

type chatHistoryItem struct {
	ItemID         string           `json:"item_id"`
	TurnItemID     string           `json:"turn_item_id"`
	Kind           journal.ItemKind `json:"kind"`
	Role           string           `json:"role"`
	LifecycleState string           `json:"lifecycle_state"`
	PayloadJSON    string           `json:"payload_json"`
}

type chatHistoryPage struct {
	HasMoreBefore  bool              `json:"has_more_before"`
	BeforeSequence int64             `json:"before_sequence"`
	Items          []chatHistoryItem `json:"items"`
}

func extractJSONTextField(raw string) string {
	var p struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal([]byte(raw), &p)
	return p.Text
}

func appendWireChatRow(
	sess *chatui.SessionState,
	itemID, turnItemID string,
	kind journal.ItemKind,
	role, body, lifecycleState string,
) {
	streaming := lifecycleState == "running"
	row := chatui.NewMessageRow(itemID, turnItemID, chatRoleFromWire(kind, role), body, streaming)
	if lifecycleState == "failed" {
		row.ReportsFailure = true
	}
	applied := sess.AppendRow(row)
	if !streaming && applied != nil {
		applied.MarkDone()
	}
}

type wireToolPayload struct {
	Text      string          `json:"text,omitempty"`
	ToolName  string          `json:"tool_name,omitempty"`
	RawInput  json.RawMessage `json:"raw_input,omitempty"`
	RawOutput json.RawMessage `json:"raw_output,omitempty"`
	Output    string          `json:"output,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Lifecycle string          `json:"lifecycle_state,omitempty"`
}

type wirePromptOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}

type wirePromptQuestion struct {
	ID          string             `json:"id"`
	Header      string             `json:"header,omitempty"`
	Prompt      string             `json:"prompt,omitempty"`
	MultiSelect bool               `json:"multi_select,omitempty"`
	FreeText    bool               `json:"free_text,omitempty"`
	Options     []wirePromptOption `json:"options,omitempty"`
}

type wirePendingPrompt struct {
	PromptID        string               `json:"prompt_id"`
	RequestID       string               `json:"request_id,omitempty"`
	Kind            string               `json:"kind,omitempty"`
	Status          string               `json:"status,omitempty"`
	RiskLevel       string               `json:"risk_level,omitempty"`
	Title           string               `json:"title,omitempty"`
	ToolName        string               `json:"tool_name,omitempty"`
	Summary         string               `json:"summary,omitempty"`
	CommandPreview  string               `json:"command_preview,omitempty"`
	DiffPreview     string               `json:"diff_preview,omitempty"`
	SecurityWarning string               `json:"security_warning,omitempty"`
	AllowSession    bool                 `json:"allow_session,omitempty"`
	AllowProject    bool                 `json:"allow_project,omitempty"`
	Questions       []wirePromptQuestion `json:"questions,omitempty"`
}

func firstJSONString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstJSONInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if f, ok := m[k].(float64); ok && f > 0 {
			return int(f)
		}
	}
	return 0
}

func formatRawToolOutput(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		if text := firstJSONString(m, "output", "stdout", "text", "content", "error", "message"); text != "" {
			return text
		}
	}
	return trimmed
}

func toolStatusFromWire(lifecycle string, isErr bool) chatui.ToolStatus {
	switch strings.ToLower(strings.TrimSpace(lifecycle)) {
	case "running":
		return chatui.ToolStatusRunning
	case "failed":
		return chatui.ToolStatusFailed
	case "interrupted", "cancelled":
		return chatui.ToolStatusInterrupted
	default:
		if isErr {
			return chatui.ToolStatusFailed
		}
		return chatui.ToolStatusDone
	}
}

func buildWireToolBlock(it journal.WireItem) (chatui.ToolBlock, bool) {
	var tp wireToolPayload
	if strings.TrimSpace(it.PayloadJSON) != "" {
		_ = json.Unmarshal([]byte(it.PayloadJSON), &tp)
	}
	rawIn := it.RawInput
	if len(rawIn) == 0 {
		rawIn = tp.RawInput
	}
	rawOut := it.RawOutput
	if len(rawOut) == 0 {
		rawOut = tp.RawOutput
	}
	hasStructured := strings.TrimSpace(it.ToolName) != "" ||
		strings.TrimSpace(tp.ToolName) != "" ||
		len(rawIn) > 0 ||
		len(rawOut) > 0 ||
		strings.TrimSpace(it.OutputHead) != "" ||
		strings.TrimSpace(tp.Output) != "" ||
		it.IsError ||
		tp.IsError
	if !hasStructured {
		return chatui.ToolBlock{}, false
	}

	name := firstNonEmptyString(it.ToolName, tp.ToolName, it.Text, "tool")
	lifecycle := firstNonEmptyString(it.LifecycleState, tp.Lifecycle)
	isErr := it.IsError || tp.IsError || strings.EqualFold(lifecycle, "failed")
	output := firstNonEmptyString(it.OutputHead, tp.Output, formatRawToolOutput(rawOut))

	var command, path, summary, diffPatch string
	var line int
	if len(rawIn) > 0 {
		var inMap map[string]any
		if json.Unmarshal(rawIn, &inMap) == nil {
			command = firstJSONString(inMap, "command", "cmd", "CommandLine")
			path = firstJSONString(inMap, "file_path", "path", "filepath", "file")
			line = firstJSONInt(inMap, "line", "start_line")
			summary = firstJSONString(inMap, "description", "pattern", "query", "url")
			diffPatch = firstJSONString(inMap, "diff", "patch")
		}
	}
	if diffPatch == "" && len(rawOut) > 0 {
		var outMap map[string]any
		if json.Unmarshal(rawOut, &outMap) == nil {
			diffPatch = firstJSONString(outMap, "diff", "patch")
		}
	}
	if summary == "" {
		summary = firstNonEmptyString(path, command, name)
	}

	return chatui.ToolBlock{
		ID:        it.ItemID,
		Kind:      "tool",
		Name:      name,
		Summary:   summary,
		Path:      path,
		Line:      line,
		Command:   command,
		Output:    output,
		Status:    toolStatusFromWire(lifecycle, isErr),
		DiffPatch: diffPatch,
	}, true
}

func parseWirePromptRequest(it journal.WireItem) (*chatui.PromptRequest, string) {
	var wp wirePendingPrompt
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		var wrapped struct {
			Prompt *wirePendingPrompt `json:"prompt"`
		}
		if json.Unmarshal([]byte(raw), &wrapped) == nil && wrapped.Prompt != nil {
			wp = *wrapped.Prompt
		} else {
			_ = json.Unmarshal([]byte(raw), &wp)
		}
	}
	status := strings.ToLower(strings.TrimSpace(firstNonEmptyString(it.LifecycleState, wp.Status)))
	promptID := firstNonEmptyString(wp.PromptID, wp.RequestID, it.ItemID)
	if promptID == "" {
		return nil, status
	}
	kind := strings.ToLower(strings.TrimSpace(wp.Kind))
	if kind == "" {
		if it.Kind == journal.ItemKindApproval {
			kind = "approval"
		} else {
			kind = "question"
		}
	}
	qs := make([]chatui.PromptQuestion, 0, len(wp.Questions))
	for _, q := range wp.Questions {
		opts := make([]chatui.PromptOption, 0, len(q.Options))
		for _, o := range q.Options {
			opts = append(opts, chatui.PromptOption{
				ID:          o.ID,
				Label:       o.Label,
				Description: o.Description,
				Recommended: o.Recommended,
			})
		}
		qs = append(qs, chatui.PromptQuestion{
			ID:          q.ID,
			Header:      q.Header,
			Prompt:      q.Prompt,
			MultiSelect: q.MultiSelect,
			FreeText:    q.FreeText,
			Options:     opts,
		})
	}
	title := firstNonEmptyString(wp.Title, wp.ToolName, it.ToolName, it.Text)
	summary := firstNonEmptyString(wp.Summary, wp.SecurityWarning)
	return &chatui.PromptRequest{
		ID:             promptID,
		Kind:           kind,
		Title:          title,
		Summary:        summary,
		CommandPreview: wp.CommandPreview,
		DiffPreview:    wp.DiffPreview,
		RiskLevel:      wp.RiskLevel,
		AllowSession:   wp.AllowSession,
		AllowProject:   wp.AllowProject,
		Questions:      qs,
	}, status
}

func parseWireContextUsage(raw string) *chatui.ContextUsage {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil
	}
	var p struct {
		InputTokens      int64   `json:"input_tokens"`
		OutputTokens     int64   `json:"output_tokens"`
		CacheReadTokens  int64   `json:"cache_read_tokens"`
		CacheWriteTokens int64   `json:"cache_write_tokens"`
		TotalTokens      int64   `json:"total_tokens"`
		ContextWindow    int64   `json:"context_window"`
		UsedTokens       int     `json:"used_tokens"`
		WindowTokens     int     `json:"window_tokens"`
		Percentage       float32 `json:"percentage"`
		Critical         bool    `json:"critical"`
	}
	if json.Unmarshal([]byte(clean), &p) != nil {
		return nil
	}
	used := int(p.TotalTokens)
	if used <= 0 {
		used = int(p.InputTokens + p.OutputTokens + p.CacheReadTokens + p.CacheWriteTokens)
	}
	if used <= 0 {
		used = p.UsedTokens
	}
	window := int(p.ContextWindow)
	if window <= 0 {
		window = p.WindowTokens
	}
	pct := p.Percentage
	if pct <= 0 && window > 0 && used > 0 {
		pct = float32(used) * 100 / float32(window)
	}
	if pct > 100 {
		pct = 100
	}
	if used <= 0 && window <= 0 && pct <= 0 {
		return nil
	}
	return &chatui.ContextUsage{
		UsedTokens:   used,
		WindowTokens: window,
		Percentage:   pct,
		Critical:     p.Critical || pct >= 85,
	}
}

func applyWireItemToChatSession(sess *chatui.SessionState, it journal.WireItem) {
	if sess == nil {
		return
	}
	if it.Kind == journal.ItemKindApproval || it.Kind == journal.ItemKindQuestion {
		req, status := parseWirePromptRequest(it)
		switch status {
		case "pending":
			if req != nil {
				sess.ActivePrompt.Set(req)
			}
		case "answered", "rejected", "cancelled":
			cur := sess.ActivePrompt.Peek()
			if cur != nil && (cur.ID == it.ItemID || (req != nil && cur.ID == req.ID)) {
				sess.ActivePrompt.Set(nil)
			}
		}
		return
	}
	if it.Kind == journal.ItemKindToolCall {
		if blk, ok := buildWireToolBlock(it); ok {
			streaming := it.LifecycleState == "running"
			row := chatui.NewMessageRow(it.ItemID, it.TurnItemID, chatui.RoleTool, "", streaming)
			row.SetTools([]chatui.ToolBlock{blk})
			applied := sess.AppendRow(row)
			if !streaming && applied != nil {
				applied.MarkDone()
			}
			return
		}
	}
	body := it.Text
	if it.Kind == journal.ItemKindToolCall && it.OutputHead != "" {
		if body != "" {
			body += "\n" + it.OutputHead
		} else {
			body = it.OutputHead
		}
	}
	if it.Kind == journal.ItemKindTurn && strings.TrimSpace(body) == "" {
		return
	}
	appendWireChatRow(sess, it.ItemID, it.TurnItemID, it.Kind, it.Role, body, it.LifecycleState)
}

func (h *ADEHost) resyncChatSessionFromHistory(sessID string, sess *chatui.SessionState, client *ipc.Client) {
	defer func() {
		h.mu.Lock()
		delete(h.chatResyncInFlight, sessID)
		h.mu.Unlock()
	}()
	if sess == nil || client == nil || client.Closed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var page chatHistoryPage
	if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": sessID}, &page); err != nil {
		return
	}
	if len(page.Items) == 0 {
		return
	}
	update := func() {
		for _, it := range page.Items {
			text := extractJSONTextField(it.PayloadJSON)
			wire := journal.WireItem{
				ItemID:         it.ItemID,
				Kind:           it.Kind,
				Role:           it.Role,
				TurnItemID:     it.TurnItemID,
				LifecycleState: it.LifecycleState,
				Text:           text,
				PayloadJSON:    it.PayloadJSON,
			}
			if it.Kind == journal.ItemKindApproval || it.Kind == journal.ItemKindQuestion {
				applyWireItemToChatSession(sess, wire)
				continue
			}
			if it.Kind == journal.ItemKindToolCall {
				if _, ok := buildWireToolBlock(wire); ok {
					applyWireItemToChatSession(sess, wire)
					continue
				}
			}
			if text == "" && sess.Row(it.ItemID) != nil {
				continue
			}
			appendWireChatRow(sess, it.ItemID, it.TurnItemID, it.Kind, it.Role, text, it.LifecycleState)
		}
	}
	h.applyChatSessionUpdate(sess, update)
}

func chatRoleFromWire(kind journal.ItemKind, role string) chatui.Role {
	switch {
	case kind == journal.ItemKindStatus || role == "system":
		return chatui.RoleSystem
	case kind == journal.ItemKindToolCall || role == "tool":
		return chatui.RoleTool
	case role == "reasoning":
		return chatui.RoleReasoning
	case role == "user":
		return chatui.RoleUser
	default:
		return chatui.RoleAssistant
	}
}

func (h *ADEHost) applyChatSessionUpdate(sess *chatui.SessionState, update func()) {
	if sess == nil || update == nil {
		return
	}
	if sess.Post(update) {
		return
	}
	h.chatApplyMu.Lock()
	defer h.chatApplyMu.Unlock()
	if sess.Post(update) {
		return
	}
	update()
}

func (h *ADEHost) applyWireEventToChatSession(sess *chatui.SessionState, ev journal.WireEvent) {
	lifecycleChanged := !ev.TurnRunning
	promptEvent := false
	for _, it := range ev.Items {
		if it.Kind == journal.ItemKindApproval || it.Kind == journal.ItemKindQuestion {
			lifecycleChanged = true
			promptEvent = true
		} else if it.Kind == journal.ItemKindTurn {
			lifecycleChanged = true
		}
	}
	usage := parseWireContextUsage(ev.ContextUsageJSON)
	update := func() {
		for _, it := range ev.Items {
			applyWireItemToChatSession(sess, it)
		}
		if usage != nil {
			sess.ContextUsage.Set(usage)
		}
		sess.Busy.Set(ev.TurnRunning)
		if !ev.TurnRunning {
			sess.ActivityLine.Set("")
		}
		sess.ScrollToEnd()
	}
	h.applyChatSessionUpdate(sess, update)
	if promptEvent {
		h.refreshApprovalsFromDaemonAsync()
	}
	if lifecycleChanged && sess != nil {
		h.mu.Lock()
		hook := h.onChatLifecycle
		h.mu.Unlock()
		if hook != nil {
			hook(sess.SessionID)
		}
	}
}
