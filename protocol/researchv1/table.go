package researchv1

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Table and KPI validation errors.
var (
	ErrInvalidComparisonTable = errors.New("researchv1: invalid comparison table")
	ErrInvalidResearchKPI     = errors.New("researchv1: invalid research kpi")
)

// NumberFormatTabular is the required OpenType tabular-numerals hint for
// aligned numeric experiment columns and cells.
const NumberFormatTabular = "tnum"

// Virtualized experiment comparison table sizing bounds.
const (
	TargetVirtualizedRowCapacity = 10000
	DefaultTableWindowLimit      = 100
	MaxTableWindowLimit          = 500
)

// ColumnKind classifies a comparison table column.
type ColumnKind string

const (
	ColumnText      ColumnKind = "text"
	ColumnMetric    ColumnKind = "metric"
	ColumnDelta     ColumnKind = "delta"
	ColumnStatus    ColumnKind = "status"
	ColumnFlag      ColumnKind = "flag"
	ColumnTimestamp ColumnKind = "timestamp"
)

// Valid reports whether k is a supported column kind.
func (k ColumnKind) Valid() bool {
	switch k {
	case ColumnText, ColumnMetric, ColumnDelta, ColumnStatus, ColumnFlag, ColumnTimestamp:
		return true
	}
	return false
}

// RequiresTabularNums reports whether columns of kind k must use "tnum".
func (k ColumnKind) RequiresTabularNums() bool {
	return k == ColumnMetric || k == ColumnDelta
}

// RunOutcomeStatus classifies a run's outcome in the comparison table.
type RunOutcomeStatus string

const (
	RunStatusRunning     RunOutcomeStatus = "running"
	RunStatusSucceeded   RunOutcomeStatus = "succeeded"
	RunStatusFailed      RunOutcomeStatus = "failed"
	RunStatusNegative    RunOutcomeStatus = "negative"
	RunStatusInterrupted RunOutcomeStatus = "interrupted"
)

// Valid reports whether s is a known run outcome status.
func (s RunOutcomeStatus) Valid() bool {
	switch s {
	case RunStatusRunning, RunStatusSucceeded, RunStatusFailed, RunStatusNegative, RunStatusInterrupted:
		return true
	}
	return false
}

// ComparisonColumn defines one column in the virtualized experiment table.
type ComparisonColumn struct {
	Key            string     `json:"key"`
	Label          string     `json:"label"`
	Kind           ColumnKind `json:"kind"`
	Unit           string     `json:"unit,omitempty"`
	FormatHint     string     `json:"format_hint,omitempty"`
	HigherIsBetter *bool      `json:"higher_is_better,omitempty"`
	Sortable       bool       `json:"sortable,omitempty"`
	Pinned         bool       `json:"pinned,omitempty"`
}

// Validate checks column metadata and enforces "tnum" on numeric columns.
func (c ComparisonColumn) Validate() error {
	if strings.TrimSpace(c.Key) == "" {
		return fmt.Errorf("%w: column key is required", ErrInvalidComparisonTable)
	}
	if strings.TrimSpace(c.Label) == "" {
		return fmt.Errorf("%w: column %q label is required", ErrInvalidComparisonTable, c.Key)
	}
	if !c.Kind.Valid() {
		return fmt.Errorf("%w: column %q unsupported kind %q", ErrInvalidComparisonTable, c.Key, c.Kind)
	}
	if c.Kind.RequiresTabularNums() && c.FormatHint != NumberFormatTabular {
		return fmt.Errorf(
			"%w: numeric column %q must set format_hint=%q",
			ErrInvalidComparisonTable, c.Key, NumberFormatTabular,
		)
	}
	return nil
}

// RowFlags surfaces negative, failed, non-finite, and data-leak signals
// explicitly so failed or suspicious runs are never silently hidden.
type RowFlags struct {
	Failed            bool     `json:"failed,omitempty"`
	NegativeResult    bool     `json:"negative_result,omitempty"`
	HasNaN            bool     `json:"has_nan,omitempty"`
	DataLeakSuspected bool     `json:"data_leak_suspected,omitempty"`
	Interrupted       bool     `json:"interrupted,omitempty"`
	Notes             []string `json:"notes,omitempty"`
}

