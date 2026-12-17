// Package checkpoints implements NeoWarp's non-intrusive private-index Git
// checkpoint capture, RawWorkspaceBackup-protected restore, SQLite budget/cap
// tracking on chat_rewind_checkpoints, and crash-safe rewind orchestration.
package checkpoints

import (
	"context"
	"errors"
	"time"
)

const (
	// DefaultCaptureBudget is the maximum duration allotted to pre-turn checkpoint capture.
	DefaultCaptureBudget = 5 * time.Second
	// DefaultRestoreTimeout is the maximum duration for a file restore mutation.
	DefaultRestoreTimeout = 30 * time.Second
	// DefaultCleanupTimeout is the maximum duration for ref checks and cleanup commands.
	DefaultCleanupTimeout = 15 * time.Second
	// MaxReadyPerSession caps retained ready checkpoints per chat session.
	MaxReadyPerSession = 30
	// MaxTotalPerSession caps total rows in chat_rewind_checkpoints per session.
	MaxTotalPerSession = 50
	// TimeoutStreakThreshold is the consecutive timeout count that activates cooldown.
	TimeoutStreakThreshold = 2
	// TimeoutCooldown suppresses repeated capture attempts after TimeoutStreakThreshold timeouts.
	TimeoutCooldown = 5 * time.Minute
	// CheckpointRefPrefix is the hidden Git ref namespace for NeoWarp rewind checkpoints.
	CheckpointRefPrefix = "refs/neowarp/checkpoints"
)

// Status represents the 6 durable lifecycle states in chat_rewind_checkpoints.
type Status string

const (
	StatusCapturing Status = "capturing"
	StatusReady     Status = "ready"
	StatusMissing   Status = "missing"
	StatusError     Status = "error"
	StatusStale     Status = "stale"
	StatusDeleting  Status = "deleting"
)

// RewindPhase represents the 4 durable phases of a crash-safe rewind record.
type RewindPhase string

const (
	PhasePrepared          RewindPhase = "prepared"
	PhaseProviderSucceeded RewindPhase = "provider-succeeded"
	PhaseCompleted         RewindPhase = "completed"
	PhaseRefused           RewindPhase = "refused"
)

var (
	// ErrInvalidArgument indicates a missing required input field.
	ErrInvalidArgument = errors.New("checkpoints: invalid argument")
	// ErrCheckpointUnavailable indicates no restorable ready checkpoint exists.
	ErrCheckpointUnavailable = errors.New("checkpoints: checkpoint unavailable")
	// ErrWorkspaceBusy indicates another active session or restore holds the workspace.
	ErrWorkspaceBusy = errors.New("checkpoints: workspace busy")
	// ErrStaleEpoch indicates the caller's expectedEpoch no longer matches chat_state.epoch.
	ErrStaleEpoch = errors.New("checkpoints: stale journal epoch")
	// ErrInvalidTarget indicates the target rewind item does not exist in the current epoch.
	ErrInvalidTarget = errors.New("checkpoints: invalid rewind target")
	// ErrOutcomeUnknown indicates an in-doubt provider rewind must settle before new mutations.
	ErrOutcomeUnknown = errors.New("checkpoints: rewind outcome unknown")
	// ErrConcurrentModification indicates a backed-up file changed concurrently before restore.
	ErrConcurrentModification = errors.New("checkpoints: workspace modified concurrently before restore")
	// ErrUnsafePath indicates a path attempted to escape the workspace root.
	ErrUnsafePath = errors.New("checkpoints: unsafe or out-of-workspace path")
	// ErrGitIndexLocked indicates .git/index.lock is held by another Git process.
	ErrGitIndexLocked = errors.New("checkpoints: git index is locked")
	// ErrNotGitRepo indicates the target directory is not inside a Git working tree.
	ErrNotGitRepo = errors.New("checkpoints: not a git repository")
)

