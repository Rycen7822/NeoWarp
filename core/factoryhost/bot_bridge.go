package factoryhost

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

const (
	// BotMCPProcessID is the BotToolRelay /mcp-processes/<id>/mcp segment for the Factory Bot MCP server.
	BotMCPProcessID = "botplug_factory"

	// HeaderBotID carries the calling Bot ID across the loopback HTTP MCP bridge.
	HeaderBotID = "X-NeoWarp-Bot-Id"
	// HeaderBotName carries the calling Bot display name across the loopback HTTP MCP bridge.
	HeaderBotName = "X-NeoWarp-Bot-Name"
	// HeaderSessionID carries the calling chat session ID across the loopback HTTP MCP bridge.
	HeaderSessionID = "X-NeoWarp-Session-Id"

	factoryBridgeCallTimeout = 60 * time.Second
	maxFactoryMCPLineBytes   = 8 << 20
)

// ErrWorkerApprovalsDisabled indicates bot approval of L1/L2 actions is disabled in configuration.
var ErrWorkerApprovalsDisabled = errors.New("factoryhost: bot worker approvals are disabled")

// BotCallerContext carries verified calling Bot metadata for Factory MCP injection.
type BotCallerContext struct {
	BotID     string
	BotName   string
	SessionID string
}

// BotSupervisorOptions controls Factory Bot MCP, skill resolution, and worker-approval gating.
type BotSupervisorOptions struct {
	DataDir              string
	BotsEnabled          bool
	FactoryEnabled       bool
	AllowWorkerApprovals bool
}

// ResolveBotMCPServer resolves the Factory plugin's Bot-only stdio MCP spec when both Bots and Factory are active.
// It strictly returns false for plain Chat or non-Bot callers (empty BotID).
func ResolveBotMCPServer(opts BotSupervisorOptions, caller BotCallerContext) (adapters.MCPServerSpec, bool) {
	botID := strings.TrimSpace(caller.BotID)
	if !opts.BotsEnabled || !opts.FactoryEnabled || botID == "" || strings.TrimSpace(opts.DataDir) == "" {
		return adapters.MCPServerSpec{}, false
	}
	manifest, ok := findFactoryManifest(opts.DataDir)
	if !ok || manifest.BotMCP == nil {
		return adapters.MCPServerSpec{}, false
	}
	cmdPath, err := ResolveCommandPath(manifest)
	if err != nil {
		return adapters.MCPServerSpec{}, false
	}
	info, err := os.Stat(cmdPath)
	if err != nil || info.IsDir() {
		return adapters.MCPServerSpec{}, false
	}
	args := slices.Clone(manifest.BotMCP.Args)
	if len(args) == 0 {
		args = []string{"mcp"}
	}
	env := make(map[string]string, len(manifest.Env)+len(manifest.BotMCP.Env)+7)
	maps.Copy(env, manifest.Env)
	maps.Copy(env, manifest.BotMCP.Env)
	env["NEOWARP_DATA_DIR"] = strings.TrimSpace(opts.DataDir)
	env["NEOWARP_PLUGIN_ID"] = manifest.ID
	env["NEOWARP_FACTORY_CALLER_KIND"] = string(factoryv1.CallerBot)
	env["NEOWARP_BOT_ID"] = botID
	if name := strings.TrimSpace(caller.BotName); name != "" {
		env["NEOWARP_BOT_NAME"] = name
	}
	if sid := strings.TrimSpace(caller.SessionID); sid != "" {
		env["NEOWARP_SESSION_ID"] = sid
	}
	env["NEOWARP_FACTORY_ALLOW_WORKER_APPROVALS"] = strconv.FormatBool(opts.AllowWorkerApprovals)
	return adapters.MCPServerSpec{
		Name:    manifest.BotMCP.Name,
		Command: cmdPath,
		Args:    args,
		Env:     env,
	}, true
}

