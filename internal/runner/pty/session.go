package pty

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/internal/runner/journal"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
	"github.com/egoist/mygo/plugins/terminal/core"
)

// OpenOptions configures a persistent HostSession.
type OpenOptions struct {
	SessionID     string
	OperationID   string
	FenceToken    uint64
	Argv          []string
	Cwd           string
	Env           []string
	Cols          uint16
	Rows          uint16
	Scrollback    int
	ImageLimit    int64
	Theme         *core.Theme
	ConPTYDLL     string
	LoadOptions   core.LoadOptions
	Offline       bool
	Conn          io.ReadWriteCloser
	NoExitMessage bool
	OnExit        func(sessionID string, code int)
}

// SessionStats exposes diagnostic counters for a persistent HostSession.
type SessionStats struct {
	SessionID          string
	Identity           runner.ProcessIdentity
	ActiveClients      int
	ActiveMirrors      int
	FramesEmitted      uint64
	FullRestarts       uint64
	ResizeBarriers     uint64
	SlowConsumerResets uint64
	MirrorBytesEmitted uint64
	Dimensions         core.Dimensions
	Closed             bool
}

// HostSession hosts one isolated persistent PTY + headless VT state machine.
// When 0 clients are attached, zero core.Mirrors exist and zero Mirror frames
// are generated or polled.
type HostSession struct {
	id         string
	core       *core.Session
	ptyConn    *ptyConn
	job        *SessionJob
	identity   runner.ProcessIdentity
	startedAt  time.Time
	fenceToken uint64
	opID       string

	epochSeq atomic.Uint64

	mu          sync.Mutex
	closed      bool
	exited      bool
	exitCode    int
	attachments map[*Attachment]struct{}
	done        chan struct{}
	doneOnce    sync.Once
}

func newHostSession(
	ctx context.Context,
	opts OpenOptions,
	inspector journal.ProcessInspector,
	onExit func(sessionID string, id runner.ProcessIdentity, code int),
) (*HostSession, error) {
	if opts.SessionID == "" || len(opts.SessionID) > runnerv1.MaxSessionIDBytes {
		return nil, fmt.Errorf("%w: invalid session_id length %d", ErrInvalidParams, len(opts.SessionID))
	}
	if err := core.Load(opts.LoadOptions); err != nil {
		return nil, err
	}

	cols := int(opts.Cols)
	rows := int(opts.Rows)
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	const cellW, cellH = 8, 16

	hs := &HostSession{
		id:          opts.SessionID,
		startedAt:   time.Now().UTC(),
		fenceToken:  opts.FenceToken,
		opID:        opts.OperationID,
		attachments: make(map[*Attachment]struct{}),
		done:        make(chan struct{}),
	}

	var conn io.ReadWriteCloser = opts.Conn
	if !opts.Offline && conn == nil {
		job, err := NewSessionJob()
		if err != nil {
			return nil, err
		}
		pc, err := startPTYConn(opts.Argv, opts.Cwd, opts.Env, cols, rows, cellW, cellH, opts.ConPTYDLL)
		if err != nil {
			_ = job.Close()
			return nil, err
		}
		pid := pc.Pid()
		if pid > 0 {
			// Assign the PTY child to this session's independent Job Object / PGID.
			// Ignore assignment error only if the short-lived process already exited.
			_ = job.AssignProcess(pid)
			hs.identity = resolveProcessIdentity(ctx, inspector, pid, hs.startedAt)
		}
		pc.startWatch()
		hs.ptyConn = pc
		hs.job = job
		conn = pc
	}

	// Capture immutable process identity before starting core.Session I/O loops
	// so fast-exiting children never race with newHostSession returning.
	identity := hs.identity

	coreSess, err := core.NewSession(core.SessionOptions{
		ID:            opts.SessionID,
		Conn:          conn,
		Offline:       opts.Offline,
		Cols:          cols,
		Rows:          rows,
		CellWidth:     cellW,
		CellHeight:    cellH,
		Scrollback:    opts.Scrollback,
		ImageLimit:    opts.ImageLimit,
		Theme:         opts.Theme,
		NoExitMessage: opts.NoExitMessage || opts.Offline,
		LoadOptions:   opts.LoadOptions,
		OnExit: func(coreCode int) {
			code := coreCode
			if hs.ptyConn != nil {
				select {
				case <-hs.ptyConn.Exited():
				case <-time.After(500 * time.Millisecond):
				}
				if realCode, ok := hs.ptyConn.ExitCode(); ok {
					code = realCode
				}
			}
			hs.markExited(code, func(sessionID string, exitCode int) {
				if onExit != nil {
					onExit(sessionID, identity, exitCode)
				}
				if opts.OnExit != nil {
					opts.OnExit(sessionID, exitCode)
				}
			})
		},
	})
	if err != nil {
		if hs.ptyConn != nil {
			_ = hs.ptyConn.Kill()
			_ = hs.ptyConn.Close()
		}
		if hs.job != nil {
			_ = hs.job.Close()
		}
		return nil, err
	}
	hs.core = coreSess
	return hs, nil
}

func (s *HostSession) markExited(code int, onExit func(string, int)) {
	s.doneOnce.Do(func() {
		s.mu.Lock()
		s.exited = true
		s.exitCode = code
		s.mu.Unlock()
		close(s.done)
		if onExit != nil {
			onExit(s.id, code)
		}
	})
}

func (s *HostSession) nextEpoch() uint64 {
	return s.epochSeq.Add(1)
}

// ID returns the session identifier.
func (s *HostSession) ID() string { return s.id }

// Identity returns the child process identity ({PID, StartTime}).
func (s *HostSession) Identity() runner.ProcessIdentity { return s.identity }

