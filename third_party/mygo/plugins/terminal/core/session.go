package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal/internal/vt"
)

const (
	// DefaultScrollbackBytes is the initial 4 MiB scrollback budget (ADE §4.1).
	DefaultScrollbackBytes = 4 << 20
	// DefaultSyncHoldTimeout bounds mode 2026 synchronized output holds.
	DefaultSyncHoldTimeout = time.Second
)

// SessionOptions configures a headless terminal Session.
type SessionOptions struct {
	// ID identifies the session in MirrorFrame envelopes.
	ID string
	// Command is the executable and arguments to run in a PTY. Empty uses the
	// platform default shell unless Conn or Offline is set.
	Command []string
	// Dir is the working directory for Command (defaults to user home dir).
	Dir string
	// Env adds or overrides "KEY=value" entries for Command.
	Env []string
	// Conn attaches the session to an external stream instead of spawning a PTY.
	Conn io.ReadWriteCloser
	// Offline runs an in-memory VT session without spawning a PTY or reading
	// Conn; useful for replay, Mirror clients, and headless tests.
	Offline bool
	// ConPTYDLL selects an explicit Windows ConPTY DLL path (or "kernel32.dll").
	ConPTYDLL string
	// Cols, Rows, CellWidth, CellHeight set initial terminal dimensions
	// (default 80x24, 8x16 px).
	Cols, Rows            int
	CellWidth, CellHeight int
	// Scrollback sets the scrollback byte limit (0 -> DefaultScrollbackBytes
	// 4 MiB; negative disables scrollback).
	Scrollback int
	// ImageLimit sets the Kitty graphics byte limit (<= 0 disables images by
	// default per ADE §4.1).
	ImageLimit int64
	// Theme applies default colors for OSC 4/10/11/12 and color-scheme queries.
	Theme *Theme
	// Cursor and NoBlink set default cursor appearance.
	Cursor  CursorStyle
	NoBlink bool
	// NoExitMessage omits writing "[Process exited]" into the VT screen on exit.
	NoExitMessage bool
	// NoClipboardWrite ignores program OSC 52 clipboard writes.
	NoClipboardWrite bool
	// MaxInputBytes caps queued normal input (0 -> DefaultMaxInputBytes 1 MiB).
	MaxInputBytes int
	// MaxQueryBytes caps queued VT protocol replies (0 -> DefaultMaxQueryBytes).
	MaxQueryBytes int
	// PasteChunkBytes sets the chunk size for SendContext (0 -> 16 KiB).
	PasteChunkBytes int
	// SyncHoldTimeout overrides the 1s mode 2026 synchronized-output hold cap.
	SyncHoldTimeout time.Duration
	// LoadOptions configures libghostty-vt discovery if Load was not called yet.
	LoadOptions LoadOptions

	OnTitle         func(title string)
	OnDir           func(dir string)
	OnExit          func(code int)
	OnBell          func()
	OnNotify        func(title, body string)
	OnProtocolFlood func(err error)
}

type sessionEvents struct {
	title   bool
	pwd     bool
	bells   int
	notify  [][2]string
	flooded []error
}

// Session owns a headless VT emulator, optional PTY/Conn transport, bounded
// priority/query input queues, and zero or more event-driven Mirrors.
type Session struct {
	id              string
	opts            SessionOptions
	in              *inputQueue
	scrollbackLimit int
	imageLimit      int64
	syncHoldTimeout time.Duration

	mu          sync.Mutex
	vt          *VT
	dims        Dimensions
	theme       *Theme
	closed      bool
	dirtyGen    uint64
	osc133Gen   uint64
	held        bool
	heldSince   time.Time
	holdTimer   *time.Timer
	mirrors     []*Mirror
	clipForward []bool
	events      sessionEvents
	fg          int
	win32Input  win32InputTracker

	src     io.ReadWriteCloser
	proc    *PTY
	srcOnce sync.Once
	srcErr  error

	done     chan struct{}
	doneOnce sync.Once
	code     atomic.Int64

	framesEmitted      atomic.Uint64
	fullRestarts       atomic.Uint64
	resizeBarriers     atomic.Uint64
	slowConsumerResets atomic.Uint64
	mirrorBytesEmitted atomic.Uint64
	lastOutputNano     atomic.Int64
}

