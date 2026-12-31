package swarm

import (
	"image"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	swarmcore "github.com/Rycen7822/NeoWarp/core/chat/swarm"
	"github.com/Rycen7822/NeoWarp/desktop/chat/swarm/bloub"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	avatarActiveFPS        = float32(30)
	avatarIdleFPS          = float32(30)
	avatarActiveIntervalMS = int64(33)
	avatarIdleIntervalMS   = int64(33)
	avatarDrawOverscan     = float32(1.16)
	avatarRetiredOpacity   = 0.72
	maxCachedActors        = 64
	maxCachedSprites       = 96
	idleCachedActors       = 24
	idleCachedSprites      = 16
	idleChassisKeep        = 12
	staleAvatarTTLMS       = int64(90_000)
	idleAvatarTTLMS        = int64(15_000)
	staleSweepThreshold    = 32
)

func isMemberActive(m swarmcore.Member) bool {
	if m.Group == swarmcore.GroupActive {
		return true
	}
	return m.Group == swarmcore.GroupCoordinator && strings.EqualFold(m.WakeMode, "working")
}

func isMemberRetired(m swarmcore.Member) bool {
	return m.Killed || m.Group == swarmcore.GroupRetired ||
		strings.EqualFold(m.Phase, "KILLED") || strings.EqualFold(m.WakeMode, "stopped")
}

func containsAnyFold(s string, lowerSubs ...string) bool {
	for _, sub := range lowerSubs {
		if containsFold(s, sub) {
			return true
		}
	}
	return false
}

func memberAgentState(m swarmcore.Member) bloub.StateID {
	if isMemberRetired(m) {
		return bloub.StateSleep
	}
	act := strings.TrimSpace(m.CurrentAction)
	if isMemberActive(m) {
		switch {
		case containsAnyFold(act, "post", "spawn", "kill", "message", "speak", "reply"):
			return bloub.StateSpeak
		case m.InReview || containsAnyFold(act, "think", "search", "plan", "review", "audit", "read board"):
			return bloub.StateThink
		case containsFold(act, "wait"):
			return bloub.StateListen
		default:
			return bloub.StateWork
		}
	}
	if m.Group == swarmcore.GroupStandingBy && (m.WaitSince > 0 || strings.EqualFold(m.WakeMode, "waiting") || containsFold(act, "wait")) {
		return bloub.StateListen
	}
	if m.Group == swarmcore.GroupCoordinator && strings.EqualFold(m.WakeMode, "waiting") {
		return bloub.StateListen
	}
	return bloub.StateIdle
}

func resolveMemberOrDefault(snap swarmcore.Snapshot, name string, fallbackGroup swarmcore.MemberGroup) swarmcore.Member {
	if m, ok := findMember(snap, name); ok {
		return m
	}
	return swarmcore.Member{Name: name, Group: fallbackGroup}
}

func normalizeMemberKey(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "agent"
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'A' && c <= 'Z') || c >= 0x80 {
			return strings.ToLower(trimmed)
		}
	}
	return trimmed
}

func splitMix64(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func hashMemberName64(name string) uint64 {
	key := normalizeMemberKey(name)
	const (
		offset64 = uint64(14695981039346656037)
		prime64  = uint64(1099511628211)
	)
	h := offset64
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= prime64
	}
	return h
}

func memberIdentity(name string) (bloub.ShapeID, bloub.ColorID) {
	seed := hashMemberName64(name)
	h1 := splitMix64(seed ^ 0x517cc1b727220a95)
	h2 := splitMix64(h1 ^ 0x2545f4914f6cdd1d)
	return bloub.AllShapeIDs[int(h1%uint64(len(bloub.AllShapeIDs)))],
		bloub.AllColors[int(h2%uint64(len(bloub.AllColors)))].ID
}

type avatarIdentity struct {
	swarmKey string
	shape    bloub.ShapeID
	color    bloub.ColorID
}

const (
	numColorFamilies = 7
	numShapeFamilies = 5
)

