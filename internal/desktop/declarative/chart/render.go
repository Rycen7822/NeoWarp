package chart

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	dashSegmentDIP  float32 = 6.0
	dashGapDIP      float32 = 4.0
	legendSwatchDIP float32 = 12.0
)

// ChartState holds the reactive state, cached layout, hover hit, and optional
// decoded PNG/SVG fallback media for a native chart view.
type ChartState struct {
	mu           sync.Mutex
	tokens       kit.Tokens
	spec         ChartSpec
	hasSpec      bool
	opts         LayoutOptions
	layout       ChartLayout
	layoutErr    error
	hover        *HoverHit
	fallbackBMP  *ui.Bitmap
	fallbackSVG  *ui.SVG
	fallbackByte int64
	closed       bool

	revision *ui.Signal[uint64]
	hoverSig *ui.Signal[uint64]
}

func NewChartState(tokens kit.Tokens) *ChartState {
	tokens = kit.ResolveTokensOrDefault(tokens)
	return &ChartState{
		tokens:   tokens,
		revision: ui.NewSignal[uint64](1),
		hoverSig: ui.NewSignal[uint64](0),
	}
}

// SetTokens updates the active theme tokens and recomputes chart colors.
func (cs *ChartState) SetTokens(tokens kit.Tokens) {
	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		return
	}
	cs.tokens = kit.ResolveTokens(tokens)
	if cs.hasSpec {
		cs.layout, cs.layoutErr = ComputeLayout(cs.spec, cs.tokens.Palette, cs.opts)
	}
	cs.mu.Unlock()
	cs.bumpRevision()
}

func (cs *ChartState) SetSpec(spec ChartSpec, opts LayoutOptions) error {
	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		return nil
	}
	layout, err := ComputeLayout(spec, cs.tokens.Palette, opts)
	if err != nil {
		cs.layoutErr = err
		cs.mu.Unlock()
		cs.bumpRevision()
		return err
	}
	cs.spec = spec
	cs.hasSpec = true
	cs.opts = opts
	cs.layout = layout
	cs.layoutErr = nil
	cs.hover = nil
	cs.mu.Unlock()
	cs.bumpRevision()
	cs.bumpHover()
	return nil
}

func (cs *ChartState) Layout() (ChartLayout, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.layout, cs.layoutErr
}

// HasSpec reports whether a valid chart specification is currently loaded.
func (cs *ChartState) HasSpec() bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.hasSpec
}

// SetHoverAt performs hit-testing at chart-local (x, y) coordinates and updates
// the active HoverHit state.
func (cs *ChartState) SetHoverAt(x, y float32) (HoverHit, bool) {
	cs.mu.Lock()
	if cs.closed || !cs.hasSpec {
		cs.mu.Unlock()
		return HoverHit{}, false
	}
	hit, ok := cs.layout.HitTest(x, y, defaultHitRadiusDIP)
	if ok {
		hitCopy := hit
		cs.hover = &hitCopy
	} else {
		cs.hover = nil
	}
	cs.mu.Unlock()
	cs.bumpHover()
	return hit, ok
}

func (cs *ChartState) ClearHover() {
	cs.mu.Lock()
	if cs.hover == nil {
		cs.mu.Unlock()
		return
	}
	cs.hover = nil
	cs.mu.Unlock()
	cs.bumpHover()
}

func (cs *ChartState) Hovered() (HoverHit, bool) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.hover == nil {
		return HoverHit{}, false
	}
	return *cs.hover, true
}

