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

func (h *ADEHost) watchDaemonClientLocked(client *ipc.Client) {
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
		h.mu.Unlock()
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
	h.watchDaemonClientLocked(client)
	h.mu.Unlock()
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
		if h.daemonProc == proc {
			h.daemonProc = nil
			staleClient = h.daemonClient
			h.clearDaemonClientStateLocked()
		}
		h.mu.Unlock()
		if staleClient != nil {
			_ = staleClient.Close()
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
	return func() {
		if flightCancel != nil {
			flightCancel()
		}
		_ = closeDetachedDaemon(context.Background(), client, proc)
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

func (h *ADEHost) handleDaemonNotification(method string, params json.RawMessage) {
	if len(params) == 0 {
		return
	}
	if method == rpcv1.MethodChatEvent {
		h.handleChatEventNotification(params)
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
	for _, it := range ev.Items {
		if it.Kind == journal.ItemKindTurn || it.Kind == journal.ItemKindApproval || it.Kind == journal.ItemKindQuestion {
			lifecycleChanged = true
			break
		}
	}
	update := func() {
		for _, it := range ev.Items {
			body := it.Text
			if it.Kind == journal.ItemKindToolCall && it.OutputHead != "" {
				if body != "" {
					body += "\n" + it.OutputHead
				} else {
					body = it.OutputHead
				}
			}
			appendWireChatRow(sess, it.ItemID, it.TurnItemID, it.Kind, it.Role, body, it.LifecycleState)
		}
		sess.Busy.Set(ev.TurnRunning)
		if !ev.TurnRunning {
			sess.ActivityLine.Set("")
		}
		sess.ScrollToEnd()
	}
	h.applyChatSessionUpdate(sess, update)
	if lifecycleChanged && sess != nil {
		h.mu.Lock()
		hook := h.onChatLifecycle
		h.mu.Unlock()
		if hook != nil {
			hook(sess.SessionID)
		}
	}
}
