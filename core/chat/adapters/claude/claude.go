// Package claude implements NeoWarp's pure-Go Claude Code stream-json adapter
// (zero Node SDK dependency).
package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	// DefaultControlTimeout bounds outbound Claude control_request calls.
	DefaultControlTimeout = 30 * time.Second
	// MinEffortFlagVersion is the oldest Claude Code supporting --effort.
	MinEffortFlagVersion = "2.1.38"
	// MinThinkingDisplayVersion is the oldest Claude Code supporting --thinking-display.
	MinThinkingDisplayVersion = "2.1.94"
	// MinAwaitInitializeVersion is the oldest Claude Code supporting --await-initialize.
	MinAwaitInitializeVersion = "2.1.326"
)

var (
	ErrBuiltInCommandBlocked = errors.New("claude: built-in /clear, /reset, and /new are blocked in structured chat")
	ErrInvalidLaunchArg      = errors.New("claude: invalid launch argument")
	ErrReadOnlyModeLocked    = errors.New("claude: cannot change permission mode during a read-only run")
)

var (
	claudeOwnedFlags = map[string]bool{
		"print": true, "input-format": true, "output-format": true, "json-schema": true,
		"verbose": true, "resume": true, "continue": true, "session-id": true,
		"fork-session": true, "resume-session-at": true, "resume-drops-turn": true,
		"no-session-persistence": true, "session-mirror": true, "await-initialize": true,
		"permission-mode": true, "dangerously-skip-permissions": true,
		"allow-dangerously-skip-permissions": true, "permission-prompt-tool": true,
		"permission-prompts": true, "allowedTools": true, "allowed-tools": true,
		"disallowedTools": true, "disallowed-tools": true, "replay-user-messages": true,
		"include-partial-messages": true, "setting-sources": true, "system-prompt": true,
		"system-prompt-file": true, "append-system-prompt": true, "append-system-prompt-file": true,
		"tools": true, "settings": true, "mcp-config": true, "strict-mcp-config": true,
	}
	claudeShortFlags = map[string]string{
		"-m": "model", "-d": "debug", "-p": "print",
		"-r": "resume", "-c": "continue", "-h": "help", "-v": "version",
	}
	claudeUserAnsweredTools = map[string]bool{
		"AskUserQuestion": true,
		"ExitPlanMode":    true,
	}
	claudeBlockedCommands = map[string]bool{
		"/clear": true, "/reset": true, "/new": true,
	}
	claudeReadOnlyDisallowedTools = []string{
		"Write", "Edit", "MultiEdit", "NotebookEdit", "Task", "WebFetch", "WebSearch",
	}
	claudeLookAroundAllowedTools = map[string]bool{
		"Read": true, "Grep": true, "Glob": true, "LS": true,
	}
	windowsCmdShims = map[string]bool{
		"npx": true, "npm": true, "pnpm": true, "pnpx": true, "yarn": true,
	}
	reCmdSpecial = regexp.MustCompile(`[&|<>^()%]`)
)

// NeedsUserInteraction reports whether toolName or requiresUserInteraction
// requires an explicit human answer and must NEVER be auto-approved.
func NeedsUserInteraction(toolName string, requiresUserInteraction bool) bool {
	return claudeUserAnsweredTools[toolName] || requiresUserInteraction
}

func IsBlockedBuiltInCommand(prompt string) bool {
	fields := strings.Fields(strings.TrimSpace(prompt))
	if len(fields) == 0 {
		return false
	}
	return claudeBlockedCommands[strings.ToLower(fields[0])]
}

// FilterLaunchArgs strips all host-owned Claude CLI flags while retaining
// repeatable --add-dir values and safe passthrough options.
func FilterLaunchArgs(tokens []string) (extra []string, addDirs []string, err error) {
	seen := make(map[string]bool)
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok == "--" {
			break
		}
		sep := strings.IndexByte(tok, '=')
		rawFlag := tok
		if sep >= 0 {
			rawFlag = tok[:sep]
		}
		var flag string
		if strings.HasPrefix(rawFlag, "--") {
			flag = rawFlag[2:]
		} else {
			flag = claudeShortFlags[rawFlag]
		}
		if flag == "" || flag == "help" || flag == "version" {
			continue
		}
		var vals []string
		if sep >= 0 {
			vals = append(vals, tok[sep+1:])
		}
		for i+1 < len(tokens) && !strings.HasPrefix(tokens[i+1], "-") {
			i++
			vals = append(vals, tokens[i])
		}
		if claudeOwnedFlags[flag] {
			continue
		}
		if flag == "add-dir" {
			if len(vals) == 0 {
				return nil, nil, fmt.Errorf("%w: --add-dir missing value", ErrInvalidLaunchArg)
			}
			addDirs = append(addDirs, vals...)
			continue
		}
		if seen[flag] || len(vals) > 1 {
			return nil, nil, fmt.Errorf("%w: --%s specified multiple times", ErrInvalidLaunchArg, flag)
		}
		seen[flag] = true
		if len(vals) == 1 {
			extra = append(extra, "--"+flag, vals[0])
		} else {
			extra = append(extra, "--"+flag)
		}
	}
	return extra, addDirs, nil
}

func BuildLaunchArgs(cfg adapters.SessionConfig) ([]string, error) {
	extra, extraDirs, err := FilterLaunchArgs(cfg.ExtraArgs)
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, len(cfg.PrefixArgs)+len(extra)+24)
	args = append(args, cfg.PrefixArgs...)
	args = append(args,
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		"--replay-user-messages",
	)
	if cfg.CLIVersion != "" {
		if adapters.CompareVersions(cfg.CLIVersion, MinThinkingDisplayVersion) >= 0 {
			args = append(args, "--thinking-display", "summarized")
		}
		if adapters.CompareVersions(cfg.CLIVersion, MinAwaitInitializeVersion) >= 0 {
			args = append(args, "--await-initialize")
		}
		if cfg.Effort != "" && adapters.CompareVersions(cfg.CLIVersion, MinEffortFlagVersion) >= 0 {
			args = append(args, "--effort", cfg.Effort)
		}
	}
	if cfg.Model != "" {
		args = append(args, "--model", cfg.Model)
	}
	if cfg.ForkFromID != "" && cfg.ResumeAtID != "" {
		args = append(args, "--resume", cfg.ForkFromID, "--resume-session-at", cfg.ResumeAtID, "--fork-session")
	} else if cfg.ForkFromID != "" {
		args = append(args, "--resume", cfg.ForkFromID, "--fork-session")
	} else if cfg.SessionID != "" {
		args = append(args, "--resume", cfg.SessionID)
	}
	if cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		args = append(args, "--no-session-persistence",
			"--disallowedTools", strings.Join(claudeReadOnlyDisallowedTools, ","))
		if cfg.ReadOnlyMode == adapters.ReadOnlyToolFree {
			args = append(args, "--tools", "", "--strict-mcp-config",
				"--settings", `{"disableAllHooks":true}`)
		}
	}
	for _, dir := range append(append([]string(nil), cfg.AdditionalDirs...), extraDirs...) {
		if strings.TrimSpace(dir) != "" {
			args = append(args, "--add-dir", dir)
		}
	}
	args = append(args, extra...)
	return args, nil
}

// BuildEnv cleans inherited CLAUDE_CONFIG_DIR (never pinning default ~/.claude)
// and injects required Claude stream-json session-state environment variables.
func BuildEnv(base []string, cfg adapters.SessionConfig, goos string) []string {
	overrides, deletes := buildEnvOverlay(cfg)
	return procspawn.OverlayEnv(base, overrides, deletes, goos == "windows")
}

func buildEnvOverlay(cfg adapters.SessionConfig) (map[string]string, []string) {
	deletes := append([]string{"CLAUDE_CONFIG_DIR"}, cfg.EnvToDelete...)
	overrides := make(map[string]string, len(cfg.Env)+3)
	for k, v := range cfg.Env {
		if strings.EqualFold(k, "CLAUDE_CONFIG_DIR") {
			continue
		}
		overrides[k] = v
	}
	if strings.TrimSpace(cfg.AccountHome) != "" {
		overrides["CLAUDE_CONFIG_DIR"] = strings.TrimSpace(cfg.AccountHome)
	}
	overrides["CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS"] = "1"
	overrides["CLAUDE_CODE_ENABLE_BG_SHELL_PRESSURE_REAP"] = "1"
	return overrides, deletes
}

// BuildUserMessage builds a Claude stream-json user message with all image
// blocks strictly ordered before a single newline-merged trailing text block.
func BuildUserMessage(req adapters.PromptRequest, sessionID string) (map[string]any, error) {
	if IsBlockedBuiltInCommand(req.Text) {
		return nil, ErrBuiltInCommandBlocked
	}
	var images []map[string]any
	var texts []string
	for _, p := range req.Parts {
		if p.Type == "image" && p.Data != "" {
			images = append(images, map[string]any{
				"type": "image",
				"source": map[string]any{
					"type":       "base64",
					"media_type": p.MIMEType,
					"data":       p.Data,
				},
			})
		} else if p.Text != "" {
			if IsBlockedBuiltInCommand(p.Text) {
				return nil, ErrBuiltInCommandBlocked
			}
			texts = append(texts, p.Text)
		}
	}
	if req.Text != "" {
		if adapters.IsSlashCommand(req.Text) && len(texts) > 0 {
			texts = append([]string{req.Text}, texts...)
		} else {
			texts = append(texts, req.Text)
		}
	}

	content := make([]map[string]any, 0, len(images)+1)
	content = append(content, images...)
	if len(texts) > 0 {
		content = append(content, map[string]any{
			"type": "text",
			"text": strings.Join(texts, "\n"),
		})
	}
	msg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
	if sessionID != "" {
		msg["session_id"] = sessionID
	}
	if req.Steer {
		msg["priority"] = "now"
	}
	return msg, nil
}

type Adapter struct {
	Command string
}

