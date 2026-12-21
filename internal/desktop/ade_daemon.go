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
	"github.com/Rycen7822/NeoWarp/internal/i18n"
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
			h.settleAllChatSessionsOnDisconnect()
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
	h.resubscribeOpenChatSessionsAsync(client)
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
				h.settleAllChatSessionsOnDisconnect()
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
			h.settleAllChatSessionsOnDisconnect()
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
	CreatedAt      string           `json:"created_at"`
	UpdatedAt      string           `json:"updated_at"`
}

type chatHistoryPage struct {
	HasMoreBefore  bool              `json:"has_more_before"`
	BeforeSequence int64             `json:"before_sequence"`
	Items          []chatHistoryItem `json:"items"`
}

const defaultChatHistoryPageLimit = 250

func extractJSONTextField(raw string) string {
	var p struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal([]byte(raw), &p)
	return p.Text
}

type wireToolPayload struct {
	Text       string          `json:"text,omitempty"`
	ToolName   string          `json:"tool_name,omitempty"`
	ToolNameCC string          `json:"toolName,omitempty"`
	RawInput   json.RawMessage `json:"raw_input,omitempty"`
	RawInputCC json.RawMessage `json:"rawInput,omitempty"`
	RawOutput  json.RawMessage `json:"raw_output,omitempty"`
	RawOutCC   json.RawMessage `json:"rawOutput,omitempty"`
	Output     string          `json:"output,omitempty"`
	FilePath   string          `json:"file_path,omitempty"`
	FilePathCC string          `json:"filePath,omitempty"`
	Path       string          `json:"path,omitempty"`
	DiffPatch  string          `json:"diff_patch,omitempty"`
	DiffCC     string          `json:"diffPatch,omitempty"`
	Added      int             `json:"added,omitempty"`
	Removed    int             `json:"removed,omitempty"`
	ExitCode   *int            `json:"exit_code,omitempty"`
	ExitCodeCC *int            `json:"exitCode,omitempty"`
	IsError    bool            `json:"is_error,omitempty"`
	IsErrorCC  bool            `json:"isError,omitempty"`
	Status     string          `json:"status,omitempty"`
	Lifecycle  string          `json:"lifecycle_state,omitempty"`
	DurationMs int64           `json:"duration_ms,omitempty"`
	DurationCC int64           `json:"durationMs,omitempty"`
}

type wireTurnPayload struct {
	TurnID      string   `json:"turnID,omitempty"`
	TurnIDSnake string   `json:"turn_id,omitempty"`
	UserItemID  string   `json:"userItemId,omitempty"`
	StartedAt   string   `json:"startedAt,omitempty"`
	CompletedAt string   `json:"completedAt,omitempty"`
	DurationMs  int64    `json:"durationMs,omitempty"`
	DurationSN  int64    `json:"duration_ms,omitempty"`
	Outcome     string   `json:"outcome,omitempty"`
	ToolCount   int      `json:"toolCount,omitempty"`
	ErrorCount  int      `json:"errorCount,omitempty"`
	Added       int      `json:"added,omitempty"`
	Removed     int      `json:"removed,omitempty"`
	Files       []string `json:"files,omitempty"`
}

type wireStatusPayload struct {
	Text          string `json:"text,omitempty"`
	Notice        bool   `json:"notice,omitempty"`
	Presentation  string `json:"presentation,omitempty"`
	Detail        string `json:"detail,omitempty"`
	Meta          string `json:"meta,omitempty"`
	HarnessSwitch *struct {
		FromAgent string `json:"fromAgent,omitempty"`
		ToAgent   string `json:"toAgent,omitempty"`
		ToModel   string `json:"toModel,omitempty"`
	} `json:"harnessSwitch,omitempty"`
}

