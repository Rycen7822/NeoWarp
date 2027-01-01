// Package codex implements NeoWarp's pure-Go Codex app-server JSON-RPC 2.0 adapter.
package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	// CodeInvalidParams is the JSON-RPC error code Codex uses for transient resume conflicts.
	CodeInvalidParams = -32600
	// CodeDeclined is the safe JSON-RPC rejection code for unhandled server requests.
	CodeDeclined = -32001
)

var (
	ErrUnsupportedLaunchArg = errors.New("codex: unsupported launch argument")
	ErrMCPDisableFailed     = errors.New("codex: unable to disable MCP servers for read-only run")
	ErrTurnNotSteerable     = errors.New("codex: active turn is not steerable")
	ErrReadOnlyModeLocked   = errors.New("codex: cannot change permission mode during a read-only run")
)

var (
	reServerName       = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	defaultCodexHomeMu sync.Mutex
)

var (
	codexValueOpts = map[string]bool{
		"-c": true, "--config": true, "--enable": true, "--disable": true,
		"-m": true, "--model": true, "--local-provider": true,
	}
	codexDroppedValueOpts = map[string]bool{
		"-a": true, "--ask-for-approval": true, "-s": true, "--sandbox": true,
		"-p": true, "--profile": true, "-C": true, "--cd": true,
		"--add-dir": true, "-i": true, "--image": true,
		"--remote": true, "--remote-auth-token-env": true,
	}
	codexDroppedSwitches = map[string]bool{
		"--dangerously-bypass-approvals-and-sandbox": true,
		"--yolo": true, "--full-auto": true, "--approve-for-me": true,
		"--not-so-yolo": true, "--dangerously-bypass-hook-trust": true,
		"--worktree": true, "--strict-config": true,
		"--help": true, "-h": true, "--version": true, "-V": true,
	}
	codexPassthroughSwitches = map[string]bool{
		"--search": true, "--oss": true, "--no-alt-screen": true, "--no-daemon": true,
	}
	codexPermConfigRoots = map[string]bool{
		"approval_policy": true, "sandbox_mode": true,
		"sandbox_workspace_write": true, "approvals_reviewer": true,
	}
	codexManagedLayers = map[string]bool{
		"legacyManagedConfigTomlFromFile": true,
		"legacyManagedConfigTomlFromMdm":  true,
	}
	codexToolFreeFeatures = []string{
		"hooks", "shell_tool", "unified_exec", "view_image", "image_generation",
		"apps", "browser_use", "in_app_browser", "computer_use", "multi_agent", "memories",
	}
)

// ThreadPermissionPolicy encodes Codex's 3-tier thread/start permission contract.
// Full access strictly omits ApprovalsReviewer.
type ThreadPermissionPolicy struct {
	ApprovalPolicy    string `json:"approvalPolicy"`
	Sandbox           string `json:"sandbox"`
	ApprovalsReviewer string `json:"approvalsReviewer,omitempty"`
}

func PermissionPolicy(mode adapters.PermissionMode) ThreadPermissionPolicy {
	switch mode {
	case adapters.PermissionFullAccess:
		return ThreadPermissionPolicy{
			ApprovalPolicy: "never",
			Sandbox:        "danger-full-access",
		}
	case adapters.PermissionAuto:
		return ThreadPermissionPolicy{
			ApprovalPolicy:    "on-request",
			Sandbox:           "workspace-write",
			ApprovalsReviewer: "auto_review",
		}
	default:
		return ThreadPermissionPolicy{
			ApprovalPolicy:    "on-request",
			Sandbox:           "read-only",
			ApprovalsReviewer: "user",
		}
	}
}

// TurnSandboxPolicy returns the camelCase sandboxPolicy object for turn/start.
func TurnSandboxPolicy(mode adapters.PermissionMode, cwd string) map[string]any {
	switch mode {
	case adapters.PermissionFullAccess:
		return map[string]any{"type": "dangerFullAccess"}
	case adapters.PermissionAuto:
		roots := []string{}
		if cwd != "" {
			roots = []string{cwd}
		}
		return map[string]any{
			"type":                "workspaceWrite",
			"writableRoots":       roots,
			"networkAccess":       false,
			"excludeTmpdirEnvVar": false,
			"excludeSlashTmp":     false,
		}
	default:
		return map[string]any{"type": "readOnly"}
	}
}

// NeedsThreadReopenOnPermissionChange reports whether switching permission
// mode requires reopening the Codex thread (Windows live switch into auto).
func NeedsThreadReopenOnPermissionChange(goos string, from, to adapters.PermissionMode) bool {
	return goos == "windows" && from != adapters.PermissionAuto && to == adapters.PermissionAuto
}

// ReadOnlyThreadConfig returns the Codex thread config overrides for read-only
// (look-around) or strictly tool-free (reply-only) bot sessions.
func ReadOnlyThreadConfig(mode adapters.ReadOnlyMode, goos string) map[string]any {
	if mode == adapters.ReadOnlyNone {
		return nil
	}
	cfg := map[string]any{
		"features.plugins": false,
		"web_search":       "disabled",
	}
	if goos == "windows" {
		cfg["allow_login_shell"] = false
	}
	if mode == adapters.ReadOnlyToolFree {
		for _, feat := range codexToolFreeFeatures {
			cfg["features."+feat] = false
		}
	}
	return cfg
}

// FilterLaunchArgs strips host-managed permission/session flags from user
// Codex CLI arguments while keeping safe root options.
func FilterLaunchArgs(tokens []string) ([]string, error) {
	var args []string
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		opt := codexOptionName(tok)
		if codexDroppedSwitches[opt] {
			continue
		}
		if codexPassthroughSwitches[opt] && tok == opt {
			args = append(args, tok)
			continue
		}
		if codexValueOpts[opt] || codexDroppedValueOpts[opt] {
			val, hasInline := codexInlineVal(tok, opt)
			if !hasInline {
				if i+1 >= len(tokens) || tokens[i+1] == "--" || strings.HasPrefix(tokens[i+1], "-") {
					return nil, fmt.Errorf("%w: %s missing value", ErrUnsupportedLaunchArg, opt)
				}
				i++
				val = tokens[i]
			}
			if val == "" {
				return nil, fmt.Errorf("%w: %s missing value", ErrUnsupportedLaunchArg, opt)
			}
			if codexDroppedValueOpts[opt] || ((opt == "-c" || opt == "--config") && isCodexPermConfig(val)) {
				continue
			}
			args = append(args, tok)
			if !hasInline {
				args = append(args, val)
			}
			continue
		}
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedLaunchArg, tok)
	}
	return args, nil
}

func ExtractArgMCPServerNames(tokens []string) []string {
	seen := make(map[string]struct{})
	var out []string
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		opt := codexOptionName(tok)
		if opt != "-c" && opt != "--config" {
			continue
		}
		val, hasInline := codexInlineVal(tok, opt)
		if !hasInline && i+1 < len(tokens) {
			i++
			val = tokens[i]
		}
		eq := strings.IndexByte(val, '=')
		if eq <= 0 {
			continue
		}
		segs := strings.Split(strings.TrimSpace(val[:eq]), ".")
		if len(segs) >= 2 && segs[0] == "mcp_servers" && segs[1] != "" {
			if _, dup := seen[segs[1]]; !dup {
				seen[segs[1]] = struct{}{}
				out = append(out, segs[1])
			}
		}
	}
	return out
}

func codexOptionName(tok string) string {
	if strings.HasPrefix(tok, "--") {
		if eq := strings.IndexByte(tok, '='); eq >= 0 {
			return tok[:eq]
		}
		return tok
	}
	if len(tok) > 2 && tok[0] == '-' && strings.ContainsRune("acmspiC", rune(tok[1])) {
		return tok[:2]
	}
	return tok
}

func codexInlineVal(tok, opt string) (string, bool) {
	if tok == opt {
		return "", false
	}
	rest := tok[len(opt):]
	rest = strings.TrimPrefix(rest, "=")
	return rest, true
}

