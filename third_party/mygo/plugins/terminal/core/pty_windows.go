//go:build windows

package core

import "github.com/egoist/mygo/plugins/terminal/internal/pty"

// ConPTYEnvVar is the environment variable selecting an explicit Windows
// conpty.dll path (or "kernel32.dll").
const ConPTYEnvVar = pty.ConPTYEnvVar

// SetDefaultConPTYDLL sets the explicit default ConPTY DLL path used by
// StartPTY when PTYOptions.ConPTYDLL is empty.
func SetDefaultConPTYDLL(path string) { pty.SetConPTYDLL(path) }

// DefaultConPTYDLL returns the configured default ConPTY DLL path, or "".
func DefaultConPTYDLL() string { return pty.ConPTYDLL() }

func startPlatformPTY(opts PTYOptions) (*pty.PTY, error) {
	po := pty.Options{
		Path:   opts.Path,
		Args:   opts.Args,
		Dir:    opts.Dir,
		Env:    opts.Env,
		Cols:   opts.Cols,
		Rows:   opts.Rows,
		Width:  opts.Width,
		Height: opts.Height,
	}
	return pty.StartWithConPTY(po, opts.ConPTYDLL)
}

// Backend returns the loaded ConPTY DLL path ("kernel32.dll" or full path to
// bundled conpty.dll).
func (p *PTY) Backend() string { return p.raw.Backend() }

// IsBundledConPTY reports whether this PTY uses bundled/explicit conpty.dll.
func (p *PTY) IsBundledConPTY() bool { return p.raw.IsBundledConPTY() }

// Released reports whether ConptyReleasePseudoConsole succeeded so the output
// pipe naturally reaches EOF on child exit.
func (p *PTY) Released() bool { return p.raw.Released() }

// SupportsClearScreen reports whether official ClearPseudoConsole is exported.
func (p *PTY) SupportsClearScreen() bool { return p.raw.SupportsClearScreen() }

// ShowHide calls official ConptyShowHidePseudoConsole when exported.
func (p *PTY) ShowHide(show bool) error { return p.raw.ShowHide(show) }