// LoadFallbackArtifact verifies SHA-256 and decodes raw PNG or SVG bytes for
// the active ArtifactFallback card without any WebView involvement.
func (cs *ChartState) LoadFallbackArtifact(raw []byte) error {
	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		return nil
	}
	fb := cs.spec.ArtifactFallback
	cs.mu.Unlock()

	if fb == nil {
		return fmt.Errorf("%w: no artifact_fallback attached to chart", ErrInvalidChartSpec)
	}
	if err := fb.Validate(); err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	gotHex := hex.EncodeToString(sum[:])
	if gotHex != fb.SHA256 {
		return fmt.Errorf("%w: artifact sha256 mismatch: got %s want %s", ErrInvalidChartSpec, gotHex, fb.SHA256)
	}

	var bmp *ui.Bitmap
	var svgDoc *ui.SVG
	var err error
	switch fb.Format {
	case ArtifactFormatPNG:
		bmp, err = ui.DecodeBitmap(raw)
	case ArtifactFormatSVG:
		svgDoc, err = ui.ParseSVG(raw)
	default:
		return fmt.Errorf("%w: unsupported fallback format %q", ErrInvalidChartSpec, fb.Format)
	}
	if err != nil {
		return fmt.Errorf("%w: decode %s artifact: %v", ErrInvalidChartSpec, fb.Format, err)
	}

	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		if bmp != nil {
			bmp.ReleasePixels()
		}
		return nil
	}
	cs.releaseFallbackLocked()
	cs.fallbackBMP = bmp
	cs.fallbackSVG = svgDoc
	cs.fallbackByte = int64(len(raw))
	cs.mu.Unlock()
	cs.bumpRevision()
	return nil
}

func (cs *ChartState) CachedFallbackBytes() int64 {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.fallbackByte
}

// Deactivate releases cached fallback bitmap/SVG resources and hover state.
func (cs *ChartState) Deactivate() int64 {
	cs.mu.Lock()
	released := cs.releaseFallbackLocked()
	cs.hover = nil
	cs.mu.Unlock()
	cs.bumpHover()
	return released
}

// Close permanently releases all cached fallback image buffers and state.
func (cs *ChartState) Close() int64 {
	cs.mu.Lock()
	cs.closed = true
	released := cs.releaseFallbackLocked()
	cs.hover = nil
	cs.layout = ChartLayout{}
	cs.mu.Unlock()
	return released
}

func (cs *ChartState) releaseFallbackLocked() int64 {
	released := cs.fallbackByte
	if cs.fallbackBMP != nil {
		cs.fallbackBMP.ReleasePixels()
		cs.fallbackBMP = nil
	}
	cs.fallbackSVG = nil
	cs.fallbackByte = 0
	return released
}

func (cs *ChartState) bumpRevision() {
	cs.revision.Update(func(v uint64) uint64 { return v + 1 })
}

func (cs *ChartState) bumpHover() {
	cs.hoverSig.Update(func(v uint64) uint64 { return v + 1 })
}

type Props struct {
	State *ChartState
	Label string
}

// View renders a native MyGo vector chart (line, bar, scatter) or explicit
// PNG/SVG ArtifactFallback card. Zero WebView primitives are used.
func View(props Props) ui.Element {
	state := props.State
	if state == nil {
		state = NewChartState(kit.Tokens{})
	}
	label := props.Label
	if label == "" {
		label = "Native Chart"
	}

	root := ui.Column().Label(label).Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		state.mu.Lock()
		t := state.tokens
		state.mu.Unlock()
		r := t.Ruler
		colors := ResolveChartColors(t.Palette)
		return s.Of(
			s.Width(s.Fill),
			s.Gap(10),
			s.Padding(14),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(colors.Background)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(colors.Border)),
		)
	}))

	root.Children(func() {
		ui.Dynamic(func() {
			_ = state.revision.Get()
			state.mu.Lock()
			t := state.tokens
			layout := state.layout
			layoutErr := state.layoutErr
			hasSpec := state.hasSpec
			bmp := state.fallbackBMP
			svgDoc := state.fallbackSVG
			state.mu.Unlock()

			if layoutErr != nil {
				renderChartError(t, layoutErr)
				return
			}
			if !hasSpec {
				renderEmptyChart(t)
				return
			}
			renderHeaderAndLegend(t, layout)
			if layout.Mode == RenderModeArtifactFallback {
				renderArtifactFallbackCard(t, layout, bmp, svgDoc)
				return
			}
			renderNativePlot(state, t, layout)
		})
	})

	return root
}

func renderEmptyChart(t kit.Tokens) {
	ui.Text(t.T(i18n.KeyDeclarativeNoChartSpecificationLoaded)).Style(
		kit.ApplyUIFont(t.UIFont),
		s.TextColor(kit.Color(t.Palette.TextSub)),
	)
}

func renderChartError(t kit.Tokens, err error) {
	kit.Badge(kit.BadgeProps{
		Tokens: t,
		Text:   t.T(i18n.KeyDeclarativeChartError) + err.Error(),
		Tone:   kit.BadgeError,
	})
}

