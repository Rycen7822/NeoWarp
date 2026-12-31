package declarative

import (
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
)

type MarkdownSegmentKind uint8

const (
	SegmentMarkdown MarkdownSegmentKind = iota
	SegmentPlainDowngraded
)

type MarkdownSegment struct {
	Kind             MarkdownSegmentKind
	Text             string
	DowngradedReason string
	BlockIndex       int
}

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

// MarkdownStreamBuffer is an append-only chunk_seq stream (no baseRevision lock) that
// downgrades single blocks exceeding maxBlockBytes into bounded plain-text chunks.
type MarkdownStreamBuffer struct {
	mu            sync.RWMutex
	sigMu         sync.Mutex
	streamID      string
	streamKind    viewsv1.StreamKind
	cursor        *viewsv1.StreamCursor
	maxBlockBytes int

	markdownSig  *ui.Signal[string]
	doneSig      *ui.Signal[bool]
	versionSig   *ui.Signal[uint64]
	downgradeSig *ui.Signal[uint64]
	version      uint64
	downgradeVer uint64

	raw                  strings.Builder
	mdCommitted          strings.Builder
	tailMDSeg            strings.Builder
	tailMDSegActive      bool
	tailMDSegBlockIdx    int
	activeBlock          strings.Builder
	activeInFence        bool
	activeFenceChar      byte
	activeFenceLen       int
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

// NewMarkdownStreamBuffer creates a stream buffer; non-positive limits fall back to viewsv1 defaults.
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
		streamID:      streamID,
		streamKind:    kind,
		cursor:        cur,
		maxBlockBytes: maxBlockBytes,
		markdownSig:   ui.NewSignal(""),
		doneSig:       ui.NewSignal(false),
		versionSig:    ui.NewSignal[uint64](1),
		downgradeSig:  ui.NewSignal[uint64](0),
		version:       1,
	}, nil
}

// AppendChunk validates chunk_seq/EOF/byte budgets before appending; rejected chunks leave state unchanged.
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
	if chunk.StreamID == b.streamID && chunk.Kind == b.streamKind {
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

	prevDowngraded := b.downgradedCount
	prevActiveDown := b.activeDowngrade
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
	downChanged := b.downgradedCount != prevDowngraded || prevActiveDown || b.activeDowngrade
	var downVer uint64
	if downChanged {
		b.downgradeVer++
		downVer = b.downgradeVer
	}
	b.mu.Unlock()

	b.publishSignals(mdText, closed, ver, downChanged, downVer)
	return nil
}

func (b *MarkdownStreamBuffer) publishSignals(mdText string, closed bool, ver uint64, downChanged bool, downVer uint64) {
	b.sigMu.Lock()
	b.markdownSig.Set(mdText)
	b.doneSig.Set(closed)
	b.versionSig.Set(ver)
	if downChanged && b.downgradeSig != nil {
		b.downgradeSig.Set(downVer)
	}
	b.sigMu.Unlock()
}

func (b *MarkdownStreamBuffer) MarkdownSignal() *ui.Signal[string] {
	return b.markdownSig
}

func (b *MarkdownStreamBuffer) DoneSignal() *ui.Signal[bool] {
	return b.doneSig
}

func (b *MarkdownStreamBuffer) VersionSignal() *ui.Signal[uint64] {
	return b.versionSig
}

func (b *MarkdownStreamBuffer) DowngradeVersionSignal() *ui.Signal[uint64] {
	return b.downgradeSig
}

func (b *MarkdownStreamBuffer) RawText() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.raw.String()
}

func (b *MarkdownStreamBuffer) MarkdownText() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.liveMarkdownLocked()
}

func (b *MarkdownStreamBuffer) Segments() []MarkdownSegment {
	b.mu.RLock()
	defer b.mu.RUnlock()

	extra := 0
	if b.tailMDSegActive && b.tailMDSeg.Len() > 0 {
		extra++
	}
	out := make([]MarkdownSegment, len(b.segments), len(b.segments)+extra+1)
	copy(out, b.segments)
	if b.tailMDSegActive && b.tailMDSeg.Len() > 0 {
		out = append(out, MarkdownSegment{
			Kind:       SegmentMarkdown,
			Text:       b.tailMDSeg.String(),
			BlockIndex: b.tailMDSegBlockIdx,
		})
	}

	tailLen := b.activeBlock.Len() + b.pendingLine.Len()
	if tailLen > 0 {
		var tail string
		if b.pendingLine.Len() == 0 {
			tail = b.activeBlock.String()
		} else if b.activeBlock.Len() == 0 {
			tail = b.pendingLine.String()
		} else {
			tail = b.activeBlock.String() + b.pendingLine.String()
		}
		if b.activeDowngrade {
			out = appendPlainChunks(out, tail, b.maxBlockBytes, b.activeReason, b.nextBlockIdx)
		} else {
			out = appendMarkdownSegment(out, tail, b.nextBlockIdx)
		}
	}
	return out
}

func (b *MarkdownStreamBuffer) Downgraded() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.downgradedCount > 0
}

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
		kind := "paragraph"
		if b.activeInFence {
			kind = "code block"
		}
		b.activeReason = fmt.Sprintf(
			"oversize %s (>%d bytes) downgraded to plain bounded text",
			kind, b.maxBlockBytes,
		)
	}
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

func (b *MarkdownStreamBuffer) flushTailMarkdownSegmentLocked() {
	if !b.tailMDSegActive || b.tailMDSeg.Len() == 0 {
		b.tailMDSegActive = false
		return
	}
	b.segments = append(b.segments, MarkdownSegment{
		Kind:       SegmentMarkdown,
		Text:       b.tailMDSeg.String(),
		BlockIndex: b.tailMDSegBlockIdx,
	})
	b.tailMDSeg.Reset()
	b.tailMDSegActive = false
}

func (b *MarkdownStreamBuffer) drainDowngradedLocked(s string, flushAll bool) string {
	b.flushTailMarkdownSegmentLocked()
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
	if b.activeBlock.Len() == 0 {
		if b.activeDowngrade {
			b.activeDowngrade = false
			b.activeReason = ""
			b.nextBlockIdx++
		}
		return
	}
	text := b.activeBlock.String()
	b.activeBlock.Reset()
	if b.activeDowngrade {
		b.drainDowngradedLocked(text, true)
		b.activeDowngrade = false
		b.activeReason = ""
		b.nextBlockIdx++
		return
	}
	b.mdCommitted.WriteString(text)
	if !b.tailMDSegActive {
		b.tailMDSegActive = true
		b.tailMDSegBlockIdx = b.nextBlockIdx
	}
	b.tailMDSeg.WriteString(text)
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
	b.flushTailMarkdownSegmentLocked()
	b.activeInFence = false
	b.activeFenceChar = 0
	b.activeFenceLen = 0
	b.pendingLineContinued = false
}

// DowngradeOversizeMarkdown splits static Markdown, downgrading blocks > maxBlockBytes to plain chunks.
func DowngradeOversizeMarkdown(src string, maxBlockBytes int) []MarkdownSegment {
	if src == "" {
		return nil
	}
	if maxBlockBytes <= 0 {
		maxBlockBytes = viewsv1.DefaultMaxParagraph
	}
	if len(src) <= maxBlockBytes {
		return []MarkdownSegment{{
			Kind:       SegmentMarkdown,
			Text:       src,
			BlockIndex: 0,
		}}
	}
	buf := &MarkdownStreamBuffer{
		maxBlockBytes: maxBlockBytes,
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
