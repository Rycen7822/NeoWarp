package triggers

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/procutil"
)

const (
	// DefaultPrecheckTimeout is the default timeout for a --precheck command.
	DefaultPrecheckTimeout = 60 * time.Second
	// MaxPrecheckTimeout is the upper bound for a --precheck command timeout.
	MaxPrecheckTimeout = 600 * time.Second
	// DefaultMaxPrecheckOutputBytes caps captured stdout/stderr tail per stream.
	DefaultMaxPrecheckOutputBytes = 16000
)

// PrecheckConfig configures a bounded local --precheck command execution.
type PrecheckConfig struct {
	Command        string
	Dir            string
	Env            []string
	Timeout        time.Duration
	MaxOutputBytes int
}

// PrecheckResult reports the bounded exit status, timing, and tail output of a
// --precheck command probe.
type PrecheckResult struct {
	Command         string        `json:"command"`
	ExitCode        int           `json:"exit_code"`
	Passed          bool          `json:"passed"`
	TimedOut        bool          `json:"timed_out"`
	Duration        time.Duration `json:"duration"`
	Stdout          string        `json:"stdout"`
	Stderr          string        `json:"stderr"`
	StdoutTruncated bool          `json:"stdout_truncated,omitempty"`
	StderrTruncated bool          `json:"stderr_truncated,omitempty"`
	Error           string        `json:"error,omitempty"`
	StartedAt       time.Time     `json:"started_at"`
	CompletedAt     time.Time     `json:"completed_at"`
}

// RunPrecheck executes a local --precheck command inside a process-tree Job
// with Windows HideWindow, bounded tail output capture, and strict timeout
// termination.
func RunPrecheck(ctx context.Context, cfg PrecheckConfig) PrecheckResult {
	startedAt := time.Now().UTC()
	command := strings.TrimSpace(cfg.Command)
	if command == "" {
		return failedPrecheck(command, startedAt, "precheck command is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		res := failedPrecheck(command, startedAt, err.Error())
		res.TimedOut = errors.Is(err, context.DeadlineExceeded)
		return res
	}

	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultPrecheckTimeout
	}
	if timeout > MaxPrecheckTimeout {
		timeout = MaxPrecheckTimeout
	}
	maxBytes := cfg.MaxOutputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxPrecheckOutputBytes
	}

	cmd, err := buildPrecheckCommand(command)
	if err != nil {
		return failedPrecheck(command, startedAt, err.Error())
	}
	if cfg.Dir != "" {
		cmd.Dir = cfg.Dir
	}
	if len(cfg.Env) > 0 {
		cmd.Env = cfg.Env
	}

	stdout := newTailBuffer(maxBytes)
	stderr := newTailBuffer(maxBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	jp, err := procutil.StartInJob(cmd, procutil.JobStartOptions{})
	if err != nil {
		return failedPrecheck(command, startedAt, err.Error())
	}

	waitDone := make(chan struct{})
	var timedOut atomic.Bool
	var canceled atomic.Bool
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		select {
		case <-waitDone:
		case <-runCtx.Done():
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				timedOut.Store(true)
			} else {
				canceled.Store(true)
			}
			_ = jp.Terminate()
		}
	}()

	waitErr := jp.Wait()
	close(waitDone)
	watchWG.Wait()
	_ = jp.Close()

	completedAt := time.Now().UTC()
	outText, outTrunc := stdout.snapshot()
	errText, errTrunc := stderr.snapshot()

	res := PrecheckResult{
		Command:         command,
		ExitCode:        0,
		TimedOut:        timedOut.Load(),
		Duration:        max(0, completedAt.Sub(startedAt)),
		Stdout:          outText,
		Stderr:          errText,
		StdoutTruncated: outTrunc,
		StderrTruncated: errTrunc,
		StartedAt:       startedAt,
		CompletedAt:     completedAt,
	}

	switch {
	case res.TimedOut:
		res.ExitCode = -1
		res.Error = fmt.Sprintf("precheck timed out after %s", timeout)
	case canceled.Load():
		res.ExitCode = -1
		res.Error = runCtx.Err().Error()
	case waitErr != nil:
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
			res.Error = waitErr.Error()
		}
	default:
		res.Passed = true
	}
	return res
}

func failedPrecheck(command string, startedAt time.Time, msg string) PrecheckResult {
	completedAt := time.Now().UTC()
	return PrecheckResult{
		Command:     command,
		ExitCode:    -1,
		Duration:    max(0, completedAt.Sub(startedAt)),
		Error:       msg,
		StartedAt:   startedAt,
		CompletedAt: completedAt,
	}
}

type tailBuffer struct {
	mu        sync.Mutex
	limit     int
	buf       []byte
	truncated bool
}

func newTailBuffer(limit int) *tailBuffer {
	return &tailBuffer{limit: limit}
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	if n == 0 || b.limit <= 0 {
		return n, nil
	}
	if n > b.limit {
		b.buf = append(b.buf[:0], p[n-b.limit:]...)
		b.truncated = true
		return n, nil
	}
	overflow := len(b.buf) + n - b.limit
	if overflow > 0 {
		copy(b.buf, b.buf[overflow:])
		b.buf = b.buf[:len(b.buf)-overflow]
		b.truncated = true
	}
	b.buf = append(b.buf, p...)
	return n, nil
}

func (b *tailBuffer) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	data := b.buf
	if b.truncated {
		for len(data) > 0 && !utf8.RuneStart(data[0]) {
			data = data[1:]
		}
	}
	return string(data), b.truncated
}