func renderHeaderAndLegend(t kit.Tokens, layout ChartLayout) {
	r := t.Ruler
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.PanelRadius)),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text(layout.Title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(layout.Colors.TitleText)),
			)
			if layout.Subtitle != "" {
				ui.Text(layout.Subtitle).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(layout.Colors.SubText)),
				)
			}
		})
		if layout.NonFiniteCount > 0 {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    t.Tf(i18n.KeyDeclarativeNanInfGapsD, layout.NonFiniteCount),
				Tone:    kit.BadgeWarning,
				Tabular: true,
			})
		}
		if layout.Mode == RenderModeArtifactFallback {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   t.T(i18n.KeyDeclarativeStaticArtifactFallback),
				Tone:   kit.BadgeAccent,
			})
		}
	})

	if len(layout.Legend) > 0 {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(float32(r.PanelRadius)),
			s.Align(s.Center),
		).Children(func() {
			for _, item := range layout.Legend {
				entry := item
				ui.Row().Style(
					s.Align(s.Center),
					s.Gap(float32(r.ControlRadius)),
					s.NoShrink(true),
				).Children(func() {
					ui.Box().Style(
						s.Width(legendSwatchDIP),
						s.Height(legendSwatchDIP),
						s.Radius(kit.RadiusXS),
						s.Background(kit.Color(entry.Color)),
					)
					ui.Text(entry.Label).Style(
						kit.MonoMicroAttrs(t, entry.Label),
						s.TextColor(kit.Color(layout.Colors.SubText)),
						s.NoWrap(true),
					)
				})
			}
		})
	}
}

func renderNativePlot(state *ChartState, t kit.Tokens, layout ChartLayout) {
	r := t.Ruler
	sep := float32(r.PanelSeparatorWidth)
	canvasBox := ui.Box().Label(layout.Title+" Canvas").Style(
		s.Width(s.Fill),
		s.Height(layout.Height),
		s.Background(kit.Color(layout.Colors.PlotBackground)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(layout.Colors.Border)),
		s.Radius(kit.RadiusMD),
	)

	canvasBox.Draw(func(p *ui.Painter, box ui.Rect) {
		state.mu.Lock()
		var hover *HoverHit
		if state.hover != nil {
			hc := *state.hover
			hover = &hc
		}
		state.mu.Unlock()
		paintVectorChart(p, box, t, layout, hover)
	})

	showAxisSummary := !layout.HideAxisSummary && !layout.XAxis.Categorical &&
		!(layout.XAxis.Label == "X" && layout.YAxis.Label == "Y")
	if showAxisSummary {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Wrap(true),
			s.Gap(8),
		).Children(func() {
			xDesc := formatAxisCaption(layout.XAxis)
			yDesc := formatAxisCaption(layout.YAxis)
			axisText := fmt.Sprintf("X: %s  |  Y: %s", xDesc, yDesc)
			kit.MicroLabel(t, t.T(i18n.KeyDeclarativeAxes))
			kit.TabularText(
				axisText,
				kit.MonoMicroAttrs(t, axisText),
				s.TextColor(kit.Color(layout.Colors.TickText)),
			)
		})
	}

	ui.Dynamic(func() {
		_ = state.hoverSig.Get()
		hit, ok := state.Hovered()
		if !ok {
			return
		}
		ui.Column().Label("Chart Hover Tooltip").Style(
			s.Padding(6, 10),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(layout.Colors.TooltipBg)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(layout.Colors.TooltipBorder)),
			kit.PopoverShadow(t.Palette),
			s.Gap(2),
		).Children(func() {
			ui.Text(hit.TooltipTitle).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(layout.Colors.TooltipText)),
			)
			for _, line := range hit.TooltipLines {
				kit.TabularText(
					line,
					kit.MonoMicroAttrs(t, line),
					s.TextColor(kit.Color(layout.Colors.SubText)),
				)
			}
		})
	})
}

