// Package wslbridge implements a multiplexed stdio frame bridge between the
// Windows host daemon and a lightweight Linux guest listener inside WSL2.
package wslbridge

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
)

const (
	// ProtocolVersion is the current wire framing version.
	ProtocolVersion uint8 = 1
	// MaxFrameSize bounds a single frame payload to 2 MiB to prevent OOM.
	MaxFrameSize = 2 << 20
	// MaxMCPBodySize bounds an HTTP MCP request or response body to 1 MiB so
	// its JSON-encoded frame comfortably fits within MaxFrameSize.
	MaxMCPBodySize = 1 << 20

	frameHeaderSize      = 14
	defaultMaxConcurrent = 64
	maxErrorPayloadBytes = 4096
)

// FrameType identifies the kind of multiplexed stdio frame.
type FrameType uint8

const (
	// FrameRPCReq carries a raw JSON-RPC 2.0 request payload from guest to host.
	FrameRPCReq FrameType = 1
	// FrameRPCResp carries a raw JSON-RPC 2.0 response payload from host to guest.
	FrameRPCResp FrameType = 2
	// FrameMCPReq carries a JSON-encoded MCPRequestPayload from guest to host.
	FrameMCPReq FrameType = 3
	// FrameMCPResp carries a JSON-encoded MCPResponsePayload from host to guest.
	FrameMCPResp FrameType = 4
	// FramePing checks bridge liveness over the stdio pipe.
	FramePing FrameType = 5
	// FramePong responds to FramePing with the same StreamID and payload.
	FramePong FrameType = 6
	// FrameError reports a transport or handler failure for a StreamID.
	FrameError FrameType = 7
)

var (
	// ErrFrameTooLarge is returned when a frame payload exceeds the configured cap.
	ErrFrameTooLarge = errors.New("wslbridge: frame payload exceeds max size")
	// ErrUnsupportedVersion is returned when a frame uses an unknown protocol version.
	ErrUnsupportedVersion = errors.New("wslbridge: unsupported frame version")
	// ErrInvalidFrameType is returned when a frame carries an unrecognized FrameType.
	ErrInvalidFrameType = errors.New("wslbridge: invalid frame type")
	// ErrMuxClosed is returned when a Mux call fails because the transport closed.
	ErrMuxClosed = errors.New("wslbridge: mux closed")
	// ErrRemoteError is the sentinel wrapped by RemoteError.
	ErrRemoteError = errors.New("wslbridge: remote error")
)

// RemoteError represents a FrameError returned by the remote peer.
type RemoteError struct {
	Message string
}

// Error implements the error interface.
func (e *RemoteError) Error() string {
	if e == nil || e.Message == "" {
		return ErrRemoteError.Error()
	}
	return fmt.Sprintf("%s: %s", ErrRemoteError.Error(), e.Message)
}

// Unwrap allows errors.Is(err, ErrRemoteError).
func (e *RemoteError) Unwrap() error { return ErrRemoteError }

// Frame is one length-prefixed multiplexed stdio message.
type Frame struct {
	Version  uint8
	Type     FrameType
	StreamID uint64
	Payload  []byte
}

// MCPRequestPayload encapsulates one guest HTTP request to /ade/mcp.
type MCPRequestPayload struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    []byte              `json:"body,omitempty"`
}

// MCPResponsePayload encapsulates one host HTTP response from /ade/mcp.
type MCPResponsePayload struct {
	StatusCode int                 `json:"status_code"`
	Headers    map[string][]string `json:"headers,omitempty"`
	Body       []byte              `json:"body,omitempty"`
}

// ReadyInfo is emitted as a single JSON line by GuestBridge once its Unix
// socket and loopback MCP listeners are ready.
type ReadyInfo struct {
	UnixSocket string `json:"unix_socket"`
	MCPURL     string `json:"mcp_url"`
}

func isValidFrameType(t FrameType) bool {
	return t >= FrameRPCReq && t <= FrameError
}

func isResponseFrameType(t FrameType) bool {
	return t == FrameRPCResp || t == FrameMCPResp || t == FramePong || t == FrameError
}

