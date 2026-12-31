package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

const (
	// ProtocolVersion matches protocol/factoryrunnerv1.ProtocolVersion.
	ProtocolVersion = 1
	// RunnerID is the canonical manifest identifier for the Docker runner plugin.
	RunnerID = "docker"
	// RunnerVersion is the semantic version reported during runner.initialize.
	RunnerVersion = "0.1.0"
	// SandboxTier is the Tier 3 container isolation level of this runner.
	SandboxTier = 3

	// DefaultMaxLineBytes bounds a single inbound NDJSON RPC frame (16 MiB).
	DefaultMaxLineBytes = 16 << 20
	// DefaultStderrRingBytes bounds captured stderr tail to 8 KiB.
	DefaultStderrRingBytes = 8 * 1024
	// DefaultStdoutCapBytes bounds captured stdout output to 256 KiB.
	DefaultStdoutCapBytes = 256 * 1024
	// DefaultPatchMaxBytes bounds exported git diff patch size to 4 MiB.
	DefaultPatchMaxBytes = 4 << 20

	// MethodRunnerInitialize probes Docker availability and negotiates capabilities.
	MethodRunnerInitialize = "runner.initialize"
	// MethodRunnerPrepareEnv provisions an isolated Docker container for a workspace.
	MethodRunnerPrepareEnv = "runner.prepare_env"
	// MethodRunnerExecStage executes an agent stage inside a prepared container.
	MethodRunnerExecStage = "runner.exec_stage"
	// MethodRunnerExecShell executes a bounded shell check inside a prepared container.
	MethodRunnerExecShell = "runner.exec_shell"
	// MethodRunnerPause reports unsupported pause capability on the Docker runner.
	MethodRunnerPause = "runner.pause"
	// MethodRunnerResume reports unsupported resume capability on the Docker runner.
	MethodRunnerResume = "runner.resume"
	// MethodRunnerExportPatch exports an offline git diff patch from a workspace container.
	MethodRunnerExportPatch = "runner.export_patch"
	// MethodRunnerDestroy force-removes a tracked container environment.
	MethodRunnerDestroy = "runner.destroy"
	// MethodRunnerShutdown tears down all tracked containers and stops the plugin cleanly.
	MethodRunnerShutdown = "runner.shutdown"
	// NotificationRunnerStreamEvent streams incremental stdout and stderr chunks.
	NotificationRunnerStreamEvent = "runner.stream_event"

	// ErrCodeParseError is the JSON-RPC 2.0 parse error code.
	ErrCodeParseError = -32700
	// ErrCodeInvalidRequest is the JSON-RPC 2.0 invalid request code.
	ErrCodeInvalidRequest = -32600
	// ErrCodeMethodNotFound is the JSON-RPC 2.0 method not found code.
	ErrCodeMethodNotFound = -32601
	// ErrCodeInvalidParams is the JSON-RPC 2.0 invalid params code.
	ErrCodeInvalidParams = -32602
	// ErrCodeInternal is the JSON-RPC 2.0 internal error code.
	ErrCodeInternal = -32603
	// ErrCodeUnsupported signals an unsupported optional runner capability.
	ErrCodeUnsupported = -32001
)

// Capabilities mirrors protocol/factoryrunnerv1.Capabilities.
type Capabilities struct {
	PauseResume   bool `json:"pause_resume,omitempty"`
	NetworkPolicy bool `json:"network_policy,omitempty"`
	SecretLookup  bool `json:"secret_lookup,omitempty"`
	Snapshot      bool `json:"snapshot,omitempty"`
}

// InitializeParams mirrors protocol/factoryrunnerv1.InitializeParams.
type InitializeParams struct {
	ProtocolVersion int            `json:"protocol_version"`
	Client          string         `json:"client"`
	ClientVersion   string         `json:"client_version,omitempty"`
	Settings        map[string]any `json:"settings,omitempty"`
}

// InitializeResult mirrors protocol/factoryrunnerv1.InitializeResult.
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

// NetworkPolicy mirrors protocol/factoryrunnerv1.NetworkPolicy.
type NetworkPolicy struct {
	Mode         string   `json:"mode"`
	AllowDomains []string `json:"allow_domains,omitempty"`
	AllowCIDRs   []string `json:"allow_cidrs,omitempty"`
}