func renderArtifactFallbackCard(
	t kit.Tokens,
	layout ChartLayout,
	bmp *ui.Bitmap,
	svgDoc *ui.SVG,
) {
	fb := layout.Fallback
	if fb == nil {
		return
	}
	r := t.Ruler
	sep := float32(r.PanelSeparatorWidth)
	dimsText := fmt.Sprintf("%dx%d px  |  %d bytes", fb.WidthPx, fb.HeightPx, fb.ByteSize)
	ui.Column().Label("Artifact Fallback Card").Style(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(10, 12),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(layout.Colors.PlotBackground)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(layout.Colors.Border)),
	).Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(0, 0, 6, 0),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(layout.Colors.Border)),
		).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyDeclarativeStaticFallback))
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    string(fb.Format),
				Tone:    kit.BadgeNeutral,
				Tabular: true,
			})
			kit.TabularText(
				dimsText,
				kit.MonoMicroAttrs(t, dimsText),
				s.TextColor(kit.Color(layout.Colors.SubText)),
			)
		})
		imgStyle := s.Of(
			s.Width(s.Fill),
			s.MaxWidth(min(float32(fb.WidthPx), layout.Width)),
			s.Height(min(float32(fb.HeightPx), layout.Height)),
		)
		if bmp != nil {
			ui.Image(bmp).Fit(ui.ScaleDown).Label(fb.AltText).Style(imgStyle)
		} else if svgDoc != nil {
			ui.Image(svgDoc).Fit(ui.ScaleDown).Label(fb.AltText).Style(imgStyle)
		} else if fb.AltText != "" {
			ui.Text(fb.AltText).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(layout.Colors.TitleText)),
			)
		}
		if fb.Reason != "" {
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(8)).Children(func() {
				kit.MicroLabel(t, t.T(i18n.KeyDeclarativeReason))
				ui.Text(fb.Reason).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(layout.Colors.SubText)),
				)
			})
		}
		metaText := fmt.Sprintf("%s  |  %s", fb.Path, fb.SHA256)
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(8)).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyDeclarativeArtifact))
			kit.TabularText(
				metaText,
				kit.MonoMicroAttrs(t, metaText),
				s.TextColor(kit.Color(layout.Colors.TickText)),
			)
		})
	})
}

