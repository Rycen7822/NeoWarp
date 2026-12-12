package research

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	defaultRowHeightDIP      float32 = 30.0
	defaultViewportHeightDIP float32 = 420.0
	defaultOverscanRows              = 4
	defaultTableID                   = "research-experiments"
)

// DeltaTone classifies baseline delta highlighting strictly into semantic tones.
type DeltaTone uint8

const (
	DeltaToneNeutral DeltaTone = iota
	DeltaToneImproved
	DeltaToneRegressed
	DeltaToneBaseline
	DeltaToneNonFinite
)

// BadgeKind enumerates explicit anomaly/status badges shown on comparison rows.
type BadgeKind string

const (
	BadgeBaseline    BadgeKind = "BASELINE"
	BadgeFailed      BadgeKind = "FAILED"
	BadgeNegative    BadgeKind = "NEGATIVE"
	BadgeInterrupted BadgeKind = "INTERRUPTED"
	BadgeNaNInf      BadgeKind = "NaN/Inf"
	BadgeDataLeak    BadgeKind = "DATA LEAK"
)

// RowBadge is one rendered semantic pill attached to an experiment row.
type RowBadge struct {
	Kind BadgeKind
	Text string
	Tone kit.BadgeTone
}

// CellDisplay holds preformatted tabular strings and semantic styling for one
// visible cell only (computed solely for the O(visible_rows) viewport window).
type CellDisplay struct {
	ColumnKey   string
	ValueText   string
	DeltaText   string
	FormatHint  string
	DeltaTone   DeltaTone
	IsNonFinite bool
}

// VisibleRowView is the materialized viewport view for one visible row.
type VisibleRowView struct {
	Row        researchv1.ComparisonRow
	Badges     []RowBadge
	Cells      map[string]CellDisplay
	IsSelected bool
}

// ViewportMetrics describes the current virtualized table viewport geometry.
type ViewportMetrics struct {
	ScrollY        float32
	ViewportHeight float32
	RowHeight      float32
	Overscan       int
}

// TableFilter restricts which rows appear in the virtualized view without ever
// deleting underlying failed/negative/interrupted runs.
type TableFilter struct {
	Query         string
	Status        researchv1.RunOutcomeStatus
	OnlyAnomalies bool
}

// TableConfig configures a virtualized TableState.
type TableConfig struct {
	TableID       string
	Tokens        kit.Tokens
	Viewport      ViewportMetrics
	OnSelectRow   func(runID string)
	OnSetBaseline func(runID string)
}

// TableState manages a virtualized experiment comparison catalog capable of
// handling 10,000+ rows with O(visible_rows) viewport materialization.
type TableState struct {
	mu            sync.Mutex
	tableID       string
	tokens        kit.Tokens
	columns       []researchv1.ComparisonColumn
	colByKey      map[string]researchv1.ComparisonColumn
	allRows       []researchv1.ComparisonRow
	filteredIdx   []int // indices into allRows after filter & sort
	baselineRunID string
	baselineVals  map[string]float64
	selectedRunID string
	sortBy        string
	sortDesc      bool
	filter        TableFilter
	viewport      ViewportMetrics
	cachedWindow  []VisibleRowView
	cachedStart   int
	cachedEnd     int
	windowDirty   bool
	closed        bool
	onSelectRow   func(string)
	onSetBaseline func(string)

	revision *ui.Signal[uint64]
}

// NewTableState creates a virtualized experiment comparison table state.
func NewTableState(cfg TableConfig) *TableState {
	toks := resolveTokensOrDefault(cfg.Tokens)
	id := strings.TrimSpace(cfg.TableID)
	if id == "" {
		id = defaultTableID
	}
	vp := normalizeViewport(cfg.Viewport)
	return &TableState{
		tableID:       id,
		tokens:        toks,
		colByKey:      make(map[string]researchv1.ComparisonColumn),
		baselineVals:  make(map[string]float64),
		viewport:      vp,
		windowDirty:   true,
		onSelectRow:   cfg.OnSelectRow,
		onSetBaseline: cfg.OnSetBaseline,
		revision:      ui.NewSignal[uint64](1),
	}
}

