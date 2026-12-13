package kit

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// FindMatchState captures the live search match status displayed by FindBar.
type FindMatchState struct {
	// Current is the 1-based active match index (0 when no match is selected).
	Current int
	// Total is the total number of matches found.
	Total int
	// Searching indicates an asynchronous search scan is still running.
	Searching bool
	// Invalid indicates the current query failed validation (e.g. bad regex).
	Invalid bool
}

// FindBarState owns the reactive UI state of a native FindBar.
type FindBarState struct {
	Open          *ui.Signal[bool]
	Query         *ui.Signal[string]
	CaseSensitive *ui.Signal[bool]
	UseRegex      *ui.Signal[bool]
	Match         *ui.Signal[FindMatchState]
}

// NewFindBarState creates a closed FindBarState with empty query and toggles off.
func NewFindBarState() *FindBarState {
	return &FindBarState{
		Open:          ui.NewSignal(false),
		Query:         ui.NewSignal(""),
		CaseSensitive: ui.NewSignal(false),
		UseRegex:      ui.NewSignal(false),
		Match:         ui.NewSignal(FindMatchState{}),
	}
}

// IsOpen reports whether the FindBar is open.
func (st *FindBarState) IsOpen() bool {
	return st != nil && st.Open != nil && st.Open.Peek()
}

// SetOpen shows or hides the FindBar.
func (st *FindBarState) SetOpen(open bool) {
	if st != nil && st.Open != nil {
		st.Open.Set(open)
	}
}

// Toggle opens a closed FindBar or closes an open FindBar.
func (st *FindBarState) Toggle() bool {
	if st == nil || st.Open == nil {
		return false
	}
	next := !st.Open.Peek()
	st.Open.Set(next)
	return next
}

// SetQuery updates the FindBar query text.
func (st *FindBarState) SetQuery(q string) {
	if st != nil && st.Query != nil {
		st.Query.Set(q)
	}
}

// ToggleCaseSensitive flips case-sensitive matching and returns the new value.
func (st *FindBarState) ToggleCaseSensitive() bool {
	if st == nil || st.CaseSensitive == nil {
		return false
	}
	next := !st.CaseSensitive.Peek()
	st.CaseSensitive.Set(next)
	return next
}

// ToggleRegex flips regular expression matching and returns the new value.
func (st *FindBarState) ToggleRegex() bool {
	if st == nil || st.UseRegex == nil {
		return false
	}
	next := !st.UseRegex.Peek()
	st.UseRegex.Set(next)
	return next
}

// SetMatch updates the displayed match status.
func (st *FindBarState) SetMatch(m FindMatchState) {
	if st != nil && st.Match != nil {
		st.Match.Set(m)
	}
}

// IsFindShortcut reports whether (mods, key) is the platform find shortcut
// (Ctrl+F on Windows/Linux, Cmd+F on macOS via MyGo's ui.Cmd modifier).
func IsFindShortcut(mods ui.Modifiers, key ui.Key) bool {
	return key == ui.KeyF && mods == ui.Cmd
}

// FormatFindMatchCounter formats the tabular "current/total" indicator for
// FindBar. Returns "" when query is empty, "Invalid" on invalid regex, "..."
// while searching with zero hits yet, and "current/total" otherwise.
func FormatFindMatchCounter(query string, m FindMatchState) string {
	if query == "" {
		return ""
	}
	if m.Invalid {
		return "Invalid"
	}
	if m.Total <= 0 {
		if m.Searching {
			return "..."
		}
		return "0/0"
	}
	cur := clampInt(m.Current, 0, m.Total)
	return fmt.Sprintf("%d/%d", cur, m.Total)
}

// FindBarProps configures the native NeoWarp FindBar primitive.
type FindBarProps struct {
	Tokens Tokens
	State  *FindBarState

	// Optional localized labels (defaults to English when empty).
	Label       string
	Placeholder string
	CaseLabel   string
	RegexLabel  string
	PrevLabel   string
	NextLabel   string
	CloseLabel  string

	// Optional icon render callbacks.
	RenderPrev  func()
	RenderNext  func()
	RenderClose func()

	// Search lifecycle callbacks.
	OnQueryChange func(query string, caseSensitive, useRegex bool)
	OnNext        func()
	OnPrev        func()
	OnClose       func()

	// BindShortcut registers Ctrl+F / Cmd+F in the current view scope to open
	// and focus the FindBar.
	BindShortcut bool
}