type wireMessageMetaPayload struct {
	StartedAt   string                    `json:"startedAt,omitempty"`
	StartedSN   string                    `json:"started_at,omitempty"`
	CompletedAt string                    `json:"completedAt,omitempty"`
	CompletedSN string                    `json:"completed_at,omitempty"`
	CreatedAt   string                    `json:"created_at,omitempty"`
	Timestamp   string                    `json:"timestamp,omitempty"`
	DurationMs  int64                     `json:"duration_ms,omitempty"`
	DurationCC  int64                     `json:"durationMs,omitempty"`
	Attachments []rpcv1.ChatAttachmentRef `json:"attachments,omitempty"`
	Reply       *chatui.ReplyTarget       `json:"reply,omitempty"`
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

func firstJSONIntPtr(m map[string]any, keys ...string) *int {
	for _, k := range keys {
		if f, ok := m[k].(float64); ok {
			v := int(f)
			return &v
		}
	}
	return nil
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
		if text := firstJSONString(m, "combinedOutput", "output", "text", "content"); text != "" {
			return text
		}
		stdout := firstJSONString(m, "stdout")
		stderr := firstJSONString(m, "stderr")
		if stdout != "" && stderr != "" {
			return stdout + "\n" + stderr
		}
		if stdout != "" {
			return stdout
		}
		if stderr != "" {
			return stderr
		}
		if text := firstJSONString(m, "error", "message"); text != "" {
			return text
		}
		return ""
	}
	var blocks []map[string]any
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, blk := range blocks {
			if v, ok := blk["text"].(string); ok && strings.TrimSpace(v) != "" {
				parts = append(parts, v)
			} else if inner, ok := blk["content"].(map[string]any); ok {
				if v, ok := inner["text"].(string); ok && strings.TrimSpace(v) != "" {
					parts = append(parts, v)
				}
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
		return ""
	}
	return trimmed
}

func toolStatusFromWire(lifecycle string, isErr bool) chatui.ToolStatus {
	switch strings.ToLower(strings.TrimSpace(lifecycle)) {
	case "running", "in_progress", "pending":
		return chatui.ToolStatusRunning
	case "failed", "error":
		return chatui.ToolStatusFailed
	case "interrupted", "cancelled", "canceled":
		return chatui.ToolStatusInterrupted
	default:
		if isErr {
			return chatui.ToolStatusFailed
		}
		return chatui.ToolStatusDone
	}
}

func isRedundantToolSummary(summary, name string) bool {
	s := strings.ToLower(strings.TrimSpace(summary))
	if s == "" {
		return true
	}
	if strings.EqualFold(s, strings.TrimSpace(name)) {
		return true
	}
	switch s {
	case "read_file", "edit_file", "write_file", "run_command", "execute", "bash", "shell", "tool":
		return true
	default:
		return false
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
	if len(rawIn) == 0 {
		rawIn = tp.RawInputCC
	}
	rawOut := it.RawOutput
	if len(rawOut) == 0 {
		rawOut = tp.RawOutput
	}
	if len(rawOut) == 0 {
		rawOut = tp.RawOutCC
	}
	toolName := firstNonEmptyString(it.ToolName, tp.ToolName, tp.ToolNameCC)
	filePath := firstNonEmptyString(it.FilePath, tp.FilePath, tp.FilePathCC, tp.Path)
	diffPatch := firstNonEmptyString(it.DiffPatch, tp.DiffPatch, tp.DiffCC)
	exitCode := it.ExitCode
	if exitCode == nil {
		exitCode = tp.ExitCode
	}
	if exitCode == nil {
		exitCode = tp.ExitCodeCC
	}
	hasStructured := toolName != "" ||
		filePath != "" ||
		diffPatch != "" ||
		exitCode != nil ||
		len(rawIn) > 0 ||
		len(rawOut) > 0 ||
		strings.TrimSpace(it.OutputHead) != "" ||
		strings.TrimSpace(tp.Output) != "" ||
		it.IsError ||
		tp.IsError ||
		tp.IsErrorCC
	if !hasStructured {
		return chatui.ToolBlock{}, false
	}

	name := firstNonEmptyString(toolName, it.Text, "tool")
	lifecycle := firstNonEmptyString(it.LifecycleState, tp.Lifecycle, tp.Status)
	output := firstNonEmptyString(it.OutputHead, tp.Output, formatRawToolOutput(rawOut))

	var command, summary string
	var line int
	if len(rawIn) > 0 {
		var inMap map[string]any
		if json.Unmarshal(rawIn, &inMap) == nil {
			command = firstJSONString(inMap, "command", "cmd", "CommandLine")
			if filePath == "" {
				filePath = firstJSONString(
					inMap, "file_path", "path", "filepath", "file",
					"Path", "AbsolutePath", "TargetFile", "DirectoryPath",
				)
			}
			line = firstJSONInt(inMap, "line", "start_line", "StartLine")
			summary = firstJSONString(
				inMap, "description", "focus", "Focus", "toolSummary",
				"title", "Title", "pattern", "Pattern", "query", "Query",
				"url", "Url", "action", "Action", "prompt", "Prompt",
			)
			if summary == "" {
				if steps, ok := inMap["steps"].([]any); ok && len(steps) > 0 {
					summary = fmt.Sprintf("%d steps", len(steps))
				}
			}
			if diffPatch == "" {
				diffPatch = firstJSONString(inMap, "diff_patch", "diff", "patch")
			}
		}
	}
	if len(rawOut) > 0 {
		var outMap map[string]any
		if json.Unmarshal(rawOut, &outMap) == nil {
			if diffPatch == "" {
				diffPatch = firstJSONString(outMap, "diff_patch", "diff", "patch")
			}
			if exitCode == nil {
				exitCode = firstJSONIntPtr(outMap, "exit_code", "exitCode")
			}
		}
	}
	isErr := it.IsError || tp.IsError || tp.IsErrorCC ||
		strings.EqualFold(lifecycle, "failed") ||
		(exitCode != nil && *exitCode != 0)
	added := it.Added
	if added == 0 {
		added = tp.Added
	}
	removed := it.Removed
	if removed == 0 {
		removed = tp.Removed
	}
	if filePath != "" && isRedundantToolSummary(summary, name) {
		summary = filePath
	} else if command != "" && isRedundantToolSummary(summary, name) {
		summary = command
	} else if summary == "" {
		summary = firstNonEmptyString(filePath, command, name)
	}
	if name != "" && len(summary) > len(name)+1 && strings.EqualFold(summary[:len(name)], name) && summary[len(name)] == ' ' {
		if trimmed := strings.TrimSpace(summary[len(name)+1:]); trimmed != "" {
			summary = trimmed
		}
	}

	return chatui.ToolBlock{
		ID:        it.ItemID,
		Kind:      "tool",
		Name:      name,
		Summary:   summary,
		Path:      filePath,
		Line:      line,
		Command:   command,
		Output:    output,
		Status:    toolStatusFromWire(lifecycle, isErr),
		DiffPatch: diffPatch,
		Additions: added,
		Deletions: removed,
	}, true
}

func parseWireTimestamp(raw string) time.Time {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return time.Time{}
	}
	if ts := journal.ParseTime(clean); !ts.IsZero() {
		return ts.Local()
	}
	if ts, err := time.Parse(time.RFC3339, clean); err == nil {
		return ts.Local()
	}
	return time.Time{}
}

func parseWireMetaAndTiming(it journal.WireItem) (time.Time, int64, wireMessageMetaPayload) {
	var meta wireMessageMetaPayload
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &meta)
	}
	created := parseWireTimestamp(firstNonEmptyString(
		it.CreatedAt, meta.StartedAt, meta.StartedSN, meta.CreatedAt, meta.Timestamp,
	))
	durMs := it.DurationMs
	if durMs <= 0 {
		durMs = meta.DurationMs
	}
	if durMs <= 0 {
		durMs = meta.DurationCC
	}
	if durMs <= 0 && !created.IsZero() && it.LifecycleState != "running" {
		ended := parseWireTimestamp(firstNonEmptyString(it.UpdatedAt, meta.CompletedAt, meta.CompletedSN))
		if !ended.IsZero() && ended.After(created) {
			durMs = ended.Sub(created).Milliseconds()
		}
	}
	return created, durMs, meta
}

