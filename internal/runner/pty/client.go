package pty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
	"github.com/egoist/mygo/plugins/terminal/core"
)

// MirrorClientStats reports applied Mirror stream counters for diagnostics.
type MirrorClientStats struct {
	SessionID      string
	Epoch          uint64
	LastSequence   uint64
	Cols           uint16
	Rows           uint16
	FramesApplied  uint64
	ResizesApplied uint64
	FullResyncs    uint64
}

// MirrorClient reconstructs a terminal's VT state from ordered runnerv1 Mirror
// frames, strictly enforcing runnerv1.MirrorCursor epoch/sequence rules and
// applying each frame's authoritative Cols/Rows BEFORE feeding its state bytes.
type MirrorClient struct {
	mu             sync.Mutex
	sessionID      string
	loadOpts       core.LoadOptions
	theme          *core.Theme
	cursor         runnerv1.MirrorCursor
	vt             *core.Session
	cols           uint16
	rows           uint16
	lastSeq        uint64
	framesApplied  uint64
	resizesApplied uint64
	fullResyncs    uint64
	closed         bool
}

// NewMirrorClient constructs a headless MirrorClient for sessionID.
func NewMirrorClient(sessionID string, loadOpts core.LoadOptions, theme *core.Theme) (*MirrorClient, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("%w: empty session_id", ErrInvalidParams)
	}
	if err := core.Load(loadOpts); err != nil {
		return nil, err
	}
	return &MirrorClient{
		sessionID: sessionID,
		loadOpts:  loadOpts,
		theme:     theme,
		cursor:    runnerv1.MirrorCursor{SessionID: sessionID},
	}, nil
}

// Apply validates hdr against runnerv1.MirrorCursor, resizes the local VT to
// (hdr.Cols, hdr.Rows) BEFORE feeding state when dimensions changed, and
// applies state to the local VT emulator.
func (c *MirrorClient) Apply(hdr runnerv1.MirrorFrame, state []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrAttachmentClosed
	}
	if err := c.cursor.Accept(hdr); err != nil {
		return err
	}
	if c.vt == nil {
		sess, err := core.NewSession(core.SessionOptions{
			ID:            c.sessionID,
			Offline:       true,
			Cols:          int(hdr.Cols),
			Rows:          int(hdr.Rows),
			Theme:         c.theme,
			NoExitMessage: true,
			LoadOptions:   c.loadOpts,
		})
		if err != nil {
			return err
		}
		c.vt = sess
		c.cols = hdr.Cols
		c.rows = hdr.Rows
	} else if hdr.Cols != c.cols || hdr.Rows != c.rows {
		if err := c.vt.Resize(int(hdr.Cols), int(hdr.Rows)); err != nil {
			return err
		}
		c.cols = hdr.Cols
		c.rows = hdr.Rows
		c.resizesApplied++
	}
	if len(state) > 0 {
		c.vt.Feed(state)
	}
	c.lastSeq = hdr.Sequence
	c.framesApplied++
	if hdr.Full {
		c.fullResyncs++
	}
	return nil
}

// ApplyPayload decodes a runnerv1 KindMirror frame payload and calls Apply.
func (c *MirrorClient) ApplyPayload(payload []byte) (runnerv1.MirrorFrame, error) {
	hdr, state, err := runnerv1.DecodeMirror(payload)
	if err != nil {
		return runnerv1.MirrorFrame{}, err
	}
	if err := c.Apply(hdr, state); err != nil {
		return hdr, err
	}
	return hdr, nil
}

// Text returns the reconstructed terminal text.
func (c *MirrorClient) Text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vt == nil {
		return ""
	}
	return c.vt.Text()
}

// Title returns the reconstructed OSC 0/2 title.
func (c *MirrorClient) Title() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vt == nil {
		return ""
	}
	return c.vt.Title()
}

// Dimensions returns the currently applied (cols, rows).
func (c *MirrorClient) Dimensions() (uint16, uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cols, c.rows
}

// Epoch returns the current validated epoch.
func (c *MirrorClient) Epoch() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cursor.Epoch()
}

// Stats returns point-in-time client diagnostics.
func (c *MirrorClient) Stats() MirrorClientStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return MirrorClientStats{
		SessionID:      c.sessionID,
		Epoch:          c.cursor.Epoch(),
		LastSequence:   c.lastSeq,
		Cols:           c.cols,
		Rows:           c.rows,
		FramesApplied:  c.framesApplied,
		ResizesApplied: c.resizesApplied,
		FullResyncs:    c.fullResyncs,
	}
}

