// Package jsonlrpc implements a bounded NDJSON/JSON-RPC 2.0 peer for CLI adapters
// with oversized-line salvage, pause/resume backpressure, and context-aware timeouts.
package jsonlrpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const (
	// DefaultMaxLineBytes bounds a single NDJSON line before switching to salvage mode.
	DefaultMaxLineBytes = 16 << 20
	// DefaultSalvagePrefixBytes retains the start of an oversized line for header recovery.
	DefaultSalvagePrefixBytes = 4096
	maxPooledPeerWriteBufCap  = 256 << 10
)

var peerWriteBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 4096))
	},
}

var callResultChanPool = sync.Pool{
	New: func() any {
		return make(chan callResult, 1)
	},
}

type rpcNotifyNoParams struct {
	JSONRPC string `json:"jsonrpc,omitempty"`
	Method  string `json:"method"`
}

type rpcNotifyWithParams struct {
	JSONRPC string `json:"jsonrpc,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcCallNoParams struct {
	JSONRPC string `json:"jsonrpc,omitempty"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
}

type rpcCallWithParams struct {
	JSONRPC string `json:"jsonrpc,omitempty"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcRespResult struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type rpcRespError struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id"`
	Error   *RPCError       `json:"error"`
}

var emptyJSONObject = struct{}{}

var (
	ErrPeerClosed = errors.New("jsonlrpc: peer is closed")
)

type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

type Config struct {
	MaxLineBytes       int
	SalvagePrefixBytes int
	OmitJSONRPCVersion bool
	OnRawLine          func(line []byte) bool
	OnNotification     func(method string, params json.RawMessage)
	OnRequest          func(ctx context.Context, id json.RawMessage, method string, params json.RawMessage) (any, *RPCError)
	OnOversizeLine     func(prefix string, totalBytes int)
	OnCallTimeout      func(id int64, method string)
	OnClose            func(err error)
}

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type callResult struct {
	result json.RawMessage
	err    *RPCError
}

type multiCloser []io.Closer

func (m multiCloser) Close() error {
	var first error
	for _, c := range m {
		if c != nil {
			if err := c.Close(); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

// StreamCloser returns an io.Closer that closes w first and then r if r
// implements io.Closer, ignoring nil closers and returning the first error.
func StreamCloser(r io.Reader, w io.Closer) io.Closer {
	rc, ok := r.(io.Closer)
	if !ok || rc == nil {
		return w
	}
	if w == nil {
		return rc
	}
	return multiCloser{w, rc}
}

type Peer struct {
	cfg     Config
	r       io.Reader
	w       io.Writer
	closer  io.Closer
	writeMu sync.Mutex
	nextID  atomic.Int64

	ctx    context.Context
	cancel context.CancelFunc

	mu         sync.Mutex
	cond       *sync.Cond
	started    bool
	paused     bool
	closed     bool
	pendingInt map[int64]chan callResult
	pending    map[string]chan callResult
	readErr    error
	done       chan struct{}
	reqWG      sync.WaitGroup
}

// NewPeerPaused constructs a Peer without launching its read loop until Start
// is called, allowing callers to store the Peer reference before callbacks run.
func NewPeerPaused(r io.Reader, w io.Writer, closer io.Closer, cfg Config) *Peer {
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = DefaultMaxLineBytes
	}
	if cfg.SalvagePrefixBytes <= 0 {
		cfg.SalvagePrefixBytes = DefaultSalvagePrefixBytes
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &Peer{
		cfg:        cfg,
		r:          r,
		w:          w,
		closer:     closer,
		ctx:        ctx,
		cancel:     cancel,
		pendingInt: make(map[int64]chan callResult),
		pending:    make(map[string]chan callResult),
		done:       make(chan struct{}),
	}
	p.cond = sync.NewCond(&p.mu)
	return p
}

// Start launches the peer's background read loop once if not already started or closed.
func (p *Peer) Start() {
	p.mu.Lock()
	if p.started {
		p.mu.Unlock()
		return
	}
	p.started = true
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return
	}
	go p.readLoop()
}

// NewPeer starts reading NDJSON frames from r and writing to w until EOF or Close.
func NewPeer(r io.Reader, w io.Writer, closer io.Closer, cfg Config) *Peer {
	p := NewPeerPaused(r, w, closer, cfg)
	p.Start()
	return p
}

// Pause halts dispatch of subsequent inbound lines until Resume or Close.
func (p *Peer) Pause() {
	p.mu.Lock()
	p.paused = true
	p.mu.Unlock()
}

func (p *Peer) Resume() {
	p.mu.Lock()
	p.paused = false
	p.cond.Broadcast()
	p.mu.Unlock()
}

func (p *Peer) Done() <-chan struct{} {
	return p.done
}

// Err returns the terminal read error once Done is closed (nil on clean EOF).
func (p *Peer) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.readErr
}

func (p *Peer) jsonrpcVersion() string {
	if p.cfg.OmitJSONRPCVersion {
		return ""
	}
	return "2.0"
}

// SendRaw marshals v as compact JSON and writes a single newline-delimited frame.
func (p *Peer) SendRaw(v any) error {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrPeerClosed
	}
	buf := peerWriteBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxPooledPeerWriteBufCap {
			buf.Reset()
			peerWriteBufPool.Put(buf)
		}
	}()
	if err := json.NewEncoder(buf).Encode(v); err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, err := p.w.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("%w: %w", ErrPeerClosed, err)
	}
	return nil
}