var (
	avatarShapeIndex = func() map[bloub.ShapeID]int {
		m := make(map[bloub.ShapeID]int, len(bloub.AllShapeIDs))
		for i, id := range bloub.AllShapeIDs {
			m[id] = i
		}
		return m
	}()
	avatarColorIndex = func() map[bloub.ColorID]int {
		m := make(map[bloub.ColorID]int, len(bloub.AllColors))
		for i, c := range bloub.AllColors {
			m[c.ID] = i
		}
		return m
	}()
	avatarColorFamilyByIdx = func() []int {
		out := make([]int, len(bloub.AllColors))
		for i, c := range bloub.AllColors {
			out[i] = colorPerceptualFamily(c.ID)
		}
		return out
	}()
	avatarShapeFamilyByIdx = func() []int {
		out := make([]int, len(bloub.AllShapeIDs))
		for i, id := range bloub.AllShapeIDs {
			out[i] = shapePerceptualFamily(id)
		}
		return out
	}()
)

func colorPerceptualFamily(id bloub.ColorID) int {
	switch id {
	case bloub.ColorBlue:
		return 0
	case bloub.ColorTurquoise:
		return 1
	case bloub.ColorGreen:
		return 2
	case bloub.ColorPurple:
		return 3
	case bloub.ColorPink, bloub.ColorRed:
		return 4
	case bloub.ColorOrange, bloub.ColorAmber, bloub.ColorBrown:
		return 5
	default:
		return 6
	}
}

func shapePerceptualFamily(id bloub.ShapeID) int {
	switch id {
	case bloub.ShapeCircle, bloub.ShapeSquircle, bloub.ShapePebble, bloub.ShapeCapsule:
		return 0
	case bloub.ShapeDiamond, bloub.ShapeTriangle, bloub.ShapeHexagon, bloub.ShapePentagon:
		return 1
	case bloub.ShapeSpark, bloub.ShapeFlower:
		return 2
	case bloub.ShapeCloud, bloub.ShapeOctopus:
		return 3
	default:
		return 4
	}
}

type diversityTracker struct {
	pairCount     []int
	colorCount    []int
	colorFamCount [numColorFamilies]int
	shapeCount    []int
	shapeFamCount [numShapeFamilies]int
	prevColorFam  int
	prevShapeFam  int
}

func newDiversityTracker() diversityTracker {
	nShapes := len(bloub.AllShapeIDs)
	nColors := len(bloub.AllColors)
	return diversityTracker{
		pairCount:    make([]int, nShapes*nColors),
		colorCount:   make([]int, nColors),
		shapeCount:   make([]int, nShapes),
		prevColorFam: -1,
		prevShapeFam: -1,
	}
}

func (d diversityTracker) clone() diversityTracker {
	out := d
	out.pairCount = slices.Clone(d.pairCount)
	out.colorCount = slices.Clone(d.colorCount)
	out.shapeCount = slices.Clone(d.shapeCount)
	return out
}

func (d *diversityTracker) record(shape bloub.ShapeID, color bloub.ColorID) {
	si, okS := avatarShapeIndex[shape]
	ci, okC := avatarColorIndex[color]
	if !okS || !okC {
		return
	}
	nColors := len(bloub.AllColors)
	d.pairCount[si*nColors+ci]++
	d.colorCount[ci]++
	cf := avatarColorFamilyByIdx[ci]
	d.colorFamCount[cf]++
	d.shapeCount[si]++
	sf := avatarShapeFamilyByIdx[si]
	d.shapeFamCount[sf]++
	d.prevColorFam = cf
	d.prevShapeFam = sf
}

type diversityRank struct {
	pairCount     int
	colorCount    int
	shapeCount    int
	colorFamCount int
	shapeFamCount int
	adjacentPen   int
	tie           uint64
}

func diversityRankLess(a, b diversityRank) bool {
	if a.pairCount != b.pairCount {
		return a.pairCount < b.pairCount
	}
	if a.colorCount != b.colorCount {
		return a.colorCount < b.colorCount
	}
	if a.shapeCount != b.shapeCount {
		return a.shapeCount < b.shapeCount
	}
	if a.colorFamCount != b.colorFamCount {
		return a.colorFamCount < b.colorFamCount
	}
	if a.shapeFamCount != b.shapeFamCount {
		return a.shapeFamCount < b.shapeFamCount
	}
	if a.adjacentPen != b.adjacentPen {
		return a.adjacentPen < b.adjacentPen
	}
	return a.tie < b.tie
}

