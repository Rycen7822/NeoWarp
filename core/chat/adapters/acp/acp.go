package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/platform/buildinfo"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	// CodeAuthRequired is the standard ACP authentication-required error code.
	CodeAuthRequired = -32000
	// CodeMethodNotFound is returned for any disallowed fs/*, terminal/*, or unknown method.
	CodeMethodNotFound = -32601
)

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

type Adapter struct {
	Agent   string
	Command string
}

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
			ToolFreeMode:     !spec.ToolFreeUnsupported,
			MCPInjection:     !spec.BotToolsUnsupported,
		},
	}
}

type acpTurnTracker struct {
	hadSuccess          bool
	successReason       string
	sawContextUpdate    bool
	sawStepUsage        bool
	hadTools            bool
	isManualCompact     bool
	explicitCompacting  bool
	autoCompacting      bool
	sawCompactionEnd    bool
	preCompactTokens    int64
	lastContextTokens   int64
	pendingToolTokens   int64
	lastStreamMessageID string
	countedToolIDs      map[string]bool
}

func (t acpTurnTracker) isCompacting() bool {
	return t.isManualCompact || t.explicitCompacting || t.autoCompacting
}

type agyPendingUsageHint struct {
	pending bool
	used    *int64
	size    int64
}

type Session struct {
	spec               LaunchSpec
	peer               *jsonlrpc.Peer
	proc               *procutil.JobProcess
	cfg                adapters.SessionConfig
	toolFree           bool
	tempDir            string
	releaseInst        func()
	loss               adapters.LossGuard
	loading            atomic.Bool
	replayMu           sync.Mutex
	replay             *acpReplayCollector
	permMu             sync.Mutex
	agyDrainMu         sync.Mutex
	mu                 sync.Mutex
	sessionID          string
	mode               adapters.PermissionMode
	model              string
	effort             string
	thoughtConfigID    string
	currentWireModel   string
	contextWindow      int64
	instructionsTokens int64
	lastContextTokens  int64
	everSawUsageUpdate bool
	rawModels          []RawModelEntry
	liveModels         []catalog.ModelInfo
	commands           []adapters.SlashCommand
	toolCalls          map[string]*acpToolCache
	inFlightPrompts    int
	turn               acpTurnTracker
	agyUsage           *agyTranscriptUsageTracker
	agyDrainCh         chan struct{}
	agyPendingHint     agyPendingUsageHint
	agyPollCancel      context.CancelFunc
	agyPollDone        chan struct{}
	subTail            *acpSubagentTailer
	titles             adapters.TitleTracker
	closedOnce         sync.Once
}

var _ adapters.TitleSetter = (*Session)(nil)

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
	maps.Copy(env, spec.Env)
	if spec.AccountHomeEnv != "" && strings.TrimSpace(cfg.AccountHome) != "" {
		env[spec.AccountHomeEnv] = strings.TrimSpace(cfg.AccountHome)
	}
	maps.Copy(env, cfg.Env)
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