// SetTokens updates the theme tokens used by the table view.
func (ts *TableState) SetTokens(tokens kit.Tokens) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return
	}
	ts.tokens = resolveTokensOrDefault(tokens)
	ts.mu.Unlock()
	ts.bump()
}

// SetColumns validates and installs comparison columns, enforcing "tnum" on all
// numeric metric and delta columns.
func (ts *TableState) SetColumns(cols []researchv1.ComparisonColumn) error {
	colMap := make(map[string]researchv1.ComparisonColumn, len(cols))
	out := make([]researchv1.ComparisonColumn, len(cols))
	for i, c := range cols {
		if c.Kind.RequiresTabularNums() && c.FormatHint == "" {
			c.FormatHint = researchv1.NumberFormatTabular
		}
		if err := c.Validate(); err != nil {
			return err
		}
		if _, dup := colMap[c.Key]; dup {
			return fmt.Errorf("%w: duplicate column %q", researchv1.ErrInvalidComparisonTable, c.Key)
		}
		colMap[c.Key] = c
		out[i] = c
	}

	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return nil
	}
	ts.columns = out
	ts.colByKey = colMap
	ts.windowDirty = true
	ts.mu.Unlock()
	ts.bump()
	return nil
}

// SetRows replaces the underlying experiment catalog (supporting 10,000+ rows).
// It does not eagerly format cells; only visible viewport rows are materialized.
func (ts *TableState) SetRows(rows []researchv1.ComparisonRow) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return
	}
	cp := make([]researchv1.ComparisonRow, len(rows))
	baselineID := ts.baselineRunID
	for i, r := range rows {
		r.RowIndex = i
		normalizeRowFlags(&r)
		if r.IsBaseline && baselineID == "" {
			baselineID = r.RunID
		}
		cp[i] = r
	}
	ts.allRows = cp
	ts.baselineRunID = baselineID
	ts.refreshBaselineLocked()
	ts.rebuildIndexLocked()
	ts.mu.Unlock()
	ts.bump()
}

// SetRowsFromDomain ingests domain.ResearchRun and domain.MetricSample slices
// directly into the virtualized comparison table, preserving all anomaly flags
// (failed, negative, interrupted/aborted, NaN/Inf, data-leak).
func (ts *TableState) SetRowsFromDomain(
	runs []domain.ResearchRun,
	samplesByRun map[string][]domain.MetricSample,
) {
	rows := make([]researchv1.ComparisonRow, 0, len(runs))
	for i, run := range runs {
		status := mapDomainRunStatus(run.Status)
		flags := researchv1.RowFlags{
			Failed:            status == researchv1.RunStatusFailed || run.HasAnomaly(domain.AnomalyAbnormalExit),
			NegativeResult:    status == researchv1.RunStatusNegative,
			Interrupted:       status == researchv1.RunStatusInterrupted,
			HasNaN:            run.HasAnomaly(domain.AnomalyNaNMetric),
			DataLeakSuspected: run.HasAnomaly(domain.AnomalyDataLeakageFailed),
		}
		if run.HasAnomaly(domain.AnomalyMissingFile) {
			flags.Notes = append(flags.Notes, "Missing expected artifact file")
		}
		cells := make(map[string]researchv1.MetricCell)
		for _, sample := range samplesByRun[run.RunID] {
			var cell researchv1.MetricCell
			if sample.IsNaN || math.IsNaN(sample.Value) || math.IsInf(sample.Value, 0) {
				flags.HasNaN = true
				cell = researchv1.NewMetricCell(math.NaN(), sample.Unit, nil, true)
			} else {
				cell = researchv1.NewMetricCell(sample.Value, sample.Unit, nil, true)
			}
			cells[sample.Name] = cell
		}
		rows = append(rows, researchv1.ComparisonRow{
			RowIndex:         i,
			RunID:            run.RunID,
			ExperimentSpecID: run.SpecID,
			Label:            run.RunID,
			Status:           status,
			IsBaseline:       run.IsBaseline,
			Cells:            cells,
			Flags:            flags,
			CreatedAt:        run.StartedAt,
		})
	}
	ts.SetRows(rows)
}

