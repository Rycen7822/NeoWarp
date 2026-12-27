package workspace

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/egoist/mygo/plugins/terminal/core"

	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	"github.com/Rycen7822/NeoWarp/runtime/wslbridge"
)

type managedPTYConn struct {
	pty       *core.PTY
	job       *procutil.Job
	parser    terminal.OSCStreamParser
	hooks     terminal.ShellIntegrationHooks
	closeOnce sync.Once
	closeErr  error
}

func (c *managedPTYConn) Read(p []byte) (int, error) {
	n, err := c.pty.Read(p)
	if n > 0 && c.parser != nil {
		c.parser.Feed(p[:n], c.hooks)
	}
	return n, err
}

func (c *managedPTYConn) Write(p []byte) (int, error) {
	return c.pty.Write(p)
}

func (c *managedPTYConn) ResizePixels(cols, rows, cellWidth, cellHeight int) error {
	return c.pty.Resize(cols, rows, cols*cellWidth, rows*cellHeight)
}

func (c *managedPTYConn) Pid() int {
	return c.pty.Pid()
}

func (c *managedPTYConn) Close() error {
	c.closeOnce.Do(func() {
		ptyErr := c.pty.Close()
		var jobErr error
		if c.job != nil {
			jobErr = c.job.Close()
		}
		if ptyErr != nil {
			c.closeErr = ptyErr
		} else {
			c.closeErr = jobErr
		}
	})
	return c.closeErr
}

type oscTeeConn struct {
	base   io.ReadWriteCloser
	parser terminal.OSCStreamParser
	hooks  terminal.ShellIntegrationHooks
}

func wrapConnWithOSC(
	base io.ReadWriteCloser,
	parser terminal.OSCStreamParser,
	hooks terminal.ShellIntegrationHooks,
) io.ReadWriteCloser {
	if base == nil || parser == nil {
		return base
	}
	return &oscTeeConn{base: base, parser: parser, hooks: hooks}
}

func (c *oscTeeConn) Read(p []byte) (int, error) {
	n, err := c.base.Read(p)
	if n > 0 && c.parser != nil {
		c.parser.Feed(p[:n], c.hooks)
	}
	return n, err
}

func (c *oscTeeConn) Write(p []byte) (int, error) {
	return c.base.Write(p)
}

func (c *oscTeeConn) Close() error {
	return c.base.Close()
}

func (c *oscTeeConn) Resize(cols, rows int) error {
	if r, ok := c.base.(interface{ Resize(cols, rows int) error }); ok {
		return r.Resize(cols, rows)
	}
	return nil
}

func (c *oscTeeConn) ResizePixels(cols, rows, cellWidth, cellHeight int) error {
	if r, ok := c.base.(interface {
		ResizePixels(cols, rows, cellWidth, cellHeight int) error
	}); ok {
		return r.ResizePixels(cols, rows, cellWidth, cellHeight)
	}
	if r, ok := c.base.(interface{ Resize(cols, rows int) error }); ok {
		return r.Resize(cols, rows)
	}
	return nil
}

func isExistingDir(path string) bool {
	clean := strings.TrimSpace(path)
	if clean == "" {
		return false
	}
	info, err := os.Stat(clean)
	return err == nil && info.IsDir()
}

func resolveForegroundPTYDir(cwd string) string {
	if clean := strings.TrimSpace(cwd); isExistingDir(clean) {
		return clean
	}
	if home, err := os.UserHomeDir(); err == nil {
		if clean := strings.TrimSpace(home); isExistingDir(clean) {
			return clean
		}
	}
	if wd, err := os.Getwd(); err == nil {
		if clean := strings.TrimSpace(wd); isExistingDir(clean) {
			return clean
		}
	}
	return ""
}

