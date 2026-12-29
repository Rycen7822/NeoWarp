package extplugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	MethodInitialize            = "initialize"
	MethodSessionOpen           = "session.open"
	MethodSessionSend           = "session.send"
	MethodSessionInterrupt      = "session.interrupt"
	MethodSessionCompact        = "session.compact"
	MethodSessionSetModel       = "session.set_model"
	MethodSessionSetMode        = "session.set_mode"
	MethodSessionSetPlanMode    = "session.set_plan_mode"
	MethodSessionSetReasoning   = "session.set_reasoning"
	MethodSessionListCommands   = "session.list_commands"
	MethodSessionRevert         = "session.revert"
	MethodSessionSetTitle       = "session.set_title"
	MethodSessionRespondInbound = "session.respond_inbound"
	MethodSessionClose          = "session.close"

	NotificationSessionEvent   = "session.event"
	NotificationSessionInbound = "session.inbound"

	DefaultStartupTimeout  = 15 * time.Second
	DefaultControlTimeout  = 30 * time.Second
	DefaultShutdownTimeout = 2 * time.Second
	DefaultProbeTimeout    = 15 * time.Second

	maxStderrCaptureBytes = 4096
)

// ModelSetter updates the active model and optional reasoning effort on a session.
type ModelSetter interface {
	SetModel(ctx context.Context, model, effort string) error
}

// ModeSetter updates the active adapter mode on a session.
type ModeSetter interface {
	SetMode(ctx context.Context, mode string) error
}

// PlanModeSetter toggles plan mode on a session.
type PlanModeSetter interface {
	SetPlanMode(ctx context.Context, enabled bool) error
}

// ReasoningSetter updates the reasoning effort level on a session.
type ReasoningSetter interface {
	SetReasoning(ctx context.Context, effort string) error
}

// Reverter reverts provider state back to a specified turn ID.
type Reverter interface {
	Revert(ctx context.Context, turnID string) error
}

// Adapter runs an external stdio JSONL harness plugin declared by Manifest.
type Adapter struct {
	Manifest        Manifest
	StartupTimeout  time.Duration
	ControlTimeout  time.Duration
	ShutdownTimeout time.Duration
	ProbeTimeout    time.Duration
}

var (
	_ adapters.Adapter       = (*Adapter)(nil)
	_ adapters.CommandProber = (*Adapter)(nil)
	_ adapters.LiveSession   = (*Session)(nil)
	_ adapters.CommandLister = (*Session)(nil)
	_ adapters.Compactor     = (*Session)(nil)
	_ adapters.TitleSetter   = (*Session)(nil)
	_ ModelSetter            = (*Session)(nil)
	_ ModeSetter             = (*Session)(nil)
	_ PlanModeSetter         = (*Session)(nil)
	_ ReasoningSetter        = (*Session)(nil)
	_ Reverter               = (*Session)(nil)
)

// Descriptor returns the rpcv1.AgentDescriptor derived from the plugin manifest.
func (a *Adapter) Descriptor() rpcv1.AgentDescriptor {
	var m Manifest
	if a != nil {
		m = a.Manifest
	}
	id := strings.ToLower(strings.TrimSpace(m.ID))
	if id == "" {
		id = "external"
	}
	caps := m.Capabilities
	permModes := []string{string(adapters.PermissionAsk)}
	if caps.ModeSelection {
		permModes = []string{
			string(adapters.PermissionAsk),
			string(adapters.PermissionAcceptEdits),
			string(adapters.PermissionAuto),
			string(adapters.PermissionFullAccess),
		}
	}
	return rpcv1.AgentDescriptor{
		AdapterID:           "extplugin:" + id,
		Provider:            id,
		ProtocolTier:        rpcv1.ProtocolTierOfficialRPC,
		ProtocolVersion:     strconv.Itoa(ProtocolVersion),
		SupportsSessionLoad: true,
		PermissionModes:     permModes,
		Capabilities: rpcv1.AgentCapabilities{
			NewSession:       true,
			Resume:           true,
			Cancel:           true,
			StructuredEvents: true,
			ToolChanges:      true,
			Approval:         true,
			Usage:            true,
			Checkpoint:       caps.Rewind,
			PlanMode:         caps.PlanMode,
			RewindMode:       caps.Rewind,
		},
	}
}