// ResolveBotSkillDirs returns Factory supervisor skill directories containing SKILL.md when Bots and Factory are active.
func ResolveBotSkillDirs(opts BotSupervisorOptions) []string {
	if !opts.BotsEnabled || !opts.FactoryEnabled || strings.TrimSpace(opts.DataDir) == "" {
		return nil
	}
	manifests, _ := DiscoverManifests(opts.DataDir)
	if len(manifests) == 0 {
		return nil
	}
	pluginsRoot := filepath.Clean(filepath.Join(strings.TrimSpace(opts.DataDir), "plugins"))
	seen := make(map[string]struct{})
	var out []string
	addDir := func(dir string) {
		clean := filepath.Clean(dir)
		if _, dup := seen[clean]; dup {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	for _, m := range manifests {
		if strings.TrimSpace(m.SkillDir) == "" {
			continue
		}
		root, err := resolveSafePluginSubpath(pluginsRoot, m.SkillDir)
		if err != nil {
			continue
		}
		if hasSkillManifest(root) {
			addDir(root)
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			cand := filepath.Join(root, entry.Name())
			if hasSkillManifest(cand) {
				addDir(cand)
			}
		}
	}
	slices.Sort(out)
	return out
}

// GuardBotApprovalDecision enforces the non-overridable L3 human redline and allow_worker_approvals gate for Bots.
func GuardBotApprovalDecision(risk factoryv1.RiskLevel, allowWorkerApprovals bool) error {
	if err := ValidateL3Caller(risk, factoryv1.CallerBot); err != nil {
		return err
	}
	if !allowWorkerApprovals {
		return &forbiddenError{
			rpc: &jsonlrpc.RPCError{
				Code:    factoryv1.ErrCodeForbidden,
				Message: ErrWorkerApprovalsDisabled.Error(),
			},
			err: ErrWorkerApprovalsDisabled,
		}
	}
	return nil
}

// GuardBotCall enforces Host-side Bot supervisor limits before dispatching method on behalf of a Bot.
func GuardBotCall(method string, params any, allowWorkerApprovals bool) error {
	switch method {
	case factoryv1.MethodFactoryApprovalDecide:
		var p factoryv1.ApprovalDecideParams
		if err := decodeGuardParams(params, &p); err != nil {
			return newForbiddenError("unparseable bot approval decision payload")
		}
		return GuardBotApprovalDecision(p.RiskLevel, allowWorkerApprovals)
	case factoryv1.MethodFactoryEmergencyResume:
		return newForbiddenError("bot caller cannot execute factory.emergency_resume")
	default:
		return nil
	}
}

func guardBotMCPToolCall(method string, rawParams json.RawMessage, allowWorkerApprovals bool) error {
	if strings.TrimSpace(method) != "tools/call" {
		return nil
	}
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(p.Name)) {
	case "factory_approve_low_risk", "factory_approval_decide", factoryv1.MethodFactoryApprovalDecide:
		var args struct {
			RiskLevel string `json:"risk_level"`
		}
		if len(p.Arguments) > 0 && json.Unmarshal(p.Arguments, &args) != nil {
			return newForbiddenError("unparseable bot approval tool arguments")
		}
		risk := factoryv1.RiskLevel(strings.ToUpper(strings.TrimSpace(args.RiskLevel)))
		if risk == "" {
			risk = factoryv1.RiskL1
		}
		return GuardBotApprovalDecision(risk, allowWorkerApprovals)
	case "factory_emergency_resume", factoryv1.MethodFactoryEmergencyResume:
		return newForbiddenError("bot caller cannot execute factory.emergency_resume")
	default:
		return nil
	}
}

// BotSupervisorBridge proxies Bot supervisor calls to Host while forcing caller_kind="bot" and L3 redlines.
type BotSupervisorBridge struct {
	host                 *Host
	allowWorkerApprovals func() bool
}

// NewBotSupervisorBridge creates a Host-side Bot supervisor guard wrapper around host.
func NewBotSupervisorBridge(host *Host, allowWorkerApprovals func() bool) *BotSupervisorBridge {
	return &BotSupervisorBridge{
		host:                 host,
		allowWorkerApprovals: allowWorkerApprovals,
	}
}

func (b *BotSupervisorBridge) workerApprovalsEnabled() bool {
	return b != nil && b.allowWorkerApprovals != nil && b.allowWorkerApprovals()
}

// DecideApproval forces bot caller identity, enforces L3 and worker-approval guards, and proxies to Host.
func (b *BotSupervisorBridge) DecideApproval(
	ctx context.Context,
	pluginID, botID string,
	params factoryv1.ApprovalDecideParams,
) (factoryv1.ApprovalDecideResult, error) {
	cleanBot := strings.TrimSpace(botID)
	if cleanBot == "" {
		return factoryv1.ApprovalDecideResult{}, newForbiddenError("bot_id is required")
	}
	if err := GuardBotApprovalDecision(params.RiskLevel, b.workerApprovalsEnabled()); err != nil {
		return factoryv1.ApprovalDecideResult{}, err
	}
	params.CallerKind = factoryv1.CallerBot
	params.Actor = "bot:" + cleanBot
	return b.host.DecideApproval(ctx, pluginID, params)
}

// Call enforces Bot supervisor guards and proxies method to Host on behalf of botID.
func (b *BotSupervisorBridge) Call(
	ctx context.Context,
	pluginID, botID, method string,
	params, out any,
) error {
	if strings.TrimSpace(botID) == "" {
		return newForbiddenError("bot_id is required")
	}
	if err := GuardBotCall(method, params, b.workerApprovalsEnabled()); err != nil {
		return err
	}
	return b.host.Call(ctx, pluginID, method, params, out)
}

// BotMCPHTTPBridge hosts `neowarp-plugin-factory mcp` over stdio for BotToolRelay Streamable HTTP (incl. WSL 2).
type BotMCPHTTPBridge struct {
	loadOptions func(context.Context) BotSupervisorOptions
	callTimeout time.Duration

	mu     sync.Mutex
	closed bool
	procs  map[string]*factoryMCPProc
}

type factoryMCPProc struct {
	cmd         *exec.Cmd
	stdin       io.WriteCloser
	stdout      *bufio.Reader
	done        chan struct{}
	callMu      sync.Mutex
	initialized bool
	lastUsed    atomic.Int64
	closeOnce   sync.Once
}

func (p *factoryMCPProc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *factoryMCPProc) close() {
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

// NewBotMCPHTTPBridge constructs an idle stdio-to-HTTP MCP bridge for the Factory plugin.
func NewBotMCPHTTPBridge(loadOptions func(context.Context) BotSupervisorOptions) *BotMCPHTTPBridge {
	return &BotMCPHTTPBridge{
		loadOptions: loadOptions,
		callTimeout: factoryBridgeCallTimeout,
		procs:       make(map[string]*factoryMCPProc),
	}
}

// Invalidate closes all pooled Factory stdio MCP child processes after config or enablement changes.
func (b *BotMCPHTTPBridge) Invalidate() {
	if b == nil {
		return
	}
	b.mu.Lock()
	list := make([]*factoryMCPProc, 0, len(b.procs))
	for k, p := range b.procs {
		list = append(list, p)
		delete(b.procs, k)
	}
	b.mu.Unlock()
	for _, p := range list {
		p.close()
	}
}

// Close marks the bridge closed and terminates every pooled Factory stdio MCP child process.
func (b *BotMCPHTTPBridge) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	list := make([]*factoryMCPProc, 0, len(b.procs))
	for k, p := range b.procs {
		list = append(list, p)
		delete(b.procs, k)
	}
	b.mu.Unlock()
	for _, p := range list {
		p.close()
	}
}

// ServeProcessHTTP implements BotToolRelay's ProcessHandler for /mcp-processes/botplug_factory/mcp.
func (b *BotMCPHTTPBridge) ServeProcessHTTP(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	_ string,
	processID string,
	body []byte,
	_ bool,
) error {
	if b == nil || strings.TrimSpace(processID) != BotMCPProcessID {
		writeFactoryBridgeJSONError(w, http.StatusNotFound, "This token has no such tool.")
		return nil
	}
	caller := BotCallerContext{
		BotID:     strings.TrimSpace(r.Header.Get(HeaderBotID)),
		BotName:   strings.TrimSpace(r.Header.Get(HeaderBotName)),
		SessionID: strings.TrimSpace(r.Header.Get(HeaderSessionID)),
	}
	if caller.BotID == "" {
		writeFactoryBridgeJSONError(w, http.StatusForbidden, "Factory Bot MCP requires verified Bot caller identity.")
		return nil
	}
	var opts BotSupervisorOptions
	if b.loadOptions != nil {
		opts = b.loadOptions(ctx)
	}
	spec, ok := ResolveBotMCPServer(opts, caller)
	if !ok {
		writeFactoryBridgeJSONError(w, http.StatusNotFound, "Factory Bot MCP server is disabled or unavailable.")
		return nil
	}

	procKey := fmt.Sprintf("%s\x00%s\x00%s\x00%t", spec.Command, caller.BotID, caller.SessionID, opts.AllowWorkerApprovals)
	switch r.Method {
	case http.MethodDelete:
		b.evict(procKey, nil)
		w.WriteHeader(http.StatusNoContent)
		return nil
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		writeFactoryBridgeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed; use POST.")
		return nil
	case http.MethodPost:
	default:
		w.Header().Set("Allow", "POST, DELETE")
		writeFactoryBridgeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed.")
		return nil
	}

	var env struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params,omitempty"`
	}
	if err := json.Unmarshal(body, &env); err != nil || env.JSONRPC != "2.0" || strings.TrimSpace(env.Method) == "" {
		writeFactoryBridgeRPCError(w, json.RawMessage("null"), -32600, "invalid JSON-RPC 2.0 request")
		return nil
	}
	if err := guardBotMCPToolCall(env.Method, env.Params, opts.AllowWorkerApprovals); err != nil {
		code := StatusCode(err)
		if code == 0 {
			code = factoryv1.ErrCodeForbidden
		}
		writeFactoryBridgeRPCError(w, normalizeFactoryRPCID(env.ID), code, err.Error())
		return nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		writeFactoryBridgeRPCError(w, json.RawMessage("null"), -32700, "invalid JSON payload")
		return nil
	}

	proc, err := b.acquireProc(procKey, spec)
	if err != nil {
		writeFactoryBridgeRPCError(w, normalizeFactoryRPCID(env.ID), -32000, err.Error())
		return nil
	}
	defer proc.callMu.Unlock()
	proc.lastUsed.Store(time.Now().UnixNano())

	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	if b.callTimeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(callCtx, b.callTimeout)
		defer cancel()
	}

	if !proc.initialized && env.Method != "initialize" {
		initReq := []byte(
			`{"jsonrpc":"2.0","id":"__neowarp_factory_init__","method":"initialize",` +
				`"params":{"protocolVersion":"2025-03-26","capabilities":{},` +
				`"clientInfo":{"name":"neowarp-factory-mcp-bridge","version":"1.0.0"}}}`,
		)
		if _, ierr := roundTripMCPProc(callCtx, proc, initReq, json.RawMessage(`"__neowarp_factory_init__"`)); ierr != nil {
			b.evict(procKey, proc)
			writeFactoryBridgeRPCError(w, normalizeFactoryRPCID(env.ID), -32000, ierr.Error())
			return nil
		}
		_ = writeMCPLine(proc.stdin, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
		proc.initialized = true
	}

	if len(bytes.TrimSpace(env.ID)) == 0 {
		if werr := writeMCPLine(proc.stdin, compact.Bytes()); werr != nil {
			b.evict(procKey, proc)
		}
		w.WriteHeader(http.StatusAccepted)
		return nil
	}

	respBytes, err := roundTripMCPProc(callCtx, proc, compact.Bytes(), env.ID)
	if err != nil {
		b.evict(procKey, proc)
		if errors.Is(err, context.Canceled) {
			return err
		}
		writeFactoryBridgeRPCError(w, normalizeFactoryRPCID(env.ID), -32000, err.Error())
		return nil
	}
	if env.Method == "initialize" {
		proc.initialized = true
	}
	proc.lastUsed.Store(time.Now().UnixNano())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(respBytes)
	return nil
}

