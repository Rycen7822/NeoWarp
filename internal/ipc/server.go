package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

var (
	ErrNoConnInContext = errors.New("ipc: no connection in context")
	ErrEmptyTopic      = errors.New("ipc: empty subscription topic")
)

type connContextKey struct{}

// HandlerFunc handles one JSON-RPC 2.0 request and returns a JSON-marshalable
// result or an error (including *rpcv1.Error for explicit error codes).
type HandlerFunc func(ctx context.Context, params json.RawMessage) (any, error)

const (
	defaultNotifyQueueSize = 128
	defaultWriteTimeout    = 5 * time.Second
)

// ServerConfig configures bounded JSON-RPC 2.0 control-plane serving.
type ServerConfig struct {
	ServerName         string
	MaxMessageBytes    int
	MaxConcurrentCalls int
	DefaultCallTimeout time.Duration
	NotifyQueueSize    int
	WriteTimeout       time.Duration
	Logger             *slog.Logger
	OnClientChange     func(attached int)
	// ErrorMapper optionally maps application/domain errors to explicit JSON-RPC
	// errors before mapRPCError falls back to CodeInternalError.
	ErrorMapper func(error) *rpcv1.Error
}

func (c ServerConfig) withDefaults() ServerConfig {
	if c.ServerName == "" {
		c.ServerName = "neowarpd"
	}
	if c.MaxMessageBytes <= 0 || c.MaxMessageBytes > rpcv1.MaxControlMessageBytes {
		c.MaxMessageBytes = rpcv1.MaxControlMessageBytes
	}
	if c.MaxConcurrentCalls <= 0 {
		c.MaxConcurrentCalls = rpcv1.DefaultConcurrentRequests
	}
	if c.MaxConcurrentCalls > rpcv1.MaxConcurrentRequests {
		c.MaxConcurrentCalls = rpcv1.MaxConcurrentRequests
	}
	if c.DefaultCallTimeout <= 0 {
		c.DefaultCallTimeout = 30 * time.Second
	}
	if c.NotifyQueueSize <= 0 {
		c.NotifyQueueSize = defaultNotifyQueueSize
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = defaultWriteTimeout
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return c
}

// Server serves versioned JSON-RPC 2.0 requests over local IPC transports
// (Named Pipe, Unix socket, or stdio). It never starts an HTTP server.
type Server struct {
	cfg      ServerConfig
	mu       sync.RWMutex
	handlers map[string]HandlerFunc
	sem      chan struct{}

	attached atomic.Int64
	connsMu  sync.Mutex
	conns    map[*serverConn]struct{}
	topics   map[string]map[*serverConn]struct{}
	wg       sync.WaitGroup
}

type serverConn struct {
	rw          io.ReadWriteCloser
	writeMu     sync.Mutex
	inMu        sync.Mutex
	inflightInt map[uint64]context.CancelFunc
	inflightStr map[string]context.CancelFunc
	topics      map[string]struct{}
	notifyCh    chan []byte
	done        chan struct{}
	writerDone  chan struct{}
	closeOnce   sync.Once
}

func (sc *serverConn) close() {
	sc.closeOnce.Do(func() {
		close(sc.done)
		_ = sc.rw.Close()
	})
}

// NewServer constructs a bounded JSON-RPC 2.0 Server with built-in handshake,
// ping, and request cancellation methods registered.
func NewServer(cfg ServerConfig) *Server {
	c := cfg.withDefaults()
	s := &Server{
		cfg:      c,
		handlers: make(map[string]HandlerFunc),
		sem:      make(chan struct{}, c.MaxConcurrentCalls),
		conns:    make(map[*serverConn]struct{}),
		topics:   make(map[string]map[*serverConn]struct{}),
	}
	s.Register(rpcv1.MethodHello, s.handleHello)
	s.Register(rpcv1.MethodPing, s.handlePing)
	return s
}

// Register binds method to handler. Registering an existing method replaces it.
func (s *Server) Register(method string, handler HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = handler
}

func (s *Server) AttachedClients() int {
	return int(s.attached.Load())
}

// Serve accepts connections from ln until ctx is cancelled or ln is closed.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	done := make(chan struct{})
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = ln.Close()
		case <-done:
		}
	}()
	defer func() {
		close(done)
		<-watchDone
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				s.wg.Wait()
				return nil
			}
			s.wg.Wait()
			return err
		}
		s.wg.Add(1)
		go func(c net.Conn) {
			defer s.wg.Done()
			_ = s.ServeConn(ctx, c)
		}(conn)
	}
}

