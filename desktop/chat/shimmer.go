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
