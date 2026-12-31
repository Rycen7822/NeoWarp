package bloub

import "math"

type StateID string

const (
	StateIdle   StateID = "idle"
	StateListen StateID = "listen"
	StateThink  StateID = "think"
	StateWork   StateID = "work"
	StateSpeak  StateID = "speak"
	StateSleep  StateID = "sleep"
)

var AllStates = []StateID{
	StateIdle,
	StateListen,
	StateThink,
	StateWork,
	StateSpeak,
	StateSleep,
}

type ActionID string

const (
	ActionNod     ActionID = "nod"
	ActionShake   ActionID = "shake"
	ActionTilt    ActionID = "tilt"
	ActionGlance  ActionID = "glance"
	ActionStartle ActionID = "startle"
	ActionHop     ActionID = "hop"
	ActionLaugh   ActionID = "laugh"
	ActionWink    ActionID = "wink"
	ActionPeek    ActionID = "peek"
	ActionStretch ActionID = "stretch"
)

var AllActions = []ActionID{
	ActionNod,
	ActionShake,
	ActionTilt,
	ActionGlance,
	ActionStartle,
	ActionHop,
	ActionLaugh,
	ActionWink,
	ActionPeek,
	ActionStretch,
}

type ActionDirection string

const (
	DirNone  ActionDirection = ""
	DirLeft  ActionDirection = "left"
	DirRight ActionDirection = "right"
)

type Look struct {
	Yaw    float64
	Pitch  float64
	Mix    float64
	Spin   float64
	Wander float64
	Blink  float64
}

var NaturalLook = Look{
	Wander: 1,
	Blink:  1,
}

func directGaze(g HeadGaze, look Look) HeadGaze {
	return HeadGaze{
		Yaw:   lerp(g.Yaw, look.Yaw, look.Mix) - look.Spin,
		Pitch: lerp(g.Pitch, look.Pitch, look.Mix),
		Roll:  g.Roll,
	}
}

type Pose struct {
	Face
	Stance Stance
}

var neutralStance = Stance{Scale: 1}

type perfProfile struct {
	time   float64
	energy float64
	soft   map[string]bool
}

var exprPerfProfiles = map[ExpressionID]perfProfile{
	ExprNatural:  {time: 1, energy: 1},
	ExprFocus:    {time: 0.81, energy: 0.84, soft: map[string]bool{"startle": true, "hop": true}},
	ExprCurious:  {time: 1.08, energy: 1.11, soft: map[string]bool{"hop": true}},
	ExprUnsure:   {time: 1.09, energy: 0.88, soft: map[string]bool{"work": true, "startle": true, "stretch": true}},
	ExprSmile:    {time: 0.96, energy: 0.96, soft: map[string]bool{"think": true, "shake": true, "startle": true, "wink": true, "stretch": true}},
	ExprSurprise: {time: 0.9, energy: 0.9, soft: map[string]bool{"idle": true, "think": true, "speak": true, "nod": true, "shake": true, "laugh": true}},
	ExprConcern:  {time: 1.18, energy: 0.78, soft: map[string]bool{"work": true, "startle": true, "laugh": true}},
	ExprFirm:     {time: 0.94, energy: 0.91},
	ExprDrowsy:   {time: 1.24, energy: 0.76, soft: map[string]bool{"nod": true, "tilt": true}},
}

func performanceFor(expr ExpressionID, clipID string, loop bool) (gain, timeScale float64) {
	p, ok := exprPerfProfiles[expr]
	if !ok {
		p = exprPerfProfiles[ExprNatural]
	}
	soft := p.soft[clipID]
	gain = 1.0
	if !loop {
		gain = p.energy
	}
	if soft {
		gain *= 0.68
	}
	timeScale = 1.0
	if !loop {
		timeScale = p.time
		if soft {
			timeScale *= 1.08
		}
	}
	return gain, timeScale
}

type closureMode int

const (
	closeBlink closureMode = iota
	closeWink
	closeReach
	closeGrin
	closePeek
)

