package chart

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	mychart "github.com/egoist/mygo/ui/chart"
)

const (
	dashSegmentDIP  float32 = 6.0
	dashGapDIP      float32 = 4.0
	legendSwatchDIP float32 = 12.0
)

type ChartState struct {
	mu           sync.Mutex
	tokens       kit.Tokens
	spec         ChartSpec
	hasSpec      bool
	opts         LayoutOptions
	hidden       map[string]bool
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
		hidden:   make(map[string]bool),
		revision: ui.NewSignal[uint64](1),
		hoverSig: ui.NewSignal[uint64](0),
	}
}

func (cs *ChartState) effectiveOptsLocked() LayoutOptions {
	eff := cs.opts
	if len(cs.hidden) > 0 {
		m := make(map[string]bool, len(cs.hidden))
		for k, v := range cs.hidden {
			if v {
				m[k] = true
			}
		}
		eff.HiddenSeries = m
	} else {
		eff.HiddenSeries = nil
	}
	return eff
}

func (cs *ChartState) SetTokens(tokens kit.Tokens) {
	cs.mu.Lock()
	if cs.closed {
		cs.mu.Unlock()
		return
	}
	cs.tokens = kit.ResolveTokens(tokens)
	if cs.hasSpec {
		cs.layout, cs.layoutErr = ComputeLayout(cs.spec, cs.tokens.Palette, cs.effectiveOptsLocked())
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
	nextHidden := cs.hidden
	if !cs.hasSpec || cs.spec.ID != spec.ID || opts.HiddenSeries != nil {
		nextHidden = make(map[string]bool, len(opts.HiddenSeries))
		for k, v := range opts.HiddenSeries {
			if v {
				nextHidden[k] = true
			}
		}
	}
	effOpts := opts
	if len(nextHidden) > 0 {
		effOpts.HiddenSeries = nextHidden
	} else {
		effOpts.HiddenSeries = nil
	}
	layout, err := ComputeLayout(spec, cs.tokens.Palette, effOpts)
	if err != nil {
		cs.layoutErr = err
		cs.mu.Unlock()
		cs.bumpRevision()
		return err
	}
	cs.spec = spec
	cs.hasSpec = true
	cs.opts = opts
	cs.hidden = nextHidden
	cs.layout = layout
	cs.layoutErr = nil
	cs.hover = nil
	cs.mu.Unlock()
	cs.bumpRevision()
	cs.bumpHover()
	return nil
}

func (cs *ChartState) ToggleSeries(seriesID string) {
	if seriesID == "" {
		return
	}
	cs.mu.Lock()
	if cs.closed || !cs.hasSpec {
		cs.mu.Unlock()
		return
	}
	if cs.hidden == nil {
		cs.hidden = make(map[string]bool)
	}
	if cs.hidden[seriesID] {
		delete(cs.hidden, seriesID)
	} else {
		cs.hidden[seriesID] = true
	}
	cs.layout, cs.layoutErr = ComputeLayout(cs.spec, cs.tokens.Palette, cs.effectiveOptsLocked())
	cs.hover = nil
	cs.mu.Unlock()
	cs.bumpRevision()
	cs.bumpHover()
}

func (cs *ChartState) IsSeriesHidden(seriesID string) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.hidden[seriesID]
}

func (cs *ChartState) ResetHiddenSeries() {
	cs.mu.Lock()
	if cs.closed || !cs.hasSpec || len(cs.hidden) == 0 {
		cs.mu.Unlock()
		return
	}
	clear(cs.hidden)
	cs.layout, cs.layoutErr = ComputeLayout(cs.spec, cs.tokens.Palette, cs.effectiveOptsLocked())
	cs.hover = nil
	cs.mu.Unlock()
	cs.bumpRevision()
	cs.bumpHover()
}

func (cs *ChartState) Layout() (ChartLayout, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.layout, cs.layoutErr
}

func (cs *ChartState) HasSpec() bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.hasSpec
}

func (cs *ChartState) SetHoverAt(x, y float32) (HoverHit, bool) {
	cs.mu.Lock()
	if cs.closed || !cs.hasSpec {
		cs.mu.Unlock()
		return HoverHit{}, false
	}
	hit, ok := cs.layout.HitTest(x, y, defaultHitRadiusDIP)
	var next *HoverHit
	if ok {
		hitCopy := hit
		next = &hitCopy
	}
	changed := !sameHoverHit(cs.hover, next)
	cs.hover = next
	cs.mu.Unlock()
	if changed {
		cs.bumpHover()
	}
	return hit, ok
}

func sameHoverHit(a, b *HoverHit) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Target.SeriesID == b.Target.SeriesID &&
		a.Target.PointIndex == b.Target.PointIndex &&
		a.Target.PointLabel == b.Target.PointLabel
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

// LoadFallbackArtifact verifies SHA-256 and decodes raw PNG/SVG bytes for ArtifactFallback.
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

// Deactivate releases cached fallback bitmap/SVG buffers and returns bytes freed.
func (cs *ChartState) Deactivate() int64 {
	cs.mu.Lock()
	released := cs.releaseFallbackLocked()
	cs.hover = nil
	cs.mu.Unlock()
	cs.bumpHover()
	return released
}

// Close permanently releases cached fallback buffers and returns bytes freed.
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
	State     *ChartState
	Label     string
	Frameless bool
}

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
		if props.Frameless {
			return s.Of(
				s.Width(s.Fill),
				s.Gap(8),
				s.Padding(10, 12),
				s.Radius(kit.RadiusSM),
				s.Background(kit.Color(colors.EmbeddedBackground)),
			)
		}
		return s.Of(
			s.Width(s.Fill),
			s.Gap(10),
			s.Padding(12, 14),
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
			renderHeaderAndLegend(state, t, layout)
			if layout.Mode == RenderModeArtifactFallback {
				renderArtifactFallbackCard(t, layout, bmp, svgDoc)
				return
			}
			renderNativePlot(state, t, layout, props.Frameless)
		})
	})

	return root
}

