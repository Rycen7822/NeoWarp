package bloub

import "math"

type ExpressionID string

const (
	ExprNatural  ExpressionID = "natural"
	ExprFocus    ExpressionID = "focus"
	ExprCurious  ExpressionID = "curious"
	ExprUnsure   ExpressionID = "unsure"
	ExprSmile    ExpressionID = "smile"
	ExprSurprise ExpressionID = "surprise"
	ExprConcern  ExpressionID = "concern"
	ExprFirm     ExpressionID = "firm"
	ExprDrowsy   ExpressionID = "drowsy"
)

var AllExpressions = []ExpressionID{
	ExprNatural,
	ExprFocus,
	ExprCurious,
	ExprUnsure,
	ExprSmile,
	ExprSurprise,
	ExprConcern,
	ExprFirm,
	ExprDrowsy,
}

var WorkingExpressions = []ExpressionID{
	ExprNatural,
	ExprFocus,
	ExprCurious,
	ExprUnsure,
	ExprSmile,
	ExprSurprise,
	ExprConcern,
	ExprFirm,
}

type ViewID string

const (
	ViewAuto   ViewID = "auto"
	ViewCenter ViewID = "center"
	ViewUp     ViewID = "up"
	ViewSide   ViewID = "side"
)

var AllViews = []ViewID{
	ViewAuto,
	ViewCenter,
	ViewUp,
	ViewSide,
}

type EyeShape struct {
	Width  float64
	Height float64
	Tilt   float64
	Open   float64
	Bend   float64
	DY     float64
	Oval   float64
}

type HeadGaze struct {
	Yaw   float64
	Pitch float64
	Roll  float64
}

type Face struct {
	ID   ExpressionID
	Gaze HeadGaze
	Gap  float64
	Eyes [2]EyeShape
}

func makeEye(width, height, tilt, bend, dy, oval float64) EyeShape {
	return EyeShape{Width: width, Height: height, Tilt: tilt, Open: 1, Bend: bend, DY: dy, Oval: oval}
}

func makeEyePair(width, height, tilt, bend, dy, oval float64) [2]EyeShape {
	return [2]EyeShape{
		makeEye(width, height, tilt, bend, dy, oval),
		makeEye(width, height, -tilt, bend, dy, oval),
	}
}

func makeFace(id ExpressionID, yaw, pitch, roll, gap float64, eyes [2]EyeShape) Face {
	return Face{ID: id, Gaze: HeadGaze{Yaw: yaw, Pitch: pitch, Roll: roll}, Gap: gap, Eyes: eyes}
}

var expressionFaces = map[ExpressionID]Face{
	ExprNatural: makeFace(ExprNatural, 12, 8, -4, 0.535, makeEyePair(0.216, 0.453, 0, 0, 0, 0)),
	ExprFocus:   makeFace(ExprFocus, 0, -5, 0, 0.45, makeEyePair(0.245, 0.218, 0, 0, 0.005, 0.84)),
	ExprCurious: makeFace(ExprCurious, 11, 11, -7, 0.605, [2]EyeShape{
		makeEye(0.366, 0.51, 0, 0, 0, 0.66),
		makeEye(0.195, 0.245, 0, 0, -0.055, 0.78),
	}),
	ExprUnsure: makeFace(ExprUnsure, -5, 0, 3, 0.584, [2]EyeShape{
		makeEye(0.397, 0.142, -18, 0, -0.109, 0),
		makeEye(0.244, 0.382, 0, 0, 0.058, 0.25),
	}),
	ExprSmile:    makeFace(ExprSmile, 0, 3, 0, 0.674, makeEyePair(0.478, 0.134, 0, 0.108, -0.072, 0)),
	ExprSurprise: makeFace(ExprSurprise, 0, 3, 0, 0.762, makeEyePair(0.422, 0.422, 0, 0, 0.04, 1)),
	ExprConcern:  makeFace(ExprConcern, 0, -12, 0, 0.588, makeEyePair(0.42, 0.15, -34, -0.022, 0.06, 0)),
	ExprFirm:     makeFace(ExprFirm, 0, 1, 0, 0.732, makeEyePair(0.422, 0.16, 33, 0, 0.03, 0)),
	ExprDrowsy:   makeFace(ExprDrowsy, -5, -10, 5, 0.644, makeEyePair(0.42, 0.144, 0, -0.05, 0.115, 0)),
}