func acpClientVersion() string {
	if v := strings.TrimSpace(buildinfo.Version); v != "" {
		return v
	}
	return "1.0.0"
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
	maps.Copy(caps, spec.ClientCapabilities)
	var resp map[string]any
	err := peer.Call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": caps,
		"clientInfo": map[string]any{
			"name":    "neowarp",
			"version": acpClientVersion(),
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

func (a *Adapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	if cfg.ReadOnlyMode == adapters.ReadOnlyLookAround {
		return nil, ErrReadOnlyUnsupported
	}
	spec, err := a.Spec()
	if err != nil {
		return nil, err
	}
	if cfg.ReadOnlyMode == adapters.ReadOnlyToolFree && spec.ToolFreeUnsupported {
		return nil, ErrReadOnlyUnsupported
	}
	cmdName := adapters.ResolveCommand(cfg.Command, spec.Command)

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

	wslDistro := strings.TrimSpace(cfg.WSLDistro)
	sessionCWD := cfg.CWD
	if toolFree {
		if wslDistro != "" {
			sessionCWD = "/tmp"
		} else {
			tempDir, err = cleanTempSubdir("", "neowarp-acp-toolfree-*")
			if err != nil {
				return nil, err
			}
			sessionCWD = tempDir
		}
		cfg.PermissionMode = adapters.PermissionAsk
		cfg.CWD = sessionCWD
	}

	env, envToDelete := BuildLaunchEnv(spec, cfg)

	if ShouldDeliverInstructionsOnLaunch(spec, cfg) {
		instLaunch, err = PrepareInstructionLaunchForWSL(spec, "", sessionCWD, cfg.Instructions, env, wslDistro)
		if err != nil {
			return nil, err
		}
		maps.Copy(env, instLaunch.Env)
	}

	fullEnv := procspawn.OverlayEnv(os.Environ(), env, envToDelete, runtime.GOOS == "windows")
	processDir := sessionCWD
	if spec.Agent == "antigravity" && wslDistro == "" {
		processDir = ResolveAntigravityProcessCwd(sessionCWD, fullEnv, runtime.GOOS)
	}

	launchArgs := BuildLaunchArgs(spec, cfg)
	if instLaunch != nil && len(instLaunch.Args) > 0 {
		launchArgs = append(launchArgs, instLaunch.Args...)
	}

	var sess *Session
	openFn := func() error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		var serr error
		piped, serr = procspawn.StartPiped(nil, procspawn.LaunchSpec{
			Program:     cmdName,
			Args:        launchArgs,
			Dir:         processDir,
			EnsureDir:   cfg.EnsureCWD,
			WSLDistro:   wslDistro,
			EnvOverlay:  env,
			EnvToDelete: envToDelete,
		})
		if serr != nil {
			return serr
		}
		sess, serr = OpenWithStream(ctx, piped.Stdout, piped.Stdin, piped.Process, spec, cfg, tempDir)
		return serr
	}
	if spec.Agent == "antigravity" {
		err = WithAntigravityHomeLock(cfg.AccountHome, openFn)
	} else {
		err = openFn()
	}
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

func OpenWithStream(
	ctx context.Context,
	r io.Reader,
	w io.WriteCloser,
	proc *procutil.JobProcess,
	spec LaunchSpec,
	cfg adapters.SessionConfig,
	tempDir string,
) (*Session, error) {
	if cfg.ReadOnlyMode == adapters.ReadOnlyLookAround ||
		(cfg.ReadOnlyMode == adapters.ReadOnlyToolFree && spec.ToolFreeUnsupported) {
		return nil, ErrReadOnlyUnsupported
	}
	toolFree := cfg.ReadOnlyMode == adapters.ReadOnlyToolFree
	mode := cfg.PermissionMode
	if toolFree || mode == "" {
		mode = adapters.PermissionAsk
	}
	s := &Session{
		spec:      spec,
		proc:      proc,
		cfg:       cfg,
		toolFree:  toolFree,
		tempDir:   tempDir,
		mode:      mode,
		toolCalls: make(map[string]*acpToolCache),
	}
	s.subTail = newACPSubagentTailer(cfg.WSLDistro, s.SessionID, s.emit)
	s.peer = jsonlrpc.NewPeerPaused(r, w, jsonlrpc.StreamCloser(r, w), jsonlrpc.Config{
		OnNotification: s.handleNotification,
		OnRequest:      s.handleClientRequest,
		OnClose:        s.onPeerClose,
		OnCallTimeout: func(id int64, _ string) {
			_ = s.peer.Notify("$/cancel_request", map[string]any{"requestId": id})
		},
	})
	s.peer.Start()
	committed := false
	defer func() {
		if !committed {
			s.loss.MarkClosing()
			_ = s.peer.Close()
		}
	}()

	initResp, err := Initialize(ctx, s.peer, spec)
	if err != nil {
		return nil, err
	}

	if err := s.openOrResumeSession(ctx, initResp); err != nil {
		return nil, err
	}
	committed = true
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

	isLoad := s.cfg.SessionID != ""
	var resp map[string]any
	if isLoad {
		if method == "session/load" {
			s.replayMu.Lock()
			s.replay = newACPReplayCollector(isACPDisjointInputAgent(s.spec.Agent))
			s.replayMu.Unlock()
		}
		s.loading.Store(true)
	}
	callErr := s.peer.Call(ctx, method, params, &resp)
	var replayMsgs []adapters.HistoryReplayMessage
	var replayUsage *adapters.TokenUsage
	if isLoad {
		s.loading.Store(false)
		s.replayMu.Lock()
		if s.replay != nil {
			replayMsgs, replayUsage = s.replay.finish()
			s.replay = nil
		}
		s.replayMu.Unlock()
	}
	if callErr != nil {
		classified := classifyACPError(callErr)
		if isLoad && isACPSessionRestoreFailure(ctx, classified) {
			return fmt.Errorf("%w: %w", adapters.ErrSessionRestoreFailed, classified)
		}
		return classified
	}
	rawModels, curWire := extractACPModels(resp)
	if len(rawModels) == 0 && len(initResp) > 0 {
		rawModels, curWire = extractACPModels(initResp)
	}
	thoughtCfg := extractACPThoughtConfig(resp)
	if thoughtCfg.ConfigID == "" && len(initResp) > 0 {
		thoughtCfg = extractACPThoughtConfig(initResp)
	}
	respSessionID, _ := resp["sessionId"].(string)
	var liveModels []catalog.ModelInfo
	if len(rawModels) > 0 {
		if res, ferr := finalizeACPProbeResultWithThought(s.spec, rawModels, curWire, thoughtCfg); ferr == nil {
			liveModels = res.Models
		}
	}
	s.mu.Lock()
	if respSessionID != "" {
		s.sessionID = respSessionID
	} else {
		s.sessionID = s.cfg.SessionID
	}
	s.rawModels = rawModels
	s.liveModels = liveModels
	s.currentWireModel = curWire
	s.thoughtConfigID = thoughtCfg.ConfigID
	if win := s.normalizeContextWindow(findACPModelContextWindow(rawModels, curWire)); win > 0 {
		s.contextWindow = win
	}
	if curWire != "" {
		s.model = curWire
		if s.spec.Agent == "antigravity" {
			if fam, _, lvl, ok := parseAntigravityLevelModelID(curWire); ok {
				s.model = fam
				s.effort = lvl
			}
		}
	}
	if s.effort == "" && thoughtCfg.DefaultEffort != "" {
		s.effort = thoughtCfg.DefaultEffort
	}
	var subTail *acpSubagentTailer
	if s.spec.Agent == "antigravity" && !s.toolFree && s.sessionID != "" {
		s.agyUsage = newAgyTranscriptUsageTracker(s.cfg, s.sessionID)
		subTail = s.subTail
	}
	agyTracker := s.agyUsage
	s.mu.Unlock()

	if subTail != nil {
		subTail.configureParentTranscript(func() string {
			return resolveAntigravityTranscriptPath(s.cfg, s.SessionID())
		})
	}
	if (len(replayMsgs) > 0 || replayUsage != nil) && !s.toolFree {
		if replayUsage != nil {
			replayUsage = s.enrichACPUsage(replayUsage)
		}
		s.emit(adapters.SessionEvent{
			Kind:           adapters.EventHistoryReplay,
			SessionID:      s.SessionID(),
			ReplayMessages: replayMsgs,
			Usage:          replayUsage,
		})
	}

	var seededInstr int64
	if isLoad && agyTracker != nil {
		instr, lastCtx := agyTracker.seedExisting()
		s.mu.Lock()
		if instr > 0 {
			s.instructionsTokens = instr
		}
		if lastCtx > 0 && s.lastContextTokens <= 0 {
			s.lastContextTokens = lastCtx
		}
		s.mu.Unlock()
		seededInstr = instr
	}

	if strings.TrimSpace(s.cfg.Model) != "" ||
		(strings.TrimSpace(s.cfg.Effort) != "" && (s.spec.Agent == "antigravity" || thoughtCfg.ConfigID != "")) {
		_ = s.SetModel(ctx, s.cfg.Model, s.cfg.Effort)
	}
	if modeVal, ok := s.spec.PermissionValues[s.mode]; ok && modeVal != "" &&
		!(s.mode == adapters.PermissionFullAccess && s.spec.FullAccessFlag != "") {
		_ = s.peer.Call(ctx, "session/set_mode", map[string]any{
			"sessionId": s.SessionID(),
			"modeId":    modeVal,
		}, nil)
	}
	if seededInstr > 0 {
		s.mu.Lock()
		ctxWin := s.contextWindow
		sessID := s.sessionID
		s.mu.Unlock()
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventUsage,
			SessionID: sessID,
			Usage: &adapters.TokenUsage{
				InstructionsTokens: seededInstr,
				ContextWindow:      ctxWin,
				PreserveContext:    true,
			},
		})
	}
	if initTitle := extractACPResponseTitle(resp); initTitle != "" {
		s.emitTitleIfChanged(initTitle)
	} else if s.spec.Agent == "antigravity" && !s.titles.HasTitle() {
		if sessID := s.SessionID(); sessID != "" {
			if addr, csrf, ok := resolveAntigravityLSConfig(s.cfg.Env, s.cfg.WSLDistro); ok {
				lsCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				title, gerr := AntigravityGetConversationTitle(lsCtx, addr, csrf, sessID)
				cancel()
				if gerr == nil && title != "" {
					s.emitTitleIfChanged(title)
				}
			}
		}
	}
	return nil
}

func extractACPResponseTitle(resp map[string]any) string {
	if len(resp) == 0 {
		return ""
	}
	if t := adapters.FirstStringField(resp, "title", "name"); t != "" {
		return t
	}
	for _, key := range []string{"sessionInfo", "session"} {
		if m, ok := resp[key].(map[string]any); ok {
			if t := adapters.FirstStringField(m, "title", "name"); t != "" {
				return t
			}
		}
	}
	return ""
}

func (s *Session) emitTitleIfChanged(raw string) {
	s.titles.EmitIfChanged(s.cfg.OnEvent, s.SessionID(), raw)
}

func (s *Session) Authenticate(ctx context.Context, methodID string) error {
	return classifyACPError(s.peer.Call(ctx, "authenticate", map[string]any{"methodId": methodID}, nil))
}

