package workspace

import (
	"sync"

	mygoterm "github.com/egoist/mygo/plugins/terminal"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

// TerminalSession wraps a native MyGo Terminal and optional foreground procutil.Job.
// Hiding calls DetachView synchronously; closing releases FFI handles and reaps the job.
type TerminalSession struct {
	id   string
	spec terminal.SessionLaunchSpec
	term *mygoterm.Terminal
	job  *procutil.Job

	mu           sync.Mutex
	scrollbackMu sync.Mutex
	visible      bool
	focused      bool
	closed       bool
}

var _ terminal.SessionHandle = (*TerminalSession)(nil)

func NewTerminalSession(
	id string,
	spec terminal.SessionLaunchSpec,
	term *mygoterm.Terminal,
	job *procutil.Job,
) *TerminalSession {
	return &TerminalSession{
		id:   id,
		spec: spec,
		term: term,
		job:  job,
	}
}

func (s *TerminalSession) ID() string { return s.id }

func (s *TerminalSession) Spec() terminal.SessionLaunchSpec { return s.spec }

func (s *TerminalSession) Terminal() *mygoterm.Terminal { return s.term }

// Job returns the foreground procutil.Job owning child processes, or nil for external transports.
func (s *TerminalSession) Job() *procutil.Job { return s.job }

func (s *TerminalSession) Diagnostics() mygoterm.Diagnostics {
	if s.term == nil {
		return mygoterm.Diagnostics{Closed: true}
	}
	return s.term.Diagnostics()
}

func (s *TerminalSession) SetScrollbackLimit(bytes int) {
	s.SyncScrollback(func() int { return bytes })
}

// SyncScrollback serializes scrollback cap updates and clears native scrollback when limit is 0.
func (s *TerminalSession) SyncScrollback(resolve func() int) {
	s.scrollbackMu.Lock()
	defer s.scrollbackMu.Unlock()
	s.mu.Lock()
	closed := s.closed
	term := s.term
	s.mu.Unlock()
	if closed || term == nil {
		return
	}
	limit := resolve()
	if limit < 0 {
		limit = 0
	}
	term.SetScrollbackLimit(limit)
	if limit == 0 {
		term.ClearScrollback()
	}
}

// SetVisible updates visibility, calling Terminal.DetachView synchronously when hidden.
func (s *TerminalSession) SetVisible(visible bool) {
	s.mu.Lock()
	s.visible = visible
	closed := s.closed
	term := s.term
	s.mu.Unlock()

	if !visible && !closed && term != nil {
		term.DetachView()
	}
}

func (s *TerminalSession) SetFocused(focused bool) {
	s.mu.Lock()
	s.focused = focused
	s.mu.Unlock()
}

func (s *TerminalSession) Visible() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visible
}

func (s *TerminalSession) Focused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.focused
}

func (s *TerminalSession) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *TerminalSession) Resize(cols, rows int) error {
	s.mu.Lock()
	closed := s.closed
	term := s.term
	s.mu.Unlock()
	if closed || term == nil {
		return mygoterm.ErrTerminalClosed
	}
	term.Resize(cols, rows)
	return nil
}

// Close detaches any view, closes the Terminal (releasing FFI handles), and reaps the foreground job.
// Safe to call multiple times.
func (s *TerminalSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.visible = false
	s.focused = false
	term := s.term
	job := s.job
	s.mu.Unlock()

	var termErr, jobErr error
	if term != nil {
		term.DetachView()
		termErr = term.Close()
	}
	if job != nil {
		jobErr = job.Close()
	}
	if termErr != nil {
		return termErr
	}
	return jobErr
}
