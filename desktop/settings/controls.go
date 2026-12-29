package settings

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const controlHeight float32 = kit.ControlHeight

type selectOption struct {
	value string
	label string
}

func controlSurfaceColors(p theme.DerivedPalette) (bg, hoverBg s.Color) {
	if p.Raw.IsLight {
		return kit.ElevatedSurface(p), kit.Color(p.Surface1)
	}
	return kit.Color(p.Surface1), kit.Color(p.Surface2)
}

func renderSelect(
	tokens kit.Tokens,
	label string,
	width float32,
	currentVal string,
	options []selectOption,
	onChange func(string),
) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	bg, hoverBg := controlSurfaceColors(p)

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
		s.Height(controlHeight),
		s.Padding(0, 10, 0, 12),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(8),
		s.Radius(kit.RadiusMD),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Hover(s.Background(hoverBg)),
		kit.FocusRing(tokens),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		ui.Text(display).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(kit.CompactFontSize(tokens.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.ChevronDown, 15)
		})
	})

	sel.Popup(func(panel ui.Element) {
		stylePopupPanel(panel, tokens, width)
		_, itemHover := popupSurfaceColors(p)
		for _, opt := range options {
			ov := opt.value
			ol := opt.label
			selected := ov == currentVal
			sel.Item(ov).Label(ol).FocusRing(false).OnClick(func() {
				if onChange != nil && ov != currentVal {
					onChange(ov)
				}
			}).Style(
				popupItemStyle(tokens, selected, s.Focused(s.Background(itemHover))),
			).Children(func() {
				renderPopupItemContent(tokens, ol, selected)
			})
		}
	})
}

func popupSurfaceColors(p theme.DerivedPalette) (panelBg, itemHover s.Color) {
	if p.Raw.IsLight {
		return kit.Color(p.UIElevatedSurface()), kit.Color(p.Surface2)
	}
	return kit.Color(p.UIElevatedSurface()), kit.Color(p.Surface3)
}

func stylePopupPanel(panel ui.Element, tokens kit.Tokens, width float32) {
	p := tokens.Palette
	r := tokens.Ruler
	panelBg, _ := popupSurfaceColors(p)
	panel.Style(
		s.MinWidth(width),
		s.MaxWidth(max(width+100, 360)),
		s.MaxHeight(320),
		s.Overflow(s.Scroll),
		s.Padding(4),
		s.Gap(2),
		s.Radius(kit.RadiusLG),
		s.Background(panelBg),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.PopoverBorder(p)),
		kit.PopoverShadow(p),
		kit.PopoverMotion(ui.SideBottom, s.Start),
	)
}

func popupItemStyle(tokens kit.Tokens, selected bool, activeAttr s.Attr) s.Attr {
	p := tokens.Palette
	_, itemHover := popupSurfaceColors(p)
	restBg := s.Transparent
	if selected {
		if p.Raw.IsLight {
			restBg = kit.Color(p.Surface1)
		} else {
			restBg = kit.Color(p.Surface3).Alpha(0.65)
		}
	}
	return s.Of(
		s.Width(s.Fill),
		s.MinHeight(30),
		s.Padding(5, 10),
		s.Align(s.Center),
		s.Gap(8),
		s.Radius(kit.RadiusSM),
		s.Background(restBg),
		s.Cursor(s.CursorPointer),
		activeAttr,
		s.Hover(s.Background(itemHover)),
	)
}

func renderPopupItemContent(tokens kit.Tokens, label string, selected bool) {
	p := tokens.Palette
	ui.Box().Style(
		s.Width(16),
		s.Height(16),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.TextColor(kit.AccentFill(p)),
		s.NoShrink(true),
	).Children(func() {
		if selected {
			icons.Render(icons.Check, kit.IconSizeMicro)
		}
	})
	weight := s.Regular
	if selected {
		weight = s.Medium
	}
	ui.Text(label).Style(
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(kit.CompactFontSize(tokens.UIFont)),
		s.FontWeight(weight),
		s.TextColor(kit.Color(p.TextMain)),
		s.SingleLine(true),
	)
}

