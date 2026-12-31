package swarm

import (
	"hash/fnv"
	"image"
	"math"
	"strings"
	"sync"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/chat/swarm/bloub"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	avatarActiveFPS        = float32(24)
	avatarIdleFPS          = float32(14)
	avatarActiveIntervalMS = int64(40)
	avatarIdleIntervalMS   = int64(70)
	avatarDrawOverscan     = float32(1.16)
	avatarRetiredOpacity   = 0.72
	maxCachedActors        = 128
	maxCachedSprites       = 256
)

func isMemberActive(m swarmcore.Member) bool {
	if m.Group == swarmcore.GroupActive {
		return true
	}
	return m.Group == swarmcore.GroupCoordinator && strings.EqualFold(m.WakeMode, "working")
}

func memberAgentState(m swarmcore.Member) bloub.StateID {
	if m.Killed || m.Group == swarmcore.GroupRetired ||
		strings.EqualFold(m.Phase, "KILLED") || strings.EqualFold(m.WakeMode, "stopped") {
		return bloub.StateSleep
	}
	act := strings.ToLower(strings.TrimSpace(m.CurrentAction))
	if isMemberActive(m) {
		switch {
		case strings.Contains(act, "post") || strings.Contains(act, "spawn") ||
			strings.Contains(act, "kill") || strings.Contains(act, "message") ||
			strings.Contains(act, "speak") || strings.Contains(act, "reply"):
			return bloub.StateSpeak
		case m.InReview || strings.Contains(act, "think") || strings.Contains(act, "search") ||
			strings.Contains(act, "plan") || strings.Contains(act, "review") ||
			strings.Contains(act, "audit") || strings.Contains(act, "read board"):
			return bloub.StateThink
		case strings.Contains(act, "wait"):
			return bloub.StateListen
		default:
			return bloub.StateWork
		}
	}
	if m.Group == swarmcore.GroupStandingBy {
		if m.WaitSince > 0 || strings.EqualFold(m.WakeMode, "waiting") || strings.Contains(act, "wait") {
			return bloub.StateListen
		}
		return bloub.StateIdle
	}
	if m.Group == swarmcore.GroupCoordinator && strings.EqualFold(m.WakeMode, "waiting") {
		return bloub.StateListen
	}
	return bloub.StateIdle
}

func normalizeMemberKey(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return "agent"
	}
	return key
}

func splitMix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func hashMemberName64(name string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(normalizeMemberKey(name)))
	return h.Sum64()
}

func memberIdentity(name string) (bloub.ShapeID, bloub.ColorID) {
	seed := hashMemberName64(name)
	h1 := splitMix64(seed ^ 0x517cc1b727220a95)
	h2 := splitMix64(h1 ^ 0x2545f4914f6cdd1d)
	shape := bloub.AllShapeIDs[int(h1%uint64(len(bloub.AllShapeIDs)))]
	color := bloub.AllColors[int(h2%uint64(len(bloub.AllColors)))].ID
	return shape, color
}

type avatarActor struct {
	shape         bloub.ShapeID
	color         bloub.ColorID
	engine        *bloub.Engine
	rng           uint64
	wasWorking    bool
	nextExprSec   float64
	nextGazeSec   float64
	nextActionSec float64
	lastTouchMS   int64
}

func newAvatarActor(name string, initialState bloub.StateID, nowSec float64, nowMS int64) *avatarActor {
	shape, color := memberIdentity(name)
	seed := splitMix64(hashMemberName64(name) ^ 0x94d049bb133111eb)
	idleOffset := (float64(seed&0xffff)/65535.0)*1.2 - 0.6
	initExpr := bloub.ExprNatural
	if initialState == bloub.StateSleep {
		initExpr = bloub.ExprDrowsy
	}
	return &avatarActor{
		shape:       shape,
		color:       color,
		engine:      bloub.NewEngine(shape, initExpr, initialState, nowSec, idleOffset),
		rng:         seed,
		lastTouchMS: nowMS,
	}
}

func (a *avatarActor) nextRand() uint64 {
	a.rng = splitMix64(a.rng)
	return a.rng
}

func (a *avatarActor) randFloat(lo, hi float64) float64 {
	u := float64(a.nextRand()>>11) / float64(uint64(1)<<53)
	return lo + (hi-lo)*u
}

