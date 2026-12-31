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

func (f *sdfField) bilerpIdx(px, py float64) (idx00, idx01 int, w00, w10, w01, w11 float64, ok bool) {
	u := (px + f.extent) * f.invStep
	v := (py + f.extent) * f.invStep
	maxIdx := float64(f.size - 1)
	if u <= 0 || u >= maxIdx || v <= 0 || v >= maxIdx {
		return 0, 0, 0, 0, 0, 0, false
	}
	i0 := int(u)
	j0 := int(v)
	fx := u - float64(i0)
	fy := v - float64(j0)
	if i0 >= f.size-1 {
		i0 = f.size - 2
		fx = 1
	}
	if j0 >= f.size-1 {
		j0 = f.size - 2
		fy = 1
	}
	idx00 = j0*f.size + i0
	idx01 = idx00 + f.size
	w00 = (1 - fx) * (1 - fy)
	w10 = fx * (1 - fy)
	w01 = (1 - fx) * fy
	w11 = fx * fy
	return idx00, idx01, w00, w10, w01, w11, true
}

func bilerpGrid(g []float32, idx00, idx01 int, w00, w10, w01, w11 float64) float64 {
	_ = g[idx01+1]
	return w00*float64(g[idx00]) + w10*float64(g[idx00+1]) + w01*float64(g[idx01]) + w11*float64(g[idx01+1])
}

