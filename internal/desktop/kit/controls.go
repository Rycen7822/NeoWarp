package kit

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type ButtonVariant uint8

const (
	ButtonSecondary ButtonVariant = iota
	ButtonPrimary
	ButtonGhost
	ButtonDanger
)

type ButtonProps struct {
	Tokens    Tokens
	Text      string
	Label     string
	Tooltip   string
	Icon      string
	IconSize  float32
	Variant   ButtonVariant
	Compact   bool
	Disabled  bool
	KeepFocus bool
	OnClick   func()
}

type SegmentedOption struct {
	ID       string
	Label    string
	A11y     string
	Icon     string
	Disabled bool
}

type SegmentedProps struct {
	Tokens    Tokens
	Label     string
	Options   []SegmentedOption
	Selected  string
	KeepFocus bool
	Compact   bool
	OnSelect  func(id string)
}

type SelectOption struct {
	ID       string
	Label    string
	Subtitle string
	Icon     string
	Disabled bool
}

type SelectFieldProps struct {
	Tokens      Tokens
	Label       string
	Placeholder string
	SelectedID  string
	Options     []SelectOption
	Filterable  bool
	MaxWidth    float32
	PopoverW    float32
	OnSelect    func(id string)
}

type EmptyStateProps struct {
	Tokens      Tokens
	Icon        string
	Title       string
	Description string
	ActionText  string
	ActionLabel string
	ActionIcon  string
	OnAction    func()
	Centered    bool
}

func FocusRing(t Tokens) s.Attr {
	return s.FocusVisible(s.BorderColor(Color(ResolveTokens(t).Palette.Raw.Accent)))
}

func Button(props ButtonProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	r := t.Ruler
	padV, padH := float32(6), float32(12)
	if props.Compact {
		padV, padH = 4, 9
	}
	if props.Text == "" && props.Icon != "" {
		padV, padH = 5, 6
	}
	radius := float32(r.ControlRadius) + 2
	sep := float32(r.PanelSeparatorWidth)

	var bg, border, fg, hoverBg s.Color
	switch props.Variant {
	case ButtonPrimary:
		bg = Color(p.Raw.Accent)
		border = Color(p.Raw.Accent)
		fg = Color(p.AccentText)
		hoverBg = Color(p.Raw.Accent).Alpha(0.88)
	case ButtonGhost:
		bg = s.Transparent
		border = s.Transparent
		fg = Color(p.TextSub)
		hoverBg = Color(p.Surface2)
	case ButtonDanger:
		bg = Color(p.Surface2)
		border = Color(p.StatusError).Alpha(0.55)
		fg = Color(p.StatusError)
		hoverBg = Color(p.StatusError).Alpha(0.14)
	default:
		bg = Color(p.Surface2)
		border = Color(p.Outline)
		fg = Color(p.TextMain)
		hoverBg = Color(p.Surface3)
	}

	attrs := []s.Attr{
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Gap(5),
		s.Padding(padV, padH),
		s.Radius(radius),
		s.Background(bg),
		s.BorderWidth(sep),
		s.BorderColor(border),
		s.TextColor(fg),
		s.NoShrink(true),
		FocusRing(t),
	}
	if props.Disabled {
		attrs = append(attrs, s.Opacity(0.45))
	} else {
		hoverAttrs := []s.Attr{s.Background(hoverBg)}
		if props.Variant == ButtonGhost {
			hoverAttrs = append(hoverAttrs, s.TextColor(Color(p.TextMain)))
		}
		attrs = append(attrs, s.Cursor(s.CursorPointer), s.Hover(hoverAttrs...))
	}

	a11y := props.Label
	if a11y == "" {
		a11y = props.Text
	}
	el := ui.Row().Role(ui.RoleButton).Label(a11y).Style(attrs...)
	if props.Tooltip != "" {
		el.Tooltip(props.Tooltip)
	}
	if props.KeepFocus {
		el.KeepFocus()
	} else if !props.Disabled {
		el.Focusable()
	}
	if !props.Disabled && props.OnClick != nil {
		el.OnClick(props.OnClick)
	}
	el.Children(func() {
		if props.Icon != "" {
			sz := props.IconSize
			if sz <= 0 {
				sz = 13
			}
			icons.Render(props.Icon, sz)
		}
		if props.Text != "" {
			weight := s.Medium
			if props.Variant == ButtonGhost {
				weight = s.Regular
			}
			ui.Text(props.Text).Style(
				ApplyUIFont(t.UIFont),
				s.FontSize(CompactFontSize(t.UIFont)),
				s.FontWeight(weight),
				s.TextColor(fg),
				s.NoWrap(true),
			)
		}
	})
	return el
}

