package bloub

import "math"

func appearanceWeight(now, start float64, redirected bool) float64 {
	end := start + AppearanceDuration
	if redirected {
		u := 1 - ramp(now, start, end)
		return 1 - u*u*u
	}
	return ease(now, start, end)
}

type tween[T any] struct {
	from       T
	to         T
	startedAt  float64
	hasStart   bool
	redirected bool
	blend      func(a, b T, t float64) T
}

func newTween[T any](initial T, blend func(a, b T, t float64) T) tween[T] {
	return tween[T]{from: initial, to: initial, blend: blend}
}

func (tw *tween[T]) moving(now float64) bool {
	return tw.hasStart && now < tw.startedAt+AppearanceDuration
}

func (tw *tween[T]) at(now float64) T {
	if !tw.hasStart || !tw.moving(now) {
		return tw.to
	}
	return tw.blend(tw.from, tw.to, appearanceWeight(now, tw.startedAt, tw.redirected))
}

func (tw *tween[T]) redirect(target T, now float64, immediate bool) {
	if immediate {
		tw.from = target
		tw.to = target
		tw.hasStart = false
		tw.redirected = false
		return
	}
	tw.from = tw.at(now)
	tw.redirected = tw.moving(now)
	tw.to = target
	tw.startedAt = now
	tw.hasStart = true
}

type capturedPose struct {
	pose      Pose
	reference HeadGaze
}

func (c capturedPose) at(direction HeadGaze) Pose {
	out := c.pose
	out.Gaze = HeadGaze{
		Yaw:   c.pose.Gaze.Yaw + (direction.Yaw - c.reference.Yaw),
		Pitch: c.pose.Gaze.Pitch + (direction.Pitch - c.reference.Pitch),
		Roll:  c.pose.Gaze.Roll + (direction.Roll - c.reference.Roll),
	}
	return out
}

func blendPoses(from, to Pose, t float64) Pose {
	if t <= 0 {
		return from
	}
	if t >= 1 {
		return to
	}
	return Pose{
		Face: blendFaces(from.Face, to.Face, t),
		Stance: Stance{
			X:      lerp(from.Stance.X, to.Stance.X, t),
			Y:      lerp(from.Stance.Y, to.Stance.Y, t),
			Turn:   lerp(from.Stance.Turn, to.Stance.Turn, t),
			Squash: lerp(from.Stance.Squash, to.Stance.Squash, t),
			Scale:  lerp(from.Stance.Scale, to.Stance.Scale, t),
			Ground: lerp(from.Stance.Ground, to.Stance.Ground, t),
		},
	}
}

type blinkGuard struct {
	from  float64
	until float64
}

type loopState struct {
	clip       *clipDef
	startedAt  float64
	morphEnd   float64
	idleOffset float64
	guards     []blinkGuard
}

func newLoopState(clip *clipDef, startedAt, idleOffset float64) *loopState {
	return &loopState{
		clip:       clip,
		startedAt:  startedAt,
		morphEnd:   startedAt + clip.morph,
		idleOffset: idleOffset,
	}
}

func (l *loopState) protect(now, until float64) {
	kept := l.guards[:0]
	for _, g := range l.guards {
		if g.until+l.clip.duration >= now {
			kept = append(kept, g)
		}
	}
	l.guards = kept
	if n := len(l.guards); n > 0 && l.guards[n-1].until >= now {
		l.guards[n-1].until = until
	} else if until > now {
		l.guards = append(l.guards, blinkGuard{from: now, until: until})
	}
}

func (l *loopState) pose(now float64, in appearanceInput) Pose {
	const eps = 1e-9
	in.idleOffset = l.idleOffset
	in.suppressBlink = func(onset float64) bool {
		t := now + onset
		for _, g := range l.guards {
			if t >= g.from-eps && t <= g.until+eps {
				return true
			}
		}
		return false
	}
	return l.clip.pose(now-l.startedAt, in)
}

type departureState struct {
	loop       *loopState
	snapshot   *capturedPose
	hasGesture bool
}

type expressionFade struct {
	start    float64
	fromFace Face
	captured *capturedPose
}

type gestureRun struct {
	clip        *clipDef
	startedAt   float64
	duration    float64
	direction   float64
	character   Face
	interrupted *capturedPose
	handoffDur  float64
}

// Engine drives smooth Bloub state loops, expression/gaze tweens, and gestures.
type Engine struct {
	shapes     tween[*Shape]
	gaze       tween[HeadGaze]
	character  Face
	view       ViewID
	exprFade   *expressionFade
	look       Look
	lean       *Lean
	idleOffset float64
	active     *loopState
	departure  *departureState
	gesture    *gestureRun
}