func (a *avatarActor) advance(nowSec float64, state bloub.StateID, working, reduceMotion bool) {
	a.engine.SetState(state, nowSec)
	if reduceMotion {
		a.wasWorking = false
		return
	}
	if working {
		if !a.wasWorking {
			a.wasWorking = true
			if a.engine.Expression() == bloub.ExprDrowsy {
				idx := int(a.nextRand() % uint64(len(bloub.WorkingExpressions)))
				a.engine.SetFace(bloub.WorkingExpressions[idx], bloub.ViewAuto, nowSec)
			}
			a.nextExprSec = nowSec + a.randFloat(1.4, 3.4)
			a.nextGazeSec = nowSec + a.randFloat(0.9, 2.4)
			a.nextActionSec = nowSec + a.randFloat(1.6, 3.8)
		}
		if nowSec >= a.nextExprSec {
			cur := a.engine.Expression()
			next := cur
			for tries := 0; tries < 4 && next == cur; tries++ {
				next = bloub.WorkingExpressions[int(a.nextRand()%uint64(len(bloub.WorkingExpressions)))]
			}
			a.engine.SetFace(next, a.engine.View(), nowSec)
			a.nextExprSec = nowSec + a.randFloat(3.0, 6.0)
		}
		if nowSec >= a.nextGazeSec {
			curView := a.engine.View()
			nextView := curView
			for tries := 0; tries < 4 && nextView == curView; tries++ {
				nextView = bloub.AllViews[int(a.nextRand()%uint64(len(bloub.AllViews)))]
			}
			a.engine.SetFace(a.engine.Expression(), nextView, nowSec)
			a.engine.SetLook(bloub.Look{
				Yaw:    a.randFloat(-24, 24),
				Pitch:  a.randFloat(-14, 18),
				Mix:    a.randFloat(0.45, 0.9),
				Wander: 1,
				Blink:  1,
			})
			a.nextGazeSec = nowSec + a.randFloat(1.8, 4.0)
		}
		if nowSec >= a.nextActionSec {
			act := bloub.AllActions[int(a.nextRand()%uint64(len(bloub.AllActions)))]
			dir := bloub.DirRight
			if a.nextRand()&1 == 0 {
				dir = bloub.DirLeft
			}
			a.engine.Play(act, nowSec, dir)
			a.nextActionSec = nowSec + a.randFloat(2.8, 5.6)
		}
		return
	}
	if a.wasWorking {
		a.wasWorking = false
		a.engine.SetLook(bloub.NaturalLook)
		restExpr := bloub.ExprNatural
		if state == bloub.StateSleep {
			restExpr = bloub.ExprDrowsy
		}
		a.engine.SetFace(restExpr, bloub.ViewAuto, nowSec)
	}
}

type spriteKey struct {
	member  string
	pxSize  int
	dark    bool
	retired bool
}

type spriteSlot struct {
	bmp          *ui.Bitmap
	bufs         [2]*image.RGBA
	bufIdx       int
	rendered     bool
	lastRenderMS int64
	lastState    bloub.StateID
	lastReduce   bool
	lastTouchMS  int64
}

type avatarCache struct {
	mu      sync.Mutex
	actors  map[string]*avatarActor
	sprites map[spriteKey]*spriteSlot
}

var swarmAvatars = &avatarCache{
	actors:  make(map[string]*avatarActor),
	sprites: make(map[spriteKey]*spriteSlot),
}

