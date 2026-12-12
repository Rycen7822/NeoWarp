package pty

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/egoist/mygo/plugins/terminal/core"
)

// ExitEvent describes a session/job termination broadcast to connected clients.
type ExitEvent struct {
	SessionID string
	JobID     string
	State     runner.JobState
	ExitCode  *int
}

// ManagerOptions configures a persistent PTY Manager.
type ManagerOptions struct {
	Journal          runner.Journal
	Inspector        journal.ProcessInspector
	LoadOptions      core.LoadOptions
	ConPTYDLL        string
	DefaultQueueOpts AttachmentOptions
}

// Manager owns persistent PTY HostSessions and their runner-local job journal
// records independently of any individual client RPC connection.
type Manager struct {
	journal          runner.Journal
	inspector        journal.ProcessInspector
	loadOpts         core.LoadOptions
	conptyDLL        string
	defaultQueueOpts AttachmentOptions

	mu        sync.Mutex
	closed    bool
	sessions  map[string]*HostSession
	opening   map[string]struct{}
	nextSubID uint64
	exitSubs  map[uint64]func(ExitEvent)
}

// NewManager creates a Manager backed by opts.Journal (defaulting to an
// in-memory journal when nil).
func NewManager(opts ManagerOptions) *Manager {
	j := opts.Journal
	if j == nil {
		j = journal.NewMemoryJournal()
	}
	insp := opts.Inspector
	if insp == nil {
		insp = journal.OSProcessInspector()
	}
	return &Manager{
		journal:          j,
		inspector:        insp,
		loadOpts:         opts.LoadOptions,
		conptyDLL:        opts.ConPTYDLL,
		defaultQueueOpts: opts.DefaultQueueOpts,
		sessions:         make(map[string]*HostSession),
		opening:          make(map[string]struct{}),
		exitSubs:         make(map[uint64]func(ExitEvent)),
	}
}

// Journal returns the underlying runner.Journal.
func (m *Manager) Journal() runner.Journal { return m.journal }

// DefaultAttachmentOptions returns the default per-client queue bounds.
func (m *Manager) DefaultAttachmentOptions() AttachmentOptions { return m.defaultQueueOpts }

// SubscribeExit registers fn to receive session/job exit notifications until
// the returned unsubscribe function is invoked.
func (m *Manager) SubscribeExit(fn func(ExitEvent)) func() {
	m.mu.Lock()
	id := m.nextSubID
	m.nextSubID++
	m.exitSubs[id] = fn
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.exitSubs, id)
		m.mu.Unlock()
	}
}

func (m *Manager) broadcastExit(ev ExitEvent) {
	m.mu.Lock()
	subs := make([]func(ExitEvent), 0, len(m.exitSubs))
	for _, fn := range m.exitSubs {
		subs = append(subs, fn)
	}
	m.mu.Unlock()
	for _, fn := range subs {
		fn(ev)
	}
}

