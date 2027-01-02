package journal

import (
	"strings"
	"sync"
	"time"
)

const (
	DefaultCoalesceWindow     = 28 * time.Millisecond
	MaxStreamedTextBytes      = 16 << 20
	MaxTotalStreamedTextBytes = 32 << 20
	// MaxCoalescedStreams caps concurrent evictable streams in a coalescer.
	MaxCoalescedStreams    = 256
	StreamTruncationMarker = "\n[NeoWarp: streamed output truncated]"
)

// DeltaSnapshot is the complete accumulated text snapshot for a stream key.
type DeltaSnapshot struct {
	Text          string
	ObservedBytes int
	Truncated     bool
}

type DeltaCoalescerOptions struct {
	Emit               func(key string, snap DeltaSnapshot) bool
	OnEvict            func(key string, snap DeltaSnapshot) bool
	AfterEvict         func(key string)
	Window             time.Duration
	MaxRetainedBytes   int
	MaxTotalBytes      int
	MaxStreams         int
	Schedule           func(d time.Duration, fn func()) (cancel func())
	Now                func() time.Time
	ProtectedPredicate func(key string) bool
}

type coalescedStream struct {
	buf           strings.Builder
	observedBytes int
	emittedBytes  int
	truncated     bool
	dirty         bool
}

func (st *coalescedStream) snapshot() DeltaSnapshot {
	return DeltaSnapshot{
		Text:          st.buf.String(),
		ObservedBytes: st.observedBytes,
		Truncated:     st.truncated,
	}
}

// DeltaCoalescer batches high-frequency token deltas across up to 256 streams
// with UTF-8 safe byte truncation and explicit FlushAll lifecycle barriers.
type DeltaCoalescer struct {
	emitMu      sync.Mutex
	mu          sync.Mutex
	emit        func(key string, snap DeltaSnapshot) bool
	onEvict     func(key string, snap DeltaSnapshot) bool
	afterEvict  func(key string)
	window      time.Duration
	maxBytes    int
	maxTotal    int
	maxStreams  int
	schedule    func(d time.Duration, fn func()) func()
	nowFn       func() time.Time
	isProtected func(key string) bool

	streams     map[string]*coalescedStream
	order       []string
	totalBytes  int
	lastFlushAt time.Time
	cancelTimer func()
	timerGen    uint64
	disposed    bool
}