// SendBytes writes a single newline-delimited JSON line atomically.
func (p *Peer) SendBytes(raw []byte) error {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrPeerClosed
	}
	buf := peerWriteBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer func() {
		if buf.Cap() <= maxPooledPeerWriteBufCap {
			buf.Reset()
			peerWriteBufPool.Put(buf)
		}
	}()
	buf.Grow(len(raw) + 1)
	_, _ = buf.Write(raw)
	_ = buf.WriteByte('\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, err := p.w.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("%w: %w", ErrPeerClosed, err)
	}
	return nil
}

func (p *Peer) Notify(method string, params any) error {
	ver := p.jsonrpcVersion()
	if params == nil {
		return p.SendRaw(rpcNotifyNoParams{JSONRPC: ver, Method: method})
	}
	return p.SendRaw(rpcNotifyWithParams{JSONRPC: ver, Method: method, Params: params})
}

func (p *Peer) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := p.nextID.Add(1)
	ch := callResultChanPool.Get().(chan callResult)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		callResultChanPool.Put(ch)
		return ErrPeerClosed
	}
	p.pendingInt[id] = ch
	p.mu.Unlock()

	ver := p.jsonrpcVersion()
	var msg any
	if params == nil {
		msg = rpcCallNoParams{JSONRPC: ver, ID: id, Method: method}
	} else {
		msg = rpcCallWithParams{JSONRPC: ver, ID: id, Method: method, Params: params}
	}
	if err := p.SendRaw(msg); err != nil {
		p.removePendingInt(id)
		return err
	}

	select {
	case res, ok := <-ch:
		if !ok {
			return p.closedError()
		}
		callResultChanPool.Put(ch)
		return decodeCallResult(method, res, out)
	case <-ctx.Done():
		p.removePendingInt(id)
		if p.cfg.OnCallTimeout != nil {
			p.cfg.OnCallTimeout(id, method)
		}
		return ctx.Err()
	case <-p.done:
		select {
		case res, ok := <-ch:
			if ok {
				callResultChanPool.Put(ch)
				return decodeCallResult(method, res, out)
			}
		default:
		}
		return p.closedError()
	}
}

func decodeCallResult(method string, res callResult, out any) error {
	if res.err != nil {
		return res.err
	}
	if out != nil && len(res.result) > 0 && string(bytes.TrimSpace(res.result)) != "null" {
		if err := json.Unmarshal(res.result, out); err != nil {
			return fmt.Errorf("jsonlrpc: decode result for %s: %w", method, err)
		}
	}
	return nil
}

func (p *Peer) Close() error {
	p.mu.Lock()
	already := p.closed
	p.closed = true
	p.paused = false
	notStarted := !p.started
	if notStarted {
		p.started = true
		for k, ch := range p.pendingInt {
			close(ch)
			delete(p.pendingInt, k)
		}
		for k, ch := range p.pending {
			close(ch)
			delete(p.pending, k)
		}
	}
	p.cond.Broadcast()
	p.mu.Unlock()

	p.cancel()
	var closeErr error
	if !already && p.closer != nil {
		closeErr = p.closer.Close()
	}
	if notStarted {
		close(p.done)
		if p.cfg.OnClose != nil {
			p.cfg.OnClose(nil)
		}
	}
	return closeErr
}

func (p *Peer) removePendingInt(id int64) {
	p.mu.Lock()
	delete(p.pendingInt, id)
	p.mu.Unlock()
}

func (p *Peer) closedError() error {
	p.mu.Lock()
	err := p.readErr
	p.mu.Unlock()
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %w", ErrPeerClosed, err)
	}
	return ErrPeerClosed
}

func (p *Peer) waitIfPaused() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.paused && !p.closed {
		p.cond.Wait()
	}
	return !p.closed
}

