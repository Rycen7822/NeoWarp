package kit

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// CommandItem represents one action shown inside CommandPalette. It is a pure
// comparable value struct so virtualized lists diff items cleanly.
type CommandItem struct {
	ID       string
	Title    string
	Subtitle string
	Keywords string
	Shortcut string
	Disabled bool
}

// ScoredCommand pairs a matched CommandItem with its fuzzy subsequence score.
type ScoredCommand struct {
	Item         CommandItem
	Score        int
	TitleMatched bool
}

// CommandPaletteState holds the reactive open state and filter query for a
// modal CommandPalette.
type CommandPaletteState struct {
	Open  *ui.Signal[bool]
	Query *ui.Signal[string]
}

// NewCommandPaletteState creates a closed CommandPaletteState.
func NewCommandPaletteState() *CommandPaletteState {
	return &CommandPaletteState{
		Open:  ui.NewSignal(false),
		Query: ui.NewSignal(""),
	}
}

// IsOpen reports whether the palette modal is open.
func (st *CommandPaletteState) IsOpen() bool {
	return st != nil && st.Open != nil && st.Open.Peek()
}

// OpenPalette resets the query and opens the command palette.
func (st *CommandPaletteState) OpenPalette() {
	if st == nil {
		return
	}
	if st.Query != nil {
		st.Query.Set("")
	}
	if st.Open != nil {
		st.Open.Set(true)
	}
}

// ClosePalette closes the command palette and clears its filter query.
func (st *CommandPaletteState) ClosePalette() {
	if st == nil {
		return
	}
	if st.Open != nil {
		st.Open.Set(false)
	}
	if st.Query != nil {
		st.Query.Set("")
	}
}

// FuzzyScore computes a case-insensitive subsequence match score for query
// against target. Whitespace separates multiple required terms. Exact matches,
// prefix matches, word-boundary starts (including camelCase humps), and
// contiguous runs score higher than scattered interior matches.
func FuzzyScore(target, query string) (int, bool) {
	terms := strings.Fields(query)
	if len(terms) == 0 {
		return 0, true
	}
	total := 0
	for _, term := range terms {
		sc, ok := fuzzyTermScore(target, []rune(term))
		if !ok {
			return 0, false
		}
		total += sc
	}
	return total, true
}

// FilterCommands filters and ranks items against query using FuzzyScore across
// Title (highest weight), Keywords, and Subtitle. Disabled items remain
// visible in filtered results so users can discover unavailable commands.
func FilterCommands(items []CommandItem, query string) []ScoredCommand {
	terms := strings.Fields(query)
	if len(terms) == 0 {
		out := make([]ScoredCommand, len(items))
		for i, it := range items {
			out[i] = ScoredCommand{Item: it}
		}
		return out
	}

	termRunes := make([][]rune, len(terms))
	for i, term := range terms {
		termRunes[i] = []rune(term)
	}

	out := make([]ScoredCommand, 0, len(items))
	for _, it := range items {
		score, titleHit, ok := scoreCommandItem(it, termRunes)
		if !ok {
			continue
		}
		out = append(out, ScoredCommand{
			Item:         it,
			Score:        score,
			TitleMatched: titleHit,
		})
	}
	slices.SortStableFunc(out, func(a, b ScoredCommand) int {
		return cmp.Compare(b.Score, a.Score)
	})
	return out
}

// FirstEnabledIndex returns the index of the first non-disabled entry in
// filtered, or -1 if none exists.
func FirstEnabledIndex(filtered []ScoredCommand) int {
	for i, sc := range filtered {
		if !sc.Item.Disabled {
			return i
		}
	}
	return -1
}

