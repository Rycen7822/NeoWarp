package chat

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type FindMatch struct {
	MessageID   string
	Sequence    int64
	Occurrence  int
	GlobalIndex int
	TurnID      string
	ToolRunKey  string
	InUserFold  bool
	Snippet     string
}

type FindResult struct {
	Query       string
	Phase       string
	Total       int
	ActiveIndex int
	Matches     []FindMatch
}

type FindState struct {
	Open          *ui.Signal[bool]
	FocusRev      *ui.Signal[uint64]
	Query         *ui.Signal[string]
	AnchorRowID   *ui.Signal[string]
	Result        *ui.Signal[FindResult]
	gen           atomic.Uint64
	mu            sync.Mutex
	cancel        context.CancelFunc
	pendingReveal *FindMatch
}

func (f *FindState) cancelPending() {
	if f == nil {
		return
	}
	f.mu.Lock()
	cancel := f.cancel
	f.cancel = nil
	f.pendingReveal = nil
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (f *FindState) setPendingReveal(m FindMatch) {
	if f == nil {
		return
	}
	cp := m
	f.mu.Lock()
	f.pendingReveal = &cp
	f.mu.Unlock()
}

func (f *FindState) clearPendingReveal() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.pendingReveal = nil
	f.mu.Unlock()
}

func (f *FindState) takePendingRevealIfLoaded(state *SessionState) (FindMatch, *MessageRow, bool) {
	if f == nil || state == nil {
		return FindMatch{}, nil, false
	}
	f.mu.Lock()
	pending := f.pendingReveal
	f.mu.Unlock()
	if pending == nil || pending.MessageID == "" {
		return FindMatch{}, nil, false
	}
	row := state.Row(pending.MessageID)
	if row == nil {
		return FindMatch{}, nil, false
	}
	f.mu.Lock()
	if f.pendingReveal == nil || f.pendingReveal.MessageID != pending.MessageID {
		f.mu.Unlock()
		return FindMatch{}, nil, false
	}
	matched := *f.pendingReveal
	f.pendingReveal = nil
	f.mu.Unlock()
	return matched, row, true
}

func (f *FindState) invalidate() uint64 {
	if f == nil {
		return 0
	}
	f.cancelPending()
	return f.gen.Add(1)
}

func (f *FindState) nextGenWithCancel() (uint64, context.Context) {
	if f == nil {
		return 0, context.Background()
	}
	f.mu.Lock()
	old := f.cancel
	ctx, cancel := context.WithCancel(context.Background())
	f.cancel = cancel
	gen := f.gen.Add(1)
	f.mu.Unlock()
	if old != nil {
		old()
	}
	return gen, ctx
}

func NewFindState() *FindState {
	return &FindState{
		Open:        ui.NewSignal(false),
		FocusRev:    ui.NewSignal(uint64(0)),
		Query:       ui.NewSignal(""),
		AnchorRowID: ui.NewSignal(""),
		Result:      ui.NewSignalFunc(FindResult{}, nil),
	}
}

// ScanRowMatches returns case-insensitive hits in row tagged with fold containers for RevealFindMatch.
func ScanRowMatches(row *MessageRow, query string) []FindMatch {
	q := strings.ToLower(strings.TrimSpace(query))
	if row == nil || q == "" {
		return nil
	}
	var out []FindMatch
	var posBuf []int
	appendRowMatches(row, q, isASCIIString(q), &out, &posBuf)
	return out
}

