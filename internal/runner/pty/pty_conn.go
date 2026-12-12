package pty

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal/core"
)

// ptyConn adapts *core.PTY to core.SessionOptions.Conn while exposing the
// underlying child PID, exit code, and resize support to HostSession.
type ptyConn struct {
	proc       *core.PTY
	procExited chan struct{}
	closed     chan struct{}
	watchOnce  sync.Once
	closeOnce  sync.Once
	closeErr   error

	exitCode atomic.Int64
	hasExit  atomic.Bool
}

func startPTYConn(argv []string, dir string, env []string, cols, rows, cellW, cellH int, conptyDLL string) (*ptyConn, error) {
	path, args, err := resolvePTYCommand(argv)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		dir, _ = os.UserHomeDir()
	}
	proc, err := core.StartPTY(core.PTYOptions{
		Path:      path,
		Args:      args,
		Dir:       dir,
		Env:       buildPTYEnv(env),
		Cols:      cols,
		Rows:      rows,
		Width:     cols * cellW,
		Height:    rows * cellH,
		ConPTYDLL: conptyDLL,
	})
	if err != nil {
		return nil, err
	}
	c := &ptyConn{
		proc:       proc,
		procExited: make(chan struct{}),
		closed:     make(chan struct{}),
	}
	c.exitCode.Store(-1)
	return c, nil
}

// startWatch begins waiting on the PTY child process. Callers invoke this
// immediately after OS job assignment and process-identity lookup so a
// fast-exiting child is not reaped before its PID is inspected.
func (c *ptyConn) startWatch() {
	c.watchOnce.Do(func() {
		go c.watch()
	})
}

func (c *ptyConn) watch() {
	code, _ := c.proc.Wait()
	c.exitCode.Store(int64(code))
	c.hasExit.Store(true)
	close(c.procExited)

	// Allow buffered output on the PTY pipe to drain before closing.
	grace := 150 * time.Millisecond
	if c.proc.Released() {
		grace = 500 * time.Millisecond
	}
	select {
	case <-c.closed:
	case <-time.After(grace):
		_ = c.Close()
	}
}

func (c *ptyConn) Read(p []byte) (int, error)  { return c.proc.Read(p) }
func (c *ptyConn) Write(p []byte) (int, error) { return c.proc.Write(p) }

// ResizePixels forwards grid and pixel dimension changes from core.Session.
func (c *ptyConn) ResizePixels(cols, rows, cellW, cellH int) error {
	return c.proc.Resize(cols, rows, cols*cellW, rows*cellH)
}

func (c *ptyConn) Close() error {
	c.closeOnce.Do(func() {
		close(c.closed)
		c.closeErr = c.proc.Close()
	})
	return c.closeErr
}

func (c *ptyConn) Pid() int                { return c.proc.Pid() }
func (c *ptyConn) Backend() string         { return c.proc.Backend() }
func (c *ptyConn) Kill() error             { return c.proc.Kill() }
func (c *ptyConn) Exited() <-chan struct{} { return c.procExited }

func (c *ptyConn) ExitCode() (int, bool) {
	if !c.hasExit.Load() {
		return 0, false
	}
	return int(c.exitCode.Load()), true
}

func resolvePTYCommand(argv []string) (path string, args []string, err error) {
	if len(argv) > 0 {
		if argv[0] == "" {
			return "", nil, ErrInvalidParams
		}
		path, err = exec.LookPath(argv[0])
		if err != nil {
			return "", nil, err
		}
		return path, argv, nil
	}
	if runtime.GOOS == "windows" {
		for _, name := range []string{"pwsh.exe", "powershell.exe", os.Getenv("COMSPEC"), "cmd.exe"} {
			if name == "" {
				continue
			}
			if p, lookErr := exec.LookPath(name); lookErr == nil {
				return p, []string{name}, nil
			}
		}
		return "", nil, errors.New("pty: no shell found")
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

// buildPTYEnv follows runnerv1.PTYOpenParams semantics: nil inherits the runner
// environment (ensuring TERM/COLORTERM), whereas a non-nil slice (even empty)
// is used as the exact environment.
func buildPTYEnv(explicit []string) []string {
	if explicit != nil {
		return append([]string(nil), explicit...)
	}
	env := os.Environ()
	set := func(kv string) {
		k, _, _ := strings.Cut(kv, "=")
		for i, e := range env {
			if eq := strings.IndexByte(e, '='); eq > 0 {
				if (runtime.GOOS == "windows" && strings.EqualFold(e[:eq], k)) || e[:eq] == k {
					env[i] = kv
					return
				}
			}
		}
		env = append(env, kv)
	}
	set("TERM=xterm-256color")
	set("COLORTERM=truecolor")
	if runtime.GOOS != "windows" &&
		os.Getenv("LANG") == "" && os.Getenv("LC_ALL") == "" && os.Getenv("LC_CTYPE") == "" {
		set("LANG=en_US.UTF-8")
	}
	return env
}