// CheckpointRow mirrors one row in chat_rewind_checkpoints.
type CheckpointRow struct {
	SessionID     string
	ItemID        string
	CheckpointRef string
	CWD           string
	WSLDistro     string
	GitCommonDir  string
	Status        Status
	CapturedAt    time.Time
}

// GitTarget describes the working tree and optional execution controls for Git commands.
type GitTarget struct {
	CWD       string
	WSLDistro string
	Runner    GitRunner
}

// GitExecRequest describes a single Git subprocess invocation.
type GitExecRequest struct {
	Dir              string
	Args             []string
	Env              map[string]string
	Stdin            string
	AllowNonZeroExit bool
}

// GitExecResult captures stdout, stderr, and exit code from a Git subprocess.
type GitExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// GitRunner executes Git commands (defaulting to local git with procutil.HideWindow).
type GitRunner interface {
	Run(ctx context.Context, req GitExecRequest) (GitExecResult, error)
}

// CaptureOptions configures Git checkpoint snapshot behavior.
type CaptureOptions struct {
	IncludeSubmodules bool
}

// CaptureResult reports the created checkpoint commit and resolved git common directory.
type CaptureResult struct {
	CommitOID    string
	GitCommonDir string
	CleanHead    bool
}

// RestoreOptions configures Git checkpoint working-tree restoration.
type RestoreOptions struct {
	IncludeSubmodules bool
	Backup            *RawWorkspaceBackup
}

// WorkspaceBusyCheck reports whether cwd has active writers outside excludingSessionID.
type WorkspaceBusyCheck func(ctx context.Context, cwd, wslDistro, excludingSessionID string) (bool, error)

// Availability describes whether file restoration is possible for a rewind target.
type Availability struct {
	CanRestoreFiles bool
	Reason          string
}

// RestoreOutcome reports the result of restoring files for a live rewind.
type RestoreOutcome struct {
	OK                 bool
	Reason             string
	RollbackIncomplete bool
}

// RewindRecord is the durable state machine record for an in-flight or settled rewind.
type RewindRecord struct {
	OperationID             string      `json:"operation_id"`
	CallerKey               string      `json:"caller_key"`
	SessionID               string      `json:"session_id"`
	ItemID                  string      `json:"item_id"`
	ExpectedEpoch           string      `json:"expected_epoch"`
	NewEpoch                string      `json:"new_epoch,omitempty"`
	RestoreFiles            bool        `json:"restore_files,omitempty"`
	FilesRestored           *bool       `json:"files_restored,omitempty"`
	FilesRollbackIncomplete bool        `json:"files_rollback_incomplete,omitempty"`
	Phase                   RewindPhase `json:"phase"`
	RefusalReason           string      `json:"refusal_reason,omitempty"`
	UpdatedAt               string      `json:"updated_at"`
}

// RewindRequest specifies a user-initiated live rewind command.
type RewindRequest struct {
	OperationID   string
	CallerKey     string
	SessionID     string
	ItemID        string
	ExpectedEpoch string
	RestoreFiles  bool
	BusyCheck     WorkspaceBusyCheck
}

// RewindProviderOutcome captures a provider revert/fork or recovery probe verdict.
type RewindProviderOutcome struct {
	OK             bool
	RefusalReason  string
	OutcomeUnknown bool
}

// RewindHooks supplies provider-specific revert/fork and crash-recovery observation hooks.
type RewindHooks struct {
	RevertProvider  func(ctx context.Context, rec RewindRecord) (RewindProviderOutcome, error)
	RecoverProvider func(ctx context.Context, rec RewindRecord) (RewindProviderOutcome, error)
}

// RewindResult summarizes the settled outcome of ExecuteRewind or RecoverRewind.
type RewindResult struct {
	Phase                   RewindPhase
	ItemID                  string
	Epoch                   string
	FilesRestored           bool
	FilesRollbackIncomplete bool
	RefusalReason           string
}