func (s *Session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// Send dispatches an ACP session/prompt (escaping injected context parts for agy).
func (s *Session) Send(ctx context.Context, req adapters.PromptRequest) error {
	if strings.TrimSpace(req.Model) != "" || strings.TrimSpace(req.Effort) != "" {
		s.mu.Lock()
		curModel := s.model
		curEffort := s.effort
		curWire := s.currentWireModel
		thoughtCfgID := s.thoughtConfigID
		rawModels := s.rawModels
		s.mu.Unlock()

		wantModel := strings.TrimSpace(req.Model)
		if wantModel == "" {
			wantModel = curModel
		}
		wantEffort := strings.TrimSpace(req.Effort)
		if wantEffort == "" {
			wantEffort = curEffort
		}
		wantWire := s.resolveWireModel(wantModel, wantEffort, rawModels, curWire)
		needModelSync := wantWire != "" && (wantWire != curWire || wantModel != curModel || wantEffort != curEffort)
		needThoughtSync := thoughtCfgID != "" && wantEffort != "" && wantEffort != curEffort
		if needModelSync || needThoughtSync {
			if err := s.SetModel(ctx, wantModel, wantEffort); err != nil {
				var rpcErr *jsonlrpc.RPCError
				if !errors.As(err, &rpcErr) || rpcErr.Code != CodeMethodNotFound {
					return err
				}
			}
		}
	}

	isCompact := s.spec.Compaction && !req.Steer && isACPCompactCommand(s.spec, req.Text)
	var promptBlock map[string]any
	if req.Text != "" {
		txt := req.Text
		if isCompact {
			txt = rewriteACPCompactPrompt(s.spec, txt)
		}
		promptBlock = map[string]any{"type": "text", "text": txt}
	}
	blocks := make([]map[string]any, 0, len(req.Parts)+1)
	if promptBlock != nil && adapters.IsSlashCommand(req.Text) {
		blocks = append(blocks, promptBlock)
		promptBlock = nil
	}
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
	if promptBlock != nil {
		blocks = append(blocks, promptBlock)
	}
	sessID := s.SessionID()
	s.mu.Lock()
	s.inFlightPrompts++
	firstPrompt := s.inFlightPrompts == 1
	if firstPrompt {
		s.turn = acpTurnTracker{isManualCompact: isCompact}
		s.agyPendingHint = agyPendingUsageHint{}
		if isCompact {
			s.turn.preCompactTokens = s.lastContextTokens
		} else if s.agyUsage != nil {
			s.turn.pendingToolTokens = estimateACPPromptRequestTokens(req) + agyAutoCompactStepOverhead
		}
	}
	agyTracker := s.agyUsage
	s.mu.Unlock()
	if firstPrompt {
		if agyTracker != nil {
			agyTracker.beginTurn()
		}
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventTurnStarted,
			SessionID: sessID,
		})
		if isCompact {
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventCompactionStart,
				SessionID: sessID,
			})
		} else if agyTracker != nil {
			s.startAgyUsagePoll()
			s.maybeStartAgyAutoCompaction()
		}
	}
	var resp struct {
		StopReason string           `json:"stopReason"`
		Usage      *acpUsagePayload `json:"usage"`
	}
	err := s.peer.Call(ctx, "session/prompt", map[string]any{
		"sessionId": sessID,
		"prompt":    blocks,
	}, &resp)
	s.mu.Lock()
	if s.inFlightPrompts > 0 {
		s.inFlightPrompts--
	}
	remaining := s.inFlightPrompts
	if err == nil && !isCancelledStopReason(resp.StopReason) {
		s.turn.hadSuccess = true
		if reason := strings.TrimSpace(resp.StopReason); reason != "" {
			s.turn.successReason = reason
		}
	}
	s.mu.Unlock()
	if remaining == 0 {
		s.stopAgyUsagePoll(true)
	}
	if err == nil && agyTracker != nil {
		if isCompact {
			s.drainAgyManualCompactCheckpoint(ctx, agyTracker)
		} else {
			s.runAgyCoalescedDrain(true)
		}
	}
	if remaining == 0 {
		s.cancelPredictedAutoCompaction()
	}
	s.mu.Lock()
	turnSnap := s.turn
	if remaining == 0 {
		s.turn = acpTurnTracker{}
		s.agyPendingHint = agyPendingUsageHint{}
	}
	s.mu.Unlock()
	if err == nil {
		s.emitPromptResponseUsage(sessID, resp.StopReason, isCompact, turnSnap, resp.Usage)
	}
	if err != nil {
		sessionLost := s.spec.Agent == "antigravity" && IsAntigravitySessionLost(err.Error(), sessID)
		if sessionLost {
			s.emitSessionLost(err.Error())
		}
		classified := classifyACPError(err)
		if remaining == 0 && (req.Steer || turnSnap.hadSuccess) {
			if turnSnap.hadSuccess {
				reason := turnSnap.successReason
				if reason == "" {
					reason = "end_turn"
				}
				s.emit(adapters.SessionEvent{
					Kind:       adapters.EventTurnCompleted,
					SessionID:  s.SessionID(),
					StopReason: reason,
				})
			} else {
				s.emit(adapters.SessionEvent{
					Kind:      adapters.EventError,
					SessionID: s.SessionID(),
					IsError:   true,
					Detail:    classified.Error(),
				})
			}
		}
		if !req.Steer && !sessionLost && (remaining > 0 || turnSnap.hadSuccess) {
			return nil
		}
		return classified
	}
	if remaining == 0 {
		stopReason := resp.StopReason
		if turnSnap.hadSuccess && isCancelledStopReason(stopReason) {
			stopReason = turnSnap.successReason
			if stopReason == "" {
				stopReason = "end_turn"
			}
		}
		s.emit(adapters.SessionEvent{
			Kind:       adapters.EventTurnCompleted,
			SessionID:  s.SessionID(),
			StopReason: stopReason,
		})
	}
	return nil
}

func isACPDisjointInputAgent(agent string) bool {
	switch agent {
	case "antigravity", "opencode", "opencode2", "kilo", "mimo-code":
		return true
	default:
		return false
	}
}

func (s *Session) emitPromptResponseUsage(
	sessID, stopReason string,
	isCompact bool,
	turnSnap acpTurnTracker,
	rawUsage *acpUsagePayload,
) {
	s.mu.Lock()
	everSawUsage := s.everSawUsageUpdate
	s.mu.Unlock()
	var respUsage *adapters.TokenUsage
	if rawUsage != nil {
		respUsage = s.enrichACPUsage(buildUsageFromACP(acpUpdatePayload{Usage: rawUsage}, isACPDisjointInputAgent(s.spec.Agent)))
		if respUsage != nil {
			respUsage.TurnCumulative = true
			preserveCtx := turnSnap.sawContextUpdate
			if !preserveCtx && turnSnap.hadTools {
				preserveCtx = s.spec.Agent == "antigravity" || everSawUsage ||
					(respUsage.ContextWindow > 0 && respUsage.TotalTokens > respUsage.ContextWindow)
			}
			if preserveCtx {
				respUsage.TotalTokens = 0
				respUsage.PreserveContext = true
			}
		}
	}
	if isCompact {
		if isCancelledStopReason(stopReason) {
			if !turnSnap.sawCompactionEnd {
				s.emit(adapters.SessionEvent{
					Kind:       adapters.EventCompaction,
					SessionID:  sessID,
					IsError:    true,
					StopReason: "cancelled",
				})
			}
			return
		}
		if !turnSnap.sawCompactionEnd {
			compUsage := respUsage
			if compUsage == nil {
				compUsage = s.enrichACPUsage(&adapters.TokenUsage{})
			}
			preTokens, afterTokens := s.resolvePostCompactUsage(
				turnSnap.sawContextUpdate, turnSnap.lastContextTokens, turnSnap.preCompactTokens, compUsage,
			)
			compUsage.TotalTokens = afterTokens
			compUsage.PreserveContext = false
			compUsage.ResetContext = true
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventCompaction,
				SessionID: sessID,
				Detail:    adapters.FormatCompactionDetail(preTokens, afterTokens),
				Usage:     compUsage,
			})
			return
		}
		if respUsage != nil {
			respUsage.TotalTokens = 0
			respUsage.PreserveContext = true
		}
	}
	if respUsage != nil {
		if !isCompact && turnSnap.sawStepUsage && s.agyUsage != nil {
			sessTot, turnTot, instrTok := s.agyUsage.currentTotals()
			delta := agyUsageTotals{
				Input:      max(respUsage.InputTokens-turnTot.Input, 0),
				CacheRead:  max(respUsage.CacheReadTokens-turnTot.CacheRead, 0),
				CacheWrite: max(respUsage.CacheWriteTokens-turnTot.CacheWrite, 0),
				Output:     max(respUsage.OutputTokens-turnTot.Output, 0),
			}
			if delta.Input == 0 && delta.CacheRead == 0 && delta.CacheWrite == 0 && delta.Output == 0 {
				return
			}
			sessTot = s.agyUsage.addTailDelta(delta)
			tailUsage := s.enrichACPUsage(&adapters.TokenUsage{
				InputTokens:             delta.Input,
				OutputTokens:            delta.Output,
				CacheReadTokens:         delta.CacheRead,
				CacheWriteTokens:        delta.CacheWrite,
				InstructionsTokens:      instrTok,
				SessionInputTokens:      sessTot.Input,
				SessionCacheReadTokens:  sessTot.CacheRead,
				SessionCacheWriteTokens: sessTot.CacheWrite,
				SessionOutputTokens:     sessTot.Output,
				PreserveContext:         true,
			})
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventUsage,
				SessionID: sessID,
				Usage:     tailUsage,
			})
			return
		}
		if !respUsage.PreserveContext && respUsage.TotalTokens > 0 {
			s.mu.Lock()
			s.lastContextTokens = respUsage.TotalTokens
			s.mu.Unlock()
		}
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventUsage,
			SessionID: sessID,
			Usage:     respUsage,
		})
	}
}

