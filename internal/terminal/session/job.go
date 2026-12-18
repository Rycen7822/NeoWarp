package session

import "github.com/Rycen7822/NeoWarp/internal/procutil"

var (
	// ErrInvalidPID is returned when assigning a non-positive process ID.
	ErrInvalidPID = procutil.ErrInvalidPID
	// ErrJobClosed is returned when assigning a process to an already closed ProcessJob.
	ErrJobClosed = procutil.ErrJobClosed
)

// ProcessJob owns a per-session process-tree boundary (Windows Job Object or
// Unix PGID tracker) so closing a foreground terminal tab deterministically
// reaps its child/grandchild tree without disturbing persistent sessions.
type ProcessJob = procutil.Job

// NewProcessJob creates an OS process-tree tracker for a foreground session.
func NewProcessJob() (*ProcessJob, error) {
	return procutil.NewJob()
}
