// Package mux implements a full-duplex single-stream binary frame multiplexer
// over an io.ReadWriteCloser (such as wsl.exe stdio) using protocol/runnerv1.
// Channel 0 carries bounded JSON-RPC 2.0 control messages; dynamic channels
// (>= 16) carry raw binary Data/Mirror/Close streams with per-channel backpressure.
package mux

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/runnerv1"
)

// Mux lifecycle and protocol errors.
var (
	ErrClosed            = errors.New("mux: connection closed")
	ErrControlOversize   = errors.New("mux: control message exceeds MaxControlBytes")
	ErrTooManyChannels   = errors.New("mux: no free dynamic channel IDs")
	ErrInvalidResponseID = errors.New("mux: response missing id")
)

// Default mux limits.
const (
	DefaultMaxControlBytes       = runnerv1.MaxFrameBytes
	DefaultMaxConcurrentRequests = 32
	DefaultRequestTimeout        = 30 * time.Second
)

// Options configures bounds, deadlines, and stderr logging for a Mux.
type Options struct {
	// MaxControlBytes bounds Channel 0 JSON-RPC payloads (clamped to <= runnerv1.MaxFrameBytes).
	MaxControlBytes int
	// MaxConcurrentRequests limits concurrent incoming RPC handlers.
	MaxConcurrentRequests int
	// RequestTimeout sets the default deadline applied to incoming requests and
	// outgoing calls whose context has no deadline. Negative disables the default.
	RequestTimeout time.Duration
	// DefaultStreamOptions sets default inbound queue limits for dynamic channels.
	DefaultStreamOptions StreamOptions
	// LogWriter receives diagnostic/error logs (defaults to os.Stderr; never stdout).
	LogWriter io.Writer
	// OnClose is invoked once after the transport closes.
	OnClose func(error)
}

func (o Options) withDefaults() Options {
	if o.MaxControlBytes <= 0 || o.MaxControlBytes > runnerv1.MaxFrameBytes {
		o.MaxControlBytes = DefaultMaxControlBytes
	}
	if o.MaxConcurrentRequests <= 0 {
		o.MaxConcurrentRequests = DefaultMaxConcurrentRequests
	}
	if o.RequestTimeout == 0 {
		o.RequestTimeout = DefaultRequestTimeout
	}
	o.DefaultStreamOptions = o.DefaultStreamOptions.withDefaults()
	if o.LogWriter == nil {
		o.LogWriter = os.Stderr
	}
	return o
}

// HandlerFunc handles one incoming JSON-RPC request on Channel 0.
type HandlerFunc func(ctx context.Context, params json.RawMessage) (any, error)

// StreamHandlerFunc handles an incoming JSON-RPC request that responds on
// Channel 0 before streaming raw bytes on a dynamic channel. Calling respond
// sends the JSON-RPC result immediately; returning an error before respond
// sends a JSON-RPC error response.
type StreamHandlerFunc func(ctx context.Context, params json.RawMessage, respond func(any) error) error

// NotificationFunc handles an incoming JSON-RPC notification (ID == nil).
type NotificationFunc func(ctx context.Context, params json.RawMessage)

type stdioTransport struct {
	r      io.Reader
	w      io.Writer
	closer io.Closer
}

// NewStdioTransport adapts separate reader/writer streams (e.g. os.Stdin/os.Stdout
// or child process pipes) into an io.ReadWriteCloser for protocol-only I/O.
func NewStdioTransport(r io.Reader, w io.Writer, closer io.Closer) io.ReadWriteCloser {
	return &stdioTransport{r: r, w: w, closer: closer}
}

func (t *stdioTransport) Read(p []byte) (int, error)  { return t.r.Read(p) }
func (t *stdioTransport) Write(p []byte) (int, error) { return t.w.Write(p) }
func (t *stdioTransport) Close() error {
	if t.closer != nil {
		return t.closer.Close()
	}
	return nil
}

