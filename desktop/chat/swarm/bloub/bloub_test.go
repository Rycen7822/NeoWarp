package bloub

import (
	"image"
	"math"
	"testing"
)

func TestAllShapesSampleAndMatchExactSDF(t *testing.T) {
	for _, id := range AllShapeIDs {
		sh := LookupShape(id)
		if sh.ID != id {
			t.Fatalf("shape %q resolved to %q", id, sh.ID)
		}
		if len(sh.Radii) != RadialSamples || len(sh.SafeRadii) != RadialSamples {
			t.Fatalf("shape %q sample len = (%d,%d), want %d", id, len(sh.Radii), len(sh.SafeRadii), RadialSamples)
		}
		if sh.MaxRadius < 0.7 || sh.MaxRadius > 1.5 {
			t.Fatalf("shape %q maxRadius = %.3f out of range", id, sh.MaxRadius)
		}
		sdf := sh.ensureSDF()
		for k := 0; k < 16; k++ {
			ang := float64(k) * Tau / 16.0
			rEdge := radiusAt(sh.Radii, ang)
			for _, mult := range []float64{0.82, 0.96, 1.0, 1.05} {
				pt := Point{X: math.Cos(ang) * rEdge * mult, Y: math.Sin(ang) * rEdge * mult}
				exact := exactEdgeDistance(pt.X, pt.Y, sh.Radii)
				approx, _, _ := sdf.sample(pt.X, pt.Y)
				if diff := math.Abs(exact - approx); diff > 0.01 {
					t.Fatalf("shape %q SDF mismatch at %+v: exact=%.4f approx=%.4f (diff=%.4f)", id, pt, exact, approx, diff)
				}
			}
		}
	}
}

func TestEngineAllStatesExpressionsAndGestures(t *testing.T) {
	eng := NewEngine(ShapeOctopus, ExprNatural, StateIdle, 0, 0.1)
	now := 0.0
	for _, st := range AllStates {
		eng.SetState(st, now)
		for _, expr := range AllExpressions {
			eng.SetFace(expr, ViewAuto, now)
			f := eng.Sample(now+0.15, 40)
			if len(f.Eyes) != 2 {
				t.Fatalf("state=%q expr=%q: got %d eyes, want 2", st, expr, len(f.Eyes))
			}
			for i, ey := range f.Eyes {
				if len(ey.Points) == 0 || len(ey.Points) > MaxPathPoints {
					t.Fatalf("state=%q expr=%q eye[%d]: invalid point count %d", st, expr, i, len(ey.Points))
				}
			}
			now += 0.2
		}
	}
	eng.SetState(StateWork, now)
	for _, act := range AllActions {
		eng.Play(act, now, DirLeft)
		f := eng.Sample(now+0.25, 40)
		if len(f.Eyes) != 2 || math.IsNaN(f.Transform.X) || math.IsNaN(f.Transform.ScaleX) {
			t.Fatalf("action=%q produced invalid frame: %+v", act, f.Transform)
		}
		now += 0.4
	}
	eng.SetState(StateSleep, now)
	eng.Play(ActionHop, now+0.5, DirRight)
	if eng.gestureAt(now+0.6) != nil {
		t.Fatal("sleep state must ignore gestures")
	}
}

func TestRenderMatrixProducesLitEyesAndSilhouette(t *testing.T) {
	eng := NewEngine(ShapeSpark, ExprNatural, StateWork, 0, 0)
	frame := eng.Sample(PosterTime(StateWork), 40)
	img := image.NewRGBA(image.Rect(0, 0, 80, 80))
	RenderMatrix(img, frame, RenderMatrixOptions{
		ColorID: ColorTurquoise,
		Dark:    true,
		CSSSize: 40,
		Opacity: 1,
	})

	opaque := 0
	bright := 0
	for y := 0; y < 80; y++ {
		for x := 0; x < 80; x++ {
			off := y*img.Stride + x*4
			r, g, b, a := img.Pix[off], img.Pix[off+1], img.Pix[off+2], img.Pix[off+3]
			if r > a || g > a || b > a {
				t.Fatalf("non-premultiplied pixel at (%d,%d): rgba=(%d,%d,%d,%d)", x, y, r, g, b, a)
			}
			if a > 200 {
				opaque++
			}
			if a > 200 && max(r, max(g, b)) > 170 {
				bright++
			}
		}
	}
	if opaque < 1200 {
		t.Fatalf("expected filled silhouette pixels >= 1200, got %d", opaque)
	}
	if bright < 40 {
		t.Fatalf("expected lit LED eye pixels >= 40, got %d", bright)
	}
	if img.Pix[3] != 0 {
		t.Fatalf("expected transparent corner (0,0), got alpha=%d", img.Pix[3])
	}
}

func TestChassisCachePixelEquivalenceAndTrim(t *testing.T) {
	ClearChassisCache()
	eng := NewEngine(ShapeGhost, ExprCurious, StateWork, 0, 0.1)
	frame := eng.Sample(1.2, 40)
	local := Frame{
		Transform: Transform{ScaleX: 1, ScaleY: 1},
		Shape:     frame.Shape,
		Eyes:      frame.Eyes,
	}
	opts := RenderMatrixOptions{ColorID: ColorPurple, Dark: true, CSSSize: 40, Opacity: 0.72}

	cold := image.NewRGBA(image.Rect(0, 0, 80, 80))
	warm := image.NewRGBA(image.Rect(0, 0, 80, 80))
	RenderMatrix(cold, local, opts)
	RenderMatrix(warm, local, opts)
	for i := range cold.Pix {
		if cold.Pix[i] != warm.Pix[i] {
			t.Fatalf("cold vs warm chassis mismatch at byte %d: %d != %d", i, cold.Pix[i], warm.Pix[i])
		}
	}

	for _, id := range AllShapeIDs {
		sh := LookupShape(id)
		RenderMatrix(warm, Frame{Transform: Transform{ScaleX: 1, ScaleY: 1}, Shape: sh, Eyes: frame.Eyes}, opts)
	}
	TrimChassisCache(4)
	chassisMu.RLock()
	idLen, posedLen := len(identityChassis), len(posedChassis)
	chassisMu.RUnlock()
	if idLen > 4 || posedLen != 0 {
		t.Fatalf("TrimChassisCache(4) left identity=%d posed=%d", idLen, posedLen)
	}
	ClearChassisCache()
	chassisMu.RLock()
	idLen = len(identityChassis)
	chassisMu.RUnlock()
	if idLen != 0 {
		t.Fatalf("ClearChassisCache left %d entries", idLen)
	}
}

func BenchmarkRenderMatrix80(b *testing.B) {
	eng := NewEngine(ShapeGhost, ExprCurious, StateWork, 0, 0)
	frame := eng.Sample(1.2, 40)
	img := image.NewRGBA(image.Rect(0, 0, 80, 80))
	opts := RenderMatrixOptions{ColorID: ColorPurple, Dark: true, CSSSize: 40, Opacity: 1}
	RenderMatrix(img, frame, opts)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		RenderMatrix(img, frame, opts)
	}
}
