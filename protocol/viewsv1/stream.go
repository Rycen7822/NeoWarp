package viewsv1

import (
	"errors"
	"fmt"
	"strings"
)

// Bounded defaults for independent append-only stream channels (ADE §5.3 rule 2).
const (
	DefaultStreamMaxBytes = 8 << 20   // 8 MiB per stream
	MaxStreamChunkBytes   = 256 << 10 // 256 KiB per chunk
)

// Stream validation sentinel errors.
var (
	ErrInvalidStreamChunk   = errors.New("viewsv1: invalid stream chunk")
	ErrStreamOutOfOrder     = errors.New("viewsv1: stream chunk sequence out of order")
	ErrStreamClosed         = errors.New("viewsv1: stream already reached EOF")
	ErrStreamBudgetExceeded = errors.New("viewsv1: stream byte budget exceeded")
)

// StreamKind identifies the append-only stream target.
type StreamKind string

const (
	StreamKindMarkdown StreamKind = "markdown"
	StreamKindLog      StreamKind = "log"
)

// Valid reports whether k is a supported stream kind.
func (k StreamKind) Valid() bool {
	return k == StreamKindMarkdown || k == StreamKindLog
}

// StreamChunk is an append-only incremental update for Agent Markdown replies
// or live execution logs. By design it carries NO BaseRevision field and never
// goes through optimistic ViewPatch replacement (ADE §5.3 rule 2).
type StreamChunk struct {
	APIVersion string     `json:"apiVersion,omitempty"`
	StreamID   string     `json:"streamId"`
	ChunkSeq   uint64     `json:"chunkSeq"`
	Kind       StreamKind `json:"kind"`
	Data       string     `json:"data"`
	EOF        bool       `json:"eof,omitempty"`
}

// Validate checks per-chunk structural invariants.
func (c StreamChunk) Validate() error {
	if c.APIVersion != "" && c.APIVersion != APIVersion {
		return fmt.Errorf("%w: apiVersion=%q, want %q", ErrInvalidStreamChunk, c.APIVersion, APIVersion)
	}
	if strings.TrimSpace(c.StreamID) == "" {
		return fmt.Errorf("%w: streamId is required", ErrInvalidStreamChunk)
	}
	if !c.Kind.Valid() {
		return fmt.Errorf("%w: invalid stream kind %q", ErrInvalidStreamChunk, c.Kind)
	}
	if len(c.Data) > MaxStreamChunkBytes {
		return fmt.Errorf("%w: chunk size %d exceeds %d",
			ErrStreamBudgetExceeded, len(c.Data), MaxStreamChunkBytes)
	}
	return nil
}

// StreamCursor validates monotonic ChunkSeq (starting at 0, stepping by 1)
// and enforces a cumulative byte budget on one append-only stream. Rejected
// chunks leave cursor state unchanged.
type StreamCursor struct {
	streamID  string
	kind      StreamKind
	maxBytes  int
	nextSeq   uint64
	bytesUsed int
	closed    bool
}

// NewStreamCursor constructs a bounded cursor for streamID. A non-positive
// maxBytes falls back to DefaultStreamMaxBytes.
func NewStreamCursor(streamID string, kind StreamKind, maxBytes int) (*StreamCursor, error) {
	if strings.TrimSpace(streamID) == "" {
		return nil, fmt.Errorf("%w: streamId is required", ErrInvalidStreamChunk)
	}
	if !kind.Valid() {
		return nil, fmt.Errorf("%w: invalid stream kind %q", ErrInvalidStreamChunk, kind)
	}
	if maxBytes <= 0 {
		maxBytes = DefaultStreamMaxBytes
	}
	return &StreamCursor{
		streamID: streamID,
		kind:     kind,
		maxBytes: maxBytes,
	}, nil
}

// Accept validates chunk against monotonic sequence, EOF, and byte budget
// rules, then advances the cursor.
func (s *StreamCursor) Accept(chunk StreamChunk) error {
	if err := chunk.Validate(); err != nil {
		return err
	}
	if chunk.StreamID != s.streamID {
		return fmt.Errorf("%w: streamId %q != %q", ErrInvalidStreamChunk, chunk.StreamID, s.streamID)
	}
	if chunk.Kind != s.kind {
		return fmt.Errorf("%w: kind %q != %q", ErrInvalidStreamChunk, chunk.Kind, s.kind)
	}
	if s.closed {
		return fmt.Errorf("%w: stream %q closed before seq %d", ErrStreamClosed, s.streamID, chunk.ChunkSeq)
	}
	if chunk.ChunkSeq != s.nextSeq {
		return fmt.Errorf("%w: got seq %d, want %d", ErrStreamOutOfOrder, chunk.ChunkSeq, s.nextSeq)
	}
	if s.bytesUsed+len(chunk.Data) > s.maxBytes {
		return fmt.Errorf("%w: %d + %d > %d",
			ErrStreamBudgetExceeded, s.bytesUsed, len(chunk.Data), s.maxBytes)
	}
	s.bytesUsed += len(chunk.Data)
	s.nextSeq++
	if chunk.EOF {
		s.closed = true
	}
	return nil
}

// NextSeq returns the next expected monotonic chunk sequence number.
func (s *StreamCursor) NextSeq() uint64 { return s.nextSeq }

// BytesUsed returns cumulative accepted payload bytes.
func (s *StreamCursor) BytesUsed() int { return s.bytesUsed }

// Closed reports whether an EOF chunk has been accepted.
func (s *StreamCursor) Closed() bool { return s.closed }