type SparklineProps struct {
	Tokens     kit.Tokens
	Values     []float64
	ColorToken string
	Width      float32
	Height     float32
	ShowArea   bool
	ShowDot    bool
	Label      string
}

func RenderSparkline(props SparklineProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	w := props.Width
	if w <= 0 {
		w = 84
	}
	h := props.Height
	if h <= 0 {
		h = 24
	}
	label := props.Label
	if label == "" {
		label = "Sparkline"
	}
	col := ResolveSeriesColor(t.Palette, props.ColorToken, 0)
	fillCol := AreaFillColor(col, 22)
	vals := append([]float64(nil), props.Values...)

	box := ui.Box().Label(label).Style(
		s.Width(w),
		s.Height(h),
		s.NoShrink(true),
	)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		paintCompactSparkline(p, r, vals, col, fillCol, props.ShowArea, props.ShowDot)
	})
	return box
}

type ChecksRingItem struct {
	State      string
	Count      float64
	ColorToken string
}

type ChecksRingProps struct {
	Tokens kit.Tokens
	Items  []ChecksRingItem
	Size   float32
	Label  string
}

// RenderChecksRing renders a worst-status-first ring with a minimum arc so single failures stay visible.
func RenderChecksRing(props ChecksRingProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	size := props.Size
	if size <= 0 {
		size = defaultChecksRingSizeDIP
	}
	label := props.Label
	if label == "" {
		label = "Checks Ring"
	}

	pts := make([]ChartPoint, 0, len(props.Items))
	for i, it := range props.Items {
		c := max(it.Count, 0)
		pts = append(pts, ChartPoint{
			X:          float64(i),
			Y:          &c,
			Label:      it.State,
			State:      it.State,
			ColorToken: it.ColorToken,
		})
	}
	var layout ChartLayout
	if len(pts) > 0 {
		spec := ChartSpec{
			ID:     "compact-checks-ring",
			Title:  label,
			Series: []ChartSeries{{ID: "checks", Label: label, Kind: SeriesChecksRing, Points: pts}},
		}
		if computed, err := ComputeLayout(spec, t.Palette, LayoutOptions{Width: size, Height: size}); err == nil {
			layout = computed
		}
	}
	trackCol := ResolveChartColors(t.Palette).TrackFill

	drawRing := func() ui.Element {
		box := ui.Box().Label(label).Style(
			s.Width(size),
			s.Height(size),
			s.NoShrink(true),
		)
		box.Draw(func(p *ui.Painter, r ui.Rect) {
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			outerR := max(min(r.W, r.H)/2-1, 2)
			innerR := outerR * defaultChecksInnerRatio
			if layout.Polar == nil || len(layout.Polar.Slices) == 0 {
				full := mychart.Sector(cx, cy, innerR, outerR, mychart.Slice{Start: 0, End: 2 * math.Pi})
				p.FillPath(full, kit.Color(trackCol))
				return
			}
			for _, sl := range layout.Polar.Slices {
				p.FillPath(mychart.Sector(cx, cy, innerR, outerR, sl.Slice), kit.Color(sl.Color))
			}
		})
		return box
	}
	if strings.TrimSpace(props.Label) == "" {
		return drawRing()
	}
	row := ui.Row().Label(label).Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true))
	row.Children(func() {
		drawRing()
		ui.Text(props.Label).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(t.Palette.TextMain)),
			s.NoWrap(true),
		)
	})
	return row
}

func paintCompactSparkline(
	p *ui.Painter,
	r ui.Rect,
	vals []float64,
	col, fillCol theme.RGBA,
	showArea, showDot bool,
) {
	var clean []float64
	for _, v := range vals {
		if isFinite64(v) {
			clean = append(clean, v)
		}
	}
	if len(clean) == 0 || r.W <= 2 || r.H <= 2 {
		return
	}
	pad := float32(2)
	plotW := max(r.W-2*pad, 1)
	plotH := max(r.H-2*pad, 1)
	lo, hi := mychart.Extent(clean...)
	if lo == hi {
		lo -= 1
		hi += 1
	}
	poly := make([][2]float32, len(clean))
	for i, v := range clean {
		fx := float32(0.5)
		if len(clean) > 1 {
			fx = float32(i) / float32(len(clean)-1)
		}
		fy := float32((v - lo) / (hi - lo))
		poly[i] = [2]float32{r.X + pad + fx*plotW, r.Y + pad + (1-fy)*plotH}
	}
	if showArea && len(poly) >= 2 {
		var ap ui.Path
		ap.MoveTo(poly[0][0], poly[0][1])
		for _, pt := range poly[1:] {
			ap.LineTo(pt[0], pt[1])
		}
		bottomY := r.Y + r.H - pad
		ap.LineTo(poly[len(poly)-1][0], bottomY)
		ap.LineTo(poly[0][0], bottomY)
		ap.Close()
		p.FillPath(&ap, kit.Color(fillCol))
	}
	if len(poly) >= 2 {
		p.StrokePolyline(poly, 1.5, kit.Color(col))
	}
	if showDot || len(poly) == 1 {
		last := poly[len(poly)-1]
		fillCircle(p, last[0], last[1], 2.5, kit.Color(col))
	}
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

func renderHeaderAndLegend(state *ChartState, t kit.Tokens, layout ChartLayout) {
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
				textCol := layout.Colors.SubText
				swatchAttr := s.Background(kit.Color(entry.Color))
				if entry.Hidden {
					textCol = theme.WithOpacity(layout.Colors.SubText, 45)
					swatchAttr = s.Of(
						s.BorderWidth(1.5),
						s.BorderColor(kit.Color(entry.Color)),
					)
				}
				legendRow := ui.Row().Label(entry.Label).Style(
					s.Align(s.Center),
					s.Gap(float32(r.ControlRadius)),
					s.MinWidth(0),
					s.MaxWidth(s.Percent(100)),
					s.Cursor(s.CursorPointer),
				)
				legendRow.OnClick(func() {
					state.ToggleSeries(entry.SeriesID)
				})
				legendRow.Children(func() {
					ui.Box().Style(
						s.Width(legendSwatchDIP),
						s.Height(legendSwatchDIP),
						s.Radius(kit.RadiusXS),
						s.NoShrink(true),
						swatchAttr,
					)
					ui.Text(entry.Label).Style(
						kit.MonoMicroAttrs(t, entry.Label),
						s.TextColor(kit.Color(textCol)),
						s.MinWidth(0),
						s.SingleLine(true),
						s.Ellipsis("\u2026"),
					)
				})
			}
		})
	}
}

