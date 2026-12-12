package declarative

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
)

// Sentinel errors returned by the declarative view host, registry, and
// independent streaming channel.
var (
	// ErrRevisionConflict indicates an incoming ViewPatch had a baseRevision
	// that did not match the controller's current snapshot revision.
	ErrRevisionConflict = errors.New("declarative: baseRevision conflict")

	// ErrDraftConflict indicates an incoming ViewPatch attempted to overwrite
	// Go-owned uncommitted user input on a Form or Editor view.
	ErrDraftConflict = errors.New("declarative: local draft conflict")

	// ErrDuplicateChunk indicates a stream chunk had chunkSeq < nextSeq.
	ErrDuplicateChunk = errors.New("declarative: duplicate stream chunk")

	// ErrOutOfOrderChunk indicates a stream chunk had chunkSeq > nextSeq.
	ErrOutOfOrderChunk = errors.New("declarative: out-of-order stream chunk")

	// ErrRendererNotFound indicates no renderer is registered for a ViewKind.
	ErrRendererNotFound = errors.New("declarative: renderer not registered")

	// ErrViewFrozen indicates the view is frozen after a plugin timeout or crash
	// and cannot accept incremental patches or stream chunks until recovered.
	ErrViewFrozen = errors.New("declarative: view frozen in degraded snapshot")

	// ErrUnsupportedSpec indicates a view payload could not be decoded for its kind.
	ErrUnsupportedSpec = errors.New("declarative: unsupported or invalid view payload")
)

// RevisionConflictError is the structured optimistic-concurrency conflict error
// returned when patch.BaseRevision != currentRevision. It unwraps to both
// ErrRevisionConflict and viewsv1.ErrStaleRevision.
type RevisionConflictError struct {
	ViewID          string
	BaseRevision    uint64
	CurrentRevision uint64
	PatchRevision   uint64
}

func (e *RevisionConflictError) Error() string {
	return fmt.Sprintf(
		"%s: view %q baseRevision=%d != current=%d (patch revision=%d)",
		ErrRevisionConflict, e.ViewID, e.BaseRevision, e.CurrentRevision, e.PatchRevision,
	)
}

// Unwrap allows errors.Is matching against both ErrRevisionConflict and
// viewsv1.ErrStaleRevision.
func (e *RevisionConflictError) Unwrap() []error {
	return []error{ErrRevisionConflict, viewsv1.ErrStaleRevision}
}

// DraftConflictError is returned when an incoming plugin patch attempts to
// overwrite Go-owned dirty Form fields or an active Editor draft. The local
// draft remains untouched and the remote update is staged as pending.
type DraftConflictError struct {
	ViewID        string
	Kind          viewsv1.ViewKind
	DirtyFields   []string
	PatchRevision uint64
}

func (e *DraftConflictError) Error() string {
	if len(e.DirtyFields) > 0 {
		return fmt.Sprintf(
			"%s: view %q (%s) revision %d blocked by dirty local fields [%s]",
			ErrDraftConflict, e.ViewID, e.Kind, e.PatchRevision, strings.Join(e.DirtyFields, ", "),
		)
	}
	return fmt.Sprintf(
		"%s: view %q (%s) revision %d blocked by active local draft",
		ErrDraftConflict, e.ViewID, e.Kind, e.PatchRevision,
	)
}

// Unwrap allows errors.Is matching against both ErrDraftConflict and
// viewsv1.ErrDraftProtected.
func (e *DraftConflictError) Unwrap() []error {
	return []error{ErrDraftConflict, viewsv1.ErrDraftProtected}
}

// StreamOrderError describes a duplicate or out-of-order stream chunk.
type StreamOrderError struct {
	StreamID  string
	GotSeq    uint64
	WantSeq   uint64
	Duplicate bool
}

func (e *StreamOrderError) Error() string {
	if e.Duplicate {
		return fmt.Sprintf(
			"%s: stream %q got duplicate seq %d (next expected %d)",
			ErrDuplicateChunk, e.StreamID, e.GotSeq, e.WantSeq,
		)
	}
	return fmt.Sprintf(
		"%s: stream %q got seq %d, want %d",
		ErrOutOfOrderChunk, e.StreamID, e.GotSeq, e.WantSeq,
	)
}

// Unwrap allows errors.Is matching against ErrDuplicateChunk / ErrOutOfOrderChunk
// as well as viewsv1.ErrStreamOutOfOrder.
func (e *StreamOrderError) Unwrap() []error {
	if e.Duplicate {
		return []error{ErrDuplicateChunk, viewsv1.ErrStreamOutOfOrder}
	}
	return []error{ErrOutOfOrderChunk, viewsv1.ErrStreamOutOfOrder}
}
