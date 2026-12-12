package pty

import "errors"

var (
	// ErrInvalidPID is returned when assigning a non-positive PID to a SessionJob.
	ErrInvalidPID = errors.New("pty: process ID must be > 0")
	// ErrSessionJobClosed is returned when assigning a process to a closed SessionJob.
	ErrSessionJobClosed = errors.New("pty: session job is closed")
	// ErrSessionNotFound is returned when a session ID does not exist.
	ErrSessionNotFound = errors.New("pty: session not found")
	// ErrSessionExists is returned when opening a session with an active duplicate ID.
	ErrSessionExists = errors.New("pty: session already exists")
	// ErrSessionClosed is returned when operating on a closed session.
	ErrSessionClosed = errors.New("pty: session closed")
	// ErrAttachmentClosed is returned when reading from a closed mirror attachment.
	ErrAttachmentClosed = errors.New("pty: attachment closed")
	// ErrInvalidParams is returned when session or RPC parameters violate invariants.
	ErrInvalidParams = errors.New("pty: invalid parameters")
)
