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

// DesktopRegistration describes the currently attached desktop UI host bridge.
type DesktopRegistration struct {
	HostID       string
	Capabilities []string
	RegisteredAt time.Time
}

// EventEnvelope is the sequenced JSON-RPC 2.0 notification payload emitted by
// Server.PublishEvent over rpcv1.MethodEventNotify.
type EventEnvelope struct {
	Seq       uint64          `json:"seq"`
	Topic     string          `json:"topic"`
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"ts"`
	Payload   json.RawMessage `json:"payload,omitempty"`
}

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
	OnDisconnect       func(conn *Conn)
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

	attached         atomic.Int64
	eventSeq         atomic.Uint64
	eventMu          sync.Mutex
	nextDesktopRegID atomic.Uint64

	connsMu sync.Mutex
	conns   map[*Conn]struct{}
	topics  map[string]map[*Conn]struct{}
	desktop *desktopBinding
	wg      sync.WaitGroup
}

type desktopBinding struct {
	id   uint64
	conn *Conn
	info DesktopRegistration
}

// Conn represents a live full-duplex client connection served by Server.
type Conn struct {
	rw          io.ReadWriteCloser
	writeMu     sync.Mutex
	inMu        sync.Mutex
	inflightInt map[uint64]context.CancelFunc
	inflightStr map[string]context.CancelFunc

	nextCallID   atomic.Uint64
	pendingMu    sync.Mutex
	pendingCalls map[uint64]chan rpcv1.Response
	closed       bool

	topics     map[string]struct{}
	notifyCh   chan []byte
	evicted    atomic.Bool
	done       chan struct{}
	writerDone chan struct{}
	closeOnce  sync.Once
}

// Done returns a channel closed when the connection terminates.
func (sc *Conn) Done() <-chan struct{} {
	return sc.done
}

// Close terminates the connection and fails any pending server-initiated calls.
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

func (sc *Conn) addPendingCall(id uint64, ch chan rpcv1.Response) bool {
	sc.pendingMu.Lock()
	defer sc.pendingMu.Unlock()
	if sc.closed {
		return false
	}
	sc.pendingCalls[id] = ch
	return true
}

func (sc *Conn) takePendingCall(id uint64) chan rpcv1.Response {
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

// NewServer constructs a bounded JSON-RPC 2.0 Server with built-in handshake,
// ping, and request cancellation methods registered.
func NewServer(cfg ServerConfig) *Server {
	c := cfg.withDefaults()
	s := &Server{
		cfg:      c,
		handlers: make(map[string]HandlerFunc),
		sem:      make(chan struct{}, c.MaxConcurrentCalls),
		conns:    make(map[*Conn]struct{}),
		topics:   make(map[string]map[*Conn]struct{}),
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
	sc := &Conn{
		rw:           rw,
		inflightInt:  make(map[uint64]context.CancelFunc),
		inflightStr:  make(map[string]context.CancelFunc),
		pendingCalls: make(map[uint64]chan rpcv1.Response),
		topics:       make(map[string]struct{}),
		notifyCh:     make(chan []byte, s.cfg.NotifyQueueSize),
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

		var frame wireFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			s.sendError(sc, nil, rpcv1.CodeParseError, fmt.Sprintf("parse error: %v", err))
			continue
		}
		if frame.Method == "" && (len(bytes.TrimSpace(frame.Result)) > 0 || frame.Error != nil) {
			s.handleConnResponse(sc, frame)
			continue
		}
		req := rpcv1.Request{
			JSONRPC: frame.JSONRPC,
			ID:      frame.ID,
			Method:  frame.Method,
			Params:  frame.Params,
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

// ConnFromContext extracts the active IPC connection bound to a handler ctx.
func ConnFromContext(ctx context.Context) (*Conn, bool) {
	if ctx == nil {
		return nil, false
	}
	sc, ok := ctx.Value(connContextKey{}).(*Conn)
	return sc, ok && sc != nil
}

// CallConn invokes a JSON-RPC 2.0 request from Server to a connected client
// and decodes its result into out when non-nil.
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
	req, err := rpcv1.NewRequest(id, method, params)
	if err != nil {
		return err
	}

	respCh := respChanPool.Get().(chan rpcv1.Response)
	if !conn.addPendingCall(reqNum, respCh) {
		respChanPool.Put(respCh)
		return ErrClientClosed
	}

	if err := s.writeMessageCtx(conn, ctx, req); err != nil {
		conn.removePendingCall(reqNum)
		if conn.isClosed() {
			return ErrClientClosed
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, rpcv1.ErrMessageTooLarge) {
			return err
		}
		conn.close()
		return ErrClientClosed
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			return ErrClientClosed
		}
		respChanPool.Put(respCh)
		return decodeCallResponse(method, resp, out)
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
		case resp, ok := <-respCh:
			if ok {
				respChanPool.Put(respCh)
				return decodeCallResponse(method, resp, out)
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
	ch <- rpcv1.Response{
		JSONRPC: frame.JSONRPC,
		ID:      frame.ID,
		Result:  frame.Result,
		Error:   frame.Error,
	}
}

// RegisterDesktop binds the connection in ctx as the active desktop UI bridge.
// The binding is automatically cleared when that connection disconnects or when
// the returned release callback is invoked.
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

// UnregisterDesktop removes the active desktop registration if it belongs to
// the connection in ctx.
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

// HasDesktop reports whether a live desktop UI bridge is currently registered.
func (s *Server) HasDesktop() bool {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return s.desktop != nil && !s.desktop.conn.isClosed()
}

// DesktopInfo returns a snapshot of the active desktop registration, if any.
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

// CallDesktop invokes a reverse JSON-RPC 2.0 request on the currently
// registered desktop UI bridge connection.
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

// EventSeq returns the latest monotonic sequence number issued by PublishEvent.
func (s *Server) EventSeq() uint64 {
	return s.eventSeq.Load()
}

// PublishEvent emits a monotonically sequenced EventEnvelope to every
// connection subscribed to topic or EventTopicAll ("*"). Delivery preserves
// sequence order per subscriber; slow subscribers whose bounded queue overflows
// are closed fail-fast without skipping mid-stream frames.
func (s *Server) PublishEvent(topic, eventType string, payload any) (uint64, error) {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return 0, ErrEmptyTopic
	}
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return 0, ErrEmptyEventType
	}
	var rawPayload json.RawMessage
	if payload != nil {
		if raw, ok := payload.(json.RawMessage); ok {
			rawPayload = raw
		} else {
			b, err := json.Marshal(payload)
			if err != nil {
				return 0, err
			}
			rawPayload = b
		}
	}

	s.eventMu.Lock()
	seq := s.eventSeq.Load() + 1
	env := EventEnvelope{
		Seq:       seq,
		Topic:     topic,
		Type:      eventType,
		Timestamp: time.Now().UTC(),
		Payload:   rawPayload,
	}
	frame, err := s.encodeNotification(rpcv1.MethodEventNotify, env)
	if err != nil {
		s.eventMu.Unlock()
		return 0, err
	}
	s.eventSeq.Store(seq)

	targets := s.snapshotTopicSubscribers(topic, true)
	var overflowed []*Conn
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

// SubscribeConn subscribes the connection bound to ctx to topic notifications.
// Subscriptions are automatically cleaned up when the connection closes.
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

func (s *Server) snapshotTopicSubscribers(topic string, includeWildcard bool) []*Conn {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	exact := s.topics[topic]
	var wild map[*Conn]struct{}
	if includeWildcard && topic != EventTopicAll {
		wild = s.topics[EventTopicAll]
	}
	if len(exact) == 0 && len(wild) == 0 {
		return nil
	}
	if len(wild) == 0 {
		targets := make([]*Conn, 0, len(exact))
		for c := range exact {
			targets = append(targets, c)
		}
		return targets
	}
	if len(exact) == 0 {
		targets := make([]*Conn, 0, len(wild))
		for c := range wild {
			targets = append(targets, c)
		}
		return targets
	}
	targets := make([]*Conn, 0, len(exact)+len(wild))
	for c := range exact {
		targets = append(targets, c)
	}
	for c := range wild {
		if _, dup := exact[c]; !dup {
			targets = append(targets, c)
		}
	}
	return targets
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
	for _, c := range s.snapshotTopicSubscribers(topic, false) {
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

func (s *Server) sendCompactTooLarge(sc *Conn, id *rpcv1.ID) {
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

func (s *Server) runConnWriter(sc *Conn) {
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

func tryEnqueueNotification(sc *Conn, frame []byte) bool {
	if sc.evicted.Load() {
		return false
	}
	select {
	case <-sc.done:
		return false
	default:
	}
	select {
	case sc.notifyCh <- frame:
		return false
	case <-sc.done:
		return false
	default:
		return sc.evicted.CompareAndSwap(false, true)
	}
}

func (s *Server) enqueueNotification(sc *Conn, frame []byte) {
	if tryEnqueueNotification(sc, frame) {
		sc.close()
	}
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

func (s *Server) writeMessage(sc *Conn, msg any) error {
	return s.writeMessageCtx(sc, nil, msg)
}

func (s *Server) writeMessageCtx(sc *Conn, ctx context.Context, msg any) error {
	return s.withWriteDeadline(sc, ctx, func() error {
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
