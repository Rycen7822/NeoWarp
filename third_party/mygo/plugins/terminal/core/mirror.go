package core

import (
	"bytes"
	"encoding/base64"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/terminal/internal/vt"
)

// FrameKind classifies an ordered MirrorFrame on a session's mirror stream.
type FrameKind uint8

const (
	// FrameDelta updates changed rows, cursor, modes, title, or images within
	// the active epoch and dimensions.
	FrameDelta FrameKind = iota
	// FrameFull transmits a complete screen + scrollback + state resync for a
	// newly attached, resized, or reset epoch.
	FrameFull
	// FrameResize is an explicit in-stream resize barrier emitted ahead of the
	// paired FrameFull so clients apply new Dimensions before VT bytes.
	FrameResize
)

// MirrorFrame is one ordered unit emitted by an event-driven Mirror.
type MirrorFrame struct {
	SessionID  string     `json:"session_id"`
	Epoch      uint64     `json:"epoch"`
	Sequence   uint64     `json:"sequence"`
	Dimensions Dimensions `json:"dimensions"`
	Kind       FrameKind  `json:"kind"`
	Payload    []byte     `json:"payload,omitempty"`
	Due        bool       `json:"due,omitempty"`
	Reset      bool       `json:"reset,omitempty"`
}

// MirrorOptions configures an event-driven headless Mirror.
type MirrorOptions struct {
	// OnDirty is invoked outside Session locks whenever new VT output, resize,
	// mode change, sync-output hold expiry, or Reset makes a frame available.
	OnDirty func()
	// MaxQueueBytes caps buffered payload bytes when Enqueue/Dequeue stream
	// buffering is used. Exceeding this budget triggers a slow-consumer Reset
	// to a new Epoch. Zero disables byte-budget resets.
	MaxQueueBytes int
	// MaxQueueFrames caps buffered frames when Enqueue/Dequeue stream
	// buffering is used. Exceeding this budget triggers a slow-consumer Reset
	// to a new Epoch. Zero disables frame-count resets.
	MaxQueueFrames int
}

// Mirror tracks a single client's view of a headless Session and emits ordered
// (Epoch, Sequence, Dimensions) VT frames driven strictly by session mutations
// and synchronized-output timeouts with zero idle polling.
type Mirror struct {
	s         *Session
	sessionID string
	onDirty   func()
	notify    chan struct{}

	// clipOut is guarded by s.mu (written by Session's OSC 52 callback, drained
	// by NextFrame while s.mu is held).
	clipOut []string

	// mu guards all mirror framing, epoch/sequence, and bounded queue state.
	// Lock ordering is strictly m.mu -> s.mu (Session never acquires m.mu).
	mu                      sync.Mutex
	closed                  bool
	started                 bool
	needReset               bool
	awaitingFullAfterResize bool
	epoch                   uint64
	seq                     uint64
	dims                    Dimensions
	alt                     bool
	lastGen                 uint64

	ids           []vt.RowID
	lines         []line
	sent, main    [][]byte
	scrollback    int
	lastOSC133Gen uint64
	modes         string
	win32On       bool
	colors        string
	cursor        string
	title         string
	imgs          [2]mirroredImages
	placement     uint32

	rs          *vt.RenderState
	rsValid     bool
	scrollRS    *vt.RenderState
	readScratch lineReadScratch
	outBuf      bytes.Buffer
	modesBuf    bytes.Buffer
	curBuf      bytes.Buffer
	colorsBuf   bytes.Buffer
	onModes     []vt.Mode

	mouseMaskValid bool
	mouseMask      uint32
	mouseOrder     []vt.Mode
	mouseOff       vt.Mode

	maxQueueBytes  int
	maxQueueFrames int
	queue          []MirrorFrame
	queuedBytes    int

	framesEmitted      uint64
	fullRestarts       uint64
	resizeBarriers     uint64
	slowConsumerResets uint64
	bytesEmitted       uint64
}

func newMirror(s *Session, opts MirrorOptions) *Mirror {
	m := &Mirror{
		s:              s,
		sessionID:      s.id,
		onDirty:        opts.OnDirty,
		notify:         make(chan struct{}, 1),
		needReset:      true,
		maxQueueBytes:  max(opts.MaxQueueBytes, 0),
		maxQueueFrames: max(opts.MaxQueueFrames, 0),
	}
	m.signalDirty()
	return m
}

func (m *Mirror) signalDirty() {
	select {
	case m.notify <- struct{}{}:
	default:
	}
}

func (m *Mirror) notifyChanged() {
	m.signalDirty()
	if m.onDirty != nil {
		m.onDirty()
	}
}

// Notify returns a 1-buffered wakeup channel signaled whenever the mirror
// becomes dirty (output, resize, reset, or mode 2026 timeout). Waiters never
// need to poll.
func (m *Mirror) Notify() <-chan struct{} { return m.notify }

// Dirty reports whether the mirror has pending mutations, a resize barrier, or
// a full resync to emit.
func (m *Mirror) Dirty() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return false
	}
	if len(m.queue) > 0 || m.needReset || m.awaitingFullAfterResize || !m.started {
		return true
	}
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	if m.s.closed || m.s.vt == nil || m.s.vt.raw == nil {
		return false
	}
	dimsChanged := m.s.dims.Cols != m.dims.Cols || m.s.dims.Rows != m.dims.Rows
	return dimsChanged || m.lastGen != m.s.dirtyGen || len(m.clipOut) > 0 || len(m.s.clipForward) > 0
}