// NewSession starts a headless terminal session. Returns an actionable error
// if libghostty-vt is missing or cannot be loaded.
func NewSession(opts SessionOptions) (*Session, error) {
	if err := Load(opts.LoadOptions); err != nil {
		return nil, err
	}
	dims := Dimensions{
		Cols:       max(opts.Cols, 1),
		Rows:       max(opts.Rows, 1),
		CellWidth:  opts.CellWidth,
		CellHeight: opts.CellHeight,
	}
	if opts.Cols <= 0 {
		dims.Cols = 80
	}
	if opts.Rows <= 0 {
		dims.Rows = 24
	}
	if dims.CellWidth <= 0 {
		dims.CellWidth = 8
	}
	if dims.CellHeight <= 0 {
		dims.CellHeight = 16
	}
	sbLimit := opts.Scrollback
	switch {
	case opts.Scrollback < 0:
		sbLimit = 0
	case opts.Scrollback == 0:
		sbLimit = DefaultScrollbackBytes
	}
	imgLimit := max(opts.ImageLimit, 0)
	holdTimeout := opts.SyncHoldTimeout
	if holdTimeout <= 0 {
		holdTimeout = DefaultSyncHoldTimeout
	}

	s := &Session{
		id:              opts.ID,
		opts:            opts,
		in:              newInputQueue(opts.MaxInputBytes, opts.MaxQueryBytes, opts.PasteChunkBytes),
		scrollbackLimit: sbLimit,
		imageLimit:      imgLimit,
		syncHoldTimeout: holdTimeout,
		dims:            dims,
		theme:           opts.Theme,
		done:            make(chan struct{}),
	}

	v, err := NewVT(dims.Cols, dims.Rows, VTCallbacks{
		WritePTY: func(p []byte) {
			if err := s.in.pushQuery(p); err != nil && !errors.Is(err, ErrInputClosed) {
				s.events.flooded = append(s.events.flooded, err)
			}
		},
		Bell:         func() { s.events.bells++ },
		TitleChanged: func() { s.events.title = true },
		PwdChanged:   func() { s.events.pwd = true },
		RenderHold:   s.onRenderHoldLocked,
		Clipboard: func(text string, primary bool) bool {
			if primary || s.opts.NoClipboardWrite {
				return false
			}
			for _, m := range s.mirrors {
				if len(m.clipOut) < 64 {
					m.clipOut = append(m.clipOut, text)
				}
			}
			s.dirtyGen++
			return true
		},
		Size: func() (int, int, int, int) {
			return s.dims.Cols, s.dims.Rows, s.dims.CellWidth, s.dims.CellHeight
		},
		Dark: func() bool { return s.theme.Dark() },
		Notify: func(title, body string) {
			s.events.notify = append(s.events.notify, [2]string{title, body})
		},
	})
	if err != nil {
		return nil, err
	}

	v.SetTerminfoName("xterm-256color")
	v.SetImageLimit(uint64(imgLimit))
	v.raw.SetModeDefault(vt.ModeGraphemes, true)
	v.SetScrollback(sbLimit)
	v.SetDefaultCursor(opts.Cursor, !opts.NoBlink)
	if runtime.GOOS == "windows" {
		v.SetResizePullBack(false)
	}
	if opts.Theme != nil {
		v.SetTheme(opts.Theme)
	}
	s.vt = v

	switch {
	case opts.Offline:
		// Pure headless VT session; no child process or I/O loops.
	case opts.Conn != nil:
		s.src = opts.Conn
		go s.readLoop()
		go s.in.run(s.src)
	default:
		path, args, err := resolveCommand(opts.Command)
		if err != nil {
			v.Free()
			return nil, err
		}
		dir := opts.Dir
		if dir == "" {
			dir, _ = os.UserHomeDir()
		}
		proc, err := StartPTY(PTYOptions{
			Path:      path,
			Args:      args,
			Dir:       dir,
			Env:       buildEnvironment(opts.Env),
			Cols:      dims.Cols,
			Rows:      dims.Rows,
			Width:     dims.Cols * dims.CellWidth,
			Height:    dims.Rows * dims.CellHeight,
			ConPTYDLL: opts.ConPTYDLL,
		})
		if err != nil {
			v.Free()
			return nil, err
		}
		s.proc = proc
		s.src = proc
		go s.watchProcess(proc)
		go s.readLoop()
		go s.in.run(s.src)
	}

	liveHandles.sessions.Add(1)
	return s, nil
}

