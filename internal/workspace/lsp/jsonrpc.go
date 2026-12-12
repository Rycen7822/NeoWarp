package lsp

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

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

const (
	// DefaultMaxMessageBytes caps a single JSON-RPC LSP message payload so a
	// misbehaving server cannot allocate unbounded memory.
	DefaultMaxMessageBytes = 16 << 20

	maxHeaderLines = 64
	maxHeaderBytes = 8 << 10
)

var (
	// ErrConnClosed is returned when calling or notifying on a closed LSP connection.
	ErrConnClosed = errors.New("lsp: connection closed")
	// ErrMessageTooLarge is returned when an incoming/outgoing frame exceeds MaxMessageBytes.
	ErrMessageTooLarge = errors.New("lsp: message exceeds maximum size")
)

// RPCError represents a JSON-RPC 2.0 error response returned by a language server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements error.
func (e *RPCError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("lsp rpc error %d: %s", e.Code, e.Message)
}

// NotificationHandler receives server-initiated LSP notifications
// (e.g. "textDocument/publishDiagnostics").
type NotificationHandler func(method string, params json.RawMessage)

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcCallResult struct {
	result json.RawMessage
	err    error
}

// JSONRPCConn is a Content-Length framed JSON-RPC 2.0 client implementing
// workspace.LSPConn over an arbitrary io.Reader / io.WriteCloser pair.
type JSONRPCConn struct {
	w        io.Writer
	closer   io.Closer
	maxBytes int
	onNotify NotificationHandler

	writeMu sync.Mutex
	nextID  atomic.Int64

	mu      sync.Mutex
	pending map[int64]chan rpcCallResult
	closed  bool
	readErr error
	done    chan struct{}
}

var _ workspace.LSPConn = (*JSONRPCConn)(nil)

// JSONRPCConnOptions configures a JSONRPCConn.
type JSONRPCConnOptions struct {
	MaxMessageBytes int
	OnNotification  NotificationHandler
}

// NewJSONRPCConn wraps r and w with a Content-Length framed JSON-RPC 2.0 loop.
// Calling Close closes closer (if non-nil) and unblocks all pending calls.
func NewJSONRPCConn(r io.Reader, w io.Writer, closer io.Closer, opts JSONRPCConnOptions) *JSONRPCConn {
	maxBytes := opts.MaxMessageBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxMessageBytes
	}
	c := &JSONRPCConn{
		w:        w,
		closer:   closer,
		maxBytes: maxBytes,
		onNotify: opts.OnNotification,
		pending:  make(map[int64]chan rpcCallResult),
		done:     make(chan struct{}),
	}
	go c.readLoop(bufio.NewReader(r))
	return c
}

// Call sends a JSON-RPC request and waits for its response or ctx cancellation.
func (c *JSONRPCConn) Call(ctx context.Context, method string, params, result any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	rawParams, err := marshalOptional(params)
	if err != nil {
		return fmt.Errorf("lsp: marshal params for %s: %w", method, err)
	}

	id := c.nextID.Add(1)
	ch := make(chan rpcCallResult, 1)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrConnClosed
	}
	c.pending[id] = ch
	c.mu.Unlock()

	env := rpcEnvelope{
		JSONRPC: "2.0",
		ID:      &id,
		Method:  method,
		Params:  rawParams,
	}
	if err := c.writeMessage(env); err != nil {
		c.removePending(id)
		return err
	}

	select {
	case resp := <-ch:
		if resp.err != nil {
			return resp.err
		}
		if result != nil && len(resp.result) > 0 && !bytes.Equal(bytes.TrimSpace(resp.result), []byte("null")) {
			if err := json.Unmarshal(resp.result, result); err != nil {
				return fmt.Errorf("lsp: unmarshal result for %s: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.removePending(id)
		_ = c.Notify(context.Background(), "$/cancelRequest", map[string]any{"id": id})
		return ctx.Err()
	}
}

// Notify sends a JSON-RPC notification without expecting a response.
func (c *JSONRPCConn) Notify(ctx context.Context, method string, params any) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrConnClosed
	}

	rawParams, err := marshalOptional(params)
	if err != nil {
		return fmt.Errorf("lsp: marshal notification %s: %w", method, err)
	}
	return c.writeMessage(rpcEnvelope{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	})
}