// MoveSelection advances current by delta enabled items (skipping disabled
// rows and clamping at list bounds without wrapping). Returns -1 if no enabled
// items exist.
func MoveSelection(filtered []ScoredCommand, current, delta int) int {
	if len(filtered) == 0 {
		return -1
	}
	if current < 0 || current >= len(filtered) || filtered[current].Item.Disabled {
		return FirstEnabledIndex(filtered)
	}
	if delta == 0 {
		return current
	}
	step := 1
	steps := delta
	if delta < 0 {
		step = -1
		steps = -delta
	}
	idx := current
	for range steps {
		next := -1
		for i := idx + step; i >= 0 && i < len(filtered); i += step {
			if !filtered[i].Item.Disabled {
				next = i
				break
			}
		}
		if next < 0 {
			break
		}
		idx = next
	}
	return idx
}

func scoreCommandItem(it CommandItem, terms [][]rune) (score int, titleHit bool, ok bool) {
	const (
		titleTierBonus   = 10000
		keywordTierBonus = 5000
	)
	for _, term := range terms {
		tScore, tOK := fuzzyTermScore(it.Title, term)
		kScore, kOK := fuzzyTermScore(it.Keywords, term)
		sScore, sOK := fuzzyTermScore(it.Subtitle, term)
		if !tOK && !kOK && !sOK {
			return 0, false, false
		}
		best := 0
		hasBest := false
		if tOK {
			best = tScore + titleTierBonus
			hasBest = true
			titleHit = true
		}
		if kOK {
			cand := kScore + keywordTierBonus
			if !hasBest || cand > best {
				best = cand
				hasBest = true
			}
		}
		if sOK {
			if !hasBest || sScore > best {
				best = sScore
			}
		}
		score += best
	}
	return score, titleHit, true
}

func fuzzyTermScore(target string, term []rune) (int, bool) {
	if len(term) == 0 {
		return 0, true
	}
	if target == "" {
		return 0, false
	}

	best := 0
	found := false
	var prev rune
	pos := 0
	for _, r := range target {
		if foldRuneEqual(r, term[0]) && isWordStart(prev, r, pos) {
			if sc, ok := fuzzyFromPos(target, term, pos); ok && (!found || sc > best) {
				best = sc
				found = true
			}
		}
		prev = r
		pos++
	}
	if found {
		return best, true
	}
	return fuzzyFromPos(target, term, 0)
}

func fuzzyFromPos(target string, term []rune, start int) (int, bool) {
	n := utf8.RuneCountInString(target)
	score := -n / 4
	at := 0
	last := -2
	first := -1
	var prev rune
	pos := 0

	for _, r := range target {
		if pos < start {
			prev = r
			pos++
			continue
		}
		if foldRuneEqual(r, term[at]) {
			if first < 0 {
				first = pos
			}
			score += 10 - min(pos, 10)
			if isWordStart(prev, r, pos) {
				score += 24
			}
			if pos == last+1 {
				score += 14
			}
			last = pos
			at++
			if at == len(term) {
				if first == 0 && last == len(term)-1 {
					score += 2000
					if n == len(term) {
						score += 2000
					}
				}
				return score, true
			}
		}
		prev = r
		pos++
	}
	return 0, false
}

func isWordStart(prev, cur rune, pos int) bool {
	if pos == 0 {
		return true
	}
	if !unicode.IsLetter(prev) && !unicode.IsDigit(prev) {
		return true
	}
	return unicode.IsLower(prev) && unicode.IsUpper(cur)
}

func foldRuneEqual(a, b rune) bool {
	if a == b {
		return true
	}
	if a < utf8.RuneSelf && b < utf8.RuneSelf {
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		return a == b
	}
	for r := unicode.SimpleFold(a); r != a; r = unicode.SimpleFold(r) {
		if r == b {
			return true
		}
	}
	return false
}

// CommandPaletteProps configures a modal filterable command palette with
// fuzzy ranking, keyboard navigation (Up/Down/Enter/Esc), and shortcut badges.
type CommandPaletteProps struct {
	Tokens      Tokens
	State       *CommandPaletteState
	Items       func() []CommandItem
	Label       string
	Placeholder string
	EmptyText   string
	OnExecute   func(item CommandItem)
	OnClose     func()
}

