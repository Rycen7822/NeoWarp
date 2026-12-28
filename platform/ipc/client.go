package ipc

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	BinaryFrameSentinel   byte = 0x00
	BinaryFrameHeaderSize      = 5
)

func WriteBinaryFrameHeader(dst []byte, bodyLen int) {
	dst[0] = BinaryFrameSentinel
	binary.BigEndian.PutUint32(dst[1:BinaryFrameHeaderSize], uint32(bodyLen))
}

type ClientConfig struct {
	MaxMessageBytes int
	OnNotification  func(method string, params json.RawMessage)
	OnBinaryFrame   func(body []byte)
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

const (
	ipcReadBufSize        = 32 << 10
	smallPooledPayloadCap = 4 << 10
	maxPooledPayloadCap   = 1 << 20
)

type pooledResponse struct {
	resp rpcv1.Response
	buf  *[]byte
}

var respChanPool = sync.Pool{
	New: func() any {
		return make(chan pooledResponse, 1)
	},
}

var smallRawBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0, smallPooledPayloadCap)
		return &b
	},
}

var largeRawBufPool sync.Pool

func cloneIntoPooledBuf(src []byte) ([]byte, *[]byte) {
	if len(src) == 0 {
		return nil, nil
	}
	if len(src) <= smallPooledPayloadCap {
		bp := smallRawBufPool.Get().(*[]byte)
		b := append((*bp)[:0], src...)
		*bp = b
		return b, bp
	}
	var bp *[]byte
	if v := largeRawBufPool.Get(); v != nil {
		bp = v.(*[]byte)
		b := append((*bp)[:0], src...)
		*bp = b
		return b, bp
	}
	b := make([]byte, len(src))
	copy(b, src)
	bp = &b
	return b, bp
}

func putPooledBuf(bp *[]byte) {
	if bp == nil {
		return
	}
	c := cap(*bp)
	if c > maxPooledPayloadCap {
		return
	}
	*bp = (*bp)[:0]
	if c <= smallPooledPayloadCap {
		smallRawBufPool.Put(bp)
	} else {
		largeRawBufPool.Put(bp)
	}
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
	pendingInt map[uint64]chan pooledResponse
	closed     bool
	rwClosed   bool
	done       chan struct{}
	doneOnce   sync.Once
	readErr    error
}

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
		pendingInt:  make(map[uint64]chan pooledResponse),
		done:        make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func (c *Client) Hello(ctx context.Context, clientName, version string) (rpcv1.HelloResult, error) {
	var out rpcv1.HelloResult
	err := c.Call(ctx, rpcv1.MethodHello, rpcv1.HelloParams{
		APIVersion: rpcv1.APIVersion,
		Client:     clientName,
		Version:    version,
	}, &out)
	return out, err
}

func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	reqNum := c.nextID.Add(1)
	id := rpcv1.IntID(reqNum)

	respCh := respChanPool.Get().(chan pooledResponse)

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		respChanPool.Put(respCh)
		return c.closedError()
	}
	c.pendingInt[reqNum] = respCh
	c.mu.Unlock()

	if err := c.writeRequest(id, method, params); err != nil {
		c.removePending(reqNum)
		return err
	}

	select {
	case pr, ok := <-respCh:
		if !ok {
			return c.closedError()
		}
		respChanPool.Put(respCh)
		err := decodeCallResponse(method, pr.resp, out)
		putPooledBuf(pr.buf)
		return err
	case <-ctx.Done():
		c.removePending(reqNum)
		_ = c.writeNotification(rpcv1.MethodCancelRequest, rpcv1.CancelRequestParams{ID: id})
		return ctx.Err()
	case <-c.done:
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

func (c *Client) Notify(ctx context.Context, method string, params any) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if c.Closed() {
		return c.closedError()
	}
	return c.writeNotification(method, params)
}

// Done returns a channel closed when the read loop exits or Close is called.
func (c *Client) Done() <-chan struct{} {
	if c == nil || c.done == nil {
		return closedClientDone
	}
	return c.done
}

func (c *Client) Closed() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// CloseWrite half-closes the transport's write side if supported.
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

func (c *Client) Close() error {
	return c.CloseWithError(nil)
}

// CloseWithError closes the transport and records non-nil reason for pending and subsequent calls.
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

// Wait blocks until the read loop and in-flight OnRequest handlers exit.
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

func (c *Client) writeFrame(frame *rpcv1.EncodedFrame) error {
	defer frame.Release()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.Closed() {
		return c.closedError()
	}
	_, err := c.rw.Write(frame.Bytes())
	return err
}

