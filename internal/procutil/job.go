package procutil

import "errors"

var (
	// ErrInvalidPID is returned when a non-positive PID or zero process handle
	// is supplied to Job.AssignProcess or Job.AssignHandle.
	ErrInvalidPID = errors.New("procutil: invalid process id")
	// ErrJobClosed is returned when assigning to an already-closed Job.
	ErrJobClosed = errors.New("procutil: job is closed")
)