// SetBaseline designates runID as the comparison baseline. Baseline deltas are
// evaluated lazily on the O(visible_rows) viewport window without scanning all
// 10k rows' cells.
func (ts *TableState) SetBaseline(runID string) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return
	}
	ts.baselineRunID = runID
	ts.refreshBaselineLocked()
	ts.windowDirty = true
	cb := ts.onSetBaseline
	ts.mu.Unlock()
	ts.bump()
	if cb != nil {
		cb(runID)
	}
}

// SelectRow marks runID as selected.
func (ts *TableState) SelectRow(runID string) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return
	}
	ts.selectedRunID = runID
	ts.windowDirty = true
	cb := ts.onSelectRow
	ts.mu.Unlock()
	ts.bump()
	if cb != nil {
		cb(runID)
	}
}

// SetSort sorts the virtualized row index by column key and direction.
func (ts *TableState) SetSort(columnKey string, desc bool) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return
	}
	ts.sortBy = columnKey
	ts.sortDesc = desc
	ts.rebuildIndexLocked()
	ts.mu.Unlock()
	ts.bump()
}

// SetFilter updates row filtering without mutating the permanent run catalog.
func (ts *TableState) SetFilter(filter TableFilter) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return
	}
	ts.filter = filter
	ts.viewport.ScrollY = 0
	ts.rebuildIndexLocked()
	ts.mu.Unlock()
	ts.bump()
}

// SetViewport updates scroll offset and visible viewport height in logical DIPs.
func (ts *TableState) SetViewport(scrollY, viewportHeight, rowHeight float32) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return
	}
	if rowHeight > 0 {
		ts.viewport.RowHeight = rowHeight
	}
	if viewportHeight > 0 {
		ts.viewport.ViewportHeight = viewportHeight
	}
	if scrollY < 0 {
		scrollY = 0
	}
	maxScroll := ts.maxScrollLocked()
	if scrollY > maxScroll {
		scrollY = maxScroll
	}
	ts.viewport.ScrollY = scrollY
	ts.windowDirty = true
	ts.mu.Unlock()
	ts.bump()
}

// ScrollToRow moves the virtualized viewport so rowIdx is at the top of the view.
func (ts *TableState) ScrollToRow(rowIdx int) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return
	}
	if rowIdx < 0 {
		rowIdx = 0
	}
	if n := len(ts.filteredIdx); n > 0 && rowIdx >= n {
		rowIdx = n - 1
	}
	scrollY := float32(rowIdx) * ts.viewport.RowHeight
	maxScroll := ts.maxScrollLocked()
	if scrollY > maxScroll {
		scrollY = maxScroll
	}
	ts.viewport.ScrollY = scrollY
	ts.windowDirty = true
	ts.mu.Unlock()
	ts.bump()
}

// TotalRows returns the number of rows currently passing filters.
func (ts *TableState) TotalRows() int {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return len(ts.filteredIdx)
}

// VisibleRange returns the half-open [start, end) row index range rendered in
// the current viewport (bounded by researchv1.MaxTableWindowLimit).
func (ts *TableState) VisibleRange() (start, end int) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.visibleRangeLocked()
}

// VisibleRows returns the materialized O(visible_rows) slice for the current
// viewport, computing baseline deltas and semantic badges only for these rows.
func (ts *TableState) VisibleRows() []VisibleRowView {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.ensureWindowLocked()
	out := make([]VisibleRowView, len(ts.cachedWindow))
	copy(out, ts.cachedWindow)
	return out
}