func SegmentedControl(props SegmentedProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	r := t.Ruler
	sep := float32(r.PanelSeparatorWidth)
	trackRadius := float32(r.ControlRadius) + 3
	itemRadius := float32(r.ControlRadius) + 1
	padV, padH := float32(4), float32(10)
	if props.Compact {
		padV, padH = 3, 8
	}

	track := ui.Row().Role(ui.RoleTabList).Label(props.Label).Style(
		s.Align(s.Center),
		s.Wrap(true),
		s.Gap(2),
		s.Padding(2),
		s.Radius(trackRadius),
		s.Background(Color(p.Raw.Background)),
		s.BorderWidth(sep),
		s.BorderColor(Color(p.Outline)),
	)
	track.Children(func() {
		for _, opt := range props.Options {
			item := opt
			active := item.ID == props.Selected
			a11y := item.A11y
			if a11y == "" {
				a11y = item.Label
			}
			bg := s.Transparent
			fg := Color(p.TextSub)
			border := s.Transparent
			weight := s.Regular
			if active {
				bg = Color(p.Surface3)
				fg = Color(p.TextMain)
				border = Color(p.Outline)
				weight = s.Medium
			}
			attrs := []s.Attr{
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Gap(5),
				s.Padding(padV, padH),
				s.Radius(itemRadius),
				s.Background(bg),
				s.BorderWidth(sep),
				s.BorderColor(border),
				s.TextColor(fg),
				s.NoShrink(true),
				FocusRing(t),
			}
			if item.Disabled {
				attrs = append(attrs, s.Opacity(0.45))
			} else if !active {
				attrs = append(attrs, s.Cursor(s.CursorPointer), s.Hover(
					s.Background(Color(p.Surface2)),
					s.TextColor(Color(p.TextMain)),
				))
			} else {
				attrs = append(attrs, s.Cursor(s.CursorPointer))
			}
			btn := ui.Row().Role(ui.RoleTab).Label(a11y).AccessSelected(active).Style(attrs...)
			if props.KeepFocus {
				btn.KeepFocus()
			} else if !item.Disabled {
				btn.Focusable()
			}
			if !item.Disabled && props.OnSelect != nil {
				btn.OnClick(func() { props.OnSelect(item.ID) })
			}
			btn.Children(func() {
				if item.Icon != "" {
					icons.Render(item.Icon, 12)
				}
				ui.Text(item.Label).Style(
					ApplyUIFont(t.UIFont),
					s.FontSize(CompactFontSize(t.UIFont)),
					s.FontWeight(weight),
					s.TextColor(fg),
					s.NoWrap(true),
				)
			})
		}
	})
	return track
}

