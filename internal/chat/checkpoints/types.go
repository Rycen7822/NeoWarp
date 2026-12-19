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
	DefaultCaptureBudget   = 5 * time.Second
	DefaultRestoreTimeout  = 30 * time.Second
	DefaultCleanupTimeout  = 15 * time.Second
	MaxReadyPerSession     = 30
	MaxTotalPerSession     = 50
	TimeoutStreakThreshold = 2
	TimeoutCooldown        = 5 * time.Minute
	CheckpointRefPrefix    = "refs/neowarp/checkpoints"
)

type Status string

const (
	StatusCapturing Status = "capturing"
	StatusReady     Status = "ready"
	StatusMissing   Status = "missing"
	StatusError     Status = "error"
	StatusStale     Status = "stale"
	StatusDeleting  Status = "deleting"
)

type RewindPhase string

const (
	PhasePrepared          RewindPhase = "prepared"
	PhaseProviderSucceeded RewindPhase = "provider-succeeded"
	PhaseCompleted         RewindPhase = "completed"
	PhaseRefused           RewindPhase = "refused"
)

var (
	ErrInvalidArgument       = errors.New("checkpoints: invalid argument")
	ErrCheckpointUnavailable = errors.New("checkpoints: checkpoint unavailable")
	ErrWorkspaceBusy         = errors.New("checkpoints: workspace busy")
	ErrStaleEpoch            = errors.New("checkpoints: stale journal epoch")
	ErrInvalidTarget         = errors.New("checkpoints: invalid rewind target")
	// ErrOutcomeUnknown indicates an in-doubt provider rewind must settle before new mutations.
	ErrOutcomeUnknown         = errors.New("checkpoints: rewind outcome unknown")
	ErrConcurrentModification = errors.New("checkpoints: workspace modified concurrently before restore")
	ErrUnsafePath             = errors.New("checkpoints: unsafe or out-of-workspace path")
	ErrGitIndexLocked         = errors.New("checkpoints: git index is locked")
	ErrNotGitRepo             = errors.New("checkpoints: not a git repository")
)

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

type GitTarget struct {
	CWD       string
	WSLDistro string
	Runner    GitRunner
}

type GitExecRequest struct {
	Dir              string
	Args             []string
	Env              map[string]string
	Stdin            string
	AllowNonZeroExit bool
}

type GitExecResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// GitRunner executes Git commands (defaulting to local git with procutil.HideWindow).
type GitRunner interface {
	Run(ctx context.Context, req GitExecRequest) (GitExecResult, error)
}

type CaptureOptions struct {
	IncludeSubmodules bool
}

type CaptureResult struct {
	CommitOID    string
	GitCommonDir string
	CleanHead    bool
}

type RestoreOptions struct {
	IncludeSubmodules bool
	Backup            *RawWorkspaceBackup
}

// WorkspaceBusyCheck reports whether cwd has active writers outside excludingSessionID.
type WorkspaceBusyCheck func(ctx context.Context, cwd, wslDistro, excludingSessionID string) (bool, error)

type Availability struct {
	CanRestoreFiles bool
	Reason          string
}

type RestoreOutcome struct {
	OK                 bool
	Reason             string
	RollbackIncomplete bool
}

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

type RewindRequest struct {
	OperationID   string
	CallerKey     string
	SessionID     string
	ItemID        string
	ExpectedEpoch string
	RestoreFiles  bool
	BusyCheck     WorkspaceBusyCheck
}

type RewindProviderOutcome struct {
	OK             bool
	RefusalReason  string
	OutcomeUnknown bool
}

type RewindHooks struct {
	RevertProvider  func(ctx context.Context, rec RewindRecord) (RewindProviderOutcome, error)
	RecoverProvider func(ctx context.Context, rec RewindRecord) (RewindProviderOutcome, error)
}

type RewindResult struct {
	Phase                   RewindPhase
	ItemID                  string
	Epoch                   string
	FilesRestored           bool
	FilesRollbackIncomplete bool
	RefusalReason           string
}