// VisibleWindow constructs a validated protocol/researchv1.ComparisonTableWindow
// representing the active virtualized slice.
func (ts *TableState) VisibleWindow() (researchv1.ComparisonTableWindow, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.ensureWindowLocked()

	limit := len(ts.cachedWindow)
	if limit <= 0 {
		limit = researchv1.DefaultTableWindowLimit
	}
	if limit > researchv1.MaxTableWindowLimit {
		limit = researchv1.MaxTableWindowLimit
	}
	rows := make([]researchv1.ComparisonRow, len(ts.cachedWindow))
	for i, rv := range ts.cachedWindow {
		row := rv.Row
		row.RowIndex = ts.cachedStart + i
		rows[i] = row
	}
	cols := make([]researchv1.ComparisonColumn, len(ts.columns))
	copy(cols, ts.columns)
	if len(cols) == 0 {
		cols = []researchv1.ComparisonColumn{
			{Key: "run_id", Label: "Run", Kind: researchv1.ColumnText},
		}
	}

	win := researchv1.ComparisonTableWindow{
		Version:       researchv1.Version1,
		SchemaVersion: researchv1.SchemaVersion,
		TableID:       ts.tableID,
		BaselineRunID: ts.baselineRunID,
		TotalRows:     len(ts.filteredIdx),
		Offset:        ts.cachedStart,
		Limit:         limit,
		SortBy:        ts.sortBy,
		SortDesc:      ts.sortDesc,
		Columns:       cols,
		Rows:          rows,
	}
	if err := win.Validate(); err != nil {
		return researchv1.ComparisonTableWindow{}, err
	}
	return win, nil
}

// CachedWindowLen reports how many rows are currently materialized in memory.
func (ts *TableState) CachedWindowLen() int {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return len(ts.cachedWindow)
}

// Release clears cached viewport rows and optionally drops catalog buffers.
func (ts *TableState) Release(dropCatalog bool) int {
	ts.mu.Lock()
	released := len(ts.cachedWindow)
	ts.cachedWindow = nil
	ts.cachedStart = 0
	ts.cachedEnd = 0
	ts.windowDirty = true
	if dropCatalog {
		ts.closed = true
		ts.allRows = nil
		ts.filteredIdx = nil
		ts.baselineVals = nil
	}
	ts.mu.Unlock()
	return released
}

func (ts *TableState) visibleRangeLocked() (int, int) {
	total := len(ts.filteredIdx)
	if total == 0 {
		return 0, 0
	}
	rowH := ts.viewport.RowHeight
	if rowH <= 0 {
		rowH = defaultRowHeightDIP
	}
	viewH := ts.viewport.ViewportHeight
	if viewH <= 0 {
		viewH = defaultViewportHeightDIP
	}
	overscan := ts.viewport.Overscan
	if overscan < 0 {
		overscan = 0
	}

	firstVisible := int(math.Floor(float64(ts.viewport.ScrollY / rowH)))
	visibleCount := int(math.Ceil(float64(viewH/rowH))) + 1
	start := max(firstVisible-overscan, 0)
	end := min(firstVisible+visibleCount+overscan, total)
	if end-start > researchv1.MaxTableWindowLimit {
		end = start + researchv1.MaxTableWindowLimit
	}
	if start > end {
		start = end
	}
	return start, end
}

func (ts *TableState) ensureWindowLocked() {
	start, end := ts.visibleRangeLocked()
	if !ts.windowDirty && start == ts.cachedStart && end == ts.cachedEnd {
		return
	}
	count := max(end-start, 0)
	win := make([]VisibleRowView, 0, count)
	for pos := start; pos < end; pos++ {
		raw := ts.allRows[ts.filteredIdx[pos]]
		row := ts.materializeRowLocked(raw, pos)
		win = append(win, VisibleRowView{
			Row:        row,
			Badges:     BuildRowBadges(row),
			Cells:      ts.formatRowCellsLocked(row),
			IsSelected: row.RunID == ts.selectedRunID && ts.selectedRunID != "",
		})
	}
	ts.cachedWindow = win
	ts.cachedStart = start
	ts.cachedEnd = end
	ts.windowDirty = false
}