// Any reports whether any anomaly or non-success flag is active.
func (f RowFlags) Any() bool {
	return f.Failed || f.NegativeResult || f.HasNaN || f.DataLeakSuspected || f.Interrupted
}

// MetricCell holds one numeric metric value and its computed delta against the
// active baseline run. Non-finite values are represented via IsNaN / IsInf with
// Value set to nil so JSON encoding remains lossless and valid.
type MetricCell struct {
	Value            *float64 `json:"value,omitempty"`
	RawText          string   `json:"raw_text,omitempty"`
	Unit             string   `json:"unit,omitempty"`
	FormatHint       string   `json:"format_hint"`
	BaselineDelta    *float64 `json:"baseline_delta,omitempty"`
	BaselineDeltaPct *float64 `json:"baseline_delta_pct,omitempty"`
	Improved         *bool    `json:"improved,omitempty"`
	IsNaN            bool     `json:"is_nan,omitempty"`
	IsInf            bool     `json:"is_inf,omitempty"`
	Missing          bool     `json:"missing,omitempty"`
}

// NewMetricCell constructs a MetricCell with "tnum" formatting and optional
// baseline delta computation. Non-finite inputs set IsNaN/IsInf automatically.
func NewMetricCell(value float64, unit string, baseline *float64, higherIsBetter bool) MetricCell {
	cell := MetricCell{
		Unit:       unit,
		FormatHint: NumberFormatTabular,
	}
	if math.IsNaN(value) {
		cell.IsNaN = true
		cell.RawText = "NaN"
		return cell
	}
	if math.IsInf(value, 0) {
		cell.IsInf = true
		if math.IsInf(value, 1) {
			cell.RawText = "+Inf"
		} else {
			cell.RawText = "-Inf"
		}
		return cell
	}
	v := value
	cell.Value = &v
	if baseline != nil && isFinite(*baseline) {
		delta := value - *baseline
		cell.BaselineDelta = &delta
		if *baseline != 0 {
			pct := (delta / math.Abs(*baseline)) * 100.0
			if isFinite(pct) {
				cell.BaselineDeltaPct = &pct
			}
		}
		improved := (higherIsBetter && delta > 0) || (!higherIsBetter && delta < 0)
		cell.Improved = &improved
	}
	return cell
}

// Validate checks MetricCell numeric finiteness and "tnum" formatting hint.
func (m MetricCell) Validate() error {
	if m.FormatHint != NumberFormatTabular {
		return fmt.Errorf("%w: metric cell must use format_hint=%q", ErrInvalidComparisonTable, NumberFormatTabular)
	}
	if m.IsNaN || m.IsInf || m.Missing {
		if m.Value != nil {
			return fmt.Errorf("%w: non-finite or missing metric cell must omit numeric value", ErrInvalidComparisonTable)
		}
		return nil
	}
	if m.Value != nil && !isFinite(*m.Value) {
		return fmt.Errorf("%w: metric cell value must be finite", ErrInvalidComparisonTable)
	}
	if m.BaselineDelta != nil && !isFinite(*m.BaselineDelta) {
		return fmt.Errorf("%w: baseline_delta must be finite", ErrInvalidComparisonTable)
	}
	if m.BaselineDeltaPct != nil && !isFinite(*m.BaselineDeltaPct) {
		return fmt.Errorf("%w: baseline_delta_pct must be finite", ErrInvalidComparisonTable)
	}
	return nil
}

// ComparisonRow is one experiment run row inside a virtualized table window.
type ComparisonRow struct {
	RowIndex         int                   `json:"row_index"`
	RunID            string                `json:"run_id"`
	ExperimentSpecID string                `json:"experiment_spec_id"`
	HypothesisID     string                `json:"hypothesis_id"`
	Label            string                `json:"label"`
	Status           RunOutcomeStatus      `json:"status"`
	IsBaseline       bool                  `json:"is_baseline,omitempty"`
	Cells            map[string]MetricCell `json:"cells,omitempty"`
	Flags            RowFlags              `json:"flags"`
	CreatedAt        time.Time             `json:"created_at"`
}