// Reset discards incremental state and schedules a full resync in a new Epoch.
func (m *Mirror) Reset() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.resetLocked(false)
	m.mu.Unlock()
	m.notifyChanged()
}

// ResetSlowConsumer aborts queued incremental deltas due to consumer
// backpressure, increments SlowConsumerResets, and schedules a fresh Epoch
// full resync.
func (m *Mirror) ResetSlowConsumer() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.resetLocked(true)
	m.mu.Unlock()
	m.notifyChanged()
}

func (m *Mirror) resetLocked(slowConsumer bool) {
	m.needReset = true
	m.awaitingFullAfterResize = false
	m.started = false
	m.rsValid = false
	m.lines = nil
	m.queue = nil
	m.queuedBytes = 0
	if slowConsumer {
		m.slowConsumerResets++
		m.s.slowConsumerResets.Add(1)
	}
}

// Close detaches the mirror from its Session and releases its cached state.
// After Close, the mirror receives zero future notifications.
func (m *Mirror) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.rsValid = false
	if m.rs != nil {
		m.rs.Free()
		m.rs = nil
	}
	if m.scrollRS != nil {
		m.scrollRS.Free()
		m.scrollRS = nil
	}
	m.readScratch = lineReadScratch{}
	m.outBuf = bytes.Buffer{}
	m.modesBuf = bytes.Buffer{}
	m.curBuf = bytes.Buffer{}
	m.colorsBuf = bytes.Buffer{}
	m.onModes = nil
	m.queue = nil
	m.queuedBytes = 0
	m.ids = nil
	m.lines = nil
	m.sent = nil
	m.main = nil
	m.imgs = [2]mirroredImages{}
	m.mu.Unlock()

	m.s.detachMirror(m)
	liveHandles.mirrors.Add(-1)
}

// NextFrame produces the next ordered MirrorFrame when dirty, or returns
// (zero, false) immediately with zero FFI allocations when idle/clean.
// If synchronized output (mode 2026) is currently holding rendering, NextFrame
// returns (MirrorFrame{..., Due: true}, false); the mirror's Notify channel
// and OnDirty callback fire automatically when the hold ends or times out.
func (m *Mirror) NextFrame() (MirrorFrame, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nextFrameLocked()
}

// DrainFrames collects all immediately ready ordered frames (for example, the
// paired [FrameResize, FrameFull] emitted on a dimension change).
func (m *Mirror) DrainFrames() []MirrorFrame {
	m.mu.Lock()
	defer m.mu.Unlock()
	var frames []MirrorFrame
	for {
		f, ok := m.nextFrameLocked()
		if !ok {
			if f.Due {
				frames = append(frames, f)
			}
			break
		}
		frames = append(frames, f)
		if !m.awaitingFullAfterResize {
			break
		}
	}
	return frames
}

// Enqueue pulls any pending ordered frames into the mirror's bounded delivery
// queue. If adding a frame would exceed MaxQueueBytes or MaxQueueFrames,
// Enqueue aborts incremental deltas, drops stale queued frames, triggers a
// slow-consumer Reset to a new Epoch, signals Notify, and returns true.
func (m *Mirror) Enqueue() (resetTriggered bool) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return false
	}
	var batch []MirrorFrame
	for {
		f, ok := m.nextFrameLocked()
		if !ok {
			break
		}
		batch = append(batch, f)
		if !m.awaitingFullAfterResize {
			break
		}
	}
	if len(batch) == 0 {
		m.mu.Unlock()
		return false
	}
	for _, f := range batch {
		addBytes := len(f.Payload)
		overFrames := m.maxQueueFrames > 0 && len(m.queue)+1 > m.maxQueueFrames
		overBytes := m.maxQueueBytes > 0 && len(m.queue) > 0 && m.queuedBytes+addBytes > m.maxQueueBytes
		if overFrames || overBytes {
			m.resetLocked(true)
			m.mu.Unlock()
			m.notifyChanged()
			return true
		}
		m.queue = append(m.queue, f)
		m.queuedBytes += addBytes
	}
	m.mu.Unlock()
	return false
}

// Dequeue pops the next buffered MirrorFrame. If the queue is empty after a
// slow-consumer Reset, Dequeue generates the fresh new-Epoch FrameFull.
func (m *Mirror) Dequeue() (MirrorFrame, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return MirrorFrame{}, false
	}
	if len(m.queue) > 0 {
		f := m.queue[0]
		m.queue[0] = MirrorFrame{}
		m.queue = m.queue[1:]
		m.queuedBytes -= len(f.Payload)
		return f, true
	}
	if m.needReset || m.awaitingFullAfterResize {
		return m.nextFrameLocked()
	}
	return MirrorFrame{}, false
}

// Stats returns diagnostic counters for this Mirror.
func (m *Mirror) Stats() MirrorStats {
	dirty := m.Dirty()
	m.mu.Lock()
	defer m.mu.Unlock()
	return MirrorStats{
		SessionID:          m.sessionID,
		Epoch:              m.epoch,
		Sequence:           m.seq,
		Dimensions:         m.dims,
		Dirty:              dirty,
		Closed:             m.closed,
		QueuedFrames:       len(m.queue),
		QueuedBytes:        m.queuedBytes,
		FramesEmitted:      m.framesEmitted,
		FullRestarts:       m.fullRestarts,
		ResizeBarriers:     m.resizeBarriers,
		SlowConsumerResets: m.slowConsumerResets,
		BytesEmitted:       m.bytesEmitted,
	}
}

