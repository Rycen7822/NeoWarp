package livestream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxCachedEntries  = 32
	idleEvictDuration = 60 * time.Second
	defaultTailLines  = 20
)

var (
	// ErrToolNotAllowed is returned when Execute is called with an unknown tool name.
	ErrToolNotAllowed = errors.New("livestream: tool not allowed")
	// ErrRegistryClosed is returned when Execute is called after Registry.Close.
	ErrRegistryClosed = errors.New("livestream: registry closed")
)

// Policy configures bounded retention, idle slowdown, and loopback HTTP access.
type Policy struct {
	DefaultMaxPoints    int
	IdleSlowdownSec     int
	LoopbackHTTPEnabled bool
}

// TerminalPaneInfo describes one discoverable terminal pane for terminal.list.
type TerminalPaneInfo struct {
	PaneID  string
	Title   string
	CWD     string
	Running bool
	Active  bool
}

// TerminalReader exposes read-only access to terminal panes hosted by the caller.
type TerminalReader interface {
	ListPanes() []TerminalPaneInfo
	ReadPane(paneID string) (text string, title string, running bool, ok bool)
}

// SQLiteQueryResult holds normalized rows returned by a read-only SQLite query handler.
type SQLiteQueryResult struct {
	Path      string
	Columns   []string
	Rows      []map[string]any
	RowCount  int
	Truncated bool
	Latest    map[string]any
}

// SQLiteQueryROFunc runs one bounded read-only SQLite query outside the GUI process.
type SQLiteQueryROFunc func(ctx context.Context, dbPath, query string, maxRows, timeoutMS int) (SQLiteQueryResult, error)

// Options configures a Registry with initial policy, WSL liveness probe, and clock.
type Options struct {
	Policy             Policy
	IsWSLDistroRunning func(ctx context.Context, distro string) bool
	WSLExec            func(ctx context.Context, distro string, args ...string) ([]byte, error)
	SQLiteQueryRO      SQLiteQueryROFunc
	Now                func() time.Time
}

// Registry executes allowlisted read-only live telemetry tools with bounded LRU state.
type Registry struct {
	mu            sync.Mutex
	policy        Policy
	isWSLRunning  func(ctx context.Context, distro string) bool
	nowFn         func() time.Time
	wslExec       wslExecFunc
	sqliteQueryRO SQLiteQueryROFunc
	httpTransport *http.Transport
	entries       map[string]*cachedEntry
	closed        bool
}

type cachedEntry struct {
	mu         sync.Mutex
	lastAccess time.Time
	stream     *streamState
	proc       *processTracker
	httpSeries *seriesBuffer
}

type streamState struct {
	format       string
	pattern      string
	alertPattern string
	parser       *lineParser
	series       *seriesBuffer
	fileTailer   *fileTailer
	termTailer   *TerminalTailer
	lastDataAt   time.Time
}

// NewRegistry creates a Registry using opts.
func NewRegistry(opts Options) *Registry {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	wslExec := opts.WSLExec
	if wslExec == nil {
		wslExec = defaultWSLExec
	}
	return &Registry{
		policy:        normalizePolicy(opts.Policy),
		isWSLRunning:  opts.IsWSLDistroRunning,
		nowFn:         nowFn,
		wslExec:       wslExec,
		sqliteQueryRO: opts.SQLiteQueryRO,
		httpTransport: newLoopbackTransport(),
		entries:       make(map[string]*cachedEntry),
	}
}

// SetPolicy updates the Registry's live guardrails atomically.
func (r *Registry) SetPolicy(p Policy) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.policy = normalizePolicy(p)
	r.mu.Unlock()
}

// PruneIdle evicts cached streams idle for at least 60 seconds and returns the count evicted.
func (r *Registry) PruneIdle(now time.Time) int {
	if r == nil {
		return 0
	}
	if now.IsZero() {
		now = r.now()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pruneIdleLocked(now)
}

// Close marks the Registry closed, drops cached streams, and closes idle HTTP connections.
func (r *Registry) Close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.closed = true
	clear(r.entries)
	tr := r.httpTransport
	r.mu.Unlock()
	if tr != nil {
		tr.CloseIdleConnections()
	}
}

