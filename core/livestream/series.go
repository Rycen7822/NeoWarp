package livestream

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultSeriesMaxPoints = 240
	hardCapSeriesMaxPoints = 1000
	seriesRingCapacity     = 4096
	maxAlertsRetained      = 50
	maxTailCapacity        = 100
	maxRetainedLineBytes   = 4096
)

var autoXFields = []string{"step", "epoch", "iter", "iteration", "batch", "time", "timestamp", "t", "x"}

type dataPoint struct {
	seq    int
	ts     time.Time
	values map[string]any
	nums   map[string]float64
}

type fieldStat struct {
	min      float64
	max      float64
	mean     float64
	count    int
	prevVal  float64
	lastVal  float64
	lastTime time.Time
}

type alertEntry struct {
	line int
	text string
}

type seriesBuffer struct {
	ring          []dataPoint
	head          int
	size          int
	matchedPoints int
	linesSeen     int
	bytesRead     int64
	latest        map[string]any
	stats         map[string]*fieldStat
	numericCols   map[string]struct{}
	alerts        []alertEntry
	alertCount    int
	lastAlertText string
	tail          []string
	xField        string
	fieldsFilter  map[string]struct{}
	progCurrent   string
	progTotalKey  string
	progTotalNum  float64
	hasProgTotal  bool
}

func newSeriesBuffer(xField string, fields []string, progCurrent string, progTotal any) *seriesBuffer {
	sb := &seriesBuffer{
		ring:        make([]dataPoint, seriesRingCapacity),
		latest:      make(map[string]any),
		stats:       make(map[string]*fieldStat),
		numericCols: make(map[string]struct{}),
		xField:      strings.TrimSpace(xField),
		progCurrent: strings.TrimSpace(progCurrent),
	}
	if len(fields) > 0 {
		sb.fieldsFilter = make(map[string]struct{}, len(fields))
		for _, f := range fields {
			if name := strings.TrimSpace(f); name != "" {
				sb.fieldsFilter[name] = struct{}{}
			}
		}
	}
	switch pt := progTotal.(type) {
	case string:
		trimmed := strings.TrimSpace(pt)
		if trimmed != "" {
			if f, ok := parseFiniteFloat(trimmed); ok {
				sb.progTotalNum = f
				sb.hasProgTotal = true
			} else {
				sb.progTotalKey = trimmed
			}
		}
	default:
		if f, ok := asFiniteFloat(progTotal); ok {
			sb.progTotalNum = f
			sb.hasProgTotal = true
		}
	}
	return sb
}

func (s *seriesBuffer) Reset() {
	clear(s.ring)
	s.head = 0
	s.size = 0
	s.matchedPoints = 0
	s.linesSeen = 0
	s.bytesRead = 0
	clear(s.latest)
	clear(s.stats)
	clear(s.numericCols)
	clear(s.alerts)
	s.alerts = s.alerts[:0]
	s.alertCount = 0
	s.lastAlertText = ""
	clear(s.tail)
	s.tail = s.tail[:0]
}

func (s *seriesBuffer) AddAlert(lineNum int, text string) {
	text = capLineBytes(text, maxRetainedLineBytes)
	if text == "" || text == s.lastAlertText {
		return
	}
	s.lastAlertText = text
	s.alertCount++
	if len(s.alerts) >= maxAlertsRetained {
		copy(s.alerts, s.alerts[1:])
		s.alerts[len(s.alerts)-1] = alertEntry{line: lineNum, text: text}
		return
	}
	s.alerts = append(s.alerts, alertEntry{line: lineNum, text: text})
}

func (s *seriesBuffer) AppendTail(lines []string) {
	if len(lines) == 0 {
		return
	}
	for _, line := range lines {
		line = capLineBytes(line, maxRetainedLineBytes)
		if len(s.tail) >= maxTailCapacity {
			copy(s.tail, s.tail[1:])
			s.tail[len(s.tail)-1] = line
		} else {
			s.tail = append(s.tail, line)
		}
	}
}

func capLineBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func (s *seriesBuffer) AddPoint(values map[string]any, ts time.Time) {
	s.matchedPoints++
	nums := make(map[string]float64, len(values))
	for k, v := range values {
		s.latest[k] = v
		if f, ok := asFiniteFloat(v); ok {
			nums[k] = f
			if s.keepInSeries(k) {
				s.numericCols[k] = struct{}{}
				s.updateStat(k, f, ts)
			}
		}
	}
	pt := dataPoint{
		seq:    s.matchedPoints,
		ts:     ts,
		values: values,
		nums:   nums,
	}
	idx := (s.head + s.size) % len(s.ring)
	if s.size < len(s.ring) {
		s.ring[idx] = pt
		s.size++
	} else {
		s.ring[s.head] = pt
		s.head = (s.head + 1) % len(s.ring)
	}
}

func (s *seriesBuffer) keepInSeries(key string) bool {
	if len(s.fieldsFilter) == 0 {
		return true
	}
	_, ok := s.fieldsFilter[key]
	return ok
}

func (s *seriesBuffer) updateStat(key string, val float64, ts time.Time) {
	st, ok := s.stats[key]
	if !ok {
		s.stats[key] = &fieldStat{
			min:      val,
			max:      val,
			mean:     val,
			count:    1,
			prevVal:  val,
			lastVal:  val,
			lastTime: ts,
		}
		return
	}
	if val < st.min {
		st.min = val
	}
	if val > st.max {
		st.max = val
	}
	st.count++
	if deltaMean := val - st.mean; !math.IsInf(deltaMean, 0) {
		st.mean += deltaMean / float64(st.count)
	} else {
		st.mean = st.mean*(float64(st.count-1)/float64(st.count)) + val/float64(st.count)
	}
	st.prevVal = st.lastVal
	st.lastVal = val
	st.lastTime = ts
}

func (s *seriesBuffer) pointAt(i int) dataPoint {
	return s.ring[(s.head+i)%len(s.ring)]
}

func (s *seriesBuffer) ratePerSec(field string) float64 {
	if s.size < 2 {
		return 0
	}
	var lastVal float64
	var lastTS time.Time
	foundLast := false
	for i := s.size - 1; i >= 0; i-- {
		pt := s.pointAt(i)
		if v, ok := pt.nums[field]; ok {
			if !foundLast {
				lastVal = v
				lastTS = pt.ts
				foundLast = true
				continue
			}
			dt := lastTS.Sub(pt.ts).Seconds()
			if dt > 0 {
				return roundDecimal((lastVal-v)/dt, 4)
			}
		}
	}
	return 0
}

func (s *seriesBuffer) downsampleIndices(maxPoints int) []int {
	n := s.size
	if n == 0 {
		return nil
	}
	if maxPoints <= 0 {
		maxPoints = defaultSeriesMaxPoints
	}
	if maxPoints > hardCapSeriesMaxPoints {
		maxPoints = hardCapSeriesMaxPoints
	}
	if n <= maxPoints {
		idx := make([]int, n)
		for i := range n {
			idx[i] = i
		}
		return idx
	}
	if maxPoints == 1 {
		return []int{n - 1}
	}
	idx := make([]int, maxPoints)
	scale := float64(n-1) / float64(maxPoints-1)
	for i := range maxPoints {
		idx[i] = int(math.Round(float64(i) * scale))
	}
	idx[0] = 0
	idx[maxPoints-1] = n - 1
	return idx
}

func (s *seriesBuffer) formatLabel(pt dataPoint) string {
	if s.xField != "" {
		if v, ok := pt.values[s.xField]; ok {
			return formatScalarLabel(v)
		}
		return strconv.Itoa(pt.seq)
	}
	for _, candidate := range autoXFields {
		if v, ok := pt.values[candidate]; ok {
			return formatScalarLabel(v)
		}
	}
	return strconv.Itoa(pt.seq)
}

func (s *seriesBuffer) buildProgress() map[string]any {
	curKey := s.progCurrent
	totKey := s.progTotalKey
	hasTot := s.hasProgTotal
	totVal := s.progTotalNum

	if curKey == "" {
		for _, cand := range []string{"step", "current", "epoch", "iter"} {
			if _, ok := asFiniteFloat(s.latest[cand]); ok {
				curKey = cand
				break
			}
		}
	}
	if !hasTot && totKey == "" {
		for _, cand := range []string{"total", "total_steps", "max_steps", "epochs"} {
			if f, ok := asFiniteFloat(s.latest[cand]); ok && f > 0 {
				totKey = cand
				totVal = f
				hasTot = true
				break
			}
		}
	} else if totKey != "" {
		if f, ok := asFiniteFloat(s.latest[totKey]); ok {
			totVal = f
			hasTot = true
		}
	}
	if curKey == "" || !hasTot || totVal <= 0 {
		return map[string]any{}
	}
	curVal, ok := asFiniteFloat(s.latest[curKey])
	if !ok {
		return map[string]any{}
	}
	pct := (curVal / totVal) * 100.0
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	rate := s.ratePerSec(curKey)
	eta := 0.0
	if rate > 0 && totVal > curVal {
		eta = roundDecimal((totVal-curVal)/rate, 1)
	}
	return map[string]any{
		"current":      curVal,
		"total":        totVal,
		"pct":          roundDecimal(pct, 2),
		"rate_per_sec": rate,
		"eta_seconds":  eta,
	}
}