const maxRetainedMirrorOutBufCap = 512 << 10

func (m *Mirror) takeOutPayload() []byte {
	raw := m.outBuf.Bytes()
	payload := make([]byte, len(raw))
	copy(payload, raw)
	if m.outBuf.Cap() > maxRetainedMirrorOutBufCap {
		m.outBuf = bytes.Buffer{}
	} else {
		m.outBuf.Reset()
	}
	return payload
}

func (m *Mirror) nextFrameLocked() (MirrorFrame, bool) {
	if m.closed {
		return MirrorFrame{}, false
	}
	s := m.s
	s.mu.Lock()

	if s.closed || s.vt == nil || s.vt.raw == nil {
		s.mu.Unlock()
		return MirrorFrame{}, false
	}
	term := s.vt.raw
	curDims := s.dims
	if term.Mode(vt.ModeSyncOutput) && s.held && time.Since(s.heldSince) < s.syncHoldTimeout {
		s.mu.Unlock()
		return MirrorFrame{
			SessionID:  m.sessionID,
			Epoch:      m.epoch,
			Sequence:   m.seq,
			Dimensions: curDims,
			Due:        true,
		}, false
	}

	curGen := s.dirtyGen
	hasClip := len(m.clipOut) > 0 || len(s.clipForward) > 0
	dimsChanged := m.started && (curDims.Cols != m.dims.Cols || curDims.Rows != m.dims.Rows)

	// Idle fast-path: zero RenderState FFI allocations when nothing mutated.
	if m.started && !m.needReset && !m.awaitingFullAfterResize && !dimsChanged && m.lastGen == curGen && !hasClip {
		s.mu.Unlock()
		return MirrorFrame{}, false
	}

	// Step 1 on dimension change: emit an ordered FrameResize barrier in a new
	// epoch BEFORE emitting the full frame at the new dimensions.
	if dimsChanged {
		s.mu.Unlock()
		m.epoch++
		m.seq = 1
		m.dims = curDims
		m.awaitingFullAfterResize = true
		m.needReset = false
		m.framesEmitted++
		m.resizeBarriers++
		s.framesEmitted.Add(1)
		s.resizeBarriers.Add(1)
		m.signalDirty()
		return MirrorFrame{
			SessionID:  m.sessionID,
			Epoch:      m.epoch,
			Sequence:   m.seq,
			Dimensions: curDims,
			Kind:       FrameResize,
			Reset:      true,
		}, true
	}

	// Step 2 after FrameResize OR initial attach / Reset: emit FrameFull.
	if m.awaitingFullAfterResize || !m.started || m.needReset {
		m.outBuf.Reset()
		ok := m.buildFrameLocked(&m.outBuf, term, true)
		s.mu.Unlock()
		if !ok {
			return MirrorFrame{}, false
		}
		if m.awaitingFullAfterResize {
			m.seq++
		} else {
			m.epoch++
			m.seq = 1
		}
		payload := m.takeOutPayload()
		m.started = true
		m.needReset = false
		m.awaitingFullAfterResize = false
		m.dims = curDims
		m.lastGen = curGen
		m.framesEmitted++
		m.fullRestarts++
		m.bytesEmitted += uint64(len(payload))
		s.framesEmitted.Add(1)
		s.fullRestarts.Add(1)
		s.mirrorBytesEmitted.Add(uint64(len(payload)))
		return MirrorFrame{
			SessionID:  m.sessionID,
			Epoch:      m.epoch,
			Sequence:   m.seq,
			Dimensions: curDims,
			Kind:       FrameFull,
			Payload:    payload,
			Reset:      true,
		}, true
	}

	// Normal incremental delta at unchanged dimensions.
	m.outBuf.Reset()
	restarted := m.buildFrameLocked(&m.outBuf, term, false)
	s.mu.Unlock()
	m.lastGen = curGen
	if m.outBuf.Len() == 0 {
		return MirrorFrame{}, false
	}
	payload := m.takeOutPayload()
	kind := FrameDelta
	if restarted {
		m.epoch++
		m.seq = 1
		kind = FrameFull
		m.fullRestarts++
		s.fullRestarts.Add(1)
	} else {
		m.seq++
	}
	m.framesEmitted++
	m.bytesEmitted += uint64(len(payload))
	s.framesEmitted.Add(1)
	s.mirrorBytesEmitted.Add(uint64(len(payload)))
	return MirrorFrame{
		SessionID:  m.sessionID,
		Epoch:      m.epoch,
		Sequence:   m.seq,
		Dimensions: curDims,
		Kind:       kind,
		Payload:    payload,
		Reset:      restarted,
	}, true
}

func (m *Mirror) ensureRenderStateLocked() (*vt.RenderState, error) {
	if m.rs != nil {
		return m.rs, nil
	}
	rs, err := vt.NewRenderState()
	if err != nil {
		return nil, err
	}
	m.rs = rs
	m.rsValid = false
	return rs, nil
}

func (m *Mirror) ensureScrollRenderStateLocked() (*vt.RenderState, error) {
	if m.scrollRS != nil {
		return m.scrollRS, nil
	}
	rs, err := vt.NewRenderState()
	if err != nil {
		return nil, err
	}
	m.scrollRS = rs
	return rs, nil
}