func appendRowMatches(row *MessageRow, q string, qASCII bool, dst *[]FindMatch, posBuf *[]int) {
	if row == nil || q == "" {
		return
	}
	occ := 0
	text := row.Text.Peek()
	if text != "" {
		_, positions := findAllSubstringsFoldInto(text, q, qASCII, (*posBuf)[:0])
		*posBuf = positions
		if len(positions) > 0 {
			inUserFold := row.Role == RoleUser && ShouldFoldUserMessage(text)
			for range positions {
				*dst = append(*dst, FindMatch{
					MessageID:  row.ID,
					Occurrence: occ,
					TurnID:     row.TurnID,
					InUserFold: inUserFold,
				})
				occ++
			}
		}
	}

	tools := row.Tools.Peek()
	if len(tools) == 0 {
		return
	}
	if strings.Contains(q, "\n") {
		segs := GroupToolBlocks(row.ID, tools)
		for _, seg := range segs {
			runKey := ""
			if seg.Grouped {
				runKey = seg.RunKey
			}
			for _, blk := range seg.Blocks {
				hay := strings.Join([]string{blk.Summary, blk.Path, blk.Command, blk.ArgsJSON, blk.Output, blk.DiffPatch}, "\n")
				_, hayPos := findAllSubstringsFoldInto(hay, q, qASCII, (*posBuf)[:0])
				*posBuf = hayPos
				for range hayPos {
					*dst = append(*dst, FindMatch{
						MessageID:  row.ID,
						Occurrence: occ,
						TurnID:     row.TurnID,
						ToolRunKey: runKey,
					})
					occ++
				}
			}
		}
		return
	}

	var runKeys []string
	for bi := range tools {
		blk := &tools[bi]
		fields := [6]string{blk.Summary, blk.Path, blk.Command, blk.ArgsJSON, blk.Output, blk.DiffPatch}
		for fi := range fields {
			f := fields[fi]
			if f == "" {
				continue
			}
			_, hayPos := findAllSubstringsFoldInto(f, q, qASCII, (*posBuf)[:0])
			*posBuf = hayPos
			if len(hayPos) == 0 {
				continue
			}
			if runKeys == nil {
				runKeys = toolBlockRunKeys(row.ID, tools)
			}
			runKey := runKeys[bi]
			for range hayPos {
				*dst = append(*dst, FindMatch{
					MessageID:  row.ID,
					Occurrence: occ,
					TurnID:     row.TurnID,
					ToolRunKey: runKey,
				})
				occ++
			}
		}
	}
}

func scanFirstRowMatch(row *MessageRow, q string, qASCII bool) (FindMatch, bool) {
	if row == nil || q == "" {
		return FindMatch{}, false
	}
	text := row.Text.Peek()
	if text != "" {
		if _, _, ok := findFirstSubstringFold(text, q, qASCII); ok {
			return FindMatch{
				MessageID:  row.ID,
				Occurrence: 0,
				TurnID:     row.TurnID,
				InUserFold: row.Role == RoleUser && ShouldFoldUserMessage(text),
			}, true
		}
	}
	tools := row.Tools.Peek()
	if len(tools) == 0 {
		return FindMatch{}, false
	}
	if strings.Contains(q, "\n") {
		hits := ScanRowMatches(row, q)
		if len(hits) > 0 {
			return hits[0], true
		}
		return FindMatch{}, false
	}
	for bi := range tools {
		blk := &tools[bi]
		fields := [6]string{blk.Summary, blk.Path, blk.Command, blk.ArgsJSON, blk.Output, blk.DiffPatch}
		for fi := range fields {
			f := fields[fi]
			if f == "" {
				continue
			}
			if _, _, ok := findFirstSubstringFold(f, q, qASCII); ok {
				runKeys := toolBlockRunKeys(row.ID, tools)
				return FindMatch{
					MessageID:  row.ID,
					Occurrence: 0,
					TurnID:     row.TurnID,
					ToolRunKey: runKeys[bi],
				}, true
			}
		}
	}
	return FindMatch{}, false
}

func toolBlockRunKeys(rowID string, blocks []ToolBlock) []string {
	keys := make([]string, len(blocks))
	segCount := 0
	runStart := -1
	flush := func(end int) {
		if runStart < 0 {
			return
		}
		runLen := end - runStart
		if runLen >= 2 {
			firstID := blocks[runStart].ID
			if firstID == "" {
				firstID = fmt.Sprintf("%d", segCount)
			}
			rk := rowID + ":run:" + firstID
			for i := runStart; i < end; i++ {
				keys[i] = rk
			}
		}
		segCount++
		runStart = -1
	}
	for i, b := range blocks {
		if IsToolBlockFoldable(b) {
			if runStart < 0 {
				runStart = i
			}
			continue
		}
		flush(i)
		segCount++
	}
	flush(len(blocks))
	return keys
}

