package mathview

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

const (
	blockPadX float32 = 8.0
	blockPadY float32 = 6.0
)

// BlockProps configures BlockView for display-mode math rendering inside Chat,
// Bot, OpenUI, or declarative Markdown panels. Caller-provided labels allow
// localization without coupling mathview to internal/i18n.
type BlockProps struct {
	Tokens        kit.Tokens
	TeX           string
	FontSize      float32
	Ink           s.Color
	Plain         bool
	HideControls  bool
	InitialSource bool
	Label         string
	CopyLabel     string
	CopyTooltip   string
	SourceLabel   string
	SourceTooltip string
	RenderLabel   string
	RenderTooltip string
	OnCopy        func(tex string)
}

// ResolveSemanticColor resolves a LaTeX \color{...} token strictly against
// theme.DerivedPalette without hardcoded RGB literals. Unknown names fall back
// to fallback.
func ResolveSemanticColor(name string, pal theme.DerivedPalette, fallback s.Color) s.Color {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return fallback
	}
	bg := pal.Surface1
	if bg.A == 0 {
		bg = pal.Raw.Background
	}
	var candidate theme.RGBA
	switch key {
	case "red", "crimson", "danger", "error", "rose":
		candidate = pal.StatusError
	case "green", "emerald", "success", "teal":
		candidate = pal.StatusGreen
	case "yellow", "amber", "gold", "orange", "warning":
		candidate = pal.StatusWarning
	case "blue", "royalblue", "navy", "indigo", "accent", "primary":
		candidate = pal.UIAccentFill()
	case "cyan", "aqua", "sky":
		candidate = pal.Raw.ANSI.Normal.Cyan
	case "purple", "violet", "magenta", "pink":
		candidate = pal.Raw.ANSI.Normal.Magenta
	case "gray", "grey", "muted", "sub", "secondary":
		return kit.Color(pal.TextSub)
	case "fg", "text", "default", "black", "white":
		return fallback
	default:
		return fallback
	}
	if candidate.A == 0 {
		return fallback
	}
	if bg.A > 0 {
		candidate = theme.ForegroundColorWithMinimumContrast(candidate, bg, theme.MinContrastText)
	}
	return kit.Color(candidate)
}

// InlineObject builds a MyGo markdown.InlineObject for inline TeX math ready to
// plug directly into markdown.Options.InlineMath. It returns false when tex is
// malformed or incomplete so MyGo renders the raw TeX cleanly.
func InlineObject(tex string, size float32, ink s.Color, t kit.Tokens) (markdown.InlineObject, bool) {
	resolved := kit.ResolveTokensOrDefault(t)
	if size <= 0 {
		size = resolved.UIFont.Size
	}
	box, err := Layout(tex, size, false, resolved)
	if err != nil || box == nil || box.Width <= 0 {
		return markdown.InlineObject{}, false
	}
	if ink == (s.Color{}) {
		ink = kit.Color(resolved.Palette.TextMain)
	}
	pal := resolved.Palette
	return markdown.InlineObject{
		Width:  box.Width,
		Height: box.Height,
		Depth:  box.Depth,
		Draw: func(p *ui.Painter, r ui.Rect) {
			Paint(p, box, r.X, r.Y+box.Height, ink, pal)
		},
	}, true
}

// InlineView renders inline TeX math as a standalone MyGo element suitable for
// OpenUI Math(tex, inline=true). On parse error it falls back gracefully to
// monospace TeX text.
func InlineView(t kit.Tokens, tex string, size float32) ui.Element {
	resolved := kit.ResolveTokensOrDefault(t)
	if size <= 0 {
		size = resolved.UIFont.Size
	}
	trimmed := strings.TrimSpace(tex)
	ink := kit.Color(resolved.Palette.TextMain)
	box, err := Layout(trimmed, size, false, resolved)
	if err != nil || box == nil || box.Width <= 0 {
		return ui.Text(trimmed).Style(
			kit.ApplyTerminalFont(resolved.TerminalFont),
			s.FontSize(size),
			s.TextColor(ink),
			s.NoWrap(true),
		)
	}
	pal := resolved.Palette
	return ui.Box().Label("Inline math").Style(
		s.Width(box.Width),
		s.Height(box.Height+box.Depth),
		s.NoShrink(true),
	).Draw(func(p *ui.Painter, r ui.Rect) {
		Paint(p, box, r.X, r.Y+box.Height, ink, pal)
	})
}

