package terminal

import (
	"context"
	"errors"
	"slices"
	"time"
)

const (
	DefaultPerTerminalScrollbackBytes       = 4 << 20
	MaxPerTerminalScrollbackBytes           = 16 << 20
	DefaultGlobalScrollbackBytes      int64 = 256 << 20
	// DefaultImageLimitBytes disables Kitty graphics storage by default.
	DefaultImageLimitBytes int64 = -1
	DefaultInputQueueBytes       = 1 << 20
	// DefaultQueryQueueBytes bounds reserved VT protocol query responses at 64 KiB.
	DefaultQueryQueueBytes = 64 << 10
)

var ErrBudgetExceeded = errors.New("terminal: global scrollback budget exceeded")

type BudgetConfig struct {
	PerTerminalScrollbackBytes int   `json:"per_terminal_scrollback_bytes"`
	GlobalScrollbackBytes      int64 `json:"global_scrollback_bytes"`
	ImageLimitBytes            int64 `json:"image_limit_bytes"`
	InputQueueBytes            int   `json:"input_queue_bytes"`
	QueryQueueBytes            int   `json:"query_queue_bytes"`
}

func DefaultBudgetConfig() BudgetConfig {
	return BudgetConfig{
		PerTerminalScrollbackBytes: DefaultPerTerminalScrollbackBytes,
		GlobalScrollbackBytes:      DefaultGlobalScrollbackBytes,
		ImageLimitBytes:            DefaultImageLimitBytes,
		InputQueueBytes:            DefaultInputQueueBytes,
		QueryQueueBytes:            DefaultQueryQueueBytes,
	}
}

type BudgetSnapshot struct {
	ActiveSessions        int   `json:"active_sessions"`
	ReservedScrollback    int64 `json:"reserved_scrollback_bytes"`
	GlobalScrollbackLimit int64 `json:"global_scrollback_limit_bytes"`
}

// BudgetTracker coordinates global scrollback reservations across foreground sessions and runner mirrors.
type BudgetTracker interface {
	Config() BudgetConfig
	// Reserve allocates scrollback for sessionID (defaulting to PerTerminalScrollbackBytes when requestedBytes <= 0).
	Reserve(sessionID string, requestedBytes int) (grantedBytes int, err error)
	Release(sessionID string)
	Snapshot() BudgetSnapshot
}

type ShellKind string

const (
	ShellUnknown ShellKind = ""
	ShellPwsh    ShellKind = "pwsh"
	ShellBash    ShellKind = "bash"
	ShellZsh     ShellKind = "zsh"
	ShellFish    ShellKind = "fish"
	ShellCmd     ShellKind = "cmd"
	ShellSh      ShellKind = "sh"
)

func (s ShellKind) Valid() bool {
	switch s {
	case ShellPwsh, ShellBash, ShellZsh, ShellFish, ShellCmd, ShellSh:
		return true
	default:
		return false
	}
}

type HostTarget string

const (
	HostLocal HostTarget = "local"
	HostWSL   HostTarget = "wsl"
)

func (h HostTarget) Valid() bool {
	return h == HostLocal || h == HostWSL
}

type ConPTYMode string

const (
	ConPTYModeAuto    ConPTYMode = "auto"
	ConPTYModeBundled ConPTYMode = "bundled"
	ConPTYModeSystem  ConPTYMode = "system"
)

type ConPTYConfig struct {
	Mode    ConPTYMode `json:"mode,omitempty"`
	DLLPath string     `json:"dll_path,omitempty"`
}

type OSC7Event struct {
	SessionID string    `json:"session_id,omitempty"`
	Host      string    `json:"host,omitempty"`
	RawURI    string    `json:"raw_uri,omitempty"`
	Path      string    `json:"path"`
	Timestamp time.Time `json:"timestamp"`
}

type OSC133Kind string

const (
	OSC133PromptStart     OSC133Kind = "prompt_start"     // OSC 133;A
	OSC133CommandStart    OSC133Kind = "command_start"    // OSC 133;B
	OSC133CommandExecuted OSC133Kind = "command_executed" // OSC 133;C
	OSC133CommandFinished OSC133Kind = "command_finished" // OSC 133;D[;exit]
)