// buildFrameLocked renders the current VT screen into out (caller holds m.mu
// and s.mu). Returns true when a full restart sequence was emitted.
func (m *Mirror) buildFrameLocked(out *bytes.Buffer, term *vt.Terminal, forceRestart bool) bool {
	cols, rows := term.Size()
	alt := term.AltScreen()
	scrollback := term.ScrollbackRows()
	if !term.AtBottom() {
		term.ScrollToBottom()
	}
	rs, err := m.ensureRenderStateLocked()
	if err != nil {
		return false
	}
	if err := rs.Update(term); err != nil {
		return false
	}
	osc133Changed := m.lastOSC133Gen != m.s.osc133Gen
	canSkipClean := !forceRestart && m.started && m.rsValid &&
		cols == m.dims.Cols && rows == m.dims.Rows && alt == m.alt &&
		len(m.lines) == rows && len(m.ids) == rows && len(m.sent) == rows &&
		rs.Dirty() != vt.Full

	ids := make([]vt.RowID, 0, rows)
	screen := make([]line, 0, rows)
	rs.Rows()
	for y := 0; rs.NextRow(); y++ {
		id := rs.RowID()
		ids = append(ids, id)
		if canSkipClean && y < rows && !rs.RowDirty() && m.ids[y] == id && m.sent[y] != nil {
			if !osc133Changed {
				screen = append(screen, m.lines[y])
				continue
			}
			prompt, wrap := term.Row(y)
			if prompt == m.lines[y].prompt && wrap == m.lines[y].wrap {
				screen = append(screen, m.lines[y])
				continue
			}
		}
		screen = append(screen, readLine(term, rs, y, osc133Changed, &m.readScratch))
	}
	top := scrollback
	if alt {
		top = 0
	}
	restarted := false
	switch {
	case forceRestart || !m.started || cols != m.dims.Cols || rows != m.dims.Rows:
		m.restart(out, term, cols, screen, alt, top)
		restarted = true
	case alt != m.alt && !alt && scrollback != m.scrollback:
		m.restart(out, term, cols, screen, alt, top)
		restarted = true
	case alt != m.alt:
		if alt {
			out.WriteString("\x1b[?1049h")
			m.main, m.sent = m.sent, make([][]byte, rows)
		} else {
			out.WriteString("\x1b[?1049l")
			m.sent, m.main = m.main, nil
		}
		m.redraw(out, cols, screen)
	default:
		scrolled := 0
		if !alt {
			scrolled = m.scrolled(term, rows, ids, scrollback)
		}
		switch {
		case scrolled < 0:
			m.restart(out, term, cols, screen, alt, top)
			restarted = true
		case scrolled > 0:
			if scrollback < m.scrollback && scrollback <= scrolled {
				out.WriteString("\x1b[3J")
			}
			m.writeLines(out, cols, append(m.readLines(term, rows, top-scrolled, top), screen...))
		default:
			if scrollback < m.scrollback {
				out.WriteString("\x1b[3J")
			}
			m.redraw(out, cols, screen)
		}
	}
	m.alt, m.ids, m.lines = alt, ids, screen
	m.lastOSC133Gen = m.s.osc133Gen
	if !alt {
		m.scrollback = scrollback
	}
	m.images(out, term, alt, top, rows)
	m.state(out, term, rs.Cursor())
	rs.Clean()
	m.rsValid = true
	return restarted
}

func (m *Mirror) scrolled(term *vt.Terminal, rows int, ids []vt.RowID, scrollback int) int {
	if len(ids) == 0 || len(m.ids) == 0 {
		return -1
	}
	k := -1
	for i, id := range m.ids {
		if id == ids[0] {
			k = i
			break
		}
	}
	grew := scrollback - m.scrollback
	switch {
	case k == 0 && grew > 0:
		return grew
	case k >= 0:
		return k
	}
	if n := m.scrolledPast(term, rows, m.ids[0], scrollback); n > 0 {
		return n
	}
	if grew > 0 {
		return grew
	}
	return -1
}

func (m *Mirror) scrolledPast(term *vt.Terminal, rows int, id vt.RowID, scrollback int) int {
	rs, err := m.ensureScrollRenderStateLocked()
	if err != nil {
		return -1
	}
	defer term.ScrollToBottom()
	for y := scrollback; y > 0; {
		y = max(y-rows, 0)
		term.ScrollToRow(y)
		_ = rs.Update(term)
		off := int(term.Scrollbar().Offset)
		found := -1
		rs.Rows()
		for i := 0; rs.NextRow(); i++ {
			if r := off + i; r < scrollback && found < 0 && rs.RowID() == id {
				found = scrollback - r
			}
		}
		if found >= 0 {
			return found
		}
		y = min(y, off)
	}
	return -1
}