func SelectField(props SelectFieldProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	r := t.Ruler
	sep := float32(r.PanelSeparatorWidth)
	openSig := ui.NewSignal(false).OwnedWrite()
	filterSig := ui.NewSignal("").OwnedWrite()

	selectedLabel := props.Placeholder
	selectedIcon := ""
	hasSelection := false
	for _, opt := range props.Options {
		if opt.ID == props.SelectedID {
			selectedLabel = opt.Label
			selectedIcon = opt.Icon
			hasSelection = true
			break
		}
	}
	if selectedLabel == "" {
		selectedLabel = "Select..."
	}

	triggerAttrs := []s.Attr{
		s.Width(s.Fill),
		s.MinWidth(0),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(6, 10),
		s.Radius(float32(r.ControlRadius) + 2),
		s.Background(Color(p.Raw.Background)),
		s.BorderWidth(sep),
		s.BorderColor(Color(p.Outline)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(Color(p.Surface2))),
		FocusRing(t),
	}
	if props.MaxWidth > 0 {
		triggerAttrs = append(triggerAttrs, s.MaxWidth(props.MaxWidth))
	}

	trigger := ui.Row().Role(ui.RoleButton).Label(props.Label).Focusable().Style(triggerAttrs...)
	trigger.OnClick(func() {
		next := !openSig.Peek()
		filterSig.Set("")
		openSig.Set(next)
	})
	trigger.Children(func() {
		if selectedIcon != "" {
			ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(selectedIcon, 13)
			})
		}
		fg := p.TextSub
		if hasSelection {
			fg = p.TextMain
		}
		ui.Text(selectedLabel).Style(
			ApplyUIFont(t.UIFont),
			s.FontSize(CompactFontSize(t.UIFont)),
			s.TextColor(Color(fg)),
			s.SingleLine(true),
			s.Grow(1),
			s.MinWidth(0),
		)
		ui.Box().Style(s.TextColor(Color(p.TextHint)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.ChevronDown, 12)
		})
	})

	showFilter := props.Filterable || len(props.Options) > 8
	ui.Show(openSig, func() {
		placement := ui.Placement{
			Side:       ui.SideBottom,
			Align:      s.Start,
			Offset:     4,
			MatchWidth: props.PopoverW <= 0,
		}
		ui.AttachTo(trigger, placement, func(panel ui.Element) {
			panelAttrs := []s.Attr{
				s.Padding(6),
				s.Gap(4),
				s.Radius(float32(r.PanelRadius) + 2),
				s.Background(Color(p.Surface1)),
				s.BorderWidth(sep),
				s.BorderColor(Color(p.Outline)),
				s.Shadow(s.BoxShadow{Y: 8, Blur: 24, Color: s.RGBA(0, 0, 0, 0.45)}),
				s.ZIndex(60),
			}
			if props.PopoverW > 0 {
				panelAttrs = append(panelAttrs, s.Width(props.PopoverW))
			}
			panel.Role(ui.RoleListBox).Label(props.Label + " options").KeepFocus().Style(panelAttrs...)

			if showFilter {
				in := ui.TextInput(filterSig).Placeholder("Filter...")
				in.Label("Filter " + props.Label)
				in.Style(InputAttrs(t, s.Padding(5, 8))...)
				in.OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyEscape {
						openSig.Set(false)
						return true
					}
					return false
				})
			}

			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(220),
				s.Overflow(s.Scroll),
				s.Gap(2),
			).Children(func() {
				ui.Dynamic(func() {
					q := strings.ToLower(strings.TrimSpace(filterSig.Get()))
					matched := 0
					for _, opt := range props.Options {
						item := opt
						if q != "" &&
							!strings.Contains(strings.ToLower(item.Label), q) &&
							!strings.Contains(strings.ToLower(item.Subtitle), q) &&
							!strings.Contains(strings.ToLower(item.ID), q) {
							continue
						}
						matched++
						selected := item.ID == props.SelectedID
						bg := s.Transparent
						if selected {
							bg = Color(p.Surface2)
						}
						rowAttrs := []s.Attr{
							s.Width(s.Fill),
							s.Align(s.Center),
							s.Gap(8),
							s.Padding(6, 8),
							s.Radius(float32(r.ControlRadius)),
							s.Background(bg),
						}
						if item.Disabled {
							rowAttrs = append(rowAttrs, s.Opacity(0.45))
						} else {
							rowAttrs = append(rowAttrs, s.Cursor(s.CursorPointer), s.Hover(s.Background(Color(p.Surface3))))
						}
						row := ui.Row().Role(ui.RoleOption).Label(item.Label).KeepFocus().Style(rowAttrs...)
						if !item.Disabled {
							row.OnClick(func() {
								openSig.Set(false)
								if props.OnSelect != nil {
									props.OnSelect(item.ID)
								}
							})
						}
						row.Children(func() {
							if item.Icon != "" {
								ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
									icons.Render(item.Icon, 13)
								})
							}
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
								weight := s.Regular
								if selected {
									weight = s.Medium
								}
								ui.Text(item.Label).Style(
									ApplyUIFont(t.UIFont),
									s.FontSize(CompactFontSize(t.UIFont)),
									s.FontWeight(weight),
									s.TextColor(Color(p.TextMain)),
									s.SingleLine(true),
								)
								if item.Subtitle != "" && item.Subtitle != item.Label {
									ui.Text(item.Subtitle).Style(
										ApplyUIFont(t.UIFont),
										s.FontSize(max(CompactFontSize(t.UIFont)-1, 10)),
										s.TextColor(Color(p.TextSub)),
										s.SingleLine(true),
									)
								}
							})
							if selected {
								ui.Box().Style(s.TextColor(Color(p.Raw.Accent)), s.NoShrink(true)).Children(func() {
									icons.Render(icons.Check, 13)
								})
							}
						})
					}
					if matched == 0 {
						ui.Text("No matching options").Style(
							ApplyUIFont(t.UIFont),
							s.FontSize(CompactFontSize(t.UIFont)),
							s.TextColor(Color(p.TextSub)),
							s.Padding(8, 6),
						)
					}
				})
			})
		})
	})

	return trigger
}

