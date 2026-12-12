package declarative

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

// MarkdownSegmentKind distinguishes normal Markdown blocks rendered through
// MyGo's markdown.View/markdown.Stream from oversize single blocks downgraded
// to bounded plain text chunks for 60Hz responsiveness (ADE §5.3 rule 2).
type MarkdownSegmentKind uint8

const (
	// SegmentMarkdown renders through native MyGo markdown.View / markdown.Stream.
	SegmentMarkdown MarkdownSegmentKind = iota
	// SegmentPlainDowngraded renders as a lightweight bounded plain text chunk
	// because a single paragraph or fenced code block exceeded MaxParagraphBytes.
	SegmentPlainDowngraded
)

// MarkdownSegment is one bounded display unit produced by the Markdown stream
// or static downgrade pass.
type MarkdownSegment struct {
	Kind             MarkdownSegmentKind
	Text             string
	DowngradedReason string
	BlockIndex       int
}

// StreamMetrics summarizes the runtime state of an append-only stream buffer.
type StreamMetrics struct {
	StreamID        string
	Kind            viewsv1.StreamKind
	NextSeq         uint64
	BytesUsed       int
	MaxBlockBytes   int
	Closed          bool
	DuplicateCount  int
	OutOfOrderCount int
	DowngradedCount int
}

// MarkdownStreamBuffer manages an independent append-only streaming channel
// keyed by monotonic chunk_seq (no baseRevision lock). It drives MyGo's
// markdown.Stream via reactive signals while downgrading any single oversize
// paragraph or fenced code block (> maxBlockBytes) to plain bounded text chunks.
type MarkdownStreamBuffer struct {
	mu            sync.RWMutex
	sigMu         sync.Mutex
	streamID      string
	streamKind    viewsv1.StreamKind
	cursor        *viewsv1.StreamCursor
	maxBlockBytes int

	// Reactive signals for direct markdown.Stream(buf.MarkdownSignal(), buf.DoneSignal(), opts) binding.
	markdownSig *ui.Signal[string]
	doneSig     *ui.Signal[bool]
	versionSig  *ui.Signal[uint64]
	version     uint64

	// Append-only text and block-splitting state.
	raw                  strings.Builder
	mdCommitted          strings.Builder
	activeBlock          strings.Builder
	activeInFence        bool
	activeFenceChar      byte
	activeFenceLen       int
	activeLineStart      bool
	activeDowngrade      bool
	activeReason         string
	nextBlockIdx         int
	pendingLine          strings.Builder
	pendingLineContinued bool

	segments        []MarkdownSegment
	duplicateCount  int
	outOfOrderCount int
	downgradedCount int
}

// NewMarkdownStreamBuffer creates an append-only streaming buffer bound to
// streamID. Non-positive maxBytes and maxBlockBytes default to
// viewsv1.DefaultStreamMaxBytes and viewsv1.DefaultMaxParagraph respectively.
func NewMarkdownStreamBuffer(
	streamID string,
	kind viewsv1.StreamKind,
	maxBytes int,
	maxBlockBytes int,
) (*MarkdownStreamBuffer, error) {
	if kind == "" {
		kind = viewsv1.StreamKindMarkdown
	}
	cur, err := viewsv1.NewStreamCursor(streamID, kind, maxBytes)
	if err != nil {
		return nil, err
	}
	if maxBlockBytes <= 0 {
		maxBlockBytes = viewsv1.DefaultMaxParagraph
	}
	return &MarkdownStreamBuffer{
		streamID:        streamID,
		streamKind:      kind,
		cursor:          cur,
		maxBlockBytes:   maxBlockBytes,
		markdownSig:     ui.NewSignal(""),
		doneSig:         ui.NewSignal(false),
		versionSig:      ui.NewSignal[uint64](1),
		version:         1,
		activeLineStart: true,
	}, nil
}