func isCancelledStopReason(reason string) bool {
	r := strings.ToLower(strings.TrimSpace(reason))
	return r == "cancelled" || r == "canceled" || r == "interrupted"
}

func (s *Session) Interrupt(_ context.Context) error {
	return classifyACPError(s.peer.Notify("session/cancel", map[string]any{"sessionId": s.SessionID()}))
}

func (s *Session) resolveWireModel(model, effort string, rawModels []RawModelEntry, curWire string) string {
	m := strings.TrimSpace(model)
	eff := strings.TrimSpace(effort)
	if s.spec.Agent == "antigravity" {
		return ResolveAntigravityWireModelID(m, eff, rawModels, curWire)
	}
	return m
}

func (s *Session) SetModel(ctx context.Context, model, effort string) error {
	s.mu.Lock()
	curModel := s.model
	curWire := s.currentWireModel
	thoughtCfgID := s.thoughtConfigID
	rawModels := s.rawModels
	s.mu.Unlock()

	targetModel := strings.TrimSpace(model)
	targetEffort := strings.TrimSpace(effort)
	if targetModel == "" && targetEffort != "" && s.spec.Agent == "antigravity" && thoughtCfgID == "" {
		targetModel = curModel
	}
	wireModel := s.resolveWireModel(targetModel, targetEffort, rawModels, curWire)
	effortEncodedInWire := false
	if s.spec.Agent == "antigravity" && wireModel != "" && targetEffort != "" {
		if _, _, lvl, ok := parseAntigravityLevelModelID(wireModel); ok && strings.EqualFold(lvl, targetEffort) {
			effortEncodedInWire = true
		}
	}
	needModelCall := wireModel != "" &&
		(wireModel != curWire || (targetModel != "" && targetModel != curModel) || (thoughtCfgID == "" && targetEffort != ""))
	if needModelCall {
		var setResp map[string]any
		if err := s.peer.Call(ctx, "session/set_model", map[string]any{
			"sessionId": s.SessionID(),
			"modelId":   wireModel,
		}, &setResp); err != nil {
			return classifyACPError(err)
		}
		refreshedThought := extractACPThoughtConfig(setResp)
		s.mu.Lock()
		s.currentWireModel = wireModel
		s.contextWindow = s.normalizeContextWindow(findACPModelContextWindow(s.rawModels, wireModel))
		if refreshedThought.ConfigID != "" {
			s.thoughtConfigID = refreshedThought.ConfigID
			thoughtCfgID = refreshedThought.ConfigID
		}
		if targetModel != "" {
			s.model = targetModel
		} else if s.spec.Agent == "antigravity" {
			if fam, _, _, ok := parseAntigravityLevelModelID(wireModel); ok {
				s.model = fam
			} else {
				s.model = wireModel
			}
		}
		if effortEncodedInWire {
			s.effort = targetEffort
		} else if targetEffort == "" && s.spec.Agent == "antigravity" {
			if _, _, lvl, ok := parseAntigravityLevelModelID(wireModel); ok {
				s.effort = lvl
			}
		}
		s.mu.Unlock()
	}
	if targetEffort != "" && thoughtCfgID != "" && !effortEncodedInWire {
		if err := s.peer.Call(ctx, "session/set_config_option", map[string]any{
			"sessionId": s.SessionID(),
			"configId":  thoughtCfgID,
			"value":     targetEffort,
		}, nil); err != nil {
			return classifyACPError(err)
		}
		s.mu.Lock()
		s.effort = targetEffort
		s.mu.Unlock()
	}
	return nil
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

// SetTitle syncs a session rename via standard ACP session/set_title with fallbacks.
func (s *Session) SetTitle(ctx context.Context, title string) error {
	trimmed := strings.TrimSpace(title)
	sessID := s.SessionID()
	if sessID == "" {
		return adapters.ErrTitleSyncUnsupported
	}
	params := map[string]any{
		"sessionId": sessID,
		"title":     trimmed,
	}
	methods := []string{"session/set_title", "_session/rename", "session/rename"}
	for _, method := range methods {
		err := s.peer.Call(ctx, method, params, nil)
		if err == nil {
			s.titles.Set(trimmed)
			return nil
		}
		if isACPMethodNotFound(err) {
			continue
		}
		return classifyACPError(err)
	}
	if s.spec.Agent == "antigravity" {
		if addr, csrf, ok := resolveAntigravityLSConfig(s.cfg.Env, s.cfg.WSLDistro); ok {
			if err := AntigravityUpdateConversationTitle(ctx, addr, csrf, sessID, trimmed); err != nil {
				return err
			}
			s.titles.Set(trimmed)
			return nil
		}
	}
	return adapters.ErrTitleSyncUnsupported
}

func isACPMethodNotFound(err error) bool {
	var rpcErr *jsonlrpc.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == CodeMethodNotFound
}

// Close closes the ACP peer, terminates the child process tree, and removes any temp directory.
func (s *Session) Close(_ context.Context) error {
	s.loss.MarkClosing()
	s.stopAgyUsagePoll(false)
	if s.subTail != nil {
		s.subTail.stopAll()
	}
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

func (s *Session) emit(ev adapters.SessionEvent) {
	if s.cfg.OnEvent != nil {
		s.cfg.OnEvent(ev)
	}
}

func (s *Session) emitSessionLost(detail string) {
	s.loss.EmitLost(s.cfg.OnEvent, s.SessionID(), detail)
}

func (s *Session) onPeerClose(err error) {
	s.stopAgyUsagePoll(false)
	if s.subTail != nil {
		s.subTail.stopAll()
	}
	s.loss.OnPeerClose(s.cfg.OnEvent, s.SessionID(), "acp stream closed unexpectedly", err)
}

func (s *Session) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var payload acpNotificationPayload
	if err := json.Unmarshal(params, &payload); err != nil {
		return
	}
	u := payload.Update
	if u.SessionUpdate == "available_commands_update" {
		cmds := parseACPAvailableCommands(u.AvailableCommands, s.spec.WithheldCommands)
		s.mu.Lock()
		s.commands = cmds
		s.mu.Unlock()
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventCommands,
			SessionID: s.SessionID(),
			Commands:  slices.Clone(cmds),
		})
		return
	}
	if u.SessionUpdate == "session_info_update" {
		title := strings.TrimSpace(u.Title)
		if title == "" && u.SessionInfo != nil {
			title = strings.TrimSpace(u.SessionInfo.Title)
		}
		if title != "" {
			s.emitTitleIfChanged(title)
		}
	}
	if s.loading.Load() {
		s.replayMu.Lock()
		if s.replay != nil {
			s.replay.observe(u)
		}
		s.replayMu.Unlock()
		return
	}
	if payload.Meta.IsReplay || u.Meta.IsReplay {
		return
	}

	if s.toolFree && IsToolWorkUpdate(u.SessionUpdate) {
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventError,
			SessionID: s.SessionID(),
			Detail:    ErrToolFreeViolation.Error(),
			IsError:   true,
		})
		go func() { _ = s.Close(context.Background()) }()
		return
	}

	if s.cfg.OnEvent == nil {
		return
	}
	parsed := parseACPContent(u.Content)
	switch u.SessionUpdate {
	case "agent_message_chunk":
		if text := parsed.joinedText(); text != "" {
			if s.spec.Agent == "antigravity" && IsAntigravitySessionLost(text, s.SessionID()) {
				s.emitSessionLost(text)
				return
			}
			s.settleAutoCompactionBeforeOutput(u.MessageID)
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventTextDelta,
				SessionID: s.SessionID(),
				ItemID:    u.MessageID,
				Delta:     text,
			})
		}
	case "agent_thought_chunk":
		if text := parsed.joinedText(); text != "" {
			s.settleAutoCompactionBeforeOutput(u.MessageID)
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventThinkingDelta,
				SessionID: s.SessionID(),
				ItemID:    u.MessageID,
				Delta:     text,
			})
		}
	case "tool_call", "tool_call_update":
		if u.SessionUpdate == "tool_call" {
			s.settleAutoCompactionBeforeOutput("")
		}
		s.mu.Lock()
		s.turn.hadTools = true
		startingWave := u.SessionUpdate == "tool_call" && len(s.toolCalls) == 0
		shouldDrain := u.SessionUpdate == "tool_call" && s.agyUsage != nil && !s.turn.isManualCompact
		if startingWave && s.agyUsage != nil && !s.turn.isManualCompact {
			s.turn.pendingToolTokens = 0
			clear(s.turn.countedToolIDs)
		}
		s.mu.Unlock()
		if shouldDrain {
			s.scheduleAgyUsageDrain()
		}
		s.handleToolUpdate(u, parsed)
	case "usage_update":
		s.mu.Lock()
		compacting := s.turn.isCompacting()
		if u.Used != nil && !(compacting && s.spec.CompactionUsageIsStale) {
			s.turn.sawContextUpdate = true
			s.everSawUsageUpdate = true
		}
		hasAgyTracker := s.agyUsage != nil
		s.mu.Unlock()
		if compacting && s.spec.CompactionUsageIsStale {
			if win := s.normalizeContextWindow(u.Size); win > 0 {
				s.mu.Lock()
				s.contextWindow = win
				s.mu.Unlock()
			}
			return
		}
		if hasAgyTracker && u.Usage == nil && !u.acpUsagePayload.hasAny() {
			s.enqueueAgyUsageHint(u.Used, u.Size)
			return
		}
		if usage := s.enrichACPUsage(buildUsageFromACP(u, isACPDisjointInputAgent(s.spec.Agent))); usage != nil {
			if usage.TotalTokens > 0 {
				s.mu.Lock()
				if compacting {
					s.turn.lastContextTokens = usage.TotalTokens
				} else {
					s.lastContextTokens = usage.TotalTokens
				}
				s.mu.Unlock()
			}
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventUsage,
				SessionID: s.SessionID(),
				Usage:     usage,
			})
		}
	case "plan", "plan_update", "plan_removed":
		if steps, ok := buildPlanSteps(u); ok {
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventPlan,
				SessionID: s.SessionID(),
				Plan:      steps,
			})
		}
	case "compaction_update":
		s.handleACPCompactionUpdate(u.CompactionID, u.Status, u.Summary, u.Error)
	case "session_info_update":
		if oc := u.Meta.OpenCodeCompaction; oc != nil && strings.EqualFold(strings.TrimSpace(oc.Reason), "manual") {
			status := strings.ToLower(strings.TrimSpace(oc.Status))
			errMsg := ""
			if status == "failed" && oc.Error != nil {
				errType := strings.ToLower(strings.TrimSpace(oc.Error.Type))
				if errType == "aborted" || errType == "compaction.interrupted" {
					status = "cancelled"
				} else if !(errType == "compaction.failed" && strings.Contains(oc.Error.Message, "\n")) {
					errMsg = strings.TrimSpace(oc.Error.Message)
				}
			}
			s.handleACPCompactionUpdate(oc.MessageID, status, "", errMsg)
		}
	}
}

