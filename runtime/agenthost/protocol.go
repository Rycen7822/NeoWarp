// Package agenthost implements the out-of-process neowarp-agent session broker
// protocol, server, client, lazy manager, and RemoteSession adapter bridge.
package agenthost

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
)

const (
	ProtocolVersion = 1

	MethodOpen           = "agent.open"
	MethodAttach         = "agent.attach"
	MethodDetach         = "agent.detach"
	MethodSend           = "agent.send"
	MethodInterrupt      = "agent.interrupt"
	MethodCompact        = "agent.compact"
	MethodSetModel       = "agent.set_model"
	MethodSetMode        = "agent.set_mode"
	MethodSetPlanMode    = "agent.set_plan_mode"
	MethodSetReasoning   = "agent.set_reasoning"
	MethodSetTitle       = "agent.set_title"
	MethodRespondInbound = "agent.respond_inbound"
	MethodListCommands   = "agent.list_commands"
	MethodListModels     = "agent.list_models"
	MethodRevert         = "agent.revert"
	MethodClose          = "agent.close"
	MethodList           = "agent.list"
	MethodStatus         = "agent.status"
	MethodReloadConfig   = "agent.reload_config"
	MethodShutdown       = "agent.shutdown"

	NotifyEvent   = "agent.event"
	NotifyInbound = "agent.inbound"
	NotifyClosed  = "agent.closed"

	FeatureDetachV1     = "detach-v1"
	FeatureRingReplayV1 = "ring-replay-v1"
	FeatureWarmIdleV1   = "warm-idle-v1"
	FeatureReloadV1     = "reload-v1"

	DefaultGraceTimeout = 45
	DefaultIdleTimeout  = 30
)

var (
	ErrHostBinaryNotFound    = errors.New("agenthost: neowarp-agent binary not found")
	ErrManagerClosed         = errors.New("agenthost: manager closed")
	ErrSessionClosed         = errors.New("agenthost: remote session closed")
	ErrSessionDetached       = errors.New("agenthost: remote session detached")
	ErrUnsupportedCapability = errors.New("agenthost: session does not support capability")
)

const (
	errKindSessionRestoreFailed = "session_restore_failed"
	errKindTransportClosed      = "transport_closed"
	errKindTitleSyncUnsupported = "title_sync_unsupported"
)

type errorData struct {
	Kind string `json:"kind,omitempty"`
}

// Reverter is the optional turn-rewind interface supported by compatible adapters.
type Reverter interface {
	Revert(ctx context.Context, turnID string) error
}

// ModelSetter updates the active model and reasoning effort on a live session.
type ModelSetter interface {
	SetModel(ctx context.Context, model, effort string) error
}

// ModeSetter updates the active mode on a live session.
type ModeSetter interface {
	SetMode(ctx context.Context, mode string) error
}

// PlanModeSetter toggles plan mode on compatible live sessions.
type PlanModeSetter interface {
	SetPlanMode(ctx context.Context, enabled bool) error
}

// ReasoningSetter updates reasoning effort on compatible live sessions.
type ReasoningSetter interface {
	SetReasoning(ctx context.Context, effort string) error
}

// TitleSetter updates the session title on compatible live sessions.
type TitleSetter interface {
	SetTitle(ctx context.Context, title string) error
}

// HostRef identifies a hosted session on a specific neowarp-agent endpoint.
type HostRef struct {
	Endpoint        ipc.Endpoint `json:"endpoint"`
	HostedID        string       `json:"hosted_id"`
	SessionKey      string       `json:"session_key,omitempty"`
	Provider        string       `json:"provider,omitempty"`
	ProtocolVersion int          `json:"protocol_version"`
	BinaryHash      string       `json:"binary_hash,omitempty"`
}

// SessionCapabilities reports which optional interfaces the underlying session implements.
type SessionCapabilities struct {
	CommandLister   bool `json:"command_lister,omitempty"`
	ModelLister     bool `json:"model_lister,omitempty"`
	Compactor       bool `json:"compactor,omitempty"`
	Reverter        bool `json:"reverter,omitempty"`
	ModeSetter      bool `json:"mode_setter,omitempty"`
	PlanModeSetter  bool `json:"plan_mode_setter,omitempty"`
	ReasoningSetter bool `json:"reasoning_setter,omitempty"`
	TitleSetter     bool `json:"title_setter,omitempty"`
}