func wireItemFromHistoryItem(it chatHistoryItem) journal.WireItem {
	return journal.WireItem{
		ItemID:         it.ItemID,
		Kind:           it.Kind,
		Role:           it.Role,
		TurnItemID:     it.TurnItemID,
		LifecycleState: it.LifecycleState,
		Text:           extractJSONTextField(it.PayloadJSON),
		PayloadJSON:    it.PayloadJSON,
		CreatedAt:      it.CreatedAt,
		UpdatedAt:      it.UpdatedAt,
	}
}

func mapWireStatusPresentation(it journal.WireItem, body string) (string, string, string, string) {
	var sp wireStatusPayload
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &sp)
	}
	if body == "" {
		body = sp.Text
	}
	pres := strings.ToLower(strings.TrimSpace(sp.Presentation))
	meta := strings.TrimSpace(sp.Meta)
	detail := strings.TrimSpace(sp.Detail)
	switch pres {
	case "harness-switched", "switched":
		if sp.HarnessSwitch != nil {
			if meta == "" && strings.TrimSpace(sp.HarnessSwitch.ToModel) != "" {
				meta = strings.TrimSpace(sp.HarnessSwitch.ToModel)
			}
			fromLbl := chatui.AgentDisplayName(sp.HarnessSwitch.FromAgent)
			toLbl := chatui.AgentDisplayName(sp.HarnessSwitch.ToAgent)
			if fromLbl != "" && toLbl != "" {
				body = fmt.Sprintf("%s → %s", fromLbl, toLbl)
			}
		}
		return "switched", body, detail, meta
	case "compaction":
		if strings.EqualFold(strings.TrimSpace(body), "Context compacted") {
			body = ""
		}
		return "compaction", body, detail, meta
	case "forked":
		return "forked", body, detail, meta
	case "cleared":
		if strings.EqualFold(strings.TrimSpace(body), "Context cleared") {
			body = ""
		}
		return "cleared", body, detail, meta
	case "account_switch":
		return "account_switch", body, detail, meta
	default:
		if sp.Notice {
			return "notice", body, detail, meta
		}
		return "", body, detail, meta
	}
}

