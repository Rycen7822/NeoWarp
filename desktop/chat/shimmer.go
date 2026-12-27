package chat

import (
	"math"
	"sync"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

const (
	textShimmerCycleMS = int64(1600)
	textShimmerSweepMS = int64(1350)
	textShimmerFPS     = float32(30)
)

const textShimmerShaderSrc = `package main

var Phase float
var Intensity float
var Highlight vec4

func ColorEffect(pos vec2, color vec4) vec4 {
	if color.a <= 0.001 || Intensity <= 0.001 {
		return color
	}
	w := max(rectSize().x, 48.0)
	band := clamp(w*0.30, 32.0, 110.0)
	u := pos.x - pos.y*0.35
	center := -band + Phase*(w+2.0*band)
	t := clamp(1.0-abs(u-center)/band, 0.0, 1.0)
	glow := t * t * (3.0 - 2.0*t) * Intensity
	hi := Highlight.rgb * color.a
	return vec4(mix(color.rgb, hi, glow), color.a)
}
`

var (
	textShimmerOnce   sync.Once
	textShimmerShader *shader.Shader
)

func compiledTextShimmerShader() *shader.Shader {
	textShimmerOnce.Do(func() {
		textShimmerShader = shader.MustCompile(textShimmerShaderSrc)
	})
	return textShimmerShader
}

func shimmerHighlightForTokens(ct chatTokens) (s.Color, float32) {
	if ct.IsLight {
		return ct.CanvasBG, 0.78
	}
	return ct.PrimaryHoverFill, 0.94
}

type textShimmerEffect struct {
	highlight func() (s.Color, float32)
}

func (fx textShimmerEffect) EffectMargin() ui.Point { return ui.Point{} }

func (fx textShimmerEffect) PaintEffect(p *ui.Painter, box ui.Rect, content *ui.Bitmap, inset ui.Point) {
	if content == nil {
		return
	}
	hi, intensity := s.Color{}, float32(0)
	if fx.highlight != nil {
		hi, intensity = fx.highlight()
	}
	phase := float32(0)
	if p.ReduceMotion() {
		intensity = 0
	} else {
		ms := p.Now().UnixMilli() % textShimmerCycleMS
		if ms < 0 {
			ms += textShimmerCycleMS
		}
		if ms < textShimmerSweepMS {
			phase = float32(ms) / float32(textShimmerSweepMS)
		} else {
			phase = 1
			intensity = 0
		}
	}
	sh := compiledTextShimmerShader()
	sh.Effect(shader.Options{
		Uniforms: map[string]any{
			"Phase":     phase,
			"Intensity": intensity,
			"Highlight": hi,
		},
	}).PaintEffect(p, box, content, inset)
}

func bindTextShimmer(
	el ui.Element,
	active func() bool,
	activePeek func() bool,
	highlight func() (s.Color, float32),
) ui.Element {
	fx := textShimmerEffect{highlight: highlight}
	el.DrawOver(func(p *ui.Painter, _ ui.Rect) {
		if activePeek != nil && activePeek() && !p.ReduceMotion() {
			p.AnimationFrameRate(textShimmerFPS)
		}
	})
	if activePeek != nil && activePeek() {
		el.Effect(fx)
	}
	if active != nil {
		ui.Watch(active, func(on, prev bool) {
			if on == prev {
				return
			}
			if on {
				el.Effect(fx)
			} else {
				el.Effect(nil)
			}
		})
	}
	return el
}

func applyStaticTextShimmer(el ui.Element, active bool, ct chatTokens) ui.Element {
	if !active {
		return el
	}
	hi, intensity := shimmerHighlightForTokens(ct)
	fx := textShimmerEffect{
		highlight: func() (s.Color, float32) { return hi, intensity },
	}
	el.DrawOver(func(p *ui.Painter, _ ui.Rect) {
		if !p.ReduceMotion() {
			p.AnimationFrameRate(textShimmerFPS)
		}
	})
	return el.Effect(fx)
}

const (
	matrixPulseDurMS  = float64(1800)
	matrixPulsePeak   = 0.4
	matrixPulseStepMS = float64(120)
	matrixMinOpacity  = float32(0.18)
	matrixMinScale    = float32(0.86)
	matrixMaxScale    = float32(1.06)
	matrixLoaderFPS   = float32(30)
)

func cubicBezierEase(x1, y1, x2, y2, x float64) float64 {
	if x <= 0 {
		return 0
	}
	if x >= 1 {
		return 1
	}
	t := x
	for range 5 {
		u := 1 - t
		cx := 3*u*u*t*x1 + 3*u*t*t*x2 + t*t*t
		dx := 3*u*u*x1 + 6*u*t*(x2-x1) + 3*t*t*(1-x2)
		if dx < 1e-6 && dx > -1e-6 {
			break
		}
		t -= (cx - x) / dx
		if t < 0 {
			t = 0
		} else if t > 1 {
			t = 1
		}
	}
	u := 1 - t
	return 3*u*u*t*y1 + 3*u*t*t*y2 + t*t*t
}

func matrixPulseProgress(elapsedMS float64) float32 {
	phase := elapsedMS / matrixPulseDurMS
	phase -= float64(int64(phase))
	if phase < 0 {
		phase += 1
	}
	if phase < matrixPulsePeak {
		return float32(cubicBezierEase(0.4, 0, 0.2, 1, phase/matrixPulsePeak))
	}
	return float32(1 - cubicBezierEase(0.4, 0, 0.2, 1, (phase-matrixPulsePeak)/(1-matrixPulsePeak)))
}

func matrixCellTone(ct chatTokens, diag int) s.Color {
	if ct.IsLight {
		switch diag {
		case 0, 4:
			return ct.StrongInk
		case 2:
			return ct.MutedInk
		default:
			return ct.BodyInk
		}
	}
	switch diag {
	case 0, 4:
		return ct.PrimaryHoverFill
	case 2:
		return ct.StrongInk
	default:
		return ct.BodyInk
	}
}

func activityMatrixSize(ct chatTokens) float32 {
	sz := ct.BodySize * 0.85
	if sz < 10 {
		return 10
	}
	if sz > 14 {
		return 14
	}
	return sz
}

const compactingPulseDurMS = 2600.0

func compactingLoaderSize(ct chatTokens) float32 {
	sz := ct.BodySize
	if sz < 13 {
		return 13
	}
	if sz > 16 {
		return 16
	}
	return sz
}

func compactingPulseState(elapsedMS float64) (compress, outerAlpha, coreAlpha float32) {
	phase := elapsedMS / compactingPulseDurMS
	phase -= float64(int64(phase))
	if phase < 0 {
		phase += 1
	}
	switch {
	case phase < 0.4:
		u := phase / 0.4
		compress = float32(cubicBezierEase(0.72, 0, 0.22, 1, u))
		outerAlpha = float32(0.45 * (1 - u))
	case phase < 0.58:
		compress = 1
		outerAlpha = 0
	case phase < 0.88:
		u := (phase - 0.58) / 0.30
		compress = float32(1 - cubicBezierEase(0.4, 0, 0.2, 1, u))
		outerAlpha = float32(0.45 * u)
	default:
		compress = 0
		outerAlpha = 0.45
	}
	switch {
	case phase >= 0.36 && phase < 0.49:
		coreAlpha = float32((phase - 0.36) / 0.13)
	case phase >= 0.49 && phase < 0.72:
		coreAlpha = float32(1 - (phase-0.49)/0.23)
	default:
		coreAlpha = 0
	}
	return compress, outerAlpha, coreAlpha
}

func renderCompactingLoader(size float32, ct chatTokens) {
	ui.Box().Style(s.Size(size), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		side := min(r.W, r.H)
		if side <= 2 {
			return
		}
		sc := side / 24.0
		ox := r.X + (r.W-side)/2
		oy := r.Y + (r.H-side)/2
		px := func(x float32) float32 { return ox + x*sc }
		py := func(y float32) float32 { return oy + y*sc }

		reduce := p.ReduceMotion()
		var compress, outerAlpha, coreAlpha float32
		if reduce {
			compress, outerAlpha, coreAlpha = 0.5, 0.22, 0.7
		} else {
			p.AnimationFrameRate(matrixLoaderFPS)
			compress, outerAlpha, coreAlpha = compactingPulseState(float64(p.Now().UnixMilli()))
		}

		ink := ct.StrongInk
		strokeCorner := func(x0, y0, x1, y1, x2, y2 float32, col s.Color) {
			var path ui.Path
			path.MoveTo(px(x0), py(y0))
			path.LineTo(px(x1), py(y1))
			path.LineTo(px(x2), py(y2))
			p.StrokePath(&path, max(1.25*sc, 1.0), col)
		}
		topBracketDY := 4.5 * compress
		botBracketDY := -4.5 * compress
		bracketCol := ink.Alpha(0.45)
		strokeCorner(3, 6+topBracketDY, 3, 3.5+topBracketDY, 5.5, 3.5+topBracketDY, bracketCol)
		strokeCorner(21, 6+topBracketDY, 21, 3.5+topBracketDY, 18.5, 3.5+topBracketDY, bracketCol)
		strokeCorner(3, 18+botBracketDY, 3, 20.5+botBracketDY, 5.5, 20.5+botBracketDY, bracketCol)
		strokeCorner(21, 18+botBracketDY, 21, 20.5+botBracketDY, 18.5, 20.5+botBracketDY, bracketCol)

		fillHLine := func(x1, x2, y, alpha float32) {
			if alpha <= 0.005 {
				return
			}
			half := float32(0.75)
			h := max(1.5*sc, 1.0)
			p.Fill(ui.Rect{
				X: px(x1 - half),
				Y: py(y) - h/2,
				W: (x2 - x1 + 2*half) * sc,
				H: h,
			}, ink.Alpha(alpha), 0)
		}
		fillHLine(6, 18, 5+7*compress, outerAlpha)
		fillHLine(4.5, 19.5, 9.5+2.5*compress, 0.85)
		fillHLine(5.5, 18.5, 14.5-2.5*compress, 0.85)
		fillHLine(7.5, 16.5, 19-7*compress, outerAlpha)

		if coreAlpha > 0.005 {
			p.Fill(ui.Rect{
				X: px(10.2),
				Y: py(10.2),
				W: 3.6 * sc,
				H: 3.6 * sc,
			}, ink.Alpha(coreAlpha), 0)
		}
	})
}

