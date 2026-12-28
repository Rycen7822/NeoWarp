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
	DataDir       string
	TargetVersion string
	PipeName      string
	Timeout       time.Duration
	Force         bool
}

type DrainHandoffResult struct {
	Protocol                string   `json:"protocol"`
	Status                  string   `json:"status"`
	AppRoot                 string   `json:"app_root,omitempty"`
	TargetVersion           string   `json:"target_version,omitempty"`
	PipeName                string   `json:"pipe_name"`
	RunningBinaryHash       string   `json:"running_binary_hash,omitempty"`
	TargetBinaryHash        string   `json:"target_binary_hash,omitempty"`
	HandoffAccepted         bool     `json:"handoff_accepted,omitempty"`
	DrainingSessionIDs      []string `json:"draining_session_ids,omitempty"`
	DrainingEndpointKind    string   `json:"draining_endpoint_kind,omitempty"`
	DrainingEndpointAddress string   `json:"draining_endpoint_address,omitempty"`
	DrainingEndpointWindows string   `json:"draining_endpoint_windows,omitempty"`
	DrainingEndpointUnix    string   `json:"draining_endpoint_unix,omitempty"`
	Busy                    bool     `json:"busy,omitempty"`
	ActiveChatTurns         int      `json:"active_chat_turns,omitempty"`
	ActiveOrchWorkers       int      `json:"active_orch_workers,omitempty"`
	PendingPrompts          int      `json:"pending_prompts,omitempty"`
	Message                 string   `json:"message"`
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

type shimRPCError struct {
	Code    int
	Message string
}

func (e *shimRPCError) Error() string {
	return fmt.Sprintf("code %d: %s", e.Code, e.Message)
}

type daemonHelloReport struct {
	BinaryHash      string   `json:"binaryHash"`
	BinaryHashSnake string   `json:"binary_hash"`
	Features        []string `json:"features"`
}

func (h daemonHelloReport) binaryHash() string {
	if s := strings.TrimSpace(h.BinaryHash); s != "" {
		return s
	}
	return strings.TrimSpace(h.BinaryHashSnake)
}

type daemonStatusReport struct {
	BinaryHash      string `json:"binaryHash"`
	BinaryHashSnake string `json:"binary_hash"`
}

func (s daemonStatusReport) binaryHash() string {
	if v := strings.TrimSpace(s.BinaryHash); v != "" {
		return v
	}
	return strings.TrimSpace(s.BinaryHashSnake)
}

type daemonDrainReport struct {
	DrainedCleanly          bool     `json:"drained_cleanly"`
	WriterLockReleased      bool     `json:"writer_lock_released"`
	Drained                 bool     `json:"drained"`
	HandoffAccepted         bool     `json:"handoff_accepted,omitempty"`
	DrainingSessionIDs      []string `json:"draining_session_ids,omitempty"`
	DrainingEndpointKind    string   `json:"draining_endpoint_kind,omitempty"`
	DrainingEndpointAddress string   `json:"draining_endpoint_address,omitempty"`
	DrainingEndpointWindows string   `json:"draining_endpoint_windows,omitempty"`
	DrainingEndpointUnix    string   `json:"draining_endpoint_unix,omitempty"`
	Busy                    bool     `json:"busy,omitempty"`
	ActiveChatTurns         int      `json:"active_chat_turns,omitempty"`
	ActiveOrchWorkers       int      `json:"active_orch_workers,omitempty"`
	PendingPrompts          int      `json:"pending_prompts,omitempty"`
	Message                 string   `json:"message,omitempty"`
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
	pipeName := resolveDaemonEndpoint(opts.PipeName, opts.AppRoot, opts.DataDir)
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
	nextID := 1
	helloRaw, err := callPipeRPC(rw, reader, nextID, "rpc.hello", map[string]any{
		"apiVersion": "1",
		"client":     "neowarp-shim",
		"version":    opts.TargetVersion,
	})
	nextID++
	if err != nil {
		return res, fmt.Errorf("daemon hello failed: %w", err)
	}

	var hello daemonHelloReport
	_ = json.Unmarshal(helloRaw, &hello)
	runningHash := hello.binaryHash()
	targetHash := targetDaemonBinaryHash(opts.AppRoot, opts.TargetVersion)
	if !opts.Force && targetHash != "" {
		if runningHash == "" {
			if statusRaw, statusErr := callPipeRPC(rw, reader, nextID, "daemon.status", nil); statusErr == nil {
				var st daemonStatusReport
				if json.Unmarshal(statusRaw, &st) == nil {
					runningHash = st.binaryHash()
				}
			}
			nextID++
		}
		res.RunningBinaryHash = runningHash
		res.TargetBinaryHash = targetHash
		if runningHash != "" && strings.EqualFold(runningHash, targetHash) {
			res.Status = "unchanged"
			res.Message = "neowarpd binary hash unchanged; keeping running daemon without drain"
			return res, nil
		}
	}

	timeoutMs := opts.Timeout.Milliseconds()
	if timeoutMs <= 0 {
		timeoutMs = defaultDrainTimeout.Milliseconds()
	}
	var rawResult json.RawMessage
	if opts.Force {
		rawResult, err = callPipeRPC(rw, reader, nextID, "daemon.drain", map[string]any{
			"timeout_ms": timeoutMs,
			"force":      true,
			"mode":       "force",
		})
		nextID++
	} else if hasFeature(hello.Features, "side-by-side-handoff") {
		rawResult, err = callPipeRPC(rw, reader, nextID, "daemon.drain", map[string]any{
			"timeout_ms": timeoutMs,
			"mode":       "handoff",
			"wait":       false,
		})
		nextID++
		var rpcErr *shimRPCError
		if errors.As(err, &rpcErr) {
			rawResult, err = callPipeRPC(rw, reader, nextID, "daemon.drain", map[string]any{
				"timeout_ms": timeoutMs,
				"mode":       "graceful",
			})
			nextID++
		}
	} else {
		rawResult, err = callPipeRPC(rw, reader, nextID, "daemon.drain", map[string]any{
			"timeout_ms": timeoutMs,
			"mode":       "graceful",
		})
		nextID++
	}
	if err != nil {
		return res, fmt.Errorf("daemon drain failed: %w", err)
	}
	var rep daemonDrainReport
	if err := json.Unmarshal(rawResult, &rep); err != nil {
		return res, fmt.Errorf("parse drain response: %w", err)
	}
	if rep.HandoffAccepted && !opts.Force {
		res.Status = "handoff"
		res.HandoffAccepted = true
		res.Busy = rep.Busy
		res.ActiveChatTurns = rep.ActiveChatTurns
		res.ActiveOrchWorkers = rep.ActiveOrchWorkers
		res.PendingPrompts = rep.PendingPrompts
		res.DrainingSessionIDs = rep.DrainingSessionIDs
		res.DrainingEndpointKind = rep.DrainingEndpointKind
		res.DrainingEndpointAddress = rep.DrainingEndpointAddress
		res.DrainingEndpointWindows = rep.DrainingEndpointWindows
		res.DrainingEndpointUnix = rep.DrainingEndpointUnix
		if res.DrainingEndpointWindows == "" &&
			strings.EqualFold(res.DrainingEndpointKind, "named_pipe") &&
			res.DrainingEndpointAddress != "" {
			res.DrainingEndpointWindows = res.DrainingEndpointAddress
		}
		if res.DrainingEndpointUnix == "" &&
			strings.EqualFold(res.DrainingEndpointKind, "unix") &&
			res.DrainingEndpointAddress != "" {
			res.DrainingEndpointUnix = res.DrainingEndpointAddress
		}
		if res.DrainingEndpointAddress == "" {
			if res.DrainingEndpointWindows != "" {
				res.DrainingEndpointAddress = res.DrainingEndpointWindows
			} else if res.DrainingEndpointUnix != "" {
				res.DrainingEndpointAddress = res.DrainingEndpointUnix
			}
		}
		res.Message = rep.Message
		if res.Message == "" {
			res.Message = "neowarpd entered side-by-side draining handoff mode"
		}
		return res, nil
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

func hasFeature(features []string, want string) bool {
	for _, f := range features {
		if strings.EqualFold(strings.TrimSpace(f), want) {
			return true
		}
	}
	return false
}

func targetDaemonBinaryHash(appRoot, targetVersion string) string {
	root := strings.TrimSpace(appRoot)
	ver := strings.TrimSpace(targetVersion)
	if root == "" || ver == "" {
		return ""
	}
	candidates := []string{"neowarpd", "neowarpd.exe"}
	if runtime.GOOS == "windows" {
		candidates = []string{"neowarpd.exe", "neowarpd"}
	}
	verDir := filepath.Join(root, versionsDirName, ver)
	for _, name := range candidates {
		p := filepath.Join(verDir, name)
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		if sum, err := HashFileSHA256(p); err == nil && sum != "" {
			return strings.ToLower(sum)
		}
	}
	return ""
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
		return nil, &shimRPCError{Code: resp.Error.Code, Message: resp.Error.Message}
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
		clean = strings.ToLower(evalWindowsExistingAncestors(clean))
	}
	sum := sha256.Sum256([]byte(clean))
	return daemonPipePrefix + hex.EncodeToString(sum[:8])
}

func evalWindowsExistingAncestors(clean string) string {
	cur := clean
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil && strings.TrimSpace(resolved) != "" {
			parts := make([]string, 0, 1+len(tail))
			parts = append(parts, filepath.Clean(resolved))
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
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