func parseWireTurnSettlement(it journal.WireItem) (string, int64, int, int, []string, bool) {
	if it.Kind != journal.ItemKindTurn {
		return "", 0, 0, 0, nil, false
	}
	var tp wireTurnPayload
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &tp)
	}
	turnID := firstNonEmptyString(it.TurnItemID, tp.TurnID, tp.TurnIDSnake, it.ItemID)
	lifecycle := strings.ToLower(strings.TrimSpace(firstNonEmptyString(it.LifecycleState, tp.Outcome)))
	settled := lifecycle == "completed" || lifecycle == "failed" ||
		lifecycle == "interrupted" || lifecycle == "cancelled" || lifecycle == "canceled"
	if !settled || turnID == "" {
		return turnID, 0, 0, 0, nil, false
	}
	durMs := it.DurationMs
	if durMs <= 0 {
		durMs = tp.DurationMs
	}
	if durMs <= 0 {
		durMs = tp.DurationSN
	}
	if durMs <= 0 {
		start := parseWireTimestamp(firstNonEmptyString(it.CreatedAt, tp.StartedAt))
		end := parseWireTimestamp(firstNonEmptyString(it.UpdatedAt, tp.CompletedAt))
		if !start.IsZero() && !end.IsZero() && end.After(start) {
			durMs = end.Sub(start).Milliseconds()
		}
	}
	added := it.Added
	if added == 0 {
		added = tp.Added
	}
	removed := it.Removed
	if removed == 0 {
		removed = tp.Removed
	}
	return turnID, durMs, added, removed, tp.Files, true
}

