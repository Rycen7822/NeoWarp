package adapters

import (
	"math"
	"time"
)

const (
	minSpeedWindowMs               = 100.0
	bytesPerEstimatedToken         = 4.0
	maxCalibratedTokensPerEstToken = 6.0
	maxSpeedBatchGap               = 2 * time.Second
)

type speedWindow struct {
	bytes      int
	timedBytes int
	durationMs float64
	lastAt     time.Time
	lastKind   string
	timedBatch bool
}

func (w *speedWindow) breakWindow() {
	w.lastAt = time.Time{}
	w.timedBatch = false
}

func (w *speedWindow) observe(now time.Time, kind string, n int) {
	if kind != "" && w.lastKind != "" && kind != w.lastKind {
		w.breakWindow()
	}
	w.lastKind = kind
	if !w.lastAt.IsZero() {
		gap := now.Sub(w.lastAt)
		if gap > 0 && gap <= maxSpeedBatchGap {
			w.durationMs += float64(gap) / float64(time.Millisecond)
			w.timedBatch = true
		} else if gap > maxSpeedBatchGap {
			w.timedBatch = false
		}
	}
	w.lastAt = now
	w.bytes += n
	if w.timedBatch {
		w.timedBytes += n
	}
}

func (w *speedWindow) estimate(outputTokens int64, live bool) (float64, string) {
	if w.durationMs < minSpeedWindowMs || w.timedBytes <= 0 || w.timedBytes*2 < w.bytes {
		return 0, ""
	}
	secs := w.durationMs / 1000.0
	if secs <= 0 {
		return 0, ""
	}
	if !live && outputTokens > 0 && w.bytes > 0 {
		estAllTokens := float64(w.bytes) / bytesPerEstimatedToken
		if float64(outputTokens) <= estAllTokens*maxCalibratedTokensPerEstToken {
			scaled := float64(outputTokens) * float64(w.timedBytes) / float64(w.bytes)
			tps := scaled / secs
			if !math.IsNaN(tps) && !math.IsInf(tps, 0) && tps > 0 {
				return tps, "calibrated"
			}
		}
	}
	estTokens := float64(w.timedBytes) / bytesPerEstimatedToken
	tps := estTokens / secs
	if math.IsNaN(tps) || math.IsInf(tps, 0) || tps <= 0 {
		return 0, ""
	}
	if live {
		return tps, "live"
	}
	return tps, "estimated"
}

type StreamSpeedTracker struct {
	step             speedWindow
	turn             speedWindow
	resetOnNextDelta bool
}

func (t *StreamSpeedTracker) Reset() {
	*t = StreamSpeedTracker{}
}

func (t *StreamSpeedTracker) BreakWindow() {
	t.step.breakWindow()
	t.turn.breakWindow()
}

func (t *StreamSpeedTracker) MarkStepBoundary() {
	t.step.breakWindow()
	t.turn.breakWindow()
	t.resetOnNextDelta = true
}

func (t *StreamSpeedTracker) ObserveDelta(now time.Time, kind, delta string) {
	n := len(delta)
	if n <= 0 {
		return
	}
	if t.resetOnNextDelta {
		t.step = speedWindow{}
		t.resetOnNextDelta = false
	}
	t.step.observe(now, kind, n)
	t.turn.observe(now, kind, n)
}

func (t *StreamSpeedTracker) Estimate(outputTokens int64, live bool) (float64, string) {
	return t.step.estimate(outputTokens, live)
}

func (t *StreamSpeedTracker) EstimateTurn(outputTokens int64, live bool) (float64, string) {
	return t.turn.estimate(outputTokens, live)
}