// Execute runs an allowlisted read-only live tool (stream.parse, process.stats,
// http.get_local, or terminal.list) and returns a JSON-native Go value.
func (r *Registry) Execute(
	ctx context.Context,
	tool string,
	args map[string]any,
	term TerminalReader,
) (any, error) {
	if r == nil {
		return nil, ErrRegistryClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil, ErrRegistryClosed
	}
	policy := r.policy
	r.mu.Unlock()

	switch strings.TrimSpace(tool) {
	case "stream.parse":
		return r.executeStreamParse(ctx, args, term, policy)
	case "process.stats":
		return r.executeProcessStats(ctx, args, policy)
	case "http.get_local":
		return r.executeLocalHTTP(ctx, args, policy)
	case "terminal.list":
		return executeTerminalList(term), nil
	case "sqlite.query_ro":
		return r.executeSQLiteQueryRO(ctx, args)
	case "glob.metrics":
		return r.executeGlobMetrics(args)
	case "gpu.stats":
		return r.executeGPUStats(ctx, args, policy)
	default:
		return nil, fmt.Errorf("%w: %q", ErrToolNotAllowed, tool)
	}
}

func (r *Registry) now() time.Time {
	if r != nil && r.nowFn != nil {
		return r.nowFn()
	}
	return time.Now()
}

func normalizePolicy(p Policy) Policy {
	if p.DefaultMaxPoints <= 0 {
		p.DefaultMaxPoints = defaultSeriesMaxPoints
	}
	if p.DefaultMaxPoints > hardCapSeriesMaxPoints {
		p.DefaultMaxPoints = hardCapSeriesMaxPoints
	}
	if p.IdleSlowdownSec < 0 {
		p.IdleSlowdownSec = 0
	}
	if p.IdleSlowdownSec > 600 {
		p.IdleSlowdownSec = 600
	}
	return p
}

func (r *Registry) pruneIdleLocked(now time.Time) int {
	evicted := 0
	for k, e := range r.entries {
		if now.Sub(e.lastAccess) >= idleEvictDuration {
			delete(r.entries, k)
			evicted++
		}
	}
	return evicted
}

func (r *Registry) getExistingEntry(key string) (*cachedEntry, error) {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrRegistryClosed
	}
	r.pruneIdleLocked(now)
	if existing, ok := r.entries[key]; ok {
		existing.lastAccess = now
		return existing, nil
	}
	return nil, nil
}