// AppendChunk validates chunk against monotonic chunk_seq, duplicate/out-of-order
// rules, EOF, and cumulative byte budgets before appending incrementally.
// Rejected chunks leave all buffer and signal state completely unchanged.
func (b *MarkdownStreamBuffer) AppendChunk(chunk viewsv1.StreamChunk) error {
	b.mu.Lock()
	if err := chunk.Validate(); err != nil {
		b.mu.Unlock()
		return err
	}
	if b.cursor.Closed() {
		err := b.cursor.Accept(chunk)
		b.mu.Unlock()
		return err
	}
	wantSeq := b.cursor.NextSeq()
	if chunk.StreamID == b.streamIDLocked() && chunk.Kind == b.kindLocked() {
		if chunk.ChunkSeq < wantSeq {
			b.duplicateCount++
			b.mu.Unlock()
			return &StreamOrderError{
				StreamID:  chunk.StreamID,
				GotSeq:    chunk.ChunkSeq,
				WantSeq:   wantSeq,
				Duplicate: true,
			}
		}
		if chunk.ChunkSeq > wantSeq {
			b.outOfOrderCount++
			b.mu.Unlock()
			return &StreamOrderError{
				StreamID:  chunk.StreamID,
				GotSeq:    chunk.ChunkSeq,
				WantSeq:   wantSeq,
				Duplicate: false,
			}
		}
	}
	if err := b.cursor.Accept(chunk); err != nil {
		b.mu.Unlock()
		return err
	}

	if chunk.Data != "" {
		b.raw.WriteString(chunk.Data)
		b.ingestLocked(chunk.Data)
	}
	if chunk.EOF {
		b.finalizeActiveLocked()
	}

	mdText := b.liveMarkdownLocked()
	closed := b.cursor.Closed()
	b.version++
	ver := b.version
	b.mu.Unlock()

	b.publishSignals(mdText, closed, ver)
	return nil
}

func (b *MarkdownStreamBuffer) publishSignals(mdText string, closed bool, ver uint64) {
	b.sigMu.Lock()
	b.markdownSig.Set(mdText)
	b.doneSig.Set(closed)
	b.versionSig.Set(ver)
	b.sigMu.Unlock()
}

func (b *MarkdownStreamBuffer) streamIDLocked() string {
	// StreamCursor doesn't expose StreamID getter, derive safely via probe?
	// Store streamID on buffer directly or read from cached field.
	return b.streamID
}

func (b *MarkdownStreamBuffer) kindLocked() viewsv1.StreamKind {
	return b.streamKind
}

// MarkdownSignal returns the markdown.Stream-compatible reactive text signal
// containing all non-downgraded Markdown content.
func (b *MarkdownStreamBuffer) MarkdownSignal() *ui.Signal[string] {
	return b.markdownSig
}

// DoneSignal returns the markdown.Stream-compatible reactive EOF signal.
func (b *MarkdownStreamBuffer) DoneSignal() *ui.Signal[bool] {
	return b.doneSig
}

// VersionSignal bumps on every accepted chunk so callers can react to
// downgraded plain-text segments without polling.
func (b *MarkdownStreamBuffer) VersionSignal() *ui.Signal[uint64] {
	return b.versionSig
}

// RawText returns the full raw accepted stream bytes in arrival order.
func (b *MarkdownStreamBuffer) RawText() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.raw.String()
}

// MarkdownText returns the current Markdown-safe text fed to markdown.Stream.
func (b *MarkdownStreamBuffer) MarkdownText() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.liveMarkdownLocked()
}

// Segments returns a snapshot of all display segments (normal Markdown blocks
// and any oversize single blocks downgraded to bounded plain text chunks).
func (b *MarkdownStreamBuffer) Segments() []MarkdownSegment {
	b.mu.RLock()
	defer b.mu.RUnlock()

	out := make([]MarkdownSegment, len(b.segments))
	copy(out, b.segments)

	// Append the currently streaming block tail if non-empty.
	tail := b.activeBlock.String() + b.pendingLine.String()
	if tail != "" {
		if b.activeDowngrade {
			out = appendPlainChunks(out, tail, b.maxBlockBytes, b.activeReason, b.nextBlockIdx)
		} else {
			out = appendMarkdownSegment(out, tail, b.nextBlockIdx)
		}
	}
	return out
}

// Downgraded reports whether at least one oversize block has been downgraded.
func (b *MarkdownStreamBuffer) Downgraded() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.downgradedCount > 0
}

// Metrics returns a snapshot of stream ordering, budget, and downgrade counters.
func (b *MarkdownStreamBuffer) Metrics() StreamMetrics {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return StreamMetrics{
		StreamID:        b.streamID,
		Kind:            b.streamKind,
		NextSeq:         b.cursor.NextSeq(),
		BytesUsed:       b.cursor.BytesUsed(),
		MaxBlockBytes:   b.maxBlockBytes,
		Closed:          b.cursor.Closed(),
		DuplicateCount:  b.duplicateCount,
		OutOfOrderCount: b.outOfOrderCount,
		DowngradedCount: b.downgradedCount,
	}
}