func renderActivityMatrixLoader(size float32, ct chatTokens) {
	ui.Box().Style(s.Size(size), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		side := min(r.W, r.H)
		if side <= 2 {
			return
		}
		inset := max(side*0.08, 0.75)
		span := side - 2*inset
		cell := span / 4.0
		step := cell * 1.5
		ox := r.X + (r.W-span)/2 + cell/2
		oy := r.Y + (r.H-span)/2 + cell/2
		baseRX := cell * (1.5 / 7.0)

		reduce := p.ReduceMotion()
		nowMS := float64(p.Now().UnixMilli())
		if !reduce {
			p.AnimationFrameRate(matrixLoaderFPS)
		}

		for row := range 3 {
			for col := range 3 {
				diag := row + col
				var k float32
				if reduce {
					k = 0.25 + 0.15*float32(4-diag)
				} else {
					k = matrixPulseProgress(nowMS - float64(diag)*matrixPulseStepMS)
				}
				alpha := matrixMinOpacity + (1-matrixMinOpacity)*k
				scale := matrixMinScale + (matrixMaxScale-matrixMinScale)*k
				w := cell * scale
				cx := ox + float32(col)*step
				cy := oy + float32(row)*step
				tone := matrixCellTone(ct, diag)
				p.Fill(ui.Rect{X: cx - w/2, Y: cy - w/2, W: w, H: w}, tone.Alpha(alpha), baseRX*scale)
			}
		}
	})
}

