// Package bloub is a pure-Go port of the Bloub animated Matrix avatar engine.
package bloub

import "math"

const (
	DesignSize         = 305.0
	DesignRadius       = 100.0
	ViewExtent         = DesignSize / DesignRadius
	MaxEyeGap          = 2.0
	AppearanceDuration = 0.3
	Tau                = math.Pi * 2
	RadialSamples      = 512
	MaxPathPoints      = 80
	EdgeMarginPixels   = 1.5
)

var StandardTravel = [2]float64{0.74, 0.68}

type Point struct {
	X float64
	Y float64
}

type RGB [3]float64

type Transform struct {
	X      float64
	Y      float64
	ScaleX float64
	ScaleY float64
	Roll   float64
}

type RenderedEye struct {
	X      float64
	Y      float64
	Width  float64
	Height float64
	Matrix [4]float64
	Points []Point
}

type Frame struct {
	Transform Transform
	Shape     *Shape
	Radii     []float64
	Eyes      []RenderedEye
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clamp01(v float64) float64 {
	return clamp(v, 0, 1)
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

func sizeWeight(size, midpoint, slope float64) float64 {
	return 1.0 / (1.0 + math.Pow(size/midpoint, slope))
}

func wrap(value, period float64) float64 {
	m := math.Mod(value, period)
	if m < 0 {
		m += period
	}
	return m
}

func ramp(t, start, end float64) float64 {
	if end == start {
		if t >= end {
			return 1
		}
		return 0
	}
	return clamp01((t - start) / (end - start))
}

func ease(t, start, end float64) float64 {
	u := ramp(t, start, end)
	x := min(u, 1-u)
	rise := x * x * x * (10 + x*(6*x-15))
	if u <= 0.5 {
		return rise
	}
	return 1 - rise
}

func smoothstep(edge0, edge1, x float64) float64 {
	t := ramp(x, edge0, edge1)
	return t * t * (3 - 2*t)
}

func pulse(t, start, peak, release, end float64) float64 {
	return ease(t, start, peak) * (1 - ease(t, release, end))
}

func radians(deg float64) float64 {
	return deg * math.Pi / 180.0
}
