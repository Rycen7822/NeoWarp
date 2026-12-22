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

// ClientConfig configures a local JSON-RPC 2.0 client or bidirectional peer.
type ClientConfig struct {
	MaxMessageBytes int
	OnNotification  func(method string, params json.RawMessage)
	OnRequest       func(ctx context.Context, method string, params json.RawMessage) (any, error)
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

const ipcReadBufSize = 128 << 10

var respChanPool = sync.Pool{
	New: func() any {
		return make(chan rpcv1.Response, 1)
	},
}

// Client is a full-duplex JSON-RPC 2.0 client over a local IPC stream.
type Client struct {
	cfg     ClientConfig
	rw      io.ReadWriteCloser
	writeMu sync.Mutex

	nextID atomic.Uint64

	reqCtx      context.Context
	reqCancel   context.CancelFunc
	handlerWG   sync.WaitGroup
	readDone    chan struct{}
	inMu        sync.Mutex
	inflightInt map[uint64]context.CancelFunc
	inflightStr map[string]context.CancelFunc

	mu         sync.Mutex
	pendingInt map[uint64]chan rpcv1.Response
	closed     bool
	rwClosed   bool
	done       chan struct{}
	doneOnce   sync.Once
	readErr    error
}

// NewClient wraps an open local IPC stream as a JSON-RPC 2.0 client.
func NewClient(rw io.ReadWriteCloser, cfg ClientConfig) *Client {
	reqCtx, reqCancel := context.WithCancel(context.Background())
	c := &Client{
		cfg:         cfg.withDefaults(),
		rw:          rw,
		reqCtx:      reqCtx,
		reqCancel:   reqCancel,
		readDone:    make(chan struct{}),
		inflightInt: make(map[uint64]context.CancelFunc),
		inflightStr: make(map[string]context.CancelFunc),
		pendingInt:  make(map[uint64]chan rpcv1.Response),
		done:        make(chan struct{}),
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
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	reqNum := c.nextID.Add(1)
	id := rpcv1.IntID(reqNum)
	req, err := rpcv1.NewRequest(id, method, params)
	if err != nil {
		return err
	}

	respCh := respChanPool.Get().(chan rpcv1.Response)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		respChanPool.Put(respCh)
		return c.closedError()
	}
	c.pendingInt[reqNum] = respCh
	c.mu.Unlock()

	if err := c.writeMsg(req); err != nil {
		c.removePending(reqNum)
		return err
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			return c.closedError()
		}
		respChanPool.Put(respCh)
		return decodeCallResponse(method, resp, out)
	case <-ctx.Done():
		c.removePending(reqNum)
		if note, nerr := rpcv1.NewNotification(rpcv1.MethodCancelRequest, rpcv1.CancelRequestParams{ID: id}); nerr == nil {
			_ = c.writeMsg(note)
		}
		return ctx.Err()
	case <-c.done:
		select {
		case resp, ok := <-respCh:
			if ok {
				respChanPool.Put(respCh)
				return decodeCallResponse(method, resp, out)
			}
		default:
		}
		return c.closedError()
	}
}

func decodeCallResponse(method string, resp rpcv1.Response, out any) error {
	if resp.Error != nil {
		return resp.Error
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("ipc: decode result for %s: %w", method, err)
		}
	}
	return nil
}