// NewEngine initializes a Bloub playback engine at nowSec.
func NewEngine(shape ShapeID, expr ExpressionID, state StateID, nowSec, idleOffset float64) *Engine {
	sh := LookupShape(shape)
	face := ResolveExpression(expr, ViewAuto)
	clip := resolveStateClip(state)
	return &Engine{
		shapes:     newTween(sh, blendShapes),
		gaze:       newTween(face.Gaze, blendGaze),
		character:  face,
		view:       ViewAuto,
		look:       NaturalLook,
		idleOffset: idleOffset,
		active:     newLoopState(clip, nowSec, idleOffset),
	}
}

func (e *Engine) State() StateID {
	return StateID(e.active.clip.id)
}

func (e *Engine) Expression() ExpressionID {
	return e.character.ID
}

func (e *Engine) View() ViewID {
	return e.view
}

func (e *Engine) outgoingAt(now float64) *departureState {
	if e.departure != nil && now < e.active.morphEnd {
		return e.departure
	}
	return nil
}

func (e *Engine) gestureAt(now float64) *gestureRun {
	if e.gesture != nil && now < e.gesture.startedAt+e.gesture.duration {
		return e.gesture
	}
	return nil
}

func (e *Engine) fadeAt(now float64) *expressionFade {
	if e.exprFade != nil && now < e.exprFade.start+AppearanceDuration {
		return e.exprFade
	}
	return nil
}

func (e *Engine) appearanceAt(now float64, rest Face) appearanceInput {
	return appearanceInput{
		face:      Face{ID: rest.ID, Eyes: rest.Eyes, Gap: rest.Gap, Gaze: e.gaze.at(now)},
		character: rest,
		look:      e.look,
	}
}

func (e *Engine) stateAt(now float64, rest Face, prev *departureState) Pose {
	in := e.appearanceAt(now, rest)
	arriving := e.active.pose(now, in)
	if prev == nil {
		return arriving
	}
	var leaving Pose
	if prev.snapshot != nil {
		leaving = prev.snapshot.at(arriving.Gaze)
	} else {
		leaving = prev.loop.pose(now, in)
	}
	return blendPoses(leaving, arriving, ease(now, e.active.startedAt, e.active.morphEnd))
}

func (e *Engine) loopAt(now float64, prev *departureState) Pose {
	arriving := e.stateAt(now, e.character, prev)
	fade := e.fadeAt(now)
	if fade == nil {
		return arriving
	}
	interrupted := fade.captured != nil
	var leaving Pose
	if interrupted {
		leaving = fade.captured.at(arriving.Gaze)
	} else {
		leaving = e.stateAt(now, fade.fromFace, prev)
	}
	return blendPoses(leaving, arriving, appearanceWeight(now, fade.start, interrupted))
}

func (e *Engine) visibleAt(now float64, base Pose, silhouette *Shape) Pose {
	action := e.gestureAt(now)
	if action == nil {
		return base
	}
	elapsed := now - action.startedAt
	phase := elapsed / action.duration
	accent := action.clip.pose(phase*action.clip.duration, appearanceInput{
		face:       base.Face,
		character:  action.character,
		hasStance:  true,
		stance:     base.Stance,
		footOffset: func() float64 { return footOffset(silhouette, base.Stance, e.lean) },
		direction:  action.direction,
		look:       e.look,
	})
	if action.interrupted != nil && elapsed < action.handoffDur {
		u := ramp(elapsed, 0, action.handoffDur)
		return blendPoses(action.interrupted.at(base.Gaze), accent, u*u*(3-2*u))
	}
	return accent
}

// SetState transitions smoothly to a continuous agent state.
func (e *Engine) SetState(next StateID, now float64) {
	clip := resolveStateClip(next)
	if clip == e.active.clip {
		return
	}
	incoming := newLoopState(clip, now, e.idleOffset)
	prev := e.outgoingAt(now)
	playing := e.gestureAt(now)
	fade := e.fadeAt(now)
	if playing != nil || prev != nil || (fade != nil && fade.captured != nil) {
		if clip.morph > 0 {
			sil := e.shapes.at(now)
			vis := e.visibleAt(now, e.loopAt(now, prev), sil)
			incGaze := incoming.pose(now, e.appearanceAt(now, e.character)).Gaze
			e.departure = &departureState{
				snapshot:   &capturedPose{pose: vis, reference: incGaze},
				hasGesture: playing != nil || (prev != nil && prev.hasGesture),
			}
		} else {
			e.departure = nil
		}
		e.exprFade = nil
	} else {
		if clip.morph > 0 {
			e.active.protect(now, now)
			e.departure = &departureState{loop: e.active}
		} else {
			e.departure = nil
		}
	}
	e.gesture = nil
	e.active = incoming
}