// Open spawns the external adapter subprocess and returns a capability-matched LiveSession.
func (a *Adapter) Open(ctx context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	sess, err := a.OpenSession(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return wrapSessionCapabilities(sess), nil
}

// OpenSession spawns the external adapter subprocess and returns the concrete Session.
func (a *Adapter) OpenSession(ctx context.Context, cfg adapters.SessionConfig) (*Session, error) {
	if a == nil {
		return nil, fmt.Errorf("%w: nil adapter", ErrInvalidManifest)
	}
	manifest, err := normalizeManifest(a.Manifest)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	program, err := resolveManifestProgram(manifest, cfg.Command)
	if err != nil {
		return nil, err
	}
	workDir, tempDir, err := resolveWorkdir(manifest, cfg)
	if err != nil {
		return nil, err
	}
	args := buildLaunchArgs(manifest, cfg)
	envOverlay := mergeEnv(manifest.Env, cfg.Env)
	stderrBuf := newLimitedBuffer(maxStderrCaptureBytes)

	piped, job, err := startPluginProcess(procspawn.LaunchSpec{
		Program:     program,
		Args:        args,
		Dir:         workDir,
		EnsureDir:   cfg.EnsureCWD && manifest.WorkdirMode == WorkdirSession,
		WSLDistro:   strings.TrimSpace(cfg.WSLDistro),
		EnvOverlay:  envOverlay,
		EnvToDelete: cfg.EnvToDelete,
		Stderr:      stderrBuf,
	})
	if err != nil {
		cleanupTempDir(tempDir)
		return nil, err
	}

	startCtx, cancel := withDefaultTimeout(ctx, a.effectiveStartupTimeout())
	defer cancel()

	sess, err := openWithStream(
		startCtx,
		piped.Stdout,
		piped.Stdin,
		piped.Process,
		job,
		tempDir,
		stderrBuf,
		manifest,
		cfg,
		a.effectiveControlTimeout(),
		a.effectiveShutdownTimeout(),
	)
	if err != nil {
		_ = piped.Stdin.Close()
		_ = piped.Stdout.Close()
		stopJobProcess(piped.Process, job, a.effectiveShutdownTimeout())
		cleanupTempDir(tempDir)
		return nil, annotateStderr(err, stderrBuf)
	}
	return sess, nil
}

// ProbeModels launches a bounded plugin handshake to query advertised models.
func (a *Adapter) ProbeModels(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
	if a == nil {
		return catalog.ProbeResult{}, fmt.Errorf("%w: nil adapter", ErrInvalidManifest)
	}
	manifest, err := normalizeManifest(a.Manifest)
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	probeCtx, cancel := withDefaultTimeout(ctx, a.effectiveProbeTimeout())
	defer cancel()

	program, err := resolveManifestProgram(manifest, "")
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	cfg := adapters.SessionConfig{
		WSLDistro:   strings.TrimSpace(scope.WSLDistro),
		AccountHome: strings.TrimSpace(scope.AccountKey),
	}
	workDir, tempDir, err := resolveWorkdir(manifest, cfg)
	if err != nil {
		return catalog.ProbeResult{}, err
	}
	defer cleanupTempDir(tempDir)

	stderrBuf := newLimitedBuffer(maxStderrCaptureBytes)
	piped, job, err := startPluginProcess(procspawn.LaunchSpec{
		Program:    program,
		Args:       slices.Clone(manifest.Args),
		Dir:        workDir,
		WSLDistro:  cfg.WSLDistro,
		EnvOverlay: maps.Clone(manifest.Env),
		Stderr:     stderrBuf,
	})
	if err != nil {
		return catalog.ProbeResult{}, err
	}

	peer := jsonlrpc.NewPeerPaused(piped.Stdout, piped.Stdin, jsonlrpc.StreamCloser(piped.Stdout, piped.Stdin), jsonlrpc.Config{})
	peer.Start()
	defer func() {
		_ = peer.Close()
		<-peer.Done()
		stopJobProcess(piped.Process, job, a.effectiveShutdownTimeout())
	}()

	initResp, err := performInitialize(probeCtx, peer)
	if err != nil {
		return catalog.ProbeResult{}, annotateStderr(err, stderrBuf)
	}
	if len(initResp.Models) > 0 {
		return catalog.ProbeResult{
			Models:       slices.Clone(initResp.Models),
			DefaultModel: strings.TrimSpace(initResp.DefaultModel),
		}, nil
	}
	if !manifest.Capabilities.ModelSelection {
		return catalog.ProbeResult{UnavailableReason: "model selection not supported"}, catalog.ErrProbeUnavailable
	}
	return catalog.ProbeResult{}, nil
}

// ProbeCommands launches a bounded plugin probe to discover slash commands when supported.
func (a *Adapter) ProbeCommands(ctx context.Context, scope adapters.CommandScope) ([]adapters.SlashCommand, error) {
	if a == nil {
		return nil, fmt.Errorf("%w: nil adapter", ErrInvalidManifest)
	}
	manifest, err := normalizeManifest(a.Manifest)
	if err != nil {
		return nil, err
	}
	if !manifest.Capabilities.Commands {
		return nil, nil
	}
	probeCtx, cancel := withDefaultTimeout(ctx, a.effectiveProbeTimeout())
	defer cancel()

	sess, err := a.OpenSession(probeCtx, adapters.SessionConfig{
		CWD:         strings.TrimSpace(scope.CWD),
		WSLDistro:   strings.TrimSpace(scope.WSLDistro),
		AccountHome: strings.TrimSpace(scope.AccountKey),
	})
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), a.effectiveShutdownTimeout())
		_ = sess.Close(closeCtx)
		closeCancel()
	}()
	return sess.ListCommands(probeCtx)
}

func (a *Adapter) effectiveStartupTimeout() time.Duration {
	if a != nil && a.StartupTimeout > 0 {
		return a.StartupTimeout
	}
	return DefaultStartupTimeout
}

func (a *Adapter) effectiveControlTimeout() time.Duration {
	if a != nil && a.ControlTimeout > 0 {
		return a.ControlTimeout
	}
	return DefaultControlTimeout
}

func (a *Adapter) effectiveShutdownTimeout() time.Duration {
	if a != nil && a.ShutdownTimeout > 0 {
		return a.ShutdownTimeout
	}
	return DefaultShutdownTimeout
}

func (a *Adapter) effectiveProbeTimeout() time.Duration {
	if a != nil && a.ProbeTimeout > 0 {
		return a.ProbeTimeout
	}
	return DefaultProbeTimeout
}

