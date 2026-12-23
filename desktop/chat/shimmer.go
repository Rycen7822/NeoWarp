package chat

import (
	"sync"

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