func mapPointerToLayout(px, py, liveW float32, layout ChartLayout) (float32, float32) {
	if liveW <= 0 || layout.Width <= 0 || liveW == layout.Width {
		return px, py
	}
	if layout.IsPolar() {
		scale := polarScaleForBox(liveW, layout.Height, layout)
		cx := liveW / 2
		origCX, origCY := polarCenter(layout)
		if scale <= 0 {
			scale = 1
		}
		return origCX + (px-cx)/scale, origCY + (py-origCY)/scale
	}
	plot := layout.PlotRect
	if plot.W <= 0 {
		return px, py
	}
	padRight := max(layout.Width-plot.X-plot.W, 0)
	livePlotW := max(liveW-plot.X-padRight, minPlotExtentDIP)
	scaleX := livePlotW / plot.W
	if scaleX <= 0 {
		return px, py
	}
	return plot.X + (px-plot.X)/scaleX, py
}

func renderNativePlot(state *ChartState, t kit.Tokens, layout ChartLayout, frameless bool) {
	if frameless {
		layout.Colors.PlotBackground = layout.Colors.EmbeddedBackground
	}
	var paintWidthBits atomic.Uint32
	paintWidthBits.Store(math.Float32bits(layout.Width))

	canvasBox := ui.Box().Label(layout.Title+" Canvas").Style(
		s.Width(s.Fill),
		s.Height(layout.Height),
		s.Background(s.Transparent),
		s.Overflow(s.Clip),
	)

	canvasBox.Draw(func(p *ui.Painter, box ui.Rect) {
		paintWidthBits.Store(math.Float32bits(box.W))
		state.mu.Lock()
		var hover *HoverHit
		if state.hover != nil {
			hc := *state.hover
			hover = &hc
		}
		state.mu.Unlock()
		paintVectorChart(p, box, t, layout, hover)
	})

	canvasBox.OnPointerMove(func(px, py float32) {
		liveW := math.Float32frombits(paintWidthBits.Load())
		lx, ly := mapPointerToLayout(px, py, liveW, layout)
		state.SetHoverAt(lx, ly)
	})
	canvasBox.OnHover(func(in bool) {
		if !in {
			state.ClearHover()
		}
	})
	ui.Watch(
		func() uint64 { return state.hoverSig.Get() },
		func(_, _ uint64) { canvasBox.Repaint() },
	)

	showAxisSummary := !layout.HideAxisSummary && !layout.HideAxes &&
		!layout.XAxis.Categorical && !layout.YAxis.Categorical &&
		!(layout.XAxis.Label == "X" && layout.YAxis.Label == "Y") &&
		(layout.XAxis.Label != "" || layout.YAxis.Label != "")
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
			s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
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
	if layout.IsPolar() {
		paintPolarVectorChart(p, box, t, layout, hover)
		return
	}

	ox, oy := box.X, box.Y
	plot := layout.PlotRect
	plotW := plot.W
	scaleX := float32(1)
	padRight := max(layout.Width-plot.X-plot.W, 0)
	if box.W > 0 && layout.Width > 0 && box.W != layout.Width && plot.W > 0 {
		plotW = max(box.W-plot.X-padRight, minPlotExtentDIP)
		scaleX = plotW / plot.W
	}
	mapPaintX := func(x float32) float32 {
		return ox + plot.X + (x-plot.X)*scaleX
	}

	if !layout.HideAxes {
		paintCartesianChrome(p, ox, oy, plot, plotW, mapPaintX, t, layout)
	}

	paintAreas(p, oy, mapPaintX, layout)
	paintConnectors(p, oy, mapPaintX, layout)
	paintBarsAndLines(p, oy, scaleX, mapPaintX, layout)
	paintAdvancedCharts(p, ox, oy, plot, plotW, scaleX, mapPaintX, t, layout, hover)

	if hover != nil && !layout.HideAxes {
		cx := mapPaintX(hover.Target.Screen.X)
		cy := oy + hover.Target.Screen.Y
		crossCol := kit.Color(layout.Colors.Crosshair)
		p.Line(cx, oy+plot.Y, cx, oy+plot.Y+plot.H, 1, crossCol)
		p.Line(ox+plot.X, cy, ox+plot.X+plotW, cy, 1, crossCol)
		fillCircle(p, cx, cy, defaultPointRadiusDIP+2, kit.Color(hover.Target.Color))
	} else if hover != nil && hover.Target.Bounds != nil {
		b := hover.Target.Bounds
		bx := mapPaintX(b.X)
		bw := max(b.W*scaleX, 2)
		p.Border(ui.Rect{X: bx, Y: oy + b.Y, W: bw, H: b.H}, kit.Color(layout.Colors.TitleText), 1.5, 3)
	}
}

func polarCenter(layout ChartLayout) (float32, float32) {
	if layout.Polar != nil {
		return layout.Polar.Center.X, layout.Polar.Center.Y
	}
	if layout.Radar != nil {
		return layout.Radar.Center.X, layout.Radar.Center.Y
	}
	if layout.Radial != nil {
		return layout.Radial.Center.X, layout.Radial.Center.Y
	}
	return layout.Width / 2, layout.Height / 2
}

