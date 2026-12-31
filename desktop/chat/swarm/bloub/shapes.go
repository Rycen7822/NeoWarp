package bloub

import (
	"math"
	"strconv"
	"strings"
	"sync"
)

type ShapeID string

const (
	ShapeCircle   ShapeID = "circle"
	ShapeTriangle ShapeID = "triangle"
	ShapeDiamond  ShapeID = "diamond"
	ShapeSquircle ShapeID = "squircle"
	ShapeCapsule  ShapeID = "capsule"
	ShapeHexagon  ShapeID = "hexagon"
	ShapePebble   ShapeID = "pebble"
	ShapeCloud    ShapeID = "cloud"
	ShapeDroplet  ShapeID = "droplet"
	ShapeGhost    ShapeID = "ghost"
	ShapeSpark    ShapeID = "spark"
	ShapePentagon ShapeID = "pentagon"
	ShapeOctopus  ShapeID = "octopus"
	ShapeFlower   ShapeID = "flower"
)

var AllShapeIDs = []ShapeID{
	ShapeCircle,
	ShapeTriangle,
	ShapeDiamond,
	ShapeSquircle,
	ShapeCapsule,
	ShapeHexagon,
	ShapePebble,
	ShapeCloud,
	ShapeDroplet,
	ShapeGhost,
	ShapeSpark,
	ShapePentagon,
	ShapeOctopus,
	ShapeFlower,
}

type Shape struct {
	ID        ShapeID
	Color     ColorID
	FaceY     float64
	Travel    [2]float64
	Zoom      float64
	ShiftY    float64
	Radii     []float64
	SafeRadii []float64
	MaxRadius float64
	sdfOnce   sync.Once
	sdf       *sdfField
}

type shapePresetDef struct {
	id      ShapeID
	color   ColorID
	faceY   float64
	travel  [2]float64
	contour string
}

var shapePresetDefs = []shapePresetDef{
	{ShapeCircle, ColorInk, 0, StandardTravel, contourCircle},
	{ShapeTriangle, ColorOrange, 0.09, [2]float64{0.51, 0.51}, contourTriangle},
	{ShapeDiamond, ColorGreen, 0, [2]float64{0.64, 0.57}, contourDiamond},
	{ShapeSquircle, ColorPurple, 0, StandardTravel, contourSquircle},
	{ShapeCapsule, ColorPink, 0, [2]float64{0.74, 0.52}, contourCapsule},
	{ShapeHexagon, ColorTurquoise, 0, StandardTravel, contourHexagon},
	{ShapePebble, ColorBrown, 0, StandardTravel, contourPebble},
	{ShapeCloud, ColorBlue, 0, [2]float64{0.67, 0.61}, contourCloud},
	{ShapeDroplet, ColorTurquoise, 0.06, [2]float64{0.57, 0.53}, contourDroplet},
	{ShapeGhost, ColorPurple, -0.05, [2]float64{0.67, 0.64}, contourGhost},
	{ShapeSpark, ColorRed, 0, [2]float64{0.45, 0.41}, contourSpark},
	{ShapePentagon, ColorPink, 0.04, [2]float64{0.69, 0.63}, contourPentagon},
	{ShapeOctopus, ColorOrange, -0.06, [2]float64{0.61, 0.62}, contourOctopus},
	{ShapeFlower, ColorAmber, 0.01, [2]float64{0.4, 0.35}, contourFlower},
}

var (
	sampleAngles [RadialSamples]float64
	sampleDirs   [RadialSamples][2]float64
	shapeCacheMu sync.RWMutex
	shapeCache   = make(map[ShapeID]*Shape, len(shapePresetDefs))
	shapeDefMap  = func() map[ShapeID]shapePresetDef {
		m := make(map[ShapeID]shapePresetDef, len(shapePresetDefs))
		for _, d := range shapePresetDefs {
			m[d.id] = d
		}
		return m
	}()
)

func init() {
	for i := 0; i < RadialSamples; i++ {
		ang := (float64(i) / float64(RadialSamples)) * Tau
		sampleAngles[i] = ang
		sampleDirs[i] = [2]float64{math.Cos(ang), math.Sin(ang)}
	}
}

// LookupShape returns the lazily sampled geometry for a built-in ShapeID.
func LookupShape(id ShapeID) *Shape {
	shapeCacheMu.RLock()
	if s, ok := shapeCache[id]; ok {
		shapeCacheMu.RUnlock()
		return s
	}
	shapeCacheMu.RUnlock()

	def, ok := shapeDefMap[id]
	if !ok {
		def = shapePresetDefs[0]
		id = def.id
		shapeCacheMu.RLock()
		if s, ok := shapeCache[id]; ok {
			shapeCacheMu.RUnlock()
			return s
		}
		shapeCacheMu.RUnlock()
	}

	radii, safeRadii := sampleContourProfile(def.contour, id == ShapeCircle)
	maxR := 0.0
	for _, r := range radii {
		if r > maxR {
			maxR = r
		}
	}
	built := &Shape{
		ID:        def.id,
		Color:     def.color,
		FaceY:     def.faceY,
		Travel:    def.travel,
		Zoom:      1,
		ShiftY:    0,
		Radii:     radii,
		SafeRadii: safeRadii,
		MaxRadius: maxR,
	}

	shapeCacheMu.Lock()
	if existing, ok := shapeCache[id]; ok {
		shapeCacheMu.Unlock()
		return existing
	}
	shapeCache[id] = built
	shapeCacheMu.Unlock()
	return built
}