// Session represents an active stdio JSONL session with an external adapter plugin.
type Session struct {
	manifest        Manifest
	peer            *jsonlrpc.Peer
	proc            *procutil.JobProcess
	job             *procutil.Job
	tempDir         string
	stderr          *limitedBuffer
	cfg             adapters.SessionConfig
	controlTimeout  time.Duration
	shutdownTimeout time.Duration
	loss            adapters.LossGuard

	lifeCtx    context.Context
	lifeCancel context.CancelFunc
	inboundWG  sync.WaitGroup

	mu        sync.Mutex
	sessionID string
	model     string
	effort    string
	mode      string
	planMode  bool
	commands  []adapters.SlashCommand
	closed    bool

	closeOnce sync.Once
	closeErr  error
}

type initializeParams struct {
	ProtocolVersion int    `json:"protocol_version"`
	Client          string `json:"client"`
	ClientVersion   string `json:"client_version,omitempty"`
}

type initializeResult struct {
	ProtocolVersion int                     `json:"protocol_version,omitempty"`
	Server          string                  `json:"server,omitempty"`
	ServerVersion   string                  `json:"server_version,omitempty"`
	Models          []catalog.ModelInfo     `json:"models,omitempty"`
	DefaultModel    string                  `json:"default_model,omitempty"`
	Commands        []adapters.SlashCommand `json:"commands,omitempty"`
}

type openSessionParams struct {
	CWD            string                   `json:"cwd,omitempty"`
	WSLDistro      string                   `json:"wsl_distro,omitempty"`
	AdditionalDirs []string                 `json:"additional_dirs,omitempty"`
	PermissionMode adapters.PermissionMode  `json:"permission_mode,omitempty"`
	ReadOnlyMode   adapters.ReadOnlyMode    `json:"read_only_mode,omitempty"`
	Model          string                   `json:"model,omitempty"`
	Effort         string                   `json:"effort,omitempty"`
	Fast           bool                     `json:"fast,omitempty"`
	PlanMode       bool                     `json:"plan_mode,omitempty"`
	Instructions   string                   `json:"instructions,omitempty"`
	SkillDirs      []string                 `json:"skill_dirs,omitempty"`
	SessionID      string                   `json:"session_id,omitempty"`
	ForkFromID     string                   `json:"fork_from_id,omitempty"`
	ResumeAtID     string                   `json:"resume_at_id,omitempty"`
	MCPServers     []adapters.MCPServerSpec `json:"mcp_servers,omitempty"`
}

type openSessionResult struct {
	SessionID string                  `json:"session_id"`
	Model     string                  `json:"model,omitempty"`
	Mode      string                  `json:"mode,omitempty"`
	Commands  []adapters.SlashCommand `json:"commands,omitempty"`
}

type sendParams struct {
	SessionID string `json:"session_id"`
	adapters.PromptRequest
}

type respondInboundParams struct {
	SessionID string                   `json:"session_id,omitempty"`
	RequestID string                   `json:"request_id"`
	Decision  adapters.InboundDecision `json:"decision"`
	Error     string                   `json:"error,omitempty"`
}

// OpenWithStream opens a Session over an existing reader/writer pair without spawning a process.
func OpenWithStream(
	ctx context.Context,
	r io.Reader,
	w io.WriteCloser,
	manifest Manifest,
	cfg adapters.SessionConfig,
) (*Session, error) {
	norm, err := normalizeManifest(manifest)
	if err != nil {
		return nil, err
	}
	startCtx, cancel := withDefaultTimeout(ctx, DefaultStartupTimeout)
	defer cancel()
	return openWithStream(
		startCtx,
		r,
		w,
		nil,
		nil,
		"",
		nil,
		norm,
		cfg,
		DefaultControlTimeout,
		DefaultShutdownTimeout,
	)
}