func (ts *TableState) materializeRowLocked(raw researchv1.ComparisonRow, pos int) researchv1.ComparisonRow {
	row := raw
	row.RowIndex = pos
	row.IsBaseline = ts.baselineRunID != "" && row.RunID == ts.baselineRunID
	if len(raw.Cells) > 0 {
		cells := make(map[string]researchv1.MetricCell, len(raw.Cells))
		for k, cell := range raw.Cells {
			if cell.FormatHint == "" {
				cell.FormatHint = researchv1.NumberFormatTabular
			}
			if !cell.IsNaN && !cell.IsInf && !cell.Missing && cell.Value != nil {
				if baseVal, ok := ts.baselineVals[k]; ok && !row.IsBaseline {
					col := ts.colByKey[k]
					higherIsBetter := true
					if col.HigherIsBetter != nil {
						higherIsBetter = *col.HigherIsBetter
					}
					cell = researchv1.NewMetricCell(*cell.Value, cell.Unit, &baseVal, higherIsBetter)
				}
			}
			cells[k] = cell
		}
		row.Cells = cells
	}
	normalizeRowFlags(&row)
	return row
}

func (ts *TableState) formatRowCellsLocked(row researchv1.ComparisonRow) map[string]CellDisplay {
	out := make(map[string]CellDisplay, len(row.Cells))
	for k, cell := range row.Cells {
		out[k] = FormatCellDisplay(k, cell, row.IsBaseline)
	}
	return out
}

func (ts *TableState) refreshBaselineLocked() {
	ts.baselineVals = make(map[string]float64)
	if ts.baselineRunID == "" {
		return
	}
	for _, r := range ts.allRows {
		if r.RunID != ts.baselineRunID {
			continue
		}
		for k, cell := range r.Cells {
			if !cell.IsNaN && !cell.IsInf && !cell.Missing && cell.Value != nil && isFiniteVal(*cell.Value) {
				ts.baselineVals[k] = *cell.Value
			}
		}
		break
	}
}

func (ts *TableState) rebuildIndexLocked() {
	q := strings.ToLower(strings.TrimSpace(ts.filter.Query))
	idx := make([]int, 0, len(ts.allRows))
	for i, r := range ts.allRows {
		if ts.filter.Status != "" && r.Status != ts.filter.Status {
			continue
		}
		if ts.filter.OnlyAnomalies && !r.Flags.Any() {
			continue
		}
		if q != "" {
			if !strings.Contains(strings.ToLower(r.RunID), q) &&
				!strings.Contains(strings.ToLower(r.Label), q) &&
				!strings.Contains(strings.ToLower(r.HypothesisID), q) {
				continue
			}
		}
		idx = append(idx, i)
	}

	if ts.sortBy != "" {
		sortKey := ts.sortBy
		desc := ts.sortDesc
		sort.SliceStable(idx, func(a, b int) bool {
			ra := ts.allRows[idx[a]]
			rb := ts.allRows[idx[b]]
			cmp := compareRows(ra, rb, sortKey)
			if cmp == 0 {
				cmp = strings.Compare(ra.RunID, rb.RunID)
			}
			if desc {
				return cmp > 0
			}
			return cmp < 0
		})
	}

	ts.filteredIdx = idx
	ts.windowDirty = true
}

func (ts *TableState) maxScrollLocked() float32 {
	totalH := float32(len(ts.filteredIdx)) * ts.viewport.RowHeight
	if totalH <= ts.viewport.ViewportHeight {
		return 0
	}
	return totalH - ts.viewport.ViewportHeight
}

func (ts *TableState) bump() {
	ts.revision.Update(func(v uint64) uint64 { return v + 1 })
}

