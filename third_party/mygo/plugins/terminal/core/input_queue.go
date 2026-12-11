package core

import (
	"context"
	"errors"
	"io"
	"sync"
)

const (
	// DefaultMaxInputBytes is the initial 1 MiB cap on normal/bulk terminal input.
	DefaultMaxInputBytes = 1 << 20
	// DefaultMaxQueryBytes is the bounded reserved queue cap for VT protocol replies.
	DefaultMaxQueryBytes = 64 << 10
	// DefaultPasteChunkBytes is the chunk size used for cancelable large pastes.
	DefaultPasteChunkBytes = 16 << 10
)

var (
	// ErrInputQueueFull indicates non-blocking input exceeded the normal byte cap.
	ErrInputQueueFull = errors.New("terminal/core: input queue limit exceeded")
	// ErrInputClosed indicates the session input writer has already closed.
	ErrInputClosed = errors.New("terminal/core: input queue closed")
	// ErrInputCanceled indicates queued or waiting bulk input was canceled.
	ErrInputCanceled = errors.New("terminal/core: input send canceled")
	// ErrProtocolQueryFlood indicates a VT protocol reply exceeded the reserved
	// query queue budget and was rejected intact without mid-sequence truncation.
	ErrProtocolQueryFlood = errors.New("terminal/core: protocol query response queue overflow")
)

type queuedInput struct {
	p    []byte
	done func()
}

type inputQueueStats struct {
	InputQueuedBytes    int
	InputQueuedItems    int
	InputHighWaterBytes int
	InputDroppedBytes   uint64
	InputCanceledBytes  uint64
	InputBackpressure   uint64
	PrioritySentCount   uint64
	QueryQueuedBytes    int
	QueryQueuedItems    int
	QueryHighWaterBytes int
	QueryFloodDrops     uint64
}

// inputQueue serializes writes to the PTY/Conn across three strict-priority
// lanes:
//  1. priority (interactive control keys such as Ctrl-C / cancel);
//  2. query (separate bounded reserved queue for VT protocol replies);
//  3. normal (bounded bulk input/paste with cancelable backpressure).
type inputQueue struct {
	mu             sync.Mutex
	cond           *sync.Cond
	spaceCh        chan struct{}
	closed         bool
	cancelGen      uint64
	maxInputBytes  int
	maxQueryBytes  int
	pasteChunkSize int

	priority    []queuedInput
	query       []queuedInput
	queryBytes  int
	normal      []queuedInput
	normalBytes int

	inputHighWater  int
	queryHighWater  int
	droppedBytes    uint64
	canceledBytes   uint64
	backpressureCnt uint64
	prioritySent    uint64
	queryFloodDrops uint64
}

func newInputQueue(maxInputBytes, maxQueryBytes, pasteChunkBytes int) *inputQueue {
	if maxInputBytes <= 0 {
		maxInputBytes = DefaultMaxInputBytes
	}
	if maxQueryBytes <= 0 {
		maxQueryBytes = DefaultMaxQueryBytes
	}
	if pasteChunkBytes <= 0 {
		pasteChunkBytes = DefaultPasteChunkBytes
	}
	q := &inputQueue{
		spaceCh:        make(chan struct{}),
		maxInputBytes:  maxInputBytes,
		maxQueryBytes:  maxQueryBytes,
		pasteChunkSize: pasteChunkBytes,
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *inputQueue) broadcastSpaceLocked() {
	close(q.spaceCh)
	q.spaceCh = make(chan struct{})
}

func (q *inputQueue) pushPriority(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	cp := append([]byte(nil), p...)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrInputClosed
	}
	q.priority = append(q.priority, queuedInput{p: cp})
	q.prioritySent++
	q.cond.Signal()
	return nil
}

// pushQuery enqueues a complete VT protocol query response into the reserved
// bounded query queue without blocking. If adding p would exceed maxQueryBytes,
// the entire reply is rejected atomically (never truncating mid-VT-sequence).
func (q *inputQueue) pushQuery(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrInputClosed
	}
	if q.queryBytes+len(p) > q.maxQueryBytes {
		q.queryFloodDrops++
		return ErrProtocolQueryFlood
	}
	cp := append([]byte(nil), p...)
	q.query = append(q.query, queuedInput{p: cp})
	q.queryBytes += len(cp)
	if q.queryBytes > q.queryHighWater {
		q.queryHighWater = q.queryBytes
	}
	q.cond.Signal()
	return nil
}

