package viewsv1

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	APIVersion = "1"

	// LocalInputOwnerGo marks that focus, cursor, selection, and uncommitted
	// Form/Editor drafts are owned solely by the Go native UI host.
	LocalInputOwnerGo = "go_host"

	DefaultTablePageLimit = 100
	MaxTablePageLimit     = 1000
	DefaultMaxParagraph   = 64 << 10 // 64 KiB single-paragraph fallback threshold
)

var (
	ErrInvalidViewKind   = errors.New("viewsv1: invalid view kind")
	ErrInvalidEnvelope   = errors.New("viewsv1: invalid view envelope")
	ErrStaleRevision     = errors.New("viewsv1: stale base revision")
	ErrInvalidRevision   = errors.New("viewsv1: invalid revision progression")
	ErrDraftProtected    = errors.New("viewsv1: patch cannot overwrite active local draft")
	ErrInvalidPagination = errors.New("viewsv1: invalid table pagination")
	ErrInvalidChartType  = errors.New("viewsv1: unsupported chart type")
)

type ViewKind string

const (
	KindTree     ViewKind = "Tree"
	KindTable    ViewKind = "Table"
	KindForm     ViewKind = "Form"
	KindMarkdown ViewKind = "Markdown"
	KindDiff     ViewKind = "Diff"
	KindEditor   ViewKind = "Editor"
	KindChart    ViewKind = "Chart"
	KindArtifact ViewKind = "Artifact"
)

func AllViewKinds() []ViewKind {
	return []ViewKind{
		KindTree,
		KindTable,
		KindForm,
		KindMarkdown,
		KindDiff,
		KindEditor,
		KindChart,
		KindArtifact,
	}
}

func (k ViewKind) Valid() bool {
	switch k {
	case KindTree, KindTable, KindForm, KindMarkdown,
		KindDiff, KindEditor, KindChart, KindArtifact:
		return true
	}
	return false
}

// OwnsLocalDraft reports whether Go owns local focus, cursor, selection, and
// uncommitted user drafts for this view kind.
func (k ViewKind) OwnsLocalDraft() bool {
	return k == KindForm || k == KindEditor
}

type ViewStatus string

const (
	StatusReady    ViewStatus = "ready"
	StatusDegraded ViewStatus = "degraded"
	StatusTimedOut ViewStatus = "timed_out"
	StatusCrashed  ViewStatus = "crashed"
)

// FallbackControls exposes native retry / force-stop actions while preserving
// the last static snapshot on plugin timeout or crash.
type FallbackControls struct {
	Status       ViewStatus `json:"status"`
	CanRetry     bool       `json:"canRetry"`
	CanForceStop bool       `json:"canForceStop"`
	Reason       string     `json:"reason,omitempty"`
}

type ViewEnvelope struct {
	APIVersion string          `json:"apiVersion"`
	ViewID     string          `json:"viewId"`
	Kind       ViewKind        `json:"kind"`
	Title      string          `json:"title,omitempty"`
	Revision   uint64          `json:"revision"`
	ReadOnly   bool            `json:"readOnly,omitempty"`
	Payload    json.RawMessage `json:"payload"`
}

func (v ViewEnvelope) Validate() error {
	if v.APIVersion != APIVersion {
		return fmt.Errorf("%w: apiVersion=%q, want %q", ErrInvalidEnvelope, v.APIVersion, APIVersion)
	}
	if strings.TrimSpace(v.ViewID) == "" {
		return fmt.Errorf("%w: viewId is required", ErrInvalidEnvelope)
	}
	if !v.Kind.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidViewKind, v.Kind)
	}
	if v.Revision == 0 {
		return fmt.Errorf("%w: snapshot revision must be >= 1", ErrInvalidRevision)
	}
	if len(v.Payload) == 0 {
		return fmt.Errorf("%w: payload is required", ErrInvalidEnvelope)
	}
	return nil
}

// ViewPatch applies a discrete update guarded by optimistic BaseRevision lock.
type ViewPatch struct {
	APIVersion   string          `json:"apiVersion"`
	ViewID       string          `json:"viewId"`
	Kind         ViewKind        `json:"kind"`
	BaseRevision uint64          `json:"baseRevision"`
	Revision     uint64          `json:"revision"`
	Title        *string         `json:"title,omitempty"`
	Payload      json.RawMessage `json:"payload"`
}

