package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// ClientConfig configures a local JSON-RPC 2.0 client.
type ClientConfig struct {
	MaxMessageBytes int
	OnNotification  func(method string, params json.RawMessage)
}

func (c ClientConfig) withDefaults() ClientConfig {
	if c.MaxMessageBytes <= 0 || c.MaxMessageBytes > rpcv1.MaxControlMessageBytes {
		c.MaxMessageBytes = rpcv1.MaxControlMessageBytes
	}
	return c
}

// Client is a full-duplex JSON-RPC 2.0 client over a local IPC stream.
type Client struct {
	cfg     ClientConfig
	rw      io.ReadWriteCloser
	writeMu sync.Mutex

	nextID atomic.Uint64

	mu      sync.Mutex
	pending map[string]chan rpcv1.Response
	closed  bool
	done    chan struct{}
	readErr error
}

// NewClient wraps an open local IPC stream as a JSON-RPC 2.0 client.
func NewClient(rw io.ReadWriteCloser, cfg ClientConfig) *Client {
	c := &Client{
		cfg:     cfg.withDefaults(),
		rw:      rw,
		pending: make(map[string]chan rpcv1.Response),
		done:    make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// Hello performs the rpc.hello version handshake.
func (c *Client) Hello(ctx context.Context, clientName, version string) (rpcv1.HelloResult, error) {
	var out rpcv1.HelloResult
	err := c.Call(ctx, rpcv1.MethodHello, rpcv1.HelloParams{
		APIVersion: rpcv1.APIVersion,
		Client:     clientName,
		Version:    version,
	}, &out)
	return out, err
}

// Call invokes a JSON-RPC 2.0 method and decodes its result into out if non-nil.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	id := rpcv1.IntID(c.nextID.Add(1))
	req, err := rpcv1.NewRequest(id, method, params)
	if err != nil {
		return err
	}

	respCh := make(chan rpcv1.Response, 1)
	key := id.String()

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrClientClosed
	}
	c.pending[key] = respCh
	c.mu.Unlock()

	if err := c.writeMsg(req); err != nil {
		c.removePending(key)
		return err
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			return c.closedError()
		}
		if resp.Error != nil {
			return resp.Error
		}
		if out != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, out); err != nil {
				return fmt.Errorf("ipc: decode result for %s: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.removePending(key)
		// Best-effort cancellation notification to the server.
		if note, nerr := rpcv1.NewNotification(rpcv1.MethodCancelRequest, rpcv1.CancelRequestParams{ID: id}); nerr == nil {
			_ = c.writeMsg(note)
		}
		return ctx.Err()
	case <-c.done:
		return c.closedError()
	}
}

// Notify sends a JSON-RPC 2.0 notification (no response expected).
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	note, err := rpcv1.NewNotification(method, params)
	if err != nil {
		return err
	}
	return c.writeMsg(note)
}

// Close closes the underlying transport and wakes all pending callers.
func (c *Client) Close() error {
	c.mu.Lock()
	already := c.closed
	c.closed = true
	c.mu.Unlock()
	if already {
		return nil
	}
	return c.rw.Close()
}

func (c *Client) writeMsg(msg any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return rpcv1.WriteMessageBounded(c.rw, msg, c.cfg.MaxMessageBytes)
}

func (c *Client) removePending(key string) {
	c.mu.Lock()
	delete(c.pending, key)
	c.mu.Unlock()
}

func (c *Client) closedError() error {
	c.mu.Lock()
	err := c.readErr
	c.mu.Unlock()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return ErrClientClosed
}

func (c *Client) readLoop() {
	defer func() {
		c.mu.Lock()
		c.closed = true
		for k, ch := range c.pending {
			close(ch)
			delete(c.pending, k)
		}
		c.mu.Unlock()
		close(c.done)
	}()

	reader := bufio.NewReaderSize(c.rw, 64<<10)
	for {
		raw, err := rpcv1.ReadMessage(reader, c.cfg.MaxMessageBytes)
		if err != nil {
			c.mu.Lock()
			c.readErr = err
			c.mu.Unlock()
			return
		}

		// Distinguish incoming server notifications from responses.
		var probe struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(raw, &probe) == nil && probe.Method != "" {
			if c.cfg.OnNotification != nil {
				c.cfg.OnNotification(probe.Method, probe.Params)
			}
			continue
		}

		var resp rpcv1.Response
		if err := json.Unmarshal(raw, &resp); err != nil {
			continue
		}
		if resp.ID == nil || !resp.ID.IsSet() {
			continue
		}
		key := resp.ID.String()
		c.mu.Lock()
		ch := c.pending[key]
		delete(c.pending, key)
		c.mu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
}