func (a *Adapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{
		AdapterID:           "claude-stream-json",
		Provider:            "claude",
		ProtocolTier:        rpcv1.ProtocolTierOfficialRPC,
		ProtocolVersion:     "stream-json",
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

type controlReply struct {
	Subtype  string          `json:"subtype"`
	Response json.RawMessage `json:"response,omitempty"`
	Error    string          `json:"error,omitempty"`
}

type inboundCancel struct {
	cancel context.CancelFunc
}

type claudeStreamBlock struct {
	blockType string
	id        string
	name      string
	inputJSON strings.Builder
}

type claudeStreamScope struct {
	currentMsgID     string
	streamedText     bool
	streamedThinking bool
	streamBlocks     map[int]*claudeStreamBlock
	emittedTools     map[string]bool
	toolNames        map[string]string
}

type claudePendingTaskTool struct {
	name  string
	input json.RawMessage
}

type claudeTaskTracker struct {
	order       []string
	byID        map[string]adapters.PlanStep
	pending     map[string]claudePendingTaskTool
	emittedTodo map[string]string
}

func (tr *claudeTaskTracker) reset() {
	tr.order = nil
	clear(tr.byID)
	clear(tr.pending)
	clear(tr.emittedTodo)
}

func (tr *claudeTaskTracker) snapshot() []adapters.PlanStep {
	out := make([]adapters.PlanStep, 0, len(tr.order))
	for _, id := range tr.order {
		if st, ok := tr.byID[id]; ok {
			out = append(out, st)
		}
	}
	return out
}

func (tr *claudeTaskTracker) setOrdered(id string, step adapters.PlanStep) {
	if tr.byID == nil {
		tr.byID = make(map[string]adapters.PlanStep)
	}
	if _, exists := tr.byID[id]; !exists {
		tr.order = append(tr.order, id)
	}
	tr.byID[id] = step
}

func (tr *claudeTaskTracker) deleteID(id string) {
	if _, exists := tr.byID[id]; !exists {
		return
	}
	delete(tr.byID, id)
	for i, cur := range tr.order {
		if cur == id {
			tr.order = append(tr.order[:i], tr.order[i+1:]...)
			break
		}
	}
}

func (tr *claudeTaskTracker) observeToolUse(toolID, name string, rawIn json.RawMessage) ([]adapters.PlanStep, bool) {
	switch name {
	case "TodoWrite", "todo_write":
		steps, ok := adapters.ExtractPlanStepsFromTool(name, rawIn)
		if !ok {
			return nil, false
		}
		fpBytes, _ := json.Marshal(steps)
		fp := string(fpBytes)
		if tr.emittedTodo == nil {
			tr.emittedTodo = make(map[string]string)
		}
		if toolID != "" && tr.emittedTodo[toolID] == fp {
			return nil, false
		}
		if toolID != "" {
			tr.emittedTodo[toolID] = fp
		}
		tr.order = tr.order[:0]
		clear(tr.byID)
		for i, st := range steps {
			tr.setOrdered(fmt.Sprintf("todo:%d", i), st)
		}
		return tr.snapshot(), true
	case "TaskCreate", "TaskUpdate", "TaskList":
		if toolID != "" {
			if tr.pending == nil {
				tr.pending = make(map[string]claudePendingTaskTool)
			}
			tr.pending[toolID] = claudePendingTaskTool{name: name, input: bytes.Clone(rawIn)}
		}
	}
	return nil, false
}

func (tr *claudeTaskTracker) observeToolResult(
	toolID string,
	isErr bool,
	resultText string,
	rawResult json.RawMessage,
) ([]adapters.PlanStep, bool) {
	call, ok := tr.pending[toolID]
	if !ok {
		return nil, false
	}
	delete(tr.pending, toolID)
	if isErr {
		return nil, false
	}
	var inMap, resMap map[string]any
	if len(call.input) > 0 {
		_ = json.Unmarshal(call.input, &inMap)
	}
	if len(bytes.TrimSpace(rawResult)) > 0 {
		_ = json.Unmarshal(rawResult, &resMap)
	}
	if okFlag, exists := resMap["success"].(bool); exists && !okFlag {
		return nil, false
	}
	switch call.name {
	case "TaskCreate":
		var id, subject string
		if tm, ok := resMap["task"].(map[string]any); ok {
			id = firstClaudeString(tm, "id")
			subject = firstClaudeString(tm, "subject")
		}
		if id == "" {
			id = firstClaudeString(resMap, "taskId", "id")
		}
		if id == "" || subject == "" {
			if pID, pSub, ok := parseClaudeTaskCreatedText(resultText); ok {
				if id == "" {
					id = pID
				}
				if subject == "" {
					subject = pSub
				}
			}
		}
		if subject == "" {
			subject = firstClaudeString(inMap, "subject", "title")
		}
		if id == "" || subject == "" {
			return nil, false
		}
		tr.setOrdered(id, adapters.PlanStep{Content: subject, Status: "pending"})
		return tr.snapshot(), true
	case "TaskUpdate":
		id := firstClaudeString(inMap, "taskId", "id")
		if id == "" {
			id = firstClaudeString(resMap, "taskId", "id")
		}
		cur, exists := tr.byID[id]
		if id == "" || !exists {
			return nil, false
		}
		rawStatus := firstClaudeString(inMap, "status")
		if rawStatus == "" {
			if sc, ok := resMap["statusChange"].(map[string]any); ok {
				rawStatus = firstClaudeString(sc, "to")
			}
		}
		if strings.EqualFold(rawStatus, "deleted") {
			tr.deleteID(id)
			return tr.snapshot(), true
		}
		if subj := firstClaudeString(inMap, "subject", "title"); subj != "" {
			cur.Content = subj
		}
		if rawStatus != "" {
			cur.Status = adapters.NormalizePlanStepStatus(rawStatus)
		}
		tr.byID[id] = cur
		return tr.snapshot(), true
	case "TaskList":
		rawTasks, ok := resMap["tasks"].([]any)
		if !ok {
			return nil, false
		}
		tr.order = tr.order[:0]
		clear(tr.byID)
		for _, item := range rawTasks {
			tm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			id := firstClaudeString(tm, "id", "taskId")
			subj := firstClaudeString(tm, "subject", "content", "title")
			rawSt := firstClaudeString(tm, "status")
			if id == "" || subj == "" || strings.EqualFold(rawSt, "deleted") {
				continue
			}
			tr.setOrdered(id, adapters.PlanStep{
				Content: subj,
				Status:  adapters.NormalizePlanStepStatus(rawSt),
			})
		}
		return tr.snapshot(), true
	}
	return nil, false
}

func firstClaudeString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func parseClaudeTaskCreatedText(text string) (string, string, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "Task #") {
		return "", "", false
	}
	rest := trimmed[len("Task #"):]
	const marker = " created successfully: "
	idx := strings.Index(rest, marker)
	if idx <= 0 {
		return "", "", false
	}
	id := strings.TrimSpace(rest[:idx])
	subj := strings.TrimSpace(rest[idx+len(marker):])
	if id == "" || subj == "" {
		return "", "", false
	}
	return id, subj, true
}

type Session struct {
	peer          *jsonlrpc.Peer
	proc          *procutil.JobProcess
	cfg           adapters.SessionConfig
	sessionCtx    context.Context
	sessionCancel context.CancelFunc
	nextCtrlID    atomic.Int64
	pending       *jsonlrpc.PendingTable[controlReply]
	loss          adapters.LossGuard
	permMu        sync.Mutex

	mu                sync.Mutex
	sessionID         string
	lastTitle         string
	pendingTitle      string
	hasPendingTitle   bool
	mode              adapters.PermissionMode
	planMode          bool
	activeModel       string
	effort            string
	contextWindow     int64
	lastStepUsage     *adapters.TokenUsage
	compacting        bool
	compactedInTurn   bool
	compactPromptTurn bool
	turnHadTools      bool
	msgSpeed          adapters.StreamSpeedTracker
	inbound           map[string]*inboundCancel
	turnActive        bool
	turnID            string
	mainScope         claudeStreamScope
	subScopes         map[string]*claudeStreamScope
	commands          []adapters.SlashCommand
	tasks             claudeTaskTracker
}

var _ adapters.TitleSetter = (*Session)(nil)

func (sc *claudeStreamScope) ensureMaps() {
	if sc.streamBlocks == nil {
		sc.streamBlocks = make(map[int]*claudeStreamBlock)
	}
	if sc.emittedTools == nil {
		sc.emittedTools = make(map[string]bool)
	}
	if sc.toolNames == nil {
		sc.toolNames = make(map[string]string)
	}
}

func (sc *claudeStreamScope) reset(clearToolNames bool) {
	sc.currentMsgID = ""
	sc.streamedText = false
	sc.streamedThinking = false
	clear(sc.streamBlocks)
	clear(sc.emittedTools)
	if clearToolNames {
		clear(sc.toolNames)
	}
}

func (s *Session) scopeLocked(parentID string) *claudeStreamScope {
	if parentID == "" {
		s.mainScope.ensureMaps()
		return &s.mainScope
	}
	if s.subScopes == nil {
		s.subScopes = make(map[string]*claudeStreamScope)
	}
	sc := s.subScopes[parentID]
	if sc == nil {
		sc = &claudeStreamScope{}
		sc.ensureMaps()
		s.subScopes[parentID] = sc
	}
	return sc
}

func (s *Session) ListCommands(_ context.Context) ([]adapters.SlashCommand, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.commands), nil
}

func (a *Adapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	cmdName := adapters.ResolveCommand(cfg.Command, a.Command, "claude")
	wslDistro := strings.TrimSpace(cfg.WSLDistro)
	if strings.TrimSpace(cfg.CLIVersion) == "" {
		cfg.CLIVersion = probeClaudeCLIVersion(ctx, cmdName, wslDistro)
	}
	args, err := BuildLaunchArgs(cfg)
	if err != nil {
		return nil, err
	}
	envOverlay, envToDelete := buildEnvOverlay(cfg)

	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	piped, err := procspawn.StartPiped(nil, procspawn.LaunchSpec{
		Program:     cmdName,
		Args:        args,
		Dir:         cfg.CWD,
		EnsureDir:   cfg.EnsureCWD,
		WSLDistro:   wslDistro,
		EnvOverlay:  envOverlay,
		EnvToDelete: envToDelete,
	})
	if err != nil {
		return nil, err
	}

	sess, err := OpenWithStream(ctx, piped.Stdout, piped.Stdin, piped.Process, cfg)
	if err != nil {
		_ = piped.Close()
		return nil, err
	}
	return sess, nil
}

