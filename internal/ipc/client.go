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

var closedClientDone = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// Client is a full-duplex JSON-RPC 2.0 client over a local IPC stream.
type Client struct {
	cfg     ClientConfig
	rw      io.ReadWriteCloser
	writeMu sync.Mutex

	nextID atomic.Uint64

	mu       sync.Mutex
	pending  map[string]chan rpcv1.Response
	closed   bool
	rwClosed bool
	done     chan struct{}
	doneOnce sync.Once
	readErr  error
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
	if c.Closed() {
		return ErrClientClosed
	}
	note, err := rpcv1.NewNotification(method, params)
	if err != nil {
		return err
	}
	return c.writeMsg(note)
}

// Done returns a channel that is closed when the client's read loop exits or
// Close is called.
func (c *Client) Done() <-chan struct{} {
	if c == nil || c.done == nil {
		return closedClientDone
	}
	return c.done
}

// Closed reports whether the client has been closed or its underlying
// connection has exited.
func (c *Client) Closed() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Close closes the underlying transport and wakes all pending callers.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	c.closed = true
	needCloseRW := !c.rwClosed
	c.rwClosed = true
	c.mu.Unlock()
	var err error
	if needCloseRW && c.rw != nil {
		err = c.rw.Close()
	}
	c.markDone()
	return err
}

func (c *Client) markDone() {
	c.doneOnce.Do(func() {
		close(c.done)
	})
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
		needCloseRW := !c.rwClosed
		c.rwClosed = true
		for k, ch := range c.pending {
			close(ch)
			delete(c.pending, k)
		}
		c.mu.Unlock()
		if needCloseRW && c.rw != nil {
			_ = c.rw.Close()
		}
		c.markDone()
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
