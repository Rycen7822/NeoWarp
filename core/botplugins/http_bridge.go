package botplugins

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/botpluginv1"
)

const (
	// HeaderBotID carries the calling Bot ID across the loopback HTTP MCP bridge.
	HeaderBotID = "X-NeoWarp-Bot-Id"
	// HeaderBotName carries the calling Bot display name across the loopback HTTP MCP bridge.
	HeaderBotName = "X-NeoWarp-Bot-Name"
	// HeaderSessionID carries the calling chat session ID across the loopback HTTP MCP bridge.
	HeaderSessionID = "X-NeoWarp-Session-Id"

	processIDPrefix       = "botplug_"
	defaultBridgeCallWait = 60 * time.Second
	defaultBridgeIdleTTL  = 5 * time.Minute
	maxBridgeLineBytes    = 8 * 1024 * 1024
)

// ProcessIDForPlugin encodes a plugin ID into a BotToolRelay /mcp-processes/<id>/mcp segment.
func ProcessIDForPlugin(pluginID string) string {
	raw := strings.ToLower(strings.TrimSpace(pluginID))
	var b strings.Builder
	b.Grow(len(processIDPrefix) + len(raw))
	b.WriteString(processIDPrefix)
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 64 {
			break
		}
	}
	return b.String()
}

// PluginIDFromProcessID extracts the Bot plugin ID from a /mcp-processes/<id>/mcp segment.
func PluginIDFromProcessID(processID string) (string, bool) {
	id, ok := strings.CutPrefix(strings.TrimSpace(processID), processIDPrefix)
	if !ok || strings.TrimSpace(id) == "" {
		return "", false
	}
	return id, true
}

// StdioHTTPBridge hosts external Bot plugins' stdio MCP servers on the NeoWarp host
// and serves them as Streamable HTTP MCP endpoints through BotToolRelay.
type StdioHTTPBridge struct {
	host        *Host
	loadConfigs func(context.Context) map[string]config.BotPluginConfig
	idleTTL     time.Duration
	callTimeout time.Duration

	mu       sync.Mutex
	procs    map[string]*managedStdioProc
	reapStop chan struct{}
	closed   bool
}

type managedStdioProc struct {
	key         string
	pluginID    string
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	stdout      *bufio.Reader
	done        chan struct{}
	callMu      sync.Mutex
	initialized bool
	lastUsed    atomic.Int64
	closeOnce   sync.Once
}

func (p *managedStdioProc) touch() {
	p.lastUsed.Store(time.Now().UnixNano())
}

func (p *managedStdioProc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *managedStdioProc) close() {
	p.closeOnce.Do(func() {
		if p.stdin != nil {
			_ = p.stdin.Close()
		}
		select {
		case <-p.done:
			return
		case <-time.After(150 * time.Millisecond):
		}
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		select {
		case <-p.done:
		case <-time.After(500 * time.Millisecond):
		}
	})
}

// NewStdioHTTPBridge constructs an idle stdio-to-HTTP MCP bridge for external Bot plugins.
func NewStdioHTTPBridge(
	host *Host,
	loadConfigs func(context.Context) map[string]config.BotPluginConfig,
) *StdioHTTPBridge {
	return &StdioHTTPBridge{
		host:        host,
		loadConfigs: loadConfigs,
		idleTTL:     defaultBridgeIdleTTL,
		callTimeout: defaultBridgeCallWait,
		procs:       make(map[string]*managedStdioProc),
	}
}

// InvalidatePlugin closes any pooled stdio MCP child processes for pluginID.
func (b *StdioHTTPBridge) InvalidatePlugin(pluginID string) {
	if b == nil {
		return
	}
	target := strings.ToLower(strings.TrimSpace(pluginID))
	if target == "" {
		return
	}
	var toClose []*managedStdioProc
	b.mu.Lock()
	for k, p := range b.procs {
		if p.pluginID == target {
			toClose = append(toClose, p)
			delete(b.procs, k)
		}
	}
	b.mu.Unlock()
	for _, p := range toClose {
		p.close()
	}
}