// Close releases the local headless VT session. Safe to call repeatedly.
func (c *MirrorClient) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	v := c.vt
	c.vt = nil
	c.mu.Unlock()
	if v != nil {
		return v.Close()
	}
	return nil
}

// MirrorStream delivers decoded runnerv1 Mirror frames arriving on an attached
// session channel without ever blocking RPCClient's demultiplexer loop.
type MirrorStream struct {
	SessionID string
	Channel   uint16
	Epoch     uint64

	mu       sync.Mutex
	maxBuf   int
	queue    []WireMirrorFrame
	dropped  uint64
	closed   bool
	notifyCh chan struct{}
	closedCh chan struct{}
}

func newMirrorStream(sessionID string, ch uint16, buf int) *MirrorStream {
	if buf <= 0 {
		buf = 64
	}
	return &MirrorStream{
		SessionID: sessionID,
		Channel:   ch,
		maxBuf:    buf,
		notifyCh:  make(chan struct{}, 1),
		closedCh:  make(chan struct{}),
	}
}

// Next reads the next ordered WireMirrorFrame from the attached stream.
func (ms *MirrorStream) Next(ctx context.Context) (WireMirrorFrame, error) {
	for {
		ms.mu.Lock()
		if len(ms.queue) > 0 {
			f := ms.queue[0]
			ms.queue[0] = WireMirrorFrame{}
			ms.queue = ms.queue[1:]
			if len(ms.queue) == 0 {
				ms.queue = nil
			}
			ms.mu.Unlock()
			return f, nil
		}
		if ms.closed {
			ms.mu.Unlock()
			return WireMirrorFrame{}, io.EOF
		}
		ms.mu.Unlock()

		select {
		case <-ms.notifyCh:
		case <-ms.closedCh:
		case <-ctx.Done():
			return WireMirrorFrame{}, ctx.Err()
		}
	}
}

// Dropped returns the number of stale buffered frames discarded when this
// stream's local consumer stalled past capacity.
func (ms *MirrorStream) Dropped() uint64 {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.dropped
}

// push enqueues f without blocking RPCClient.readLoop so a slow stream can
// never stall Channel 0 JSON-RPC traffic or sibling session channels.
func (ms *MirrorStream) push(f WireMirrorFrame) {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return
	}
	if len(ms.queue) >= ms.maxBuf {
		if f.Header.Full && f.Header.Sequence == 0 {
			// Fresh epoch Full resync supersedes all stale buffered frames.
			ms.dropped += uint64(len(ms.queue))
			ms.queue = []WireMirrorFrame{f}
		} else {
			// Evict oldest frame to remain bounded and non-blocking.
			ms.queue[0] = WireMirrorFrame{}
			ms.queue = append(ms.queue[1:], f)
			ms.dropped++
		}
	} else {
		ms.queue = append(ms.queue, f)
	}
	ms.mu.Unlock()
	signalNonBlocking(ms.notifyCh)
}

func (ms *MirrorStream) close() {
	ms.mu.Lock()
	if ms.closed {
		ms.mu.Unlock()
		return
	}
	ms.closed = true
	close(ms.closedCh)
	ms.mu.Unlock()
}

// RPCClient speaks the runnerv1 binary frame protocol to a ServeConn or
// neowarp-pty-runner -serve process over rw.
type RPCClient struct {
	rw       io.ReadWriter
	writeMu  sync.Mutex
	nextID   atomic.Uint64
	readDone chan struct{}

	mu        sync.Mutex
	closed    bool
	readErr   error
	pending   map[uint64]chan runnerv1.Response
	streams   map[uint16]*MirrorStream
	ptyExited chan runnerv1.PTYExitedParams
	jobExited chan runnerv1.JobExitedParams
}

// NewRPCClient starts the background frame demultiplexer on rw.
func NewRPCClient(rw io.ReadWriter) *RPCClient {
	c := &RPCClient{
		rw:        rw,
		readDone:  make(chan struct{}),
		pending:   make(map[uint64]chan runnerv1.Response),
		streams:   make(map[uint16]*MirrorStream),
		ptyExited: make(chan runnerv1.PTYExitedParams, 16),
		jobExited: make(chan runnerv1.JobExitedParams, 16),
	}
	go c.readLoop()
	return c
}