var (
	drowsyLid     = makeEye(0.417, 0.108, 0, -0.08, 0.019, 0)
	winkLids      = makeEyePair(0.404, 0.1, 8, 0.071, 0.044, 0)
	narrowWinkLid = makeEyePair(0.29, 0.086, 5, 0.012, 0.052, 0)
	sleepEyes     = makeEyePair(0.433, 0.106, 0, -0.097, 0.018, 0)
	lidReach      = makeEye(0.405, 0.105, 0, -0.028, 0.021, 0)
	lidGrin       = makeEye(0.411, 0.11, 0, 0.083, 0.007, 0)
	lidPeek       = makeEye(0.336, 0.096, 0, -0.026, 0.04, 0)
)

const sleepGap = 0.582

type appearanceInput struct {
	face          Face
	character     Face
	hasStance     bool
	stance        Stance
	footOffset    func() float64
	direction     float64
	level         float64
	inputWeight   float64
	idleOffset    float64
	suppressBlink func(onset float64) bool
	look          Look
}

type moveSpec struct {
	x        float64
	y        float64
	turn     float64
	squash   float64
	scale    float64
	ground   float64
	hasScale bool
	hasGnd   bool
	plant    bool
}

type poseBuilder struct {
	gaze          HeadGaze
	eyes          [2]EyeShape
	gap           float64
	stance        Stance
	base          Stance
	hasBaseStance bool
	look          Look
	expression    ExpressionID
	direction     float64
	level         float64
	inputWeight   float64
	idleOffset    float64
	gain          float64
	progress      float64
	duration      float64
	elapsed       float64
	takeover      float64
	strength      float64
	displacement  float64
	keep          float64
	footOffset    func() float64
	suppressBlink func(onset float64) bool
}

func newPoseBuilder(in appearanceInput, gain, progress, duration, elapsed, takeover float64) *poseBuilder {
	base := neutralStance
	if in.hasStance {
		base = in.stance
	}
	strength := 1.0
	if in.hasStance {
		strength = pulse(progress, 0, 0.23, 0.64, 1)
	}
	displacement := takeover * strength
	return &poseBuilder{
		gaze:          in.face.Gaze,
		eyes:          in.face.Eyes,
		gap:           in.face.Gap,
		stance:        base,
		base:          base,
		hasBaseStance: in.hasStance,
		look:          in.look,
		expression:    in.character.ID,
		direction:     in.direction,
		level:         in.level,
		inputWeight:   in.inputWeight,
		idleOffset:    in.idleOffset,
		gain:          gain,
		progress:      progress,
		duration:      duration,
		elapsed:       elapsed,
		takeover:      takeover,
		strength:      strength,
		displacement:  displacement,
		keep:          1 - displacement,
		footOffset:    in.footOffset,
		suppressBlink: in.suppressBlink,
	}
}

func (b *poseBuilder) bump(start, peak, release, end float64) float64 {
	return pulse(b.progress, start, peak, release, end)
}

func (b *poseBuilder) wave(phase, cycles float64) float64 {
	return (1 - math.Cos(Tau*(cycles*b.progress+phase))) * 0.5
}

func (b *poseBuilder) move(m moveSpec) {
	if m.plant && b.progress == 0 {
		return
	}
	scale := 1.0
	if m.hasScale {
		scale = m.scale
	}
	ground := b.base.Ground
	if m.hasGnd {
		ground = m.ground
	}
	gWeight := 1.0
	if b.hasBaseStance {
		gWeight = b.takeover
	}
	offset := b.base.Y * b.keep
	if m.plant && b.footOffset != nil {
		offset = b.footOffset()
	}
	outGround := lerp(b.base.Ground, ground, gWeight*b.strength)
	if m.plant {
		outGround = 1
	}
	b.stance = Stance{
		X:      m.x*b.gain + b.base.X*b.keep,
		Y:      m.y*b.gain + offset,
		Turn:   m.turn*b.gain + b.base.Turn*b.keep,
		Squash: m.squash*b.gain + b.base.Squash*b.keep,
		Scale:  lerp(1, scale, b.gain) * lerp(b.base.Scale, 1, b.displacement),
		Ground: outGround,
	}
}

func (b *poseBuilder) aim(yaw, pitch, weight float64) {
	b.aimRoll(yaw, pitch, weight, b.gaze.Roll)
}