// Close stops the idle reaper and terminates all hosted plugin stdio MCP child processes.
func (b *StdioHTTPBridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	stopCh := b.reapStop
	b.reapStop = nil
	toClose := make([]*managedStdioProc, 0, len(b.procs))
	for k, p := range b.procs {
		toClose = append(toClose, p)
		delete(b.procs, k)
	}
	b.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
	for _, p := range toClose {
		p.close()
	}
}

type bridgeRPCEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
}

// ServeProcessHTTP implements relay.ProcessHandler for /mcp-processes/botplug_<id>/mcp.
func (b *StdioHTTPBridge) ServeProcessHTTP(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	_ string,
	processID string,
	body []byte,
	_ bool,
) error {
	if b == nil || b.host == nil {
		writeBridgeJSONError(w, http.StatusNotFound, "Plugin MCP bridge unavailable.")
		return nil
	}
	pluginID, ok := PluginIDFromProcessID(processID)
	if !ok {
		writeBridgeJSONError(w, http.StatusNotFound, "This token has no such tool.")
		return nil
	}
	_, _ = b.host.Reload()
	m, found := b.host.Get(pluginID)
	if !found || m.MCP == nil {
		writeBridgeJSONError(w, http.StatusNotFound, "Bot plugin MCP server not found.")
		return nil
	}
	var cfg config.BotPluginConfig
	if b.loadConfigs != nil {
		cfg = b.loadConfigs(ctx)[m.ID]
	}
	if !cfg.Enabled {
		writeBridgeJSONError(w, http.StatusNotFound, "Bot plugin is disabled.")
		return nil
	}

	caller := CallerContext{
		BotID:     strings.TrimSpace(r.Header.Get(HeaderBotID)),
		BotName:   strings.TrimSpace(r.Header.Get(HeaderBotName)),
		SessionID: strings.TrimSpace(r.Header.Get(HeaderSessionID)),
	}
	settingsJSON := encodeSettingsJSON(m, cfg.Settings)
	procKey := m.ID + "\x00" + settingsJSON + "\x00" + caller.BotID + "\x00" + caller.SessionID

	switch r.Method {
	case http.MethodDelete:
		b.evictProc(procKey, nil)
		w.WriteHeader(http.StatusNoContent)
		return nil
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		writeBridgeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed; use POST.")
		return nil
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "POST, DELETE")
		writeBridgeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed.")
		return nil
	}

	var env bridgeRPCEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		writeBridgeRPCError(w, json.RawMessage("null"), -32700, "invalid JSON payload")
		return nil
	}
	if env.JSONRPC != "2.0" || strings.TrimSpace(env.Method) == "" {
		writeBridgeRPCError(w, normalizeBridgeID(env.ID), -32600, "invalid JSON-RPC 2.0 request")
		return nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		writeBridgeRPCError(w, normalizeBridgeID(env.ID), -32700, "invalid JSON payload")
		return nil
	}

	isNotif := isJSONRPCNotification(env.ID)
	proc, err := b.getOrSpawnProc(procKey, m, settingsJSON, caller)
	if err != nil {
		writeBridgeRPCError(w, normalizeBridgeID(env.ID), -32000, err.Error())
		return nil
	}

	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	if b.callTimeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(callCtx, b.callTimeout)
		defer cancel()
	}

	proc.callMu.Lock()
	if !proc.alive() {
		old := proc
		old.callMu.Unlock()
		b.evictProc(procKey, old)
		proc, err = b.getOrSpawnProc(procKey, m, settingsJSON, caller)
		if err != nil {
			writeBridgeRPCError(w, normalizeBridgeID(env.ID), -32000, err.Error())
			return nil
		}
		proc.callMu.Lock()
	}
	defer proc.callMu.Unlock()
	proc.touch()

	if !proc.initialized && env.Method != "initialize" {
		if ierr := b.autoInitializeLocked(callCtx, proc); ierr != nil {
			b.evictProc(procKey, proc)
			writeBridgeRPCError(w, normalizeBridgeID(env.ID), -32000, ierr.Error())
			return nil
		}
	}

	if isNotif {
		if err := writeStdioLine(proc.stdin, compact.Bytes()); err != nil {
			b.evictProc(procKey, proc)
		}
		w.WriteHeader(http.StatusAccepted)
		return nil
	}

	respBytes, err := b.roundTripLocked(callCtx, proc, compact.Bytes(), env.ID)
	if err != nil {
		b.evictProc(procKey, proc)
		if errors.Is(err, context.Canceled) {
			return err
		}
		writeBridgeRPCError(w, normalizeBridgeID(env.ID), -32000, err.Error())
		return nil
	}
	if env.Method == "initialize" {
		proc.initialized = true
	}
	proc.touch()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBytes)
	return nil
}

