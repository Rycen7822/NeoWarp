package livestream

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
)

// RegistrySnapshot captures bounded, JSON-serializable telemetry state for hot swap handoff.
type RegistrySnapshot struct {
	Entries []CachedEntrySnapshot `json:"entries,omitempty"`
}

// CachedEntrySnapshot holds one cached stream, process tracker, or local HTTP series entry.
type CachedEntrySnapshot struct {
	Key        string                  `json:"key"`
	LastAccess time.Time               `json:"last_access,omitempty"`
	Stream     *StreamStateSnapshot    `json:"stream,omitempty"`
	Proc       *ProcessTrackerSnapshot `json:"proc,omitempty"`
	HTTPSeries *SeriesBufferSnapshot   `json:"http_series,omitempty"`
}

// StreamStateSnapshot captures parser configuration, tailer position, and bounded series data.
type StreamStateSnapshot struct {
	Format       string                  `json:"format,omitempty"`
	Pattern      string                  `json:"pattern,omitempty"`
	AlertPattern string                  `json:"alert_pattern,omitempty"`
	CSVHeaders   []string                `json:"csv_headers,omitempty"`
	LastDataAt   time.Time               `json:"last_data_at,omitempty"`
	FileTailer   *FileTailerSnapshot     `json:"file_tailer,omitempty"`
	TermTailer   *TerminalTailerSnapshot `json:"term_tailer,omitempty"`
	Series       *SeriesBufferSnapshot   `json:"series,omitempty"`
}

// FileIdentitySnapshot records cross-platform file identity for rotation detection.
type FileIdentitySnapshot struct {
	Dev   uint64 `json:"dev,omitempty"`
	Ino   uint64 `json:"ino,omitempty"`
	Valid bool   `json:"valid,omitempty"`
}

// FileTailerSnapshot captures incremental file reader state.
type FileTailerSnapshot struct {
	Path        string               `json:"path"`
	Distro      string               `json:"distro,omitempty"`
	Offset      int64                `json:"offset"`
	ID          FileIdentitySnapshot `json:"id,omitempty"`
	Initialized bool                 `json:"initialized,omitempty"`
}

// TerminalTailerSnapshot captures the previous terminal frame baseline for diffing.
type TerminalTailerSnapshot struct {
	PrevLines []string `json:"prev_lines,omitempty"`
	SeenAny   bool     `json:"seen_any,omitempty"`
}

// DataPointSnapshot captures one parsed metric sample.
type DataPointSnapshot struct {
	Seq    int            `json:"seq"`
	TS     time.Time      `json:"ts,omitempty"`
	Values map[string]any `json:"values,omitempty"`
}

// FieldStatSnapshot captures running aggregates for one numeric metric field.
type FieldStatSnapshot struct {
	Min      float64   `json:"min"`
	Max      float64   `json:"max"`
	Mean     float64   `json:"mean"`
	Count    int       `json:"count"`
	PrevVal  float64   `json:"prev_val"`
	LastVal  float64   `json:"last_val"`
	LastTime time.Time `json:"last_time,omitempty"`
}

// AlertSnapshot captures one matched alert line.
type AlertSnapshot struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

// SeriesBufferSnapshot captures bounded points, stats, alerts, and tail lines.
type SeriesBufferSnapshot struct {
	Points        []DataPointSnapshot          `json:"points,omitempty"`
	MatchedPoints int                          `json:"matched_points"`
	LinesSeen     int                          `json:"lines_seen"`
	BytesRead     int64                        `json:"bytes_read"`
	Latest        map[string]any               `json:"latest,omitempty"`
	Stats         map[string]FieldStatSnapshot `json:"stats,omitempty"`
	NumericCols   []string                     `json:"numeric_cols,omitempty"`
	Alerts        []AlertSnapshot              `json:"alerts,omitempty"`
	AlertCount    int                          `json:"alert_count"`
	LastAlertText string                       `json:"last_alert_text,omitempty"`
	Tail          []string                     `json:"tail,omitempty"`
	XField        string                       `json:"x_field,omitempty"`
	FieldsFilter  []string                     `json:"fields_filter,omitempty"`
	ProgCurrent   string                       `json:"prog_current,omitempty"`
	ProgTotalKey  string                       `json:"prog_total_key,omitempty"`
	ProgTotalNum  float64                      `json:"prog_total_num,omitempty"`
	HasProgTotal  bool                         `json:"has_prog_total,omitempty"`
}