func radiusAt(radii []float64, angle float64) float64 {
	n := len(radii)
	pos := wrap(angle/Tau, 1) * float64(n)
	idx := int(math.Floor(pos))
	from := radii[idx%n]
	to := radii[(idx+1)%n]
	return lerp(from, to, pos-float64(idx))
}

func blendRadii(from, to []float64, t float64) []float64 {
	if t <= 0 {
		return from
	}
	if t >= 1 {
		return to
	}
	out := make([]float64, len(to))
	for i := range to {
		out[i] = lerp(from[i], to[i], t)
	}
	return out
}

func blendShapes(from, to *Shape, t float64) *Shape {
	if from == to || t <= 0 {
		return from
	}
	if t >= 1 {
		return to
	}
	radii := blendRadii(from.Radii, to.Radii, t)
	maxR := 0.0
	for _, r := range radii {
		if r > maxR {
			maxR = r
		}
	}
	return &Shape{
		FaceY:     lerp(from.FaceY, to.FaceY, t),
		Travel:    [2]float64{lerp(from.Travel[0], to.Travel[0], t), lerp(from.Travel[1], to.Travel[1], t)},
		Zoom:      lerp(from.Zoom, to.Zoom, t),
		ShiftY:    lerp(from.ShiftY, to.ShiftY, t),
		Radii:     radii,
		SafeRadii: blendRadii(from.SafeRadii, to.SafeRadii, t),
		MaxRadius: maxR,
	}
}

func parsePathControls(svgPath string) []Point {
	repl := strings.NewReplacer("M", " M ", "C", " C ", "L", " L ", "Z", " Z ", ",", " ")
	tokens := strings.Fields(repl.Replace(svgPath))
	if len(tokens) < 4 || tokens[0] != "M" || tokens[len(tokens)-1] != "Z" {
		return nil
	}
	idx := 1
	readPt := func() Point {
		x, _ := strconv.ParseFloat(tokens[idx], 64)
		y, _ := strconv.ParseFloat(tokens[idx+1], 64)
		idx += 2
		return Point{X: x, Y: y}
	}
	start := readPt()
	controls := []Point{start}
	lineTo := func(end Point) {
		controls = append(controls, controls[len(controls)-1], end, end)
	}
	for idx < len(tokens)-1 {
		cmd := tokens[idx]
		idx++
		switch cmd {
		case "C":
			controls = append(controls, readPt(), readPt(), readPt())
		case "L":
			lineTo(readPt())
		}
	}
	end := controls[len(controls)-1]
	if end.X != start.X || end.Y != start.Y {
		lineTo(start)
	}
	return controls
}

func sampleCubics(controls []Point, steps int) []Point {
	if len(controls) < 4 || steps <= 0 {
		return nil
	}
	segs := (len(controls) - 1) / 3
	points := make([]Point, 0, segs*steps)
	for i := 0; i < len(controls)-1; i += 3 {
		p0, p1, p2, p3 := controls[i], controls[i+1], controls[i+2], controls[i+3]
		for j := 0; j < steps; j++ {
			t := float64(j) / float64(steps)
			u := 1 - t
			a := u * u * u
			b := 3 * t * u * u
			c := 3 * t * t * u
			d := t * t * t
			points = append(points, Point{
				X: a*p0.X + b*p1.X + c*p2.X + d*p3.X,
				Y: a*p0.Y + b*p1.Y + c*p2.Y + d*p3.Y,
			})
		}
	}
	return points
}

func eyeLimit(along, across, clearance float64) float64 {
	if along <= 0 || math.Abs(across) >= clearance {
		return math.Inf(1)
	}
	return along - math.Sqrt(clearance*clearance-across*across)
}

