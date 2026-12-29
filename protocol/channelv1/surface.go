package channelv1

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// SurfaceStatus represents the high-level health/lifecycle state of a surface.
type SurfaceStatus string

const (
	StatusRunning SurfaceStatus = "running"
	StatusOK      SurfaceStatus = "ok"
	StatusWarn    SurfaceStatus = "warn"
	StatusError   SurfaceStatus = "error"
	StatusPaused  SurfaceStatus = "paused"
)

// Valid reports whether s is a supported SurfaceStatus value.
func (s SurfaceStatus) Valid() bool {
	switch s {
	case StatusRunning, StatusOK, StatusWarn, StatusError, StatusPaused:
		return true
	default:
		return false
	}
}

// BlockKind identifies the concrete payload carried by a SurfaceBlock.
type BlockKind string

const (
	BlockMetricRow      BlockKind = "metric_row"
	BlockProgress       BlockKind = "progress"
	BlockMarkdown       BlockKind = "markdown"
	BlockCollapsible    BlockKind = "collapsible"
	BlockTable          BlockKind = "table"
	BlockChart          BlockKind = "chart"
	BlockVisualFallback BlockKind = "visual_fallback"
	BlockForm           BlockKind = "form"
	BlockActions        BlockKind = "actions"
)

// Valid reports whether k is a supported SurfaceBlock kind.
func (k BlockKind) Valid() bool {
	switch k {
	case BlockMetricRow, BlockProgress, BlockMarkdown, BlockCollapsible,
		BlockTable, BlockChart, BlockVisualFallback, BlockForm, BlockActions:
		return true
	default:
		return false
	}
}

// SurfaceSnapshot is the platform-agnostic declarative UI intermediate representation.
type SurfaceSnapshot struct {
	SurfaceID   string         `json:"surface_id"`
	Title       string         `json:"title"`
	Subtitle    string         `json:"subtitle,omitempty"`
	Status      SurfaceStatus  `json:"status"`
	Revision    int64          `json:"revision"`
	UpdatedAt   string         `json:"updated_at"`
	ContentHash string         `json:"content_hash,omitempty"`
	Blocks      []SurfaceBlock `json:"blocks,omitempty"`
}

// SurfaceBlock represents one typed, stably identified block in a SurfaceSnapshot.
type SurfaceBlock struct {
	NodeID      string               `json:"node_id"`
	Kind        BlockKind            `json:"kind"`
	Metrics     []MetricItem         `json:"metrics,omitempty"`
	Progress    *ProgressBlock       `json:"progress,omitempty"`
	Markdown    *MarkdownBlock       `json:"markdown,omitempty"`
	Collapsible *CollapsibleBlock    `json:"collapsible,omitempty"`
	Table       *TableBlock          `json:"table,omitempty"`
	Chart       *ChartBlock          `json:"chart,omitempty"`
	Visual      *VisualFallbackBlock `json:"visual,omitempty"`
	Form        *FormBlock           `json:"form,omitempty"`
	Actions     *ActionsBlock        `json:"actions,omitempty"`
}

// MetricItem describes a single KPI metric card inside a metric_row block.
type MetricItem struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Delta string `json:"delta,omitempty"`
	Tone  string `json:"tone,omitempty"`
}

// ProgressBlock describes completion progress and optional ETA metadata.
type ProgressBlock struct {
	Label   string  `json:"label,omitempty"`
	Percent float64 `json:"percent"`
	Current float64 `json:"current,omitempty"`
	Total   float64 `json:"total,omitempty"`
	Unit    string  `json:"unit,omitempty"`
	ETA     string  `json:"eta,omitempty"`
}

// MarkdownBlock holds normalized Markdown content with an optional semantic tone.
type MarkdownBlock struct {
	Text string `json:"text"`
	Tone string `json:"tone,omitempty"`
}

