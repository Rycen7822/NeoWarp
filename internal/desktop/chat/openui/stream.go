package openui

import (
	"slices"
	"strings"
	"sync"
)

// ParseBatch parses and evaluates a complete OpenUI Lang 1.0 program at once.
func ParseBatch(lib *LibrarySpec, source string) *Document {
	if lib == nil {
		lib = DefaultNeoWarpLibrary()
	}
	prepared := PrepareSource(source)
	chunks, _ := SplitStatements(prepared, true)

	stmts := make(map[string]*Statement, len(chunks))
	var order []string
	incomplete := false
	for _, ch := range chunks {
		closed, neededClose := ImplicitClose(ch)
		if neededClose {
			incomplete = true
		}
		st, ok := ParseStatement(closed)
		if !ok {
			continue
		}
		if _, exists := stmts[st.Name]; !exists {
			order = append(order, st.Name)
		}
		stmts[st.Name] = st
	}

	doc := evaluateParsedStatements(lib, stmts, order, incomplete, false, nil)
	if prepared != "" && len(stmts) == 0 {
		doc.Errors = append(doc.Errors, Diagnostic{
			Source:  "parser",
			Code:    "parse-failed",
			Message: "Response contained text but yielded no OpenUI statements",
		})
	}
	return doc
}

// StreamParser incrementally parses chunked OpenUI Lang 1.0 streams while
// guaranteeing that WriteChunk(...) + End() equals ParseBatch byte for byte.
type StreamParser struct {
	mu               sync.Mutex
	lib              *LibrarySpec
	raw              strings.Builder
	lastPrepared     string
	completedCount   int
	completedStmts   map[string]*Statement
	completedOrder   []string
	ended            bool
	snapshot         *Document
	cachedIncomplete bool
}

// NewStreamParser initializes an incremental OpenUI Lang 1.0 stream parser.
func NewStreamParser(lib *LibrarySpec) *StreamParser {
	if lib == nil {
		lib = DefaultNeoWarpLibrary()
	}
	return &StreamParser{
		lib:            lib,
		completedStmts: make(map[string]*Statement),
	}
}

// WriteChunk appends delta to the stream and incrementally updates the snapshot.
func (sp *StreamParser) WriteChunk(delta string) *Document {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.ended {
		sp.raw.Reset()
		sp.lastPrepared = ""
		sp.completedCount = 0
		clear(sp.completedStmts)
		sp.completedOrder = nil
		sp.ended = false
	}
	sp.raw.WriteString(delta)
	sp.snapshot = sp.recomputeLocked(false)
	return sp.snapshot
}

// End signals stream completion, finalizing any pending tail and running
// end-of-stream validations.
func (sp *StreamParser) End() *Document {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	sp.ended = true
	sp.snapshot = sp.recomputeLocked(true)
	return sp.snapshot
}

// Snapshot returns the most recently parsed *Document.
func (sp *StreamParser) Snapshot() *Document {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.snapshot == nil {
		sp.snapshot = evaluateParsedStatements(sp.lib, map[string]*Statement{}, nil, false, !sp.ended, nil)
	}
	return sp.snapshot
}

func (sp *StreamParser) recomputeLocked(eof bool) *Document {
	prepared := PrepareSource(sp.raw.String())
	if sp.lastPrepared != "" && !strings.HasPrefix(prepared, sp.lastPrepared) {
		sp.completedCount = 0
		clear(sp.completedStmts)
		sp.completedOrder = nil
	}
	sp.lastPrepared = prepared

	completed, pending := SplitStatements(prepared, eof)
	if len(completed) < sp.completedCount {
		sp.completedCount = 0
		clear(sp.completedStmts)
		sp.completedOrder = nil
	}

	incomplete := false
	for i := sp.completedCount; i < len(completed); i++ {
		closed, neededClose := ImplicitClose(completed[i])
		if neededClose {
			incomplete = true
		}
		st, ok := ParseStatement(closed)
		if !ok {
			continue
		}
		if _, exists := sp.completedStmts[st.Name]; !exists {
			sp.completedOrder = append(sp.completedOrder, st.Name)
		}
		sp.completedStmts[st.Name] = st
	}
	sp.completedCount = len(completed)
	if eof {
		for _, ch := range completed {
			if _, needed := ImplicitClose(ch); needed {
				incomplete = true
			}
		}
	}

	mergedStmts := make(map[string]*Statement, len(sp.completedStmts)+1)
	for k, v := range sp.completedStmts {
		mergedStmts[k] = v
	}
	mergedOrder := slices.Clone(sp.completedOrder)

	if pending != "" {
		closed, neededClose := ImplicitClose(pending)
		if neededClose {
			incomplete = true
		}
		if st, ok := ParseStatement(closed); ok {
			_, alreadyCompleted := sp.completedStmts[st.Name]
			if !(neededClose && alreadyCompleted) {
				if !alreadyCompleted {
					mergedOrder = append(mergedOrder, st.Name)
				}
				mergedStmts[st.Name] = st
			}
		}
	}

	doc := evaluateParsedStatements(sp.lib, mergedStmts, mergedOrder, incomplete, !eof, nil)
	if eof && prepared != "" && len(mergedStmts) == 0 {
		doc.Errors = append(doc.Errors, Diagnostic{
			Source:  "parser",
			Code:    "parse-failed",
			Message: "Response contained text but yielded no OpenUI statements",
		})
	}
	sp.cachedIncomplete = incomplete
	return doc
}
