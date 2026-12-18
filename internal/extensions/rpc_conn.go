package extensions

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

type inboundRequestHandler func(ctx context.Context, req rpcv1.Request) (any, error)
type inboundNotificationHandler func(req rpcv1.Request)

type rpcConnOptions struct {
	MaxMessageBytes int
	OnRequest       inboundRequestHandler
	OnNotification  inboundNotificationHandler
}

type rpcConn struct {
	r         *bufio.Reader
	w         io.WriteCloser
	rCloser   io.Closer
	maxBytes  int
	onRequest inboundRequestHandler
	onNotify  inboundNotificationHandler

	writeMu        sync.Mutex
	closeInputOnce sync.Once
	closeOnce      sync.Once
	nextID         atomic.Uint64

	pendingMu sync.Mutex
	pending   map[uint64]chan rpcv1.Response
	closed    bool
	closeErr  error

	ctx       context.Context
	cancel    context.CancelFunc
	readDone  chan struct{}
	handlerWG sync.WaitGroup
}

func newRPCConn(r io.ReadCloser, w io.WriteCloser, opts rpcConnOptions) *rpcConn {
	maxBytes := opts.MaxMessageBytes
	if maxBytes <= 0 {
		maxBytes = rpcv1.MaxControlMessageBytes
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &rpcConn{
		r:         bufio.NewReaderSize(r, 64*1024),
		w:         w,
		rCloser:   r,
		maxBytes:  maxBytes,
		onRequest: opts.OnRequest,
		onNotify:  opts.OnNotification,
		pending:   make(map[uint64]chan rpcv1.Response),
		ctx:       ctx,
		cancel:    cancel,
		readDone:  make(chan struct{}),
	}
	go c.readLoop()
	return c
}

// Call sends a JSON-RPC 2.0 request and waits for the matching response.
func (c *rpcConn) Call(ctx context.Context, method string, params any, outResult any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	idNum := c.nextID.Add(1)
	id := rpcv1.IntID(idNum)
	req, err := rpcv1.NewRequest(id, method, params)
	if err != nil {
		return err
	}

	ch := make(chan rpcv1.Response, 1)
	c.pendingMu.Lock()
	if c.closed {
		err := c.closeErr
		c.pendingMu.Unlock()
		if err == nil {
			err = io.EOF
		}
		return err
	}
	c.pending[idNum] = ch
	c.pendingMu.Unlock()

	if err := c.writeFrame(req); err != nil {
		c.removePending(idNum)
		return err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return c.getCloseErr()
		}
		if resp.Error != nil {
			return resp.Error
		}
		if outResult != nil && len(resp.Result) > 0 {
			if err := json.Unmarshal(resp.Result, outResult); err != nil {
				return fmt.Errorf("extensions: decode rpc result for %s: %w", method, err)
			}
		}
		return nil
	case <-ctx.Done():
		c.removePending(idNum)
		_ = c.Notify(rpcv1.MethodCancelRequest, rpcv1.CancelRequestParams{ID: id})
		return ctx.Err()
	}
}

// Notify sends a JSON-RPC 2.0 notification (no response expected).
func (c *rpcConn) Notify(method string, params any) error {
	req, err := rpcv1.NewNotification(method, params)
	if err != nil {
		return err
	}
	return c.writeFrame(req)
}

// CloseInput closes the stdin writer to signal graceful EOF to the child
// process without interrupting in-flight stdout draining.
func (c *rpcConn) CloseInput() {
	c.closeInputOnce.Do(func() {
		c.writeMu.Lock()
		if c.w != nil {
			_ = c.w.Close()
		}
		c.writeMu.Unlock()
	})
}

// Close closes the underlying pipes and fails all pending calls with reason.
func (c *rpcConn) Close(reason error) {
	if reason == nil {
		reason = io.EOF
	}
	c.failAllPending(reason)
	c.cancel()
	c.CloseInput()

	c.closeOnce.Do(func() {
		if c.rCloser != nil {
			_ = c.rCloser.Close()
		}
	})
	<-c.readDone
	c.handlerWG.Wait()
}

func (c *rpcConn) writeFrame(msg any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.isClosed() {
		return c.getCloseErr()
	}
	return rpcv1.WriteMessageBounded(c.w, msg, c.maxBytes)
}

