// Package pi implements NeoWarp's pure-Go Pi RPC (--mode rpc) adapter.
package pi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	// MinBaseVersion is the oldest Pi version supporting RPC mode.
	MinBaseVersion = "0.84.0"
	// MinLimitedToolsVersion is the oldest Pi version supporting --tools / --no-tools --no-mcp.
	MinLimitedToolsVersion = "1.0.4"
	// MinImageAutoShrinkVersion is the oldest Pi version auto-resizing images on steer/follow-up.
	MinImageAutoShrinkVersion = "1.5.1"
	// MaxLegacyImageBytes caps single image payloads on Pi < 1.5.1 (keeps base64 under 5 MiB).
	MaxLegacyImageBytes = 3_750_000
	// SessionHeaderMaxBytes caps JSONL header inspection when choosing --session vs --fork.
	SessionHeaderMaxBytes = 64 * 1024
)

var (
	ErrFullAccessOnly          = errors.New("pi: structured chat supports full-access permission mode only")
	ErrVersionTooOld           = errors.New("pi: CLI version below minimum required")
	ErrConflictingToolFlags    = errors.New("pi: extra args conflict with limited tool launch")
	ErrConflictingSessionFlags = errors.New("pi: extra args conflict with structured session launch")
	ErrLegacyImageTooLarge     = errors.New("pi: image payload exceeds 3.75 MB limit for pi < 1.5.1")
)

var (
	piReadTools       = "read,grep,find,ls"
	piToolSelectFlags = map[string]bool{
		"--tools": true, "-t": true, "--no-tools": true, "-nt": true,
		"--no-builtin-tools": true, "-nbt": true, "--exclude-tools": true,
		"-xt": true, "--no-mcp": true,
	}
	piConflictFlags = map[string]bool{
		"--mode": true, "--print": true, "-p": true, "--no-session": true,
		"--session": true, "-r": true, "--resume": true, "-c": true,
		"--continue": true, "--fork": true,
	}
	piLifecycleOnly = map[string]bool{
		"turn_end": true, "agent_end": true, "compaction_start": true,
		"auto_compaction_start": true, "compaction_end": true, "auto_compaction_end": true,
	}
	reSkippedType     = regexp.MustCompile(`(?:^|[{,\s])"type"\s*:\s*"([a-z_]+)"`)
	reSkippedToolID   = regexp.MustCompile(`(?:^|[{,\s])"toolCallId"\s*:\s*"([^"\\]+)"`)
	reSkippedToolName = regexp.MustCompile(`(?:^|[{,\s])"toolName"\s*:\s*"([^"\\]+)"`)
	reSkippedRole     = regexp.MustCompile(`(?:^|[{,\s])"message"\s*:\s*\{\s*"role"\s*:\s*"([A-Za-z]+)"`)
	reSkippedRetryEnd = regexp.MustCompile(`(?:^|[{,\s])"success"\s*:\s*(true|false)(?:[,}\s]|$)`)
)

type SkippedEventResult struct {
	Type        string
	ToolCallID  string
	ToolName    string
	Role        string
	RetryOK     *bool
	ContentLost bool
}

// SalvageSkippedEvent extracts lifecycle headers from an oversized Pi RPC line
// prefix so active turns never stall when a large payload exceeds MaxLineBytes.
func SalvageSkippedEvent(prefix string) (SkippedEventResult, bool) {
	trimmed := strings.TrimSpace(prefix)
	if !strings.HasPrefix(trimmed, "{") {
		return SkippedEventResult{}, false
	}
	tm := reSkippedType.FindStringSubmatch(trimmed)
	if len(tm) != 2 {
		return SkippedEventResult{}, false
	}
	typ := tm[1]
	if piLifecycleOnly[typ] {
		return SkippedEventResult{Type: typ, ContentLost: false}, true
	}
	if typ == "tool_execution_start" || typ == "tool_execution_update" || typ == "tool_execution_end" {
		idM := reSkippedToolID.FindStringSubmatch(trimmed)
		nameM := reSkippedToolName.FindStringSubmatch(trimmed)
		if len(idM) == 2 && len(nameM) == 2 {
			return SkippedEventResult{Type: typ, ToolCallID: idM[1], ToolName: nameM[1], ContentLost: true}, true
		}
		return SkippedEventResult{}, false
	}
	if typ == "message_start" || typ == "message_end" {
		if m := reSkippedRole.FindStringSubmatch(trimmed); len(m) == 2 {
			return SkippedEventResult{Type: typ, Role: m[1], ContentLost: true}, true
		}
		return SkippedEventResult{}, false
	}
	if typ == "auto_retry_end" {
		if m := reSkippedRetryEnd.FindStringSubmatch(trimmed); len(m) == 2 {
			ok := m[1] == "true"
			return SkippedEventResult{Type: typ, RetryOK: &ok, ContentLost: true}, true
		}
		return SkippedEventResult{}, false
	}
	if typ == "message_update" || typ == "auto_retry_start" {
		return SkippedEventResult{Type: typ, ContentLost: true}, true
	}
	return SkippedEventResult{}, false
}