func (b *MarkdownStreamBuffer) liveMarkdownLocked() string {
	if b.activeDowngrade {
		return b.mdCommitted.String()
	}
	if b.activeBlock.Len() == 0 && b.pendingLine.Len() == 0 {
		return b.mdCommitted.String()
	}
	var sb strings.Builder
	sb.Grow(b.mdCommitted.Len() + b.activeBlock.Len() + b.pendingLine.Len())
	sb.WriteString(b.mdCommitted.String())
	sb.WriteString(b.activeBlock.String())
	sb.WriteString(b.pendingLine.String())
	return sb.String()
}

func (b *MarkdownStreamBuffer) ingestLocked(data string) {
	for len(data) > 0 {
		nl := strings.IndexByte(data, '\n')
		if nl < 0 {
			b.pendingLine.WriteString(data)
			b.checkActiveOversizeLocked()
			return
		}
		b.pendingLine.WriteString(data[:nl+1])
		line := b.pendingLine.String()
		continued := b.pendingLineContinued
		b.pendingLine.Reset()
		b.pendingLineContinued = false
		b.processCompleteLineLocked(line, continued)
		data = data[nl+1:]
	}
}

func (b *MarkdownStreamBuffer) processCompleteLineLocked(line string, continued bool) {
	if continued {
		b.activeBlock.WriteString(line)
		b.checkActiveOversizeLocked()
		return
	}
	trimmed := strings.TrimRight(line, "\r\n")
	if b.activeInFence {
		b.activeBlock.WriteString(line)
		b.checkActiveOversizeLocked()
		if isFenceClose(trimmed, b.activeFenceChar, b.activeFenceLen) {
			b.activeInFence = false
			b.activeFenceChar = 0
			b.activeFenceLen = 0
			b.flushActiveBlockLocked()
		}
		return
	}

	if fc, fl, ok := parseFenceOpen(trimmed); ok {
		// Finish any preceding paragraph before opening a fenced code block.
		if b.activeBlock.Len() > 0 {
			b.flushActiveBlockLocked()
		}
		b.activeInFence = true
		b.activeFenceChar = fc
		b.activeFenceLen = fl
		b.activeBlock.WriteString(line)
		b.checkActiveOversizeLocked()
		return
	}

	if strings.TrimSpace(trimmed) == "" {
		b.activeBlock.WriteString(line)
		b.flushActiveBlockLocked()
		return
	}

	b.activeBlock.WriteString(line)
	b.checkActiveOversizeLocked()
}

func (b *MarkdownStreamBuffer) checkActiveOversizeLocked() {
	total := b.activeBlock.Len() + b.pendingLine.Len()
	if total <= b.maxBlockBytes {
		return
	}
	if !b.activeDowngrade {
		b.activeDowngrade = true
		b.downgradedCount++
		if b.activeInFence {
			b.activeReason = fmt.Sprintf(
				"oversize code block (>%d bytes) downgraded to plain bounded text",
				b.maxBlockBytes,
			)
		} else {
			b.activeReason = fmt.Sprintf(
				"oversize paragraph (>%d bytes) downgraded to plain bounded text",
				b.maxBlockBytes,
			)
		}
	}
	// Drain full bounded chunks in strict arrival order (activeBlock always
	// precedes pendingLine) without discarding sub-chunk remainders.
	if b.activeBlock.Len() > 0 {
		if b.activeBlock.Len() >= b.maxBlockBytes {
			rem := b.drainDowngradedLocked(b.activeBlock.String(), false)
			b.activeBlock.Reset()
			b.activeBlock.WriteString(rem)
		}
		if b.pendingLine.Len() >= b.maxBlockBytes && b.activeBlock.Len() > 0 {
			b.drainDowngradedLocked(b.activeBlock.String(), true)
			b.activeBlock.Reset()
		}
	}
	if b.pendingLine.Len() >= b.maxBlockBytes {
		rem := b.drainDowngradedLocked(b.pendingLine.String(), false)
		b.pendingLine.Reset()
		b.pendingLine.WriteString(rem)
		b.pendingLineContinued = true
	}
}