func resetEmptyFind(state *SessionState, q string) FindResult {
	res := FindResult{Query: q, Phase: "complete", ActiveIndex: -1}
	if state != nil && state.Find != nil {
		state.Find.invalidate()
		state.Find.Result.Set(res)
	}
	return res
}

func applyMergedFind(
	state *SessionState,
	actions ChatActions,
	rows []*MessageRow,
	historyHits []FindMatch,
	q string,
	firstAnchorHit *FindMatch,
) FindResult {
	res := mergeFindPhase(rows, historyHits, q, firstAnchorHit)
	if state.Find != nil {
		state.Find.Result.Set(res)
	}
	if res.ActiveIndex >= 0 && res.ActiveIndex < len(res.Matches) {
		RevealFindMatch(state, actions, res.Matches[res.ActiveIndex])
	}
	return res
}

func anchorFindResult(q string, hit *FindMatch) FindResult {
	res := FindResult{Query: q, Phase: "anchor", ActiveIndex: -1}
	if hit != nil {
		res.Total = 1
		res.ActiveIndex = 0
		res.Matches = []FindMatch{*hit}
	}
	return res
}

// RunTwoPhaseFind runs anchor-first nearest-hit scan followed by full loaded + host history aggregation.
func RunTwoPhaseFind(state *SessionState, actions ChatActions, query, anchorID string) FindResult {
	q := strings.TrimSpace(query)
	if state == nil || q == "" {
		return resetEmptyFind(state, q)
	}
	if state.Find != nil {
		state.Find.invalidate()
	}

	rows := state.Rows.Peek()
	firstAnchorHit := scanAnchorPhase(rows, q, anchorID)
	if firstAnchorHit != nil && state.Find != nil {
		state.Find.Result.Set(anchorFindResult(q, firstAnchorHit))
	}

	var historyHits []FindMatch
	if actions != nil {
		historyHits = actions.SearchHistory(q, anchorID)
	}
	scanRows := rows
	if firstAnchorHit == nil {
		scanRows = nil
	}
	return applyMergedFind(state, actions, scanRows, historyHits, q, firstAnchorHit)
}

// StartTwoPhaseFind runs Phase 1 anchor scan on the UI thread and dispatches host SearchHistory
// asynchronously, applying Phase 2 via state.Post only if the search generation is still current.
func StartTwoPhaseFind(state *SessionState, actions ChatActions, query, anchorID string) FindResult {
	q := strings.TrimSpace(query)
	if state == nil || q == "" {
		return resetEmptyFind(state, q)
	}
	var gen uint64
	findCtx := context.Background()
	if state.Find != nil {
		gen, findCtx = state.Find.nextGenWithCancel()
	}
	rows := state.Rows.Peek()
	firstAnchorHit := scanAnchorPhase(rows, q, anchorID)
	anchorRes := anchorFindResult(q, firstAnchorHit)
	if state.Find != nil {
		state.Find.Result.Set(anchorRes)
	}
	if firstAnchorHit != nil {
		RevealFindMatch(state, actions, *firstAnchorHit)
	}
	if actions == nil || !state.HasMountedContext() {
		var historyHits []FindMatch
		if actions != nil {
			historyHits = actions.SearchHistory(q, anchorID)
		}
		return applyMergedFind(state, actions, rows, historyHits, q, firstAnchorHit)
	}
	go func() {
		if findCtx.Err() != nil {
			return
		}
		historyHits := actions.SearchHistory(q, anchorID)
		if findCtx.Err() != nil {
			return
		}
		state.Post(func() {
			if state.Find == nil || findCtx.Err() != nil ||
				!state.Find.Open.Peek() || state.Find.gen.Load() != gen {
				return
			}
			applyMergedFind(state, actions, state.Rows.Peek(), historyHits, q, firstAnchorHit)
		})
	}()
	return anchorRes
}