// CollapsibleBlock wraps child blocks behind a toggleable section header.
type CollapsibleBlock struct {
	Title    string         `json:"title"`
	Expanded bool           `json:"expanded,omitempty"`
	Children []SurfaceBlock `json:"children,omitempty"`
}

// TableColumn defines one column header in a TableBlock.
type TableColumn struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Align string `json:"align,omitempty"`
}

// TableBlock holds tabular rows and total row count metadata.
type TableBlock struct {
	Title     string        `json:"title,omitempty"`
	Columns   []TableColumn `json:"columns"`
	Rows      [][]string    `json:"rows"`
	TotalRows int           `json:"total_rows,omitempty"`
}

// ChartPoint represents one numeric data point in a chart series.
type ChartPoint struct {
	X     any     `json:"x"`
	Y     float64 `json:"y"`
	Alert bool    `json:"alert,omitempty"`
	Label string  `json:"label,omitempty"`
}

// ChartSeries holds a named series of chart points.
type ChartSeries struct {
	Name   string       `json:"name"`
	Points []ChartPoint `json:"points"`
	Color  string       `json:"color,omitempty"`
}

// ChartBlock represents a chart specification and its evaluated data series.
type ChartBlock struct {
	ChartType string        `json:"chart_type"`
	Title     string        `json:"title,omitempty"`
	XLabel    string        `json:"x_label,omitempty"`
	YLabel    string        `json:"y_label,omitempty"`
	Series    []ChartSeries `json:"series"`
}

// VisualFallbackBlock carries non-native visual sources for preview capture or text fallback.
type VisualFallbackBlock struct {
	Kind        string `json:"kind"`
	Title       string `json:"title,omitempty"`
	Source      string `json:"source"`
	SourceHash  string `json:"source_hash"`
	TextSummary string `json:"text_summary,omitempty"`
}

// FormField describes one interactive form input control.
type FormField struct {
	Name         string   `json:"name"`
	Label        string   `json:"label"`
	Type         string   `json:"type"`
	Placeholder  string   `json:"placeholder,omitempty"`
	DefaultValue any      `json:"default_value,omitempty"`
	Options      []string `json:"options,omitempty"`
	Required     bool     `json:"required,omitempty"`
}

// FormBlock describes an interactive form and its target submission action.
type FormBlock struct {
	FormID      string      `json:"form_id"`
	Title       string      `json:"title,omitempty"`
	ActionID    string      `json:"action_id"`
	SubmitLabel string      `json:"submit_label,omitempty"`
	Fields      []FormField `json:"fields"`
}

// ActionButton describes one interactive button inside an ActionsBlock.
type ActionButton struct {
	ActionID        string         `json:"action_id"`
	Label           string         `json:"label"`
	Style           string         `json:"style,omitempty"`
	RequiresConfirm bool           `json:"requires_confirm,omitempty"`
	ConfirmTitle    string         `json:"confirm_title,omitempty"`
	ConfirmMessage  string         `json:"confirm_message,omitempty"`
	Params          map[string]any `json:"params,omitempty"`
}

// ActionsBlock groups quick-action buttons on a surface.
type ActionsBlock struct {
	Buttons []ActionButton `json:"buttons"`
}

type surfaceHashPayload struct {
	SurfaceID string         `json:"surface_id"`
	Title     string         `json:"title"`
	Subtitle  string         `json:"subtitle,omitempty"`
	Status    SurfaceStatus  `json:"status"`
	Blocks    []SurfaceBlock `json:"blocks,omitempty"`
}

// ComputeContentHash returns a deterministic SHA-256 hex digest of snap's visual content,
// excluding volatile revision, updated_at, and content_hash fields for change deduplication.
func ComputeContentHash(snap SurfaceSnapshot) (string, error) {
	raw, err := json.Marshal(surfaceHashPayload{
		SurfaceID: snap.SurfaceID,
		Title:     snap.Title,
		Subtitle:  snap.Subtitle,
		Status:    snap.Status,
		Blocks:    snap.Blocks,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
