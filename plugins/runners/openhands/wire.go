package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// Frozen factoryrunner.v1 wire protocol limits, method names, and JSON-RPC error codes.
const (
	ProtocolVersion        = 1
	DefaultMaxLineBytes    = 16 << 20
	DefaultStderrRingBytes = 8192
	DefaultPatchMaxBytes   = 4 << 20

	MethodRunnerInitialize        = "runner.initialize"
	MethodRunnerPrepareEnv        = "runner.prepare_env"
	MethodRunnerExecStage         = "runner.exec_stage"
	MethodRunnerExecShell         = "runner.exec_shell"
	MethodRunnerPause             = "runner.pause"
	MethodRunnerResume            = "runner.resume"
	MethodRunnerExportPatch       = "runner.export_patch"
	MethodRunnerDestroy           = "runner.destroy"
	MethodRunnerShutdown          = "runner.shutdown"
	NotificationRunnerStreamEvent = "runner.stream_event"
	MethodHostSecretLookup        = "host.secret.lookup"

	ErrCodeParseError     = -32700
	ErrCodeInvalidRequest = -32600
	ErrCodeMethodNotFound = -32601
	ErrCodeInvalidParams  = -32602
	ErrCodeInternal       = -32603
)

// ErrPeerClosed is returned when a call targets a closed JSON-RPC peer.
var ErrPeerClosed = errors.New("openhands wire: peer closed")

// Capabilities declares optional sandbox lifecycle features supported by this runner.
type Capabilities struct {
	PauseResume   bool `json:"pause_resume,omitempty"`
	NetworkPolicy bool `json:"network_policy,omitempty"`
	SecretLookup  bool `json:"secret_lookup,omitempty"`
	Snapshot      bool `json:"snapshot,omitempty"`
}

// InitializeParams matches protocol/factoryrunnerv1.InitializeParams.
type InitializeParams struct {
	ProtocolVersion int            `json:"protocol_version"`
	Client          string         `json:"client"`
	ClientVersion   string         `json:"client_version,omitempty"`
	Settings        map[string]any `json:"settings,omitempty"`
}

// InitializeResult matches protocol/factoryrunnerv1.InitializeResult.
type InitializeResult struct {
	ProtocolVersion int          `json:"protocol_version"`
	RunnerID        string       `json:"runner_id,omitempty"`
	RunnerVersion   string       `json:"runner_version,omitempty"`
	UpstreamVersion string       `json:"upstream_version,omitempty"`
	Compatible      bool         `json:"compatible"`
	SandboxTier     int          `json:"sandbox_tier"`
	Capabilities    Capabilities `json:"capabilities,omitempty"`
	Message         string       `json:"message,omitempty"`
}

// NetworkPolicy constrains outbound network egress inside a sandboxed environment.
type NetworkPolicy struct {
	Mode         string   `json:"mode"`
	AllowDomains []string `json:"allow_domains,omitempty"`
	AllowCIDRs   []string `json:"allow_cidrs,omitempty"`
}

// PrepareEnvParams matches protocol/factoryrunnerv1.PrepareEnvParams.
type PrepareEnvParams struct {
	EnvID         string            `json:"env_id"`
	WorkspaceDir  string            `json:"workspace_dir"`
	Image         string            `json:"image,omitempty"`
	NetworkPolicy *NetworkPolicy    `json:"network_policy,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	ReadOnly      bool              `json:"read_only,omitempty"`
	Config        map[string]any    `json:"config,omitempty"`
}

// PrepareEnvResult matches protocol/factoryrunnerv1.PrepareEnvResult.
type PrepareEnvResult struct {
	EnvID       string `json:"env_id"`
	WorkDir     string `json:"work_dir,omitempty"`
	SandboxTier int    `json:"sandbox_tier"`
}

// ExecStageParams matches protocol/factoryrunnerv1.ExecStageParams.
type ExecStageParams struct {
	EnvID        string            `json:"env_id"`
	StageRunID   string            `json:"stage_run_id"`
	Harness      string            `json:"harness,omitempty"`
	Model        string            `json:"model,omitempty"`
	Prompt       string            `json:"prompt"`
	SystemPrompt string            `json:"system_prompt,omitempty"`
	TimeoutMs    int               `json:"timeout_ms,omitempty"`
	AfterSeq     int64             `json:"after_seq,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
}

// ExecStageResult matches protocol/factoryrunnerv1.ExecStageResult.
type ExecStageResult struct {
	ExitCode          int    `json:"exit_code"`
	Output            string `json:"output,omitempty"`
	LastSeq           int64  `json:"last_seq,omitempty"`
	InputTokens       int64  `json:"input_tokens,omitempty"`
	OutputTokens      int64  `json:"output_tokens,omitempty"`
	CachedInputTokens int64  `json:"cached_input_tokens,omitempty"`
	TimedOut          bool   `json:"timed_out,omitempty"`
}

