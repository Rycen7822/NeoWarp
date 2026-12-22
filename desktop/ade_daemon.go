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
	"weak"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/desktop/approvals"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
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

// ConnectDaemon connects on demand to a running local neowarpd IPC endpoint;
// basic terminal mode never invokes it automatically.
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
	clearADEWireAux(h)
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

// SetBotsKeepDaemonAlive controls whether a spawned neowarpd survives Close and DisableBots.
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

// EnsureDaemonRunning connects to or spawns neowarpd on demand via HideWindow (never in basic mode).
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
	if h.cfg.ApprovalsPostUI != nil || appState.HasMountedContext() {
		go func() {
			_ = appState.SyncFromDaemon(context.Background(), client)
		}()
	}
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

const (
	maxEarlyChatSessions  = 16
	maxEarlyChatEvents    = 32
	earlyChatBufferTTL    = 5 * time.Second
	maxChatResyncBackoff  = 2 * time.Second
	baseChatResyncBackoff = 200 * time.Millisecond
)

type earlyChatBuffer struct {
	dec     *journal.TextAppendDecoder
	events  []journal.WireEvent
	updated time.Time
}

type chatResyncState struct {
	lastAttempt time.Time
	failures    int
}

type adeWireAux struct {
	early     map[string]*earlyChatBuffer
	resync    map[string]*chatResyncState
	queueSync map[string]bool
}

var (
	adeWireAuxMu  sync.Mutex
	adeWireAuxMap = make(map[weak.Pointer[ADEHost]]*adeWireAux)
)

func getADEWireAux(h *ADEHost) *adeWireAux {
	if h == nil {
		return nil
	}
	wp := weak.Make(h)
	adeWireAuxMu.Lock()
	defer adeWireAuxMu.Unlock()
	if aux := adeWireAuxMap[wp]; aux != nil {
		return aux
	}
	aux := &adeWireAux{
		early:     make(map[string]*earlyChatBuffer),
		resync:    make(map[string]*chatResyncState),
		queueSync: make(map[string]bool),
	}
	adeWireAuxMap[wp] = aux
	runtime.AddCleanup(h, func(key weak.Pointer[ADEHost]) {
		adeWireAuxMu.Lock()
		delete(adeWireAuxMap, key)
		adeWireAuxMu.Unlock()
	}, wp)
	return aux
}

func clearADEWireAux(h *ADEHost) {
	if h == nil {
		return
	}
	wp := weak.Make(h)
	adeWireAuxMu.Lock()
	if aux := adeWireAuxMap[wp]; aux != nil {
		clear(aux.early)
		clear(aux.resync)
		clear(aux.queueSync)
	}
	adeWireAuxMu.Unlock()
}

func markADEQueueSyncStart(h *ADEHost, sessID string) bool {
	aux := getADEWireAux(h)
	if aux == nil || sessID == "" {
		return false
	}
	adeWireAuxMu.Lock()
	defer adeWireAuxMu.Unlock()
	if aux.queueSync[sessID] {
		return false
	}
	aux.queueSync[sessID] = true
	return true
}

func markADEQueueSyncDone(h *ADEHost, sessID string) {
	aux := getADEWireAux(h)
	if aux == nil || sessID == "" {
		return
	}
	adeWireAuxMu.Lock()
	delete(aux.queueSync, sessID)
	adeWireAuxMu.Unlock()
}

func newChatAppendDecoder() *journal.TextAppendDecoder {
	return journal.NewTextAppendDecoder(journal.TextAppendCaps{
		TextAppend:       true,
		ToolOutputAppend: true,
	})
}

