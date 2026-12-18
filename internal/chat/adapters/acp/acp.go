package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/internal/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	// CodeAuthRequired is the standard ACP authentication-required error code.
	CodeAuthRequired = -32000
	// CodeMethodNotFound is returned for any disallowed fs/*, terminal/*, or unknown method.
	CodeMethodNotFound = -32601
)

// ACP adapter sentinel errors.
var (
	ErrUnknownAgent        = errors.New("acp: unknown ACP agent spec")
	ErrAuthRequired        = errors.New("acp: authentication required")
	ErrIncompatibleServer  = errors.New("acp: incompatible ACP server")
	ErrToolFreeViolation   = errors.New("acp: agent attempted tool work in tool-free mode")
	ErrReadOnlyUnsupported = errors.New("acp: look-around read-only mode is not supported by ACP")
)

// IsToolWorkUpdate reports whether an ACP sessionUpdate kind initiates or
// updates a tool call (used to hard-kill tool-free runs immediately).
func IsToolWorkUpdate(sessionUpdate string) bool {
	return sessionUpdate == "tool_call" || sessionUpdate == "tool_call_update"
}

// Adapter implements adapters.Adapter for any ACP CLI in the declarative registry.
type Adapter struct {
	Agent   string
	Command string
}

// Spec resolves this adapter's LaunchSpec from the declarative registry.
func (a *Adapter) Spec() (LaunchSpec, error) {
	agent := strings.TrimSpace(a.Agent)
	if agent == "" {
		agent = "antigravity"
	}
	spec, ok := LookupSpec(agent)
	if !ok {
		return LaunchSpec{}, fmt.Errorf("%w: %s", ErrUnknownAgent, agent)
	}
	if strings.TrimSpace(a.Command) != "" {
		spec.Command = strings.TrimSpace(a.Command)
	}
	return spec, nil
}

// Descriptor returns the ACP adapter's protocol tier and capability matrix.
func (a *Adapter) Descriptor() rpcv1.AgentDescriptor {
	spec, err := a.Spec()
	provider := a.Agent
	tier := rpcv1.ProtocolTierACPv1
	if err == nil {
		provider = spec.Agent
	}
	if provider == "" {
		provider = "antigravity"
	}
	return rpcv1.AgentDescriptor{
		AdapterID:           "acp:" + provider,
		Provider:            provider,
		ProtocolTier:        tier,
		ProtocolVersion:     "1",
		SupportsSessionLoad: true,
		PermissionModes: []string{
			string(adapters.PermissionAsk),
			string(adapters.PermissionAcceptEdits),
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
			Checkpoint:       false,
			MidTurnSteer:     spec.PromptSteers,
			PlanMode:         false,
			RewindMode:       false,
			ReadOnlyGate:     false,
			ToolFreeMode:     true,
			MCPInjection:     !spec.BotToolsUnsupported,
		},
	}
}

// Session manages one live ACP JSON-RPC 2.0 connection and session.
type Session struct {
	spec        LaunchSpec
	peer        *jsonlrpc.Peer
	proc        *procutil.JobProcess
	cfg         adapters.SessionConfig
	toolFree    bool
	tempDir     string
	releaseInst func()
	closing     atomic.Bool
	lostOnce    sync.Once
	permMu      sync.Mutex
	mu          sync.Mutex
	sessionID   string
	mode        adapters.PermissionMode
	closedOnce  sync.Once
}

// BuildLaunchArgs constructs the CLI argv for spec and cfg.
func BuildLaunchArgs(spec LaunchSpec, cfg adapters.SessionConfig) []string {
	fullAccess := cfg.PermissionMode == adapters.PermissionFullAccess && cfg.ReadOnlyMode != adapters.ReadOnlyToolFree
	args := make([]string, 0, len(cfg.PrefixArgs)+len(spec.BaseArgs)+len(cfg.ExtraArgs)+8)
	args = append(args, cfg.PrefixArgs...)
	insertedFullAccess := false
	for _, baseArg := range spec.BaseArgs {
		if fullAccess && !insertedFullAccess && spec.FullAccessFlag != "" &&
			spec.FullAccessBeforeArg != "" && baseArg == spec.FullAccessBeforeArg {
			args = append(args, spec.FullAccessFlag)
			insertedFullAccess = true
		}
		args = append(args, baseArg)
	}
	if fullAccess && !insertedFullAccess && spec.FullAccessFlag != "" {
		args = append(args, spec.FullAccessFlag)
	}
	if spec.LaunchesWithModel && strings.TrimSpace(cfg.Model) != "" {
		args = append(args, "--model", strings.TrimSpace(cfg.Model))
	}
	if spec.AddDirFlag != "" {
		for _, d := range cfg.AdditionalDirs {
			if strings.TrimSpace(d) != "" {
				args = append(args, spec.AddDirFlag, d)
			}
		}
	}
	if spec.Agent == "antigravity" {
		args = append(args, AntigravitySessionStoreArgs(cfg.AccountHome, cfg.AppDataDir)...)
	}
	args = append(args, cfg.ExtraArgs...)
	return args
}