func (s *Session) handleACPCompactionUpdate(compID, rawStatus, summary, errMsg string) {
	status := strings.ToLower(strings.TrimSpace(rawStatus))
	switch status {
	case "started", "in_progress", "running":
		s.mu.Lock()
		already := s.turn.autoCompacting || s.turn.explicitCompacting
		s.turn.explicitCompacting = true
		if s.turn.preCompactTokens == 0 {
			s.turn.preCompactTokens = s.lastContextTokens
		}
		s.mu.Unlock()
		if !already {
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventCompactionStart,
				SessionID: s.SessionID(),
				ItemID:    compID,
			})
		}
	case "failed", "cancelled", "canceled", "error":
		s.mu.Lock()
		s.turn.sawCompactionEnd = true
		s.turn.explicitCompacting = false
		s.turn.autoCompacting = false
		s.mu.Unlock()
		s.emit(adapters.SessionEvent{
			Kind:       adapters.EventCompaction,
			SessionID:  s.SessionID(),
			ItemID:     compID,
			IsError:    true,
			StopReason: status,
			Detail:     strings.TrimSpace(errMsg),
		})
	case "", "completed", "complete", "done", "succeeded", "finished":
		s.mu.Lock()
		s.turn.sawCompactionEnd = true
		s.turn.explicitCompacting = false
		s.turn.autoCompacting = false
		preTok := s.turn.preCompactTokens
		lastCtx := s.turn.lastContextTokens
		tracker := s.agyUsage
		s.mu.Unlock()
		if tracker != nil {
			_, _ = tracker.drain(true)
		}
		compUsage := s.enrichACPUsage(&adapters.TokenUsage{ResetContext: true})
		preTok, afterTok := s.resolvePostCompactUsage(lastCtx > 0, lastCtx, preTok, compUsage)
		compUsage.TotalTokens = afterTok
		detail := strings.TrimSpace(summary)
		if detail == "" {
			detail = adapters.FormatCompactionDetail(preTok, afterTok)
		}
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventCompaction,
			SessionID: s.SessionID(),
			ItemID:    compID,
			Detail:    detail,
			Usage:     compUsage,
		})
	}
}

func applyAgyCheckpointUsage(dst *adapters.TokenUsage, instrTok, convTok int64, sessTot agyUsageTotals) int64 {
	var afterTok int64
	if convTok > 0 {
		afterTok = instrTok + convTok
	}
	if dst == nil {
		return afterTok
	}
	if instrTok > 0 {
		dst.InstructionsTokens = instrTok
	}
	if convTok > 0 {
		dst.ConversationTokens = convTok
	}
	if sessTot != (agyUsageTotals{}) {
		dst.SessionInputTokens = sessTot.Input
		dst.SessionCacheReadTokens = sessTot.CacheRead
		dst.SessionCacheWriteTokens = sessTot.CacheWrite
		dst.SessionOutputTokens = sessTot.Output
	}
	return afterTok
}