// Job returns the independent OS SessionJob owning this session's process tree
// (nil for offline/conn-backed sessions).
func (s *HostSession) Job() *SessionJob { return s.job }

// Done returns a channel closed once the session exits or closes.
func (s *HostSession) Done() <-chan struct{} { return s.done }

// ExitCode returns (code, true) once the session has exited.
func (s *HostSession) ExitCode() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode, s.exited
}

// Attach attaches a new client Mirror with a fresh strictly increasing epoch
// starting at Sequence 0 with Full=true.
func (s *HostSession) Attach(opts AttachmentOptions) (*Attachment, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrSessionClosed
	}
	m, err := s.core.NewMirror(core.MirrorOptions{})
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	epoch := s.nextEpoch()
	att := newAttachment(s, m, epoch, opts)
	s.attachments[att] = struct{}{}
	s.mu.Unlock()
	return att, nil
}

func (s *HostSession) detachAttachment(att *Attachment) {
	s.mu.Lock()
	delete(s.attachments, att)
	s.mu.Unlock()
}

// Resize updates the VT and PTY dimensions and synchronously pumps all attached
// Mirror streams so the new dimensions serialize strictly ahead of any later
// frames on each client's single ordered session channel.
func (s *HostSession) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return fmt.Errorf("%w: resize dimensions %dx%d must be > 0", ErrInvalidParams, cols, rows)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	s.mu.Unlock()

	if err := s.core.Resize(int(cols), int(rows)); err != nil {
		return err
	}
	s.pumpAllAttachments()
	return nil
}

func (s *HostSession) pumpAllAttachments() {
	s.mu.Lock()
	list := make([]*Attachment, 0, len(s.attachments))
	for att := range s.attachments {
		list = append(list, att)
	}
	s.mu.Unlock()
	for _, att := range list {
		att.Pump()
	}
}

// WriteInput delivers input bytes to the PTY, giving single Ctrl-C (0x03)
// priority ahead of queued bulk paste payloads.
func (s *HostSession) WriteInput(ctx context.Context, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return ErrSessionClosed
	}
	if len(data) == 1 && data[0] == 0x03 {
		return s.core.SendPriority(data)
	}
	return s.core.SendContext(ctx, data)
}

// Feed injects bytes directly into the headless VT state machine (for offline
// replay and deterministic tests).
func (s *HostSession) Feed(data []byte) {
	s.core.Feed(data)
}

// Text returns the authoritative plain text of the VT scrollback and screen.
func (s *HostSession) Text() string { return s.core.Text() }

// Dimensions returns the authoritative VT dimensions.
func (s *HostSession) Dimensions() core.Dimensions { return s.core.Dimensions() }

// Stats returns live Mirror, handle, and client attachment counts.
func (s *HostSession) Stats() SessionStats {
	s.mu.Lock()
	clients := len(s.attachments)
	closed := s.closed
	s.mu.Unlock()

	cs := s.core.Stats()
	return SessionStats{
		SessionID:          s.id,
		Identity:           s.identity,
		ActiveClients:      clients,
		ActiveMirrors:      cs.ActiveMirrors,
		FramesEmitted:      cs.FramesEmitted,
		FullRestarts:       cs.FullRestarts,
		ResizeBarriers:     cs.ResizeBarriers,
		SlowConsumerResets: cs.SlowConsumerResets,
		MirrorBytesEmitted: cs.MirrorBytesEmitted,
		Dimensions:         cs.Dimensions,
		Closed:             closed,
	}
}

// Cancel forcefully terminates only this session's OS process tree (Job Object
// or PGID) and closes the session.
func (s *HostSession) Cancel() error {
	if s.job != nil {
		_ = s.job.Terminate(1)
	}
	if s.ptyConn != nil {
		_ = s.ptyConn.Kill()
	}
	return s.Close()
}

// Close detaches all clients, shuts down the PTY/VT handles, and closes this
// session's independent Job Object. Safe to call repeatedly.
func (s *HostSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	list := make([]*Attachment, 0, len(s.attachments))
	for att := range s.attachments {
		list = append(list, att)
	}
	s.mu.Unlock()

	for _, att := range list {
		att.Close()
	}
	coreErr := s.core.Close()
	if s.ptyConn != nil {
		_ = s.ptyConn.Close()
	}
	if s.job != nil {
		_ = s.job.Close()
	}
	s.markExited(-1, nil)
	return coreErr
}

// resolveProcessIdentity queries the OS for the spawned child's exact
// ProcessIdentity (preserving exact OS StartTime for live PID-reuse checks).
// If a short-lived child exits before the OS query completes, it falls back
// deterministically to the spawn timestamp so recorded JobRunning/JobExited
// entries never lose ProcessStartTime.
func resolveProcessIdentity(
	ctx context.Context,
	inspector journal.ProcessInspector,
	pid int,
	startedAt time.Time,
) runner.ProcessIdentity {
	if pid <= 0 {
		return runner.ProcessIdentity{}
	}
	if inspector == nil {
		inspector = journal.OSProcessInspector()
	}
	if id, alive, err := inspector.Lookup(ctx, pid); err == nil && alive && id.PID == pid && id.StartTime != 0 {
		return id
	}
	return runner.ProcessIdentity{
		PID:       pid,
		StartTime: fallbackProcessStartTime(startedAt),
	}
}

func fallbackProcessStartTime(startedAt time.Time) uint64 {
	if ns := startedAt.UnixNano(); ns > 0 {
		return uint64(ns)
	}
	if ns := time.Now().UTC().UnixNano(); ns > 0 {
		return uint64(ns)
	}
	return 1
}
