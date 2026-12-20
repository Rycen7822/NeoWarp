package chat

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// FindMatch locates one case-insensitive search hit across loaded or
// host-backed transcript history, including fold containers to auto-expand.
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
	Open        *ui.Signal[bool]
	Query       *ui.Signal[string]
	AnchorRowID *ui.Signal[string]
	Result      *ui.Signal[FindResult]
	gen         atomic.Uint64
	mu          sync.Mutex
	cancel      context.CancelFunc
}

func (f *FindState) cancelPending() {
	if f == nil {
		return
	}
	f.mu.Lock()
	cancel := f.cancel
	f.cancel = nil
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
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
		Query:       ui.NewSignal(""),
		AnchorRowID: ui.NewSignal(""),
		Result:      ui.NewSignalFunc(FindResult{}, nil),
	}
}

// ScanRowMatches returns all case-insensitive hits inside row's text and tool
// blocks, tagging TurnID, ToolRunKey, and InUserFold so RevealFindMatch can
// expand collapsed containers automatically.
func ScanRowMatches(row *MessageRow, query string) []FindMatch {
	q := strings.ToLower(strings.TrimSpace(query))
	if row == nil || q == "" {
		return nil
	}
	var out []FindMatch
	occ := 0
	text := row.Text.Peek()
	inUserFold := row.Role == RoleUser && ShouldFoldUserMessage(text)
	lowText, positions := findAllSubstringsFold(text, q)
	for _, pos := range positions {
		out = append(out, FindMatch{
			MessageID:  row.ID,
			Occurrence: occ,
			TurnID:     row.TurnID,
			InUserFold: inUserFold,
			Snippet:    snippetAround(lowText, pos, len(q)),
		})
		occ++
	}

	tools := row.Tools.Peek()
	if len(tools) > 0 {
		segs := GroupToolBlocks(row.ID, tools)
		for _, seg := range segs {
			runKey := ""
			if seg.Grouped {
				runKey = seg.RunKey
			}
			for _, blk := range seg.Blocks {
				hay := strings.Join([]string{blk.Summary, blk.Path, blk.Command, blk.Output, blk.DiffPatch}, "\n")
				lowHay, hayPos := findAllSubstringsFold(hay, q)
				for _, pos := range hayPos {
					out = append(out, FindMatch{
						MessageID:  row.ID,
						Occurrence: occ,
						TurnID:     row.TurnID,
						ToolRunKey: runKey,
						Snippet:    snippetAround(lowHay, pos, len(q)),
					})
					occ++
				}
			}
		}
	}
	return out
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

// RunTwoPhaseFind runs Orca's two-phase transcript search synchronously:
// Phase 1 scans anchor-first (wrapping around) to pick the nearest hit quickly;
// Phase 2 aggregates full counts across all loaded rows plus host-backed history.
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
	return applyMergedFind(state, actions, rows, historyHits, q, firstAnchorHit)
}

// StartTwoPhaseFind runs Phase 1 anchor search immediately on the UI thread and
// dispatches host-backed SearchHistory asynchronously onto a background worker,
// applying Phase 2 results on the UI thread via state.Post if still current.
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
	if len(rows) == 0 {
		return nil
	}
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
		hits := ScanRowMatches(rows[idx], q)
		if len(hits) > 0 {
			h := hits[0]
			return &h
		}
	}
	return nil
}

type findMatchKey struct {
	id  string
	occ int
}