func (c *rpcConn) readLoop() {
	defer close(c.readDone)
	for {
		line, err := rpcv1.ReadMessage(c.r, c.maxBytes)
		if err != nil {
			if errors.Is(err, rpcv1.ErrMessageTooLarge) {
				resp, respErr := rpcv1.NewErrorResponse(
					nil, rpcv1.CodeMessageTooLarge, err.Error(), nil,
				)
				if respErr == nil {
					_ = c.writeFrame(resp)
				}
				continue
			}
			c.failAllPending(err)
			return
		}

		var probe struct {
			Method string `json:"method"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			resp, respErr := rpcv1.NewErrorResponse(
				nil, rpcv1.CodeParseError, "invalid json-rpc frame", nil,
			)
			if respErr == nil {
				_ = c.writeFrame(resp)
			}
			continue
		}

		if probe.Method != "" {
			var req rpcv1.Request
			if err := json.Unmarshal(line, &req); err != nil {
				continue
			}
			c.dispatchInboundRequest(req)
			continue
		}

		var resp rpcv1.Response
		if err := json.Unmarshal(line, &resp); err != nil {
			continue
		}
		c.dispatchInboundResponse(resp)
	}
}

func (c *rpcConn) dispatchInboundResponse(resp rpcv1.Response) {
	if resp.ID == nil || !resp.ID.IsSet() {
		return
	}
	numID, ok := resp.ID.Uint64()
	if !ok {
		return
	}
	c.pendingMu.Lock()
	ch, exists := c.pending[numID]
	if exists {
		delete(c.pending, numID)
	}
	c.pendingMu.Unlock()

	if exists {
		ch <- resp
		close(ch)
	}
}

func (c *rpcConn) dispatchInboundRequest(req rpcv1.Request) {
	if req.IsNotification() {
		if c.onNotify != nil {
			c.onNotify(req)
		}
		return
	}

	c.handlerWG.Add(1)
	go func() {
		defer c.handlerWG.Done()
		if c.onRequest == nil {
			c.writeErrorResponse(req.ID, rpcv1.CodeMethodNotFound, "no host request handler registered")
			return
		}
		res, err := c.onRequest(c.ctx, req)
		if err != nil {
			code, msg := mapToRPCError(err)
			c.writeErrorResponse(req.ID, code, msg)
			return
		}
		resp, respErr := rpcv1.NewResultResponse(*req.ID, res)
		if respErr != nil {
			c.writeErrorResponse(req.ID, rpcv1.CodeInternalError, respErr.Error())
			return
		}
		if werr := c.writeFrame(resp); errors.Is(werr, rpcv1.ErrMessageTooLarge) {
			c.writeCompactTooLarge(req.ID)
		}
	}()
}

func (c *rpcConn) writeErrorResponse(id *rpcv1.ID, code int, msg string) {
	resp, err := rpcv1.NewErrorResponse(id, code, msg, nil)
	if err != nil {
		return
	}
	if werr := c.writeFrame(resp); errors.Is(werr, rpcv1.ErrMessageTooLarge) {
		c.writeCompactTooLarge(id)
	}
}

func (c *rpcConn) writeCompactTooLarge(id *rpcv1.ID) {
	resp, err := rpcv1.NewErrorResponse(id, rpcv1.CodeMessageTooLarge, rpcv1.ErrMessageTooLarge.Error(), nil)
	if err == nil {
		if werr := c.writeFrame(resp); !errors.Is(werr, rpcv1.ErrMessageTooLarge) {
			return
		}
	}
	if resp, err := rpcv1.NewErrorResponse(id, rpcv1.CodeMessageTooLarge, "too large", nil); err == nil {
		_ = c.writeFrame(resp)
	}
}

func (c *rpcConn) removePending(id uint64) {
	c.pendingMu.Lock()
	delete(c.pending, id)
	c.pendingMu.Unlock()
}

func (c *rpcConn) failAllPending(reason error) {
	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return
	}
	c.closed = true
	c.closeErr = reason
	pending := c.pending
	c.pending = nil
	c.pendingMu.Unlock()

	for _, ch := range pending {
		close(ch)
	}
}

func (c *rpcConn) isClosed() bool {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	return c.closed
}

func (c *rpcConn) getCloseErr() error {
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	if c.closeErr != nil {
		return c.closeErr
	}
	return io.EOF
}