func (s *Session) resolvePostCompactUsage(
	sawContextUpdate bool,
	lastCtx, preTok int64,
	compUsage *adapters.TokenUsage,
) (int64, int64) {
	var afterTok int64
	if !s.spec.CompactionUsageIsStale && sawContextUpdate && lastCtx > 0 {
		afterTok = lastCtx
	}
	if afterTok <= 0 && s.agyUsage != nil {
		if sawCP, convTok, sessTot, instrTok := s.agyUsage.turnCheckpointUsage(); sawCP {
			s.mu.Lock()
			if instrTok > 0 {
				s.instructionsTokens = instrTok
			} else if s.instructionsTokens > 0 {
				instrTok = s.instructionsTokens
			}
			s.mu.Unlock()
			afterTok = applyAgyCheckpointUsage(compUsage, instrTok, convTok, sessTot)
		}
	}
	if preTok <= 0 && s.spec.CompactionUsageIsStale && compUsage != nil {
		if p := compUsage.InputTokens + compUsage.CacheReadTokens + compUsage.CacheWriteTokens; p > 0 {
			preTok = p
		}
	}
	s.mu.Lock()
	s.lastContextTokens = afterTok
	s.mu.Unlock()
	return preTok, afterTok
}

func isACPCompactCommand(spec LaunchSpec, text string) bool {
	if adapters.IsCompactCommand(text) {
		return true
	}
	cmd := strings.ToLower(strings.TrimSpace(spec.CompactCommand))
	if cmd == "" {
		return false
	}
	fields := strings.Fields(strings.TrimSpace(text))
	return len(fields) > 0 && strings.ToLower(fields[0]) == cmd
}

func rewriteACPCompactPrompt(spec LaunchSpec, text string) string {
	cmd := strings.TrimSpace(spec.CompactCommand)
	if cmd == "" {
		cmd = "/compact"
	}
	if !spec.CompactionInstructions {
		return cmd
	}
	trimmed := strings.TrimSpace(text)
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return cmd
	}
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	if rest == "" {
		return cmd
	}
	return cmd + " " + rest
}

func findACPModelContextWindow(raw []RawModelEntry, modelID string) int64 {
	target := strings.TrimSpace(modelID)
	if target == "" {
		return 0
	}
	for _, rm := range raw {
		if rm.ID == target && rm.ContextWindow > 0 {
			return int64(rm.ContextWindow)
		}
	}
	return 0
}

func (s *Session) ListModels(_ context.Context) ([]catalog.ModelInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.liveModels) == 0 {
		return nil, nil
	}
	out := make([]catalog.ModelInfo, len(s.liveModels))
	for i, m := range s.liveModels {
		m.Efforts = slices.Clone(m.Efforts)
		m.Metadata = maps.Clone(m.Metadata)
		out[i] = m
	}
	return out, nil
}

func (s *Session) normalizeContextWindow(win int64) int64 {
	return adapters.EffectiveProviderContextWindow(s.spec.Agent, win)
}

func (s *Session) enrichACPUsage(usage *adapters.TokenUsage) *adapters.TokenUsage {
	if usage == nil {
		return nil
	}
	s.mu.Lock()
	if win := s.normalizeContextWindow(usage.ContextWindow); win > 0 {
		usage.ContextWindow = win
		s.contextWindow = win
	} else if s.contextWindow > 0 {
		usage.ContextWindow = s.contextWindow
	}
	if usage.InstructionsTokens > 0 {
		s.instructionsTokens = usage.InstructionsTokens
	} else if s.instructionsTokens > 0 {
		usage.InstructionsTokens = s.instructionsTokens
	}
	s.mu.Unlock()
	return usage
}

func (s *Session) startAgyUsagePoll() {
	s.mu.Lock()
	if s.agyUsage == nil || s.agyPollCancel != nil {
		s.mu.Unlock()
		return
	}
	if s.agyDrainCh == nil {
		s.agyDrainCh = make(chan struct{}, 1)
	}
	pollCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.agyPollCancel = cancel
	s.agyPollDone = done
	drainCh := s.agyDrainCh
	s.mu.Unlock()

	go func() {
		defer close(done)
		delay := agyUsagePollInterval
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-drainCh:
				s.runAgyCoalescedDrain(false)
				delay = agyUsagePollInterval
				resetACPTimer(timer, delay)
			case <-timer.C:
				if s.runAgyCoalescedDrain(false) {
					delay = agyUsagePollInterval
				} else {
					delay = nextACPPollBackoff(delay, agyUsagePollInterval, agyUsageMaxPollInterval)
				}
				timer.Reset(delay)
			}
		}
	}()
}

func (s *Session) stopAgyUsagePoll(wait bool) {
	s.mu.Lock()
	cancel := s.agyPollCancel
	done := s.agyPollDone
	s.agyPollCancel = nil
	s.agyPollDone = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		if wait && done != nil {
			<-done
		}
	}
}

func (s *Session) scheduleAgyUsageDrain() {
	s.mu.Lock()
	ch := s.agyDrainCh
	active := s.agyPollCancel != nil
	s.mu.Unlock()
	if !active || ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *Session) enqueueAgyUsageHint(used *int64, size int64) {
	s.mu.Lock()
	s.agyPendingHint = agyPendingUsageHint{
		pending: true,
		used:    used,
		size:    size,
	}
	ch := s.agyDrainCh
	active := s.agyPollCancel != nil
	s.mu.Unlock()
	if !active || ch == nil {
		s.runAgyCoalescedDrain(true)
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *Session) runAgyCoalescedDrain(forceLookup bool) bool {
	s.mu.Lock()
	hint := s.agyPendingHint
	s.agyPendingHint = agyPendingUsageHint{}
	s.mu.Unlock()

	var used *int64
	var size int64
	if hint.pending {
		used = hint.used
		size = hint.size
		forceLookup = true
	}
	drained, prevWin := s.drainAgyTranscriptUsage(used, size, forceLookup)
	if hint.pending && !drained {
		normSize := s.normalizeContextWindow(hint.size)
		s.mu.Lock()
		sameCtx := s.turn.sawStepUsage &&
			(hint.used == nil || *hint.used <= 0 || *hint.used == s.lastContextTokens) &&
			(normSize <= 0 || normSize == prevWin)
		compacting := s.turn.isCompacting()
		s.mu.Unlock()
		if !sameCtx {
			usage := s.enrichACPUsage(buildUsageFromACP(
				acpUpdatePayload{Used: hint.used, Size: hint.size},
				isACPDisjointInputAgent(s.spec.Agent),
			))
			if usage != nil {
				if usage.TotalTokens > 0 {
					s.mu.Lock()
					if compacting {
						s.turn.lastContextTokens = usage.TotalTokens
					} else {
						s.lastContextTokens = usage.TotalTokens
					}
					s.mu.Unlock()
				}
				s.emit(adapters.SessionEvent{
					Kind:      adapters.EventUsage,
					SessionID: s.SessionID(),
					Usage:     usage,
				})
			}
		}
	}
	s.mu.Lock()
	shouldPredict := s.agyUsage != nil && !s.turn.isManualCompact &&
		len(s.toolCalls) == 0 && s.turn.pendingToolTokens > 0
	s.mu.Unlock()
	if shouldPredict {
		s.maybeStartAgyAutoCompaction()
	}
	return drained || hint.pending
}

func (s *Session) drainAgyManualCompactCheckpoint(ctx context.Context, tracker *agyTranscriptUsageTracker) {
	if tracker == nil {
		return
	}
	s.agyDrainMu.Lock()
	defer s.agyDrainMu.Unlock()
	_, _ = tracker.drain(true)
	if saw, _, _, _ := tracker.turnCheckpointUsage(); saw || !tracker.hasTranscriptFile() {
		return
	}
	deadline := time.Now().Add(agyCompactFlushWait)
	ticker := time.NewTicker(agyCompactFlushPoll)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_, _ = tracker.drain(true)
			if saw, _, _, _ := tracker.turnCheckpointUsage(); saw {
				return
			}
		}
	}
}