func probeClaudeCLIVersion(ctx context.Context, cmdName, wslDistro string) string {
	return adapters.CachedCLIVersion(cmdName, wslDistro, func() string {
		vCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var out bytes.Buffer
		jp, err := procspawn.Start(vCtx, procspawn.LaunchSpec{
			Program:   cmdName,
			Args:      []string{"--version"},
			WSLDistro: wslDistro,
			Stdout:    &out,
		})
		if err != nil {
			return ""
		}
		_ = jp.Wait()
		_ = jp.Close()
		return adapters.ExtractVersion(out.String())
	})
}

func OpenWithStream(
	ctx context.Context,
	r io.Reader,
	w io.WriteCloser,
	proc *procutil.JobProcess,
	cfg adapters.SessionConfig,
) (*Session, error) {
	mode := cfg.PermissionMode
	if mode == "" {
		mode = adapters.PermissionAsk
	}
	sessCtx, sessCancel := context.WithCancel(context.Background())
	s := &Session{
		proc:          proc,
		cfg:           cfg,
		sessionCtx:    sessCtx,
		sessionCancel: sessCancel,
		sessionID:     cfg.SessionID,
		mode:          mode,
		activeModel:   strings.TrimSpace(cfg.Model),
		effort:        strings.TrimSpace(cfg.Effort),
		contextWindow: claudeContextWindowHint(cfg.Model),
		pending:       jsonlrpc.NewPendingTable[controlReply](),
		inbound:       make(map[string]*inboundCancel),
	}
	s.mainScope.ensureMaps()
	s.peer = jsonlrpc.NewPeerPaused(r, w, jsonlrpc.StreamCloser(r, w), jsonlrpc.Config{
		OnRawLine: s.handleRawLine,
		OnClose:   s.onPeerClose,
	})
	s.peer.Start()

	initReq := map[string]any{}
	if cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		initReq["hooks"] = map[string]any{
			"PreToolUse": []map[string]any{{"hookCallbackIds": []string{"neowarp-pre-tool-use"}}},
		}
	}
	if len(cfg.MCPServers) > 0 && cfg.ReadOnlyMode == adapters.ReadOnlyNone {
		mcpOS := runtime.GOOS
		if strings.TrimSpace(cfg.WSLDistro) != "" {
			mcpOS = "linux"
		}
		if mcpMap := BuildMCPConfig(cfg.MCPServers, mcpOS); len(mcpMap) > 0 {
			initReq["mcpServers"] = mcpMap
		}
	}
	if _, err := s.ControlRequest(ctx, "initialize", initReq); err != nil {
		s.loss.MarkClosing()
		sessCancel()
		_ = s.peer.Close()
		return nil, err
	}
	if strings.TrimSpace(cfg.SessionID) != "" && strings.TrimSpace(cfg.WSLDistro) == "" {
		if title := readClaudeSessionTitle(cfg.CWD, cfg.AccountHome, cfg.SessionID); title != "" {
			s.emitTitleIfChanged(title)
		}
	}
	return s, nil
}

// BuildMCPConfig formats servers for Claude Code's stream-json initialize
// control_request mcpServers map, including stdio type, env, and Windows .cmd wrapping.
func BuildMCPConfig(servers []adapters.MCPServerSpec, goos string) map[string]any {
	out := make(map[string]any, len(servers))
	for _, srv := range servers {
		if strings.TrimSpace(srv.Name) == "" {
			continue
		}
		if srv.URL != "" {
			entry := map[string]any{
				"type": "http",
				"url":  srv.URL,
			}
			if len(srv.Headers) > 0 {
				entry["headers"] = maps.Clone(srv.Headers)
			}
			out[srv.Name] = entry
			continue
		}
		if srv.Command != "" {
			cmd, args := wrapStdioCommand(srv.Command, srv.Args, goos)
			entry := map[string]any{
				"type":    "stdio",
				"command": cmd,
				"args":    args,
			}
			if len(srv.Env) > 0 {
				entry["env"] = maps.Clone(srv.Env)
			}
			out[srv.Name] = entry
		}
	}
	return out
}

func wrapStdioCommand(command string, args []string, goos string) (string, []string) {
	if goos == "windows" && windowsCmdShims[strings.ToLower(strings.TrimSpace(command))] {
		out := make([]string, 0, len(args)+2)
		out = append(out, "/c", command)
		for _, a := range args {
			if a == "" || strings.ContainsAny(a, " \t\r\n\"") {
				out = append(out, strings.ReplaceAll(a, "%", "^%"))
			} else {
				out = append(out, reCmdSpecial.ReplaceAllString(a, "^^^$0"))
			}
		}
		return "cmd", out
	}
	cp := make([]string, len(args))
	copy(cp, args)
	return command, cp
}

func (s *Session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// ControlRequest sends a bidirectional Claude control_request and waits for control_response.
func (s *Session) ControlRequest(ctx context.Context, subtype string, fields map[string]any) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultControlTimeout)
		defer cancel()
	}
	reqID := "ctrl-" + strconv.FormatInt(s.nextCtrlID.Add(1), 10)
	reqBody := make(map[string]any, len(fields)+1)
	maps.Copy(reqBody, fields)
	reqBody["subtype"] = subtype

	rep, err := s.pending.Await(ctx, s.peer, reqID, func() error {
		return s.peer.SendRaw(map[string]any{
			"type":       "control_request",
			"request_id": reqID,
			"request":    reqBody,
		})
	})
	if err != nil {
		return nil, mapClaudeTransportErr(err)
	}
	return decodeControlReply(subtype, rep)
}

func mapClaudeTransportErr(err error) error {
	if errors.Is(err, jsonlrpc.ErrPeerClosed) {
		return fmt.Errorf("%w: %w", adapters.ErrTransportClosed, err)
	}
	return err
}

func decodeControlReply(subtype string, rep controlReply) (json.RawMessage, error) {
	if rep.Subtype == "error" || rep.Error != "" {
		return nil, fmt.Errorf("claude %s: %s", subtype, rep.Error)
	}
	return rep.Response, nil
}

// Send writes a formatted Claude user NDJSON message (enforcing image ordering and blocking /clear).
func (s *Session) Send(ctx context.Context, req adapters.PromptRequest) error {
	msg, err := BuildUserMessage(req, s.SessionID())
	if err != nil {
		return err
	}
	if !req.Steer && s.cfg.ReadOnlyMode == adapters.ReadOnlyNone {
		wantPlan := s.cfg.PlanMode
		if req.PlanMode != nil {
			wantPlan = *req.PlanMode
		}
		if err := s.syncPlanMode(ctx, wantPlan); err != nil {
			return err
		}
	}
	isCompact := !req.Steer && adapters.IsCompactCommand(req.Text)
	if err := mapClaudeTransportErr(s.peer.SendRaw(msg)); err != nil {
		return err
	}
	if !req.Steer {
		tid := s.ensureTurnStarted("")
		if isCompact {
			s.mu.Lock()
			s.compactPromptTurn = true
			s.compacting = true
			s.mu.Unlock()
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventCompactionStart,
				SessionID: s.SessionID(),
				TurnID:    tid,
			})
		}
	}
	return nil
}

func (s *Session) syncPlanMode(ctx context.Context, wantPlan bool) error {
	s.permMu.Lock()
	defer s.permMu.Unlock()
	s.mu.Lock()
	curPlan := s.planMode
	curMode := s.mode
	s.mu.Unlock()
	if wantPlan == curPlan {
		return nil
	}
	wireMode := mapClaudeMode(curMode)
	if wantPlan {
		wireMode = "plan"
	}
	if _, err := s.ControlRequest(ctx, "set_permission_mode", map[string]any{"mode": wireMode}); err != nil {
		return err
	}
	s.mu.Lock()
	s.planMode = wantPlan
	s.mu.Unlock()
	return nil
}

func (s *Session) Interrupt(ctx context.Context) error {
	_, err := s.ControlRequest(ctx, "interrupt", map[string]any{"cancelQueued": true})
	return err
}

func (s *Session) SetModel(ctx context.Context, model, effort string) error {
	trimmedModel := strings.TrimSpace(model)
	trimmedEffort := strings.TrimSpace(effort)
	if trimmedModel != "" {
		if _, err := s.ControlRequest(ctx, "set_model", map[string]any{"model": trimmedModel}); err != nil {
			return err
		}
		s.mu.Lock()
		s.activeModel = trimmedModel
		s.contextWindow = claudeContextWindowHint(trimmedModel)
		s.mu.Unlock()
	}
	if trimmedEffort != "" {
		s.mu.Lock()
		prevEffort := s.effort
		s.mu.Unlock()
		settings := map[string]any{"effortLevel": trimmedEffort}
		if strings.EqualFold(trimmedEffort, "ultracode") {
			settings["effortLevel"] = "xhigh"
			settings["ultracode"] = true
		} else if strings.EqualFold(prevEffort, "ultracode") {
			settings["ultracode"] = false
		}
		if _, err := s.ControlRequest(ctx, "apply_flag_settings", map[string]any{"settings": settings}); err != nil {
			return err
		}
		s.mu.Lock()
		s.effort = trimmedEffort
		s.mu.Unlock()
	}
	return nil
}

func (s *Session) SetPermissionMode(ctx context.Context, mode adapters.PermissionMode) error {
	if s.cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		return ErrReadOnlyModeLocked
	}
	s.permMu.Lock()
	defer s.permMu.Unlock()
	s.mu.Lock()
	inPlan := s.planMode
	s.mu.Unlock()
	if !inPlan {
		if _, err := s.ControlRequest(ctx, "set_permission_mode", map[string]any{"mode": mapClaudeMode(mode)}); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
	return nil
}

