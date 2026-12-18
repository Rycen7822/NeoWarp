package journal

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// DefaultCoalesceWindow is the shared streaming delta coalescing interval.
	DefaultCoalesceWindow = 60 * time.Millisecond
	// MaxStreamedTextBytes caps retained bytes per individual text stream (16 MiB).
	MaxStreamedTextBytes = 16 << 20
	// MaxTotalStreamedTextBytes caps retained bytes across all active streams (32 MiB).
	MaxTotalStreamedTextBytes = 32 << 20
	// MaxCoalescedStreams caps concurrent evictable streams in a coalescer.
	MaxCoalescedStreams = 256
	// StreamTruncationMarker is appended when a stream hits its UTF-8 byte cap.
	StreamTruncationMarker = "\n[NeoWarp: streamed output truncated]"
)

// DeltaSnapshot is the complete accumulated text snapshot for a stream key.
type DeltaSnapshot struct {
	Text          string
	ObservedBytes int
	Truncated     bool
}

// DeltaCoalescerOptions configures a DeltaCoalescer.
type DeltaCoalescerOptions struct {
	Emit               func(key string, snap DeltaSnapshot) bool
	OnEvict            func(key string, snap DeltaSnapshot) bool
	Window             time.Duration
	MaxRetainedBytes   int
	MaxTotalBytes      int
	MaxStreams         int
	Schedule           func(d time.Duration, fn func()) (cancel func())
	ProtectedPredicate func(key string) bool
}

type coalescedStream struct {
	buf           strings.Builder
	observedBytes int
	emittedBytes  int
	truncated     bool
	dirty         bool
	unemitted     bool
}

// DeltaCoalescer batches high-frequency token deltas across up to 256 streams
// with UTF-8 safe byte truncation and explicit FlushAll lifecycle barriers.
type DeltaCoalescer struct {
	emitMu      sync.Mutex
	mu          sync.Mutex
	emit        func(key string, snap DeltaSnapshot) bool
	onEvict     func(key string, snap DeltaSnapshot) bool
	window      time.Duration
	maxBytes    int
	maxTotal    int
	maxStreams  int
	schedule    func(d time.Duration, fn func()) func()
	isProtected func(key string) bool

	streams     map[string]*coalescedStream
	order       []string
	totalBytes  int
	cancelTimer func()
	timerGen    uint64
	disposed    bool
}

// NewDeltaCoalescer creates a DeltaCoalescer with safe defaults.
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
	return &DeltaCoalescer{
		emit:        emit,
		onEvict:     onEvict,
		window:      window,
		maxBytes:    maxBytes,
		maxTotal:    maxTotal,
		maxStreams:  maxStreams,
		schedule:    schedule,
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
	st.unemitted = true
	c.scheduleLocked()
	c.mu.Unlock()
	return true
}

// Flush immediately emits any buffered text for key.
func (c *DeltaCoalescer) Flush(key string) bool {
	c.emitMu.Lock()
	defer c.emitMu.Unlock()

	c.mu.Lock()
	st, ok := c.streams[key]
	if !ok || !st.dirty {
		c.mu.Unlock()
		return true
	}
	if st.observedBytes <= st.emittedBytes {
		st.dirty = false
		st.unemitted = false
		c.mu.Unlock()
		return true
	}
	snap := DeltaSnapshot{
		Text:          st.buf.String(),
		ObservedBytes: st.observedBytes,
		Truncated:     st.truncated,
	}
	c.mu.Unlock()

	if !c.emit(key, snap) {
		return false
	}

	c.mu.Lock()
	if cur, exists := c.streams[key]; exists && cur == st {
		if snap.ObservedBytes > cur.emittedBytes {
			cur.emittedBytes = snap.ObservedBytes
		}
		if cur.observedBytes == snap.ObservedBytes {
			cur.dirty = false
			cur.unemitted = false
		}
	}
	c.mu.Unlock()
	return true
}

// FlushAll cancels any pending coalescing timer and synchronously flushes every
// dirty stream in FIFO key order. Callers must invoke FlushAll before writing
// lifecycle or approval rows so completion cannot overtake buffered text.
func (c *DeltaCoalescer) FlushAll() bool {
	c.mu.Lock()
	if c.cancelTimer != nil {
		c.cancelTimer()
		c.cancelTimer = nil
	}
	c.timerGen++
	keys := append([]string(nil), c.order...)
	c.mu.Unlock()

	allOK := true
	for _, key := range keys {
		if !c.Flush(key) {
			allOK = false
		}
	}
	if !allOK {
		c.mu.Lock()
		if !c.disposed {
			c.scheduleLocked()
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

// Snapshot returns the currently retained snapshot for key, if present.
func (c *DeltaCoalescer) Snapshot(key string) (DeltaSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.streams[key]
	if !ok {
		return DeltaSnapshot{}, false
	}
	return DeltaSnapshot{
		Text:          st.buf.String(),
		ObservedBytes: st.observedBytes,
		Truncated:     st.truncated,
	}, true
}

// Close stops timers and clears all retained buffers.
func (c *DeltaCoalescer) Close() {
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
}

func (c *DeltaCoalescer) scheduleLocked() {
	if c.cancelTimer != nil || c.disposed {
		return
	}
	c.timerGen++
	gen := c.timerGen
	c.cancelTimer = c.schedule(c.window, func() {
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
	for c.evictableCountLocked() >= c.maxStreams {
		oldest, ok := c.oldestEvictableLocked()
		if !ok {
			return true
		}
		st := c.streams[oldest]
		if (st.dirty || st.unemitted) && st.observedBytes > st.emittedBytes {
			snap := DeltaSnapshot{
				Text:          st.buf.String(),
				ObservedBytes: st.observedBytes,
				Truncated:     st.truncated,
			}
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
		head := truncateUTF8Bytes(delta, avail-len(StreamTruncationMarker))
		buf.WriteString(head)
		buf.WriteString(StreamTruncationMarker)
		return
	}
	buf.WriteString(truncateUTF8Bytes(delta, avail))
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
