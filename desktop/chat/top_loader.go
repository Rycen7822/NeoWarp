package chat

import (
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
)

const (
	TopPrefetchThresholdPX  float32 = 600
	DefaultHistoryPageItems         = 160
	// MaxHistoryPageItems honors MyGo virtual.go's near=1000 anchor ceiling.
	MaxHistoryPageItems           = 200
	MaxAutoBackfillPages          = 4
	BottomThresholdPX     float32 = 48
	FollowRearmPX         float32 = 4
	TopLoaderDelay                = 200 * time.Millisecond
	prependGateReleaseDur         = 24 * time.Millisecond
)

func ClampHistoryPageLimit(limit int) int {
	if limit <= 0 {
		return DefaultHistoryPageItems
	}
	return min(limit, MaxHistoryPageItems)
}

func ShouldShowJumpToLatest(atEnd bool, scrollY, maxY float32) bool {
	if atEnd || maxY <= 0 {
		return false
	}
	dist := maxY - scrollY
	return dist > BottomThresholdPX
}

// NextFollowingEnd updates follow-end state using FollowRearmPX and upward-scroll detachment.
func NextFollowingEnd(following bool, prevY, curY, maxY float32, programmatic bool) bool {
	if programmatic {
		return following
	}
	dist := maxY - curY
	if dist < 0 {
		dist = 0
	}
	if following {
		if curY < prevY && dist > FollowRearmPX {
			return false
		}
		return true
	}
	if curY < prevY {
		return false
	}
	return dist <= FollowRearmPX
}

// TopLoader coordinates bounded, deduplicated upward history prefetching for ui.List.
type TopLoader struct {
	mu           sync.Mutex
	inFlight     bool
	backfillRuns int
	pageLimit    int
	onLoad       func(cursor string, limit int)
}

func NewTopLoader(pageLimit int, onLoad func(cursor string, limit int)) *TopLoader {
	return &TopLoader{
		pageLimit: ClampHistoryPageLimit(pageLimit),
		onLoad:    onLoad,
	}
}

func (l *TopLoader) MaybeTrigger(
	hasOlder bool,
	cursor string,
	scrollY float32,
	firstVisible int,
	sentinelInView bool,
) bool {
	if l == nil || !hasOlder || l.onLoad == nil {
		return false
	}
	nearTop := sentinelInView || scrollY <= TopPrefetchThresholdPX || firstVisible <= 2
	if !nearTop {
		l.ResetBackfill()
		return false
	}
	l.mu.Lock()
	if l.inFlight || l.backfillRuns >= MaxAutoBackfillPages {
		l.mu.Unlock()
		return false
	}
	l.inFlight = true
	l.backfillRuns++
	limit := l.pageLimit
	l.mu.Unlock()
	l.onLoad(cursor, limit)
	return true
}

// TriggerManual resets the auto-backfill cap and requests one history page if idle.
func (l *TopLoader) TriggerManual(hasOlder bool, cursor string) bool {
	if l == nil || !hasOlder || l.onLoad == nil {
		return false
	}
	l.mu.Lock()
	if l.inFlight {
		l.mu.Unlock()
		return false
	}
	l.inFlight = true
	l.backfillRuns = 0
	limit := l.pageLimit
	l.mu.Unlock()
	l.onLoad(cursor, limit)
	return true
}

func (l *TopLoader) BackfillExhausted() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.backfillRuns >= MaxAutoBackfillPages
}

func (l *TopLoader) Finish() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.inFlight = false
	l.mu.Unlock()
}

func (l *TopLoader) ResetBackfill() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.backfillRuns = 0
	l.mu.Unlock()
}

type topLoaderSnapshot struct {
	hasOlder      bool
	loading       bool
	deferAutoLoad bool
	cursor        string
	y             float32
	maxY          float32
	atEnd         bool
	rowCount      int
	visibleCount  int
	prependSeq    uint64
	releaseSeq    uint64
}

type topLoaderSignals struct {
	nearTop        *ui.Signal[bool]
	showLoading    *ui.Signal[bool]
	manualFallback *ui.Signal[bool]
	loadError      *ui.Signal[string]
}