// SetTitle appends a custom-title record to Claude Code's session JSONL (deferring if not yet on disk).
func (s *Session) SetTitle(_ context.Context, title string) error {
	if strings.TrimSpace(s.cfg.WSLDistro) != "" {
		return adapters.ErrTitleSyncUnsupported
	}
	trimmed := strings.TrimSpace(title)
	s.mu.Lock()
	sid := strings.TrimSpace(s.sessionID)
	if sid == "" {
		s.pendingTitle = trimmed
		s.hasPendingTitle = true
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()

	err := WriteCustomTitle(s.cfg.CWD, s.cfg.AccountHome, sid, trimmed)
	if errors.Is(err, os.ErrNotExist) {
		s.mu.Lock()
		s.pendingTitle = trimmed
		s.hasPendingTitle = true
		s.mu.Unlock()
		return nil
	}
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.pendingTitle = ""
	s.hasPendingTitle = false
	s.lastTitle = trimmed
	s.mu.Unlock()
	return nil
}

func (s *Session) flushPendingTitleAsync() {
	if strings.TrimSpace(s.cfg.WSLDistro) != "" {
		return
	}
	s.mu.Lock()
	if !s.hasPendingTitle || strings.TrimSpace(s.sessionID) == "" {
		s.mu.Unlock()
		return
	}
	sid := strings.TrimSpace(s.sessionID)
	title := s.pendingTitle
	s.mu.Unlock()
	go func() {
		if WriteCustomTitle(s.cfg.CWD, s.cfg.AccountHome, sid, title) == nil {
			s.mu.Lock()
			if s.pendingTitle == title {
				s.pendingTitle = ""
				s.hasPendingTitle = false
				s.lastTitle = title
			}
			s.mu.Unlock()
		}
	}()
}

func (s *Session) emitTitleIfChanged(raw string) {
	title := strings.TrimSpace(raw)
	if title == "" {
		return
	}
	s.mu.Lock()
	if s.lastTitle == title {
		s.mu.Unlock()
		return
	}
	s.lastTitle = title
	sid := s.sessionID
	s.mu.Unlock()
	s.emit(adapters.SessionEvent{
		Kind:      adapters.EventTitle,
		SessionID: sid,
		Detail:    title,
	})
}

func resolveClaudeConfigDir(accountHome string) (string, error) {
	if h := strings.TrimSpace(accountHome); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("claude: unable to resolve home directory")
	}
	return filepath.Join(home, ".claude"), nil
}