func scanAnchorPhase(rows []*MessageRow, q, anchorID string) *FindMatch {
	qLow := strings.ToLower(strings.TrimSpace(q))
	if len(rows) == 0 || qLow == "" {
		return nil
	}
	qASCII := isASCIIString(qLow)
	anchorPos := 0
	if anchorID != "" {
		for i, r := range rows {
			if r != nil && r.ID == anchorID {
				anchorPos = i
				break
			}
		}
	}
	for offset := 0; offset < len(rows); offset++ {
		idx := (anchorPos + offset) % len(rows)
		if hit, ok := scanFirstRowMatch(rows[idx], qLow, qASCII); ok {
			return &hit
		}
	}
	return nil
}

type findMatchKey struct {
	id  string
	occ int
}

func mergeFindPhase(rows []*MessageRow, historyHits []FindMatch, q string, firstAnchorHit *FindMatch) FindResult {
	qLow := strings.ToLower(strings.TrimSpace(q))
	qASCII := isASCIIString(qLow)
	var all []FindMatch
	var posBuf []int
	if len(historyHits) == 0 {
		if qLow != "" {
			for _, r := range rows {
				appendRowMatches(r, qLow, qASCII, &all, &posBuf)
			}
		}
	} else {
		seenIdx := make(map[findMatchKey]int, len(historyHits))
		for _, hm := range historyHits {
			key := findMatchKey{id: hm.MessageID, occ: hm.Occurrence}
			if _, exists := seenIdx[key]; exists {
				continue
			}
			seenIdx[key] = len(all)
			all = append(all, hm)
		}
		var rowHits []FindMatch
		for _, r := range rows {
			rowHits = rowHits[:0]
			appendRowMatches(r, qLow, qASCII, &rowHits, &posBuf)
			for _, m := range rowHits {
				key := findMatchKey{id: m.MessageID, occ: m.Occurrence}
				if idx, exists := seenIdx[key]; exists {
					if all[idx].ToolRunKey == "" {
						all[idx].ToolRunKey = m.ToolRunKey
					}
					if all[idx].TurnID == "" {
						all[idx].TurnID = m.TurnID
					}
					if m.InUserFold {
						all[idx].InUserFold = true
					}
					if all[idx].Snippet == "" && m.Snippet != "" {
						all[idx].Snippet = m.Snippet
					}
					continue
				}
				seenIdx[key] = len(all)
				all = append(all, m)
			}
		}
	}
	activeIdx := -1
	for i := range all {
		all[i].GlobalIndex = i
		if activeIdx < 0 && firstAnchorHit != nil &&
			all[i].MessageID == firstAnchorHit.MessageID &&
			all[i].Occurrence == firstAnchorHit.Occurrence {
			activeIdx = i
		}
	}
	if activeIdx < 0 && len(all) > 0 {
		activeIdx = 0
	}
	return FindResult{
		Query:       q,
		Phase:       "complete",
		Total:       len(all),
		ActiveIndex: activeIdx,
		Matches:     all,
	}
}

func StepFindMatch(state *SessionState, actions ChatActions, delta int) (FindMatch, bool) {
	if state == nil || state.Find == nil {
		return FindMatch{}, false
	}
	res := state.Find.Result.Peek()
	if len(res.Matches) == 0 {
		return FindMatch{}, false
	}
	n := len(res.Matches)
	var next int
	if res.ActiveIndex < 0 || res.ActiveIndex >= n {
		if delta < 0 {
			next = n - 1
		}
	} else {
		next = ((res.ActiveIndex+delta)%n + n) % n
	}
	res.ActiveIndex = next
	state.Find.Result.Set(res)
	m := res.Matches[next]
	RevealFindMatch(state, actions, m)
	return m, true
}

