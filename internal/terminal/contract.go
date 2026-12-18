package terminal

import (
	"context"
	"errors"
	"slices"
	"time"
)

const (
	// DefaultPerTerminalScrollbackBytes caps each terminal's scrollback at 4 MiB.
	DefaultPerTerminalScrollbackBytes = 4 << 20
	// MaxPerTerminalScrollbackBytes caps user-configured per-terminal scrollback at 16 MiB.
	MaxPerTerminalScrollbackBytes = 16 << 20
	// DefaultGlobalScrollbackBytes caps total scrollback across all live sessions at 256 MiB.
	DefaultGlobalScrollbackBytes int64 = 256 << 20
	// DefaultImageLimitBytes disables Kitty graphics storage by default.
	DefaultImageLimitBytes int64 = -1
	// DefaultInputQueueBytes bounds pending normal/paste input per terminal at 1 MiB.
	DefaultInputQueueBytes = 1 << 20
	// DefaultQueryQueueBytes bounds reserved VT protocol query responses at 64 KiB.
	DefaultQueryQueueBytes = 64 << 10
)

// ErrBudgetExceeded is returned when reserving scrollback would exceed the
// configured global scrollback budget.
var ErrBudgetExceeded = errors.New("terminal: global scrollback budget exceeded")

// BudgetConfig defines memory and queue resource bounds for terminal sessions.
type BudgetConfig struct {
	PerTerminalScrollbackBytes int   `json:"per_terminal_scrollback_bytes"`
	GlobalScrollbackBytes      int64 `json:"global_scrollback_bytes"`
	ImageLimitBytes            int64 `json:"image_limit_bytes"`
	InputQueueBytes            int   `json:"input_queue_bytes"`
	QueryQueueBytes            int   `json:"query_queue_bytes"`
}

// DefaultBudgetConfig returns the default budgets:
// 4 MiB per-terminal scrollback, 256 MiB global scrollback, ImageLimit -1,
// 1 MiB input queue, and 64 KiB reserved query queue.
func DefaultBudgetConfig() BudgetConfig {
	return BudgetConfig{
		PerTerminalScrollbackBytes: DefaultPerTerminalScrollbackBytes,
		GlobalScrollbackBytes:      DefaultGlobalScrollbackBytes,
		ImageLimitBytes:            DefaultImageLimitBytes,
		InputQueueBytes:            DefaultInputQueueBytes,
		QueryQueueBytes:            DefaultQueryQueueBytes,
	}
}

// BudgetSnapshot reports live scrollback budget accounting across sessions.
type BudgetSnapshot struct {
	ActiveSessions        int   `json:"active_sessions"`
	ReservedScrollback    int64 `json:"reserved_scrollback_bytes"`
	GlobalScrollbackLimit int64 `json:"global_scrollback_limit_bytes"`
}

// BudgetTracker coordinates global scrollback reservations across foreground
// terminals and attached runner mirrors.
type BudgetTracker interface {
	Config() BudgetConfig
	// Reserve allocates scrollback budget for sessionID (defaulting to
	// PerTerminalScrollbackBytes when requestedBytes <= 0).
	Reserve(sessionID string, requestedBytes int) (grantedBytes int, err error)
	// Release frees any scrollback reservation held by sessionID.
	Release(sessionID string)
	// Snapshot returns current active session count and reserved bytes.
	Snapshot() BudgetSnapshot
}

// ShellKind identifies a supported interactive shell family.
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

// Valid reports whether s is a recognized concrete ShellKind.
func (s ShellKind) Valid() bool {
	switch s {
	case ShellPwsh, ShellBash, ShellZsh, ShellFish, ShellCmd, ShellSh:
		return true
	default:
		return false
	}
}

// HostTarget distinguishes local host sessions from WSL2 distribution sessions.
type HostTarget string

const (
	HostLocal HostTarget = "local"
	HostWSL   HostTarget = "wsl"
)

// Valid reports whether h is a recognized HostTarget.
func (h HostTarget) Valid() bool {
	return h == HostLocal || h == HostWSL
}

// ConPTYMode selects how Windows pseudo-console binaries are loaded.
type ConPTYMode string

const (
	ConPTYModeAuto    ConPTYMode = "auto"
	ConPTYModeBundled ConPTYMode = "bundled"
	ConPTYModeSystem  ConPTYMode = "system"
)

// ConPTYConfig configures Windows ConPTY backend selection.
type ConPTYConfig struct {
	Mode    ConPTYMode `json:"mode,omitempty"`
	DLLPath string     `json:"dll_path,omitempty"`
}

// OSC7Event carries a parsed OSC 7 working-directory report.
type OSC7Event struct {
	SessionID string    `json:"session_id,omitempty"`
	Host      string    `json:"host,omitempty"`
	RawURI    string    `json:"raw_uri,omitempty"`
	Path      string    `json:"path"`
	Timestamp time.Time `json:"timestamp"`
}

// OSC133Kind classifies semantic shell prompt and command markers (OSC 133).
type OSC133Kind string

