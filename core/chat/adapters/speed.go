package adapters

import (
	"math"
	"time"
)

const (
	minSpeedWindowMs       = 100.0
	bytesPerEstimatedToken = 4.0
	maxSpeedBatchGap       = 2 * time.Second
)

type StreamSpeedTracker struct {
	bytes            int
	timedBytes       int
	durationMs       float64
	lastAt           time.Time
	lastKind         string
	timedBatch       bool
	resetOnNextDelta bool
}

func (t *StreamSpeedTracker) Reset() {
	*t = StreamSpeedTracker{}
}

func (t *StreamSpeedTracker) BreakWindow() {
	t.lastAt = time.Time{}
	t.timedBatch = false
}

func (t *StreamSpeedTracker) MarkStepBoundary() {
	t.BreakWindow()
	t.resetOnNextDelta = true
}

func (t *StreamSpeedTracker) ObserveDelta(now time.Time, kind, delta string) {
	n := len(delta)
	if n <= 0 {
		return
	}
	if t.resetOnNextDelta {
		*t = StreamSpeedTracker{}
	}
	if kind != "" && t.lastKind != "" && kind != t.lastKind {
		t.BreakWindow()
	}
	t.lastKind = kind
	if !t.lastAt.IsZero() {
		gap := now.Sub(t.lastAt)
		if gap > 0 && gap <= maxSpeedBatchGap {
			t.durationMs += float64(gap) / float64(time.Millisecond)
			t.timedBatch = true
		} else if gap > maxSpeedBatchGap {
			t.timedBatch = false
		}
	}
	t.lastAt = now
	t.bytes += n
	if t.timedBatch {
		t.timedBytes += n
	}
}

func (t *StreamSpeedTracker) Estimate(outputTokens int64, live bool) (float64, string) {
	if t.durationMs < minSpeedWindowMs || t.timedBytes <= 0 || t.timedBytes*2 < t.bytes {
		return 0, ""
	}
	secs := t.durationMs / 1000.0
	if secs <= 0 {
		return 0, ""
	}
	if !live && outputTokens > 0 && t.bytes > 0 {
		scaled := float64(outputTokens) * float64(t.timedBytes) / float64(t.bytes)
		tps := scaled / secs
		if !math.IsNaN(tps) && !math.IsInf(tps, 0) && tps > 0 {
			return tps, "calibrated"
		}
	}
	estTokens := float64(t.timedBytes) / bytesPerEstimatedToken
	tps := estTokens / secs
	if math.IsNaN(tps) || math.IsInf(tps, 0) || tps <= 0 {
		return 0, ""
	}
	if live {
		return tps, "live"
	}
	return tps, "estimated"
}