func StyleDialog(t Tokens, backdrop, panel ui.Element, label string, maxWidth float32) {
	t = ResolveTokens(t)
	p := t.Palette
	r := t.Ruler
	backdrop.Style(
		s.Position(s.Absolute),
		s.Insets(0),
		s.ZIndex(40),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(24),
		s.Background(s.RGBA(0, 0, 0, 0.62)),
	)
	panel.Role(ui.RoleDialog).Label(label).Style(
		s.Width(s.Fill),
		s.MaxWidth(maxWidth),
		s.MaxHeight(680),
		s.Padding(16, 20),
		s.Gap(12),
		s.Radius(float32(r.PanelRadius)+4),
		s.Background(Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(Color(p.Outline)),
		s.Shadow(s.BoxShadow{Y: 16, Blur: 40, Color: s.RGBA(0, 0, 0, 0.55)}),
		s.Overflow(s.Clip),
	)
}

func DialogHeader(t Tokens, iconName, title, closeLabel string, onClose func()) {
	t = ResolveTokens(t)
	p := t.Palette
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 0, 4, 0),
		s.NoShrink(true),
	).Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, 16)
			})
		}
		ui.Text(title).Style(
			ApplyUIFont(t.UIFont),
			s.FontSize(t.UIFont.Size+1),
			s.FontWeight(s.Semibold),
			s.TextColor(Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
		)
		Button(ButtonProps{
			Tokens:   t,
			Label:    closeLabel,
			Icon:     icons.Close,
			IconSize: 13,
			Variant:  ButtonGhost,
			Compact:  true,
			OnClick:  onClose,
		})
	})
}

func DialogFooter(t Tokens, left func(), right func()) {
	t = ResolveTokens(t)
	p := t.Palette
	r := t.Ruler
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(12, 0, 0, 0),
		s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
		s.BorderColor(Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		if left != nil {
			left()
		}
		ui.Spacer()
		if right != nil {
			right()
		}
	})
}

func FieldLabel(t Tokens, text string) {
	t = ResolveTokens(t)
	ui.Text(text).Style(
		ApplyUIFont(t.UIFont),
		s.FontSize(CompactFontSize(t.UIFont)),
		s.FontWeight(s.Medium),
		s.TextColor(Color(t.Palette.TextSub)),
		s.NoWrap(true),
	)
}

func InputAttrs(t Tokens, extra ...s.Attr) []s.Attr {
	t = ResolveTokens(t)
	p := t.Palette
	r := t.Ruler
	attrs := []s.Attr{
		ApplyUIFont(t.UIFont),
		s.FontSize(CompactFontSize(t.UIFont)),
		s.Width(s.Fill),
		s.MinWidth(0),
		s.Padding(7, 10),
		s.Radius(float32(r.ControlRadius) + 2),
		s.Background(Color(p.Raw.Background)),
		s.TextColor(Color(p.TextMain)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(Color(p.Outline)),
		s.Focused(s.BorderColor(Color(p.Raw.Accent))),
	}
	return append(attrs, extra...)
}

func EmptyState(props EmptyStateProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	p := t.Palette
	align := s.Start
	pad := s.Padding(12, 8)
	if props.Centered {
		align = s.Center
		pad = s.Padding(24, 16)
	}
	col := ui.Column().Role(ui.RoleStatus).Style(
		s.Width(s.Fill),
		s.Align(align),
		s.Gap(8),
		pad,
	)
	col.Children(func() {
		if props.Icon != "" {
			ui.Box().Style(
				s.Size(34),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(10),
				s.Background(Color(p.Surface2)),
				s.TextColor(Color(p.TextSub)),
			).Children(func() {
				icons.Render(props.Icon, 16)
			})
		}
		if props.Title != "" {
			ui.Text(props.Title).Style(
				ApplyUIFont(t.UIFont),
				s.FontWeight(s.Medium),
				s.TextColor(Color(p.TextMain)),
			)
		}
		if props.Description != "" {
			ui.Text(props.Description).Style(
				ApplyUIFont(t.UIFont),
				s.FontSize(CompactFontSize(t.UIFont)),
				s.TextColor(Color(p.TextSub)),
			)
		}
		if props.ActionText != "" && props.OnAction != nil {
			Button(ButtonProps{
				Tokens:  t,
				Text:    props.ActionText,
				Label:   props.ActionLabel,
				Icon:    props.ActionIcon,
				Variant: ButtonSecondary,
				Compact: true,
				OnClick: props.OnAction,
			})
		}
	})
	return col
}