func (m *Mirror) restart(out *bytes.Buffer, term *vt.Terminal, cols int, screen []line, alt bool, top int) {
	const noImages = "\x1b_Ga=d,d=A,q=2\x1b\\"
	out.WriteString("\x1b[?1049h" + noImages)
	m.deleteImages(out, &m.imgs[1])
	out.WriteString("\x1b[?1049l" + noImages)
	m.deleteImages(out, &m.imgs[0])
	out.WriteString("\x1b[0m\x1b[H\x1b[2J\x1b[3J" + markOutput)
	m.modes, m.cursor = "", ""
	m.win32On = false
	m.mouseMaskValid = false
	m.imgs = [2]mirroredImages{}
	m.sent = make([][]byte, len(screen))
	m.main = nil
	if alt {
		m.scrollback = -1
		out.WriteString("\x1b[?1049h")
		m.redraw(out, cols, screen)
		return
	}
	if top > 0 && !term.Mode(6) {
		if snap := term.VT(); len(snap) > 0 {
			out.Write(snap)
			needPromptFix := false
			for i, l := range screen {
				if l.prompt != vt.NoPrompt {
					needPromptFix = true
				} else {
					m.sent[i] = l.key()
				}
			}
			if needPromptFix {
				m.redraw(out, cols, screen)
			}
			return
		}
	}
	m.writeLines(out, cols, append(m.readLines(term, len(screen), 0, top), screen...))
}

func (m *Mirror) readLines(term *vt.Terminal, rows, from, to int) []line {
	out := make([]line, 0, max(0, to-from))
	if to <= from {
		return out
	}
	rs, err := m.ensureScrollRenderStateLocked()
	if err != nil {
		for len(out) < to-from {
			out = append(out, line{})
		}
		return out
	}
	for y := from; y < to; {
		term.ScrollToRow(y)
		_ = rs.Update(term)
		off := int(term.Scrollbar().Offset)
		rs.Rows()
		for i := 0; rs.NextRow(); i++ {
			if r := off + i; r == from+len(out) && r < to {
				out = append(out, readLine(term, rs, i, false, &m.readScratch))
			}
		}
		next := off + rows
		if next <= y {
			break
		}
		y = next
	}
	term.ScrollToBottom()
	for len(out) < to-from {
		out = append(out, line{})
	}
	return out
}

func (m *Mirror) writeLines(out *bytes.Buffer, cols int, lines []line) {
	rows := len(m.sent)
	screen := len(lines) - rows
	was := func(i int) vt.RowPrompt {
		if i < rows {
			return keyPrompt(m.sent[i])
		}
		return vt.NoPrompt
	}
	for i := 1; i < min(rows, len(lines)); i++ {
		if lines[i-1].wrap {
			premark(out, i, lines[i], was(i))
		}
	}
	out.WriteString("\x1b[H")
	for i, l := range lines {
		last := i == len(lines)-1
		var next *line
		if !last {
			next = &lines[i+1]
		}
		k := m.row(out, cols, l, next, i > 0 && lines[i-1].wrap, was(i))
		if i >= screen {
			m.sent[i-screen] = k
		}
		if !last && !l.wrap {
			out.WriteString("\r\n")
		}
	}
}

func (m *Mirror) redraw(out *bytes.Buffer, cols int, screen []line) {
	rows := len(screen)
	if len(m.sent) != rows {
		m.sent = make([][]byte, rows)
	}
	for y := 0; y < rows; y++ {
		if m.sent[y] != nil && screen[y].equalKey(m.sent[y]) {
			continue
		}
		s := y
		for s > 0 && screen[s-1].wrap {
			s--
		}
		for r := s + 1; r < rows && screen[r-1].wrap; r++ {
			premark(out, r, screen[r], keyPrompt(m.sent[r]))
		}
		writeCSIRow(out, s+1)
		for first := s; s < rows; s++ {
			var next *line
			if s+1 < rows && screen[s].wrap {
				next = &screen[s+1]
			}
			m.sent[s] = m.row(out, cols, screen[s], next, s > first, keyPrompt(m.sent[s]))
			if next == nil {
				break
			}
		}
		y = s
	}
}

var mirrorSpaces = bytes.Repeat([]byte{' '}, 256)

func writeSpaces(out *bytes.Buffer, n int) {
	for n > 0 {
		chunk := min(n, len(mirrorSpaces))
		out.Write(mirrorSpaces[:chunk])
		n -= chunk
	}
}

func writeCSIRow(out *bytes.Buffer, row int) {
	var tmp [16]byte
	b := append(tmp[:0], "\x1b["...)
	b = strconv.AppendInt(b, int64(row), 10)
	b = append(b, 'H')
	out.Write(b)
}

func (m *Mirror) row(out *bytes.Buffer, cols int, l line, next *line, cont bool, was vt.RowPrompt) []byte {
	if cols <= 0 {
		cols = m.s.dims.Cols
	}
	out.WriteString("\x1b[0m")
	marked, after := false, ""
	switch {
	case !cont:
		out.WriteString("\x1b[2K")
		marked = mark(out, l.prompt, was)
	case len(l.vt) == 0 || l.prompt != was && !l.startsWide:
		out.WriteString(" \r")
		marked = mark(out, l.prompt, was)
	case l.prompt != was && l.prompt != vt.NoPrompt:
		after, marked = markAfter[l.prompt], true
	}
	out.Write(l.vt)
	out.WriteString(after)
	out.WriteString("\x1b[0m")
	if l.wrap && next != nil {
		to := cols
		if l.spacerHead && next.startsWide {
			to--
		}
		if l.end < to {
			writeSpaces(out, to-l.end)
		}
	} else if l.end < cols {
		out.WriteString("\x1b[K")
	}
	if marked {
		out.WriteString(markEnd)
	}
	return l.key()
}