// BuildLaunchEnv computes the environment overlay (spec defaults, AccountHomeEnv,
// and caller overrides) and environment variables to delete (spec.ScrubEnv plus caller deletions).
func BuildLaunchEnv(spec LaunchSpec, cfg adapters.SessionConfig) (map[string]string, []string) {
	env := make(map[string]string, len(spec.Env)+len(cfg.Env)+1)
	for k, v := range spec.Env {
		env[k] = v
	}
	if spec.AccountHomeEnv != "" && strings.TrimSpace(cfg.AccountHome) != "" {
		env[spec.AccountHomeEnv] = strings.TrimSpace(cfg.AccountHome)
	}
	for k, v := range cfg.Env {
		env[k] = v
	}
	envToDelete := make([]string, 0, len(spec.ScrubEnv)+len(cfg.EnvToDelete))
	envToDelete = append(envToDelete, spec.ScrubEnv...)
	envToDelete = append(envToDelete, cfg.EnvToDelete...)
	return env, envToDelete
}

// ShouldDeliverInstructionsOnLaunch reports whether standing instructions should
// be prepared for this launch, honoring ToolFree isolation and EachStart on resume.
func ShouldDeliverInstructionsOnLaunch(spec LaunchSpec, cfg adapters.SessionConfig) bool {
	if cfg.ReadOnlyMode == adapters.ReadOnlyToolFree || strings.TrimSpace(cfg.Instructions) == "" {
		return false
	}
	return strings.TrimSpace(cfg.SessionID) == "" || spec.Instructions.EachStart
}

// Initialize runs the ACP initialize handshake, strictly disabling client fs and terminal RPCs.
func Initialize(ctx context.Context, peer *jsonlrpc.Peer, spec LaunchSpec) (map[string]any, error) {
	caps := map[string]any{
		"fs": map[string]any{
			"readTextFile":  false,
			"writeTextFile": false,
		},
		"terminal": false,
	}
	for k, v := range spec.ClientCapabilities {
		caps[k] = v
	}
	var resp map[string]any
	err := peer.Call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": caps,
		"clientInfo": map[string]any{
			"name":    "neowarp",
			"version": "0.0.0",
		},
	}, &resp)
	if err != nil {
		return nil, classifyACPError(err)
	}
	if spec.Agent == "antigravity" && !IsCompatibleAntigravityServer(resp) {
		return nil, fmt.Errorf("%w: antigravity server below %s or mismatched identity",
			ErrIncompatibleServer, AntigravityMinVersion)
	}
	return resp, nil
}