func (s *Session) agyAutoCompactThreshold() int64 {
	raw := lookupAgyEnv(s.cfg.Env, "AGY_CLI_AUTO_COMPACT_OVERRIDE")
	if raw == "" && strings.TrimSpace(s.cfg.WSLDistro) == "" {
		raw = strings.TrimSpace(os.Getenv("AGY_CLI_AUTO_COMPACT_OVERRIDE"))
	}
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
		return n
	}
	s.mu.Lock()
	win := s.contextWindow
	s.mu.Unlock()
	if win > 0 {
		return adapters.EffectiveProviderContextWindow("antigravity", win)
	}
	return adapters.AntigravityAutoCompactContextWindow
}

func estimateACPPromptRequestTokens(req adapters.PromptRequest) int64 {
	var textBytes int64
	var mediaCount int
	if req.Text != "" {
		textBytes += int64(len(req.Text))
	}
	for _, p := range req.Parts {
		if p.Type == "image" {
			mediaCount++
		} else if p.Text != "" {
			textBytes += int64(len(p.Text))
		}
	}
	var total int64
	if textBytes > 0 {
		total += (textBytes + 3) / 4
	}
	if mediaCount > 0 {
		total += int64(mediaCount) * agyImageTokenEst
	}
	return total
}

func (s *Session) maybeStartAgyAutoCompaction() {
	threshold := s.agyAutoCompactThreshold()
	if threshold <= 0 {
		return
	}
	s.mu.Lock()
	if s.agyUsage == nil || s.inFlightPrompts <= 0 || s.turn.isCompacting() || len(s.toolCalls) > 0 {
		s.mu.Unlock()
		return
	}
	baseTok := s.lastContextTokens
	projTok := baseTok + s.turn.pendingToolTokens
	if baseTok <= 0 || projTok < threshold {
		s.mu.Unlock()
		return
	}
	s.turn.autoCompacting = true
	if s.turn.preCompactTokens <= 0 {
		s.turn.preCompactTokens = baseTok
	}
	sessID := s.sessionID
	s.mu.Unlock()
	s.emit(adapters.SessionEvent{
		Kind:      adapters.EventCompactionStart,
		SessionID: sessID,
	})
}

func (s *Session) cancelPredictedAutoCompaction() {
	s.mu.Lock()
	if !s.turn.autoCompacting || s.turn.isManualCompact || s.turn.explicitCompacting {
		s.mu.Unlock()
		return
	}
	s.turn.autoCompacting = false
	s.turn.preCompactTokens = 0
	sessID := s.sessionID
	s.mu.Unlock()
	s.emit(adapters.SessionEvent{
		Kind:       adapters.EventCompaction,
		SessionID:  sessID,
		IsError:    true,
		StopReason: "cancelled",
	})
}

func (s *Session) settleAutoCompactionBeforeOutput(messageID string) {
	s.mu.Lock()
	if s.agyUsage == nil || s.turn.isManualCompact {
		s.mu.Unlock()
		return
	}
	msgID := strings.TrimSpace(messageID)
	newMsg := msgID != "" && msgID != s.turn.lastStreamMessageID
	if newMsg {
		s.turn.lastStreamMessageID = msgID
		s.turn.pendingToolTokens = 0
		clear(s.turn.countedToolIDs)
	}
	autoCompacting := s.turn.autoCompacting
	s.mu.Unlock()
	if autoCompacting {
		_, _ = s.drainAgyTranscriptUsage(nil, 0, true)
	} else if newMsg {
		s.scheduleAgyUsageDrain()
	}
	s.cancelPredictedAutoCompaction()
}

func (s *Session) drainAgyTranscriptUsage(usedOverride *int64, sizeOverride int64, forceLookup bool) (bool, int64) {
	s.agyDrainMu.Lock()
	defer s.agyDrainMu.Unlock()
	s.mu.Lock()
	tracker := s.agyUsage
	manualCompact := s.turn.isManualCompact
	prevWin := s.contextWindow
	s.mu.Unlock()
	if tracker == nil || s.loading.Load() {
		return false, prevWin
	}
	if manualCompact {
		_, _ = tracker.drainEventsWithLookup(true, forceLookup)
		return false, prevWin
	}
	evs, instr := tracker.drainEventsWithLookup(false, forceLookup)
	s.mu.Lock()
	if instr > 0 {
		s.instructionsTokens = instr
	} else if s.instructionsTokens > 0 {
		instr = s.instructionsTokens
	}
	if win := s.normalizeContextWindow(sizeOverride); win > 0 {
		s.contextWindow = win
	}
	ctxWin := s.normalizeContextWindow(s.contextWindow)
	sessID := s.sessionID
	s.mu.Unlock()
	if len(evs) == 0 {
		return false, prevWin
	}
	singlePlannerOnly := len(evs) == 1 && !evs[0].IsCheckpoint
	for _, ev := range evs {
		if ev.IsCheckpoint {
			compUsage := &adapters.TokenUsage{ContextWindow: ctxWin, ResetContext: true}
			afterTok := applyAgyCheckpointUsage(compUsage, instr, ev.PostCompactConv, ev.Session)
			if afterTok <= 0 && instr > 0 {
				afterTok = instr
			}
			compUsage.TotalTokens = afterTok
			s.mu.Lock()
			preTok := max(s.turn.preCompactTokens, ev.PreCompactTokens)
			if preTok <= 0 {
				preTok = ev.Step.Input + ev.Step.CacheRead + ev.Step.CacheWrite
			}
			s.turn.autoCompacting = false
			s.turn.explicitCompacting = false
			s.turn.preCompactTokens = 0
			s.turn.pendingToolTokens = 0
			clear(s.turn.countedToolIDs)
			s.turn.sawStepUsage = true
			s.turn.sawContextUpdate = true
			s.everSawUsageUpdate = true
			s.lastContextTokens = afterTok
			s.mu.Unlock()
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventCompaction,
				SessionID: sessID,
				ItemID:    fmt.Sprintf("agy-cp-%d", ev.StepIndex),
				Detail:    adapters.FormatCompactionDetail(preTok, afterTok),
				Usage:     compUsage,
			})
			continue
		}
		s.cancelPredictedAutoCompaction()
		tot := ev.Step.Input + ev.Step.CacheRead + ev.Step.CacheWrite + ev.Step.Output
		var used *int64
		if singlePlannerOnly && usedOverride != nil && *usedOverride > 0 {
			used = usedOverride
			tot = *usedOverride
		}
		s.mu.Lock()
		s.turn.sawStepUsage = true
		s.turn.sawContextUpdate = true
		s.everSawUsageUpdate = true
		if tot > 0 {
			s.lastContextTokens = tot
		}
		s.mu.Unlock()
		u := buildAgyStepTokenUsage(sessID, ev.agyStepUsage, instr, ctxWin, used)
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventUsage,
			SessionID: sessID,
			Usage:     u,
		})
	}
	return true, prevWin
}

