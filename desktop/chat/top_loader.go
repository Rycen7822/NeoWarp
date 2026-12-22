package chat

import (
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
)

const (
	// TopPrefetchThresholdPX starts prefetching older history within 600px of top.
	TopPrefetchThresholdPX  float32 = 600
	DefaultHistoryPageItems         = 40
	// MaxHistoryPageItems honors MyGo virtual.go's near=1000 anchor ceiling.
	MaxHistoryPageItems = 200
	// MaxAutoBackfillPages caps consecutive automatic backfills against loops.
	MaxAutoBackfillPages = 4
	// BottomThresholdPX is the detachment distance before showing Jump to latest.
	BottomThresholdPX float32 = 48
	// FollowRearmPX is the tolerance for rearming follow-end near bottom.
	FollowRearmPX float32 = 4
	// TopLoaderDelay gates the loading indicator to prevent flashes on fast fetches.
	TopLoaderDelay = 200 * time.Millisecond
)

// ClampHistoryPageLimit enforces 1 <= limit <= MaxHistoryPageItems (200).
func ClampHistoryPageLimit(limit int) int {
	if limit <= 0 {
		return DefaultHistoryPageItems
	}
	return min(limit, MaxHistoryPageItems)
}

// ShouldShowJumpToLatest implements the 48px detachment threshold semantics.
func ShouldShowJumpToLatest(atEnd bool, scrollY, maxY float32) bool {
	if atEnd || maxY <= 0 {
		return false
	}
	dist := maxY - scrollY
	return dist > BottomThresholdPX
}

// NextFollowingEnd implements Orca's 4px follow-end rearm and upward-scroll
// detachment logic.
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

// TopLoader coordinates bounded upward history prefetching for ui.List.
type TopLoader struct {
	mu           sync.Mutex
	inFlight     bool
	backfillRuns int
	pageLimit    int
	onLoad       func(cursor string, limit int)
}

// NewTopLoader creates a top prefetch trigger capped at <=200 items per page.
func NewTopLoader(pageLimit int, onLoad func(cursor string, limit int)) *TopLoader {
	return &TopLoader{
		pageLimit: ClampHistoryPageLimit(pageLimit),
		onLoad:    onLoad,
	}
}

// MaybeTrigger checks scroll Y, visible first index, and sentinel visibility
// and triggers one deduplicated backward page fetch when near the top.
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

// TriggerManual resets the automatic backfill budget and fires one explicit
// backward history page request.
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

// BackfillExhausted reports whether automatic backfill reached its page cap.
func (l *TopLoader) BackfillExhausted() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.backfillRuns >= MaxAutoBackfillPages
}

// Finish clears the in-flight guard after a history page lands or fails.
func (l *TopLoader) Finish() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.inFlight = false
	l.mu.Unlock()
}

// ResetBackfill clears the automatic backfill counter after reader movement.
func (l *TopLoader) ResetBackfill() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.backfillRuns = 0
	l.mu.Unlock()
}

type topLoaderSnapshot struct {
	hasOlder bool
	loading  bool
	cursor   string
	y        float32
	maxY     float32
	atEnd    bool
	rowCount int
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
	sigs topLoaderSignals,
) func() {
	bindDelayedBoolSignal(state.LoadingOlder, TopLoaderDelay, sigs.showLoading)

	awaitingResult := false
	reqRows := 0
	reqCursor := ""

	finishSyncCheck := func() {
		if !state.LoadingOlder.Peek() {
			loader.Finish()
			awaitingResult = false
			curRows := len(state.Rows.Peek())
			curCursor := state.OlderCursor.Peek()
			if state.HasOlderHistory.Peek() && curRows == reqRows && curCursor == reqCursor {
				if sigs.loadError != nil {
					sigs.loadError.Set("Couldn't load earlier messages.")
				}
			}
		}
	}

	ui.Watch(func() topLoaderSnapshot {
		return topLoaderSnapshot{
			hasOlder: state.HasOlderHistory.Get(),
			loading:  state.LoadingOlder.Get(),
			cursor:   state.OlderCursor.Get(),
			y:        state.Scroll.Y(),
			maxY:     state.Scroll.MaxY(),
			atEnd:    list.AtEnd(),
			rowCount: len(state.Rows.Get()),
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
		laidOut := last > first || list.ContentHeight() > 0 || snap.atEnd || snap.maxY > 0 || snap.y > 0
		if !laidOut {
			return
		}
		if first > 2 && snap.maxY == 0 && snap.y == 0 {
			return
		}
		nearTop := snap.y <= TopPrefetchThresholdPX || first <= 2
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
		if !loader.MaybeTrigger(snap.hasOlder, snap.cursor, snap.y, first, false) {
			awaitingResult = false
			state.LoadingOlder.Set(false)
			if sigs.manualFallback != nil {
				sigs.manualFallback.Set(loader.BackfillExhausted())
			}
			return
		}
		finishSyncCheck()
	})

	return func() {
		if loader == nil || loader.onLoad == nil {
			return
		}
		if !state.HasOlderHistory.Peek() || state.LoadingOlder.Peek() {
			return
		}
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
		finishSyncCheck()
	}
}