func (b *BotMCPHTTPBridge) acquireProc(key string, spec adapters.MCPServerSpec) (*factoryMCPProc, error) {
	p, err := b.getOrSpawn(key, spec)
	if err != nil {
		return nil, err
	}
	p.callMu.Lock()
	if p.alive() {
		return p, nil
	}
	p.callMu.Unlock()
	b.evict(key, p)
	p, err = b.getOrSpawn(key, spec)
	if err != nil {
		return nil, err
	}
	p.callMu.Lock()
	return p, nil
}

func (b *BotMCPHTTPBridge) getOrSpawn(key string, spec adapters.MCPServerSpec) (*factoryMCPProc, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil, ErrHostClosed
	}
	if cur := b.procs[key]; cur != nil && cur.alive() {
		b.mu.Unlock()
		return cur, nil
	}
	b.mu.Unlock()

	cmd := exec.Command(spec.Command, spec.Args...)
	procutil.HideWindow(cmd)
	cmd.Dir = filepath.Dir(spec.Command)
	env := os.Environ()
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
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
		_ = stdout.Close()
		return nil, err
	}
	p := &factoryMCPProc{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 64<<10),
		done:   make(chan struct{}),
	}
	p.lastUsed.Store(time.Now().UnixNano())
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		p.close()
		return nil, ErrHostClosed
	}
	if prev := b.procs[key]; prev != nil && prev.alive() {
		b.mu.Unlock()
		p.close()
		return prev, nil
	}
	b.procs[key] = p
	b.mu.Unlock()
	return p, nil
}