// ID returns the session identifier carried by MirrorFrame envelopes.
func (s *Session) ID() string { return s.id }

// Done returns a channel closed once the process or Conn exits (or Session closes).
func (s *Session) Done() <-chan struct{} { return s.done }

// ExitCode returns the exited process code (or -1 on spawn/abort).
func (s *Session) ExitCode() int { return int(s.code.Load()) }

// PTYBackend returns the underlying PTY backend identifier, or "conn"/"offline".
func (s *Session) PTYBackend() string {
	if s.proc != nil {
		return s.proc.Backend()
	}
	if s.opts.Offline {
		return "offline"
	}
	if s.src != nil {
		return "conn"
	}
	return ""
}

// Send queues normal input bytes without blocking (respects MaxInputBytes).
func (s *Session) Send(data []byte) error {
	return s.in.pushNormal(data)
}

// SendContext sends large input/paste payloads in chunks with cancelable
// backpressure. Never holds Session locks while waiting.
func (s *Session) SendContext(ctx context.Context, data []byte) error {
	return s.in.pushChunked(ctx, data)
}

// SendPriority enqueues high-priority interactive control bytes (such as Ctrl-C)
// ahead of queued normal/bulk paste payloads.
func (s *Session) SendPriority(data []byte) error {
	return s.in.pushPriority(data)
}

// CancelPendingInput drops queued normal/bulk input and cancels waiting
// SendContext callers immediately, returning dropped bytes.
func (s *Session) CancelPendingInput() int {
	return s.in.cancelNormal()
}

// Feed injects program output directly into the VT state machine, fires
// callbacks, and wakes attached Mirrors.
func (s *Session) Feed(data []byte) {
	if len(data) == 0 {
		return
	}
	s.mu.Lock()
	var ev sessionEvents
	var title, pwd string
	var mirrors []*Mirror
	if s.vt != nil && s.vt.raw != nil && !s.closed {
		s.resetLeftModesLocked()
		s.win32Input.track(data)
		if bytes.Contains(data, []byte("]133;")) {
			s.osc133Gen++
		}
		s.vt.Write(data)
		s.dirtyGen++
		s.lastOutputNano.Store(time.Now().UnixNano())
		ev, s.events = s.events, sessionEvents{}
		if ev.title {
			title = s.vt.Title()
		}
		if ev.pwd {
			pwd = fileURLPath(s.vt.Pwd())
		}
		if !s.held && len(s.mirrors) > 0 {
			mirrors = slices.Clone(s.mirrors)
		}
	}
	s.mu.Unlock()

	s.fireEvents(ev, title, pwd)
	notifyMirrors(mirrors)
}

// Resize updates the VT and underlying PTY/Conn grid dimensions in cells and
// notifies attached Mirrors so they emit an ordered resize barrier.
func (s *Session) Resize(cols, rows int) error {
	s.mu.Lock()
	cw, ch := s.dims.CellWidth, s.dims.CellHeight
	s.mu.Unlock()
	return s.ResizePixels(cols, rows, cw, ch)
}

// ResizePixels updates grid cell dimensions and cell pixel dimensions.
func (s *Session) ResizePixels(cols, rows, cellWidth, cellHeight int) error {
	s.mu.Lock()
	if s.closed || s.vt == nil || s.vt.raw == nil {
		s.mu.Unlock()
		return ErrPTYClosed
	}
	if cellWidth <= 0 || cellHeight <= 0 {
		cellWidth, cellHeight = s.dims.CellWidth, s.dims.CellHeight
	}
	next := Dimensions{
		Cols:       max(cols, 1),
		Rows:       max(rows, 1),
		CellWidth:  cellWidth,
		CellHeight: cellHeight,
	}
	if next == s.dims {
		s.mu.Unlock()
		return nil
	}
	s.dims = next
	if err := s.vt.Resize(next.Cols, next.Rows, next.CellWidth, next.CellHeight); err != nil {
		s.mu.Unlock()
		return err
	}
	s.dirtyGen++
	proc := s.proc
	src := s.src
	mirrors := slices.Clone(s.mirrors)
	s.mu.Unlock()

	var err error
	switch {
	case proc != nil:
		err = proc.Resize(next.Cols, next.Rows, next.Cols*next.CellWidth, next.Rows*next.CellHeight)
	case src != nil:
		switch c := src.(type) {
		case interface {
			ResizePixels(cols, rows, cellWidth, cellHeight int) error
		}:
			err = c.ResizePixels(next.Cols, next.Rows, next.CellWidth, next.CellHeight)
		case interface{ Resize(cols, rows int) error }:
			err = c.Resize(next.Cols, next.Rows)
		}
	}
	notifyMirrors(mirrors)
	return err
}

