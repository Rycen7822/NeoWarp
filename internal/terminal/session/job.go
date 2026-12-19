package session

import "github.com/Rycen7822/NeoWarp/internal/procutil"

var (
	ErrInvalidPID = procutil.ErrInvalidPID
	ErrJobClosed  = procutil.ErrJobClosed
)

// ProcessJob owns a per-session process-tree boundary (Windows Job Object or
// Unix PGID tracker) so closing a foreground terminal tab deterministically
// reaps its child/grandchild tree without disturbing persistent sessions.
type ProcessJob = procutil.Job

func NewProcessJob() (*ProcessJob, error) {
	return procutil.NewJob()
}