const (
	thinkingBrainCycleMS = 2600.0
	thinkingBrainFPS     = float32(30)
	thinkingBrainMinY    = float32(9.625)
	thinkingBrainMaxY    = float32(55.8)
)

type brainCurve struct {
	x0, y0 float32
	segs   [][6]float32
}

var brainRimCurves = []brainCurve{
	{
		x0: 25.5, y0: 44.2,
		segs: [][6]float32{
			{29.5, 45.6, 35.8, 45.2, 40.6, 43.2},
			{43.4, 42.0, 45.2, 40.2, 45.6, 38.2},
			{44.5, 37.8, 43.4, 37.5, 42.6, 36.8},
			{45.2, 37.6, 48.6, 38.2, 51.8, 37.0},
			{55.6, 35.5, 58.2, 31.8, 58.4, 27.2},
			{58.6, 22.8, 56.6, 18.6, 53.0, 15.8},
			{51.6, 14.7, 50.4, 14.5, 49.4, 13.8},
			{47.6, 12.2, 44.6, 10.6, 41.2, 10.2},
			{39.4, 10.0, 38.2, 10.6, 37.2, 10.2},
			{35.0, 9.4, 32.0, 9.4, 29.8, 10.4},
			{28.2, 10.0, 25.4, 10.2, 23.0, 11.4},
			{21.2, 12.3, 20.0, 12.6, 18.6, 13.2},
			{15.2, 14.6, 12.0, 17.2, 9.8, 20.8},
			{8.8, 22.4, 8.2, 23.6, 7.4, 25.4},
			{6.2, 28.4, 6.6, 32.4, 8.8, 35.4},
			{10.4, 37.4, 12.6, 38.4, 15.2, 38.6},
		},
	},
	{
		x0: 12.2, y0: 38.0,
		segs: [][6]float32{
			{10.4, 41.4, 11.4, 46.2, 14.8, 49.0},
			{17.8, 51.4, 22.4, 51.6, 25.6, 49.4},
			{27.2, 48.2, 27.8, 46.4, 27.2, 44.4},
		},
	},
	{
		x0: 26.6, y0: 45.2,
		segs: [][6]float32{
			{26.8, 48.6, 26.4, 52.2, 26.8, 55.8},
		},
	},
	{
		x0: 33.6, y0: 44.6,
		segs: [][6]float32{
			{34.4, 46.6, 33.8, 48.8, 32.0, 50.2},
			{30.8, 51.4, 30.6, 53.6, 30.6, 55.8},
		},
	},
}

var brainGyriCurves = []brainCurve{
	{x0: 34.5, y0: 28.5, segs: [][6]float32{{33.2, 24.0, 34.4, 20.0, 32.6, 16.4}, {31.4, 14.0, 31.8, 11.8, 31.2, 10.6}}},
	{x0: 32.0, y0: 29.2, segs: [][6]float32{{35.6, 31.2, 39.2, 33.4, 42.6, 36.4}}},
	{x0: 32.0, y0: 29.2, segs: [][6]float32{{28.2, 28.0, 24.8, 27.6, 22.0, 29.0}, {20.4, 29.8, 19.8, 27.8, 20.6, 25.8}}},
	{x0: 34.2, y0: 26.8, segs: [][6]float32{{38.8, 25.2, 43.2, 26.6, 47.6, 25.0}, {50.8, 23.8, 53.2, 25.4, 54.4, 27.6}}},
	{x0: 33.2, y0: 20.6, segs: [][6]float32{{37.4, 18.8, 41.8, 19.6, 45.6, 17.6}, {48.0, 16.4, 49.6, 17.4, 50.2, 19.4}}},
	{x0: 33.0, y0: 32.4, segs: [][6]float32{{36.8, 34.8, 40.2, 36.2, 43.4, 39.2}, {41.2, 40.8, 37.2, 41.6, 32.6, 41.0}}},
	{x0: 31.0, y0: 26.8, segs: [][6]float32{{27.2, 23.6, 24.4, 20.2, 21.4, 17.8}, {18.8, 15.8, 15.8, 17.2, 14.4, 19.8}}},
	{x0: 29.4, y0: 29.4, segs: [][6]float32{{24.6, 31.4, 19.4, 31.6, 14.8, 30.2}, {11.8, 29.2, 10.4, 31.4, 11.2, 33.8}}},
	{x0: 30.0, y0: 32.8, segs: [][6]float32{{27.4, 36.2, 24.2, 38.8, 19.4, 41.2}, {16.6, 42.6, 14.6, 44.2, 13.6, 45.8}}},
}

var brainFineCurves = []brainCurve{
	{x0: 38.2, y0: 19.2, segs: [][6]float32{{39.4, 16.2, 38.4, 13.6, 40.2, 12.2}}},
	{x0: 44.2, y0: 25.6, segs: [][6]float32{{45.2, 22.8, 47.6, 21.8, 49.8, 22.4}}},
	{x0: 41.8, y0: 31.6, segs: [][6]float32{{45.4, 31.0, 48.8, 32.6, 52.0, 31.2}}},
	{x0: 25.8, y0: 21.4, segs: [][6]float32{{25.6, 17.6, 27.6, 14.6, 26.4, 12.2}}},
	{x0: 18.6, y0: 23.6, segs: [][6]float32{{15.2, 22.8, 13.0, 24.6, 10.6, 24.4}}},
	{x0: 28.6, y0: 36.8, segs: [][6]float32{{31.8, 38.0, 35.6, 38.2, 39.2, 37.0}}},
	{x0: 27.2, y0: 39.2, segs: [][6]float32{{25.0, 41.6, 23.2, 43.2, 21.4, 43.8}}},
	{x0: 12.6, y0: 40.4, segs: [][6]float32{{16.0, 41.6, 21.0, 41.6, 25.4, 40.2}}},
	{x0: 12.0, y0: 43.0, segs: [][6]float32{{15.8, 44.4, 21.4, 44.4, 26.4, 42.6}}},
	{x0: 12.6, y0: 45.6, segs: [][6]float32{{16.2, 47.0, 21.4, 47.0, 26.2, 45.2}}},
	{x0: 14.4, y0: 48.0, segs: [][6]float32{{17.6, 49.2, 21.6, 49.2, 25.0, 47.6}}},
	{x0: 17.2, y0: 49.8, segs: [][6]float32{{19.4, 50.4, 21.8, 50.2, 23.4, 49.4}}},
}