func (c *avatarCache) renderSprite(
	m swarmcore.Member,
	cssSize float32,
	pxSize int,
	dark bool,
	nowMS int64,
	reduceMotion bool,
) (*ui.Bitmap, float32) {
	key := normalizeMemberKey(m.Name)
	state := memberAgentState(m)
	working := isMemberActive(m) && state != bloub.StateSleep
	retired := m.Group == swarmcore.GroupRetired || m.Killed
	nowSec := float64(nowMS) / 1000.0

	var fps float32
	var minIntervalMS int64
	if !reduceMotion && state != bloub.StateSleep {
		if working {
			fps = avatarActiveFPS
			minIntervalMS = avatarActiveIntervalMS
		} else {
			fps = avatarIdleFPS
			minIntervalMS = avatarIdleIntervalMS
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	actor := c.actors[key]
	if actor == nil {
		if len(c.actors) >= maxCachedActors {
			evictOldestActorLocked(c.actors)
		}
		actor = newAvatarActor(key, state, nowSec, nowMS)
		c.actors[key] = actor
	}
	actor.lastTouchMS = nowMS

	sk := spriteKey{member: key, pxSize: pxSize, dark: dark, retired: retired}
	slot := c.sprites[sk]
	if slot == nil {
		if len(c.sprites) >= maxCachedSprites {
			evictOldestSpriteLocked(c.sprites)
		}
		slot = &spriteSlot{}
		c.sprites[sk] = slot
	}
	slot.lastTouchMS = nowMS

	stateChanged := !slot.rendered || slot.lastState != state || slot.lastReduce != reduceMotion
	due := !slot.rendered || stateChanged || (minIntervalMS > 0 && nowMS-slot.lastRenderMS >= minIntervalMS)
	if !due {
		return slot.bmp, fps
	}

	actor.advance(nowSec, state, working, reduceMotion)
	sampleSec := nowSec
	if reduceMotion || state == bloub.StateSleep {
		sampleSec = bloub.PosterTime(state)
	}
	frame := actor.engine.Sample(sampleSec, float64(cssSize))

	slot.bufIdx = 1 - slot.bufIdx
	dst := slot.bufs[slot.bufIdx]
	if dst == nil || dst.Bounds().Dx() != pxSize || dst.Bounds().Dy() != pxSize {
		dst = image.NewRGBA(image.Rect(0, 0, pxSize, pxSize))
		slot.bufs[slot.bufIdx] = dst
	}
	opacity := 1.0
	if retired {
		opacity = avatarRetiredOpacity
	}
	bloub.RenderMatrix(dst, frame, bloub.RenderMatrixOptions{
		ColorID: actor.color,
		Dark:    dark,
		CSSSize: float64(cssSize),
		Opacity: opacity,
	})
	if slot.bmp == nil {
		slot.bmp = ui.NewBitmap(dst)
	} else {
		slot.bmp.Update(dst)
	}
	slot.rendered = true
	slot.lastRenderMS = nowMS
	slot.lastState = state
	slot.lastReduce = reduceMotion
	return slot.bmp, fps
}

func evictOldestActorLocked(m map[string]*avatarActor) {
	var oldKey string
	var oldMS int64 = math.MaxInt64
	for k, v := range m {
		if v.lastTouchMS < oldMS {
			oldMS = v.lastTouchMS
			oldKey = k
		}
	}
	if oldKey != "" {
		delete(m, oldKey)
	}
}

func evictOldestSpriteLocked(m map[spriteKey]*spriteSlot) {
	var oldKey spriteKey
	var oldMS int64 = math.MaxInt64
	found := false
	for k, v := range m {
		if !found || v.lastTouchMS < oldMS {
			oldMS = v.lastTouchMS
			oldKey = k
			found = true
		}
	}
	if found {
		delete(m, oldKey)
	}
}

func quantizeAvatarPixels(drawSize, scale float32) int {
	if scale <= 0 {
		scale = 1
	}
	px := int(math.Round(float64(drawSize * scale)))
	if px < 16 {
		px = 16
	}
	if px > 128 {
		px = 128
	}
	if px%2 == 1 {
		px++
	}
	return px
}

// PaintAvatar draws a Bloub Matrix avatar for a swarm member at (cx, cy).
func PaintAvatar(
	p *ui.Painter,
	cx, cy, size float32,
	pal theme.DerivedPalette,
	name string,
	group swarmcore.MemberGroup,
	showBadge bool,
) {
	PaintMemberAvatar(p, cx, cy, size, pal, swarmcore.Member{Name: name, Group: group}, showBadge)
}

// PaintMemberAvatar draws a Bloub Matrix avatar driven by m's real subagent state.
func PaintMemberAvatar(
	p *ui.Painter,
	cx, cy, size float32,
	pal theme.DerivedPalette,
	m swarmcore.Member,
	showBadge bool,
) {
	if size <= 0 || p == nil {
		return
	}
	drawSize := size * avatarDrawOverscan
	pxSize := quantizeAvatarPixels(drawSize, p.Scale())
	bmp, fps := swarmAvatars.renderSprite(m, drawSize, pxSize, !pal.Raw.IsLight, p.Now().UnixMilli(), p.ReduceMotion())
	if bmp != nil {
		dst := ui.Rect{X: cx - drawSize/2, Y: cy - drawSize/2, W: drawSize, H: drawSize}
		p.Image(bmp, dst, ui.Contain)
	}
	if fps > 0 {
		p.AnimationFrameRate(fps)
	}
	if showBadge && size >= 20 && isMemberActive(m) {
		canvas := pal.UIChatCanvas().Solid()
		x0 := cx - size/2
		y0 := cy - size/2
		dotR := max(float32(3), size*0.13)
		dx := x0 + size - dotR*1.45
		dy := y0 + size - dotR*1.45
		p.Fill(ui.Rect{X: dx - 1.2, Y: dy - 1.2, W: dotR*2 + 2.4, H: dotR*2 + 2.4}, kit.Color(canvas), dotR+1.2)
		p.Fill(ui.Rect{X: dx, Y: dy, W: dotR * 2, H: dotR * 2}, kit.Color(pal.StatusGreen.Solid()), dotR)
	}
}

func renderMemberAvatarBox(t kit.Tokens, m swarmcore.Member, size float32, showBadge bool) {
	pal := t.Palette
	box := ui.Box().Style(
		s.Width(size),
		s.Height(size),
		s.NoShrink(true),
	)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		PaintMemberAvatar(p, r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H), pal, m, showBadge)
	})
}

