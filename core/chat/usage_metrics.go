package chat

import (
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

const (
	minSpeedWindowMs       = 100.0
	charsPerEstimatedToken = 4.0
	maxSpeedBatchGap       = 2 * time.Second
)

type streamSpeedTracker struct {
	chars      int
	timedChars int
	durationMs float64
	lastAt     time.Time
	timedBatch bool
}

func (t *streamSpeedTracker) observeDelta(now time.Time, delta string) {
	n := utf8.RuneCountInString(delta)
	if n <= 0 {
		return
	}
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
	t.chars += n
	if t.timedBatch {
		t.timedChars += n
	}
}

func (t *streamSpeedTracker) breakWindow() {
	t.lastAt = time.Time{}
	t.timedBatch = false
}

func (t *streamSpeedTracker) estimate(outputTokens int64, live bool) (float64, string) {
	if t.durationMs < minSpeedWindowMs || t.timedChars <= 0 || t.timedChars*2 < t.chars {
		return 0, ""
	}
	secs := t.durationMs / 1000.0
	if secs <= 0 {
		return 0, ""
	}
	if !live && outputTokens > 0 && t.chars > 0 {
		scaled := float64(outputTokens) * float64(t.timedChars) / float64(t.chars)
		tps := scaled / secs
		if isFinitePositive(tps) {
			return tps, "calibrated"
		}
	}
	estTokens := float64(t.timedChars) / charsPerEstimatedToken
	tps := estTokens / secs
	if !isFinitePositive(tps) {
		return 0, ""
	}
	if live {
		return tps, "live"
	}
	return tps, "estimated"
}

type usageTotals struct {
	input      int64
	cacheRead  int64
	cacheWrite int64
	output     int64
}

type sessionUsageLedger struct {
	seeded       bool
	base         usageTotals
	confirmed    map[string]usageTotals
	anonSeq      uint64
	lastAnonKey  string
	lastAnonTurn string
	lastAnon     usageTotals
	lastHit      float64
	hasHit       bool
}

func (l *sessionUsageLedger) seedFromPersisted(prev adapters.TokenUsage) {
	if l.seeded {
		return
	}
	l.seeded = true
	in := prev.SessionInputTokens
	if in <= 0 {
		in = prev.InputTokens
	}
	cr := prev.SessionCacheReadTokens
	if cr <= 0 {
		cr = prev.CacheReadTokens
	}
	cw := prev.SessionCacheWriteTokens
	if cw <= 0 {
		cw = prev.CacheWriteTokens
	}
	out := prev.SessionOutputTokens
	if out <= 0 {
		out = prev.OutputTokens
	}
	l.base = usageTotals{
		input:      max(in, 0),
		cacheRead:  max(cr, 0),
		cacheWrite: max(cw, 0),
		output:     max(out, 0),
	}
	if prev.HasCacheHitPct && isValidPct(prev.CacheHitPct) {
		l.lastHit = prev.CacheHitPct
		l.hasHit = true
	}
}

func (l *sessionUsageLedger) apply(turnID string, u *adapters.TokenUsage) {
	if u == nil {
		return
	}
	l.seeded = true
	hasNativeSession := u.SessionInputTokens > 0 || u.SessionCacheReadTokens > 0 ||
		u.SessionCacheWriteTokens > 0 || u.SessionOutputTokens > 0
	if hasNativeSession {
		l.base = usageTotals{
			input:      max(u.SessionInputTokens, 0),
			cacheRead:  max(u.SessionCacheReadTokens, 0),
			cacheWrite: max(u.SessionCacheWriteTokens, 0),
			output:     max(u.SessionOutputTokens, 0),
		}
		clear(l.confirmed)
		l.lastAnonKey = ""
		l.lastAnonTurn = ""
		l.lastAnon = usageTotals{}
	} else if u.InputTokens > 0 || u.CacheReadTokens > 0 || u.CacheWriteTokens > 0 || u.OutputTokens > 0 {
		rec := usageTotals{
			input:      max(u.InputTokens, 0),
			cacheRead:  max(u.CacheReadTokens, 0),
			cacheWrite: max(u.CacheWriteTokens, 0),
			output:     max(u.OutputTokens, 0),
		}
		if l.confirmed == nil {
			l.confirmed = make(map[string]usageTotals)
		}
		turnKey := strings.TrimSpace(turnID)
		if turnKey == "" {
			turnKey = "_turn"
		}
		if key := strings.TrimSpace(u.UsageKey); key != "" {
			l.confirmed[key] = rec
			l.lastAnonKey = key
			l.lastAnonTurn = turnKey
			l.lastAnon = rec
		} else {
			sameInFlight := l.lastAnonKey != "" && l.lastAnonTurn == turnKey &&
				rec.input == l.lastAnon.input &&
				rec.cacheRead == l.lastAnon.cacheRead &&
				rec.cacheWrite == l.lastAnon.cacheWrite &&
				rec.output >= l.lastAnon.output
			if sameInFlight {
				l.confirmed[l.lastAnonKey] = rec
			} else if rec != l.lastAnon || l.lastAnonTurn != turnKey {
				l.anonSeq++
				k := turnKey + "#" + itoaUint64(l.anonSeq)
				l.confirmed[k] = rec
				l.lastAnonKey = k
				l.lastAnonTurn = turnKey
			}
			l.lastAnon = rec
		}
	}

	tot := l.base
	for _, rec := range l.confirmed {
		tot.input += rec.input
		tot.cacheRead += rec.cacheRead
		tot.cacheWrite += rec.cacheWrite
		tot.output += rec.output
	}
	u.SessionInputTokens = tot.input
	u.SessionCacheReadTokens = tot.cacheRead
	u.SessionCacheWriteTokens = tot.cacheWrite
	u.SessionOutputTokens = tot.output

	if u.HasCacheHitPct && isValidPct(u.CacheHitPct) {
		l.lastHit = u.CacheHitPct
		l.hasHit = true
		return
	}
	if pct, ok := computeCacheHitPct(u.InputTokens, u.CacheReadTokens, u.CacheWriteTokens); ok {
		u.CacheHitPct = pct
		u.HasCacheHitPct = true
		l.lastHit = pct
		l.hasHit = true
		return
	}
	if l.hasHit {
		u.CacheHitPct = l.lastHit
		u.HasCacheHitPct = true
		return
	}
	if pct, ok := computeCacheHitPct(tot.input, tot.cacheRead, tot.cacheWrite); ok {
		u.CacheHitPct = pct
		u.HasCacheHitPct = true
		l.lastHit = pct
		l.hasHit = true
	}
}

func itoaUint64(n uint64) string {
	var buf [20]byte
	i := len(buf)
	for {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			return string(buf[i:])
		}
	}
}

func computeCacheHitPct(input, cacheRead, cacheWrite int64) (float64, bool) {
	denom := input + cacheRead + cacheWrite
	if denom <= 0 {
		return 0, false
	}
	pct := float64(cacheRead) * 100.0 / float64(denom)
	if !isValidPct(pct) {
		return 0, false
	}
	return pct, true
}

func isFinitePositive(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
}

func isValidPct(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 100
}