func pickDiverseIdentity(d *diversityTracker, batchSeed uint64, key string) (bloub.ShapeID, bloub.ColorID) {
	nShapes := len(bloub.AllShapeIDs)
	nColors := len(bloub.AllColors)
	memSeed := splitMix64(batchSeed ^ hashMemberName64(key) ^ 0x517cc1b727220a95)
	bestS, bestC := 0, 0
	hasBest := false
	var bestRank diversityRank
	for si := 0; si < nShapes; si++ {
		sf := avatarShapeFamilyByIdx[si]
		sAdj := 0
		if sf == d.prevShapeFam {
			sAdj = 1
		}
		for ci := 0; ci < nColors; ci++ {
			cf := avatarColorFamilyByIdx[ci]
			adj := sAdj
			if cf == d.prevColorFam {
				adj += 2
			}
			cand := diversityRank{
				pairCount:     d.pairCount[si*nColors+ci],
				colorCount:    d.colorCount[ci],
				shapeCount:    d.shapeCount[si],
				colorFamCount: d.colorFamCount[cf],
				shapeFamCount: d.shapeFamCount[sf],
				adjacentPen:   adj,
				tie:           splitMix64(memSeed ^ uint64(si)*0x9e3779b97f4a7c15 ^ uint64(ci)*0xbf58476d1ce4e5b9),
			}
			if !hasBest || diversityRankLess(cand, bestRank) {
				hasBest = true
				bestRank = cand
				bestS, bestC = si, ci
			}
		}
	}
	sh, col := bloub.AllShapeIDs[bestS], bloub.AllColors[bestC].ID
	d.record(sh, col)
	return sh, col
}

func swarmSeedKey(snap swarmcore.Snapshot) string {
	if id := strings.TrimSpace(snap.SwarmID); id != "" {
		return id
	}
	title := strings.TrimSpace(snap.Title)
	created := strings.TrimSpace(snap.CreatedAt)
	if title != "" || created != "" {
		return title + "|" + created
	}
	return "default"
}

type rosterAssignMember struct {
	key        string
	coord      bool
	spawnIndex int
}

func compareRosterAssignMember(a, b rosterAssignMember) int {
	if a.coord != b.coord {
		if a.coord {
			return -1
		}
		return 1
	}
	if a.spawnIndex != b.spawnIndex {
		if a.spawnIndex < b.spawnIndex {
			return -1
		}
		return 1
	}
	return strings.Compare(a.key, b.key)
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
	return newAvatarActorWithIdentity(name, shape, color, initialState, nowSec, nowMS)
}