func (b *StdioHTTPBridge) autoInitializeLocked(ctx context.Context, proc *managedStdioProc) error {
	initID := json.RawMessage(`"__neowarp_bridge_init__"`)
	initReq := []byte(
		`{"jsonrpc":"2.0","id":"__neowarp_bridge_init__","method":"initialize",` +
			`"params":{"protocolVersion":"2025-03-26","capabilities":{},` +
			`"clientInfo":{"name":"neowarp-bot-plugin-bridge","version":"1.0.0"}}}`,
	)
	if _, err := b.roundTripLocked(ctx, proc, initReq, initID); err != nil {
		return fmt.Errorf("botplugins: bridge initialize %s: %w", proc.pluginID, err)
	}
	_ = writeStdioLine(proc.stdin, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	proc.initialized = true
	return nil
}

func (b *StdioHTTPBridge) roundTripLocked(
	ctx context.Context,
	proc *managedStdioProc,
	reqLine []byte,
	wantID json.RawMessage,
) ([]byte, error) {
	if err := writeStdioLine(proc.stdin, reqLine); err != nil {
		return nil, err
	}
	type readRes struct {
		line []byte
		err  error
	}
	ch := make(chan readRes, 1)
	go func() {
		for {
			line, rerr := readBoundedLine(proc.stdout, maxBridgeLineBytes)
			if rerr != nil {
				ch <- readRes{err: rerr}
				return
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var probe struct {
				ID json.RawMessage `json:"id"`
			}
			if json.Unmarshal(trimmed, &probe) != nil {
				continue
			}
			if isJSONRPCNotification(probe.ID) {
				continue
			}
			if !jsonIDMatches(probe.ID, wantID) {
				continue
			}
			ch <- readRes{line: append(trimmed, '\n')}
			return
		}
	}()
	select {
	case res := <-ch:
		return res.line, res.err
	case <-ctx.Done():
		proc.close()
		<-ch
		return nil, ctx.Err()
	}
}

func (b *StdioHTTPBridge) getOrSpawnProc(
	key string,
	m botpluginv1.Manifest,
	settingsJSON string,
	caller CallerContext,
) (*managedStdioProc, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, errors.New("botplugins: bridge closed")
	}
	if p := b.procs[key]; p != nil && p.alive() {
		p.touch()
		b.mu.Unlock()
		return p, nil
	}
	b.mu.Unlock()

	fresh, err := b.spawnProc(key, m, settingsJSON, caller)
	if err != nil {
		return nil, err
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		fresh.close()
		return nil, errors.New("botplugins: bridge closed")
	}
	if existing := b.procs[key]; existing != nil && existing.alive() {
		existing.touch()
		b.mu.Unlock()
		fresh.close()
		return existing, nil
	}
	b.procs[key] = fresh
	b.ensureReaperLocked()
	b.mu.Unlock()
	return fresh, nil
}

func (b *StdioHTTPBridge) spawnProc(
	key string,
	m botpluginv1.Manifest,
	settingsJSON string,
	caller CallerContext,
) (*managedStdioProc, error) {
	cmdPath, err := ResolvePluginPath(b.host.dataDir, m.Command)
	if err != nil {
		return nil, err
	}
	if info, serr := os.Stat(cmdPath); serr != nil || info.IsDir() {
		return nil, fmt.Errorf("botplugins: binary %s unavailable", cmdPath)
	}
	args := append(slices.Clone(m.Args), m.MCP.Args...)
	cmd := exec.Command(cmdPath, args...)
	procutil.HideWindow(cmd)
	cmd.Dir = filepath.Dir(cmdPath)
	env := os.Environ()
	for k, v := range m.Env {
		env = append(env, k+"="+v)
	}
	for k, v := range m.MCP.Env {
		env = append(env, k+"="+v)
	}
	env = append(env,
		"NEOWARP_DATA_DIR="+b.host.dataDir,
		"NEOWARP_PLUGIN_ID="+m.ID,
		"NEOWARP_PLUGIN_SETTINGS="+settingsJSON,
	)
	if caller.BotID != "" {
		env = append(env, "NEOWARP_BOT_ID="+caller.BotID)
	}
	if caller.BotName != "" {
		env = append(env, "NEOWARP_BOT_NAME="+caller.BotName)
	}
	if caller.SessionID != "" {
		env = append(env, "NEOWARP_SESSION_ID="+caller.SessionID)
	}
	cmd.Env = env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	p := &managedStdioProc{
		key:      key,
		pluginID: m.ID,
		cmd:      cmd,
		stdin:    stdin,
		stdout:   bufio.NewReaderSize(stdout, 64*1024),
		done:     make(chan struct{}),
	}
	p.touch()
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (b *StdioHTTPBridge) evictProc(key string, expect *managedStdioProc) {
	var target *managedStdioProc
	b.mu.Lock()
	if cur := b.procs[key]; cur != nil && (expect == nil || cur == expect) {
		target = cur
		delete(b.procs, key)
	}
	b.mu.Unlock()
	if target != nil {
		target.close()
	}
}

func (b *StdioHTTPBridge) ensureReaperLocked() {
	if b.reapStop != nil || b.idleTTL <= 0 {
		return
	}
	stop := make(chan struct{})
	b.reapStop = stop
	interval := b.idleTTL / 2
	if interval < 100*time.Millisecond {
		interval = 100 * time.Millisecond
	}
	if interval > time.Minute {
		interval = time.Minute
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				b.reapIdle()
			}
		}
	}()
}