// ProcessCPUSampleSnapshot stores the previous CPU sample for rate calculation.
type ProcessCPUSampleSnapshot struct {
	CPUTimeNs int64     `json:"cpu_time_ns"`
	At        time.Time `json:"at,omitempty"`
}

// ProcessHistoryPointSnapshot stores one process resource history sample.
type ProcessHistoryPointSnapshot struct {
	Label  string  `json:"label"`
	CPUPct float64 `json:"cpu_pct"`
	RSSMB  float64 `json:"rss_mb"`
}

// ProcessTrackerSnapshot captures process CPU baselines and bounded resource history.
type ProcessTrackerSnapshot struct {
	PrevCPU map[int]ProcessCPUSampleSnapshot `json:"prev_cpu,omitempty"`
	History []ProcessHistoryPointSnapshot    `json:"history,omitempty"`
	LastPID int                              `json:"last_pid,omitempty"`
	LastNam string                           `json:"last_name,omitempty"`
}

// ExportSnapshot exports up to 32 recent entries bounded by policy DefaultMaxPoints, 100 tail lines, and 50 alerts.
func (r *Registry) ExportSnapshot() RegistrySnapshot {
	if r == nil {
		return RegistrySnapshot{}
	}
	type keyedEntry struct {
		key        string
		entry      *cachedEntry
		lastAccess time.Time
	}
	r.mu.Lock()
	if r.closed || len(r.entries) == 0 {
		r.mu.Unlock()
		return RegistrySnapshot{}
	}
	policy := r.policy
	items := make([]keyedEntry, 0, len(r.entries))
	for k, e := range r.entries {
		if e == nil {
			continue
		}
		items = append(items, keyedEntry{key: k, entry: e, lastAccess: e.lastAccess})
	}
	r.mu.Unlock()

	sort.Slice(items, func(i, j int) bool {
		if !items[i].lastAccess.Equal(items[j].lastAccess) {
			return items[i].lastAccess.After(items[j].lastAccess)
		}
		return items[i].key < items[j].key
	})
	if len(items) > maxCachedEntries {
		items = items[:maxCachedEntries]
	}

	maxPts := clampSnapshotMaxPoints(policy.DefaultMaxPoints)
	out := make([]CachedEntrySnapshot, 0, len(items))
	for _, it := range items {
		it.entry.mu.Lock()
		snap := CachedEntrySnapshot{
			Key:        it.key,
			LastAccess: it.lastAccess,
		}
		if it.entry.stream != nil {
			snap.Stream = exportStreamStateSnapshot(it.entry.stream, maxPts)
		}
		if it.entry.proc != nil {
			snap.Proc = exportProcessTrackerSnapshot(it.entry.proc, maxPts)
		}
		if it.entry.httpSeries != nil {
			snap.HTTPSeries = exportSeriesBufferSnapshot(it.entry.httpSeries, maxPts)
		}
		it.entry.mu.Unlock()
		out = append(out, snap)
	}
	return RegistrySnapshot{Entries: out}
}