func (h *ADEHost) bufferEarlyChatEvent(sessID string, ev journal.WireEvent) {
	aux := getADEWireAux(h)
	if aux == nil {
		return
	}
	now := time.Now()
	adeWireAuxMu.Lock()
	defer adeWireAuxMu.Unlock()
	for id, buf := range aux.early {
		if now.Sub(buf.updated) > earlyChatBufferTTL {
			delete(aux.early, id)
		}
	}
	buf := aux.early[sessID]
	if buf == nil {
		if len(aux.early) >= maxEarlyChatSessions {
			var oldestID string
			var oldestAt time.Time
			for id, b := range aux.early {
				if oldestID == "" || b.updated.Before(oldestAt) {
					oldestID = id
					oldestAt = b.updated
				}
			}
			if oldestID != "" {
				delete(aux.early, oldestID)
			}
		}
		buf = &earlyChatBuffer{dec: newChatAppendDecoder()}
		aux.early[sessID] = buf
	}
	decoded, err := buf.dec.Decode(ev)
	if err != nil {
		delete(aux.early, sessID)
		return
	}
	buf.updated = now
	if len(buf.events) >= maxEarlyChatEvents {
		buf.events = append(buf.events[1:], decoded)
	} else {
		buf.events = append(buf.events, decoded)
	}
}

func (h *ADEHost) takeEarlyChatBuffer(sessID string) (*journal.TextAppendDecoder, []journal.WireEvent) {
	aux := getADEWireAux(h)
	if aux == nil {
		return nil, nil
	}
	adeWireAuxMu.Lock()
	defer adeWireAuxMu.Unlock()
	buf := aux.early[sessID]
	if buf == nil {
		return nil, nil
	}
	delete(aux.early, sessID)
	if time.Since(buf.updated) > earlyChatBufferTTL {
		return nil, nil
	}
	return buf.dec, buf.events
}

func (h *ADEHost) resetChatResyncThrottle(sessID string) {
	aux := getADEWireAux(h)
	if aux == nil {
		return
	}
	adeWireAuxMu.Lock()
	delete(aux.resync, sessID)
	adeWireAuxMu.Unlock()
}

func (h *ADEHost) allowChatResyncAttempt(sessID string) bool {
	aux := getADEWireAux(h)
	if aux == nil {
		return true
	}
	now := time.Now()
	adeWireAuxMu.Lock()
	defer adeWireAuxMu.Unlock()
	st := aux.resync[sessID]
	if st == nil {
		aux.resync[sessID] = &chatResyncState{lastAttempt: now, failures: 1}
		return true
	}
	backoff := baseChatResyncBackoff << min(st.failures-1, 4)
	if backoff > maxChatResyncBackoff {
		backoff = maxChatResyncBackoff
	}
	if now.Sub(st.lastAttempt) < backoff {
		return false
	}
	st.lastAttempt = now
	st.failures++
	return true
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
		h.bufferEarlyChatEvent(sessID, msg.Event)
		return
	}
	if h.chatDecoders == nil {
		h.chatDecoders = make(map[string]*journal.TextAppendDecoder)
	}
	var pendingEarly []journal.WireEvent
	dec := h.chatDecoders[sessID]
	if dec == nil {
		if earlyDec, earlyEvents := h.takeEarlyChatBuffer(sessID); earlyDec != nil {
			dec = earlyDec
			pendingEarly = earlyEvents
		} else {
			dec = newChatAppendDecoder()
		}
		h.chatDecoders[sessID] = dec
	}
	decoded, err := dec.Decode(msg.Event)
	if err != nil {
		delete(h.chatDecoders, sessID)
		client := h.liveDaemonClientLocked()
		shouldResync := client != nil && !h.chatResyncInFlight[sessID] && h.allowChatResyncAttempt(sessID)
		if shouldResync {
			if h.chatResyncInFlight == nil {
				h.chatResyncInFlight = make(map[string]bool)
			}
			h.chatResyncInFlight[sessID] = true
		}
		h.mu.Unlock()
		for _, earlyEv := range pendingEarly {
			h.applyWireEventToChatSession(sess, earlyEv)
		}
		if shouldResync {
			go h.resyncChatSessionFromHistory(sessID, sess, client)
		}
		return
	}
	h.mu.Unlock()
	h.resetChatResyncThrottle(sessID)
	for _, earlyEv := range pendingEarly {
		h.applyWireEventToChatSession(sess, earlyEv)
	}
	h.applyWireEventToChatSession(sess, decoded)
}