func isCodexPermConfig(val string) bool {
	eq := strings.IndexByte(val, '=')
	key := val
	if eq >= 0 {
		key = val[:eq]
	}
	root := strings.TrimSpace(strings.SplitN(strings.TrimSpace(key), ".", 2)[0])
	root = strings.Trim(root, `"'`)
	return codexPermConfigRoots[root]
}

// WithCodexHomeLock serializes spawns targeting the same CODEX_HOME directory
// to prevent OAuth refresh-token rotation races.
func WithCodexHomeLock(home string, fn func() error) error {
	key := strings.TrimSpace(home)
	if key == "" {
		key = defaultCodexHome()
	}
	if key == "" {
		defaultCodexHomeMu.Lock()
		defer defaultCodexHomeMu.Unlock()
		return fn()
	}
	unlock := pathguard.LockPath(key)
	defer unlock()
	return fn()
}

// Initialize performs Codex's exact initialize -> initialized handshake.
func Initialize(ctx context.Context, peer *jsonlrpc.Peer) (map[string]any, error) {
	var result map[string]any
	params := map[string]any{
		"clientInfo": map[string]any{
			"name":    "neowarp_desktop",
			"title":   "NeoWarp",
			"version": "0.0.0",
		},
		"capabilities": map[string]any{
			"experimentalApi":                true,
			"requestAttestation":             false,
			"mcpServerOpenaiFormElicitation": false,
			"extensions": map[string]any{
				"openai/standard-form-input": map[string]any{},
			},
		},
	}
	if err := peer.Call(ctx, "initialize", params, &result); err != nil {
		return nil, err
	}
	if err := peer.Notify("initialized", nil); err != nil {
		return nil, err
	}
	return result, nil
}

// DisableAllMCPServers queries config/read and produces mcp_servers.<name>.enabled=false
// overrides, failing closed if managed/MDM layers force any server on.
func DisableAllMCPServers(ctx context.Context, peer *jsonlrpc.Peer, cwd string) (map[string]bool, error) {
	var resp struct {
		Config  map[string]any `json:"config"`
		Origins map[string]any `json:"origins"`
	}
	if err := peer.Call(ctx, "config/read", map[string]any{"cwd": cwd}, &resp); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrMCPDisableFailed, err)
	}
	if resp.Config == nil || resp.Origins == nil {
		return nil, ErrMCPDisableFailed
	}
	rawServers, exists := resp.Config["mcp_servers"]
	if !exists || rawServers == nil {
		return map[string]bool{}, nil
	}
	servers, ok := rawServers.(map[string]any)
	if !ok {
		return nil, ErrMCPDisableFailed
	}
	out := make(map[string]bool, len(servers))
	for name := range servers {
		if !reServerName.MatchString(name) {
			return nil, ErrMCPDisableFailed
		}
		if originLayer := readOriginLayerType(resp.Origins["mcp_servers."+name+".enabled"]); codexManagedLayers[originLayer] {
			return nil, fmt.Errorf("%w: server %q locked by %s", ErrMCPDisableFailed, name, originLayer)
		}
		out["mcp_servers."+name+".enabled"] = false
	}
	return out, nil
}

func readOriginLayerType(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	name, ok := m["name"].(map[string]any)
	if !ok {
		return ""
	}
	typ, _ := name["type"].(string)
	return typ
}

type Adapter struct {
	Command string
}

func (a *Adapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{
		AdapterID:           "codex-app-server",
		Provider:            "codex",
		ProtocolTier:        rpcv1.ProtocolTierOfficialRPC,
		ProtocolVersion:     "2.0",
		SupportsSessionLoad: true,
		PermissionModes: []string{
			string(adapters.PermissionAsk),
			string(adapters.PermissionAuto),
			string(adapters.PermissionFullAccess),
		},
		Capabilities: rpcv1.AgentCapabilities{
			NewSession:       true,
			Resume:           true,
			Cancel:           true,
			StructuredEvents: true,
			ToolChanges:      true,
			Approval:         true,
			Usage:            true,
			Checkpoint:       true,
			MidTurnSteer:     true,
			PlanMode:         true,
			RewindMode:       true,
			ReadOnlyGate:     true,
			ToolFreeMode:     true,
			MCPInjection:     true,
		},
	}
}

type Session struct {
	peer                   *jsonlrpc.Peer
	proc                   *procutil.JobProcess
	cfg                    adapters.SessionConfig
	goos                   string
	threadCfg              map[string]any
	sessCtx                context.Context
	sessCancel             context.CancelFunc
	loss                   adapters.LossGuard
	mu                     sync.Mutex
	permMu                 sync.Mutex
	id                     string
	turnID                 string
	mode                   adapters.PermissionMode
	model                  string
	effort                 string
	titles                 adapters.TitleTracker
	pendingTitle           string
	hasPendingTitle        bool
	pendingTitleGen        uint64
	streamedItems          map[string]bool
	lastContextUsage       *adapters.TokenUsage
	compactionBeforeTokens map[string]int64
	skillRefs              map[string]codexSkillRef
	subPoller              *codexSubagentPoller
}

var _ adapters.TitleSetter = (*Session)(nil)

// Open spawns a dedicated Codex app-server process (never pooled on Windows),
// runs the handshake, and opens or resumes a thread.
func (a *Adapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	cmdName := adapters.ResolveCommand(cfg.Command, a.Command, "codex")
	filtered, err := FilterLaunchArgs(cfg.ExtraArgs)
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, len(cfg.PrefixArgs)+len(filtered)+1)
	args = append(args, cfg.PrefixArgs...)
	args = append(args, filtered...)
	args = append(args, "app-server")

	env := make(map[string]string, len(cfg.Env)+1)
	maps.Copy(env, cfg.Env)
	if cfg.AccountHome != "" {
		env["CODEX_HOME"] = cfg.AccountHome
	}

	wslDistro := strings.TrimSpace(cfg.WSLDistro)
	var piped *procspawn.PipedProcess
	spawnErr := WithCodexHomeLock(cfg.AccountHome, func() error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		var serr error
		piped, serr = procspawn.StartPiped(nil, procspawn.LaunchSpec{
			Program:     cmdName,
			Args:        args,
			Dir:         cfg.CWD,
			EnsureDir:   cfg.EnsureCWD,
			WSLDistro:   wslDistro,
			EnvOverlay:  env,
			EnvToDelete: cfg.EnvToDelete,
		})
		return serr
	})
	if spawnErr != nil {
		return nil, spawnErr
	}

	guestOS := runtime.GOOS
	if wslDistro != "" {
		guestOS = "linux"
	}
	sess, err := OpenWithStream(ctx, piped.Stdout, piped.Stdin, piped.Process, cfg, guestOS)
	if err != nil {
		_ = piped.Close()
		return nil, err
	}
	return sess, nil
}