// Dimensions returns the current terminal cell and pixel cell dimensions.
func (s *Session) Dimensions() Dimensions {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dims
}

// Text returns the plain text of scrollback and screen.
func (s *Session) Text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vt == nil {
		return ""
	}
	return s.vt.Text()
}

// Snapshot returns full VT escape sequences capturing current terminal state.
func (s *Session) Snapshot() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vt == nil {
		return nil
	}
	return s.vt.Snapshot()
}

// Title returns the current OSC 0/2 window title.
func (s *Session) Title() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.vt == nil {
		return ""
	}
	return s.vt.Title()
}

// Dir returns the current OSC 7 working directory path.
func (s *Session) Dir() string {
	s.mu.Lock()
	pwd := ""
	if s.vt != nil {
		pwd = s.vt.Pwd()
	}
	s.mu.Unlock()
	return fileURLPath(pwd)
}

// AltScreen reports whether the alternate screen buffer is active.
func (s *Session) AltScreen() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.vt != nil && s.vt.AltScreen()
}

// UseTheme applies theme colors and notifies programs subscribed to mode 2031
// as well as attached Mirrors.
func (s *Session) UseTheme(th *Theme) {
	if th == nil {
		return
	}
	s.mu.Lock()
	if s.closed || s.vt == nil || s.vt.raw == nil {
		s.mu.Unlock()
		return
	}
	old := s.theme
	s.vt.SetTheme(th)
	if old != nil && old.Dark() != th.Dark() && s.vt.raw.Mode(vt.ModeColorScheme) {
		n := 2
		if th.Dark() {
			n = 1
		}
		_ = s.in.pushQuery([]byte(fmt.Sprintf("\x1b[?997;%dn", n)))
	}
	s.theme = th
	s.dirtyGen++
	mirrors := slices.Clone(s.mirrors)
	s.mu.Unlock()
	notifyMirrors(mirrors)
}

// ClearScreen clears scrollback and lines above the cursor row on the main
// screen, invoking official ConPTY ClearPseudoConsole when supported.
func (s *Session) ClearScreen() bool {
	s.mu.Lock()
	if s.closed || s.vt == nil || s.vt.raw == nil || s.vt.AltScreen() {
		s.mu.Unlock()
		return false
	}
	s.vt.raw.SetSelection(nil)
	s.vt.raw.ScrollToBottom()
	x, y := s.vt.Cursor()
	seq := "\x1b[3J"
	if y > 0 {
		seq += "\x1b[H\x1b[" + strconv.Itoa(y) + "M\x1b[1;" + strconv.Itoa(x+1) + "H"
	}
	s.vt.Write([]byte(seq))
	s.dirtyGen++
	proc := s.proc
	src := s.src
	mirrors := slices.Clone(s.mirrors)
	s.mu.Unlock()

	if proc != nil {
		_ = proc.ClearScreen()
	} else if cs, ok := src.(interface{ ClearScreen() error }); ok {
		_ = cs.ClearScreen()
	}
	notifyMirrors(mirrors)
	return true
}

// ClearScrollback clears the scrollback buffer while leaving the screen intact.
func (s *Session) ClearScrollback() {
	s.Feed([]byte("\x1b[3J"))
}

// SetScrollbackLimit updates the VT scrollback cap in bytes and notifies mirrors.
func (s *Session) SetScrollbackLimit(limit int) {
	if limit < 0 {
		limit = 0
	}
	s.mu.Lock()
	if s.closed || s.vt == nil || s.vt.raw == nil {
		s.mu.Unlock()
		return
	}
	s.scrollbackLimit = limit
	s.vt.SetScrollback(limit)
	if limit == 0 {
		s.vt.Write([]byte("\x1b[3J"))
	}
	s.dirtyGen++
	mirrors := slices.Clone(s.mirrors)
	s.mu.Unlock()
	notifyMirrors(mirrors)
}

// Win32InputMode reports whether DEC private mode 9001 (win32-input-mode) is active.
func (s *Session) Win32InputMode() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.win32Input.on
}

