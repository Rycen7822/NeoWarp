package kit

import (
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// IconButtonProps configures a square ruler-sized icon button derived from Tokens.
type IconButtonProps struct {
	Tokens     Tokens
	Label      string
	Tooltip    string
	Active     bool
	Size       float32
	Foreground theme.RGBA
	HoverBg    theme.RGBA
	PressedBg  theme.RGBA
	OnClick    func()
	Content    func()
}

// IconButtonStyle builds the base square icon button style attribute from Tokens.
func IconButtonStyle(t Tokens, bg s.Color, fg theme.RGBA, hoverAttrs ...s.Attr) s.Attr {
	t = ResolveTokens(t)
	r := t.Ruler
	p := t.Palette
	hover := make([]s.Attr, 0, len(hoverAttrs)+1)
	hover = append(hover, s.Background(Color(p.Surface2)))
	hover = append(hover, hoverAttrs...)
	return s.Of(
		s.Size(float32(r.IconButtonSize)),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(float32(r.ControlRadius)),
		s.Background(bg),
		s.TextColor(Color(fg)),
		s.Cursor(s.CursorPointer),
		s.Hover(hover...),
		s.Pressed(s.Background(Color(p.Surface3))),
		s.NoShrink(true),
	)
}

// IconButton renders a focusable square icon button sized to LayoutRuler.IconButtonSize
// (or Props.Size when > 0) with semantic hover and pressed feedback.
func IconButton(props IconButtonProps) ui.Element {
	t := ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette

	size := props.Size
	if size <= 0 {
		size = float32(r.IconButtonSize)
	}
	bg := s.Transparent
	fg := p.TextSub
	if props.Active {
		bg = Color(p.Surface2)
		fg = p.TextMain
	}
	if props.Foreground.A != 0 {
		fg = props.Foreground
	}
	hoverBg := p.Surface2
	if props.HoverBg.A != 0 {
		hoverBg = props.HoverBg
	}
	pressedBg := p.Surface3
	if props.PressedBg.A != 0 {
		pressedBg = props.PressedBg
	}

	btn := ui.ButtonBase().Style(
		s.Size(size),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(float32(r.ControlRadius)),
		s.Background(bg),
		s.TextColor(Color(fg)),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(Color(hoverBg))),
		s.Pressed(s.Background(Color(pressedBg))),
		s.NoShrink(true),
	)
	if props.Label != "" {
		btn.Label(props.Label)
	}
	if props.Tooltip != "" {
		btn.Tooltip(props.Tooltip)
	}
	if props.OnClick != nil {
		btn.OnClick(props.OnClick)
	}
	if props.Content != nil {
		btn.Children(props.Content)
	}
	return btn
}
