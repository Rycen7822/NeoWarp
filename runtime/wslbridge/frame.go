// Package wslbridge implements a multiplexed stdio frame bridge between host neowarpd and WSL2 guest.
package wslbridge

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"sync"
	"sync/atomic"
)

const (
	ProtocolVersion uint8 = 1
	MaxFrameSize          = 2 << 20
	// MaxMCPBodySize caps HTTP MCP bodies at 1 MiB so JSON-encoded frames fit in MaxFrameSize.
	MaxMCPBodySize = 1 << 20

	frameHeaderSize      = 14
	defaultMaxConcurrent = 64
	defaultPushQueueSize = 128
	maxErrorPayloadBytes = 4096
)

type FrameType uint8

const (
	FrameRPCReq       FrameType = 1
	FrameRPCResp      FrameType = 2
	FrameMCPReq       FrameType = 3
	FrameMCPResp      FrameType = 4
	FramePing         FrameType = 5
	FramePong         FrameType = 6
	FrameError        FrameType = 7
	FrameFeedCtrlReq  FrameType = 8
	FrameFeedCtrlResp FrameType = 9
	FrameFeedPush     FrameType = 10
)

var (
	ErrFrameTooLarge      = errors.New("wslbridge: frame payload exceeds max size")
	ErrUnsupportedVersion = errors.New("wslbridge: unsupported frame version")
	ErrInvalidFrameType   = errors.New("wslbridge: invalid frame type")
	ErrMuxClosed          = errors.New("wslbridge: mux closed")
	ErrRemoteError        = errors.New("wslbridge: remote error")
)

type RemoteError struct {
	Message string
}

func (e *RemoteError) Error() string {
	if e == nil || e.Message == "" {
		return ErrRemoteError.Error()
	}
	return fmt.Sprintf("%s: %s", ErrRemoteError.Error(), e.Message)
}

func (e *RemoteError) Unwrap() error { return ErrRemoteError }

type Frame struct {
	Version  uint8
	Type     FrameType
	StreamID uint64
	Payload  []byte
}

type MCPRequestPayload struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    []byte              `json:"body,omitempty"`
}

type MCPResponsePayload struct {
	StatusCode int                 `json:"status_code"`
	Headers    map[string][]string `json:"headers,omitempty"`
	Body       []byte              `json:"body,omitempty"`
}

// ReadyInfo is emitted as one JSON line by GuestBridge once Unix socket and MCP listeners are active.
type ReadyInfo struct {
	UnixSocket string `json:"unix_socket"`
	MCPURL     string `json:"mcp_url"`
}

type FeedCtrlRequest struct {
	Op     string `json:"op"`
	FeedID string `json:"feed_id,omitempty"`
	Params []byte `json:"params,omitempty"`
}