func OpenWithStream(
	ctx context.Context,
	r io.Reader,
	w io.WriteCloser,
	proc *procutil.JobProcess,
	cfg adapters.SessionConfig,
	goos string,
) (*Session, error) {
	if goos == "" {
		goos = runtime.GOOS
	}
	mode := cfg.PermissionMode
	if cfg.ReadOnlyMode != adapters.ReadOnlyNone || mode == "" {
		mode = adapters.PermissionAsk
	}
	sessCtx, sessCancel := context.WithCancel(context.Background())
	s := &Session{
		proc:                   proc,
		cfg:                    cfg,
		goos:                   goos,
		sessCtx:                sessCtx,
		sessCancel:             sessCancel,
		mode:                   mode,
		model:                  cfg.Model,
		effort:                 cfg.Effort,
		streamedItems:          make(map[string]bool),
		compactionBeforeTokens: make(map[string]int64),
	}
	s.subPoller = newCodexSubagentPoller(s)
	s.peer = jsonlrpc.NewPeerPaused(r, w, jsonlrpc.StreamCloser(r, w), jsonlrpc.Config{
		OmitJSONRPCVersion: true,
		OnNotification:     s.handleNotification,
		OnRequest:          s.handleServerRequest,
		OnClose:            s.onPeerClose,
	})
	s.peer.Start()
	committed := false
	defer func() {
		if !committed {
			s.loss.MarkClosing()
			if s.sessCancel != nil {
				s.sessCancel()
			}
			_ = s.peer.Close()
		}
	}()

	if _, err := Initialize(ctx, s.peer); err != nil {
		return nil, err
	}

	threadCfg := ReadOnlyThreadConfig(cfg.ReadOnlyMode, goos)
	if threadCfg == nil {
		threadCfg = make(map[string]any)
	}
	if cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		off, err := DisableAllMCPServers(ctx, s.peer, cfg.CWD)
		if err != nil {
			return nil, err
		}
		for k, v := range off {
			threadCfg[k] = v
		}
	} else {
		for _, srv := range cfg.MCPServers {
			if srv.Name == "" {
				continue
			}
			if srv.URL != "" {
				threadCfg["mcp_servers."+srv.Name+".url"] = srv.URL
				if len(srv.Headers) > 0 {
					threadCfg["mcp_servers."+srv.Name+".http_headers"] = srv.Headers
				}
			} else if srv.Command != "" {
				threadCfg["mcp_servers."+srv.Name+".command"] = srv.Command
				if len(srv.Args) > 0 {
					threadCfg["mcp_servers."+srv.Name+".args"] = srv.Args
				}
				if len(srv.Env) > 0 {
					threadCfg["mcp_servers."+srv.Name+".env"] = srv.Env
				}
			}
		}
	}
	for k, v := range cfg.Env {
		threadCfg["shell_environment_policy.set."+k] = v
	}

	s.threadCfg = threadCfg

	if cfg.SessionID != "" {
		if err := s.resumeThreadWithMode(ctx, cfg.SessionID, mode, threadCfg); err != nil {
			if isCodexSessionRestoreFailure(ctx, err) {
				return nil, fmt.Errorf("%w: %w", adapters.ErrSessionRestoreFailed, err)
			}
			return nil, err
		}
	} else {
		if err := s.startThread(ctx, threadCfg); err != nil {
			return nil, err
		}
	}
	committed = true
	return s, nil
}

func isCodexSessionRestoreFailure(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, adapters.ErrTransportClosed) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var rpcErr *jsonlrpc.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code == -32000 {
		return false
	}
	msg := strings.ToLower(strings.TrimSpace(rpcErr.Message))
	for _, needle := range []string{"is closing", "active writer", "rate limit", "unavailable", "auth"} {
		if strings.Contains(msg, needle) {
			return false
		}
	}
	return true
}