func (b *poseBuilder) aimRoll(yaw, pitch, weight, roll float64) {
	b.gaze = HeadGaze{
		Yaw:   lerp(b.gaze.Yaw, yaw, weight),
		Pitch: lerp(b.gaze.Pitch, pitch, weight),
		Roll:  lerp(b.gaze.Roll, roll, weight),
	}
}

func (b *poseBuilder) changeEyes(fn func(sh EyeShape, idx int) EyeShape) {
	b.eyes[0] = fn(b.eyes[0], 0)
	b.eyes[1] = fn(b.eyes[1], 1)
}

func (b *poseBuilder) liftEyes(amount, widen float64) {
	b.changeEyes(func(sh EyeShape, _ int) EyeShape {
		if b.expression == ExprSmile {
			sh.Bend *= 1 + 0.08*amount
			sh.Width *= 1 + 0.06*amount
			return sh
		}
		if b.expression == ExprSurprise {
			sh.Width *= 1 + 0.14*amount
			sh.Height *= 1 + 0.14*amount
			return sh
		}
		sh.Width *= 1 + widen*amount
		sh.Height *= 1 + 0.22*amount
		return sh
	})
	b.gap += 0.035 * amount
}

func (b *poseBuilder) closedEye(sh EyeShape, idx int, mode closureMode) EyeShape {
	switch mode {
	case closeWink:
		if b.expression == ExprSmile || b.expression == ExprDrowsy || b.expression == ExprUnsure {
			lid := narrowWinkLid[idx]
			lid.DY += sh.DY
			return lid
		}
		return winkLids[idx]
	case closeReach:
		return lidReach
	case closeGrin:
		return lidGrin
	case closePeek:
		return lidPeek
	default:
		if b.expression == ExprSmile {
			sh.Width *= 0.94
			sh.Height *= 0.94
			sh.Bend *= 0.89
			return sh
		}
		if b.expression == ExprDrowsy {
			lid := drowsyLid
			lid.DY += sh.DY
			return lid
		}
		return makeEye(max(0.283, sh.Width*0.98), 0.092, sh.Tilt*0.22, 0, sh.DY, 0)
	}
}

func (b *poseBuilder) shut(amount float64, which int, mode closureMode) {
	if amount <= 0 {
		return
	}
	b.changeEyes(func(sh EyeShape, idx int) EyeShape {
		if which == -1 || idx == which {
			return blendEyes(sh, b.closedEye(sh, idx, mode), amount)
		}
		return sh
	})
}

func (b *poseBuilder) blink(peak, blinkDur, period float64) float64 {
	const (
		blinkClose = 0.36
		blinkHold  = 0.09
		blinkOpen  = 1 - blinkClose
	)
	clock := math.Mod(b.elapsed, period)
	start := peak - blinkClose*blinkDur
	if b.suppressBlink != nil && b.suppressBlink(start-clock) {
		return 0
	}
	return pulse(clock, start, peak, peak+blinkHold*blinkDur, peak+blinkOpen*blinkDur) * b.look.Blink
}

func (b *poseBuilder) rest() {
	b.eyes = sleepEyes
	b.gap = sleepGap
}

type blinkProtection struct {
	until float64
	tail  float64
}

type clipDef struct {
	id           string
	duration     float64
	morph        float64
	handoffLimit float64
	poster       float64
	loop         bool
	follow       bool
	allowActions bool
	direction    string
	protectBlink *blinkProtection
	takeover     float64
	poseFn       func(progress float64, b *poseBuilder)
}

func (c *clipDef) durationFor(face Face) float64 {
	_, ts := performanceFor(face.ID, c.id, c.loop)
	return c.duration * ts
}

func (c *clipDef) pose(seconds float64, in appearanceInput) Pose {
	elapsed := max(0.0, seconds)
	var progress float64
	if c.loop {
		progress = math.Mod(elapsed, c.duration) / c.duration
	} else {
		progress = min(elapsed, c.duration) / c.duration
	}
	gain, _ := performanceFor(in.character.ID, c.id, c.loop)
	b := newPoseBuilder(in, gain, progress, c.duration, elapsed, c.takeover)
	if c.follow {
		b.gaze = directGaze(b.gaze, in.look)
	}
	c.poseFn(progress, b)
	if !c.follow && c.id != string(StateSleep) && in.look.Mix > 0 {
		bias := 0.35 * in.look.Mix
		b.gaze.Yaw = lerp(b.gaze.Yaw, in.look.Yaw, bias) - in.look.Spin*bias
		b.gaze.Pitch = lerp(b.gaze.Pitch, in.look.Pitch, bias)
	}
	return Pose{
		Face:   Face{ID: in.character.ID, Gaze: b.gaze, Gap: b.gap, Eyes: b.eyes},
		Stance: b.stance,
	}
}