// BlockView renders a display-mode math card with horizontal scroll, optional
// Source/Render toggle and Copy button, and automatic monospace TeX fallback
// when parsing fails.
func BlockView(props BlockProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	pal := t.Palette
	r := t.Ruler
	trimmed := strings.TrimSpace(props.TeX)

	fontSize := props.FontSize
	if fontSize <= 0 {
		fontSize = max(t.UIFont.Size*1.12, kit.UIFontMinSize)
	}

	ink := props.Ink
	if ink == (s.Color{}) {
		if props.Plain {
			ink = kit.Color(pal.TextSub)
		} else {
			ink = kit.Color(pal.TextMain)
		}
	}

	label := props.Label
	if label == "" {
		label = "Display math"
	}
	copyLabel := props.CopyLabel
	if copyLabel == "" {
		copyLabel = "Copy TeX"
	}
	copyTip := props.CopyTooltip
	if copyTip == "" {
		copyTip = copyLabel
	}
	sourceLabel := props.SourceLabel
	if sourceLabel == "" {
		sourceLabel = "Source"
	}
	sourceTip := props.SourceTooltip
	if sourceTip == "" {
		sourceTip = sourceLabel
	}
	renderLabel := props.RenderLabel
	if renderLabel == "" {
		renderLabel = "Render"
	}
	renderTip := props.RenderTooltip
	if renderTip == "" {
		renderTip = renderLabel
	}

	box, parseErr := Layout(trimmed, fontSize, true, t)
	canRender := parseErr == nil && box != nil && box.Width > 0

	showSource := ui.NewSignal(!canRender || props.InitialSource)
	copied := ui.NewSignal(false)

	c := ui.Current()
	var cancelCopy func()
	ui.OnCleanup(func() {
		if cancelCopy != nil {
			cancelCopy()
		}
	})

	sep := float32(r.PanelSeparatorWidth)
	padRight := float32(16)
	if !props.HideControls {
		padRight = 72
	}

	root := ui.Column().Group().Role(ui.RoleGroup).Label(label).Style(
		s.Width(s.Fill),
		s.Background(kit.Color(pal.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(pal.Outline)),
		s.Radius(kit.RadiusMD),
		s.Overflow(s.Clip),
	)

	root.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Padding(12, padRight, 12, 16),
			s.Overflow(s.ScrollX),
			s.Align(s.Center),
		).Children(func() {
			ui.Box().Style(
				s.Grow(1),
				s.Align(s.Center),
				s.Justify(s.Center),
			).Children(func() {
				ui.Show(showSource, func() {
					ui.Text(trimmed).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.TextColor(ink),
						s.NoWrap(true),
					)
				}, func() {
					canvasW := box.Width + blockPadX*2
					canvasH := box.Height + box.Depth + blockPadY*2
					ui.Box().Label("Rendered math").Style(
						s.Width(canvasW),
						s.Height(canvasH),
						s.NoShrink(true),
					).Draw(func(p *ui.Painter, rect ui.Rect) {
						Paint(p, box, rect.X+blockPadX, rect.Y+blockPadY+box.Height, ink, pal)
					})
				})
			})
		})

		if !props.HideControls {
			ui.Row().Style(
				s.Position(s.Absolute),
				s.Top(6),
				s.Right(8),
				s.Gap(4),
				s.Align(s.Center),
				s.Opacity(0),
				s.GroupHover(s.Opacity(1)),
				s.GroupFocusWithin(s.Opacity(1)),
				s.When(copied, s.Opacity(1)),
				s.When(showSource, s.Opacity(1)),
				kit.HoverOpacityMotion(),
			).Children(func() {
				if canRender {
					ui.Show(showSource, func() {
						kit.IconButton(kit.IconButtonProps{
							Tokens:   t,
							Label:    renderLabel,
							Tooltip:  renderTip,
							Size:     kit.IconButtonCompact,
							Icon:     icons.Eye,
							IconSize: kit.IconSizeMicro,
							OnClick: func() {
								showSource.Set(false)
							},
						})
					}, func() {
						kit.IconButton(kit.IconButtonProps{
							Tokens:   t,
							Label:    sourceLabel,
							Tooltip:  sourceTip,
							Size:     kit.IconButtonCompact,
							Icon:     icons.FileCode,
							IconSize: kit.IconSizeMicro,
							OnClick: func() {
								showSource.Set(true)
							},
						})
					})
				}

				kit.IconButton(kit.IconButtonProps{
					Tokens:  t,
					Label:   copyLabel,
					Tooltip: copyTip,
					Size:    kit.IconButtonCompact,
					OnClick: func() {
						if props.OnCopy != nil {
							props.OnCopy(trimmed)
						} else if c != nil {
							c.WriteClipboard(trimmed)
						}
						copied.Set(true)
						if cancelCopy != nil {
							cancelCopy()
						}
						if c != nil {
							cancelCopy = c.After(kit.CopyConfirmDuration, func() {
								copied.Set(false)
							})
						}
					},
					Content: func() {
						ui.Show(copied, func() {
							ui.Box().Style(
								s.Align(s.Center),
								s.Justify(s.Center),
								s.TextColor(kit.Color(pal.StatusGreen)),
								kit.IconSwapMotion(),
							).Children(func() {
								icons.Render(icons.Check, kit.IconSizeMicro)
							})
						}, func() {
							ui.Box().Style(
								s.Align(s.Center),
								s.Justify(s.Center),
								kit.IconSwapMotion(),
							).Children(func() {
								icons.Render(icons.Copy, kit.IconSizeMicro)
							})
						})
					},
				})
			})
		}
	})

	return root
}