func buildTurnSummaryFromRows(
	rows []*chatui.MessageRow,
	turnID string,
	durMs int64,
	fallbackAdded, fallbackRemoved int,
	payloadFiles []string,
) *chatui.TurnSummary {
	fileOrder := make([]string, 0, len(payloadFiles))
	fileMap := make(map[string]*chatui.DiffFileSummary)
	for _, r := range rows {
		if r == nil || r.TurnID != turnID {
			continue
		}
		for _, tb := range r.Tools.Peek() {
			fp := strings.TrimSpace(tb.Path)
			if fp == "" || (tb.DiffPatch == "" && tb.Additions == 0 && tb.Deletions == 0) {
				continue
			}
			ent, ok := fileMap[fp]
			if !ok {
				ent = &chatui.DiffFileSummary{Path: fp}
				fileMap[fp] = ent
				fileOrder = append(fileOrder, fp)
			}
			ent.Additions += tb.Additions
			ent.Deletions += tb.Deletions
			if tb.DiffPatch != "" {
				if ent.Patch == "" {
					ent.Patch = tb.DiffPatch
				} else {
					ent.Patch += "\n" + tb.DiffPatch
				}
			}
		}
	}
	for _, rawFP := range payloadFiles {
		fp := strings.TrimSpace(rawFP)
		if fp == "" {
			continue
		}
		if _, exists := fileMap[fp]; !exists {
			fileMap[fp] = &chatui.DiffFileSummary{Path: fp}
			fileOrder = append(fileOrder, fp)
		}
	}
	files := make([]chatui.DiffFileSummary, 0, len(fileOrder))
	totalAdd, totalDel := 0, 0
	for _, fp := range fileOrder {
		ent := fileMap[fp]
		files = append(files, *ent)
		totalAdd += ent.Additions
		totalDel += ent.Deletions
	}
	if totalAdd == 0 && fallbackAdded > 0 {
		totalAdd = fallbackAdded
	}
	if totalDel == 0 && fallbackRemoved > 0 {
		totalDel = fallbackRemoved
	}
	return &chatui.TurnSummary{
		TurnID:         turnID,
		Duration:       time.Duration(durMs) * time.Millisecond,
		Settled:        true,
		Files:          files,
		TotalAdditions: totalAdd,
		TotalDeletions: totalDel,
	}
}

func findTurnAnchorRow(rows []*chatui.MessageRow, turnID string) *chatui.MessageRow {
	var lastAsst, lastFailure, lastAny *chatui.MessageRow
	for _, r := range rows {
		if r == nil || r.TurnID != turnID || r.Role == chatui.RoleUser {
			continue
		}
		lastAny = r
		if r.Role == chatui.RoleAssistant && !r.OutlivesTurn && !r.ExplainsTurn {
			hasBody := strings.TrimSpace(r.Text.Peek()) != "" ||
				(r.OpenUISource != nil && strings.TrimSpace(r.OpenUISource.Peek()) != "")
			if hasBody {
				lastAsst = r
			}
		} else if r.Role == chatui.RoleSystem && r.ReportsFailure {
			lastFailure = r
		}
	}
	if lastAsst != nil {
		return lastAsst
	}
	if lastFailure != nil {
		return lastFailure
	}
	return lastAny
}

func mapWireAttachments(refs []rpcv1.ChatAttachmentRef, decodeThumbs bool) []chatui.Attachment {
	if len(refs) == 0 {
		return nil
	}
	out := make([]chatui.Attachment, 0, len(refs))
	for i, ref := range refs {
		cleanPath := strings.TrimSpace(ref.Path)
		name := strings.TrimSpace(ref.Name)
		if name == "" && cleanPath != "" {
			name = baseNameOrFallback(cleanPath, cleanPath)
		}
		id := strings.TrimSpace(ref.ID)
		if id == "" {
			id = fmt.Sprintf("att-%d", i+1)
		}
		mime := strings.TrimSpace(ref.MimeType)
		if mime == "" && cleanPath != "" {
			mime = imageMIMETypeForPath(cleanPath)
		}
		att := chatui.Attachment{
			ID:        id,
			Name:      name,
			Path:      cleanPath,
			MimeType:  mime,
			SizeBytes: ref.SizeBytes,
		}
		if decodeThumbs && cleanPath != "" && strings.HasPrefix(mime, "image/") {
			att.Thumb = decodeImageAttachmentThumb(cleanPath)
		}
		out = append(out, att)
	}
	return out
}