type codexThreadResp struct {
	Thread struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Title string `json:"title"`
	} `json:"thread"`
	ThreadID        string `json:"threadId"`
	ThreadName      string `json:"threadName"`
	Name            string `json:"name"`
	Title           string `json:"title"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
}

func (r codexThreadResp) applyTo(s *Session, fallbackID string) {
	s.mu.Lock()
	s.id = r.resolvedID(fallbackID)
	if s.model == "" && strings.TrimSpace(r.Model) != "" {
		s.model = strings.TrimSpace(r.Model)
	}
	if s.effort == "" && strings.TrimSpace(r.ReasoningEffort) != "" {
		s.effort = strings.TrimSpace(r.ReasoningEffort)
	}
	s.mu.Unlock()
	if title := r.resolvedTitle(); title != "" {
		s.emitTitleIfChanged(title)
	}
}

func (r codexThreadResp) resolvedTitle() string {
	for _, cand := range []string{r.Thread.Name, r.Thread.Title, r.ThreadName, r.Name, r.Title} {
		if t := strings.TrimSpace(cand); t != "" {
			return t
		}
	}
	return ""
}

func (r codexThreadResp) resolvedID(fallback string) string {
	if r.Thread.ID != "" {
		return r.Thread.ID
	}
	if r.ThreadID != "" {
		return r.ThreadID
	}
	return fallback
}

func applyThreadPolicy(params map[string]any, mode adapters.PermissionMode, threadCfg map[string]any) {
	pol := PermissionPolicy(mode)
	params["approvalPolicy"] = pol.ApprovalPolicy
	params["sandbox"] = pol.Sandbox
	if pol.ApprovalsReviewer != "" {
		params["approvalsReviewer"] = pol.ApprovalsReviewer
	}
	if len(threadCfg) > 0 {
		params["config"] = threadCfg
	}
}

func (s *Session) startThread(ctx context.Context, threadCfg map[string]any) error {
	params := map[string]any{
		"threadSource": "user",
		"cwd":          s.cfg.CWD,
	}
	applyThreadPolicy(params, s.mode, threadCfg)
	if s.model != "" {
		params["model"] = s.model
	}
	if s.cfg.Instructions != "" {
		params["baseInstructions"] = s.cfg.Instructions
	}
	if s.cfg.ReadOnlyMode == adapters.ReadOnlyToolFree {
		params["ephemeral"] = true
	}
	var resp codexThreadResp
	if err := s.peer.Call(ctx, "thread/start", params, &resp); err != nil {
		return err
	}
	resp.applyTo(s, "")
	return nil
}

func (s *Session) resumeThreadWithMode(
	ctx context.Context,
	threadID string,
	mode adapters.PermissionMode,
	threadCfg map[string]any,
) error {
	params := map[string]any{
		"threadId":     threadID,
		"excludeTurns": true,
	}
	applyThreadPolicy(params, mode, threadCfg)
	unarchived := false
	for attempt := 0; attempt < 3; attempt++ {
		var resp codexThreadResp
		err := s.peer.Call(ctx, "thread/resume", params, &resp)
		if err == nil {
			resp.applyTo(s, threadID)
			return nil
		}
		var rpcErr *jsonlrpc.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeInvalidParams {
			return err
		}
		msg := strings.ToLower(rpcErr.Message)
		if strings.Contains(msg, "is archived") && !unarchived {
			unarchived = true
			if uErr := s.peer.Call(ctx, "thread/unarchive", map[string]any{"threadId": threadID}, nil); uErr != nil {
				return uErr
			}
			continue
		}
		if strings.Contains(msg, "is closing") || strings.Contains(msg, "already has an active writer") {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt+1) * 50 * time.Millisecond):
				continue
			}
		}
		return err
	}
	return fmt.Errorf("codex: thread/resume failed after retries for %s", threadID)
}

func (s *Session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id
}

func (s *Session) Send(ctx context.Context, req adapters.PromptRequest) error {
	s.mu.Lock()
	threadID := s.id
	activeTurn := s.turnID
	mode := s.mode
	model := s.model
	effort := s.effort
	s.mu.Unlock()

	if req.Model != "" {
		model = req.Model
	}
	if req.Effort != "" {
		effort = req.Effort
	}

	s.mu.Lock()
	skills := maps.Clone(s.skillRefs)
	s.mu.Unlock()
	input := buildCodexInputWithSkills(req, s.cfg.WSLDistro, skills)
	if req.Steer && activeTurn != "" {
		err := s.peer.Call(ctx, "turn/steer", map[string]any{
			"threadId":       threadID,
			"expectedTurnId": activeTurn,
			"input":          input,
		}, nil)
		if err != nil {
			var rpcErr *jsonlrpc.RPCError
			if errors.As(err, &rpcErr) && strings.Contains(string(rpcErr.Data), "activeTurnNotSteerable") {
				return fmt.Errorf("%w: %s", ErrTurnNotSteerable, rpcErr.Message)
			}
			return mapCodexTransportErr(err)
		}
		return nil
	}

	isPlan := (req.PlanMode != nil && *req.PlanMode) || (req.PlanMode == nil && s.cfg.PlanMode)
	params := map[string]any{
		"threadId":      threadID,
		"input":         input,
		"sandboxPolicy": TurnSandboxPolicy(mode, s.cfg.CWD),
	}
	if model != "" {
		params["model"] = model
	}
	if effort != "" {
		params["effort"] = effort
	}
	if isPlan || model != "" {
		collabName := "default"
		if isPlan {
			collabName = "plan"
		}
		var effVal any
		if effort != "" {
			effVal = effort
		}
		settings := map[string]any{
			"reasoning_effort":       effVal,
			"developer_instructions": nil,
		}
		if model != "" {
			settings["model"] = model
		}
		params["collaborationMode"] = map[string]any{
			"mode":     collabName,
			"settings": settings,
		}
	}
	if (req.Fast != nil && *req.Fast) || (req.Fast == nil && s.cfg.Fast) {
		params["serviceTier"] = "fast"
	}

	var resp struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
		TurnID string `json:"turnId"`
	}
	if err := s.peer.Call(ctx, "turn/start", params, &resp); err != nil {
		return mapCodexTransportErr(err)
	}
	s.mu.Lock()
	if resp.Turn.ID != "" {
		s.turnID = resp.Turn.ID
	} else if resp.TurnID != "" {
		s.turnID = resp.TurnID
	}
	s.mu.Unlock()
	return nil
}

func (s *Session) Interrupt(ctx context.Context) error {
	s.mu.Lock()
	threadID := s.id
	turnID := s.turnID
	s.mu.Unlock()
	params := map[string]any{"threadId": threadID}
	if turnID != "" {
		params["turnId"] = turnID
	}
	return mapCodexTransportErr(s.peer.Call(ctx, "turn/interrupt", params, nil))
}

func (s *Session) Compact(ctx context.Context, _ string) error {
	s.mu.Lock()
	threadID := s.id
	s.mu.Unlock()
	if strings.TrimSpace(threadID) == "" {
		return errors.New("codex: no active thread to compact")
	}
	if err := mapCodexTransportErr(s.peer.Call(ctx, "thread/compact/start", map[string]any{"threadId": threadID}, nil)); err != nil {
		return err
	}
	if s.cfg.OnEvent != nil {
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventCompactionStart,
			SessionID: threadID,
		})
	}
	return nil
}

func (s *Session) ListCommands(ctx context.Context) ([]adapters.SlashCommand, error) {
	cmds, refs, err := listCodexSkillsWithPaths(ctx, s.peer, s.cfg.CWD)
	if err == nil && len(refs) > 0 {
		s.mu.Lock()
		s.skillRefs = refs
		s.mu.Unlock()
	}
	return cmds, err
}

func mapCodexTransportErr(err error) error { return adapters.MapTransportErr(err) }

// SetModel updates the model and reasoning effort used for subsequent turns.
func (s *Session) SetModel(_ context.Context, model, effort string) error {
	s.mu.Lock()
	s.model = strings.TrimSpace(model)
	s.effort = strings.TrimSpace(effort)
	s.mu.Unlock()
	return nil
}

// SetPermissionMode updates the active permission mode, reopening the thread
// when required on Windows live switches into auto mode.
func (s *Session) SetPermissionMode(ctx context.Context, mode adapters.PermissionMode) error {
	if s.cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		return ErrReadOnlyModeLocked
	}
	s.permMu.Lock()
	defer s.permMu.Unlock()
	s.mu.Lock()
	prev := s.mode
	threadID := s.id
	s.mu.Unlock()

	if NeedsThreadReopenOnPermissionChange(s.goos, prev, mode) && threadID != "" {
		if err := s.resumeThreadWithMode(ctx, threadID, mode, s.threadCfg); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
	return nil
}

func (s *Session) GetGoal(ctx context.Context) (string, error) {
	var resp struct {
		Goal string `json:"goal"`
	}
	err := s.peer.Call(ctx, "thread/goal/get", map[string]any{"threadId": s.SessionID()}, &resp)
	return resp.Goal, err
}

func (s *Session) SetGoal(ctx context.Context, goal string) error {
	return s.peer.Call(ctx, "thread/goal/set", map[string]any{"threadId": s.SessionID(), "goal": goal}, nil)
}

func (s *Session) ClearGoal(ctx context.Context) error {
	return s.peer.Call(ctx, "thread/goal/clear", map[string]any{"threadId": s.SessionID()}, nil)
}

func (s *Session) Revert(ctx context.Context, turnID string) error {
	return s.peer.Call(ctx, "thread/revert", map[string]any{
		"threadId": s.SessionID(),
		"turnId":   turnID,
	}, nil)
}

// SetTitle sets the Codex thread name, deferring until the first turn creates a rollout if needed.
func (s *Session) SetTitle(ctx context.Context, title string) error {
	trimmed := strings.TrimSpace(title)
	s.mu.Lock()
	threadID := s.id
	s.pendingTitleGen++
	gen := s.pendingTitleGen
	if threadID == "" {
		s.pendingTitle = trimmed
		s.hasPendingTitle = true
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	err := s.peer.Call(ctx, "thread/name/set", map[string]any{
		"threadId": threadID,
		"name":     trimmed,
	}, nil)
	if err != nil {
		if isCodexNoRolloutError(err) {
			s.mu.Lock()
			if s.pendingTitleGen == gen {
				s.pendingTitle = trimmed
				s.hasPendingTitle = true
			}
			s.mu.Unlock()
			return nil
		}
		var rpcErr *jsonlrpc.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
			return adapters.ErrTitleSyncUnsupported
		}
		return mapCodexTransportErr(err)
	}
	s.mu.Lock()
	if s.pendingTitleGen == gen {
		s.pendingTitle = ""
		s.hasPendingTitle = false
	}
	s.mu.Unlock()
	s.titles.Set(trimmed)
	return nil
}

func isCodexNoRolloutError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no rollout found") || strings.Contains(msg, "rollout not found")
}

func (s *Session) flushPendingTitleAsync() {
	s.mu.Lock()
	if !s.hasPendingTitle || s.id == "" {
		s.mu.Unlock()
		return
	}
	threadID := s.id
	title := s.pendingTitle
	gen := s.pendingTitleGen
	baseCtx := s.sessCtx
	s.mu.Unlock()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	go func() {
		callCtx, cancel := context.WithTimeout(baseCtx, 5*time.Second)
		defer cancel()
		err := s.peer.Call(callCtx, "thread/name/set", map[string]any{
			"threadId": threadID,
			"name":     title,
		}, nil)
		if err != nil {
			return
		}
		s.mu.Lock()
		matched := s.pendingTitleGen == gen
		if matched {
			s.pendingTitle = ""
			s.hasPendingTitle = false
		}
		s.mu.Unlock()
		if matched {
			s.titles.Set(title)
		}
	}()
}

func (s *Session) emitTitleIfChanged(raw string) {
	s.titles.EmitIfChanged(s.cfg.OnEvent, s.SessionID(), raw)
}

func (s *Session) Close(_ context.Context) error {
	s.loss.MarkClosing()
	if s.sessCancel != nil {
		s.sessCancel()
	}
	if s.subPoller != nil {
		s.subPoller.stopAll()
	}
	err := s.peer.Close()
	procspawn.StopProcess(s.proc)
	return err
}

func (s *Session) onPeerClose(err error) {
	if s.sessCancel != nil {
		s.sessCancel()
	}
	if s.subPoller != nil {
		s.subPoller.stopAll()
	}
	s.loss.OnPeerClose(s.cfg.OnEvent, s.SessionID(), "codex stream closed unexpectedly", err)
}

func (s *Session) markItemStreamed(itemID string) {
	if itemID == "" {
		return
	}
	s.mu.Lock()
	if s.streamedItems == nil {
		s.streamedItems = make(map[string]bool)
	}
	s.streamedItems[itemID] = true
	s.mu.Unlock()
}

func (s *Session) wasItemStreamed(itemID string) bool {
	if itemID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streamedItems[itemID]
}

func (s *Session) handleNotification(method string, params json.RawMessage) {
	if s.cfg.OnEvent == nil && method != "turn/started" && method != "turn/completed" {
		return
	}
	emit := func(ev adapters.SessionEvent) {
		if s.cfg.OnEvent != nil {
			s.cfg.OnEvent(ev)
		}
	}
	switch method {
	case "item/agentMessage/delta",
		"item/reasoning/textDelta",
		"item/reasoning/summaryTextDelta",
		"item/plan/delta",
		"item/commandExecution/outputDelta",
		"item/fileChange/outputDelta",
		"item/reasoning/summaryPartAdded":
		var d struct {
			ThreadID string `json:"threadId"`
			Thread   struct {
				ID string `json:"id"`
			} `json:"thread"`
			ItemID string `json:"itemId"`
			Delta  string `json:"delta"`
		}
		_ = json.Unmarshal(params, &d)
		notifThreadID := strings.TrimSpace(d.ThreadID)
		if notifThreadID == "" {
			notifThreadID = strings.TrimSpace(d.Thread.ID)
		}
		mainID := s.SessionID()
		if notifThreadID != "" && mainID != "" && notifThreadID != mainID {
			return
		}
		switch method {
		case "item/agentMessage/delta":
			if d.Delta != "" {
				s.markItemStreamed(d.ItemID)
			}
			emit(adapters.SessionEvent{
				Kind:      adapters.EventTextDelta,
				SessionID: mainID,
				ItemID:    d.ItemID,
				Delta:     d.Delta,
			})
		case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta", "item/plan/delta":
			if d.Delta != "" {
				s.markItemStreamed(d.ItemID)
			}
			emit(adapters.SessionEvent{
				Kind:      adapters.EventThinkingDelta,
				SessionID: mainID,
				ItemID:    d.ItemID,
				Delta:     d.Delta,
			})
		case "item/reasoning/summaryPartAdded":
			if s.wasItemStreamed(d.ItemID) {
				emit(adapters.SessionEvent{
					Kind:      adapters.EventThinkingDelta,
					SessionID: mainID,
					ItemID:    d.ItemID,
					Delta:     "\n\n",
				})
			}
		case "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
			if d.Delta != "" {
				s.markItemStreamed(d.ItemID)
			}
			emit(adapters.SessionEvent{
				Kind:      adapters.EventToolUpdate,
				SessionID: mainID,
				ItemID:    d.ItemID,
				Delta:     d.Delta,
			})
		}
		return
	}
	var payload map[string]any
	_ = json.Unmarshal(params, &payload)
	str := func(k string) string {
		v, _ := payload[k].(string)
		return v
	}
	notifThreadID := strings.TrimSpace(str("threadId"))
	if notifThreadID == "" {
		if th, ok := payload["thread"].(map[string]any); ok {
			notifThreadID, _ = th["id"].(string)
			notifThreadID = strings.TrimSpace(notifThreadID)
		}
	}
	if mainID := s.SessionID(); notifThreadID != "" && mainID != "" && notifThreadID != mainID {
		return
	}

	switch method {
	case "turn/started":
		turnID := str("turnId")
		if t, ok := payload["turn"].(map[string]any); ok && turnID == "" {
			turnID, _ = t["id"].(string)
		}
		s.mu.Lock()
		if turnID != "" {
			s.turnID = turnID
		}
		clear(s.streamedItems)
		s.mu.Unlock()
		emit(adapters.SessionEvent{Kind: adapters.EventTurnStarted, SessionID: s.SessionID(), TurnID: turnID})
		s.flushPendingTitleAsync()
	case "turn/completed":
		s.mu.Lock()
		turnID := s.turnID
		s.turnID = ""
		clear(s.streamedItems)
		s.mu.Unlock()
		s.flushPendingTitleAsync()

		var status, errMsg string
		if t, ok := payload["turn"].(map[string]any); ok {
			if id, _ := t["id"].(string); id != "" {
				turnID = id
			}
			status, _ = t["status"].(string)
			errMsg = extractCodexErrorMessage(t["error"])
		}
		if turnID == "" {
			turnID = str("turnId")
		}
		if status == "" {
			status = str("status")
		}
		if errMsg == "" {
			errMsg = extractCodexErrorMessage(payload["error"])
		}
		if strings.EqualFold(status, "failed") || errMsg != "" {
			if errMsg == "" {
				errMsg = "codex turn failed"
			}
			emit(adapters.SessionEvent{
				Kind:      adapters.EventError,
				SessionID: s.SessionID(),
				TurnID:    turnID,
				IsError:   true,
				Detail:    errMsg,
			})
			return
		}
		emit(adapters.SessionEvent{
			Kind:       adapters.EventTurnCompleted,
			SessionID:  s.SessionID(),
			TurnID:     turnID,
			StopReason: status,
		})
	case "turn/error", "error":
		willRetry, _ := payload["willRetry"].(bool)
		if !willRetry {
			if errObj, ok := payload["error"].(map[string]any); ok {
				willRetry, _ = errObj["willRetry"].(bool)
			}
		}
		errMsg := extractCodexErrorMessage(payload["error"])
		if errMsg == "" {
			errMsg = strings.TrimSpace(str("message"))
		}
		if errMsg == "" {
			if t, ok := payload["turn"].(map[string]any); ok {
				errMsg = extractCodexErrorMessage(t["error"])
			}
		}
		if errMsg == "" {
			errMsg = "codex error"
		}
		if willRetry {
			s.mu.Lock()
			turnID := s.turnID
			s.mu.Unlock()
			emit(adapters.SessionEvent{
				Kind:        adapters.EventNotice,
				SessionID:   s.SessionID(),
				TurnID:      turnID,
				Detail:      errMsg,
				NoticeLevel: "warning",
				Transient:   true,
			})
			return
		}
		s.mu.Lock()
		turnID := s.turnID
		s.turnID = ""
		clear(s.streamedItems)
		s.mu.Unlock()
		emit(adapters.SessionEvent{
			Kind:      adapters.EventError,
			SessionID: s.SessionID(),
			TurnID:    turnID,
			IsError:   true,
			Detail:    errMsg,
		})
	case "item/agentMessage/delta":
		itemID := str("itemId")
		delta := str("delta")
		if delta != "" {
			s.markItemStreamed(itemID)
		}
		emit(adapters.SessionEvent{
			Kind:      adapters.EventTextDelta,
			SessionID: s.SessionID(),
			ItemID:    itemID,
			Delta:     delta,
		})
	case "item/reasoning/textDelta", "item/reasoning/summaryTextDelta", "item/plan/delta":
		itemID := str("itemId")
		delta := str("delta")
		if delta != "" {
			s.markItemStreamed(itemID)
		}
		emit(adapters.SessionEvent{
			Kind:      adapters.EventThinkingDelta,
			SessionID: s.SessionID(),
			ItemID:    itemID,
			Delta:     delta,
		})
	case "item/reasoning/summaryPartAdded":
		itemID := str("itemId")
		if s.wasItemStreamed(itemID) {
			emit(adapters.SessionEvent{
				Kind:      adapters.EventThinkingDelta,
				SessionID: s.SessionID(),
				ItemID:    itemID,
				Delta:     "\n\n",
			})
		}
	case "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		itemID := str("itemId")
		delta := str("delta")
		if delta != "" {
			s.markItemStreamed(itemID)
		}
		emit(adapters.SessionEvent{
			Kind:      adapters.EventToolUpdate,
			SessionID: s.SessionID(),
			ItemID:    itemID,
			Delta:     delta,
		})
	case "item/started":
		if itemID, toolName, ok := parseCodexToolItem(payload); ok {
			ev := buildCodexToolEvent(adapters.EventToolStart, s.SessionID(), itemID, toolName, payload, params, false)
			emit(ev)
			if s.subPoller != nil {
				s.subPoller.observeCollabItem(payload)
			}
			return
		}
		if itemID, ok := parseCodexCompactionItem(payload); ok {
			s.mu.Lock()
			if s.compactionBeforeTokens == nil {
				s.compactionBeforeTokens = make(map[string]int64)
			}
			var before int64
			if s.lastContextUsage != nil {
				before = s.lastContextUsage.TotalTokens
			}
			s.compactionBeforeTokens[itemID] = before
			s.mu.Unlock()
			emit(adapters.SessionEvent{
				Kind:      adapters.EventCompactionStart,
				SessionID: s.SessionID(),
				ItemID:    itemID,
			})
		}
	case "item/completed":
		if itemID, toolName, ok := parseCodexToolItem(payload); ok {
			ev := buildCodexToolEvent(
				adapters.EventToolEnd, s.SessionID(), itemID, toolName, payload, params, s.wasItemStreamed(itemID),
			)
			emit(ev)
			if s.subPoller != nil {
				s.subPoller.observeCollabItem(payload)
			}
			return
		}
		s.emitCodexCompletedFallback(payload, emit)
	case "turn/plan/updated":
		if steps, ok := extractCodexTurnPlan(params); ok {
			s.mu.Lock()
			turnID := strings.TrimSpace(str("turnId"))
			if turnID == "" {
				turnID = s.turnID
			}
			s.mu.Unlock()
			emit(adapters.SessionEvent{
				Kind:      adapters.EventPlan,
				SessionID: s.SessionID(),
				TurnID:    turnID,
				Plan:      steps,
			})
		}
	case "thread/name/updated":
		title := firstCodexString(payload, "threadName", "name", "title")
		if title == "" {
			if th, ok := payload["thread"].(map[string]any); ok {
				title = firstCodexString(th, "name", "title")
			}
		}
		if title != "" {
			s.emitTitleIfChanged(title)
		}
	case "thread/tokenUsage/updated":
		if usage := extractCodexTokenUsage(params); usage != nil {
			cp := *usage
			s.mu.Lock()
			s.lastContextUsage = &cp
			s.mu.Unlock()
			emit(adapters.SessionEvent{
				Kind:      adapters.EventUsage,
				SessionID: s.SessionID(),
				Usage:     usage,
			})
		}
	}
}

func extractCodexTurnPlan(params json.RawMessage) ([]adapters.PlanStep, bool) {
	if strings.TrimSpace(string(params)) == "" {
		return nil, false
	}
	var body struct {
		Plan []struct {
			Step   string `json:"step"`
			Title  string `json:"title"`
			Status string `json:"status"`
		} `json:"plan"`
	}
	if json.Unmarshal(params, &body) != nil || body.Plan == nil {
		return nil, false
	}
	steps := make([]adapters.PlanStep, 0, len(body.Plan))
	for _, entry := range body.Plan {
		label := strings.TrimSpace(entry.Step)
		if label == "" {
			label = strings.TrimSpace(entry.Title)
		}
		if label == "" {
			continue
		}
		steps = append(steps, adapters.PlanStep{
			Content: label,
			Status:  adapters.NormalizePlanStepStatus(entry.Status),
		})
	}
	return steps, true
}

func (s *Session) emitCodexCompletedFallback(payload map[string]any, emit func(adapters.SessionEvent)) {
	item, ok := payload["item"].(map[string]any)
	if !ok {
		return
	}
	typ, _ := item["type"].(string)
	itemID, _ := item["id"].(string)
	if itemID == "" {
		itemID, _ = payload["itemId"].(string)
	}
	switch typ {
	case "agentMessage":
		if s.wasItemStreamed(itemID) {
			return
		}
		if text := extractCodexItemText(item); text != "" {
			emit(adapters.SessionEvent{
				Kind:      adapters.EventTextDelta,
				SessionID: s.SessionID(),
				ItemID:    itemID,
				Delta:     text,
			})
		}
	case "reasoning":
		if s.wasItemStreamed(itemID) {
			return
		}
		if text := extractCodexReasoningText(item); text != "" {
			emit(adapters.SessionEvent{
				Kind:      adapters.EventThinkingDelta,
				SessionID: s.SessionID(),
				ItemID:    itemID,
				Delta:     text,
			})
		}
	case "contextCompaction":
		status, _ := item["status"].(string)
		statusLow := strings.ToLower(strings.TrimSpace(status))
		errMsg := extractCodexErrorMessage(item["error"])
		s.mu.Lock()
		before, hadBefore := s.compactionBeforeTokens[itemID]
		delete(s.compactionBeforeTokens, itemID)
		latest := s.lastContextUsage
		s.mu.Unlock()
		if errMsg != "" || statusLow == "failed" || statusLow == "cancelled" ||
			statusLow == "canceled" || statusLow == "interrupted" || statusLow == "stopped" {
			detail := errMsg
			if detail == "" && statusLow == "failed" {
				detail = "Context compaction failed"
			}
			emit(adapters.SessionEvent{
				Kind:       adapters.EventCompaction,
				SessionID:  s.SessionID(),
				ItemID:     itemID,
				IsError:    true,
				StopReason: statusLow,
				Detail:     detail,
			})
			return
		}
		compUsage := &adapters.TokenUsage{ResetContext: true}
		if latest != nil {
			compUsage.ContextWindow = latest.ContextWindow
			if latest.TotalTokens > 0 && (!hadBefore || before <= 0 || latest.TotalTokens != before) {
				compUsage.TotalTokens = latest.TotalTokens
			}
		}
		emit(adapters.SessionEvent{
			Kind:      adapters.EventCompaction,
			SessionID: s.SessionID(),
			ItemID:    itemID,
			Detail:    adapters.FormatCompactionDetail(before, compUsage.TotalTokens),
			Usage:     compUsage,
		})
	}
}

func buildCodexToolEvent(
	kind adapters.EventKind,
	sessionID, itemID, toolName string,
	payload map[string]any,
	rawParams json.RawMessage,
	alreadyStreamed bool,
) adapters.SessionEvent {
	ev := adapters.SessionEvent{
		Kind:      kind,
		SessionID: sessionID,
		ItemID:    itemID,
		ToolName:  toolName,
	}
	item, ok := payload["item"].(map[string]any)
	if !ok {
		if kind == adapters.EventToolStart {
			ev.RawInput = rawParams
		} else {
			ev.RawOutput = rawParams
		}
		return ev
	}
	typ, _ := item["type"].(string)
	status, _ := item["status"].(string)
	statusLower := strings.ToLower(strings.TrimSpace(status))
	isErr := statusLower == "failed" || statusLower == "declined" || extractCodexErrorMessage(item["error"]) != ""

	switch typ {
	case "commandExecution":
		inMap := map[string]any{}
		if cmd, _ := item["command"].(string); cmd != "" {
			inMap["command"] = cmd
		}
		if cwd, _ := item["cwd"].(string); cwd != "" {
			inMap["cwd"] = cwd
		}
		if len(inMap) > 0 {
			ev.RawInput, _ = json.Marshal(inMap)
		}
		if kind == adapters.EventToolEnd {
			outMap := map[string]any{}
			outText := firstCodexString(item, "aggregatedOutput", "output", "stdout")
			if outText != "" {
				outMap["stdout"] = outText
				if !alreadyStreamed {
					ev.Delta = outText
				}
			}
			if f, ok := item["exitCode"].(float64); ok {
				code := int(f)
				ev.ExitCode = &code
				outMap["exitCode"] = code
				if code != 0 {
					isErr = true
				}
			}
			if errMsg := extractCodexErrorMessage(item["error"]); errMsg != "" {
				outMap["error"] = errMsg
			}
			if len(outMap) > 0 {
				ev.RawOutput, _ = json.Marshal(outMap)
			} else {
				ev.RawOutput, _ = json.Marshal(item)
			}
		}
	case "fileChange":
		filePath, diffPatch, added, removed := extractCodexFileChanges(item)
		ev.FilePath = filePath
		ev.DiffPatch = diffPatch
		ev.Added = added
		ev.Removed = removed
		norm := map[string]any{}
		if filePath != "" {
			norm["file_path"] = filePath
		}
		if diffPatch != "" {
			norm["diff"] = diffPatch
		}
		if len(norm) == 0 {
			norm = item
		}
		encoded, _ := json.Marshal(norm)
		if kind == adapters.EventToolStart {
			ev.RawInput = encoded
		} else {
			ev.RawOutput = encoded
		}
	case "collabAgentToolCall":
		encoded, _ := json.Marshal(item)
		ev.RawInput = encoded
		if kind == adapters.EventToolEnd {
			ev.RawOutput = encoded
		}
	default:
		if rawInVal := firstCodexAny(item, "arguments", "input"); rawInVal != nil {
			ev.RawInput = marshalCodexField(rawInVal)
		} else if kind == adapters.EventToolStart {
			ev.RawInput, _ = json.Marshal(item)
		}
		if kind == adapters.EventToolEnd {
			if rawOutVal := firstCodexAny(item, "result", "output", "error"); rawOutVal != nil {
				ev.RawOutput = marshalCodexField(rawOutVal)
			} else {
				ev.RawOutput, _ = json.Marshal(item)
			}
		}
		ev.FilePath = firstCodexString(item, "file_path", "path")
		if len(ev.RawInput) > 0 {
			if fp, dp, add, rem := adapters.ExtractToolInputDiff(ev.ToolName, ev.FilePath, ev.RawInput); dp != "" {
				if ev.FilePath == "" {
					ev.FilePath = fp
				}
				ev.DiffPatch = dp
				ev.Added = add
				ev.Removed = rem
			}
		}
		if ev.DiffPatch == "" && len(ev.RawOutput) > 0 && !isErr {
			if fp, dp, add, rem := adapters.ExtractToolOutputDiff(ev.FilePath, ev.RawOutput); dp != "" {
				if ev.FilePath == "" {
					ev.FilePath = fp
				}
				ev.DiffPatch = dp
				ev.Added = add
				ev.Removed = rem
			}
		}
	}
	ev.IsError = isErr
	return ev
}

func extractCodexErrorMessage(raw any) string {
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		if msg := firstCodexString(v, "message", "detail", "error"); msg != "" {
			return msg
		}
		if b, err := json.Marshal(v); err == nil && string(b) != "{}" {
			return string(b)
		}
	}
	return ""
}

func extractCodexItemText(item map[string]any) string {
	if t, ok := item["text"].(string); ok && strings.TrimSpace(t) != "" {
		return t
	}
	return joinCodexTextList(item["content"])
}

func extractCodexReasoningText(item map[string]any) string {
	if t, ok := item["text"].(string); ok && strings.TrimSpace(t) != "" {
		return t
	}
	if s := joinCodexTextList(item["summary"]); s != "" {
		return s
	}
	return joinCodexTextList(item["content"])
}

func joinCodexTextList(raw any) string {
	if s, ok := raw.(string); ok {
		return s
	}
	list, ok := raw.([]any)
	if !ok {
		return ""
	}
	var parts []string
	for _, entry := range list {
		if s, ok := entry.(string); ok && s != "" {
			parts = append(parts, s)
			continue
		}
		if m, ok := entry.(map[string]any); ok {
			if t := firstCodexString(m, "text", "summary_text"); t != "" {
				parts = append(parts, t)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

func extractCodexFileChanges(item map[string]any) (filePath, diffPatch string, added, removed int) {
	filePath = firstCodexString(item, "file_path", "path")
	var diffs []string
	if changes, ok := item["changes"].([]any); ok {
		multi := len(changes) > 1
		for _, raw := range changes {
			cm, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			cp := firstCodexString(cm, "path", "file_path")
			if filePath == "" && cp != "" {
				filePath = cp
			}
			if d := firstCodexString(cm, "diff", "patch"); d != "" {
				if multi && cp != "" && !strings.HasPrefix(d, "diff --git ") && !strings.HasPrefix(d, "--- ") {
					d = "--- a/" + cp + "\n+++ b/" + cp + "\n" + d
				}
				diffs = append(diffs, d)
			}
		}
	}
	if len(diffs) == 0 {
		if d := firstCodexString(item, "diff", "patch"); d != "" {
			diffs = append(diffs, d)
		}
	}
	diffPatch = strings.Join(diffs, "\n")
	added, removed = adapters.CountPatchDiffLines(diffPatch)
	return filePath, diffPatch, added, removed
}

func firstCodexString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func firstCodexAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func marshalCodexField(v any) json.RawMessage {
	if s, ok := v.(string); ok {
		trimmed := strings.TrimSpace(s)
		if json.Valid([]byte(trimmed)) {
			return json.RawMessage(trimmed)
		}
	}
	b, _ := json.Marshal(v)
	return b
}

func parseCodexToolItem(payload map[string]any) (itemID, toolName string, isTool bool) {
	topID, _ := payload["itemId"].(string)
	item, ok := payload["item"].(map[string]any)
	if !ok {
		if strings.TrimSpace(topID) == "" {
			return "", "", false
		}
		name, _ := payload["toolName"].(string)
		return strings.TrimSpace(topID), strings.TrimSpace(name), true
	}
	typ, _ := item["type"].(string)
	switch typ {
	case "userMessage", "agentMessage", "reasoning", "plan",
		"enteredReviewMode", "exitedReviewMode", "contextCompaction":
		return "", "", false
	}
	id, _ := item["id"].(string)
	if strings.TrimSpace(id) == "" {
		id = topID
	}
	switch typ {
	case "commandExecution":
		toolName = "shell"
	case "fileChange":
		toolName = "file_change"
	case "mcpToolCall":
		srv := strings.TrimSpace(firstCodexString(item, "server", "serverName", "server_name"))
		tl := strings.TrimSpace(firstCodexString(item, "tool", "name"))
		switch {
		case strings.HasPrefix(strings.ToLower(tl), "mcp__") || strings.HasPrefix(strings.ToLower(tl), "mcp:"):
			toolName = tl
		case srv != "" && tl != "":
			toolName = "mcp__" + srv + "__" + tl
		case tl != "":
			toolName = "mcp:" + tl
		default:
			toolName = "mcp_tool"
		}
	case "webSearch":
		toolName = "web_search"
	case "collabAgentToolCall":
		toolName = codexCollabToolName(item)
	default:
		toolName = strings.TrimSpace(typ)
	}
	return strings.TrimSpace(id), strings.TrimSpace(toolName), true
}

func codexCollabToolName(item map[string]any) string {
	switch strings.ToLower(strings.TrimSpace(firstCodexString(item, "tool"))) {
	case "closeagent", "close_agent":
		return "close_agent"
	case "interruptagent", "interrupt_agent":
		return "interrupt_agent"
	case "listagents", "list_agents":
		return "list_agents"
	case "wait", "waitagent", "wait_agent":
		return "wait_agent"
	case "sendinput", "send_input", "sendmessage", "send_message", "followuptask", "followup_task":
		return "send_input"
	case "resumeagent", "resume_agent":
		return "resume_agent"
	default:
		return "subagent"
	}
}

func parseCodexCompactionItem(payload map[string]any) (string, bool) {
	item, ok := payload["item"].(map[string]any)
	if !ok {
		return "", false
	}
	typ, _ := item["type"].(string)
	if typ != "contextCompaction" {
		return "", false
	}
	id, _ := item["id"].(string)
	if strings.TrimSpace(id) == "" {
		id, _ = payload["itemId"].(string)
	}
	return strings.TrimSpace(id), true
}

type codexTokenCounts struct {
	InputTokens           int64 `json:"inputTokens"`
	InputTokensSnake      int64 `json:"input_tokens"`
	OutputTokens          int64 `json:"outputTokens"`
	OutputTokensSnake     int64 `json:"output_tokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CachedInputSnake      int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	CacheWriteInputSnake  int64 `json:"cache_write_input_tokens"`
	TotalTokens           int64 `json:"totalTokens"`
	TotalTokensSnake      int64 `json:"total_tokens"`
}