var viewGazes = map[ViewID]HeadGaze{
	ViewCenter: {Yaw: 0, Pitch: 0, Roll: 0},
	ViewUp:     {Yaw: 28.49, Pitch: 28.62, Roll: -13},
	ViewSide:   {Yaw: -30, Pitch: 3, Roll: 4},
}

// ResolveExpression returns the resting Face for id with optional view override.
func ResolveExpression(id ExpressionID, view ViewID) Face {
	f, ok := expressionFaces[id]
	if !ok {
		f = expressionFaces[ExprNatural]
	}
	if view != "" && view != ViewAuto {
		if g, ok := viewGazes[view]; ok {
			f.Gaze = g
		}
	}
	return f
}

func sameFaceExpression(a, b Face) bool {
	return a.ID == b.ID && a.Gap == b.Gap && a.Eyes == b.Eyes
}

func blendEyes(from, to EyeShape, t float64) EyeShape {
	return EyeShape{
		Width:  lerp(from.Width, to.Width, t),
		Height: lerp(from.Height, to.Height, t),
		Tilt:   lerp(from.Tilt, to.Tilt, t),
		Open:   lerp(from.Open, to.Open, t),
		Bend:   lerp(from.Bend, to.Bend, t),
		DY:     lerp(from.DY, to.DY, t),
		Oval:   lerp(from.Oval, to.Oval, t),
	}
}

func blendGaze(from, to HeadGaze, t float64) HeadGaze {
	return HeadGaze{
		Yaw:   lerp(from.Yaw, to.Yaw, t),
		Pitch: lerp(from.Pitch, to.Pitch, t),
		Roll:  lerp(from.Roll, to.Roll, t),
	}
}

func blendFaces(from, to Face, t float64) Face {
	return Face{
		ID:   to.ID,
		Gaze: blendGaze(from.Gaze, to.Gaze, t),
		Gap:  lerp(from.Gap, to.Gap, t),
		Eyes: [2]EyeShape{
			blendEyes(from.Eyes[0], to.Eyes[0], t),
			blendEyes(from.Eyes[1], to.Eyes[1], t),
		},
	}
}

func opticalFace(base Face, size float64) Face {
	const (
		eyeMidSize = 80.0
		eyeSlope   = 2.2
		thinStroke = 0.185
		fullStroke = 0.4
		eyeGain    = 0.24
		strokeGain = 0.24
		maxLidSpan = 0.5
		arcSpan    = 0.25
		arcRise    = 0.04
		arcRelief  = 0.38
		gapGain    = 0.6
	)
	weight := sizeWeight(size, eyeMidSize, eyeSlope)
	gain := weight * eyeGain
	adjust := func(sh EyeShape) EyeShape {
		stroke := min(sh.Width, sh.Height)
		extra := stroke * weight * strokeGain * (1 - ease(stroke, thinStroke, fullStroke))
		across := 1 - ease(sh.Width-sh.Height, 0, maxLidSpan)
		scaleX := 1 + gain*across
		widened := sh.Width*scaleX + extra*across
		arc := ease(sh.Width-sh.Height, 0, arcSpan) * ease(math.Abs(sh.Bend), 0, arcRise)
		thickened := sh.Height*(1+gain) + extra*(1-arcRelief*arc)
		chord := max(0.0, sh.Width-sh.Height)
		span := lerp(widened, thickened+chord, arc)
		out := sh
		out.Width = span
		out.Height = thickened
		out.Bend = sh.Bend * lerp(scaleX, 1, arc)
		return out
	}
	left := adjust(base.Eyes[0])
	right := adjust(base.Eyes[1])
	added := left.Width + right.Width - base.Eyes[0].Width - base.Eyes[1].Width
	return Face{
		ID:   base.ID,
		Gaze: base.Gaze,
		Eyes: [2]EyeShape{left, right},
		Gap:  min(MaxEyeGap, base.Gap+(gapGain*added)*0.5),
	}
}