// Close closes the underlying transport and fails any in-flight calls.
// It is idempotent.
func (c *JSONRPCConn) Close() error {
	c.failPending(ErrConnClosed)
	if c.closer != nil {
		return c.closer.Close()
	}
	return nil
}

// Done returns a channel closed once the reader goroutine exits.
func (c *JSONRPCConn) Done() <-chan struct{} {
	return c.done
}

func (c *JSONRPCConn) writeMessage(env rpcEnvelope) error {
	body, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("lsp: marshal json-rpc frame: %w", err)
	}
	if len(body) > c.maxBytes {
		return fmt.Errorf("%w: %d > %d", ErrMessageTooLarge, len(body), c.maxBytes)
	}

	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if _, err := io.WriteString(c.w, header); err != nil {
		return err
	}
	_, err = c.w.Write(body)
	return err
}

func (c *JSONRPCConn) readLoop(br *bufio.Reader) {
	defer close(c.done)
	for {
		payload, err := readLSPFrame(br, c.maxBytes)
		if err != nil {
			c.failPending(err)
			return
		}
		var env rpcEnvelope
		if err := json.Unmarshal(payload, &env); err != nil {
			continue
		}
		// Server response to our request.
		if env.ID != nil && env.Method == "" {
			ch := c.removePending(*env.ID)
			if ch != nil {
				if env.Error != nil {
					ch <- rpcCallResult{err: env.Error}
				} else {
					ch <- rpcCallResult{result: env.Result}
				}
			}
			continue
		}
		// Server-initiated notification.
		if env.Method != "" && env.ID == nil && c.onNotify != nil {
			c.onNotify(env.Method, env.Params)
		}
	}
}

func (c *JSONRPCConn) removePending(id int64) chan rpcCallResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.pending[id]
	delete(c.pending, id)
	return ch
}

func (c *JSONRPCConn) failPending(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.readErr = err
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()

	if err == nil {
		err = ErrConnClosed
	}
	for _, ch := range pending {
		ch <- rpcCallResult{err: err}
	}
}

func marshalOptional(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(data), nil
}

// readLSPFrame reads a single Content-Length framed payload from br.
func readLSPFrame(br *bufio.Reader, maxBytes int) ([]byte, error) {
	contentLen := -1
	for lines := 0; lines < maxHeaderLines; lines++ {
		line, err := readBoundedLine(br, maxHeaderBytes)
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		val := strings.TrimSpace(trimmed[colon+1:])
		if strings.EqualFold(key, "Content-Length") {
			n, convErr := strconv.Atoi(val)
			if convErr != nil || n < 0 {
				return nil, fmt.Errorf("lsp: invalid Content-Length %q", val)
			}
			contentLen = n
		}
	}
	if contentLen < 0 {
		return nil, errors.New("lsp: missing Content-Length header")
	}
	if contentLen > maxBytes {
		return nil, fmt.Errorf("%w: %d > %d", ErrMessageTooLarge, contentLen, maxBytes)
	}
	buf := make([]byte, contentLen)
	if _, err := io.ReadFull(br, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

func readBoundedLine(br *bufio.Reader, limit int) (string, error) {
	var out bytes.Buffer
	for {
		chunk, isPrefix, err := br.ReadLine()
		if err != nil {
			return "", err
		}
		if out.Len()+len(chunk) > limit {
			return "", errors.New("lsp: header line exceeds maximum length")
		}
		out.Write(chunk)
		if !isPrefix {
			return out.String(), nil
		}
	}
}
