package bloub

import (
	"image"
	"math"
)

const (
	matrixBodyScale  = 0.972
	matrixColumns    = 56.0
	matrixMinPitch   = 2.3
	matrixIconGrid   = 6.0
	matrixFullGrid   = 16.0
	matrixMinPixels  = 1.4
	matrixFullPixels = 3.1
	matrixEyePadding = 0.12
	outlinePadding   = 0.28
	outlineBand      = 0.51
	outlineSpan      = 13
	outlineAAWidth   = 0.69
	outlineStep      = Tau / float64(RadialSamples)
	sdfGridSize      = 160
	sdfExtraExtent   = 0.36
	diodeRadius      = 0.342
	diodeAA          = 0.68
	lensTilt         = 0.12
	lensGain         = 0.23
	lensPower        = 15.0
	bodyRim          = 0.034
	bodyTrim         = 0.009
	bodyThickness    = 0.027
	bodyShadowWidth  = 0.065
	bodyShadowDepth  = 0.27
	bodyGlassInset   = 0.03
	bodyEdgeFalloff  = 0.10
	bodyReflBias     = 0.38
	bodyReflSharp    = 10.0
	bodyReflStrength = 0.29
	bodyGlassTint    = 0.064
	bodyGlassRefl    = 0.088
	bodyPanelGlow    = 0.039
	bodyLampTint     = 0.044
	bodyLampBase     = 0.031
	bodyLampFalloff  = 0.22
	bodyLampCoverage = 0.38
	bodyBezelTint    = 0.15
	bodyBezelShade   = 0.25
	bodyEdgeLight    = 0.42
	bodyGraze        = 0.19
	bodyGlint        = 0.21
	bodyGlintPower   = 16.0
	bodyRecess       = 0.52
	bodyShell        = 0.31
	bodySide         = 0.048
	eyeCellFilter    = 0.76
	eyeLitRadius     = 0.389
	eyeBloomRadius   = 0.12
	eyeBloomGain     = 0.21
	eyeNearGain      = 0.092
	eyeNearRadius    = 0.044
	eyeEmitterGain   = 0.99
	eyeCoreGain      = 0.61
	eyeCoreFalloff   = 9.0
	eyeEdgeGain      = 0.235
	eyeIconHighlight = 0.64
	eyeMinStrokePX   = 0.13
	eyeAAHalfWidth   = 0.69
)

var (
	outlineTurnCos = math.Cos(outlineStep)
	outlineTurnSin = math.Sin(outlineStep)
	expNegLUT      = buildExpNegLUT()
)

const (
	expNegMax   = 16.0
	expNegSlots = 512
	expNegScale = float64(expNegSlots) / expNegMax
)

func buildExpNegLUT() [expNegSlots + 1]float64 {
	var lut [expNegSlots + 1]float64
	for i := range lut {
		lut[i] = math.Exp(-float64(i) / expNegScale)
	}
	return lut
}

func fastExpNeg(x float64) float64 {
	if x <= 0 {
		return 1
	}
	if x >= expNegMax {
		return 0
	}
	pos := x * expNegScale
	idx := int(pos)
	f := pos - float64(idx)
	v0 := expNegLUT[idx]
	return v0 + (expNegLUT[idx+1]-v0)*f
}

type sdfField struct {
	size    int
	extent  float64
	invStep float64
	dist    []float32
	gx      []float32
	gy      []float32
}

func (s *Shape) ensureSDF() *sdfField {
	s.sdfOnce.Do(func() {
		s.sdf = buildSDFField(s.Radii, s.MaxRadius)
	})
	return s.sdf
}