// ResolveSessionFileMode reads up to 64 KiB from sessionFile's first JSONL line,
// returning "--session" if its normalized cwd matches cwd or "--fork" otherwise.
func ResolveSessionFileMode(sessionFile, cwd, goos string) (string, error) {
	f, err := os.Open(sessionFile)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()

	r := bufio.NewReaderSize(io.LimitReader(f, SessionHeaderMaxBytes), 8192)
	line, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	var header struct {
		CWD string `json:"cwd"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &header); err != nil || strings.TrimSpace(header.CWD) == "" {
		return "--fork", nil
	}
	normA := normalizeRealPath(header.CWD)
	normB := normalizeRealPath(cwd)
	if goos == "windows" {
		if strings.EqualFold(normA, normB) {
			return "--session", nil
		}
		return "--fork", nil
	}
	if normA == normB {
		return "--session", nil
	}
	return "--fork", nil
}

func normalizeRealPath(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		clean = real
	}
	return clean
}

func BuildLaunchArgs(cfg adapters.SessionConfig, instructionsFile, sessionFlag, sessionTarget string) ([]string, error) {
	return buildLaunchArgs(cfg, instructionsFile, "", sessionFlag, sessionTarget)
}

func buildLaunchArgs(cfg adapters.SessionConfig, instructionsFile, telemetryExtFile, sessionFlag, sessionTarget string) ([]string, error) {
	if cfg.PermissionMode != "" && cfg.PermissionMode != adapters.PermissionFullAccess {
		return nil, ErrFullAccessOnly
	}
	if cfg.CLIVersion != "" && adapters.CompareVersions(cfg.CLIVersion, MinBaseVersion) < 0 {
		return nil, fmt.Errorf("%w: got %s, need >= %s", ErrVersionTooOld, cfg.CLIVersion, MinBaseVersion)
	}
	if cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		if cfg.CLIVersion == "" || adapters.CompareVersions(cfg.CLIVersion, MinLimitedToolsVersion) < 0 {
			return nil, fmt.Errorf("%w: read-only/tool-free requires pi >= %s (got %q)",
				ErrVersionTooOld, MinLimitedToolsVersion, cfg.CLIVersion)
		}
		for _, tok := range append(append([]string(nil), cfg.PrefixArgs...), cfg.ExtraArgs...) {
			flag := strings.SplitN(tok, "=", 2)[0]
			if piToolSelectFlags[flag] {
				return nil, fmt.Errorf("%w: %s", ErrConflictingToolFlags, flag)
			}
		}
	}
	for _, tok := range cfg.ExtraArgs {
		flag := strings.SplitN(tok, "=", 2)[0]
		if piConflictFlags[flag] {
			return nil, fmt.Errorf("%w: %s", ErrConflictingSessionFlags, flag)
		}
	}

	args := make([]string, 0, len(cfg.PrefixArgs)+len(cfg.ExtraArgs)+14)
	args = append(args, cfg.PrefixArgs...)
	args = append(args, "--mode", "rpc")
	args = append(args, cfg.ExtraArgs...)
	if telemetryExtFile != "" {
		args = append(args, "-e", telemetryExtFile)
	}
	if instructionsFile != "" {
		args = append(args, "--append-system-prompt", instructionsFile)
	}
	for _, dir := range cfg.SkillDirs {
		if strings.TrimSpace(dir) != "" {
			args = append(args, "--skill", dir)
		}
	}
	switch cfg.ReadOnlyMode {
	case adapters.ReadOnlyLookAround:
		args = append(args, "--tools", piReadTools, "--no-mcp")
	case adapters.ReadOnlyToolFree:
		args = append(args, "--no-tools", "--no-mcp")
	}
	if sessionFlag != "" && sessionTarget != "" {
		args = append(args, sessionFlag, sessionTarget)
	}
	return args, nil
}

type Adapter struct {
	Command string
}

func (a *Adapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{
		AdapterID:           "pi-rpc",
		Provider:            "pi",
		ProtocolTier:        rpcv1.ProtocolTierOfficialRPC,
		ProtocolVersion:     "1",
		SupportsSessionLoad: true,
		PermissionModes:     []string{string(adapters.PermissionFullAccess)},
		Capabilities: rpcv1.AgentCapabilities{
			NewSession:       true,
			Resume:           true,
			Cancel:           true,
			StructuredEvents: true,
			ToolChanges:      true,
			Approval:         false,
			Usage:            true,
			Checkpoint:       false,
			MidTurnSteer:     true,
			PlanMode:         false,
			RewindMode:       false,
			ReadOnlyGate:     true,
			ToolFreeMode:     true,
			MCPInjection:     true,
		},
	}
}

type piResponse struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

type State struct {
	SessionFile         string `json:"sessionFile"`
	SessionID           string `json:"sessionId"`
	SessionName         string `json:"sessionName"`
	ThinkingLevel       string `json:"thinkingLevel"`
	IsStreaming         bool   `json:"isStreaming"`
	IsCompacting        bool   `json:"isCompacting"`
	MessageCount        int    `json:"messageCount"`
	PendingMessageCount int    `json:"pendingMessageCount"`
	Model               struct {
		ID            string `json:"id"`
		Provider      string `json:"provider"`
		ContextWindow int64  `json:"contextWindow"`
	} `json:"model"`
}

type Session struct {
	peer       *jsonlrpc.Peer
	proc       *procutil.JobProcess
	cfg        adapters.SessionConfig
	tempPrompt string
	tempExt    string
	ctx        context.Context
	cancel     context.CancelFunc
	nextCmdID  atomic.Int64
	pending    *jsonlrpc.PendingTable[piResponse]
	loss       adapters.LossGuard

	mu                  sync.Mutex
	sessionID           string
	lastTitle           string
	contextWindow       int64
	instructionsTokens  int64
	messageCount        int
	postCompactEstimate int64
	lastMsgUsageKey     string
	lastTelSig          string
	usageSeq            uint64
	turnSawUsage        bool
	turnActive          bool
	toolPartial         map[string]string
	msgSpeed            adapters.StreamSpeedTracker
	nowFn               func() time.Time
	subTail             *piSubagentTailer
}

var _ adapters.TitleSetter = (*Session)(nil)

func (a *Adapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	cmdName := adapters.ResolveCommand(cfg.Command, a.Command, "pi")
	wslDistro := strings.TrimSpace(cfg.WSLDistro)
	if strings.TrimSpace(cfg.CLIVersion) == "" {
		cfg.CLIVersion = probeCLIVersion(ctx, cmdName, wslDistro)
	}

	var (
		tempPrompt string
		tempExt    string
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
		if tempPrompt != "" {
			_ = os.Remove(tempPrompt)
		}
		if tempExt != "" {
			_ = os.Remove(tempExt)
		}
	}()

	if strings.TrimSpace(cfg.Instructions) != "" {
		f, err := os.CreateTemp("", "neowarp-pi-prompt-*.md")
		if err != nil {
			return nil, err
		}
		tempPrompt = f.Name()
		_, writeErr := f.WriteString(cfg.Instructions)
		_ = f.Close()
		if writeErr != nil {
			return nil, writeErr
		}
	}
	if extFile, err := os.CreateTemp("", "neowarp-pi-ctx-*.mjs"); err == nil {
		if _, werr := extFile.WriteString(piContextTelemetryExtensionJS); werr == nil && extFile.Close() == nil {
			tempExt = extFile.Name()
		} else {
			_ = extFile.Close()
			_ = os.Remove(extFile.Name())
		}
	}

	var sessionFlag, sessionTarget string
	if cfg.ForkFromID != "" {
		sessionFlag, sessionTarget = "--fork", cfg.ForkFromID
	} else if cfg.SessionID != "" {
		if wslDistro != "" {
			sessionFlag, sessionTarget = "--session", cfg.SessionID
		} else {
			flag, err := ResolveSessionFileMode(cfg.SessionID, cfg.CWD, runtime.GOOS)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return nil, fmt.Errorf("%w: %w", adapters.ErrSessionRestoreFailed, err)
				}
				return nil, err
			}
			sessionFlag, sessionTarget = flag, cfg.SessionID
		}
	}

	args, err := buildLaunchArgs(
		cfg,
		wspath.ToWSLGuestPath(tempPrompt, wslDistro),
		wspath.ToWSLGuestPath(tempExt, wslDistro),
		sessionFlag,
		sessionTarget,
	)
	if err != nil {
		return nil, err
	}

	env := make(map[string]string, len(cfg.Env)+1)
	maps.Copy(env, cfg.Env)
	if cfg.AccountHome != "" {
		env["PI_CODING_AGENT_DIR"] = cfg.AccountHome
	}

	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	piped, err = procspawn.StartPiped(nil, procspawn.LaunchSpec{
		Program:     cmdName,
		Args:        args,
		Dir:         cfg.CWD,
		EnsureDir:   cfg.EnsureCWD,
		WSLDistro:   wslDistro,
		EnvOverlay:  env,
		EnvToDelete: cfg.EnvToDelete,
	})
	if err != nil {
		return nil, err
	}

	sess, err := OpenWithStream(ctx, piped.Stdout, piped.Stdin, piped.Process, cfg, tempPrompt)
	if err != nil {
		return nil, err
	}
	sess.tempExt = tempExt
	committed = true
	return sess, nil
}

func OpenWithStream(
	ctx context.Context,
	r io.Reader,
	w io.WriteCloser,
	proc *procutil.JobProcess,
	cfg adapters.SessionConfig,
	tempPrompt string,
) (*Session, error) {
	if cfg.PermissionMode != "" && cfg.PermissionMode != adapters.PermissionFullAccess {
		return nil, ErrFullAccessOnly
	}
	sessCtx, sessCancel := context.WithCancel(context.Background())
	s := &Session{
		proc:        proc,
		cfg:         cfg,
		tempPrompt:  tempPrompt,
		ctx:         sessCtx,
		cancel:      sessCancel,
		pending:     jsonlrpc.NewPendingTable[piResponse](),
		toolPartial: make(map[string]string),
	}
	s.subTail = newPiSubagentTailer(sessCtx, cfg, s.SessionID, func(ev adapters.SessionEvent) {
		if s.cfg.OnEvent != nil {
			s.cfg.OnEvent(ev)
		}
	})
	s.peer = jsonlrpc.NewPeerPaused(r, w, jsonlrpc.StreamCloser(r, w), jsonlrpc.Config{
		OnRawLine:      s.handleRawLine,
		OnOversizeLine: s.handleOversizeLine,
		OnClose:        s.onPeerClose,
	})
	s.peer.Start()
	state, err := s.GetState(ctx)
	if err != nil {
		s.loss.MarkClosing()
		sessCancel()
		_ = s.peer.Close()
		return nil, err
	}
	s.mu.Lock()
	if state.SessionFile != "" {
		s.sessionID = state.SessionFile
	} else {
		s.sessionID = state.SessionID
	}
	if state.Model.ContextWindow > 0 {
		s.contextWindow = state.Model.ContextWindow
	}
	s.messageCount = state.MessageCount
	s.mu.Unlock()

	wantModel := strings.TrimSpace(cfg.Model)
	wantEffort := strings.TrimSpace(cfg.Effort)
	curModel := state.Model.ID
	if state.Model.Provider != "" && curModel != "" && !strings.Contains(curModel, "/") {
		curModel = state.Model.Provider + "/" + curModel
	}
	needModel := wantModel != "" && wantModel != curModel
	needEffort := wantEffort != "" && (needModel || wantEffort != strings.TrimSpace(state.ThinkingLevel))
	if needModel || needEffort {
		modelArg, effortArg := "", ""
		if needModel {
			modelArg = wantModel
		}
		if needEffort {
			effortArg = wantEffort
		}
		if state.IsCompacting {
			if err := s.waitCompactionSettled(ctx); err != nil {
				s.loss.MarkClosing()
				sessCancel()
				_ = s.peer.Close()
				return nil, err
			}
		}
		if err := s.applyModelAndEffort(ctx, modelArg, effortArg); err != nil {
			s.loss.MarkClosing()
			sessCancel()
			_ = s.peer.Close()
			return nil, err
		}
	}
	if s.cfg.OnEvent != nil && state.MessageCount > 0 {
		s.syncSessionStatsAsync(true)
	}
	if strings.TrimSpace(state.SessionName) != "" {
		s.emitTitleIfChanged(state.SessionName)
	}
	return s, nil
}

func (s *Session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

func (s *Session) Command(ctx context.Context, cmdType string, fields map[string]any, out any) error {
	if s == nil || s.peer == nil || s.pending == nil {
		return adapters.ErrTransportClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := "pi-" + strconv.FormatInt(s.nextCmdID.Add(1), 10)
	msg := make(map[string]any, len(fields)+2)
	maps.Copy(msg, fields)
	msg["id"] = id
	msg["type"] = cmdType

	resp, err := s.pending.Await(ctx, s.peer, id, func() error {
		return s.peer.SendRaw(msg)
	})
	if err != nil {
		if errors.Is(err, jsonlrpc.ErrPeerClosed) {
			return fmt.Errorf("%w: %w", adapters.ErrTransportClosed, err)
		}
		return err
	}
	return decodePiResponse(cmdType, resp, out)
}

func decodePiResponse(cmdType string, resp piResponse, out any) error {
	if !resp.Success {
		if resp.Error != "" {
			return errors.New("pi: " + resp.Error)
		}
		return fmt.Errorf("pi: command %s failed", cmdType)
	}
	if out != nil && len(resp.Data) > 0 {
		return json.Unmarshal(resp.Data, out)
	}
	return nil
}

func (s *Session) GetState(ctx context.Context) (State, error) {
	var st State
	err := s.Command(ctx, "get_state", nil, &st)
	return st, err
}

type piSessionStats struct {
	Tokens struct {
		Input      int64 `json:"input"`
		Output     int64 `json:"output"`
		CacheRead  int64 `json:"cacheRead"`
		CacheWrite int64 `json:"cacheWrite"`
	} `json:"tokens"`
	ContextUsage *struct {
		Tokens        *int64 `json:"tokens"`
		ContextWindow int64  `json:"contextWindow"`
	} `json:"contextUsage"`
}

func (s *Session) syncSessionStatsAsync(allowNullContextReset bool) {
	if s == nil || s.cfg.OnEvent == nil {
		return
	}
	s.mu.Lock()
	startSeq := s.usageSeq
	s.mu.Unlock()
	go func() {
		baseCtx := s.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
		defer cancel()
		var stats piSessionStats
		if err := s.Command(ctx, "get_session_stats", nil, &stats); err != nil {
			return
		}
		s.mu.Lock()
		stale := s.usageSeq != startSeq
		s.mu.Unlock()
		if stale {
			return
		}
		usage := s.buildStatsUsage(stats, allowNullContextReset)
		if usage == nil || baseCtx.Err() != nil {
			return
		}
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventUsage,
			SessionID: s.SessionID(),
			Usage:     usage,
		})
	}()
}

func (s *Session) buildStatsUsage(stats piSessionStats, allowNullContextReset bool) *adapters.TokenUsage {
	s.mu.Lock()
	ctxWin := s.contextWindow
	postCompact := s.postCompactEstimate
	s.mu.Unlock()

	var u adapters.TokenUsage
	hasAny := false
	if stats.Tokens.Input > 0 || stats.Tokens.Output > 0 || stats.Tokens.CacheRead > 0 || stats.Tokens.CacheWrite > 0 {
		u.SessionInputTokens = max(stats.Tokens.Input, 0)
		u.SessionOutputTokens = max(stats.Tokens.Output, 0)
		u.SessionCacheReadTokens = max(stats.Tokens.CacheRead, 0)
		u.SessionCacheWriteTokens = max(stats.Tokens.CacheWrite, 0)
		hasAny = true
	}
	if stats.ContextUsage != nil {
		if stats.ContextUsage.ContextWindow > 0 {
			u.ContextWindow = stats.ContextUsage.ContextWindow
			ctxWin = stats.ContextUsage.ContextWindow
			hasAny = true
		}
		if stats.ContextUsage.Tokens != nil && *stats.ContextUsage.Tokens > 0 {
			u.TotalTokens = *stats.ContextUsage.Tokens
			u.AuthoritativeContext = true
			if postCompact > 0 {
				u.ResetContext = true
			}
			hasAny = true
		} else if postCompact > 0 {
			u.TotalTokens = postCompact
			u.ResetContext = true
			hasAny = true
		} else if allowNullContextReset && stats.ContextUsage.Tokens == nil && ctxWin > 0 {
			u.TotalTokens = 0
			u.ResetContext = true
			hasAny = true
		}
	} else if postCompact > 0 {
		u.TotalTokens = postCompact
		u.ResetContext = true
		hasAny = true
	}
	if !hasAny {
		return nil
	}
	return s.enrichPiUsage(&u)
}

func (s *Session) waitCompactionSettled(ctx context.Context) error {
	for i := 0; i < 60; i++ {
		st, err := s.GetState(ctx)
		if err != nil {
			return err
		}
		if !st.IsCompacting {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return errors.New("pi: timed out waiting for compaction to settle")
}

// Send dispatches a Pi prompt (with optional steer or followUp behavior after
// waiting out any active compaction).
func (s *Session) Send(ctx context.Context, req adapters.PromptRequest) error {
	enforceLegacyImageCap := s.cfg.CLIVersion == "" ||
		adapters.CompareVersions(s.cfg.CLIVersion, MinImageAutoShrinkVersion) < 0
	var images []map[string]any
	var textParts []string
	for _, part := range req.Parts {
		if part.Type == "image" && part.Data != "" {
			if enforceLegacyImageCap && base64.StdEncoding.DecodedLen(len(part.Data)) > MaxLegacyImageBytes {
				return ErrLegacyImageTooLarge
			}
			images = append(images, map[string]any{
				"type":     "image",
				"mimeType": part.MIMEType,
				"data":     part.Data,
			})
			continue
		}
		if txt := strings.TrimSpace(part.Text); txt != "" {
			textParts = append(textParts, txt)
		}
	}
	if err := s.waitCompactionSettled(ctx); err != nil {
		return err
	}
	msgText := req.Text
	if len(textParts) > 0 {
		prefix := strings.Join(textParts, "\n")
		if strings.TrimSpace(msgText) != "" {
			if adapters.IsSlashCommand(msgText) {
				msgText = msgText + "\n\n" + prefix
			} else {
				msgText = prefix + "\n\n" + msgText
			}
		} else {
			msgText = prefix
		}
	}
	fields := map[string]any{"message": msgText}
	if req.Steer {
		fields["streamingBehavior"] = "steer"
	} else if req.FollowUp {
		fields["streamingBehavior"] = "followUp"
	}
	if len(images) > 0 {
		fields["images"] = images
	}
	var promptResp struct {
		Disposition  string `json:"disposition"`
		AgentInvoked *bool  `json:"agentInvoked"`
	}
	if err := s.Command(ctx, "prompt", fields, &promptResp); err != nil {
		return err
	}
	commandOnly := strings.EqualFold(strings.TrimSpace(promptResp.Disposition), "handled") ||
		(promptResp.AgentInvoked != nil && !*promptResp.AgentInvoked)
	if commandOnly {
		s.mu.Lock()
		s.turnActive = false
		clear(s.toolPartial)
		s.mu.Unlock()
		if s.cfg.OnEvent != nil {
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:      adapters.EventTurnCompleted,
				SessionID: s.SessionID(),
			})
		}
		return nil
	}
	if !req.Steer && !req.FollowUp {
		s.emitTurnStartedOnce()
	}
	return nil
}

func (s *Session) Interrupt(ctx context.Context) error {
	return s.Command(ctx, "abort", nil, nil)
}

// SetModel updates Pi's model and optional thinking level after compaction settles.
func (s *Session) SetModel(ctx context.Context, model, effort string) error {
	if err := s.waitCompactionSettled(ctx); err != nil {
		return err
	}
	return s.applyModelAndEffort(ctx, strings.TrimSpace(model), strings.TrimSpace(effort))
}

func (s *Session) applyModelAndEffort(ctx context.Context, model, effort string) error {
	if model != "" {
		provider, modelID := splitProviderModel(model)
		fields := map[string]any{"modelId": modelID}
		if provider != "" {
			fields["provider"] = provider
		}
		var setResp struct {
			ContextWindow int64 `json:"contextWindow"`
		}
		if err := s.Command(ctx, "set_model", fields, &setResp); err != nil {
			return err
		}
		if setResp.ContextWindow > 0 {
			s.mu.Lock()
			s.contextWindow = setResp.ContextWindow
			s.mu.Unlock()
		}
	}
	if effort != "" {
		return s.Command(ctx, "set_thinking_level", map[string]any{"level": effort}, nil)
	}
	return nil
}

func (s *Session) enrichPiUsage(usage *adapters.TokenUsage) *adapters.TokenUsage {
	if usage == nil {
		return nil
	}
	s.mu.Lock()
	if usage.ContextWindow > 0 {
		s.contextWindow = usage.ContextWindow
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

// SetPermissionMode enforces Pi's full-access-only contract.
func (s *Session) SetPermissionMode(_ context.Context, mode adapters.PermissionMode) error {
	if mode != adapters.PermissionFullAccess {
		return ErrFullAccessOnly
	}
	return nil
}

// SetTitle updates Pi's session name via the set_session_name RPC command.
func (s *Session) SetTitle(ctx context.Context, title string) error {
	trimmed := strings.TrimSpace(title)
	if err := s.Command(ctx, "set_session_name", map[string]any{"name": trimmed}, nil); err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "unknown command") || strings.Contains(low, "unsupported") {
			return adapters.ErrTitleSyncUnsupported
		}
		return err
	}
	s.mu.Lock()
	s.lastTitle = trimmed
	s.mu.Unlock()
	return nil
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
	sessID := s.sessionID
	s.mu.Unlock()
	if s.cfg.OnEvent != nil {
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventTitle,
			SessionID: sessID,
			Detail:    title,
		})
	}
}

func (s *Session) syncSessionNameAsync() {
	if s == nil || s.cfg.OnEvent == nil || s.peer == nil || s.pending == nil {
		return
	}
	go func() {
		baseCtx := s.ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		ctx, cancel := context.WithTimeout(baseCtx, 3*time.Second)
		defer cancel()
		st, err := s.GetState(ctx)
		if err != nil || baseCtx.Err() != nil {
			return
		}
		if strings.TrimSpace(st.SessionName) != "" {
			s.emitTitleIfChanged(st.SessionName)
		}
	}()
}

// AppendSessionNameToFile appends a Pi session_info entry to an existing local session JSONL file.
func AppendSessionNameToFile(sessionFile, title string) error {
	cleanPath := strings.TrimSpace(sessionFile)
	if cleanPath == "" {
		return errors.New("pi: session file path is required")
	}
	info, err := os.Lstat(cleanPath)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("pi: session file must be a regular non-symlink file")
	}
	unlock := pathguard.LockPath(cleanPath)
	defer unlock()

	parentID, needsNewline := readPiSessionTailInfo(cleanPath)
	var idBytes [4]byte
	_, _ = rand.Read(idBytes[:])
	entry := map[string]any{
		"type":      "session_info",
		"id":        hex.EncodeToString(idBytes[:]),
		"parentId":  parentID,
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"name":      strings.TrimSpace(title),
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	var payload []byte
	if needsNewline {
		payload = append(payload, '\n')
	}
	payload = append(payload, line...)
	payload = append(payload, '\n')

	f, err := os.OpenFile(cleanPath, os.O_WRONLY|os.O_APPEND, 0o600)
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

func readPiSessionTailInfo(path string) (parentID any, needsNewline bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return nil, false
	}
	const tailWindow = 64 * 1024
	start := st.Size() - tailWindow
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, false
	}
	buf, err := io.ReadAll(io.LimitReader(f, tailWindow+1))
	if err != nil || len(buf) == 0 {
		return nil, false
	}
	needsNewline = buf[len(buf)-1] != '\n'
	lines := bytes.Split(buf, []byte{'\n'})
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := bytes.TrimSpace(lines[i])
		if len(trimmed) == 0 {
			continue
		}
		var rec struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(trimmed, &rec) == nil && rec.Type != "session" && strings.TrimSpace(rec.ID) != "" {
			return strings.TrimSpace(rec.ID), needsNewline
		}
	}
	return nil, needsNewline
}

func (s *Session) Compact(ctx context.Context, instructions string) error {
	var fields map[string]any
	if clean := strings.TrimSpace(instructions); clean != "" {
		fields = map[string]any{"customInstructions": clean}
	}
	return s.Command(ctx, "compact", fields, nil)
}

func (s *Session) ListCommands(ctx context.Context) ([]adapters.SlashCommand, error) {
	var resp struct {
		Commands []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Source      string `json:"source"`
		} `json:"commands"`
	}
	if err := s.Command(ctx, "get_commands", nil, &resp); err != nil {
		return nil, err
	}
	out := make([]adapters.SlashCommand, 0, len(resp.Commands))
	for _, cmd := range resp.Commands {
		name := strings.TrimPrefix(strings.TrimSpace(cmd.Name), "/")
		if name == "" {
			continue
		}
		src := strings.ToLower(strings.TrimSpace(cmd.Source))
		if src == "" {
			if strings.HasPrefix(name, "skill:") {
				src = "skill"
			} else {
				src = "extension"
			}
		}
		out = append(out, adapters.SlashCommand{
			Name:        name,
			Description: strings.TrimSpace(cmd.Description),
			Source:      src,
		})
	}
	return out, nil
}

// Close closes the Pi RPC peer, cleans up any temp system-prompt file, and stops the process tree.
func (s *Session) Close(_ context.Context) error {
	s.loss.MarkClosing()
	if s.subTail != nil {
		s.subTail.stopAll()
	}
	if s.cancel != nil {
		s.cancel()
	}
	err := s.peer.Close()
	procspawn.StopProcess(s.proc)
	if s.tempPrompt != "" {
		_ = os.Remove(s.tempPrompt)
	}
	if s.tempExt != "" {
		_ = os.Remove(s.tempExt)
	}
	return err
}

func (s *Session) onPeerClose(err error) {
	if s.subTail != nil {
		s.subTail.stopAll()
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.pending.CloseAll()
	s.loss.OnPeerClose(s.cfg.OnEvent, s.SessionID(), "pi stream closed unexpectedly", err)
}

func (s *Session) emitTurnStartedOnce() {
	if s.cfg.OnEvent == nil {
		return
	}
	s.mu.Lock()
	if s.turnActive {
		s.mu.Unlock()
		return
	}
	s.turnActive = true
	s.turnSawUsage = false
	s.mu.Unlock()
	s.cfg.OnEvent(adapters.SessionEvent{
		Kind:      adapters.EventTurnStarted,
		SessionID: s.SessionID(),
	})
}

func (s *Session) handleRawLine(line []byte) bool {
	var head struct {
		ID                    string          `json:"id"`
		Type                  string          `json:"type"`
		Method                string          `json:"method"`
		Command               string          `json:"command"`
		Success               bool            `json:"success"`
		Data                  json.RawMessage `json:"data"`
		Error                 string          `json:"error"`
		ErrorMessage          string          `json:"errorMessage"`
		Aborted               bool            `json:"aborted"`
		WillRetry             bool            `json:"willRetry"`
		ToolCallID            string          `json:"toolCallId"`
		ToolName              string          `json:"toolName"`
		IsError               bool            `json:"isError"`
		Args                  json.RawMessage `json:"args"`
		Result                json.RawMessage `json:"result"`
		PartialResult         json.RawMessage `json:"partialResult"`
		Usage                 json.RawMessage `json:"usage"`
		Message               json.RawMessage `json:"message"`
		NotifyType            string          `json:"notifyType"`
		StatusKey             string          `json:"statusKey"`
		StatusText            string          `json:"statusText"`
		Key                   string          `json:"key"`
		Text                  string          `json:"text"`
		AssistantMessageEvent *struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
		} `json:"assistantMessageEvent"`
	}
	if err := json.Unmarshal(line, &head); err != nil || head.Type == "" {
		return true
	}

	if head.Type == "response" && head.ID != "" {
		s.pending.Resolve(head.ID, piResponse{
			ID:      head.ID,
			Type:    head.Type,
			Command: head.Command,
			Success: head.Success,
			Data:    head.Data,
			Error:   head.Error,
		})
		return true
	}

	if head.Type == "extension_ui_request" {
		if isPiExtensionDecoration(head.Method) {
			if strings.EqualFold(head.Method, "notify") && s.cfg.OnEvent != nil {
				if note := extractPiNotifyMessage(head.Message, head.NotifyType); note != "" {
					s.cfg.OnEvent(adapters.SessionEvent{
						Kind:        adapters.EventNotice,
						SessionID:   s.SessionID(),
						Detail:      note,
						NoticeLevel: normalizePiNotifyLevel(head.NotifyType),
						Transient:   true,
					})
				}
			} else if strings.EqualFold(head.Method, "setStatus") && s.cfg.OnEvent != nil {
				statusKey := strings.TrimSpace(head.StatusKey)
				if statusKey == "" {
					statusKey = strings.TrimSpace(head.Key)
				}
				statusText := head.StatusText
				if statusText == "" {
					statusText = head.Text
				}
				if statusKey == "metis:telemetry" && strings.TrimSpace(statusText) != "" {
					if usage, sig := parseMetisTelemetryUsage(statusText); usage != nil {
						if enriched := s.enrichPiUsage(usage); enriched != nil && s.acceptTelemetrySig(sig) {
							s.cfg.OnEvent(adapters.SessionEvent{
								Kind:      adapters.EventUsage,
								SessionID: s.SessionID(),
								Usage:     enriched,
							})
						}
					}
				} else if statusKey == "neowarp:context" && strings.TrimSpace(statusText) != "" {
					if instr := parsePiContextInstructionsTokens(statusText); instr > 0 {
						s.mu.Lock()
						changed := s.instructionsTokens != instr
						s.instructionsTokens = instr
						ctxWin := s.contextWindow
						s.mu.Unlock()
						if changed {
							s.cfg.OnEvent(adapters.SessionEvent{
								Kind:      adapters.EventUsage,
								SessionID: s.SessionID(),
								Usage: &adapters.TokenUsage{
									InstructionsTokens: instr,
									ContextWindow:      ctxWin,
								},
							})
						}
					}
				}
			}
			return true
		}
		go s.handleExtensionDialog(head.ID, head.Method, line)
		return true
	}

	if s.cfg.OnEvent == nil {
		return true
	}
	switch head.Type {
	case "agent_start", "turn_start":
		s.emitTurnStartedOnce()
	case "message_start":
		var startMsg struct {
			Role string `json:"role"`
		}
		if len(head.Message) > 0 && json.Unmarshal(head.Message, &startMsg) == nil &&
			strings.EqualFold(strings.TrimSpace(startMsg.Role), "assistant") {
			s.mu.Lock()
			s.msgSpeed.Reset()
			s.mu.Unlock()
		}
	case "message_update":
		s.emitTurnStartedOnce()
		if head.AssistantMessageEvent != nil {
			evType := head.AssistantMessageEvent.Type
			delta := head.AssistantMessageEvent.Delta
			switch evType {
			case "start", "text_start", "text_end", "thinking_start", "thinking_end", "toolcall_start", "toolcall_end":
				s.mu.Lock()
				s.msgSpeed.BreakWindow()
				s.mu.Unlock()
			case "text_delta":
				if delta != "" {
					s.mu.Lock()
					s.msgSpeed.ObserveDelta(s.now(), "text", delta)
					s.mu.Unlock()
					s.cfg.OnEvent(adapters.SessionEvent{
						Kind:      adapters.EventTextDelta,
						SessionID: s.SessionID(),
						Delta:     delta,
					})
				}
			case "thinking_delta":
				if delta != "" {
					s.mu.Lock()
					s.msgSpeed.ObserveDelta(s.now(), "thinking", delta)
					s.mu.Unlock()
					s.cfg.OnEvent(adapters.SessionEvent{
						Kind:      adapters.EventThinkingDelta,
						SessionID: s.SessionID(),
						Delta:     delta,
					})
				}
			case "toolcall_delta":
				if delta != "" {
					s.mu.Lock()
					s.msgSpeed.ObserveDelta(s.now(), "toolcall", delta)
					s.mu.Unlock()
				}
			}
		}
	case "message_end":
		var msg struct {
			ID           string          `json:"id"`
			ResponseID   string          `json:"responseId"`
			Provider     string          `json:"provider"`
			Timestamp    float64         `json:"timestamp"`
			Role         string          `json:"role"`
			Display      *bool           `json:"display"`
			Content      json.RawMessage `json:"content"`
			StopReason   string          `json:"stopReason"`
			ErrorMessage string          `json:"errorMessage"`
			Error        string          `json:"error"`
			WillRetry    bool            `json:"willRetry"`
			Usage        json.RawMessage `json:"usage"`
		}
		if len(head.Message) > 0 && json.Unmarshal(head.Message, &msg) == nil {
			if strings.EqualFold(strings.TrimSpace(msg.Role), "custom") && msg.Display != nil && *msg.Display {
				if customText := strings.TrimSpace(extractPiPartialText(msg.Content)); customText != "" {
					s.cfg.OnEvent(adapters.SessionEvent{
						Kind:      adapters.EventNotice,
						SessionID: s.SessionID(),
						Detail:    customText,
					})
				}
			}
			isAssistant := strings.EqualFold(strings.TrimSpace(msg.Role), "assistant")
			if usage := s.enrichPiUsage(parsePiUsage(msg.Usage)); usage != nil {
				usageKey := piMessageUsageKey(msg.Provider, msg.ResponseID, msg.ID, msg.Timestamp)
				if usageKey == "" {
					usageKey = "pi-msg-" + strconv.FormatInt(s.nextCmdID.Add(1), 10)
				}
				usage.UsageKey = usageKey
				s.mu.Lock()
				if isAssistant {
					stopReason := strings.TrimSpace(msg.StopReason)
					if stopReason == "" || stopReason == "stop" || stopReason == "length" || stopReason == "toolUse" {
						if tps, kind := s.msgSpeed.Estimate(usage.OutputTokens, false); tps > 0 {
							usage.OutputTokensPerSec = tps
							usage.OutputSpeedKind = kind
						}
					}
					s.msgSpeed.Reset()
				}
				s.messageCount++
				s.postCompactEstimate = 0
				s.lastMsgUsageKey = usageKey
				s.usageSeq++
				s.turnSawUsage = true
				s.mu.Unlock()
				s.cfg.OnEvent(adapters.SessionEvent{
					Kind:      adapters.EventUsage,
					SessionID: s.SessionID(),
					Usage:     usage,
				})
			} else if isAssistant {
				s.mu.Lock()
				s.msgSpeed.Reset()
				s.mu.Unlock()
			}
			errText := strings.TrimSpace(msg.ErrorMessage)
			if errText == "" {
				errText = strings.TrimSpace(msg.Error)
			}
			if head.WillRetry || msg.WillRetry {
				if errText != "" {
					s.cfg.OnEvent(adapters.SessionEvent{
						Kind:        adapters.EventNotice,
						SessionID:   s.SessionID(),
						Detail:      errText,
						NoticeLevel: "warning",
						Transient:   true,
					})
				}
			} else if strings.EqualFold(msg.StopReason, "error") || errText != "" {
				if errText == "" {
					errText = "pi message failed"
				}
				s.mu.Lock()
				s.turnActive = false
				clear(s.toolPartial)
				s.mu.Unlock()
				s.cfg.OnEvent(adapters.SessionEvent{
					Kind:      adapters.EventError,
					SessionID: s.SessionID(),
					IsError:   true,
					Detail:    errText,
				})
			}
		}
	case "turn_end":
		if usage := s.enrichPiUsage(parsePiUsage(head.Usage)); usage != nil {
			s.mu.Lock()
			usageKey := s.lastMsgUsageKey
			s.postCompactEstimate = 0
			s.usageSeq++
			s.turnSawUsage = true
			s.mu.Unlock()
			if usageKey != "" {
				usage.UsageKey = usageKey
			}
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:      adapters.EventUsage,
				SessionID: s.SessionID(),
				Usage:     usage,
			})
		}
	case "tool_execution_start":
		s.emitTurnStartedOnce()
		if head.ToolCallID != "" {
			s.mu.Lock()
			delete(s.toolPartial, head.ToolCallID)
			s.mu.Unlock()
		}
		fp, diffPatch, added, removed := extractPiToolInputDiff(head.ToolName, head.Args)
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventToolStart,
			SessionID: s.SessionID(),
			ItemID:    head.ToolCallID,
			ToolName:  head.ToolName,
			RawInput:  head.Args,
			FilePath:  fp,
			DiffPatch: diffPatch,
			Added:     added,
			Removed:   removed,
		})
		if s.subTail != nil {
			s.subTail.observeTool(head.ToolName, head.Args, nil)
		}
	case "tool_execution_update":
		delta, replace := s.diffToolPartial(head.ToolCallID, extractPiPartialText(head.PartialResult))
		diffPatch, added, removed := extractPiToolOutputDiff(head.PartialResult)
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:          adapters.EventToolUpdate,
			SessionID:     s.SessionID(),
			ItemID:        head.ToolCallID,
			ToolName:      head.ToolName,
			Delta:         delta,
			ReplaceOutput: replace,
			RawOutput:     head.PartialResult,
			DiffPatch:     diffPatch,
			Added:         added,
			Removed:       removed,
		})
		if s.subTail != nil {
			s.subTail.observeTool(head.ToolName, nil, head.PartialResult)
		}
	case "tool_execution_end":
		if head.ToolCallID != "" {
			s.mu.Lock()
			delete(s.toolPartial, head.ToolCallID)
			s.mu.Unlock()
		}
		diffPatch, added, removed := extractPiToolOutputDiff(head.Result)
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventToolEnd,
			SessionID: s.SessionID(),
			ItemID:    head.ToolCallID,
			ToolName:  head.ToolName,
			RawOutput: head.Result,
			IsError:   head.IsError,
			DiffPatch: diffPatch,
			Added:     added,
			Removed:   removed,
		})
		if s.subTail != nil {
			s.subTail.observeTool(head.ToolName, nil, head.Result)
		}
	case "compaction_start", "auto_compaction_start":
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventCompactionStart,
			SessionID: s.SessionID(),
		})
	case "compaction_end", "auto_compaction_end":
		if head.Aborted {
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:       adapters.EventCompaction,
				SessionID:  s.SessionID(),
				IsError:    true,
				StopReason: "aborted",
			})
			return true
		}
		var compRes struct {
			TokensBefore         int64           `json:"tokensBefore"`
			EstimatedTokensAfter int64           `json:"estimatedTokensAfter"`
			Summary              string          `json:"summary"`
			Usage                json.RawMessage `json:"usage"`
		}
		hasResult := len(bytes.TrimSpace(head.Result)) > 0 &&
			!bytes.Equal(bytes.TrimSpace(head.Result), []byte("null")) &&
			json.Unmarshal(head.Result, &compRes) == nil
		if !hasResult && strings.TrimSpace(head.ErrorMessage) != "" {
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:       adapters.EventCompaction,
				SessionID:  s.SessionID(),
				IsError:    true,
				StopReason: "failed",
				Detail:     strings.TrimSpace(head.ErrorMessage),
			})
			return true
		}
		detail := ""
		if hasResult && compRes.TokensBefore > 0 {
			detail = adapters.FormatCompactionDetail(compRes.TokensBefore, compRes.EstimatedTokensAfter)
		}
		afterTokens := compRes.EstimatedTokensAfter
		if afterTokens <= 0 && strings.TrimSpace(compRes.Summary) != "" {
			s.mu.Lock()
			instr := s.instructionsTokens
			s.mu.Unlock()
			afterTokens = instr + max(int64(len(compRes.Summary))/4, 1)
		}
		var compUsage *adapters.TokenUsage
		if parsed := parsePiUsage(compRes.Usage); parsed != nil {
			compUsage = parsed
			compUsage.UsageKey = "pi-compact-" + strconv.FormatInt(s.nextCmdID.Add(1), 10)
		} else {
			compUsage = &adapters.TokenUsage{}
		}
		compUsage.TotalTokens = max(afterTokens, 0)
		compUsage.ResetContext = true
		compUsage = s.enrichPiUsage(compUsage)

		s.mu.Lock()
		s.postCompactEstimate = max(afterTokens, 0)
		s.usageSeq++
		hasMsgs := s.messageCount > 0
		s.mu.Unlock()

		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventCompaction,
			SessionID: s.SessionID(),
			Detail:    detail,
			Usage:     compUsage,
		})
		if hasMsgs {
			s.syncSessionStatsAsync(false)
		}
	case "error":
		detail := strings.TrimSpace(head.Error)
		if detail == "" {
			detail = strings.TrimSpace(head.ErrorMessage)
		}
		if detail == "" {
			detail = "pi error"
		}
		if head.WillRetry {
			s.cfg.OnEvent(adapters.SessionEvent{
				Kind:        adapters.EventNotice,
				SessionID:   s.SessionID(),
				Detail:      detail,
				NoticeLevel: "warning",
				Transient:   true,
			})
			return true
		}
		s.mu.Lock()
		s.turnActive = false
		clear(s.toolPartial)
		s.mu.Unlock()
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventError,
			SessionID: s.SessionID(),
			IsError:   true,
			Detail:    detail,
		})
	case "agent_end":
		if head.WillRetry {
			return true
		}
		s.mu.Lock()
		sawUsage := s.turnSawUsage
		s.turnSawUsage = false
		s.turnActive = false
		clear(s.toolPartial)
		s.mu.Unlock()
		if !sawUsage {
			if usage := s.enrichPiUsage(parsePiUsage(head.Usage)); usage != nil {
				usage.TurnCumulative = true
				s.cfg.OnEvent(adapters.SessionEvent{
					Kind:      adapters.EventUsage,
					SessionID: s.SessionID(),
					Usage:     usage,
				})
			}
		}
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventTurnCompleted,
			SessionID: s.SessionID(),
		})
		s.syncSessionNameAsync()
	}
	return true
}

func extractPiToolInputDiff(toolName string, raw json.RawMessage) (filePath, diffPatch string, added, removed int) {
	filePath, diffPatch, added, removed = adapters.ExtractToolInputDiff(toolName, "", raw)
	if filePath == "" && len(bytes.TrimSpace(raw)) > 0 {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			for _, k := range []string{"path", "file_path", "filepath", "file"} {
				if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
					filePath = strings.TrimSpace(s)
					break
				}
			}
		}
	}
	return filePath, diffPatch, added, removed
}

func extractPiToolOutputDiff(raw json.RawMessage) (diffPatch string, added, removed int) {
	_, diffPatch, added, removed = adapters.ExtractToolOutputDiff("", raw)
	return diffPatch, added, removed
}

func piMessageUsageKey(provider, responseID, msgID string, ts float64) string {
	if rid := strings.TrimSpace(responseID); rid != "" {
		if prov := strings.TrimSpace(provider); prov != "" {
			return prov + ":" + rid
		}
		return rid
	}
	if ts > 0 {
		return "m-" + strconv.FormatInt(int64(ts), 10)
	}
	if id := strings.TrimSpace(msgID); id != "" {
		return "id-" + id
	}
	return ""
}

func parsePiUsage(raw json.RawMessage) *adapters.TokenUsage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	num := func(keys ...string) int64 {
		for _, k := range keys {
			if f, ok := m[k].(float64); ok && f > 0 {
				return int64(f)
			}
		}
		return 0
	}
	in := num("input", "inputTokens", "input_tokens")
	out := num("output", "outputTokens", "output_tokens")
	cacheRead := num("cacheRead", "cacheReadTokens", "cache_read_tokens")
	cacheWrite := num("cacheWrite", "cacheWriteTokens", "cache_write_tokens")
	total := num("totalTokens", "total_tokens", "total")
	win := num("contextWindow", "context_window")
	if total == 0 {
		total = in + out + cacheRead + cacheWrite
	}
	if total <= 0 && win <= 0 {
		return nil
	}
	return &adapters.TokenUsage{
		InputTokens:      in,
		OutputTokens:     out,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
		TotalTokens:      total,
		ContextWindow:    win,
	}
}

func (s *Session) acceptTelemetrySig(sig string) bool {
	if sig == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastTelSig == sig {
		return false
	}
	s.lastTelSig = sig
	return true
}

func parseMetisTelemetryUsage(raw string) (*adapters.TokenUsage, string) {
	var snap struct {
		ContextUsage *struct {
			Tokens        *float64 `json:"tokens"`
			ContextWindow float64  `json:"contextWindow"`
		} `json:"contextUsage"`
		SessionUsage *struct {
			Input      float64 `json:"input"`
			Output     float64 `json:"output"`
			CacheRead  float64 `json:"cacheRead"`
			CacheWrite float64 `json:"cacheWrite"`
		} `json:"sessionUsage"`
		CacheLastPct *float64 `json:"cacheLastPct"`
		Throughput   *struct {
			TokensPerSecond float64 `json:"tokensPerSecond"`
			Kind            string  `json:"kind"`
		} `json:"throughput"`
	}
	if json.Unmarshal([]byte(raw), &snap) != nil {
		return nil, ""
	}
	var out adapters.TokenUsage
	hasAny := false
	if snap.ContextUsage != nil {
		if snap.ContextUsage.Tokens != nil && *snap.ContextUsage.Tokens > 0 {
			out.TotalTokens = int64(*snap.ContextUsage.Tokens)
			hasAny = true
		}
		if snap.ContextUsage.ContextWindow > 0 {
			out.ContextWindow = int64(snap.ContextUsage.ContextWindow)
			hasAny = true
		}
	}
	if snap.SessionUsage != nil {
		if snap.SessionUsage.Input > 0 {
			out.SessionInputTokens = int64(snap.SessionUsage.Input)
			hasAny = true
		}
		if snap.SessionUsage.Output > 0 {
			out.SessionOutputTokens = int64(snap.SessionUsage.Output)
			hasAny = true
		}
		if snap.SessionUsage.CacheRead > 0 {
			out.SessionCacheReadTokens = int64(snap.SessionUsage.CacheRead)
			hasAny = true
		}
		if snap.SessionUsage.CacheWrite > 0 {
			out.SessionCacheWriteTokens = int64(snap.SessionUsage.CacheWrite)
			hasAny = true
		}
	}
	if snap.CacheLastPct != nil && *snap.CacheLastPct >= 0 && *snap.CacheLastPct <= 100 {
		out.CacheHitPct = *snap.CacheLastPct
		out.HasCacheHitPct = true
		hasAny = true
	}
	if snap.Throughput != nil && snap.Throughput.TokensPerSecond > 0 {
		out.OutputTokensPerSec = snap.Throughput.TokensPerSecond
		out.OutputSpeedKind = strings.TrimSpace(snap.Throughput.Kind)
		hasAny = true
	}
	if !hasAny {
		return nil, ""
	}
	sig := fmt.Sprintf(
		"%d|%d|%d|%d|%d|%d|%v:%.1f|%.1f:%s",
		out.TotalTokens, out.ContextWindow,
		out.SessionInputTokens, out.SessionCacheReadTokens, out.SessionCacheWriteTokens, out.SessionOutputTokens,
		out.HasCacheHitPct, out.CacheHitPct, out.OutputTokensPerSec, out.OutputSpeedKind,
	)
	return &out, sig
}

func extractPiPartialText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return s
	}
	var obj struct {
		Text    string `json:"text"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(trimmed, &obj) == nil {
		if obj.Text != "" {
			return obj.Text
		}
		var parts []string
		for _, c := range obj.Content {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func (s *Session) diffToolPartial(toolCallID, fullText string) (string, bool) {
	if fullText == "" {
		return "", false
	}
	if toolCallID == "" {
		return fullText, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.toolPartial == nil {
		s.toolPartial = make(map[string]string)
	}
	prev := s.toolPartial[toolCallID]
	if prev == "" {
		s.toolPartial[toolCallID] = fullText
		return fullText, false
	}
	if strings.HasPrefix(fullText, prev) {
		s.toolPartial[toolCallID] = fullText
		return fullText[len(prev):], false
	}
	if fullText != prev {
		s.toolPartial[toolCallID] = fullText
		return fullText, true
	}
	return "", false
}

func (s *Session) handleOversizeLine(prefix string, _ int) {
	if s.cfg.OnEvent == nil {
		return
	}
	salvaged, ok := SalvageSkippedEvent(prefix)
	if !ok {
		return
	}
	switch salvaged.Type {
	case "agent_end":
		s.mu.Lock()
		s.turnActive = false
		clear(s.toolPartial)
		s.mu.Unlock()
		s.cfg.OnEvent(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, SessionID: s.SessionID()})
	case "tool_execution_end":
		if salvaged.ToolCallID != "" {
			s.mu.Lock()
			delete(s.toolPartial, salvaged.ToolCallID)
			s.mu.Unlock()
		}
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventToolEnd,
			SessionID: s.SessionID(),
			ItemID:    salvaged.ToolCallID,
			ToolName:  salvaged.ToolName,
		})
	case "tool_execution_start":
		s.cfg.OnEvent(adapters.SessionEvent{
			Kind:      adapters.EventToolStart,
			SessionID: s.SessionID(),
			ItemID:    salvaged.ToolCallID,
			ToolName:  salvaged.ToolName,
		})
	}
}

func isPiExtensionDecoration(method string) bool {
	switch strings.ToLower(strings.TrimSpace(method)) {
	case "notify", "setstatus", "setwidget", "settitle", "seteditortext", "set_editor_text":
		return true
	default:
		return false
	}
}

func normalizePiNotifyLevel(notifyType string) string {
	switch strings.ToLower(strings.TrimSpace(notifyType)) {
	case "error":
		return "error"
	case "warning", "warn":
		return "warning"
	default:
		return "info"
	}
}

func extractPiNotifyMessage(raw json.RawMessage, notifyType string) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var msg string
	if json.Unmarshal(trimmed, &msg) != nil {
		return ""
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(notifyType)) {
	case "error":
		if !strings.HasPrefix(strings.ToLower(msg), "error:") {
			return "Error: " + msg
		}
	case "warning":
		if !strings.HasPrefix(strings.ToLower(msg), "warning:") {
			return "Warning: " + msg
		}
	}
	return msg
}

func extractPiDialogValue(dec adapters.InboundDecision) string {
	if dec.OptionID != "" {
		return dec.OptionID
	}
	if len(dec.FormResponse) == 0 {
		return ""
	}
	if v, ok := dec.FormResponse["q0"]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	for k, v := range dec.FormResponse {
		if k == "answers" {
			continue
		}
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func (s *Session) handleExtensionDialog(id, method string, raw json.RawMessage) {
	if s.cfg.OnInboundRequest == nil {
		_ = s.peer.SendRaw(map[string]any{
			"type":      "extension_ui_response",
			"id":        id,
			"cancelled": true,
		})
		return
	}
	reqCtx := s.ctx
	if reqCtx == nil {
		reqCtx = context.Background()
	}
	dec, err := s.cfg.OnInboundRequest(reqCtx, adapters.InboundRequest{
		RequestID:               id,
		Kind:                    "extension_ui_request",
		Method:                  strings.TrimSpace(method),
		RequiresUserInteraction: true,
		Payload:                 raw,
	})
	if reqCtx.Err() != nil {
		return
	}
	if err != nil || dec.Cancel {
		_ = s.peer.SendRaw(map[string]any{
			"type":      "extension_ui_response",
			"id":        id,
			"cancelled": true,
		})
		return
	}
	m := strings.ToLower(strings.TrimSpace(method))
	if m == "select" || m == "input" || m == "editor" {
		if !dec.Allow {
			_ = s.peer.SendRaw(map[string]any{
				"type":      "extension_ui_response",
				"id":        id,
				"cancelled": true,
			})
			return
		}
		_ = s.peer.SendRaw(map[string]any{
			"type":  "extension_ui_response",
			"id":    id,
			"value": extractPiDialogValue(dec),
		})
		return
	}
	resp := map[string]any{
		"type":      "extension_ui_response",
		"id":        id,
		"confirmed": dec.Allow,
	}
	if dec.OptionID != "" {
		resp["value"] = dec.OptionID
	}
	_ = s.peer.SendRaw(resp)
}

func (s *Session) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func splitProviderModel(raw string) (string, string) {
	if idx := strings.IndexByte(raw, '/'); idx > 0 {
		return raw[:idx], raw[idx+1:]
	}
	return "", raw
}

func parsePiContextInstructionsTokens(raw string) int64 {
	var snap struct {
		InstructionsTokens float64 `json:"instructionsTokens"`
	}
	if json.Unmarshal([]byte(raw), &snap) != nil || snap.InstructionsTokens <= 0 {
		return 0
	}
	return int64(snap.InstructionsTokens)
}

const piContextTelemetryExtensionJS = `export default function neowarpContextTelemetry(pi) {
  let lastSig = "";
  const est = (s) => (typeof s === "string" && s.length > 0 ? Math.ceil(Buffer.byteLength(s, "utf8") / 4) : 0);
  const emit = (ctx, wireTools) => {
    try {
      const sp = typeof ctx?.getSystemPrompt === "function" ? ctx.getSystemPrompt() : "";
      const systemTokens = est(sp);
      let toolsTokens = 0;
      let toolCount = 0;
      if (Array.isArray(wireTools)) {
        toolCount = wireTools.length;
        if (wireTools.length > 0) {
          toolsTokens = est(JSON.stringify(wireTools)) + wireTools.length * 12;
        }
      } else if (typeof pi.getAllTools === "function" && typeof pi.getActiveTools === "function") {
        const active = new Set(pi.getActiveTools());
        for (const t of pi.getAllTools()) {
          if (!t || !active.has(t.name)) continue;
          toolCount++;
          toolsTokens += est(JSON.stringify({
            name: t.name || "",
            description: t.description || "",
            parameters: t.parameters || {},
          })) + 12;
        }
      }
      const instructionsTokens = systemTokens + toolsTokens;
      if (instructionsTokens <= 0) return;
      const sig = instructionsTokens + ":" + systemTokens + ":" + toolsTokens + ":" + toolCount;
      if (sig === lastSig) return;
      lastSig = sig;
      ctx?.ui?.setStatus?.("neowarp:context", JSON.stringify({
        instructionsTokens,
        systemTokens,
        toolsTokens,
        toolCount,
      }));
    } catch {}
  };
  pi.on("session_start", (_ev, ctx) => emit(ctx));
  pi.on("mcp_servers_change", (_ev, ctx) => emit(ctx));
  pi.on("model_select", (_ev, ctx) => emit(ctx));
  pi.on("before_agent_start", (_ev, ctx) => emit(ctx));
  if (typeof pi.onProviderRequestPrepared === "function") {
    pi.onProviderRequestPrepared((ev, ctx) => {
      const wt = Array.isArray(ev?.payload?.tools) ? ev.payload.tools : undefined;
      emit(ctx, wt);
    });
  }
}
`
