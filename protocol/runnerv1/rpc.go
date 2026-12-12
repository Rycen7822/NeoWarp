package runnerv1

import "encoding/json"

// JSONRPCVersion is the only accepted "jsonrpc" member value.
const JSONRPCVersion = "2.0"

// Request is a JSON-RPC 2.0 request, or a notification when ID is nil. IDs are
// numeric and unique per sender direction.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *uint64         `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a JSON-RPC 2.0 response; exactly one of Result and Error is set.
// ID is null only when the request ID could not be parsed.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *uint64         `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error is a JSON-RPC 2.0 error object.
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// Standard JSON-RPC codes and runner application codes.
const (
	CodeParseError     = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternalError  = -32603

	CodeChannelInUse = -32001
	CodeCancelled    = -32002
	CodeTooLarge     = -32003
	CodeNotFound     = -32004
	CodeVersion      = -32005
	CodeStaleFence   = -32006
)

// Client-to-runner methods.
const (
	MethodHello      = "runner.hello"
	MethodWatchStart = "watch.start"
	MethodWatchStop  = "watch.stop"
	MethodFSRead     = "fs.read"
	MethodGitStatus  = "git.status"
	MethodGitDiff    = "git.diff"
	MethodJobStart   = "job.start"
	MethodJobCancel  = "job.cancel"
	MethodJobStatus  = "job.status"
	MethodPTYOpen    = "pty.open"
	MethodPTYAttach  = "pty.attach"
	MethodPTYDetach  = "pty.detach"
	MethodPTYResize  = "pty.resize"
	MethodPTYInput   = "pty.input"
	// MethodCancelRequest is a notification cancelling an in-flight request (fs.read, git.*).
	MethodCancelRequest = "$/cancelRequest"
)

// Runner-to-client notifications (no polling).
const (
	MethodWatchEvent = "watch.event"
	MethodJobExited  = "job.exited"
	MethodPTYExited  = "pty.exited"
)

// HelloParams opens a connection; it must be the first request.
type HelloParams struct {
	ProtocolVersion uint8  `json:"protocol_version"`
	Client          string `json:"client"`
}

// HelloResult describes the runner. Capabilities lists optional features ("pty", "watch", "git", "jobs").
type HelloResult struct {
	ProtocolVersion uint8    `json:"protocol_version"`
	Runner          string   `json:"runner"`
	Capabilities    []string `json:"capabilities"`
	PID             int      `json:"pid"`
	MaxFrameBytes   uint32   `json:"max_frame_bytes"`
}

// CancelParams names the request to cancel.
type CancelParams struct {
	ID uint64 `json:"id"`
}

// WatchStartParams subscribes to a shared watch. Scope is "repository" or "directory".
type WatchStartParams struct {
	Root  string `json:"root"`
	Scope string `json:"scope"`
}

// WatchStartResult returns the subscription handle.
type WatchStartResult struct {
	WatchID uint64 `json:"watch_id"`
}

// WatchStopParams releases a subscription; the last release stops the watcher.
type WatchStopParams struct {
	WatchID uint64 `json:"watch_id"`
}