func polarScaleForBox(boxW, boxH float32, layout ChartLayout) float32 {
	if boxW <= 0 || boxH <= 0 {
		return 1
	}
	if layout.Polar != nil && layout.Polar.OuterRadius > 0 {
		availR := max(min(boxW*0.44, boxH*0.44)-2, 16)
		return min(float32(1), availR/layout.Polar.OuterRadius)
	}
	if layout.Radar != nil && layout.Radar.Radius > 0 {
		labelMargin := clampF32(boxW*0.30, 44, 96)
		availR := max(min(boxW/2-labelMargin, boxH*0.33), 18)
		return min(float32(1), availR/layout.Radar.Radius)
	}
	if layout.Radial != nil && layout.Radial.OuterRadius > 0 {
		availR := max(min(boxW*0.44, boxH*0.44)-2, 16)
		if layout.Radial.Kind == SeriesGauge {
			availR = max(min(boxW*0.44, boxH*0.72)-2, 18)
		}
		return min(float32(1), availR/layout.Radial.OuterRadius)
	}
	return 1
}

func paintPolarVectorChart(p *ui.Painter, box ui.Rect, t kit.Tokens, layout ChartLayout, hover *HoverHit) {
	scale := polarScaleForBox(box.W, box.H, layout)
	cx := box.X + box.W/2

	if layout.Polar != nil {
		paintPieDonutSlices(p, box, cx, box.Y+layout.Polar.Center.Y, scale, t, layout, hover)
		return
	}
	if layout.Radar != nil {
		paintRadarChart(p, box, cx, box.Y+layout.Radar.Center.Y, scale, t, layout, hover)
		return
	}
	if layout.Radial != nil {
		paintRadialGaugeChart(p, cx, box.Y+layout.Radial.Center.Y, scale, t, layout)
	}
}

func paintPieDonutSlices(
	p *ui.Painter,
	_ ui.Rect,
	cx, cy, scale float32,
	t kit.Tokens,
	layout ChartLayout,
	hover *HoverHit,
) {
	polar := layout.Polar
	outerR := polar.OuterRadius * scale
	innerR := polar.InnerRadius * scale
	if len(polar.Slices) == 0 {
		full := mychart.Sector(cx, cy, innerR, outerR, mychart.Slice{Start: 0, End: 2 * math.Pi})
		p.FillPath(full, kit.Color(layout.Colors.TrackFill))
	}
	var hoveredSlice *PolarSliceLayout
	pctStyle := s.Of(kit.MonoMicroAttrs(t, "0%"), s.FontSize(kit.MicroFontMinSize), s.FontWeight(s.Semibold))
	for i := range polar.Slices {
		sl := polar.Slices[i]
		var offX, offY float32
		if hover != nil && hover.Target.SeriesID == sl.SeriesID && hover.Target.PointIndex == sl.SliceIndex {
			offX, offY = mychart.Polar(0, 0, defaultPolarHoverOffset*scale, sl.Slice.Mid())
			hoveredSlice = &polar.Slices[i]
		}
		secPath := mychart.Sector(cx+offX, cy+offY, innerR, outerR, sl.Slice)
		p.FillPath(secPath, kit.Color(sl.Color))
		if sl.ShowLabel && outerR >= 44 {
			lbl := fmt.Sprintf("%.0f%%", sl.Percent)
			tl := p.ShapeText(lbl, pctStyle, 56)
			if tl != nil {
				dx := (sl.LabelPos.X - polar.Center.X) * scale
				dy := (sl.LabelPos.Y - polar.Center.Y) * scale
				lx := cx + dx + offX - tl.Width/2
				ly := cy + dy + offY - tl.Height/2
				p.Text(tl, lx, ly, kit.Color(ContrastingLabelColor(t.Palette, sl.Color)))
			}
		}
	}

	if innerR >= 22 {
		valText := polar.CenterValue
		subText := polar.CenterTitle
		if hoveredSlice != nil {
			valText = fmt.Sprintf("%.1f%%", hoveredSlice.Percent)
			subText = hoveredSlice.Label
		}
		paintCenterSummary(p, cx, cy, innerR*1.64, valText, subText, t, layout.Colors)
	}
}

func paintCenterSummary(
	p *ui.Painter,
	cx, cy, maxW float32,
	valText, subText string,
	t kit.Tokens,
	colors ChartColors,
) {
	maxW = max(maxW, 44)
	valStyle := s.Of(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Semibold), s.TextAlign(s.Center))
	subStyle := s.Of(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.MicroFontMinSize),
		s.TextAlign(s.Center),
		s.SingleLine(true),
		s.Ellipsis("\u2026"),
	)
	vl := p.ShapeText(valText, valStyle, maxW)
	sl := p.ShapeText(subText, subStyle, maxW)
	totalH := float32(0)
	if vl != nil {
		totalH += vl.Height
	}
	if sl != nil && subText != "" {
		totalH += sl.Height + 2
	}
	curY := cy - totalH/2
	if vl != nil {
		p.Text(vl, cx-vl.Width/2, curY, kit.Color(colors.TitleText))
		curY += vl.Height + 2
	}
	if sl != nil && subText != "" {
		p.Text(sl, cx-sl.Width/2, curY, kit.Color(colors.SubText))
	}
}