// BuildRowBadges constructs explicit visual badges for baseline, failed,
// negative, interrupted, NaN/Inf, and data-leak flagged runs.
func BuildRowBadges(row researchv1.ComparisonRow) []RowBadge {
	var badges []RowBadge
	if row.IsBaseline {
		badges = append(badges, RowBadge{
			Kind: BadgeBaseline,
			Text: string(BadgeBaseline),
			Tone: kit.BadgeAccent,
		})
	}
	if row.Flags.Failed || row.Status == researchv1.RunStatusFailed {
		badges = append(badges, RowBadge{
			Kind: BadgeFailed,
			Text: string(BadgeFailed),
			Tone: kit.BadgeError,
		})
	}
	if row.Flags.NegativeResult || row.Status == researchv1.RunStatusNegative {
		badges = append(badges, RowBadge{
			Kind: BadgeNegative,
			Text: string(BadgeNegative),
			Tone: kit.BadgeWarning,
		})
	}
	if row.Flags.Interrupted || row.Status == researchv1.RunStatusInterrupted {
		badges = append(badges, RowBadge{
			Kind: BadgeInterrupted,
			Text: string(BadgeInterrupted),
			Tone: kit.BadgeWarning,
		})
	}
	if row.Flags.HasNaN || rowHasNonFiniteCell(row) {
		badges = append(badges, RowBadge{
			Kind: BadgeNaNInf,
			Text: string(BadgeNaNInf),
			Tone: kit.BadgeError,
		})
	}
	if row.Flags.DataLeakSuspected {
		badges = append(badges, RowBadge{
			Kind: BadgeDataLeak,
			Text: string(BadgeDataLeak),
			Tone: kit.BadgeError,
		})
	}
	return badges
}

// FormatCellDisplay formats a numeric metric cell and its baseline delta with
// OpenType "tnum" tabular numerals and semantic DeltaTone highlighting.
func FormatCellDisplay(colKey string, cell researchv1.MetricCell, isBaseline bool) CellDisplay {
	disp := CellDisplay{
		ColumnKey:  colKey,
		FormatHint: researchv1.NumberFormatTabular,
		DeltaTone:  DeltaToneNeutral,
	}
	if cell.IsNaN {
		disp.ValueText = "NaN"
		disp.DeltaText = "NaN"
		disp.DeltaTone = DeltaToneNonFinite
		disp.IsNonFinite = true
		return disp
	}
	if cell.IsInf {
		txt := cell.RawText
		if txt == "" {
			txt = "Inf"
		}
		disp.ValueText = txt
		disp.DeltaText = txt
		disp.DeltaTone = DeltaToneNonFinite
		disp.IsNonFinite = true
		return disp
	}
	if cell.Missing || cell.Value == nil {
		disp.ValueText = "\u2014"
		return disp
	}

	disp.ValueText = formatTabularNumber(*cell.Value, cell.Unit)
	if isBaseline {
		disp.DeltaText = "base"
		disp.DeltaTone = DeltaToneBaseline
		return disp
	}
	if cell.BaselineDelta != nil {
		d := *cell.BaselineDelta
		sign := "+"
		absD := d
		if d < 0 {
			sign = "\u2212"
			absD = -d
		}
		deltaStr := sign + formatTabularNumber(absD, "")
		if cell.BaselineDeltaPct != nil {
			pct := *cell.BaselineDeltaPct
			pSign := "+"
			absP := pct
			if pct < 0 {
				pSign = "\u2212"
				absP = -pct
			}
			deltaStr = fmt.Sprintf("%s (%s%.1f%%)", deltaStr, pSign, absP)
		}
		disp.DeltaText = deltaStr
		if d == 0 {
			disp.DeltaTone = DeltaToneNeutral
		} else if cell.Improved != nil {
			if *cell.Improved {
				disp.DeltaTone = DeltaToneImproved
			} else {
				disp.DeltaTone = DeltaToneRegressed
			}
		}
	}
	return disp
}

// DeltaColors resolves background and text colors strictly from DerivedPalette.
func DeltaColors(p theme.DerivedPalette, tone DeltaTone) (bg, fg theme.RGBA) {
	switch tone {
	case DeltaToneImproved:
		return p.Diff.AddedLine, p.StatusGreen
	case DeltaToneRegressed:
		return p.Diff.RemovedLine, p.StatusError
	case DeltaToneBaseline:
		return p.AccentOverlay, p.TextMain
	case DeltaToneNonFinite:
		return p.Diff.RemovedLine, p.StatusError
	default:
		return theme.RGBA{}, p.TextSub
	}
}