// Notify sends a JSON-RPC 2.0 notification (no response expected).
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if c.Closed() {
		return c.closedError()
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

// CloseWrite half-closes the underlying transport's write side if supported
// (for example, closing child stdin while continuing to drain stdout).
func (c *Client) CloseWrite() error {
	if c == nil || c.rw == nil {
		return nil
	}
	cw, ok := c.rw.(interface{ CloseWrite() error })
	if !ok {
		return nil
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return cw.CloseWrite()
}

// Close closes the underlying transport and wakes all pending callers.
func (c *Client) Close() error {
	return c.CloseWithError(nil)
}

// CloseWithError closes the transport and records reason as the error returned
// to pending and subsequent calls when non-nil.
func (c *Client) CloseWithError(reason error) error {
	if c == nil {
		return nil
	}
	if c.reqCancel != nil {
		c.reqCancel()
	}
	c.mu.Lock()
	c.closed = true
	if reason != nil && (c.readErr == nil || errors.Is(c.readErr, io.EOF)) {
		c.readErr = reason
	}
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

// Wait blocks until the read loop and any in-flight OnRequest handlers exit.
func (c *Client) Wait() {
	if c == nil {
		return
	}
	if c.readDone != nil {
		<-c.readDone
	}
	c.handlerWG.Wait()
}

func (c *Client) markDone() {
	c.doneOnce.Do(func() {
		close(c.done)
	})
}

func (c *Client) writeMsg(msg any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.Closed() {
		return c.closedError()
	}
	return rpcv1.WriteMessageBounded(c.rw, msg, c.cfg.MaxMessageBytes)
}

func (c *Client) writeErrorResponse(id *rpcv1.ID, code int, msg string, data any) {
	resp, err := rpcv1.NewErrorResponse(id, code, msg, data)
	if err != nil {
		resp, err = rpcv1.NewErrorResponse(id, code, msg, nil)
		if err != nil {
			return
		}
	}
	if werr := c.writeMsg(resp); errors.Is(werr, rpcv1.ErrMessageTooLarge) {
		writeCompactTooLarge(c.writeMsg, id)
	}
}

func (c *Client) dispatchRequest(req rpcv1.Request) {
	callCtx, cancel := context.WithCancel(c.reqCtx)
	var idNum uint64
	var useInt bool
	var idStr string
	if req.ID != nil && req.ID.IsSet() {
		if n, ok := req.ID.Uint64(); ok {
			idNum = n
			useInt = true
			c.inMu.Lock()
			c.inflightInt[idNum] = cancel
			c.inMu.Unlock()
		} else {
			idStr = req.ID.String()
			c.inMu.Lock()
			c.inflightStr[idStr] = cancel
			c.inMu.Unlock()
		}
	}

	c.handlerWG.Add(1)
	go func() {
		defer c.handlerWG.Done()
		defer func() {
			cancel()
			if useInt {
				c.inMu.Lock()
				delete(c.inflightInt, idNum)
				c.inMu.Unlock()
			} else if idStr != "" {
				c.inMu.Lock()
				delete(c.inflightStr, idStr)
				c.inMu.Unlock()
			}
		}()

		res, err := c.cfg.OnRequest(callCtx, req.Method, req.Params)
		if err != nil {
			code, msg, data := mapRPCError(err, nil)
			c.writeErrorResponse(req.ID, code, msg, data)
			return
		}
		resp, respErr := rpcv1.NewResultResponse(*req.ID, res)
		if respErr != nil {
			c.writeErrorResponse(req.ID, rpcv1.CodeInternalError, respErr.Error(), nil)
			return
		}
		if werr := c.writeMsg(resp); errors.Is(werr, rpcv1.ErrMessageTooLarge) {
			writeCompactTooLarge(c.writeMsg, req.ID)
		}
	}()
}

func (c *Client) handleCancelRequest(raw json.RawMessage) {
	var params rpcv1.CancelRequestParams
	if err := json.Unmarshal(raw, &params); err != nil || !params.ID.IsSet() {
		return
	}
	c.inMu.Lock()
	var cancel context.CancelFunc
	if n, ok := params.ID.Uint64(); ok {
		cancel = c.inflightInt[n]
	} else {
		cancel = c.inflightStr[params.ID.String()]
	}
	c.inMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *Client) removePending(id uint64) {
	c.mu.Lock()
	delete(c.pendingInt, id)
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
		if c.reqCancel != nil {
			c.reqCancel()
		}
		c.mu.Lock()
		c.closed = true
		needCloseRW := !c.rwClosed
		c.rwClosed = true
		for k, ch := range c.pendingInt {
			close(ch)
			delete(c.pendingInt, k)
		}
		c.mu.Unlock()
		if needCloseRW && c.rw != nil {
			_ = c.rw.Close()
		}
		c.markDone()
		close(c.readDone)
	}()

	reader := bufio.NewReaderSize(c.rw, ipcReadBufSize)
	for {
		raw, err := rpcv1.ReadMessage(reader, c.cfg.MaxMessageBytes)
		if err != nil {
			if c.cfg.OnRequest != nil && errors.Is(err, rpcv1.ErrMessageTooLarge) {
				c.writeErrorResponse(nil, rpcv1.CodeMessageTooLarge, err.Error(), nil)
				continue
			}
			c.mu.Lock()
			if c.readErr == nil {
				c.readErr = err
			}
			c.mu.Unlock()
			return
		}

		var frame wireFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			if c.cfg.OnRequest != nil {
				c.writeErrorResponse(nil, rpcv1.CodeParseError, "invalid json-rpc frame", nil)
			}
			continue
		}
		if frame.Method != "" {
			if frame.Method == rpcv1.MethodCancelRequest {
				c.handleCancelRequest(frame.Params)
				continue
			}
			if c.cfg.OnRequest != nil {
				req := rpcv1.Request{
					JSONRPC: frame.JSONRPC,
					ID:      frame.ID,
					Method:  frame.Method,
					Params:  frame.Params,
				}
				if req.IsNotification() {
					if c.cfg.OnNotification != nil {
						c.cfg.OnNotification(req.Method, req.Params)
					}
				} else {
					c.dispatchRequest(req)
				}
			} else if c.cfg.OnNotification != nil {
				c.cfg.OnNotification(frame.Method, frame.Params)
			}
			continue
		}

		if frame.ID == nil || !frame.ID.IsSet() {
			continue
		}
		idNum, ok := frame.ID.Uint64()
		if !ok {
			continue
		}
		resp := rpcv1.Response{
			JSONRPC: frame.JSONRPC,
			ID:      frame.ID,
			Result:  frame.Result,
			Error:   frame.Error,
		}
		c.mu.Lock()
		ch := c.pendingInt[idNum]
		delete(c.pendingInt, idNum)
		c.mu.Unlock()
		if ch != nil {
			ch <- resp
		}
	}
}
