package runnerhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultStderrRingBytes bounds L1 command stderr tail capture to 8 KiB.
	DefaultStderrRingBytes = 8 * 1024
	// DefaultStdoutRingBytes bounds L1 command stdout capture to 256 KiB.
	DefaultStdoutRingBytes = 256 * 1024
	// DefaultShellTimeout is the default 5-minute timeout for L1 verification commands.
	DefaultShellTimeout = 5 * time.Minute
)

// RingBuffer is a thread-safe bounded byte ring retaining only the last Cap bytes written.
type RingBuffer struct {
	mu        sync.Mutex
	buf       []byte
	cap       int
	pos       int
	full      bool
	total     int64
	truncated bool
}

// NewRingBuffer allocates a RingBuffer retaining the trailing maxBytes written to it.
func NewRingBuffer(maxBytes int) *RingBuffer {
	if maxBytes <= 0 {
		maxBytes = DefaultStderrRingBytes
	}
	return &RingBuffer{
		buf: make([]byte, maxBytes),
		cap: maxBytes,
	}
}

// Write appends p into the circular buffer, discarding oldest bytes when capacity is exceeded.
func (r *RingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.total += int64(len(p))
	if r.total > int64(r.cap) {
		r.truncated = true
	}
	if len(p) >= r.cap {
		copy(r.buf, p[len(p)-r.cap:])
		r.pos = 0
		r.full = true
		return len(p), nil
	}
	first := min(r.cap-r.pos, len(p))
	copy(r.buf[r.pos:], p[:first])
	rem := len(p) - first
	if rem > 0 {
		copy(r.buf[0:], p[first:])
		r.pos = rem
		r.full = true
		return len(p), nil
	}
	r.pos += first
	if r.pos == r.cap {
		r.pos = 0
		r.full = true
	}
	return len(p), nil
}

// Bytes returns an ordered copy of the trailing bytes currently held in the ring.
func (r *RingBuffer) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		out := make([]byte, r.pos)
		copy(out, r.buf[:r.pos])
		return out
	}
	out := make([]byte, r.cap)
	tail := r.cap - r.pos
	copy(out, r.buf[r.pos:])
	copy(out[tail:], r.buf[:r.pos])
	return out
}

// String returns the trailing captured bytes as a string.
func (r *RingBuffer) String() string {
	return string(r.Bytes())
}

// Truncated reports whether more than Cap bytes were written into the ring.
func (r *RingBuffer) Truncated() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.truncated
}

// TotalWritten returns the total byte count written through the ring.
func (r *RingBuffer) TotalWritten() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.total
}

type managedChild interface {
	PID() int
	KillTree() error
	Wait() error
	Close() error
}

// LocalCommandRunner runs deterministic L1 shell and command checks with process-tree cleanup.
type LocalCommandRunner struct{}

// NewLocalCommandRunner constructs a built-in Tier 1-2 LocalCommandRunner.
func NewLocalCommandRunner() *LocalCommandRunner {
	return &LocalCommandRunner{}
}

// ID returns the canonical built-in runner identifier.
func (r *LocalCommandRunner) ID() string {
	return "local_cmd"
}

// Tier returns TierLocalRepo (Tier 1).
func (r *LocalCommandRunner) Tier() SandboxTier {
	return TierLocalRepo
}

// ExecStage is unsupported on LocalCommandRunner; agent stages use NativeHostRunner.
func (r *LocalCommandRunner) ExecStage(_ context.Context, _ StageExecRequest) (StageExecResult, error) {
	return StageExecResult{}, fmt.Errorf("%w: local_cmd does not execute agent stages", ErrUnsupportedOperation)
}

// ExecShell executes req with hard timeout, process-tree kill on drop, and 8 KiB stderr ring.
func (r *LocalCommandRunner) ExecShell(ctx context.Context, req ShellExecRequest) (ShellExecResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ShellExecResult{}, err
	}
	cmdText := strings.TrimSpace(req.Command)
	if cmdText == "" {
		return ShellExecResult{}, errors.New("runnerhost: command is required")
	}

	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultShellTimeout
	}
	maxStderr := req.MaxStderrBytes
	if maxStderr <= 0 {
		maxStderr = DefaultStderrRingBytes
	}
	maxStdout := req.MaxStdoutBytes
	if maxStdout <= 0 {
		maxStdout = DefaultStdoutRingBytes
	}

	cmd := buildShellCommand(cmdText, req.Args, req.Shell)
	if dir := strings.TrimSpace(req.WorkDir); dir != "" {
		cmd.Dir = dir
	}
	if len(req.Env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), req.Env)
	}

	stdoutBuf := NewRingBuffer(maxStdout)
	stderrBuf := NewRingBuffer(maxStderr)
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	start := time.Now()
	child, err := startManagedCommand(cmd)
	if err != nil {
		return ShellExecResult{}, fmt.Errorf("runnerhost: start command: %w", err)
	}
	defer func() { _ = child.Close() }()

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- child.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-waitDone:
	case <-execCtx.Done():
		timedOut = errors.Is(execCtx.Err(), context.DeadlineExceeded)
		_ = child.KillTree()
		waitErr = <-waitDone
	}

	dur := time.Since(start)
	res := ShellExecResult{
		Stdout:          stdoutBuf.String(),
		StderrTail:      stderrBuf.String(),
		StderrTruncated: stderrBuf.Truncated(),
		TimedOut:        timedOut,
		Duration:        dur,
		PID:             child.PID(),
	}
	if timedOut {
		res.ExitCode = -1
		return res, nil
	}
	if ctx.Err() != nil {
		res.ExitCode = -1
		return res, ctx.Err()
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		res.ExitCode = -1
		return res, waitErr
	}
	return res, nil
}

// CancelStage is a no-op on LocalCommandRunner.
func (r *LocalCommandRunner) CancelStage(_ context.Context, _, _ string) error {
	return nil
}

// PauseEnv is unsupported on LocalCommandRunner.
func (r *LocalCommandRunner) PauseEnv(_ context.Context, _, _ string) (string, error) {
	return "", ErrUnsupportedOperation
}

// ResumeEnv is unsupported on LocalCommandRunner.
func (r *LocalCommandRunner) ResumeEnv(_ context.Context, _, _ string) error {
	return ErrUnsupportedOperation
}

// ExportPatch is unsupported on LocalCommandRunner.
func (r *LocalCommandRunner) ExportPatch(_ context.Context, _, _ string, _ int) (PatchExport, error) {
	return PatchExport{}, ErrUnsupportedOperation
}

// DestroyEnv is a no-op on LocalCommandRunner.
func (r *LocalCommandRunner) DestroyEnv(_ context.Context, _ string, _ bool) error {
	return nil
}

// Close is a no-op on LocalCommandRunner.
func (r *LocalCommandRunner) Close(_ context.Context) error {
	return nil
}

func mergeEnv(base []string, overlay map[string]string) []string {
	out := make([]string, 0, len(base)+len(overlay))
	out = append(out, base...)
	for k, v := range overlay {
		out = append(out, k+"="+v)
	}
	return out
}