func NewDeltaCoalescer(opts DeltaCoalescerOptions) *DeltaCoalescer {
	window := opts.Window
	if window <= 0 {
		window = DefaultCoalesceWindow
	}
	maxBytes := opts.MaxRetainedBytes
	if maxBytes <= 0 {
		maxBytes = MaxStreamedTextBytes
	}
	maxTotal := opts.MaxTotalBytes
	if maxTotal <= 0 {
		maxTotal = MaxTotalStreamedTextBytes
	}
	maxStreams := opts.MaxStreams
	if maxStreams <= 0 {
		maxStreams = MaxCoalescedStreams
	}
	emit := opts.Emit
	if emit == nil {
		emit = func(string, DeltaSnapshot) bool { return true }
	}
	onEvict := opts.OnEvict
	if onEvict == nil {
		onEvict = emit
	}
	schedule := opts.Schedule
	if schedule == nil {
		schedule = func(d time.Duration, fn func()) func() {
			timer := time.AfterFunc(d, fn)
			return func() { timer.Stop() }
		}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &DeltaCoalescer{
		emit:        emit,
		onEvict:     onEvict,
		afterEvict:  opts.AfterEvict,
		window:      window,
		maxBytes:    maxBytes,
		maxTotal:    maxTotal,
		maxStreams:  maxStreams,
		schedule:    schedule,
		nowFn:       nowFn,
		isProtected: opts.ProtectedPredicate,
		streams:     make(map[string]*coalescedStream),
	}
}

// Append buffers delta for key within per-stream and total UTF-8 byte limits.
// Returns false if backpressure prevented evicting the oldest stream.
func (c *DeltaCoalescer) Append(key, delta string) bool {
	if delta == "" {
		return true
	}
	c.mu.Lock()
	if c.disposed {
		c.mu.Unlock()
		return false
	}
	st, ok := c.streams[key]
	if !ok {
		if !c.evictIfFullLocked(key) {
			c.mu.Unlock()
			return false
		}
		st, ok = c.streams[key]
		if !ok {
			st = &coalescedStream{}
			c.streams[key] = st
			c.order = append(c.order, key)
		}
	}
	st.observedBytes += len(delta)
	if !st.truncated {
		availTotal := c.maxTotal - c.totalBytes
		if availTotal < 0 {
			availTotal = 0
		}
		limit := c.maxBytes
		if allowed := st.buf.Len() + availTotal; allowed < limit {
			limit = allowed
		}
		prevBytes := st.buf.Len()
		appendWithinUTF8Limit(&st.buf, delta, limit, &st.truncated)
		c.totalBytes += st.buf.Len() - prevBytes
	}
	st.dirty = true
	c.scheduleLocked(false)
	c.mu.Unlock()
	return true
}

// Replace resets buffered text for key to text (used when a tool updates output in place).
func (c *DeltaCoalescer) Replace(key, text string) bool {
	return c.setText(key, text, true)
}

// Seed primes buffered text for key without scheduling an emit (used when restoring in-flight items after handoff).
func (c *DeltaCoalescer) Seed(key, text string) bool {
	return c.setText(key, text, false)
}

func (c *DeltaCoalescer) setText(key, text string, emit bool) bool {
	c.mu.Lock()
	if c.disposed {
		c.mu.Unlock()
		return false
	}
	st, ok := c.streams[key]
	if !ok {
		if !c.evictIfFullLocked(key) {
			c.mu.Unlock()
			return false
		}
		st, ok = c.streams[key]
		if !ok {
			st = &coalescedStream{}
			c.streams[key] = st
			c.order = append(c.order, key)
		}
	}
	c.totalBytes -= st.buf.Len()
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
	st.buf.Reset()
	st.truncated = false
	availTotal := c.maxTotal - c.totalBytes
	if availTotal < 0 {
		availTotal = 0
	}
	limit := c.maxBytes
	if availTotal < limit {
		limit = availTotal
	}
	appendWithinUTF8Limit(&st.buf, text, limit, &st.truncated)
	c.totalBytes += st.buf.Len()
	if emit {
		step := len(text)
		if step < 1 {
			step = 1
		}
		if st.emittedBytes > st.observedBytes {
			st.observedBytes = st.emittedBytes
		}
		st.observedBytes += step
		st.dirty = true
		c.scheduleLocked(false)
	} else {
		st.observedBytes = len(text)
		st.emittedBytes = len(text)
		st.dirty = false
	}
	c.mu.Unlock()
	return true
}

func (c *DeltaCoalescer) Flush(key string) bool {
	c.emitMu.Lock()
	defer c.emitMu.Unlock()

	c.mu.Lock()
	st, ok := c.streams[key]
	if c.disposed || !ok || !st.dirty {
		c.mu.Unlock()
		return true
	}
	if st.observedBytes <= st.emittedBytes {
		st.dirty = false
		c.mu.Unlock()
		return true
	}
	snap := st.snapshot()
	c.mu.Unlock()

	if !c.emit(key, snap) {
		return false
	}

	c.mu.Lock()
	c.lastFlushAt = c.nowFn()
	if cur, exists := c.streams[key]; exists && cur == st {
		if snap.ObservedBytes > cur.emittedBytes {
			cur.emittedBytes = snap.ObservedBytes
		}
		if cur.observedBytes == snap.ObservedBytes {
			cur.dirty = false
		}
	}
	c.mu.Unlock()
	return true
}

// FlushAll cancels any pending coalescing timer and synchronously flushes every
// dirty stream in FIFO key order.
func (c *DeltaCoalescer) FlushAll() bool {
	var keyBuf [8]string
	keys := keyBuf[:0]
	c.mu.Lock()
	if c.cancelTimer != nil {
		c.cancelTimer()
		c.cancelTimer = nil
	}
	c.timerGen++
	for _, key := range c.order {
		if st := c.streams[key]; st != nil && st.dirty {
			keys = append(keys, key)
		}
	}
	c.mu.Unlock()

	if len(keys) == 0 {
		c.emitMu.Lock()
		c.emitMu.Unlock()
		return true
	}

	allOK := true
	for _, key := range keys {
		if !c.Flush(key) {
			allOK = false
		}
	}
	if !allOK {
		c.mu.Lock()
		if !c.disposed {
			c.scheduleLocked(true)
		}
		c.mu.Unlock()
	}
	return allOK
}

// Forget drops buffered state for key without emission (e.g. authoritative rewrite).
func (c *DeltaCoalescer) Forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteLocked(key)
}