func applyLoadedFindMatchState(state *SessionState, row *MessageRow, m FindMatch) {
	if state == nil || row == nil {
		return
	}
	if m.InUserFold || (row.Role == RoleUser && ShouldFoldUserMessage(row.Text.Peek())) {
		row.UserExpanded.Set(true)
	}
	if row.TurnID != "" && state.SettledTurns.PeekHas(row.TurnID) {
		state.ExpandedTurns.Add(row.TurnID)
	}
	runKey := m.ToolRunKey
	if runKey == "" && state.Find != nil {
		q := strings.TrimSpace(state.Find.Result.Peek().Query)
		if q == "" {
			q = strings.TrimSpace(state.Find.Query.Peek())
		}
		if q != "" {
			hits := ScanRowMatches(row, q)
			for _, h := range hits {
				if h.Occurrence == m.Occurrence && h.ToolRunKey != "" {
					runKey = h.ToolRunKey
					break
				}
			}
			if runKey == "" {
				for _, h := range hits {
					if h.ToolRunKey != "" {
						runKey = h.ToolRunKey
						break
					}
				}
			}
		}
	}
	if runKey != "" {
		state.ExpandedToolRuns.Add(runKey)
	}
	if state.Find != nil {
		res := state.Find.Result.Peek()
		for _, blk := range row.Tools.Peek() {
			if findResultMatchesBlock(res, row.ID, blk) {
				open := state.DisclosureOpenSignal(toolBlockDisclosureKey(row, blk), true)
				if !open.Peek() {
					open.Set(true)
				}
			}
		}
	}
	if state.LandedRowID != nil {
		state.LandedRowID.Set(m.MessageID)
	}
}

func (s *SessionState) consumePendingFindReveal() {
	if s == nil || s.Find == nil {
		return
	}
	m, row, ok := s.Find.takePendingRevealIfLoaded(s)
	if !ok {
		return
	}
	applyLoadedFindMatchState(s, row, m)
	s.RevealRowAnimated(m.MessageID, false)
}

// RevealFindMatch expands folded turn, tool-run, and user containers before scrolling to m.
func RevealFindMatch(state *SessionState, actions ChatActions, m FindMatch) bool {
	if state == nil || m.MessageID == "" {
		return false
	}
	state.HoldPlace()
	if m.TurnID != "" && state.SettledTurns.PeekHas(m.TurnID) {
		state.ExpandedTurns.Add(m.TurnID)
	}
	if m.ToolRunKey != "" {
		state.ExpandedToolRuns.Add(m.ToolRunKey)
		if state.FullExpandedToolRuns != nil {
			state.FullExpandedToolRuns.Add(m.ToolRunKey)
		}
	}
	if row := state.Row(m.MessageID); row != nil {
		if state.Find != nil {
			state.Find.clearPendingReveal()
		}
		applyLoadedFindMatchState(state, row, m)
		return state.RevealRowAnimated(m.MessageID, false)
	}
	if actions != nil {
		if state.Find != nil {
			state.Find.setPendingReveal(m)
		}
		actions.JumpToOutline(OutlineEntry{MessageID: m.MessageID, Sequence: m.Sequence})
		state.consumePendingFindReveal()
		return true
	}
	return false
}

func currentVisibleAnchorRowID(state *SessionState) string {
	if state == nil {
		return ""
	}
	rows := state.Rows.Peek()
	if len(rows) == 0 {
		return ""
	}
	list := state.listRef.Load()
	if list == nil {
		return ""
	}
	first, last := list.Visible()
	if first < 0 || last <= first {
		return ""
	}
	fold := ComputeTurnFold(rows, peekSetToMap(state.SettledTurns), peekSetToMap(state.ExpandedTurns))
	visIdx := 0
	for _, r := range rows {
		if isTranscriptRowHidden(r, fold, false) {
			continue
		}
		if visIdx == first {
			return r.ID
		}
		visIdx++
	}
	return ""
}

func RenderFindBar(t kit.Tokens, state *SessionState, actions ChatActions) {
	renderFindBar(t, state, actions, nil)
}

