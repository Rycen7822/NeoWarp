package pty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/runner"
	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

// ServerOptions configures ServeConn behavior for one client connection.
type ServerOptions struct {
	RunnerName string
	QueueOpts  AttachmentOptions
}

type channelBinding struct {
	sessionID  string
	session    *HostSession
	attachment *Attachment
	cancel     context.CancelFunc
	done       chan struct{}
}

type connServer struct {
	mgr        *Manager
	rw         io.ReadWriter
	runnerName string
	queueOpts  AttachmentOptions

	writeMu sync.Mutex

	mu       sync.Mutex
	channels map[uint16]*channelBinding
}

// ServeConn serves runnerv1 frames for one client connection over rw.
// On client disconnect (EOF or context cancellation), ServeConn immediately
// detaches every per-client Mirror bound to this connection while leaving all
// persistent HostSessions inside mgr alive and running.
func ServeConn(ctx context.Context, rw io.ReadWriter, mgr *Manager, opts ServerOptions) error {
	if mgr == nil {
		return fmt.Errorf("%w: nil manager", ErrInvalidParams)
	}
	name := opts.RunnerName
	if name == "" {
		name = "neowarp-pty-runner"
	}
	qOpts := opts.QueueOpts
	if qOpts.MaxQueueFrames <= 0 {
		qOpts.MaxQueueFrames = mgr.DefaultAttachmentOptions().MaxQueueFrames
	}
	if qOpts.MaxQueueBytes <= 0 {
		qOpts.MaxQueueBytes = mgr.DefaultAttachmentOptions().MaxQueueBytes
	}

	s := &connServer{
		mgr:        mgr,
		rw:         rw,
		runnerName: name,
		queueOpts:  qOpts,
		channels:   make(map[uint16]*channelBinding),
	}

	unsub := mgr.SubscribeExit(s.onExitEvent)
	defer unsub()
	defer s.detachAll()

	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()

	for {
		if err := connCtx.Err(); err != nil {
			return err
		}
		frame, err := runnerv1.ReadFrame(rw)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := s.handleFrame(connCtx, frame); err != nil {
			return err
		}
	}
}

func (s *connServer) writeFrame(f runnerv1.Frame) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return runnerv1.WriteFrame(s.rw, f)
}

func (s *connServer) writeResponse(id *uint64, result any, rpcErr *runnerv1.Error) error {
	resp := runnerv1.Response{
		JSONRPC: runnerv1.JSONRPCVersion,
		ID:      id,
		Error:   rpcErr,
	}
	if rpcErr == nil {
		if result == nil {
			resp.Result = json.RawMessage(`{}`)
		} else {
			raw, err := json.Marshal(result)
			if err != nil {
				resp.Error = &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
			} else {
				resp.Result = raw
			}
		}
	}
	payload, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	return s.writeFrame(runnerv1.Frame{
		Channel: runnerv1.ChannelControl,
		Kind:    runnerv1.KindControl,
		Payload: payload,
	})
}

func (s *connServer) writeNotification(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req := runnerv1.Request{
		JSONRPC: runnerv1.JSONRPCVersion,
		Method:  method,
		Params:  raw,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	return s.writeFrame(runnerv1.Frame{
		Channel: runnerv1.ChannelControl,
		Kind:    runnerv1.KindControl,
		Payload: payload,
	})
}

func (s *connServer) onExitEvent(ev ExitEvent) {
	if ev.SessionID != "" {
		_ = s.writeNotification(runnerv1.MethodPTYExited, runnerv1.PTYExitedParams{
			SessionID: ev.SessionID,
			ExitCode:  ev.ExitCode,
		})
	}
	if ev.JobID != "" {
		_ = s.writeNotification(runnerv1.MethodJobExited, runnerv1.JobExitedParams{
			JobID:    ev.JobID,
			State:    string(ev.State),
			ExitCode: ev.ExitCode,
		})
	}
}

func (s *connServer) handleFrame(ctx context.Context, frame runnerv1.Frame) error {
	switch frame.Kind {
	case runnerv1.KindControl:
		return s.handleControl(ctx, frame.Payload)
	case runnerv1.KindData:
		s.mu.Lock()
		b := s.channels[frame.Channel]
		s.mu.Unlock()
		if b != nil && len(frame.Payload) > 0 {
			_ = b.session.WriteInput(ctx, frame.Payload)
		}
		return nil
	case runnerv1.KindClose:
		s.detachChannel(frame.Channel, false)
		return nil
	default:
		return nil
	}
}

func (s *connServer) handleControl(ctx context.Context, payload []byte) error {
	var req runnerv1.Request
	if err := json.Unmarshal(payload, &req); err != nil {
		return s.writeResponse(nil, nil, &runnerv1.Error{
			Code:    runnerv1.CodeParseError,
			Message: err.Error(),
		})
	}
	if req.JSONRPC != runnerv1.JSONRPCVersion || req.Method == "" {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidRequest,
			Message: "invalid JSON-RPC 2.0 request",
		})
	}
	if req.Method == runnerv1.MethodCancelRequest {
		return nil
	}

	switch req.Method {
	case runnerv1.MethodHello:
		return s.handleHello(req)
	case runnerv1.MethodPTYOpen:
		return s.handlePTYOpen(ctx, req)
	case runnerv1.MethodPTYAttach:
		return s.handlePTYAttach(ctx, req)
	case runnerv1.MethodPTYDetach:
		return s.handlePTYDetach(req)
	case runnerv1.MethodPTYResize:
		return s.handlePTYResize(req)
	case runnerv1.MethodPTYInput:
		return s.handlePTYInput(ctx, req)
	case runnerv1.MethodJobStatus:
		return s.handleJobStatus(ctx, req)
	case runnerv1.MethodJobCancel:
		return s.handleJobCancel(ctx, req)
	default:
		if req.ID == nil {
			return nil
		}
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeMethodNotFound,
			Message: fmt.Sprintf("unsupported method %q", req.Method),
		})
	}
}