// ImportSnapshot restores bounded cached telemetry entries into r without exceeding configured caps.
func (r *Registry) ImportSnapshot(snap RegistrySnapshot) {
	if r == nil || len(snap.Entries) == 0 {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	policy := r.policy
	isWSLRunning := r.isWSLRunning
	wslExec := r.wslExec
	r.mu.Unlock()

	maxPts := clampSnapshotMaxPoints(policy.DefaultMaxPoints)
	entries := slices.Clone(snap.Entries)
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].LastAccess.After(entries[j].LastAccess)
	})
	if len(entries) > maxCachedEntries {
		entries = entries[:maxCachedEntries]
	}

	now := r.now()
	rebuilt := make([]struct {
		key   string
		entry *cachedEntry
	}, 0, len(entries))

	for _, item := range entries {
		if item.Key == "" {
			continue
		}
		ce := &cachedEntry{lastAccess: item.LastAccess}
		if ce.lastAccess.IsZero() {
			ce.lastAccess = now
		}
		if item.Stream != nil {
			st := importStreamStateSnapshot(item.Stream, maxPts, isWSLRunning, wslExec)
			if st != nil {
				ce.stream = st
			}
		}
		if item.Proc != nil {
			ce.proc = importProcessTrackerSnapshot(item.Proc, maxPts)
		}
		if item.HTTPSeries != nil {
			ce.httpSeries = importSeriesBufferSnapshot(item.HTTPSeries, maxPts)
		}
		if ce.stream == nil && ce.proc == nil && ce.httpSeries == nil {
			continue
		}
		rebuilt = append(rebuilt, struct {
			key   string
			entry *cachedEntry
		}{key: item.Key, entry: ce})
	}
	if len(rebuilt) == 0 {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	for _, item := range rebuilt {
		r.entries[item.key] = item.entry
	}
	for len(r.entries) > maxCachedEntries {
		oldestKey := ""
		var oldestTime time.Time
		for k, e := range r.entries {
			if oldestKey == "" || e.lastAccess.Before(oldestTime) {
				oldestKey = k
				oldestTime = e.lastAccess
			}
		}
		if oldestKey == "" {
			break
		}
		delete(r.entries, oldestKey)
	}
}

func clampSnapshotMaxPoints(maxPts int) int {
	if maxPts <= 0 {
		return defaultSeriesMaxPoints
	}
	if maxPts > hardCapSeriesMaxPoints {
		return hardCapSeriesMaxPoints
	}
	return maxPts
}

func exportStreamStateSnapshot(st *streamState, maxPts int) *StreamStateSnapshot {
	if st == nil {
		return nil
	}
	out := &StreamStateSnapshot{
		Format:       st.format,
		Pattern:      st.pattern,
		AlertPattern: st.alertPattern,
		LastDataAt:   st.lastDataAt,
	}
	if st.parser != nil {
		if out.Format == "" {
			out.Format = st.parser.format
		}
		if len(st.parser.csvHeaders) > 0 {
			out.CSVHeaders = slices.Clone(st.parser.csvHeaders)
		}
	}
	if st.fileTailer != nil {
		out.FileTailer = &FileTailerSnapshot{
			Path:   st.fileTailer.path,
			Distro: st.fileTailer.distro,
			Offset: st.fileTailer.offset,
			ID: FileIdentitySnapshot{
				Dev:   st.fileTailer.id.dev,
				Ino:   st.fileTailer.id.ino,
				Valid: st.fileTailer.id.valid,
			},
			Initialized: st.fileTailer.initialized,
		}
	}
	if st.termTailer != nil {
		out.TermTailer = &TerminalTailerSnapshot{
			PrevLines: slices.Clone(st.termTailer.prevLines),
			SeenAny:   st.termTailer.seenAny,
		}
	}
	if st.series != nil {
		out.Series = exportSeriesBufferSnapshot(st.series, maxPts)
	}
	return out
}

func importStreamStateSnapshot(
	snap *StreamStateSnapshot,
	maxPts int,
	isWSLRunning func(ctx context.Context, distro string) bool,
	wslExec wslExecFunc,
) *streamState {
	if snap == nil {
		return nil
	}
	lp, err := newLineParser(snap.Format, snap.Pattern, snap.AlertPattern)
	if err != nil {
		return nil
	}
	if len(snap.CSVHeaders) > 0 {
		lp.csvHeaders = slices.Clone(snap.CSVHeaders)
	}
	var sb *seriesBuffer
	if snap.Series != nil {
		sb = importSeriesBufferSnapshot(snap.Series, maxPts)
	} else {
		sb = newSeriesBuffer("", nil, "", nil)
	}
	st := &streamState{
		format:       snap.Format,
		pattern:      snap.Pattern,
		alertPattern: snap.AlertPattern,
		parser:       lp,
		series:       sb,
		lastDataAt:   snap.LastDataAt,
	}
	if snap.FileTailer != nil {
		ft, err := newFileTailer(snap.FileTailer.Path, snap.FileTailer.Distro, isWSLRunning, wslExec)
		if err != nil {
			return nil
		}
		if snap.FileTailer.Offset > 0 {
			ft.offset = snap.FileTailer.Offset
		}
		ft.id = fileIdentity{
			dev:   snap.FileTailer.ID.Dev,
			ino:   snap.FileTailer.ID.Ino,
			valid: snap.FileTailer.ID.Valid,
		}
		ft.initialized = snap.FileTailer.Initialized
		st.fileTailer = ft
	}
	if snap.TermTailer != nil {
		tt := NewTerminalTailer()
		tt.prevLines = slices.Clone(snap.TermTailer.PrevLines)
		tt.seenAny = snap.TermTailer.SeenAny
		st.termTailer = tt
	}
	if st.fileTailer == nil && st.termTailer == nil {
		return nil
	}
	return st
}