var brainRimWashBaseStops = [5][2]float32{
	{0.00, 0.00},
	{0.35, 0.72},
	{0.55, 1.00},
	{0.78, 0.45},
	{1.00, 0.00},
}

type thinkingBrainPulseTier struct {
	glowFrom, glowTo float32
	coreFrom, coreTo float32
	glowAlpha        float32
	coreAlpha        float32
}

type thinkingBrainAnimState struct {
	rimY1, rimY2     float32
	rimGlowAlpha     float32
	rimSharpAlpha    float32
	tiers            [3]thinkingBrainPulseTier
	haloR, haloAlpha float32
	coreR, coreAlpha float32
}

const stepRowIconGap = float32(5)

func stepRowIconSize(ct chatTokens) float32 {
	sz := ct.BodySize
	if sz < 12 {
		return 12
	}
	if sz > 18 {
		return 18
	}
	return sz
}

func stepRowIconSlotSize(ct chatTokens) float32 {
	return stepRowIconSize(ct) + 2
}

func stepRowTextIndent(ct chatTokens) float32 {
	return stepRowIconSlotSize(ct) + stepRowIconGap
}

func renderStepIconSlot(ct chatTokens, content func(), extra ...s.Attr) {
	attrs := make([]s.Attr, 0, 4+len(extra))
	attrs = append(attrs,
		s.Size(stepRowIconSlotSize(ct)),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.NoShrink(true),
	)
	attrs = append(attrs, extra...)
	ui.Box().Style(attrs...).Children(content)
}

func thinkingBrainSize(ct chatTokens) float32 {
	return stepRowIconSize(ct) + 1
}

func searchLensSize(ct chatTokens) float32 {
	return stepRowIconSlotSize(ct)
}

func commandTerminalSize(ct chatTokens) float32 {
	return stepRowIconSize(ct) + 1
}

func renderStepToolIcon(iconName string, ct chatTokens, live bool, override s.Color) {
	switch iconName {
	case icons.Lightbulb:
		renderThinkingBrainIcon(thinkingBrainSize(ct), ct, live)
	case icons.Search:
		renderSearchLensIcon(searchLensSize(ct), ct, live, override)
	case icons.Terminal:
		renderCommandTerminalIcon(commandTerminalSize(ct), ct, live, override)
	case icons.SubagentSpawn, icons.SubagentKill:
		icons.Render(iconName, stepRowIconSize(ct)+1)
	default:
		icons.Render(iconName, stepRowIconSize(ct))
	}
}

func evalLinearKeyframes(phase float64, times, values []float64) float32 {
	if len(times) == 0 || len(values) == 0 {
		return 0
	}
	if phase <= times[0] {
		return float32(values[0])
	}
	last := len(times) - 1
	if phase >= times[last] {
		return float32(values[last])
	}
	for i := 0; i < last; i++ {
		if phase <= times[i+1] {
			span := times[i+1] - times[i]
			if span <= 0 {
				return float32(values[i+1])
			}
			u := (phase - times[i]) / span
			return float32(values[i] + (values[i+1]-values[i])*u)
		}
	}
	return float32(values[last])
}

func thinkingBrainPulseTrim(offset, dashLen float32) (float32, float32) {
	from := max(float32(0), -offset/100.0)
	to := min(float32(1), (-offset+dashLen)/100.0)
	if to <= from+0.001 {
		return 0, 0
	}
	return from, to
}

func thinkingBrainStateAt(elapsedMS float64) thinkingBrainAnimState {
	phase := elapsedMS / thinkingBrainCycleMS
	phase -= float64(int64(phase))
	if phase < 0 {
		phase += 1
	}

	var st thinkingBrainAnimState

	switch {
	case phase <= 0.14:
		st.rimY1 = -28
	case phase >= 0.64:
		st.rimY1 = 56
	default:
		e := cubicBezierEase(0.38, 0, 0.22, 1, (phase-0.14)/0.50)
		st.rimY1 = float32(-28 + 84*e)
	}
	st.rimY2 = st.rimY1 + 36

	rimAlphaTimes := []float64{0, 0.14, 0.19, 0.58, 0.64, 1}
	st.rimGlowAlpha = evalLinearKeyframes(phase, rimAlphaTimes, []float64{0, 0, 0.36, 0.36, 0, 0})
	st.rimSharpAlpha = evalLinearKeyframes(phase, rimAlphaTimes, []float64{0, 0, 1, 1, 0, 0})

	for tier := range 3 {
		start := 0.04 + float64(tier)*0.03
		end := start + 0.44
		var e float64
		switch {
		case phase <= start:
			e = 0
		case phase >= end:
			e = 1
		default:
			e = cubicBezierEase(0.38, 0, 0.2, 1, (phase-start)/0.44)
		}
		glowOff := float32(28 - 133*e)
		coreOff := float32(24 - 129*e)
		gFrom, gTo := thinkingBrainPulseTrim(glowOff, 24)
		cFrom, cTo := thinkingBrainPulseTrim(coreOff, 18)

		opTimes := []float64{0, start, start + 0.06, start + 0.33, end, 1}
		st.tiers[tier] = thinkingBrainPulseTier{
			glowFrom:  gFrom,
			glowTo:    gTo,
			coreFrom:  cFrom,
			coreTo:    cTo,
			glowAlpha: evalLinearKeyframes(phase, opTimes, []float64{0, 0, 0.32, 0.32, 0, 0}),
			coreAlpha: evalLinearKeyframes(phase, opTimes, []float64{0, 0, 1, 1, 0, 0}),
		}
	}

	st.haloR = evalLinearKeyframes(phase, []float64{0, 0.14, 0.30, 1}, []float64{1.6, 5.2, 1.6, 1.6})
	st.haloAlpha = evalLinearKeyframes(phase, []float64{0, 0.08, 0.28, 1}, []float64{0, 0.32, 0, 0})
	st.coreR = evalLinearKeyframes(phase, []float64{0, 0.10, 0.28, 1}, []float64{1.2, 2.3, 1.2, 1.2})
	st.coreAlpha = evalLinearKeyframes(phase, []float64{0, 0.07, 0.28, 1}, []float64{0.28, 1, 0.28, 0.28})
	return st
}