// PrepareEnvParams mirrors protocol/factoryrunnerv1.PrepareEnvParams.
type PrepareEnvParams struct {
	EnvID         string            `json:"env_id"`
	WorkspaceDir  string            `json:"workspace_dir"`
	Image         string            `json:"image,omitempty"`
	NetworkPolicy *NetworkPolicy    `json:"network_policy,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	ReadOnly      bool              `json:"read_only,omitempty"`
	Config        map[string]any    `json:"config,omitempty"`
}

// PrepareEnvResult mirrors protocol/factoryrunnerv1.PrepareEnvResult.
type PrepareEnvResult struct {
	EnvID       string `json:"env_id"`
	WorkDir     string `json:"work_dir,omitempty"`
	SandboxTier int    `json:"sandbox_tier"`
}

// ExecStageParams mirrors protocol/factoryrunnerv1.ExecStageParams.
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

// ExecStageResult mirrors protocol/factoryrunnerv1.ExecStageResult.
type ExecStageResult struct {
	ExitCode          int    `json:"exit_code"`
	Output            string `json:"output,omitempty"`
	LastSeq           int64  `json:"last_seq,omitempty"`
	InputTokens       int64  `json:"input_tokens,omitempty"`
	OutputTokens      int64  `json:"output_tokens,omitempty"`
	CachedInputTokens int64  `json:"cached_input_tokens,omitempty"`
	TimedOut          bool   `json:"timed_out,omitempty"`
}

// ExecShellParams mirrors protocol/factoryrunnerv1.ExecShellParams.
type ExecShellParams struct {
	EnvID          string            `json:"env_id"`
	Command        string            `json:"command"`
	Args           []string          `json:"args,omitempty"`
	WorkDir        string            `json:"work_dir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	TimeoutMs      int               `json:"timeout_ms,omitempty"`
	MaxStderrBytes int               `json:"max_stderr_bytes,omitempty"`
}

