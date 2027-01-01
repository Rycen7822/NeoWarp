package kit

import (
	"runtime"
	"sync"
	"time"
	"weak"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	CopyConfirmDuration = 1500 * time.Millisecond
	LoadingRevealDelay  = 150 * time.Millisecond
)

// NewCopyConfirm returns a transient copied-feedback signal and trigger that auto-resets after CopyConfirmDuration.
func NewCopyConfirm(c *ui.Context) (*ui.Signal[bool], func()) {
	copied := ui.NewSignal(false)
	var cancel func()
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
	trigger := func() {
		copied.Set(true)
		if cancel != nil {
			cancel()
		}
		if c != nil {
			cancel = c.After(CopyConfirmDuration, func() { copied.Set(false) })
		}
	}
	return copied, trigger
}

var (
	EaseOut    = ui.CubicBezier(0.23, 1, 0.32, 1)
	EaseInOut  = ui.CubicBezier(0.77, 0, 0.175, 1)
	EaseDrawer = ui.CubicBezier(0.32, 0.72, 0, 1)

	ListMoveAnimation = ui.Animation{Duration: 160 * time.Millisecond, Ease: EaseInOut}
)

var (
	PressTransition = &ui.Transition{
		Pose:      true,
		Colors:    true,
		Animation: ui.Animation{Duration: 130 * time.Millisecond, Ease: EaseOut},
	}
	HoverColorTransition = &ui.Transition{
		Colors:    true,
		Animation: ui.Animation{Duration: 120 * time.Millisecond, Ease: EaseOut},
	}
	HoverOpacityTransition = &ui.Transition{
		Opacity:   true,
		Animation: ui.Animation{Duration: 120 * time.Millisecond, Ease: EaseOut},
	}
	PopoverTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Flip:         true,
		Animation:    ui.Animation{Duration: 160 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 110 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	ModalBackdropTransition = &ui.Transition{
		Opacity:      true,
		Animation:    ui.Animation{Duration: 180 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 130 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	ModalPanelTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: 200 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 140 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	SheetTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: 260 * time.Millisecond, Ease: EaseDrawer},
		ExitDuration: 180 * time.Millisecond,
		ExitEase:     EaseDrawer,
	}
	CollapseTransition = &ui.Transition{
		Opacity:      true,
		Animation:    ui.Animation{Duration: 200 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 160 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	ChevronTransition = &ui.Transition{
		Pose:      true,
		Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: EaseInOut},
	}
	FloatTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: 180 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 130 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	ContentFadeTransition = &ui.Transition{
		Opacity:   true,
		Pose:      true,
		Animation: ui.Animation{Duration: 140 * time.Millisecond, Ease: EaseOut},
	}
	TooltipTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Flip:         true,
		Animation:    ui.Animation{Duration: 125 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 90 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	IconSwapTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: 150 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 100 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	MenuTransition = &ui.Transition{
		Opacity:      true,
		Pose:         true,
		Flip:         true,
		Animation:    ui.Animation{Duration: 120 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 80 * time.Millisecond,
		ExitEase:     EaseOut,
	}
	TrayFadeTransition = &ui.Transition{
		Opacity:      true,
		Animation:    ui.Animation{Duration: 150 * time.Millisecond, Ease: EaseOut},
		ExitDuration: 100 * time.Millisecond,
		ExitEase:     EaseOut,
	}
)

var (
	pressMotionAttr        = ui.Animate(PressTransition)
	hoverColorMotionAttr   = ui.Animate(HoverColorTransition)
	hoverOpacityMotionAttr = ui.Animate(HoverOpacityTransition)
	chevronMotionAttr      = ui.Animate(ChevronTransition)
	modalBackdropMotion    = s.Of(
		s.Enter(s.Opacity(0)),
		s.Exit(s.Opacity(0)),
		ui.Animate(ModalBackdropTransition),
	)
	modalPanelMotion = s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.96), s.Translate(0, 6)),
		s.Exit(s.Opacity(0), s.Scale(0.97), s.Translate(0, 4)),
		ui.Animate(ModalPanelTransition),
	)
	sheetMotion = s.Of(
		s.Enter(s.TranslatePercent(0, 100)),
		s.Exit(s.TranslatePercent(0, 100)),
		ui.Animate(SheetTransition),
	)
	collapseMotion = s.Of(
		s.Enter(s.Collapse(true), s.Opacity(0)),
		s.Exit(s.Collapse(true), s.Opacity(0)),
		ui.Animate(CollapseTransition),
	)
	contentFadeMotion = s.Of(
		s.Enter(s.Opacity(0), s.Translate(0, 4)),
		ui.Animate(ContentFadeTransition),
	)
	tooltipMotion = s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.97), s.Translate(0, 3)),
		s.Exit(s.Opacity(0), s.Scale(0.98), s.Translate(0, 2)),
		ui.Animate(TooltipTransition),
	)
	iconSwapMotion = s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.8), s.Blur(2)),
		s.Exit(s.Opacity(0), s.Scale(0.8), s.Blur(2)),
		ui.Animate(IconSwapTransition),
	)
	menuMotion = s.Of(
		s.Enter(s.Opacity(0), s.Translate(0, -4)),
		s.Exit(s.Opacity(0), s.Translate(0, -3)),
		ui.Animate(MenuTransition),
	)
	trayFadeMotion = s.Of(
		s.Enter(s.Opacity(0)),
		s.Exit(s.Opacity(0)),
		ui.Animate(TrayFadeTransition),
	)
)