func openWithStream(
	ctx context.Context,
	r io.Reader,
	w io.WriteCloser,
	proc *procutil.JobProcess,
	job *procutil.Job,
	tempDir string,
	stderrBuf *limitedBuffer,
	manifest Manifest,
	cfg adapters.SessionConfig,
	controlTimeout time.Duration,
	shutdownTimeout time.Duration,
) (*Session, error) {
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	s := &Session{
		manifest:        cloneManifest(manifest),
		proc:            proc,
		job:             job,
		tempDir:         tempDir,
		stderr:          stderrBuf,
		cfg:             cfg,
		controlTimeout:  controlTimeout,
		shutdownTimeout: shutdownTimeout,
		lifeCtx:         lifeCtx,
		lifeCancel:      lifeCancel,
		sessionID:       strings.TrimSpace(cfg.SessionID),
		model:           strings.TrimSpace(cfg.Model),
		effort:          strings.TrimSpace(cfg.Effort),
		mode:            string(cfg.PermissionMode),
		planMode:        cfg.PlanMode,
	}

	s.peer = jsonlrpc.NewPeerPaused(r, w, jsonlrpc.StreamCloser(r, w), jsonlrpc.Config{
		OnNotification: s.handleNotification,
		OnRequest:      s.handleInboundRPCRequest,
		OnClose:        s.onPeerClose,
	})
	s.peer.Start()

	committed := false
	defer func() {
		if committed {
			return
		}
		s.loss.MarkClosing()
		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		s.lifeCancel()
		_ = s.peer.Close()
		<-s.peer.Done()
		s.inboundWG.Wait()
	}()

	initResp, err := performInitialize(ctx, s.peer)
	if err != nil {
		if proc == nil {
			return nil, annotateStderr(err, stderrBuf)
		}
		return nil, err
	}
	if len(initResp.Commands) > 0 {
		s.mu.Lock()
		s.commands = slices.Clone(initResp.Commands)
		s.mu.Unlock()
	}

	var openResp openSessionResult
	err = s.peer.Call(ctx, MethodSessionOpen, openSessionParams{
		CWD:            cfg.CWD,
		WSLDistro:      cfg.WSLDistro,
		AdditionalDirs: slices.Clone(cfg.AdditionalDirs),
		PermissionMode: cfg.PermissionMode,
		ReadOnlyMode:   cfg.ReadOnlyMode,
		Model:          cfg.Model,
		Effort:         cfg.Effort,
		Fast:           cfg.Fast,
		PlanMode:       cfg.PlanMode,
		Instructions:   cfg.Instructions,
		SkillDirs:      slices.Clone(cfg.SkillDirs),
		SessionID:      cfg.SessionID,
		ForkFromID:     cfg.ForkFromID,
		ResumeAtID:     cfg.ResumeAtID,
		MCPServers:     slices.Clone(cfg.MCPServers),
	}, &openResp)
	if err != nil {
		mapped := mapTransportErr(err)
		if proc == nil {
			return nil, annotateStderr(mapped, stderrBuf)
		}
		return nil, mapped
	}

	s.mu.Lock()
	if sid := strings.TrimSpace(openResp.SessionID); sid != "" {
		s.sessionID = sid
	}
	if m := strings.TrimSpace(openResp.Model); m != "" {
		s.model = m
	}
	if md := strings.TrimSpace(openResp.Mode); md != "" {
		s.mode = md
	}
	if len(openResp.Commands) > 0 {
		s.commands = slices.Clone(openResp.Commands)
	}
	s.mu.Unlock()

	committed = true
	return s, nil
}

// SessionID returns the provider session identifier negotiated during open.
func (s *Session) SessionID() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// PID returns the OS process ID of the plugin subprocess, or 0 for stream sessions.
func (s *Session) PID() int {
	if s == nil || s.proc == nil {
		return 0
	}
	return s.proc.PID()
}

// Manifest returns a defensive copy of the session's plugin manifest.
func (s *Session) Manifest() Manifest {
	if s == nil {
		return Manifest{}
	}
	return cloneManifest(s.manifest)
}

// Send submits a prompt turn over session.send.
func (s *Session) Send(ctx context.Context, req adapters.PromptRequest) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	callCtx := nonNilContext(ctx)
	if req.PlanMode != nil {
		s.mu.Lock()
		s.planMode = *req.PlanMode
		s.mu.Unlock()
	}
	return mapTransportErr(s.peer.Call(callCtx, MethodSessionSend, sendParams{
		SessionID:     s.SessionID(),
		PromptRequest: req,
	}, nil))
}

// Interrupt cancels the active turn over session.interrupt.
func (s *Session) Interrupt(ctx context.Context) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	return mapTransportErr(s.peer.Call(callCtx, MethodSessionInterrupt, map[string]any{
		"session_id": s.SessionID(),
	}, nil))
}

// SetModel updates model selection and/or reasoning effort according to declared capabilities.
func (s *Session) SetModel(ctx context.Context, model, effort string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	trimmedModel := strings.TrimSpace(model)
	trimmedEffort := strings.TrimSpace(effort)
	caps := s.manifest.Capabilities

	if trimmedModel == "" && trimmedEffort != "" && caps.Reasoning {
		return s.SetReasoning(ctx, trimmedEffort)
	}
	if !caps.ModelSelection {
		if trimmedEffort != "" && caps.Reasoning {
			return s.SetReasoning(ctx, trimmedEffort)
		}
		return fmt.Errorf("%w: model_selection", ErrUnsupportedCapability)
	}

	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	params := map[string]any{
		"session_id": s.SessionID(),
		"model":      trimmedModel,
	}
	if trimmedEffort != "" {
		params["effort"] = trimmedEffort
	}
	if err := s.peer.Call(callCtx, MethodSessionSetModel, params, nil); err != nil {
		return mapTransportErr(err)
	}
	s.mu.Lock()
	s.model = trimmedModel
	if trimmedEffort != "" || trimmedModel == "" {
		s.effort = trimmedEffort
	}
	s.mu.Unlock()
	return nil
}

// SetPermissionMode updates the session permission mode over session.set_mode.
func (s *Session) SetPermissionMode(ctx context.Context, mode adapters.PermissionMode) error {
	return s.SetMode(ctx, string(mode))
}

// SetMode updates the session execution/permission mode over session.set_mode.
func (s *Session) SetMode(ctx context.Context, mode string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if !s.manifest.Capabilities.ModeSelection {
		return fmt.Errorf("%w: mode_selection", ErrUnsupportedCapability)
	}
	trimmed := strings.TrimSpace(mode)
	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	if err := s.peer.Call(callCtx, MethodSessionSetMode, map[string]any{
		"session_id": s.SessionID(),
		"mode":       trimmed,
	}, nil); err != nil {
		return mapTransportErr(err)
	}
	s.mu.Lock()
	s.mode = trimmed
	s.mu.Unlock()
	return nil
}