func exactEdgeDistance(qx, qy float64, radii []float64) float64 {
	const (
		angleEps   = 1e-8
		minEdgeSq  = 1e-12
		sampleMask = RadialSamples - 1
	)
	index := math.Atan2(qy, qx+angleEps) / outlineStep
	mid := int(math.Floor(index))
	frac := index - float64(mid)
	r := math.Hypot(qx, qy)
	r0 := radii[mid&sampleMask]
	r1 := radii[(mid+1)&sampleMask]
	delta := r - (r0 + (r1-r0)*frac)
	if math.Abs(delta) > outlineBand {
		return delta
	}

	start := mid - outlineSpan
	phase := (float64(start) - index) * outlineStep
	ax, ay := math.Cos(phase), math.Sin(phase)
	rStart := radii[start&sampleMask]
	px := ax*rStart - r
	py := ay * rStart
	nearest := delta * delta

	for k := 1; k <= 2*outlineSpan+1; k++ {
		nax := outlineTurnCos*ax - outlineTurnSin*ay
		nay := outlineTurnSin*ax + outlineTurnCos*ay
		ax, ay = nax, nay
		rk := radii[(start+k)&sampleMask]
		bx := ax*rk - r
		by := ay * rk
		sx := bx - px
		sy := by - py
		den := sx*sx + sy*sy
		if den < minEdgeSq {
			den = minEdgeSq
		}
		t := clamp01(-(px*sx + py*sy) / den)
		ox := px + sx*t
		oy := py + sy*t
		if d2 := ox*ox + oy*oy; d2 < nearest {
			nearest = d2
		}
		px, py = bx, by
	}
	d := math.Sqrt(nearest)
	if delta < 0 {
		return -d
	}
	return d
}

func buildSDFField(radii []float64, maxR float64) *sdfField {
	n := sdfGridSize
	ext := maxR + sdfExtraExtent
	step := (2 * ext) / float64(n-1)
	f := &sdfField{
		size:    n,
		extent:  ext,
		invStep: 1.0 / step,
		dist:    make([]float32, n*n),
		gx:      make([]float32, n*n),
		gy:      make([]float32, n*n),
	}
	for j := 0; j < n; j++ {
		qy := -ext + float64(j)*step
		row := j * n
		for i := 0; i < n; i++ {
			qx := -ext + float64(i)*step
			f.dist[row+i] = float32(exactEdgeDistance(qx, qy, radii))
		}
	}
	inv2Step := float32(0.5 / step)
	for j := 0; j < n; j++ {
		jm := max(0, j-1)
		jp := min(n-1, j+1)
		row := j * n
		for i := 0; i < n; i++ {
			im := max(0, i-1)
			ip := min(n-1, i+1)
			f.gx[row+i] = (f.dist[row+ip] - f.dist[row+im]) * inv2Step
			f.gy[row+i] = (f.dist[jp*n+i] - f.dist[jm*n+i]) * inv2Step
		}
	}
	return f
}

func smooth01(t float64) float64 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	return t * t * (3 - 2*t)
}

func (f *sdfField) bilerpUV(u, v float64) (idx00, idx01 int, w00, w10, w01, w11 float64, ok bool) {
	maxIdx := float64(f.size - 1)
	if u <= 0 || u >= maxIdx || v <= 0 || v >= maxIdx {
		return 0, 0, 0, 0, 0, 0, false
	}
	i0 := int(u)
	j0 := int(v)
	fx := u - float64(i0)
	fy := v - float64(j0)
	idx00 = j0*f.size + i0
	idx01 = idx00 + f.size
	omx := 1.0 - fx
	omy := 1.0 - fy
	return idx00, idx01, omx * omy, fx * omy, omx * fy, fx * fy, true
}

func bilerpGrid(g []float32, idx00, idx01 int, w00, w10, w01, w11 float64) float64 {
	_ = g[idx01+1]
	return w00*float64(g[idx00]) + w10*float64(g[idx00+1]) + w01*float64(g[idx01]) + w11*float64(g[idx01+1])
}

func (f *sdfField) sampleDistUV(u, v, px, py float64) float64 {
	maxIdx := float64(f.size - 1)
	if u <= 0 || u >= maxIdx || v <= 0 || v >= maxIdx {
		return math.Sqrt(px*px+py*py) - (f.extent - sdfExtraExtent)
	}
	i0, j0 := int(u), int(v)
	fx, fy := u-float64(i0), v-float64(j0)
	idx00 := j0*f.size + i0
	idx01 := idx00 + f.size
	omx, omy := 1.0-fx, 1.0-fy
	g := f.dist
	_ = g[idx01+1]
	return omx*omy*float64(g[idx00]) + fx*omy*float64(g[idx00+1]) +
		omx*fy*float64(g[idx01]) + fx*fy*float64(g[idx01+1])
}