const (
	markPrompt       = "\x1b]133;A\a"
	markContinuation = "\x1b]133;A;k=c\a"
	markOutput       = "\x1b]133;C\a"
	markEnd          = "\x1b]133;D\a"
)

var markAfter = [...]string{
	vt.PromptStart:        "\x1b]133;P\a",
	vt.PromptContinuation: "\x1b]133;P;k=c\a",
}

func mark(out *bytes.Buffer, p, was vt.RowPrompt) bool {
	switch {
	case p == vt.PromptStart:
		out.WriteString(markPrompt)
	case p == vt.PromptContinuation:
		out.WriteString(markContinuation)
	case was != vt.NoPrompt:
		out.WriteString(markOutput)
	}
	return p != vt.NoPrompt
}

func premark(out *bytes.Buffer, y int, l line, was vt.RowPrompt) {
	if l.startsWide && len(l.vt) > 0 && l.prompt == vt.NoPrompt && was != vt.NoPrompt {
		writeCSIRow(out, y+1)
		out.WriteString(markOutput)
	}
}

type line struct {
	vt                           []byte
	end                          int
	wrap, spacerHead, startsWide bool
	prompt                       vt.RowPrompt
}

func (l line) key() []byte {
	w := byte(0)
	if l.wrap {
		w = 1
	}
	out := make([]byte, 2+len(l.vt))
	out[0] = w
	out[1] = byte(l.prompt)
	copy(out[2:], l.vt)
	return out
}

func (l line) equalKey(key []byte) bool {
	if len(key) != 2+len(l.vt) {
		return false
	}
	w := byte(0)
	if l.wrap {
		w = 1
	}
	return key[0] == w && key[1] == byte(l.prompt) && bytes.Equal(key[2:], l.vt)
}

func keyPrompt(key []byte) vt.RowPrompt {
	if len(key) < 2 {
		return vt.NoPrompt
	}
	return vt.RowPrompt(key[1])
}

type sgrSpan struct {
	off int
	len int
}

type lineReadScratch struct {
	buf       bytes.Buffer
	styles    map[uint16]sgrSpan
	stylePool []byte
	curSGR    []byte
	bgSGR     []byte
	runes     []rune
}

var sgrResetBytes = []byte("\x1b[0m")

func readLine(term *vt.Terminal, rs *vt.RenderState, y int, liveMeta bool, sc *lineReadScratch) line {
	cells := rs.RowCells()
	var l line
	if liveMeta {
		l.prompt, l.wrap = term.Row(y)
	} else {
		l.wrap = rs.RowWrapped()
		l.prompt = rs.RowPrompt()
	}
	for x, c := range cells {
		if c.Codepoint != 0 || c.Grapheme || c.HasBackground || c.Style != 0 || c.Wide == vt.SpacerTail {
			l.end = x + 1
		}
	}
	if n := len(cells); n > 0 {
		l.spacerHead = cells[n-1].Wide == vt.SpacerHead
		l.startsWide = cells[0].Wide == vt.WideChar
	}
	sc.buf.Reset()
	if sc.styles == nil {
		sc.styles = make(map[uint16]sgrSpan, 16)
	} else {
		clear(sc.styles)
	}
	sc.stylePool = sc.stylePool[:0]
	sc.curSGR = append(sc.curSGR[:0], sgrResetBytes...)
	link := ""
	buf := sc.runes[:0]
	for x := 0; x < l.end; x++ {
		c := cells[x]
		if c.Wide == vt.SpacerTail || c.Wide == vt.SpacerHead {
			continue
		}
		want := sgrResetBytes
		switch {
		case c.HasBackground && c.Codepoint == 0 && !c.Grapheme:
			bg := vt.Color{Kind: 2, RGB: c.Background}
			if c.Palette {
				bg = vt.Color{Kind: 1, Index: c.Background.R}
			}
			sc.bgSGR = vt.Style{BG: bg}.AppendSGR(sc.bgSGR[:0])
			want = sc.bgSGR
		case c.Style != 0:
			sp, ok := sc.styles[c.Style]
			if !ok {
				off := len(sc.stylePool)
				sc.stylePool = rs.CellStyle(x).AppendSGR(sc.stylePool)
				sp = sgrSpan{off: off, len: len(sc.stylePool) - off}
				sc.styles[c.Style] = sp
			}
			want = sc.stylePool[sp.off : sp.off+sp.len]
		}
		if !bytes.Equal(want, sc.curSGR) {
			sc.buf.Write(want)
			sc.curSGR = append(sc.curSGR[:0], want...)
		}
		uri := ""
		if c.Hyperlink {
			if ref, ok := term.CellAt(x, y); ok {
				uri = term.Hyperlink(ref)
			}
		}
		if uri != link {
			sc.buf.WriteString("\x1b]8;;")
			sc.buf.WriteString(uri)
			sc.buf.WriteString("\x1b\\")
			link = uri
		}
		buf = buf[:0]
		if c.Grapheme {
			buf = rs.CellGraphemes(x, buf)
		}
		switch {
		case len(buf) > 0:
			for _, r := range buf {
				sc.buf.WriteRune(r)
			}
		case c.Codepoint != 0:
			sc.buf.WriteRune(c.Codepoint)
		default:
			sc.buf.WriteByte(' ')
		}
	}
	sc.runes = buf[:0]
	if link != "" {
		sc.buf.WriteString("\x1b]8;;\x1b\\")
	}
	if !bytes.Equal(sc.curSGR, sgrResetBytes) {
		sc.buf.Write(sgrResetBytes)
	}
	if sc.buf.Len() > 0 {
		l.vt = append([]byte(nil), sc.buf.Bytes()...)
	}
	return l
}