// ServeConn serves one JSON-RPC 2.0 stream until EOF, error, or ctx cancel.
func (s *Server) ServeConn(ctx context.Context, rw io.ReadWriteCloser) error {
	sc := &serverConn{
		rw:          rw,
		inflightInt: make(map[uint64]context.CancelFunc),
		inflightStr: make(map[string]context.CancelFunc),
		topics:      make(map[string]struct{}),
		notifyCh:    make(chan []byte, s.cfg.NotifyQueueSize),
		done:        make(chan struct{}),
		writerDone:  make(chan struct{}),
	}
	connCtx, connCancel := context.WithCancel(context.WithValue(ctx, connContextKey{}, sc))
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		<-connCtx.Done()
		sc.close()
	}()

	go s.runConnWriter(sc)

	s.addConn(sc)
	var connWG sync.WaitGroup
	defer func() {
		connCancel()
		<-watchDone
		connWG.Wait()
		s.removeConn(sc)
		sc.close()
		<-sc.writerDone
	}()

	reader := bufio.NewReaderSize(rw, ipcReadBufSize)

	for {
		raw, err := rpcv1.ReadMessage(reader, s.cfg.MaxMessageBytes)
		if err != nil {
			if errors.Is(err, rpcv1.ErrMessageTooLarge) {
				s.sendError(sc, nil, rpcv1.CodeMessageTooLarge, err.Error())
				continue
			}
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || connCtx.Err() != nil {
				return nil
			}
			return err
		}

		var req rpcv1.Request
		if err := json.Unmarshal(raw, &req); err != nil {
			s.sendError(sc, nil, rpcv1.CodeParseError, fmt.Sprintf("parse error: %v", err))
			continue
		}
		if err := req.Validate(); err != nil {
			s.sendError(sc, req.ID, rpcv1.CodeInvalidRequest, err.Error())
			continue
		}

		if req.Method == rpcv1.MethodCancelRequest {
			s.handleCancelRequest(sc, req.Params)
			continue
		}

		s.mu.RLock()
		handler, ok := s.handlers[req.Method]
		s.mu.RUnlock()
		if !ok {
			if !req.IsNotification() {
				s.sendError(sc, req.ID, rpcv1.CodeMethodNotFound, fmt.Sprintf("method not found: %s", req.Method))
			}
			continue
		}

		select {
		case s.sem <- struct{}{}:
		default:
			if !req.IsNotification() {
				s.sendError(
					sc, req.ID, rpcv1.CodeResourceExhausted,
					fmt.Sprintf("max concurrent calls (%d) exceeded", s.cfg.MaxConcurrentCalls),
				)
			}
			continue
		}

		callCtx, cancel := context.WithTimeout(connCtx, s.cfg.DefaultCallTimeout)
		var idNum uint64
		var isIntID bool
		var idStr string
		if !req.IsNotification() {
			if n, ok := req.ID.Uint64(); ok {
				idNum = n
				isIntID = true
				sc.inMu.Lock()
				sc.inflightInt[idNum] = cancel
				sc.inMu.Unlock()
			} else {
				idStr = req.ID.String()
				sc.inMu.Lock()
				sc.inflightStr[idStr] = cancel
				sc.inMu.Unlock()
			}
		}

		connWG.Add(1)
		go func(r rpcv1.Request, h HandlerFunc, cctx context.Context, cfn context.CancelFunc, intKey uint64, useInt bool, strKey string) {
			defer connWG.Done()
			released := false
			releaseSlot := func() {
				if released {
					return
				}
				released = true
				cfn()
				if useInt {
					sc.inMu.Lock()
					delete(sc.inflightInt, intKey)
					sc.inMu.Unlock()
				} else if strKey != "" {
					sc.inMu.Lock()
					delete(sc.inflightStr, strKey)
					sc.inMu.Unlock()
				}
				<-s.sem
			}
			defer releaseSlot()

			res, callErr := h(cctx, r.Params)
			releaseSlot()
			if r.IsNotification() {
				return
			}
			if callErr != nil {
				code, msg, data := mapRPCError(callErr, s.cfg.ErrorMapper)
				s.sendErrorWithData(sc, r.ID, code, msg, data)
				return
			}
			resp, err := rpcv1.NewResultResponse(*r.ID, res)
			if err != nil {
				s.sendError(sc, r.ID, rpcv1.CodeInternalError, err.Error())
				return
			}
			if err := s.writeMessage(sc, resp); errors.Is(err, rpcv1.ErrMessageTooLarge) {
				s.sendCompactTooLarge(sc, r.ID)
			}
		}(req, handler, callCtx, cancel, idNum, isIntID, idStr)
	}
}

