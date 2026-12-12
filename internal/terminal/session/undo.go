package session

import (
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/terminal"
)

// DefaultMaxUndo bounds the undo-close stack to the 20 most recently closed tabs.
const DefaultMaxUndo = 20

// UndoCloseStack stores a bounded LIFO history of closed tabs so users can
// reopen recently closed tabs in their prior host and working directory.
type UndoCloseStack struct {
	mu      sync.Mutex
	maxSize int
	items   []terminal.ClosedTabRecord
}

// NewUndoCloseStack returns a bounded UndoCloseStack (defaults to DefaultMaxUndo = 20).
func NewUndoCloseStack(maxSize int) *UndoCloseStack {
	if maxSize <= 0 {
		maxSize = DefaultMaxUndo
	}
	return &UndoCloseStack{
		maxSize: maxSize,
		items:   make([]terminal.ClosedTabRecord, 0, maxSize),
	}
}

// Push records a closed tab on top of the stack. When capacity is reached, the
// oldest entry is dropped so memory stays strictly bounded.
func (s *UndoCloseStack) Push(rec terminal.ClosedTabRecord) {
	cloned := cloneClosedTabRecord(rec)
	s.mu.Lock()
	if len(s.items) >= s.maxSize {
		copy(s.items, s.items[1:])
		s.items[len(s.items)-1] = cloned
	} else {
		s.items = append(s.items, cloned)
	}
	s.mu.Unlock()
}

// Pop removes and returns the most recently closed tab record.
func (s *UndoCloseStack) Pop() (terminal.ClosedTabRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		return terminal.ClosedTabRecord{}, false
	}
	idx := len(s.items) - 1
	rec := s.items[idx]
	s.items[idx] = terminal.ClosedTabRecord{}
	s.items = s.items[:idx]
	return cloneClosedTabRecord(rec), true
}

// Peek returns the most recently closed tab record without removing it.
func (s *UndoCloseStack) Peek() (terminal.ClosedTabRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		return terminal.ClosedTabRecord{}, false
	}
	return cloneClosedTabRecord(s.items[len(s.items)-1]), true
}

// Len returns the number of closed tabs currently stored.
func (s *UndoCloseStack) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

// Cap returns the configured maximum stack capacity.
func (s *UndoCloseStack) Cap() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxSize
}

// SetMaxSize updates the bounded stack capacity, dropping oldest excess entries.
func (s *UndoCloseStack) SetMaxSize(maxSize int) {
	if maxSize <= 0 {
		maxSize = DefaultMaxUndo
	}
	s.mu.Lock()
	s.maxSize = maxSize
	if len(s.items) > maxSize {
		excess := len(s.items) - maxSize
		copy(s.items, s.items[excess:])
		for i := len(s.items) - excess; i < len(s.items); i++ {
			s.items[i] = terminal.ClosedTabRecord{}
		}
		s.items = s.items[:maxSize]
	}
	s.mu.Unlock()
}

// Clear empties all stored undo-close records.
func (s *UndoCloseStack) Clear() {
	s.mu.Lock()
	clear(s.items)
	s.items = s.items[:0]
	s.mu.Unlock()
}

// Records returns a snapshot of all records ordered oldest to newest.
func (s *UndoCloseStack) Records() []terminal.ClosedTabRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]terminal.ClosedTabRecord, len(s.items))
	for i, rec := range s.items {
		out[i] = cloneClosedTabRecord(rec)
	}
	return out
}

func cloneClosedTabRecord(rec terminal.ClosedTabRecord) terminal.ClosedTabRecord {
	rec.Spec = cloneLaunchSpec(rec.Spec)
	return rec
}

func cloneLaunchSpec(spec terminal.SessionLaunchSpec) terminal.SessionLaunchSpec {
	if len(spec.Command) > 0 {
		spec.Command = append([]string(nil), spec.Command...)
	}
	if len(spec.Env) > 0 {
		spec.Env = append([]string(nil), spec.Env...)
	}
	if spec.SSH != nil {
		sshCopy := *spec.SSH
		if len(spec.SSH.ExtraArgs) > 0 {
			sshCopy.ExtraArgs = append([]string(nil), spec.SSH.ExtraArgs...)
		}
		spec.SSH = &sshCopy
	}
	return spec
}