func (c *Client) writeRequest(id rpcv1.ID, method string, params any) error {
	frame, err := rpcv1.EncodeRequestFrame(id, method, params, c.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	return c.writeFrame(frame)
}

func (c *Client) writeNotification(method string, params any) error {
	frame, err := rpcv1.EncodeNotificationFrame(method, params, c.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	return c.writeFrame(frame)
}

func (c *Client) writeResultResponse(id rpcv1.ID, result any) error {
	frame, err := rpcv1.EncodeResultResponseFrame(id, result, c.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	return c.writeFrame(frame)
}

func (c *Client) writeErrorFrame(id *rpcv1.ID, code int, msg string, data any) error {
	frame, err := rpcv1.EncodeErrorResponseFrame(id, code, msg, data, c.cfg.MaxMessageBytes)
	if err != nil {
		return err
	}
	return c.writeFrame(frame)
}

func (c *Client) writeErrorResponse(id *rpcv1.ID, code int, msg string, data any) {
	if werr := c.writeErrorFrame(id, code, msg, data); errors.Is(werr, rpcv1.ErrMessageTooLarge) {
		writeCompactTooLarge(c.writeErrorFrame, id)
	}
}

func (c *Client) dispatchRequest(req rpcv1.Request, paramsBuf *[]byte) {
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
		defer putPooledBuf(paramsBuf)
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
		if werr := c.writeResultResponse(*req.ID, res); werr != nil {
			if errors.Is(werr, rpcv1.ErrMessageTooLarge) {
				writeCompactTooLarge(c.writeErrorFrame, req.ID)
			} else if isJSONMarshalError(werr) {
				c.writeErrorResponse(req.ID, rpcv1.CodeInternalError, werr.Error(), nil)
			}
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
	var scratch []byte
	var binHdr [BinaryFrameHeaderSize]byte
	for {
		if c.cfg.OnBinaryFrame != nil {
			peek, perr := reader.Peek(1)
			if perr != nil {
				c.mu.Lock()
				if c.readErr == nil {
					c.readErr = perr
				}
				c.mu.Unlock()
				return
			}
			if len(peek) == 1 && peek[0] == BinaryFrameSentinel {
				if _, herr := io.ReadFull(reader, binHdr[:]); herr != nil {
					c.mu.Lock()
					if c.readErr == nil {
						c.readErr = herr
					}
					c.mu.Unlock()
					return
				}
				bodyLen := int(binary.BigEndian.Uint32(binHdr[1:BinaryFrameHeaderSize]))
				if bodyLen <= 0 || bodyLen > c.cfg.MaxMessageBytes {
					c.mu.Lock()
					if c.readErr == nil {
						c.readErr = fmt.Errorf("%w: binary frame %d bytes", rpcv1.ErrMessageTooLarge, bodyLen)
					}
					c.mu.Unlock()
					return
				}
				body := make([]byte, bodyLen)
				if _, berr := io.ReadFull(reader, body); berr != nil {
					c.mu.Lock()
					if c.readErr == nil {
						c.readErr = berr
					}
					c.mu.Unlock()
					return
				}
				c.cfg.OnBinaryFrame(body)
				continue
			}
		}

		raw, nextScratch, err := rpcv1.ReadMessageInto(reader, c.cfg.MaxMessageBytes, scratch)
		scratch = nextScratch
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

		if env, ok := rpcv1.ScanEnvelope(raw); ok {
			if env.Method != "" {
				if env.Method == rpcv1.MethodCancelRequest {
					c.handleCancelRequest(env.Params)
					continue
				}
				if c.cfg.OnRequest != nil {
					if env.ID == nil || !env.ID.IsSet() {
						if c.cfg.OnNotification != nil {
							c.cfg.OnNotification(env.Method, env.Params)
						}
					} else {
						idCopy := *env.ID
						paramsCopy, paramsBuf := cloneIntoPooledBuf(env.Params)
						c.dispatchRequest(rpcv1.Request{
							JSONRPC: env.JSONRPC,
							ID:      &idCopy,
							Method:  env.Method,
							Params:  paramsCopy,
						}, paramsBuf)
					}
				} else if c.cfg.OnNotification != nil {
					c.cfg.OnNotification(env.Method, env.Params)
				}
				continue
			}
			if env.ID == nil || !env.ID.IsSet() {
				continue
			}
			idNum, ok := env.ID.Uint64()
			if !ok {
				continue
			}
			var rpcErr *rpcv1.Error
			if len(env.Error) > 0 {
				perr, err := rpcv1.ParseErrorBytes(env.Error)
				if err != nil {
					if c.cfg.OnRequest != nil {
						c.writeErrorResponse(nil, rpcv1.CodeParseError, "invalid json-rpc frame", nil)
					}
					continue
				}
				rpcErr = perr
			}
			c.mu.Lock()
			ch := c.pendingInt[idNum]
			delete(c.pendingInt, idNum)
			c.mu.Unlock()
			if ch != nil {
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
			continue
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
					c.dispatchRequest(req, nil)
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
			ch <- pooledResponse{resp: resp}
		}
	}
}