func (c *DeltaCoalescer) Snapshot(key string) (DeltaSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.streams[key]
	if !ok {
		return DeltaSnapshot{}, false
	}
	return st.snapshot(), true
}

func (c *DeltaCoalescer) Close() {
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.disposed = true
	c.timerGen++
	if c.cancelTimer != nil {
		c.cancelTimer()
		c.cancelTimer = nil
	}
	c.streams = make(map[string]*coalescedStream)
	c.order = nil
	c.totalBytes = 0
	c.lastFlushAt = time.Time{}
}

func (c *DeltaCoalescer) scheduleLocked(forceDelay bool) {
	if c.cancelTimer != nil || c.disposed {
		return
	}
	delay := c.window
	if !forceDelay {
		now := c.nowFn()
		if c.lastFlushAt.IsZero() || now.Sub(c.lastFlushAt) >= c.window {
			delay = 0
		} else if rem := c.window - now.Sub(c.lastFlushAt); rem < delay {
			delay = rem
		}
	}
	c.timerGen++
	gen := c.timerGen
	c.cancelTimer = c.schedule(delay, func() {
		c.mu.Lock()
		if c.disposed || c.timerGen != gen {
			c.mu.Unlock()
			return
		}
		c.cancelTimer = nil
		c.mu.Unlock()
		c.FlushAll()
	})
}

func (c *DeltaCoalescer) evictIfFullLocked(incomingKey string) bool {
	if c.isProtected != nil && c.isProtected(incomingKey) {
		return true
	}
	if c.evictableCountLocked() < c.maxStreams {
		return true
	}
	c.mu.Unlock()
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	c.mu.Lock()
	if c.disposed {
		return false
	}
	if _, exists := c.streams[incomingKey]; exists {
		return true
	}
	for c.evictableCountLocked() >= c.maxStreams {
		if _, exists := c.streams[incomingKey]; exists {
			return true
		}
		oldest, ok := c.oldestEvictableLocked()
		if !ok {
			return true
		}
		st := c.streams[oldest]
		if st.dirty && st.observedBytes > st.emittedBytes {
			snap := st.snapshot()
			c.mu.Unlock()
			emitted := c.onEvict(oldest, snap)
			c.mu.Lock()
			if !emitted || c.disposed {
				return false
			}
			cur, exists := c.streams[oldest]
			if !exists || cur != st || cur.observedBytes != snap.ObservedBytes {
				continue
			}
			if snap.ObservedBytes > cur.emittedBytes {
				cur.emittedBytes = snap.ObservedBytes
			}
		}
		c.deleteLocked(oldest)
		if c.afterEvict != nil {
			c.afterEvict(oldest)
		}
	}
	return true
}

func (c *DeltaCoalescer) evictableCountLocked() int {
	if c.isProtected == nil {
		return len(c.streams)
	}
	n := 0
	for key := range c.streams {
		if !c.isProtected(key) {
			n++
		}
	}
	return n
}

func (c *DeltaCoalescer) oldestEvictableLocked() (string, bool) {
	for _, key := range c.order {
		if _, exists := c.streams[key]; !exists {
			continue
		}
		if c.isProtected != nil && c.isProtected(key) {
			continue
		}
		return key, true
	}
	return "", false
}

func (c *DeltaCoalescer) deleteLocked(key string) {
	st, ok := c.streams[key]
	if !ok {
		return
	}
	c.totalBytes -= st.buf.Len()
	if c.totalBytes < 0 {
		c.totalBytes = 0
	}
	delete(c.streams, key)
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
}

func appendWithinUTF8Limit(buf *strings.Builder, delta string, limit int, truncated *bool) {
	if buf.Len()+len(delta) <= limit {
		buf.WriteString(delta)
		return
	}
	*truncated = true
	avail := limit - buf.Len()
	if avail <= 0 {
		return
	}
	if avail >= len(StreamTruncationMarker) {
		head := TruncateUTF8(delta, avail-len(StreamTruncationMarker))
		buf.WriteString(head)
		buf.WriteString(StreamTruncationMarker)
		return
	}
	buf.WriteString(TruncateUTF8(delta, avail))
}