// pushNormal enqueues normal input without blocking. Returns ErrInputQueueFull
// when the bounded normal input queue lacks space.
func (q *inputQueue) pushNormal(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrInputClosed
	}
	if q.normalBytes+len(p) > q.maxInputBytes {
		q.droppedBytes += uint64(len(p))
		return ErrInputQueueFull
	}
	cp := append([]byte(nil), p...)
	q.normal = append(q.normal, queuedInput{p: cp})
	q.normalBytes += len(cp)
	if q.normalBytes > q.inputHighWater {
		q.inputHighWater = q.normalBytes
	}
	q.cond.Signal()
	return nil
}

// pushChunked sends potentially large data in chunks using cancelable
// backpressure. Callers must never hold Session.mu or run on a UI thread.
func (q *inputQueue) pushChunked(ctx context.Context, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	q.mu.Lock()
	startGen := q.cancelGen
	chunkSize := min(q.pasteChunkSize, q.maxInputBytes)
	if chunkSize <= 0 {
		chunkSize = 1
	}
	q.mu.Unlock()

	for off := 0; off < len(data); {
		end := min(off+chunkSize, len(data))
		part := data[off:end]

		q.mu.Lock()
		for {
			if q.closed {
				q.mu.Unlock()
				return ErrInputClosed
			}
			if q.cancelGen != startGen {
				q.canceledBytes += uint64(len(data) - off)
				q.mu.Unlock()
				return ErrInputCanceled
			}
			if err := ctx.Err(); err != nil {
				q.canceledBytes += uint64(len(data) - off)
				q.mu.Unlock()
				return err
			}
			if q.normalBytes+len(part) <= q.maxInputBytes {
				cp := append([]byte(nil), part...)
				q.normal = append(q.normal, queuedInput{p: cp})
				q.normalBytes += len(cp)
				if q.normalBytes > q.inputHighWater {
					q.inputHighWater = q.normalBytes
				}
				q.cond.Signal()
				q.mu.Unlock()
				off = end
				break
			}
			q.backpressureCnt++
			ch := q.spaceCh
			q.mu.Unlock()

			select {
			case <-ch:
			case <-ctx.Done():
				q.mu.Lock()
				q.canceledBytes += uint64(len(data) - off)
				q.mu.Unlock()
				return ctx.Err()
			}
			q.mu.Lock()
		}
	}
	return nil
}

// cancelNormal discards all queued normal/bulk input and cancels any in-flight
// pushChunked waiters, returning the number of queued bytes discarded.
func (q *inputQueue) cancelNormal() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	dropped := q.normalBytes
	q.cancelGen++
	q.normal = nil
	q.normalBytes = 0
	q.canceledBytes += uint64(dropped)
	q.broadcastSpaceLocked()
	return dropped
}

func (q *inputQueue) close() {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		q.priority = nil
		q.query = nil
		q.queryBytes = 0
		q.normal = nil
		q.normalBytes = 0
		q.cond.Broadcast()
		q.broadcastSpaceLocked()
	}
	q.mu.Unlock()
}

func (q *inputQueue) stats() inputQueueStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	return inputQueueStats{
		InputQueuedBytes:    q.normalBytes,
		InputQueuedItems:    len(q.normal),
		InputHighWaterBytes: q.inputHighWater,
		InputDroppedBytes:   q.droppedBytes,
		InputCanceledBytes:  q.canceledBytes,
		InputBackpressure:   q.backpressureCnt,
		PrioritySentCount:   q.prioritySent,
		QueryQueuedBytes:    q.queryBytes,
		QueryQueuedItems:    len(q.query),
		QueryHighWaterBytes: q.queryHighWater,
		QueryFloodDrops:     q.queryFloodDrops,
	}
}

func (q *inputQueue) run(w io.Writer) {
	for {
		q.mu.Lock()
		for !q.closed && len(q.priority) == 0 && len(q.query) == 0 && len(q.normal) == 0 {
			q.cond.Wait()
		}
		if q.closed {
			q.mu.Unlock()
			return
		}
		var item queuedInput
		switch {
		case len(q.priority) > 0:
			item = q.priority[0]
			q.priority[0] = queuedInput{}
			q.priority = q.priority[1:]
		case len(q.query) > 0:
			item = q.query[0]
			q.query[0] = queuedInput{}
			q.query = q.query[1:]
			q.queryBytes -= len(item.p)
		default:
			item = q.normal[0]
			q.normal[0] = queuedInput{}
			q.normal = q.normal[1:]
			q.normalBytes -= len(item.p)
			q.broadcastSpaceLocked()
		}
		q.mu.Unlock()

		if len(item.p) > 0 {
			if _, err := w.Write(item.p); err != nil {
				q.close()
				return
			}
		}
		if item.done != nil {
			item.done()
		}
	}
}