func (r *Registry) insertEntry(key string, created *cachedEntry) (*cachedEntry, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, false, ErrRegistryClosed
	}
	now := r.now()
	r.pruneIdleLocked(now)
	if existing, ok := r.entries[key]; ok {
		existing.lastAccess = now
		return existing, false, nil
	}
	created.lastAccess = now
	r.entries[key] = created
	for len(r.entries) > maxCachedEntries {
		oldestKey := ""
		var oldestTime time.Time
		for k, e := range r.entries {
			if k == key {
				continue
			}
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
	return created, true, nil
}

func (r *Registry) getOrCreateEntry(key string, initFn func() (*cachedEntry, error)) (*cachedEntry, error) {
	if existing, err := r.getExistingEntry(key); err != nil || existing != nil {
		return existing, err
	}
	created, err := initFn()
	if err != nil {
		return nil, err
	}
	entry, _, err := r.insertEntry(key, created)
	return entry, err
}

func (r *Registry) executeStreamParse(
	ctx context.Context,
	args map[string]any,
	term TerminalReader,
	policy Policy,
) (any, error) {
	source, err := argString(args, "source", true)
	if err != nil {
		return nil, err
	}
	source = strings.ToLower(strings.TrimSpace(source))
	if source != "file" && source != "terminal" {
		return nil, fmt.Errorf("livestream: unsupported stream.parse source %q", source)
	}

	format, err := argString(args, "format", false)
	if err != nil {
		return nil, err
	}
	pattern, err := argString(args, "pattern", false)
	if err != nil {
		return nil, err
	}
	alertPattern, err := argString(args, "alert_pattern", false)
	if err != nil {
		return nil, err
	}
	xField, err := argString(args, "x_field", false)
	if err != nil {
		return nil, err
	}
	progCurrent, err := argString(args, "progress_current", false)
	if err != nil {
		return nil, err
	}
	progTotal := args["progress_total"]
	fields, err := argStringSlice(args, "fields")
	if err != nil {
		return nil, err
	}
	maxPoints, hasMaxPts, err := argInt(args, "max_points")
	if err != nil {
		return nil, err
	}
	if !hasMaxPts || maxPoints <= 0 {
		maxPoints = policy.DefaultMaxPoints
	}
	if maxPoints > hardCapSeriesMaxPoints {
		maxPoints = hardCapSeriesMaxPoints
	}
	tailLines, hasTail, err := argInt(args, "tail_lines")
	if err != nil {
		return nil, err
	}
	if !hasTail {
		tailLines = defaultTailLines
	}
	resetReq, err := argBool(args, "reset")
	if err != nil {
		return nil, err
	}

	var filePath, distro, paneID string
	var termText, termTitle string
	var termRunning bool
	if source == "file" {
		filePath, err = argString(args, "path", true)
		if err != nil {
			return nil, err
		}
		distro, err = argString(args, "distro", false)
		if err != nil {
			return nil, err
		}
		distro = strings.TrimSpace(distro)
		if err := validateFileTarget(filePath, distro); err != nil {
			return nil, err
		}
	} else {
		if term == nil {
			return nil, errors.New("livestream: terminal reader unavailable")
		}
		paneID, err = argString(args, "pane_id", false)
		if err != nil {
			return nil, err
		}
		paneID = resolvePaneID(term, paneID)
		var ok bool
		termText, termTitle, termRunning, ok = term.ReadPane(paneID)
		if !ok {
			return nil, fmt.Errorf("livestream: terminal pane %q not found", paneID)
		}
	}

	key := buildStreamKey(
		source, filePath, distro, paneID,
		format, pattern, alertPattern, xField, progCurrent, progTotal, fields,
	)

	existing, err := r.getExistingEntry(key)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		existing.mu.Lock()
		defer existing.mu.Unlock()
		st := existing.stream
		if resetReq {
			st.reset()
		}
		now := r.now()
		if source == "file" {
			return r.tickFileStream(ctx, st, now, policy, maxPoints, tailLines)
		}
		return tickTerminalSnapshot(st, paneID, termText, termTitle, termRunning, now, policy, maxPoints, tailLines), nil
	}

	lp, err := newLineParser(format, pattern, alertPattern)
	if err != nil {
		return nil, err
	}
	st := &streamState{
		format:       format,
		pattern:      pattern,
		alertPattern: alertPattern,
		parser:       lp,
		series:       newSeriesBuffer(xField, fields, progCurrent, progTotal),
	}
	now := r.now()
	var initialSnap map[string]any
	if source == "file" {
		ft, err := newFileTailer(filePath, distro, r.isWSLRunning, r.wslExec)
		if err != nil {
			return nil, err
		}
		st.fileTailer = ft
		snap, err := r.tickFileStream(ctx, st, now, policy, maxPoints, tailLines)
		if err != nil {
			return nil, err
		}
		initialSnap = snap
	} else {
		st.termTailer = NewTerminalTailer()
		initialSnap = tickTerminalSnapshot(st, paneID, termText, termTitle, termRunning, now, policy, maxPoints, tailLines)
	}

	entry, inserted, err := r.insertEntry(key, &cachedEntry{stream: st})
	if err != nil {
		return nil, err
	}
	if inserted {
		return initialSnap, nil
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if resetReq {
		entry.stream.reset()
	}
	now = r.now()
	if source == "file" {
		return r.tickFileStream(ctx, entry.stream, now, policy, maxPoints, tailLines)
	}
	return tickTerminalSnapshot(entry.stream, paneID, termText, termTitle, termRunning, now, policy, maxPoints, tailLines), nil
}

func (st *streamState) reset() {
	st.parser.Reset()
	st.series.Reset()
	if st.fileTailer != nil {
		st.fileTailer.Reset()
	}
	if st.termTailer != nil {
		st.termTailer.Reset()
	}
	st.lastDataAt = time.Time{}
}

func (r *Registry) tickFileStream(
	ctx context.Context,
	st *streamState,
	now time.Time,
	policy Policy,
	maxPoints, tailLines int,
) (map[string]any, error) {
	chunk, err := st.fileTailer.ReadNext(ctx)
	if err != nil {
		return nil, err
	}
	if chunk.reset {
		st.parser.Reset()
		st.series.Reset()
		st.lastDataAt = time.Time{}
	}
	hasNewData := chunk.bytesRead > 0 || chunk.reset
	if len(chunk.data) > 0 {
		frames, tails := SplitProgressFrames(string(chunk.data))
		st.series.bytesRead += chunk.bytesRead
		ingestParsedFrames(st, frames, tails, now)
	}
	if hasNewData {
		st.lastDataAt = now
	}
	status := computeStreamStatus(hasNewData, true, st.lastDataAt, now, policy)
	return st.series.Snapshot(status, st.fileTailer.SourceLabel(), now, maxPoints, tailLines), nil
}

func tickTerminalSnapshot(
	st *streamState,
	paneID, text, title string,
	running bool,
	now time.Time,
	policy Policy,
	maxPoints, tailLines int,
) map[string]any {
	delta := st.termTailer.IngestSnapshot(text, running)
	hasNewData := len(delta.Frames) > 0 || len(delta.TailLines) > 0
	if hasNewData {
		st.series.bytesRead += int64(delta.NewBytes)
		ingestParsedFrames(st, delta.Frames, delta.TailLines, now)
		st.lastDataAt = now
	}
	status := delta.Status
	if status != "finished" {
		status = computeStreamStatus(hasNewData, running, st.lastDataAt, now, policy)
	}
	label := strings.TrimSpace(title)
	if label == "" {
		label = paneID
	}
	return st.series.Snapshot(status, label, now, maxPoints, tailLines)
}

func ingestParsedFrames(st *streamState, frames, tails []string, now time.Time) {
	for _, frame := range frames {
		st.series.linesSeen++
		if st.parser.MatchAlert(frame) {
			st.series.AddAlert(st.series.linesSeen, frame)
		}
		if vals, ok := st.parser.Parse(frame); ok {
			st.series.AddPoint(vals, now)
		}
	}
	st.series.AppendTail(tails)
}

func computeStreamStatus(
	hasNewData, running bool,
	lastDataAt, now time.Time,
	policy Policy,
) string {
	if hasNewData {
		return "live"
	}
	if !running {
		return "finished"
	}
	if policy.IdleSlowdownSec > 0 && !lastDataAt.IsZero() {
		if now.Sub(lastDataAt) >= time.Duration(policy.IdleSlowdownSec)*time.Second {
			return "idle"
		}
	}
	return "live"
}

func (r *Registry) executeProcessStats(
	ctx context.Context,
	args map[string]any,
	policy Policy,
) (any, error) {
	pid, hasPID, err := argInt(args, "pid")
	if err != nil {
		return nil, err
	}
	name, err := argString(args, "name", false)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if (!hasPID || pid <= 0) && name == "" {
		return nil, errors.New("livestream: process.stats requires pid or name")
	}
	if pid < 0 {
		pid = 0
	}
	includeChildren, err := argBool(args, "include_children")
	if err != nil {
		return nil, err
	}

	key := fmt.Sprintf("proc|%d|%s|%t", pid, strings.ToLower(name), includeChildren)
	entry, err := r.getOrCreateEntry(key, func() (*cachedEntry, error) {
		return &cachedEntry{proc: newProcessTracker()}, nil
	})
	if err != nil {
		return nil, err
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.proc.Sample(ctx, pid, name, includeChildren, r.now(), policy.DefaultMaxPoints), nil
}

func executeTerminalList(term TerminalReader) map[string]any {
	if term == nil {
		return map[string]any{"panes": []any{}}
	}
	panes := term.ListPanes()
	out := make([]any, 0, len(panes))
	for _, p := range panes {
		out = append(out, map[string]any{
			"pane_id": p.PaneID,
			"title":   p.Title,
			"cwd":     p.CWD,
			"running": p.Running,
			"active":  p.Active,
		})
	}
	return map[string]any{"panes": out}
}

func resolvePaneID(term TerminalReader, paneID string) string {
	trimmed := strings.TrimSpace(paneID)
	if trimmed != "" && !strings.EqualFold(trimmed, "active") {
		return trimmed
	}
	for _, p := range term.ListPanes() {
		if p.Active && p.PaneID != "" {
			return p.PaneID
		}
	}
	return "active"
}

func buildStreamKey(
	source, filePath, distro, paneID, format, pattern, alertPattern, xField, progCurrent string,
	progTotal any,
	fields []string,
) string {
	sortedFields := append([]string(nil), fields...)
	slices.Sort(sortedFields)
	normFormat := strings.ToLower(strings.TrimSpace(format))
	if normFormat == "" {
		normFormat = "kv"
	}
	parts := []string{
		"stream",
		source,
		distro,
		filePath,
		paneID,
		normFormat,
		pattern,
		alertPattern,
		strings.TrimSpace(xField),
		strings.TrimSpace(progCurrent),
		fmt.Sprintf("%v", progTotal),
		strings.Join(sortedFields, ","),
	}
	return strings.Join(parts, "\x00")
}

func argString(args map[string]any, key string, required bool) (string, error) {
	if args == nil {
		if required {
			return "", fmt.Errorf("livestream: %s is required", key)
		}
		return "", nil
	}
	raw, exists := args[key]
	if !exists || raw == nil {
		if required {
			return "", fmt.Errorf("livestream: %s is required", key)
		}
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("livestream: %s must be a string", key)
	}
	if required && strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("livestream: %s is required", key)
	}
	return s, nil
}

func argInt(args map[string]any, key string) (int, bool, error) {
	if args == nil {
		return 0, false, nil
	}
	raw, exists := args[key]
	if !exists || raw == nil {
		return 0, false, nil
	}
	switch v := raw.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case int32:
		return int(v), true, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v ||
			v < float64(math.MinInt32) || v > float64(math.MaxInt32) {
			return 0, false, fmt.Errorf("livestream: %s must be an integer", key)
		}
		return int(v), true, nil
	case json.Number:
		i, err := v.Int64()
		if err != nil {
			return 0, false, fmt.Errorf("livestream: %s must be an integer", key)
		}
		return int(i), true, nil
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, false, fmt.Errorf("livestream: %s must be an integer", key)
		}
		return i, true, nil
	default:
		return 0, false, fmt.Errorf("livestream: %s must be an integer", key)
	}
}

func argBool(args map[string]any, key string) (bool, error) {
	if args == nil {
		return false, nil
	}
	raw, exists := args[key]
	if !exists || raw == nil {
		return false, nil
	}
	b, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("livestream: %s must be a boolean", key)
	}
	return b, nil
}

func argStringSlice(args map[string]any, key string) ([]string, error) {
	if args == nil {
		return nil, nil
	}
	raw, exists := args[key]
	if !exists || raw == nil {
		return nil, nil
	}
	switch v := raw.(type) {
	case []string:
		return v, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("livestream: %s items must be strings", key)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("livestream: %s must be a string list", key)
	}
}
