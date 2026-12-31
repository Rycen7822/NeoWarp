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
)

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

func (f *sdfField) sample(px, py float64) (d, gx, gy float64) {
	u := (px + f.extent) * f.invStep
	v := (py + f.extent) * f.invStep
	maxIdx := float64(f.size - 1)
	if u <= 0 || u >= maxIdx || v <= 0 || v >= maxIdx {
		r := math.Hypot(px, py)
		if r < 1e-8 {
			return -1, 1, 0
		}
		return r - (f.extent - sdfExtraExtent), px / r, py / r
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
	idx00 := j0*f.size + i0
	idx10 := idx00 + 1
	idx01 := idx00 + f.size
	idx11 := idx01 + 1
	w00 := (1 - fx) * (1 - fy)
	w10 := fx * (1 - fy)
	w01 := (1 - fx) * fy
	w11 := fx * fy
	d = w00*float64(f.dist[idx00]) + w10*float64(f.dist[idx10]) + w01*float64(f.dist[idx01]) + w11*float64(f.dist[idx11])
	gx = w00*float64(f.gx[idx00]) + w10*float64(f.gx[idx10]) + w01*float64(f.gx[idx01]) + w11*float64(f.gx[idx11])
	gy = w00*float64(f.gy[idx00]) + w10*float64(f.gy[idx10]) + w01*float64(f.gy[idx01]) + w11*float64(f.gy[idx11])
	return d, gx, gy
}

func (f *sdfField) sampleDist(px, py float64) float64 {
	u := (px + f.extent) * f.invStep
	v := (py + f.extent) * f.invStep
	maxIdx := float64(f.size - 1)
	if u <= 0 || u >= maxIdx || v <= 0 || v >= maxIdx {
		return math.Hypot(px, py) - (f.extent - sdfExtraExtent)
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
	idx00 := j0*f.size + i0
	idx01 := idx00 + f.size
	w00 := (1 - fx) * (1 - fy)
	w10 := fx * (1 - fy)
	w01 := (1 - fx) * fy
	w11 := fx * fy
	return w00*float64(f.dist[idx00]) + w10*float64(f.dist[idx00+1]) +
		w01*float64(f.dist[idx01]) + w11*float64(f.dist[idx01+1])
}

type eyeSeg struct {
	ax, ay   float64
	bx, by   float64
	ex, ey   float64
	invLenSq float64
}

func buildEyeSegs(points []Point, stride int) []eyeSeg {
	n := len(points)
	if n == 0 {
		return nil
	}
	if stride < 1 {
		stride = 1
	}
	count := (n + stride - 1) / stride
	if count < 4 {
		stride = 1
		count = n
	}
	segs := make([]eyeSeg, count)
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
		segs[i] = eyeSeg{
			ax: a.X, ay: a.Y, bx: b.X, by: b.Y,
			ex: ex, ey: ey, invLenSq: 1.0 / den,
		}
	}
	return segs
}

func distanceToEyePath(px, py float64, segs []eyeSeg) (signedDist, nx, ny float64) {
	inside := false
	nearest := 1e8
	dxMin, dyMin := 0.0, 0.0
	for i := range segs {
		sg := &segs[i]
		qx := px - sg.ax
		qy := py - sg.ay
		along := clamp01((qx*sg.ex + qy*sg.ey) * sg.invLenSq)
		ox := qx - sg.ex*along
		oy := qy - sg.ey*along
		if d2 := ox*ox + oy*oy; d2 < nearest {
			nearest = d2
			dxMin, dyMin = ox, oy
		}
		if (sg.ay > py) != (sg.by > py) && qx < sg.ex*qy/sg.ey {
			inside = !inside
		}
	}
	dist := math.Sqrt(nearest)
	if dist > 1e-6 {
		nx, ny = dxMin/dist, dyMin/dist
	} else {
		nx, ny = 1, 0
	}
	if inside {
		return -dist, nx, ny
	}
	return dist, nx, ny
}

func matrixGridPitch(cssSize float64) float64 {
	if cssSize < 1 {
		cssSize = 1
	}
	return math.Hypot(2.0/matrixColumns, (matrixMinPitch*ViewExtent)/(cssSize*matrixBodyScale))
}

func withinCell(px, py, invPitch float64) (ux, uy float64) {
	fx := px*invPitch + 0.5
	fy := py*invPitch + 0.5
	return fx - math.Floor(fx) - 0.5, fy - math.Floor(fy) - 0.5
}

func matrixDisk(r, radius, gridY float64) float64 {
	w := diodeAA * gridY
	return 1.0 - smoothstep(radius-w, radius+w, r)
}

func matrixLens(ux, uy float64) float64 {
	hx := ux + lensTilt
	hy := uy + lensTilt
	return 1.0 + lensGain*math.Exp(-lensPower*(hx*hx+hy*hy))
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

	var sdf *sdfField
	if frame.Shape.ID != "" {
		sdf = frame.Shape.ensureSDF()
	}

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
	coverage := func(d float64) float64 {
		return 1.0 - smoothstep(-aaW, aaW, d)
	}

	type preEye struct {
		segs         []eyeSeg
		minIX, maxIX int
		minIY, maxIY int
		minX, maxX   float64
		minY, maxY   float64
	}
	eyeMargin := matrixEyePadding + localPixel
	eyeStride := 1
	if min(w, h) <= 96 {
		eyeStride = 2
	}
	eyes := make([]preEye, 0, len(frame.Eyes))
	for _, eye := range frame.Eyes {
		if len(eye.Points) == 0 {
			continue
		}
		l, r := eye.Points[0].X, eye.Points[0].X
		t, b := eye.Points[0].Y, eye.Points[0].Y
		for _, pt := range eye.Points[1:] {
			if pt.X < l {
				l = pt.X
			}
			if pt.X > r {
				r = pt.X
			}
			if pt.Y < t {
				t = pt.Y
			}
			if pt.Y > b {
				b = pt.Y
			}
		}
		l -= eyeMargin
		r += eyeMargin
		t -= eyeMargin
		b += eyeMargin
		cx := (l + r) * 0.5
		cy := (t + b) * 0.5
		hw := (r - l) * 0.5
		hh := (b - t) * 0.5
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
		eyes = append(eyes, preEye{
			segs:  buildEyeSegs(eye.Points, eyeStride),
			minIX: eMinIX, maxIX: eMaxIX,
			minIY: eMinIY, maxIY: eMaxIY,
			minX: l, maxX: r, minY: t, maxY: b,
		})
	}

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
	eyeStrokeOff := (1.0 - detail) * eyeMinStrokePX * localPixel

	for iy := minIY; iy <= maxIY; iy++ {
		wy := (float64(iy) + 0.5 - halfH) * pixel
		dy := wy - tf.Y
		rowOff := iy * dst.Stride
		for ix := minIX; ix <= maxIX; ix++ {
			wx := (float64(ix) + 0.5 - halfW) * pixel
			dx := wx - tf.X
			px := (cosR*dx + sinR*dy) * invSX
			py := (-sinR*dx + cosR*dy) * invSY
			if math.Abs(px) > reach || math.Abs(py) > reach {
				continue
			}

			var edge, gx, gy float64
			if sdf != nil {
				edge, gx, gy = sdf.sample(px, py)
			} else {
				edge = exactEdgeDistance(px, py, frame.Radii)
				const eps = 1e-3
				gx = (exactEdgeDistance(px+eps, py, frame.Radii) - exactEdgeDistance(px-eps, py, frame.Radii)) / (2 * eps)
				gy = (exactEdgeDistance(px, py+eps, frame.Radii) - exactEdgeDistance(px, py-eps, frame.Radii)) / (2 * eps)
			}

			outer := edge - bodyRim
			side := outer
			if outer > -localPixel && outer < bodyThickness+bodyShadowWidth {
				var shifted float64
				if sdf != nil {
					shifted = sdf.sampleDist(px, py-bodyThickness) - bodyRim
				} else {
					shifted = exactEdgeDistance(px, py-bodyThickness, frame.Radii) - bodyRim
				}
				if shifted < side {
					side = shifted
				}
			}

			mask := coverage(side)
			shadow := bodyShadowDepth * (1.0 - smoothstep(-bodyShadowWidth, bodyShadowWidth, side))
			ba := mask + (1.0-mask)*shadow
			if ba <= 1e-4 && len(eyes) == 0 {
				continue
			}

			var br, bg, bb float64
			if mask > 1e-4 {
				nx := gx*gradXX + gy*gradXY
				ny := gx*gradYX + gy*gradYY
				nLen := math.Hypot(nx, ny)
				if nLen < 1e-8 {
					nLen = 1e-8
				}
				nx /= nLen
				ny /= nLen

				facing := nx*lightX + ny*lightY
				absFacing := math.Abs(facing)
				light := bodyBezelShade + bodyEdgeLight*(0.5+0.5*facing) + bodyGlint*math.Pow(absFacing, bodyGlintPower)
				finishScale := light + bodyGraze*absFacing
				finR := bezelMetalR * finishScale
				finG := bezelMetalG * finishScale
				finB := bezelMetalB * finishScale

				trim := coverage(outer+bodyTrim) - coverage(edge-bodyTrim)
				finR = min(1.0, finR+trim*light*bezelMetalR)
				finG = min(1.0, finG+trim*light*bezelMetalG)
				finB = min(1.0, finB+trim*light*bezelMetalB)

				covEdge := coverage(edge)
				colR, colG, colB := finR, finG, finB
				if covEdge > 1e-4 {
					ux, uy := withinCell(px, py, invPitch)
					rCell := math.Hypot(ux, uy)
					cxCell := px - ux*pitch
					cyCell := py - uy*pitch
					sweep := reflX*px + reflY*py - bodyReflBias - roll
					gLight := smoothstep(0, 1, sweep) + bodyReflStrength*math.Exp(-bodyReflSharp*sweep*sweep)
					glowBack := bodyPanelGlow * smoothstep(0, 1, -reflX*px-reflY*py)
					addGlass := bodyGlassRefl*gLight + glowBack
					pR := panelBaseR + addGlass
					pG := panelBaseG + addGlass
					pB := panelBaseB + addGlass

					vis := smoothstep(bodyGlassInset, bodyEdgeFalloff, -edge)
					lamp := matrixDisk(rCell, diodeRadius, gridY) * matrixLens(ux, uy)
					contrast := 1.0 + bodyLampFalloff*(reflX*cxCell+reflY*cyCell)
					siteGain := contrast * vis * lerp(bodyLampCoverage, lamp, sampling)
					recess := lerp(bodyRecess, 1.0, smoothstep(0, bodyEdgeFalloff, -edge))
					gR := (pR + siteR*siteGain) * recess
					gG := (pG + siteG*siteGain) * recess
					gB := (pB + siteB*siteGain) * recess
					colR = lerp(finR, gR, covEdge)
					colG = lerp(finG, gG, covEdge)
					colB = lerp(finB, gB, covEdge)
				}

				covOuter := coverage(outer)
				if covOuter < 1.0-1e-4 {
					shellMix := 1.0 - max(0.0, ny)
					casR := lerp(sideR, finR*bodyShell, shellMix)
					casG := lerp(sideG, finG*bodyShell, shellMix)
					casB := lerp(sideB, finB*bodyShell, shellMix)
					colR = lerp(casR, colR, covOuter)
					colG = lerp(casG, colG, covOuter)
					colB = lerp(casB, colB, covOuter)
				}
				br = colR * mask
				bg = colG * mask
				bb = colB * mask
			}

			for ei := range eyes {
				ey := &eyes[ei]
				if ix < ey.minIX || ix > ey.maxIX || iy < ey.minIY || iy > ey.maxIY {
					continue
				}
				if px < ey.minX || px > ey.maxX || py < ey.minY || py > ey.maxY {
					continue
				}
				ux, uy := withinCell(px, py, invPitch)
				offX := ux * pitch * detail
				offY := uy * pitch * detail
				eDist, enx, eny := distanceToEyePath(px-offX, py-offY, ey.segs)
				var sgn float64
				if eDist < 0 {
					sgn = -1
				} else if eDist > 0 {
					sgn = 1
				}
				shell := max(0.0, eDist+sgn*(enx*offX+eny*offY))
				power := 1.0 - smoothstep(-eyeW, eyeW, eDist-eyeStrokeOff)
				near := 1.0 - smoothstep(0, eyeNearRadius, shell)
				bloom := 1.0 - smoothstep(0, eyeBloomRadius, shell)
				glow := eyeBloomGain*bloom*bloom + eyeNearGain*near
				if power <= 1e-4 && glow <= 1e-4 {
					continue
				}
				rCell := math.Hypot(ux, uy)
				led := power * lerp(1.0, matrixDisk(rCell, eyeLitRadius, gridY), detail)
				hot := eyeCoreGain * power * lerp(1.0, math.Exp(-eyeCoreFalloff*rCell*rCell), detail)
				lensV := matrixLens(ux, uy)
				lMix := clamp01(hot + eyeEdgeGain*power)
				emScale := eyeEmitterGain * lensV
				lR := lerp(ledColor[0]*emScale, eyePeak, lMix)
				lG := lerp(ledColor[1]*emScale, eyePeak, lMix)
				lB := lerp(ledColor[2]*emScale, eyePeak, lMix)
				lR = lerp(eyeIconR, lR, detail)
				lG = lerp(eyeIconG, lG, detail)
				lB = lerp(eyeIconB, lB, detail)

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

			if ba <= 1e-4 {
				continue
			}
			ba = clamp01(ba * opacity)
			br = clamp(br*opacity, 0, ba)
			bg = clamp(bg*opacity, 0, ba)
			bb = clamp(bb*opacity, 0, ba)
			off := rowOff + ix*4
			dst.Pix[off] = toBytePremul(br)
			dst.Pix[off+1] = toBytePremul(bg)
			dst.Pix[off+2] = toBytePremul(bb)
			dst.Pix[off+3] = toBytePremul(ba)
		}
	}
}
