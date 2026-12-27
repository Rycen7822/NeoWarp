package core

import (
	"bytes"
	"encoding/base64"
	"fmt"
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

	ids        []vt.RowID
	sent, main [][]byte
	scrollback int
	modes      string
	win32On    bool
	colors     string
	cursor     string
	title      string
	imgs       [2]mirroredImages
	placement  uint32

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
	m.queue = nil
	m.queuedBytes = 0
	m.ids = nil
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

func (m *Mirror) nextFrameLocked() (MirrorFrame, bool) {
	if m.closed {
		return MirrorFrame{}, false
	}
	s := m.s
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed || s.vt == nil || s.vt.raw == nil {
		return MirrorFrame{}, false
	}
	term := s.vt.raw
	curDims := s.dims
	if term.Mode(vt.ModeSyncOutput) && s.held && time.Since(s.heldSince) < s.syncHoldTimeout {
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
		return MirrorFrame{}, false
	}

	// Step 1 on dimension change: emit an ordered FrameResize barrier in a new
	// epoch BEFORE emitting the full frame at the new dimensions.
	if dimsChanged {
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
		if m.awaitingFullAfterResize {
			m.seq++
		} else {
			m.epoch++
			m.seq = 1
		}
		var out bytes.Buffer
		if !m.buildFrameLocked(&out, term, true) {
			return MirrorFrame{}, false
		}
		payload := out.Bytes()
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
	var out bytes.Buffer
	restarted := m.buildFrameLocked(&out, term, false)
	m.lastGen = curGen
	if out.Len() == 0 {
		return MirrorFrame{}, false
	}
	payload := out.Bytes()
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

// buildFrameLocked renders the current VT screen into out (caller holds m.mu
// and s.mu). Returns true when a full restart sequence was emitted.
func (m *Mirror) buildFrameLocked(out *bytes.Buffer, term *vt.Terminal, forceRestart bool) bool {
	cols, rows := term.Size()
	alt := term.AltScreen()
	scrollback := term.ScrollbackRows()
	if !term.AtBottom() {
		term.ScrollToBottom()
	}
	rs, err := vt.NewRenderState()
	if err != nil {
		return false
	}
	defer rs.Free()
	if err := rs.Update(term); err != nil {
		return false
	}
	ids := make([]vt.RowID, 0, rows)
	screen := make([]line, 0, rows)
	rs.Rows()
	for y := 0; rs.NextRow(); y++ {
		ids = append(ids, rs.RowID())
		screen = append(screen, readLine(term, rs, y))
	}
	top := scrollback
	if alt {
		top = 0
	}
	restarted := false
	switch {
	case forceRestart || !m.started || cols != m.dims.Cols || rows != m.dims.Rows:
		m.restart(out, term, screen, alt, top)
		restarted = true
	case alt != m.alt && !alt && scrollback != m.scrollback:
		m.restart(out, term, screen, alt, top)
		restarted = true
	case alt != m.alt:
		if alt {
			out.WriteString("\x1b[?1049h")
			m.main, m.sent = m.sent, make([][]byte, rows)
		} else {
			out.WriteString("\x1b[?1049l")
			m.sent, m.main = m.main, nil
		}
		m.redraw(out, term, screen)
	default:
		scrolled := 0
		if !alt {
			scrolled = m.scrolled(term, ids, scrollback)
		}
		switch {
		case scrolled < 0:
			m.restart(out, term, screen, alt, top)
			restarted = true
		case scrolled > 0:
			if scrollback < m.scrollback && scrollback <= scrolled {
				out.WriteString("\x1b[3J")
			}
			m.writeLines(out, term, append(readLines(term, top-scrolled, top), screen...))
		default:
			if scrollback < m.scrollback {
				out.WriteString("\x1b[3J")
			}
			m.redraw(out, term, screen)
		}
	}
	m.alt, m.ids = alt, ids
	if !alt {
		m.scrollback = scrollback
	}
	m.images(out, term, alt, top, rows)
	m.state(out, term, rs.Cursor())
	return restarted
}

func (m *Mirror) scrolled(term *vt.Terminal, ids []vt.RowID, scrollback int) int {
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
	if n := scrolledPast(term, m.ids[0], scrollback); n > 0 {
		return n
	}
	if grew > 0 {
		return grew
	}
	return -1
}

func scrolledPast(term *vt.Terminal, id vt.RowID, scrollback int) int {
	_, rows := term.Size()
	defer term.ScrollToBottom()
	for y := scrollback; y > 0; {
		y = max(y-rows, 0)
		term.ScrollToRow(y)
		rs, err := vt.NewRenderState()
		if err != nil {
			return -1
		}
		_ = rs.Update(term)
		off := int(term.Scrollbar().Offset)
		found := -1
		rs.Rows()
		for i := 0; rs.NextRow(); i++ {
			if r := off + i; r < scrollback && found < 0 && rs.RowID() == id {
				found = scrollback - r
			}
		}
		rs.Free()
		if found >= 0 {
			return found
		}
		y = min(y, off)
	}
	return -1
}

func (m *Mirror) restart(out *bytes.Buffer, term *vt.Terminal, screen []line, alt bool, top int) {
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
		m.redraw(out, term, screen)
		return
	}
	m.writeLines(out, term, append(readLines(term, 0, top), screen...))
}

func readLines(term *vt.Terminal, from, to int) []line {
	out := make([]line, 0, max(0, to-from))
	if to <= from {
		return out
	}
	_, rows := term.Size()
	for y := from; y < to; {
		term.ScrollToRow(y)
		rs, err := vt.NewRenderState()
		if err != nil {
			break
		}
		_ = rs.Update(term)
		off := int(term.Scrollbar().Offset)
		rs.Rows()
		for i := 0; rs.NextRow(); i++ {
			if r := off + i; r == from+len(out) && r < to {
				out = append(out, readLine(term, rs, i))
			}
		}
		rs.Free()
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

func (m *Mirror) writeLines(out *bytes.Buffer, term *vt.Terminal, lines []line) {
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
		k := m.row(out, term, l, next, i > 0 && lines[i-1].wrap, was(i))
		if i >= screen {
			m.sent[i-screen] = k
		}
		if !last && !l.wrap {
			out.WriteString("\r\n")
		}
	}
}

func (m *Mirror) redraw(out *bytes.Buffer, term *vt.Terminal, screen []line) {
	rows := len(screen)
	if len(m.sent) != rows {
		m.sent = make([][]byte, rows)
	}
	for y := 0; y < rows; y++ {
		if m.sent[y] != nil && bytes.Equal(screen[y].key(), m.sent[y]) {
			continue
		}
		s := y
		for s > 0 && screen[s-1].wrap {
			s--
		}
		for r := s + 1; r < rows && screen[r-1].wrap; r++ {
			premark(out, r, screen[r], keyPrompt(m.sent[r]))
		}
		fmt.Fprintf(out, "\x1b[%dH", s+1)
		for first := s; s < rows; s++ {
			var next *line
			if s+1 < rows && screen[s].wrap {
				next = &screen[s+1]
			}
			m.sent[s] = m.row(out, term, screen[s], next, s > first, keyPrompt(m.sent[s]))
			if next == nil {
				break
			}
		}
		y = s
	}
}

func (m *Mirror) row(out *bytes.Buffer, term *vt.Terminal, l line, next *line, cont bool, was vt.RowPrompt) []byte {
	cols := m.s.dims.Cols
	if c, _ := term.Size(); c > 0 {
		cols = c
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
			out.Write(bytes.Repeat([]byte{' '}, to-l.end))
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
		fmt.Fprintf(out, "\x1b[%dH%s", y+1, markOutput)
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
	return append([]byte{w, byte(l.prompt)}, l.vt...)
}

func keyPrompt(key []byte) vt.RowPrompt {
	if len(key) < 2 {
		return vt.NoPrompt
	}
	return vt.RowPrompt(key[1])
}

func readLine(term *vt.Terminal, rs *vt.RenderState, y int) line {
	cells := rs.RowCells()
	l := line{wrap: rs.RowWrapped(), prompt: rs.RowPrompt()}
	for x, c := range cells {
		if c.Codepoint != 0 || c.Grapheme || c.HasBackground || c.Style != 0 || c.Wide == vt.SpacerTail {
			l.end = x + 1
		}
	}
	if n := len(cells); n > 0 {
		l.spacerHead = cells[n-1].Wide == vt.SpacerHead
		l.startsWide = cells[0].Wide == vt.WideChar
	}
	var b bytes.Buffer
	sgr, link := "\x1b[0m", ""
	styles := map[uint16]string{}
	var buf []rune
	for x := 0; x < l.end; x++ {
		c := cells[x]
		if c.Wide == vt.SpacerTail || c.Wide == vt.SpacerHead {
			continue
		}
		want := "\x1b[0m"
		switch {
		case c.HasBackground && c.Codepoint == 0 && !c.Grapheme:
			bg := vt.Color{Kind: 2, RGB: c.Background}
			if c.Palette {
				bg = vt.Color{Kind: 1, Index: c.Background.R}
			}
			want = vt.Style{BG: bg}.SGR()
		case c.Style != 0:
			s, ok := styles[c.Style]
			if !ok {
				s = rs.CellStyle(x).SGR()
				styles[c.Style] = s
			}
			want = s
		}
		if want != sgr {
			b.WriteString(want)
			sgr = want
		}
		uri := ""
		if c.Hyperlink {
			if ref, ok := term.CellAt(x, y); ok {
				uri = term.Hyperlink(ref)
			}
		}
		if uri != link {
			fmt.Fprintf(&b, "\x1b]8;;%s\x1b\\", uri)
			link = uri
		}
		buf = buf[:0]
		if c.Grapheme {
			buf = rs.CellGraphemes(x, buf)
		}
		switch {
		case len(buf) > 0:
			for _, r := range buf {
				b.WriteRune(r)
			}
		case c.Codepoint != 0:
			b.WriteRune(c.Codepoint)
		default:
			b.WriteByte(' ')
		}
	}
	if link != "" {
		b.WriteString("\x1b]8;;\x1b\\")
	}
	if sgr != "\x1b[0m" {
		b.WriteString("\x1b[0m")
	}
	l.vt = b.Bytes()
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

func programColors(term *vt.Terminal) string {
	set, def := term.Colors(false), term.Colors(true)
	var b bytes.Buffer
	osc := func(code string, c vt.RGB) {
		fmt.Fprintf(&b, "\x1b]%s;rgb:%02x/%02x/%02x\x1b\\", code, c.R, c.G, c.B)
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
			fmt.Fprintf(&b, "\x1b]1%s\x1b\\", c.code)
		}
	}
	b.WriteString("\x1b]104\x1b\\")
	for i := range set.Palette {
		if set.Palette[i] != def.Palette[i] {
			osc("4;"+strconv.Itoa(i), set.Palette[i])
		}
	}
	return b.String()
}

func (m *Mirror) state(out *bytes.Buffer, term *vt.Terminal, c vt.Cursor) {
	s := m.s
	var modes bytes.Buffer
	var on []vt.Mode
	for _, md := range mirroredModes {
		if term.Mode(md) {
			on = append(on, md)
		} else {
			fmt.Fprintf(&modes, "\x1b[?%dl", md)
		}
	}
	on, off := m.resolveMouseOrder(term, on)
	for _, md := range on {
		fmt.Fprintf(&modes, "\x1b[?%dh", md)
	}
	if off != 0 {
		fmt.Fprintf(&modes, "\x1b[?%dl", off)
	}
	mok := 1
	if term.ModifyOtherKeys() {
		mok = 2
	}
	fmt.Fprintf(&modes, "\x1b[=%d;1u\x1b[>4;%dm", term.KittyKeyboardFlags(), mok)
	if shape := term.MouseShape(); shape >= 0 && shape < len(shapeNames) {
		fmt.Fprintf(&modes, "\x1b]22;%s\x1b\\", shapeNames[shape])
	}
	if str := modes.String(); str != m.modes {
		out.WriteString(str)
		m.modes = str
	}
	if w32 := s.win32Input.on; w32 != m.win32On {
		if w32 {
			out.WriteString("\x1b[?9001h")
		} else {
			out.WriteString("\x1b[?9001l")
		}
		m.win32On = w32
	}
	if colors := programColors(term); colors != m.colors {
		out.WriteString(colors)
		m.colors = colors
	}
	if title := term.Title(); title != m.title {
		fmt.Fprintf(out, "\x1b]2;%s\x1b\\", title)
		m.title = title
	}
	for _, text := range m.clipOut {
		fmt.Fprintf(out, "\x1b]52;c;%s\x1b\\", base64.StdEncoding.EncodeToString([]byte(text)))
	}
	m.clipOut = nil
	for _, primary := range s.clipForward {
		sel := "c"
		if primary {
			sel = "p"
		}
		fmt.Fprintf(out, "\x1b]52;%s;?\x1b\\", sel)
	}
	s.clipForward = nil

	x, y := term.Cursor()
	var cur bytes.Buffer
	shape := 0
	if c.Style != toVTCursor(s.opts.Cursor) || c.Blinking == s.opts.NoBlink {
		shape = map[vt.CursorStyle]int{
			vt.CursorBlock:     2,
			vt.CursorUnderline: 4,
			vt.CursorBar:       6,
		}[c.Style]
		if shape == 0 {
			shape = 2
		}
		if c.Blinking {
			shape--
		}
	}
	visible := "l"
	if c.Visible {
		visible = "h"
	}
	fmt.Fprintf(&cur, "\x1b[0m\x1b[%d;%dH\x1b[?25%s\x1b[%d q", y+1, x+1, visible, shape)
	if str := cur.String(); str != m.cursor || out.Len() > 0 {
		out.WriteString(str)
		m.cursor = str
	}
}

var shapeNames = []string{
	"default", "context-menu", "help", "pointer", "progress", "wait", "cell", "crosshair",
	"text", "vertical-text", "alias", "copy", "move", "no-drop", "not-allowed", "grab",
	"grabbing", "all-scroll", "col-resize", "row-resize", "n-resize", "e-resize", "s-resize",
	"w-resize", "ne-resize", "nw-resize", "se-resize", "sw-resize", "ew-resize", "ns-resize",
	"nesw-resize", "nwse-resize", "zoom-in", "zoom-out",
}