// DraftState describes Go-owned uncommitted user input on a Form or Editor.
type DraftState struct {
	// HasActiveDraft is true when an Editor buffer has uncommitted edits or
	// any Form field has uncommitted local input.
	HasActiveDraft bool
	// DirtyFields lists Form field IDs with uncommitted Go-owned user input.
	DirtyFields map[string]bool
}

func (d DraftState) HasDirtyField(fieldID string) bool {
	return d.DirtyFields[fieldID]
}

// ValidatePatch enforces optimistic concurrency and Go-owned draft protection.
// A stale BaseRevision returns ErrStaleRevision; attempting to overwrite an
// active Editor draft or dirty Form field value returns ErrDraftProtected.
func ValidatePatch(current ViewEnvelope, patch ViewPatch, draft DraftState) error {
	if patch.APIVersion != APIVersion {
		return fmt.Errorf("%w: apiVersion=%q, want %q", ErrInvalidEnvelope, patch.APIVersion, APIVersion)
	}
	if patch.ViewID == "" || patch.ViewID != current.ViewID {
		return fmt.Errorf("%w: viewId %q does not match %q", ErrInvalidEnvelope, patch.ViewID, current.ViewID)
	}
	if !patch.Kind.Valid() || patch.Kind != current.Kind {
		return fmt.Errorf("%w: patch kind %q != current %q", ErrInvalidViewKind, patch.Kind, current.Kind)
	}
	if patch.BaseRevision != current.Revision {
		return fmt.Errorf("%w: baseRevision=%d != current=%d",
			ErrStaleRevision, patch.BaseRevision, current.Revision)
	}
	if patch.Revision != patch.BaseRevision+1 {
		return fmt.Errorf("%w: revision=%d, want %d",
			ErrInvalidRevision, patch.Revision, patch.BaseRevision+1)
	}
	if len(patch.Payload) == 0 {
		return fmt.Errorf("%w: empty patch payload", ErrInvalidEnvelope)
	}
	return CheckDraftProtection(patch.Kind, patch.Payload, draft)
}

func CheckDraftProtection(kind ViewKind, payload json.RawMessage, draft DraftState) error {
	if !kind.OwnsLocalDraft() {
		return nil
	}
	switch kind {
	case KindEditor:
		if !draft.HasActiveDraft {
			return nil
		}
		var spec EditorSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return fmt.Errorf("%w: invalid editor payload: %v", ErrInvalidEnvelope, err)
		}
		if spec.InitialContent != nil {
			return fmt.Errorf("%w: editor content patch blocked while local draft is active", ErrDraftProtected)
		}
		return nil
	case KindForm:
		if !draft.HasActiveDraft && len(draft.DirtyFields) == 0 {
			return nil
		}
		var spec FormSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return fmt.Errorf("%w: invalid form payload: %v", ErrInvalidEnvelope, err)
		}
		for _, f := range spec.Fields {
			if (draft.HasDirtyField(f.ID) || (len(draft.DirtyFields) == 0 && draft.HasActiveDraft)) &&
				f.DefaultValue != nil {
				return fmt.Errorf("%w: form field %q has active local draft", ErrDraftProtected, f.ID)
			}
		}
		return nil
	}
	return nil
}

func ApplyPatch(current ViewEnvelope, patch ViewPatch, draft DraftState) (ViewEnvelope, error) {
	if err := ValidatePatch(current, patch, draft); err != nil {
		return current, err
	}
	next := current
	next.Revision = patch.Revision
	if patch.Title != nil {
		next.Title = *patch.Title
	}
	next.Payload = append(json.RawMessage(nil), patch.Payload...)
	return next, nil
}

type TreeNode struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Detail     string     `json:"detail,omitempty"`
	Icon       string     `json:"icon,omitempty"`
	Expandable bool       `json:"expandable,omitempty"`
	Expanded   bool       `json:"expanded,omitempty"`
	ActionID   string     `json:"actionId,omitempty"`
	Children   []TreeNode `json:"children,omitempty"`
}