func (f *sdfField) gradFromIdx(px, py float64, idx00, idx01 int, w00, w10, w01, w11 float64, ok bool) (gx, gy float64) {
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
	idx00, idx01, w00, w10, w01, w11, ok := f.bilerpIdx(px, py)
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

func distanceToEyePath(px, py float64, segs []eyeSeg) (signedDist, nx, ny float64) {
	inside := false
	nearest := 1e8
	dxMin, dyMin := 0.0, 0.0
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
	if dist > 1e-6 {
		invD := 1.0 / dist
		nx, ny = dxMin*invD, dyMin*invD
	} else {
		nx, ny = 1, 0
	}
	if inside {
		return -dist, nx, ny
	}
	return dist, nx, ny
}

func distanceToEyePathSimple(px, py float64, segs []eyeSeg) float64 {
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
		}
		if (sg.ay > py) != (sg.by > py) && qx < qy*sg.exOverEY {
			inside = !inside
		}
	}
	dist := math.Sqrt(nearest)
	if inside {
		return -dist
	}
	return dist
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
		if d <= -aaW {
			return 1
		}
		if d >= aaW {
			return 0
		}
		t := (d + aaW) * inv2AAW
		return 1.0 - t*t*(3-2*t)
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
	stepPX := cosR * pixel * invSX
	stepPY := -sinR * pixel * invSY
	wx0 := (float64(minIX) + 0.5 - halfW) * pixel
	dx0 := wx0 - tf.X
	reflBiasRoll := bodyReflBias + roll
	farOuterLimit := bodyThickness + max(bodyShadowWidth, aaW)
	hasDetail := detail > 1e-4
	hasSampling := sampling > 1e-4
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
			var idx00, idx01 int
			var w00, w10, w01, w11 float64
			okIdx := u > 0 && u < sdfMaxIdx && v > 0 && v < sdfMaxIdx
			if okIdx {
				i0 := int(u)
				j0 := int(v)
				fxS := u - float64(i0)
				fyS := v - float64(j0)
				idx00 = j0*sdfSize + i0
				idx01 = idx00 + sdfSize
				omx := 1.0 - fxS
				omy := 1.0 - fyS
				w00 = omx * omy
				w10 = fxS * omy
				w01 = omx * fyS
				w11 = fxS * fyS
				_ = sdfDist[idx01+1]
				edge = w00*float64(sdfDist[idx00]) + w10*float64(sdfDist[idx00+1]) +
					w01*float64(sdfDist[idx01]) + w11*float64(sdfDist[idx01+1])
			} else {
				edge = math.Sqrt(px*px+py*py) - (sdfExtent - sdfExtraExtent)
			}
			outer := edge - bodyRim

			var br, bg, bb, ba float64
			var ux, uy, rCellSq float64
			var hasCell bool

			if edge <= -aaW && outer <= -localPixel {
				ba = 1.0
				ux = fxRow - math.Floor(fxRow) - 0.5
				uy = fyRow - math.Floor(fyRow) - 0.5
				rCellSq = ux*ux + uy*uy
				hasCell = true
				sweep := reflDot - reflBiasRoll
				var gLight float64
				if sweep > 0 {
					if sweep >= 1 {
						gLight = 1
					} else {
						gLight = sweep * sweep * (3 - 2*sweep)
					}
				}
				if sweepSq := sweep * sweep; sweepSq < 1.2 {
					gLight += bodyReflStrength * fastExpNeg(bodyReflSharp*sweepSq)
				}
				var glowBack float64
				if negDot := -reflDot; negDot > 0 {
					if negDot >= 1 {
						glowBack = bodyPanelGlow
					} else {
						glowBack = bodyPanelGlow * negDot * negDot * (3 - 2*negDot)
					}
				}
				addGlass := bodyGlassRefl*gLight + glowBack
				pR := panelBaseR + addGlass
				pG := panelBaseG + addGlass
				pB := panelBaseB + addGlass

				vis := 1.0
				recess := 1.0
				if negEdge := -edge; negEdge < bodyEdgeFalloff {
					if negEdge <= bodyGlassInset {
						vis = 0
					} else {
						tv := (negEdge - bodyGlassInset) * invBodyGlass
						vis = tv * tv * (3 - 2*tv)
					}
					tr := negEdge * invBodyEdge
					recess = bodyRecess + (1.0-bodyRecess)*(tr*tr*(3-2*tr))
				}
				lampMix := bodyLampCoverage
				if hasSampling {
					lamp := 0.0
					if rCellSq < diodeOuterSq {
						var disk float64
						if rCellSq <= diodeLoSq {
							disk = 1
						} else {
							td := (math.Sqrt(rCellSq) - diodeLo) * inv2DiodeW
							disk = 1.0 - td*td*(3-2*td)
						}
						if disk > 1e-4 {
							lamp = disk * matrixLens(ux, uy)
						}
					}
					lampMix = bodyLampCoverage + (lamp-bodyLampCoverage)*sampling
				}
				contrast := 1.0 + bodyLampFalloff*(reflDot-(reflX*ux+reflY*uy)*pitch)
				siteGain := contrast * vis * lampMix
				br = (pR + siteR*siteGain) * recess
				bg = (pG + siteG*siteGain) * recess
				bb = (pB + siteB*siteGain) * recess
			} else if outer >= farOuterLimit {
				if !rowHasEye {
					continue
				}
			} else {
				side := outer
				if outer > -localPixel && outer < bodyThickness+bodyShadowWidth {
					vs := v - shiftVOff
					var shiftedDist float64
					if u > 0 && u < sdfMaxIdx && vs > 0 && vs < sdfMaxIdx {
						si0 := int(u)
						sj0 := int(vs)
						sfx := u - float64(si0)
						sfy := vs - float64(sj0)
						sIdx00 := sj0*sdfSize + si0
						sIdx01 := sIdx00 + sdfSize
						somx := 1.0 - sfx
						somy := 1.0 - sfy
						_ = sdfDist[sIdx01+1]
						shiftedDist = somx*somy*float64(sdfDist[sIdx00]) +
							sfx*somy*float64(sdfDist[sIdx00+1]) +
							somx*sfy*float64(sdfDist[sIdx01]) +
							sfx*sfy*float64(sdfDist[sIdx01+1])
					} else {
						spy := py - bodyThickness
						shiftedDist = math.Sqrt(px*px+spy*spy) - (sdfExtent - sdfExtraExtent)
					}
					if shifted := shiftedDist - bodyRim; shifted < side {
						side = shifted
					}
				}

				var mask float64
				if side >= bodyShadowWidth && side >= aaW {
					if !rowHasEye {
						continue
					}
				} else {
					mask = coverageFast(side)
					var shadow float64
					if side <= -bodyShadowWidth {
						shadow = bodyShadowDepth
					} else if side < bodyShadowWidth {
						ts := (side + bodyShadowWidth) * inv2ShadowW
						shadow = bodyShadowDepth * (1.0 - ts*ts*(3-2*ts))
					}
					ba = mask + (1.0-mask)*shadow
					if ba <= 1e-4 && !rowHasEye {
						continue
					}
				}

				if mask > 1e-4 {
					covEdge := coverageFast(edge)
					covOuter := coverageFast(outer)
					needBezel := covEdge < 1.0-1e-4 || covOuter < 1.0-1e-4
					var finR, finG, finB, ny float64
					if needBezel {
						gx, gy := sdf.gradFromIdx(px, py, idx00, idx01, w00, w10, w01, w11, okIdx)
						nx := gx*gradXX + gy*gradXY
						ny = gx*gradYX + gy*gradYY
						nLen := math.Sqrt(nx*nx + ny*ny)
						if nLen < 1e-8 {
							nLen = 1e-8
						}
						invN := 1.0 / nLen
						nx *= invN
						ny *= invN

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

					colR, colG, colB := finR, finG, finB
					if covEdge > 1e-4 {
						ux = fxRow - math.Floor(fxRow) - 0.5
						uy = fyRow - math.Floor(fyRow) - 0.5
						rCellSq = ux*ux + uy*uy
						hasCell = true
						sweep := reflDot - reflBiasRoll
						var gLight float64
						if sweep > 0 {
							if sweep >= 1 {
								gLight = 1
							} else {
								gLight = sweep * sweep * (3 - 2*sweep)
							}
						}
						if sweepSq := sweep * sweep; sweepSq < 1.2 {
							gLight += bodyReflStrength * fastExpNeg(bodyReflSharp*sweepSq)
						}
						var glowBack float64
						if negDot := -reflDot; negDot > 0 {
							if negDot >= 1 {
								glowBack = bodyPanelGlow
							} else {
								glowBack = bodyPanelGlow * negDot * negDot * (3 - 2*negDot)
							}
						}
						addGlass := bodyGlassRefl*gLight + glowBack
						pR := panelBaseR + addGlass
						pG := panelBaseG + addGlass
						pB := panelBaseB + addGlass

						vis := 1.0
						recess := 1.0
						if negEdge := -edge; negEdge < bodyEdgeFalloff {
							if negEdge <= bodyGlassInset {
								vis = 0
							} else {
								tv := (negEdge - bodyGlassInset) * invBodyGlass
								vis = tv * tv * (3 - 2*tv)
							}
							tr := negEdge * invBodyEdge
							recess = bodyRecess + (1.0-bodyRecess)*(tr*tr*(3-2*tr))
						}
						lampMix := bodyLampCoverage
						if hasSampling {
							lamp := 0.0
							if rCellSq < diodeOuterSq {
								var disk float64
								if rCellSq <= diodeLoSq {
									disk = 1
								} else {
									td := (math.Sqrt(rCellSq) - diodeLo) * inv2DiodeW
									disk = 1.0 - td*td*(3-2*td)
								}
								if disk > 1e-4 {
									lamp = disk * matrixLens(ux, uy)
								}
							}
							lampMix = bodyLampCoverage + (lamp-bodyLampCoverage)*sampling
						}
						contrast := 1.0 + bodyLampFalloff*(reflDot-(reflX*ux+reflY*uy)*pitch)
						siteGain := contrast * vis * lampMix
						gR := (pR + siteR*siteGain) * recess
						gG := (pG + siteG*siteGain) * recess
						gB := (pB + siteB*siteGain) * recess
						if covEdge >= 1.0-1e-4 {
							colR, colG, colB = gR, gG, gB
						} else {
							colR = finR + (gR-finR)*covEdge
							colG = finG + (gG-finG)*covEdge
							colB = finB + (gB-finB)*covEdge
						}
					}

					if covOuter < 1.0-1e-4 {
						shellMix := 1.0 - max(0.0, ny)
						casR := sideR + (finR*bodyShell-sideR)*shellMix
						casG := sideG + (finG*bodyShell-sideG)*shellMix
						casB := sideB + (finB*bodyShell-sideB)*shellMix
						colR = casR + (colR-casR)*covOuter
						colG = casG + (colG-casG)*covOuter
						colB = casB + (colB-casB)*covOuter
					}
					br = colR * mask
					bg = colG * mask
					bb = colB * mask
				}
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
						eDist = distanceToEyePathSimple(px, py, eyeSegs[ey.segStart:ey.segEnd])
						if eDist > 0 {
							shell = eDist
						}
					} else {
						if !hasCell {
							ux = fxRow - math.Floor(fxRow) - 0.5
							uy = fyRow - math.Floor(fyRow) - 0.5
							rCellSq = ux*ux + uy*uy
							hasCell = true
						}
						offX := ux * pitchDetail
						offY := uy * pitchDetail
						var enx, eny float64
						eDist, enx, eny = distanceToEyePath(px-offX, py-offY, eyeSegs[ey.segStart:ey.segEnd])
						var sgn float64
						if eDist < 0 {
							sgn = -1
						} else if eDist > 0 {
							sgn = 1
						}
						shell = max(0.0, eDist+sgn*(enx*offX+eny*offY))
					}
					de := eDist - eyeStrokeOff
					var power float64
					if de <= -eyeW {
						power = 1
					} else if de < eyeW {
						tp := (de + eyeW) * inv2EyeW
						power = 1.0 - tp*tp*(3-2*tp)
					}
					var near float64
					if shell <= 0 {
						near = 1
					} else if shell < eyeNearRadius {
						tn := shell * invEyeNear
						near = 1.0 - tn*tn*(3-2*tn)
					}
					var bloom float64
					if shell <= 0 {
						bloom = 1
					} else if shell < eyeBloomRadius {
						tb := shell * invEyeBloom
						bloom = 1.0 - tb*tb*(3-2*tb)
					}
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
							var eDisk float64
							if rCellSq <= eyeLitLoSq {
								eDisk = 1
							} else if rCellSq < eyeLitHiSq {
								td := (math.Sqrt(rCellSq) - eyeLitLo) * inv2DiodeW
								eDisk = 1.0 - td*td*(3-2*td)
							}
							led = power * (1.0 + (eDisk-1.0)*detail)
							hot := eyeCoreGain * power * (1.0 + (fastExpNeg(eyeCoreFalloff*rCellSq)-1.0)*detail)
							lensV := matrixLens(ux, uy)
							lMix := clamp01(hot + eyeEdgeGain*power)
							emScale := eyeEmitterGain * lensV
							lR = lerp(ledColor[0]*emScale, eyePeak, lMix)
							lG = lerp(ledColor[1]*emScale, eyePeak, lMix)
							lB = lerp(ledColor[2]*emScale, eyePeak, lMix)
							lR = eyeIconR + (lR-eyeIconR)*detail
							lG = eyeIconG + (lG-eyeIconG)*detail
							lB = eyeIconB + (lB-eyeIconB)*detail
						}
					}

					er := glow*ledColor[0] + (lR-glow*ledColor[0])*led
					eg := glow*ledColor[1] + (lG-glow*ledColor[1])*led
					eb := glow*ledColor[2] + (lB-glow*ledColor[2])*led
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