func newAvatarActorWithIdentity(
	name string,
	shape bloub.ShapeID,
	color bloub.ColorID,
	initialState bloub.StateID,
	nowSec float64,
	nowMS int64,
) *avatarActor {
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

func pickOther[T comparable](items []T, cur T, nextRand func() uint64) T {
	next := cur
	for tries := 0; tries < 4 && next == cur; tries++ {
		next = items[int(nextRand()%uint64(len(items)))]
	}
	return next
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
			next := pickOther(bloub.WorkingExpressions, a.engine.Expression(), a.nextRand)
			a.engine.SetFace(next, a.engine.View(), nowSec)
			a.nextExprSec = nowSec + a.randFloat(3.0, 6.0)
		}
		if nowSec >= a.nextGazeSec {
			nextView := pickOther(bloub.AllViews, a.engine.View(), a.nextRand)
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
	bmp           *ui.Bitmap
	bufs          [2]*image.RGBA
	bufIdx        int
	rendered      bool
	lastRenderMS  int64
	lastState     bloub.StateID
	lastReduce    bool
	lastFrameSig  uint64
	lastTransform bloub.Transform
	lastTouchMS   int64
}

type avatarCache struct {
	mu            sync.Mutex
	actors        map[string]*avatarActor
	sprites       map[spriteKey]*spriteSlot
	identities    map[string]avatarIdentity
	lastSwarmKey  string
	lastRosterRev uint64
	lastRosterLen int
	ctxs          map[weak.Pointer[ui.Context]]struct{}
	activePanels  atomic.Int32
}

var swarmAvatars = &avatarCache{
	actors:     make(map[string]*avatarActor),
	sprites:    make(map[spriteKey]*spriteSlot),
	identities: make(map[string]avatarIdentity),
	ctxs:       make(map[weak.Pointer[ui.Context]]struct{}),
}

func (c *avatarCache) invalidateMemberLocked(key string) {
	delete(c.actors, key)
	for sk := range c.sprites {
		if sk.member == key {
			delete(c.sprites, sk)
		}
	}
}

func (c *avatarCache) resolveIdentityLocked(key string) (bloub.ShapeID, bloub.ColorID) {
	if id, ok := c.identities[key]; ok {
		return id.shape, id.color
	}
	return memberIdentity(key)
}

func (c *avatarCache) syncRosterIdentities(snap swarmcore.Snapshot) {
	if len(snap.Members) == 0 {
		return
	}
	swarmKey := swarmSeedKey(snap)

	c.mu.Lock()
	defer c.mu.Unlock()

	if swarmKey == c.lastSwarmKey && snap.Revision != 0 &&
		snap.Revision == c.lastRosterRev && len(snap.Members) == c.lastRosterLen {
		return
	}
	if c.identities == nil {
		c.identities = make(map[string]avatarIdentity, len(snap.Members))
	} else if swarmKey != c.lastSwarmKey && len(c.identities) > 128 {
		clear(c.identities)
	}

	seen := make(map[string]bool, len(snap.Members))
	live := make([]rosterAssignMember, 0, len(snap.Members))
	retired := make([]rosterAssignMember, 0, len(snap.Members))
	for _, m := range snap.Members {
		key := normalizeMemberKey(m.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		entry := rosterAssignMember{
			key:        key,
			coord:      m.Group == swarmcore.GroupCoordinator,
			spawnIndex: m.SpawnStepIndex,
		}
		if isMemberRetired(m) {
			retired = append(retired, entry)
		} else {
			live = append(live, entry)
		}
	}
	slices.SortFunc(live, compareRosterAssignMember)
	slices.SortFunc(retired, compareRosterAssignMember)

	batchSeed := hashMemberName64(swarmKey)
	liveTracker := newDiversityTracker()
	assignCohort := func(cohort []rosterAssignMember, tr *diversityTracker) {
		unassigned := make([]rosterAssignMember, 0, len(cohort))
		for _, m := range cohort {
			if prev, ok := c.identities[m.key]; ok && prev.swarmKey == swarmKey {
				tr.record(prev.shape, prev.color)
				continue
			}
			unassigned = append(unassigned, m)
		}
		for _, m := range unassigned {
			sh, col := pickDiverseIdentity(tr, batchSeed, m.key)
			c.identities[m.key] = avatarIdentity{swarmKey: swarmKey, shape: sh, color: col}
			if act := c.actors[m.key]; act != nil && (act.shape != sh || act.color != col) {
				c.invalidateMemberLocked(m.key)
			}
		}
	}

	assignCohort(live, &liveTracker)
	allTracker := liveTracker.clone()
	assignCohort(retired, &allTracker)

	c.lastSwarmKey = swarmKey
	c.lastRosterRev = snap.Revision
	c.lastRosterLen = len(snap.Members)
}

func cleanupSwarmAvatarsForContext(wp weak.Pointer[ui.Context]) {
	swarmAvatars.onContextGC(wp, time.Now().UnixMilli())
}

func (c *avatarCache) registerContext(ctx *ui.Context) {
	if ctx == nil {
		return
	}
	wp := weak.Make(ctx)
	c.mu.Lock()
	if c.ctxs == nil {
		c.ctxs = make(map[weak.Pointer[ui.Context]]struct{})
	}
	if _, ok := c.ctxs[wp]; !ok {
		c.ctxs[wp] = struct{}{}
		runtime.AddCleanup(ctx, cleanupSwarmAvatarsForContext, wp)
	}
	c.mu.Unlock()
}

func (c *avatarCache) onContextGC(wp weak.Pointer[ui.Context], nowMS int64) {
	c.mu.Lock()
	delete(c.ctxs, wp)
	for k := range c.ctxs {
		if k.Value() == nil {
			delete(c.ctxs, k)
		}
	}
	if len(c.ctxs) == 0 && c.activePanels.Load() <= 0 {
		clear(c.sprites)
		clear(c.actors)
		clear(c.identities)
		c.lastSwarmKey = ""
		c.lastRosterRev = 0
		c.lastRosterLen = 0
		c.mu.Unlock()
		bloub.ClearChassisCache()
		return
	}
	c.pruneStaleLocked(nowMS, idleAvatarTTLMS)
	c.mu.Unlock()
}

func (c *avatarCache) pruneStaleLocked(nowMS, ttlMS int64) {
	pruneStaleMap(c.sprites, nowMS, ttlMS, 0, func(v *spriteSlot) int64 { return v.lastTouchMS })
	pruneStaleMap(c.actors, nowMS, ttlMS, 0, func(v *avatarActor) int64 { return v.lastTouchMS })
}

func (c *avatarCache) pruneOnPanelUnmount(nowMS int64) {
	c.mu.Lock()
	c.pruneStaleLocked(nowMS, idleAvatarTTLMS)
	c.mu.Unlock()
}

func (c *avatarCache) trimIdle(nowMS int64) {
	c.mu.Lock()
	c.pruneStaleLocked(nowMS, idleAvatarTTLMS)
	for len(c.sprites) > idleCachedSprites {
		evictOldest(c.sprites, func(v *spriteSlot) int64 { return v.lastTouchMS })
	}
	for len(c.actors) > idleCachedActors {
		evictOldest(c.actors, func(v *avatarActor) int64 { return v.lastTouchMS })
	}
	for _, slot := range c.sprites {
		slot.bufs[0] = nil
		slot.bufs[1] = nil
	}
	c.mu.Unlock()
	bloub.TrimChassisCache(idleChassisKeep)
}

// TrimAvatarCaches trims stale avatar sprites, staging buffers, and chassis caches when idle.
func TrimAvatarCaches() {
	swarmAvatars.trimIdle(time.Now().UnixMilli())
}

type memberAvatarState struct {
	state   bloub.StateID
	working bool
	retired bool
}

func resolveAvatarState(m swarmcore.Member) memberAvatarState {
	st := memberAgentState(m)
	return memberAvatarState{
		state:   st,
		working: isMemberActive(m) && st != bloub.StateSleep,
		retired: isMemberRetired(m),
	}
}

func frameEyesSignature(eyes []bloub.RenderedEye, cssSize float32) uint64 {
	const (
		offset64 = uint64(14695981039346656037)
		prime64  = uint64(1099511628211)
	)
	mix := func(h, v uint64) uint64 {
		h ^= v
		return h * prime64
	}
	q := func(v float64) uint64 {
		return uint64(int64(math.Round(v * 2048.0)))
	}
	h := offset64
	h = mix(h, uint64(math.Round(float64(cssSize)*16.0)))
	h = mix(h, uint64(len(eyes)))
	for _, ey := range eyes {
		n := len(ey.Points)
		h = mix(h, uint64(n))
		step := max(1, n/8)
		for i := 0; i < n; i += step {
			pt := ey.Points[i]
			h = mix(h, q(pt.X))
			h = mix(h, q(pt.Y))
		}
	}
	return h
}

func avatarBodyMatrix(cx, cy, drawSize float32, tf bloub.Transform) (ui.Matrix, bool) {
	if tf.ScaleX <= 1e-6 || tf.ScaleY <= 1e-6 {
		return ui.Identity, false
	}
	if math.Abs(tf.X) < 1e-4 && math.Abs(tf.Y) < 1e-4 &&
		math.Abs(tf.ScaleX-1) < 1e-4 && math.Abs(tf.ScaleY-1) < 1e-4 &&
		math.Abs(tf.Roll) < 1e-4 {
		return ui.Identity, false
	}
	cosR := float32(math.Cos(tf.Roll))
	sinR := float32(math.Sin(tf.Roll))
	sx := float32(tf.ScaleX)
	sy := float32(tf.ScaleY)
	a := cosR * sx
	b := sinR * sx
	c := -sinR * sy
	d := cosR * sy
	unit := drawSize / float32(bloub.ViewExtent)
	tx := float32(tf.X) * unit
	ty := float32(tf.Y) * unit
	return ui.Matrix{
		A: a,
		B: b,
		C: c,
		D: d,
		X: cx - a*cx - c*cy + tx,
		Y: cy - b*cx - d*cy + ty,
	}, true
}

func pruneStaleMap[K comparable, V any](m map[K]V, nowMS, ttlMS int64, minLen int, touchMS func(V) int64) {
	if len(m) < minLen {
		return
	}
	cutoff := nowMS - ttlMS
	for k, v := range m {
		if touchMS(v) < cutoff {
			delete(m, k)
		}
	}
}

func (c *avatarCache) renderSprite(
	name string,
	av memberAvatarState,
	cssSize float32,
	pxSize int,
	dark bool,
	nowMS int64,
	reduceMotion bool,
) (*ui.Bitmap, float32) {
	bmp, _, fps := c.renderSpritePaused(name, av, cssSize, pxSize, dark, nowMS, reduceMotion, false)
	return bmp, fps
}

func (c *avatarCache) renderSpritePaused(
	name string,
	av memberAvatarState,
	cssSize float32,
	pxSize int,
	dark bool,
	nowMS int64,
	reduceMotion bool,
	paused bool,
) (*ui.Bitmap, bloub.Transform, float32) {
	key := normalizeMemberKey(name)
	nowSec := float64(nowMS) / 1000.0

	var fps float32
	var minIntervalMS int64
	if !paused && !reduceMotion && av.state != bloub.StateSleep {
		if av.working {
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
		pruneStaleMap(c.actors, nowMS, staleAvatarTTLMS, staleSweepThreshold, func(v *avatarActor) int64 { return v.lastTouchMS })
		if len(c.actors) >= maxCachedActors {
			evictOldest(c.actors, func(v *avatarActor) int64 { return v.lastTouchMS })
		}
		shape, color := c.resolveIdentityLocked(key)
		actor = newAvatarActorWithIdentity(key, shape, color, av.state, nowSec, nowMS)
		c.actors[key] = actor
	}
	actor.lastTouchMS = nowMS

	sk := spriteKey{member: key, pxSize: pxSize, dark: dark, retired: av.retired}
	slot := c.sprites[sk]
	if slot == nil {
		pruneStaleMap(c.sprites, nowMS, staleAvatarTTLMS, staleSweepThreshold, func(v *spriteSlot) int64 { return v.lastTouchMS })
		if len(c.sprites) >= maxCachedSprites {
			evictOldest(c.sprites, func(v *spriteSlot) int64 { return v.lastTouchMS })
		}
		slot = &spriteSlot{}
		c.sprites[sk] = slot
	}
	slot.lastTouchMS = nowMS

	if paused && slot.rendered && slot.lastState == av.state && slot.lastReduce == reduceMotion {
		return slot.bmp, slot.lastTransform, 0
	}

	due := !slot.rendered || slot.lastState != av.state || slot.lastReduce != reduceMotion ||
		(minIntervalMS > 0 && nowMS-slot.lastRenderMS >= minIntervalMS)
	if !due {
		return slot.bmp, slot.lastTransform, fps
	}

	actor.advance(nowSec, av.state, av.working, reduceMotion)
	sampleSec := nowSec
	if reduceMotion || av.state == bloub.StateSleep {
		sampleSec = bloub.PosterTime(av.state)
	}
	frame := actor.engine.Sample(sampleSec, float64(cssSize))
	slot.lastTransform = frame.Transform
	sig := frameEyesSignature(frame.Eyes, cssSize)
	if slot.rendered && slot.lastState == av.state && slot.lastReduce == reduceMotion && slot.lastFrameSig == sig {
		slot.lastRenderMS = nowMS
		return slot.bmp, slot.lastTransform, fps
	}

	slot.bufIdx = 1 - slot.bufIdx
	dst := slot.bufs[slot.bufIdx]
	if dst == nil || dst.Bounds().Dx() != pxSize || dst.Bounds().Dy() != pxSize {
		dst = image.NewRGBA(image.Rect(0, 0, pxSize, pxSize))
		slot.bufs[slot.bufIdx] = dst
	}
	opacity := 1.0
	if av.retired {
		opacity = avatarRetiredOpacity
	}
	localFrame := bloub.Frame{
		Transform: bloub.Transform{ScaleX: 1, ScaleY: 1},
		Shape:     frame.Shape,
		Eyes:      frame.Eyes,
	}
	bloub.RenderMatrix(dst, localFrame, bloub.RenderMatrixOptions{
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
	slot.lastState = av.state
	slot.lastReduce = reduceMotion
	slot.lastFrameSig = sig
	return slot.bmp, slot.lastTransform, fps
}

func evictOldest[K comparable, V any](m map[K]V, touchMS func(V) int64) {
	var oldKey K
	var oldMS int64 = math.MaxInt64
	found := false
	for k, v := range m {
		if ts := touchMS(v); !found || ts < oldMS {
			oldMS = ts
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
	px := max(16, min(128, int(math.Round(float64(drawSize*scale)))))
	return px + (px & 1)
}

func alwaysUnpaused() bool { return false }

func bindWindowMotionPause(el ui.Element) func() bool {
	c := ui.Current()
	if c == nil {
		return alwaysUnpaused
	}
	swarmAvatars.registerContext(c)
	active := c.WindowActive()
	hidden := c.WindowHidden()
	ui.Watch(func() bool {
		return hidden.Get() || !active.Get()
	}, func(_, _ bool) {
		el.Repaint()
	})
	return func() bool {
		return hidden.Peek() || !active.Peek()
	}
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
	paintAvatarResolved(p, cx, cy, size, pal, m.Name, resolveAvatarState(m), showBadge, false)
}

func paintAvatarResolved(
	p *ui.Painter,
	cx, cy, size float32,
	pal theme.DerivedPalette,
	name string,
	av memberAvatarState,
	showBadge bool,
	paused bool,
) {
	if size <= 0 || p == nil {
		return
	}
	drawSize := size * avatarDrawOverscan
	drawRect := ui.Rect{X: cx - drawSize/2, Y: cy - drawSize/2, W: drawSize, H: drawSize}
	vis := p.Visible()
	if vis.W <= 0 || vis.H <= 0 ||
		drawRect.X+drawRect.W <= vis.X || drawRect.X >= vis.X+vis.W ||
		drawRect.Y+drawRect.H <= vis.Y || drawRect.Y >= vis.Y+vis.H {
		return
	}
	pxSize := quantizeAvatarPixels(drawSize, p.Scale())
	bmp, tf, fps := swarmAvatars.renderSpritePaused(
		name, av, drawSize, pxSize, !pal.Raw.IsLight, p.Now().UnixMilli(), p.ReduceMotion(), paused,
	)
	if bmp != nil {
		if m, ok := avatarBodyMatrix(cx, cy, drawSize, tf); ok {
			p.Transform(m, func() {
				p.Image(bmp, drawRect, ui.Contain)
			})
		} else {
			p.Image(bmp, drawRect, ui.Contain)
		}
	}
	if fps > 0 {
		p.AnimationFrameRate(fps)
	}
	if showBadge && size >= 20 && av.working {
		canvas := pal.UIChatCanvas().Solid()
		dotR := max(float32(3), size*0.13)
		dx := cx + size/2 - dotR*1.45
		dy := cy + size/2 - dotR*1.45
		p.Fill(ui.Rect{X: dx - 1.2, Y: dy - 1.2, W: dotR*2 + 2.4, H: dotR*2 + 2.4}, kit.Color(canvas), dotR+1.2)
		p.Fill(ui.Rect{X: dx, Y: dy, W: dotR * 2, H: dotR * 2}, kit.Color(pal.StatusGreen.Solid()), dotR)
	}
}

func renderMemberAvatarBox(t kit.Tokens, m swarmcore.Member, size float32, showBadge bool) {
	pal := t.Palette
	av := resolveAvatarState(m)
	box := ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true))
	isPaused := bindWindowMotionPause(box)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		paintAvatarResolved(p, r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H), pal, m.Name, av, showBadge, isPaused())
	})
}

func renderReactiveAvatarBox(t kit.Tokens, st *PanelState, name string, size float32, showBadge bool) {
	pal := t.Palette
	stateMemo := ui.NewMemo(func() memberAvatarState {
		return resolveAvatarState(resolveMemberOrDefault(st.Snapshot.Get(), name, ""))
	})
	box := ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true))
	isPaused := bindWindowMotionPause(box)
	ui.Watch(stateMemo.Get, func(_, _ memberAvatarState) { box.Repaint() })
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		paintAvatarResolved(p, r.X+r.W/2, r.Y+r.H/2, min(r.W, r.H), pal, name, stateMemo.Peek(), showBadge, isPaused())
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
	box := ui.Box().Style(
		s.Width(size),
		s.Height(size),
		s.Radius(8),
		s.Background(kit.ChatSurface(pal)),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(pal.Outline)),
		s.NoShrink(true),
	)
	isPaused := bindWindowMotionPause(box)
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		if len(picks) == 0 {
			return
		}
		paused := isPaused()
		half := (min(r.W, r.H) - 6) / 2
		for i, m := range picks {
			cx := r.X + 3 + half/2 + float32(i%2)*half
			cy := r.Y + 3 + half/2 + float32(i/2)*half
			paintAvatarResolved(p, cx, cy, half-1, pal, m.Name, resolveAvatarState(m), false, paused)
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