func encodeClaudeProjectDir(workspaceDir string) string {
	dir := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(workspaceDir), `\`, "/"), "/")
	var b strings.Builder
	b.Grow(len(dir))
	for _, r := range dir {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

func isSafeClaudeSessionID(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || sid == "." || sid == ".." {
		return false
	}
	return !strings.ContainsAny(sid, `/\`+"\x00") && !strings.Contains(sid, "..")
}

func locateClaudeSessionFile(workspaceDir, accountHome, sessionID string) (string, error) {
	if !isSafeClaudeSessionID(sessionID) {
		return "", errors.New("claude: invalid session id")
	}
	cfgDir, err := resolveClaudeConfigDir(accountHome)
	if err != nil {
		return "", err
	}
	projectsRoot := filepath.Join(cfgDir, "projects")
	fileName := strings.TrimSpace(sessionID) + ".jsonl"
	if encoded := encodeClaudeProjectDir(workspaceDir); encoded != "" {
		cand := filepath.Join(projectsRoot, encoded, fileName)
		if info, serr := os.Lstat(cand); serr == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
			return cand, nil
		}
	}
	entries, err := os.ReadDir(projectsRoot)
	if err != nil {
		return "", err
	}
	for _, ent := range entries {
		if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		cand := filepath.Join(projectsRoot, ent.Name(), fileName)
		if info, serr := os.Lstat(cand); serr == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
			return cand, nil
		}
	}
	return "", os.ErrNotExist
}

// WriteCustomTitle appends Claude Code's official custom-title record to the session JSONL file.
func WriteCustomTitle(workspaceDir, accountHome, sessionID, title string) error {
	path, err := locateClaudeSessionFile(workspaceDir, accountHome, sessionID)
	if err != nil {
		return err
	}
	unlock := pathguard.LockPath(path)
	defer unlock()

	needsNewline := false
	if f, rerr := os.Open(path); rerr == nil {
		if st, serr := f.Stat(); serr == nil && st.Size() > 0 {
			var tail [1]byte
			if _, perr := f.ReadAt(tail[:], st.Size()-1); perr == nil && tail[0] != '\n' {
				needsNewline = true
			}
		}
		_ = f.Close()
	}
	rec := map[string]string{
		"type":        "custom-title",
		"customTitle": strings.TrimSpace(title),
		"sessionId":   strings.TrimSpace(sessionID),
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	var payload []byte
	if needsNewline {
		payload = append(payload, '\n')
	}
	payload = append(payload, raw...)
	payload = append(payload, '\n')

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(payload)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func readClaudeSessionTitle(workspaceDir, accountHome, sessionID string) string {
	path, err := locateClaudeSessionFile(workspaceDir, accountHome, sessionID)
	if err != nil {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return ""
	}
	const maxTailBytes = 512 * 1024
	if st.Size() > maxTailBytes {
		if _, err := f.Seek(st.Size()-maxTailBytes, io.SeekStart); err != nil {
			return ""
		}
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	if st.Size() > maxTailBytes {
		scanner.Scan()
	}
	var lastCustom, lastSummary string
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			CustomTitle string `json:"customTitle"`
			CustomSnake string `json:"custom_title"`
			Summary     string `json:"summary"`
			Title       string `json:"title"`
		}
		if json.Unmarshal(line, &rec) != nil {
			continue
		}
		switch rec.Type {
		case "custom-title":
			if t := firstNonEmptyClaude(rec.CustomTitle, rec.CustomSnake, rec.Title); t != "" {
				lastCustom = t
			}
		case "summary":
			if t := firstNonEmptyClaude(rec.Summary, rec.Title); t != "" {
				lastSummary = t
			}
		}
	}
	if lastCustom != "" {
		return lastCustom
	}
	return lastSummary
}

func firstNonEmptyClaude(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (s *Session) Close(_ context.Context) error {
	s.loss.MarkClosing()
	if s.sessionCancel != nil {
		s.sessionCancel()
	}
	err := s.peer.Close()
	procspawn.StopProcess(s.proc)
	return err
}

func (s *Session) emit(ev adapters.SessionEvent) {
	if s.cfg.OnEvent != nil {
		s.cfg.OnEvent(ev)
	}
}

func (s *Session) onPeerClose(err error) {
	if s.sessionCancel != nil {
		s.sessionCancel()
	}
	s.pending.CloseAll()
	s.mu.Lock()
	for k, entry := range s.inbound {
		entry.cancel()
		delete(s.inbound, k)
	}
	s.mu.Unlock()
	s.loss.OnPeerClose(s.cfg.OnEvent, s.SessionID(), "claude stream closed unexpectedly", err)
}

func (s *Session) ensureTurnStarted(turnID string) string {
	s.mu.Lock()
	if s.turnActive {
		if s.turnID == "" && turnID != "" {
			s.turnID = turnID
		}
		tid := s.turnID
		s.mu.Unlock()
		return tid
	}
	s.turnActive = true
	s.turnID = turnID
	s.mainScope.reset(false)
	tid := s.turnID
	s.mu.Unlock()

	s.emit(adapters.SessionEvent{
		Kind:      adapters.EventTurnStarted,
		SessionID: s.SessionID(),
		TurnID:    tid,
	})
	return tid
}

func (s *Session) currentTurnID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnID
}

func (s *Session) handleRawLine(line []byte) bool {
	var env struct {
		Type                  string          `json:"type"`
		UUID                  string          `json:"uuid"`
		SessionID             string          `json:"session_id"`
		ParentToolUseID       string          `json:"parent_tool_use_id"`
		RequestID             string          `json:"request_id"`
		Request               json.RawMessage `json:"request"`
		Response              json.RawMessage `json:"response"`
		Event                 json.RawMessage `json:"event"`
		Message               json.RawMessage `json:"message"`
		ToolUseResult         json.RawMessage `json:"tool_use_result"`
		ToolUseResultCamel    json.RawMessage `json:"toolUseResult"`
		Subtype               string          `json:"subtype"`
		Status                string          `json:"status"`
		CompactResult         string          `json:"compact_result"`
		CompactError          string          `json:"compact_error"`
		Model                 string          `json:"model"`
		IsError               bool            `json:"is_error"`
		Result                string          `json:"result"`
		Errors                []string        `json:"errors"`
		CustomTitle           string          `json:"customTitle"`
		CustomTitleSnake      string          `json:"custom_title"`
		Summary               string          `json:"summary"`
		Title                 string          `json:"title"`
		SessionTitle          string          `json:"session_title"`
		SessionTitleCamel     string          `json:"sessionTitle"`
		Usage                 json.RawMessage `json:"usage"`
		SlashCommands         []string        `json:"slash_commands"`
		Skills                []string        `json:"skills"`
		TerminalSlashCommands []string        `json:"terminal_slash_commands"`
		CompactMetadata       *struct {
			Trigger         string `json:"trigger"`
			PreTokens       int64  `json:"pre_tokens"`
			PreTokensCamel  int64  `json:"preTokens"`
			PostTokens      int64  `json:"post_tokens"`
			PostTokensCamel int64  `json:"postTokens"`
		} `json:"compact_metadata"`
		ModelUsage map[string]struct {
			ContextWindow int64 `json:"contextWindow"`
		} `json:"modelUsage"`
	}
	if err := json.Unmarshal(line, &env); err != nil || env.Type == "" {
		return true
	}
	if env.SessionID != "" {
		s.mu.Lock()
		bound := false
		if s.sessionID == "" {
			s.sessionID = env.SessionID
			bound = true
		}
		hasPending := s.hasPendingTitle
		s.mu.Unlock()
		if bound && hasPending {
			s.flushPendingTitleAsync()
		}
	}

	switch env.Type {
	case "custom-title", "summary", "session_title":
		if t := firstNonEmptyClaude(
			env.CustomTitle, env.CustomTitleSnake, env.SessionTitle, env.SessionTitleCamel, env.Summary, env.Title,
		); t != "" {
			s.emitTitleIfChanged(t)
		}
		return true
	case "system":
		sub := strings.ToLower(strings.TrimSpace(env.Subtype))
		switch sub {
		case "init":
			if t := firstNonEmptyClaude(
				env.CustomTitle, env.CustomTitleSnake, env.SessionTitle, env.SessionTitleCamel, env.Title,
			); t != "" {
				s.emitTitleIfChanged(t)
			}
			if m := strings.TrimSpace(env.Model); m != "" {
				s.mu.Lock()
				if s.activeModel == "" {
					s.activeModel = m
				}
				if s.contextWindow <= 0 {
					s.contextWindow = claudeContextWindowHint(m)
				}
				s.mu.Unlock()
			}
			if len(env.SlashCommands) > 0 || len(env.Skills) > 0 {
				cmds := buildClaudeSlashCommands(env.SlashCommands, env.Skills, env.TerminalSlashCommands)
				s.mu.Lock()
				s.commands = cmds
				s.mu.Unlock()
				s.emit(adapters.SessionEvent{
					Kind:      adapters.EventCommands,
					SessionID: s.SessionID(),
					Commands:  slices.Clone(cmds),
				})
			}
		case "custom-title", "summary", "session_title":
			if t := firstNonEmptyClaude(
				env.CustomTitle, env.CustomTitleSnake, env.SessionTitle, env.SessionTitleCamel, env.Summary, env.Title,
			); t != "" {
				s.emitTitleIfChanged(t)
			}
		case "status":
			stLow := strings.ToLower(strings.TrimSpace(env.Status))
			if stLow == "compacting" {
				s.mu.Lock()
				already := s.compacting
				s.compacting = true
				tid := s.turnID
				s.mu.Unlock()
				if !already {
					s.emit(adapters.SessionEvent{
						Kind:      adapters.EventCompactionStart,
						SessionID: s.SessionID(),
						TurnID:    tid,
						ItemID:    env.UUID,
					})
				}
			} else if stLow == "" {
				resLow := strings.ToLower(strings.TrimSpace(env.CompactResult))
				compErr := strings.TrimSpace(env.CompactError)
				s.mu.Lock()
				wasComp := s.compacting
				isCompactTurn := s.compactPromptTurn
				tid := s.turnID
				if resLow == "failed" || compErr != "" {
					s.compacting = false
				} else if resLow != "success" && !isCompactTurn {
					s.compacting = false
				}
				s.mu.Unlock()
				if wasComp && (resLow == "failed" || compErr != "") {
					s.emit(adapters.SessionEvent{
						Kind:       adapters.EventCompaction,
						SessionID:  s.SessionID(),
						TurnID:     tid,
						ItemID:     env.UUID,
						IsError:    true,
						StopReason: "failed",
						Detail:     compErr,
					})
				} else if wasComp && resLow != "success" && !isCompactTurn {
					s.emit(adapters.SessionEvent{
						Kind:       adapters.EventCompaction,
						SessionID:  s.SessionID(),
						TurnID:     tid,
						ItemID:     env.UUID,
						IsError:    true,
						StopReason: "cancelled",
					})
				}
			}
		case "compact_boundary":
			s.mu.Lock()
			s.compacting = false
			s.compactedInTurn = true
			s.lastStepUsage = nil
			ctxWin := s.contextWindow
			tid := s.turnID
			s.mu.Unlock()
			var preTok, postTok int64
			if env.CompactMetadata != nil {
				preTok = max(env.CompactMetadata.PreTokens, env.CompactMetadata.PreTokensCamel, 0)
				postTok = max(env.CompactMetadata.PostTokens, env.CompactMetadata.PostTokensCamel, 0)
			}
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventCompaction,
				SessionID: s.SessionID(),
				TurnID:    tid,
				ItemID:    env.UUID,
				Detail:    adapters.FormatCompactionDetail(preTok, postTok),
				Usage: &adapters.TokenUsage{
					TotalTokens:   postTok,
					ContextWindow: ctxWin,
					ResetContext:  true,
				},
			})
		}
	case "conversation_reset":
		s.mu.Lock()
		s.lastStepUsage = nil
		s.compacting = false
		ctxWin := s.contextWindow
		tid := s.turnID
		s.mu.Unlock()
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventUsage,
			SessionID: s.SessionID(),
			TurnID:    tid,
			Usage: &adapters.TokenUsage{
				TotalTokens:   0,
				ContextWindow: ctxWin,
				ResetContext:  true,
			},
		})
	case "control_response":
		var resp struct {
			Subtype   string          `json:"subtype"`
			RequestID string          `json:"request_id"`
			Response  json.RawMessage `json:"response"`
			Error     string          `json:"error"`
		}
		if json.Unmarshal(env.Response, &resp) == nil && resp.RequestID != "" {
			s.pending.Resolve(resp.RequestID, controlReply{
				Subtype:  resp.Subtype,
				Response: resp.Response,
				Error:    resp.Error,
			})
		}
	case "control_request":
		parent := s.sessionCtx
		if parent == nil {
			parent = context.Background()
		}
		reqCtx, cancel := context.WithCancel(parent)
		entry := &inboundCancel{cancel: cancel}
		s.mu.Lock()
		if old, exists := s.inbound[env.RequestID]; exists {
			old.cancel()
		}
		s.inbound[env.RequestID] = entry
		mode := s.mode
		s.mu.Unlock()
		go s.handleInboundControl(reqCtx, entry, env.RequestID, env.Request, mode)
	case "control_cancel_request":
		s.mu.Lock()
		if entry, ok := s.inbound[env.RequestID]; ok {
			entry.cancel()
			delete(s.inbound, env.RequestID)
		}
		s.mu.Unlock()
	case "stream_event":
		s.handleStreamEvent(env.Event, strings.TrimSpace(env.ParentToolUseID))
	case "assistant":
		s.handleAssistantMessage(env.Message, strings.TrimSpace(env.ParentToolUseID))
	case "user":
		res := env.ToolUseResult
		if len(bytes.TrimSpace(res)) == 0 {
			res = env.ToolUseResultCamel
		}
		s.handleUserMessage(env.Message, res, strings.TrimSpace(env.ParentToolUseID))
	case "result":
		if strings.TrimSpace(env.ParentToolUseID) != "" {
			return true
		}
		s.mu.Lock()
		turnID := s.turnID
		activeModel := s.activeModel
		ctxWin := resolveClaudeModelContextWindow(env.ModelUsage, activeModel)
		if ctxWin > 0 {
			s.contextWindow = ctxWin
		} else {
			ctxWin = s.contextWindow
		}
		stepUsage := s.lastStepUsage
		wasCompacting := s.compacting
		wasCompacted := s.compactedInTurn
		wasCompactPrompt := s.compactPromptTurn
		hadTools := s.turnHadTools
		s.lastStepUsage = nil
		s.compacting = false
		s.compactedInTurn = false
		s.compactPromptTurn = false
		s.turnHadTools = false
		s.msgSpeed.Reset()
		s.turnActive = false
		s.turnID = ""
		s.mainScope.reset(true)
		clear(s.subScopes)
		s.mu.Unlock()

		isErr := env.IsError || strings.HasPrefix(strings.ToLower(env.Subtype), "error")
		if wasCompactPrompt && !wasCompacted {
			if isErr {
				s.emit(adapters.SessionEvent{
					Kind:       adapters.EventCompaction,
					SessionID:  s.SessionID(),
					TurnID:     turnID,
					IsError:    true,
					StopReason: env.Subtype,
				})
			} else {
				compUsage := parseClaudeUsage(env.Usage, ctxWin)
				if compUsage == nil {
					compUsage = &adapters.TokenUsage{ContextWindow: ctxWin}
				}
				compUsage.TotalTokens = 0
				compUsage.ResetContext = true
				compUsage.TurnCumulative = true
				s.emit(adapters.SessionEvent{
					Kind:      adapters.EventCompaction,
					SessionID: s.SessionID(),
					TurnID:    turnID,
					Detail:    "Context compacted",
					Usage:     compUsage,
				})
			}
		} else {
			if wasCompacting {
				s.emit(adapters.SessionEvent{
					Kind:       adapters.EventCompaction,
					SessionID:  s.SessionID(),
					TurnID:     turnID,
					IsError:    true,
					StopReason: "cancelled",
				})
			}
			var usage *adapters.TokenUsage
			if stepUsage != nil {
				cp := *stepUsage
				if ctxWin > 0 {
					cp.ContextWindow = ctxWin
				}
				usage = &cp
			} else if parsed := parseClaudeUsage(env.Usage, ctxWin); parsed != nil {
				parsed.TurnCumulative = true
				if wasCompacted || hadTools {
					parsed.TotalTokens = 0
					parsed.PreserveContext = true
				}
				usage = parsed
			}
			if usage != nil {
				if usage.UsageKey == "" && turnID != "" && !usage.TurnCumulative {
					usage.UsageKey = "claude-result:" + turnID
				}
				s.emit(adapters.SessionEvent{
					Kind:      adapters.EventUsage,
					SessionID: s.SessionID(),
					TurnID:    turnID,
					Usage:     usage,
				})
			}
		}
		if isErr {
			detail := strings.TrimSpace(env.Result)
			if detail == "" && len(env.Errors) > 0 {
				detail = strings.TrimSpace(strings.Join(env.Errors, "; "))
			}
			if detail == "" {
				detail = strings.TrimSpace(env.Subtype)
			}
			if detail == "" {
				detail = "claude turn failed"
			}
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventError,
				SessionID: s.SessionID(),
				TurnID:    turnID,
				IsError:   true,
				Detail:    detail,
			})
			return true
		}
		s.emit(adapters.SessionEvent{
			Kind:       adapters.EventTurnCompleted,
			SessionID:  s.SessionID(),
			TurnID:     turnID,
			StopReason: env.Subtype,
		})
		s.flushPendingTitleAsync()
	}
	return true
}

func (s *Session) handleStreamEvent(raw json.RawMessage, parentID string) {
	if s.cfg.OnEvent == nil {
		return
	}
	var ev struct {
		Type    string `json:"type"`
		Index   int    `json:"index"`
		Message struct {
			ID    string          `json:"id"`
			Model string          `json:"model"`
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		ContentBlock struct {
			Type  string          `json:"type"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
		} `json:"delta"`
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}

	isSub := parentID != ""
	tid := ""
	if isSub {
		tid = s.currentTurnID()
	}

	switch ev.Type {
	case "message_start":
		if !isSub {
			tid = s.ensureTurnStarted(ev.Message.ID)
		}
		s.mu.Lock()
		sc := s.scopeLocked(parentID)
		sc.currentMsgID = strings.TrimSpace(ev.Message.ID)
		sc.streamedText = false
		sc.streamedThinking = false
		if !isSub {
			s.msgSpeed.Reset()
			if m := strings.TrimSpace(ev.Message.Model); m != "" {
				s.activeModel = m
			}
		}
		ctxWin := s.contextWindow
		s.mu.Unlock()
		if !isSub {
			if usage := parseClaudeUsage(ev.Message.Usage, ctxWin); usage != nil {
				if id := strings.TrimSpace(ev.Message.ID); id != "" {
					usage.UsageKey = "claude-msg:" + id
				}
				s.recordClaudeStepUsage(usage)
				s.emit(adapters.SessionEvent{
					Kind:      adapters.EventUsage,
					SessionID: s.SessionID(),
					TurnID:    tid,
					Usage:     usage,
				})
			}
		}
	case "content_block_start":
		if !isSub {
			tid = s.ensureTurnStarted("")
			s.mu.Lock()
			s.msgSpeed.BreakWindow()
			s.mu.Unlock()
		}
		if ev.ContentBlock.Type == "tool_use" && ev.ContentBlock.ID != "" {
			s.mu.Lock()
			sc := s.scopeLocked(parentID)
			sc.streamBlocks[ev.Index] = &claudeStreamBlock{
				blockType: "tool_use",
				id:        ev.ContentBlock.ID,
				name:      ev.ContentBlock.Name,
			}
			sc.emittedTools[ev.ContentBlock.ID] = true
			sc.toolNames[ev.ContentBlock.ID] = ev.ContentBlock.Name
			if !isSub {
				s.turnHadTools = true
			}
			s.mu.Unlock()

			rawIn := nonEmptyClaudeJSON(ev.ContentBlock.Input)
			fp, diffPatch, added, removed := adapters.ExtractToolInputDiff(
				ev.ContentBlock.Name, extractClaudeFilePath(rawIn), rawIn,
			)
			s.emit(adapters.SessionEvent{
				Kind:            adapters.EventToolStart,
				SessionID:       s.SessionID(),
				TurnID:          tid,
				ItemID:          ev.ContentBlock.ID,
				ProducerAgentID: parentID,
				ToolName:        ev.ContentBlock.Name,
				RawInput:        rawIn,
				FilePath:        fp,
				DiffPatch:       diffPatch,
				Added:           added,
				Removed:         removed,
			})
		}
	case "content_block_delta":
		if !isSub {
			tid = s.ensureTurnStarted("")
		}
		switch ev.Delta.Type {
		case "text_delta":
			if ev.Delta.Text != "" {
				s.mu.Lock()
				sc := s.scopeLocked(parentID)
				sc.streamedText = true
				msgID := sc.currentMsgID
				if !isSub {
					s.msgSpeed.ObserveDelta(time.Now(), "text", ev.Delta.Text)
				}
				s.mu.Unlock()
				s.emit(adapters.SessionEvent{
					Kind:            adapters.EventTextDelta,
					SessionID:       s.SessionID(),
					TurnID:          tid,
					ItemID:          msgID,
					ProducerAgentID: parentID,
					Delta:           ev.Delta.Text,
				})
			}
		case "thinking_delta":
			if ev.Delta.Thinking != "" {
				s.mu.Lock()
				sc := s.scopeLocked(parentID)
				sc.streamedThinking = true
				msgID := sc.currentMsgID
				if !isSub {
					s.msgSpeed.ObserveDelta(time.Now(), "thinking", ev.Delta.Thinking)
				}
				s.mu.Unlock()
				s.emit(adapters.SessionEvent{
					Kind:            adapters.EventThinkingDelta,
					SessionID:       s.SessionID(),
					TurnID:          tid,
					ItemID:          msgID,
					ProducerAgentID: parentID,
					Delta:           ev.Delta.Thinking,
				})
			}
		case "input_json_delta":
			if ev.Delta.PartialJSON != "" {
				s.mu.Lock()
				if !isSub {
					s.msgSpeed.ObserveDelta(time.Now(), "toolcall", ev.Delta.PartialJSON)
				}
				if blk := s.scopeLocked(parentID).streamBlocks[ev.Index]; blk != nil {
					blk.inputJSON.WriteString(ev.Delta.PartialJSON)
				}
				s.mu.Unlock()
			}
		}
	case "content_block_stop":
		s.mu.Lock()
		if !isSub {
			s.msgSpeed.BreakWindow()
		}
		sc := s.scopeLocked(parentID)
		blk := sc.streamBlocks[ev.Index]
		delete(sc.streamBlocks, ev.Index)
		curTID := s.turnID
		s.mu.Unlock()
		if blk != nil && blk.blockType == "tool_use" && blk.inputJSON.Len() > 0 {
			rawStr := strings.TrimSpace(blk.inputJSON.String())
			if json.Valid([]byte(rawStr)) {
				rawIn := json.RawMessage(rawStr)
				fp, diffPatch, added, removed := adapters.ExtractToolInputDiff(
					blk.name, extractClaudeFilePath(rawIn), rawIn,
				)
				s.emit(adapters.SessionEvent{
					Kind:            adapters.EventToolUpdate,
					SessionID:       s.SessionID(),
					TurnID:          curTID,
					ItemID:          blk.id,
					ProducerAgentID: parentID,
					ToolName:        blk.name,
					RawInput:        rawIn,
					FilePath:        fp,
					DiffPatch:       diffPatch,
					Added:           added,
					Removed:         removed,
				})
				if !isSub {
					s.mu.Lock()
					steps, emitPlan := s.tasks.observeToolUse(blk.id, blk.name, rawIn)
					s.mu.Unlock()
					if emitPlan {
						s.emit(adapters.SessionEvent{
							Kind:      adapters.EventPlan,
							SessionID: s.SessionID(),
							TurnID:    curTID,
							Plan:      steps,
						})
					}
				}
			}
		}
	case "message_delta":
		if isSub {
			return
		}
		s.mu.Lock()
		ctxWin := s.contextWindow
		prevStep := s.lastStepUsage
		curMsgID := s.scopeLocked(parentID).currentMsgID
		if prevStep != nil && curMsgID != "" && prevStep.UsageKey != "" && prevStep.UsageKey != "claude-msg:"+curMsgID {
			prevStep = nil
		}
		usage := mergeClaudeDeltaUsage(prevStep, ev.Usage, ctxWin)
		if usage != nil && usage.OutputTokens > 0 {
			if tps, kind := s.msgSpeed.Estimate(usage.OutputTokens, false); tps > 0 {
				usage.OutputTokensPerSec = tps
				usage.OutputSpeedKind = kind
			}
		}
		s.mu.Unlock()
		if usage != nil {
			if usage.UsageKey == "" && curMsgID != "" {
				usage.UsageKey = "claude-msg:" + curMsgID
			}
			s.recordClaudeStepUsage(usage)
			s.emit(adapters.SessionEvent{
				Kind:      adapters.EventUsage,
				SessionID: s.SessionID(),
				TurnID:    s.currentTurnID(),
				Usage:     usage,
			})
		}
	}
}

