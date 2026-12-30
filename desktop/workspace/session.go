package workspace

import (
	"sync"
	"sync/atomic"
	"time"

	mygoterm "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/plugins/terminal/core"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ptyhost"
)

var terminalIdleCompressDelay = 30 * time.Second

type hostedPTYConn interface {
	Detach() error
	ActiveProcessCount() (uint32, error)
	CachedActiveProcessCount() uint32
	Resize(cols, rows int) error
	Clear(scrollbackOnly bool) error
	SetTheme(th core.Theme) error
	SetScrollbackLimit(bytes int) error
	Compress(minIdle time.Duration) error
	Dimensions() (cols, rows, cellW, cellH int)
	HostRef() ptyhost.HostRef
	Alive() bool
}

type sessionOwnerRef struct {
	ptr atomic.Pointer[Workspace]
}

// TerminalSession wraps a native MyGo Terminal and optional foreground procutil.Job.
// Hiding calls DetachView synchronously; closing releases FFI handles and reaps the job.
type TerminalSession struct {
	id     string
	spec   terminal.SessionLaunchSpec
	term   *mygoterm.Terminal
	job    *procutil.Job
	hosted hostedPTYConn
	owner  *sessionOwnerRef

	mu            sync.Mutex
	scrollbackMu  sync.Mutex
	visible       bool
	focused       bool
	closed        bool
	compressTimer *time.Timer
	compressGen   uint64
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

func NewHostedTerminalSession(
	id string,
	spec terminal.SessionLaunchSpec,
	term *mygoterm.Terminal,
	hosted hostedPTYConn,
) *TerminalSession {
	return &TerminalSession{
		id:     id,
		spec:   spec,
		term:   term,
		hosted: hosted,
	}
}

func (s *TerminalSession) ID() string { return s.id }

func (s *TerminalSession) setOwner(w *Workspace) {
	if s == nil || s.owner == nil {
		return
	}
	s.owner.ptr.Store(w)
}

func (s *TerminalSession) Spec() terminal.SessionLaunchSpec { return s.spec }

func (s *TerminalSession) Terminal() *mygoterm.Terminal { return s.term }

// Job returns the foreground procutil.Job owning child processes, or nil for external transports.
func (s *TerminalSession) Job() *procutil.Job { return s.job }

func (s *TerminalSession) HostRef() (ptyhost.HostRef, bool) {
	if s == nil {
		return ptyhost.HostRef{}, false
	}
	s.mu.Lock()
	hosted := s.hosted
	closed := s.closed
	s.mu.Unlock()
	if closed || hosted == nil {
		return ptyhost.HostRef{}, false
	}
	ref := hosted.HostRef()
	if ref.SessionID == "" || ref.Endpoint.Address == "" {
		return ptyhost.HostRef{}, false
	}
	return ref, true
}

func (s *TerminalSession) SurvivesHotSwap() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	closed := s.closed
	hosted := s.hosted
	s.mu.Unlock()
	if closed || hosted == nil {
		return false
	}
	ref := hosted.HostRef()
	return ref.SessionID != "" && ref.Endpoint.Address != "" &&
		ref.ProtocolVersion == ptyhost.ProtocolVersion && hosted.Alive()
}

func (s *TerminalSession) ActiveProcessCount() (uint32, error) {
	if s == nil {
		return 0, nil
	}
	s.mu.Lock()
	closed := s.closed
	job := s.job
	hosted := s.hosted
	s.mu.Unlock()
	if closed {
		return 0, nil
	}
	if job != nil {
		return job.ActiveProcessCount()
	}
	if hosted != nil {
		return hosted.ActiveProcessCount()
	}
	return 0, nil
}

func (s *TerminalSession) ActiveProcessCountNonBlocking() uint32 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	closed := s.closed
	job := s.job
	hosted := s.hosted
	s.mu.Unlock()
	if closed {
		return 0
	}
	if job != nil {
		cnt, _ := job.ActiveProcessCount()
		return cnt
	}
	if hosted != nil {
		return hosted.CachedActiveProcessCount()
	}
	return 0
}

func (s *TerminalSession) Dimensions() (cols, rows, cellW, cellH int) {
	if s == nil {
		return 0, 0, 0, 0
	}
	s.mu.Lock()
	closed := s.closed
	term := s.term
	hosted := s.hosted
	s.mu.Unlock()
	if closed {
		return 0, 0, 0, 0
	}
	if hosted != nil {
		cols, rows, cellW, cellH = hosted.Dimensions()
	}
	if (cols <= 0 || rows <= 0) && term != nil {
		cols, rows = term.Size()
	}
	return cols, rows, cellW, cellH
}

