package session

import "errors"

var (
	// ErrInvalidPID is returned when assigning a non-positive process ID.
	ErrInvalidPID = errors.New("session: process ID must be > 0")
	// ErrJobClosed is returned when assigning a process to an already closed ProcessJob.
	ErrJobClosed = errors.New("session: process job is closed")
)