func bindDelayedBoolSignal(src *ui.Signal[bool], delay time.Duration, dst *ui.Signal[bool]) {
	if src == nil || dst == nil {
		return
	}
	ctx := ui.Current()
	var cancel func()
	stop := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	}
	ui.OnCleanup(stop)
	ui.Watch(src.Get, func(active, _ bool) {
		stop()
		if !active {
			dst.Set(false)
			return
		}
		if ctx == nil {
			dst.Set(true)
			return
		}
		cancel = ctx.After(delay, func() {
			cancel = nil
			if src.Peek() {
				dst.Set(true)
			}
		})
	})
}

func bindTopLoaderEffect(
	state *SessionState,
	loader *TopLoader,
	list *ui.ListElement[*MessageRow, string],
	visibleCount func() int,
	sigs topLoaderSignals,
) func() {
	bindDelayedBoolSignal(state.LoadingOlder, TopLoaderDelay, sigs.showLoading)

	awaitingResult := false
	reqRows := 0
	reqCursor := ""
	var lastPrependSeq uint64
	if state.prependSeq != nil {
		lastPrependSeq = state.prependSeq.Peek()
	}
	awaitingPrependLayout := false
	var gateY, gateMaxY, gateContentH float32
	gateFirst := 0
	ctx := ui.Current()
	prependReleaseSeq := ui.NewSignal[uint64](0)
	var cancelPrependRelease func()
	stopPrependRelease := func() {
		if cancelPrependRelease != nil {
			cancelPrependRelease()
			cancelPrependRelease = nil
		}
	}
	ui.OnCleanup(stopPrependRelease)

	armPrependGate := func(seq uint64, y, maxY float32, first int) {
		lastPrependSeq = seq
		stopPrependRelease()
		if ctx == nil {
			awaitingPrependLayout = false
			return
		}
		awaitingPrependLayout = true
		gateY = y
		gateMaxY = maxY
		gateContentH = list.ContentHeight()
		gateFirst = first
		cancelPrependRelease = ctx.After(prependGateReleaseDur, func() {
			cancelPrependRelease = nil
			if !awaitingPrependLayout || lastPrependSeq != seq {
				return
			}
			awaitingPrependLayout = false
			prependReleaseSeq.Set(prependReleaseSeq.Peek() + 1)
		})
	}

	finishSyncCheck := func(y, maxY float32, first int) {
		if !state.LoadingOlder.Peek() {
			loader.Finish()
			awaitingResult = false
			curRows := len(state.Rows.Peek())
			curCursor := state.OlderCursor.Peek()
			if state.prependSeq != nil {
				if seq := state.prependSeq.Peek(); seq != lastPrependSeq {
					armPrependGate(seq, y, maxY, first)
				}
			}
			if state.HasOlderHistory.Peek() && curRows == reqRows && curCursor == reqCursor {
				if sigs.loadError != nil {
					sigs.loadError.Set("Couldn't load earlier messages.")
				}
			}
		}
	}

	ui.Watch(func() topLoaderSnapshot {
		var pSeq uint64
		if state.prependSeq != nil {
			pSeq = state.prependSeq.Get()
		}
		visCount := 0
		if visibleCount != nil {
			visCount = visibleCount()
		}
		deferAuto := state.DeferOlderAutoLoad != nil && state.DeferOlderAutoLoad.Get()
		return topLoaderSnapshot{
			hasOlder:      state.HasOlderHistory.Get(),
			loading:       state.LoadingOlder.Get(),
			deferAutoLoad: deferAuto,
			cursor:        state.OlderCursor.Get(),
			y:             state.Scroll.Y(),
			maxY:          state.Scroll.MaxY(),
			atEnd:         list.AtEnd(),
			rowCount:      len(state.Rows.Get()),
			visibleCount:  visCount,
			prependSeq:    pSeq,
			releaseSeq:    prependReleaseSeq.Get(),
		}
	}, func(snap, _ topLoaderSnapshot) {
		if !snap.loading {
			loader.Finish()
			if awaitingResult {
				awaitingResult = false
				if snap.hasOlder && snap.rowCount == reqRows && snap.cursor == reqCursor {
					if sigs.loadError != nil {
						sigs.loadError.Set("Couldn't load earlier messages.")
					}
				} else if sigs.loadError != nil && sigs.loadError.Peek() != "" {
					sigs.loadError.Set("")
				}
			}
		}
		first, last := list.Visible()
		if snap.prependSeq != lastPrependSeq {
			armPrependGate(snap.prependSeq, snap.y, snap.maxY, first)
			return
		}
		if awaitingPrependLayout {
			if !snap.hasOlder {
				awaitingPrependLayout = false
				stopPrependRelease()
			} else if snap.y == gateY && snap.maxY == gateMaxY &&
				list.ContentHeight() == gateContentH && first == gateFirst {
				return
			} else {
				awaitingPrependLayout = false
				stopPrependRelease()
			}
		}
		hasVisibleRange := last > first
		listLaidOut := hasVisibleRange || list.ContentHeight() > 0
		if !listLaidOut {
			if snap.visibleCount > 0 || !snap.atEnd || snap.y > TopPrefetchThresholdPX {
				return
			}
		}
		if hasVisibleRange && first > 2 && snap.maxY == 0 && snap.y == 0 {
			return
		}
		firstForCheck := first
		if !hasVisibleRange {
			firstForCheck = 3
		}
		nearTop := snap.y <= TopPrefetchThresholdPX || firstForCheck <= 2
		if sigs.nearTop != nil {
			sigs.nearTop.Set(nearTop)
		}
		if !snap.hasOlder || snap.loading {
			if !snap.hasOlder && sigs.manualFallback != nil {
				sigs.manualFallback.Set(false)
			}
			return
		}
		if !nearTop {
			loader.ResetBackfill()
			if sigs.manualFallback != nil {
				sigs.manualFallback.Set(false)
			}
			return
		}
		if snap.deferAutoLoad {
			if snap.maxY <= 0 || snap.atEnd {
				if sigs.manualFallback != nil {
					sigs.manualFallback.Set(true)
				}
				return
			}
			if state.DeferOlderAutoLoad != nil {
				state.DeferOlderAutoLoad.Set(false)
			}
		}
		if loader == nil || loader.onLoad == nil {
			return
		}
		if sigs.loadError != nil && sigs.loadError.Peek() != "" {
			return
		}
		if loader.BackfillExhausted() {
			if sigs.manualFallback != nil {
				sigs.manualFallback.Set(true)
			}
			return
		}
		reqRows = snap.rowCount
		reqCursor = snap.cursor
		awaitingResult = true
		state.LoadingOlder.Set(true)
		if !loader.MaybeTrigger(snap.hasOlder, snap.cursor, snap.y, firstForCheck, false) {
			awaitingResult = false
			state.LoadingOlder.Set(false)
			if sigs.manualFallback != nil {
				sigs.manualFallback.Set(loader.BackfillExhausted())
			}
			return
		}
		finishSyncCheck(snap.y, snap.maxY, first)
	})

	return func() {
		if loader == nil || loader.onLoad == nil {
			return
		}
		if state.DeferOlderAutoLoad != nil && state.DeferOlderAutoLoad.Peek() {
			state.DeferOlderAutoLoad.Set(false)
		}
		if !state.HasOlderHistory.Peek() || state.LoadingOlder.Peek() {
			return
		}
		awaitingPrependLayout = false
		stopPrependRelease()
		if sigs.loadError != nil {
			sigs.loadError.Set("")
		}
		if sigs.manualFallback != nil {
			sigs.manualFallback.Set(false)
		}
		reqRows = len(state.Rows.Peek())
		reqCursor = state.OlderCursor.Peek()
		awaitingResult = true
		state.LoadingOlder.Set(true)
		if !loader.TriggerManual(state.HasOlderHistory.Peek(), reqCursor) {
			awaitingResult = false
			state.LoadingOlder.Set(false)
			return
		}
		first, _ := list.Visible()
		finishSyncCheck(ui.Untrack(state.Scroll.Y), ui.Untrack(state.Scroll.MaxY), first)
	}
}