// Open spawns an ACP CLI child process, negotiates initialize, and opens or resumes a session.
func (a *Adapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	if cfg.ReadOnlyMode == adapters.ReadOnlyLookAround {
		return nil, ErrReadOnlyUnsupported
	}
	spec, err := a.Spec()
	if err != nil {
		return nil, err
	}
	cmdName := strings.TrimSpace(cfg.Command)
	if cmdName == "" {
		cmdName = spec.Command
	}

	toolFree := cfg.ReadOnlyMode == adapters.ReadOnlyToolFree
	var (
		tempDir    string
		instLaunch *InstructionLaunch
		piped      *procspawn.PipedProcess
		committed  bool
	)
	defer func() {
		if committed {
			return
		}
		if piped != nil {
			_ = piped.Close()
		}
		if instLaunch != nil && instLaunch.Release != nil {
			instLaunch.Release()
		}
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	}()

	sessionCWD := cfg.CWD
	if toolFree {
		tempDir, err = cleanTempSubdir("neowarp-acp-toolfree-*")
		if err != nil {
			return nil, err
		}
		sessionCWD = tempDir
		cfg.PermissionMode = adapters.PermissionAsk
		cfg.CWD = tempDir
	}

	env, envToDelete := BuildLaunchEnv(spec, cfg)

	if ShouldDeliverInstructionsOnLaunch(spec, cfg) {
		instLaunch, err = PrepareInstructionLaunch(spec, "", sessionCWD, cfg.Instructions, env)
		if err != nil {
			return nil, err
		}
		for k, v := range instLaunch.Env {
			env[k] = v
		}
	}

	fullEnv := procspawn.OverlayEnv(os.Environ(), env, envToDelete, runtime.GOOS == "windows")
	processDir := sessionCWD
	if spec.Agent == "antigravity" {
		processDir = ResolveAntigravityProcessCwd(sessionCWD, fullEnv, runtime.GOOS)
	}

	launchArgs := BuildLaunchArgs(spec, cfg)
	if instLaunch != nil && len(instLaunch.Args) > 0 {
		launchArgs = append(launchArgs, instLaunch.Args...)
	}

	piped, err = procspawn.StartPiped(ctx, procspawn.LaunchSpec{
		Program:     cmdName,
		Args:        launchArgs,
		Dir:         processDir,
		EnvOverlay:  env,
		EnvToDelete: envToDelete,
	})
	if err != nil {
		return nil, err
	}

	sess, err := OpenWithStream(ctx, piped.Stdout, piped.Stdin, piped.Process, spec, cfg, tempDir)
	if err != nil {
		return nil, err
	}
	if instLaunch != nil {
		if spec.Instructions.Strategy == InstructionAroundSessionOpen && instLaunch.Release != nil {
			instLaunch.Release()
		} else {
			sess.releaseInst = instLaunch.Release
		}
	}
	committed = true
	return sess, nil
}

// OpenWithStream attaches an ACP Session to an open JSON-RPC 2.0 pipe pair.
func OpenWithStream(
	ctx context.Context,
	r io.Reader,
	w io.WriteCloser,
	proc *procutil.JobProcess,
	spec LaunchSpec,
	cfg adapters.SessionConfig,
	tempDir string,
) (*Session, error) {
	if cfg.ReadOnlyMode == adapters.ReadOnlyLookAround {
		return nil, ErrReadOnlyUnsupported
	}
	toolFree := cfg.ReadOnlyMode == adapters.ReadOnlyToolFree
	mode := cfg.PermissionMode
	if toolFree || mode == "" {
		mode = adapters.PermissionAsk
	}
	s := &Session{
		spec:     spec,
		proc:     proc,
		cfg:      cfg,
		toolFree: toolFree,
		tempDir:  tempDir,
		mode:     mode,
	}
	s.peer = jsonlrpc.NewPeerPaused(r, w, jsonlrpc.StreamCloser(r, w), jsonlrpc.Config{
		OnNotification: s.handleNotification,
		OnRequest:      s.handleClientRequest,
		OnClose:        s.onPeerClose,
		OnCallTimeout: func(id int64, _ string) {
			_ = s.peer.Notify("$/cancel_request", map[string]any{"requestId": id})
		},
	})
	s.peer.Start()

	initResp, err := Initialize(ctx, s.peer, spec)
	if err != nil {
		s.closing.Store(true)
		_ = s.peer.Close()
		return nil, err
	}

	if err := s.openOrResumeSession(ctx, initResp); err != nil {
		s.closing.Store(true)
		_ = s.peer.Close()
		return nil, err
	}
	return s, nil
}

func acpNameValuePairs(m map[string]string) []map[string]string {
	if len(m) == 0 {
		return []map[string]string{}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, map[string]string{"name": k, "value": m[k]})
	}
	return out
}