func (s *connServer) handleHello(req runnerv1.Request) error {
	var params runnerv1.HelloParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return s.writeResponse(req.ID, nil, &runnerv1.Error{
				Code:    runnerv1.CodeInvalidParams,
				Message: err.Error(),
			})
		}
	}
	if params.ProtocolVersion != runnerv1.Version1 {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeVersion,
			Message: fmt.Sprintf("unsupported protocol version %d", params.ProtocolVersion),
		})
	}
	return s.writeResponse(req.ID, runnerv1.HelloResult{
		ProtocolVersion: runnerv1.Version1,
		Runner:          s.runnerName,
		Capabilities:    []string{"pty", "jobs"},
		PID:             os.Getpid(),
		MaxFrameBytes:   runnerv1.MaxFrameBytes,
	}, nil)
}

func (s *connServer) handlePTYOpen(ctx context.Context, req runnerv1.Request) error {
	var params runnerv1.PTYOpenParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: err.Error(),
		})
	}
	if params.SessionID == "" || len(params.SessionID) > runnerv1.MaxSessionIDBytes {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: "invalid session_id",
		})
	}
	hs, err := s.mgr.OpenSession(ctx, OpenOptions{
		SessionID: params.SessionID,
		Argv:      params.Argv,
		Cwd:       params.Cwd,
		Env:       params.Env,
		Cols:      params.Cols,
		Rows:      params.Rows,
	})
	if err != nil {
		return s.writeResponse(req.ID, nil, mapRPCError(err))
	}
	id := hs.Identity()
	return s.writeResponse(req.ID, runnerv1.PTYOpenResult{
		PID:              id.PID,
		ProcessStartTime: id.StartTime,
	}, nil)
}

func (s *connServer) handlePTYAttach(ctx context.Context, req runnerv1.Request) error {
	var params runnerv1.PTYAttachParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: err.Error(),
		})
	}
	if params.SessionID == "" || params.Channel < runnerv1.ChannelFirstDynamic {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: "invalid session_id or channel",
		})
	}
	hs, ok := s.mgr.GetSession(params.SessionID)
	if !ok {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeNotFound,
			Message: fmt.Sprintf("session %q not found", params.SessionID),
		})
	}

	s.mu.Lock()
	if _, busy := s.channels[params.Channel]; busy {
		s.mu.Unlock()
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeChannelInUse,
			Message: fmt.Sprintf("channel %d already in use", params.Channel),
		})
	}
	att, err := hs.Attach(s.queueOpts)
	if err != nil {
		s.mu.Unlock()
		return s.writeResponse(req.ID, nil, mapRPCError(err))
	}
	sendCtx, cancelSend := context.WithCancel(ctx)
	binding := &channelBinding{
		sessionID:  params.SessionID,
		session:    hs,
		attachment: att,
		cancel:     cancelSend,
		done:       make(chan struct{}),
	}
	s.channels[params.Channel] = binding
	s.mu.Unlock()

	// Send pty.attach RPC response BEFORE starting the Mirror sender goroutine
	// so the client receives {epoch} on Channel 0 before Frame 0 on Channel.
	if err := s.writeResponse(req.ID, runnerv1.PTYAttachResult{
		Epoch: att.InitialEpoch(),
	}, nil); err != nil {
		// streamMirror has not been started yet, so clean up directly without
		// waiting on binding.done.
		s.mu.Lock()
		if s.channels[params.Channel] == binding {
			delete(s.channels, params.Channel)
		}
		s.mu.Unlock()
		cancelSend()
		att.Close()
		close(binding.done)
		return err
	}

	go s.streamMirror(sendCtx, params.Channel, binding)
	return nil
}

func (s *connServer) streamMirror(ctx context.Context, ch uint16, b *channelBinding) {
	defer close(b.done)
	for {
		wf, err := b.attachment.Next(ctx)
		if err != nil {
			return
		}
		payload, err := runnerv1.AppendMirror(nil, wf.Header, wf.State)
		if err != nil {
			return
		}
		if err := s.writeFrame(runnerv1.Frame{
			Channel: ch,
			Kind:    runnerv1.KindMirror,
			Payload: payload,
		}); err != nil {
			return
		}
	}
}