// CommandPalette renders a modal command palette backed by ui.DialogBase and a
// virtualized ui.List styled strictly from DerivedPalette and LayoutRuler.
func CommandPalette(props CommandPaletteProps) {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	state := props.State
	if state == nil {
		state = NewCommandPaletteState()
	}
	itemsFn := props.Items
	if itemsFn == nil {
		itemsFn = func() []CommandItem { return nil }
	}

	label := props.Label
	if label == "" {
		label = "Command Palette"
	}
	placeholder := props.Placeholder
	if placeholder == "" {
		placeholder = "Type a command..."
	}
	emptyText := props.EmptyText
	if emptyText == "" {
		emptyText = "No matching commands"
	}

	// Track whether closing originated from Execute so OnClose only fires on
	// explicit dismissal (Escape, outside click, or ClosePalette).
	executedClose := false
	ui.Watch(state.Open.Get, func(open, prev bool) {
		if !open && prev {
			state.Query.Set("")
			if executedClose {
				executedClose = false
				return
			}
			if props.OnClose != nil {
				props.OnClose()
			}
		}
	})

	ui.DialogBase(state.Open, func(backdrop, panel ui.Element) {
		modalWidth := float32(r.WindowMinWidth + r.PanelHeaderHeight*2)
		listHeight := float32(r.PanelHeaderHeight) * 8
		rowHeight := float32(r.PanelHeaderHeight + r.ControlRadius*2)
		topOffset := float32(r.TitleBarHeight) * 2

		backdrop.Style(
			s.Align(s.Center),
			s.Justify(s.Start),
			s.Padding(topOffset, gapMedium(r), gapMedium(r), gapMedium(r)),
			s.Background(Color(p.UnfocusedHeaderDim)),
		)

		panel.Label(label).Style(
			s.Width(modalWidth),
			s.MaxWidth(s.Percent(92)),
			s.Padding(gapMedium(r)),
			s.Gap(gapSmall(r)),
			s.Radius(float32(r.PanelRadius)),
			s.Background(Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(Color(p.Outline)),
		)

		var filtered []ScoredCommand
		selectedIdx := -1

		shown := ui.NewSignalFunc[[]CommandItem](nil, nil).OwnedWrite()
		chosenKey := ui.NewSignal("").OwnedWrite()
		var list *ui.ListElement[CommandItem, string]

		keyOf := func(it CommandItem) string {
			if it.ID != "" {
				return it.ID
			}
			return it.Title
		}

		syncSelection := func(scroll bool) {
			if selectedIdx < 0 || selectedIdx >= len(filtered) {
				chosenKey.Set("")
				return
			}
			chosenKey.Set(keyOf(filtered[selectedIdx].Item))
			if scroll && list != nil {
				list.ScrollTo(selectedIdx, 0)
			}
		}

		executeItem := func(it CommandItem) {
			if it.Disabled {
				return
			}
			executedClose = true
			state.Open.Set(false)
			if props.OnExecute != nil {
				props.OnExecute(it)
			}
		}

		executeSelected := func() {
			if selectedIdx < 0 || selectedIdx >= len(filtered) {
				return
			}
			executeItem(filtered[selectedIdx].Item)
		}

		stepSelection := func(delta int) {
			next := MoveSelection(filtered, selectedIdx, delta)
			if next != selectedIdx {
				selectedIdx = next
				syncSelection(true)
			}
		}

		handleNavKey := func(mods ui.Modifiers, key ui.Key) bool {
			if mods != 0 {
				return false
			}
			switch key {
			case ui.KeyDown:
				stepSelection(1)
				return true
			case ui.KeyUp:
				stepSelection(-1)
				return true
			case ui.KeyPageDown:
				stepSelection(6)
				return true
			case ui.KeyPageUp:
				stepSelection(-6)
				return true
			case ui.KeyEnter:
				executeSelected()
				return true
			case ui.KeyEscape:
				state.Open.Set(false)
				return true
			default:
				return false
			}
		}

		in := ui.TextInput(state.Query).Placeholder(placeholder)
		in.Label(label+" search").Role(ui.RoleComboBox).Style(
			ApplyUIFont(t.UIFont),
			s.Width(s.Fill),
			s.Height(float32(r.PanelHeaderHeight)),
			s.Padding(0, gapMedium(r)),
			s.Radius(float32(r.ControlRadius)),
			s.Background(Color(p.Raw.Background)),
			s.TextColor(Color(p.TextMain)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(Color(p.Outline)),
		)
		in.OnTextKey(func(k ui.TextKey) bool {
			return handleNavKey(k.Mods, k.Key)
		})
		in.Focus()

		panel.OnKey(func(k ui.KeyEvent) bool {
			return handleNavKey(k.Mods, k.Key)
		})

		list = ui.List(shown, keyOf, func(it CommandItem, row ui.ListRow) {
			row.Element().OnClick(func() { executeItem(it) }).Disabled(it.Disabled)
			ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text(it.Title).Style(s.Dynamic(func() s.Attr {
					fg := p.TextMain
					if it.Disabled {
						fg = p.TextDisabled
					} else if row.Selected() {
						fg = p.AccentText
					}
					return s.Of(
						ApplyUIFont(t.UIFont),
						s.FontWeight(s.Medium),
						s.TextColor(Color(fg)),
						s.SingleLine(true),
					)
				}))
				if it.Subtitle != "" {
					ui.Text(it.Subtitle).Style(s.Dynamic(func() s.Attr {
						fg := p.TextSub
						if it.Disabled {
							fg = p.TextDisabled
						} else if row.Selected() {
							fg = p.AccentText
						}
						return s.Of(
							ApplyUIFont(t.UIFont),
							s.FontSize(compactFontSize(t.UIFont)),
							s.TextColor(Color(fg)),
							s.SingleLine(true),
						)
					}))
				}
			})
			if it.Shortcut != "" {
				ShortcutBadge(t, it.Shortcut)
			}
		}).
			Select(chosenKey).
			RowHeight(rowHeight).
			RowLabel(func(it CommandItem) string { return it.Title }).
			RowStyle(s.Of(
				s.Direction(s.Horizontal),
				s.Align(s.Center),
				s.Gap(gapMedium(r)),
				s.Padding(gapSmall(r), gapMedium(r)),
				s.Radius(float32(r.ControlRadius)),
				s.Hover(s.Background(Color(p.Surface2))),
				s.Checked(s.Background(Color(p.Raw.Accent)), s.TextColor(Color(p.AccentText))),
			))
		list.KeepFocus()
		list.Label(label+" results").Style(
			s.Width(s.Fill),
			s.Height(listHeight),
			s.MinHeight(0),
			s.Padding(0),
		)

		ui.Show(func() bool { return len(shown.Get()) == 0 }, func() {
			ui.Text(emptyText).Role(ui.RoleStatus).Style(
				ApplyUIFont(t.UIFont),
				s.Padding(gapMedium(r)),
				s.TextColor(Color(p.TextHint)),
			)
		})

		ui.Effect(func() {
			rawItems := itemsFn()
			q := state.Query.Get()
			ui.Untrack(func() struct{} {
				// Ensure every item has a unique non-empty list key.
				deduped := ensureUniqueCommandIDs(rawItems)
				filtered = FilterCommands(deduped, q)
				out := make([]CommandItem, len(filtered))
				for i, sc := range filtered {
					out[i] = sc.Item
				}
				shown.Set(out)
				selectedIdx = FirstEnabledIndex(filtered)
				syncSelection(true)
				return struct{}{}
			})
		})
	})
}

func ensureUniqueCommandIDs(items []CommandItem) []CommandItem {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]int, len(items))
	out := make([]CommandItem, len(items))
	for i, it := range items {
		base := it.ID
		if base == "" {
			base = it.Title
		}
		if base == "" {
			base = "cmd"
		}
		if count := seen[base]; count > 0 {
			it.ID = base + "#" + strconv.Itoa(count)
		} else {
			it.ID = base
		}
		seen[base]++
		out[i] = it
	}
	return out
}