var (
	quarterHandle = (4.0 / 3.0) * math.Tan(math.Pi/8.0)
	eighthHandle  = (4.0 / 3.0) * math.Tan(math.Pi/16.0)
)

func ellipseControls(rx, ry float64) []Point {
	anchor := func(angle, handle float64) Point {
		s, c := math.Sin(angle), math.Cos(angle)
		return Point{
			X: rx * (s + handle*eighthHandle*c),
			Y: ry * (-c + handle*eighthHandle*s),
		}
	}
	controls := make([]Point, 0, 25)
	controls = append(controls, anchor(0, 0))
	for i := 0; i < 8; i++ {
		start := float64(i) * math.Pi / 4.0
		end := start + math.Pi/4.0
		controls = append(controls, anchor(start, 1), anchor(end, -1), anchor(end, 0))
	}
	return controls
}

func eyeCurve(sh EyeShape) []Point {
	const (
		roundEps       = 1e-5
		minSpan        = 1e-6
		minRise        = 1e-8
		ellipseThresh  = 0.999
		maxRiseRatio   = 0.91
		curvatureLimit = 2.15
	)
	if math.Abs(sh.Width-sh.Height) < roundEps || sh.Oval > ellipseThresh {
		return ellipseControls(sh.Width*0.5, sh.Height*0.5)
	}

	vertical := sh.Height > sh.Width
	length := max(sh.Width, sh.Height)
	radius := min(sh.Width, sh.Height) * 0.5
	half := max(minSpan, (length*0.5-radius)*(1-sh.Oval))
	stretch := length / (2 * (half + radius))
	limit := 0.0
	if !vertical {
		limit = min(half*maxRiseRatio, (half*half)/(curvatureLimit*radius))
	}
	rise := clamp(sh.Bend, -limit, limit)
	angle := 2 * math.Atan(rise/half)
	sinA, cosA := math.Sin(angle), math.Cos(angle)
	handle := (4.0 / 3.0) * math.Tan(angle/4.0)
	mid := half / 3.0
	if math.Abs(rise) >= minRise {
		mid = (handle * (half*half + rise*rise)) / (2 * rise)
	}
	outer := mid + handle*radius
	inner := mid - handle*radius

	endPt := func(tangent, normal float64) Point {
		return Point{
			X: half + tangent*cosA + normal*sinA,
			Y: rise*0.5 + tangent*sinA - normal*cosA,
		}
	}
	capH := radius * quarterHandle
	right := [13]Point{
		{X: 0, Y: -rise*0.5 - radius},
		{X: outer, Y: -rise*0.5 - radius},
		endPt(-outer, radius),
		endPt(0, radius),
		endPt(capH, radius),
		endPt(radius, capH),
		endPt(radius, 0),
		endPt(radius, -capH),
		endPt(capH, -radius),
		endPt(0, -radius),
		endPt(-inner, -radius),
		{X: inner, Y: -rise*0.5 + radius},
		{X: 0, Y: -rise*0.5 + radius},
	}
	out := make([]Point, 0, 25)
	for _, pt := range right {
		out = append(out, pt)
	}
	for i := len(right) - 2; i >= 0; i-- {
		out = append(out, Point{X: -right[i].X, Y: right[i].Y})
	}
	for i, pt := range out {
		if vertical {
			out[i] = Point{X: -pt.Y, Y: pt.X * stretch}
		} else {
			out[i] = Point{X: pt.X * stretch, Y: pt.Y}
		}
	}
	return out
}

