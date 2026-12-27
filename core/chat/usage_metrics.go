package chat

import (
	"math"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
)

type usageTotals struct {
	input      int64
	cacheRead  int64
	cacheWrite int64
	output     int64
}

type sessionUsageLedger struct {
	seeded        bool
	base          usageTotals
	nativeLast    usageTotals
	hasNativeLast bool
	nativeOffset  usageTotals
	confirmed     map[string]usageTotals
	keyTurn       map[string]string
	anonSeq       uint64
	lastAnonKey   string
	lastAnonTurn  string
	lastAnon      usageTotals
	lastHit       float64
	lastHitTurn   string
	hasHit        bool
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
		native := usageTotals{
			input:      max(u.SessionInputTokens, 0),
			cacheRead:  max(u.SessionCacheReadTokens, 0),
			cacheWrite: max(u.SessionCacheWriteTokens, 0),
			output:     max(u.SessionOutputTokens, 0),
		}
		if !l.hasNativeLast {
			if usageTotalsRegressed(l.base, native) {
				l.nativeOffset = l.base
			}
			l.hasNativeLast = true
		} else if usageTotalsRegressed(l.nativeLast, native) {
			l.nativeOffset = addUsageTotals(l.nativeOffset, l.nativeLast)
		}
		l.nativeLast = native
		l.base = addUsageTotals(l.nativeOffset, native)
		clear(l.confirmed)
		clear(l.keyTurn)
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
		if l.keyTurn == nil {
			l.keyTurn = make(map[string]string)
		}
		turnKey := strings.TrimSpace(turnID)
		if turnKey == "" {
			turnKey = "_turn"
		}
		if u.TurnCumulative {
			for k, tk := range l.keyTurn {
				if tk == turnKey {
					delete(l.confirmed, k)
					delete(l.keyTurn, k)
				}
			}
			l.confirmed[turnKey] = rec
			l.keyTurn[turnKey] = turnKey
			l.lastAnonKey = turnKey
			l.lastAnonTurn = turnKey
			l.lastAnon = rec
		} else if key := strings.TrimSpace(u.UsageKey); key != "" {
			l.confirmed[key] = rec
			l.keyTurn[key] = turnKey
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
				l.keyTurn[l.lastAnonKey] = turnKey
			} else if rec != l.lastAnon || l.lastAnonTurn != turnKey {
				l.anonSeq++
				k := turnKey + "#" + itoaUint64(l.anonSeq)
				l.confirmed[k] = rec
				l.keyTurn[k] = turnKey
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

	if u.ResetContext {
		l.hasHit = false
		l.lastHit = 0
		l.lastHitTurn = ""
		u.HasCacheHitPct = false
		u.CacheHitPct = 0
		return
	}
	turnKey := strings.TrimSpace(turnID)
	if turnKey == "" {
		turnKey = "_turn"
	}
	if u.HasCacheHitPct && isValidPct(u.CacheHitPct) {
		l.lastHit = u.CacheHitPct
		l.lastHitTurn = turnKey
		l.hasHit = true
		return
	}
	if u.TurnCumulative && l.hasHit && l.lastHitTurn == turnKey {
		u.CacheHitPct = l.lastHit
		u.HasCacheHitPct = true
		return
	}
	if pct, ok := computeCacheHitPct(u.InputTokens, u.CacheReadTokens, u.CacheWriteTokens); ok {
		u.CacheHitPct = pct
		u.HasCacheHitPct = true
		l.lastHit = pct
		if !u.TurnCumulative {
			l.lastHitTurn = turnKey
		}
		l.hasHit = true
		return
	}
	if l.hasHit {
		u.CacheHitPct = l.lastHit
		u.HasCacheHitPct = true
	}
}

func usageTotalsRegressed(prev, cur usageTotals) bool {
	return cur.input < prev.input ||
		cur.cacheRead < prev.cacheRead ||
		cur.cacheWrite < prev.cacheWrite ||
		cur.output < prev.output
}

func addUsageTotals(a, b usageTotals) usageTotals {
	return usageTotals{
		input:      a.input + b.input,
		cacheRead:  a.cacheRead + b.cacheRead,
		cacheWrite: a.cacheWrite + b.cacheWrite,
		output:     a.output + b.output,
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