// PTYExited returns a channel receiving pty.exited server notifications.
func (c *RPCClient) PTYExited() <-chan runnerv1.PTYExitedParams { return c.ptyExited }

// JobExited returns a channel receiving job.exited server notifications.
func (c *RPCClient) JobExited() <-chan runnerv1.JobExitedParams { return c.jobExited }

func (c *RPCClient) readLoop() {
	defer close(c.readDone)
	for {
		frame, err := runnerv1.ReadFrame(c.rw)
		if err != nil {
			c.failAll(err)
			return
		}
		switch frame.Kind {
		case runnerv1.KindControl:
			c.handleControl(frame.Payload)
		case runnerv1.KindMirror:
			hdr, state, err := runnerv1.DecodeMirror(frame.Payload)
			if err != nil {
				continue
			}
			c.mu.Lock()
			ms := c.streams[frame.Channel]
			c.mu.Unlock()
			if ms != nil {
				cp := append([]byte(nil), state...)
				ms.push(WireMirrorFrame{Header: hdr, State: cp})
			}
		case runnerv1.KindClose:
			c.mu.Lock()
			ms := c.streams[frame.Channel]
			delete(c.streams, frame.Channel)
			c.mu.Unlock()
			if ms != nil {
				ms.close()
			}
		}
	}
}

func (c *RPCClient) handleControl(payload []byte) {
	// Distinguish responses (no "method") from server notifications ("method" set).
	var probe struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil {
		return
	}
	if probe.Method != "" {
		var notif runnerv1.Request
		if err := json.Unmarshal(payload, &notif); err != nil {
			return
		}
		switch notif.Method {
		case runnerv1.MethodPTYExited:
			var p runnerv1.PTYExitedParams
			if json.Unmarshal(notif.Params, &p) == nil {
				select {
				case c.ptyExited <- p:
				default:
				}
			}
		case runnerv1.MethodJobExited:
			var p runnerv1.JobExitedParams
			if json.Unmarshal(notif.Params, &p) == nil {
				select {
				case c.jobExited <- p:
				default:
				}
			}
		}
		return
	}

	var resp runnerv1.Response
	if err := json.Unmarshal(payload, &resp); err != nil || resp.ID == nil {
		return
	}
	c.mu.Lock()
	ch := c.pending[*resp.ID]
	delete(c.pending, *resp.ID)
	c.mu.Unlock()
	if ch != nil {
		ch <- resp
	}
}

func (c *RPCClient) failAll(err error) {
	c.mu.Lock()
	c.closed = true
	c.readErr = err
	pending := c.pending
	c.pending = make(map[uint64]chan runnerv1.Response)
	streams := c.streams
	c.streams = make(map[uint16]*MirrorStream)
	c.mu.Unlock()

	for _, ch := range pending {
		close(ch)
	}
	for _, ms := range streams {
		ms.close()
	}
}

func (c *RPCClient) call(ctx context.Context, method string, params any, out any) error {
	id := c.nextID.Add(1)
	var rawParams json.RawMessage
	if params != nil {
		var err error
		rawParams, err = json.Marshal(params)
		if err != nil {
			return err
		}
	}
	reqPayload, err := json.Marshal(runnerv1.Request{
		JSONRPC: runnerv1.JSONRPCVersion,
		ID:      &id,
		Method:  method,
		Params:  rawParams,
	})
	if err != nil {
		return err
	}

	respCh := make(chan runnerv1.Response, 1)
	c.mu.Lock()
	if c.closed {
		err := c.readErr
		c.mu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return err
	}
	c.pending[id] = respCh
	c.mu.Unlock()

	c.writeMu.Lock()
	writeErr := runnerv1.WriteFrame(c.rw, runnerv1.Frame{
		Channel: runnerv1.ChannelControl,
		Kind:    runnerv1.KindControl,
		Payload: reqPayload,
	})
	c.writeMu.Unlock()
	if writeErr != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return writeErr
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			c.mu.Lock()
			err := c.readErr
			c.mu.Unlock()
			if err == nil {
				err = io.EOF
			}
			return err
		}
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			return json.Unmarshal(resp.Result, out)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return ctx.Err()
	}
}

