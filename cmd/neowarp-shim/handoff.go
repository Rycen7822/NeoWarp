package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	// DefaultDaemonPipeName is the isolated NeoWarp ADE neowarpd control pipe
	// (distinct from legacy Rust NeoWarp 0.2.x which has no daemon).
	DefaultDaemonPipeName = `\\.\pipe\neowarp-ade-daemon`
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

type drainRPCRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      int            `json:"id"`
	Method  string         `json:"method"`
	Params  drainRPCParams `json:"params"`
}

type drainRPCParams struct {
	Protocol      string `json:"protocol"`
	AppRoot       string `json:"app_root,omitempty"`
	TargetVersion string `json:"target_version,omitempty"`
}

type drainRPCResponse struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Result  struct {
		Drained bool   `json:"drained"`
		Message string `json:"message,omitempty"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// PipeDrainNotifier implements DrainNotifier against the neowarpd IPC endpoint.
// When neowarpd is not running (e.g. standard terminal mode or P1b before P2
// daemon activation), it returns a clean "noop" status so installation proceeds.
type PipeDrainNotifier struct{}

// RequestDrain attempts to signal a running neowarpd instance to drain and hand
// off its SQLite single-writer lock.
func (PipeDrainNotifier) RequestDrain(
	ctx context.Context,
	opts DrainHandoffOptions,
) (DrainHandoffResult, error) {
	pipeName := strings.TrimSpace(opts.PipeName)
	if pipeName == "" {
		pipeName = DefaultDaemonPipeName
	}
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

	req := drainRPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  "daemon.drain_handoff",
		Params: drainRPCParams{
			Protocol:      drainHandoffProtocol,
			AppRoot:       opts.AppRoot,
			TargetVersion: opts.TargetVersion,
		},
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return res, fmt.Errorf("marshal drain request: %w", err)
	}
	payload = append(payload, '\n')
	if _, err := f.Write(payload); err != nil {
		return res, fmt.Errorf("send drain request: %w", err)
	}

	line, err := bufio.NewReader(f).ReadBytes('\n')
	if err != nil {
		return res, fmt.Errorf("read drain response: %w", err)
	}
	var resp drainRPCResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return res, fmt.Errorf("parse drain response: %w", err)
	}
	if resp.Error != nil {
		return res, fmt.Errorf(
			"daemon rejected drain handoff (code %d): %s",
			resp.Error.Code, resp.Error.Message,
		)
	}
	if !resp.Result.Drained {
		return res, errors.New("daemon did not confirm drain handoff completion")
	}

	res.Status = "drained"
	res.Message = resp.Result.Message
	if res.Message == "" {
		res.Message = "neowarpd drained and released DB writer lock"
	}
	return res, nil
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