func (s *TerminalSession) ClearScreen() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	closed := s.closed
	term := s.term
	hosted := s.hosted
	s.mu.Unlock()
	if closed || term == nil {
		return false
	}
	if hosted != nil {
		if term.AltScreen() {
			return false
		}
		go func() {
			if err := hosted.Clear(false); err != nil {
				term.ClearScreen()
				term.ClearScrollback()
			}
		}()
		return true
	}
	ok := term.ClearScreen()
	term.ClearScrollback()
	return ok
}

func (s *TerminalSession) ClearScrollback() {
	if s == nil {
		return
	}
	s.mu.Lock()
	closed := s.closed
	term := s.term
	hosted := s.hosted
	s.mu.Unlock()
	if closed || term == nil {
		return
	}
	if hosted != nil {
		go func() {
			if err := hosted.Clear(true); err != nil {
				term.ClearScrollback()
			}
		}()
		return
	}
	term.ClearScrollback()
}

func (s *TerminalSession) SetTheme(th core.Theme) {
	if s == nil {
		return
	}
	s.mu.Lock()
	closed := s.closed
	hosted := s.hosted
	s.mu.Unlock()
	if closed || hosted == nil {
		return
	}
	go func() { _ = hosted.SetTheme(th) }()
}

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
	hosted := s.hosted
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
	if hosted != nil {
		go func() { _ = hosted.SetScrollbackLimit(limit) }()
	}
}

// SetVisible updates visibility, calling Terminal.DetachView synchronously when hidden
// and arming idle scrollback compression after terminalIdleCompressDelay.
func (s *TerminalSession) SetVisible(visible bool) {
	s.mu.Lock()
	s.visible = visible
	closed := s.closed
	term := s.term
	if visible || closed {
		s.stopIdleCompressLocked()
	} else {
		s.armIdleCompressLocked(terminalIdleCompressDelay)
	}
	s.mu.Unlock()

	if !visible && !closed && term != nil {
		term.DetachView()
	}
}

func (s *TerminalSession) stopIdleCompressLocked() {
	s.compressGen++
	if s.compressTimer != nil {
		s.compressTimer.Stop()
		s.compressTimer = nil
	}
}

func (s *TerminalSession) armIdleCompressLocked(delay time.Duration) {
	if delay <= 0 {
		return
	}
	s.stopIdleCompressLocked()
	gen := s.compressGen
	s.compressTimer = time.AfterFunc(delay, func() {
		s.runIdleCompress(gen)
	})
}

func (s *TerminalSession) runIdleCompress(gen uint64) {
	delay := terminalIdleCompressDelay
	s.mu.Lock()
	if s.closed || s.visible || s.compressGen != gen {
		s.mu.Unlock()
		return
	}
	s.compressTimer = nil
	term := s.term
	hosted := s.hosted
	if term != nil {
		if last := term.LastOutputAt(); !last.IsZero() {
			if rem := delay - time.Since(last); rem > 0 {
				s.armIdleCompressLocked(rem)
				s.mu.Unlock()
				return
			}
		}
	}
	s.mu.Unlock()

	if term != nil {
		term.Compress()
	}
	if hosted != nil {
		_ = hosted.Compress(delay)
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
	hosted := s.hosted
	s.mu.Unlock()
	if closed || term == nil {
		return mygoterm.ErrTerminalClosed
	}
	if hosted != nil {
		return hosted.Resize(cols, rows)
	}
	term.Resize(cols, rows)
	return nil
}

func (s *TerminalSession) Detach() error {
	return s.closeWithMode(true)
}

// Close detaches any view, closes the Terminal (releasing FFI handles), and reaps the foreground job.
// Safe to call multiple times.
func (s *TerminalSession) Close() error {
	return s.closeWithMode(false)
}

func (s *TerminalSession) closeWithMode(detach bool) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.visible = false
	s.focused = false
	s.stopIdleCompressLocked()
	term := s.term
	job := s.job
	hosted := s.hosted
	s.mu.Unlock()

	var detachErr, termErr, jobErr error
	if detach && hosted != nil {
		detachErr = hosted.Detach()
	}
	if term != nil {
		term.DetachView()
		termErr = term.Close()
	}
	if job != nil {
		jobErr = job.Close()
	}
	if detachErr != nil {
		return detachErr
	}
	if termErr != nil {
		return termErr
	}
	return jobErr
}