type FeedCtrlResponse struct {
	OK     bool   `json:"ok"`
	Result []byte `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

type FeedPushPayload struct {
	FeedID string `json:"feed_id"`
	Seq    uint64 `json:"seq,omitempty"`
	Data   []byte `json:"data,omitempty"`
}

func isValidFrameType(t FrameType) bool {
	return t >= FrameRPCReq && t <= FrameFeedPush
}

func isResponseFrameType(t FrameType) bool {
	return t == FrameRPCResp || t == FrameMCPResp || t == FrameFeedCtrlResp || t == FramePong || t == FrameError
}

func isPushFrameType(t FrameType) bool {
	return t == FrameFeedPush
}

func defaultResponseType(reqType FrameType) FrameType {
	switch reqType {
	case FrameRPCReq:
		return FrameRPCResp
	case FrameMCPReq:
		return FrameMCPResp
	case FrameFeedCtrlReq:
		return FrameFeedCtrlResp
	case FramePing:
		return FramePong
	default:
		return FrameError
	}
}

func normalizeMaxFrameSize(maxSize int) int {
	if maxSize <= 0 || maxSize > MaxFrameSize {
		return MaxFrameSize
	}
	return maxSize
}

// WriteFrame writes f as a length-prefixed frame, enforcing maxSize.
func WriteFrame(w io.Writer, f Frame, maxSize int) error {
	limit := normalizeMaxFrameSize(maxSize)
	if len(f.Payload) > limit {
		return fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, len(f.Payload), limit)
	}
	version := f.Version
	if version == 0 {
		version = ProtocolVersion
	}
	if version != ProtocolVersion {
		return fmt.Errorf("%w: %d", ErrUnsupportedVersion, version)
	}
	if !isValidFrameType(f.Type) {
		return fmt.Errorf("%w: %d", ErrInvalidFrameType, f.Type)
	}

	var hdr [frameHeaderSize]byte
	hdr[0] = version
	hdr[1] = byte(f.Type)
	binary.BigEndian.PutUint64(hdr[2:10], f.StreamID)
	binary.BigEndian.PutUint32(hdr[10:14], uint32(len(f.Payload)))

	if err := writeFull(w, hdr[:]); err != nil {
		return err
	}
	if len(f.Payload) > 0 {
		if err := writeFull(w, f.Payload); err != nil {
			return err
		}
	}
	return nil
}

func writeFull(w io.Writer, buf []byte) error {
	for len(buf) > 0 {
		n, err := w.Write(buf)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		buf = buf[n:]
	}
	return nil
}

// ReadFrame reads one length-prefixed frame, checking maxSize before allocating payload.
func ReadFrame(r io.Reader, maxSize int) (Frame, error) {
	limit := normalizeMaxFrameSize(maxSize)
	var hdr [frameHeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Frame{}, err
	}
	version := hdr[0]
	if version != ProtocolVersion {
		return Frame{}, fmt.Errorf("%w: %d", ErrUnsupportedVersion, version)
	}
	frameType := FrameType(hdr[1])
	if !isValidFrameType(frameType) {
		return Frame{}, fmt.Errorf("%w: %d", ErrInvalidFrameType, frameType)
	}
	streamID := binary.BigEndian.Uint64(hdr[2:10])
	payloadLen := binary.BigEndian.Uint32(hdr[10:14])
	if uint64(payloadLen) > uint64(limit) {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, payloadLen, limit)
	}

	var payload []byte
	if payloadLen > 0 {
		payload = make([]byte, payloadLen)
		if _, err := io.ReadFull(r, payload); err != nil {
			if errors.Is(err, io.EOF) {
				return Frame{}, io.ErrUnexpectedEOF
			}
			return Frame{}, err
		}
	}
	return Frame{
		Version:  version,
		Type:     frameType,
		StreamID: streamID,
		Payload:  payload,
	}, nil
}

type FrameHandler func(ctx context.Context, req Frame) (Frame, error)

type PushHandler func(frame Frame)

type pushQueue struct {
	mu     sync.Mutex
	buf    []Frame
	head   int
	count  int
	closed bool
	notify chan struct{}
}

func newPushQueue(capacity int) *pushQueue {
	return &pushQueue{
		buf:    make([]Frame, capacity),
		notify: make(chan struct{}, 1),
	}
}

func (q *pushQueue) enqueue(f Frame) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	if q.count == len(q.buf) {
		q.buf[q.head] = f
		q.head = (q.head + 1) % len(q.buf)
	} else {
		tail := (q.head + q.count) % len(q.buf)
		q.buf[tail] = f
		q.count++
	}
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *pushQueue) pop() (Frame, bool) {
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return Frame{}, false
		}
		if q.count > 0 {
			f := q.buf[q.head]
			q.buf[q.head] = Frame{}
			q.head = (q.head + 1) % len(q.buf)
			q.count--
			q.mu.Unlock()
			return f, true
		}
		q.mu.Unlock()
		<-q.notify
	}
}

func (q *pushQueue) close() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	clear(q.buf)
	q.head = 0
	q.count = 0
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func isClosedErr(err error) bool {
	return errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, fs.ErrClosed) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, ErrMuxClosed)
}

func isFrameValidationErr(err error) bool {
	return errors.Is(err, ErrFrameTooLarge) ||
		errors.Is(err, ErrInvalidFrameType) ||
		errors.Is(err, ErrUnsupportedVersion)
}

func validateCallResponse(want FrameType, resp Frame) (Frame, error) {
	if resp.Type == FrameError {
		return Frame{}, &RemoteError{Message: string(resp.Payload)}
	}
	if resp.Type != want {
		return Frame{}, fmt.Errorf("%w: got %d want %d", ErrInvalidFrameType, resp.Type, want)
	}
	return resp, nil
}

// Mux multiplexes concurrent StreamID calls over one stdio stream.
type Mux struct {
	r             io.Reader
	w             io.Writer
	maxFrameSize  int
	maxConcurrent int

	writeSem    chan struct{}
	closeIOOnce sync.Once

	mu           sync.Mutex
	closed       bool
	closedByUser bool
	closeCh      chan struct{}
	closeErr     error
	pending      map[uint64]chan Frame
	nextID       atomic.Uint64
}

func NewMux(r io.Reader, w io.Writer) *Mux {
	return NewMuxWithLimit(r, w, MaxFrameSize)
}

// NewMuxWithLimit creates a Mux with maxFrameSize clamped to MaxFrameSize.
func NewMuxWithLimit(r io.Reader, w io.Writer, maxFrameSize int) *Mux {
	return &Mux{
		r:             r,
		w:             w,
		maxFrameSize:  normalizeMaxFrameSize(maxFrameSize),
		maxConcurrent: defaultMaxConcurrent,
		writeSem:      make(chan struct{}, 1),
		closeCh:       make(chan struct{}),
		pending:       make(map[uint64]chan Frame),
	}
}

// Call sends a request frame with a fresh StreamID and awaits the response, ctx cancel, or teardown.
func (m *Mux) Call(ctx context.Context, frameType FrameType, payload []byte) (Frame, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Frame{}, err
	}
	if !isValidFrameType(frameType) || isResponseFrameType(frameType) || isPushFrameType(frameType) {
		return Frame{}, fmt.Errorf("%w: %d", ErrInvalidFrameType, frameType)
	}
	if len(payload) > m.maxFrameSize {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, len(payload), m.maxFrameSize)
	}

	wantRespType := defaultResponseType(frameType)
	streamID := m.nextID.Add(1)
	respCh := make(chan Frame, 1)

	m.mu.Lock()
	if m.closed {
		err := m.closeErr
		m.mu.Unlock()
		if err == nil {
			err = ErrMuxClosed
		}
		return Frame{}, err
	}
	m.pending[streamID] = respCh
	m.mu.Unlock()

	req := Frame{
		Version:  ProtocolVersion,
		Type:     frameType,
		StreamID: streamID,
		Payload:  payload,
	}
	if err := m.writeFrameContext(ctx, req); err != nil {
		if m.isClosed() {
			select {
			case resp := <-respCh:
				return validateCallResponse(wantRespType, resp)
			default:
			}
		}
		m.deletePending(streamID)
		return Frame{}, err
	}

	select {
	case resp := <-respCh:
		return validateCallResponse(wantRespType, resp)
	case <-m.closeCh:
		select {
		case resp := <-respCh:
			return validateCallResponse(wantRespType, resp)
		default:
		}
		m.deletePending(streamID)
		return Frame{}, m.closedErr()
	case <-ctx.Done():
		m.deletePending(streamID)
		return Frame{}, ctx.Err()
	}
}

func (m *Mux) Ping(ctx context.Context) error {
	_, err := m.Call(ctx, FramePing, nil)
	return err
}

func (m *Mux) SendPush(frameType FrameType, payload []byte) error {
	if !isPushFrameType(frameType) {
		return fmt.Errorf("%w: %d", ErrInvalidFrameType, frameType)
	}
	if len(payload) > m.maxFrameSize {
		return fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, len(payload), m.maxFrameSize)
	}
	if m.isClosed() {
		return m.closedErr()
	}
	return m.writeFrame(Frame{
		Version:  ProtocolVersion,
		Type:     frameType,
		StreamID: 0,
		Payload:  payload,
	})
}

// Serve reads frames, routing responses to waiting Calls and dispatching requests to handler.
// Returns nil on clean EOF or ctx cancellation, and non-nil on protocol or I/O errors.
func (m *Mux) Serve(ctx context.Context, handler FrameHandler) error {
	return m.ServeWithPush(ctx, handler, nil)
}

func (m *Mux) ServeWithPush(ctx context.Context, handler FrameHandler, pushHandler PushHandler) error {
	if ctx == nil {
		ctx = context.Background()
	}
	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()

	var pushQ *pushQueue
	if pushHandler != nil {
		pushQ = newPushQueue(defaultPushQueueSize)
		go func() {
			for {
				f, ok := pushQ.pop()
				if !ok {
					return
				}
				pushHandler(f)
			}
		}()
	}

	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-serveCtx.Done():
			m.failAll(serveCtx.Err())
			_ = m.closeTransport()
		case <-m.closeCh:
			cancelServe()
			_ = m.closeTransport()
		}
	}()

	sem := make(chan struct{}, m.maxConcurrent)
	var wg sync.WaitGroup
	var readErr error

	for {
		frame, err := ReadFrame(m.r, m.maxFrameSize)
		if err != nil {
			readErr = err
			break
		}
		if isResponseFrameType(frame.Type) {
			m.deliverResponse(frame)
			continue
		}
		if isPushFrameType(frame.Type) {
			if pushQ != nil {
				pushQ.enqueue(frame)
			}
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-serveCtx.Done():
			readErr = serveCtx.Err()
			goto teardown
		case <-m.closeCh:
			readErr = ErrMuxClosed
			goto teardown
		}
		wg.Add(1)
		go func(req Frame) {
			defer wg.Done()
			defer func() { <-sem }()
			m.dispatchRequest(serveCtx, req, handler)
		}(frame)
	}

teardown:
	if pushQ != nil {
		pushQ.close()
	}
	if errors.Is(readErr, io.EOF) {
		m.failAll(ErrMuxClosed)
	} else {
		m.failAll(readErr)
	}
	_ = m.closeTransport()
	cancelServe()
	<-watchDone
	wg.Wait()

	if errors.Is(readErr, io.EOF) {
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	if m.isClosedByUser() && isClosedErr(readErr) {
		return nil
	}
	return readErr
}

// Close fails pending calls and closes r/w when they implement io.Closer.
func (m *Mux) Close() error {
	m.mu.Lock()
	m.closedByUser = true
	m.mu.Unlock()
	m.failAll(ErrMuxClosed)
	return m.closeTransport()
}

func (m *Mux) closeTransport() error {
	var firstErr error
	m.closeIOOnce.Do(func() {
		if c, ok := m.w.(io.Closer); ok {
			if err := c.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if c, ok := m.r.(io.Closer); ok {
			if err := c.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

func (m *Mux) dispatchRequest(ctx context.Context, req Frame, handler FrameHandler) {
	if req.Type == FramePing && handler == nil {
		_ = m.writeFrame(Frame{
			Version:  ProtocolVersion,
			Type:     FramePong,
			StreamID: req.StreamID,
			Payload:  req.Payload,
		})
		return
	}
	if handler == nil {
		m.sendError(req.StreamID, "no frame handler registered")
		return
	}
	resp, err := handler(ctx, req)
	if err != nil {
		if ctx.Err() == nil {
			m.sendError(req.StreamID, err.Error())
		}
		return
	}
	if ctx.Err() != nil {
		return
	}
	resp.Version = ProtocolVersion
	resp.StreamID = req.StreamID
	if resp.Type == 0 {
		resp.Type = defaultResponseType(req.Type)
	}
	if !isResponseFrameType(resp.Type) {
		m.sendError(req.StreamID, fmt.Sprintf("%s: %d", ErrInvalidFrameType.Error(), resp.Type))
		return
	}
	if err := m.writeFrame(resp); err != nil {
		if isFrameValidationErr(err) {
			m.sendError(req.StreamID, err.Error())
		}
	}
}

func (m *Mux) sendError(streamID uint64, message string) {
	limit := min(maxErrorPayloadBytes, m.maxFrameSize)
	if len(message) > limit {
		message = message[:limit]
	}
	_ = m.writeFrame(Frame{
		Version:  ProtocolVersion,
		Type:     FrameError,
		StreamID: streamID,
		Payload:  []byte(message),
	})
}

func (m *Mux) writeFrameLocked(f Frame) error {
	if m.isClosed() {
		return m.closedErr()
	}
	err := WriteFrame(m.w, f, m.maxFrameSize)
	if err != nil && !isFrameValidationErr(err) {
		m.failAll(fmt.Errorf("%w: %w", ErrMuxClosed, err))
		_ = m.closeTransport()
	}
	return err
}

func (m *Mux) writeFrame(f Frame) error {
	m.writeSem <- struct{}{}
	defer func() { <-m.writeSem }()
	return m.writeFrameLocked(f)
}

func (m *Mux) writeFrameContext(ctx context.Context, f Frame) error {
	select {
	case m.writeSem <- struct{}{}:
	case <-m.closeCh:
		return m.closedErr()
	case <-ctx.Done():
		return ctx.Err()
	}
	if ctx.Done() == nil {
		defer func() { <-m.writeSem }()
		return m.writeFrameLocked(f)
	}
	done := make(chan error, 1)
	go func() {
		defer func() { <-m.writeSem }()
		done <- m.writeFrameLocked(f)
	}()
	select {
	case err := <-done:
		return err
	case <-m.closeCh:
		return m.closedErr()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Mux) deliverResponse(f Frame) {
	m.mu.Lock()
	ch, ok := m.pending[f.StreamID]
	if ok {
		delete(m.pending, f.StreamID)
	}
	m.mu.Unlock()
	if ok {
		ch <- f
	}
}

func (m *Mux) deletePending(streamID uint64) {
	m.mu.Lock()
	delete(m.pending, streamID)
	m.mu.Unlock()
}

func (m *Mux) failAll(err error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	if err == nil {
		err = ErrMuxClosed
	}
	m.closeErr = err
	for id := range m.pending {
		delete(m.pending, id)
	}
	close(m.closeCh)
	m.mu.Unlock()
}

func (m *Mux) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func (m *Mux) closedErr() error {
	m.mu.Lock()
	err := m.closeErr
	m.mu.Unlock()
	if err == nil {
		return ErrMuxClosed
	}
	return err
}

func (m *Mux) isClosedByUser() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closedByUser
}