// SessionConfigWire is the JSON-serializable subset of adapters.SessionConfig.
type SessionConfigWire struct {
	Command        string                   `json:"command,omitempty"`
	PrefixArgs     []string                 `json:"prefix_args,omitempty"`
	ExtraArgs      []string                 `json:"extra_args,omitempty"`
	CLIVersion     string                   `json:"cli_version,omitempty"`
	CWD            string                   `json:"cwd,omitempty"`
	EnsureCWD      bool                     `json:"ensure_cwd,omitempty"`
	WSLDistro      string                   `json:"wsl_distro,omitempty"`
	AdditionalDirs []string                 `json:"additional_dirs,omitempty"`
	Env            map[string]string        `json:"env,omitempty"`
	EnvToDelete    []string                 `json:"env_to_delete,omitempty"`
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
	AccountHome    string                   `json:"account_home,omitempty"`
	AppDataDir     string                   `json:"app_data_dir,omitempty"`
	MCPServers     []adapters.MCPServerSpec `json:"mcp_servers,omitempty"`
}

// EncodeSessionConfig converts adapters.SessionConfig into a wire-safe copy.
func EncodeSessionConfig(cfg adapters.SessionConfig) SessionConfigWire {
	return SessionConfigWire{
		Command:        cfg.Command,
		PrefixArgs:     slices.Clone(cfg.PrefixArgs),
		ExtraArgs:      slices.Clone(cfg.ExtraArgs),
		CLIVersion:     cfg.CLIVersion,
		CWD:            cfg.CWD,
		EnsureCWD:      cfg.EnsureCWD,
		WSLDistro:      cfg.WSLDistro,
		AdditionalDirs: slices.Clone(cfg.AdditionalDirs),
		Env:            maps.Clone(cfg.Env),
		EnvToDelete:    slices.Clone(cfg.EnvToDelete),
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
		AccountHome:    cfg.AccountHome,
		AppDataDir:     cfg.AppDataDir,
		MCPServers:     cloneMCPServers(cfg.MCPServers),
	}
}

// ToAdapterConfig materializes an adapters.SessionConfig from wire parameters.
func (w SessionConfigWire) ToAdapterConfig() adapters.SessionConfig {
	return adapters.SessionConfig{
		Command:        w.Command,
		PrefixArgs:     slices.Clone(w.PrefixArgs),
		ExtraArgs:      slices.Clone(w.ExtraArgs),
		CLIVersion:     w.CLIVersion,
		CWD:            w.CWD,
		EnsureCWD:      w.EnsureCWD,
		WSLDistro:      w.WSLDistro,
		AdditionalDirs: slices.Clone(w.AdditionalDirs),
		Env:            maps.Clone(w.Env),
		EnvToDelete:    slices.Clone(w.EnvToDelete),
		PermissionMode: w.PermissionMode,
		ReadOnlyMode:   w.ReadOnlyMode,
		Model:          w.Model,
		Effort:         w.Effort,
		Fast:           w.Fast,
		PlanMode:       w.PlanMode,
		Instructions:   w.Instructions,
		SkillDirs:      slices.Clone(w.SkillDirs),
		SessionID:      w.SessionID,
		ForkFromID:     w.ForkFromID,
		ResumeAtID:     w.ResumeAtID,
		AccountHome:    w.AccountHome,
		AppDataDir:     w.AppDataDir,
		MCPServers:     cloneMCPServers(w.MCPServers),
	}
}

func cloneMCPServers(in []adapters.MCPServerSpec) []adapters.MCPServerSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]adapters.MCPServerSpec, len(in))
	for i, s := range in {
		out[i] = adapters.MCPServerSpec{
			Name:    s.Name,
			URL:     s.URL,
			Headers: maps.Clone(s.Headers),
			Command: s.Command,
			Args:    slices.Clone(s.Args),
			Env:     maps.Clone(s.Env),
		}
	}
	return out
}

// UsageWireMeta preserves non-JSON in-memory TokenUsage flags across IPC.
type UsageWireMeta struct {
	PreserveContext      bool `json:"preserve_context,omitempty"`
	AuthoritativeContext bool `json:"authoritative_context,omitempty"`
	TurnCumulative       bool `json:"turn_cumulative,omitempty"`
}