func (b *BotMCPHTTPBridge) evict(key string, target *factoryMCPProc) {
	b.mu.Lock()
	cur := b.procs[key]
	if cur == nil || (target != nil && cur != target) {
		b.mu.Unlock()
		return
	}
	delete(b.procs, key)
	b.mu.Unlock()
	cur.close()
}

func roundTripMCPProc(ctx context.Context, proc *factoryMCPProc, reqLine []byte, wantID json.RawMessage) ([]byte, error) {
	if err := writeMCPLine(proc.stdin, reqLine); err != nil {
		return nil, err
	}
	type readRes struct {
		line []byte
		err  error
	}
	ch := make(chan readRes, 1)
	go func() {
		want := bytes.TrimSpace(wantID)
		for {
			line, err := readMCPLineBounded(proc.stdout, maxFactoryMCPLineBytes)
			if err != nil {
				ch <- readRes{err: err}
				return
			}
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) == 0 {
				continue
			}
			var resp struct {
				ID json.RawMessage `json:"id,omitempty"`
			}
			if json.Unmarshal(trimmed, &resp) != nil {
				continue
			}
			if bytes.Equal(bytes.TrimSpace(resp.ID), want) {
				ch <- readRes{line: trimmed}
				return
			}
		}
	}()
	select {
	case res := <-ch:
		return res.line, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func writeMCPLine(w io.Writer, line []byte) error {
	buf := make([]byte, len(line)+1)
	copy(buf, line)
	buf[len(line)] = '\n'
	_, err := w.Write(buf)
	return err
}

func readMCPLineBounded(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var out []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if len(chunk) > 0 {
			if len(out)+len(chunk) > maxBytes {
				return nil, fmt.Errorf("factoryhost: MCP response exceeds %d bytes", maxBytes)
			}
			out = append(out, chunk...)
		}
		if err != nil {
			return nil, err
		}
		if !isPrefix {
			return out, nil
		}
	}
}