// OpenSession creates a persistent PTY session, journals JobStarting ->
// JobRunning (or JobFailed on spawn error), and wires automatic JobExited
// journaling and exit notification.
func (m *Manager) OpenSession(ctx context.Context, opts OpenOptions) (*HostSession, error) {
	if opts.SessionID == "" {
		return nil, fmt.Errorf("%w: empty session_id", ErrInvalidParams)
	}
	if opts.OperationID == "" {
		opts.OperationID = "pty:" + opts.SessionID
	}
	if opts.FenceToken == 0 {
		opts.FenceToken = 1
	}
	if opts.LoadOptions.ExplicitPath == "" && m.loadOpts.ExplicitPath != "" {
		opts.LoadOptions = m.loadOpts
	}
	if opts.ConPTYDLL == "" && m.conptyDLL != "" {
		opts.ConPTYDLL = m.conptyDLL
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrSessionClosed
	}
	if _, inFlight := m.opening[opts.SessionID]; inFlight {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrSessionExists, opts.SessionID)
	}
	if existing, ok := m.sessions[opts.SessionID]; ok {
		if _, exited := existing.ExitCode(); !exited {
			m.mu.Unlock()
			return nil, fmt.Errorf("%w: %s", ErrSessionExists, opts.SessionID)
		}
		delete(m.sessions, opts.SessionID)
	}
	m.opening[opts.SessionID] = struct{}{}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.opening, opts.SessionID)
		m.mu.Unlock()
	}()

	now := time.Now().UTC()
	startRec := runner.JournalRecord{
		JobID:       opts.SessionID,
		OperationID: opts.OperationID,
		FenceToken:  opts.FenceToken,
		StartedAt:   now,
		State:       runner.JobStarting,
	}
	if err := m.journal.Append(ctx, startRec); err != nil {
		return nil, err
	}

	onExit := func(sessionID string, id runner.ProcessIdentity, code int) {
		exitCode := code
		exitRec := runner.JournalRecord{
			JobID:            sessionID,
			OperationID:      opts.OperationID,
			FenceToken:       opts.FenceToken,
			PID:              id.PID,
			ProcessStartTime: id.StartTime,
			StartedAt:        now,
			ExitCode:         &exitCode,
			State:            runner.JobExited,
		}
		// ErrJobFinished is expected if CancelJob already wrote JobCancelled.
		if err := m.journal.Append(context.Background(), exitRec); err == nil {
			m.broadcastExit(ExitEvent{
				SessionID: sessionID,
				JobID:     sessionID,
				State:     runner.JobExited,
				ExitCode:  &exitCode,
			})
		}
	}

	hs, err := newHostSession(ctx, opts, m.inspector, onExit)
	if err != nil {
		failRec := startRec
		failRec.State = runner.JobFailed
		_ = m.journal.Append(context.Background(), failRec)
		return nil, err
	}

	id := hs.Identity()
	runRec := runner.JournalRecord{
		JobID:            opts.SessionID,
		OperationID:      opts.OperationID,
		FenceToken:       opts.FenceToken,
		PID:              id.PID,
		ProcessStartTime: id.StartTime,
		StartedAt:        now,
		State:            runner.JobRunning,
	}
	if err := m.journal.Append(ctx, runRec); err != nil && !errors.Is(err, runner.ErrJobFinished) {
		_ = hs.Cancel()
		return nil, err
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		_ = hs.Cancel()
		return nil, ErrSessionClosed
	}
	if existing, ok := m.sessions[opts.SessionID]; ok {
		if _, exited := existing.ExitCode(); !exited {
			m.mu.Unlock()
			_ = hs.Cancel()
			return nil, fmt.Errorf("%w: %s", ErrSessionExists, opts.SessionID)
		}
	}
	m.sessions[opts.SessionID] = hs
	m.mu.Unlock()
	return hs, nil
}

// GetSession returns the HostSession registered under sessionID.
func (m *Manager) GetSession(sessionID string) (*HostSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	hs, ok := m.sessions[sessionID]
	return hs, ok
}

// JobStatus returns the latest journaled record for jobID.
func (m *Manager) JobStatus(ctx context.Context, jobID string) (runner.JournalRecord, error) {
	if jobID == "" {
		return runner.JournalRecord{}, fmt.Errorf("%w: empty job_id", ErrInvalidParams)
	}
	return m.journal.Get(ctx, jobID)
}

// CancelJob enforces monotonic fencing via the journal BEFORE killing only
// jobID's own process group / Windows Job Object.
func (m *Manager) CancelJob(ctx context.Context, jobID string, fenceToken uint64) (runner.JournalRecord, error) {
	if jobID == "" {
		return runner.JournalRecord{}, fmt.Errorf("%w: empty job_id", ErrInvalidParams)
	}
	prev, err := m.journal.Get(ctx, jobID)
	if err != nil {
		return runner.JournalRecord{}, err
	}
	if fenceToken < prev.FenceToken {
		return runner.JournalRecord{}, fmt.Errorf(
			"%w: job %q fence %d < %d",
			runner.ErrStaleFence, jobID, fenceToken, prev.FenceToken,
		)
	}
	if prev.State.Terminal() {
		return prev, nil
	}

	cancelRec := runner.JournalRecord{
		JobID:            prev.JobID,
		OperationID:      prev.OperationID,
		FenceToken:       fenceToken,
		PID:              prev.PID,
		ProcessStartTime: prev.ProcessStartTime,
		StartedAt:        prev.StartedAt,
		State:            runner.JobCancelled,
	}
	if err := m.journal.Append(ctx, cancelRec); err != nil {
		if errors.Is(err, runner.ErrJobFinished) {
			return m.journal.Get(ctx, jobID)
		}
		return runner.JournalRecord{}, err
	}

	m.mu.Lock()
	hs := m.sessions[jobID]
	delete(m.sessions, jobID)
	m.mu.Unlock()

	if hs != nil {
		_ = hs.Cancel()
	}
	m.broadcastExit(ExitEvent{
		SessionID: jobID,
		JobID:     jobID,
		State:     runner.JobCancelled,
	})
	return cancelRec, nil
}

// Close closes every active HostSession owned by the Manager.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	sessions := make([]*HostSession, 0, len(m.sessions))
	for _, hs := range m.sessions {
		sessions = append(sessions, hs)
	}
	m.sessions = make(map[string]*HostSession)
	m.mu.Unlock()

	var firstErr error
	for _, hs := range sessions {
		if err := hs.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
