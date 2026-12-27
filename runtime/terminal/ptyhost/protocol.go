package ptyhost

import (
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

const (
	ProtocolVersion = 1

	MethodCreate        = "pty.create"
	MethodAttach        = "pty.attach"
	MethodDetach        = "pty.detach"
	MethodWrite         = "pty.write"
	MethodResize        = "pty.resize"
	MethodClose         = "pty.close"
	MethodStatus        = "pty.status"
	MethodList          = "pty.list"
	MethodShutdown      = "pty.shutdown"
	MethodClear         = "pty.clear"
	MethodSetTheme      = "pty.set_theme"
	MethodSetScrollback = "pty.set_scrollback"
	MethodResync        = "pty.resync"

	NotifyFrame = "pty.frame"
	NotifyMeta  = "pty.meta"
	NotifyExit  = "pty.exit"

	FeaturePTYHostV1    = "pty-host-v1"
	FeatureMirrorV1     = "mirror-v1"
	FeatureClearV1      = "clear-v1"
	FeatureThemeV1      = "theme-v1"
	FeatureResyncV1     = "resync-v1"
	FeaturePromptMetaV1 = "prompt-meta-v1"
	FeatureWin32InputV1 = "win32-input-v1"

	MaxFrameChunkBytes = 512 << 10
)

type HostRef struct {
	Endpoint        ipc.Endpoint `json:"endpoint"`
	SessionID       string       `json:"session_id"`
	ProtocolVersion int          `json:"protocol_version"`
	BinaryHash      string       `json:"binary_hash,omitempty"`
}

type CreateParams struct {
	SessionID        string            `json:"session_id,omitempty"`
	Command          []string          `json:"command,omitempty"`
	CWD              string            `json:"cwd,omitempty"`
	Env              []string          `json:"env,omitempty"`
	Cols             int               `json:"cols,omitempty"`
	Rows             int               `json:"rows,omitempty"`
	CellWidth        int               `json:"cell_width,omitempty"`
	CellHeight       int               `json:"cell_height,omitempty"`
	ScrollbackBytes  int               `json:"scrollback_bytes,omitempty"`
	ConPTYDLL        string            `json:"conpty_dll,omitempty"`
	Shell            string            `json:"shell,omitempty"`
	Host             string            `json:"host,omitempty"`
	WSLDistro        string            `json:"wsl_distro,omitempty"`
	IsSSH            bool              `json:"is_ssh,omitempty"`
	SSH              *terminal.SSHSpec `json:"ssh,omitempty"`
	ShellIntegration bool              `json:"shell_integration,omitempty"`
}

type CreateResult struct {
	SessionID       string `json:"session_id"`
	PID             int    `json:"pid"`
	Cols            int    `json:"cols"`
	Rows            int    `json:"rows"`
	ProtocolVersion int    `json:"protocol_version"`
	BinaryHash      string `json:"binary_hash,omitempty"`
}

type AttachParams struct {
	SessionID  string `json:"session_id"`
	Cols       int    `json:"cols,omitempty"`
	Rows       int    `json:"rows,omitempty"`
	CellWidth  int    `json:"cell_width,omitempty"`
	CellHeight int    `json:"cell_height,omitempty"`
}

type AttachResult struct {
	SessionID       string            `json:"session_id"`
	PID             int               `json:"pid"`
	Cols            int               `json:"cols"`
	Rows            int               `json:"rows"`
	CellWidth       int               `json:"cell_width,omitempty"`
	CellHeight      int               `json:"cell_height,omitempty"`
	ProtocolVersion int               `json:"protocol_version"`
	BinaryHash      string            `json:"binary_hash,omitempty"`
	CWD             string            `json:"cwd,omitempty"`
	Title           string            `json:"title,omitempty"`
	RunningCmd      bool              `json:"running_cmd,omitempty"`
	PromptCount     int               `json:"prompt_count,omitempty"`
	PromptPhase     string            `json:"prompt_phase,omitempty"`
	LastExitCode    *int              `json:"last_exit_code,omitempty"`
	Win32InputMode  bool              `json:"win32_input_mode,omitempty"`
	LiveEnv         map[string]string `json:"live_env,omitempty"`
	Exited          bool              `json:"exited,omitempty"`
	ExitCode        int               `json:"exit_code,omitempty"`
	ActiveProcs     uint32            `json:"active_procs,omitempty"`
}

type DetachParams struct {
	SessionID string `json:"session_id"`
}

type WriteParams struct {
	SessionID string `json:"session_id"`
	Data      []byte `json:"data"`
	Priority  bool   `json:"priority,omitempty"`
}

type ResizeParams struct {
	SessionID  string `json:"session_id"`
	Cols       int    `json:"cols"`
	Rows       int    `json:"rows"`
	CellWidth  int    `json:"cell_width,omitempty"`
	CellHeight int    `json:"cell_height,omitempty"`
}

type CloseParams struct {
	SessionID string `json:"session_id"`
}

type ClearParams struct {
	SessionID      string `json:"session_id"`
	ScrollbackOnly bool   `json:"scrollback_only,omitempty"`
}

type ThemeRGB struct {
	R uint8 `json:"r"`
	G uint8 `json:"g"`
	B uint8 `json:"b"`
}

type ThemeParams struct {
	SessionID  string       `json:"session_id"`
	Foreground ThemeRGB     `json:"foreground"`
	Background ThemeRGB     `json:"background"`
	Cursor     *ThemeRGB    `json:"cursor,omitempty"`
	Palette    [16]ThemeRGB `json:"palette"`
}

type SetScrollbackParams struct {
	SessionID string `json:"session_id"`
	Bytes     int    `json:"bytes"`
}

type ResyncParams struct {
	SessionID string `json:"session_id"`
}

type StatusParams struct {
	SessionID string `json:"session_id"`
}

type StatusResult struct {
	SessionID   string `json:"session_id"`
	PID         int    `json:"pid"`
	Alive       bool   `json:"alive"`
	Exited      bool   `json:"exited"`
	ExitCode    int    `json:"exit_code"`
	ActiveProcs uint32 `json:"active_procs"`
	RunningCmd  bool   `json:"running_cmd"`
	IsSSH       bool   `json:"is_ssh,omitempty"`
	CWD         string `json:"cwd,omitempty"`
	Title       string `json:"title,omitempty"`
	Mirrors     int    `json:"mirrors"`
}

type SessionSummary struct {
	SessionID        string            `json:"session_id"`
	PID              int               `json:"pid"`
	CWD              string            `json:"cwd,omitempty"`
	Title            string            `json:"title,omitempty"`
	Shell            string            `json:"shell,omitempty"`
	Host             string            `json:"host,omitempty"`
	WSLDistro        string            `json:"wsl_distro,omitempty"`
	IsSSH            bool              `json:"is_ssh,omitempty"`
	SSH              *terminal.SSHSpec `json:"ssh,omitempty"`
	Command          []string          `json:"command,omitempty"`
	ShellIntegration bool              `json:"shell_integration,omitempty"`
	Cols             int               `json:"cols,omitempty"`
	Rows             int               `json:"rows,omitempty"`
	CellWidth        int               `json:"cell_width,omitempty"`
	CellHeight       int               `json:"cell_height,omitempty"`
	RunningCmd       bool              `json:"running_cmd,omitempty"`
	PromptCount      int               `json:"prompt_count,omitempty"`
	PromptPhase      string            `json:"prompt_phase,omitempty"`
	LastExitCode     *int              `json:"last_exit_code,omitempty"`
	ActiveProcs      uint32            `json:"active_procs,omitempty"`
	Mirrors          int               `json:"mirrors"`
}

type OrphanSession struct {
	Ref     HostRef        `json:"ref"`
	Summary SessionSummary `json:"summary"`
}

type ListResult struct {
	ProtocolVersion int              `json:"protocol_version"`
	BinaryHash      string           `json:"binary_hash,omitempty"`
	Sessions        []SessionSummary `json:"sessions"`
}

type ShutdownParams struct {
	Force bool `json:"force,omitempty"`
}

type ShutdownResult struct {
	Accepted       bool `json:"accepted"`
	ActiveSessions int  `json:"active_sessions"`
}

type FrameNotification struct {
	SessionID string `json:"session_id"`
	Epoch     uint64 `json:"epoch"`
	Sequence  uint64 `json:"sequence"`
	Kind      uint8  `json:"kind"`
	Cols      int    `json:"cols"`
	Rows      int    `json:"rows"`
	ChunkIdx  int    `json:"chunk_idx,omitempty"`
	ChunkCnt  int    `json:"chunk_cnt,omitempty"`
	Payload   []byte `json:"payload,omitempty"`
}

type MetaNotification struct {
	SessionID string                             `json:"session_id"`
	OSC7      *terminal.OSC7Event                `json:"osc7,omitempty"`
	OSC133    *terminal.OSC133Event              `json:"osc133,omitempty"`
	Title     *string                            `json:"title,omitempty"`
	Env       map[string]string                  `json:"env,omitempty"`
	EnvSet    bool                               `json:"env_set,omitempty"`
	Comp      *terminal.NativeCompletionResponse `json:"comp,omitempty"`
}

type ExitNotification struct {
	SessionID string `json:"session_id"`
	ExitCode  int    `json:"exit_code"`
}