func renderFindBar(
	t kit.Tokens,
	state *SessionState,
	actions ChatActions,
	containerWidth ui.Reader[float32],
) {
	if state == nil || state.Find == nil {
		return
	}
	ct := resolveChatTokens(t, state.FontScale.Peek())

	rerunFind := func() {
		q := strings.TrimSpace(state.Find.Query.Peek())
		if q == "" {
			return
		}
		anchorID := state.Find.AnchorRowID.Peek()
		if anchorID == "" {
			anchorID = currentVisibleAnchorRowID(state)
			if anchorID != "" {
				state.Find.AnchorRowID.Set(anchorID)
			}
		}
		StartTwoPhaseFind(state, actions, q, anchorID)
	}
	ui.Watch(state.Find.Open.Get, func(open, _ bool) {
		if open {
			rerunFind()
		}
	})
	if state.Find.Open.Peek() && strings.TrimSpace(state.Find.Query.Peek()) != "" {
		if ctx := ui.Current(); ctx != nil {
			ctx.Post(func() {
				if state.Find.Open.Peek() {
					rerunFind()
				}
			})
		}
	}

	availW := func() float32 {
		if containerWidth == nil {
			return 0
		}
		return containerWidth.Get()
	}
	fontScaleFactor := func() float32 {
		return float32(ClampFontScale(state.FontScale.Get())) / 100
	}
	compact := ui.NewMemo(func() bool {
		w := availW()
		return w > 0 && w < 260*fontScaleFactor()
	})
	hideCounter := ui.NewMemo(func() bool {
		w := availW()
		return w > 0 && w < 180*fontScaleFactor()
	})
	hideStepButtons := ui.NewMemo(func() bool {
		w := availW()
		return w > 0 && w < 160
	})

	ui.Show(state.Find.Open, func() {
		barAttrs := append(
			ct.popoverCardStyle(0, 0),
			s.Position(s.Absolute),
			s.Top(6),
			s.ZIndex(15),
			s.Align(s.Center),
			s.Overflow(s.Clip),
			s.Dynamic(func() s.Attr {
				w := availW()
				if w > 0 && w < 360 {
					inset := float32(6)
					padX := float32(6)
					gap := float32(3)
					if compact.Get() {
						inset = 4
						padX = 4
						gap = 2
					}
					return s.Of(
						s.Right(inset),
						s.Width(max(w-inset*2, 0)),
						s.Padding(4, padX),
						s.Gap(gap),
					)
				}
				return s.Of(
					s.Right(10),
					s.Width(340),
					s.MaxWidth(s.Percent(92)),
					s.Padding(4, 8),
					s.Gap(4),
				)
			}),
		)
		bar := ui.Row().Role(ui.RoleRegion).Label("Find in chat bar").Style(barAttrs...)
		bar.OnKey(func(ev ui.KeyEvent) bool {
			if ev.Key == ui.KeyEscape && ev.Mods == 0 {
				if state.ClosePopovers() {
					return true
				}
				state.CloseFind()
				return true
			}
			return false
		})
		bar.Children(func() {
			in := ui.TextInput(state.Find.Query).Placeholder(t.T(i18n.KeyChatFindInChat))
			in.Label("Find in chat").FocusRing(false).Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					padX := float32(2)
					if compact.Get() {
						padX = 0
					}
					return s.Of(rct.sansStyle(rct.UISize, s.Regular), s.Padding(0, padX))
				}),
				s.Grow(1),
				s.MinWidth(0),
				s.Height(24),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.TextColor(ct.StrongInk),
			)
			in.OnChange(func() {
				anchorID := state.Find.AnchorRowID.Peek()
				if anchorID == "" {
					anchorID = currentVisibleAnchorRowID(state)
					if anchorID != "" {
						state.Find.AnchorRowID.Set(anchorID)
					}
				}
				StartTwoPhaseFind(state, actions, state.Find.Query.Peek(), anchorID)
			})
			in.OnTextKey(func(k ui.TextKey) bool {
				switch k.Key {
				case ui.KeyEscape:
					if k.Mods == 0 {
						if state.ClosePopovers() {
							return true
						}
						state.CloseFind()
						return true
					}
				case ui.KeyEnter:
					if k.Mods == 0 || k.Mods == ui.Shift {
						delta := 1
						if k.Mods&ui.Shift != 0 {
							delta = -1
						}
						StepFindMatch(state, actions, delta)
						return true
					}
				}
				return false
			})
			in.Focus()
			if state.Find.FocusRev != nil {
				ui.Watch(state.Find.FocusRev.Get, func(rev, prev uint64) {
					if rev != prev {
						in.Focus()
					}
				})
			}

			ui.Show(func() bool { return !hideCounter.Get() }, func() {
				ui.Text(func() string {
					res := state.Find.Result.Get()
					if strings.TrimSpace(res.Query) == "" {
						return ""
					}
					if res.Total == 0 {
						if compact.Get() {
							return "0/0"
						}
						return t.T(i18n.KeyChatNoResults)
					}
					return fmt.Sprintf("%d/%d", res.ActiveIndex+1, res.Total)
				}).Style(
					s.Dynamic(func() s.Attr {
						rct := resolveChatTokens(t, state.FontScale.Get())
						return rct.tabularSansStyle(rct.UISize, s.Regular)
					}),
					s.TextColor(ct.MutedInk),
					s.SingleLine(true),
					s.MinWidth(0),
					s.Shrink(1),
					s.Padding(0, 2),
				)
			})

			ui.Show(func() bool { return !compact.Get() }, func() {
				renderChatVerticalDivider(ct, 0)
			})
			ui.Show(func() bool { return !hideStepButtons.Get() }, func() {
				renderFindStepButton(ct, state, actions, icons.ChevronUp, "Previous match", t.T(i18n.KeyChatPreviousMatchShiftEnter), -1)
				renderFindStepButton(ct, state, actions, icons.ChevronDown, "Next match", t.T(i18n.KeyChatNextMatchEnter), 1)
			})
			ui.Show(func() bool { return !compact.Get() }, func() {
				renderChatVerticalDivider(ct, 0)
			})
			chatGhostIconButton(ct, icons.Close, "Close find bar", t.T(i18n.KeyChatCloseFindBarEsc), func() {
				state.CloseFind()
			})
		})
	})
}