func ButtonPressMotion() s.Attr { return pressMotionAttr }

func HoverColorMotion() s.Attr { return hoverColorMotionAttr }

func HoverOpacityMotion() s.Attr { return hoverOpacityMotionAttr }

func ChevronMotion() s.Attr { return chevronMotionAttr }

func ModalBackdropMotion() s.Attr { return modalBackdropMotion }

func ModalPanelMotion() s.Attr { return modalPanelMotion }

func SheetMotion() s.Attr { return sheetMotion }

// CollapseMotion animates clip-height and reflows parent layout each frame.
func CollapseMotion() s.Attr { return collapseMotion }

func ContentFadeMotion() s.Attr { return contentFadeMotion }

func TooltipMotion() s.Attr { return tooltipMotion }

func IconSwapMotion() s.Attr { return iconSwapMotion }

func TrayFadeMotion() s.Attr { return trayFadeMotion }

func MenuMotion(m *ui.Menu) *ui.Menu {
	if m != nil {
		m.Style(menuMotion)
	}
	return m
}

// FloatMotion returns enter/exit motion (positive dy rises from below; negative drops from above).
func FloatMotion(dy float32) s.Attr {
	exitDY := dy * 0.75
	return s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.97), s.Translate(0, dy)),
		s.Exit(s.Opacity(0), s.Scale(0.98), s.Translate(0, exitDY)),
		ui.Animate(FloatTransition),
	)
}

func PopoverMotion(side ui.Side, _ s.Alignment) s.Attr {
	var dx, dy float32
	switch side {
	case ui.SideTop:
		dy = 4
	case ui.SideLeft:
		dx = 4
	case ui.SideRight:
		dx = -4
	default:
		dy = -4
	}
	return s.Of(
		s.Enter(s.Opacity(0), s.Scale(0.96), s.Translate(dx, dy)),
		s.Exit(s.Opacity(0), s.Scale(0.97), s.Translate(dx*0.75, dy*0.75)),
		ui.Animate(PopoverTransition),
	)
}

type (
	projectsActiveMatch struct{}
	botsActiveMatch     struct{}
	matchedCacheKey     struct {
		key     any
		pose    bool
		instant bool
	}
	localAnimKey struct {
		ctx weak.Pointer[ui.Context]
		key any
	}
	localScalarAnim struct {
		from, to, shown float32
		start           time.Time
		turned          bool
		stamp           uint64
	}
	localRectAnim struct {
		selected        string
		hasRect         bool
		from, to, shown ui.Rect
		start           time.Time
		turned          bool
		stamp           uint64
	}
	matchedItemEntry struct {
		itemID string
		stamp  uint64
	}
	segmentedPillKey string
)

var (
	matchedSlideCache   = newBoundedCache[matchedCacheKey, s.Attr](matchedSlideMaxEntries, 32)
	localAnimMu         sync.Mutex
	localAnimStamp      uint64
	localAnimRegistered = map[weak.Pointer[ui.Context]]struct{}{}
	localScalarAnims    = map[localAnimKey]*localScalarAnim{}
	localRectAnims      = map[localAnimKey]*localRectAnim{}
	matchedItemState    = map[localAnimKey]*matchedItemEntry{}
)