type TreeSpec struct {
	Nodes []TreeNode `json:"nodes"`
}

type PageInfo struct {
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
	Total  int `json:"total"`
}

func (p PageInfo) Validate() error {
	if p.Offset < 0 {
		return fmt.Errorf("%w: negative offset %d", ErrInvalidPagination, p.Offset)
	}
	if p.Limit <= 0 || p.Limit > MaxTablePageLimit {
		return fmt.Errorf("%w: limit %d out of range [1,%d]",
			ErrInvalidPagination, p.Limit, MaxTablePageLimit)
	}
	if p.Total < 0 {
		return fmt.Errorf("%w: negative total %d", ErrInvalidPagination, p.Total)
	}
	if p.Total > 0 && p.Offset > p.Total {
		return fmt.Errorf("%w: offset %d exceeds total %d", ErrInvalidPagination, p.Offset, p.Total)
	}
	return nil
}

type PageRequest struct {
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
}

type TableColumn struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Numeric bool   `json:"numeric,omitempty"`
	WidthPx int    `json:"widthPx,omitempty"`
}

// TableRow is a single row keyed by column ID.
type TableRow struct {
	ID       string            `json:"id"`
	Cells    map[string]string `json:"cells"`
	ActionID string            `json:"actionId,omitempty"`
}

type TableSpec struct {
	Columns    []TableColumn `json:"columns"`
	Rows       []TableRow    `json:"rows"`
	Pagination PageInfo      `json:"pagination"`
	SortBy     string        `json:"sortBy,omitempty"`
	SortDesc   bool          `json:"sortDesc,omitempty"`
}

type FormFieldKind string

const (
	FieldText      FormFieldKind = "text"
	FieldMultiline FormFieldKind = "multiline"
	FieldNumber    FormFieldKind = "number"
	FieldBoolean   FormFieldKind = "boolean"
	FieldSelect    FormFieldKind = "select"
)

// FormField describes one declarative form input. Focus, cursor, selection,
// and uncommitted drafts are strictly Go-owned and intentionally omitted.
type FormField struct {
	ID           string        `json:"id"`
	Label        string        `json:"label"`
	Kind         FormFieldKind `json:"kind"`
	DefaultValue *string       `json:"defaultValue,omitempty"`
	Placeholder  string        `json:"placeholder,omitempty"`
	Required     bool          `json:"required,omitempty"`
	ReadOnly     bool          `json:"readOnly,omitempty"`
	Options      []string      `json:"options,omitempty"`
}

type FormSpec struct {
	FormID           string            `json:"formId"`
	Fields           []FormField       `json:"fields"`
	SubmitLabel      string            `json:"submitLabel,omitempty"`
	SubmitActionID   string            `json:"submitActionId"`
	CancelActionID   string            `json:"cancelActionId,omitempty"`
	ValidationErrors map[string]string `json:"validationErrors,omitempty"`
}

// MarkdownSpec is the payload for KindMarkdown. Live incremental replies
// attach via StreamID and StreamChunk rather than ViewPatch.
type MarkdownSpec struct {
	Content           string `json:"content"`
	StreamID          string `json:"streamId,omitempty"`
	MaxParagraphBytes int    `json:"maxParagraphBytes,omitempty"`
}

type DiffSpec struct {
	Path        string `json:"path"`
	BaseLabel   string `json:"baseLabel,omitempty"`
	HeadLabel   string `json:"headLabel,omitempty"`
	UnifiedDiff string `json:"unifiedDiff"`
	Additions   int    `json:"additions"`
	Deletions   int    `json:"deletions"`
	Truncated   bool   `json:"truncated,omitempty"`
}