func extractCodexTokenUsage(params json.RawMessage) *adapters.TokenUsage {
	var msg struct {
		TokenUsage struct {
			Last               codexTokenCounts `json:"last"`
			Total              codexTokenCounts `json:"total"`
			ModelContextWindow int64            `json:"modelContextWindow"`
			ModelContextSnake  int64            `json:"model_context_window"`
		} `json:"tokenUsage"`
	}
	if err := json.Unmarshal(params, &msg); err != nil {
		return nil
	}
	last := msg.TokenUsage.Last
	rawIn := max(last.InputTokens, last.InputTokensSnake)
	out := max(last.OutputTokens, last.OutputTokensSnake)
	cached := max(last.CachedInputTokens, last.CachedInputSnake)
	cacheWrite := max(last.CacheWriteInputTokens, last.CacheWriteInputSnake)
	uncachedIn := max(rawIn-cached-cacheWrite, 0)
	total := max(last.TotalTokens, last.TotalTokensSnake)
	if total <= 0 {
		total = uncachedIn + cached + cacheWrite + out
	}

	tot := msg.TokenUsage.Total
	totRawIn := max(tot.InputTokens, tot.InputTokensSnake)
	totOut := max(tot.OutputTokens, tot.OutputTokensSnake)
	totCached := max(tot.CachedInputTokens, tot.CachedInputSnake)
	totCacheWrite := max(tot.CacheWriteInputTokens, tot.CacheWriteInputSnake)
	totUncachedIn := max(totRawIn-totCached-totCacheWrite, 0)

	win := max(msg.TokenUsage.ModelContextWindow, msg.TokenUsage.ModelContextSnake)
	if total <= 0 && win <= 0 && totRawIn <= 0 && totOut <= 0 && totCached <= 0 && totCacheWrite <= 0 {
		return nil
	}
	return &adapters.TokenUsage{
		InputTokens:             uncachedIn,
		OutputTokens:            out,
		CacheReadTokens:         cached,
		CacheWriteTokens:        cacheWrite,
		TotalTokens:             total,
		ContextWindow:           win,
		SessionInputTokens:      totUncachedIn,
		SessionCacheReadTokens:  totCached,
		SessionCacheWriteTokens: totCacheWrite,
		SessionOutputTokens:     totOut,
	}
}

