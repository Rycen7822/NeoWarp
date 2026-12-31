// Command neowarp-runner-openhands implements the optional Tier 3-5 OpenHands
// sandbox runner plugin speaking protocol/factoryrunnerv1 over stdio JSONL.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// Server routes factoryrunner.v1 JSON-RPC 2.0 requests to the OpenHands client.
type Server struct {
	client     *Client
	peer       *Peer
	shutdownCh chan struct{}
	stopOnce   sync.Once
}

// NewServer constructs a factoryrunner.v1 JSON-RPC server backed by client.
func NewServer(client *Client) *Server {
	if client == nil {
		client = NewClient(nil)
	}
	return &Server{
		client:     client,
		shutdownCh: make(chan struct{}),
	}
}

// ShutdownCh returns a channel closed when runner.shutdown has been handled.
func (s *Server) ShutdownCh() <-chan struct{} {
	return s.shutdownCh
}

// AttachPeer binds the bidirectional JSON-RPC peer for stream events and secret lookups.
func (s *Server) AttachPeer(peer *Peer) {
	s.peer = peer
	s.client.SetEventEmitter(func(ev StreamEventNotification) {
		_ = peer.Notify(NotificationRunnerStreamEvent, ev)
	})
	s.client.SetSecretLookup(func(ctx context.Context, req SecretLookupParams) (SecretLookupResult, error) {
		var res SecretLookupResult
		err := peer.Call(ctx, MethodHostSecretLookup, req, &res)
		return res, err
	})
}

func dispatchTyped[Req, Res any](
	ctx context.Context,
	params json.RawMessage,
	fn func(context.Context, Req) (Res, error),
) (any, *RPCError) {
	var req Req
	if err := decodeParams(params, &req); err != nil {
		return nil, invalidParamsErr(err)
	}
	res, err := fn(ctx, req)
	if err != nil {
		return nil, internalErr(err)
	}
	return res, nil
}

// Handle dispatches a single factoryrunner.v1 JSON-RPC 2.0 request.
func (s *Server) Handle(ctx context.Context, method string, params json.RawMessage) (any, *RPCError) {
	switch method {
	case MethodRunnerInitialize:
		var req InitializeParams
		if err := decodeParams(params, &req); err != nil {
			return nil, invalidParamsErr(err)
		}
		return s.client.Initialize(ctx, req), nil
	case MethodRunnerPrepareEnv:
		return dispatchTyped(ctx, params, s.client.PrepareEnv)
	case MethodRunnerExecStage:
		return dispatchTyped(ctx, params, s.client.ExecStage)
	case MethodRunnerExecShell:
		return dispatchTyped(ctx, params, s.client.ExecShell)
	case MethodRunnerPause:
		return dispatchTyped(ctx, params, s.client.Pause)
	case MethodRunnerResume:
		return dispatchTyped(ctx, params, s.client.Resume)
	case MethodRunnerExportPatch:
		return dispatchTyped(ctx, params, s.client.ExportPatch)
	case MethodRunnerDestroy:
		return dispatchTyped(ctx, params, s.client.Destroy)
	case MethodRunnerShutdown:
		var req ShutdownParams
		if len(params) > 0 {
			if err := decodeParams(params, &req); err != nil {
				return nil, invalidParamsErr(err)
			}
		}
		res := s.client.Shutdown(ctx, req)
		if s.peer != nil {
			s.peer.RequestShutdown()
		}
		s.stopOnce.Do(func() { close(s.shutdownCh) })
		return res, nil
	default:
		return nil, &RPCError{Code: ErrCodeMethodNotFound, Message: "method not found: " + method}
	}
}

func decodeParams(raw json.RawMessage, out any) error {
	trimmed, ok := trimJSON(raw)
	if !ok {
		return nil
	}
	return json.Unmarshal(trimmed, out)
}

func invalidParamsErr(err error) *RPCError {
	return &RPCError{Code: ErrCodeInvalidParams, Message: err.Error()}
}

func internalErr(err error) *RPCError {
	return &RPCError{Code: ErrCodeInternal, Message: err.Error()}
}

func runServe() int {
	rpcOut := os.Stdout
	os.Stdout = os.Stderr

	srv := NewServer(NewClient(nil))
	peer := NewPeer(os.Stdin, rpcOut, srv.Handle, nil, nil)
	srv.AttachPeer(peer)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	runDone := make(chan error, 1)
	go func() {
		runDone <- peer.Run()
	}()

	select {
	case <-srv.ShutdownCh():
		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		peer.WaitRequests(waitCtx)
		cancel()
		_ = peer.Close()
		return 0
	case <-sigCh:
		srv.client.Shutdown(context.Background(), ShutdownParams{Reason: "signal"})
		_ = peer.Close()
		return 0
	case err := <-runDone:
		srv.client.Shutdown(context.Background(), ShutdownParams{Reason: "eof"})
		if err != nil {
			fmt.Fprintf(os.Stderr, "neowarp-runner-openhands: %v\n", err)
			return 1
		}
		return 0
	}
}

func main() {
	applyDefaultRuntimeLimits(2, 30, 48<<20)
	os.Exit(runServe())
}