type pendingCall struct {
	ch chan runnerv1.Response
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *uint64         `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *runnerv1.Error `json:"error,omitempty"`
}

// Mux multiplexes JSON-RPC 2.0 control messages (channel 0) and binary dynamic
// channels (>= 16) over a single framed io.ReadWriteCloser.
type Mux struct {
	rwc    io.ReadWriteCloser
	opts   Options
	logger *log.Logger

	writeMu sync.Mutex

	startOnce sync.Once
	closeOnce sync.Once
	done      chan struct{}

	errMu    sync.RWMutex
	closeErr error

	nextReqID atomic.Uint64

	pendingMu sync.Mutex
	pending   map[uint64]*pendingCall

	handlerMu     sync.RWMutex
	handlers      map[string]HandlerFunc
	streamHandler map[string]StreamHandlerFunc
	notifHandler  map[string]NotificationFunc

	inflightMu sync.Mutex
	inflight   map[uint64]context.CancelFunc
	sem        chan struct{}
	handlerWG  sync.WaitGroup

	chanMu   sync.Mutex
	channels map[uint16]*Stream
	nextChan uint16

	baseCtx    context.Context
	baseCancel context.CancelFunc
}

// New constructs a Mux over rwc. Register handlers before calling Start or Serve.
func New(rwc io.ReadWriteCloser, opts Options) *Mux {
	opts = opts.withDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	return &Mux{
		rwc:           rwc,
		opts:          opts,
		logger:        log.New(opts.LogWriter, "neowarp-mux: ", log.LstdFlags),
		done:          make(chan struct{}),
		pending:       make(map[uint64]*pendingCall),
		handlers:      make(map[string]HandlerFunc),
		streamHandler: make(map[string]StreamHandlerFunc),
		notifHandler:  make(map[string]NotificationFunc),
		inflight:      make(map[uint64]context.CancelFunc),
		sem:           make(chan struct{}, opts.MaxConcurrentRequests),
		channels:      make(map[uint16]*Stream),
		nextChan:      runnerv1.ChannelFirstDynamic,
		baseCtx:       ctx,
		baseCancel:    cancel,
	}
}

// Handle registers a request handler for method.
func (m *Mux) Handle(method string, fn HandlerFunc) {
	m.handlerMu.Lock()
	m.handlers[method] = fn
	delete(m.streamHandler, method)
	m.handlerMu.Unlock()
}

// HandleStream registers a streaming request handler for method.
func (m *Mux) HandleStream(method string, fn StreamHandlerFunc) {
	m.handlerMu.Lock()
	m.streamHandler[method] = fn
	delete(m.handlers, method)
	m.handlerMu.Unlock()
}

// HandleNotification registers a notification handler for method.
func (m *Mux) HandleNotification(method string, fn NotificationFunc) {
	m.handlerMu.Lock()
	m.notifHandler[method] = fn
	m.handlerMu.Unlock()
}

// Context returns a context cancelled when the Mux closes.
func (m *Mux) Context() context.Context { return m.baseCtx }

// Done returns a channel closed once the read loop terminates.
func (m *Mux) Done() <-chan struct{} { return m.done }

// Err returns the error that closed the Mux, or nil after a clean EOF/Close.
func (m *Mux) Err() error {
	m.errMu.RLock()
	defer m.errMu.RUnlock()
	return m.closeErr
}

// Start launches the frame read loop if it has not already started.
func (m *Mux) Start() {
	m.startOnce.Do(func() {
		go m.readLoop()
	})
}

// Serve runs the mux until ctx is cancelled or the transport closes, waiting
// for in-flight handlers to finish before returning.
func (m *Mux) Serve(ctx context.Context) error {
	m.Start()
	select {
	case <-ctx.Done():
		_ = m.Close()
		<-m.done
		m.handlerWG.Wait()
		return ctx.Err()
	case <-m.done:
		m.handlerWG.Wait()
		return m.Err()
	}
}

// Wait blocks until the read loop exits and all active handlers complete.
func (m *Mux) Wait() {
	<-m.done
	m.handlerWG.Wait()
}

// Close closes the underlying transport, cancels in-flight handlers, and
// unblocks pending calls and streams. It is idempotent.
func (m *Mux) Close() error {
	var err error
	m.closeOnce.Do(func() {
		m.baseCancel()
		err = m.rwc.Close()
	})
	return err
}

// AllocChannel allocates a free dynamic channel ID (>= 16) and registers its Stream.
func (m *Mux) AllocChannel(opts ...StreamOptions) (*Stream, error) {
	so := m.opts.DefaultStreamOptions
	if len(opts) > 0 {
		so = opts[0].withDefaults()
	}
	m.chanMu.Lock()
	defer m.chanMu.Unlock()

	const totalDynamic = int(0xFFFF) - int(runnerv1.ChannelFirstDynamic) + 1
	for range totalDynamic {
		ch := m.nextChan
		if m.nextChan == 0xFFFF {
			m.nextChan = runnerv1.ChannelFirstDynamic
		} else {
			m.nextChan++
		}
		if _, busy := m.channels[ch]; !busy {
			s := newStream(m, ch, so)
			m.channels[ch] = s
			return s, nil
		}
	}
	return nil, ErrTooManyChannels
}

// AcceptChannel registers a requester-supplied dynamic channel ID (>= 16).
// Returns runnerv1.ErrChannel if ch < 16, or ErrChannelInUse if already active.
func (m *Mux) AcceptChannel(ch uint16, opts ...StreamOptions) (*Stream, error) {
	if ch < runnerv1.ChannelFirstDynamic {
		return nil, fmt.Errorf("%w: %d", runnerv1.ErrChannel, ch)
	}
	so := m.opts.DefaultStreamOptions
	if len(opts) > 0 {
		so = opts[0].withDefaults()
	}
	m.chanMu.Lock()
	defer m.chanMu.Unlock()
	if _, busy := m.channels[ch]; busy {
		return nil, fmt.Errorf("%w: channel %d", ErrChannelInUse, ch)
	}
	s := newStream(m, ch, so)
	m.channels[ch] = s
	return s, nil
}

func (m *Mux) unregisterChannel(ch uint16, s *Stream) {
	m.chanMu.Lock()
	if cur, ok := m.channels[ch]; ok && cur == s {
		delete(m.channels, ch)
	}
	m.chanMu.Unlock()
}

// Call invokes a JSON-RPC 2.0 request on Channel 0 and decodes the result into out.
// If ctx is cancelled while awaiting a response, mux sends $/cancelRequest to the peer.
func (m *Mux) Call(ctx context.Context, method string, params, out any) error {
	m.Start()
	if ctx == nil {
		ctx = context.Background()
	}
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && m.opts.RequestTimeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, m.opts.RequestTimeout)
		defer cancel()
	}

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("mux: marshal %s params: %w", method, err)
		}
		rawParams = b
	}

	id := m.nextReqID.Add(1)
	pc := &pendingCall{ch: make(chan runnerv1.Response, 1)}
	m.pendingMu.Lock()
	select {
	case <-m.done:
		m.pendingMu.Unlock()
		return m.closeErrOrClosed()
	default:
		m.pending[id] = pc
	}
	m.pendingMu.Unlock()

	req := runnerv1.Request{
		JSONRPC: runnerv1.JSONRPCVersion,
		ID:      &id,
		Method:  method,
		Params:  rawParams,
	}
	if err := m.writeControl(req); err != nil {
		m.removePending(id)
		return err
	}

	select {
	case resp, ok := <-pc.ch:
		if !ok {
			return m.closeErrOrClosed()
		}
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 && string(resp.Result) != "null" {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("mux: unmarshal %s result: %w", method, err)
			}
		}
		return nil

	case <-ctx.Done():
		m.removePending(id)
		_ = m.Notify(context.Background(), runnerv1.MethodCancelRequest, runnerv1.CancelParams{ID: id})
		return ctx.Err()

	case <-m.done:
		m.removePending(id)
		return m.closeErrOrClosed()
	}
}

// Notify sends a JSON-RPC 2.0 notification (no ID) on Channel 0.
func (m *Mux) Notify(ctx context.Context, method string, params any) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return fmt.Errorf("mux: marshal %s notification: %w", method, err)
		}
		rawParams = b
	}
	return m.writeControl(runnerv1.Request{
		JSONRPC: runnerv1.JSONRPCVersion,
		Method:  method,
		Params:  rawParams,
	})
}

func (m *Mux) removePending(id uint64) *pendingCall {
	m.pendingMu.Lock()
	pc := m.pending[id]
	delete(m.pending, id)
	m.pendingMu.Unlock()
	return pc
}

func (m *Mux) writeControl(msg any) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if len(payload) > m.opts.MaxControlBytes {
		return fmt.Errorf("%w: %d > %d", ErrControlOversize, len(payload), m.opts.MaxControlBytes)
	}
	return m.writeFrame(runnerv1.Frame{
		Channel: runnerv1.ChannelControl,
		Kind:    runnerv1.KindControl,
		Payload: payload,
	})
}

func (m *Mux) writeFrame(f runnerv1.Frame) error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	select {
	case <-m.done:
		return m.closeErrOrClosed()
	default:
	}
	return runnerv1.WriteFrame(m.rwc, f)
}

func (m *Mux) readLoop() {
	var loopErr error
	defer func() {
		if loopErr != nil && !errors.Is(loopErr, io.EOF) {
			m.errMu.Lock()
			m.closeErr = loopErr
			m.errMu.Unlock()
		}
		m.baseCancel()
		close(m.done)
		m.cancelAllInflight()
		m.failAllPending()
		if m.opts.OnClose != nil {
			m.opts.OnClose(m.Err())
		}
	}()

	for {
		frame, err := runnerv1.ReadFrame(m.rwc)
		if err != nil {
			loopErr = err
			return
		}
		if frame.Channel == runnerv1.ChannelControl {
			if len(frame.Payload) > m.opts.MaxControlBytes {
				m.logger.Printf("control frame oversize: %d > %d", len(frame.Payload), m.opts.MaxControlBytes)
				_ = m.writeControl(runnerv1.Response{
					JSONRPC: runnerv1.JSONRPCVersion,
					Error: &runnerv1.Error{
						Code:    runnerv1.CodeTooLarge,
						Message: ErrControlOversize.Error(),
					},
				})
				continue
			}
			m.handleControl(frame.Payload)
			continue
		}

		m.chanMu.Lock()
		stream := m.channels[frame.Channel]
		m.chanMu.Unlock()
		if stream == nil {
			if frame.Kind != runnerv1.KindClose {
				m.logger.Printf("dropping %s frame on unregistered channel %d", frame.Kind, frame.Channel)
			}
			continue
		}
		stream.push(frame)
	}
}

func (m *Mux) handleControl(payload []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		m.logger.Printf("invalid json-rpc payload: %v", err)
		_ = m.writeControl(runnerv1.Response{
			JSONRPC: runnerv1.JSONRPCVersion,
			Error: &runnerv1.Error{
				Code:    runnerv1.CodeParseError,
				Message: "invalid JSON",
			},
		})
		return
	}
	if env.JSONRPC != runnerv1.JSONRPCVersion {
		if env.Method != "" || env.ID != nil {
			_ = m.writeControl(runnerv1.Response{
				JSONRPC: runnerv1.JSONRPCVersion,
				ID:      env.ID,
				Error: &runnerv1.Error{
					Code:    runnerv1.CodeInvalidRequest,
					Message: "unsupported jsonrpc version",
				},
			})
		}
		return
	}

	if env.Method == "" {
		if env.ID == nil {
			m.logger.Printf("dropping response with null id")
			return
		}
		pc := m.removePending(*env.ID)
		if pc != nil {
			pc.ch <- runnerv1.Response{
				JSONRPC: env.JSONRPC,
				ID:      env.ID,
				Result:  env.Result,
				Error:   env.Error,
			}
		}
		return
	}

	if env.Method == runnerv1.MethodCancelRequest {
		var cp runnerv1.CancelParams
		if err := json.Unmarshal(env.Params, &cp); err == nil {
			m.cancelInflight(cp.ID)
		}
		return
	}

	if env.ID == nil {
		m.dispatchNotification(env.Method, env.Params)
		return
	}
	m.dispatchRequest(*env.ID, env.Method, env.Params)
}

func (m *Mux) dispatchNotification(method string, params json.RawMessage) {
	m.handlerMu.RLock()
	fn := m.notifHandler[method]
	m.handlerMu.RUnlock()
	if fn == nil {
		return
	}
	m.handlerWG.Add(1)
	go func() {
		defer m.handlerWG.Done()
		defer m.recoverHandler(method, nil)
		fn(m.baseCtx, params)
	}()
}

func (m *Mux) dispatchRequest(id uint64, method string, params json.RawMessage) {
	m.handlerMu.RLock()
	stdFn := m.handlers[method]
	streamFn := m.streamHandler[method]
	m.handlerMu.RUnlock()

	if stdFn == nil && streamFn == nil {
		m.sendError(id, &runnerv1.Error{
			Code:    runnerv1.CodeMethodNotFound,
			Message: fmt.Sprintf("method not found: %s", method),
		})
		return
	}

	select {
	case m.sem <- struct{}{}:
	default:
		m.sendError(id, &runnerv1.Error{
			Code:    runnerv1.CodeInternalError,
			Message: "too many concurrent requests",
		})
		return
	}

	var reqCtx context.Context
	var cancel context.CancelFunc
	if m.opts.RequestTimeout > 0 {
		reqCtx, cancel = context.WithTimeout(m.baseCtx, m.opts.RequestTimeout)
	} else {
		reqCtx, cancel = context.WithCancel(m.baseCtx)
	}

	m.inflightMu.Lock()
	m.inflight[id] = cancel
	m.inflightMu.Unlock()

	m.handlerWG.Add(1)
	go func() {
		defer func() {
			m.removeInflight(id)
			cancel()
			<-m.sem
			m.handlerWG.Done()
		}()
		defer m.recoverHandler(method, &id)

		if streamFn != nil {
			responded := false
			respond := func(res any) error {
				if responded {
					return nil
				}
				responded = true
				return m.sendResult(id, res)
			}
			if err := streamFn(reqCtx, params, respond); err != nil && !responded {
				m.sendError(id, mapHandlerError(err))
			} else if !responded {
				_ = m.sendResult(id, nil)
			}
			return
		}

		res, err := stdFn(reqCtx, params)
		if err != nil {
			m.sendError(id, mapHandlerError(err))
			return
		}
		_ = m.sendResult(id, res)
	}()
}

func (m *Mux) recoverHandler(method string, id *uint64) {
	if r := recover(); r != nil {
		m.logger.Printf("panic in handler %s: %v", method, r)
		if id != nil {
			m.sendError(*id, &runnerv1.Error{
				Code:    runnerv1.CodeInternalError,
				Message: "internal handler panic",
			})
		}
	}
}

func (m *Mux) sendResult(id uint64, res any) error {
	var raw json.RawMessage
	if res == nil {
		raw = json.RawMessage("{}")
	} else {
		b, err := json.Marshal(res)
		if err != nil {
			m.sendError(id, &runnerv1.Error{
				Code:    runnerv1.CodeInternalError,
				Message: fmt.Sprintf("marshal result: %v", err),
			})
			return err
		}
		raw = b
	}
	return m.writeControl(runnerv1.Response{
		JSONRPC: runnerv1.JSONRPCVersion,
		ID:      &id,
		Result:  raw,
	})
}

func (m *Mux) sendError(id uint64, rpcErr *runnerv1.Error) {
	_ = m.writeControl(runnerv1.Response{
		JSONRPC: runnerv1.JSONRPCVersion,
		ID:      &id,
		Error:   rpcErr,
	})
}

func mapHandlerError(err error) *runnerv1.Error {
	var rpcErr *runnerv1.Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	switch {
	case errors.Is(err, context.Canceled):
		return &runnerv1.Error{Code: runnerv1.CodeCancelled, Message: "request cancelled"}
	case errors.Is(err, context.DeadlineExceeded):
		return &runnerv1.Error{Code: runnerv1.CodeCancelled, Message: "request deadline exceeded"}
	case errors.Is(err, ErrChannelInUse):
		return &runnerv1.Error{Code: runnerv1.CodeChannelInUse, Message: err.Error()}
	default:
		return &runnerv1.Error{Code: runnerv1.CodeInternalError, Message: err.Error()}
	}
}

func (m *Mux) cancelInflight(id uint64) {
	m.inflightMu.Lock()
	cancel := m.inflight[id]
	m.inflightMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *Mux) removeInflight(id uint64) {
	m.inflightMu.Lock()
	delete(m.inflight, id)
	m.inflightMu.Unlock()
}

func (m *Mux) cancelAllInflight() {
	m.inflightMu.Lock()
	for id, cancel := range m.inflight {
		cancel()
		delete(m.inflight, id)
	}
	m.inflightMu.Unlock()
}

func (m *Mux) failAllPending() {
	m.pendingMu.Lock()
	for id, pc := range m.pending {
		close(pc.ch)
		delete(m.pending, id)
	}
	m.pendingMu.Unlock()
}

func (m *Mux) closeErrOrClosed() error {
	if err := m.Err(); err != nil {
		return err
	}
	return ErrClosed
}