// ExecShellParams matches protocol/factoryrunnerv1.ExecShellParams.
type ExecShellParams struct {
	EnvID          string            `json:"env_id"`
	Command        string            `json:"command"`
	Args           []string          `json:"args,omitempty"`
	WorkDir        string            `json:"work_dir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutMs      int               `json:"timeout_ms,omitempty"`
	MaxStderrBytes int               `json:"max_stderr_bytes,omitempty"`
}

// ExecShellResult matches protocol/factoryrunnerv1.ExecShellResult.
type ExecShellResult struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout,omitempty"`
	StderrTail      string `json:"stderr_tail,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
	TimedOut        bool   `json:"timed_out,omitempty"`
	DurationMs      int64  `json:"duration_ms,omitempty"`
}

// PauseParams matches protocol/factoryrunnerv1.PauseParams.
type PauseParams struct {
	EnvID  string `json:"env_id"`
	Reason string `json:"reason,omitempty"`
}

// PauseResult matches protocol/factoryrunnerv1.PauseResult.
type PauseResult struct {
	Paused     bool   `json:"paused"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

// ResumeParams matches protocol/factoryrunnerv1.ResumeParams.
type ResumeParams struct {
	EnvID      string `json:"env_id"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

// ResumeResult matches protocol/factoryrunnerv1.ResumeResult.
type ResumeResult struct {
	Resumed bool `json:"resumed"`
}

// ExportPatchParams matches protocol/factoryrunnerv1.ExportPatchParams.
type ExportPatchParams struct {
	EnvID    string `json:"env_id"`
	BaseRef  string `json:"base_ref,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// ExportPatchResult matches protocol/factoryrunnerv1.ExportPatchResult.
type ExportPatchResult struct {
	Patch     string `json:"patch"`
	BaseSHA   string `json:"base_sha,omitempty"`
	HeadSHA   string `json:"head_sha,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// DestroyParams matches protocol/factoryrunnerv1.DestroyParams.
type DestroyParams struct {
	EnvID string `json:"env_id"`
	Force bool   `json:"force,omitempty"`
}

// DestroyResult matches protocol/factoryrunnerv1.DestroyResult.
type DestroyResult struct {
	Destroyed bool `json:"destroyed"`
}

// ShutdownParams matches protocol/factoryrunnerv1.ShutdownParams.
type ShutdownParams struct {
	Reason    string `json:"reason,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// ShutdownResult matches protocol/factoryrunnerv1.ShutdownResult.
type ShutdownResult struct {
	OK bool `json:"ok"`
}

// StreamEventNotification matches protocol/factoryrunnerv1.StreamEventNotification.
type StreamEventNotification struct {
	EnvID       string          `json:"env_id"`
	StageRunID  string          `json:"stage_run_id,omitempty"`
	Seq         int64           `json:"seq"`
	Stream      string          `json:"stream,omitempty"`
	Kind        string          `json:"kind"`
	Data        string          `json:"data,omitempty"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	TimestampMs int64           `json:"timestamp_ms,omitempty"`
}

// SecretLookupParams matches host.secret.lookup reverse-RPC request payloads.
type SecretLookupParams struct {
	Scope   string `json:"scope"`
	Key     string `json:"key"`
	Purpose string `json:"purpose,omitempty"`
}

// SecretLookupResult matches host.secret.lookup reverse-RPC response payloads.
type SecretLookupResult struct {
	Found bool   `json:"found"`
	Value string `json:"value,omitempty"`
}

// RPCError represents a JSON-RPC 2.0 error payload.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error formats the RPC error for Go callers.
func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// RequestHandler processes an inbound JSON-RPC 2.0 request.
type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError)

// NotificationHandler processes an inbound JSON-RPC 2.0 notification.
type NotificationHandler func(ctx context.Context, method string, params json.RawMessage)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcCallFrame struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcNotifyFrame struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResultFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type rpcErrorFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   *RPCError       `json:"error"`
}

type callResult struct {
	result json.RawMessage
	err    *RPCError
}

// Peer implements bidirectional NDJSON JSON-RPC 2.0 framing over stdio streams.
type Peer struct {
	r            io.Reader
	w            io.Writer
	closer       io.Closer
	handler      RequestHandler
	onNotify     NotificationHandler
	maxLineBytes int

	writeMu sync.Mutex
	nextID  atomic.Int64

	ctx    context.Context
	cancel context.CancelFunc

	mu           sync.Mutex
	closed       bool
	shuttingDown atomic.Bool
	readErr      error
	pending      map[string]chan callResult
	done         chan struct{}
	closeOnce    sync.Once
	reqWG        sync.WaitGroup
}

// NewPeer constructs a bidirectional NDJSON JSON-RPC 2.0 peer.
func NewPeer(r io.Reader, w io.Writer, handler RequestHandler, onNotify NotificationHandler, closer io.Closer) *Peer {
	ctx, cancel := context.WithCancel(context.Background())
	return &Peer{
		r:            r,
		w:            w,
		closer:       closer,
		handler:      handler,
		onNotify:     onNotify,
		maxLineBytes: DefaultMaxLineBytes,
		ctx:          ctx,
		cancel:       cancel,
		pending:      make(map[string]chan callResult),
		done:         make(chan struct{}),
	}
}

// Run reads NDJSON frames from the input stream until EOF, error, or Close.
func (p *Peer) Run() error {
	var termErr error
	defer func() {
		if termErr != nil && !errors.Is(termErr, io.EOF) {
			p.cancel()
		}
		p.reqWG.Wait()
		p.cancel()
		p.mu.Lock()
		p.closed = true
		if termErr != nil && !errors.Is(termErr, io.EOF) {
			p.readErr = termErr
		}
		for k, ch := range p.pending {
			close(ch)
			delete(p.pending, k)
		}
		p.mu.Unlock()
		close(p.done)
	}()

	reader := bufio.NewReaderSize(p.r, 64<<10)
	for {
		line, oversized, err := readBoundedNDJSONLine(reader, p.maxLineBytes)
		if oversized {
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				termErr = err
				return err
			}
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			p.dispatchLine(trimmed)
		}
		if err != nil {
			if errors.Is(err, io.EOF) || p.shuttingDown.Load() {
				return nil
			}
			termErr = err
			return err
		}
		if p.shuttingDown.Load() {
			return nil
		}
	}
}

// Done returns a channel closed once Run has drained all handlers and exited.
func (p *Peer) Done() <-chan struct{} {
	return p.done
}

// WaitRequests waits for in-flight inbound handlers to flush responses or ctx to expire.
func (p *Peer) WaitRequests(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		p.reqWG.Wait()
		close(done)
	}()
	if ctx == nil {
		<-done
		return
	}
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// RequestShutdown marks the peer to close cleanly once the active response flushes.
func (p *Peer) RequestShutdown() {
	p.shuttingDown.Store(true)
}

// Close cancels active requests, unblocks pending calls, and closes any underlying closer.
func (p *Peer) Close() error {
	var closeErr error
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		for k, ch := range p.pending {
			close(ch)
			delete(p.pending, k)
		}
		p.mu.Unlock()
		p.cancel()
		if p.closer != nil {
			closeErr = p.closer.Close()
		}
	})
	return closeErr
}

// Notify writes a JSON-RPC 2.0 notification frame to the peer output stream.
func (p *Peer) Notify(method string, params any) error {
	return p.sendFrame(rpcNotifyFrame{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}

// Call sends a JSON-RPC 2.0 request to the remote peer and decodes its result into out.
func (p *Peer) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	id := p.nextID.Add(1)
	idKey := strconv.FormatInt(id, 10)
	ch := make(chan callResult, 1)

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrPeerClosed
	}
	p.pending[idKey] = ch
	p.mu.Unlock()

	if err := p.sendFrame(rpcCallFrame{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}); err != nil {
		p.mu.Lock()
		delete(p.pending, idKey)
		p.mu.Unlock()
		return err
	}

	select {
	case res, ok := <-ch:
		if !ok {
			return ErrPeerClosed
		}
		return decodeCallResult(method, res, out)
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.pending, idKey)
		p.mu.Unlock()
		return ctx.Err()
	case <-p.done:
		select {
		case res, ok := <-ch:
			if ok {
				return decodeCallResult(method, res, out)
			}
		default:
		}
		return ErrPeerClosed
	}
}

var openhandsFrameBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 512))
	},
}

func putOpenHandsFrameBuf(buf *bytes.Buffer) {
	if buf.Cap() <= 64<<10 {
		openhandsFrameBufPool.Put(buf)
	}
}

func (p *Peer) sendFrame(v any) error {
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return ErrPeerClosed
	}
	buf := openhandsFrameBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer putOpenHandsFrameBuf(buf)
	if err := json.NewEncoder(buf).Encode(v); err != nil {
		return err
	}
	p.writeMu.Lock()
	_, err := p.w.Write(buf.Bytes())
	p.writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPeerClosed, err)
	}
	return nil
}

func (p *Peer) dispatchLine(line []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return
	}
	rawID, hasID := trimJSON(env.ID)
	if env.Method != "" {
		paramsCopy := append(json.RawMessage(nil), env.Params...)
		if !hasID {
			if p.onNotify != nil {
				p.onNotify(p.ctx, env.Method, paramsCopy)
			}
			return
		}
		idCopy := append(json.RawMessage(nil), rawID...)
		method := env.Method
		p.reqWG.Add(1)
		go func() {
			defer p.reqWG.Done()
			var res any
			var rpcErr *RPCError
			if p.handler != nil {
				res, rpcErr = p.handler(p.ctx, method, paramsCopy)
			} else {
				rpcErr = &RPCError{Code: ErrCodeMethodNotFound, Message: "method not found: " + method}
			}
			if rpcErr != nil {
				_ = p.sendFrame(rpcErrorFrame{JSONRPC: "2.0", ID: idCopy, Error: rpcErr})
			} else {
				if res == nil {
					res = struct{}{}
				}
				_ = p.sendFrame(rpcResultFrame{JSONRPC: "2.0", ID: idCopy, Result: res})
			}
			if p.shuttingDown.Load() {
				_ = p.Close()
			}
		}()
		return
	}
	if !hasID {
		return
	}
	idKey := normalizeIDKey(rawID)
	p.mu.Lock()
	ch := p.pending[idKey]
	delete(p.pending, idKey)
	p.mu.Unlock()
	if ch != nil {
		var resCopy json.RawMessage
		if len(env.Result) > 0 {
			resCopy = append(json.RawMessage(nil), env.Result...)
		}
		ch <- callResult{result: resCopy, err: env.Error}
	}
}

func decodeCallResult(method string, res callResult, out any) error {
	if res.err != nil {
		return res.err
	}
	if trimmed, ok := trimJSON(res.result); out != nil && ok {
		if err := json.Unmarshal(trimmed, out); err != nil {
			return fmt.Errorf("openhands wire: decode %s result: %w", method, err)
		}
	}
	return nil
}

func trimJSON(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	return trimmed, true
}

func normalizeIDKey(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if unq, err := strconv.Unquote(s); err == nil {
		return unq
	}
	return s
}

func readBoundedNDJSONLine(r *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	chunk, err := r.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		if len(chunk) > maxBytes {
			return nil, true, err
		}
		return chunk, false, err
	}
	oversized := len(chunk) > maxBytes
	var buf []byte
	if !oversized {
		buf = make([]byte, len(chunk), min(max(len(chunk)*2, 4096), maxBytes))
		copy(buf, chunk)
	}
	for {
		chunk, err = r.ReadSlice('\n')
		if !oversized {
			if len(buf)+len(chunk) > maxBytes {
				oversized = true
				buf = nil
			} else {
				buf = append(buf, chunk...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, oversized, err
	}
}

// RingBuffer stores the trailing cap bytes written to it and tracks truncation.
type RingBuffer struct {
	mu        sync.Mutex
	buf       []byte
	cap       int
	start     int
	size      int
	truncated bool
}

// NewRingBuffer constructs a bounded tail ring buffer with the given byte capacity.
func NewRingBuffer(capacity int) *RingBuffer {
	if capacity <= 0 {
		capacity = DefaultStderrRingBytes
	}
	return &RingBuffer{
		buf: make([]byte, capacity),
		cap: capacity,
	}
}

// Write appends p into the circular tail buffer, dropping oldest bytes when full.
func (r *RingBuffer) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	origLen := len(p)
	if origLen == 0 {
		return 0, nil
	}
	if origLen >= r.cap {
		if r.size > 0 || origLen > r.cap {
			r.truncated = true
		}
		copy(r.buf, p[origLen-r.cap:])
		r.start = 0
		r.size = r.cap
		return origLen, nil
	}
	if r.size+origLen > r.cap {
		r.truncated = true
	}
	writePos := (r.start + r.size) % r.cap
	first := min(origLen, r.cap-writePos)
	copy(r.buf[writePos:], p[:first])
	rem := origLen - first
	if rem > 0 {
		copy(r.buf[0:], p[first:])
	}
	if r.size+origLen <= r.cap {
		r.size += origLen
	} else {
		overflow := (r.size + origLen) - r.cap
		r.start = (r.start + overflow) % r.cap
		r.size = r.cap
	}
	return origLen, nil
}

// String returns the retained tail bytes in chronological order.
func (r *RingBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size == 0 {
		return ""
	}
	out := make([]byte, r.size)
	first := min(r.size, r.cap-r.start)
	copy(out, r.buf[r.start:r.start+first])
	if first < r.size {
		copy(out[first:], r.buf[:r.size-first])
	}
	return string(out)
}

// Truncated reports whether any written bytes were evicted by the ring capacity.
func (r *RingBuffer) Truncated() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.truncated
}