func (s *Session) handleAssistantMessage(raw json.RawMessage, parentID string) {
	if s.cfg.OnEvent == nil || len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var msg struct {
		ID      string            `json:"id"`
		Model   string            `json:"model"`
		Content []json.RawMessage `json:"content"`
		Usage   json.RawMessage   `json:"usage"`
	}
	if json.Unmarshal(raw, &msg) != nil {
		return
	}
	isSub := parentID != ""
	tid := s.currentTurnID()
	if !isSub {
		tid = s.ensureTurnStarted(msg.ID)
	}
	msgID := strings.TrimSpace(msg.ID)
	s.mu.Lock()
	sc := s.scopeLocked(parentID)
	if !isSub && strings.TrimSpace(msg.Model) != "" {
		s.activeModel = strings.TrimSpace(msg.Model)
	}
	if msgID != "" && sc.currentMsgID != "" && sc.currentMsgID != msgID {
		sc.streamedText = false
		sc.streamedThinking = false
	}
	if msgID != "" {
		sc.currentMsgID = msgID
	}
	effectiveMsgID := sc.currentMsgID
	s.mu.Unlock()
	for _, rawBlk := range msg.Content {
		var blk struct {
			Type     string          `json:"type"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
		}
		if json.Unmarshal(rawBlk, &blk) != nil {
			continue
		}
		switch blk.Type {
		case "tool_use":
			if blk.ID == "" {
				continue
			}
			s.mu.Lock()
			sc := s.scopeLocked(parentID)
			already := sc.emittedTools[blk.ID]
			sc.emittedTools[blk.ID] = true
			if blk.Name != "" {
				sc.toolNames[blk.ID] = blk.Name
			}
			if !isSub {
				s.turnHadTools = true
			}
			s.mu.Unlock()

			rawIn := nonEmptyClaudeJSON(blk.Input)
			kind := adapters.EventToolStart
			if already {
				if len(rawIn) == 0 {
					continue
				}
				kind = adapters.EventToolUpdate
			}
			fp, diffPatch, added, removed := adapters.ExtractToolInputDiff(
				blk.Name, extractClaudeFilePath(rawIn), rawIn,
			)
			s.emit(adapters.SessionEvent{
				Kind:            kind,
				SessionID:       s.SessionID(),
				TurnID:          tid,
				ItemID:          blk.ID,
				ProducerAgentID: parentID,
				ToolName:        blk.Name,
				RawInput:        rawIn,
				FilePath:        fp,
				DiffPatch:       diffPatch,
				Added:           added,
				Removed:         removed,
			})
			if !isSub {
				s.mu.Lock()
				steps, emitPlan := s.tasks.observeToolUse(blk.ID, blk.Name, rawIn)
				s.mu.Unlock()
				if emitPlan {
					s.emit(adapters.SessionEvent{
						Kind:      adapters.EventPlan,
						SessionID: s.SessionID(),
						TurnID:    tid,
						Plan:      steps,
					})
				}
			}
		case "text":
			s.mu.Lock()
			alreadyStreamed := s.scopeLocked(parentID).streamedText
			s.mu.Unlock()
			if !alreadyStreamed && blk.Text != "" {
				s.emit(adapters.SessionEvent{
					Kind:            adapters.EventTextDelta,
					SessionID:       s.SessionID(),
					TurnID:          tid,
					ItemID:          effectiveMsgID,
					ProducerAgentID: parentID,
					Delta:           blk.Text,
				})
			}
		case "thinking":
			s.mu.Lock()
			alreadyStreamed := s.scopeLocked(parentID).streamedThinking
			s.mu.Unlock()
			if !alreadyStreamed && blk.Thinking != "" {
				s.emit(adapters.SessionEvent{
					Kind:            adapters.EventThinkingDelta,
					SessionID:       s.SessionID(),
					TurnID:          tid,
					ItemID:          effectiveMsgID,
					ProducerAgentID: parentID,
					Delta:           blk.Thinking,
				})
			}
		}
	}
	if isSub {
		return
	}
	s.mu.Lock()
	ctxWin := s.contextWindow
	prevStep := s.lastStepUsage
	usage := parseClaudeUsage(msg.Usage, ctxWin)
	if usage != nil && prevStep != nil && effectiveMsgID != "" && prevStep.UsageKey == "claude-msg:"+effectiveMsgID {
		usage.InputTokens = max(usage.InputTokens, prevStep.InputTokens)
		usage.OutputTokens = max(usage.OutputTokens, prevStep.OutputTokens)
		usage.CacheReadTokens = max(usage.CacheReadTokens, prevStep.CacheReadTokens)
		usage.CacheWriteTokens = max(usage.CacheWriteTokens, prevStep.CacheWriteTokens)
		usage.TotalTokens = max(usage.TotalTokens, prevStep.TotalTokens)
	}
	if usage != nil && usage.OutputTokens > 0 {
		if tps, kind := s.msgSpeed.Estimate(usage.OutputTokens, false); tps > 0 {
			usage.OutputTokensPerSec = tps
			usage.OutputSpeedKind = kind
		}
	}
	s.mu.Unlock()
	if usage != nil {
		if effectiveMsgID != "" {
			usage.UsageKey = "claude-msg:" + effectiveMsgID
		}
		s.recordClaudeStepUsage(usage)
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventUsage,
			SessionID: s.SessionID(),
			TurnID:    tid,
			Usage:     usage,
		})
	}
}

func (s *Session) recordClaudeStepUsage(usage *adapters.TokenUsage) {
	if usage == nil {
		return
	}
	cp := *usage
	s.mu.Lock()
	if cp.ContextWindow > 0 {
		s.contextWindow = cp.ContextWindow
	} else if s.contextWindow > 0 {
		cp.ContextWindow = s.contextWindow
	}
	s.lastStepUsage = &cp
	s.mu.Unlock()
}

func resolveClaudeModelContextWindow(
	modelUsage map[string]struct {
		ContextWindow int64 `json:"contextWindow"`
	},
	activeModel string,
) int64 {
	if len(modelUsage) == 0 {
		return 0
	}
	target := strings.TrimSpace(activeModel)
	if target != "" {
		if entry, ok := modelUsage[target]; ok && entry.ContextWindow > 0 {
			return entry.ContextWindow
		}
		trimmed := strings.TrimSuffix(strings.TrimSuffix(target, "[1m]"), "[1M]")
		for name, entry := range modelUsage {
			if entry.ContextWindow <= 0 {
				continue
			}
			if strings.EqualFold(name, target) || strings.EqualFold(name, trimmed) {
				return entry.ContextWindow
			}
		}
	}
	if len(modelUsage) == 1 {
		for _, entry := range modelUsage {
			if entry.ContextWindow > 0 {
				return entry.ContextWindow
			}
		}
	}
	var best int64
	for _, entry := range modelUsage {
		if entry.ContextWindow > best {
			best = entry.ContextWindow
		}
	}
	return best
}

func claudeContextWindowHint(model string) int64 {
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(model)), "[1m]") {
		return 1_000_000
	}
	return 0
}

func extractClaudeLocalCommandOutput(raw string) string {
	for _, tag := range [][2]string{
		{"<local-command-stdout>", "</local-command-stdout>"},
		{"<local-command-stderr>", "</local-command-stderr>"},
	} {
		start := strings.Index(raw, tag[0])
		if start < 0 {
			continue
		}
		rest := raw[start+len(tag[0]):]
		end := strings.Index(rest, tag[1])
		if end < 0 {
			continue
		}
		if out := strings.TrimSpace(rest[:end]); out != "" {
			return out
		}
	}
	return ""
}

func (s *Session) handleUserMessage(raw, toolUseResult json.RawMessage, parentID string) {
	if s.cfg.OnEvent == nil || len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var env struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &env) != nil || len(bytes.TrimSpace(env.Content)) == 0 {
		return
	}
	var strContent string
	if json.Unmarshal(env.Content, &strContent) == nil {
		if parentID == "" {
			if out := extractClaudeLocalCommandOutput(strContent); out != "" {
				s.mu.Lock()
				isComp := s.compactedInTurn || s.compactPromptTurn
				s.mu.Unlock()
				if isComp && strings.EqualFold(strings.TrimRight(out, "."), "compacted") {
					return
				}
				tid := s.ensureTurnStarted("")
				s.emit(adapters.SessionEvent{
					Kind:      adapters.EventTextDelta,
					SessionID: s.SessionID(),
					TurnID:    tid,
					Delta:     out,
				})
			}
		}
		return
	}
	var blocks []json.RawMessage
	if json.Unmarshal(env.Content, &blocks) != nil {
		return
	}
	tid := s.currentTurnID()
	for _, rawBlk := range blocks {
		var blk struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		}
		if json.Unmarshal(rawBlk, &blk) != nil || blk.Type != "tool_result" || blk.ToolUseID == "" {
			continue
		}
		s.mu.Lock()
		sc := s.scopeLocked(parentID)
		toolName := sc.toolNames[blk.ToolUseID]
		delete(sc.toolNames, blk.ToolUseID)
		s.mu.Unlock()

		text := extractClaudeToolResultText(blk.Content)
		rawOut := blk.Content
		if len(bytes.TrimSpace(toolUseResult)) > 0 && json.Valid(toolUseResult) {
			rawOut = toolUseResult
		} else if text != "" {
			if b, err := json.Marshal(map[string]any{"output": text}); err == nil {
				rawOut = b
			}
		}
		var fp, diffPatch string
		var added, removed int
		if !blk.IsError {
			fp, diffPatch, added, removed = adapters.ExtractToolOutputDiff("", rawOut)
		}
		s.emit(adapters.SessionEvent{
			Kind:            adapters.EventToolEnd,
			SessionID:       s.SessionID(),
			TurnID:          tid,
			ItemID:          blk.ToolUseID,
			ProducerAgentID: parentID,
			ToolName:        toolName,
			Delta:           text,
			RawOutput:       rawOut,
			IsError:         blk.IsError,
			FilePath:        fp,
			DiffPatch:       diffPatch,
			Added:           added,
			Removed:         removed,
		})
		if parentID == "" {
			s.mu.Lock()
			steps, emitPlan := s.tasks.observeToolResult(blk.ToolUseID, blk.IsError, text, toolUseResult)
			s.mu.Unlock()
			if emitPlan {
				s.emit(adapters.SessionEvent{
					Kind:      adapters.EventPlan,
					SessionID: s.SessionID(),
					TurnID:    tid,
					Plan:      steps,
				})
			}
		}
	}
}

type claudeUsageIteration struct {
	Type                     string `json:"type"`
	InputTokens              int64  `json:"input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens"`
}

func claudeContextOccupancyFromIterations(iters []claudeUsageIteration) (int64, bool) {
	for i := len(iters) - 1; i >= 0; i-- {
		if iters[i].Type != "message" {
			continue
		}
		tot := max(iters[i].InputTokens, 0) +
			max(iters[i].OutputTokens, 0) +
			max(iters[i].CacheReadInputTokens, 0) +
			max(iters[i].CacheCreationInputTokens, 0)
		if tot > 0 {
			return tot, true
		}
	}
	return 0, false
}

func parseClaudeUsage(raw json.RawMessage, contextWindow int64) *adapters.TokenUsage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var u struct {
		InputTokens              int64                  `json:"input_tokens"`
		OutputTokens             int64                  `json:"output_tokens"`
		CacheReadInputTokens     int64                  `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64                  `json:"cache_creation_input_tokens"`
		ContextWindow            int64                  `json:"context_window"`
		Iterations               []claudeUsageIteration `json:"iterations"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return nil
	}
	total := max(u.InputTokens, 0) + max(u.OutputTokens, 0) + max(u.CacheReadInputTokens, 0) + max(u.CacheCreationInputTokens, 0)
	if iterTotal, ok := claudeContextOccupancyFromIterations(u.Iterations); ok {
		total = iterTotal
	}
	win := u.ContextWindow
	if win <= 0 && contextWindow > 0 {
		win = contextWindow
	}
	if total <= 0 && win <= 0 {
		return nil
	}
	return &adapters.TokenUsage{
		InputTokens:      max(u.InputTokens, 0),
		OutputTokens:     max(u.OutputTokens, 0),
		CacheReadTokens:  max(u.CacheReadInputTokens, 0),
		CacheWriteTokens: max(u.CacheCreationInputTokens, 0),
		TotalTokens:      total,
		ContextWindow:    win,
	}
}

func mergeClaudeDeltaUsage(prev *adapters.TokenUsage, raw json.RawMessage, contextWindow int64) *adapters.TokenUsage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var d struct {
		InputTokens              *int64                 `json:"input_tokens"`
		OutputTokens             *int64                 `json:"output_tokens"`
		CacheReadInputTokens     *int64                 `json:"cache_read_input_tokens"`
		CacheCreationInputTokens *int64                 `json:"cache_creation_input_tokens"`
		ContextWindow            *int64                 `json:"context_window"`
		Iterations               []claudeUsageIteration `json:"iterations"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return nil
	}
	var merged adapters.TokenUsage
	if prev != nil {
		merged = *prev
	}
	if d.InputTokens != nil {
		merged.InputTokens = max(*d.InputTokens, 0)
	}
	if d.CacheReadInputTokens != nil {
		merged.CacheReadTokens = max(*d.CacheReadInputTokens, 0)
	}
	if d.CacheCreationInputTokens != nil {
		merged.CacheWriteTokens = max(*d.CacheCreationInputTokens, 0)
	}
	if d.OutputTokens != nil && *d.OutputTokens >= 0 {
		merged.OutputTokens = max(*d.OutputTokens, merged.OutputTokens)
	}
	if d.ContextWindow != nil && *d.ContextWindow > 0 {
		merged.ContextWindow = *d.ContextWindow
	} else if merged.ContextWindow <= 0 && contextWindow > 0 {
		merged.ContextWindow = contextWindow
	}
	merged.TotalTokens = merged.InputTokens + merged.OutputTokens + merged.CacheReadTokens + merged.CacheWriteTokens
	if iterTotal, ok := claudeContextOccupancyFromIterations(d.Iterations); ok {
		merged.TotalTokens = iterTotal
	}
	if merged.TotalTokens <= 0 && merged.ContextWindow <= 0 {
		return nil
	}
	return &merged
}

func nonEmptyClaudeJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return nil
	}
	return trimmed
}

