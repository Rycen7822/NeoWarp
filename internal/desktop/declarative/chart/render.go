package chart

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	dashSegmentDIP   float32 = 6.0
	dashGapDIP       float32 = 4.0
	legendSwatchDIP  float32 = 10.0
	tooltipOffsetDIP float32 = 10.0
)

// ChartState holds the reactive state, cached layout, hover hit, and optional
// decoded PNG/SVG fallback media for a native chart view.
type ChartState struct {
	mu           sync.Mutex
	tokens       kit.Tokens
	spec         researchv1.ChartSpec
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

// NewChartState constructs a reactive ChartState initialized with tokens.
func NewChartState(tokens kit.Tokens) *ChartState {
	if tokens.Palette.Raw.Background.A == 0 && tokens.Palette.Raw.Foreground.A == 0 {
		tokens = kit.TokensFromTheme(theme.Default(), tokens.UIFont, tokens.TerminalFont)
	} else {
		tokens = kit.ResolveTokens(tokens)
	}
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

// SetSpec validates and applies a ChartSpec with optional layout overrides.
func (cs *ChartState) SetSpec(spec researchv1.ChartSpec, opts LayoutOptions) error {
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

// Layout returns the latest computed ChartLayout and any validation error.
func (cs *ChartState) Layout() (ChartLayout, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.layout, cs.layoutErr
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

// ClearHover dismisses the active hover/tooltip selection.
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

// Hovered returns the currently hovered datum, if any.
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
		return fmt.Errorf("%w: no artifact_fallback attached to chart", researchv1.ErrInvalidChartSpec)
	}
	if err := fb.Validate(); err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	gotHex := hex.EncodeToString(sum[:])
	if gotHex != fb.SHA256 {
		return fmt.Errorf("%w: artifact sha256 mismatch: got %s want %s", researchv1.ErrInvalidChartSpec, gotHex, fb.SHA256)
	}

	var bmp *ui.Bitmap
	var svgDoc *ui.SVG
	var err error
	switch fb.Format {
	case researchv1.ArtifactFormatPNG:
		bmp, err = ui.DecodeBitmap(raw)
	case researchv1.ArtifactFormatSVG:
		svgDoc, err = ui.ParseSVG(raw)
	default:
		return fmt.Errorf("%w: unsupported fallback format %q", researchv1.ErrInvalidChartSpec, fb.Format)
	}
	if err != nil {
		return fmt.Errorf("%w: decode %s artifact: %v", researchv1.ErrInvalidChartSpec, fb.Format, err)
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

// CachedFallbackBytes reports decoded/retained fallback artifact bytes.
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

// Props configures the native MyGo chart view.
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
		label = "Research Chart"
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
			s.Gap(float32(r.PanelRadius)),
			s.Padding(float32(r.PanelRadius)),
			s.Radius(float32(r.PanelRadius)),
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
			if layout.Mode == researchv1.RenderModeArtifactFallback {
				renderArtifactFallbackCard(t, layout, bmp, svgDoc)
				return
			}
			renderNativePlot(state, t, layout)
		})
	})

	return root
}

func renderEmptyChart(t kit.Tokens) {
	ui.Text("No chart specification loaded").Style(
		kit.ApplyUIFont(t.UIFont),
		s.TextColor(kit.Color(t.Palette.TextSub)),
	)
}

func renderChartError(t kit.Tokens, err error) {
	kit.Badge(kit.BadgeProps{
		Tokens: t,
		Text:   "Chart Error: " + err.Error(),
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
					s.TextColor(kit.Color(layout.Colors.SubText)),
				)
			}
		})
		if layout.NonFiniteCount > 0 {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    fmt.Sprintf("NaN/Inf gaps: %d", layout.NonFiniteCount),
				Tone:    kit.BadgeWarning,
				Tabular: true,
			})
		}
		if layout.Mode == researchv1.RenderModeArtifactFallback {
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   "Static Artifact Fallback",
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
						s.Radius(float32(r.ControlRadius)/2),
						s.Background(kit.Color(entry.Color)),
					)
					ui.Text(entry.Label).Style(
						kit.ApplyUIFont(t.UIFont),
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
	canvasBox := ui.Box().Label(layout.Title+" Canvas").Style(
		s.Width(layout.Width),
		s.Height(layout.Height),
		s.Background(kit.Color(layout.Colors.PlotBackground)),
		s.Radius(float32(r.ControlRadius)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(layout.Colors.Border)),
	)

	canvasBox.Draw(func(p *ui.Painter, box ui.Rect) {
		state.mu.Lock()
		var hover *HoverHit
		if state.hover != nil {
			hc := *state.hover
			hover = &hc
		}
		state.mu.Unlock()
		paintVectorChart(p, box, layout, hover)
	})

	// Render tabular axis summaries and live hover tooltip card below plot.
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(float32(r.PanelRadius)),
	).Children(func() {
		xDesc := formatAxisCaption(layout.XAxis)
		yDesc := formatAxisCaption(layout.YAxis)
		kit.TabularText(
			fmt.Sprintf("X: %s  |  Y: %s", xDesc, yDesc),
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(layout.Colors.TickText)),
		)
	})

	ui.Dynamic(func() {
		_ = state.hoverSig.Get()
		hit, ok := state.Hovered()
		if !ok {
			return
		}
		ui.Column().Label("Chart Hover Tooltip").Style(
			s.Padding(float32(r.ControlRadius), float32(r.PanelRadius)),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(layout.Colors.TooltipBg)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(layout.Colors.TooltipBorder)),
			s.Gap(2),
		).Children(func() {
			ui.Text(hit.TooltipTitle).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(layout.Colors.TooltipText)),
			)
			for _, line := range hit.TooltipLines {
				kit.TabularText(
					line,
					kit.ApplyUIFont(t.UIFont),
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
	ui.Column().Label("Artifact Fallback Card").Style(
		s.Width(s.Fill),
		s.Gap(float32(r.ControlRadius)),
		s.Padding(float32(r.PanelRadius)),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(layout.Colors.PlotBackground)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(layout.Colors.Border)),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(float32(r.ControlRadius))).Children(func() {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    string(fb.Format),
				Tone:    kit.BadgeNeutral,
				Tabular: true,
			})
			kit.TabularText(
				fmt.Sprintf("%dx%d px  |  %d bytes", fb.WidthPx, fb.HeightPx, fb.ByteSize),
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(layout.Colors.SubText)),
			)
		})
		if bmp != nil {
			ui.Image(bmp).Label(fb.AltText).Style(
				s.Width(min(float32(fb.WidthPx), layout.Width)),
				s.Height(min(float32(fb.HeightPx), layout.Height)),
			)
		} else if svgDoc != nil {
			ui.Image(svgDoc).Label(fb.AltText).Style(
				s.Width(min(float32(fb.WidthPx), layout.Width)),
				s.Height(min(float32(fb.HeightPx), layout.Height)),
			)
		} else if fb.AltText != "" {
			ui.Text(fb.AltText).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(layout.Colors.TitleText)),
			)
		}
		if fb.Reason != "" {
			ui.Text("Reason: "+fb.Reason).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(layout.Colors.SubText)),
			)
		}
		kit.TabularText(
			fmt.Sprintf("Path: %s  |  SHA-256: %s", fb.Path, fb.SHA256),
			kit.ApplyUIFont(t.UIFont),
			s.TextColor(kit.Color(layout.Colors.TickText)),
		)
	})
}