func sampleBrainRimWashAlpha(y, y1, y2 float32) float32 {
	if y <= y1 || y >= y2 || y2 <= y1 {
		return 0
	}
	u := (y - y1) / (y2 - y1)
	for i := 0; i < len(brainRimWashBaseStops)-1; i++ {
		a0, v0 := brainRimWashBaseStops[i][0], brainRimWashBaseStops[i][1]
		a1, v1 := brainRimWashBaseStops[i+1][0], brainRimWashBaseStops[i+1][1]
		if u <= a1 {
			if a1 <= a0 {
				return v1
			}
			return v0 + (v1-v0)*((u-a0)/(a1-a0))
		}
	}
	return 0
}

func buildBrainRimWashGradient(ink s.Color, y1, y2, groupAlpha, yTop, yBot float32) ui.LinearGradient {
	span := yBot - yTop
	if span <= 0 {
		span = 1
	}
	stops := make([]ui.GradientStop, 0, 7)
	stops = append(stops, ui.GradientStop{
		Color: ink.Alpha(sampleBrainRimWashAlpha(yTop, y1, y2) * groupAlpha),
		At:    0,
	})
	for _, st := range brainRimWashBaseStops {
		sy := y1 + st[0]*(y2-y1)
		if sy > yTop+0.001 && sy < yBot-0.001 {
			stops = append(stops, ui.GradientStop{
				Color: ink.Alpha(st[1] * groupAlpha),
				At:    (sy - yTop) / span,
			})
		}
	}
	stops = append(stops, ui.GradientStop{
		Color: ink.Alpha(sampleBrainRimWashAlpha(yBot, y1, y2) * groupAlpha),
		At:    1,
	})
	return ui.LinearGradient{Angle: 180, Stops: stops}
}

func appendBrainCurve(path *ui.Path, c brainCurve, ox, oy, sc float32) {
	path.MoveTo(ox+c.x0*sc, oy+c.y0*sc)
	for _, seg := range c.segs {
		path.CubeTo(
			ox+seg[0]*sc, oy+seg[1]*sc,
			ox+seg[2]*sc, oy+seg[3]*sc,
			ox+seg[4]*sc, oy+seg[5]*sc,
		)
	}
}

func buildBrainCurvesPath(curves []brainCurve, ox, oy, sc float32) ui.Path {
	var path ui.Path
	path.Cap(ui.RoundCap).Join(ui.RoundJoin)
	for _, c := range curves {
		appendBrainCurve(&path, c, ox, oy, sc)
	}
	return path
}

func renderThinkingBrainIcon(size float32, ct chatTokens, live bool) {
	ui.Box().Style(s.Size(size), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		side := min(r.W, r.H)
		if side <= 2 {
			return
		}
		sc := side / 64.0
		ox := r.X + (r.W-side)/2
		oy := r.Y + (r.H-side)/2

		ink := ct.BodyInk
		if live || p.Hovered() {
			ink = ct.StrongInk
		}

		rimPath := buildBrainCurvesPath(brainRimCurves, ox, oy, sc)
		p.StrokePath(&rimPath, 2.05*sc, ink.Alpha(0.72))

		var anim thinkingBrainAnimState
		animate := live && !p.ReduceMotion()
		if animate {
			p.AnimationFrameRate(thinkingBrainFPS)
			anim = thinkingBrainStateAt(float64(p.Now().UnixMilli()))
		} else {
			anim = thinkingBrainAnimState{
				coreR:     1.2,
				coreAlpha: 0.28,
			}
		}

		if animate && anim.rimGlowAlpha > 0.005 {
			g := buildBrainRimWashGradient(
				ink, anim.rimY1, anim.rimY2, anim.rimGlowAlpha,
				thinkingBrainMinY-2.5, thinkingBrainMaxY+2.5,
			)
			p.StrokePathGradient(&rimPath, 5.0*sc, g)
		}
		if animate && anim.rimSharpAlpha > 0.005 {
			g := buildBrainRimWashGradient(
				ink, anim.rimY1, anim.rimY2, anim.rimSharpAlpha,
				thinkingBrainMinY-1.175, thinkingBrainMaxY+1.175,
			)
			p.StrokePathGradient(&rimPath, 2.35*sc, g)
		}

		gyriPath := buildBrainCurvesPath(brainGyriCurves, ox, oy, sc)
		p.StrokePath(&gyriPath, 1.4*sc, ink.Alpha(0.40))

		finePath := buildBrainCurvesPath(brainFineCurves, ox, oy, sc)
		p.StrokePath(&finePath, 0.95*sc, ink.Alpha(0.46))

		if animate {
			var pulsePath ui.Path
			for i, curve := range brainGyriCurves {
				tier := anim.tiers[i%3]
				if tier.glowAlpha > 0.005 && tier.glowTo > tier.glowFrom {
					pulsePath.Reset().Cap(ui.RoundCap).Join(ui.RoundJoin)
					appendBrainCurve(&pulsePath, curve, ox, oy, sc)
					pulsePath.Trim(tier.glowFrom, tier.glowTo)
					p.StrokePath(&pulsePath, 4.1*sc, ink.Alpha(tier.glowAlpha))
				}
				if tier.coreAlpha > 0.005 && tier.coreTo > tier.coreFrom {
					pulsePath.Reset().Cap(ui.RoundCap).Join(ui.RoundJoin)
					appendBrainCurve(&pulsePath, curve, ox, oy, sc)
					pulsePath.Trim(tier.coreFrom, tier.coreTo)
					p.StrokePath(&pulsePath, 1.6*sc, ink.Alpha(tier.coreAlpha))
				}
			}
		}

		if animate && anim.haloAlpha > 0.005 {
			var halo ui.Path
			halo.Circle(ox+32*sc, oy+29*sc, anim.haloR*sc)
			p.FillPath(&halo, ink.Alpha(anim.haloAlpha))
		}
		if anim.coreAlpha > 0.005 {
			var core ui.Path
			core.Circle(ox+32*sc, oy+29*sc, anim.coreR*sc)
			p.FillPath(&core, ink.Alpha(anim.coreAlpha))
		}
	})
}