type findQuerySpec struct {
	query         string
	caseSensitive bool
	useRegex      bool
}

// FindBar renders a native ruler-sized search bar with query input, case-sensitive
// and regex toggles, OpenType "tnum" current/total match counter, and
// prev/next/close actions.
func FindBar(props FindBarProps) {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	state := props.State
	if state == nil {
		state = NewFindBarState()
	}

	barLabel := props.Label
	if barLabel == "" {
		barLabel = "Find"
	}
	placeholder := props.Placeholder
	if placeholder == "" {
		placeholder = "Find..."
	}
	caseLabel := props.CaseLabel
	if caseLabel == "" {
		caseLabel = "Match case"
	}
	regexLabel := props.RegexLabel
	if regexLabel == "" {
		regexLabel = "Use regex"
	}
	prevLabel := props.PrevLabel
	if prevLabel == "" {
		prevLabel = "Prev"
	}
	nextLabel := props.NextLabel
	if nextLabel == "" {
		nextLabel = "Next"
	}
	closeLabel := props.CloseLabel
	if closeLabel == "" {
		closeLabel = "Close"
	}

	var focusInput func()
	openFind := func() {
		wasOpen := state.Open.Peek()
		state.Open.Set(true)
		if wasOpen && focusInput != nil {
			focusInput()
		}
	}
	closeFind := func() {
		state.Open.Set(false)
		if props.OnClose != nil {
			props.OnClose()
		}
	}
	invokeNext := func() {
		if props.OnNext != nil {
			props.OnNext()
		}
	}
	invokePrev := func() {
		if props.OnPrev != nil {
			props.OnPrev()
		}
	}
	handleKey := func(mods ui.Modifiers, key ui.Key) bool {
		switch {
		case key == ui.KeyEscape && mods == 0:
			closeFind()
			return true
		case key == ui.KeyEnter && (mods == 0 || mods == ui.Shift):
			if mods&ui.Shift != 0 {
				invokePrev()
			} else {
				invokeNext()
			}
			return true
		case key == ui.KeyF3 && (mods == 0 || mods == ui.Shift):
			if mods&ui.Shift != 0 {
				invokePrev()
			} else {
				invokeNext()
			}
			return true
		case key == ui.KeyG && (mods == ui.Cmd || mods == ui.Cmd|ui.Shift):
			if mods&ui.Shift != 0 {
				invokePrev()
			} else {
				invokeNext()
			}
			return true
		default:
			return false
		}
	}

	if props.BindShortcut {
		ui.Shortcut(ui.Cmd, ui.KeyF, openFind)
	}

	ui.Show(state.Open, func() {
		ui.Watch(func() findQuerySpec {
			return findQuerySpec{
				query:         state.Query.Get(),
				caseSensitive: state.CaseSensitive.Get(),
				useRegex:      state.UseRegex.Get(),
			}
		}, func(cur, _ findQuerySpec) {
			if props.OnQueryChange != nil {
				props.OnQueryChange(cur.query, cur.caseSensitive, cur.useRegex)
			}
		})
		ui.OnCleanup(func() { focusInput = nil })

		bar := ui.Row().Role(ui.RoleToolbar).Label(barLabel).Style(
			s.Width(s.Fill),
			s.Height(float32(r.PanelHeaderHeight)),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Gap(gapSmall(r)),
			s.Padding(0, gapMedium(r)),
			s.Background(Color(p.Surface1)),
			s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
			s.BorderColor(Color(p.Outline)),
		)
		bar.OnKey(func(k ui.KeyEvent) bool {
			return handleKey(k.Mods, k.Key)
		})

		bar.Children(func() {
			inputMinW := float32(r.SidebarMinWidth) / 2
			inputMaxW := float32(r.SidebarDefaultWidth)

			in := ui.TextInput(state.Query).Placeholder(placeholder)
			in.Label(barLabel + " query")
			in.Style(s.Dynamic(func() s.Attr {
				borderCol := p.Outline
				if state.Match.Get().Invalid {
					borderCol = p.StatusError
				}
				return s.Of(
					ApplyUIFont(t.UIFont),
					s.Grow(1),
					s.MinWidth(inputMinW),
					s.MaxWidth(inputMaxW),
					s.Height(float32(r.IconButtonSize)),
					s.Padding(0, gapMedium(r)),
					s.Radius(float32(r.ControlRadius)),
					s.Background(Color(p.Raw.Background)),
					s.TextColor(Color(p.TextMain)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(Color(borderCol)),
				)
			}))
			in.OnTextKey(func(k ui.TextKey) bool {
				return handleKey(k.Mods, k.Key)
			})
			in.Focus()
			focusInput = func() { in.Focus() }

			renderFindToggle(t, "Aa", caseLabel, state.CaseSensitive, func() {
				state.ToggleCaseSensitive()
			})
			renderFindToggle(t, ".*", regexLabel, state.UseRegex, func() {
				state.ToggleRegex()
			})

			counterMinW := float32(r.IconButtonSize) * 2
			TabularText(func() string {
				return FormatFindMatchCounter(state.Query.Get(), state.Match.Get())
			}, s.Dynamic(func() s.Attr {
				fg := p.TextSub
				if state.Match.Get().Invalid {
					fg = p.StatusError
				}
				return s.Of(
					ApplyUIFont(t.UIFont),
					s.FontSize(CompactFontSize(t.UIFont)),
					s.MinWidth(counterMinW),
					s.TextColor(Color(fg)),
				)
			})).Role(ui.RoleStatus)

			noMatches := func() bool {
				return state.Match.Get().Total <= 0
			}
			renderFindAction(t, prevLabel, noMatches, invokePrev, props.RenderPrev)
			renderFindAction(t, nextLabel, noMatches, invokeNext, props.RenderNext)
			renderFindAction(t, closeLabel, nil, closeFind, props.RenderClose)
		})
	})
}

func renderFindToggle(
	t Tokens,
	glyph string,
	label string,
	active *ui.Signal[bool],
	onToggle func(),
) {
	r := t.Ruler
	p := t.Palette
	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Checked(active.Get).
		Style(s.Dynamic(func() s.Attr {
			bg := s.Transparent
			border := Color(p.Outline)
			fg := p.TextSub
			if active.Get() {
				bg = Color(p.AccentOverlay)
				border = Color(p.Raw.Accent)
				fg = p.TextMain
			}
			return s.Of(
				s.MinWidth(float32(r.IconButtonSize)),
				s.Height(float32(r.IconButtonSize)),
				s.Padding(0, gapSmall(r)),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(float32(r.ControlRadius)),
				s.Background(bg),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(border),
				s.TextColor(Color(fg)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(Color(p.Surface2))),
				s.NoShrink(true),
			)
		})).
		OnClick(onToggle)
	btn.Children(func() {
		ui.Text(glyph).Style(
			ApplyUIFont(t.UIFont),
			s.FontSize(CompactFontSize(t.UIFont)),
			s.NoWrap(true),
		)
	})
}

func renderFindAction(
	t Tokens,
	label string,
	disabled func() bool,
	onClick func(),
	renderIcon func(),
) {
	r := t.Ruler
	p := t.Palette
	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Style(
			s.MinWidth(float32(r.IconButtonSize)),
			s.Height(float32(r.IconButtonSize)),
			s.Padding(0, gapMedium(r)),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(float32(r.ControlRadius)),
			s.Background(Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(Color(p.Outline)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(Color(p.Surface3))),
			s.Pressed(s.Background(Color(p.Neutral4))),
			s.NoShrink(true),
		).
		OnClick(onClick)
	if disabled != nil {
		btn.Disabled(disabled)
	}
	btn.Children(func() {
		if renderIcon != nil {
			renderIcon()
			return
		}
		ui.Text(label).Style(
			ApplyUIFont(t.UIFont),
			s.FontSize(CompactFontSize(t.UIFont)),
			s.TextColor(Color(p.TextMain)),
			s.NoWrap(true),
		)
	})
}