// Play triggers a one-shot gesture over the active loop (ignored during sleep).
func (e *Engine) Play(action ActionID, now float64, dir ActionDirection) {
	if !e.active.clip.allowActions {
		return
	}
	clip := resolveActionClip(action)
	playing := e.gestureAt(now)
	if e.active.clip.id == string(StateSpeak) && clip.id == string(ActionNod) && playing != nil && playing.clip == clip {
		return
	}
	dur := clip.durationFor(e.character)
	if dur <= 0 {
		return
	}
	prev := e.outgoingAt(now)
	releasing := prev != nil && prev.snapshot != nil && prev.hasGesture
	handoff := clip.morph > 0 && (releasing || playing != nil)

	dirSign := 0.0
	if clip.direction == "" {
		dirSign = 1
	} else if dir == DirLeft {
		dirSign = -1
	} else if dir == DirRight {
		dirSign = 1
	}
	var interrupted *capturedPose
	handoffDur := 0.0
	if dirSign == 0 || handoff {
		sil := e.shapes.at(now)
		base := e.loopAt(now, prev)
		vis := e.visibleAt(now, base, sil)
		if dirSign == 0 {
			facingLeft := vis.Gaze.Yaw < 0
			turnLeft := facingLeft
			if clip.direction == "opposite" {
				turnLeft = !facingLeft
			}
			if turnLeft {
				dirSign = -1
			} else {
				dirSign = 1
			}
		}
		if releasing {
			base = e.loopAt(now, nil)
		}
		if handoff {
			rem := 0.0
			if releasing {
				rem = e.active.morphEnd - now
			}
			handoffDur = min(max(clip.morph, rem), dur*clip.handoffLimit)
			interrupted = &capturedPose{pose: vis, reference: base.Gaze}
		}
	}
	if releasing {
		e.departure = nil
	}
	if prot := clip.protectBlink; prot != nil {
		until := now + dur*prot.until + prot.tail
		e.active.protect(now, until)
		if prev != nil && prev.loop != nil {
			prev.loop.protect(now, until)
		}
	}
	e.gesture = &gestureRun{
		clip:        clip,
		startedAt:   now,
		duration:    dur,
		direction:   dirSign,
		character:   e.character,
		interrupted: interrupted,
		handoffDur:  handoffDur,
	}
}

// SetFace smoothly switches the resting expression and view.
func (e *Engine) SetFace(expr ExpressionID, view ViewID, now float64) {
	if view == "" {
		view = e.view
	}
	next := ResolveExpression(expr, view)
	e.view = view
	if !sameFaceExpression(e.character, next) {
		if e.fadeAt(now) == nil {
			e.exprFade = &expressionFade{start: now, fromFace: e.character}
		} else {
			prev := e.outgoingAt(now)
			vis := e.loopAt(now, prev)
			ref := e.stateAt(now, next, prev).Gaze
			e.exprFade = &expressionFade{
				start:    now,
				captured: &capturedPose{pose: vis, reference: ref},
			}
		}
	}
	if e.character.Gaze != next.Gaze {
		e.gaze.redirect(next.Gaze, now, false)
	}
	e.character = next
}

// SetLook updates the target look bias and blink/wander weights.
func (e *Engine) SetLook(look Look) {
	e.look = look
}

// Sample evaluates the animated body transform and projected eyes at nowSec.
func (e *Engine) Sample(nowSec, cssSize float64) Frame {
	sil := e.shapes.at(nowSec)
	base := e.loopAt(nowSec, e.outgoingAt(nowSec))
	pose := e.visibleAt(nowSec, base, sil)
	tf := bodyMotion(sil, pose.Stance, e.lean)
	face := pose.Face
	if cssSize > 0 {
		face = opticalFace(face, cssSize*math.Sqrt(tf.ScaleX*tf.ScaleY))
	}
	return Frame{
		Transform: tf,
		Shape:     sil,
		Radii:     sil.Radii,
		Eyes:      fitEyes(face, sil),
	}
}

// PosterTime returns the canonical static pose timestamp for state.
func PosterTime(state StateID) float64 {
	c := resolveStateClip(state)
	return c.poster * c.duration
}