type OSC133Event struct {
	SessionID string            `json:"session_id,omitempty"`
	Kind      OSC133Kind        `json:"kind"`
	ExitCode  *int              `json:"exit_code,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
	Timestamp time.Time         `json:"timestamp"`
}

type NativeCompletionCandidate struct {
	InsertText string `json:"insert_text"`
	Label      string `json:"label,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

// NativeCompletionResponse carries a shell's OSC 1337;NeoWarpComp completion result.
type NativeCompletionResponse struct {
	RequestID     uint64                      `json:"request_id"`
	ReplaceStart  int                         `json:"replace_start"`
	ReplaceLength int                         `json:"replace_length"`
	Candidates    []NativeCompletionCandidate `json:"candidates,omitempty"`
}

// ShellIntegrationHooks receives parsed shell metadata events; nil callbacks are ignored.
type ShellIntegrationHooks struct {
	OnOSC7   func(OSC7Event)
	OnOSC133 func(OSC133Event)
	OnTitle  func(title string)
	OnEnv    func(env map[string]string)
	OnComp   func(NativeCompletionResponse)
}

// OSCStreamParser incrementally scans PTY output across chunk boundaries and dispatches OSC events.
type OSCStreamParser interface {
	Feed(chunk []byte, hooks ShellIntegrationHooks)
	Reset()
}

// SSHSpec configures an interactive OpenSSH session launched directly without a remote runner.
type SSHSpec struct {
	Host         string   `json:"host"`
	User         string   `json:"user,omitempty"`
	Port         int      `json:"port,omitempty"`
	IdentityFile string   `json:"identity_file,omitempty"`
	RemoteDir    string   `json:"remote_dir,omitempty"`
	ExtraArgs    []string `json:"extra_args,omitempty"`
	SSHBinary    string   `json:"ssh_binary,omitempty"`
}

type PTYHostAttach struct {
	EndpointKind    string `json:"endpoint_kind,omitempty"`
	EndpointAddress string `json:"endpoint_address,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	ProtocolVersion int    `json:"protocol_version,omitempty"`
	BinaryHash      string `json:"binary_hash,omitempty"`
}

type SessionLaunchSpec struct {
	SessionID        string         `json:"session_id,omitempty"`
	Host             HostTarget     `json:"host"`
	WSLDistro        string         `json:"wsl_distro,omitempty"`
	Shell            ShellKind      `json:"shell,omitempty"`
	Command          []string       `json:"command,omitempty"`
	CWD              string         `json:"cwd,omitempty"`
	Env              []string       `json:"env,omitempty"`
	SSH              *SSHSpec       `json:"ssh,omitempty"`
	ConPTY           ConPTYConfig   `json:"conpty,omitempty"`
	Budget           BudgetConfig   `json:"budget,omitempty"`
	ShellIntegration bool           `json:"shell_integration"`
	Cols             int            `json:"cols,omitempty"`
	Rows             int            `json:"rows,omitempty"`
	CellWidth        int            `json:"cell_width,omitempty"`
	CellHeight       int            `json:"cell_height,omitempty"`
	PTYHostAttach    *PTYHostAttach `json:"-"`
}

func (s SessionLaunchSpec) Clone() SessionLaunchSpec {
	s.Command = slices.Clone(s.Command)
	s.Env = slices.Clone(s.Env)
	if s.SSH != nil {
		sshCopy := *s.SSH
		sshCopy.ExtraArgs = slices.Clone(s.SSH.ExtraArgs)
		s.SSH = &sshCopy
	}
	if s.PTYHostAttach != nil {
		cp := *s.PTYHostAttach
		s.PTYHostAttach = &cp
	}
	return s
}

// ShellBootstrapper augments SessionLaunchSpec with non-intrusive OSC 7/133 and WSL bootstrap settings.
type ShellBootstrapper interface {
	PrepareLaunch(ctx context.Context, spec SessionLaunchSpec) (SessionLaunchSpec, error)
}

type SplitDirection string

const (
	SplitHorizontal SplitDirection = "horizontal"
	SplitVertical   SplitDirection = "vertical"
)

// PaneNode is a binary split-tree node: leaves carry non-empty SessionID and nil children;
// internal splits carry Direction, Ratio in (0, 1), and non-nil First and Second.
type PaneNode struct {
	ID        string         `json:"id"`
	SessionID string         `json:"session_id,omitempty"`
	Direction SplitDirection `json:"direction,omitempty"`
	Ratio     float32        `json:"ratio,omitempty"`
	First     *PaneNode      `json:"first,omitempty"`
	Second    *PaneNode      `json:"second,omitempty"`
}

func (n *PaneNode) IsLeaf() bool {
	return n != nil && n.First == nil && n.Second == nil
}

type TabState struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	CWD          string     `json:"cwd,omitempty"`
	Host         HostTarget `json:"host"`
	WSLDistro    string     `json:"wsl_distro,omitempty"`
	ActivePaneID string     `json:"active_pane_id"`
	Root         *PaneNode  `json:"root"`
	LastExitCode *int       `json:"last_exit_code,omitempty"`
	Running      bool       `json:"running"`
	Visible      bool       `json:"visible"`
}

type ClosedTabRecord struct {
	Title    string            `json:"title"`
	Spec     SessionLaunchSpec `json:"spec"`
	ClosedAt time.Time         `json:"closed_at"`
}

// SessionHandle governs one foreground terminal session; hidden sessions must detach
// redraw/blink timers, and Close must reclaim OS process trees (e.g. Windows Job Objects).
type SessionHandle interface {
	ID() string
	Spec() SessionLaunchSpec
	SetVisible(visible bool)
	SetFocused(focused bool)
	Resize(cols, rows int) error
	Close() error
}

type TabController interface {
	Tabs() []TabState
	ActiveTabID() string
	OpenTab(ctx context.Context, spec SessionLaunchSpec) (TabState, error)
	SelectTab(tabID string) error
	CloseTab(tabID string) error
	UndoCloseTab(ctx context.Context) (TabState, error)
	SplitPane(ctx context.Context, paneID string, dir SplitDirection, spec SessionLaunchSpec) (TabState, error)
	FocusPane(paneID string) error
	ResizeSplit(nodeID string, ratio float32) error
	ClosePane(paneID string) error
}