const (
	searchLensScanMS = 2400.0
	searchLensRingMS = 3200.0
	searchLensFPS    = float32(30)
)

var searchLensFineLines = [16][4]float32{
	{43.2, 28, 44.8, 28},
	{41.16, 35.6, 42.55, 36.4},
	{35.6, 41.16, 36.4, 42.55},
	{28, 43.2, 28, 44.8},
	{20.4, 41.16, 19.6, 42.55},
	{14.84, 35.6, 13.45, 36.4},
	{12.8, 28, 11.2, 28},
	{14.84, 20.4, 13.45, 19.6},
	{20.4, 14.84, 19.6, 13.45},
	{28, 12.8, 28, 11.2},
	{35.6, 14.84, 36.4, 13.45},
	{41.16, 20.4, 42.55, 19.6},
	{28, 16, 28, 19},
	{28, 37, 28, 40},
	{16, 28, 19, 28},
	{37, 28, 40, 28},
}

var searchLensInnerLines = [4][4]float32{
	{42.2, 45.8, 45.8, 42.2},
	{20, 23, 35, 23},
	{19, 28, 37, 28},
	{21, 33, 33, 33},
}

var searchLensDots = [3][2]float32{
	{33, 23},
	{25, 28},
	{31, 33},
}

var searchLensDotBeginsMS = [3]float64{200, 550, 900}

type searchLensAnimState struct {
	scanDY      float32
	ringAngle   float64
	dotAlphas   [3]float32
	collarAlpha float32
}

func loopedPhase(elapsedMS, beginMS, durMS float64) float64 {
	p := math.Mod(elapsedMS-beginMS, durMS) / durMS
	if p < 0 {
		p += 1
	}
	return p
}

func searchLensStateAt(elapsedMS float64) searchLensAnimState {
	scanPhase := loopedPhase(elapsedMS, 0, searchLensScanMS)
	var scanDY float32
	if scanPhase < 0.5 {
		e := cubicBezierEase(0.4, 0, 0.2, 1, scanPhase/0.5)
		scanDY = float32(-7 + 14*e)
	} else {
		e := cubicBezierEase(0.4, 0, 0.2, 1, (scanPhase-0.5)/0.5)
		scanDY = float32(7 - 14*e)
	}

	ringAngle := loopedPhase(elapsedMS, 0, searchLensRingMS) * 2 * math.Pi

	dotTimes := []float64{0, 0.14, 0.34, 1}
	dotVals := []float64{0.25, 1, 0.25, 0.25}
	var dotAlphas [3]float32
	for i, begin := range searchLensDotBeginsMS {
		dotAlphas[i] = evalLinearKeyframes(loopedPhase(elapsedMS, begin, searchLensScanMS), dotTimes, dotVals)
	}

	collarPhase := loopedPhase(elapsedMS, 1100, searchLensScanMS)
	collarAlpha := evalLinearKeyframes(collarPhase, []float64{0, 0.15, 0.38, 1}, []float64{0, 1, 0, 0})

	return searchLensAnimState{
		scanDY:      scanDY,
		ringAngle:   ringAngle,
		dotAlphas:   dotAlphas,
		collarAlpha: collarAlpha,
	}
}

func buildCircularArcPath(cx, cy, r float32, startRad, sweepRad float64) ui.Path {
	var path ui.Path
	path.Cap(ui.RoundCap).Join(ui.RoundJoin)
	a0 := startRad
	a1 := startRad + sweepRad
	cos0, sin0 := math.Cos(a0), math.Sin(a0)
	cos1, sin1 := math.Cos(a1), math.Sin(a1)
	k := (4.0 / 3.0) * math.Tan(sweepRad/4.0)
	rf := float64(r)
	x0 := float64(cx) + rf*cos0
	y0 := float64(cy) + rf*sin0
	x1 := float64(cx) + rf*cos1
	y1 := float64(cy) + rf*sin1
	path.MoveTo(float32(x0), float32(y0))
	path.CubeTo(
		float32(x0-k*rf*sin0), float32(y0+k*rf*cos0),
		float32(x1+k*rf*sin1), float32(y1-k*rf*cos1),
		float32(x1), float32(y1),
	)
	return path
}

func stepCustomIconInk(ct chatTokens, live, hovered bool, override s.Color) s.Color {
	if override.A > 0 {
		return override
	}
	if live || hovered {
		return ct.StrongInk
	}
	return ct.BodyInk
}

