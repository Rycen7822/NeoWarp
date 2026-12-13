package workspace

import (
	"sync"

	mygoterm "github.com/egoist/mygo/plugins/terminal"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/session"
)

// TerminalSession implements terminal.SessionHandle on top of a native MyGo
// plugins/terminal instance and an optional foreground OS ProcessJob.
// Hiding a session immediately calls Terminal.DetachView() so background tabs
// never wake windows or hold native view encoders; closing calls Close() and
// reaps the foreground ProcessJob.
type TerminalSession struct {
	id   string
	spec terminal.SessionLaunchSpec
	term *mygoterm.Terminal
	job  *session.ProcessJob

	mu           sync.Mutex
	scrollbackMu sync.Mutex
	visible      bool
	focused      bool
	closed       bool
}

var _ terminal.SessionHandle = (*TerminalSession)(nil)

// NewTerminalSession wraps a constructed MyGo terminal and optional ProcessJob.
func NewTerminalSession(
	id string,
	spec terminal.SessionLaunchSpec,
	term *mygoterm.Terminal,
	job *session.ProcessJob,
) *TerminalSession {
	return &TerminalSession{
		id:   id,
		spec: spec,
		term: term,
		job:  job,
	}
}

// ID returns the session identifier.
func (s *TerminalSession) ID() string { return s.id }

// Spec returns the launch specification used to create this session.
func (s *TerminalSession) Spec() terminal.SessionLaunchSpec { return s.spec }

// Terminal returns the underlying native MyGo Terminal.
func (s *TerminalSession) Terminal() *mygoterm.Terminal { return s.term }

// Job returns the foreground ProcessJob owning this session's child tree, or
// nil when attached to a custom/runner transport.
func (s *TerminalSession) Job() *session.ProcessJob { return s.job }

// Diagnostics returns live queue, scrollback, view cache, and native FFI handle
// reference counts from the underlying MyGo Terminal.
func (s *TerminalSession) Diagnostics() mygoterm.Diagnostics {
	if s.term == nil {
		return mygoterm.Diagnostics{Closed: true}
	}
	return s.term.Diagnostics()
}

// SetScrollbackLimit updates the underlying terminal's scrollback cap in bytes.
func (s *TerminalSession) SetScrollbackLimit(bytes int) {
	s.SyncScrollback(func() int { return bytes })
}

// SyncScrollback serializes scrollback cap updates and clears native scrollback
// when the authoritative budget resolver reports zero bytes reserved.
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

// SetVisible updates visibility. Transitioning to hidden immediately calls
// Terminal.DetachView() so background tabs unbind redraw callbacks and release
// view encoders/caches synchronously.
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

// SetFocused records whether this pane currently holds focus.
func (s *TerminalSession) SetFocused(focused bool) {
	s.mu.Lock()
	s.focused = focused
	s.mu.Unlock()
}

// Visible reports whether the session is currently visible.
func (s *TerminalSession) Visible() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visible
}

// Focused reports whether the session is currently focused.
func (s *TerminalSession) Focused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.focused
}

// Closed reports whether Close has been called.
func (s *TerminalSession) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Resize updates the underlying terminal dimensions in cells.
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

// Close detaches any mounted view, closes the MyGo Terminal (releasing all
// libghostty-vt FFI handles deterministically), and closes the foreground
// ProcessJob to reap child process trees. Safe to call multiple times.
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