// LastOutputAt returns the wall clock time of the most recent Feed call (zero if none).
func (s *Session) LastOutputAt() time.Time {
	ns := s.lastOutputNano.Load()
	if ns == 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// Compress compresses idle scrollback pages in bounded lock-polite batches,
// yielding early if new output arrives or the session closes.
func (s *Session) Compress() bool {
	compressed := false
	for batch := 0; batch < 64; batch++ {
		s.mu.Lock()
		if s.closed || s.vt == nil || s.vt.raw == nil {
			s.mu.Unlock()
			return compressed
		}
		startGen := s.dirtyGen
		more := false
		for step := 0; step < 16; step++ {
			more = s.vt.Compress()
			compressed = true
			if !more {
				break
			}
		}
		mutated := s.dirtyGen != startGen
		s.mu.Unlock()
		if !more || mutated {
			return compressed
		}
	}
	return compressed
}

// NewMirror attaches a new independent event-driven Mirror to the Session.
func (s *Session) NewMirror(opts MirrorOptions) (*Mirror, error) {
	if !vt.Loaded() {
		return nil, ErrLibraryNotLoaded
	}
	s.mu.Lock()
	if s.closed || s.vt == nil {
		s.mu.Unlock()
		return nil, ErrPTYClosed
	}
	m := newMirror(s, opts)
	s.mirrors = append(s.mirrors, m)
	liveHandles.mirrors.Add(1)
	s.mu.Unlock()
	return m, nil
}

func (s *Session) detachMirror(m *Mirror) {
	s.mu.Lock()
	s.mirrors = slices.DeleteFunc(s.mirrors, func(o *Mirror) bool { return o == m })
	m.clipOut = nil
	s.mu.Unlock()
}

// Stats returns a point-in-time diagnostic snapshot of Session queues,
// scrollback, attached Mirrors, and live native handles.
func (s *Session) Stats() Diagnostics {
	qs := s.in.stats()
	s.mu.Lock()
	sbRows := 0
	if s.vt != nil {
		sbRows = s.vt.ScrollbackRows()
	}
	diag := Diagnostics{
		SessionID:           s.id,
		Closed:              s.closed,
		PTYBackend:          s.PTYBackend(),
		Dimensions:          s.dims,
		ScrollbackRows:      sbRows,
		ScrollbackLimit:     s.scrollbackLimit,
		ImageLimit:          s.imageLimit,
		InputQueuedBytes:    qs.InputQueuedBytes,
		InputQueuedItems:    qs.InputQueuedItems,
		InputHighWaterBytes: qs.InputHighWaterBytes,
		InputDroppedBytes:   qs.InputDroppedBytes,
		InputCanceledBytes:  qs.InputCanceledBytes,
		InputBackpressure:   qs.InputBackpressure,
		PrioritySentCount:   qs.PrioritySentCount,
		QueryQueuedBytes:    qs.QueryQueuedBytes,
		QueryQueuedItems:    qs.QueryQueuedItems,
		QueryHighWaterBytes: qs.QueryHighWaterBytes,
		QueryFloodDrops:     qs.QueryFloodDrops,
		ActiveMirrors:       len(s.mirrors),
		FramesEmitted:       s.framesEmitted.Load(),
		FullRestarts:        s.fullRestarts.Load(),
		ResizeBarriers:      s.resizeBarriers.Load(),
		SlowConsumerResets:  s.slowConsumerResets.Load(),
		MirrorBytesEmitted:  s.mirrorBytesEmitted.Load(),
		DirtyGen:            s.dirtyGen,
		SyncOutputHeld:      s.held,
		LiveHandles:         LiveStats(),
	}
	s.mu.Unlock()
	return diag
}

// Close shuts down the PTY/Conn, stops timers, detaches mirrors, and frees the
// native libghostty-vt terminal handle. Safe to call multiple times.
func (s *Session) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if s.holdTimer != nil {
		s.holdTimer.Stop()
		s.holdTimer = nil
	}
	s.held = false
	src, proc := s.src, s.proc
	mirrors := slices.Clone(s.mirrors)
	s.mu.Unlock()

	for _, m := range mirrors {
		m.Close()
	}

	var err error
	if src != nil {
		err = s.closeSrc()
	}
	if proc != nil {
		go func() {
			select {
			case <-proc.Exited():
			case <-time.After(2 * time.Second):
				_ = proc.Kill()
			}
		}()
	}
	s.in.close()

	s.mu.Lock()
	v := s.vt
	s.vt = nil
	s.mu.Unlock()
	if v != nil {
		v.Free()
	}
	if s.opts.Offline {
		s.finish()
	}
	liveHandles.sessions.Add(-1)
	return err
}