func (s *Session) openOrResumeSession(ctx context.Context, initResp map[string]any) error {
	mcpServers := []map[string]any{}
	if !s.toolFree && !s.spec.BotToolsUnsupported {
		for _, m := range s.cfg.MCPServers {
			if strings.TrimSpace(m.Name) == "" {
				continue
			}
			entry := map[string]any{"name": m.Name}
			if m.URL != "" {
				entry["url"] = m.URL
				entry["type"] = "http"
				entry["headers"] = acpNameValuePairs(m.Headers)
			} else if m.Command != "" {
				entry["command"] = m.Command
				args := make([]string, len(m.Args))
				copy(args, m.Args)
				entry["args"] = args
				entry["env"] = acpNameValuePairs(m.Env)
			}
			mcpServers = append(mcpServers, entry)
		}
	}

	var method string
	params := map[string]any{
		"cwd":        s.cfg.CWD,
		"mcpServers": mcpServers,
	}
	if s.cfg.SessionID != "" {
		params["sessionId"] = s.cfg.SessionID
		if s.spec.SupportsResumeMethod {
			method = "session/resume"
		} else {
			method = "session/load"
		}
	} else {
		method = "session/new"
		if !s.toolFree && strings.TrimSpace(s.cfg.Instructions) != "" && s.spec.Instructions.Strategy == InstructionSessionMeta {
			meta, merr := BuildSessionMetaForInstructions(s.spec, initResp, s.cfg.Instructions)
			if merr != nil {
				return merr
			}
			if len(meta) > 0 {
				params["_meta"] = meta
			}
		}
	}

	var resp struct {
		SessionID string `json:"sessionId"`
	}
	if err := s.peer.Call(ctx, method, params, &resp); err != nil {
		return classifyACPError(err)
	}
	s.mu.Lock()
	if resp.SessionID != "" {
		s.sessionID = resp.SessionID
	} else {
		s.sessionID = s.cfg.SessionID
	}
	s.mu.Unlock()

	if s.cfg.Model != "" {
		_ = s.SetModel(ctx, s.cfg.Model, s.cfg.Effort)
	}
	if modeVal, ok := s.spec.PermissionValues[s.mode]; ok && modeVal != "" &&
		!(s.mode == adapters.PermissionFullAccess && s.spec.FullAccessFlag != "") {
		_ = s.peer.Call(ctx, "session/set_mode", map[string]any{
			"sessionId": s.SessionID(),
			"modeId":    modeVal,
		}, nil)
	}
	return nil
}

// Authenticate invokes ACP authenticate with the chosen method ID.
func (s *Session) Authenticate(ctx context.Context, methodID string) error {
	return classifyACPError(s.peer.Call(ctx, "authenticate", map[string]any{"methodId": methodID}, nil))
}

// SessionID returns the active ACP sessionId.
func (s *Session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// Send dispatches an ACP session/prompt (escaping injected context parts for agy).
func (s *Session) Send(ctx context.Context, req adapters.PromptRequest) error {
	blocks := make([]map[string]any, 0, len(req.Parts)+1)
	for _, p := range req.Parts {
		if p.Type == "image" && p.Data != "" {
			blocks = append(blocks, map[string]any{
				"type":     "image",
				"mimeType": p.MIMEType,
				"data":     p.Data,
			})
		} else if p.Text != "" {
			txt := p.Text
			if s.spec.Agent == "antigravity" {
				txt = EscapeAntigravityContextCommands(txt)
			}
			blocks = append(blocks, map[string]any{"type": "text", "text": txt})
		}
	}
	if req.Text != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": req.Text})
	}
	sessID := s.SessionID()
	if s.cfg.OnEvent != nil {
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventTurnStarted,
			SessionID: sessID,
		})
	}
	var resp struct {
		StopReason string `json:"stopReason"`
	}
	err := s.peer.Call(ctx, "session/prompt", map[string]any{
		"sessionId": sessID,
		"prompt":    blocks,
	}, &resp)
	if err != nil {
		if s.spec.Agent == "antigravity" && IsAntigravitySessionLost(err.Error(), sessID) {
			s.emitSessionLost(err.Error())
		}
		return classifyACPError(err)
	}
	if s.cfg.OnEvent != nil {
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:       adapters.EventTurnCompleted,
			SessionID:  s.SessionID(),
			StopReason: resp.StopReason,
		})
	}
	return nil
}

// Interrupt sends ACP session/cancel for the active session.
func (s *Session) Interrupt(_ context.Context) error {
	return s.peer.Notify("session/cancel", map[string]any{"sessionId": s.SessionID()})
}

