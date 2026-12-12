package core

import (
	"sync"

	"github.com/egoist/mygo/plugins/terminal/internal/pty"
)

// ErrPTYClosed is returned when writing to or resizing a closed PTY.
var ErrPTYClosed = pty.ErrClosed

// PTYOptions configures starting a process inside a headless pseudo-terminal.
type PTYOptions struct {
	Path   string
	Args   []string
	Dir    string
	Env    []string
	Cols   int
	Rows   int
	Width  int
	Height int
	// ConPTYDLL selects an explicit Windows ConPTY DLL path (or "kernel32.dll"
	// to force the system fallback). Ignored on non-Windows platforms.
	ConPTYDLL string
}

// PTY wraps a headless OS pseudo-terminal (ConPTY on Windows, /dev/ptmx on
// Unix) and tracks live PTY handle count for diagnostics.
type PTY struct {
	raw       *pty.PTY
	closeOnce sync.Once
}

// StartPTY starts a process in a pseudo-terminal.
func StartPTY(opts PTYOptions) (*PTY, error) {
	raw, err := startPlatformPTY(opts)
	if err != nil {
		return nil, err
	}
	liveHandles.ptys.Add(1)
	return &PTY{raw: raw}, nil
}

// Read reads output emitted by the child process.
func (p *PTY) Read(b []byte) (int, error) { return p.raw.Read(b) }

// Write sends input bytes to the child process.
func (p *PTY) Write(b []byte) (int, error) { return p.raw.Write(b) }

// Resize updates the pseudo-terminal grid and pixel dimensions.
func (p *PTY) Resize(cols, rows, width, height int) error {
	return p.raw.Resize(cols, rows, width, height)
}

// ClearScreen requests the underlying pseudo-terminal to clear its screen
// buffer when supported (official ClearPseudoConsole on bundled Windows ConPTY).
func (p *PTY) ClearScreen() error { return p.raw.ClearScreen() }

// Pid returns the child process ID.
func (p *PTY) Pid() int { return p.raw.Pid() }

// Foreground returns the foreground process group ID on Unix, or 0 on Windows.
func (p *PTY) Foreground() int { return p.raw.Foreground() }

// Wait blocks until the child process exits and returns its exit code.
func (p *PTY) Wait() (int, error) { return p.raw.Wait() }

// Exited returns a channel closed once the child process exits.
func (p *PTY) Exited() <-chan struct{} { return p.raw.Exited() }

// Kill terminates the child process.
func (p *PTY) Kill() error { return p.raw.Kill() }

// Close closes the pseudo-terminal cleanly. Safe to call multiple times.
func (p *PTY) Close() error {
	var err error
	p.closeOnce.Do(func() {
		err = p.raw.Close()
		liveHandles.ptys.Add(-1)
	})
	return err
}