func (s *Session) handleToolUpdate(u acpUpdatePayload, parsed acpParsedContent) {
	rawIn, rawOut := u.RawInput, u.RawOutput
	if s.spec.Agent == "antigravity" {
		rawIn, rawOut = NormalizeAntigravityToolUpdate(rawIn, rawOut)
	}

	terminal, statusFailed := isTerminalToolStatus(u.Status)
	evKind := adapters.EventToolUpdate
	if terminal {
		evKind = adapters.EventToolEnd
	} else if u.SessionUpdate == "tool_call" {
		evKind = adapters.EventToolStart
	}

	s.mu.Lock()
	var cachedName, cachedPath, prevText, prevPlanKey, sessID string
	var cachedIn json.RawMessage
	sessID = s.sessionID
	if s.toolCalls != nil {
		if cache := s.toolCalls[u.ToolCallID]; cache != nil {
			cachedName = cache.name
			cachedPath = cache.filePath
			cachedIn = cache.rawInput
			prevText = cache.emittedText
			prevPlanKey = cache.planKey
		}
	}
	s.mu.Unlock()

	if isEmptyJSONObject(rawIn) && len(cachedIn) > 0 {
		rawIn = cachedIn
	}
	inputMap := parseRawInputMap(rawIn)
	rawIn, inputMap = enrichInputWithLocationMap(rawIn, inputMap, u.Locations)
	toolName := resolveACPToolName(u, cachedName)
	filePath := extractToolFilePathFromMap(parsed.Diffs, u.Locations, inputMap, cachedPath)

	contentText := parsed.joinedText()
	delta := ""
	replaceOutput := false
	nextText := prevText
	if contentText != "" {
		if prevText == "" {
			delta = contentText
			nextText = contentText
		} else if strings.HasPrefix(contentText, prevText) {
			delta = contentText[len(prevText):]
			nextText = contentText
		} else if contentText != prevText {
			delta = contentText
			replaceOutput = true
			nextText = contentText
		}
	}

	exitCode, outErr := extractExitCodeAndError(rawOut)
	isErr := statusFailed || outErr

	var planSteps []adapters.PlanStep
	emitPlan := false
	nextPlanKey := prevPlanKey
	if !isErr && !isACPChildToolCallID(u.ToolCallID, sessID) {
		if steps, ok := adapters.ExtractPlanStepsFromTool(toolName, rawIn); ok {
			key := planStepsFingerprint(steps)
			if key != prevPlanKey {
				planSteps = steps
				emitPlan = true
				nextPlanKey = key
			}
		}
	}

	if u.ToolCallID != "" {
		s.mu.Lock()
		if s.toolCalls == nil {
			s.toolCalls = make(map[string]*acpToolCache)
		}
		if terminal {
			delete(s.toolCalls, u.ToolCallID)
		} else {
			if len(s.toolCalls) >= maxToolCacheEntries && s.toolCalls[u.ToolCallID] == nil {
				clear(s.toolCalls)
			}
			s.toolCalls[u.ToolCallID] = &acpToolCache{
				name:        toolName,
				filePath:    filePath,
				rawInput:    rawIn,
				emittedText: nextText,
				planKey:     nextPlanKey,
			}
		}
		s.mu.Unlock()
	}

	if len(rawOut) == 0 && contentText != "" {
		if b, err := json.Marshal(map[string]any{"output": contentText}); err == nil {
			rawOut = b
		}
	}

	diffPath, diffPatch, added, removed := buildDiffFromACPBlocks(parsed.Diffs)
	if diffPatch == "" {
		diffPath, diffPatch, added, removed = adapters.ExtractToolInputDiffMap(toolName, filePath, inputMap)
	}
	if diffPatch == "" && len(rawOut) > 0 && !isErr {
		outPath, outPatch, outAdd, outRem := adapters.ExtractToolOutputDiff(filePath, rawOut)
		if outPatch != "" {
			diffPath, diffPatch, added, removed = outPath, outPatch, outAdd, outRem
		}
	}
	if filePath == "" && diffPath != "" {
		filePath = diffPath
	}

	s.emit(adapters.SessionEvent{
		Kind:          evKind,
		SessionID:     s.SessionID(),
		ItemID:        u.ToolCallID,
		ToolName:      toolName,
		Delta:         delta,
		ReplaceOutput: replaceOutput,
		RawInput:      rawIn,
		RawOutput:     rawOut,
		IsError:       isErr,
		FilePath:      filePath,
		DiffPatch:     diffPatch,
		Added:         added,
		Removed:       removed,
		ExitCode:      exitCode,
	})
	if emitPlan {
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventPlan,
			SessionID: s.SessionID(),
			Plan:      planSteps,
		})
	}
	if s.subTail != nil {
		s.subTail.observeToolWithInput(u.ToolCallID, toolName, rawIn, rawOut)
	}
	if terminal {
		s.observeCompletedToolForAgyAutoCompact(u.ToolCallID, max(len(rawOut), len(contentText), len(diffPatch)))
	}
}

func (s *Session) observeCompletedToolForAgyAutoCompact(toolCallID string, outBytes int) {
	s.mu.Lock()
	if s.agyUsage == nil || s.turn.isManualCompact {
		s.mu.Unlock()
		return
	}
	if toolCallID == "" || !s.turn.countedToolIDs[toolCallID] {
		if toolCallID != "" {
			if s.turn.countedToolIDs == nil {
				s.turn.countedToolIDs = make(map[string]bool)
			}
			s.turn.countedToolIDs[toolCallID] = true
		}
		s.turn.pendingToolTokens += (int64(max(outBytes, 0))+3)/4 + agyAutoCompactStepOverhead
	}
	ready := len(s.toolCalls) == 0
	s.mu.Unlock()
	if ready {
		s.maybeStartAgyAutoCompaction()
		s.scheduleAgyUsageDrain()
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
			return acpCancelledOutcome(), nil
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

func acpCancelledOutcome() map[string]any {
	return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
}

func acpSelectedOutcome(optionID string) map[string]any {
	return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": optionID}}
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
			return acpSelectedOutcome(optID), nil
		}
	}
	if s.cfg.OnInboundRequest == nil {
		return acpCancelledOutcome(), nil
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
		return acpCancelledOutcome(), nil
	}
	optID := dec.OptionID
	if optID == "" {
		optID = pickAllowOnceOption(params)
	}
	if optID == "" {
		return acpCancelledOutcome(), nil
	}
	return acpSelectedOutcome(optID), nil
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
	if err != nil || dec.Cancel {
		return map[string]any{"action": "cancel"}, nil
	}
	if !dec.Allow {
		return map[string]any{"action": "decline"}, nil
	}
	content := dec.FormResponse
	if content == nil {
		content = map[string]any{}
	}
	return map[string]any{"action": "accept", "content": content}, nil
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
	if mapped := adapters.MapTransportErr(err); errors.Is(mapped, adapters.ErrTransportClosed) {
		return mapped
	}
	var rpcErr *jsonlrpc.RPCError
	if errors.As(err, &rpcErr) && rpcErr.Code == CodeAuthRequired {
		return fmt.Errorf("%w: %s", ErrAuthRequired, rpcErr.Message)
	}
	return err
}

func isACPSessionRestoreFailure(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, ErrAuthRequired) ||
		errors.Is(err, adapters.ErrTransportClosed) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var rpcErr *jsonlrpc.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code == CodeAuthRequired {
		return false
	}
	return !isTemporaryACPError(rpcErr)
}

func isTemporaryACPError(rpcErr *jsonlrpc.RPCError) bool {
	if rpcErr == nil {
		return false
	}
	if rpcErr.Code == -32603 && len(rpcErr.Data) > 0 {
		var meta struct {
			ErrorName string `json:"errorName"`
		}
		if json.Unmarshal(rpcErr.Data, &meta) == nil {
			switch meta.ErrorName {
			case "ServerUnavailable", "CatalogNotReady", "ServiceUnavailableError":
				return true
			}
		}
	}
	msg := strings.ToLower(strings.TrimSpace(rpcErr.Message))
	if msg == "session_busy" || strings.Contains(msg, "when the session is idle") {
		return true
	}
	for _, needle := range []string{"rate limit", "service unavailable", "temporarily unavailable"} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}