func (s *seriesBuffer) Snapshot(
	status, sourceLabel string,
	now time.Time,
	maxPoints, tailLines int,
) map[string]any {
	indices := s.downsampleIndices(maxPoints)
	labels := make([]any, 0, len(indices))
	series := make([]any, 0, len(indices))

	colKeys := make([]string, 0, len(s.numericCols))
	for k := range s.numericCols {
		colKeys = append(colKeys, k)
	}
	slices.Sort(colKeys)

	columns := make(map[string]any, len(colKeys))
	colSlices := make(map[string][]any, len(colKeys))
	for _, k := range colKeys {
		colSlices[k] = make([]any, 0, len(indices))
	}

	for _, i := range indices {
		pt := s.pointAt(i)
		labels = append(labels, s.formatLabel(pt))
		row := make(map[string]any, len(pt.values))
		for k, v := range pt.values {
			if s.keepInSeries(k) || k == s.xField {
				row[k] = v
			}
		}
		series = append(series, row)
		for _, k := range colKeys {
			if f, ok := pt.nums[k]; ok {
				colSlices[k] = append(colSlices[k], f)
			} else {
				colSlices[k] = append(colSlices[k], nil)
			}
		}
	}
	for _, k := range colKeys {
		columns[k] = colSlices[k]
	}

	statsOut := make(map[string]any, len(s.stats))
	for k, st := range s.stats {
		delta := 0.0
		if st.count >= 2 {
			delta = st.lastVal - st.prevVal
		}
		statsOut[k] = map[string]any{
			"min":          st.min,
			"max":          st.max,
			"avg":          roundDecimal(st.mean, 6),
			"delta":        roundDecimal(delta, 6),
			"rate_per_sec": s.ratePerSec(k),
		}
	}

	latestCopy := make(map[string]any, len(s.latest))
	for k, v := range s.latest {
		latestCopy[k] = v
	}

	alertsOut := make([]any, 0, len(s.alerts))
	for _, a := range s.alerts {
		alertsOut = append(alertsOut, map[string]any{
			"line": float64(a.line),
			"text": a.text,
		})
	}

	if tailLines < 0 {
		tailLines = 0
	}
	if tailLines > maxTailCapacity {
		tailLines = maxTailCapacity
	}
	tailOut := make([]any, 0, tailLines)
	if tailLines > 0 && len(s.tail) > 0 {
		start := len(s.tail) - tailLines
		if start < 0 {
			start = 0
		}
		for _, l := range s.tail[start:] {
			tailOut = append(tailOut, l)
		}
	}

	return map[string]any{
		"status":         status,
		"source_label":   sourceLabel,
		"updated_at":     now.Format("15:04:05"),
		"bytes_read":     float64(s.bytesRead),
		"lines_seen":     float64(s.linesSeen),
		"matched_points": float64(s.matchedPoints),
		"latest":         latestCopy,
		"labels":         labels,
		"columns":        columns,
		"series":         series,
		"stats":          statsOut,
		"progress":       s.buildProgress(),
		"alerts":         alertsOut,
		"alert_count":    float64(s.alertCount),
		"tail":           tailOut,
	}
}

func formatScalarLabel(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		return ""
	}
}

func asFiniteFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case uint64:
		return float64(x), true
	default:
		return 0, false
	}
}

func roundDecimal(v float64, places int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if math.Abs(v) >= 1e15 {
		return v
	}
	pow := math.Pow(10, float64(places))
	scaled := v * pow
	if math.IsNaN(scaled) || math.IsInf(scaled, 0) {
		return v
	}
	return math.Round(scaled) / pow
}
