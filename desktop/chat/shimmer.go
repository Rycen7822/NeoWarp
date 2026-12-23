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

// bindTextShimmer attaches a live highlight sweep to el only while active, dropping the GPU layer when idle.
func bindTextShimmer(
	el ui.Element,
	active func() bool,
	activePeek func() bool,
	highlight func() (s.Color, float32),
) ui.Element {
	fx := textShimmerEffect{highlight: highlight}
	// DrawOver runs with Painter.at bound to el, driving 30fps pacing only while visible and active.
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