func (f *sdfField) gradUV(u, v, px, py float64) (gx, gy float64) {
	idx00, idx01, w00, w10, w01, w11, ok := f.bilerpUV(u, v)
	if !ok {
		r := math.Sqrt(px*px + py*py)
		if r < 1e-8 {
			return 1, 0
		}
		return px / r, py / r
	}
	return bilerpGrid(f.gx, idx00, idx01, w00, w10, w01, w11),
		bilerpGrid(f.gy, idx00, idx01, w00, w10, w01, w11)
}

func (f *sdfField) sample(px, py float64) (d, gx, gy float64) {
	u := (px + f.extent) * f.invStep
	v := (py + f.extent) * f.invStep
	idx00, idx01, w00, w10, w01, w11, ok := f.bilerpUV(u, v)
	if !ok {
		r := math.Hypot(px, py)
		if r < 1e-8 {
			return -1, 1, 0
		}
		return r - (f.extent - sdfExtraExtent), px / r, py / r
	}
	return bilerpGrid(f.dist, idx00, idx01, w00, w10, w01, w11),
		bilerpGrid(f.gx, idx00, idx01, w00, w10, w01, w11),
		bilerpGrid(f.gy, idx00, idx01, w00, w10, w01, w11)
}

type eyeSeg struct {
	ax, ay   float64
	bx, by   float64
	ex, ey   float64
	invLenSq float64
	exOverEY float64
}

func appendEyeSegs(dst []eyeSeg, points []Point, stride int) []eyeSeg {
	n := len(points)
	if n == 0 {
		return dst
	}
	if stride < 1 {
		stride = 1
	}
	count := (n + stride - 1) / stride
	if count < 4 {
		stride = 1
		count = n
	}
	for i := 0; i < count; i++ {
		prev := ((i + count - 1) % count) * stride
		curr := i * stride
		if prev >= n {
			prev = n - 1
		}
		if curr >= n {
			curr = n - 1
		}
		a := points[prev]
		b := points[curr]
		ex, ey := b.X-a.X, b.Y-a.Y
		den := ex*ex + ey*ey
		if den < 1e-12 {
			den = 1e-12
		}
		exOverEY := 0.0
		if ey != 0 {
			exOverEY = ex / ey
		}
		dst = append(dst, eyeSeg{
			ax: a.X, ay: a.Y, bx: b.X, by: b.Y,
			ex: ex, ey: ey, invLenSq: 1.0 / den, exOverEY: exOverEY,
		})
	}
	return dst
}

func distanceToEyePath(px, py float64, segs []eyeSeg) (signedDist, dxMin, dyMin float64) {
	inside := false
	nearest := 1e8
	for i := range segs {
		sg := &segs[i]
		qx := px - sg.ax
		qy := py - sg.ay
		along := (qx*sg.ex + qy*sg.ey) * sg.invLenSq
		if along < 0 {
			along = 0
		} else if along > 1 {
			along = 1
		}
		ox := qx - sg.ex*along
		oy := qy - sg.ey*along
		if d2 := ox*ox + oy*oy; d2 < nearest {
			nearest = d2
			dxMin, dyMin = ox, oy
		}
		if (sg.ay > py) != (sg.by > py) && qx < qy*sg.exOverEY {
			inside = !inside
		}
	}
	dist := math.Sqrt(nearest)
	if inside {
		return -dist, dxMin, dyMin
	}
	return dist, dxMin, dyMin
}

func matrixGridPitch(cssSize float64) float64 {
	if cssSize < 1 {
		cssSize = 1
	}
	return math.Hypot(2.0/matrixColumns, (matrixMinPitch*ViewExtent)/(cssSize*matrixBodyScale))
}

func matrixLens(ux, uy float64) float64 {
	hx := ux + lensTilt
	hy := uy + lensTilt
	d2 := hx*hx + hy*hy
	if d2 > 0.65 {
		return 1.0
	}
	return 1.0 + lensGain*fastExpNeg(lensPower*d2)
}

func toBytePremul(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 1 {
		return 255
	}
	return uint8(v*255.0 + 0.5)
}