func extractClaudeFilePath(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, key := range []string{"file_path", "path", "notebook_path"} {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func extractClaudeToolResultText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return string(trimmed)
}

type inboundControlHead struct {
	Subtype                 string           `json:"subtype"`
	ToolName                string           `json:"tool_name"`
	ToolUseID               string           `json:"tool_use_id"`
	Input                   json.RawMessage  `json:"input"`
	PermissionSuggestions   []map[string]any `json:"permission_suggestions"`
	RequiresUserInteraction bool             `json:"requiresUserInteraction"`
}

func preToolUseReply(decision, reason string) map[string]any {
	out := map[string]any{
		"hookEventName":      "PreToolUse",
		"permissionDecision": decision,
	}
	if reason != "" {
		out["permissionDecisionReason"] = reason
	}
	return map[string]any{"hookSpecificOutput": out}
}

func denyToolReply(toolUseID, message string) map[string]any {
	return map[string]any{
		"behavior":  "deny",
		"message":   message,
		"toolUseID": toolUseID,
	}
}

func (s *Session) handleInboundControl(
	reqCtx context.Context,
	entry *inboundCancel,
	requestID string,
	rawReq json.RawMessage,
	mode adapters.PermissionMode,
) {
	defer func() {
		entry.cancel()
		s.mu.Lock()
		if cur, ok := s.inbound[requestID]; ok && cur == entry {
			delete(s.inbound, requestID)
		}
		s.mu.Unlock()
	}()
	if reqCtx.Err() != nil {
		return
	}
	var head inboundControlHead
	if err := json.Unmarshal(rawReq, &head); err != nil {
		s.sendControlSuccess(requestID, map[string]any{"behavior": "deny", "message": "invalid control request"})
		return
	}

	switch head.Subtype {
	case "hook_callback":
		s.handleHookCallback(requestID, head)
	case "elicitation":
		if s.cfg.ReadOnlyMode != adapters.ReadOnlyNone || s.cfg.OnInboundRequest == nil {
			s.sendControlSuccess(requestID, map[string]any{"action": "decline"})
			return
		}
		dec, err := s.cfg.OnInboundRequest(reqCtx, adapters.InboundRequest{
			RequestID:               requestID,
			Kind:                    "elicitation",
			Method:                  "elicitation",
			RequiresUserInteraction: true,
			Payload:                 rawReq,
		})
		if reqCtx.Err() != nil {
			return
		}
		if err != nil || !dec.Allow || dec.Cancel {
			s.sendControlSuccess(requestID, map[string]any{"action": "decline"})
			return
		}
		s.sendControlSuccess(requestID, map[string]any{"action": "accept", "content": dec.FormResponse})
	case "can_use_tool":
		s.handleCanUseTool(reqCtx, requestID, rawReq, head, mode)
	default:
		s.sendControlSuccess(requestID, map[string]any{})
	}
}

func (s *Session) handleHookCallback(requestID string, head inboundControlHead) {
	if s.cfg.ReadOnlyMode == adapters.ReadOnlyToolFree {
		s.sendControlSuccess(requestID, preToolUseReply("deny", "blocked by tool-free policy"))
		return
	}
	if s.cfg.ReadOnlyMode == adapters.ReadOnlyLookAround {
		toolName := extractHookToolName(head.ToolName, head.Input)
		if claudeLookAroundAllowedTools[toolName] {
			s.sendControlSuccess(requestID, preToolUseReply("allow", ""))
			return
		}
		s.sendControlSuccess(requestID, preToolUseReply("deny", "blocked by look-around read-only policy"))
		return
	}
	s.sendControlSuccess(requestID, map[string]any{})
}

func (s *Session) handleCanUseTool(
	reqCtx context.Context,
	requestID string,
	rawReq json.RawMessage,
	head inboundControlHead,
	mode adapters.PermissionMode,
) {
	if s.cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		s.sendControlSuccess(requestID, denyToolReply(head.ToolUseID, "tool confirmation denied in read-only run"))
		return
	}
	needsHuman := NeedsUserInteraction(head.ToolName, head.RequiresUserInteraction)
	if mode == adapters.PermissionFullAccess && head.ToolName != "" && !needsHuman {
		s.sendControlSuccess(requestID, map[string]any{
			"behavior":     "allow",
			"updatedInput": decodeRawOrEmpty(head.Input),
			"toolUseID":    head.ToolUseID,
		})
		return
	}
	if s.cfg.OnInboundRequest == nil {
		s.sendControlSuccess(requestID, denyToolReply(head.ToolUseID, "no approval handler installed"))
		return
	}
	dec, err := s.cfg.OnInboundRequest(reqCtx, adapters.InboundRequest{
		RequestID:               requestID,
		Kind:                    "can_use_tool",
		Method:                  "can_use_tool",
		ToolName:                head.ToolName,
		ToolUseID:               head.ToolUseID,
		RequiresUserInteraction: needsHuman,
		Payload:                 rawReq,
	})
	if reqCtx.Err() != nil {
		return
	}
	if err != nil || !dec.Allow || dec.Cancel {
		msg := dec.Reason
		if msg == "" {
			msg = "denied by user"
		}
		s.sendControlSuccess(requestID, denyToolReply(head.ToolUseID, msg))
		return
	}
	if head.ToolName == "ExitPlanMode" {
		s.mu.Lock()
		s.planMode = false
		curMode := s.mode
		s.mu.Unlock()
		targetMode := mapClaudeMode(curMode)
		go func() {
			_, _ = s.ControlRequest(context.Background(), "set_permission_mode", map[string]any{"mode": targetMode})
		}()
	}
	reply := map[string]any{
		"behavior":     "allow",
		"updatedInput": decodeUpdatedInput(dec.UpdatedInput, head.Input),
		"toolUseID":    head.ToolUseID,
	}
	if dec.AllowForSession && len(head.PermissionSuggestions) > 0 {
		rewritten := make([]map[string]any, len(head.PermissionSuggestions))
		for i, sug := range head.PermissionSuggestions {
			cp := make(map[string]any, len(sug)+1)
			maps.Copy(cp, sug)
			cp["destination"] = "session"
			rewritten[i] = cp
		}
		reply["updatedPermissions"] = rewritten
	}
	s.sendControlSuccess(requestID, reply)
}