// SubscribeConn subscribes the connection bound to ctx to topic notifications.
// Subscriptions are automatically cleaned up when the connection closes.
func (s *Server) SubscribeConn(ctx context.Context, topic string) error {
	sc, ok := connFromContext(ctx)
	if !ok {
		return ErrNoConnInContext
	}
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return ErrEmptyTopic
	}
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if _, active := s.conns[sc]; !active {
		return ErrClientClosed
	}
	subs := s.topics[topic]
	if subs == nil {
		subs = make(map[*serverConn]struct{})
		s.topics[topic] = subs
	}
	subs[sc] = struct{}{}
	sc.topics[topic] = struct{}{}
	return nil
}

func (s *Server) UnsubscribeConn(ctx context.Context, topic string) error {
	sc, ok := connFromContext(ctx)
	if !ok {
		return ErrNoConnInContext
	}
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return ErrEmptyTopic
	}
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	delete(sc.topics, topic)
	s.removeTopicSubLocked(topic, sc)
	return nil
}

func (s *Server) removeTopicSubLocked(topic string, sc *serverConn) {
	if subs, exists := s.topics[topic]; exists {
		delete(subs, sc)
		if len(subs) == 0 {
			delete(s.topics, topic)
		}
	}
}

// NotifyTopic sends a JSON-RPC 2.0 notification only to connections subscribed
// to topic.
func (s *Server) NotifyTopic(topic, method string, params any) error {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return ErrEmptyTopic
	}
	frame, err := s.encodeNotification(method, params)
	if err != nil {
		return err
	}
	s.connsMu.Lock()
	subs := s.topics[topic]
	if len(subs) == 0 {
		s.connsMu.Unlock()
		return nil
	}
	targets := make([]*serverConn, 0, len(subs))
	for c := range subs {
		targets = append(targets, c)
	}
	s.connsMu.Unlock()

	for _, c := range targets {
		s.enqueueNotification(c, frame)
	}
	return nil
}

func (s *Server) TopicSubscribers(topic string) int {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return 0
	}
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return len(s.topics[topic])
}

func connFromContext(ctx context.Context) (*serverConn, bool) {
	if ctx == nil {
		return nil, false
	}
	sc, ok := ctx.Value(connContextKey{}).(*serverConn)
	return sc, ok && sc != nil
}

func (s *Server) snapshotConns() []*serverConn {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	targets := make([]*serverConn, 0, len(s.conns))
	for c := range s.conns {
		targets = append(targets, c)
	}
	return targets
}

// BroadcastNotification sends a JSON-RPC 2.0 notification to every attached
// client connection.
func (s *Server) BroadcastNotification(method string, params any) error {
	frame, err := s.encodeNotification(method, params)
	if err != nil {
		return err
	}
	for _, c := range s.snapshotConns() {
		s.enqueueNotification(c, frame)
	}
	return nil
}

func (s *Server) CloseConnections() {
	for _, c := range s.snapshotConns() {
		c.close()
	}
}

func (s *Server) addConn(sc *serverConn) {
	s.connsMu.Lock()
	s.conns[sc] = struct{}{}
	s.connsMu.Unlock()
	n := int(s.attached.Add(1))
	if s.cfg.OnClientChange != nil {
		s.cfg.OnClientChange(n)
	}
}

func (s *Server) removeConn(sc *serverConn) {
	s.connsMu.Lock()
	delete(s.conns, sc)
	for topic := range sc.topics {
		s.removeTopicSubLocked(topic, sc)
	}
	sc.topics = nil
	s.connsMu.Unlock()
	n := int(s.attached.Add(-1))
	if s.cfg.OnClientChange != nil {
		s.cfg.OnClientChange(n)
	}
}

func (s *Server) handleHello(_ context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.HelloParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
	}
	if params.APIVersion != "" && params.APIVersion != rpcv1.APIVersion {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeVersionMismatch,
			Message: fmt.Sprintf("unsupported apiVersion %q, want %q", params.APIVersion, rpcv1.APIVersion),
		}
	}
	return rpcv1.HelloResult{
		APIVersion:      rpcv1.APIVersion,
		Server:          s.cfg.ServerName,
		PID:             os.Getpid(),
		MaxMessageBytes: s.cfg.MaxMessageBytes,
	}, nil
}