func declineServerRequest(method, defaultErrMsg string) (any, *jsonlrpc.RPCError) {
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
		return map[string]any{"decision": "decline"}, nil
	case "mcpServer/elicitation/request":
		return map[string]any{"action": "decline", "content": nil}, nil
	default:
		return nil, &jsonlrpc.RPCError{Code: CodeDeclined, Message: defaultErrMsg}
	}
}

func (s *Session) handleServerRequest(
	ctx context.Context,
	id json.RawMessage,
	method string,
	params json.RawMessage,
) (any, *jsonlrpc.RPCError) {
	if s.cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		return declineServerRequest(method, "blocked in read-only session")
	}
	if s.cfg.OnInboundRequest != nil {
		requiresHuman := method == "item/tool/requestUserInput" || method == "mcpServer/elicitation/request"
		dec, err := s.cfg.OnInboundRequest(ctx, adapters.InboundRequest{
			RequestID:               strings.TrimSpace(string(id)),
			Kind:                    "codex_server_request",
			Method:                  method,
			RequiresUserInteraction: requiresHuman,
			Payload:                 params,
		})
		if err != nil {
			return nil, &jsonlrpc.RPCError{Code: CodeDeclined, Message: err.Error()}
		}
		switch method {
		case "item/commandExecution/requestApproval", "item/fileChange/requestApproval":
			if dec.Allow {
				return map[string]any{"decision": "accept"}, nil
			}
			return map[string]any{"decision": "decline"}, nil
		case "mcpServer/elicitation/request":
			if dec.Allow && !dec.Cancel {
				content := dec.FormResponse
				if content == nil {
					content = map[string]any{}
				}
				return map[string]any{"action": "accept", "content": content}, nil
			}
			if dec.Cancel {
				return map[string]any{"action": "cancel", "content": nil}, nil
			}
			return map[string]any{"action": "decline", "content": nil}, nil
		case "item/tool/requestUserInput":
			if dec.Allow && !dec.Cancel {
				return formatCodexUserInputResponse(dec.FormResponse), nil
			}
			return nil, &jsonlrpc.RPCError{Code: CodeDeclined, Message: "user declined input request"}
		}
	}
	return declineServerRequest(method, "unsupported server request: "+method)
}