func (s *Session) sendControlSuccess(requestID string, payload map[string]any) {
	_ = s.peer.SendRaw(map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": requestID,
			"response":   payload,
		},
	})
}

func mapClaudeMode(mode adapters.PermissionMode) string {
	switch mode {
	case adapters.PermissionFullAccess:
		return "bypassPermissions"
	case adapters.PermissionAuto:
		return "auto"
	case adapters.PermissionAcceptEdits:
		return "acceptEdits"
	default:
		return "default"
	}
}

func decodeRawOrEmpty(raw json.RawMessage) any {
	var v any
	if len(raw) > 0 && json.Unmarshal(raw, &v) == nil && v != nil {
		return v
	}
	return map[string]any{}
}

func decodeUpdatedInput(override, fallback json.RawMessage) any {
	if len(override) > 0 {
		return decodeRawOrEmpty(override)
	}
	return decodeRawOrEmpty(fallback)
}

func extractHookToolName(topName string, input json.RawMessage) string {
	if name := strings.TrimSpace(topName); name != "" {
		return name
	}
	var obj struct {
		ToolName      string `json:"tool_name"`
		ToolNameCamel string `json:"toolName"`
	}
	if len(input) > 0 && json.Unmarshal(input, &obj) == nil {
		if name := strings.TrimSpace(obj.ToolName); name != "" {
			return name
		}
		if name := strings.TrimSpace(obj.ToolNameCamel); name != "" {
			return name
		}
	}
	return ""
}