func mapWireItemToChatRow(it journal.WireItem, decodeThumbs bool) (*chatui.MessageRow, bool) {
	if it.Kind == journal.ItemKindApproval || it.Kind == journal.ItemKindQuestion || it.Kind == journal.ItemKindTurn {
		return nil, false
	}
	createdAt, durMs, meta := parseWireMetaAndTiming(it)
	streaming := it.LifecycleState == "running"

	if it.Kind == journal.ItemKindToolCall || it.Role == "tool" {
		if blk, ok := buildWireToolBlock(it); ok {
			row := chatui.NewMessageRow(it.ItemID, it.TurnItemID, chatui.RoleTool, "", streaming)
			if !createdAt.IsZero() {
				row.CreatedAt = createdAt
			}
			row.DurationMs = durMs
			row.SetTools([]chatui.ToolBlock{blk})
			return row, true
		}
	}

	body := it.Text
	if body == "" && strings.TrimSpace(it.PayloadJSON) != "" {
		body = extractJSONTextField(it.PayloadJSON)
	}
	if it.Kind == journal.ItemKindToolCall && it.OutputHead != "" {
		if body != "" {
			body += "\n" + it.OutputHead
		} else {
			body = it.OutputHead
		}
	}

	role := chatRoleFromWire(it.Kind, it.Role)
	row := chatui.NewMessageRow(it.ItemID, it.TurnItemID, role, body, streaming)
	if !createdAt.IsZero() {
		row.CreatedAt = createdAt
	}
	row.DurationMs = durMs
	if it.LifecycleState == "failed" {
		row.ReportsFailure = true
	}
	if it.Kind == journal.ItemKindStatus || role == chatui.RoleSystem {
		noticeKind, noticeBody, noticeDetail, noticeMeta := mapWireStatusPresentation(it, body)
		if noticeKind != "" {
			row.NoticeKind = noticeKind
			row.NoticeDetail = noticeDetail
			row.NoticeMeta = noticeMeta
			row.Text.Set(noticeBody)
		} else if noticeDetail != "" {
			row.NoticeDetail = noticeDetail
		}
	}
	if len(meta.Attachments) > 0 {
		row.Attachments = mapWireAttachments(meta.Attachments, decodeThumbs)
	}
	if meta.Reply != nil {
		copied := *meta.Reply
		row.Reply = &copied
	}
	return row, true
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
		Used             int     `json:"used"`
		Size             int     `json:"size"`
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
	if used <= 0 {
		used = p.Used
	}
	window := int(p.ContextWindow)
	if window <= 0 {
		window = p.WindowTokens
	}
	if window <= 0 {
		window = p.Size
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

func parseWirePlanSteps(raw string) ([]chatui.PlanStep, bool) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return nil, false
	}
	var steps []struct {
		Title   string `json:"title"`
		Content string `json:"content"`
		Status  string `json:"status"`
	}
	if json.Unmarshal([]byte(clean), &steps) != nil {
		return nil, false
	}
	out := make([]chatui.PlanStep, 0, len(steps))
	for _, st := range steps {
		title := firstNonEmptyString(st.Title, st.Content)
		if title == "" {
			continue
		}
		out = append(out, chatui.PlanStep{
			Title:  title,
			Status: strings.TrimSpace(st.Status),
		})
	}
	return out, true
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
	if it.Kind == journal.ItemKindTurn {
		turnID, durMs, added, removed, files, settled := parseWireTurnSettlement(it)
		if settled && turnID != "" {
			sess.SettledTurns.Add(turnID)
			rows := sess.Rows.Peek()
			sum := buildTurnSummaryFromRows(rows, turnID, durMs, added, removed, files)
			if anchor := findTurnAnchorRow(rows, turnID); anchor != nil {
				anchor.TurnSummary = sum
				sess.AppendRow(anchor)
			}
		}
		return
	}
	row, ok := mapWireItemToChatRow(it, false)
	if !ok || row == nil {
		return
	}
	if existing := sess.Row(row.ID); existing != nil {
		if row.DurationMs > 0 {
			existing.DurationMs = row.DurationMs
		}
		if created := parseWireTimestamp(it.CreatedAt); !created.IsZero() {
			existing.CreatedAt = created
		}
	}
	applied := sess.AppendRow(row)
	if applied != nil && !row.Streaming.Peek() {
		applied.MarkDone()
	}
}

type pendingTurnSummary struct {
	turnID  string
	durMs   int64
	added   int
	removed int
	files   []string
}

