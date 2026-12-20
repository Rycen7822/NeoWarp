package kit

import (
	"cmp"
	"fmt"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// FindMatchState captures the live search match status displayed by FindBar.
type FindMatchState struct {
	// Current is the 1-based active match index (0 when no match is selected).
	Current int
	Total   int
	// Searching indicates an asynchronous search scan is still running.
	Searching bool
	// Invalid indicates the current query failed validation (e.g. bad regex).
	Invalid bool
}

type FindBarState struct {
	Open          *ui.Signal[bool]
	Query         *ui.Signal[string]
	CaseSensitive *ui.Signal[bool]
	UseRegex      *ui.Signal[bool]
	Match         *ui.Signal[FindMatchState]
}

func NewFindBarState() *FindBarState {
	return &FindBarState{
		Open:          ui.NewSignal(false),
		Query:         ui.NewSignal(""),
		CaseSensitive: ui.NewSignal(false),
		UseRegex:      ui.NewSignal(false),
		Match:         ui.NewSignal(FindMatchState{}),
	}
}

func (st *FindBarState) IsOpen() bool {
	return st != nil && st.Open != nil && st.Open.Peek()
}

func (st *FindBarState) SetOpen(open bool) {
	if st != nil && st.Open != nil {
		st.Open.Set(open)
	}
}

func (st *FindBarState) Toggle() bool {
	if st == nil || st.Open == nil {
		return false
	}
	next := !st.Open.Peek()
	st.Open.Set(next)
	return next
}

func (st *FindBarState) SetQuery(q string) {
	if st != nil && st.Query != nil {
		st.Query.Set(q)
	}
}

func (st *FindBarState) ToggleCaseSensitive() bool {
	if st == nil || st.CaseSensitive == nil {
		return false
	}
	next := !st.CaseSensitive.Peek()
	st.CaseSensitive.Set(next)
	return next
}

func (st *FindBarState) ToggleRegex() bool {
	if st == nil || st.UseRegex == nil {
		return false
	}
	next := !st.UseRegex.Peek()
	st.UseRegex.Set(next)
	return next
}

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

	RenderPrev  func()
	RenderNext  func()
	RenderClose func()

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

	barLabel := cmp.Or(props.Label, "Find")
	placeholder := cmp.Or(props.Placeholder, "Find...")
	caseLabel := cmp.Or(props.CaseLabel, "Match case")
	regexLabel := cmp.Or(props.RegexLabel, "Use regex")
	prevLabel := cmp.Or(props.PrevLabel, "Prev")
	nextLabel := cmp.Or(props.NextLabel, "Next")
	closeLabel := cmp.Or(props.CloseLabel, "Close")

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
		case (key == ui.KeyEnter || key == ui.KeyF3) && (mods == 0 || mods == ui.Shift),
			key == ui.KeyG && (mods == ui.Cmd || mods == ui.Cmd|ui.Shift):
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
			sep := float32(r.PanelSeparatorWidth)

			var in *ui.TextInputElement
			ui.Row().Style(s.Dynamic(func() s.Attr {
				invalid := state.Match.Get().Invalid
				borderCol := Color(p.Outline)
				focusCol := AccentFill(p)
				if invalid {
					danger := Color(p.UIDangerText(p.Raw.Background))
					borderCol = danger
					focusCol = danger
				}
				inputBg := Color(p.Raw.Background)
				if p.Raw.IsLight {
					inputBg = ElevatedSurface(p)
				}
				return s.Of(
					s.Grow(1),
					s.MinWidth(inputMinW),
					s.MaxWidth(inputMaxW),
					s.Height(ControlHeight),
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(0, 8),
					s.Radius(RadiusMD),
					s.Background(inputBg),
					s.BorderWidth(sep),
					s.BorderColor(borderCol),
					s.FocusWithin(s.BorderColor(focusCol)),
				)
			})).Children(func() {
				ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Search, 15)
				})
				in = ui.TextInput(state.Query).Placeholder(placeholder)
				in.Label(barLabel+" query").FocusRing(false).Style(
					ApplyUIFont(t.UIFont),
					s.Grow(1),
					s.MinWidth(0),
					s.Background(s.Transparent),
					s.TextColor(Color(p.TextMain)),
					s.BorderWidth(0),
				)
			})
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

			ui.Show(func() bool { return state.Query.Get() != "" }, func() {
				TabularText(func() string {
					text := FormatFindMatchCounter(state.Query.Get(), state.Match.Get())
					if text == "Invalid" {
						return t.T(i18n.KeyKitFindInvalid)
					}
					return text
				}, s.Dynamic(func() s.Attr {
					fg := p.TextSub
					if state.Match.Get().Invalid {
						fg = p.UIDangerText(p.Surface1)
					}
					return s.Of(
						MonoMicroAttrs(t, "0/0"),
						s.Padding(0, 4),
						s.MinWidth(32),
						s.TextColor(Color(fg)),
					)
				})).Role(ui.RoleStatus)
			})

			noMatches := func() bool {
				return state.Match.Get().Total <= 0
			}
			renderFindAction(t, prevLabel, noMatches, invokePrev, props.RenderPrev)
			renderFindAction(t, nextLabel, noMatches, invokeNext, props.RenderNext)
			ui.Spacer()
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
	accent := AccentFill(p)
	btn := ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Checked(active.Get).
		Style(s.Dynamic(func() s.Attr {
			bg := s.Transparent
			fg := Color(p.TextSub)
			hoverBg := Color(p.Surface2)
			hoverFg := Color(p.TextMain)
			pressedBg := Color(p.Surface3)
			if active.Get() {
				bg = accent.Alpha(0.18)
				fg = accent
				hoverBg = accent.Alpha(0.26)
				hoverFg = accent
				pressedBg = accent.Alpha(0.32)
			}
			return s.Of(
				s.MinWidth(float32(r.IconButtonSize)),
				s.Height(float32(r.IconButtonSize)),
				s.Padding(0, gapSmall(r)),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(RadiusSM),
				s.Background(bg),
				s.TextColor(fg),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(hoverBg), s.TextColor(hoverFg)),
				s.Pressed(s.Background(pressedBg)),
				FocusRingShadow(t),
				s.NoShrink(true),
			)
		})).
		OnClick(onToggle)
	btn.Children(func() {
		ui.Text(glyph).Style(s.Dynamic(func() s.Attr {
			weight := s.Medium
			if active.Get() {
				weight = s.Semibold
			}
			return s.Of(
				MonoMicroAttrs(t, glyph),
				s.FontWeight(weight),
				s.NoWrap(true),
			)
		}))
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
		Style(s.Dynamic(func() s.Attr {
			isOff := disabled != nil && disabled()
			attrs := []s.Attr{
				s.MinWidth(float32(r.IconButtonSize)),
				s.Height(float32(r.IconButtonSize)),
				s.Padding(0, gapSmall(r)),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(RadiusSM),
				s.Background(s.Transparent),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(s.Transparent),
				FocusRing(t),
				s.NoShrink(true),
			}
			if isOff {
				attrs = append(attrs, s.TextColor(Color(p.TextHint)), s.Opacity(0.75))
			} else {
				attrs = append(
					attrs,
					s.TextColor(Color(p.TextSub)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(Color(p.Surface2)), s.TextColor(Color(p.TextMain))),
					s.Pressed(s.Background(Color(p.Surface3))),
				)
			}
			return s.Of(attrs...)
		})).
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
			s.NoWrap(true),
		)
	})
}