func (s *connServer) handlePTYDetach(req runnerv1.Request) error {
	var params runnerv1.PTYDetachParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: err.Error(),
		})
	}
	s.mu.Lock()
	b, ok := s.channels[params.Channel]
	if !ok || b.sessionID != params.SessionID {
		s.mu.Unlock()
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeNotFound,
			Message: fmt.Sprintf("attachment for session %q on channel %d not found", params.SessionID, params.Channel),
		})
	}
	delete(s.channels, params.Channel)
	s.mu.Unlock()

	b.cancel()
	b.attachment.Close()
	<-b.done
	_ = s.writeFrame(runnerv1.Frame{Channel: params.Channel, Kind: runnerv1.KindClose})
	return s.writeResponse(req.ID, struct{}{}, nil)
}

func (s *connServer) handlePTYResize(req runnerv1.Request) error {
	var params runnerv1.PTYResizeParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: err.Error(),
		})
	}
	if params.SessionID == "" || params.Cols == 0 || params.Rows == 0 {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: "invalid session_id or dimensions",
		})
	}
	hs, ok := s.mgr.GetSession(params.SessionID)
	if !ok {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeNotFound,
			Message: fmt.Sprintf("session %q not found", params.SessionID),
		})
	}
	if err := hs.Resize(params.Cols, params.Rows); err != nil {
		return s.writeResponse(req.ID, nil, mapRPCError(err))
	}
	return s.writeResponse(req.ID, struct{}{}, nil)
}

func (s *connServer) handlePTYInput(ctx context.Context, req runnerv1.Request) error {
	var params runnerv1.PTYInputParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: err.Error(),
		})
	}
	hs, ok := s.mgr.GetSession(params.SessionID)
	if !ok {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeNotFound,
			Message: fmt.Sprintf("session %q not found", params.SessionID),
		})
	}
	if err := hs.WriteInput(ctx, []byte(params.Data)); err != nil {
		return s.writeResponse(req.ID, nil, mapRPCError(err))
	}
	return s.writeResponse(req.ID, struct{}{}, nil)
}

func (s *connServer) handleJobStatus(ctx context.Context, req runnerv1.Request) error {
	var params runnerv1.JobRef
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: err.Error(),
		})
	}
	rec, err := s.mgr.JobStatus(ctx, params.JobID)
	if err != nil {
		return s.writeResponse(req.ID, nil, mapRPCError(err))
	}
	return s.writeResponse(req.ID, jobStatusFromRecord(rec), nil)
}

func (s *connServer) handleJobCancel(ctx context.Context, req runnerv1.Request) error {
	var params runnerv1.JobRef
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return s.writeResponse(req.ID, nil, &runnerv1.Error{
			Code:    runnerv1.CodeInvalidParams,
			Message: err.Error(),
		})
	}
	rec, err := s.mgr.CancelJob(ctx, params.JobID, params.FenceToken)
	if err != nil {
		return s.writeResponse(req.ID, nil, mapRPCError(err))
	}
	return s.writeResponse(req.ID, jobStatusFromRecord(rec), nil)
}

func (s *connServer) detachChannel(ch uint16, sendClose bool) {
	s.mu.Lock()
	b, ok := s.channels[ch]
	if ok {
		delete(s.channels, ch)
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	b.cancel()
	b.attachment.Close()
	<-b.done
	if sendClose {
		_ = s.writeFrame(runnerv1.Frame{Channel: ch, Kind: runnerv1.KindClose})
	}
}

func (s *connServer) detachAll() {
	s.mu.Lock()
	all := make([]*channelBinding, 0, len(s.channels))
	for ch, b := range s.channels {
		all = append(all, b)
		delete(s.channels, ch)
	}
	s.mu.Unlock()
	for _, b := range all {
		b.cancel()
		b.attachment.Close()
		<-b.done
	}
}

func jobStatusFromRecord(rec runner.JournalRecord) runnerv1.JobStatusResult {
	return runnerv1.JobStatusResult{
		JobID:            rec.JobID,
		OperationID:      rec.OperationID,
		State:            string(rec.State),
		PID:              rec.PID,
		ProcessStartTime: rec.ProcessStartTime,
		ExitCode:         rec.ExitCode,
	}
}

func mapRPCError(err error) *runnerv1.Error {
	switch {
	case errors.Is(err, runner.ErrJobNotFound), errors.Is(err, ErrSessionNotFound):
		return &runnerv1.Error{Code: runnerv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, runner.ErrStaleFence):
		return &runnerv1.Error{Code: runnerv1.CodeStaleFence, Message: err.Error()}
	case errors.Is(err, ErrInvalidParams), errors.Is(err, ErrSessionExists):
		return &runnerv1.Error{Code: runnerv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, context.Canceled):
		return &runnerv1.Error{Code: runnerv1.CodeCancelled, Message: err.Error()}
	default:
		return &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
	}
}