func paintRadarChart(
	p *ui.Painter,
	box ui.Rect,
	cx, cy, scale float32,
	t kit.Tokens,
	layout ChartLayout,
	hover *HoverHit,
) {
	radar := layout.Radar
	radius := radar.Radius * scale
	gridCol := kit.Color(layout.Colors.GridLine)
	axisCol := kit.Color(layout.Colors.AxisLine)
	n := len(radar.Axes)
	if n == 0 {
		return
	}

	for ring := 1; ring <= radar.Rings; ring++ {
		r := radius * float32(ring) / float32(radar.Rings)
		var ringPath ui.Path
		for i, ax := range radar.Axes {
			px, py := mychart.Polar(cx, cy, r, ax.Angle)
			if i == 0 {
				ringPath.MoveTo(px, py)
			} else {
				ringPath.LineTo(px, py)
			}
		}
		ringPath.Close()
		p.StrokePath(&ringPath, 1, gridCol)
	}

	lblCol := kit.Color(layout.Colors.TickText)
	lblPad := float32(8)
	for _, ax := range radar.Axes {
		ex, ey := mychart.Polar(cx, cy, radius, ax.Angle)
		var spoke ui.Path
		spoke.MoveTo(cx, cy)
		spoke.LineTo(ex, ey)
		p.StrokePath(&spoke, 1, axisCol)
		ux := (ex - cx) / max(radius, 1)
		uy := (ey - cy) / max(radius, 1)
		axX := ex + ux*lblPad
		axY := ey + uy*lblPad

		var align s.Alignment = s.Center
		maxW := max(box.W-16, 40)
		switch {
		case ux > 0.25:
			align = s.Start
			maxW = max(box.X+box.W-axX-6, 36)
		case ux < -0.25:
			align = s.End
			maxW = max(axX-box.X-6, 36)
		default:
			maxW = min(max(box.W*0.75, 64), 140)
		}
		lblAttrs := []s.Attr{
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextAlign(align),
		}
		if box.W < 200 {
			lblAttrs = append(lblAttrs, s.SingleLine(true), s.Ellipsis("\u2026"))
		}
		lblStyle := s.Of(lblAttrs...)
		tl := p.ShapeText(ax.Label, lblStyle, maxW)
		if tl == nil {
			continue
		}
		var tx, ty float32
		switch {
		case ux > 0.25:
			tx = axX
			ty = axY - tl.Height/2
		case ux < -0.25:
			tx = axX - tl.Width
			ty = axY - tl.Height/2
		case uy < -0.5:
			tx = axX - tl.Width/2
			ty = axY - tl.Height
		default:
			tx = axX - tl.Width/2
			ty = axY
		}
		tx = clampF32(tx, box.X+4, max(box.X+4, box.X+box.W-tl.Width-4))
		ty = clampF32(ty, box.Y+2, max(box.Y+2, box.Y+box.H-tl.Height-2))
		p.Text(tl, tx, ty, lblCol)
	}

	for _, poly := range radar.Polygons {
		if len(poly.Points) == 0 {
			continue
		}
		var pp ui.Path
		for i, pt := range poly.Points {
			px := cx + (pt.X-radar.Center.X)*scale
			py := cy + (pt.Y-radar.Center.Y)*scale
			if i == 0 {
				pp.MoveTo(px, py)
			} else {
				pp.LineTo(px, py)
			}
		}
		pp.Close()
		p.FillPath(&pp, kit.Color(poly.FillColor))
		p.StrokePath(&pp, 2, kit.Color(poly.Color))
		for _, pt := range poly.Points {
			px := cx + (pt.X-radar.Center.X)*scale
			py := cy + (pt.Y-radar.Center.Y)*scale
			fillCircle(p, px, py, 3, kit.Color(poly.Color))
		}
	}

	if hover != nil {
		hx := cx + (hover.Target.Screen.X-radar.Center.X)*scale
		hy := cy + (hover.Target.Screen.Y-radar.Center.Y)*scale
		fillCircle(p, hx, hy, 5.5, kit.Color(hover.Target.Color))
	}
}

func paintRadialGaugeChart(p *ui.Painter, cx, cy, scale float32, t kit.Tokens, layout ChartLayout) {
	rad := layout.Radial
	for _, ring := range rad.Rings {
		rIn := ring.InnerRadius * scale
		rOut := ring.OuterRadius * scale
		track := mychart.Sector(cx, cy, rIn, rOut,
			mychart.Slice{Start: ring.StartAngle, End: ring.TrackEnd})
		p.FillPath(track, kit.Color(ring.TrackColor))
		if ring.EndAngle > ring.StartAngle {
			arc := mychart.Sector(cx, cy, rIn, rOut,
				mychart.Slice{Start: ring.StartAngle, End: ring.EndAngle})
			p.FillPath(arc, kit.Color(ring.Color))
		}
	}
	if rad.CenterValue != "" || rad.CenterTitle != "" {
		sumY := cy
		innerR := rad.InnerRadius * scale
		if rad.Kind == SeriesGauge {
			sumY = cy - innerR*0.32
		}
		paintCenterSummary(p, cx, sumY, innerR*1.76, rad.CenterValue, rad.CenterTitle, t, layout.Colors)
	}
}

func paintCartesianChrome(
	p *ui.Painter,
	ox, oy float32,
	plot RectF,
	plotW float32,
	mapPaintX func(float32) float32,
	t kit.Tokens,
	layout ChartLayout,
) {
	gridCol := kit.Color(layout.Colors.GridLine)
	for _, tk := range layout.YAxis.Ticks {
		p.Line(ox+plot.X, oy+tk.Pos, ox+plot.X+plotW, oy+tk.Pos, 1, gridCol)
	}
	showXGrid := len(layout.Gantt) > 0 || len(layout.Intervals) > 0 ||
		(!layout.XAxis.Categorical && len(layout.Lines) == 0 && len(layout.Bars) == 0 && len(layout.Areas) == 0)
	if showXGrid {
		for _, tk := range layout.XAxis.Ticks {
			px := mapPaintX(tk.Pos)
			p.Line(px, oy+plot.Y, px, oy+plot.Y+plot.H, 1, gridCol)
		}
	}

	for _, band := range layout.BaselineBands {
		bx := mapPaintX(band.Rect.X)
		bw := max(band.Rect.W*(plotW/max(plot.W, 1)), 1)
		p.Fill(ui.Rect{X: bx, Y: oy + band.Rect.Y, W: bw, H: band.Rect.H}, kit.Color(band.Color), 0)
	}

	axisCol := kit.Color(layout.Colors.AxisLine)
	p.Line(ox+plot.X, oy+plot.Y, ox+plot.X, oy+plot.Y+plot.H, 1, axisCol)
	p.Line(ox+plot.X, oy+plot.Y+plot.H, ox+plot.X+plotW, oy+plot.Y+plot.H, 1, axisCol)

	tickStyle := s.Of(kit.MonoMicroAttrs(t, "0"), s.FontSize(kit.MicroFontMinSize))
	yTickStyle := tickStyle
	if layout.YAxis.Categorical {
		yTickStyle = s.Of(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.MicroFontMinSize))
	}
	tickCol := kit.Color(layout.Colors.TickText)
	for _, tk := range layout.YAxis.Ticks {
		tl := p.ShapeText(tk.Label, yTickStyle, max(plot.X-8, 24))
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
}