const defaultHandoffLimit = 0.41

var stateClips = map[StateID]*clipDef{
	StateIdle: {
		id: "idle", duration: 7.6, morph: 0.3, handoffLimit: defaultHandoffLimit,
		poster: 0, loop: true, follow: true, allowActions: true,
		poseFn: func(_ float64, f *poseBuilder) {
			breath := 0.62*f.wave(0, 2) + 0.38*f.wave(0, 3)
			drift := f.bump(0.12, 0.19, 0.337, 0.43) - f.bump(0.635, 0.68, 0.81, 0.93)
			f.move(moveSpec{
				x: 0.012 * drift, turn: 0.93 * drift, squash: -0.019 * breath,
				ground: 1, hasGnd: true,
			})
			f.aim(f.gaze.Yaw+4.5*drift*f.look.Wander, f.gaze.Pitch+1.7*breath*f.look.Wander, 1)
			f.shut(
				f.blink(1.86+f.idleOffset, 0.157, f.duration)+f.blink(5.93-f.idleOffset, 0.205, f.duration),
				-1, closeBlink,
			)
		},
	},
	StateListen: {
		id: "listen", duration: 4.8, morph: 0.26, handoffLimit: defaultHandoffLimit,
		poster: 0.55, loop: true, allowActions: true,
		poseFn: func(_ float64, f *poseBuilder) {
			preview := 0.74*f.bump(0.04, 0.142, 0.22, 0.38) +
				f.bump(0.43, 0.48, 0.65, 0.78) +
				0.61*f.bump(0.79, 0.836, 0.86, 0.98)
			vol := lerp(preview, f.level, f.inputWeight)
			breath := f.wave(0, 2)
			f.aimRoll(-4.5-3.5*vol, 1+0.95*breath, 0.96, 1.5)
			f.liftEyes(0.42+0.31*vol, 0)
			f.move(moveSpec{
				x: -0.043 - 0.037*vol, y: 0.009 * vol,
				turn: -5.1 - 3.6*vol, squash: 0.024*vol - 0.013*breath,
				scale: 1.054 + 0.032*vol, hasScale: true,
			})
			f.shut(f.blink(1.94, 0.148, f.duration)*(1-vol), -1, closeBlink)
		},
	},
	StateThink: {
		id: "think", duration: 5.6, morph: 0.32, handoffLimit: defaultHandoffLimit,
		poster: 0.57, loop: true, allowActions: true,
		poseFn: func(_ float64, f *poseBuilder) {
			gaze := f.bump(0.31, 0.394, 0.675, 0.797)
			head := f.bump(0.325, 0.459, 0.691, 0.867)
			dip := f.bump(0.47, 0.61, 0.69, 0.755)
			breath := f.wave(0.05, 2)
			f.aimRoll(-21+40*gaze, 24+3*breath-6*dip, 0.94, -3+6*gaze)
			f.move(moveSpec{
				x: -0.05 + 0.094*head, y: -0.036 * breath,
				turn: -6.2 + 13.4*head, squash: -0.012 * breath,
			})
			f.shut(f.blink(1.69, 0.172, f.duration)+f.blink(4.34, 0.163, f.duration), -1, closeBlink)
		},
	},
	StateWork: {
		id: "work", duration: 3.2, morph: 0.36, handoffLimit: defaultHandoffLimit,
		poster: 0.315, loop: true, allowActions: true,
		poseFn: func(progress float64, f *poseBuilder) {
			firstLine := 0.54*ease(progress, 0.085, 0.165) +
				0.46*ease(progress, 0.241, 0.321) - ease(progress, 0.376, 0.444)
			secondLine := 0.63*ease(progress, 0.524, 0.594) +
				0.29*ease(progress, 0.684, 0.747) - 0.92*ease(progress, 0.809, 0.886)
			lineDrop := f.bump(0.38, 0.457, 0.783, 0.864)
			scan := f.bump(0.109, 0.35, 0.36, 0.526) + f.bump(0.53, 0.756, 0.8, 0.967)
			f.aimRoll(-18+36*(firstLine+secondLine), -13-8*lineDrop, 0.96, 0)
			f.move(moveSpec{
				x: -0.032 + 0.075*scan, y: 0.011 * lineDrop,
				turn: -1.8 + 3.9*scan, squash: 0.047 + 0.022*lineDrop,
				ground: 1, hasGnd: true,
			})
			f.shut(f.blink(2.96, 0.145, f.duration), -1, closeBlink)
		},
	},
	StateSpeak: {
		id: "speak", duration: 5.2, morph: 0.32, handoffLimit: defaultHandoffLimit,
		poster: 0.18, loop: true, allowActions: true,
		poseFn: func(_ float64, f *poseBuilder) {
			opening := lerp(f.bump(0, 0.138, 0.188, 0.417), f.level, f.inputWeight)
			ending := (1 - f.inputWeight) * f.bump(0.456, 0.612, 0.708, 0.963)
			f.aimRoll(2.2*opening-1.5*ending, 2+4*opening-2.6*ending, 0.94, 0)
			f.liftEyes(0.21*opening+0.09*ending, 0)
			previewBlink := f.blink(2.28, 0.196, f.duration)
			liveBlink := (1 - f.level) * f.blink(4.02, 0.18, 6.4)
			f.shut(lerp(previewBlink, liveBlink, f.inputWeight), -1, closeBlink)
			presence := lerp(f.bump(0, 0.13, 0.81, 1), f.level, f.inputWeight)
			first := lerp(f.bump(0.016, 0.166, 0.21, 0.455), f.level, f.inputWeight)
			second := (1 - f.inputWeight) * f.bump(0.472, 0.648, 0.721, 0.974)
			f.move(moveSpec{
				x:      0.032*first + 0.008*second,
				turn:   0.46*presence + 1.55*first + 0.42*second,
				squash: -0.009*first - 0.005*second,
				scale:  1 + 0.009*presence + 0.017*first + 0.012*second, hasScale: true,
				ground: 1, hasGnd: true,
			})
		},
	},
	StateSleep: {
		id: "sleep", duration: 4.4, morph: 0.46, handoffLimit: defaultHandoffLimit,
		poster: 0.2, loop: true, allowActions: false,
		poseFn: func(progress float64, f *poseBuilder) {
			breath := ease(progress, 0, 0.415) - ease(progress, 0.415, 1)
			sway := math.Sin(Tau * progress)
			f.rest()
			f.aimRoll(-4, -13+1.5*breath, 1, 1)
			f.move(moveSpec{
				x: -0.044, turn: -9.5 + 1.4*sway, squash: 0.142 - 0.059*breath,
				ground: 1, hasGnd: true,
			})
		},
	},
}