func extractUsageMeta(ev adapters.SessionEvent) *UsageWireMeta {
	if ev.Usage == nil {
		return nil
	}
	if !ev.Usage.PreserveContext && !ev.Usage.AuthoritativeContext && !ev.Usage.TurnCumulative {
		return nil
	}
	return &UsageWireMeta{
		PreserveContext:      ev.Usage.PreserveContext,
		AuthoritativeContext: ev.Usage.AuthoritativeContext,
		TurnCumulative:       ev.Usage.TurnCumulative,
	}
}

func applyUsageMeta(ev adapters.SessionEvent, meta *UsageWireMeta) adapters.SessionEvent {
	if meta == nil || ev.Usage == nil {
		return ev
	}
	cp := *ev.Usage
	cp.PreserveContext = meta.PreserveContext
	cp.AuthoritativeContext = meta.AuthoritativeContext
	cp.TurnCumulative = meta.TurnCumulative
	ev.Usage = &cp
	return ev
}

// BufferedEvent pairs a monotonic sequence number with a captured SessionEvent.
type BufferedEvent struct {
	Seq       uint64                `json:"seq"`
	Event     adapters.SessionEvent `json:"event"`
	UsageMeta *UsageWireMeta        `json:"usage_meta,omitempty"`
}

type OpenParams struct {
	SessionKey string            `json:"session_key"`
	Provider   string            `json:"provider"`
	Config     SessionConfigWire `json:"config"`
	ForceNew   bool              `json:"force_new,omitempty"`
}

type OpenResult struct {
	HostedID          string              `json:"hosted_id"`
	SessionKey        string              `json:"session_key"`
	Provider          string              `json:"provider"`
	ProviderSessionID string              `json:"provider_session_id,omitempty"`
	LastSeq           uint64              `json:"last_seq"`
	Busy              bool                `json:"busy"`
	Reused            bool                `json:"reused"`
	MCPFingerprint    string              `json:"mcp_fingerprint,omitempty"`
	Capabilities      SessionCapabilities `json:"capabilities"`
	ProtocolVersion   int                 `json:"protocol_version"`
	BinaryHash        string              `json:"binary_hash,omitempty"`
}

type AttachParams struct {
	HostedID string `json:"hosted_id"`
	AfterSeq uint64 `json:"after_seq,omitempty"`
}

type AttachResult struct {
	HostedID          string                    `json:"hosted_id"`
	SessionKey        string                    `json:"session_key"`
	Provider          string                    `json:"provider"`
	ProviderSessionID string                    `json:"provider_session_id,omitempty"`
	LastSeq           uint64                    `json:"last_seq"`
	OldestSeq         uint64                    `json:"oldest_seq,omitempty"`
	Busy              bool                      `json:"busy"`
	RingTruncated     bool                      `json:"ring_truncated,omitempty"`
	HasMore           bool                      `json:"has_more,omitempty"`
	NextAfterSeq      uint64                    `json:"next_after_seq,omitempty"`
	Events            []BufferedEvent           `json:"events,omitempty"`
	PendingInbound    []adapters.InboundRequest `json:"pending_inbound,omitempty"`
	Capabilities      SessionCapabilities       `json:"capabilities"`
	ProtocolVersion   int                       `json:"protocol_version"`
	BinaryHash        string                    `json:"binary_hash,omitempty"`
}

type DetachParams struct {
	HostedID string `json:"hosted_id"`
}

type SendParams struct {
	HostedID string                 `json:"hosted_id"`
	Request  adapters.PromptRequest `json:"request"`
}

type InterruptParams struct {
	HostedID string `json:"hosted_id"`
}

type CompactParams struct {
	HostedID     string `json:"hosted_id"`
	Instructions string `json:"instructions,omitempty"`
}

type SetModelParams struct {
	HostedID string `json:"hosted_id"`
	Model    string `json:"model,omitempty"`
	Effort   string `json:"effort,omitempty"`
}

type SetModeParams struct {
	HostedID string                  `json:"hosted_id"`
	Mode     adapters.PermissionMode `json:"mode"`
}

type SetPlanModeParams struct {
	HostedID string `json:"hosted_id"`
	Enabled  bool   `json:"enabled"`
}

type SetReasoningParams struct {
	HostedID string `json:"hosted_id"`
	Effort   string `json:"effort"`
}

