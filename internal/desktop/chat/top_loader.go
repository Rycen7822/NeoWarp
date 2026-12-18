package chat

import (
	"sync"

	"github.com/egoist/mygo/ui"
)

const (
	// TopPrefetchThresholdPX starts prefetching older history within 600px of top.
	TopPrefetchThresholdPX float32 = 600
	// DefaultHistoryPageItems is the default backward history page size.
	DefaultHistoryPageItems = 40
	// MaxHistoryPageItems honors MyGo virtual.go's near=1000 anchor ceiling.
	MaxHistoryPageItems = 200
	// MaxAutoBackfillPages caps consecutive automatic backfills against loops.
	MaxAutoBackfillPages = 4
	// BottomThresholdPX is the detachment distance before showing Jump to latest.
	BottomThresholdPX float32 = 48
	// FollowRearmPX is the tolerance for rearming follow-end near bottom.
	FollowRearmPX float32 = 4
)

// ClampHistoryPageLimit enforces 1 <= limit <= MaxHistoryPageItems (200).
func ClampHistoryPageLimit(limit int) int {
	if limit <= 0 {
		return DefaultHistoryPageItems
	}
	if limit > MaxHistoryPageItems {
		return MaxHistoryPageItems
	}
	return limit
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
	inView   bool
	rowCount int
}

func bindTopLoaderEffect(
	state *SessionState,
	loader *TopLoader,
	list *ui.ListElement[*MessageRow, string],
	sentinel ui.Reader[bool],
	nearTopSig *ui.Signal[bool],
) {
	ui.Watch(func() topLoaderSnapshot {
		return topLoaderSnapshot{
			hasOlder: state.HasOlderHistory.Get(),
			loading:  state.LoadingOlder.Get(),
			cursor:   state.OlderCursor.Get(),
			y:        state.Scroll.Y(),
			maxY:     state.Scroll.MaxY(),
			atEnd:    list.AtEnd(),
			inView:   sentinel != nil && sentinel.Get(),
			rowCount: len(state.Rows.Get()),
		}
	}, func(snap, _ topLoaderSnapshot) {
		if !snap.loading {
			loader.Finish()
		}
		first, last := list.Visible()
		laidOut := last > first || list.ContentHeight() > 0 || snap.atEnd || snap.maxY > 0 || snap.y > 0
		if !laidOut {
			return
		}
		if first > 2 && snap.maxY == 0 && snap.y == 0 {
			return
		}
		nearTop := snap.inView || snap.y <= TopPrefetchThresholdPX || first <= 2
		if nearTopSig != nil {
			nearTopSig.Set(nearTop)
		}
		if !snap.hasOlder || snap.loading {
			return
		}
		if !nearTop {
			loader.ResetBackfill()
			return
		}
		state.LoadingOlder.Set(true)
		if !loader.MaybeTrigger(snap.hasOlder, snap.cursor, snap.y, first, snap.inView) {
			state.LoadingOlder.Set(false)
			return
		}
		if !state.LoadingOlder.Peek() {
			loader.Finish()
		}
	})
}