func normalizeFactoryRPCID(id json.RawMessage) json.RawMessage {
	if trimmed := bytes.TrimSpace(id); len(trimmed) > 0 {
		return trimmed
	}
	return json.RawMessage("null")
}

func writeFactoryBridgeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeFactoryBridgeRPCError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": msg},
	})
}

func findFactoryManifest(dataDir string) (factoryv1.Manifest, bool) {
	manifests, _ := DiscoverManifests(dataDir)
	for _, m := range manifests {
		if m.ID == DefaultPluginID {
			return m, true
		}
	}
	for _, m := range manifests {
		if m.BotMCP != nil {
			return m, true
		}
	}
	return factoryv1.Manifest{}, false
}

func resolveSafePluginSubpath(pluginsRoot, raw string) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" || strings.ContainsAny(clean, "\x00\r\n") {
		return "", ErrInvalidManifest
	}
	if !isAbsoluteCommandPath(clean) && hasTraversalSegment(clean) {
		return "", ErrInvalidManifest
	}
	target := clean
	if !filepath.IsAbs(target) {
		target = filepath.Join(pluginsRoot, filepath.FromSlash(strings.ReplaceAll(clean, `\`, "/")))
		if !isWithinDir(pluginsRoot, target) {
			return "", ErrInvalidManifest
		}
	}
	info, err := os.Lstat(target)
	if err != nil {
		return "", err
	}
	if pathguard.IsSymlinkOrReparsePoint(info) || !info.IsDir() {
		return "", ErrInvalidManifest
	}
	return filepath.Clean(target), nil
}

func hasSkillManifest(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, "SKILL.md"))
	return err == nil && !pathguard.IsSymlinkOrReparsePoint(info) && info.Mode().IsRegular()
}
