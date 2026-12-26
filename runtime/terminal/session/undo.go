package session

import (
	"sync"

	"github.com/Rycen7822/NeoWarp/runtime/terminal"
)

const DefaultMaxUndo = 20

type undoEntry struct {
	rec           terminal.ClosedTabRecord
	explicitTitle bool
}

// UndoCloseStack stores a bounded LIFO history of closed tabs.
type UndoCloseStack struct {
	mu      sync.Mutex
	maxSize int
	items   []undoEntry
}

func NewUndoCloseStack(maxSize int) *UndoCloseStack {
	if maxSize <= 0 {
		maxSize = DefaultMaxUndo
	}
	return &UndoCloseStack{
		maxSize: maxSize,
		items:   make([]undoEntry, 0, maxSize),
	}
}

// Push adds rec on top, dropping the oldest entry when at capacity.
func (s *UndoCloseStack) Push(rec terminal.ClosedTabRecord) {
	s.pushWithExplicit(rec, false)
}

func (s *UndoCloseStack) pushWithExplicit(rec terminal.ClosedTabRecord, explicitTitle bool) {
	entry := undoEntry{
		rec:           cloneClosedTabRecord(rec),
		explicitTitle: explicitTitle,
	}
	s.mu.Lock()
	if len(s.items) >= s.maxSize {
		copy(s.items, s.items[1:])
		s.items[len(s.items)-1] = entry
	} else {
		s.items = append(s.items, entry)
	}
	s.mu.Unlock()
}

func (s *UndoCloseStack) Pop() (terminal.ClosedTabRecord, bool) {
	rec, _, ok := s.popWithExplicit()
	return rec, ok
}

func (s *UndoCloseStack) popWithExplicit() (terminal.ClosedTabRecord, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		return terminal.ClosedTabRecord{}, false, false
	}
	idx := len(s.items) - 1
	entry := s.items[idx]
	s.items[idx] = undoEntry{}
	s.items = s.items[:idx]
	return cloneClosedTabRecord(entry.rec), entry.explicitTitle, true
}

func (s *UndoCloseStack) Peek() (terminal.ClosedTabRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.items) == 0 {
		return terminal.ClosedTabRecord{}, false
	}
	return cloneClosedTabRecord(s.items[len(s.items)-1].rec), true
}

func (s *UndoCloseStack) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items)
}

func (s *UndoCloseStack) Cap() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxSize
}

// SetMaxSize updates capacity, dropping oldest excess entries.
func (s *UndoCloseStack) SetMaxSize(maxSize int) {
	if maxSize <= 0 {
		maxSize = DefaultMaxUndo
	}
	s.mu.Lock()
	s.maxSize = maxSize
	if len(s.items) > maxSize {
		excess := len(s.items) - maxSize
		copy(s.items, s.items[excess:])
		clear(s.items[maxSize:])
		s.items = s.items[:maxSize]
	}
	s.mu.Unlock()
}

func (s *UndoCloseStack) Clear() {
	s.mu.Lock()
	clear(s.items)
	s.items = s.items[:0]
	s.mu.Unlock()
}

// Records returns a cloned snapshot ordered oldest to newest.
func (s *UndoCloseStack) Records() []terminal.ClosedTabRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]terminal.ClosedTabRecord, len(s.items))
	for i, entry := range s.items {
		out[i] = cloneClosedTabRecord(entry.rec)
	}
	return out
}

func cloneClosedTabRecord(rec terminal.ClosedTabRecord) terminal.ClosedTabRecord {
	rec.Spec = rec.Spec.Clone()
	return rec
}