func paintVectorChart(p *ui.Painter, box ui.Rect, t kit.Tokens, layout ChartLayout, hover *HoverHit) {
	ox, oy := box.X, box.Y
	plot := layout.PlotRect
	plotW := plot.W
	scaleX := float32(1)
	if box.W > 0 && layout.Width > 0 && box.W != layout.Width && plot.W > 0 {
		plotW = max(box.W-plot.X-defaultPaddingRight, minPlotExtentDIP)
		scaleX = plotW / plot.W
	}
	mapPaintX := func(x float32) float32 {
		return ox + plot.X + (x-plot.X)*scaleX
	}

	gridCol := kit.Color(layout.Colors.GridLine)
	for _, tk := range layout.YAxis.Ticks {
		p.Line(ox+plot.X, oy+tk.Pos, ox+plot.X+plotW, oy+tk.Pos, 1, gridCol)
	}
	for _, tk := range layout.XAxis.Ticks {
		px := mapPaintX(tk.Pos)
		p.Line(px, oy+plot.Y, px, oy+plot.Y+plot.H, 1, gridCol)
	}

	for _, band := range layout.BaselineBands {
		bx := mapPaintX(band.Rect.X)
		bw := max(band.Rect.W*scaleX, 1)
		p.Fill(
			ui.Rect{X: bx, Y: oy + band.Rect.Y, W: bw, H: band.Rect.H},
			kit.Color(band.Color),
			0,
		)
	}

	axisCol := kit.Color(layout.Colors.AxisLine)
	p.Line(ox+plot.X, oy+plot.Y, ox+plot.X, oy+plot.Y+plot.H, 1, axisCol)
	p.Line(ox+plot.X, oy+plot.Y+plot.H, ox+plot.X+plotW, oy+plot.Y+plot.H, 1, axisCol)

	tickStyle := s.Of(kit.MonoMicroAttrs(t, "0"), s.FontSize(kit.MicroFontMinSize))
	tickCol := kit.Color(layout.Colors.TickText)
	for _, tk := range layout.YAxis.Ticks {
		tl := p.ShapeText(tk.Label, tickStyle, max(plot.X-8, 24))
		if tl == nil {
			continue
		}
		tx := ox + max(plot.X-8-tl.Width, 2)
		ty := oy + clampF32(tk.Pos-tl.Height/2, 2, layout.Height-tl.Height-2)
		p.Text(tl, tx, ty, tickCol)
	}
	xTickStyle := tickStyle
	xTickMaxW := float32(80)
	if layout.XAxis.Categorical {
		xTickStyle = s.Of(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.MicroFontMinSize))
		xTickMaxW = 120
	}
	lastRight := ox + plot.X - 4
	for _, tk := range layout.XAxis.Ticks {
		tl := p.ShapeText(tk.Label, xTickStyle, xTickMaxW)
		if tl == nil {
			continue
		}
		tx := clampF32(mapPaintX(tk.Pos)-tl.Width/2, ox+plot.X, ox+plot.X+plotW-tl.Width)
		if tx < lastRight+4 {
			continue
		}
		p.Text(tl, tx, oy+plot.Y+plot.H+8, tickCol)
		lastRight = tx + tl.Width
	}

	for _, bl := range layout.BaselineLines {
		col := kit.Color(bl.Color)
		width := float32(1.25)
		if bl.IsPrimary {
			width = 1.75
		}
		x0, x1 := mapPaintX(bl.Start.X), mapPaintX(bl.End.X)
		if bl.Dashed {
			paintDashedLine(p, x0, oy+bl.Start.Y, x1, oy+bl.End.Y, width, col)
		} else {
			p.Line(x0, oy+bl.Start.Y, x1, oy+bl.End.Y, width, col)
		}
	}

	for _, bar := range layout.Bars {
		bx := mapPaintX(bar.Rect.X)
		bw := max(bar.Rect.W*scaleX, 2)
		p.Fill(
			ui.Rect{X: bx, Y: oy + bar.Rect.Y, W: bw, H: bar.Rect.H},
			kit.Color(bar.Color),
			2,
		)
	}

	for _, ls := range layout.Lines {
		col := kit.Color(ls.Color)
		for _, seg := range ls.Segments {
			if len(seg.Points) == 1 {
				pt := seg.Points[0]
				fillCircle(p, mapPaintX(pt.X), oy+pt.Y, defaultPointRadiusDIP, col)
				continue
			}
			poly := make([][2]float32, len(seg.Points))
			for i, pt := range seg.Points {
				poly[i] = [2]float32{mapPaintX(pt.X), oy + pt.Y}
			}
			p.StrokePolyline(poly, ls.Width, col)
		}
	}

	for _, sp := range layout.Scatter {
		fillCircle(p, mapPaintX(sp.Center.X), oy+sp.Center.Y, sp.Radius, kit.Color(sp.Color))
	}

	if hover != nil {
		cx := mapPaintX(hover.Target.Screen.X)
		cy := oy + hover.Target.Screen.Y
		crossCol := kit.Color(layout.Colors.Crosshair)
		p.Line(cx, oy+plot.Y, cx, oy+plot.Y+plot.H, 1, crossCol)
		p.Line(ox+plot.X, cy, ox+plot.X+plotW, cy, 1, crossCol)
		fillCircle(p, cx, cy, defaultPointRadiusDIP+2, kit.Color(hover.Target.Color))
	}
}

func fillCircle(p *ui.Painter, cx, cy, r float32, c s.Color) {
	p.Fill(ui.Rect{X: cx - r, Y: cy - r, W: r * 2, H: r * 2}, c, r)
}

func paintDashedLine(p *ui.Painter, x0, y0, x1, y1, width float32, c s.Color) {
	dx := x1 - x0
	dy := y1 - y0
	dist := float32(math.Hypot(float64(dx), float64(dy)))
	if dist <= 0 {
		return
	}
	ux, uy := dx/dist, dy/dist
	step := dashSegmentDIP + dashGapDIP
	for d := float32(0); d < dist; d += step {
		end := min(d+dashSegmentDIP, dist)
		p.Line(x0+ux*d, y0+uy*d, x0+ux*end, y0+uy*end, width, c)
	}
}

func formatAxisCaption(ax AxisLayout) string {
	unitPart := ""
	if ax.Unit != "" {
		unitPart = " (" + ax.Unit + ")"
	}
	return fmt.Sprintf(
		"%s%s [%s .. %s]",
		ax.Label,
		unitPart,
		FormatTickValue(ax.Min, ""),
		FormatTickValue(ax.Max, ""),
	)
}