func renderSearchLensIcon(size float32, ct chatTokens, live bool, override s.Color) {
	ui.Box().Style(s.Size(size), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		side := min(r.W, r.H)
		if side <= 2 {
			return
		}
		sc := side / 64.0
		ox := r.X + (r.W-side)/2
		oy := r.Y + (r.H-side)/2
		px := func(x float32) float32 { return ox + x*sc }
		py := func(y float32) float32 { return oy + y*sc }

		ink := stepCustomIconInk(ct, live, p.Hovered(), override)

		var outer ui.Path
		outer.Cap(ui.RoundCap).Join(ui.RoundJoin)
		outer.Circle(px(28), py(28), 17*sc)
		outer.MoveTo(px(40.5), py(40.5))
		outer.LineTo(px(54), py(54))
		p.StrokePath(&outer, 2.4*sc, ink.Alpha(0.74))

		var inner ui.Path
		inner.Cap(ui.RoundCap).Join(ui.RoundJoin)
		inner.Circle(px(28), py(28), 13.5*sc)
		for _, ln := range searchLensInnerLines {
			inner.MoveTo(px(ln[0]), py(ln[1]))
			inner.LineTo(px(ln[2]), py(ln[3]))
		}
		p.StrokePath(&inner, 1.45*sc, ink.Alpha(0.42))

		var fine ui.Path
		fine.Cap(ui.RoundCap).Join(ui.RoundJoin)
		for _, ln := range searchLensFineLines {
			fine.MoveTo(px(ln[0]), py(ln[1]))
			fine.LineTo(px(ln[2]), py(ln[3]))
		}
		p.StrokePath(&fine, 0.95*sc, ink.Alpha(0.42))

		animate := live && !p.ReduceMotion()
		anim := searchLensAnimState{dotAlphas: [3]float32{0.25, 0.25, 0.25}}
		if animate {
			p.AnimationFrameRate(searchLensFPS)
			anim = searchLensStateAt(float64(p.Now().UnixMilli()))
		}

		if animate {
			scanY := py(28 + anim.scanDY)
			var beamGlow ui.Path
			beamGlow.Cap(ui.RoundCap)
			beamGlow.MoveTo(px(18.5), scanY)
			beamGlow.LineTo(px(37.5), scanY)
			p.StrokePath(&beamGlow, 4.0*sc, ink.Alpha(0.30))

			var beamCore ui.Path
			beamCore.Cap(ui.RoundCap)
			beamCore.MoveTo(px(19), scanY)
			beamCore.LineTo(px(37), scanY)
			p.StrokePath(&beamCore, 1.75*sc, ink)

			glowArc := buildCircularArcPath(px(28), py(28), 17*sc, anim.ringAngle, 0.24*2*math.Pi)
			p.StrokePath(&glowArc, 4.0*sc, ink.Alpha(0.30))

			coreArc := buildCircularArcPath(px(28), py(28), 17*sc, anim.ringAngle, 0.16*2*math.Pi)
			p.StrokePath(&coreArc, 1.8*sc, ink)
		}

		for i, pt := range searchLensDots {
			if anim.dotAlphas[i] <= 0.005 {
				continue
			}
			var dot ui.Path
			dot.Circle(px(pt[0]), py(pt[1]), 1.6*sc)
			p.FillPath(&dot, ink.Alpha(anim.dotAlphas[i]))
		}

		if animate && anim.collarAlpha > 0.005 {
			var collar ui.Path
			collar.Cap(ui.RoundCap)
			collar.MoveTo(px(42.2), py(45.8))
			collar.LineTo(px(45.8), py(42.2))
			p.StrokePath(&collar, 2.0*sc, ink.Alpha(anim.collarAlpha))
		}
	})
}

const (
	cmdTerminalCycleMS = 2400.0
	cmdTerminalFPS     = float32(30)
)

type cmdTerminalPulseState struct {
	glowFrom, glowTo float32
	coreFrom, coreTo float32
	glowAlpha        float32
	coreAlpha        float32
}

type cmdTerminalAnimState struct {
	prompt          cmdTerminalPulseState
	cursorX2        float32
	cursorGlowAlpha float32
	cursorCoreAlpha float32
	out1            cmdTerminalPulseState
	out2            cmdTerminalPulseState
}

func evalCmdTerminalPulse(
	elapsedMS, beginMS float64,
	glowStart, glowDash, coreStart, coreDash float32,
) cmdTerminalPulseState {
	phase := loopedPhase(elapsedMS, beginMS, cmdTerminalCycleMS)
	e := float32(cubicBezierEase(0.4, 0, 0.2, 1, phase))
	glowOff := glowStart + (-105-glowStart)*e
	coreOff := coreStart + (-105-coreStart)*e
	gFrom, gTo := thinkingBrainPulseTrim(glowOff, glowDash)
	cFrom, cTo := thinkingBrainPulseTrim(coreOff, coreDash)
	return cmdTerminalPulseState{
		glowFrom:  gFrom,
		glowTo:    gTo,
		coreFrom:  cFrom,
		coreTo:    cTo,
		glowAlpha: evalLinearKeyframes(phase, []float64{0, 0.15, 0.75, 1}, []float64{0, 0.34, 0.34, 0}),
		coreAlpha: evalLinearKeyframes(phase, []float64{0, 0.13, 0.73, 1}, []float64{0, 1, 1, 0}),
	}
}