func eyeOutlinePoints(sh EyeShape) []Point {
	const stepsPerSegment = 10
	return sampleCubics(eyeCurve(sh), stepsPerSegment)
}

func fitEyes(face Face, shape *Shape) []RenderedEye {
	const (
		projectionWeight = 0.68
		frontWeight      = 1.0 - projectionWeight
		tangentX         = 0.964
		tangentZ         = 0.265
		minGap           = 0.18
		inset            = 1.0 - 1e-10
	)

	sy, cy := math.Sin(radians(face.Gaze.Yaw)), math.Cos(radians(face.Gaze.Yaw))
	sp, cp := math.Sin(radians(face.Gaze.Pitch)), math.Cos(radians(face.Gaze.Pitch))
	sr, cr := math.Sin(radians(face.Gaze.Roll)), math.Cos(radians(face.Gaze.Roll))
	rightX := cy*cr + sy*sp*sr
	rightY := cp * sr
	downX := (sy*sp*cr - cy*sr) * projectionWeight
	downY := projectionWeight*cp*cr + frontWeight

	type projEye struct {
		width  float64
		height float64
		matrix [4]float64
		points []Point
		inner  float64
		x      float64
		y      float64
	}

	project := func(sh EyeShape, side float64) projEye {
		acrossX := projectionWeight*(rightX*tangentX-side*sy*cp*tangentZ) + frontWeight*tangentX
		acrossY := projectionWeight * (rightY*tangentX + side*sp*tangentZ)
		cT, sT := math.Cos(radians(sh.Tilt)), math.Sin(radians(sh.Tilt))
		a := acrossX*cT + downX*sT
		b := acrossY*cT + downY*sT
		c := (downX*cT - acrossX*sT) * sh.Open
		d := (downY*cT - acrossY*sT) * sh.Open
		inner := math.Inf(-1)
		raw := eyeOutlinePoints(sh)
		pts := make([]Point, len(raw))
		for i, pt := range raw {
			px := a*pt.X + c*pt.Y
			py := b*pt.X + d*pt.Y
			if -side*px > inner {
				inner = -side * px
			}
			pts[i] = Point{X: px, Y: py}
		}
		return projEye{
			width:  sh.Width,
			height: sh.Height,
			matrix: [4]float64{a, b, c, d},
			points: pts,
			inner:  inner,
			y:      sh.DY + (side*face.Gap*rightY)*0.5,
		}
	}

	left := project(face.Eyes[0], -1)
	right := project(face.Eyes[1], 1)
	half := max(rightX*face.Gap, left.inner+right.inner+minGap) * 0.5
	left.x = -half
	right.x = half
	eyes := [2]projEye{left, right}
	dx := sy * cp * shape.Travel[0]
	dy := -sp * shape.Travel[1]

	size := 1.0
	for _, e := range eyes {
		for _, pt := range e.points {
			x := dx + e.x + pt.X
			y := shape.FaceY + dy + e.y + pt.Y
			ang := math.Atan2(y, x)
			lim := min(radiusAt(shape.SafeRadii, ang), radiusAt(shape.Radii, ang))
			if lim <= 0 {
				return nil
			}
			rad := math.Hypot(x, y)
			if rad > 0 {
				if s := (lim * inset) / rad; s < size {
					size = s
				}
			}
		}
	}
	if size <= 0 {
		return nil
	}

	out := make([]RenderedEye, 2)
	for i, e := range eyes {
		cx := (dx + e.x) * size
		cy := (shape.FaceY + dy + e.y) * size
		pts := make([]Point, len(e.points))
		for j, pt := range e.points {
			pts[j] = Point{X: cx + size*pt.X, Y: cy + size*pt.Y}
		}
		out[i] = RenderedEye{
			X:      cx,
			Y:      cy,
			Width:  e.width,
			Height: e.height,
			Matrix: [4]float64{e.matrix[0] * size, e.matrix[1] * size, e.matrix[2] * size, e.matrix[3] * size},
			Points: pts,
		}
	}
	return out
}
