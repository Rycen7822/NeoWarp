package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/runner/mux"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

type serverOptions struct {
	LogWriter         io.Writer
	WatchDebounce     time.Duration
	MaxCoalescedPaths int
	MaxRescanEntries  int
	MaxWatchDirs      int
	MaxReviewBytes    int
	MuxOptions        mux.Options
}

func (o serverOptions) withDefaults() serverOptions {
	if o.LogWriter == nil {
		o.LogWriter = os.Stderr
	}
	if o.WatchDebounce <= 0 {
		o.WatchDebounce = 40 * time.Millisecond
	}
	if o.MaxCoalescedPaths <= 0 {
		o.MaxCoalescedPaths = 256
	}
	if o.MaxRescanEntries <= 0 {
		o.MaxRescanEntries = 10_000
	}
	if o.MaxWatchDirs <= 0 {
		o.MaxWatchDirs = 8192
	}
	if o.MaxReviewBytes <= 0 {
		o.MaxReviewBytes = workspace.MaxReviewBytes
	}
	if o.MuxOptions.LogWriter == nil {
		o.MuxOptions.LogWriter = o.LogWriter
	}
	return o
}

type runnerServer struct {
	opts      serverOptions
	mux       *mux.Mux
	helloDone atomic.Bool
	readSlots chan struct{}
	watches   *watchManager
	jobs      *jobManager
}

func newRunnerServer(rwc io.ReadWriteCloser, opts serverOptions) *runnerServer {
	opts = opts.withDefaults()
	m := mux.New(rwc, opts.MuxOptions)
	s := &runnerServer{
		opts:      opts,
		mux:       m,
		readSlots: make(chan struct{}, workspace.ReviewReadConcurrency),
	}
	s.watches = newWatchManager(s)
	s.jobs = newJobManager(s)
	s.registerHandlers()
	return s
}

func (s *runnerServer) registerHandlers() {
	s.mux.Handle(runnerv1.MethodHello, s.handleHello)
	s.mux.Handle(runnerv1.MethodWatchStart, s.requireHello(s.watches.handleWatchStart))
	s.mux.Handle(runnerv1.MethodWatchStop, s.requireHello(s.watches.handleWatchStop))
	s.mux.HandleStream(runnerv1.MethodFSRead, s.requireHelloStream(s.handleFSRead))
	s.mux.Handle(runnerv1.MethodGitStatus, s.requireHello(s.handleGitStatus))
	s.mux.HandleStream(runnerv1.MethodGitDiff, s.requireHelloStream(s.handleGitDiff))
	s.mux.HandleStream(runnerv1.MethodJobStart, s.requireHelloStream(s.jobs.handleJobStart))
	s.mux.Handle(runnerv1.MethodJobCancel, s.requireHello(s.jobs.handleJobCancel))
	s.mux.Handle(runnerv1.MethodJobStatus, s.requireHello(s.jobs.handleJobStatus))
}

func (s *runnerServer) Serve(ctx context.Context) error {
	defer s.cleanup()
	return s.mux.Serve(ctx)
}

func (s *runnerServer) Start() {
	s.mux.Start()
}

func (s *runnerServer) Close() error {
	err := s.mux.Close()
	s.mux.Wait()
	s.cleanup()
	return err
}

func (s *runnerServer) cleanup() {
	s.watches.closeAll()
	s.jobs.cancelAll()
}

func (s *runnerServer) checkHello() error {
	if !s.helloDone.Load() {
		return &runnerv1.Error{
			Code:    runnerv1.CodeInvalidRequest,
			Message: "runner.hello must be the first request",
		}
	}
	return nil
}

func (s *runnerServer) acceptStream(ch uint16) (*mux.Stream, error) {
	stream, err := s.mux.AcceptChannel(ch)
	if err != nil {
		if errors.Is(err, mux.ErrChannelInUse) {
			return nil, &runnerv1.Error{Code: runnerv1.CodeChannelInUse, Message: err.Error()}
		}
		return nil, &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	}
	return stream, nil
}

func (s *runnerServer) requireHello(fn mux.HandlerFunc) mux.HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		if err := s.checkHello(); err != nil {
			return nil, err
		}
		return fn(ctx, params)
	}
}

func (s *runnerServer) requireHelloStream(fn mux.StreamHandlerFunc) mux.StreamHandlerFunc {
	return func(ctx context.Context, params json.RawMessage, respond func(any) error) error {
		if err := s.checkHello(); err != nil {
			return err
		}
		return fn(ctx, params, respond)
	}
}

func (s *runnerServer) handleHello(_ context.Context, raw json.RawMessage) (any, error) {
	var p runnerv1.HelloParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &runnerv1.Error{
				Code:    runnerv1.CodeInvalidParams,
				Message: "invalid runner.hello params",
			}
		}
	}
	if p.ProtocolVersion != runnerv1.Version1 {
		return nil, &runnerv1.Error{
			Code:    runnerv1.CodeVersion,
			Message: "unsupported protocol version",
		}
	}
	s.helloDone.Store(true)
	return runnerv1.HelloResult{
		ProtocolVersion: runnerv1.Version1,
		Runner:          "neowarp-runner/" + version,
		Capabilities:    []string{"watch", "fs", "git", "jobs"},
		PID:             os.Getpid(),
		MaxFrameBytes:   runnerv1.MaxFrameBytes,
	}, nil
}