func (s *Server) handlePing(_ context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{
		"ok": true,
		"ts": time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func (s *Server) handleCancelRequest(sc *serverConn, raw json.RawMessage) {
	var params rpcv1.CancelRequestParams
	if err := json.Unmarshal(raw, &params); err != nil || !params.ID.IsSet() {
		return
	}
	sc.inMu.Lock()
	var cancel context.CancelFunc
	if n, ok := params.ID.Uint64(); ok {
		cancel = sc.inflightInt[n]
	} else {
		cancel = sc.inflightStr[params.ID.String()]
	}
	sc.inMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *Server) sendError(sc *serverConn, id *rpcv1.ID, code int, message string) {
	s.sendErrorWithData(sc, id, code, message, nil)
}

func (s *Server) sendErrorWithData(sc *serverConn, id *rpcv1.ID, code int, message string, data any) {
	resp, err := rpcv1.NewErrorResponse(id, code, message, data)
	if err != nil {
		resp, err = rpcv1.NewErrorResponse(id, code, message, nil)
		if err != nil {
			return
		}
	}
	if werr := s.writeMessage(sc, resp); errors.Is(werr, rpcv1.ErrMessageTooLarge) {
		s.sendCompactTooLarge(sc, id)
	}
}

func (s *Server) sendCompactTooLarge(sc *serverConn, id *rpcv1.ID) {
	writeCompactTooLarge(func(msg any) error { return s.writeMessage(sc, msg) }, id)
}

func writeCompactTooLarge(writeFn func(any) error, id *rpcv1.ID) {
	resp, err := rpcv1.NewErrorResponse(id, rpcv1.CodeMessageTooLarge, rpcv1.ErrMessageTooLarge.Error(), nil)
	if err == nil {
		if werr := writeFn(resp); !errors.Is(werr, rpcv1.ErrMessageTooLarge) {
			return
		}
	}
	if resp, err := rpcv1.NewErrorResponse(id, rpcv1.CodeMessageTooLarge, "too large", nil); err == nil {
		_ = writeFn(resp)
	}
}

func (s *Server) encodeNotification(method string, params any) ([]byte, error) {
	note, err := rpcv1.NewNotification(method, params)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(note)
	if err != nil {
		return nil, err
	}
	if len(data) > s.cfg.MaxMessageBytes {
		return nil, fmt.Errorf("%w: %d > %d", rpcv1.ErrMessageTooLarge, len(data), s.cfg.MaxMessageBytes)
	}
	return append(data, '\n'), nil
}

func (s *Server) runConnWriter(sc *serverConn) {
	defer close(sc.writerDone)
	for {
		select {
		case <-sc.done:
			return
		default:
		}
		select {
		case <-sc.done:
			return
		case frame := <-sc.notifyCh:
			if err := s.writeRawFrame(sc, frame); err != nil {
				sc.close()
				return
			}
		}
	}
}

func (s *Server) enqueueNotification(sc *serverConn, frame []byte) {
	select {
	case <-sc.done:
		return
	default:
	}
	select {
	case sc.notifyCh <- frame:
	case <-sc.done:
	default:
		sc.close()
	}
}

type writeDeadliner interface {
	SetWriteDeadline(time.Time) error
}

func (s *Server) withWriteDeadline(sc *serverConn, fn func() error) error {
	sc.writeMu.Lock()
	defer sc.writeMu.Unlock()
	if dl, ok := sc.rw.(writeDeadliner); ok && s.cfg.WriteTimeout > 0 {
		_ = dl.SetWriteDeadline(time.Now().Add(s.cfg.WriteTimeout))
		defer func() { _ = dl.SetWriteDeadline(time.Time{}) }()
	}
	return fn()
}

func (s *Server) writeRawFrame(sc *serverConn, frame []byte) error {
	return s.withWriteDeadline(sc, func() error {
		_, err := sc.rw.Write(frame)
		return err
	})
}

func (s *Server) writeMessage(sc *serverConn, msg any) error {
	return s.withWriteDeadline(sc, func() error {
		return rpcv1.WriteMessageBounded(sc.rw, msg, s.cfg.MaxMessageBytes)
	})
}

func mapRPCError(err error, mapper func(error) *rpcv1.Error) (int, string, any) {
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) {
		return rpcErrorParts(rpcErr)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return rpcv1.CodeTimeout, err.Error(), nil
	case errors.Is(err, context.Canceled):
		return rpcv1.CodeCancelled, err.Error(), nil
	case errors.Is(err, rpcv1.ErrMessageTooLarge):
		return rpcv1.CodeMessageTooLarge, err.Error(), nil
	}
	if mapper != nil {
		if mapped := mapper(err); mapped != nil {
			return rpcErrorParts(mapped)
		}
	}
	return rpcv1.CodeInternalError, err.Error(), nil
}

func rpcErrorParts(rpcErr *rpcv1.Error) (int, string, any) {
	var data any
	if len(rpcErr.Data) > 0 {
		data = rpcErr.Data
	}
	return rpcErr.Code, rpcErr.Message, data
}