func shakeSwing(p float64) float64 {
	return pulse(p, 0, 0.154, 0.154, 0.3) -
		0.87*pulse(p, 0.195, 0.37, 0.37, 0.508) +
		0.51*pulse(p, 0.366, 0.553, 0.553, 0.715) -
		0.26*pulse(p, 0.563, 0.748, 0.748, 0.95)
}

var actionClips = map[ActionID]*clipDef{
	ActionNod: {
		id: "nod", duration: 0.62, morph: 0.235, handoffLimit: 0.48,
		poster: 0.38, takeover: 0.12, allowActions: true,
		poseFn: func(_ float64, f *poseBuilder) {
			dip := f.bump(0.083, 0.351, 0.412, 0.79)
			gazeDip := f.bump(0.016, 0.32, 0.37, 0.74)
			ant := f.bump(0, 0.105, 0.105, 0.21)
			settle := f.bump(0.611, 0.786, 0.786, 1)
			f.aim(f.gaze.Yaw, f.gaze.Pitch+4*ant-22*gazeDip+3*settle, 1)
			focusDip := 0.0
			if f.expression == ExprFocus {
				focusDip = 0.013 * f.bump(0.11, 0.33, 0.4, 0.58)
			}
			turn := 0.0
			if f.expression == ExprSmile {
				turn = 2.1 * f.bump(0.06, 0.32, 0.5, 0.91)
			}
			if f.expression == ExprDrowsy {
				f.shut(0.76*f.bump(0.08, 0.36, 0.45, 0.73), -1, closeBlink)
			}
			f.move(moveSpec{turn: turn, squash: 0.114*dip + focusDip - 0.013*ant - 0.019*settle, plant: true})
		},
	},
	ActionShake: {
		id: "shake", duration: 0.96, morph: 0.27, handoffLimit: defaultHandoffLimit,
		poster: 0.155, direction: "same", takeover: 0.46, allowActions: true,
		poseFn: func(progress float64, f *poseBuilder) {
			head := f.direction * shakeSwing(progress)
			lead := 0.023 * math.Sin(math.Pi*progress)
			gaze := f.direction * shakeSwing(progress+lead)
			hold := f.bump(0, 0.14, 0.77, 1)
			concern := 0.0
			if f.expression == ExprConcern {
				concern = -6 * hold
			}
			roll := f.gaze.Roll
			if f.expression == ExprFirm {
				roll *= 1 - hold
			}
			f.aimRoll(f.gaze.Yaw*(1-0.72*hold)+19*gaze*f.gain, f.gaze.Pitch-3*hold+concern, 1, roll)
			f.move(moveSpec{x: 0.082 * head, turn: 5.25 * head, squash: 0.024 * hold, plant: true})
		},
	},
	ActionTilt: {
		id: "tilt", duration: 1.08, morph: 0.27, handoffLimit: defaultHandoffLimit,
		poster: 0.47, takeover: 0.2, allowActions: true,
		poseFn: func(_ float64, f *poseBuilder) {
			turn := f.bump(0.1, 0.338, 0.638, 0.965) -
				0.107*f.bump(0, 0.104, 0.104, 0.212) -
				0.05*f.bump(0.771, 0.889, 0.889, 1)
			gaze := f.bump(0, 0.187, 0.731, 1)
			pitch := 4.8
			if f.expression == ExprCurious {
				pitch = 9.2
			}
			f.aimRoll(f.gaze.Yaw-3*gaze, f.gaze.Pitch+pitch*gaze, 1, f.gaze.Roll-3.2*turn)
			f.move(moveSpec{
				x: 0.104 * turn, y: 0.018 * turn, turn: 13 * turn, squash: 0.021 * turn,
				ground: 0.28, hasGnd: true,
			})
			if f.expression == ExprUnsure {
				lift := 0.054 * f.bump(0.08, 0.27, 0.56, 0.94)
				f.changeEyes(func(sh EyeShape, idx int) EyeShape {
					if idx == 0 {
						sh.DY -= lift
					}
					return sh
				})
			}
		},
	},
	ActionGlance: {
		id: "glance", duration: 0.74, morph: 0.305, handoffLimit: defaultHandoffLimit,
		poster: 0.4, direction: "opposite", takeover: 0.33, allowActions: true,
		poseFn: func(_ float64, f *poseBuilder) {
			side := f.direction
			gaze := f.bump(0, 0.271, 0.498, 0.868)
			turn := f.bump(0.1, 0.318, 0.523, 0.963) - 0.073*f.bump(0.75, 0.889, 0.889, 1)
			f.aimRoll(29*side, f.gaze.Pitch*0.53+6, gaze, 2*side)
			f.move(moveSpec{
				x: 0.069 * turn * side, y: -0.017 * turn, turn: 3.5 * turn * side, squash: -0.015 * turn,
				ground: 0, hasGnd: true,
			})
			if f.expression == ExprCurious {
				f.liftEyes(0.66*f.bump(0.03, 0.16, 0.26, 0.49), 0)
			}
		},
	},
	ActionStartle: {
		id: "startle", duration: 0.7, morph: 0.29, handoffLimit: defaultHandoffLimit,
		poster: 0.29, takeover: 0.76, allowActions: true,
		protectBlink: &blinkProtection{until: 0.62},
		poseFn: func(_ float64, f *poseBuilder) {
			charge := f.bump(0, 0.077, 0.077, 0.163)
			recoil := f.bump(0.048, 0.232, 0.406, 0.877)
			alert := f.bump(0.012, 0.158, 0.507, 0.961)
			settle := f.bump(0.64, 0.81, 0.81, 1)
			f.aimRoll(8, 6, 0.63*alert, 1)
			if f.expression == ExprSmile {
				f.changeEyes(func(sh EyeShape, _ int) EyeShape {
					sh.Bend *= 1 - alert
					sh.Width *= 1 - 0.27*alert
					sh.Height += 0.204 * alert
					sh.Oval = lerp(sh.Oval, 1, alert)
					return sh
				})
			} else {
				f.liftEyes(0.99*alert, 0.28)
			}
			f.move(moveSpec{
				x:      -0.148*recoil + 0.015*settle,
				y:      -0.153*recoil + 0.014*charge + 0.027*settle,
				turn:   -7.8*recoil + 1.1*settle,
				squash: 0.02*charge - 0.049*recoil + 0.024*settle,
				scale:  1 - 0.077*recoil, hasScale: true,
				ground: 0, hasGnd: true,
			})
			if f.expression == ExprSurprise {
				f.gap += 0.028 * f.bump(0.087, 0.18, 0.42, 0.75)
			}
		},
	},
	ActionHop: {
		id: "hop", duration: 0.86, morph: 0.21, handoffLimit: defaultHandoffLimit,
		poster: 0.47, takeover: 0.82, allowActions: true,
		poseFn: func(progress float64, f *poseBuilder) {
			coil := f.bump(0, 0.141, 0.146, 0.305)
			push := f.bump(0.158, 0.322, 0.322, 0.452)
			land := f.bump(0.626, 0.769, 0.769, 0.903)
			rebound := f.bump(0.811, 0.909, 0.909, 1)
			flight := clamp01((progress - 0.232) / 0.468)
			edge := min(flight, 1-flight)
			phase := edge
			if edge < 0.08 {
				phase = (edge * edge * (2 - edge/0.08)) / 0.08
			}
			height := 4 * phase * (1 - phase)
			rise := f.bump(0.05, 0.25, 0.355, 0.716)
			stretch := f.bump(0.514, 0.621, 0.63, 0.767)
			f.aim(f.gaze.Yaw, f.gaze.Pitch+9*rise-3.5*land, 1)
			f.move(moveSpec{
				x:      0.041 * height,
				y:      -0.218 * height,
				turn:   -1.6*coil + 4.8*height - 1.9*land,
				squash: 0.119*coil - 0.039*push - 0.034*stretch + 0.101*land - 0.019*rebound,
				ground: 1 - height, hasGnd: true,
			})
			if f.expression == ExprSmile {
				bend := 0.015 * f.bump(0.161, 0.355, 0.55, 0.715)
				f.changeEyes(func(sh EyeShape, _ int) EyeShape {
					sh.Bend += bend
					return sh
				})
			}
		},
	},
	ActionLaugh: {
		id: "laugh", duration: 1.05, morph: 0.24, handoffLimit: defaultHandoffLimit,
		poster: 0.23, takeover: 0.51, allowActions: true,
		protectBlink: &blinkProtection{until: 0.8},
		poseFn: func(_ float64, f *poseBuilder) {
			grin := f.bump(0, 0.169, 0.636, 0.991)
			first := f.bump(0.054, 0.222, 0.236, 0.379)
			second := 0.67 * f.bump(0.339, 0.501, 0.523, 0.713)
			beat := first + second
			intensity := 0.92
			if f.expression == ExprConcern {
				intensity = 0.36
			} else if f.expression == ExprFirm {
				intensity = 0.67
			}
			smile := intensity * grin
			f.shut(smile, -1, closeGrin)
			f.changeEyes(func(sh EyeShape, _ int) EyeShape {
				sh.Width += 0.092 * smile
				sh.Height += 0.017 * smile
				sh.Bend += 0.048*smile + 0.018*beat
				return sh
			})
			f.gap = lerp(f.gap, 0.702, smile)
			f.aimRoll(0, 9+5*beat, smile, 0)
			f.move(moveSpec{
				turn: -3.8*first + 3*second, squash: 0.075*beat - 0.032*grin, plant: true,
			})
		},
	},
	ActionWink: {
		id: "wink", duration: 0.48, morph: 0.18, handoffLimit: defaultHandoffLimit,
		poster: 0.35, takeover: 0, allowActions: true,
		protectBlink: &blinkProtection{until: 1, tail: 0.12},
		poseFn: func(_ float64, f *poseBuilder) {
			closure := f.bump(0.063, 0.263, 0.45, 0.76)
			tip := f.bump(0.008, 0.339, 0.466, 0.973)
			rebound := f.bump(0.7, 0.837, 0.837, 1)
			side := 1.0
			which := 1
			if f.expression == ExprUnsure {
				side = -1
				which = 0
			}
			f.shut(closure, which, closeWink)
			f.move(moveSpec{
				x: side * 0.018 * tip, y: -0.017 * tip,
				turn: side * (3.6*tip - 0.52*rebound), squash: 0.012 * closure,
			})
		},
	},
	ActionPeek: {
		id: "peek", duration: 1.46, morph: 0.24, handoffLimit: defaultHandoffLimit,
		poster: 0.48, direction: "same", takeover: 0.66, allowActions: true,
		protectBlink: &blinkProtection{until: 0.55},
		poseFn: func(_ float64, f *poseBuilder) {
			hide := f.bump(0, 0.19, 0.25, 0.6)
			emerge := f.bump(0.235, 0.501, 0.659, 0.98)
			spin := f.bump(0.303, 0.551, 0.697, 1)
			firstLid := f.bump(0.044, 0.154, 0.2, 0.297)
			secondLid := f.bump(0.061, 0.171, 0.34, 0.477)
			gaze := f.bump(0.169, 0.335, 0.692, 0.916)
			side := f.direction
			lead := 0
			if f.expression == ExprUnsure || (f.expression != ExprCurious && side > 0) {
				lead = 1
			}
			f.shut(firstLid, lead, closePeek)
			f.shut(secondLid, 1-lead, closePeek)
			yaw := 25.0
			if f.expression == ExprCurious {
				yaw = 28.0
			}
			f.aimRoll(yaw*side, 16, gaze, -3*side)
			f.move(moveSpec{
				x:      (-0.065*hide + 0.179*emerge) * side,
				y:      0.112*hide - 0.053*emerge,
				turn:   (-3*hide + 9.4*spin) * side,
				squash: 0.102*hide - 0.019*emerge,
				scale:  1 - 0.05*hide, hasScale: true,
				ground: 0.49, hasGnd: true,
			})
		},
	},
	ActionStretch: {
		id: "stretch", duration: 1.96, morph: 0.28, handoffLimit: defaultHandoffLimit,
		poster: 0.53, takeover: 0.86, allowActions: true,
		protectBlink: &blinkProtection{until: 0.83},
		poseFn: func(_ float64, f *poseBuilder) {
			coil := f.bump(0, 0.135, 0.135, 0.311)
			reach := f.bump(0.148, 0.442, 0.572, 0.827)
			bend := f.bump(0.307, 0.583, 0.616, 0.88)
			sigh := f.bump(0.677, 0.814, 0.82, 1)
			closed := f.bump(0.037, 0.213, 0.627, 0.825)
			f.shut(closed, -1, closeReach)
			f.aimRoll(0, 11, closed, 0)
			if f.expression == ExprDrowsy {
				f.aim(f.gaze.Yaw, f.gaze.Pitch-7*f.bump(0.71, 0.806, 0.832, 1), 1)
			}
			f.move(moveSpec{
				x:      -0.084 * bend,
				turn:   2.3*coil - 8.6*bend + 1.8*sigh,
				squash: 0.071*coil - 0.124*reach + 0.043*sigh,
				plant:  true,
			})
		},
	},
}

func resolveStateClip(id StateID) *clipDef {
	if c, ok := stateClips[id]; ok {
		return c
	}
	return stateClips[StateIdle]
}

func resolveActionClip(id ActionID) *clipDef {
	if c, ok := actionClips[id]; ok {
		return c
	}
	return actionClips[ActionNod]
}