func (b *MarkdownStreamBuffer) drainDowngradedLocked(s string, flushAll bool) string {
	for len(s) >= b.maxBlockBytes {
		cut := utf8SafeCut(s, b.maxBlockBytes)
		if cut <= 0 {
			break
		}
		b.segments = append(b.segments, MarkdownSegment{
			Kind:             SegmentPlainDowngraded,
			Text:             s[:cut],
			DowngradedReason: b.activeReason,
			BlockIndex:       b.nextBlockIdx,
		})
		s = s[cut:]
	}
	if flushAll && len(s) > 0 {
		b.segments = append(b.segments, MarkdownSegment{
			Kind:             SegmentPlainDowngraded,
			Text:             s,
			DowngradedReason: b.activeReason,
			BlockIndex:       b.nextBlockIdx,
		})
		return ""
	}
	return s
}

func (b *MarkdownStreamBuffer) flushActiveBlockLocked() {
	text := b.activeBlock.String()
	b.activeBlock.Reset()
	if text == "" {
		if b.activeDowngrade {
			b.activeDowngrade = false
			b.activeReason = ""
			b.nextBlockIdx++
		}
		return
	}
	if b.activeDowngrade {
		b.drainDowngradedLocked(text, true)
		b.activeDowngrade = false
		b.activeReason = ""
		b.nextBlockIdx++
		return
	}
	b.mdCommitted.WriteString(text)
	b.segments = appendMarkdownSegment(b.segments, text, b.nextBlockIdx)
	b.nextBlockIdx++
}

func (b *MarkdownStreamBuffer) finalizeActiveLocked() {
	if b.pendingLine.Len() > 0 {
		b.activeBlock.WriteString(b.pendingLine.String())
		b.pendingLine.Reset()
		b.pendingLineContinued = false
		b.checkActiveOversizeLocked()
	}
	b.flushActiveBlockLocked()
	b.activeInFence = false
	b.activeFenceChar = 0
	b.activeFenceLen = 0
	b.pendingLineContinued = false
}

// DowngradeOversizeMarkdown splits a static Markdown string into display
// segments, downgrading any single paragraph or fenced code block exceeding
// maxBlockBytes into bounded SegmentPlainDowngraded chunks.
func DowngradeOversizeMarkdown(src string, maxBlockBytes int) []MarkdownSegment {
	if src == "" {
		return nil
	}
	if maxBlockBytes <= 0 {
		maxBlockBytes = viewsv1.DefaultMaxParagraph
	}
	buf := &MarkdownStreamBuffer{
		maxBlockBytes:   maxBlockBytes,
		activeLineStart: true,
	}
	buf.ingestLocked(src)
	buf.finalizeActiveLocked()
	return buf.segments
}

func appendMarkdownSegment(segs []MarkdownSegment, text string, blockIdx int) []MarkdownSegment {
	if text == "" {
		return segs
	}
	if n := len(segs); n > 0 && segs[n-1].Kind == SegmentMarkdown {
		segs[n-1].Text += text
		return segs
	}
	return append(segs, MarkdownSegment{
		Kind:       SegmentMarkdown,
		Text:       text,
		BlockIndex: blockIdx,
	})
}

func appendPlainChunks(
	segs []MarkdownSegment,
	text string,
	maxBytes int,
	reason string,
	blockIdx int,
) []MarkdownSegment {
	if maxBytes <= 0 {
		maxBytes = viewsv1.DefaultMaxParagraph
	}
	for len(text) > 0 {
		cut := len(text)
		if cut > maxBytes {
			cut = utf8SafeCut(text, maxBytes)
		}
		segs = append(segs, MarkdownSegment{
			Kind:             SegmentPlainDowngraded,
			Text:             text[:cut],
			DowngradedReason: reason,
			BlockIndex:       blockIdx,
		})
		text = text[cut:]
	}
	return segs
}

func utf8SafeCut(s string, limit int) int {
	if limit >= len(s) {
		return len(s)
	}
	if limit <= 0 {
		return 0
	}
	// Back off at most 3 bytes if limit falls inside a multi-byte UTF-8 rune.
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if cut == 0 {
		_, size := utf8.DecodeRuneInString(s)
		return size
	}
	return cut
}

func parseFenceOpen(trimmed string) (char byte, count int, ok bool) {
	s := strings.TrimLeft(trimmed, " ")
	if len(s) < 3 {
		return 0, 0, false
	}
	ch := s[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// CommonMark: backtick info strings cannot contain backticks.
	if ch == '`' && strings.IndexByte(s[n:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

func isFenceClose(trimmed string, char byte, minLen int) bool {
	s := strings.TrimLeft(trimmed, " ")
	if len(s) < minLen {
		return false
	}
	n := 0
	for n < len(s) && s[n] == char {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.TrimSpace(s[n:]) == ""
}