const (
	OSC133PromptStart     OSC133Kind = "prompt_start"     // OSC 133;A
	OSC133CommandStart    OSC133Kind = "command_start"    // OSC 133;B
	OSC133CommandExecuted OSC133Kind = "command_executed" // OSC 133;C
	OSC133CommandFinished OSC133Kind = "command_finished" // OSC 133;D[;exit]
)

// OSC133Event carries a parsed OSC 133 prompt or command lifecycle marker.
type OSC133Event struct {
	SessionID string            `json:"session_id,omitempty"`
	Kind      OSC133Kind        `json:"kind"`
	ExitCode  *int              `json:"exit_code,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
	Timestamp time.Time         `json:"timestamp"`
}

// ShellIntegrationHooks receives parsed shell metadata events from a terminal
// output stream. Nil callbacks are ignored.
type ShellIntegrationHooks struct {
	OnOSC7   func(OSC7Event)
	OnOSC133 func(OSC133Event)
	OnTitle  func(title string)
}

// OSCStreamParser incrementally scans PTY output bytes across arbitrary chunk
// boundaries and dispatches OSC 7 / OSC 133 events to hooks.
type OSCStreamParser interface {
	Feed(chunk []byte, hooks ShellIntegrationHooks)
	Reset()
}

// SSHSpec configures an ordinary interactive OpenSSH session launched directly
// inside a terminal without requiring any remote runner.
type SSHSpec struct {
	Host         string   `json:"host"`
	User         string   `json:"user,omitempty"`
	Port         int      `json:"port,omitempty"`
	IdentityFile string   `json:"identity_file,omitempty"`
	RemoteDir    string   `json:"remote_dir,omitempty"`
	ExtraArgs    []string `json:"extra_args,omitempty"`
	SSHBinary    string   `json:"ssh_binary,omitempty"`
}

// SessionLaunchSpec describes all parameters required to launch a local, WSL,
// or interactive OpenSSH terminal session.
type SessionLaunchSpec struct {
	SessionID        string       `json:"session_id,omitempty"`
	Host             HostTarget   `json:"host"`
	WSLDistro        string       `json:"wsl_distro,omitempty"`
	Shell            ShellKind    `json:"shell,omitempty"`
	Command          []string     `json:"command,omitempty"`
	CWD              string       `json:"cwd,omitempty"`
	Env              []string     `json:"env,omitempty"`
	SSH              *SSHSpec     `json:"ssh,omitempty"`
	ConPTY           ConPTYConfig `json:"conpty,omitempty"`
	Budget           BudgetConfig `json:"budget,omitempty"`
	ShellIntegration bool         `json:"shell_integration"`
	Cols             int          `json:"cols,omitempty"`
	Rows             int          `json:"rows,omitempty"`
}

// Clone returns a deep copy of s, cloning its Command, Env, and SSH fields.
func (s SessionLaunchSpec) Clone() SessionLaunchSpec {
	s.Command = slices.Clone(s.Command)
	s.Env = slices.Clone(s.Env)
	if s.SSH != nil {
		sshCopy := *s.SSH
		sshCopy.ExtraArgs = slices.Clone(s.SSH.ExtraArgs)
		s.SSH = &sshCopy
	}
	return s
}

// ShellBootstrapper prepares a SessionLaunchSpec with non-intrusive OSC 7 /
// OSC 133 shell integration and WSL startup optimizations.
type ShellBootstrapper interface {
	PrepareLaunch(ctx context.Context, spec SessionLaunchSpec) (SessionLaunchSpec, error)
}

// SplitDirection defines the layout orientation of a binary pane split.
type SplitDirection string

const (
	SplitHorizontal SplitDirection = "horizontal"
	SplitVertical   SplitDirection = "vertical"
)

// PaneNode is a node in a tab's binary split tree. Leaf nodes carry a non-empty
// SessionID and nil children; internal split nodes carry Direction, Ratio in
// (0, 1), and non-nil First and Second children.
type PaneNode struct {
	ID        string         `json:"id"`
	SessionID string         `json:"session_id,omitempty"`
	Direction SplitDirection `json:"direction,omitempty"`
	Ratio     float32        `json:"ratio,omitempty"`
	First     *PaneNode      `json:"first,omitempty"`
	Second    *PaneNode      `json:"second,omitempty"`
}

// IsLeaf reports whether n represents a terminal leaf pane rather than a split.
func (n *PaneNode) IsLeaf() bool {
	return n != nil && n.First == nil && n.Second == nil
}

// TabState is a snapshot of a workspace tab's metadata and binary pane tree.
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

// ClosedTabRecord stores minimal metadata on a bounded undo-close stack so a
// recently closed tab can be reopened in its prior host and directory.
type ClosedTabRecord struct {
	Title    string            `json:"title"`
	Spec     SessionLaunchSpec `json:"spec"`
	ClosedAt time.Time         `json:"closed_at"`
}

// SessionHandle governs the lifecycle of a single foreground terminal session.
// Implementations must keep hidden sessions detached from redraw/blink timers
// and reclaim OS process trees (e.g. Windows Job Objects) upon Close.
type SessionHandle interface {
	ID() string
	Spec() SessionLaunchSpec
	SetVisible(visible bool)
	SetFocused(focused bool)
	Resize(cols, rows int) error
	Close() error
}

// TabController manages multi-tab and binary split-pane lifecycles.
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