const (
	localAnimMaxEntries    = 512
	matchedSlideMaxEntries = 256
)

func ProjectsActiveSlideFor(itemID string, byPointer bool) s.Attr {
	return MatchedSlideFor(projectsActiveMatch{}, itemID, byPointer)
}

func BotsActiveSlideFor(itemID string, byPointer bool) s.Attr {
	return MatchedSlideFor(botsActiveMatch{}, itemID, byPointer)
}

// MatchedSlideFor glides a matched indicator only when itemID changes within the
// current ui.Context and allowSlide is true; same-item remounts always snap.
func MatchedSlideFor(groupKey any, itemID string, allowSlide bool) s.Attr {
	changed := recordMatchItem(ui.Current(), groupKey, itemID)
	return cachedMatchedSlide(groupKey, true, !(allowSlide && changed))
}

func easeOutCubic(t float32) float32 {
	t = max(0, min(t, 1))
	inv := 1 - t
	return 1 - inv*inv*inv
}

func cleanupLocalAnimsForContext(wp weak.Pointer[ui.Context]) {
	localAnimMu.Lock()
	delete(localAnimRegistered, wp)
	for k := range localScalarAnims {
		if k.ctx == wp {
			delete(localScalarAnims, k)
		}
	}
	for k := range localRectAnims {
		if k.ctx == wp {
			delete(localRectAnims, k)
		}
	}
	for k := range matchedItemState {
		if k.ctx == wp {
			delete(matchedItemState, k)
		}
	}
	localAnimMu.Unlock()
}

func makeLocalAnimKeyLocked(ctx *ui.Context, key any) localAnimKey {
	if ctx == nil {
		return localAnimKey{key: key}
	}
	wp := weak.Make(ctx)
	if _, ok := localAnimRegistered[wp]; !ok {
		localAnimRegistered[wp] = struct{}{}
		runtime.AddCleanup(ctx, cleanupLocalAnimsForContext, wp)
	}
	return localAnimKey{ctx: wp, key: key}
}

func evictLocalAnimsLocked[V interface{ getStamp() uint64 }](m map[localAnimKey]V) {
	if len(m) < localAnimMaxEntries {
		return
	}
	var zeroWP weak.Pointer[ui.Context]
	for k := range m {
		if k.ctx != zeroWP {
			if c := k.ctx.Value(); c == nil || !isLiveContext(c) {
				delete(m, k)
				delete(localAnimRegistered, k.ctx)
			}
		}
	}
	for len(m) >= localAnimMaxEntries {
		var oldestKey localAnimKey
		var oldestStamp uint64
		first := true
		for k, v := range m {
			st := v.getStamp()
			if first || st < oldestStamp {
				oldestKey, oldestStamp, first = k, st, false
			}
		}
		delete(m, oldestKey)
	}
}

func (a *localScalarAnim) getStamp() uint64  { return a.stamp }
func (a *localRectAnim) getStamp() uint64    { return a.stamp }
func (a *matchedItemEntry) getStamp() uint64 { return a.stamp }

func recordMatchItem(ctx *ui.Context, groupKey any, itemID string) bool {
	if groupKey == nil {
		return false
	}
	localAnimMu.Lock()
	defer localAnimMu.Unlock()
	lk := makeLocalAnimKeyLocked(ctx, groupKey)
	localAnimStamp++
	if prev, ok := matchedItemState[lk]; ok {
		prev.stamp = localAnimStamp
		if prev.itemID == itemID {
			return false
		}
		prev.itemID = itemID
		return true
	}
	evictLocalAnimsLocked(matchedItemState)
	matchedItemState[lk] = &matchedItemEntry{
		itemID: itemID,
		stamp:  localAnimStamp,
	}
	return false
}

func prepareLocalScalarAnim(ctx *ui.Context, key any, target float32) {
	if key == nil {
		return
	}
	localAnimMu.Lock()
	defer localAnimMu.Unlock()
	lk := makeLocalAnimKeyLocked(ctx, key)
	localAnimStamp++
	if a, ok := localScalarAnims[lk]; ok {
		a.stamp = localAnimStamp
		if target != a.to {
			a.from, a.to, a.turned = a.shown, target, true
		}
		return
	}
	evictLocalAnimsLocked(localScalarAnims)
	localScalarAnims[lk] = &localScalarAnim{
		from:  target,
		to:    target,
		shown: target,
		stamp: localAnimStamp,
	}
}