// WatchEventParams is a coalesced invalidation. A non-empty Error ends the subscription.
type WatchEventParams struct {
	WatchID    uint64   `json:"watch_id"`
	Paths      []string `json:"paths,omitempty"`
	Full       bool     `json:"full,omitempty"`
	GitChanged bool     `json:"git_changed,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// FSReadParams requests a bounded review read. Path is repository-relative or
// empty (deleted file); Base is "<rev>:<path>" or empty.
type FSReadParams struct {
	Root    string `json:"root"`
	Path    string `json:"path,omitempty"`
	Base    string `json:"base,omitempty"`
	Channel uint16 `json:"channel"`
}

// FSReadResult precedes the content on Channel: BaseBytes of base followed by
// CurrentBytes of current, then Close.
type FSReadResult struct {
	HasBase      bool   `json:"has_base"`
	BaseBytes    uint32 `json:"base_bytes"`
	CurrentBytes uint32 `json:"current_bytes"`
}

// GitStatusParams requests porcelain status of Root.
type GitStatusParams struct {
	Root string `json:"root"`
}

// GitStatusEntry is one porcelain v1 entry; Index/Worktree are one-character X/Y codes.
type GitStatusEntry struct {
	Path     string `json:"path"`
	OrigPath string `json:"orig_path,omitempty"`
	Index    string `json:"index"`
	Worktree string `json:"worktree"`
}

// GitStatusResult is the repository status.
type GitStatusResult struct {
	Branch   string           `json:"branch,omitempty"`
	Upstream string           `json:"upstream,omitempty"`
	Ahead    int              `json:"ahead"`
	Behind   int              `json:"behind"`
	Entries  []GitStatusEntry `json:"entries"`
}

// GitDiffParams requests a unified diff of the working tree against HEAD, or
// against merge-base(HEAD, Base) when Base is set, streamed on Channel.
type GitDiffParams struct {
	Root    string   `json:"root"`
	Base    string   `json:"base,omitempty"`
	Paths   []string `json:"paths,omitempty"`
	Channel uint16   `json:"channel"`
}

// GitDiffResult precedes Bytes of unified diff on Channel, then Close.
type GitDiffResult struct {
	Bytes     uint32 `json:"bytes"`
	Truncated bool   `json:"truncated"`
}

// JobStartParams starts a non-interactive job (see runner.JobSpec). Output is
// streamed runner-to-client on Channel (stderr too unless StderrChannel != 0);
// stdin is streamed client-to-runner as Data frames on Channel, ended by Close.
// Env null inherits the runner environment; a list (even empty) is the exact environment.
type JobStartParams struct {
	JobID         string   `json:"job_id"`
	OperationID   string   `json:"operation_id"`
	FenceToken    uint64   `json:"fence_token"`
	Argv          []string `json:"argv"`
	Cwd           string   `json:"cwd,omitempty"`
	Env           []string `json:"env"`
	Shell         bool     `json:"shell,omitempty"`
	Channel       uint16   `json:"channel"`
	StderrChannel uint16   `json:"stderr_channel,omitempty"`
}

// JobStartResult reports the started process identity.
type JobStartResult struct {
	PID              int    `json:"pid"`
	ProcessStartTime uint64 `json:"process_start_time"`
}

// JobRef names a job for job.cancel and job.status. Cancel only kills the job's own process group.
type JobRef struct {
	JobID      string `json:"job_id"`
	FenceToken uint64 `json:"fence_token"`
}

// JobStatusResult mirrors the journal record (state names match runner.JobState).
type JobStatusResult struct {
	JobID            string `json:"job_id"`
	OperationID      string `json:"operation_id"`
	State            string `json:"state"`
	PID              int    `json:"pid,omitempty"`
	ProcessStartTime uint64 `json:"process_start_time,omitempty"`
	ExitCode         *int   `json:"exit_code,omitempty"`
}

// JobExitedParams notifies job completion.
type JobExitedParams struct {
	JobID    string `json:"job_id"`
	State    string `json:"state"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

// PTYOpenParams creates a persistent PTY session owned by the pty-runner. Env follows JobStartParams.
type PTYOpenParams struct {
	SessionID string   `json:"session_id"`
	Argv      []string `json:"argv"`
	Cwd       string   `json:"cwd,omitempty"`
	Env       []string `json:"env"`
	Cols      uint16   `json:"cols"`
	Rows      uint16   `json:"rows"`
}

// PTYOpenResult reports the session process identity.
type PTYOpenResult struct {
	PID              int    `json:"pid"`
	ProcessStartTime uint64 `json:"process_start_time"`
}

// PTYAttachParams attaches a client mirror on Channel; the runner then sends a
// Full frame of the returned epoch on Channel.
type PTYAttachParams struct {
	SessionID string `json:"session_id"`
	Channel   uint16 `json:"channel"`
}

// PTYAttachResult returns the new epoch.
type PTYAttachResult struct {
	Epoch uint64 `json:"epoch"`
}

// PTYDetachParams detaches the client mirror on Channel; with no clients left the runner emits no mirror frames.
type PTYDetachParams struct {
	SessionID string `json:"session_id"`
	Channel   uint16 `json:"channel"`
}

// PTYResizeParams resizes the PTY. The new size takes effect at the next Mirror
// frame on every attached session channel.
type PTYResizeParams struct {
	SessionID string `json:"session_id"`
	Cols      uint16 `json:"cols"`
	Rows      uint16 `json:"rows"`
}

// PTYInputParams injects UTF-8 text input. Arbitrary bytes go as Data frames on the session channel.
type PTYInputParams struct {
	SessionID string `json:"session_id"`
	Data      string `json:"data"`
}

// PTYExitedParams notifies that the session process exited.
type PTYExitedParams struct {
	SessionID string `json:"session_id"`
	ExitCode  *int   `json:"exit_code,omitempty"`
}