// ExecShellResult mirrors protocol/factoryrunnerv1.ExecShellResult.
type ExecShellResult struct {
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout,omitempty"`
	StderrTail      string `json:"stderr_tail,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
	TimedOut        bool   `json:"timed_out,omitempty"`
	DurationMs      int64  `json:"duration_ms,omitempty"`
}

// PauseParams mirrors protocol/factoryrunnerv1.PauseParams.
type PauseParams struct {
	EnvID  string `json:"env_id"`
	Reason string `json:"reason,omitempty"`
}

// PauseResult mirrors protocol/factoryrunnerv1.PauseResult.
type PauseResult struct {
	Paused     bool   `json:"paused"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

// ResumeParams mirrors protocol/factoryrunnerv1.ResumeParams.
type ResumeParams struct {
	EnvID      string `json:"env_id"`
	SnapshotID string `json:"snapshot_id,omitempty"`
}

// ResumeResult mirrors protocol/factoryrunnerv1.ResumeResult.
type ResumeResult struct {
	Resumed bool `json:"resumed"`
}

// ExportPatchParams mirrors protocol/factoryrunnerv1.ExportPatchParams.
type ExportPatchParams struct {
	EnvID    string `json:"env_id"`
	BaseRef  string `json:"base_ref,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// ExportPatchResult mirrors protocol/factoryrunnerv1.ExportPatchResult.
type ExportPatchResult struct {
	Patch     string `json:"patch"`
	BaseSHA   string `json:"base_sha,omitempty"`
	HeadSHA   string `json:"head_sha,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// DestroyParams mirrors protocol/factoryrunnerv1.DestroyParams.
type DestroyParams struct {
	EnvID string `json:"env_id"`
	Force bool   `json:"force,omitempty"`
}

// DestroyResult mirrors protocol/factoryrunnerv1.DestroyResult.
type DestroyResult struct {
	Destroyed bool `json:"destroyed"`
}

// ShutdownParams mirrors protocol/factoryrunnerv1.ShutdownParams.
type ShutdownParams struct {
	Reason    string `json:"reason,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// ShutdownResult mirrors protocol/factoryrunnerv1.ShutdownResult.
type ShutdownResult struct {
	OK bool `json:"ok"`
}

// StreamEventNotification mirrors protocol/factoryrunnerv1.StreamEventNotification.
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

// RPCError represents a JSON-RPC 2.0 error response payload.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error formats the JSON-RPC error for Go callers.
func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

// RequestHandler processes one inbound JSON-RPC 2.0 request.
type RequestHandler func(ctx context.Context, method string, params json.RawMessage) (any, *RPCError)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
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

type rpcNotifyFrame struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// RPCServer implements a stdio NDJSON JSON-RPC 2.0 server with zero idle polling.
type RPCServer struct {
	r            io.Reader
	w            io.Writer
	handler      RequestHandler
	maxLineBytes int

	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex
	mu      sync.Mutex
	closed  bool
	reqWG   sync.WaitGroup
}

// NewRPCServer creates a bounded NDJSON JSON-RPC 2.0 server reading r and writing w.
func NewRPCServer(r io.Reader, w io.Writer, handler RequestHandler) *RPCServer {
	ctx, cancel := context.WithCancel(context.Background())
	return &RPCServer{
		r:            r,
		w:            w,
		handler:      handler,
		maxLineBytes: DefaultMaxLineBytes,
		ctx:          ctx,
		cancel:       cancel,
	}
}

// Notify emits a JSON-RPC 2.0 notification frame to the peer.
func (s *RPCServer) Notify(method string, params any) error {
	return s.sendFrame(rpcNotifyFrame{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	})
}

// Close stops accepting new writes and cancels in-flight request contexts.
func (s *RPCServer) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	return nil
}

// WaitRequests blocks until all in-flight RPC handlers finish or ctx expires.
func (s *RPCServer) WaitRequests(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		s.reqWG.Wait()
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

// Run reads inbound NDJSON requests until EOF, error, or Close.
func (s *RPCServer) Run() error {
	defer func() {
		s.reqWG.Wait()
		s.cancel()
	}()

	reader := bufio.NewReaderSize(s.r, 64<<10)
	for {
		line, oversized, err := readBoundedNDJSONLine(reader, s.maxLineBytes)
		if oversized {
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			s.dispatchLine(trimmed)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (s *RPCServer) dispatchLine(line []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		_ = s.sendFrame(rpcErrorFrame{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &RPCError{Code: ErrCodeParseError, Message: "invalid json frame"},
		})
		return
	}
	rawID, hasID := trimJSON(env.ID)
	if env.Method == "" {
		if hasID {
			_ = s.sendFrame(rpcErrorFrame{
				JSONRPC: "2.0",
				ID:      rawID,
				Error:   &RPCError{Code: ErrCodeInvalidRequest, Message: "missing method"},
			})
		}
		return
	}
	if !hasID {
		return
	}
	idCopy := append(json.RawMessage(nil), rawID...)
	paramsCopy := append(json.RawMessage(nil), env.Params...)
	method := env.Method

	s.reqWG.Add(1)
	go func() {
		defer s.reqWG.Done()
		var res any
		var rpcErr *RPCError
		if s.handler != nil {
			res, rpcErr = s.handler(s.ctx, method, paramsCopy)
		} else {
			rpcErr = &RPCError{Code: ErrCodeMethodNotFound, Message: "method not found: " + method}
		}
		if rpcErr != nil {
			_ = s.sendFrame(rpcErrorFrame{JSONRPC: "2.0", ID: idCopy, Error: rpcErr})
			return
		}
		if res == nil {
			res = struct{}{}
		}
		_ = s.sendFrame(rpcResultFrame{JSONRPC: "2.0", ID: idCopy, Result: res})
	}()
}

var dockerFrameBufPool = sync.Pool{
	New: func() any {
		return bytes.NewBuffer(make([]byte, 0, 512))
	},
}

func putDockerFrameBuf(buf *bytes.Buffer) {
	if buf.Cap() <= 64<<10 {
		dockerFrameBufPool.Put(buf)
	}
}

func (s *RPCServer) sendFrame(v any) error {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return io.ErrClosedPipe
	}
	buf := dockerFrameBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer putDockerFrameBuf(buf)
	if err := json.NewEncoder(buf).Encode(v); err != nil {
		return err
	}
	s.writeMu.Lock()
	_, err := s.w.Write(buf.Bytes())
	s.writeMu.Unlock()
	return err
}

func trimJSON(raw []byte) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	return trimmed, true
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

// RingBuffer retains only the trailing Cap bytes written to it.
type RingBuffer struct {
	mu        sync.Mutex
	buf       []byte
	cap       int
	pos       int
	full      bool
	total     int64
	truncated bool
}

// NewRingBuffer allocates a thread-safe RingBuffer bounded to maxBytes.
func NewRingBuffer(maxBytes int) *RingBuffer {
	if maxBytes <= 0 {
		maxBytes = DefaultStderrRingBytes
	}
	return &RingBuffer{
		buf: make([]byte, maxBytes),
		cap: maxBytes,
	}
}

// Write appends p into the circular buffer, discarding oldest bytes past capacity.
func (r *RingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.total += int64(len(p))
	if r.total > int64(r.cap) {
		r.truncated = true
	}
	if len(p) >= r.cap {
		copy(r.buf, p[len(p)-r.cap:])
		r.pos = 0
		r.full = true
		return len(p), nil
	}
	first := min(r.cap-r.pos, len(p))
	copy(r.buf[r.pos:], p[:first])
	rem := len(p) - first
	if rem > 0 {
		copy(r.buf[0:], p[first:])
		r.pos = rem
		r.full = true
		return len(p), nil
	}
	r.pos += first
	if r.pos == r.cap {
		r.pos = 0
		r.full = true
	}
	return len(p), nil
}

// Bytes returns an ordered copy of the trailing bytes currently retained.
func (r *RingBuffer) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		out := make([]byte, r.pos)
		copy(out, r.buf[:r.pos])
		return out
	}
	out := make([]byte, r.cap)
	tail := r.cap - r.pos
	copy(out, r.buf[r.pos:])
	copy(out[tail:], r.buf[:r.pos])
	return out
}

// String returns the retained trailing bytes as a string.
func (r *RingBuffer) String() string {
	return string(r.Bytes())
}

// Truncated reports whether written bytes exceeded the ring capacity.
func (r *RingBuffer) Truncated() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.truncated
}

type cappedPrefixWriter struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newCappedPrefixWriter(limit int) *cappedPrefixWriter {
	if limit <= 0 {
		limit = DefaultPatchMaxBytes
	}
	return &cappedPrefixWriter{limit: limit}
}

func (w *cappedPrefixWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rem := w.limit - w.buf.Len()
	if rem <= 0 {
		w.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = w.buf.Write(p[:rem])
		w.truncated = true
		return len(p), nil
	}
	_, _ = w.buf.Write(p)
	return len(p), nil
}

func (w *cappedPrefixWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *cappedPrefixWriter) Truncated() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.truncated
}