// RenderTable renders the virtualized experiment comparison table in native
// MyGo UI, creating UI elements strictly for the O(visible_rows) viewport window.
func RenderTable(state *TableState) ui.Element {
	if state == nil {
		state = NewTableState(TableConfig{})
	}

	root := ui.Column().Label("Experiment Comparison Table").Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		state.mu.Lock()
		t := state.tokens
		state.mu.Unlock()
		r := t.Ruler
		p := t.Palette
		return s.Of(
			s.Width(s.Fill),
			s.Gap(float32(r.ControlRadius)),
			s.Padding(float32(r.PanelRadius)),
			s.Radius(float32(r.PanelRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		)
	}))

	root.Children(func() {
		ui.Dynamic(func() {
			_ = state.revision.Get()
			state.mu.Lock()
			t := state.tokens
			cols := append([]researchv1.ComparisonColumn(nil), state.columns...)
			total := len(state.filteredIdx)
			baselineID := state.baselineRunID
			state.ensureWindowLocked()
			start, end := state.cachedStart, state.cachedEnd
			visible := append([]VisibleRowView(nil), state.cachedWindow...)
			state.mu.Unlock()

			r := t.Ruler
			p := t.Palette

			// Table summary bar with tabular row counts.
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(float32(r.PanelRadius)),
			).Children(func() {
				ui.Text("Experiments").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
				kit.TabularText(
					fmt.Sprintf("Showing %d\u2013%d of %d rows", start, end, total),
					kit.ApplyUIFont(t.UIFont),
					s.TextColor(kit.Color(p.TextSub)),
				)
				if baselineID != "" {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   "Baseline: " + baselineID,
						Tone:   kit.BadgeAccent,
					})
				}
			})

			// Column headers.
			ui.Row().Style(
				s.Width(s.Fill),
				s.Gap(float32(r.PanelRadius)),
				s.Padding(float32(r.ControlRadius), float32(r.PanelRadius)),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text("Run").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextSub)),
					s.Width(130),
				)
				for _, col := range cols {
					headerText := col.Label
					if col.Unit != "" {
						headerText = fmt.Sprintf("%s (%s)", col.Label, col.Unit)
					}
					ui.Text(headerText).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextSub)),
						s.Width(120),
					)
				}
				ui.Text("Flags").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextSub)),
					s.Grow(1),
				)
			})

			// Render strictly the O(visible_rows) slice.
			for _, rv := range visible {
				rowView := rv
				rowBg := p.Raw.Background
				if rowView.IsSelected {
					rowBg = p.Surface3
				}
				ui.Row().Label("Row "+rowView.Row.RunID).Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(float32(r.PanelRadius)),
					s.Padding(float32(r.ControlRadius), float32(r.PanelRadius)),
					s.Background(kit.Color(rowBg)),
					s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
					s.BorderColor(kit.Color(p.Outline)),
				).OnClick(func() {
					state.SelectRow(rowView.Row.RunID)
				}).Children(func() {
					kit.TabularText(
						rowView.Row.RunID,
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
						s.Width(130),
					)
					for _, col := range cols {
						cd, ok := rowView.Cells[col.Key]
						if !ok {
							kit.TabularText(
								"\u2014",
								kit.ApplyUIFont(t.UIFont),
								s.TextColor(kit.Color(p.TextHint)),
								s.Width(120),
							)
							continue
						}
						bg, fg := DeltaColors(p, cd.DeltaTone)
						ui.Column().Style(
							s.Width(120),
							s.Padding(2, 4),
							s.Radius(float32(r.ControlRadius)),
							s.Background(kit.Color(bg)),
						).Children(func() {
							valCol := p.TextMain
							if cd.IsNonFinite {
								valCol = p.StatusError
							}
							kit.TabularText(
								cd.ValueText,
								kit.ApplyUIFont(t.UIFont),
								s.TextColor(kit.Color(valCol)),
							)
							if cd.DeltaText != "" {
								kit.TabularText(
									cd.DeltaText,
									kit.ApplyUIFont(t.UIFont),
									s.TextColor(kit.Color(fg)),
								)
							}
						})
					}
					ui.Row().Style(
						s.Grow(1),
						s.Wrap(true),
						s.Gap(float32(r.ControlRadius)),
						s.Align(s.Center),
					).Children(func() {
						for _, b := range rowView.Badges {
							kit.Badge(kit.BadgeProps{
								Tokens:  t,
								Text:    b.Text,
								Tone:    b.Tone,
								Tabular: true,
							})
						}
					})
				})
			}
		})
	})

	return root
}