func exportSeriesBufferSnapshot(sb *seriesBuffer, maxPts int) *SeriesBufferSnapshot {
	if sb == nil {
		return nil
	}
	out := &SeriesBufferSnapshot{
		MatchedPoints: sb.matchedPoints,
		LinesSeen:     sb.linesSeen,
		BytesRead:     sb.bytesRead,
		AlertCount:    sb.alertCount,
		LastAlertText: sb.lastAlertText,
		XField:        sb.xField,
		ProgCurrent:   sb.progCurrent,
		ProgTotalKey:  sb.progTotalKey,
		ProgTotalNum:  sb.progTotalNum,
		HasProgTotal:  sb.hasProgTotal,
	}

	if sb.size > 0 {
		count := sb.size
		start := 0
		if count > maxPts {
			start = count - maxPts
			count = maxPts
		}
		out.Points = make([]DataPointSnapshot, 0, count)
		for i := start; i < sb.size; i++ {
			pt := sb.pointAt(i)
			vals := make(map[string]any, len(pt.values))
			for k, v := range pt.values {
				vals[k] = v
			}
			out.Points = append(out.Points, DataPointSnapshot{
				Seq:    pt.seq,
				TS:     pt.ts,
				Values: vals,
			})
		}
	}

	if len(sb.latest) > 0 {
		out.Latest = make(map[string]any, len(sb.latest))
		for k, v := range sb.latest {
			out.Latest[k] = v
		}
	}
	if len(sb.stats) > 0 {
		out.Stats = make(map[string]FieldStatSnapshot, len(sb.stats))
		for k, st := range sb.stats {
			if st == nil {
				continue
			}
			out.Stats[k] = FieldStatSnapshot{
				Min:      st.min,
				Max:      st.max,
				Mean:     st.mean,
				Count:    st.count,
				PrevVal:  st.prevVal,
				LastVal:  st.lastVal,
				LastTime: st.lastTime,
			}
		}
	}
	if len(sb.numericCols) > 0 {
		out.NumericCols = make([]string, 0, len(sb.numericCols))
		for k := range sb.numericCols {
			out.NumericCols = append(out.NumericCols, k)
		}
		slices.Sort(out.NumericCols)
	}
	if len(sb.alerts) > 0 {
		alerts := sb.alerts
		if len(alerts) > maxAlertsRetained {
			alerts = alerts[len(alerts)-maxAlertsRetained:]
		}
		out.Alerts = make([]AlertSnapshot, len(alerts))
		for i, a := range alerts {
			out.Alerts[i] = AlertSnapshot{Line: a.line, Text: a.text}
		}
	}
	if len(sb.tail) > 0 {
		tail := sb.tail
		if len(tail) > maxTailCapacity {
			tail = tail[len(tail)-maxTailCapacity:]
		}
		out.Tail = slices.Clone(tail)
	}
	if len(sb.fieldsFilter) > 0 {
		out.FieldsFilter = make([]string, 0, len(sb.fieldsFilter))
		for k := range sb.fieldsFilter {
			out.FieldsFilter = append(out.FieldsFilter, k)
		}
		slices.Sort(out.FieldsFilter)
	}
	return out
}