func (b *StdioHTTPBridge) reapIdle() {
	cutoff := time.Now().Add(-b.idleTTL).UnixNano()
	var expired []*managedStdioProc
	b.mu.Lock()
	for k, p := range b.procs {
		if !p.alive() || p.lastUsed.Load() < cutoff {
			expired = append(expired, p)
			delete(b.procs, k)
		}
	}
	if len(b.procs) == 0 && b.reapStop != nil {
		close(b.reapStop)
		b.reapStop = nil
	}
	b.mu.Unlock()
	for _, p := range expired {
		p.close()
	}
}

func writeStdioLine(w io.Writer, line []byte) error {
	buf := make([]byte, len(line)+1)
	copy(buf, line)
	buf[len(line)] = '\n'
	_, err := w.Write(buf)
	return err
}

func readBoundedLine(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for {
		chunk, err := r.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > maxBytes {
			return nil, errors.New("botplugins: MCP response line exceeds size limit")
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			if err != nil && len(out) == 0 {
				return nil, err
			}
			return out, nil
		}
	}
}

func isJSONRPCNotification(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

func normalizeBridgeID(id json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 {
		return json.RawMessage("null")
	}
	return trimmed
}

func jsonIDMatches(a, b json.RawMessage) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return false
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

func writeBridgeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeBridgeRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": msg,
		},
	})
}