func sampleContourProfile(svgPath string, unitCircle bool) ([]float64, []float64) {
	const (
		targetSampleCount  = 740
		minStepsPerSegment = 10
		eyeClearance       = 20.2
	)
	controls := parsePathControls(svgPath)
	segments := max(1, (len(controls)-1)/3)
	steps := max(minStepsPerSegment, int(math.Ceil(float64(targetSampleCount)/float64(segments))))
	points := sampleCubics(controls, steps)
	radii := make([]float64, RadialSamples)
	safeRadii := make([]float64, RadialSamples)

	nPts := len(points)
	for aIdx := 0; aIdx < RadialSamples; aIdx++ {
		dx := sampleDirs[aIdx][0]
		dy := sampleDirs[aIdx][1]
		radius := 0.0
		safe := math.Inf(1)
		for i := 0; i < nPts; i++ {
			p := points[i]
			next := points[(i+1)%nPts]
			along := p.X*dx + p.Y*dy
			across := p.X*dy - p.Y*dx
			nextAcross := next.X*dy - next.Y*dx
			if across*nextAcross <= 0 && across != nextAcross {
				t := across / (across - nextAcross)
				r := along + t*((next.X-p.X)*dx+(next.Y-p.Y)*dy)
				if r > radius {
					radius = r
				}
			}
			if lim := eyeLimit(along, across, eyeClearance); lim < safe {
				safe = lim
			}
		}
		if unitCircle {
			radii[aIdx] = 1
		} else {
			radii[aIdx] = radius / DesignRadius
		}
		safeRadii[aIdx] = safe / DesignRadius
	}
	return radii, safeRadii
}

type Stance struct {
	X      float64
	Y      float64
	Turn   float64
	Squash float64
	Scale  float64
	Ground float64
}

type Lean struct {
	X    float64
	Y    float64
	Roll float64
}

type bodyFit struct {
	left   float64
	right  float64
	low    float64
	high   float64
	lift   float64
	scaleX float64
	scaleY float64
	foot   float64
	roll   float64
	x      float64
	y      float64
}

func fitBody(shape *Shape, stance Stance, lean *Lean) bodyFit {
	const (
		limit    = ViewExtent/2 - 0.065
		fitSteps = 10
	)
	lx, ly, lroll := 0.0, 0.0, 0.0
	if lean != nil {
		lx, ly, lroll = lean.X, lean.Y, lean.Roll
	}
	x := stance.X + lx
	roll := radians(stance.Turn) + lroll
	cos := math.Cos(roll)
	sin := math.Sin(roll)
	bodyScale := stance.Scale * shape.Zoom
	offset := stance.Y + shape.ShiftY + ly

	computeBounds := func(width float64) bodyFit {
		scaleX := bodyScale * width
		scaleY := bodyScale / width
		var left, right, low, high, foot float64
		for i, r := range shape.Radii {
			dx := r * sampleDirs[i][0] * scaleX
			restY := r * sampleDirs[i][1]
			dy := restY * scaleY
			px := dx*cos - dy*sin
			py := dx*sin + dy*cos
			if px < left {
				left = px
			}
			if px > right {
				right = px
			}
			if py < low {
				low = py
			}
			if py > high {
				high = py
			}
			if restY > foot {
				foot = restY
			}
		}
		foot *= shape.Zoom
		lift := offset + (foot-high)*stance.Ground
		return bodyFit{
			left: left, right: right, low: low, high: high,
			lift: lift, scaleX: scaleX, scaleY: scaleY, foot: foot,
		}
	}

	overflows := func(test bodyFit) bool {
		if stance.Squash < 0 {
			return max(test.high+test.lift, -test.low-test.lift) > limit
		}
		return max(test.right+x, -test.left-x) > limit
	}

	fit := computeBounds(1 + stance.Squash)
	if stance.Squash != 0 && overflows(fit) {
		safe := 1.0
		excess := 1.0 + stance.Squash
		for i := 0; i < fitSteps; i++ {
			mid := (safe + excess) * 0.5
			if overflows(computeBounds(mid)) {
				excess = mid
			} else {
				safe = mid
			}
		}
		fit = computeBounds(safe)
	}
	span := max(fit.right-fit.left, fit.high-fit.low)
	if span > 2*limit {
		shrink := (2 * limit) / span
		fit.left *= shrink
		fit.right *= shrink
		fit.low *= shrink
		fit.high *= shrink
		fit.scaleX *= shrink
		fit.scaleY *= shrink
		fit.lift = offset + (fit.foot-fit.high)*stance.Ground
	}
	fit.roll = roll
	fit.x = clamp(x, -limit-fit.left, limit-fit.right)
	fit.y = clamp(fit.lift, -limit-fit.low, limit-fit.high)
	return fit
}

func footOffset(shape *Shape, stance Stance, lean *Lean) float64 {
	fit := fitBody(shape, stance, lean)
	ly := 0.0
	if lean != nil {
		ly = lean.Y
	}
	return fit.y - shape.ShiftY - ly + (fit.high - fit.foot)
}

func bodyMotion(shape *Shape, stance Stance, lean *Lean) Transform {
	fit := fitBody(shape, stance, lean)
	return Transform{
		X:      fit.x,
		Y:      fit.y,
		ScaleX: fit.scaleX,
		ScaleY: fit.scaleY,
		Roll:   fit.roll,
	}
}