// Paint draws box onto p with its left edge at baseX and mathematical baseline
// at baseY, resolving optional semantic \color commands against pal.
func Paint(p *ui.Painter, box *LayoutBox, baseX, baseY float32, ink s.Color, pal theme.DerivedPalette) {
	if p == nil || box == nil {
		return
	}
	for _, op := range box.ops {
		col := ink
		if op.colorName != "" {
			col = ResolveSemanticColor(op.colorName, pal, ink)
		}
		switch op.kind {
		case opText:
			paintTextOp(p, op, baseX, baseY, col)
		case opLine:
			p.Line(baseX+op.x, baseY+op.y, baseX+op.x1, baseY+op.y1, op.thickness, col)
		case opRectBorder:
			p.Border(ui.Rect{X: baseX + op.x, Y: baseY + op.y, W: op.w, H: op.h}, col, op.thickness, 2)
		case opRadical:
			paintRadicalOp(p, op, baseX, baseY, col)
		case opDelim:
			paintDelimOp(p, op, baseX, baseY, col)
		case opAccent:
			paintAccentOp(p, op, baseX, baseY, col)
		}
	}
}

func paintTextOp(p *ui.Painter, op drawOp, baseX, baseY float32, col s.Color) {
	attr := makeTextAttr(op.fontFamily, op.fontSize, op.bold, op.italic)
	tl := p.ShapeText(op.text, attr, 0)
	if tl == nil {
		return
	}
	baselineOffset := op.fontSize * 0.80
	if len(tl.Lines) > 0 {
		baselineOffset = tl.Lines[0].Baseline
	}
	p.Text(tl, baseX+op.x, baseY+op.y-baselineOffset, col)
}

func paintRadicalOp(p *ui.Painter, op drawOp, baseX, baseY float32, col s.Color) {
	x0 := baseX + op.x
	topY := baseY + op.y
	botY := topY + op.h
	midY := topY + op.h*0.56
	radW := op.w
	endX := baseX + op.x1

	var path ui.Path
	path.Cap(ui.RoundCap).Join(ui.RoundJoin)
	path.MoveTo(x0, midY+op.h*0.04)
	path.LineTo(x0+radW*0.20, midY-op.h*0.05)
	path.LineTo(x0+radW*0.46, botY)
	path.LineTo(x0+radW, topY)
	path.LineTo(endX, topY)
	p.StrokePath(&path, op.thickness, col)
}