var mirroredModes = []vt.Mode{
	vt.ModeCursorKeys, 66,
	67, 1035, 1036, 1039,
	vt.ModeFocusEvent, vt.ModeAltScroll, vt.ModeBracketedPaste, vt.ModeGraphemes,
	9, 1000, 1002, 1003, 1005, 1006, 1015, 1016,
	5,
}

var (
	mouseEvents  = []vt.Mode{9, 1000, 1002, 1003}
	mouseFormats = []vt.Mode{1005, 1006, 1015, 1016}
)

func (m *Mirror) resolveMouseOrder(term *vt.Terminal, on []vt.Mode) ([]vt.Mode, vt.Mode) {
	var mask uint32
	for i, md := range mirroredModes {
		if slices.Contains(on, md) {
			mask |= 1 << i
		}
	}
	if m.mouseMaskValid && mask == m.mouseMask {
		return m.mouseOrder, m.mouseOff
	}
	ordered, off := mouseLast(term, on)
	m.mouseMaskValid = true
	m.mouseMask = mask
	m.mouseOrder = slices.Clone(ordered)
	m.mouseOff = off
	return ordered, off
}

func mouseLast(term *vt.Terminal, on []vt.Mode) (_ []vt.Mode, off vt.Mode) {
	var events, formats int
	for _, md := range on {
		if slices.Contains(mouseEvents, md) {
			events++
		} else if slices.Contains(mouseFormats, md) {
			formats++
		}
	}
	if events == 0 {
		return on, 0
	}
	e, err := vt.NewMouseEncoder()
	if err != nil {
		return on, 0
	}
	defer e.Free()
	sends := func(pressed bool, action vt.MouseAction, button int, x float32) []byte {
		e.Sync(term, 3000, 100, 10, 10, 0, 0, pressed)
		return e.Encode(action, button, 0, x, 5)
	}
	var event vt.Mode
	switch {
	case len(sends(false, vt.MouseMotion, vt.ButtonNone, 5)) > 0:
		event = 1003
	case len(sends(true, vt.MouseMotion, vt.ButtonLeft, 15)) > 0:
		event = 1002
	case len(sends(false, vt.MouseRelease, vt.ButtonLeft, 5)) > 0:
		event = 1000
	case len(sends(false, vt.MousePress, vt.ButtonLeft, 5)) > 0:
		event = 9
	}
	on = moveLast(on, event)
	if event == 0 {
		return on, mouseEventsOn(on)
	}
	if formats == 0 {
		return on, 0
	}
	var format vt.Mode
	switch b := sends(false, vt.MousePress, vt.ButtonLeft, 1505); {
	case bytes.HasPrefix(b, []byte("\x1b[<")):
		format = 1006
		if bytes.Contains(b, []byte(";1505;")) {
			format = 1016
		}
	case bytes.HasPrefix(b, []byte("\x1b[M")):
		if len(b) > 6 {
			format = 1005
		}
	case len(b) > 0:
		format = 1015
	}
	on = moveLast(on, format)
	if format == 0 {
		for _, md := range on {
			if slices.Contains(mouseFormats, md) {
				off = md
			}
		}
	}
	return on, off
}

func moveLast(on []vt.Mode, md vt.Mode) []vt.Mode {
	if md == 0 || !slices.Contains(on, md) {
		return on
	}
	on = slices.DeleteFunc(slices.Clone(on), func(o vt.Mode) bool { return o == md })
	return append(on, md)
}

func mouseEventsOn(on []vt.Mode) vt.Mode {
	for _, md := range on {
		if slices.Contains(mouseEvents, md) {
			return md
		}
	}
	return 0
}

func (m *Mirror) programColors(term *vt.Terminal) []byte {
	set, def := term.Colors(false), term.Colors(true)
	b := &m.colorsBuf
	b.Reset()
	osc := func(code string, c vt.RGB) {
		var tmp [32]byte
		buf := append(tmp[:0], "\x1b]"...)
		buf = append(buf, code...)
		buf = append(buf, ";rgb:"...)
		buf = appendHex2(buf, c.R)
		buf = append(buf, '/')
		buf = appendHex2(buf, c.G)
		buf = append(buf, '/')
		buf = appendHex2(buf, c.B)
		buf = append(buf, "\x1b\\"...)
		b.Write(buf)
	}
	for _, c := range []struct {
		code      string
		set, def  vt.RGB
		has, dhas bool
	}{
		{"10", set.Foreground, def.Foreground, set.HasForeground, def.HasForeground},
		{"11", set.Background, def.Background, set.HasBackground, def.HasBackground},
		{"12", set.Cursor, def.Cursor, set.HasCursor, def.HasCursor},
	} {
		if c.has && (!c.dhas || c.set != c.def) {
			osc(c.code, c.set)
		} else {
			b.WriteString("\x1b]1")
			b.WriteString(c.code)
			b.WriteString("\x1b\\")
		}
	}
	b.WriteString("\x1b]104\x1b\\")
	for i := range set.Palette {
		if set.Palette[i] != def.Palette[i] {
			var tmp [32]byte
			buf := append(tmp[:0], "\x1b]4;"...)
			buf = strconv.AppendInt(buf, int64(i), 10)
			buf = append(buf, ";rgb:"...)
			buf = appendHex2(buf, set.Palette[i].R)
			buf = append(buf, '/')
			buf = appendHex2(buf, set.Palette[i].G)
			buf = append(buf, '/')
			buf = appendHex2(buf, set.Palette[i].B)
			buf = append(buf, "\x1b\\"...)
			b.Write(buf)
		}
	}
	return b.Bytes()
}

