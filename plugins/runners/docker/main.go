// Command neowarp-runner-docker implements the optional Tier 3 Docker container
// sandbox runner plugin speaking protocol/factoryrunnerv1 over stdio JSONL.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Plugin bridges factoryrunner.v1 JSON-RPC 2.0 requests to a DockerRunner instance.
type Plugin struct {
	runner     *DockerRunner
	server     atomic.Pointer[RPCServer]
	shutdownCh chan struct{}
	stopOnce   sync.Once
}

// NewPlugin creates a Docker runner plugin controller backed by exec.
func NewPlugin(exec DockerExecutor) *Plugin {
	p := &Plugin{
		shutdownCh: make(chan struct{}),
	}
	p.runner = NewDockerRunner(exec, p.emitStreamEvent)
	return p
}

// AttachServer binds an RPCServer to p for outbound runner.stream_event notifications.
func (p *Plugin) AttachServer(srv *RPCServer) {
	p.server.Store(srv)
}

func dispatchTyped[Req, Res any](
	ctx context.Context,
	raw json.RawMessage,
	name string,
	errCode int,
	fn func(context.Context, Req) (Res, error),
) (any, *RPCError) {
	var params Req
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid " + name + " params: " + err.Error()}
	}
	res, err := fn(ctx, params)
	if err != nil {
		return nil, &RPCError{Code: errCode, Message: err.Error()}
	}
	return res, nil
}

// HandleRPC dispatches one factoryrunner.v1 JSON-RPC 2.0 request.
func (p *Plugin) HandleRPC(ctx context.Context, method string, raw json.RawMessage) (any, *RPCError) {
	switch method {
	case MethodRunnerInitialize:
		var params InitializeParams
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &params); err != nil {
				return nil, &RPCError{Code: ErrCodeInvalidParams, Message: "invalid initialize params: " + err.Error()}
			}
		}
		return p.runner.Initialize(ctx, params), nil
	case MethodRunnerPrepareEnv:
		return dispatchTyped(ctx, raw, "prepare_env", ErrCodeInvalidParams, p.runner.PrepareEnv)
	case MethodRunnerExecStage:
		return dispatchTyped(ctx, raw, "exec_stage", ErrCodeInternal, p.runner.ExecStage)
	case MethodRunnerExecShell:
		return dispatchTyped(ctx, raw, "exec_shell", ErrCodeInternal, p.runner.ExecShell)
	case MethodRunnerPause, MethodRunnerResume:
		return nil, &RPCError{Code: ErrCodeUnsupported, Message: "docker runner does not support pause/resume"}
	case MethodRunnerExportPatch:
		return dispatchTyped(ctx, raw, "export_patch", ErrCodeInternal, p.runner.ExportPatch)
	case MethodRunnerDestroy:
		return dispatchTyped(ctx, raw, "destroy", ErrCodeInternal, p.runner.Destroy)
	case MethodRunnerShutdown:
		var params ShutdownParams
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &params)
		}
		timeout := 3 * time.Second
		if params.TimeoutMs > 0 {
			timeout = time.Duration(params.TimeoutMs) * time.Millisecond
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), timeout)
		_ = p.runner.Shutdown(shutCtx)
		cancel()
		p.stopOnce.Do(func() { close(p.shutdownCh) })
		return ShutdownResult{OK: true}, nil
	default:
		return nil, &RPCError{Code: ErrCodeMethodNotFound, Message: "method not found: " + method}
	}
}

func (p *Plugin) emitStreamEvent(ev StreamEventNotification) {
	srv := p.server.Load()
	if srv == nil {
		return
	}
	_ = srv.Notify(NotificationRunnerStreamEvent, ev)
}

func serveStreams(r io.Reader, w io.Writer, exec DockerExecutor) int {
	plugin := NewPlugin(exec)
	srv := NewRPCServer(r, w, plugin.HandleRPC)
	plugin.AttachServer(srv)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	runDone := make(chan error, 1)
	go func() {
		runDone <- srv.Run()
	}()

	select {
	case <-plugin.shutdownCh:
		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		srv.WaitRequests(waitCtx)
		cancel()
		_ = srv.Close()
		return 0
	case <-sigCh:
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = plugin.runner.Shutdown(shutCtx)
		cancel()
		_ = srv.Close()
		return 0
	case err := <-runDone:
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = plugin.runner.Shutdown(shutCtx)
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "neowarp-runner-docker exited with error: %v\n", err)
			return 1
		}
		return 0
	}
}

func main() {
	applyDefaultRuntimeLimits(2, 30, 48<<20)
	if len(os.Args) > 1 {
		switch strings.ToLower(strings.TrimSpace(os.Args[1])) {
		case "version", "--version", "-v":
			fmt.Printf("neowarp-runner-docker %s (protocol factoryrunner.v%d)\n", RunnerVersion, ProtocolVersion)
			return
		case "serve":
		default:
			fmt.Fprintf(os.Stderr, "usage: neowarp-runner-docker [serve|version]\n")
			os.Exit(2)
		}
	}

	rpcOut := os.Stdout
	os.Stdout = os.Stderr
	os.Exit(serveStreams(os.Stdin, rpcOut, CLIDockerExecutor{}))
}
