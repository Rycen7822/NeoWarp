package desktop

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type settingsSelectOption struct {
	value string
	label string
}

func renderSettingsSelect(
	tokens kit.Tokens,
	label string,
	width float32,
	currentVal string,
	options []settingsSelectOption,
	onChange func(string),
) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	display := currentVal
	for _, opt := range options {
		if opt.value == currentVal {
			display = opt.label
			break
		}
	}

	sig := ui.NewSignal(currentVal)
	sel := ui.SelectBase(sig)
	sel.Trigger.Label(label).Style(
		s.Width(width),
		s.Height(40),
		s.Padding(0, 12),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(10),
		s.Radius(rad),
		s.Background(kit.Color(p.Raw.Background)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Hover(s.Background(kit.Color(p.Surface1))),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(display).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.ChevronDown, float32(r.IconGlyphSize)-4)
		})
	})

	sel.Popup(func(panel ui.Element) {
		panel.Style(
			s.MinWidth(width),
			s.MaxWidth(max(width+100, 380)),
			s.MaxHeight(340),
			s.Overflow(s.Scroll),
			s.Padding(6),
			s.Gap(3),
			s.Radius(rad),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		)
		for _, opt := range options {
			ov := opt.value
			ol := opt.label
			sel.Item(ov).Label(ol).OnClick(func() {
				if onChange != nil && ov != currentVal {
					onChange(ov)
				}
			}).Style(
				s.Width(s.Fill),
				s.MinHeight(36),
				s.Padding(6, 12),
				s.Align(s.Center),
				s.Gap(10),
				s.Radius(rad),
				s.Cursor(s.CursorPointer),
				s.Focused(s.Background(kit.Color(p.Surface2))),
				s.Hover(s.Background(kit.Color(p.Surface2))),
			).Children(func() {
				check := ""
				if ov == currentVal {
					check = "\u2713"
				}
				ui.Text(check).Style(
					s.Width(16),
					s.NoShrink(true),
					kit.ApplyUIFont(tokens.UIFont),
					s.TextColor(kit.Color(p.Raw.Accent)),
				)
				ui.Text(ol).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
				)
			})
		}
	})
}

func renderSettingsFontCombobox(
	tokens kit.Tokens,
	label string,
	emptyLabel string,
	width float32,
	currentDisplay string,
	optionsFn func() []string,
	onChange func(string),
) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	rad := float32(r.ControlRadius)

	textSig := ui.NewSignal(currentDisplay)
	ui.Box().Style(
		s.Position(s.Relative),
		s.Width(width),
		s.Height(40),
		s.NoShrink(true),
	).Children(func() {
		cb := ui.ComboboxBase(textSig)
		cb.Input.
			AutoComplete(ui.AutoCompleteList).
			Label(label).
			Style(
				s.Width(width),
				s.Height(40),
				s.Padding(0, 32, 0, 12),
				s.Radius(rad),
				kit.ApplyUIFont(tokens.UIFont),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
				s.Hover(s.Background(kit.Color(p.Surface1))),
				s.TextColor(kit.Color(p.TextMain)),
			)
		cb.Input.OnFocus(func(on bool) {
			if on {
				cb.Input.SetTextSelection(0, len([]rune(textSig.Peek())))
				return
			}
			if textSig.Peek() != currentDisplay {
				textSig.Set(currentDisplay)
			}
		})
		cb.Popup(func(panel ui.Element) {
			panel.Style(
				s.MinWidth(width),
				s.MaxWidth(max(width+100, 380)),
				s.MaxHeight(340),
				s.Overflow(s.Scroll),
				s.Padding(6),
				s.Gap(3),
				s.Radius(rad),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
			)
			matches := func() []string {
				return filterFontOptions(optionsFn(), cb.Filter())
			}
			ui.For(matches, func(v string) string { return v }, func(opt string) {
				val := opt
				cb.Item(val).Label(val).OnClick(func() {
					if onChange != nil && val != currentDisplay {
						onChange(val)
					}
				}).Style(
					s.Width(s.Fill),
					s.MinHeight(36),
					s.Padding(6, 12),
					s.Align(s.Center),
					s.Gap(10),
					s.Radius(rad),
					s.Cursor(s.CursorPointer),
					s.Checked(s.Background(kit.Color(p.Surface2))),
					s.Hover(s.Background(kit.Color(p.Surface2))),
				).Children(func() {
					check := ""
					if val == currentDisplay {
						check = "\u2713"
					}
					ui.Text(check).Style(
						s.Width(16),
						s.NoShrink(true),
						kit.ApplyUIFont(tokens.UIFont),
						s.TextColor(kit.Color(p.Raw.Accent)),
					)
					ui.Text(val).Style(
						kit.ApplyUIFont(tokens.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
				})
			})
			cb.Empty(func() {
				ui.Text(emptyLabel).Style(
					s.Padding(8, 12),
					kit.ApplyUIFont(tokens.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		})
		ui.Box().IgnoreInput(true).Style(
			s.Position(s.Absolute),
			s.Right(11),
			s.Top(0),
			s.Bottom(0),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.TextColor(kit.Color(p.TextSub)),
		).Children(func() {
			icons.Render(icons.ChevronDown, float32(r.IconGlyphSize)-4)
		})
	})
}

func filterFontOptions(all []string, rawQuery string) []string {
	q := strings.ToLower(strings.TrimSpace(rawQuery))
	if q == "" {
		return all
	}
	var prefix, substr []string
	for _, item := range all {
		low := strings.ToLower(item)
		if strings.HasPrefix(low, q) {
			prefix = append(prefix, item)
		} else if strings.Contains(low, q) {
			substr = append(substr, item)
		}
	}
	return append(prefix, substr...)
}

func renderSettingsCheckbox(tokens kit.Tokens, label string, checked bool, onClick func()) {
	p := tokens.Palette
	r := tokens.Ruler
	rad := float32(r.ControlRadius)

	boxBg := s.Transparent
	boxBorder := kit.Color(p.TextSub)
	if checked {
		boxBg = kit.Color(p.Raw.Accent)
		boxBorder = kit.Color(p.Raw.Accent)
	}
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Align(s.Center),
		s.Gap(10),
		s.Padding(4, 6),
		s.Radius(rad),
		s.Background(s.Transparent),
		s.Hover(s.Background(kit.Color(p.Surface1))),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Size(19),
			s.Radius(4),
			s.BorderWidth(1.5),
			s.BorderColor(boxBorder),
			s.Background(boxBg),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			if checked {
				ui.Text("\u2713").Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(13),
					s.FontWeight(s.Bold),
					s.TextColor(kit.Color(p.Raw.Background)),
					s.NoWrap(true),
				)
			}
		})
		ui.Text(label).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(max(tokens.UIFont.Size-1, 12)),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
}