type preEye struct {
	segStart     int
	segEnd       int
	minIX, maxIX int
	minIY, maxIY int
	minX, maxX   float64
	minY, maxY   float64
}

func prepareMatrixEyes(
	rawEyes []RenderedEye,
	tf Transform,
	sx, sy, cosR, sinR, pixel, localPixel, halfW, halfH float64,
	minIX, maxIX, minIY, maxIY, minDim int,
	eyesBuf []preEye,
	segBuf []eyeSeg,
) ([]preEye, []eyeSeg) {
	eyeMargin := matrixEyePadding + localPixel
	eyeStride := 2
	if minDim <= 96 {
		eyeStride = 5
	}
	eyes := eyesBuf[:0]
	segs := segBuf[:0]
	for _, eye := range rawEyes {
		if len(eye.Points) == 0 {
			continue
		}
		l, r := eye.Points[0].X, eye.Points[0].X
		t, b := eye.Points[0].Y, eye.Points[0].Y
		for _, pt := range eye.Points[1:] {
			l, r = min(l, pt.X), max(r, pt.X)
			t, b = min(t, pt.Y), max(b, pt.Y)
		}
		l, r, t, b = l-eyeMargin, r+eyeMargin, t-eyeMargin, b+eyeMargin
		cx, cy := (l+r)*0.5, (t+b)*0.5
		hw, hh := (r-l)*0.5, (b-t)*0.5
		wcx := cosR*sx*cx - sinR*sy*cy + tf.X
		wcy := sinR*sx*cx + cosR*sy*cy + tf.Y
		wex := math.Abs(cosR)*sx*hw + math.Abs(sinR)*sy*hh
		wey := math.Abs(sinR)*sx*hw + math.Abs(cosR)*sy*hh
		eMinIX := max(minIX, int(math.Floor((wcx-wex)/pixel+halfW)))
		eMaxIX := min(maxIX, int(math.Ceil((wcx+wex)/pixel+halfW)))
		eMinIY := max(minIY, int(math.Floor((wcy-wey)/pixel+halfH)))
		eMaxIY := min(maxIY, int(math.Ceil((wcy+wey)/pixel+halfH)))
		if eMinIX > eMaxIX || eMinIY > eMaxIY {
			continue
		}
		segStart := len(segs)
		segs = appendEyeSegs(segs, eye.Points, eyeStride)
		eyes = append(eyes, preEye{
			segStart: segStart, segEnd: len(segs),
			minIX: eMinIX, maxIX: eMaxIX, minIY: eMinIY, maxIY: eMaxIY,
			minX: l, maxX: r, minY: t, maxY: b,
		})
	}
	return eyes, segs
}

// RenderMatrixOptions configures a single Matrix frame rasterization.
type RenderMatrixOptions struct {
	ColorID ColorID
	Dark    bool
	CSSSize float64
	Opacity float64
}