func (s *Session) closeSrc() error {
	s.srcOnce.Do(func() {
		if s.src != nil {
			s.srcErr = s.src.Close()
		}
	})
	return s.srcErr
}

func (s *Session) watchProcess(proc *PTY) {
	code, _ := proc.Wait()
	s.code.Store(int64(code))
	// Bundled ConPTY with ConptyReleasePseudoConsole closes the output pipe
	// naturally once the child exits; fall back to Close only if still open
	// after draining.
	grace := 150 * time.Millisecond
	if proc.Released() {
		grace = 500 * time.Millisecond
	}
	select {
	case <-s.done:
	case <-time.After(grace):
		_ = s.closeSrc()
	}
}

func (s *Session) readLoop() {
	buf := make([]byte, 64<<10)
	for {
		n, err := s.src.Read(buf)
		if n > 0 {
			s.Feed(buf[:n])
		}
		if err != nil {
			break
		}
	}
	s.ended()
}

func (s *Session) ended() {
	_ = s.closeSrc()
	if s.proc != nil {
		code, _ := s.proc.Wait()
		s.code.Store(int64(code))
	}
	s.mu.Lock()
	var mirrors []*Mirror
	if s.vt != nil && s.vt.raw != nil && !s.closed && !s.opts.NoExitMessage {
		msg := "[Process exited]"
		if code := s.code.Load(); code != 0 {
			msg = fmt.Sprintf("[Process exited with code %d]", code)
		}
		if s.opts.Conn != nil {
			msg = "[Disconnected]"
		}
		if x, _ := s.vt.Cursor(); x > 0 {
			msg = "\r\n" + msg
		}
		s.vt.Write([]byte("\x1b[0;2m" + msg + "\x1b[0m"))
		s.dirtyGen++
		mirrors = slices.Clone(s.mirrors)
	}
	s.mu.Unlock()
	notifyMirrors(mirrors)
	s.finish()
}

func (s *Session) finish() {
	s.doneOnce.Do(func() {
		close(s.done)
		s.in.close()
		if s.opts.OnExit != nil {
			s.opts.OnExit(int(s.code.Load()))
		}
	})
}

func (s *Session) onRenderHoldLocked(held bool) {
	if s.holdTimer != nil {
		s.holdTimer.Stop()
		s.holdTimer = nil
	}
	s.held = held
	if held {
		s.heldSince = time.Now()
		s.holdTimer = time.AfterFunc(s.syncHoldTimeout, s.onSyncHoldExpired)
		return
	}
	s.dirtyGen++
}

func (s *Session) onSyncHoldExpired() {
	s.mu.Lock()
	if s.closed || !s.held {
		s.mu.Unlock()
		return
	}
	s.held = false
	s.holdTimer = nil
	s.dirtyGen++
	mirrors := slices.Clone(s.mirrors)
	s.mu.Unlock()
	notifyMirrors(mirrors)
}

const leftModes = "\x1b[?9;1000;1002;1003;1004;1005;1006;1015;1016l\x1b[=0;1u\x1b[>4;0m\x1b[?25h"

func (s *Session) resetLeftModesLocked() {
	var fg, pid int
	if s.proc != nil {
		fg = s.proc.Foreground()
		pid = s.proc.Pid()
	} else if fp, ok := s.src.(interface {
		Foreground() int
		Pid() int
	}); ok {
		fg = fp.Foreground()
		pid = fp.Pid()
	} else {
		return
	}
	if fg == 0 {
		return
	}
	if fg != s.fg && fg == pid && s.fg != 0 {
		s.vt.Write([]byte(leftModes))
		s.win32Input.on = false
	}
	s.fg = fg
}

type win32InputTracker struct {
	on      bool
	state   uint8
	param   int
	private bool
	saw9001 bool
}

const (
	w32Ground uint8 = iota
	w32Escape
	w32CSI
	w32String
	w32StringEsc
	w32OSC
	w32OSCEsc
)

func (m *win32InputTracker) track(p []byte) {
	for len(p) > 0 {
		if m.state == w32Ground {
			i := bytes.IndexByte(p, 0x1b)
			if i < 0 {
				return
			}
			p = p[i:]
		}
		m.step(p[0])
		p = p[1:]
	}
}