func normalizeViewport(v ViewportMetrics) ViewportMetrics {
	if v.RowHeight <= 0 {
		v.RowHeight = defaultRowHeightDIP
	}
	if v.ViewportHeight <= 0 {
		v.ViewportHeight = defaultViewportHeightDIP
	}
	if v.Overscan <= 0 {
		v.Overscan = defaultOverscanRows
	}
	if v.ScrollY < 0 {
		v.ScrollY = 0
	}
	return v
}

func normalizeRowFlags(r *researchv1.ComparisonRow) {
	if r.Status == researchv1.RunStatusFailed {
		r.Flags.Failed = true
	}
	if r.Status == researchv1.RunStatusNegative {
		r.Flags.NegativeResult = true
	}
	if r.Status == researchv1.RunStatusInterrupted {
		r.Flags.Interrupted = true
	}
	if rowHasNonFiniteCell(*r) {
		r.Flags.HasNaN = true
	}
}

func rowHasNonFiniteCell(r researchv1.ComparisonRow) bool {
	for _, c := range r.Cells {
		if c.IsNaN || c.IsInf {
			return true
		}
	}
	return false
}

func mapDomainRunStatus(s domain.ResearchRunStatus) researchv1.RunOutcomeStatus {
	switch s {
	case domain.RunSucceeded:
		return researchv1.RunStatusSucceeded
	case domain.RunFailed:
		return researchv1.RunStatusFailed
	case domain.RunNegative:
		return researchv1.RunStatusNegative
	case domain.RunAborted:
		return researchv1.RunStatusInterrupted
	default:
		return researchv1.RunStatusRunning
	}
}

func compareRows(a, b researchv1.ComparisonRow, key string) int {
	switch key {
	case "run_id":
		return strings.Compare(a.RunID, b.RunID)
	case "label":
		return strings.Compare(a.Label, b.Label)
	case "status":
		return strings.Compare(string(a.Status), string(b.Status))
	case "created_at":
		if a.CreatedAt.Before(b.CreatedAt) {
			return -1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return 1
		}
		return 0
	}
	ca, okA := a.Cells[key]
	cb, okB := b.Cells[key]
	validA := okA && !ca.IsNaN && !ca.IsInf && !ca.Missing && ca.Value != nil
	validB := okB && !cb.IsNaN && !cb.IsInf && !cb.Missing && cb.Value != nil
	if !validA && !validB {
		return 0
	}
	if !validA {
		return -1
	}
	if !validB {
		return 1
	}
	if *ca.Value < *cb.Value {
		return -1
	}
	if *ca.Value > *cb.Value {
		return 1
	}
	return 0
}

func formatTabularNumber(v float64, unit string) string {
	if !isFiniteVal(v) {
		return "NaN"
	}
	if v == 0 {
		v = 0
	}
	absV := math.Abs(v)
	var num string
	switch {
	case absV == 0:
		num = "0.00"
	case absV >= 1e5 || absV < 1e-3:
		num = strconv.FormatFloat(v, 'e', 2, 64)
	case absV >= 100:
		num = strconv.FormatFloat(v, 'f', 1, 64)
	case absV >= 1:
		num = strconv.FormatFloat(v, 'f', 3, 64)
	default:
		num = strconv.FormatFloat(v, 'f', 4, 64)
	}
	if unit != "" {
		return num + " " + unit
	}
	return num
}

func isFiniteVal(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func resolveTokensOrDefault(tokens kit.Tokens) kit.Tokens {
	if tokens.Palette.Raw.Background.A == 0 && tokens.Palette.Raw.Foreground.A == 0 {
		return kit.TokensFromTheme(theme.Default(), tokens.UIFont, tokens.TerminalFont)
	}
	return kit.ResolveTokens(tokens)
}
