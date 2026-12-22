package openui

import (
	"maps"
	"slices"
	"strings"
	"sync"
)

func appendParsedChunk(stmts map[string]*Statement, order *[]string, chunk string) bool {
	closed, neededClose := ImplicitClose(chunk)
	st, ok := ParseStatement(closed)
	if !ok {
		return neededClose
	}
	if _, exists := stmts[st.Name]; !exists {
		*order = append(*order, st.Name)
	}
	stmts[st.Name] = st
	return neededClose
}

func appendParseFailedIfEmpty(doc *Document, prepared string, stmtCount int) {
	if prepared != "" && stmtCount == 0 {
		doc.Errors = append(doc.Errors, Diagnostic{
			Source:  "parser",
			Code:    "parse-failed",
			Message: "Response contained text but yielded no OpenUI statements",
		})
	}
}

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
		if appendParsedChunk(stmts, &order, ch) {
			incomplete = true
		}
	}

	doc := evaluateParsedStatements(lib, stmts, order, incomplete, false, nil)
	appendParseFailedIfEmpty(doc, prepared, len(stmts))
	return doc
}

// StreamParser incrementally parses chunked OpenUI Lang 1.0 streams while
// guaranteeing that WriteChunk(...) + End() equals ParseBatch byte for byte.
type StreamParser struct {
	mu                  sync.Mutex
	lib                 *LibrarySpec
	raw                 strings.Builder
	lastPrepared        string
	completedEnd        int
	completedStmts      map[string]*Statement
	completedOrder      []string
	completedIncomplete bool
	lastPendingValid    bool
	ended               bool
	snapshot            *Document
}

func NewStreamParser(lib *LibrarySpec) *StreamParser {
	if lib == nil {
		lib = DefaultNeoWarpLibrary()
	}
	return &StreamParser{
		lib:            lib,
		completedStmts: make(map[string]*Statement),
	}
}

func (sp *StreamParser) resetCompletedLocked() {
	sp.completedEnd = 0
	clear(sp.completedStmts)
	sp.completedOrder = nil
	sp.completedIncomplete = false
	sp.lastPendingValid = false
}

func (sp *StreamParser) WriteChunk(delta string) *Document {
	sp.mu.Lock()
	defer sp.mu.Unlock()
	if sp.ended {
		sp.raw.Reset()
		sp.lastPrepared = ""
		sp.resetCompletedLocked()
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
	if !eof && sp.snapshot != nil && prepared == sp.lastPrepared {
		return sp.snapshot
	}
	if sp.lastPrepared != "" && !strings.HasPrefix(prepared, sp.lastPrepared) {
		sp.resetCompletedLocked()
	}
	sp.lastPrepared = prepared

	newCompleted, pending, nextEnd := splitStatementsFrom(prepared, sp.completedEnd, eof)
	if nextEnd < sp.completedEnd {
		sp.resetCompletedLocked()
		newCompleted, pending, nextEnd = splitStatementsFrom(prepared, 0, eof)
	}

	for _, ch := range newCompleted {
		if appendParsedChunk(sp.completedStmts, &sp.completedOrder, ch) {
			sp.completedIncomplete = true
		}
	}
	sp.completedEnd = nextEnd
	incomplete := sp.completedIncomplete

	var pendingStmt *Statement
	pendingParsed := false
	if pending != "" {
		closed, neededClose := ImplicitClose(pending)
		if neededClose {
			incomplete = true
		}
		if st, ok := ParseStatement(closed); ok {
			_, alreadyCompleted := sp.completedStmts[st.Name]
			if !(neededClose && alreadyCompleted) {
				pendingStmt = st
				pendingParsed = true
			}
		}
	}

	if !eof && len(newCompleted) == 0 && !pendingParsed && !sp.lastPendingValid &&
		sp.snapshot != nil && sp.snapshot.Incomplete == incomplete {
		return sp.snapshot
	}
	sp.lastPendingValid = pendingParsed

	mergedStmts := maps.Clone(sp.completedStmts)
	mergedOrder := slices.Clone(sp.completedOrder)
	if pendingStmt != nil {
		if _, alreadyCompleted := sp.completedStmts[pendingStmt.Name]; !alreadyCompleted {
			mergedOrder = append(mergedOrder, pendingStmt.Name)
		}
		mergedStmts[pendingStmt.Name] = pendingStmt
	}

	doc := evaluateParsedStatements(sp.lib, mergedStmts, mergedOrder, incomplete, !eof, nil)
	if eof {
		appendParseFailedIfEmpty(doc, prepared, len(mergedStmts))
	}
	return doc
}