func paintDelimOp(p *ui.Painter, op drawOp, baseX, baseY float32, col s.Color) {
	x0 := baseX + op.x
	y0 := baseY + op.y
	w := op.w
	h := op.h
	x1 := x0 + w
	y1 := y0 + h
	midX := x0 + w*0.5
	midY := y0 + h*0.5
	pad := max(w*0.14, 1.0)

	var path ui.Path
	path.Cap(ui.RoundCap).Join(ui.RoundJoin)

	switch op.delim {
	case DelimLParen:
		path.MoveTo(x1-pad, y0)
		path.CubeTo(x0+pad*0.4, y0+h*0.22, x0+pad*0.4, y1-h*0.22, x1-pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimRParen:
		path.MoveTo(x0+pad, y0)
		path.CubeTo(x1-pad*0.4, y0+h*0.22, x1-pad*0.4, y1-h*0.22, x0+pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimLBracket:
		path.MoveTo(x1-pad, y0)
		path.LineTo(x0+pad, y0)
		path.LineTo(x0+pad, y1)
		path.LineTo(x1-pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimRBracket:
		path.MoveTo(x0+pad, y0)
		path.LineTo(x1-pad, y0)
		path.LineTo(x1-pad, y1)
		path.LineTo(x0+pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimLBrace:
		arm := min(h*0.18, w*1.4)
		path.MoveTo(x1-pad, y0)
		path.CubeTo(midX, y0, midX, y0+arm, midX, y0+arm)
		path.LineTo(midX, midY-arm*0.7)
		path.CubeTo(midX, midY, x0+pad, midY, x0+pad, midY)
		path.CubeTo(midX, midY, midX, midY+arm*0.7, midX, midY+arm*0.7)
		path.LineTo(midX, y1-arm)
		path.CubeTo(midX, y1, x1-pad, y1, x1-pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimRBrace:
		arm := min(h*0.18, w*1.4)
		path.MoveTo(x0+pad, y0)
		path.CubeTo(midX, y0, midX, y0+arm, midX, y0+arm)
		path.LineTo(midX, midY-arm*0.7)
		path.CubeTo(midX, midY, x1-pad, midY, x1-pad, midY)
		path.CubeTo(midX, midY, midX, midY+arm*0.7, midX, midY+arm*0.7)
		path.LineTo(midX, y1-arm)
		path.CubeTo(midX, y1, x0+pad, y1, x0+pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimPipe:
		p.Line(midX, y0, midX, y1, op.thickness, col)
	case DelimDoublePipe:
		sep := max(w*0.24, 2.2)
		p.Line(midX-sep*0.5, y0, midX-sep*0.5, y1, op.thickness, col)
		p.Line(midX+sep*0.5, y0, midX+sep*0.5, y1, op.thickness, col)
	case DelimLAngle:
		path.MoveTo(x1-pad, y0)
		path.LineTo(x0+pad, midY)
		path.LineTo(x1-pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimRAngle:
		path.MoveTo(x0+pad, y0)
		path.LineTo(x1-pad, midY)
		path.LineTo(x0+pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimLFloor:
		path.MoveTo(x0+pad, y0)
		path.LineTo(x0+pad, y1)
		path.LineTo(x1-pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimRFloor:
		path.MoveTo(x1-pad, y0)
		path.LineTo(x1-pad, y1)
		path.LineTo(x0+pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimLCeil:
		path.MoveTo(x1-pad, y0)
		path.LineTo(x0+pad, y0)
		path.LineTo(x0+pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimRCeil:
		path.MoveTo(x0+pad, y0)
		path.LineTo(x1-pad, y0)
		path.LineTo(x1-pad, y1)
		p.StrokePath(&path, op.thickness, col)
	case DelimSlash:
		p.Line(x0+pad, y1, x1-pad, y0, op.thickness, col)
	case DelimBackslash:
		p.Line(x0+pad, y0, x1-pad, y1, op.thickness, col)
	}
}

func paintAccentOp(p *ui.Painter, op drawOp, baseX, baseY float32, col s.Color) {
	x0 := baseX + op.x
	y0 := baseY + op.y
	w := op.w
	h := op.h
	x1 := x0 + w
	y1 := y0 + h
	midX := x0 + w*0.5
	midY := y0 + h*0.5

	var path ui.Path
	path.Cap(ui.RoundCap).Join(ui.RoundJoin)

	switch op.accent {
	case AccentHat, AccentWideHat:
		path.MoveTo(x0, y1)
		path.LineTo(midX, y0)
		path.LineTo(x1, y1)
		p.StrokePath(&path, op.thickness, col)

	case AccentCheck:
		path.MoveTo(x0, y0)
		path.LineTo(midX, y1)
		path.LineTo(x1, y0)
		p.StrokePath(&path, op.thickness, col)

	case AccentBreve:
		path.MoveTo(x0, y0)
		path.QuadTo(midX, y1+h*0.35, x1, y0)
		p.StrokePath(&path, op.thickness, col)

	case AccentTilde, AccentWideTilde:
		path.MoveTo(x0, midY+h*0.18)
		path.CubeTo(x0+w*0.28, y0-h*0.25, x0+w*0.72, y1+h*0.25, x1, midY-h*0.18)
		p.StrokePath(&path, op.thickness, col)

	case AccentVec, AccentOverRightArrow:
		head := min(h*0.75, w*0.32)
		p.Line(x0, midY, x1, midY, op.thickness, col)
		path.MoveTo(x1-head, midY-head*0.65)
		path.LineTo(x1, midY)
		path.LineTo(x1-head, midY+head*0.65)
		p.StrokePath(&path, op.thickness, col)

	case AccentOverLeftArrow:
		head := min(h*0.75, w*0.32)
		p.Line(x0, midY, x1, midY, op.thickness, col)
		path.MoveTo(x0+head, midY-head*0.65)
		path.LineTo(x0, midY)
		path.LineTo(x0+head, midY+head*0.65)
		p.StrokePath(&path, op.thickness, col)

	case AccentOverBothArrow:
		head := min(h*0.75, w*0.26)
		p.Line(x0, midY, x1, midY, op.thickness, col)
		path.MoveTo(x0+head, midY-head*0.65)
		path.LineTo(x0, midY)
		path.LineTo(x0+head, midY+head*0.65)
		path.MoveTo(x1-head, midY-head*0.65)
		path.LineTo(x1, midY)
		path.LineTo(x1-head, midY+head*0.65)
		p.StrokePath(&path, op.thickness, col)

	case AccentAcute:
		p.Line(midX-w*0.20, y1, midX+w*0.22, y0, op.thickness, col)

	case AccentGrave:
		p.Line(midX-w*0.22, y0, midX+w*0.20, y1, op.thickness, col)

	case AccentRing:
		r := max(h*0.40, 1.3)
		path.Circle(midX, midY, r)
		p.StrokePath(&path, op.thickness, col)

	case AccentDot, AccentDDot, AccentDDDot:
		count := 1
		if op.accent == AccentDDot {
			count = 2
		} else if op.accent == AccentDDDot {
			count = 3
		}
		radius := max(h*0.42, 1.0)
		spacing := radius * 3.0
		startX := midX - spacing*float32(count-1)*0.5
		for i := 0; i < count; i++ {
			path.Circle(startX+float32(i)*spacing, midY, radius)
		}
		p.FillPath(&path, col)

	case AccentOverbrace:
		arm := min(w*0.20, h*1.8)
		path.MoveTo(x0, y1)
		path.CubeTo(x0, midY, x0+arm, midY, x0+arm, midY)
		path.LineTo(midX-arm*0.7, midY)
		path.CubeTo(midX, midY, midX, y0, midX, y0)
		path.CubeTo(midX, midY, midX+arm*0.7, midY, midX+arm*0.7, midY)
		path.LineTo(x1-arm, midY)
		path.CubeTo(x1, midY, x1, y1, x1, y1)
		p.StrokePath(&path, op.thickness, col)

	case AccentUnderbrace:
		arm := min(w*0.20, h*1.8)
		path.MoveTo(x0, y0)
		path.CubeTo(x0, midY, x0+arm, midY, x0+arm, midY)
		path.LineTo(midX-arm*0.7, midY)
		path.CubeTo(midX, midY, midX, y1, midX, y1)
		path.CubeTo(midX, midY, midX+arm*0.7, midY, midX+arm*0.7, midY)
		path.LineTo(x1-arm, midY)
		path.CubeTo(x1, midY, x1, y0, x1, y0)
		p.StrokePath(&path, op.thickness, col)
	}
}