func cmdTerminalStateAt(elapsedMS float64) cmdTerminalAnimState {
	cursorPhase := loopedPhase(elapsedMS, 320, cmdTerminalCycleMS)
	return cmdTerminalAnimState{
		prompt:          evalCmdTerminalPulse(elapsedMS, 0, 48, 44, 36, 32),
		cursorX2:        evalLinearKeyframes(cursorPhase, []float64{0, 0.35, 1}, []float64{35, 43, 35}),
		cursorGlowAlpha: evalLinearKeyframes(cursorPhase, []float64{0, 0.18, 0.48, 1}, []float64{0, 0.34, 0, 0}),
		cursorCoreAlpha: evalLinearKeyframes(cursorPhase, []float64{0, 0.15, 0.45, 1}, []float64{0, 1, 0, 0}),
		out1:            evalCmdTerminalPulse(elapsedMS, 720, 38, 34, 28, 24),
		out2:            evalCmdTerminalPulse(elapsedMS, 1050, 40, 36, 30, 26),
	}
}

func strokeTrimmedLine(p *ui.Painter, x0, y0, x1, y1, from, to, width float32, col s.Color) {
	if to <= from+0.001 {
		return
	}
	var path ui.Path
	path.Cap(ui.RoundCap)
	path.MoveTo(x0+(x1-x0)*from, y0+(y1-y0)*from)
	path.LineTo(x0+(x1-x0)*to, y0+(y1-y0)*to)
	p.StrokePath(&path, width, col)
}

func renderCommandTerminalIcon(size float32, ct chatTokens, live bool, override s.Color) {
	ui.Box().Style(s.Size(size), s.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
		side := min(r.W, r.H)
		if side <= 2 {
			return
		}
		sc := side / 64.0
		ox := r.X + (r.W-side)/2
		oy := r.Y + (r.H-side)/2
		px := func(x float32) float32 { return ox + x*sc }
		py := func(y float32) float32 { return oy + y*sc }

		ink := stepCustomIconInk(ct, live, p.Hovered(), override)

		var outer ui.Path
		outer.Cap(ui.RoundCap).Join(ui.RoundJoin)
		outer.MoveTo(px(12), py(9))
		outer.LineTo(px(52), py(9))
		outer.LineTo(px(56), py(13))
		outer.LineTo(px(56), py(51))
		outer.LineTo(px(52), py(55))
		outer.LineTo(px(12), py(55))
		outer.LineTo(px(8), py(51))
		outer.LineTo(px(8), py(13))
		outer.Close()
		outer.MoveTo(px(17), py(24))
		outer.LineTo(px(24), py(30))
		outer.LineTo(px(17), py(36))
		outer.MoveTo(px(29), py(35))
		outer.LineTo(px(41), py(35))
		p.StrokePath(&outer, 2.4*sc, ink.Alpha(0.74))

		var outputs ui.Path
		outputs.Cap(ui.RoundCap)
		outputs.MoveTo(px(17), py(44))
		outputs.LineTo(px(45), py(44))
		outputs.MoveTo(px(17), py(50))
		outputs.LineTo(px(36), py(50))
		p.StrokePath(&outputs, 1.4*sc, ink.Alpha(0.38))

		var bar ui.Path
		bar.Cap(ui.RoundCap)
		bar.MoveTo(px(8), py(17))
		bar.LineTo(px(56), py(17))
		p.StrokePath(&bar, 1.15*sc, ink.Alpha(0.38))

		for _, cx := range [3]float32{14, 19, 24} {
			var dot ui.Path
			dot.Circle(px(cx), py(13), 1.2*sc)
			p.FillPath(&dot, ink.Alpha(0.38))
		}

		if !live || p.ReduceMotion() {
			return
		}
		p.AnimationFrameRate(cmdTerminalFPS)
		anim := cmdTerminalStateAt(float64(p.Now().UnixMilli()))

		strokePrompt := func(from, to, w, alpha float32) {
			if alpha <= 0.005 || to <= from+0.001 {
				return
			}
			var path ui.Path
			path.Cap(ui.RoundCap).Join(ui.RoundJoin)
			path.MoveTo(px(17), py(24))
			path.LineTo(px(24), py(30))
			path.LineTo(px(17), py(36))
			path.Trim(from, to)
			p.StrokePath(&path, w*sc, ink.Alpha(alpha))
		}
		strokePrompt(anim.prompt.glowFrom, anim.prompt.glowTo, 4.8, anim.prompt.glowAlpha)
		strokePrompt(anim.prompt.coreFrom, anim.prompt.coreTo, 2.2, anim.prompt.coreAlpha)

		if anim.cursorGlowAlpha > 0.005 {
			strokeTrimmedLine(p, px(29), py(35), px(anim.cursorX2), py(35), 0, 1, 4.8*sc, ink.Alpha(anim.cursorGlowAlpha))
		}
		if anim.cursorCoreAlpha > 0.005 {
			strokeTrimmedLine(p, px(29), py(35), px(anim.cursorX2), py(35), 0, 1, 2.2*sc, ink.Alpha(anim.cursorCoreAlpha))
		}

		if anim.out1.glowAlpha > 0.005 {
			strokeTrimmedLine(p, px(17), py(44), px(45), py(44), anim.out1.glowFrom, anim.out1.glowTo, 4.8*sc, ink.Alpha(anim.out1.glowAlpha))
		}
		if anim.out1.coreAlpha > 0.005 {
			strokeTrimmedLine(p, px(17), py(44), px(45), py(44), anim.out1.coreFrom, anim.out1.coreTo, 2.0*sc, ink.Alpha(anim.out1.coreAlpha))
		}

		if anim.out2.glowAlpha > 0.005 {
			strokeTrimmedLine(p, px(17), py(50), px(36), py(50), anim.out2.glowFrom, anim.out2.glowTo, 4.8*sc, ink.Alpha(anim.out2.glowAlpha))
		}
		if anim.out2.coreAlpha > 0.005 {
			strokeTrimmedLine(p, px(17), py(50), px(36), py(50), anim.out2.coreFrom, anim.out2.coreTo, 2.0*sc, ink.Alpha(anim.out2.coreAlpha))
		}
	})
}