func renderFontCombobox(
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
	bg, hoverBg := controlSurfaceColors(p)

	textSig := ui.NewSignal(currentDisplay)
	ui.Box().Style(
		s.Position(s.Relative),
		s.Width(width),
		s.Height(controlHeight),
		s.NoShrink(true),
	).Children(func() {
		cb := ui.ComboboxBase(textSig)
		cb.Input.
			AutoComplete(ui.AutoCompleteList).
			Label(label).
			FocusRing(false).
			Style(
				s.Width(width),
				s.Height(controlHeight),
				s.Padding(0, 30, 0, 12),
				s.Radius(kit.RadiusMD),
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.Background(bg),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
				s.Hover(s.Background(hoverBg)),
				s.Focused(s.BorderColor(kit.AccentFill(p))),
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
			stylePopupPanel(panel, tokens, width)
			_, itemHover := popupSurfaceColors(p)
			matches := func() []string {
				return FilterFontOptions(optionsFn(), cb.Filter())
			}
			ui.For(matches, func(v string) string { return v }, func(opt string) {
				val := opt
				selected := val == currentDisplay
				cb.Item(val).Label(val).FocusRing(false).OnClick(func() {
					if onChange != nil && val != currentDisplay {
						onChange(val)
					}
				}).Style(
					popupItemStyle(tokens, selected, s.Checked(s.Background(itemHover))),
				).Children(func() {
					renderPopupItemContent(tokens, val, selected)
				})
			})
			cb.Empty(func() {
				ui.Text(emptyLabel).Style(
					s.Padding(10, 12),
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		})
		ui.Box().IgnoreInput(true).Style(
			s.Position(s.Absolute),
			s.Right(10),
			s.Top(0),
			s.Bottom(0),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.TextColor(kit.Color(p.TextSub)),
		).Children(func() {
			icons.Render(icons.ChevronDown, 15)
		})
	})
}

// FilterFontOptions filters families by query, ranking prefix matches ahead of substring matches.
func FilterFontOptions(all []string, rawQuery string) []string {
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

func renderCheckbox(tokens kit.Tokens, label string, checked bool, onClick func()) {
	p := tokens.Palette

	boxBg := s.Transparent
	boxBorder := kit.Color(p.TextSub)
	if checked {
		boxBg = kit.AccentFill(p)
		boxBorder = boxBg
	}
	ui.ButtonBase().Label(label).OnClick(onClick).Style(
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(4, 6),
		s.Radius(kit.RadiusSM),
		s.BorderWidth(0),
		s.Background(s.Transparent),
		s.Hover(s.Background(kit.Color(p.Surface1))),
		kit.FocusRingShadow(tokens),
		s.Cursor(s.CursorPointer),
		s.NoShrink(true),
	).Children(func() {
		ui.Box().Style(
			s.Size(18),
			s.Radius(kit.RadiusXS),
			s.BorderWidth(1.5),
			s.BorderColor(boxBorder),
			s.Background(boxBg),
			s.TextColor(kit.AccentOnFill(p)),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		).Children(func() {
			if checked {
				icons.Render(icons.Check, 13)
			}
		})
		ui.Text(label).Style(
			kit.ApplyUIFont(tokens.UIFont),
			s.FontSize(kit.CompactFontSize(tokens.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
			s.NoWrap(true),
		)
	})
}

func renderPasswordInput(
	tokens kit.Tokens,
	sig *ui.Signal[string],
	placeholder, label string,
	width float32,
	onSubmit func(),
) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	bg := kit.Color(p.Raw.Background)
	if p.Raw.IsLight {
		bg = kit.ElevatedSurface(p)
	}
	attrs := []s.Attr{
		s.Width(width),
		s.Height(controlHeight),
		s.Padding(0, 10),
		s.Radius(kit.RadiusMD),
		kit.ApplyUIFont(tokens.UIFont),
		s.FontSize(kit.CompactFontSize(tokens.UIFont)),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
		s.Focused(s.BorderColor(kit.AccentFill(p))),
		s.TextColor(kit.Color(p.TextMain)),
	}
	in := ui.TextInput(sig).Password(true)
	in.Placeholder(placeholder).Label(label).Style(attrs...)
	in.FocusRing(false)
	if onSubmit != nil {
		in.OnTextKey(func(k ui.TextKey) bool {
			if k.Key == ui.KeyEnter {
				onSubmit()
				return true
			}
			return false
		})
	}
}