func formatCodexUserInputResponse(formResp map[string]any) map[string]any {
	src := formResp
	fromNested := false
	if rawAnswers, ok := formResp["answers"].(map[string]any); ok {
		src = rawAnswers
		fromNested = true
	}
	wrapped := make(map[string]any, len(src))
	for qid, val := range src {
		if qid == "answers" && !fromNested {
			continue
		}
		if existing, ok := val.(map[string]any); ok {
			if _, hasInner := existing["answers"]; hasInner {
				wrapped[qid] = existing
				continue
			}
		}
		wrapped[qid] = map[string]any{"answers": codexAnswerStrings(val)}
	}
	return map[string]any{"answers": wrapped}
}

func codexAnswerStrings(v any) []string {
	switch x := v.(type) {
	case nil:
		return []string{}
	case string:
		if strings.TrimSpace(x) == "" {
			return []string{}
		}
		return []string{x}
	case []string:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if strings.TrimSpace(item) != "" {
				out = append(out, item)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if item == nil {
				continue
			}
			s := strings.TrimSpace(fmt.Sprint(item))
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return []string{fmt.Sprint(x)}
	}
}

func buildCodexInput(req adapters.PromptRequest, wslDistro string) []map[string]any {
	return buildCodexInputWithSkills(req, wslDistro, nil)
}

func buildCodexInputWithSkills(
	req adapters.PromptRequest,
	wslDistro string,
	skills map[string]codexSkillRef,
) []map[string]any {
	var items []map[string]any
	for _, p := range req.Parts {
		if p.Type == "image" && p.FilePath != "" {
			items = append(items, map[string]any{
				"type": "localImage",
				"path": wspath.ToWSLGuestPath(p.FilePath, wslDistro),
			})
		} else if p.Text != "" {
			items = append(items, map[string]any{"type": "text", "text": p.Text})
		}
	}
	text, matchedSkills := rewriteCodexSkillTokens(req.Text, skills)
	if text != "" {
		items = append(items, map[string]any{"type": "text", "text": text})
	}
	for _, ref := range matchedSkills {
		items = append(items, map[string]any{
			"type": "skill",
			"name": ref.Name,
			"path": ref.Path,
		})
	}
	return items
}

func rewriteCodexSkillTokens(text string, skills map[string]codexSkillRef) (string, []codexSkillRef) {
	if text == "" || len(skills) == 0 {
		return text, nil
	}
	seenSkill := make(map[string]bool)
	var matched []codexSkillRef
	var b strings.Builder
	rewrote := false
	lastCopy := 0

	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if unicode.IsSpace(r) {
			i += size
			continue
		}
		tokStart := i
		for i < len(text) {
			tr, tsize := utf8.DecodeRuneInString(text[i:])
			if unicode.IsSpace(tr) {
				break
			}
			i += tsize
		}
		tok := text[tokStart:i]
		if len(tok) <= 1 || (tok[0] != '/' && tok[0] != '$') {
			continue
		}
		body := strings.TrimRight(tok[1:], ".,;:!?)]}\"，。；：！？、）］】”’")
		if body == "" || (tok[0] == '/' && strings.ContainsRune(body, '/')) {
			continue
		}
		key := strings.ToLower(body)
		ref, ok := skills[key]
		if !ok {
			continue
		}
		if !seenSkill[key] {
			seenSkill[key] = true
			matched = append(matched, ref)
		}
		if tok[0] == '/' {
			if !rewrote {
				b.Grow(len(text))
				rewrote = true
			}
			suffix := tok[1+len(body):]
			b.WriteString(text[lastCopy:tokStart])
			b.WriteByte('$')
			b.WriteString(ref.Name)
			b.WriteString(suffix)
			lastCopy = i
		}
	}
	if rewrote {
		b.WriteString(text[lastCopy:])
		text = b.String()
	}
	return text, matched
}