func renderFindStepButton(
	ct chatTokens,
	state *SessionState,
	actions ChatActions,
	iconName, label, tooltip string,
	delta int,
) {
	disabled := func() bool {
		return state.Find.Result.Get().Total == 0
	}
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).
		Focusable().KeepFocus().AccessDisabled(disabled).
		Style(
			s.Size(kit.IconButtonCompact),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
			s.Radius(ChatRadiusSM),
			s.Background(s.Transparent),
			ct.focusRingAttr(),
			s.Dynamic(func() s.Attr {
				if disabled() {
					return s.Of(s.TextColor(ct.HintInk), s.Opacity(0.45))
				}
				return s.Of(
					s.TextColor(ct.MutedInk),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(ct.HoverBG), s.TextColor(ct.StrongInk)),
				)
			}),
		)
	btn.OnClick(func() {
		if state.Find.Result.Peek().Total == 0 {
			return
		}
		StepFindMatch(state, actions, delta)
	})
	btn.Children(func() {
		icons.Render(iconName, kit.IconSizeControl)
	})
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func toLowerASCIIByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func indexFoldASCII(haystack, needleLower string) int {
	nLen := len(needleLower)
	hLen := len(haystack)
	if nLen == 0 {
		return 0
	}
	if nLen > hLen {
		return -1
	}
	first := needleLower[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	limit := hLen - nLen
	if first == firstUpper {
		for i := 0; i <= limit; {
			off := strings.IndexByte(haystack[i:limit+1], first)
			if off < 0 {
				return -1
			}
			pos := i + off
			matched := true
			for j := 1; j < nLen; j++ {
				if toLowerASCIIByte(haystack[pos+j]) != needleLower[j] {
					matched = false
					break
				}
			}
			if matched {
				return pos
			}
			i = pos + 1
		}
		return -1
	}
	for i := 0; i <= limit; i++ {
		c := haystack[i]
		if c != first && c != firstUpper {
			continue
		}
		matched := true
		for j := 1; j < nLen; j++ {
			if toLowerASCIIByte(haystack[i+j]) != needleLower[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func findFirstSubstringFold(haystack, needleLower string, needleASCII bool) (string, int, bool) {
	if haystack == "" || needleLower == "" {
		return "", -1, false
	}
	if needleASCII && isASCIIString(haystack) {
		idx := indexFoldASCII(haystack, needleLower)
		if idx < 0 {
			return "", -1, false
		}
		return "", idx, true
	}
	low := strings.ToLower(haystack)
	idx := strings.Index(low, needleLower)
	if idx < 0 {
		return "", -1, false
	}
	return low, idx, true
}

func findAllSubstringRangesFoldInto(haystack, needleLower string, needleASCII bool, dst [][2]int) (string, [][2]int) {
	if haystack == "" || needleLower == "" {
		return "", dst[:0]
	}
	ranges := dst[:0]
	nLen := len(needleLower)
	if needleASCII && isASCIIString(haystack) {
		start := 0
		for start <= len(haystack)-nLen {
			idx := indexFoldASCII(haystack[start:], needleLower)
			if idx < 0 {
				break
			}
			pos := start + idx
			ranges = append(ranges, [2]int{pos, pos + nLen})
			start = pos + nLen
		}
		return "", ranges
	}
	low := strings.ToLower(haystack)
	first := strings.Index(low, needleLower)
	if first < 0 {
		return low, ranges
	}
	origOff := 0
	lowOff := 0
	lowPos := first
	for {
		matchStartLow := lowPos
		matchEndLow := lowPos + nLen
		for origOff < len(haystack) {
			r, origW := utf8.DecodeRuneInString(haystack[origOff:])
			lowW := utf8.RuneLen(unicode.ToLower(r))
			if lowOff+lowW > matchStartLow {
				break
			}
			origOff += origW
			lowOff += lowW
		}
		origStart := origOff
		for origOff < len(haystack) && lowOff < matchEndLow {
			r, origW := utf8.DecodeRuneInString(haystack[origOff:])
			lowW := utf8.RuneLen(unicode.ToLower(r))
			origOff += origW
			lowOff += lowW
		}
		origEnd := origOff
		if origEnd > origStart {
			ranges = append(ranges, [2]int{origStart, origEnd})
		}
		nextStart := matchEndLow
		if nextStart > len(low)-nLen {
			break
		}
		rel := strings.Index(low[nextStart:], needleLower)
		if rel < 0 {
			break
		}
		lowPos = nextStart + rel
	}
	return low, ranges
}

func findAllSubstringRangesFold(haystack, needleLower string) [][2]int {
	_, ranges := findAllSubstringRangesFoldInto(haystack, needleLower, isASCIIString(needleLower), nil)
	return ranges
}

func findAllSubstringsFoldInto(haystack, needleLower string, needleASCII bool, dst []int) (string, []int) {
	if haystack == "" || needleLower == "" {
		return "", dst[:0]
	}
	positions := dst[:0]
	nLen := len(needleLower)
	if needleASCII && isASCIIString(haystack) {
		start := 0
		for start <= len(haystack)-nLen {
			idx := indexFoldASCII(haystack[start:], needleLower)
			if idx < 0 {
				break
			}
			pos := start + idx
			positions = append(positions, pos)
			start = pos + nLen
		}
		return "", positions
	}
	low, ranges := findAllSubstringRangesFoldInto(haystack, needleLower, needleASCII, nil)
	for _, rg := range ranges {
		positions = append(positions, rg[0])
	}
	return low, positions
}

func findAllSubstringsFold(haystack, needleLower string) (string, []int) {
	low, positions := findAllSubstringsFoldInto(haystack, needleLower, isASCIIString(needleLower), nil)
	if low == "" && len(positions) > 0 {
		low = strings.ToLower(haystack)
	}
	return low, positions
}