func (m *win32InputTracker) step(b byte) {
	const can, sub, bel = 0x18, 0x1a, 0x07
	switch m.state {
	case w32Ground:
		if b == 0x1b {
			m.state = w32Escape
		}
	case w32Escape:
		m.state = w32Ground
		switch b {
		case 0x1b:
			m.state = w32Escape
		case '[':
			m.state = w32CSI
			m.param, m.private, m.saw9001 = 0, false, false
		case 'P', 'X', '^', '_':
			m.state = w32String
		case ']':
			m.state = w32OSC
		case 'c':
			m.on = false
		}
	case w32CSI:
		switch {
		case b == 0x1b:
			m.state = w32Escape
		case b == can || b == sub:
			m.state = w32Ground
		case b == '?':
			m.private = m.param == 0 && !m.saw9001
		case b >= '0' && b <= '9':
			m.param = min(m.param*10+int(b-'0'), 10000)
		case b == ';':
			m.saw9001 = m.saw9001 || m.param == 9001
			m.param = 0
		case b >= 0x40 && b <= 0x7e:
			if m.private && (m.saw9001 || m.param == 9001) && (b == 'h' || b == 'l') {
				m.on = b == 'h'
			}
			m.state = w32Ground
		case b >= 0x20:
			m.private = false
		}
	case w32String, w32OSC:
		switch {
		case b == can || b == sub || m.state == w32OSC && b == bel:
			m.state = w32Ground
		case b == 0x1b:
			m.state++
		}
	case w32StringEsc, w32OSCEsc:
		switch {
		case b == '\\' || b == can || b == sub || m.state == w32OSCEsc && b == bel:
			m.state = w32Ground
		case b != 0x1b:
			m.state--
		}
	}
}

func (s *Session) fireEvents(ev sessionEvents, title, pwd string) {
	if ev.title && s.opts.OnTitle != nil {
		s.opts.OnTitle(title)
	}
	if ev.pwd && s.opts.OnDir != nil {
		s.opts.OnDir(pwd)
	}
	for range ev.bells {
		if s.opts.OnBell != nil {
			s.opts.OnBell()
		}
	}
	for _, n := range ev.notify {
		if s.opts.OnNotify != nil {
			s.opts.OnNotify(n[0], n[1])
		}
	}
	if s.opts.OnProtocolFlood != nil {
		for _, err := range ev.flooded {
			s.opts.OnProtocolFlood(err)
		}
	}
}

func notifyMirrors(mirrors []*Mirror) {
	for _, m := range mirrors {
		m.notifyChanged()
	}
}

func resolveCommand(cmd []string) (path string, args []string, err error) {
	if len(cmd) > 0 {
		path, err = exec.LookPath(cmd[0])
		if err != nil {
			return "", nil, err
		}
		return path, cmd, nil
	}
	if runtime.GOOS == "windows" {
		for _, name := range []string{"pwsh.exe", "powershell.exe", os.Getenv("COMSPEC"), "cmd.exe"} {
			if p, lookErr := exec.LookPath(name); name != "" && lookErr == nil {
				return p, []string{name}, nil
			}
		}
		return "", nil, errors.New("terminal/core: no shell found")
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		}
	}
	return shell, []string{"-" + filepath.Base(shell)}, nil
}

func buildEnvironment(extra []string) []string {
	env := os.Environ()
	set := func(kv string) {
		k, _, _ := strings.Cut(kv, "=")
		for i, e := range env {
			if strings.HasPrefix(e, k+"=") {
				env[i] = kv
				return
			}
		}
		env = append(env, kv)
	}
	set("TERM=xterm-256color")
	set("COLORTERM=truecolor")
	if runtime.GOOS != "windows" && os.Getenv("LANG") == "" && os.Getenv("LC_ALL") == "" && os.Getenv("LC_CTYPE") == "" {
		set("LANG=en_US.UTF-8")
	}
	for _, kv := range extra {
		set(kv)
	}
	return env
}

func fileURLPath(s string) string {
	rest, ok := strings.CutPrefix(s, "file://")
	if !ok {
		return s
	}
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[i:]
	}
	return unescapePath(rest)
}

func unescapePath(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, ok := unhex(s[i+1]); ok {
				if w, ok := unhex(s[i+2]); ok {
					b.WriteByte(v<<4 | w)
					i += 2
					continue
				}
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func unhex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