func appendHex2(dst []byte, v uint8) []byte {
	const hex = "0123456789abcdef"
	return append(dst, hex[v>>4], hex[v&0x0f])
}

func (m *Mirror) state(out *bytes.Buffer, term *vt.Terminal, c vt.Cursor) {
	s := m.s
	modes := &m.modesBuf
	modes.Reset()
	on := m.onModes[:0]
	var numTmp [32]byte
	for _, md := range mirroredModes {
		if term.Mode(md) {
			on = append(on, md)
		} else {
			b := append(numTmp[:0], "\x1b[?"...)
			b = strconv.AppendInt(b, int64(md), 10)
			b = append(b, 'l')
			modes.Write(b)
		}
	}
	m.onModes = on
	on, off := m.resolveMouseOrder(term, on)
	for _, md := range on {
		b := append(numTmp[:0], "\x1b[?"...)
		b = strconv.AppendInt(b, int64(md), 10)
		b = append(b, 'h')
		modes.Write(b)
	}
	if off != 0 {
		b := append(numTmp[:0], "\x1b[?"...)
		b = strconv.AppendInt(b, int64(off), 10)
		b = append(b, 'l')
		modes.Write(b)
	}
	mok := 1
	if term.ModifyOtherKeys() {
		mok = 2
	}
	b := append(numTmp[:0], "\x1b[="...)
	b = strconv.AppendInt(b, int64(term.KittyKeyboardFlags()), 10)
	b = append(b, ";1u\x1b[>4;"...)
	b = strconv.AppendInt(b, int64(mok), 10)
	b = append(b, 'm')
	modes.Write(b)
	if shape := term.MouseShape(); shape >= 0 && shape < len(shapeNames) {
		modes.WriteString("\x1b]22;")
		modes.WriteString(shapeNames[shape])
		modes.WriteString("\x1b\\")
	}
	if mb := modes.Bytes(); len(mb) != len(m.modes) || string(mb) != m.modes {
		out.Write(mb)
		m.modes = string(mb)
	}
	if w32 := s.win32Input.on; w32 != m.win32On {
		if w32 {
			out.WriteString("\x1b[?9001h")
		} else {
			out.WriteString("\x1b[?9001l")
		}
		m.win32On = w32
	}
	if cb := m.programColors(term); len(cb) != len(m.colors) || string(cb) != m.colors {
		out.Write(cb)
		m.colors = string(cb)
	}
	if title := term.Title(); title != m.title {
		out.WriteString("\x1b]2;")
		out.WriteString(title)
		out.WriteString("\x1b\\")
		m.title = title
	}
	for _, text := range m.clipOut {
		out.WriteString("\x1b]52;c;")
		out.WriteString(base64.StdEncoding.EncodeToString([]byte(text)))
		out.WriteString("\x1b\\")
	}
	m.clipOut = nil
	for _, primary := range s.clipForward {
		if primary {
			out.WriteString("\x1b]52;p;?\x1b\\")
		} else {
			out.WriteString("\x1b]52;c;?\x1b\\")
		}
	}
	s.clipForward = nil

	x, y := term.Cursor()
	cur := &m.curBuf
	cur.Reset()
	shape := 0
	if c.Style != toVTCursor(s.opts.Cursor) || c.Blinking == s.opts.NoBlink {
		switch c.Style {
		case vt.CursorUnderline:
			shape = 4
		case vt.CursorBar:
			shape = 6
		default:
			shape = 2
		}
		if c.Blinking {
			shape--
		}
	}
	cbuf := append(numTmp[:0], "\x1b[0m\x1b["...)
	cbuf = strconv.AppendInt(cbuf, int64(y+1), 10)
	cbuf = append(cbuf, ';')
	cbuf = strconv.AppendInt(cbuf, int64(x+1), 10)
	if c.Visible {
		cbuf = append(cbuf, "H\x1b[?25h\x1b["...)
	} else {
		cbuf = append(cbuf, "H\x1b[?25l\x1b["...)
	}
	cbuf = strconv.AppendInt(cbuf, int64(shape), 10)
	cbuf = append(cbuf, " q"...)
	cur.Write(cbuf)
	if curb := cur.Bytes(); len(curb) != len(m.cursor) || string(curb) != m.cursor || out.Len() > 0 {
		out.Write(curb)
		m.cursor = string(curb)
	}
}

var shapeNames = []string{
	"default", "context-menu", "help", "pointer", "progress", "wait", "cell", "crosshair",
	"text", "vertical-text", "alias", "copy", "move", "no-drop", "not-allowed", "grab",
	"grabbing", "all-scroll", "col-resize", "row-resize", "n-resize", "e-resize", "s-resize",
	"w-resize", "ne-resize", "nw-resize", "se-resize", "sw-resize", "ew-resize", "ns-resize",
	"nesw-resize", "nwse-resize", "zoom-in", "zoom-out",
}