type SetTitleParams struct {
	HostedID string `json:"hosted_id"`
	Title    string `json:"title"`
}

type RespondInboundParams struct {
	HostedID  string                   `json:"hosted_id"`
	RequestID string                   `json:"request_id"`
	Decision  adapters.InboundDecision `json:"decision"`
	Error     string                   `json:"error,omitempty"`
}

type ListCommandsParams struct {
	HostedID string `json:"hosted_id"`
}

type ListCommandsResult struct {
	Commands []adapters.SlashCommand `json:"commands,omitempty"`
}

type ListModelsParams struct {
	HostedID string `json:"hosted_id"`
}

type ListModelsResult struct {
	Models []catalog.ModelInfo `json:"models,omitempty"`
}

type RevertParams struct {
	HostedID string `json:"hosted_id"`
	TurnID   string `json:"turn_id"`
}

type CloseParams struct {
	HostedID string `json:"hosted_id"`
}

type StatusParams struct {
	HostedID string `json:"hosted_id,omitempty"`
}

type SessionSummary struct {
	HostedID          string              `json:"hosted_id"`
	SessionKey        string              `json:"session_key"`
	Provider          string              `json:"provider"`
	ProviderSessionID string              `json:"provider_session_id,omitempty"`
	LastSeq           uint64              `json:"last_seq"`
	Busy              bool                `json:"busy"`
	AttachedClients   int                 `json:"attached_clients"`
	PendingInbound    int                 `json:"pending_inbound,omitempty"`
	MCPFingerprint    string              `json:"mcp_fingerprint,omitempty"`
	Capabilities      SessionCapabilities `json:"capabilities"`
	Endpoint          ipc.Endpoint        `json:"endpoint"`
	CreatedAt         string              `json:"created_at,omitempty"`
}

type ListResult struct {
	ProtocolVersion int              `json:"protocol_version"`
	Version         string           `json:"version,omitempty"`
	BinaryHash      string           `json:"binary_hash,omitempty"`
	Endpoint        ipc.Endpoint     `json:"endpoint,omitempty"`
	Sessions        []SessionSummary `json:"sessions"`
}

type StatusResult struct {
	OK              bool            `json:"ok"`
	Version         string          `json:"version,omitempty"`
	BinaryHash      string          `json:"binary_hash,omitempty"`
	ProtocolVersion int             `json:"protocol_version"`
	ActiveSessions  int             `json:"active_sessions"`
	BusySessions    int             `json:"busy_sessions"`
	AttachedClients int             `json:"attached_clients"`
	Endpoint        ipc.Endpoint    `json:"endpoint,omitempty"`
	Session         *SessionSummary `json:"session,omitempty"`
}

// ReloadHookResult records the outcome of one registered reload hook.
type ReloadHookResult struct {
	Name   string `json:"name"`
	Count  int    `json:"count,omitempty"`
	Error  string `json:"error,omitempty"`
	Loaded bool   `json:"loaded"`
}

type ReloadConfigResult struct {
	OK          bool               `json:"ok"`
	ACPOverlays int                `json:"acp_overlays"`
	Hooks       []ReloadHookResult `json:"hooks,omitempty"`
	Error       string             `json:"error,omitempty"`
}

type ShutdownParams struct {
	Force bool `json:"force,omitempty"`
}

type ShutdownResult struct {
	Accepted       bool `json:"accepted"`
	ActiveSessions int  `json:"active_sessions"`
}

type EventNotification struct {
	HostedID  string                `json:"hosted_id"`
	Seq       uint64                `json:"seq"`
	Event     adapters.SessionEvent `json:"event"`
	UsageMeta *UsageWireMeta        `json:"usage_meta,omitempty"`
}

type InboundNotification struct {
	HostedID string                  `json:"hosted_id"`
	Req      adapters.InboundRequest `json:"req"`
}

type ClosedNotification struct {
	HostedID string `json:"hosted_id"`
	Reason   string `json:"reason,omitempty"`
}

// LiveSessionEntry pairs a host reference with its live session summary.
type LiveSessionEntry struct {
	Ref     HostRef        `json:"ref"`
	Summary SessionSummary `json:"summary"`
}

func marshalErrorData(kind string) json.RawMessage {
	if kind == "" {
		return nil
	}
	b, _ := json.Marshal(errorData{Kind: kind})
	return b
}