type EditorDiagnostic struct {
	Line     int    `json:"line"`
	Column   int    `json:"column,omitempty"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

// EditorSpec is the payload for KindEditor. Focus, cursor, selection, and
// uncommitted drafts are exclusively Go-owned and intentionally omitted.
// Patches while a local draft is active must leave InitialContent nil.
type EditorSpec struct {
	Path           string             `json:"path"`
	Language       string             `json:"language,omitempty"`
	InitialContent *string            `json:"initialContent,omitempty"`
	ReadOnly       bool               `json:"readOnly,omitempty"`
	Diagnostics    []EditorDiagnostic `json:"diagnostics,omitempty"`
}

// ChartType enumerates supported native vector Chart view types.
// Complex scientific or 3D plots render as PNG/SVG via KindArtifact.
type ChartType string

const (
	ChartLine          ChartType = "line"
	ChartBar           ChartType = "bar"
	ChartScatter       ChartType = "scatter"
	ChartArea          ChartType = "area"
	ChartPie           ChartType = "pie"
	ChartDonut         ChartType = "donut"
	ChartHorizontalBar ChartType = "horizontal_bar"
	ChartRadar         ChartType = "radar"
	ChartRadial        ChartType = "radial"
	ChartFunnel        ChartType = "funnel"
	ChartWaterfall     ChartType = "waterfall"
	ChartHeatmap       ChartType = "heatmap"
	ChartGantt         ChartType = "gantt"
)

func AllChartTypes() []ChartType {
	return []ChartType{
		ChartLine,
		ChartBar,
		ChartScatter,
		ChartArea,
		ChartPie,
		ChartDonut,
		ChartHorizontalBar,
		ChartRadar,
		ChartRadial,
		ChartFunnel,
		ChartWaterfall,
		ChartHeatmap,
		ChartGantt,
	}
}

func (c ChartType) Valid() bool {
	switch c {
	case ChartLine, ChartBar, ChartScatter, ChartArea, ChartPie, ChartDonut,
		ChartHorizontalBar, ChartRadar, ChartRadial, ChartFunnel,
		ChartWaterfall, ChartHeatmap, ChartGantt:
		return true
	}
	return false
}

type AxisSpec struct {
	Label string `json:"label"`
	Unit  string `json:"unit,omitempty"`
}

// ChartPoint is one finite (X, Y) data point.
type ChartPoint struct {
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Label string  `json:"label,omitempty"`
}

type ChartSeries struct {
	Name   string       `json:"name"`
	RunID  string       `json:"runId,omitempty"`
	Points []ChartPoint `json:"points"`
}

type ChartSpec struct {
	Type   ChartType     `json:"type"`
	Title  string        `json:"title,omitempty"`
	XAxis  AxisSpec      `json:"xAxis"`
	YAxis  AxisSpec      `json:"yAxis"`
	Series []ChartSeries `json:"series"`
}

func (c ChartSpec) Validate() error {
	if !c.Type.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidChartType, c.Type)
	}
	for si, s := range c.Series {
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("%w: series[%d] name is required", ErrInvalidEnvelope, si)
		}
		for pi, pt := range s.Points {
			if math.IsNaN(pt.X) || math.IsInf(pt.X, 0) || math.IsNaN(pt.Y) || math.IsInf(pt.Y, 0) {
				return fmt.Errorf("%w: series[%d].points[%d] must be finite", ErrInvalidEnvelope, si, pi)
			}
		}
	}
	return nil
}

type ArtifactKind string

const (
	ArtifactImage  ArtifactKind = "image"
	ArtifactSVG    ArtifactKind = "svg"
	ArtifactText   ArtifactKind = "text"
	ArtifactJSON   ArtifactKind = "json"
	ArtifactLog    ArtifactKind = "log"
	ArtifactBinary ArtifactKind = "binary"
)

// ArtifactSpec is the payload for KindArtifact (including exported PNG/SVG
// scientific charts).
type ArtifactSpec struct {
	ArtifactID string       `json:"artifactId"`
	Title      string       `json:"title,omitempty"`
	Kind       ArtifactKind `json:"kind"`
	MimeType   string       `json:"mimeType"`
	Path       string       `json:"path"`
	SHA256     string       `json:"sha256,omitempty"`
	SizeBytes  int64        `json:"sizeBytes"`
	RunID      string       `json:"runId,omitempty"`
}

// ViewAction represents a user-initiated action sent from Go host to a plugin.
type ViewAction struct {
	ViewID   string          `json:"viewId"`
	ActionID string          `json:"actionId"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}