func (p *Peer) readLoop() {
	var termErr error
	defer func() {
		p.cancel()
		p.reqWG.Wait()
		p.mu.Lock()
		p.closed = true
		p.paused = false
		if termErr != nil && !errors.Is(termErr, io.EOF) {
			p.readErr = termErr
		}
		for k, ch := range p.pendingInt {
			close(ch)
			delete(p.pendingInt, k)
		}
		for k, ch := range p.pending {
			close(ch)
			delete(p.pending, k)
		}
		p.cond.Broadcast()
		p.mu.Unlock()
		close(p.done)
		if p.cfg.OnClose != nil {
			p.cfg.OnClose(p.readErr)
		}
	}()

	reader := bufio.NewReaderSize(p.r, 64<<10)
	for {
		if !p.waitIfPaused() {
			return
		}
		line, oversized, totalBytes, err := readBoundedLine(reader, p.cfg.MaxLineBytes, p.cfg.SalvagePrefixBytes)
		if oversized {
			if p.cfg.OnOversizeLine != nil {
				p.cfg.OnOversizeLine(string(line), totalBytes)
			}
			if err != nil {
				termErr = err
				return
			}
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			if !p.waitIfPaused() {
				return
			}
			p.dispatchLine(trimmed)
		}
		if err != nil {
			termErr = err
			return
		}
	}
}

func (p *Peer) dispatchLine(line []byte) {
	if p.cfg.OnRawLine != nil && p.cfg.OnRawLine(line) {
		return
	}
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}
	hasID := len(bytes.TrimSpace(env.ID)) > 0 && string(bytes.TrimSpace(env.ID)) != "null"
	if env.Method != "" {
		if hasID {
			p.dispatchInboundRequest(env.ID, env.Method, env.Params)
			return
		}
		if p.cfg.OnNotification != nil {
			p.cfg.OnNotification(env.Method, env.Params)
		}
		return
	}
	if !hasID {
		return
	}
	var ch chan callResult
	if intID, ok := parseRawIntID(env.ID); ok {
		p.mu.Lock()
		ch = p.pendingInt[intID]
		if ch != nil {
			delete(p.pendingInt, intID)
		}
		p.mu.Unlock()
	}
	if ch == nil {
		idKey := normalizeIDKey(env.ID)
		p.mu.Lock()
		ch = p.pending[idKey]
		delete(p.pending, idKey)
		p.mu.Unlock()
	}
	if ch != nil {
		ch <- callResult{result: env.Result, err: env.Error}
	}
}

func parseRawIntID(raw json.RawMessage) (int64, bool) {
	b := bytes.TrimSpace(raw)
	if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
		b = b[1 : len(b)-1]
	}
	if len(b) == 0 || (len(b) > 1 && b[0] == '0') {
		return 0, false
	}
	var v int64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		d := int64(c - '0')
		if v > (math.MaxInt64-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	return v, true
}

func (p *Peer) dispatchInboundRequest(rawID json.RawMessage, method string, params json.RawMessage) {
	idCopy := append(json.RawMessage(nil), rawID...)
	paramsCopy := append(json.RawMessage(nil), params...)
	p.reqWG.Add(1)
	go func() {
		defer p.reqWG.Done()
		var res any
		var rpcErr *RPCError
		if p.cfg.OnRequest != nil {
			res, rpcErr = p.cfg.OnRequest(p.ctx, idCopy, method, paramsCopy)
		} else {
			rpcErr = &RPCError{Code: -32601, Message: "method not found: " + method}
		}
		ver := p.jsonrpcVersion()
		var resp any
		if rpcErr != nil {
			resp = rpcRespError{JSONRPC: ver, ID: idCopy, Error: rpcErr}
		} else {
			if res == nil {
				res = emptyJSONObject
			}
			resp = rpcRespResult{JSONRPC: ver, ID: idCopy, Result: res}
		}
		_ = p.SendRaw(resp)
	}()
}

func normalizeIDKey(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if unq, err := strconv.Unquote(s); err == nil {
		return unq
	}
	return s
}

func readBoundedLine(r *bufio.Reader, maxBytes, prefixCap int) ([]byte, bool, int, error) {
	chunk, err := r.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		total := len(chunk)
		if total > maxBytes {
			return chunk[:min(prefixCap, total)], true, total, err
		}
		return chunk, false, total, err
	}
	var buf []byte
	total := len(chunk)
	oversized := false
	if total > maxBytes {
		oversized = true
		buf = append(make([]byte, 0, min(prefixCap, total)), chunk[:min(prefixCap, total)]...)
	} else {
		initCap := min(maxBytes, total*2)
		buf = make([]byte, 0, initCap)
		buf = append(buf, chunk...)
	}
	for {
		chunk, err = r.ReadSlice('\n')
		total += len(chunk)
		if !oversized {
			if len(buf)+len(chunk) > maxBytes {
				oversized = true
				prefix := make([]byte, 0, min(prefixCap, len(buf)+len(chunk)))
				prefix = append(prefix, buf[:min(prefixCap, len(buf))]...)
				if rem := prefixCap - len(prefix); rem > 0 {
					prefix = append(prefix, chunk[:min(rem, len(chunk))]...)
				}
				buf = prefix
			} else {
				buf = append(buf, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return buf, oversized, total, err
		}
		return buf, oversized, total, nil
	}
}
