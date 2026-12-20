package kit

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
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

type ScoredCommand struct {
	Item         CommandItem
	Score        int
	TitleMatched bool
}

type CommandPaletteState struct {
	Open  *ui.Signal[bool]
	Query *ui.Signal[string]
}

func NewCommandPaletteState() *CommandPaletteState {
	return &CommandPaletteState{
		Open:  ui.NewSignal(false),
		Query: ui.NewSignal(""),
	}
}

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

	if isAllASCIIString(target) && isAllASCIIRunes(term) {
		return fuzzyTermScoreASCII(target, term)
	}

	n := utf8.RuneCountInString(target)
	best := 0
	found := false
	var prev rune
	pos := 0
	for byteOff, r := range target {
		if foldRuneEqual(r, term[0]) && isWordStart(prev, r, pos) {
			if sc, ok := fuzzyFromBytePos(target, n, term, byteOff, pos, prev); ok && (!found || sc > best) {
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
	return fuzzyFromBytePos(target, n, term, 0, 0, 0)
}

func isAllASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isAllASCIIRunes(rs []rune) bool {
	for _, r := range rs {
		if r >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func foldASCIIByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isWordStartASCII(prev, cur byte, pos int) bool {
	if pos == 0 {
		return true
	}
	isPrevAlnum := (prev >= 'a' && prev <= 'z') || (prev >= 'A' && prev <= 'Z') || (prev >= '0' && prev <= '9')
	if !isPrevAlnum {
		return true
	}
	return prev >= 'a' && prev <= 'z' && cur >= 'A' && cur <= 'Z'
}

func fuzzyTermScoreASCII(target string, term []rune) (int, bool) {
	n := len(target)
	tLen := len(term)
	t0 := foldASCIIByte(byte(term[0]))
	best := 0
	found := false
	var prev byte
	for i := 0; i < n; i++ {
		c := target[i]
		if foldASCIIByte(c) == t0 && isWordStartASCII(prev, c, i) {
			if sc, ok := fuzzyFromPosASCII(target, term, i, prev); ok && (!found || sc > best) {
				best = sc
				found = true
			}
		}
		prev = c
	}
	if found {
		return best, true
	}
	if tLen > n {
		return 0, false
	}
	return fuzzyFromPosASCII(target, term, 0, 0)
}

func fuzzyFromPosASCII(target string, term []rune, start int, initPrev byte) (int, bool) {
	n := len(target)
	tLen := len(term)
	if n-start < tLen {
		return 0, false
	}
	score := -n / 4
	at := 0
	last := -2
	first := -1
	prev := initPrev
	want := foldASCIIByte(byte(term[0]))

	for pos := start; pos < n; pos++ {
		c := target[pos]
		if foldASCIIByte(c) == want {
			if first < 0 {
				first = pos
			}
			score += 10 - min(pos, 10)
			if isWordStartASCII(prev, c, pos) {
				score += 24
			}
			if pos == last+1 {
				score += 14
			}
			last = pos
			at++
			if at == tLen {
				if first == 0 && last == tLen-1 {
					score += 2000
					if n == tLen {
						score += 2000
					}
				}
				return score, true
			}
			want = foldASCIIByte(byte(term[at]))
		}
		prev = c
	}
	return 0, false
}

func fuzzyFromBytePos(target string, n int, term []rune, startByte, startPos int, initPrev rune) (int, bool) {
	score := -n / 4
	at := 0
	last := -2
	first := -1
	prev := initPrev
	pos := startPos

	for _, r := range target[startByte:] {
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
		rowHeight := float32(50)
		topOffset := float32(r.TitleBarHeight) * 2
		sep := float32(r.PanelSeparatorWidth)
		panelBg := p.Surface1
		footerBg := p.Raw.Background
		rowSelBg := p.Surface2
		rowHoverBg := p.Surface2
		kbdBg := p.Surface2
		if p.Raw.IsLight {
			panelBg = p.Raw.Background
			footerBg = p.Surface1
			rowSelBg = p.Surface2
			rowHoverBg = p.Surface1
			kbdBg = p.UIElevatedSurface()
		}

		backdrop.Style(
			s.Align(s.Center),
			s.Justify(s.Start),
			s.Padding(topOffset, gapMedium(r), gapMedium(r), gapMedium(r)),
			s.Background(DialogScrim(p)),
		)

		panel.Label(label).Style(
			s.Width(modalWidth),
			s.MaxWidth(s.Percent(92)),
			s.Padding(0),
			s.Gap(0),
			s.Radius(RadiusLG),
			s.Background(Color(panelBg)),
			s.BorderWidth(sep),
			s.BorderColor(PopoverBorder(p)),
			s.Overflow(s.Clip),
			DialogShadow(p),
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

		var in *ui.TextInputElement
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(46),
			s.Align(s.Center),
			s.Gap(10),
			s.Padding(0, 14),
			s.Background(Color(panelBg)),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(Color(p.Outline)),
			s.FocusWithin(s.BorderColor(AccentFill(p).Alpha(0.85))),
		).Children(func() {
			ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Search, 17)
			})
			in = ui.TextInput(state.Query).Placeholder(placeholder)
			in.Label(label+" search").Role(ui.RoleComboBox).FocusRing(false).Style(
				ApplyUIFont(t.UIFont),
				s.FontSize(t.UIFont.Size+1),
				s.Grow(1),
				s.MinWidth(0),
				s.Background(s.Transparent),
				s.TextColor(Color(p.TextMain)),
				s.BorderWidth(0),
			)
			ui.Show(func() bool { return state.Query.Get() != "" }, func() {
				CloseButton(t, "Clear search", IconButtonStandard, func() {
					state.Query.Set("")
					in.Focus()
				})
			})
			renderPaletteKeycap(t, "Esc", Color(kbdBg), sep)
		})
		in.OnTextKey(func(k ui.TextKey) bool {
			return handleNavKey(k.Mods, k.Key)
		})
		in.Focus()

		panel.OnKey(func(k ui.KeyEvent) bool {
			return handleNavKey(k.Mods, k.Key)
		})

		accentCol := AccentFill(p)
		ui.Show(func() bool { return len(shown.Get()) > 0 }, func() {
			ui.Box().Style(s.Width(s.Fill), s.Padding(6)).Children(func() {
				list = ui.List(shown, keyOf, func(it CommandItem, row ui.ListRow) {
					row.Element().OnClick(func() { executeItem(it) }).Disabled(it.Disabled)
					ui.Show(row.Selected, func() {
						ui.Box().IgnoreInput(true).Style(
							s.Position(s.Absolute),
							s.Left(0),
							s.Top((rowHeight-20)/2),
							s.Width(2),
							s.Height(20),
							s.Radius(0),
							s.Background(accentCol),
						)
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
						ui.Text(it.Title).Style(s.Dynamic(func() s.Attr {
							fg := Color(p.TextMain)
							weight := s.Medium
							if it.Disabled {
								fg = Color(p.TextHint)
								weight = s.Regular
							} else if row.Selected() {
								weight = s.Semibold
							}
							return s.Of(
								ApplyUIFont(t.UIFont),
								s.FontWeight(weight),
								s.TextColor(fg),
								s.SingleLine(true),
							)
						}))
						if it.Subtitle != "" {
							ui.Text(it.Subtitle).Style(s.Dynamic(func() s.Attr {
								fg := Color(p.TextSub)
								if it.Disabled {
									fg = Color(p.TextHint)
								}
								return s.Of(
									ApplyUIFont(t.UIFont),
									s.FontSize(CompactFontSize(t.UIFont)),
									s.TextColor(fg),
									s.SingleLine(true),
								)
							}))
						}
					})
					if it.Shortcut != "" {
						TabularText(it.Shortcut, s.Dynamic(func() s.Attr {
							fg := Color(p.TextSub)
							bg := Color(kbdBg)
							if row.Selected() {
								fg = Color(p.TextMain)
								if p.Raw.IsLight {
									bg = ElevatedSurface(p)
								} else {
									bg = Color(p.Surface3)
								}
							}
							return s.Of(
								MonoMicroAttrs(t, it.Shortcut),
								s.Padding(2, 6),
								s.Radius(RadiusXS),
								s.Background(bg),
								s.BorderWidth(sep),
								s.BorderColor(Color(p.Outline)),
								s.TextColor(fg),
								s.NoShrink(true),
							)
						}))
					}
				}).
					Select(chosenKey).
					RowHeight(rowHeight).
					RowLabel(func(it CommandItem) string { return it.Title }).
					RowStyle(s.Of(
						s.Position(s.Relative),
						s.Direction(s.Horizontal),
						s.Align(s.Center),
						s.Gap(gapMedium(r)),
						s.Padding(5, 10, 5, 14),
						s.Radius(RadiusSM),
						s.Hover(s.Background(Color(rowHoverBg))),
						s.Checked(s.Background(Color(rowSelBg))),
					))
				list.KeepFocus()
				list.Label(label + " results").Style(s.Dynamic(func() s.Attr {
					visible := min(len(shown.Get()), 6)
					return s.Of(
						s.Width(s.Fill),
						s.Height(float32(visible)*rowHeight),
						s.MinHeight(0),
						s.Padding(0),
					)
				}))
			})
		}, func() {
			list = nil
			ui.Row().Role(ui.RoleStatus).Style(
				s.Width(s.Fill),
				s.Justify(s.Center),
				s.Padding(22, gapMedium(r)),
			).Children(func() {
				ui.Text(emptyText).Style(
					ApplyUIFont(t.UIFont),
					s.TextColor(Color(p.TextSub)),
				)
			})
		})

		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(34),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Padding(0, 14),
			s.Background(Color(footerBg)),
			s.BorderWidth(sep, 0, 0, 0),
			s.BorderColor(Color(p.Outline)),
			s.NoShrink(true),
		).Children(func() {
			TabularText(func() string {
				n := len(shown.Get())
				if t.IsZH() {
					return strconv.Itoa(n) + " 条命令"
				}
				if n == 1 {
					return "1 command"
				}
				return strconv.Itoa(n) + " commands"
			}, MonoMicroAttrs(t, t.L("0 commands", "0 条命令")), s.TextColor(Color(p.TextSub)))
			ui.Row().Style(s.Align(s.Center), s.Gap(10), s.NoShrink(true)).Children(func() {
				renderPaletteHint(t, "\u2191\u2193", t.L("Navigate", "选择"), Color(kbdBg), sep)
				renderPaletteHint(t, "\u21b5", t.L("Open", "打开"), Color(kbdBg), sep)
				renderPaletteHint(t, "Esc", t.L("Close", "关闭"), Color(kbdBg), sep)
			})
		})

		ui.Effect(func() {
			rawItems := itemsFn()
			q := state.Query.Get()
			ui.Untrack(func() struct{} {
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

func renderPaletteKeycap(t Tokens, keyText string, bg s.Color, sep float32) {
	p := t.Palette
	ui.Text(keyText).Style(
		MonoMicroAttrs(t, keyText),
		s.Padding(2, 6),
		s.Radius(RadiusXS),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(Color(p.Outline)),
		s.TextColor(Color(p.TextSub)),
		s.NoWrap(true),
		s.NoShrink(true),
	)
}

func renderPaletteHint(t Tokens, keyText, caption string, bg s.Color, sep float32) {
	ui.Row().Style(s.Align(s.Center), s.Gap(4), s.NoShrink(true)).Children(func() {
		renderPaletteKeycap(t, keyText, bg, sep)
		ui.Text(caption).Style(
			ApplyUIFont(t.UIFont),
			s.FontSize(max(CompactFontSize(t.UIFont)-1, MicroFontMinSize)),
			s.TextColor(Color(t.Palette.TextSub)),
			s.NoWrap(true),
		)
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
