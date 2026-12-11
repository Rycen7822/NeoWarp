package runner

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// This file freezes the P1b runner contracts shared by neowarp-runner,
// neowarp-pty-runner, the job journal, and the WSL transport.

// MaxStdinBytes bounds JobSpec.Stdin.
const MaxStdinBytes = 1 << 20

// JobSpec describes one non-interactive command (ADE §6). Commands are argv
// based; shell semantics apply only when Shell is explicitly set.
type JobSpec struct {
	// OperationID is the stable idempotency key; starting the same operation twice yields one job.
	OperationID string
	// Argv is the program and its arguments. With Shell set it holds exactly one
	// script, run as `/bin/sh -c <script>` on Linux/WSL and `%ComSpec% /d /s /c <script>` on Windows.
	Argv []string
	// Cwd is an absolute path in the host's path domain; empty means the runner's working directory.
	Cwd string
	// Env is nil to inherit the runner environment, otherwise the exact KEY=VALUE environment.
	Env []string
	// Stdin is written to the process and then closed; nil means an empty stdin.
	Stdin []byte
	Shell bool
}

// ErrInvalidJobSpec reports a JobSpec that violates the contract.
var ErrInvalidJobSpec = errors.New("runner: invalid job spec")

// Validate checks the JobSpec invariants.
func (s JobSpec) Validate() error {
	switch {
	case s.OperationID == "":
		return fmt.Errorf("%w: empty operation id", ErrInvalidJobSpec)
	case len(s.Argv) == 0 || s.Argv[0] == "":
		return fmt.Errorf("%w: empty argv", ErrInvalidJobSpec)
	case s.Shell && len(s.Argv) != 1:
		return fmt.Errorf("%w: shell job needs exactly one script, got %d args", ErrInvalidJobSpec, len(s.Argv))
	case len(s.Stdin) > MaxStdinBytes:
		return fmt.Errorf("%w: stdin %d bytes exceeds %d", ErrInvalidJobSpec, len(s.Stdin), MaxStdinBytes)
	}
	return nil
}

// ProcessIdentity identifies one process instance. PIDs are reused, so a
// process is identified by PID plus its platform start time token (Linux:
// /proc/<pid>/stat starttime in clock ticks since boot; Windows: creation
// FILETIME). A zero StartTime means unknown and never matches.
type ProcessIdentity struct {
	PID       int
	StartTime uint64
}

// Same reports whether p and q are the same process instance: both PID and
// start time must match and both must be known. PID equality alone is never enough.
func (p ProcessIdentity) Same(q ProcessIdentity) bool {
	return p.PID > 0 && p.StartTime != 0 && p.PID == q.PID && p.StartTime == q.StartTime
}

// JobState is the journaled lifecycle state. Wire names match the constant values.
type JobState string

const (
	// JobStarting is journaled before spawn, once the fence token is held.
	JobStarting JobState = "starting"
	// JobRunning is journaled after spawn with the process identity.
	JobRunning JobState = "running"
	// JobExited means the process exited and ExitCode is set.
	JobExited JobState = "exited"
	// JobFailed means the process could not be started.
	JobFailed JobState = "failed"
	// JobCancelled means the job's own process group was killed on request.
	JobCancelled JobState = "cancelled"
	// JobLost means recovery found no process matching the journaled identity; the outcome is unknown.
	JobLost JobState = "lost"
)

// Terminal reports whether s is final.
func (s JobState) Terminal() bool {
	switch s {
	case JobExited, JobFailed, JobCancelled, JobLost:
		return true
	}
	return false
}

// JournalRecord is one append-only journal entry; the latest record per JobID wins.
type JournalRecord struct {
	JobID       string
	OperationID string
	// FenceToken is the monotonically increasing lease fence of the writer.
	FenceToken       uint64
	PID              int
	ProcessStartTime uint64
	StartedAt        time.Time
	// ExitCode is set only in JobExited.
	ExitCode *int
	State    JobState
}

// Identity returns the journaled process identity.
func (r JournalRecord) Identity() ProcessIdentity {
	return ProcessIdentity{PID: r.PID, StartTime: r.ProcessStartTime}
}

// Journal errors.
var (
	ErrJobNotFound = errors.New("runner: job not found")
	// ErrStaleFence rejects an Append whose FenceToken is lower than the latest record of the same job.
	ErrStaleFence = errors.New("runner: stale fence token")
	// ErrJobFinished rejects an Append after a terminal record of the same job.
	ErrJobFinished = errors.New("runner: job already finished")
)

// Journal is the runner-local durable job journal (one per execution host,
// never shared across hosts). Append is durable (fsynced) before it returns.
type Journal interface {
	Append(ctx context.Context, rec JournalRecord) error
	// Get returns the latest record of jobID or ErrJobNotFound.
	Get(ctx context.Context, jobID string) (JournalRecord, error)
	// ListUnfinished returns the latest record of every job whose state is not terminal.
	ListUnfinished(ctx context.Context) ([]JournalRecord, error)
}

// DistroState is the WSL distribution state as reported by wsl.exe.
type DistroState string

const (
	DistroRunning DistroState = "running"
	DistroStopped DistroState = "stopped"
	DistroUnknown DistroState = "unknown"
)

// LossCause classifies a lost runner connection.
type LossCause uint8

const (
	// LossUnknown: the distro state could not be determined; retry with backoff.
	LossUnknown LossCause = iota
	// LossRunnerExited: the distro is running, so only the runner process exited; restart it.
	LossRunnerExited
	// LossVMStopped: the distro stopped (vmIdleTimeout or wsl --shutdown); do not retry until the user reconnects.
	LossVMStopped
)

// ClassifyLoss maps the probed distro state after a disconnect to its cause.
func ClassifyLoss(state DistroState) LossCause {
	switch state {
	case DistroRunning:
		return LossRunnerExited
	case DistroStopped:
		return LossVMStopped
	}
	return LossUnknown
}

// WSLProbe queries WSL distribution state without starting a stopped distro.
// Implementations never run `wsl --shutdown` or `wsl --terminate`.
type WSLProbe interface {
	DistroState(ctx context.Context, distro string) (DistroState, error)
}
