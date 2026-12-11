//go:build !windows

package core

import (
	"errors"

	"github.com/egoist/mygo/plugins/terminal/internal/pty"
)

// ConPTYEnvVar is the Windows ConPTY DLL environment variable name (unused on
// non-Windows platforms).
const ConPTYEnvVar = "NEOWARP_CONPTY_DLL"

// SetDefaultConPTYDLL is a no-op on non-Windows platforms.
func SetDefaultConPTYDLL(string) {}

// DefaultConPTYDLL returns "" on non-Windows platforms.
func DefaultConPTYDLL() string { return "" }

func startPlatformPTY(opts PTYOptions) (*pty.PTY, error) {
	return pty.Start(pty.Options{
		Path:   opts.Path,
		Args:   opts.Args,
		Dir:    opts.Dir,
		Env:    opts.Env,
		Cols:   opts.Cols,
		Rows:   opts.Rows,
		Width:  opts.Width,
		Height: opts.Height,
	})
}

// Backend identifies the native pseudo-terminal backend.
func (p *PTY) Backend() string { return "unix-pty" }

// IsBundledConPTY always returns false on non-Windows platforms.
func (p *PTY) IsBundledConPTY() bool { return false }

// Released always returns true on Unix PTYs (natural EOF when slave closes).
func (p *PTY) Released() bool { return true }

// SupportsClearScreen returns false on non-Windows platforms.
func (p *PTY) SupportsClearScreen() bool { return false }

// ShowHide returns errors.ErrUnsupported on non-Windows platforms.
func (p *PTY) ShowHide(bool) error { return errors.ErrUnsupported }