// Validate checks row identity, status, cells, and consistency between NaN cells
// and RowFlags.HasNaN.
func (r ComparisonRow) Validate() error {
	if r.RowIndex < 0 {
		return fmt.Errorf("%w: row_index %d must be >= 0", ErrInvalidComparisonTable, r.RowIndex)
	}
	if strings.TrimSpace(r.RunID) == "" {
		return fmt.Errorf("%w: row %d missing run_id", ErrInvalidComparisonTable, r.RowIndex)
	}
	if !r.Status.Valid() {
		return fmt.Errorf("%w: row %q invalid status %q", ErrInvalidComparisonTable, r.RunID, r.Status)
	}
	if r.Status == RunStatusFailed && !r.Flags.Failed {
		return fmt.Errorf("%w: failed run %q must set flags.failed=true", ErrInvalidComparisonTable, r.RunID)
	}
	if r.Status == RunStatusNegative && !r.Flags.NegativeResult {
		return fmt.Errorf("%w: negative run %q must set flags.negative_result=true", ErrInvalidComparisonTable, r.RunID)
	}
	if r.Status == RunStatusInterrupted && !r.Flags.Interrupted {
		return fmt.Errorf("%w: interrupted run %q must set flags.interrupted=true", ErrInvalidComparisonTable, r.RunID)
	}
	for key, cell := range r.Cells {
		if err := cell.Validate(); err != nil {
			return fmt.Errorf("row %q cell %q: %w", r.RunID, key, err)
		}
		if (cell.IsNaN || cell.IsInf) && !r.Flags.HasNaN {
			return fmt.Errorf(
				"%w: row %q cell %q is non-finite but flags.has_nan is false",
				ErrInvalidComparisonTable, r.RunID, key,
			)
		}
	}
	return nil
}

// ComparisonTableWindow is a bounded virtualized viewport over a large
// experiment catalog (designed for 10,000+ rows without loading all rows into UI).
type ComparisonTableWindow struct {
	Version       uint8              `json:"version"`
	SchemaVersion string             `json:"schema_version"`
	TableID       string             `json:"table_id"`
	BaselineRunID string             `json:"baseline_run_id,omitempty"`
	TotalRows     int                `json:"total_rows"`
	Offset        int                `json:"offset"`
	Limit         int                `json:"limit"`
	SortBy        string             `json:"sort_by,omitempty"`
	SortDesc      bool               `json:"sort_desc,omitempty"`
	Columns       []ComparisonColumn `json:"columns"`
	Rows          []ComparisonRow    `json:"rows"`
}

