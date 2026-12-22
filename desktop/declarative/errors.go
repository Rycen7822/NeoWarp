package declarative

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
)

var (
	ErrRevisionConflict = errors.New("declarative: baseRevision conflict")
	ErrDraftConflict    = errors.New("declarative: local draft conflict")
	ErrDuplicateChunk   = errors.New("declarative: duplicate stream chunk")
	ErrOutOfOrderChunk  = errors.New("declarative: out-of-order stream chunk")
	ErrRendererNotFound = errors.New("declarative: renderer not registered")
	ErrViewFrozen       = errors.New("declarative: view frozen in degraded snapshot")
	ErrUnsupportedSpec  = errors.New("declarative: unsupported or invalid view payload")
)

// RevisionConflictError reports a baseRevision mismatch; unwraps to ErrRevisionConflict and viewsv1.ErrStaleRevision.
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

func (e *RevisionConflictError) Unwrap() []error {
	return []error{ErrRevisionConflict, viewsv1.ErrStaleRevision}
}

// DraftConflictError reports a remote patch blocked by dirty local drafts; unwraps to ErrDraftConflict and viewsv1.ErrDraftProtected.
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

func (e *DraftConflictError) Unwrap() []error {
	return []error{ErrDraftConflict, viewsv1.ErrDraftProtected}
}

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

func (e *StreamOrderError) Unwrap() []error {
	if e.Duplicate {
		return []error{ErrDuplicateChunk, viewsv1.ErrStreamOutOfOrder}
	}
	return []error{ErrOutOfOrderChunk, viewsv1.ErrStreamOutOfOrder}
}