// SetModel updates the ACP session model via session/set_model.
func (s *Session) SetModel(ctx context.Context, model, _ string) error {
	if strings.TrimSpace(model) == "" {
		return nil
	}
	return classifyACPError(s.peer.Call(ctx, "session/set_model", map[string]any{
		"sessionId": s.SessionID(),
		"modelId":   model,
	}, nil))
}

// SetPermissionMode updates the ACP session mode when mapped by the LaunchSpec.
func (s *Session) SetPermissionMode(ctx context.Context, mode adapters.PermissionMode) error {
	if s.toolFree {
		return errors.New("acp: cannot widen permission mode in tool-free run")
	}
	s.permMu.Lock()
	defer s.permMu.Unlock()
	if val, ok := s.spec.PermissionValues[mode]; ok && val != "" {
		if err := s.peer.Call(ctx, "session/set_mode", map[string]any{
			"sessionId": s.SessionID(),
			"modeId":    val,
		}, nil); err != nil {
			return classifyACPError(err)
		}
	}
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
	return nil
}

// Close closes the ACP peer, terminates the child process tree, and removes any temp directory.
func (s *Session) Close(_ context.Context) error {
	s.closing.Store(true)
	var err error
	s.closedOnce.Do(func() {
		err = s.peer.Close()
		procspawn.StopProcess(s.proc)
		if s.releaseInst != nil {
			s.releaseInst()
		}
		if s.tempDir != "" {
			_ = os.RemoveAll(s.tempDir)
		}
	})
	return err
}

func (s *Session) emitSessionLost(detail string) {
	if s.cfg.OnEvent == nil {
		return
	}
	s.lostOnce.Do(func() {
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventSessionLost,
			SessionID: s.SessionID(),
			Detail:    detail,
		})
	})
}

func (s *Session) onPeerClose(err error) {
	if !s.closing.Load() {
		detail := "acp stream closed unexpectedly"
		if err != nil {
			detail = err.Error()
		}
		s.emitSessionLost(detail)
	}
}

func (s *Session) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var payload struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			SessionUpdate string          `json:"sessionUpdate"`
			ToolCallID    string          `json:"toolCallId"`
			Title         string          `json:"title"`
			Kind          string          `json:"kind"`
			RawInput      json.RawMessage `json:"rawInput"`
			RawOutput     json.RawMessage `json:"rawOutput"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Usage *struct {
				InputTokens  int64 `json:"inputTokens"`
				OutputTokens int64 `json:"outputTokens"`
				TotalTokens  int64 `json:"totalTokens"`
			} `json:"usage"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &payload); err != nil {
		return
	}
	u := payload.Update

	if s.toolFree && IsToolWorkUpdate(u.SessionUpdate) {
		if s.cfg.OnEvent != nil {
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:      adapters.EventError,
				SessionID: s.SessionID(),
				Detail:    ErrToolFreeViolation.Error(),
				IsError:   true,
			})
		}
		go func() { _ = s.Close(context.Background()) }()
		return
	}

	if s.cfg.OnEvent == nil {
		return
	}
	switch u.SessionUpdate {
	case "agent_message_chunk":
		if u.Content.Text != "" {
			if s.spec.Agent == "antigravity" && IsAntigravitySessionLost(u.Content.Text, s.SessionID()) {
				s.emitSessionLost(u.Content.Text)
				return
			}
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:      adapters.EventTextDelta,
				SessionID: s.SessionID(),
				Delta:     u.Content.Text,
			})
		}
	case "agent_thought_chunk":
		if u.Content.Text != "" {
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:      adapters.EventThinkingDelta,
				SessionID: s.SessionID(),
				Delta:     u.Content.Text,
			})
		}
	case "tool_call", "tool_call_update":
		rawIn, rawOut := u.RawInput, u.RawOutput
		if s.spec.Agent == "antigravity" {
			rawIn, rawOut = NormalizeAntigravityToolUpdate(rawIn, rawOut)
		}
		evKind := adapters.EventToolStart
		if u.SessionUpdate == "tool_call_update" {
			evKind = adapters.EventToolUpdate
		}
		toolName := u.Title
		if s.spec.Agent == "antigravity" && u.Kind == "execute" {
			toolName = "execute"
		}
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      evKind,
			SessionID: s.SessionID(),
			ItemID:    u.ToolCallID,
			ToolName:  toolName,
			RawInput:  rawIn,
			RawOutput: rawOut,
		})
	case "usage_update":
		if u.Usage != nil {
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:      adapters.EventUsage,
				SessionID: s.SessionID(),
				Usage: &adapters.TokenUsage{
					InputTokens:  u.Usage.InputTokens,
					OutputTokens: u.Usage.OutputTokens,
					TotalTokens:  u.Usage.TotalTokens,
				},
			})
		}
	}
}