func sampleLocalScalarAnim(pa *ui.Painter, ctx *ui.Context, key any, fallback float32, dur time.Duration) float32 {
	if key == nil {
		return fallback
	}
	var wp weak.Pointer[ui.Context]
	if ctx != nil {
		wp = weak.Make(ctx)
	}
	lk := localAnimKey{ctx: wp, key: key}
	localAnimMu.Lock()
	defer localAnimMu.Unlock()
	a, ok := localScalarAnims[lk]
	if !ok {
		return fallback
	}
	localAnimStamp++
	a.stamp = localAnimStamp
	if a.turned {
		a.turned, a.start = false, pa.Now()
	}
	el := pa.Now().Sub(a.start)
	if a.from == a.to || el >= dur || pa.ReduceMotion() {
		a.from, a.shown = a.to, a.to
		return a.to
	}
	f := easeOutCubic(float32(max(el, 0)) / float32(dur))
	a.shown = a.from + (a.to-a.from)*f
	pa.AnimationFrame()
	return a.shown
}

func sampleLocalRectAnim(
	pa *ui.Painter,
	ctx *ui.Context,
	key any,
	selected string,
	target ui.Rect,
	dur time.Duration,
) ui.Rect {
	if key == nil {
		return target
	}
	localAnimMu.Lock()
	defer localAnimMu.Unlock()
	lk := makeLocalAnimKeyLocked(ctx, key)
	localAnimStamp++
	a, ok := localRectAnims[lk]
	if !ok {
		evictLocalAnimsLocked(localRectAnims)
		localRectAnims[lk] = &localRectAnim{
			selected: selected,
			hasRect:  true,
			from:     target,
			to:       target,
			shown:    target,
			stamp:    localAnimStamp,
		}
		return target
	}
	a.stamp = localAnimStamp
	if !a.hasRect {
		a.selected, a.hasRect = selected, true
		a.from, a.to, a.shown = target, target, target
		return target
	}
	if a.selected != selected {
		a.selected = selected
		a.from, a.to, a.turned = a.shown, target, true
	} else if !a.turned && a.from == a.to {
		a.from, a.to, a.shown = target, target, target
		return target
	} else {
		a.to = target
	}
	if a.turned {
		a.turned, a.start = false, pa.Now()
	}
	el := pa.Now().Sub(a.start)
	if a.from == a.to || el >= dur || pa.ReduceMotion() {
		a.from, a.shown = a.to, a.to
		return a.to
	}
	f := easeOutCubic(float32(max(el, 0)) / float32(dur))
	a.shown = ui.Rect{
		X: a.from.X + (a.to.X-a.from.X)*f,
		Y: a.from.Y + (a.to.Y-a.from.Y)*f,
		W: a.from.W + (a.to.W-a.from.W)*f,
		H: a.from.H + (a.to.H-a.from.H)*f,
	}
	pa.AnimationFrame()
	return a.shown
}

// BindDelayedBool flips true after src stays continuously true for delay, resetting immediately on false.
func BindDelayedBool(src func() bool, delay time.Duration) *ui.Signal[bool] {
	out := ui.NewSignal(false)
	c := ui.Current()
	var cancel func()
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	}
	schedule := func(on bool) {
		stop()
		if !on {
			if out.Peek() {
				out.Set(false)
			}
			return
		}
		if c == nil || delay <= 0 {
			out.Set(true)
			return
		}
		cancel = c.After(delay, func() {
			cancel = nil
			if src() {
				out.Set(true)
			}
		})
	}
	schedule(ui.Untrack(src))
	ui.Watch(src, func(on, _ bool) { schedule(on) })
	ui.OnCleanup(stop)
	return out
}

func cachedMatchedSlide(key any, pose, instant bool) s.Attr {
	ck := matchedCacheKey{key: key, pose: pose, instant: instant}
	if cached, ok := matchedSlideCache.get(ck); ok {
		return cached
	}
	dur := 160 * time.Millisecond
	if instant {
		dur = -1
	}
	attr := ui.Animate(&ui.Transition{
		Colors:    true,
		Pose:      pose,
		Match:     key,
		Animation: ui.Animation{Duration: dur, Ease: EaseInOut},
	})
	return matchedSlideCache.put(ck, attr)
}
