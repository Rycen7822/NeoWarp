package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// DefaultDaemonPipeName is a sentinel resolved to the per-data-dir neowarpd pipe at runtime.
	DefaultDaemonPipeName = `\\.\pipe\neowarp-ade-daemon`
	daemonPipePrefix      = `\\.\pipe\neowarp-ade-`
	drainHandoffProtocol  = "drain_handoff/v1"
	defaultDrainTimeout   = 5 * time.Second
)

type DrainHandoffOptions struct {
	AppRoot       string
	TargetVersion string
	PipeName      string
	Timeout       time.Duration
	Force         bool
}

type DrainHandoffResult struct {
	Protocol          string `json:"protocol"`
	Status            string `json:"status"`
	AppRoot           string `json:"app_root,omitempty"`
	TargetVersion     string `json:"target_version,omitempty"`
	PipeName          string `json:"pipe_name"`
	Busy              bool   `json:"busy,omitempty"`
	ActiveChatTurns   int    `json:"active_chat_turns,omitempty"`
	ActiveOrchWorkers int    `json:"active_orch_workers,omitempty"`
	PendingPrompts    int    `json:"pending_prompts,omitempty"`
	Message           string `json:"message"`
}

// DrainNotifier asks a running neowarpd instance to stop claiming jobs and release its SQLite writer lock.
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
	Busy               bool   `json:"busy,omitempty"`
	ActiveChatTurns    int    `json:"active_chat_turns,omitempty"`
	ActiveOrchWorkers  int    `json:"active_orch_workers,omitempty"`
	PendingPrompts     int    `json:"pending_prompts,omitempty"`
	Message            string `json:"message,omitempty"`
}

type drainPipeConn interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
}

// PipeDrainNotifier implements DrainNotifier over the neowarpd IPC pipe using only stdlib.
// It returns status "noop" when neowarpd is not running.
type PipeDrainNotifier struct{}

func (PipeDrainNotifier) RequestDrain(
	ctx context.Context,
	opts DrainHandoffOptions,
) (DrainHandoffResult, error) {
	pipeName := resolveDaemonPipeName(opts.PipeName, opts.AppRoot)
	res := DrainHandoffResult{
		Protocol:      drainHandoffProtocol,
		AppRoot:       opts.AppRoot,
		TargetVersion: opts.TargetVersion,
		PipeName:      pipeName,
	}

	conn, err := openDrainPipe(ctx, pipeName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			res.Status = "noop"
			res.Message = "neowarpd not running; no lock handoff required"
			return res, nil
		}
		return res, fmt.Errorf("open daemon pipe %s: %w", pipeName, err)
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	stopWatch := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stopWatch:
		}
	}()
	defer func() {
		close(stopWatch)
		<-watchDone
	}()

	out, err := requestDrainOverStream(conn, opts, res)
	if err != nil && ctx.Err() != nil {
		return out, fmt.Errorf("%w: %v", ctx.Err(), err)
	}
	return out, err
}

func requestDrainOverStream(
	rw io.ReadWriter,
	opts DrainHandoffOptions,
	res DrainHandoffResult,
) (DrainHandoffResult, error) {
	reader := bufio.NewReader(rw)
	if _, err := callPipeRPC(rw, reader, 1, "rpc.hello", map[string]any{
		"apiVersion": "1",
		"client":     "neowarp-shim",
		"version":    opts.TargetVersion,
	}); err != nil {
		return res, fmt.Errorf("daemon hello failed: %w", err)
	}

	timeoutMs := opts.Timeout.Milliseconds()
	if timeoutMs <= 0 {
		timeoutMs = defaultDrainTimeout.Milliseconds()
	}
	drainParams := map[string]any{
		"timeout_ms": timeoutMs,
	}
	if opts.Force {
		drainParams["force"] = true
		drainParams["mode"] = "force"
	} else {
		drainParams["mode"] = "graceful"
	}
	rawResult, err := callPipeRPC(rw, reader, 2, "daemon.drain", drainParams)
	if err != nil {
		return res, fmt.Errorf("daemon drain failed: %w", err)
	}
	var rep daemonDrainReport
	if err := json.Unmarshal(rawResult, &rep); err != nil {
		return res, fmt.Errorf("parse drain response: %w", err)
	}
	if rep.Busy && !opts.Force {
		res.Status = "deferred_busy"
		res.Busy = true
		res.ActiveChatTurns = rep.ActiveChatTurns
		res.ActiveOrchWorkers = rep.ActiveOrchWorkers
		res.PendingPrompts = rep.PendingPrompts
		res.Message = rep.Message
		if res.Message == "" {
			res.Message = fmt.Sprintf(
				"neowarpd busy (chat_turns=%d, orch_workers=%d, pending_prompts=%d); drain deferred",
				rep.ActiveChatTurns, rep.ActiveOrchWorkers, rep.PendingPrompts,
			)
		}
		return res, nil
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
	w io.Writer,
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
	if _, err := w.Write(payload); err != nil {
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

func resolveShimDataDir(appRoot string) string {
	dataDir := strings.TrimSpace(os.Getenv(envDataDir))
	if dataDir == "" {
		dataDir = detectPortableDataDir(appRoot)
	}
	if dataDir == "" {
		base, err := os.UserConfigDir()
		if err != nil || base == "" {
			base = os.TempDir()
		}
		dataDir = filepath.Join(base, "neowarp-ade")
	}
	return dataDir
}

func resolveDaemonPipeName(explicitPipe, appRoot string) string {
	trimmed := strings.TrimSpace(explicitPipe)
	if trimmed != "" && trimmed != DefaultDaemonPipeName {
		return trimmed
	}
	dataDir := resolveShimDataDir(appRoot)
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