type mappedHistoryBatch struct {
	rows          []*chatui.MessageRow
	settledTurns  []string
	settledMeta   []pendingTurnSummary
	pendingPrompt *chatui.PromptRequest
	userPrompts   []string
}

func mapHistoryItemsToBatch(items []chatHistoryItem, decodeThumbs bool) mappedHistoryBatch {
	var batch mappedHistoryBatch
	rowIdxByID := make(map[string]int, len(items))

	for _, hi := range items {
		wire := wireItemFromHistoryItem(hi)
		if wire.Kind == journal.ItemKindApproval || wire.Kind == journal.ItemKindQuestion {
			req, status := parseWirePromptRequest(wire)
			switch status {
			case "pending":
				if req != nil {
					batch.pendingPrompt = req
				}
			case "answered", "rejected", "cancelled":
				if batch.pendingPrompt != nil && (batch.pendingPrompt.ID == wire.ItemID || (req != nil && batch.pendingPrompt.ID == req.ID)) {
					batch.pendingPrompt = nil
				}
			}
			continue
		}
		if wire.Kind == journal.ItemKindTurn {
			if tid, durMs, added, removed, files, ok := parseWireTurnSettlement(wire); ok {
				batch.settledMeta = append(batch.settledMeta, pendingTurnSummary{
					turnID: tid, durMs: durMs, added: added, removed: removed, files: files,
				})
				batch.settledTurns = append(batch.settledTurns, tid)
			}
			continue
		}
		row, ok := mapWireItemToChatRow(wire, decodeThumbs)
		if !ok || row == nil {
			continue
		}
		if row.Role == chatui.RoleUser {
			if txt := strings.TrimSpace(row.Text.Peek()); txt != "" {
				batch.userPrompts = append(batch.userPrompts, txt)
			}
		}
		if idx, exists := rowIdxByID[row.ID]; exists {
			batch.rows[idx] = row
		} else {
			rowIdxByID[row.ID] = len(batch.rows)
			batch.rows = append(batch.rows, row)
		}
	}

	for _, st := range batch.settledMeta {
		sum := buildTurnSummaryFromRows(batch.rows, st.turnID, st.durMs, st.added, st.removed, st.files)
		if anchor := findTurnAnchorRow(batch.rows, st.turnID); anchor != nil {
			anchor.TurnSummary = sum
		}
	}
	return batch
}

func reconcileHistoryTurnSummaries(sess *chatui.SessionState, settled []pendingTurnSummary) {
	if sess == nil {
		return
	}
	allRows := sess.Rows.Peek()
	if len(allRows) == 0 {
		return
	}
	metaByTurn := make(map[string]pendingTurnSummary, len(settled))
	for _, st := range settled {
		if st.turnID != "" {
			metaByTurn[st.turnID] = st
		}
	}
	for _, r := range allRows {
		if r == nil || r.TurnSummary == nil || r.TurnID == "" {
			continue
		}
		if _, exists := metaByTurn[r.TurnID]; !exists {
			metaByTurn[r.TurnID] = pendingTurnSummary{
				turnID:  r.TurnID,
				durMs:   r.TurnSummary.Duration.Milliseconds(),
				added:   r.TurnSummary.TotalAdditions,
				removed: r.TurnSummary.TotalDeletions,
			}
		}
	}
	for tid, st := range metaByTurn {
		anchor := findTurnAnchorRow(allRows, tid)
		if anchor == nil {
			continue
		}
		for _, r := range allRows {
			if r != nil && r != anchor && r.TurnID == tid && r.TurnSummary != nil {
				r.TurnSummary = nil
				sess.AppendRow(r)
			}
		}
		anchor.TurnSummary = buildTurnSummaryFromRows(allRows, tid, st.durMs, st.added, st.removed, st.files)
		sess.AppendRow(anchor)
	}
}