func paintVectorChart(p *ui.Painter, box ui.Rect, layout ChartLayout, hover *HoverHit) {
	ox, oy := box.X, box.Y
	plot := layout.PlotRect

	// 1. Grid lines along Y and X ticks.
	gridCol := kit.Color(layout.Colors.GridLine)
	for _, tk := range layout.YAxis.Ticks {
		p.Line(ox+plot.X, oy+tk.Pos, ox+plot.X+plot.W, oy+tk.Pos, 1, gridCol)
	}
	for _, tk := range layout.XAxis.Ticks {
		p.Line(ox+tk.Pos, oy+plot.Y, ox+tk.Pos, oy+plot.Y+plot.H, 1, gridCol)
	}

	// 2. Shaded baseline bands.
	for _, band := range layout.BaselineBands {
		p.Fill(
			ui.Rect{X: ox + band.Rect.X, Y: oy + band.Rect.Y, W: band.Rect.W, H: band.Rect.H},
			kit.Color(band.Color),
			0,
		)
	}

	// 3. Axes frame lines.
	axisCol := kit.Color(layout.Colors.AxisLine)
	p.Line(ox+plot.X, oy+plot.Y, ox+plot.X, oy+plot.Y+plot.H, 1, axisCol)
	p.Line(ox+plot.X, oy+plot.Y+plot.H, ox+plot.X+plot.W, oy+plot.Y+plot.H, 1, axisCol)

	// 4. Baseline reference lines.
	for _, bl := range layout.BaselineLines {
		col := kit.Color(bl.Color)
		width := float32(1.25)
		if bl.IsPrimary {
			width = 1.75
		}
		if bl.Dashed {
			paintDashedLine(p, ox+bl.Start.X, oy+bl.Start.Y, ox+bl.End.X, oy+bl.End.Y, width, col)
		} else {
			p.Line(ox+bl.Start.X, oy+bl.Start.Y, ox+bl.End.X, oy+bl.End.Y, width, col)
		}
	}

	// 5. Bar series rectangles.
	for _, bar := range layout.Bars {
		p.Fill(
			ui.Rect{X: ox + bar.Rect.X, Y: oy + bar.Rect.Y, W: bar.Rect.W, H: bar.Rect.H},
			kit.Color(bar.Color),
			2,
		)
	}

	// 6. Line series polylines (with explicit gaps across non-finite segments).
	for _, ls := range layout.Lines {
		col := kit.Color(ls.Color)
		for _, seg := range ls.Segments {
			if len(seg.Points) == 1 {
				pt := seg.Points[0]
				r := defaultPointRadiusDIP
				p.Fill(ui.Rect{X: ox + pt.X - r, Y: oy + pt.Y - r, W: r * 2, H: r * 2}, col, r)
				continue
			}
			poly := make([][2]float32, len(seg.Points))
			for i, pt := range seg.Points {
				poly[i] = [2]float32{ox + pt.X, oy + pt.Y}
			}
			p.StrokePolyline(poly, ls.Width, col)
		}
	}

	// 7. Scatter dots.
	for _, sp := range layout.Scatter {
		r := sp.Radius
		p.Fill(
			ui.Rect{X: ox + sp.Center.X - r, Y: oy + sp.Center.Y - r, W: r * 2, H: r * 2},
			kit.Color(sp.Color),
			r,
		)
	}

	// 8. Hover crosshair and highlighted marker.
	if hover != nil {
		cx := ox + hover.Target.Screen.X
		cy := oy + hover.Target.Screen.Y
		crossCol := kit.Color(layout.Colors.Crosshair)
		p.Line(cx, oy+plot.Y, cx, oy+plot.Y+plot.H, 1, crossCol)
		p.Line(ox+plot.X, cy, ox+plot.X+plot.W, cy, 1, crossCol)
		hr := defaultPointRadiusDIP + 2
		p.Fill(ui.Rect{X: cx - hr, Y: cy - hr, W: hr * 2, H: hr * 2}, kit.Color(hover.Target.Color), hr)
	}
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
