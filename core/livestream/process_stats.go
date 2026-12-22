package livestream

import (
	"context"
	"math"
	"slices"
	"strings"
	"time"
)

type rawProcessSample struct {
	pid           int
	ppid          int
	name          string
	cpuTime       time.Duration
	rssMB         float64
	privateMB     float64
	uptimeSeconds float64
}

type cpuPrevSample struct {
	cpuTime time.Duration
	at      time.Time
}

type procHistoryPoint struct {
	label  string
	cpuPct float64
	rssMB  float64
}

type processTracker struct {
	prevCPU map[int]cpuPrevSample
	history []procHistoryPoint
	lastPID int
	lastNam string
}

func newProcessTracker() *processTracker {
	return &processTracker{
		prevCPU: make(map[int]cpuPrevSample),
	}
}

func (p *processTracker) Sample(
	ctx context.Context,
	pid int,
	name string,
	includeChildren bool,
	now time.Time,
	maxPoints int,
) map[string]any {
	if maxPoints <= 0 {
		maxPoints = defaultSeriesMaxPoints
	}
	if maxPoints > hardCapSeriesMaxPoints {
		maxPoints = hardCapSeriesMaxPoints
	}

	target, children, found := collectProcessTree(ctx, pid, name, includeChildren, now)
	if !found {
		clear(p.prevCPU)
		reportPID := pid
		if reportPID <= 0 {
			reportPID = p.lastPID
		}
		reportName := name
		if reportName == "" {
			reportName = p.lastNam
		}
		return map[string]any{
			"status":         "exited",
			"pid":            float64(reportPID),
			"name":           reportName,
			"cpu_pct":        0.0,
			"rss_mb":         0.0,
			"private_mb":     0.0,
			"uptime_seconds": 0.0,
			"children":       []any{},
			"child_count":    0.0,
			"updated_at":     now.Format("15:04:05"),
			"history":        p.formatHistory(maxPoints),
		}
	}

	p.lastPID = target.pid
	p.lastNam = target.name

	seenPIDs := make(map[int]struct{}, len(children)+1)
	seenPIDs[target.pid] = struct{}{}

	totalCPU := p.deltaCPUPct(target.pid, target.cpuTime, now)
	totalRSS := target.rssMB
	totalPriv := target.privateMB

	childOut := make([]any, 0, len(children))
	for _, ch := range children {
		seenPIDs[ch.pid] = struct{}{}
		cCPU := p.deltaCPUPct(ch.pid, ch.cpuTime, now)
		totalCPU += cCPU
		totalRSS += ch.rssMB
		totalPriv += ch.privateMB
		childOut = append(childOut, map[string]any{
			"pid":        float64(ch.pid),
			"name":       ch.name,
			"cpu_pct":    roundDecimal(cCPU, 1),
			"rss_mb":     roundDecimal(ch.rssMB, 2),
			"private_mb": roundDecimal(ch.privateMB, 2),
		})
	}
	for oldPID := range p.prevCPU {
		if _, ok := seenPIDs[oldPID]; !ok {
			delete(p.prevCPU, oldPID)
		}
	}

	roundedCPU := roundDecimal(totalCPU, 1)
	roundedRSS := roundDecimal(totalRSS, 2)
	roundedPriv := roundDecimal(totalPriv, 2)
	uptime := roundDecimal(math.Max(0, target.uptimeSeconds), 1)

	p.appendHistory(procHistoryPoint{
		label:  now.Format("15:04:05"),
		cpuPct: roundedCPU,
		rssMB:  roundedRSS,
	})

	return map[string]any{
		"status":         "live",
		"pid":            float64(target.pid),
		"name":           target.name,
		"cpu_pct":        roundedCPU,
		"rss_mb":         roundedRSS,
		"private_mb":     roundedPriv,
		"uptime_seconds": uptime,
		"children":       childOut,
		"child_count":    float64(len(childOut)),
		"updated_at":     now.Format("15:04:05"),
		"history":        p.formatHistory(maxPoints),
	}
}

func (p *processTracker) deltaCPUPct(pid int, cpuTime time.Duration, now time.Time) float64 {
	prev, ok := p.prevCPU[pid]
	p.prevCPU[pid] = cpuPrevSample{cpuTime: cpuTime, at: now}
	if !ok {
		return 0
	}
	dt := now.Sub(prev.at)
	if dt <= 0 {
		return 0
	}
	dCPU := cpuTime - prev.cpuTime
	if dCPU <= 0 {
		return 0
	}
	return (float64(dCPU) / float64(dt)) * 100.0
}

func (p *processTracker) appendHistory(pt procHistoryPoint) {
	if len(p.history) >= hardCapSeriesMaxPoints {
		copy(p.history, p.history[1:])
		p.history[len(p.history)-1] = pt
		return
	}
	p.history = append(p.history, pt)
}

func (p *processTracker) formatHistory(maxPoints int) map[string]any {
	n := len(p.history)
	if n == 0 {
		return map[string]any{
			"labels":  []any{},
			"cpu_pct": []any{},
			"rss_mb":  []any{},
		}
	}
	start := 0
	if n > maxPoints {
		start = n - maxPoints
	}
	slice := p.history[start:]
	labels := make([]any, 0, len(slice))
	cpu := make([]any, 0, len(slice))
	rss := make([]any, 0, len(slice))
	for _, pt := range slice {
		labels = append(labels, pt.label)
		cpu = append(cpu, pt.cpuPct)
		rss = append(rss, pt.rssMB)
	}
	return map[string]any{
		"labels":  labels,
		"cpu_pct": cpu,
		"rss_mb":  rss,
	}
}

func selectProcessByName(all []rawProcessSample, query string) (int, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	qNoExe := strings.TrimSuffix(q, ".exe")
	if q == "" || qNoExe == "" {
		return 0, false
	}
	byPID := make(map[int]string, len(all))
	for _, s := range all {
		byPID[s.pid] = strings.ToLower(s.name)
	}

	bestScore := -1
	bestPID := 0
	for _, s := range all {
		cand := strings.ToLower(s.name)
		candNoExe := strings.TrimSuffix(cand, ".exe")
		score := -1
		switch {
		case cand == q || (qNoExe != "" && candNoExe == qNoExe):
			score = 100
		case strings.Contains(cand, q) || (qNoExe != "" && strings.Contains(candNoExe, qNoExe)):
			score = 50
		default:
			continue
		}
		parentName := byPID[s.ppid]
		if parentName != cand {
			score += 10
		}
		if score > bestScore || (score == bestScore && s.pid > bestPID) {
			bestScore = score
			bestPID = s.pid
		}
	}
	return bestPID, bestScore >= 0
}

func collectDescendantPIDs(rootPID int, ppidMap map[int][]int) []int {
	visited := map[int]bool{rootPID: true}
	queue := append([]int(nil), ppidMap[rootPID]...)
	var out []int
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur] {
			continue
		}
		visited[cur] = true
		out = append(out, cur)
		queue = append(queue, ppidMap[cur]...)
	}
	slices.Sort(out)
	return out
}
