package ipc

import (
	"bufio"
	"bytes"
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

// EventTopicAll matches every sequenced event published via Server.PublishEvent.
const EventTopicAll = "*"

var (
	ErrNoConnInContext     = errors.New("ipc: no connection in context")
	ErrEmptyTopic          = errors.New("ipc: empty subscription topic")
	ErrEmptyEventType      = errors.New("ipc: empty event type")
	ErrEmptyHostID         = errors.New("ipc: empty desktop host id")
	ErrNoDesktopRegistered = errors.New("ipc: no desktop bridge registered")
)

type connContextKey struct{}

type wireFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *rpcv1.ID       `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcv1.Error    `json:"error,omitempty"`
}

type DesktopRegistration struct {
	HostID       string
	Capabilities []string
	RegisteredAt time.Time
}

// EventEnvelope is the sequenced notification payload emitted over rpcv1.MethodEventNotify.
type EventEnvelope struct {
	Seq       uint64          `json:"seq"`
	Topic     string          `json:"topic"`
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"ts"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

// HandlerFunc handles one JSON-RPC 2.0 request; returning *rpcv1.Error sets an explicit error code.
type HandlerFunc func(ctx context.Context, params json.RawMessage) (any, error)

const (
	defaultNotifyQueueSize = 128
	defaultWriteTimeout    = 5 * time.Second
	NoCallTimeout          = time.Duration(-1)
)

type registeredHandler struct {
	fn      HandlerFunc
	timeout time.Duration
}

type ServerConfig struct {
	ServerName         string
	Version            string
	BinaryHash         string
	Features           []string
	MaxMessageBytes    int
	MaxConcurrentCalls int
	DefaultCallTimeout time.Duration
	NotifyQueueSize    int
	WriteTimeout       time.Duration
	Logger             *slog.Logger
	OnClientChange     func(attached int)
	OnDisconnect       func(conn *Conn)
	// ErrorMapper maps domain errors to *rpcv1.Error before falling back to CodeInternalError.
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
	if len(c.Features) > 0 {
		c.Features = append([]string(nil), c.Features...)
	}
	if c.Logger == nil {
		c.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return c
}

// Server serves JSON-RPC 2.0 over local IPC (Named Pipe, Unix socket, or stdio); never HTTP.
type Server struct {
	cfg      ServerConfig
	mu       sync.RWMutex
	handlers map[string]registeredHandler
	sem      chan struct{}

	attached         atomic.Int64
	eventSeq         atomic.Uint64
	eventMu          sync.Mutex
	nextDesktopRegID atomic.Uint64

	connsMu sync.Mutex
	conns   map[*Conn]struct{}
	topics  map[string]map[*Conn]struct{}
	desktop *desktopBinding
}

type desktopBinding struct {
	id   uint64
	conn *Conn
	info DesktopRegistration
}

type notifyItem struct {
	raw      []byte
	pooled   *rpcv1.EncodedFrame
	releaser interface{ Release() }
}

func (it notifyItem) bytes() []byte {
	if it.pooled != nil {
		return it.pooled.Bytes()
	}
	return it.raw
}

func (it notifyItem) release() {
	if it.pooled != nil {
		it.pooled.Release()
	}
	if it.releaser != nil {
		it.releaser.Release()
	}
}

type Conn struct {
	rw          io.ReadWriteCloser
	writeMu     sync.Mutex
	inMu        sync.Mutex
	inflightInt map[uint64]context.CancelFunc
	inflightStr map[string]context.CancelFunc

	nextCallID   atomic.Uint64
	pendingMu    sync.Mutex
	pendingCalls map[uint64]chan pooledResponse
	closed       bool

	topics     map[string]struct{}
	notifyCh   chan notifyItem
	evicted    atomic.Bool
	done       chan struct{}
	writerDone chan struct{}
	closeOnce  sync.Once
}

func (sc *Conn) Done() <-chan struct{} {
	return sc.done
}

// Close terminates the connection and fails pending server-initiated calls.
func (sc *Conn) Close() error {
	var err error
	sc.closeOnce.Do(func() {
		sc.failPendingCalls()
		close(sc.done)
		err = sc.rw.Close()
	})
	return err
}

func (sc *Conn) close() {
	_ = sc.Close()
}

func (sc *Conn) isClosed() bool {
	sc.pendingMu.Lock()
	closed := sc.closed
	sc.pendingMu.Unlock()
	return closed
}

func (sc *Conn) addPendingCall(id uint64, ch chan pooledResponse) bool {
	sc.pendingMu.Lock()
	defer sc.pendingMu.Unlock()
	if sc.closed {
		return false
	}
	sc.pendingCalls[id] = ch
	return true
}

func (sc *Conn) takePendingCall(id uint64) chan pooledResponse {
	sc.pendingMu.Lock()
	ch := sc.pendingCalls[id]
	delete(sc.pendingCalls, id)
	sc.pendingMu.Unlock()
	return ch
}

func (sc *Conn) removePendingCall(id uint64) {
	sc.pendingMu.Lock()
	delete(sc.pendingCalls, id)
	sc.pendingMu.Unlock()
}

func (sc *Conn) failPendingCalls() {
	sc.pendingMu.Lock()
	sc.closed = true
	for k, ch := range sc.pendingCalls {
		close(ch)
		delete(sc.pendingCalls, k)
	}
	sc.pendingMu.Unlock()
}

// NewServer constructs a bounded Server with built-in hello, ping, and cancel handlers.
func NewServer(cfg ServerConfig) *Server {
	c := cfg.withDefaults()
	s := &Server{
		cfg:      c,
		handlers: make(map[string]registeredHandler),
		sem:      make(chan struct{}, c.MaxConcurrentCalls),
		conns:    make(map[*Conn]struct{}),
		topics:   make(map[string]map[*Conn]struct{}),
	}
	s.Register(rpcv1.MethodHello, s.handleHello)
	s.Register(rpcv1.MethodPing, s.handlePing)
	return s
}

// Register binds method to handler, replacing any existing registration.
func (s *Server) Register(method string, handler HandlerFunc) {
	s.RegisterWithTimeout(method, 0, handler)
}

// RegisterWithTimeout binds method with a per-method timeout (0 uses DefaultCallTimeout, NoCallTimeout disables deadline).
func (s *Server) RegisterWithTimeout(method string, timeout time.Duration, handler HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[method] = registeredHandler{fn: handler, timeout: timeout}
}

func (s *Server) AttachedClients() int {
	return int(s.attached.Load())
}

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

	var wg sync.WaitGroup
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				wg.Wait()
				return nil
			}
			wg.Wait()
			return err
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			_ = s.ServeConn(ctx, c)
		}(conn)
	}
}

func (s *Server) ServeConn(ctx context.Context, rw io.ReadWriteCloser) error {
	sc := &Conn{
		rw:           rw,
		inflightInt:  make(map[uint64]context.CancelFunc),
		inflightStr:  make(map[string]context.CancelFunc),
		pendingCalls: make(map[uint64]chan pooledResponse),
		topics:       make(map[string]struct{}),
		notifyCh:     make(chan notifyItem, s.cfg.NotifyQueueSize),
		done:         make(chan struct{}),
		writerDone:   make(chan struct{}),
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
		s.unregisterDesktopConn(sc)
		connWG.Wait()
		s.removeConn(sc)
		sc.close()
		<-sc.writerDone
	}()

	reader := bufio.NewReaderSize(rw, ipcReadBufSize)
	var scratch []byte

	for {
		raw, nextScratch, err := rpcv1.ReadMessageInto(reader, s.cfg.MaxMessageBytes, scratch)
		scratch = nextScratch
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

		var (
			req       rpcv1.Request
			paramsBuf *[]byte
		)
		if env, ok := rpcv1.ScanEnvelope(raw); ok {
			if env.Method == "" && (len(bytes.TrimSpace(env.Result)) > 0 || len(env.Error) > 0) {
				var rpcErr *rpcv1.Error
				if len(env.Error) > 0 {
					perr, err := rpcv1.ParseErrorBytes(env.Error)
					if err != nil {
						s.sendError(sc, nil, rpcv1.CodeParseError, fmt.Sprintf("parse error: %v", err))
						continue
					}
					rpcErr = perr
				}
				if env.ID != nil && env.ID.IsSet() {
					if idNum, uok := env.ID.Uint64(); uok {
						if ch := sc.takePendingCall(idNum); ch != nil {
							idCopy := *env.ID
							resCopy, resBuf := cloneIntoPooledBuf(env.Result)
							ch <- pooledResponse{
								resp: rpcv1.Response{
									JSONRPC: env.JSONRPC,
									ID:      &idCopy,
									Result:  resCopy,
									Error:   rpcErr,
								},
								buf: resBuf,
							}
						}
					}
				}
				continue
			}
			var idPtr *rpcv1.ID
			if env.ID != nil && env.ID.IsSet() {
				idCopy := *env.ID
				idPtr = &idCopy
			}
			req = rpcv1.Request{
				JSONRPC: env.JSONRPC,
				ID:      idPtr,
				Method:  env.Method,
				Params:  env.Params,
			}
		} else {
			var frame wireFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				s.sendError(sc, nil, rpcv1.CodeParseError, fmt.Sprintf("parse error: %v", err))
				continue
			}
			if frame.Method == "" && (len(bytes.TrimSpace(frame.Result)) > 0 || frame.Error != nil) {
				s.handleConnResponse(sc, frame)
				continue
			}
			req = rpcv1.Request{
				JSONRPC: frame.JSONRPC,
				ID:      frame.ID,
				Method:  frame.Method,
				Params:  frame.Params,
			}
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
		entry, ok := s.handlers[req.Method]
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

		if len(req.Params) > 0 {
			req.Params, paramsBuf = cloneIntoPooledBuf(req.Params)
		}

		var (
			callCtx context.Context
			cancel  context.CancelFunc
		)
		if entry.timeout < 0 {
			callCtx, cancel = context.WithCancel(connCtx)
		} else {
			timeout := entry.timeout
			if timeout == 0 {
				timeout = s.cfg.DefaultCallTimeout
			}
			callCtx, cancel = context.WithTimeout(connCtx, timeout)
		}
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
		go func(
			r rpcv1.Request, pBuf *[]byte, h HandlerFunc, cctx context.Context, cfn context.CancelFunc,
			intKey uint64, useInt bool, strKey string,
		) {
			defer connWG.Done()
			defer putPooledBuf(pBuf)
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
			if err := s.writeResultResponse(sc, *r.ID, res); err != nil {
				if errors.Is(err, rpcv1.ErrMessageTooLarge) {
					s.sendCompactTooLarge(sc, r.ID)
				} else if isJSONMarshalError(err) {
					s.sendError(sc, r.ID, rpcv1.CodeInternalError, err.Error())
				}
			}
		}(req, paramsBuf, entry.fn, callCtx, cancel, idNum, isIntID, idStr)
	}
}

func ConnFromContext(ctx context.Context) (*Conn, bool) {
	if ctx == nil {
		return nil, false
	}
	sc, ok := ctx.Value(connContextKey{}).(*Conn)
	return sc, ok && sc != nil
}

func (s *Server) CallConn(ctx context.Context, conn *Conn, method string, params any, out any) error {
	if conn == nil {
		return ErrNoConnInContext
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	reqNum := conn.nextCallID.Add(1)
	id := rpcv1.IntID(reqNum)

	respCh := respChanPool.Get().(chan pooledResponse)
	if !conn.addPendingCall(reqNum, respCh) {
		respChanPool.Put(respCh)
		return ErrClientClosed
	}

	if err := s.writeRequestCtx(conn, ctx, id, method, params); err != nil {
		conn.removePendingCall(reqNum)
		if conn.isClosed() {
			return ErrClientClosed
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, rpcv1.ErrMessageTooLarge) ||
			errors.Is(err, rpcv1.ErrInvalidEnvelope) ||
			isJSONMarshalError(err) {
			return err
		}
		conn.close()
		return ErrClientClosed
	}

	select {
	case pr, ok := <-respCh:
		if !ok {
			return ErrClientClosed
		}
		respChanPool.Put(respCh)
		err := decodeCallResponse(method, pr.resp, out)
		putPooledBuf(pr.buf)
		return err
	case <-ctx.Done():
		conn.removePendingCall(reqNum)
		if frame, ferr := s.encodeNotification(
			rpcv1.MethodCancelRequest,
			rpcv1.CancelRequestParams{ID: id},
		); ferr == nil {
			s.enqueueNotification(conn, frame)
		}
		return ctx.Err()
	case <-conn.done:
		select {
		case pr, ok := <-respCh:
			if ok {
				respChanPool.Put(respCh)
				err := decodeCallResponse(method, pr.resp, out)
				putPooledBuf(pr.buf)
				return err
			}
		default:
		}
		return ErrClientClosed
	}
}

func (s *Server) handleConnResponse(sc *Conn, frame wireFrame) {
	if frame.ID == nil || !frame.ID.IsSet() {
		return
	}
	idNum, ok := frame.ID.Uint64()
	if !ok {
		return
	}
	ch := sc.takePendingCall(idNum)
	if ch == nil {
		return
	}
	ch <- pooledResponse{
		resp: rpcv1.Response{
			JSONRPC: frame.JSONRPC,
			ID:      frame.ID,
			Result:  frame.Result,
			Error:   frame.Error,
		},
	}
}

// RegisterDesktop binds the ctx connection as the active desktop UI bridge.
// Cleared automatically on disconnect or when the returned release func is called.
func (s *Server) RegisterDesktop(ctx context.Context, hostID string, caps []string) (func(), error) {
	sc, ok := ConnFromContext(ctx)
	if !ok {
		return nil, ErrNoConnInContext
	}
	hostID = strings.TrimSpace(hostID)
	if hostID == "" {
		return nil, ErrEmptyHostID
	}
	var capsCopy []string
	if len(caps) > 0 {
		capsCopy = make([]string, 0, len(caps))
		for _, capName := range caps {
			if trimmed := strings.TrimSpace(capName); trimmed != "" {
				capsCopy = append(capsCopy, trimmed)
			}
		}
	}

	s.connsMu.Lock()
	if _, active := s.conns[sc]; !active || sc.isClosed() {
		s.connsMu.Unlock()
		return nil, ErrClientClosed
	}
	regID := s.nextDesktopRegID.Add(1)
	s.desktop = &desktopBinding{
		id:   regID,
		conn: sc,
		info: DesktopRegistration{
			HostID:       hostID,
			Capabilities: capsCopy,
			RegisteredAt: time.Now().UTC(),
		},
	}
	s.connsMu.Unlock()

	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			s.connsMu.Lock()
			if s.desktop != nil && s.desktop.id == regID {
				s.desktop = nil
			}
			s.connsMu.Unlock()
		})
	}
	return release, nil
}

// UnregisterDesktop clears the active desktop registration only if owned by ctx's connection.
func (s *Server) UnregisterDesktop(ctx context.Context) bool {
	sc, ok := ConnFromContext(ctx)
	if !ok {
		return false
	}
	return s.unregisterDesktopConn(sc)
}

func (s *Server) unregisterDesktopConn(sc *Conn) bool {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if s.desktop != nil && s.desktop.conn == sc {
		s.desktop = nil
		return true
	}
	return false
}

func (s *Server) HasDesktop() bool {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return s.desktop != nil && !s.desktop.conn.isClosed()
}

func (s *Server) DesktopInfo() (DesktopRegistration, bool) {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	if s.desktop == nil || s.desktop.conn.isClosed() {
		return DesktopRegistration{}, false
	}
	info := s.desktop.info
	if len(info.Capabilities) > 0 {
		info.Capabilities = append([]string(nil), info.Capabilities...)
	}
	return info, true
}

// CallDesktop invokes a reverse JSON-RPC 2.0 request on the registered desktop bridge.
func (s *Server) CallDesktop(ctx context.Context, method string, params any, out any) error {
	s.connsMu.Lock()
	var sc *Conn
	if s.desktop != nil {
		sc = s.desktop.conn
	}
	s.connsMu.Unlock()
	if sc == nil || sc.isClosed() {
		return ErrNoDesktopRegistered
	}
	return s.CallConn(ctx, sc, method, params, out)
}

func (s *Server) EventSeq() uint64 {
	return s.eventSeq.Load()
}

type wireEventEnvelope struct {
	Seq       uint64    `json:"seq"`
	Topic     string    `json:"topic"`
	Type      string    `json:"type"`
	Timestamp time.Time `json:"ts"`
	Payload   any       `json:"payload"`
}

type wireEventEnvelopeNoPayload struct {
	Seq       uint64    `json:"seq"`
	Topic     string    `json:"topic"`
	Type      string    `json:"type"`
	Timestamp time.Time `json:"ts"`
}

// PublishEvent sends a monotonically sequenced EventEnvelope to topic and EventTopicAll subscribers.
// Order is preserved per subscriber; overflowing bounded queues fail-fast by closing the slow connection.
func (s *Server) PublishEvent(topic, eventType string, payload any) (uint64, error) {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return 0, ErrEmptyTopic
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return 0, ErrEmptyEventType
	}
	hasPayload := payload != nil
	if raw, ok := payload.(json.RawMessage); ok && len(raw) == 0 {
		hasPayload = false
	}

	s.eventMu.Lock()
	seq := s.eventSeq.Load() + 1
	ts := time.Now().UTC()
	var env any
	if hasPayload {
		env = wireEventEnvelope{
			Seq:       seq,
			Topic:     topic,
			Type:      eventType,
			Timestamp: ts,
			Payload:   payload,
		}
	} else {
		env = wireEventEnvelopeNoPayload{
			Seq:       seq,
			Topic:     topic,
			Type:      eventType,
			Timestamp: ts,
		}
	}
	var targetBuf [4]*Conn
	targets := s.snapshotTopicSubscribersInto(targetBuf[:0], topic, true)
	var overflowed []*Conn
	if len(targets) <= 1 {
		frame, err := rpcv1.EncodeNotificationFrame(rpcv1.MethodEventNotify, env, s.cfg.MaxMessageBytes)
		if err != nil {
			s.eventMu.Unlock()
			return 0, err
		}
		s.eventSeq.Store(seq)
		if len(targets) == 0 {
			frame.Release()
		} else if tryEnqueueNotificationItem(targets[0], notifyItem{pooled: frame}) {
			overflowed = append(overflowed, targets[0])
		}
		s.eventMu.Unlock()
		for _, c := range overflowed {
			c.close()
		}
		return seq, nil
	}
	frame, err := s.encodeNotification(rpcv1.MethodEventNotify, env)
	if err != nil {
		s.eventMu.Unlock()
		return 0, err
	}
	s.eventSeq.Store(seq)

	for _, c := range targets {
		if tryEnqueueNotification(c, frame) {
			overflowed = append(overflowed, c)
		}
	}
	s.eventMu.Unlock()

	for _, c := range overflowed {
		c.close()
	}
	return seq, nil
}

// SubscribeConn subscribes ctx's connection to topic; cleaned up automatically on close.
func (s *Server) SubscribeConn(ctx context.Context, topic string) error {
	sc, ok := ConnFromContext(ctx)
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
		subs = make(map[*Conn]struct{})
		s.topics[topic] = subs
	}
	subs[sc] = struct{}{}
	sc.topics[topic] = struct{}{}
	return nil
}

func (s *Server) UnsubscribeConn(ctx context.Context, topic string) error {
	sc, ok := ConnFromContext(ctx)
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

func (s *Server) removeTopicSubLocked(topic string, sc *Conn) {
	if subs, exists := s.topics[topic]; exists {
		delete(subs, sc)
		if len(subs) == 0 {
			delete(s.topics, topic)
		}
	}
}

func (s *Server) snapshotTopicSubscribersInto(dst []*Conn, topic string, includeWildcard bool) []*Conn {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	exact := s.topics[topic]
	var wild map[*Conn]struct{}
	if includeWildcard && topic != EventTopicAll {
		wild = s.topics[EventTopicAll]
	}
	if len(exact) == 0 && len(wild) == 0 {
		return dst[:0]
	}
	targets := dst[:0]
	for c := range exact {
		targets = append(targets, c)
	}
	if len(wild) > 0 {
		for c := range wild {
			if _, dup := exact[c]; !dup {
				targets = append(targets, c)
			}
		}
	}
	return targets
}

func (s *Server) NotifyTopic(topic, method string, params any) error {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return ErrEmptyTopic
	}
	var targetBuf [4]*Conn
	targets := s.snapshotTopicSubscribersInto(targetBuf[:0], topic, false)
	if len(targets) == 0 {
		return nil
	}
	if len(targets) == 1 {
		frame, err := rpcv1.EncodeNotificationFrame(method, params, s.cfg.MaxMessageBytes)
		if err != nil {
			return err
		}
		s.enqueueNotificationItem(targets[0], notifyItem{pooled: frame})
		return nil
	}
	frame, err := s.encodeNotification(method, params)
	if err != nil {
		return err
	}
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

func (s *Server) snapshotConns() []*Conn {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	targets := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		targets = append(targets, c)
	}
	return targets
}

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

func (s *Server) EncodeNotification(method string, params any) ([]byte, error) {
	return s.encodeNotification(method, params)
}

func (s *Server) NotifyConnRaw(sc *Conn, frame []byte) error {
	if sc == nil || sc.isClosed() {
		return ErrClientClosed
	}
	s.enqueueNotification(sc, frame)
	return nil
}

func (s *Server) NotifyConnPooled(sc *Conn, frame []byte, releaser interface{ Release() }) error {
	if sc == nil || sc.isClosed() {
		if releaser != nil {
			releaser.Release()
		}
		return ErrClientClosed
	}
	s.enqueueNotificationItem(sc, notifyItem{raw: frame, releaser: releaser})
	return nil
}

func (s *Server) NotifyConn(sc *Conn, method string, params any) error {
	if sc == nil || sc.isClosed() {
		return ErrClientClosed
	}
	frame, err := rpcv1.EncodeNotificationFrame(method, params, s.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	s.enqueueNotificationItem(sc, notifyItem{pooled: frame})
	return nil
}

func (s *Server) CloseConnections() {
	for _, c := range s.snapshotConns() {
		c.close()
	}
}

func (s *Server) addConn(sc *Conn) {
	s.connsMu.Lock()
	s.conns[sc] = struct{}{}
	s.connsMu.Unlock()
	n := int(s.attached.Add(1))
	if s.cfg.OnClientChange != nil {
		s.cfg.OnClientChange(n)
	}
}

func (s *Server) removeConn(sc *Conn) {
	s.connsMu.Lock()
	delete(s.conns, sc)
	if s.desktop != nil && s.desktop.conn == sc {
		s.desktop = nil
	}
	for topic := range sc.topics {
		s.removeTopicSubLocked(topic, sc)
	}
	sc.topics = nil
	s.connsMu.Unlock()
	if s.cfg.OnDisconnect != nil {
		s.cfg.OnDisconnect(sc)
	}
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
	var features []string
	if len(s.cfg.Features) > 0 {
		features = append([]string(nil), s.cfg.Features...)
	}
	return rpcv1.HelloResult{
		APIVersion:      rpcv1.APIVersion,
		Server:          s.cfg.ServerName,
		PID:             os.Getpid(),
		MaxMessageBytes: s.cfg.MaxMessageBytes,
		Version:         s.cfg.Version,
		BinaryHash:      s.cfg.BinaryHash,
		Features:        features,
	}, nil
}

func (s *Server) handlePing(_ context.Context, _ json.RawMessage) (any, error) {
	return map[string]any{
		"ok": true,
		"ts": time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func (s *Server) handleCancelRequest(sc *Conn, raw json.RawMessage) {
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

func (s *Server) sendError(sc *Conn, id *rpcv1.ID, code int, message string) {
	s.sendErrorWithData(sc, id, code, message, nil)
}

func (s *Server) sendErrorWithData(sc *Conn, id *rpcv1.ID, code int, message string, data any) {
	if werr := s.writeErrorFrame(sc, id, code, message, data); errors.Is(werr, rpcv1.ErrMessageTooLarge) {
		s.sendCompactTooLarge(sc, id)
	}
}

func (s *Server) sendCompactTooLarge(sc *Conn, id *rpcv1.ID) {
	writeCompactTooLarge(func(errID *rpcv1.ID, code int, msg string, data any) error {
		return s.writeErrorFrame(sc, errID, code, msg, data)
	}, id)
}

func writeCompactTooLarge(writeErrFn func(*rpcv1.ID, int, string, any) error, id *rpcv1.ID) {
	if werr := writeErrFn(id, rpcv1.CodeMessageTooLarge, rpcv1.ErrMessageTooLarge.Error(), nil); !errors.Is(werr, rpcv1.ErrMessageTooLarge) {
		return
	}
	_ = writeErrFn(id, rpcv1.CodeMessageTooLarge, "too large", nil)
}

func (s *Server) encodeNotification(method string, params any) ([]byte, error) {
	return rpcv1.EncodeNotificationBounded(method, params, s.cfg.MaxMessageBytes)
}

func (s *Server) runConnWriter(sc *Conn) {
	defer func() {
		for {
			select {
			case it := <-sc.notifyCh:
				it.release()
			default:
				close(sc.writerDone)
				return
			}
		}
	}()
	var batch []byte
	const maxBatchBytes = 64 << 10
	for {
		select {
		case <-sc.done:
			return
		default:
		}
		select {
		case <-sc.done:
			return
		case item := <-sc.notifyCh:
			if len(sc.notifyCh) == 0 {
				err := s.writeRawFrame(sc, item.bytes())
				item.release()
				if err != nil {
					sc.close()
					return
				}
				continue
			}
			batch = append(batch[:0], item.bytes()...)
			item.release()
			for len(batch) < maxBatchBytes {
				select {
				case next := <-sc.notifyCh:
					batch = append(batch, next.bytes()...)
					next.release()
				default:
					goto flushBatch
				}
			}
		flushBatch:
			if err := s.writeRawFrame(sc, batch); err != nil {
				sc.close()
				return
			}
			if cap(batch) > maxBatchBytes*2 {
				batch = nil
			}
		}
	}
}

func tryEnqueueNotificationItem(sc *Conn, item notifyItem) bool {
	if sc.evicted.Load() {
		item.release()
		return false
	}
	select {
	case <-sc.done:
		item.release()
		return false
	default:
	}
	select {
	case sc.notifyCh <- item:
		return false
	case <-sc.done:
		item.release()
		return false
	default:
		item.release()
		return sc.evicted.CompareAndSwap(false, true)
	}
}

func tryEnqueueNotification(sc *Conn, frame []byte) bool {
	return tryEnqueueNotificationItem(sc, notifyItem{raw: frame})
}

func (s *Server) enqueueNotificationItem(sc *Conn, item notifyItem) {
	if tryEnqueueNotificationItem(sc, item) {
		sc.close()
	}
}

func (s *Server) enqueueNotification(sc *Conn, frame []byte) {
	s.enqueueNotificationItem(sc, notifyItem{raw: frame})
}

// NotifyConnFrame enqueues a pooled EncodedFrame to a single connection and releases it after write.
func (s *Server) NotifyConnFrame(conn *Conn, frame *rpcv1.EncodedFrame) error {
	if conn == nil {
		frame.Release()
		return ErrNoConnInContext
	}
	if frame == nil || len(frame.Bytes()) == 0 {
		frame.Release()
		return nil
	}
	s.enqueueNotificationItem(conn, notifyItem{pooled: frame})
	return nil
}

type writeDeadliner interface {
	SetWriteDeadline(time.Time) error
}

func (s *Server) withWriteDeadline(sc *Conn, ctx context.Context, fn func() error) error {
	sc.writeMu.Lock()
	defer sc.writeMu.Unlock()
	if dl, ok := sc.rw.(writeDeadliner); ok {
		var deadline time.Time
		if s.cfg.WriteTimeout > 0 {
			deadline = time.Now().Add(s.cfg.WriteTimeout)
		}
		if ctx != nil {
			if ctxDL, hasDL := ctx.Deadline(); hasDL && (deadline.IsZero() || ctxDL.Before(deadline)) {
				deadline = ctxDL
			}
		}
		if !deadline.IsZero() {
			_ = dl.SetWriteDeadline(deadline)
			defer func() { _ = dl.SetWriteDeadline(time.Time{}) }()
		}
	}
	return fn()
}

func (s *Server) writeRawFrame(sc *Conn, frame []byte) error {
	return s.withWriteDeadline(sc, nil, func() error {
		_, err := sc.rw.Write(frame)
		return err
	})
}

func (s *Server) writeEncodedFrame(sc *Conn, ctx context.Context, frame *rpcv1.EncodedFrame) error {
	defer frame.Release()
	return s.withWriteDeadline(sc, ctx, func() error {
		_, err := sc.rw.Write(frame.Bytes())
		return err
	})
}

func (s *Server) writeRequestCtx(sc *Conn, ctx context.Context, id rpcv1.ID, method string, params any) error {
	frame, err := rpcv1.EncodeRequestFrame(id, method, params, s.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	return s.writeEncodedFrame(sc, ctx, frame)
}

func (s *Server) writeResultResponse(sc *Conn, id rpcv1.ID, result any) error {
	frame, err := rpcv1.EncodeResultResponseFrame(id, result, s.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	return s.writeEncodedFrame(sc, nil, frame)
}

func (s *Server) writeErrorFrame(sc *Conn, id *rpcv1.ID, code int, msg string, data any) error {
	frame, err := rpcv1.EncodeErrorResponseFrame(id, code, msg, data, s.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	return s.writeEncodedFrame(sc, nil, frame)
}

func isJSONMarshalError(err error) bool {
	var (
		mErr  *json.MarshalerError
		utErr *json.UnsupportedTypeError
		uvErr *json.UnsupportedValueError
		sErr  *json.SyntaxError
	)
	return errors.As(err, &mErr) || errors.As(err, &utErr) || errors.As(err, &uvErr) || errors.As(err, &sErr)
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