func settleChatSessionStreamingRows(sess *chatui.SessionState, interrupted bool) {
	if sess == nil {
		return
	}
	finalToolStatus := chatui.ToolStatusDone
	if interrupted {
		finalToolStatus = chatui.ToolStatusInterrupted
	}
	for _, row := range sess.Rows.Peek() {
		if row == nil {
			continue
		}
		if row.Streaming.Peek() {
			row.MarkDone()
		}
		tools := row.Tools.Peek()
		changed := false
		for i := range tools {
			if tools[i].Status == chatui.ToolStatusRunning {
				if !changed {
					tools = append([]chatui.ToolBlock(nil), tools...)
					changed = true
				}
				tools[i].Status = finalToolStatus
			}
		}
		if changed {
			row.SetTools(tools)
		}
	}
	sess.Busy.Set(false)
	sess.ActivityLine.Set("")
}

func (h *ADEHost) settleAllChatSessionsOnDisconnect() {
	h.ForEachChatSession(func(sess *chatui.SessionState) {
		h.applyChatSessionUpdate(sess, func() {
			settleChatSessionStreamingRows(sess, true)
		})
	})
}

func (h *ADEHost) resubscribeOpenChatSessionsAsync(client *ipc.Client) {
	if client == nil || client.Closed() {
		return
	}
	ids := h.ChatSessionIDs()
	if len(ids) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, id := range ids {
			if client.Closed() || ctx.Err() != nil {
				return
			}
			_ = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": id}, nil)
		}
	}()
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
	if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
		"session_id": sessID,
		"limit":      defaultChatHistoryPageLimit,
	}, &page); err != nil {
		return
	}
	if len(page.Items) == 0 {
		return
	}
	batch := mapHistoryItemsToBatch(page.Items, true)
	update := func() {
		for _, tid := range batch.settledTurns {
			sess.SettledTurns.Add(tid)
		}
		for _, row := range batch.rows {
			if existing := sess.Row(row.ID); existing != nil {
				if row.DurationMs > 0 {
					existing.DurationMs = row.DurationMs
				}
				if !row.CreatedAt.IsZero() {
					existing.CreatedAt = row.CreatedAt
				}
			}
			applied := sess.AppendRow(row)
			if applied != nil && !row.Streaming.Peek() {
				applied.MarkDone()
			}
		}
		if batch.pendingPrompt != nil {
			sess.ActivePrompt.Set(batch.pendingPrompt)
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
	if postUI := h.cfg.ApprovalsPostUI; postUI != nil {
		if postUI(update) {
			return
		}
		pendingChatUI.enqueue(sess, update)
		flush := func() {
			for _, fn := range pendingChatUI.drain(sess) {
				fn()
			}
		}
		if sess.Post(flush) || postUI(flush) {
			return
		}
		return
	}
	h.chatApplyMu.Lock()
	defer h.chatApplyMu.Unlock()
	if sess.Post(update) {
		return
	}
	update()
}

func (h *ADEHost) wireActivityLabel(ev journal.WireEvent) string {
	if !ev.TurnRunning {
		return ""
	}
	for i := len(ev.Items) - 1; i >= 0; i-- {
		it := ev.Items[i]
		if it.Kind == journal.ItemKindToolCall {
			if blk, ok := buildWireToolBlock(it); ok && blk.Status == chatui.ToolStatusRunning {
				if lbl := firstNonEmptyString(blk.Path, blk.Command, blk.Name); lbl != "" {
					return lbl
				}
			}
			return h.tokens.T(i18n.KeyChatWorking)
		}
		if it.Kind == journal.ItemKindMessage && it.Role == "reasoning" && it.LifecycleState == "running" {
			return h.tokens.T(i18n.KeyChatThinking)
		}
		if it.Kind == journal.ItemKindMessage && it.Role == "assistant" && it.LifecycleState == "running" {
			return h.tokens.T(i18n.KeyChatWorking)
		}
	}
	return ""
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
	planSteps, hasPlan := parseWirePlanSteps(ev.PlanJSON)
	activity := h.wireActivityLabel(ev)
	update := func() {
		for _, it := range ev.Items {
			applyWireItemToChatSession(sess, it)
		}
		if usage != nil {
			sess.ContextUsage.Set(usage)
		}
		if hasPlan {
			sess.PlanSteps.Set(planSteps)
		}
		if !ev.TurnRunning {
			settleChatSessionStreamingRows(sess, false)
		} else {
			sess.Busy.Set(true)
			if activity != "" {
				sess.ActivityLine.Set(activity)
			}
		}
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