func paintAreas(p *ui.Painter, oy float32, mapPaintX func(float32) float32, layout ChartLayout) {
	for _, as := range layout.Areas {
		for _, band := range as.Bands {
			if path := buildAreaPath(band, oy, mapPaintX); path != nil {
				p.FillPath(path, kit.Color(as.BandColor))
			}
		}
		for _, seg := range as.Segments {
			fillCol := as.FillColor
			if seg.IsForecast {
				fillCol = AreaFillColor(as.Color, 14)
			}
			if path := buildAreaPath(seg, oy, mapPaintX); path != nil {
				p.FillPath(path, kit.Color(fillCol))
			}
			if len(seg.Top) == 1 {
				fillCircle(p, mapPaintX(seg.Top[0].X), oy+seg.Top[0].Y, defaultPointRadiusDIP, kit.Color(as.Color))
				continue
			}
			if seg.IsForecast {
				var lp ui.Path
				lp.MoveTo(mapPaintX(seg.Top[0].X), oy+seg.Top[0].Y)
				for _, pt := range seg.Top[1:] {
					lp.LineTo(mapPaintX(pt.X), oy+pt.Y)
				}
				lp.Dash(0, dashSegmentDIP, dashGapDIP)
				p.StrokePath(&lp, as.Width, kit.Color(as.Color))
			} else {
				poly := make([][2]float32, len(seg.Top))
				for i, pt := range seg.Top {
					poly[i] = [2]float32{mapPaintX(pt.X), oy + pt.Y}
				}
				p.StrokePolyline(poly, as.Width, kit.Color(as.Color))
			}
		}
	}
}

func buildAreaPath(seg AreaSegmentLayout, oy float32, mapPaintX func(float32) float32) *ui.Path {
	if len(seg.Top) < 2 || len(seg.Bottom) != len(seg.Top) {
		return nil
	}
	var path ui.Path
	path.MoveTo(mapPaintX(seg.Top[0].X), oy+seg.Top[0].Y)
	for _, pt := range seg.Top[1:] {
		path.LineTo(mapPaintX(pt.X), oy+pt.Y)
	}
	for i := len(seg.Bottom) - 1; i >= 0; i-- {
		pt := seg.Bottom[i]
		path.LineTo(mapPaintX(pt.X), oy+pt.Y)
	}
	path.Close()
	return &path
}

func paintConnectors(p *ui.Painter, oy float32, mapPaintX func(float32) float32, layout ChartLayout) {
	for _, c := range layout.Connectors {
		x0, x1 := mapPaintX(c.Start.X), mapPaintX(c.End.X)
		if c.Dashed {
			paintDashedLine(p, x0, oy+c.Start.Y, x1, oy+c.End.Y, 1, kit.Color(c.Color))
		} else {
			p.Line(x0, oy+c.Start.Y, x1, oy+c.End.Y, 1, kit.Color(c.Color))
		}
	}
}