// RenderMatrix rasterizes frame with the Matrix material into premultiplied dst.
func RenderMatrix(dst *image.RGBA, frame Frame, opts RenderMatrixOptions) {
	if dst == nil || frame.Shape == nil {
		return
	}
	bounds := dst.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	clear(dst.Pix)

	opacity := opts.Opacity
	if opacity <= 0 {
		opacity = 1
	}
	cssSize := opts.CSSSize
	if cssSize <= 0 {
		cssSize = float64(min(w, h))
	}

	bodyRGB := ResolveColor(opts.ColorID, opts.Dark)
	ledColor, panelColor := matrixEmission(bodyRGB)

	tf := frame.Transform
	sx := tf.ScaleX * matrixBodyScale
	sy := tf.ScaleY * matrixBodyScale
	if sx <= 1e-6 || sy <= 1e-6 {
		return
	}
	roll := tf.Roll
	cosR := math.Cos(roll)
	sinR := math.Sin(roll)
	invSX := 1.0 / sx
	invSY := 1.0 / sy
	gradXX := cosR * invSX
	gradXY := -sinR * invSY
	gradYX := sinR * invSX
	gradYY := cosR * invSY

	pixel := ViewExtent / float64(min(w, h))
	localPixel := pixel / min(sx, sy)
	pitch := matrixGridPitch(cssSize)
	invPitch := 1.0 / pitch
	gridY := localPixel * invPitch
	sampling := ease(pitch/localPixel, matrixMinPixels, matrixFullPixels)
	detail := ease(invPitch, matrixIconGrid, matrixFullGrid) * sampling

	sdf := frame.Shape.ensureSDF()

	halfW := float64(w) * 0.5
	halfH := float64(h) * 0.5
	reach := frame.Shape.MaxRadius + outlinePadding + EdgeMarginPixels*localPixel
	extX := math.Abs(cosR)*sx*reach + math.Abs(sinR)*sy*reach
	extY := math.Abs(sinR)*sx*reach + math.Abs(cosR)*sy*reach

	minIX := max(0, int(math.Floor((tf.X-extX)/pixel+halfW)))
	maxIX := min(w-1, int(math.Ceil((tf.X+extX)/pixel+halfW)))
	minIY := max(0, int(math.Floor((tf.Y-extY)/pixel+halfH)))
	maxIY := min(h-1, int(math.Ceil((tf.Y+extY)/pixel+halfH)))
	if minIX > maxIX || minIY > maxIY {
		return
	}

	aaW := outlineAAWidth * localPixel
	inv2AAW := 0.5 / aaW
	coverageFast := func(d float64) float64 {
		return 1.0 - smooth01((d+aaW)*inv2AAW)
	}
	var eyesBuf [2]preEye
	var segBuf [168]eyeSeg
	eyes, eyeSegs := prepareMatrixEyes(
		frame.Eyes, tf, sx, sy, cosR, sinR, pixel, localPixel, halfW, halfH,
		minIX, maxIX, minIY, maxIY, min(w, h), eyesBuf[:0], segBuf[:0],
	)

	const (
		graphR, graphG, graphB = 0.034, 0.037, 0.066
		metalR, metalG, metalB = 0.43, 0.44, 0.52
		lightX, lightY         = -0.52, -0.85
		reflX, reflY           = -0.32, -0.95
	)
	panelBaseR := graphR + panelColor[0]*bodyGlassTint
	panelBaseG := graphG + panelColor[1]*bodyGlassTint
	panelBaseB := graphB + panelColor[2]*bodyGlassTint
	siteR := bodyLampBase + panelColor[0]*bodyLampTint
	siteG := bodyLampBase + panelColor[1]*bodyLampTint
	siteB := bodyLampBase + panelColor[2]*bodyLampTint
	bezelMetalR := metalR + bodyBezelTint*panelColor[0]
	bezelMetalG := metalG + bodyBezelTint*panelColor[1]
	bezelMetalB := metalB + bodyBezelTint*panelColor[2]
	sideR := graphR + bodySide*panelColor[0]
	sideG := graphG + bodySide*panelColor[1]
	sideB := graphB + bodySide*panelColor[2]

	eyePeak := max(ledColor[0], max(ledColor[1], ledColor[2]))
	eyeIconR := lerp(ledColor[0], eyePeak, eyeIconHighlight)
	eyeIconG := lerp(ledColor[1], eyePeak, eyeIconHighlight)
	eyeIconB := lerp(ledColor[2], eyePeak, eyeIconHighlight)
	eyeW := lerp(eyeAAHalfWidth*localPixel, eyeCellFilter*pitch, detail)
	inv2EyeW := 0.5 / eyeW
	invEyeNear := 1.0 / eyeNearRadius
	invEyeBloom := 1.0 / eyeBloomRadius
	eyeStrokeOff := (1.0 - detail) * eyeMinStrokePX * localPixel
	diodeW := diodeAA * gridY
	diodeLo := diodeRadius - diodeW
	diodeLoSq := diodeLo * diodeLo
	diodeOuter := diodeRadius + diodeW
	diodeOuterSq := diodeOuter * diodeOuter
	inv2DiodeW := 0.5 / diodeW
	eyeLitLo := eyeLitRadius - diodeW
	eyeLitLoSq := eyeLitLo * eyeLitLo
	eyeLitHi := eyeLitRadius + diodeW
	eyeLitHiSq := eyeLitHi * eyeLitHi
	inv2ShadowW := 0.5 / bodyShadowWidth
	invBodyEdge := 1.0 / bodyEdgeFalloff
	invBodyGlass := 1.0 / (bodyEdgeFalloff - bodyGlassInset)
	reflBiasRoll := bodyReflBias + roll
	hasSampling := sampling > 1e-4

	stepPX := cosR * pixel * invSX
	stepPY := -sinR * pixel * invSY
	wx0 := (float64(minIX) + 0.5 - halfW) * pixel
	dx0 := wx0 - tf.X
	farOuterLimit := bodyThickness + max(bodyShadowWidth, aaW)
	hasDetail := detail > 1e-4
	hasEyes := len(eyes) > 0
	pitchDetail := pitch * detail
	sdfDist := sdf.dist
	sdfSize := sdf.size
	sdfExtent := sdf.extent
	sdfInvStep := sdf.invStep
	sdfMaxIdx := float64(sdfSize - 1)
	shiftVOff := bodyThickness * sdfInvStep
	stepU := stepPX * sdfInvStep
	stepV := stepPY * sdfInvStep
	stepFX := stepPX * invPitch
	stepFY := stepPY * invPitch
	stepRefl := reflX*stepPX + reflY*stepPY
	fullOpacity := opacity >= 1.0-1e-6

	for iy := minIY; iy <= maxIY; iy++ {
		wy := (float64(iy) + 0.5 - halfH) * pixel
		dy := wy - tf.Y
		px := (cosR*dx0 + sinR*dy) * invSX
		py := (-sinR*dx0 + cosR*dy) * invSY
		u := (px + sdfExtent) * sdfInvStep
		v := (py + sdfExtent) * sdfInvStep
		fxRow := px*invPitch + 0.5
		fyRow := py*invPitch + 0.5
		reflDot := reflX*px + reflY*py
		rowOff := iy * dst.Stride
		rowHasEye := false
		if hasEyes {
			for ei := range eyes {
				if iy >= eyes[ei].minIY && iy <= eyes[ei].maxIY {
					rowHasEye = true
					break
				}
			}
		}
		for ix := minIX; ix <= maxIX; ix++ {
			if ix > minIX {
				px += stepPX
				py += stepPY
				u += stepU
				v += stepV
				fxRow += stepFX
				fyRow += stepFY
				reflDot += stepRefl
			}
			if px < -reach || px > reach || py < -reach || py > reach {
				continue
			}

			var edge float64
			if u > 0 && u < sdfMaxIdx && v > 0 && v < sdfMaxIdx {
				i0, j0 := int(u), int(v)
				fxS, fyS := u-float64(i0), v-float64(j0)
				idx00 := j0*sdfSize + i0
				idx01 := idx00 + sdfSize
				omx, omy := 1.0-fxS, 1.0-fyS
				_ = sdfDist[idx01+1]
				edge = omx*omy*float64(sdfDist[idx00]) + fxS*omy*float64(sdfDist[idx00+1]) +
					omx*fyS*float64(sdfDist[idx01]) + fxS*fyS*float64(sdfDist[idx01+1])
			} else {
				edge = math.Sqrt(px*px+py*py) - (sdfExtent - sdfExtraExtent)
			}
			outer := edge - bodyRim

			var br, bg, bb, ba float64
			var ux, uy, rCellSq float64
			var hasCell bool

			isInterior := edge <= -aaW && outer <= -localPixel
			needPanel := isInterior
			var mask, covEdge, covOuter, finR, finG, finB, ny float64

			if isInterior {
				ba = 1.0
			} else if outer >= farOuterLimit {
				if !rowHasEye {
					continue
				}
			} else {
				side := outer
				if outer > -localPixel && outer < bodyThickness+bodyShadowWidth {
					shiftedDist := sdf.sampleDistUV(u, v-shiftVOff, px, py-bodyThickness)
					if shifted := shiftedDist - bodyRim; shifted < side {
						side = shifted
					}
				}

				if side >= bodyShadowWidth && side >= aaW {
					if !rowHasEye {
						continue
					}
				} else {
					mask = coverageFast(side)
					shadow := bodyShadowDepth * (1.0 - smooth01((side+bodyShadowWidth)*inv2ShadowW))
					ba = mask + (1.0-mask)*shadow
					if ba <= 1e-4 && !rowHasEye {
						continue
					}
				}

				if mask > 1e-4 {
					covEdge = coverageFast(edge)
					covOuter = coverageFast(outer)
					needPanel = covEdge > 1e-4
					if covEdge < 1.0-1e-4 || covOuter < 1.0-1e-4 {
						gx, gy := sdf.gradUV(u, v, px, py)
						nx := gx*gradXX + gy*gradXY
						ny = gx*gradYX + gy*gradYY
						nLen := max(math.Sqrt(nx*nx+ny*ny), 1e-8)
						nx /= nLen
						ny /= nLen

						facing := nx*lightX + ny*lightY
						absFacing := math.Abs(facing)
						f2 := absFacing * absFacing
						f4 := f2 * f2
						f8 := f4 * f4
						light := bodyBezelShade + bodyEdgeLight*(0.5+0.5*facing) + bodyGlint*(f8*f8)
						finishScale := light + bodyGraze*absFacing
						finR = bezelMetalR * finishScale
						finG = bezelMetalG * finishScale
						finB = bezelMetalB * finishScale

						trim := coverageFast(outer+bodyTrim) - coverageFast(edge-bodyTrim)
						finR = min(1.0, finR+trim*light*bezelMetalR)
						finG = min(1.0, finG+trim*light*bezelMetalG)
						finB = min(1.0, finB+trim*light*bezelMetalB)
					}
				}
			}

			var gR, gG, gB float64
			if needPanel {
				ux = fxRow - math.Floor(fxRow) - 0.5
				uy = fyRow - math.Floor(fyRow) - 0.5
				rCellSq = ux*ux + uy*uy
				hasCell = true
				sweep := reflDot - reflBiasRoll
				gLight := smooth01(sweep)
				if sweepSq := sweep * sweep; sweepSq < 1.2 {
					gLight += bodyReflStrength * fastExpNeg(bodyReflSharp*sweepSq)
				}
				addGlass := bodyGlassRefl*gLight + bodyPanelGlow*smooth01(-reflDot)
				pR := panelBaseR + addGlass
				pG := panelBaseG + addGlass
				pB := panelBaseB + addGlass

				vis := 1.0
				recess := 1.0
				if negEdge := -edge; negEdge < bodyEdgeFalloff {
					vis = smooth01((negEdge - bodyGlassInset) * invBodyGlass)
					recess = bodyRecess + (1.0-bodyRecess)*smooth01(negEdge*invBodyEdge)
				}
				lampMix := bodyLampCoverage
				if hasSampling {
					lamp := 0.0
					if rCellSq < diodeOuterSq {
						disk := 1.0
						if rCellSq > diodeLoSq {
							disk = 1.0 - smooth01((math.Sqrt(rCellSq)-diodeLo)*inv2DiodeW)
						}
						if disk > 1e-4 {
							lamp = disk * matrixLens(ux, uy)
						}
					}
					lampMix = bodyLampCoverage + (lamp-bodyLampCoverage)*sampling
				}
				contrast := 1.0 + bodyLampFalloff*(reflDot-(reflX*ux+reflY*uy)*pitch)
				siteGain := contrast * vis * lampMix
				gR = (pR + siteR*siteGain) * recess
				gG = (pG + siteG*siteGain) * recess
				gB = (pB + siteB*siteGain) * recess
			}

			if isInterior {
				br, bg, bb = gR, gG, gB
			} else if mask > 1e-4 {
				colR, colG, colB := finR, finG, finB
				if covEdge >= 1.0-1e-4 {
					colR, colG, colB = gR, gG, gB
				} else if needPanel {
					colR = lerp(finR, gR, covEdge)
					colG = lerp(finG, gG, covEdge)
					colB = lerp(finB, gB, covEdge)
				}
				if covOuter < 1.0-1e-4 {
					shellMix := 1.0 - max(0.0, ny)
					colR = lerp(lerp(sideR, finR*bodyShell, shellMix), colR, covOuter)
					colG = lerp(lerp(sideG, finG*bodyShell, shellMix), colG, covOuter)
					colB = lerp(lerp(sideB, finB*bodyShell, shellMix), colB, covOuter)
				}
				br, bg, bb = colR*mask, colG*mask, colB*mask
			}

			if rowHasEye {
				for ei := range eyes {
					ey := &eyes[ei]
					if ix < ey.minIX || ix > ey.maxIX || iy < ey.minIY || iy > ey.maxIY {
						continue
					}
					if px < ey.minX || px > ey.maxX || py < ey.minY || py > ey.maxY {
						continue
					}
					var eDist, shell float64
					if !hasDetail {
						eDist, _, _ = distanceToEyePath(px, py, eyeSegs[ey.segStart:ey.segEnd])
						shell = max(0.0, eDist)
					} else {
						if !hasCell {
							ux = fxRow - math.Floor(fxRow) - 0.5
							uy = fyRow - math.Floor(fyRow) - 0.5
							rCellSq = ux*ux + uy*uy
							hasCell = true
						}
						offX := ux * pitchDetail
						offY := uy * pitchDetail
						var edx, edy float64
						eDist, edx, edy = distanceToEyePath(px-offX, py-offY, eyeSegs[ey.segStart:ey.segEnd])
						enx, eny := 1.0, 0.0
						if absD := math.Abs(eDist); absD > 1e-6 {
							invD := 1.0 / absD
							enx, eny = edx*invD, edy*invD
						}
						var sgn float64
						if eDist < 0 {
							sgn = -1
						} else if eDist > 0 {
							sgn = 1
						}
						shell = max(0.0, eDist+sgn*(enx*offX+eny*offY))
					}
					power := 1.0 - smooth01((eDist-eyeStrokeOff+eyeW)*inv2EyeW)
					near := 1.0 - smooth01(shell*invEyeNear)
					bloom := 1.0 - smooth01(shell*invEyeBloom)
					glow := eyeBloomGain*bloom*bloom + eyeNearGain*near
					if power <= 1e-4 && glow <= 1e-4 {
						continue
					}
					var led, lR, lG, lB float64
					if power > 1e-4 {
						if !hasDetail {
							led = power
							lR, lG, lB = eyeIconR, eyeIconG, eyeIconB
						} else {
							eDisk := 0.0
							if rCellSq <= eyeLitLoSq {
								eDisk = 1
							} else if rCellSq < eyeLitHiSq {
								eDisk = 1.0 - smooth01((math.Sqrt(rCellSq)-eyeLitLo)*inv2DiodeW)
							}
							led = power * lerp(1.0, eDisk, detail)
							hot := eyeCoreGain * power * lerp(1.0, fastExpNeg(eyeCoreFalloff*rCellSq), detail)
							lMix := clamp01(hot + eyeEdgeGain*power)
							emScale := eyeEmitterGain * matrixLens(ux, uy)
							lR = lerp(eyeIconR, lerp(ledColor[0]*emScale, eyePeak, lMix), detail)
							lG = lerp(eyeIconG, lerp(ledColor[1]*emScale, eyePeak, lMix), detail)
							lB = lerp(eyeIconB, lerp(ledColor[2]*emScale, eyePeak, lMix), detail)
						}
					}

					er := lerp(glow*ledColor[0], lR, led)
					eg := lerp(glow*ledColor[1], lG, led)
					eb := lerp(glow*ledColor[2], lB, led)
					ea := glow + led*(1.0-glow)
					invA := 1.0 - ea
					br = er + br*invA
					bg = eg + bg*invA
					bb = eb + bb*invA
					ba = ea + ba*invA
				}
			}

			if ba <= 1e-4 {
				continue
			}
			if !fullOpacity {
				ba *= opacity
				br *= opacity
				bg *= opacity
				bb *= opacity
			}
			ba = clamp01(ba)
			br = clamp(br, 0, ba)
			bg = clamp(bg, 0, ba)
			bb = clamp(bb, 0, ba)
			off := rowOff + ix*4
			pix := dst.Pix[off : off+4 : off+4]
			pix[0] = toBytePremul(br)
			pix[1] = toBytePremul(bg)
			pix[2] = toBytePremul(bb)
			pix[3] = toBytePremul(ba)
		}
	}
}