// Hello performs the runner.hello version negotiation handshake.
func (c *RPCClient) Hello(ctx context.Context, clientName string) (runnerv1.HelloResult, error) {
	var res runnerv1.HelloResult
	err := c.call(ctx, runnerv1.MethodHello, runnerv1.HelloParams{
		ProtocolVersion: runnerv1.Version1,
		Client:          clientName,
	}, &res)
	return res, err
}

// OpenPTY opens a persistent PTY session on the runner.
func (c *RPCClient) OpenPTY(ctx context.Context, params runnerv1.PTYOpenParams) (runnerv1.PTYOpenResult, error) {
	var res runnerv1.PTYOpenResult
	err := c.call(ctx, runnerv1.MethodPTYOpen, params, &res)
	return res, err
}

// AttachPTY attaches a MirrorStream on dynamic channel ch.
func (c *RPCClient) AttachPTY(ctx context.Context, sessionID string, ch uint16) (*MirrorStream, error) {
	ms := newMirrorStream(sessionID, ch, 128)
	c.mu.Lock()
	if _, exists := c.streams[ch]; exists {
		c.mu.Unlock()
		return nil, &runnerv1.Error{Code: runnerv1.CodeChannelInUse, Message: "channel already bound locally"}
	}
	c.streams[ch] = ms
	c.mu.Unlock()

	var res runnerv1.PTYAttachResult
	if err := c.call(ctx, runnerv1.MethodPTYAttach, runnerv1.PTYAttachParams{
		SessionID: sessionID,
		Channel:   ch,
	}, &res); err != nil {
		c.mu.Lock()
		delete(c.streams, ch)
		c.mu.Unlock()
		ms.close()
		return nil, err
	}
	ms.Epoch = res.Epoch
	return ms, nil
}

// DetachPTY detaches the Mirror stream on channel ch.
func (c *RPCClient) DetachPTY(ctx context.Context, sessionID string, ch uint16) error {
	err := c.call(ctx, runnerv1.MethodPTYDetach, runnerv1.PTYDetachParams{
		SessionID: sessionID,
		Channel:   ch,
	}, nil)
	c.mu.Lock()
	ms := c.streams[ch]
	delete(c.streams, ch)
	c.mu.Unlock()
	if ms != nil {
		ms.close()
	}
	return err
}

// ResizePTY requests a serialized PTY resize for sessionID.
func (c *RPCClient) ResizePTY(ctx context.Context, sessionID string, cols, rows uint16) error {
	return c.call(ctx, runnerv1.MethodPTYResize, runnerv1.PTYResizeParams{
		SessionID: sessionID,
		Cols:      cols,
		Rows:      rows,
	}, nil)
}

// InputPTY sends UTF-8 text input via pty.input RPC.
func (c *RPCClient) InputPTY(ctx context.Context, sessionID string, data string) error {
	return c.call(ctx, runnerv1.MethodPTYInput, runnerv1.PTYInputParams{
		SessionID: sessionID,
		Data:      data,
	}, nil)
}

// SendRawInput sends arbitrary raw input bytes as a runnerv1 KindData frame on
// an attached session channel.
func (c *RPCClient) SendRawInput(ch uint16, data []byte) error {
	if ch < runnerv1.ChannelFirstDynamic {
		return errors.New("pty: raw input requires dynamic channel")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return runnerv1.WriteFrame(c.rw, runnerv1.Frame{
		Channel: ch,
		Kind:    runnerv1.KindData,
		Payload: data,
	})
}

// JobStatus queries job.status for jobID.
func (c *RPCClient) JobStatus(ctx context.Context, jobID string) (runnerv1.JobStatusResult, error) {
	var res runnerv1.JobStatusResult
	err := c.call(ctx, runnerv1.MethodJobStatus, runnerv1.JobRef{JobID: jobID}, &res)
	return res, err
}

// JobCancel invokes job.cancel with monotonic fenceToken.
func (c *RPCClient) JobCancel(ctx context.Context, jobID string, fenceToken uint64) (runnerv1.JobStatusResult, error) {
	var res runnerv1.JobStatusResult
	err := c.call(ctx, runnerv1.MethodJobCancel, runnerv1.JobRef{
		JobID:      jobID,
		FenceToken: fenceToken,
	}, &res)
	return res, err
}

// WaitClosed blocks until the underlying readLoop exits.
func (c *RPCClient) WaitClosed() { <-c.readDone }
