package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// DefaultDaemonPipeName is the sentinel name resolved to the per-data-dir
	// NeoWarp ADE neowarpd Named Pipe at runtime.
	DefaultDaemonPipeName = `\\.\pipe\neowarp-ade-daemon`
	daemonPipePrefix      = `\\.\pipe\neowarp-ade-`
	drainHandoffProtocol  = "drain_handoff/v1"
	defaultDrainTimeout   = 5 * time.Second
)

// DrainHandoffOptions configures the neowarpd smooth-upgrade drain hook (§11.2).
type DrainHandoffOptions struct {
	AppRoot       string
	TargetVersion string
	PipeName      string
	Timeout       time.Duration
}

// DrainHandoffResult reports the outcome of a neowarpd drain handoff request.
type DrainHandoffResult struct {
	Protocol      string `json:"protocol"`
	Status        string `json:"status"`
	AppRoot       string `json:"app_root,omitempty"`
	TargetVersion string `json:"target_version,omitempty"`
	PipeName      string `json:"pipe_name"`
	Message       string `json:"message"`
}

// DrainNotifier abstracts the transport used to ask a running neowarpd instance
// to stop claiming new jobs and release the SQLite single-writer lock.
type DrainNotifier interface {
	RequestDrain(ctx context.Context, opts DrainHandoffOptions) (DrainHandoffResult, error)
}

type shimRPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type shimRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type daemonDrainReport struct {
	DrainedCleanly     bool   `json:"drained_cleanly"`
	WriterLockReleased bool   `json:"writer_lock_released"`
	Drained            bool   `json:"drained"`
	Message            string `json:"message,omitempty"`
}

// PipeDrainNotifier implements DrainNotifier against the neowarpd IPC endpoint
// using only Go standard library packages so neowarp-shim remains zero-dep.
// When neowarpd is not running, it returns a clean "noop" status.
type PipeDrainNotifier struct{}

// RequestDrain signals a running neowarpd instance (`rpc.hello` + `daemon.drain`)
// to stop claiming new jobs and release its SQLite single-writer lock.
func (PipeDrainNotifier) RequestDrain(
	ctx context.Context,
	opts DrainHandoffOptions,
) (DrainHandoffResult, error) {
	pipeName := resolveDaemonPipeName(opts.PipeName)
	res := DrainHandoffResult{
		Protocol:      drainHandoffProtocol,
		AppRoot:       opts.AppRoot,
		TargetVersion: opts.TargetVersion,
		PipeName:      pipeName,
	}

	f, err := os.OpenFile(pipeName, os.O_RDWR, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			res.Status = "noop"
			res.Message = "neowarpd not running; no lock handoff required"
			return res, nil
		}
		return res, fmt.Errorf("open daemon pipe %s: %w", pipeName, err)
	}
	defer f.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = f.SetDeadline(deadline)
	}
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-ctx.Done():
			_ = f.Close()
		case <-stopWatch:
		}
	}()

	reader := bufio.NewReader(f)
	if _, err := callPipeRPC(f, reader, 1, "rpc.hello", map[string]any{
		"api_version": "1.0",
		"client":      "neowarp-shim",
		"version":     opts.TargetVersion,
	}); err != nil {
		return res, fmt.Errorf("daemon hello failed: %w", err)
	}

	timeoutMs := opts.Timeout.Milliseconds()
	if timeoutMs <= 0 {
		timeoutMs = defaultDrainTimeout.Milliseconds()
	}
	rawResult, err := callPipeRPC(f, reader, 2, "daemon.drain", map[string]any{
		"timeout_ms": timeoutMs,
	})
	if err != nil {
		return res, fmt.Errorf("daemon drain failed: %w", err)
	}
	var rep daemonDrainReport
	if err := json.Unmarshal(rawResult, &rep); err != nil {
		return res, fmt.Errorf("parse drain response: %w", err)
	}
	if !rep.DrainedCleanly && !rep.WriterLockReleased && !rep.Drained {
		return res, errors.New("daemon did not confirm drain handoff completion")
	}

	res.Status = "drained"
	res.Message = rep.Message
	if res.Message == "" {
		res.Message = "neowarpd drained and released DB writer lock"
	}
	return res, nil
}

func callPipeRPC(
	f *os.File,
	reader *bufio.Reader,
	id int,
	method string,
	params any,
) (json.RawMessage, error) {
	payload, err := json.Marshal(shimRPCRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal %s: %w", method, err)
	}
	payload = append(payload, '\n')
	if _, err := f.Write(payload); err != nil {
		return nil, fmt.Errorf("write %s: %w", method, err)
	}
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", method, err)
	}
	var resp shimRPCResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, fmt.Errorf("decode %s response: %w", method, err)
	}
	if resp.Error != nil {
		return nil, fmt.Errorf("code %d: %s", resp.Error.Code, resp.Error.Message)
	}
	return resp.Result, nil
}

func resolveDaemonPipeName(explicitPipe string) string {
	trimmed := strings.TrimSpace(explicitPipe)
	if trimmed != "" && trimmed != DefaultDaemonPipeName {
		return trimmed
	}
	dataDir := strings.TrimSpace(os.Getenv("NEOWARP_ADE_DATA_DIR"))
	if dataDir == "" {
		base, err := os.UserConfigDir()
		if err != nil || base == "" {
			base = os.TempDir()
		}
		dataDir = filepath.Join(base, "neowarp-ade")
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return DefaultDaemonPipeName
	}
	clean := filepath.Clean(abs)
	if runtime.GOOS == "windows" {
		clean = strings.ToLower(clean)
	}
	sum := sha256.Sum256([]byte(clean))
	return daemonPipePrefix + hex.EncodeToString(sum[:8])
}

// RunDrainHandoff validates options and invokes notifier with a bounded timeout.
func RunDrainHandoff(
	opts DrainHandoffOptions,
	notifier DrainNotifier,
) (DrainHandoffResult, error) {
	if opts.TargetVersion != "" {
		if err := ValidateVersion(opts.TargetVersion); err != nil {
			return DrainHandoffResult{}, fmt.Errorf("drain-handoff target version: %w", err)
		}
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultDrainTimeout
	}
	if opts.PipeName == "" {
		opts.PipeName = DefaultDaemonPipeName
	}
	if notifier == nil {
		notifier = PipeDrainNotifier{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
	defer cancel()
	return notifier.RequestDrain(ctx, opts)
}
