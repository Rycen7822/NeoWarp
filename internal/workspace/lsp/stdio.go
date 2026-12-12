package lsp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

const (
	// DefaultShutdownTimeout bounds the graceful LSP shutdown/exit handshake.
	DefaultShutdownTimeout = 2 * time.Second
	// DefaultKillGrace bounds waiting for process exit after closing stdio.
	DefaultKillGrace = 500 * time.Millisecond
)

var (
	// ErrUnsupportedLanguage reports a language with no configured server spec.
	ErrUnsupportedLanguage = errors.New("lsp: unsupported language")
	// ErrInvalidServerSpec reports an invalid command specification (empty or NUL byte).
	ErrInvalidServerSpec = errors.New("lsp: invalid server command spec")
)

// ServerSpec describes how to launch a language server using direct argv
// execution (NEVER via a shell command string).
type ServerSpec struct {
	Language string
	Command  string
	Args     []string
	Env      []string
	WorkDir  string
}

// Validate verifies spec has a non-empty command and contains no NUL bytes.
func (s ServerSpec) Validate() error {
	if strings.TrimSpace(s.Command) == "" {
		return fmt.Errorf("%w: empty command", ErrInvalidServerSpec)
	}
	if strings.IndexByte(s.Command, 0) >= 0 {
		return fmt.Errorf("%w: command contains NUL byte", ErrInvalidServerSpec)
	}
	for _, arg := range s.Args {
		if strings.IndexByte(arg, 0) >= 0 {
			return fmt.Errorf("%w: arg contains NUL byte", ErrInvalidServerSpec)
		}
	}
	return nil
}

// DefaultServerSpecs returns the canonical on-demand language server specs.
func DefaultServerSpecs() map[string]ServerSpec {
	return map[string]ServerSpec{
		"go": {
			Language: "go",
			Command:  "gopls",
			Args:     []string{"serve"},
		},
		"python": {
			Language: "python",
			Command:  "pyright-langserver",
			Args:     []string{"--stdio"},
		},
		"typescript": {
			Language: "typescript",
			Command:  "typescript-language-server",
			Args:     []string{"--stdio"},
		},
		"rust": {
			Language: "rust",
			Command:  "rust-analyzer",
		},
	}
}

// ServerInstance is a live language server process/connection managed by Manager.
type ServerInstance interface {
	Conn() workspace.LSPConn
	Shutdown(ctx context.Context) error
}

// Launcher starts a single language server instance for (lang, ws).
type Launcher interface {
	Start(ctx context.Context, lang string, ws workspace.Workspace) (ServerInstance, error)
}

// LauncherFunc adapts a function to Launcher.
type LauncherFunc func(ctx context.Context, lang string, ws workspace.Workspace) (ServerInstance, error)

// Start implements Launcher.
func (f LauncherFunc) Start(ctx context.Context, lang string, ws workspace.Workspace) (ServerInstance, error) {
	return f(ctx, lang, ws)
}

// StdioLauncher spawns local language servers via exec.Command (argv only)
// speaking framed JSON-RPC 2.0 over stdin/stdout.
type StdioLauncher struct {
	Specs           map[string]ServerSpec
	KillGrace       time.Duration
	MaxMessageBytes int
	OnNotification  NotificationHandler
}

// Start launches the configured server for lang in ws.
func (l *StdioLauncher) Start(ctx context.Context, lang string, ws workspace.Workspace) (ServerInstance, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	specs := l.Specs
	if len(specs) == 0 {
		specs = DefaultServerSpecs()
	}
	norm := NormalizeLanguage(lang)
	spec, ok := specs[norm]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedLanguage, lang)
	}
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	cmd := exec.Command(spec.Command, spec.Args...)
	procutil.HideWindow(cmd)
	if spec.WorkDir != "" {
		cmd.Dir = spec.WorkDir
	}
	if len(spec.Env) > 0 {
		cmd.Env = append(cmd.Environ(), spec.Env...)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp: stdin pipe for %s: %w", spec.Command, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("lsp: stdout pipe for %s: %w", spec.Command, err)
	}
	cmd.Stderr = io.Discard

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("lsp: start %s: %w", spec.Command, err)
	}

	grace := l.KillGrace
	if grace <= 0 {
		grace = DefaultKillGrace
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
		close(waitDone)
	}()

	proc := &stdioServer{
		cmd:       cmd,
		stdin:     stdin,
		stdout:    stdout,
		waitDone:  waitDone,
		killGrace: grace,
	}
	proc.conn = NewJSONRPCConn(stdout, stdin, proc, JSONRPCConnOptions{
		MaxMessageBytes: l.MaxMessageBytes,
		OnNotification:  l.OnNotification,
	})
	return proc, nil
}

type stdioServer struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	conn      *JSONRPCConn
	waitDone  <-chan error
	killGrace time.Duration

	closeOnce sync.Once
	shutOnce  sync.Once
}

func (s *stdioServer) Conn() workspace.LSPConn {
	return s.conn
}

func (s *stdioServer) Close() error {
	var firstErr error
	s.closeOnce.Do(func() {
		if s.stdin != nil {
			if err := s.stdin.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if s.stdout != nil {
			if err := s.stdout.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

// Shutdown sends LSP shutdown + exit, closes pipes, and terminates the child
// process if it does not exit within killGrace.
func (s *stdioServer) Shutdown(ctx context.Context) error {
	var shutErr error
	s.shutOnce.Do(func() {
		if ctx == nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.Background(), DefaultShutdownTimeout)
			defer cancel()
		}
		_ = s.conn.Call(ctx, "shutdown", nil, nil)
		_ = s.conn.Notify(ctx, "exit", nil)
		_ = s.conn.Close()

		timer := time.NewTimer(s.killGrace)
		defer timer.Stop()

		select {
		case <-s.waitDone:
		case <-timer.C:
			if s.cmd != nil && s.cmd.Process != nil {
				_ = s.cmd.Process.Kill()
			}
			<-s.waitDone
		}
	})
	return shutErr
}