// Validate checks virtualized window bounds, column contracts, and row integrity.
func (w ComparisonTableWindow) Validate() error {
	if w.Version != Version1 {
		return fmt.Errorf("%w: unsupported version %d", ErrInvalidComparisonTable, w.Version)
	}
	if w.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %q", ErrInvalidComparisonTable, w.SchemaVersion)
	}
	if strings.TrimSpace(w.TableID) == "" {
		return fmt.Errorf("%w: table_id is required", ErrInvalidComparisonTable)
	}
	if w.TotalRows < 0 {
		return fmt.Errorf("%w: total_rows must be >= 0", ErrInvalidComparisonTable)
	}
	if w.Offset < 0 {
		return fmt.Errorf("%w: offset must be >= 0", ErrInvalidComparisonTable)
	}
	if w.Limit <= 0 || w.Limit > MaxTableWindowLimit {
		return fmt.Errorf("%w: limit %d must be in [1, %d]", ErrInvalidComparisonTable, w.Limit, MaxTableWindowLimit)
	}
	if len(w.Rows) > w.Limit {
		return fmt.Errorf("%w: rows length %d exceeds window limit %d", ErrInvalidComparisonTable, len(w.Rows), w.Limit)
	}
	if w.TotalRows > 0 && w.Offset+len(w.Rows) > w.TotalRows {
		return fmt.Errorf(
			"%w: window [%d..%d) exceeds total_rows %d",
			ErrInvalidComparisonTable, w.Offset, w.Offset+len(w.Rows), w.TotalRows,
		)
	}
	if len(w.Columns) == 0 {
		return fmt.Errorf("%w: at least one column is required", ErrInvalidComparisonTable)
	}
	colKeys := make(map[string]struct{}, len(w.Columns))
	for _, col := range w.Columns {
		if err := col.Validate(); err != nil {
			return err
		}
		if _, dup := colKeys[col.Key]; dup {
			return fmt.Errorf("%w: duplicate column key %q", ErrInvalidComparisonTable, col.Key)
		}
		colKeys[col.Key] = struct{}{}
	}
	if w.SortBy != "" {
		if _, ok := colKeys[w.SortBy]; !ok {
			return fmt.Errorf("%w: sort_by %q does not match any column", ErrInvalidComparisonTable, w.SortBy)
		}
	}
	seenRuns := make(map[string]struct{}, len(w.Rows))
	for i, row := range w.Rows {
		if err := row.Validate(); err != nil {
			return err
		}
		if row.RowIndex != w.Offset+i {
			return fmt.Errorf(
				"%w: row %q has row_index %d, want %d",
				ErrInvalidComparisonTable, row.RunID, row.RowIndex, w.Offset+i,
			)
		}
		if _, dup := seenRuns[row.RunID]; dup {
			return fmt.Errorf("%w: duplicate run_id %q in window", ErrInvalidComparisonTable, row.RunID)
		}
		seenRuns[row.RunID] = struct{}{}
	}
	return nil
}

// ResearchKPICounters stores the raw auditable counters used to compute the 5
// canonical NeoWarp research KPIs.
type ResearchKPICounters struct {
	ReproducedBaselines    int     `json:"reproduced_baselines"`
	AttemptedBaselines     int     `json:"attempted_baselines"`
	FullyReproducedRuns    int     `json:"fully_reproduced_runs"`
	AuditedRuns            int     `json:"audited_runs"`
	ValidConclusions       int     `json:"valid_conclusions"`
	BudgetUnitsSpent       float64 `json:"budget_units_spent"`
	BudgetUnitLabel        string  `json:"budget_unit_label"`
	RecoveredFaults        int     `json:"recovered_faults"`
	TotalFaults            int     `json:"total_faults"`
	HumanInterventionCount int     `json:"human_intervention_count"`
}

// Validate checks counter bounds and denominator invariants.
func (c ResearchKPICounters) Validate() error {
	switch {
	case c.ReproducedBaselines < 0 || c.AttemptedBaselines < 0 || c.ReproducedBaselines > c.AttemptedBaselines:
		return fmt.Errorf("%w: invalid baseline reproduction counters", ErrInvalidResearchKPI)
	case c.FullyReproducedRuns < 0 || c.AuditedRuns < 0 || c.FullyReproducedRuns > c.AuditedRuns:
		return fmt.Errorf("%w: invalid full reproducibility counters", ErrInvalidResearchKPI)
	case c.ValidConclusions < 0:
		return fmt.Errorf("%w: valid_conclusions must be >= 0", ErrInvalidResearchKPI)
	case !isFinite(c.BudgetUnitsSpent) || c.BudgetUnitsSpent < 0:
		return fmt.Errorf("%w: budget_units_spent must be finite and >= 0", ErrInvalidResearchKPI)
	case strings.TrimSpace(c.BudgetUnitLabel) == "":
		return fmt.Errorf("%w: budget_unit_label is required", ErrInvalidResearchKPI)
	case c.RecoveredFaults < 0 || c.TotalFaults < 0 || c.RecoveredFaults > c.TotalFaults:
		return fmt.Errorf("%w: invalid fault recovery counters", ErrInvalidResearchKPI)
	case c.HumanInterventionCount < 0:
		return fmt.Errorf("%w: human_intervention_count must be >= 0", ErrInvalidResearchKPI)
	}
	return nil
}