func mergeFindPhase(rows []*MessageRow, historyHits []FindMatch, q string, firstAnchorHit *FindMatch) FindResult {
	var all []FindMatch
	seenIdx := make(map[findMatchKey]int, len(historyHits))
	for _, hm := range historyHits {
		key := findMatchKey{id: hm.MessageID, occ: hm.Occurrence}
		if _, exists := seenIdx[key]; exists {
			continue
		}
		seenIdx[key] = len(all)
		all = append(all, hm)
	}
	for _, r := range rows {
		for _, m := range ScanRowMatches(r, q) {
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

// StepFindMatch moves the active match forward (+1) or backward (-1) with
// wrap-around and reveals the target row after expanding any folded containers.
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

// RevealFindMatch automatically expands folded TurnFold, ToolRun, and
// UserMessageFold containers before scrolling the target message into view.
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
	}
	if row := state.Row(m.MessageID); row != nil {
		if m.InUserFold || (row.Role == RoleUser && ShouldFoldUserMessage(row.Text.Peek())) {
			row.UserExpanded.Set(true)
		}
		if row.TurnID != "" && state.SettledTurns.PeekHas(row.TurnID) {
			state.ExpandedTurns.Add(row.TurnID)
		}
		if state.LandedRowID != nil {
			state.LandedRowID.Set(m.MessageID)
		}
		return state.RevealRow(m.MessageID)
	}
	if actions != nil {
		actions.JumpToOutline(OutlineEntry{MessageID: m.MessageID, Sequence: m.Sequence})
		return true
	}
	return false
}

func RenderFindBar(t kit.Tokens, state *SessionState, actions ChatActions) {
	if state == nil || state.Find == nil {
		return
	}
	ct := resolveChatTokens(t, state.FontScale.Peek())

	ui.Show(state.Find.Open, func() {
		bar := ui.Row().Role(ui.RoleRegion).Label("Find in chat bar").Style(
			s.Position(s.Absolute),
			s.Top(32),
			s.Right(16),
			s.ZIndex(15),
			s.Width(340),
			s.MaxWidth(s.Percent(92)),
			s.Align(s.Center),
			s.Background(ct.PopoverBG),
			s.BorderWidth(ct.BorderWidth),
			s.BorderColor(ct.HairlineDefault),
			s.Radius(ChatRadiusLG),
			ct.popoverShadowAttr(),
			s.Padding(4, 8),
			s.Gap(4),
		)
		bar.OnKey(func(ev ui.KeyEvent) bool {
			switch ev.Key {
			case ui.KeyEscape:
				state.CloseFind()
				return true
			case ui.KeyEnter:
				delta := 1
				if ev.Mods&ui.Shift != 0 {
					delta = -1
				}
				StepFindMatch(state, actions, delta)
				return true
			}
			return false
		})
		bar.Children(func() {
			in := ui.TextInput(state.Find.Query).Placeholder("Find in chat")
			in.Label("Find in chat").FocusRing(false).Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return rct.sansStyle(rct.UISize, s.Regular)
				}),
				s.Grow(1),
				s.MinWidth(0),
				s.Height(24),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.Padding(0, 2),
				s.TextColor(ct.StrongInk),
			)
			in.OnChange(func() {
				StartTwoPhaseFind(state, actions, state.Find.Query.Peek(), state.Find.AnchorRowID.Peek())
			})
			in.OnTextKey(func(k ui.TextKey) bool {
				switch k.Key {
				case ui.KeyEscape:
					if k.Mods == 0 {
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

			ui.Text(func() string {
				res := state.Find.Result.Get()
				if strings.TrimSpace(res.Query) == "" {
					return ""
				}
				if res.Total == 0 {
					return "No results"
				}
				return fmt.Sprintf("%d/%d", res.ActiveIndex+1, res.Total)
			}).Style(
				s.Dynamic(func() s.Attr {
					rct := resolveChatTokens(t, state.FontScale.Get())
					return rct.tabularSansStyle(rct.UISize, s.Regular)
				}),
				s.TextColor(ct.MutedInk),
				s.NoWrap(true),
				s.NoShrink(true),
				s.Padding(0, 2),
			)

			findBarDivider(ct)
			renderFindStepButton(ct, state, actions, icons.ChevronUp, "Previous match", "Previous match (Shift+Enter)", -1)
			renderFindStepButton(ct, state, actions, icons.ChevronDown, "Next match", "Next match (Enter)", 1)
			findBarDivider(ct)
			chatGhostIconButton(ct, icons.Close, "Close find bar", "Close find bar (Esc)", func() {
				state.CloseFind()
			})
		})
	})
}

func findBarDivider(ct chatTokens) {
	ui.Box().Style(
		s.Width(1),
		s.Height(16),
		s.Background(ct.HairlineSubtle),
		s.NoShrink(true),
	)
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
			s.Size(24),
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
		icons.Render(iconName, 14)
	})
}

func findAllSubstringsFold(haystack, needleLower string) (string, []int) {
	if haystack == "" || needleLower == "" {
		return "", nil
	}
	low := strings.ToLower(haystack)
	var positions []int
	start := 0
	for start <= len(low)-len(needleLower) {
		idx := strings.Index(low[start:], needleLower)
		if idx < 0 {
			break
		}
		pos := start + idx
		positions = append(positions, pos)
		start = pos + len(needleLower)
	}
	return low, positions
}

func snippetAround(text string, pos, matchLen int) string {
	from := max(pos-24, 0)
	for from > 0 && from < len(text) && !utf8.RuneStart(text[from]) {
		from--
	}
	to := min(pos+matchLen+24, len(text))
	for to < len(text) && !utf8.RuneStart(text[to]) {
		to++
	}
	return strings.TrimSpace(strings.ReplaceAll(text[from:to], "\n", " "))
}