// SetPlanMode toggles plan mode over session.set_plan_mode.
func (s *Session) SetPlanMode(ctx context.Context, enabled bool) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if !s.manifest.Capabilities.PlanMode {
		return fmt.Errorf("%w: plan_mode", ErrUnsupportedCapability)
	}
	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	if err := s.peer.Call(callCtx, MethodSessionSetPlanMode, map[string]any{
		"session_id": s.SessionID(),
		"enabled":    enabled,
	}, nil); err != nil {
		return mapTransportErr(err)
	}
	s.mu.Lock()
	s.planMode = enabled
	s.mu.Unlock()
	return nil
}

// SetReasoning updates the reasoning effort level over session.set_reasoning.
func (s *Session) SetReasoning(ctx context.Context, effort string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if !s.manifest.Capabilities.Reasoning {
		return fmt.Errorf("%w: reasoning", ErrUnsupportedCapability)
	}
	trimmed := strings.TrimSpace(effort)
	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	if err := s.peer.Call(callCtx, MethodSessionSetReasoning, map[string]any{
		"session_id": s.SessionID(),
		"effort":     trimmed,
	}, nil); err != nil {
		return mapTransportErr(err)
	}
	s.mu.Lock()
	s.effort = trimmed
	s.mu.Unlock()
	return nil
}

// Compact triggers provider context compaction over session.compact.
func (s *Session) Compact(ctx context.Context, instructions string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if !s.manifest.Capabilities.Compaction {
		return fmt.Errorf("%w: compaction", ErrUnsupportedCapability)
	}
	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	params := map[string]any{"session_id": s.SessionID()}
	if trimmed := strings.TrimSpace(instructions); trimmed != "" {
		params["instructions"] = trimmed
	}
	return mapTransportErr(s.peer.Call(callCtx, MethodSessionCompact, params, nil))
}

// ListCommands fetches available slash commands over session.list_commands.
func (s *Session) ListCommands(ctx context.Context) ([]adapters.SlashCommand, error) {
	if err := s.ensureOpen(); err != nil {
		return nil, err
	}
	if !s.manifest.Capabilities.Commands {
		return nil, fmt.Errorf("%w: commands", ErrUnsupportedCapability)
	}
	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	var raw json.RawMessage
	if err := s.peer.Call(callCtx, MethodSessionListCommands, map[string]any{
		"session_id": s.SessionID(),
	}, &raw); err != nil {
		return nil, mapTransportErr(err)
	}
	cmds, err := parseSlashCommandsResult(raw)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.commands = slices.Clone(cmds)
	s.mu.Unlock()
	return cmds, nil
}

// Revert rewinds provider state to turnID over session.revert.
func (s *Session) Revert(ctx context.Context, turnID string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if !s.manifest.Capabilities.Rewind {
		return fmt.Errorf("%w: rewind", ErrUnsupportedCapability)
	}
	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	return mapTransportErr(s.peer.Call(callCtx, MethodSessionRevert, map[string]any{
		"session_id": s.SessionID(),
		"turn_id":    strings.TrimSpace(turnID),
	}, nil))
}

// SetTitle updates the remote session title over session.set_title.
func (s *Session) SetTitle(ctx context.Context, title string) error {
	if err := s.ensureOpen(); err != nil {
		return err
	}
	if !s.manifest.Capabilities.Title {
		return fmt.Errorf("%w: title", ErrUnsupportedCapability)
	}
	callCtx, cancel := withDefaultTimeout(ctx, s.controlTimeout)
	defer cancel()
	err := s.peer.Call(callCtx, MethodSessionSetTitle, map[string]any{
		"session_id": s.SessionID(),
		"title":      strings.TrimSpace(title),
	}, nil)
	if err != nil {
		var rpcErr *jsonlrpc.RPCError
		if errors.As(err, &rpcErr) && rpcErr.Code == -32601 {
			return adapters.ErrTitleSyncUnsupported
		}
		return mapTransportErr(err)
	}
	return nil
}

// Close gracefully requests session.close, waits boundedly for exit, and reaps the job tree.
func (s *Session) Close(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.loss.MarkClosing()
	s.closeOnce.Do(func() {
		timeout := s.shutdownTimeout
		if timeout <= 0 {
			timeout = DefaultShutdownTimeout
		}
		deadline := time.Now().Add(timeout)
		if ctx != nil {
			if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
				deadline = d
			}
		}

		s.mu.Lock()
		s.closed = true
		s.mu.Unlock()
		if s.lifeCancel != nil {
			s.lifeCancel()
		}

		if s.peer != nil {
			select {
			case <-s.peer.Done():
			default:
				remaining := time.Until(deadline)
				rpcBudget := remaining / 2
				if rpcBudget > time.Second {
					rpcBudget = time.Second
				}
				if rpcBudget < 50*time.Millisecond {
					rpcBudget = 50 * time.Millisecond
				}
				closeCtx, cancel := context.WithTimeout(context.Background(), rpcBudget)
				_ = s.peer.Call(closeCtx, MethodSessionClose, map[string]any{
					"session_id": s.SessionID(),
				}, nil)
				cancel()
			}
			s.closeErr = s.peer.Close()
			<-s.peer.Done()
		}
		s.inboundWG.Wait()

		grace := time.Until(deadline)
		if grace < 50*time.Millisecond {
			grace = 50 * time.Millisecond
		}
		stopJobProcess(s.proc, s.job, grace)
		cleanupTempDir(s.tempDir)
	})
	return s.closeErr
}