func paintBarsAndLines(
	p *ui.Painter,
	oy, scaleX float32,
	mapPaintX func(float32) float32,
	layout ChartLayout,
) {
	for _, bar := range layout.Bars {
		bx := mapPaintX(bar.Rect.X)
		bw := max(bar.Rect.W*scaleX, 2)
		p.Fill(ui.Rect{X: bx, Y: oy + bar.Rect.Y, W: bw, H: bar.Rect.H}, kit.Color(bar.Color), 2)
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
}

func paintAdvancedCharts(
	p *ui.Painter,
	ox, oy float32,
	plot RectF,
	plotW, scaleX float32,
	mapPaintX func(float32) float32,
	t kit.Tokens,
	layout ChartLayout,
	hover *HoverHit,
) {
	microStyle := s.Of(kit.MonoMicroAttrs(t, "0"), s.FontSize(kit.MicroFontMinSize))
	uiMicro := s.Of(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.MicroFontMinSize))

	for i, seg := range layout.SegmentedBar {
		bx := mapPaintX(seg.Rect.X)
		bw := max(seg.Rect.W*scaleX, 2)
		rad := float32(0)
		if i == 0 || i == len(layout.SegmentedBar)-1 {
			rad = 4
		}
		p.Fill(ui.Rect{X: bx, Y: oy + seg.Rect.Y, W: bw, H: seg.Rect.H}, kit.Color(seg.Color), rad)
		if bw >= 38 {
			lbl := fmt.Sprintf("%.0f%%", seg.Percent)
			if tl := p.ShapeText(lbl, microStyle, bw-4); tl != nil {
				p.Text(tl, bx+(bw-tl.Width)/2, oy+seg.Rect.Y+(seg.Rect.H-tl.Height)/2, kit.Color(seg.TextCol))
			}
		}
	}

	uiMicroSingle := s.Of(
		kit.ApplyUIFont(t.UIFont),
		s.FontSize(kit.MicroFontMinSize),
		s.SingleLine(true),
		s.Ellipsis("\u2026"),
	)
	for _, st := range layout.Funnel {
		tlX, trX := mapPaintX(st.TopLeft.X), mapPaintX(st.TopRight.X)
		blX, brX := mapPaintX(st.BottomLeft.X), mapPaintX(st.BottomRight.X)
		var trap ui.Path
		trap.MoveTo(tlX, oy+st.TopLeft.Y)
		trap.LineTo(trX, oy+st.TopRight.Y)
		trap.LineTo(brX, oy+st.BottomRight.Y)
		trap.LineTo(blX, oy+st.BottomLeft.Y)
		trap.Close()
		p.FillPath(&trap, kit.Color(st.Color))

		fullLbl := fmt.Sprintf("%s \u00b7 %s (%.0f%%)", st.Label, FormatTickValue(st.Value, st.Unit), st.TotalPct)
		shortPct := fmt.Sprintf("%.0f%%", st.TotalPct)
		midLeftX := (tlX + blX) / 2
		midRightX := (trX + brX) / 2
		innerW := max(min(trX-tlX, brX-blX)-12, 0)
		midW := max(midRightX-midLeftX-12, 0)
		cx := (midLeftX + midRightX) / 2
		cy := oy + (st.TopLeft.Y+st.BottomLeft.Y)/2

		measuredFull := p.ShapeText(fullLbl, uiMicroSingle, max(plotW, 120))
		if measuredFull != nil && measuredFull.Width <= innerW {
			p.Text(measuredFull, cx-measuredFull.Width/2, cy-measuredFull.Height/2, kit.Color(st.TextColor))
			continue
		}

		rightEdge := ox + plot.X + plotW - 4
		rightAvail := rightEdge - midRightX - 16
		if rightAvail >= 68 {
			if midW >= 32 {
				if pl := p.ShapeText(shortPct, microStyle, midW); pl != nil && pl.Width <= midW {
					p.Text(pl, cx-pl.Width/2, cy-pl.Height/2, kit.Color(st.TextColor))
				}
			}
			leaderEnd := midRightX + 10
			p.Line(midRightX+2, cy, leaderEnd, cy, 1, kit.Color(layout.Colors.AxisLine))
			if cl := p.ShapeText(fullLbl, uiMicroSingle, rightAvail); cl != nil {
				p.Text(cl, leaderEnd+4, cy-cl.Height/2, kit.Color(layout.Colors.TitleText))
			}
			continue
		}

		pillMaxW := max(plotW-16, 48)
		if cl := p.ShapeText(fullLbl, uiMicroSingle, pillMaxW); cl != nil {
			px := cx - cl.Width/2
			py := cy - cl.Height/2
			pill := ui.Rect{X: px - 6, Y: py - 2, W: cl.Width + 12, H: cl.Height + 4}
			p.Fill(pill, kit.Color(theme.WithOpacity(layout.Colors.PlotBackground, 86)), 4)
			p.Text(cl, px, py, kit.Color(layout.Colors.TitleText))
		}
	}

	if hm := layout.Heatmap; hm != nil {
		tickCol := kit.Color(layout.Colors.TickText)
		colW := plotW / float32(max(len(hm.ColLabels), 1))
		colStride := 1
		if colW < 34 && len(hm.ColLabels) > 2 {
			colStride = max(int(math.Ceil(float64(34/max(colW, 1)))), 1)
		}
		lastDrawnCol := -1000
		for i, cl := range hm.ColLabels {
			if colStride > 1 && i-lastDrawnCol < colStride {
				continue
			}
			lastDrawnCol = i
			lblMaxW := max(colW*float32(colStride)-4, 24)
			if tl := p.ShapeText(cl.Label, uiMicroSingle, lblMaxW); tl != nil {
				tx := clampF32(mapPaintX(cl.Pos)-tl.Width/2, ox+plot.X, max(ox+plot.X, ox+plot.X+plotW-tl.Width))
				p.Text(tl, tx, oy+6, tickCol)
			}
		}
		for _, rl := range hm.RowLabels {
			if tl := p.ShapeText(rl.Label, uiMicroSingle, max(plot.X-8, 24)); tl != nil {
				p.Text(tl, ox+max(plot.X-8-tl.Width, 2), oy+rl.Pos-tl.Height/2, tickCol)
			}
		}
		for _, cell := range hm.Cells {
			cx := mapPaintX(cell.Rect.X)
			cw := max(cell.Rect.W*scaleX, 2)
			r := ui.Rect{X: cx, Y: oy + cell.Rect.Y, W: cw, H: cell.Rect.H}
			p.Fill(r, kit.Color(cell.Color), 3)
			if cw >= 22 && r.H >= 16 {
				if tl := p.ShapeText(cell.Text, microStyle, cw-2); tl != nil && tl.Width <= cw-1 {
					p.Text(tl, r.X+(r.W-tl.Width)/2, r.Y+(r.H-tl.Height)/2, kit.Color(cell.TextColor))
				}
			}
		}
	}

	for _, g := range layout.Gantt {
		bx := mapPaintX(g.Rect.X)
		bw := max(g.Rect.W*scaleX, 4)
		p.Fill(ui.Rect{X: bx, Y: oy + g.Rect.Y, W: bw, H: g.Rect.H}, kit.Color(g.TrackColor), 3)
		if g.ProgressRect != nil {
			pw := max(g.ProgressRect.W*scaleX, 2)
			p.Fill(ui.Rect{X: bx, Y: oy + g.ProgressRect.Y, W: pw, H: g.ProgressRect.H}, kit.Color(g.Color), 3)
		}
	}

	for _, bw := range layout.Distributions {
		cx := mapPaintX(bw.CenterX)
		halfW := max(bw.BoxRect.W*scaleX/2, 5)
		capW := halfW * 0.55
		col := kit.Color(bw.Color)
		p.Line(cx, oy+bw.MinY, cx, oy+bw.Q1Y, 1.5, col)
		p.Line(cx, oy+bw.Q3Y, cx, oy+bw.MaxY, 1.5, col)
		p.Line(cx-capW, oy+bw.MinY, cx+capW, oy+bw.MinY, 1.5, col)
		p.Line(cx-capW, oy+bw.MaxY, cx+capW, oy+bw.MaxY, 1.5, col)
		boxRect := ui.Rect{X: cx - halfW, Y: oy + bw.BoxRect.Y, W: halfW * 2, H: bw.BoxRect.H}
		p.Fill(boxRect, kit.Color(bw.Fill), 2)
		p.Border(boxRect, col, 1.5, 2)
		p.Line(cx-halfW, oy+bw.MedianY, cx+halfW, oy+bw.MedianY, 2.25, col)
	}

	for _, db := range layout.Dumbbells {
		sx := mapPaintX(db.StartPos.X)
		ex := mapPaintX(db.EndPos.X)
		cy := oy + db.StartPos.Y
		p.Line(sx, cy, ex, cy, 3, kit.Color(db.LineColor))
		fillCircle(p, sx, cy, 4.5, kit.Color(db.StartColor))
		fillCircle(p, sx, cy, 2.2, kit.Color(layout.Colors.PlotBackground))
		fillCircle(p, ex, cy, 5, kit.Color(db.EndColor))
	}

	for _, iv := range layout.Intervals {
		lx := mapPaintX(iv.LowPos.X)
		cx := mapPaintX(iv.CenterPt.X)
		hx := mapPaintX(iv.HighPos.X)
		cy := oy + iv.CenterPt.Y
		col := kit.Color(iv.Color)
		p.Line(lx, cy, hx, cy, 2, col)
		p.Line(lx, cy-5, lx, cy+5, 1.5, col)
		p.Line(hx, cy-5, hx, cy+5, 1.5, col)
		fillCircle(p, cx, cy, 4.5, col)
	}

	for _, row := range layout.StatusRows {
		if tl := p.ShapeText(row.Label, uiMicro, max(plot.X-8, 28)); tl != nil {
			p.Text(tl, ox+max(plot.X-8-tl.Width, 2), oy+row.LabelY-tl.Height/2, kit.Color(layout.Colors.TitleText))
		}
		for _, c := range row.Cells {
			cx := mapPaintX(c.Rect.X)
			cw := max(c.Rect.W*scaleX, 2)
			p.Fill(ui.Rect{X: cx, Y: oy + c.Rect.Y, W: cw, H: c.Rect.H}, kit.Color(c.Color), 2)
		}
		if tl := p.ShapeText(row.AvailabilityStr, microStyle, 56); tl != nil {
			p.Text(tl, ox+plot.X+plotW+8, oy+row.LabelY-tl.Height/2, kit.Color(layout.Colors.SubText))
		}
	}

	microSingle := s.Of(
		kit.MonoMicroAttrs(t, "0"),
		s.FontSize(kit.MicroFontMinSize),
		s.SingleLine(true),
		s.Ellipsis("\u2026"),
	)
	for _, row := range layout.Leaderboard {
		cy := oy + row.TrackRect.Y + row.TrackRect.H/2
		leftTxt := fmt.Sprintf("#%d %s", row.Rank, row.Label)
		if tl := p.ShapeText(leftTxt, uiMicro, max(plot.X-10, 32)); tl != nil {
			p.Text(tl, ox+4, cy-tl.Height/2, kit.Color(layout.Colors.TitleText))
		}
		tx := mapPaintX(row.TrackRect.X)
		tw := max(row.TrackRect.W*scaleX, 4)
		fw := max(row.FillRect.W*scaleX, 2)
		p.Fill(ui.Rect{X: tx, Y: oy + row.TrackRect.Y, W: tw, H: row.TrackRect.H}, kit.Color(layout.Colors.TrackFill), 4)
		p.Fill(ui.Rect{X: tx, Y: oy + row.FillRect.Y, W: fw, H: row.FillRect.H}, kit.Color(row.Color), 4)
		valX := ox + plot.X + plotW + 8
		if tl := p.ShapeText(row.ValueText, microSingle, 112); tl != nil {
			p.Text(tl, valX, cy-tl.Height/2, kit.Color(layout.Colors.TitleText))
			valX += tl.Width + 6
		}
		if row.DeltaText != "" {
			if tl := p.ShapeText(row.DeltaText, microSingle, 56); tl != nil {
				p.Text(tl, valX, cy-tl.Height/2, kit.Color(row.DeltaColor))
			}
		}
	}

	if sp := layout.Sparkline; sp != nil && len(sp.Points) > 0 {
		if len(sp.Area) >= 3 {
			var ap ui.Path
			ap.MoveTo(mapPaintX(sp.Area[0].X), oy+sp.Area[0].Y)
			for _, pt := range sp.Area[1:] {
				ap.LineTo(mapPaintX(pt.X), oy+pt.Y)
			}
			ap.Close()
			p.FillPath(&ap, kit.Color(sp.FillColor))
		}
		if len(sp.Points) >= 2 {
			poly := make([][2]float32, len(sp.Points))
			for i, pt := range sp.Points {
				poly[i] = [2]float32{mapPaintX(pt.X), oy + pt.Y}
			}
			p.StrokePolyline(poly, 1.75, kit.Color(sp.Color))
		}
		if sp.LastPoint != nil {
			fillCircle(p, mapPaintX(sp.LastPoint.X), oy+sp.LastPoint.Y, 3, kit.Color(sp.Color))
		}
		if hover != nil {
			fillCircle(p, mapPaintX(hover.Target.Screen.X), oy+hover.Target.Screen.Y, 4.5, kit.Color(sp.Color))
		}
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