type memberAvatarState struct {
	group         swarmcore.MemberGroup
	phase         string
	wakeMode      string
	killed        bool
	currentAction string
	inReview      bool
	waitSince     int
}

func (a memberAvatarState) toMember(name string) swarmcore.Member {
	return swarmcore.Member{
		Name:          name,
		Group:         a.group,
		Phase:         a.phase,
		WakeMode:      a.wakeMode,
		Killed:        a.killed,
		CurrentAction: a.currentAction,
		InReview:      a.inReview,
		WaitSince:     a.waitSince,
	}
}

func renderReactiveAvatarBox(
	t kit.Tokens,
	st *PanelState,
	name string,
	size float32,
	showBadge bool,
) {
	pal := t.Palette
	stateMemo := ui.NewMemo(func() memberAvatarState {
		snap := st.Snapshot.Get()
		if m, ok := findMember(snap, name); ok {
			return memberAvatarState{
				group:         m.Group,
				phase:         m.Phase,
				wakeMode:      m.WakeMode,
				killed:        m.Killed,
				currentAction: m.CurrentAction,
				inReview:      m.InReview,
				waitSince:     m.WaitSince,
			}
		}
		return memberAvatarState{}
	})
	box := ui.Box().Style(
		s.Width(size),
		s.Height(size),
		s.NoShrink(true),
	)
	ui.Watch(stateMemo.Get, func(_, _ memberAvatarState) {
		box.Repaint()
	})
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		av := stateMemo.Peek()
		PaintMemberAvatar(p, r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H), pal, av.toMember(name), showBadge)
	})
}

func renderAllTeamAvatarBox(t kit.Tokens, members []swarmcore.Member, size float32) {
	pal := t.Palette
	picks := make([]swarmcore.Member, 0, 4)
	for _, m := range members {
		if m.Group == swarmcore.GroupCoordinator || m.Internal {
			continue
		}
		picks = append(picks, m)
		if len(picks) == 4 {
			break
		}
	}
	box := ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true))
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(r, kit.ChatSurface(pal), 8)
		strokeRoundedRect(p, r, 8, 1, kit.Color(pal.Outline))
		if len(picks) == 0 {
			return
		}
		half := (min(r.W, r.H) - 6) / 2
		for i, m := range picks {
			col := i % 2
			row := i / 2
			cx := r.X + 3 + half/2 + float32(col)*half
			cy := r.Y + 3 + half/2 + float32(row)*half
			PaintMemberAvatar(p, cx, cy, half-1, pal, m, false)
		}
	})
}

func statusDotColor(pal theme.DerivedPalette, st swarmcore.Status) s.Color {
	switch st {
	case swarmcore.StatusLive:
		return kit.Color(pal.StatusGreen.Solid())
	case swarmcore.StatusDone:
		return kit.Color(pal.UIAccentFill().Solid())
	default:
		return kit.Color(pal.StatusWarning.Solid())
	}
}

func strokeRoundedRect(p *ui.Painter, r ui.Rect, radius, width float32, col s.Color) {
	var path ui.Path
	addRoundedRectPath(&path, r, radius)
	p.StrokePath(&path, width, col)
}

func addRoundedRectPath(path *ui.Path, r ui.Rect, radius float32) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	rad := min(radius, min(r.W, r.H)/2)
	if rad <= 0.1 {
		path.MoveTo(r.X, r.Y)
		path.LineTo(r.X+r.W, r.Y)
		path.LineTo(r.X+r.W, r.Y+r.H)
		path.LineTo(r.X, r.Y+r.H)
		path.Close()
		return
	}
	const k float32 = 0.5522847498
	c := rad * k
	x0, y0, x1, y1 := r.X, r.Y, r.X+r.W, r.Y+r.H
	path.MoveTo(x0+rad, y0)
	path.LineTo(x1-rad, y0)
	path.CubeTo(x1-rad+c, y0, x1, y0+rad-c, x1, y0+rad)
	path.LineTo(x1, y1-rad)
	path.CubeTo(x1, y1-rad+c, x1-rad+c, y1, x1-rad, y1)
	path.LineTo(x0+rad, y1)
	path.CubeTo(x0+rad-c, y1, x0, y1-rad+c, x0, y1-rad)
	path.LineTo(x0, y0+rad)
	path.CubeTo(x0, y0+rad-c, x0+rad-c, y0, x0+rad, y0)
	path.Close()
}