func (s *Session) ensureOpen() error {
	if s == nil || s.peer == nil {
		return ErrPluginClosed
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return ErrPluginClosed
	}
	return nil
}

func (s *Session) onPeerClose(err error) {
	if s.lifeCancel != nil {
		s.lifeCancel()
	}
	s.loss.OnPeerClose(s.cfg.OnEvent, s.SessionID(), "external plugin stream closed unexpectedly", err)
}

func (s *Session) handleNotification(method string, params json.RawMessage) {
	switch method {
	case NotificationSessionEvent:
		ev, ok := decodeSessionEvent(params)
		if !ok {
			return
		}
		if strings.TrimSpace(ev.SessionID) == "" {
			ev.SessionID = s.SessionID()
		}
		if ev.Kind == adapters.EventCommands && len(ev.Commands) > 0 {
			s.mu.Lock()
			s.commands = slices.Clone(ev.Commands)
			s.mu.Unlock()
		}
		if s.cfg.OnEvent != nil {
			s.cfg.OnEvent(ev)
		}
	case NotificationSessionInbound:
		req, ok := decodeInboundRequest(params)
		if !ok {
			return
		}
		s.dispatchInboundNotification(req)
	}
}

func (s *Session) handleInboundRPCRequest(
	ctx context.Context,
	_ json.RawMessage,
	method string,
	params json.RawMessage,
) (any, *jsonlrpc.RPCError) {
	if method != NotificationSessionInbound {
		return nil, &jsonlrpc.RPCError{Code: -32601, Message: "method not found: " + method}
	}
	req, ok := decodeInboundRequest(params)
	if !ok {
		return nil, &jsonlrpc.RPCError{Code: -32602, Message: "invalid session.inbound params"}
	}
	decision, err := s.evaluateInbound(ctx, req)
	if err != nil {
		return nil, &jsonlrpc.RPCError{Code: -32000, Message: err.Error()}
	}
	return decision, nil
}

func (s *Session) dispatchInboundNotification(req adapters.InboundRequest) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.inboundWG.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.inboundWG.Done()
		decision, err := s.evaluateInbound(s.lifeCtx, req)
		if s.lifeCtx.Err() != nil {
			return
		}
		payload := respondInboundParams{
			SessionID: s.SessionID(),
			RequestID: req.RequestID,
			Decision:  decision,
		}
		if err != nil {
			payload.Error = err.Error()
		}
		ctrlTimeout := s.controlTimeout
		if ctrlTimeout <= 0 {
			ctrlTimeout = DefaultControlTimeout
		}
		callCtx, cancel := context.WithTimeout(s.lifeCtx, ctrlTimeout)
		defer cancel()
		_ = s.peer.Call(callCtx, MethodSessionRespondInbound, payload, nil)
	}()
}

func (s *Session) evaluateInbound(ctx context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
	if s.cfg.OnInboundRequest == nil {
		return adapters.InboundDecision{
			Allow:  false,
			Cancel: true,
			Reason: "no inbound request handler configured",
		}, nil
	}
	return s.cfg.OnInboundRequest(ctx, req)
}

func performInitialize(ctx context.Context, peer *jsonlrpc.Peer) (initializeResult, error) {
	var resp initializeResult
	err := peer.Call(ctx, MethodInitialize, initializeParams{
		ProtocolVersion: ProtocolVersion,
		Client:          "neowarp",
		ClientVersion:   clientVersion(),
	}, &resp)
	if err != nil {
		return initializeResult{}, mapTransportErr(err)
	}
	if resp.ProtocolVersion != 0 && resp.ProtocolVersion != ProtocolVersion {
		return initializeResult{}, fmt.Errorf("%w: server returned %d, want %d",
			ErrUnsupportedProtocol, resp.ProtocolVersion, ProtocolVersion)
	}
	return resp, nil
}

func clientVersion() string {
	if v := strings.TrimSpace(buildinfo.Version); v != "" {
		return v
	}
	return "1.0.0"
}

func decodeSessionEvent(raw json.RawMessage) (adapters.SessionEvent, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return adapters.SessionEvent{}, false
	}
	var wrapper struct {
		SessionID string          `json:"session_id,omitempty"`
		Event     json.RawMessage `json:"event,omitempty"`
	}
	if err := json.Unmarshal(trimmed, &wrapper); err == nil && len(bytes.TrimSpace(wrapper.Event)) > 0 {
		ev, ok := decodeSessionEventBody(wrapper.Event)
		if !ok {
			return adapters.SessionEvent{}, false
		}
		if strings.TrimSpace(ev.SessionID) == "" && strings.TrimSpace(wrapper.SessionID) != "" {
			ev.SessionID = strings.TrimSpace(wrapper.SessionID)
		}
		return ev, true
	}
	return decodeSessionEventBody(trimmed)
}

func decodeSessionEventBody(raw json.RawMessage) (adapters.SessionEvent, bool) {
	var ev adapters.SessionEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return adapters.SessionEvent{}, false
	}
	if ev.Kind == adapters.EventTitle && strings.TrimSpace(ev.Detail) == "" {
		var extra struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &extra) == nil && strings.TrimSpace(extra.Title) != "" {
			ev.Detail = strings.TrimSpace(extra.Title)
		}
	}
	return ev, ev.Kind != ""
}