func importSeriesBufferSnapshot(snap *SeriesBufferSnapshot, maxPts int) *seriesBuffer {
	var progTotal any
	if snap.HasProgTotal {
		progTotal = snap.ProgTotalNum
	} else if snap.ProgTotalKey != "" {
		progTotal = snap.ProgTotalKey
	}
	sb := newSeriesBuffer(snap.XField, snap.FieldsFilter, snap.ProgCurrent, progTotal)
	sb.matchedPoints = snap.MatchedPoints
	sb.linesSeen = snap.LinesSeen
	sb.bytesRead = snap.BytesRead
	sb.alertCount = snap.AlertCount
	sb.lastAlertText = capLineBytes(snap.LastAlertText, maxRetainedLineBytes)

	pts := snap.Points
	if len(pts) > maxPts {
		pts = pts[len(pts)-maxPts:]
	}
	if len(pts) > len(sb.ring) {
		pts = pts[len(pts)-len(sb.ring):]
	}
	for i, pt := range pts {
		vals := make(map[string]any, len(pt.Values))
		nums := make(map[string]float64, len(pt.Values))
		for k, v := range pt.Values {
			vals[k] = v
			if f, ok := asFiniteFloat(v); ok {
				nums[k] = f
			}
		}
		sb.ring[i] = dataPoint{
			seq:    pt.Seq,
			ts:     pt.TS,
			values: vals,
			nums:   nums,
		}
	}
	sb.head = 0
	sb.size = len(pts)

	for k, v := range snap.Latest {
		sb.latest[k] = v
	}
	for k, st := range snap.Stats {
		sb.stats[k] = &fieldStat{
			min:      st.Min,
			max:      st.Max,
			mean:     st.Mean,
			count:    st.Count,
			prevVal:  st.PrevVal,
			lastVal:  st.LastVal,
			lastTime: st.LastTime,
		}
	}
	for _, col := range snap.NumericCols {
		if c := strings.TrimSpace(col); c != "" {
			sb.numericCols[c] = struct{}{}
		}
	}
	alerts := snap.Alerts
	if len(alerts) > maxAlertsRetained {
		alerts = alerts[len(alerts)-maxAlertsRetained:]
	}
	if len(alerts) > 0 {
		sb.alerts = make([]alertEntry, len(alerts))
		for i, a := range alerts {
			sb.alerts[i] = alertEntry{
				line: a.Line,
				text: capLineBytes(a.Text, maxRetainedLineBytes),
			}
		}
	}
	tail := snap.Tail
	if len(tail) > maxTailCapacity {
		tail = tail[len(tail)-maxTailCapacity:]
	}
	if len(tail) > 0 {
		sb.tail = make([]string, len(tail))
		for i, line := range tail {
			sb.tail[i] = capLineBytes(line, maxRetainedLineBytes)
		}
	}
	return sb
}

func exportProcessTrackerSnapshot(pt *processTracker, maxPts int) *ProcessTrackerSnapshot {
	if pt == nil {
		return nil
	}
	out := &ProcessTrackerSnapshot{
		LastPID: pt.lastPID,
		LastNam: pt.lastNam,
	}
	if len(pt.prevCPU) > 0 {
		out.PrevCPU = make(map[int]ProcessCPUSampleSnapshot, len(pt.prevCPU))
		for pid, sample := range pt.prevCPU {
			out.PrevCPU[pid] = ProcessCPUSampleSnapshot{
				CPUTimeNs: int64(sample.cpuTime),
				At:        sample.at,
			}
		}
	}
	if len(pt.history) > 0 {
		hist := pt.history
		if len(hist) > maxPts {
			hist = hist[len(hist)-maxPts:]
		}
		out.History = make([]ProcessHistoryPointSnapshot, len(hist))
		for i, h := range hist {
			out.History[i] = ProcessHistoryPointSnapshot{
				Label:  h.label,
				CPUPct: h.cpuPct,
				RSSMB:  h.rssMB,
			}
		}
	}
	return out
}

func importProcessTrackerSnapshot(snap *ProcessTrackerSnapshot, maxPts int) *processTracker {
	pt := newProcessTracker()
	pt.lastPID = snap.LastPID
	pt.lastNam = snap.LastNam
	for pid, sample := range snap.PrevCPU {
		pt.prevCPU[pid] = cpuPrevSample{
			cpuTime: time.Duration(sample.CPUTimeNs),
			at:      sample.At,
		}
	}
	hist := snap.History
	if len(hist) > maxPts {
		hist = hist[len(hist)-maxPts:]
	}
	if len(hist) > 0 {
		pt.history = make([]procHistoryPoint, len(hist))
		for i, h := range hist {
			pt.history[i] = procHistoryPoint{
				label:  h.Label,
				cpuPct: h.CPUPct,
				rssMB:  h.RSSMB,
			}
		}
	}
	return pt
}