func startForegroundPTY(
	spec terminal.SessionLaunchSpec,
	parser terminal.OSCStreamParser,
	hooks terminal.ShellIntegrationHooks,
) (*managedPTYConn, *procutil.Job, error) {
	path, args, err := resolveShellCommand(spec.Command)
	if err != nil {
		return nil, nil, err
	}
	dir := resolveForegroundPTYDir(spec.CWD)
	cols, rows := spec.Cols, spec.Rows
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	cellW, cellH := spec.CellWidth, spec.CellHeight
	if cellW <= 0 {
		cellW = 8
	}
	if cellH <= 0 {
		cellH = 16
	}
	conptyDLL := spec.ConPTY.DLLPath
	if spec.ConPTY.Mode == terminal.ConPTYModeSystem {
		conptyDLL = "kernel32.dll"
	}

	ptyProc, err := core.StartPTY(core.PTYOptions{
		Path:      path,
		Args:      args,
		Dir:       dir,
		Env:       mergeTerminalEnv(spec.Env),
		Cols:      cols,
		Rows:      rows,
		Width:     cols * cellW,
		Height:    rows * cellH,
		ConPTYDLL: conptyDLL,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("workspace: start foreground PTY: %w", err)
	}

	job, err := procutil.NewJob()
	if err != nil {
		_ = ptyProc.Close()
		return nil, nil, fmt.Errorf("workspace: create foreground process job: %w", err)
	}
	if pid := ptyProc.Pid(); pid > 0 {
		if assignErr := job.AssignProcess(pid); assignErr != nil {
			select {
			case <-ptyProc.Exited():
				_ = job.Close()
				job = nil
			default:
				_ = ptyProc.Close()
				_ = job.Close()
				return nil, nil, fmt.Errorf("workspace: assign PTY pid %d to job: %w", pid, assignErr)
			}
		}
	}

	conn := &managedPTYConn{
		pty:    ptyProc,
		job:    job,
		parser: parser,
		hooks:  hooks,
	}
	return conn, job, nil
}

func resolveShellCommand(cmd []string) (string, []string, error) {
	if len(cmd) > 0 {
		p, err := exec.LookPath(cmd[0])
		if err != nil {
			return "", nil, err
		}
		return p, append([]string(nil), cmd...), nil
	}
	if runtime.GOOS == "windows" {
		for _, name := range []string{"pwsh.exe", "powershell.exe", os.Getenv("COMSPEC"), "cmd.exe"} {
			if name == "" {
				continue
			}
			if p, err := exec.LookPath(name); err == nil {
				return p, []string{name}, nil
			}
		}
		return "", nil, errors.New("workspace: no Windows shell executable found")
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

var (
	internalEnvMu   sync.RWMutex
	internalEnvKeys = map[string]struct{}{}
)

// MarkInternalEnv marks an internal NeoWarp env key so child PTY shells do not inherit it.
func MarkInternalEnv(key string) {
	if key == "" {
		return
	}
	internalEnvMu.Lock()
	internalEnvKeys[key] = struct{}{}
	internalEnvMu.Unlock()
}

func isInternalEnv(kv string) bool {
	k, _, _ := strings.Cut(kv, "=")
	internalEnvMu.RLock()
	defer internalEnvMu.RUnlock()
	if _, ok := internalEnvKeys[k]; ok {
		return true
	}
	if runtime.GOOS == "windows" {
		for ik := range internalEnvKeys {
			if strings.EqualFold(k, ik) {
				return true
			}
		}
	}
	return false
}

func mergeTerminalEnv(extra []string) []string {
	raw := session.SealTerminalEnv(os.Environ(), session.SealEnvOptions{})
	env := make([]string, 0, len(raw)+len(extra)+3)
	for _, kv := range raw {
		if isInternalEnv(kv) {
			continue
		}
		env = append(env, kv)
	}
	set := func(kv string) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return
		}
		isWSLENV := strings.EqualFold(k, "WSLENV")
		for i, cur := range env {
			curKey, curVal, _ := strings.Cut(cur, "=")
			if curKey == k || ((runtime.GOOS == "windows" || isWSLENV) && strings.EqualFold(curKey, k)) {
				if isWSLENV {
					merged := curVal
					if strings.TrimSpace(v) != "" {
						merged = v + ":" + curVal
					}
					env[i] = curKey + "=" + wslbridge.BuildWSLENV(merged, nil)
					return
				}
				env[i] = kv
				return
			}
		}
		if isWSLENV {
			if norm := wslbridge.BuildWSLENV(v, nil); norm != "" {
				env = append(env, "WSLENV="+norm)
			}
			return
		}
		env = append(env, kv)
	}
	set("TERM=xterm-256color")
	set("COLORTERM=truecolor")
	if runtime.GOOS != "windows" &&
		os.Getenv("LANG") == "" && os.Getenv("LC_ALL") == "" && os.Getenv("LC_CTYPE") == "" {
		set("LANG=en_US.UTF-8")
	}
	for _, kv := range extra {
		set(kv)
	}
	return env
}