func decodeInboundRequest(raw json.RawMessage) (adapters.InboundRequest, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return adapters.InboundRequest{}, false
	}
	var wrapper struct {
		Request json.RawMessage `json:"request,omitempty"`
	}
	if err := json.Unmarshal(trimmed, &wrapper); err == nil && len(bytes.TrimSpace(wrapper.Request)) > 0 {
		var req adapters.InboundRequest
		if err := json.Unmarshal(wrapper.Request, &req); err != nil {
			return adapters.InboundRequest{}, false
		}
		return req, strings.TrimSpace(req.RequestID) != "" || strings.TrimSpace(req.Kind) != ""
	}
	var req adapters.InboundRequest
	if err := json.Unmarshal(trimmed, &req); err != nil {
		return adapters.InboundRequest{}, false
	}
	return req, strings.TrimSpace(req.RequestID) != "" || strings.TrimSpace(req.Kind) != ""
}

func parseSlashCommandsResult(raw json.RawMessage) ([]adapters.SlashCommand, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []adapters.SlashCommand
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("extplugin: decode commands list: %w", err)
		}
		return list, nil
	}
	var obj struct {
		Commands []adapters.SlashCommand `json:"commands"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, fmt.Errorf("extplugin: decode commands object: %w", err)
	}
	return obj.Commands, nil
}

func resolveManifestProgram(m Manifest, overrideCmd string) (string, error) {
	cmd := adapters.ResolveCommand(overrideCmd, m.Command)
	if err := validateCommandPath(cmd); err != nil {
		return "", err
	}
	if isAbsoluteCommandPath(cmd) || !strings.ContainsAny(cmd, `/\`) {
		return cmd, nil
	}
	if strings.TrimSpace(m.SourcePath) == "" {
		return cmd, nil
	}
	baseDir := filepath.Dir(m.SourcePath)
	resolved := filepath.Join(baseDir, filepath.FromSlash(strings.ReplaceAll(cmd, `\`, "/")))
	if !isWithinDir(baseDir, resolved) {
		return "", fmt.Errorf("%w: relative command %q escapes manifest directory", ErrInvalidManifest, cmd)
	}
	return resolved, nil
}

func resolveWorkdir(m Manifest, cfg adapters.SessionConfig) (string, string, error) {
	switch m.WorkdirMode {
	case WorkdirManifest, WorkdirPlugin:
		if strings.TrimSpace(m.SourcePath) != "" {
			return filepath.Dir(m.SourcePath), "", nil
		}
		return strings.TrimSpace(cfg.CWD), "", nil
	case WorkdirInherit:
		return "", "", nil
	case WorkdirTemp:
		if strings.TrimSpace(cfg.WSLDistro) != "" {
			return "/tmp", "", nil
		}
		dir, err := os.MkdirTemp("", "neowarp-extplugin-*")
		if err != nil {
			return "", "", err
		}
		return dir, dir, nil
	default:
		return strings.TrimSpace(cfg.CWD), "", nil
	}
}

func buildLaunchArgs(m Manifest, cfg adapters.SessionConfig) []string {
	args := make([]string, 0, len(cfg.PrefixArgs)+len(m.Args)+len(cfg.ExtraArgs))
	args = append(args, cfg.PrefixArgs...)
	args = append(args, m.Args...)
	args = append(args, cfg.ExtraArgs...)
	return args
}

func mergeEnv(base, override map[string]string) map[string]string {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(override))
	maps.Copy(out, base)
	maps.Copy(out, override)
	return out
}

func startPluginProcess(spec procspawn.LaunchSpec) (*procspawn.PipedProcess, *procutil.Job, error) {
	job, err := procutil.NewJob()
	if err != nil {
		return nil, nil, err
	}
	spec.JobOpts.Job = job
	resolved, err := procspawn.ResolveLaunch(spec, runtime.GOOS)
	if err != nil {
		_ = job.Close()
		return nil, nil, err
	}
	if resolved.VerbatimCmdLine != "" {
		piped, serr := procspawn.StartPiped(nil, spec)
		if serr != nil {
			_ = job.Close()
			return nil, nil, serr
		}
		return piped, job, nil
	}

	cmd := exec.Command(resolved.Program, resolved.Args...)
	procutil.HideWindow(cmd)
	cmd.Dir = resolved.Dir
	cmd.Env = resolved.Env
	cmd.Stderr = spec.Stderr
	stdinW, err := cmd.StdinPipe()
	if err != nil {
		_ = job.Close()
		return nil, nil, err
	}
	stdoutR, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinW.Close()
		_ = job.Close()
		return nil, nil, err
	}
	jp, err := procutil.StartInJob(cmd, spec.JobOpts)
	if err != nil {
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = job.Close()
		return nil, nil, err
	}
	return &procspawn.PipedProcess{
		Process: jp,
		Stdin:   stdinW,
		Stdout:  stdoutR,
	}, job, nil
}

func stopJobProcess(proc *procutil.JobProcess, job *procutil.Job, grace time.Duration) {
	if proc == nil {
		if job != nil {
			_ = job.Close()
		}
		return
	}
	waitDone := make(chan struct{})
	go func() {
		_ = proc.Wait()
		close(waitDone)
	}()
	if grace <= 0 {
		grace = 200 * time.Millisecond
	}
	timer := time.NewTimer(grace)
	select {
	case <-waitDone:
		timer.Stop()
	case <-timer.C:
		if job != nil {
			_ = job.Terminate(1)
		} else {
			_ = proc.Terminate()
		}
		<-waitDone
	}
	if job != nil {
		_ = job.Close()
	} else {
		_ = proc.Close()
	}
}

func cleanupTempDir(dir string) {
	if strings.TrimSpace(dir) != "" {
		_ = os.RemoveAll(dir)
	}
}

func withDefaultTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	base := nonNilContext(ctx)
	if _, hasDeadline := base.Deadline(); hasDeadline || d <= 0 {
		return base, func() {}
	}
	return context.WithTimeout(base, d)
}

func nonNilContext(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func mapTransportErr(err error) error {
	if errors.Is(err, jsonlrpc.ErrPeerClosed) {
		return fmt.Errorf("%w: %w", adapters.ErrTransportClosed, err)
	}
	return err
}

func annotateStderr(err error, buf *limitedBuffer) error {
	if err == nil || buf == nil {
		return err
	}
	detail := strings.TrimSpace(buf.String())
	if detail == "" {
		return err
	}
	return fmt.Errorf("%w (stderr: %s)", err, detail)
}

type limitedBuffer struct {
	mu  sync.Mutex
	max int
	buf bytes.Buffer
}

func newLimitedBuffer(limit int) *limitedBuffer {
	return &limitedBuffer{max: limit}
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type liveBase struct {
	s *Session
}

func (l liveBase) SessionID() string                                        { return l.s.SessionID() }
func (l liveBase) Send(ctx context.Context, r adapters.PromptRequest) error { return l.s.Send(ctx, r) }
func (l liveBase) Interrupt(ctx context.Context) error                      { return l.s.Interrupt(ctx) }
func (l liveBase) SetModel(ctx context.Context, m, e string) error          { return l.s.SetModel(ctx, m, e) }
func (l liveBase) SetPermissionMode(ctx context.Context, m adapters.PermissionMode) error {
	return l.s.SetPermissionMode(ctx, m)
}
func (l liveBase) SetMode(ctx context.Context, mode string) error { return l.s.SetMode(ctx, mode) }
func (l liveBase) SetPlanMode(ctx context.Context, on bool) error { return l.s.SetPlanMode(ctx, on) }
func (l liveBase) SetReasoning(ctx context.Context, eff string) error {
	return l.s.SetReasoning(ctx, eff)
}
func (l liveBase) Close(ctx context.Context) error { return l.s.Close(ctx) }
func (l liveBase) PID() int                        { return l.s.PID() }

type compactCap struct{ s *Session }

func (c compactCap) Compact(ctx context.Context, instructions string) error {
	return c.s.Compact(ctx, instructions)
}

type commandCap struct{ s *Session }

func (c commandCap) ListCommands(ctx context.Context) ([]adapters.SlashCommand, error) {
	return c.s.ListCommands(ctx)
}

type rewindCap struct{ s *Session }

func (c rewindCap) Revert(ctx context.Context, turnID string) error {
	return c.s.Revert(ctx, turnID)
}

type titleCap struct{ s *Session }

func (c titleCap) SetTitle(ctx context.Context, title string) error {
	return c.s.SetTitle(ctx, title)
}

func wrapSessionCapabilities(s *Session) adapters.LiveSession {
	caps := s.manifest.Capabilities
	mask := 0
	if caps.Compaction {
		mask |= 1
	}
	if caps.Commands {
		mask |= 2
	}
	if caps.Rewind {
		mask |= 4
	}
	if caps.Title {
		mask |= 8
	}
	base := liveBase{s: s}
	switch mask {
	case 15:
		return s
	case 14:
		return struct {
			liveBase
			commandCap
			rewindCap
			titleCap
		}{base, commandCap{s}, rewindCap{s}, titleCap{s}}
	case 13:
		return struct {
			liveBase
			compactCap
			rewindCap
			titleCap
		}{base, compactCap{s}, rewindCap{s}, titleCap{s}}
	case 12:
		return struct {
			liveBase
			rewindCap
			titleCap
		}{base, rewindCap{s}, titleCap{s}}
	case 11:
		return struct {
			liveBase
			compactCap
			commandCap
			titleCap
		}{base, compactCap{s}, commandCap{s}, titleCap{s}}
	case 10:
		return struct {
			liveBase
			commandCap
			titleCap
		}{base, commandCap{s}, titleCap{s}}
	case 9:
		return struct {
			liveBase
			compactCap
			titleCap
		}{base, compactCap{s}, titleCap{s}}
	case 8:
		return struct {
			liveBase
			titleCap
		}{base, titleCap{s}}
	case 7:
		return struct {
			liveBase
			compactCap
			commandCap
			rewindCap
		}{base, compactCap{s}, commandCap{s}, rewindCap{s}}
	case 6:
		return struct {
			liveBase
			commandCap
			rewindCap
		}{base, commandCap{s}, rewindCap{s}}
	case 5:
		return struct {
			liveBase
			compactCap
			rewindCap
		}{base, compactCap{s}, rewindCap{s}}
	case 4:
		return struct {
			liveBase
			rewindCap
		}{base, rewindCap{s}}
	case 3:
		return struct {
			liveBase
			compactCap
			commandCap
		}{base, compactCap{s}, commandCap{s}}
	case 2:
		return struct {
			liveBase
			commandCap
		}{base, commandCap{s}}
	case 1:
		return struct {
			liveBase
			compactCap
		}{base, compactCap{s}}
	default:
		return base
	}
}