func (s *Session) handleClientRequest(
	ctx context.Context,
	id json.RawMessage,
	method string,
	params json.RawMessage,
) (any, *jsonlrpc.RPCError) {
	if strings.HasPrefix(method, "fs/") || strings.HasPrefix(method, "terminal/") {
		return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "disabled client capability: " + method}
	}
	if s.toolFree {
		if method == "session/request_permission" {
			return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
		}
		return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: method + " is unavailable in tool-free mode"}
	}

	switch method {
	case "session/request_permission":
		return s.handlePermissionRequest(ctx, id, params)
	case "elicitation/create":
		return s.handleElicitationRequest(ctx, id, params)
	default:
		return nil, &jsonlrpc.RPCError{Code: CodeMethodNotFound, Message: "method not found: " + method}
	}
}

func (s *Session) handlePermissionRequest(
	ctx context.Context,
	id json.RawMessage,
	params json.RawMessage,
) (any, *jsonlrpc.RPCError) {
	warning := ""
	if s.spec.Agent == "antigravity" {
		warning = ExtractSecurityWarning(params)
	}
	s.mu.Lock()
	mode := s.mode
	s.mu.Unlock()

	if mode == adapters.PermissionFullAccess && s.spec.FullAccessAnswersReqs && warning == "" {
		if optID := pickAllowOnceOption(params); optID != "" {
			return map[string]any{
				"outcome": map[string]any{"outcome": "selected", "optionId": optID},
			}, nil
		}
	}
	if s.cfg.OnInboundRequest == nil {
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	dec, err := s.cfg.OnInboundRequest(ctx, adapters.InboundRequest{
		RequestID:               strings.TrimSpace(string(id)),
		Kind:                    "permission",
		Method:                  "session/request_permission",
		RequiresUserInteraction: warning != "",
		SecurityWarning:         warning,
		Payload:                 params,
	})
	if err != nil || !dec.Allow || dec.Cancel {
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	optID := dec.OptionID
	if optID == "" {
		optID = pickAllowOnceOption(params)
	}
	if optID == "" {
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	}
	return map[string]any{
		"outcome": map[string]any{"outcome": "selected", "optionId": optID},
	}, nil
}

func (s *Session) handleElicitationRequest(
	ctx context.Context,
	id json.RawMessage,
	params json.RawMessage,
) (any, *jsonlrpc.RPCError) {
	if s.cfg.OnInboundRequest == nil {
		return map[string]any{"action": "decline"}, nil
	}
	dec, err := s.cfg.OnInboundRequest(ctx, adapters.InboundRequest{
		RequestID:               strings.TrimSpace(string(id)),
		Kind:                    "elicitation",
		Method:                  "elicitation/create",
		RequiresUserInteraction: true,
		Payload:                 params,
	})
	if err != nil || !dec.Allow || dec.Cancel {
		return map[string]any{"action": "decline"}, nil
	}
	return map[string]any{"action": "accept", "content": dec.FormResponse}, nil
}

func pickAllowOnceOption(params json.RawMessage) string {
	var req struct {
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(params, &req); err != nil {
		return ""
	}
	for _, opt := range req.Options {
		if opt.Kind == "allow_once" && opt.OptionID != "" {
			return opt.OptionID
		}
	}
	for _, opt := range req.Options {
		if strings.HasPrefix(opt.Kind, "allow") && opt.OptionID != "" {
			return opt.OptionID
		}
	}
	return ""
}

func classifyACPError(err error) error {
	var rpcErr *jsonlrpc.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == CodeAuthRequired {
		return fmt.Errorf("%w: %s", ErrAuthRequired, rpcErr.Message)
	}
	return err
}