// ResearchKPIReport captures the 5 frozen research quality and reliability KPIs.
type ResearchKPIReport struct {
	Version                       uint8               `json:"version"`
	SchemaVersion                 string              `json:"schema_version"`
	BaselineReproductionRate      float64             `json:"baseline_reproduction_rate"`
	FullReproducibilityRatio      float64             `json:"full_reproducibility_ratio"`
	ValidConclusionsPerBudgetUnit float64             `json:"valid_conclusions_per_budget_unit"`
	FaultRecoveryRatio            float64             `json:"fault_recovery_ratio"`
	HumanInterventionCount        int                 `json:"human_intervention_count"`
	BudgetUnitLabel               string              `json:"budget_unit_label"`
	Counters                      ResearchKPICounters `json:"counters"`
	ComputedAt                    time.Time           `json:"computed_at"`
}

// ComputeResearchKPIs validates raw counters and derives all 5 research KPIs.
// Zero denominators yield 0.0 cleanly (never NaN or Inf).
func ComputeResearchKPIs(counters ResearchKPICounters, computedAt time.Time) (ResearchKPIReport, error) {
	if err := counters.Validate(); err != nil {
		return ResearchKPIReport{}, err
	}
	report := ResearchKPIReport{
		Version:                Version1,
		SchemaVersion:          SchemaVersion,
		HumanInterventionCount: counters.HumanInterventionCount,
		BudgetUnitLabel:        counters.BudgetUnitLabel,
		Counters:               counters,
		ComputedAt:             computedAt,
	}
	if counters.AttemptedBaselines > 0 {
		report.BaselineReproductionRate = float64(counters.ReproducedBaselines) / float64(counters.AttemptedBaselines)
	}
	if counters.AuditedRuns > 0 {
		report.FullReproducibilityRatio = float64(counters.FullyReproducedRuns) / float64(counters.AuditedRuns)
	}
	if counters.BudgetUnitsSpent > 0 {
		report.ValidConclusionsPerBudgetUnit = float64(counters.ValidConclusions) / counters.BudgetUnitsSpent
	}
	if counters.TotalFaults > 0 {
		report.FaultRecoveryRatio = float64(counters.RecoveredFaults) / float64(counters.TotalFaults)
	}
	if err := report.Validate(); err != nil {
		return ResearchKPIReport{}, err
	}
	return report, nil
}

// Validate verifies all 5 KPIs are finite and within their canonical domains.
func (r ResearchKPIReport) Validate() error {
	if r.Version != Version1 {
		return fmt.Errorf("%w: unsupported version %d", ErrInvalidResearchKPI, r.Version)
	}
	if r.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %q", ErrInvalidResearchKPI, r.SchemaVersion)
	}
	if !isUnitRatio(r.BaselineReproductionRate) {
		return fmt.Errorf("%w: baseline_reproduction_rate must be in [0,1]", ErrInvalidResearchKPI)
	}
	if !isUnitRatio(r.FullReproducibilityRatio) {
		return fmt.Errorf("%w: full_reproducibility_ratio must be in [0,1]", ErrInvalidResearchKPI)
	}
	if !isFinite(r.ValidConclusionsPerBudgetUnit) || r.ValidConclusionsPerBudgetUnit < 0 {
		return fmt.Errorf("%w: valid_conclusions_per_budget_unit must be finite and >= 0", ErrInvalidResearchKPI)
	}
	if !isUnitRatio(r.FaultRecoveryRatio) {
		return fmt.Errorf("%w: fault_recovery_ratio must be in [0,1]", ErrInvalidResearchKPI)
	}
	if r.HumanInterventionCount < 0 {
		return fmt.Errorf("%w: human_intervention_count must be >= 0", ErrInvalidResearchKPI)
	}
	if strings.TrimSpace(r.BudgetUnitLabel) == "" {
		return fmt.Errorf("%w: budget_unit_label is required", ErrInvalidResearchKPI)
	}
	return r.Counters.Validate()
}

func isUnitRatio(v float64) bool {
	return isFinite(v) && v >= 0 && v <= 1
}