func defaultResponseType(reqType FrameType) FrameType {
	switch reqType {
	case FrameRPCReq:
		return FrameRPCResp
	case FrameMCPReq:
		return FrameMCPResp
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

// WriteFrame serializes f as a length-prefixed frame to w while enforcing maxSize.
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

// ReadFrame reads one length-prefixed frame from r while enforcing maxSize
// before allocating payload storage.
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

// FrameHandler handles one incoming request frame and returns a response frame.
type FrameHandler func(ctx context.Context, req Frame) (Frame, error)

// Mux multiplexes concurrent in-flight StreamID calls over one stdio stream.
type Mux struct {
	r             io.Reader
	w             io.Writer
	maxFrameSize  int
	maxConcurrent int

	writeMu sync.Mutex

	mu       sync.Mutex
	closed   bool
	closeCh  chan struct{}
	closeErr error
	pending  map[uint64]chan Frame
	nextID   atomic.Uint64
}

// NewMux creates a full-duplex Mux over r and w with the default 2 MiB limit.
func NewMux(r io.Reader, w io.Writer) *Mux {
	return NewMuxWithLimit(r, w, MaxFrameSize)
}

// NewMuxWithLimit creates a full-duplex Mux over r and w with an explicit frame
// payload cap clamped to MaxFrameSize.
func NewMuxWithLimit(r io.Reader, w io.Writer, maxFrameSize int) *Mux {
	return &Mux{
		r:             r,
		w:             w,
		maxFrameSize:  normalizeMaxFrameSize(maxFrameSize),
		maxConcurrent: defaultMaxConcurrent,
		closeCh:       make(chan struct{}),
		pending:       make(map[uint64]chan Frame),
	}
}

// Call sends a request frame with a fresh StreamID and waits for the matching
// response frame, context cancellation, or transport teardown.
func (m *Mux) Call(ctx context.Context, frameType FrameType, payload []byte) (Frame, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !isValidFrameType(frameType) || isResponseFrameType(frameType) {
		return Frame{}, fmt.Errorf("%w: %d", ErrInvalidFrameType, frameType)
	}
	if len(payload) > m.maxFrameSize {
		return Frame{}, fmt.Errorf("%w: %d > %d", ErrFrameTooLarge, len(payload), m.maxFrameSize)
	}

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
	if err := m.writeFrame(req); err != nil {
		m.deletePending(streamID)
		return Frame{}, err
	}

	select {
	case resp := <-respCh:
		if resp.Type == FrameError {
			return Frame{}, &RemoteError{Message: string(resp.Payload)}
		}
		return resp, nil
	case <-m.closeCh:
		select {
		case resp := <-respCh:
			if resp.Type == FrameError {
				return Frame{}, &RemoteError{Message: string(resp.Payload)}
			}
			return resp, nil
		default:
		}
		m.deletePending(streamID)
		m.mu.Lock()
		err := m.closeErr
		m.mu.Unlock()
		if err == nil {
			err = ErrMuxClosed
		}
		return Frame{}, err
	case <-ctx.Done():
		m.deletePending(streamID)
		return Frame{}, ctx.Err()
	}
}

// Ping sends a FramePing and waits for FramePong.
func (m *Mux) Ping(ctx context.Context) error {
	_, err := m.Call(ctx, FramePing, nil)
	return err
}

// Serve reads frames from the transport, delivering response frames to waiting
// Call invocations and dispatching request frames concurrently to handler.
// It returns nil on clean EOF or context cancellation, and non-nil on protocol
// or I/O errors.
func (m *Mux) Serve(ctx context.Context, handler FrameHandler) error {
	if ctx == nil {
		ctx = context.Background()
	}
	serveCtx, cancelServe := context.WithCancel(ctx)
	defer cancelServe()

	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-serveCtx.Done():
			m.failAll(serveCtx.Err())
			if c, ok := m.r.(io.Closer); ok {
				_ = c.Close()
			}
		case <-m.closeCh:
			cancelServe()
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
	if errors.Is(readErr, io.EOF) {
		m.failAll(ErrMuxClosed)
	} else {
		m.failAll(readErr)
	}
	cancelServe()
	<-watchDone
	wg.Wait()

	if errors.Is(readErr, io.EOF) {
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	if m.isClosedByUser() && errors.Is(readErr, io.ErrClosedPipe) {
		return nil
	}
	return readErr
}

// Close tears down the Mux, failing all pending calls and closing underlying
// streams when they implement io.Closer.
func (m *Mux) Close() error {
	m.failAll(ErrMuxClosed)
	var firstErr error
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
		m.sendError(req.StreamID, err.Error())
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
		if errors.Is(err, ErrFrameTooLarge) || errors.Is(err, ErrInvalidFrameType) || errors.Is(err, ErrUnsupportedVersion) {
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

func (m *Mux) writeFrame(f Frame) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	return WriteFrame(m.w, f, m.maxFrameSize)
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

func (m *Mux) isClosedByUser() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed && errors.Is(m.closeErr, ErrMuxClosed)
}
