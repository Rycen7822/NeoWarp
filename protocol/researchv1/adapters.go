package researchv1

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Optional sci-adapter contract errors.
var (
	ErrInvalidAdapterSpec = errors.New("researchv1: invalid sci-adapter spec")
	ErrUnsupportedWidget  = errors.New("researchv1: arbitrary html/js notebook widgets are forbidden")
)

// KernelState tracks the isolated lifecycle of a notebook kernel subprocess.
type KernelState string

const (
	KernelStarting    KernelState = "starting"
	KernelIdle        KernelState = "idle"
	KernelBusy        KernelState = "busy"
	KernelRestarting  KernelState = "restarting"
	KernelInterrupted KernelState = "interrupted"
	KernelStopped     KernelState = "stopped"
	KernelCrashed     KernelState = "crashed"
)

// Valid reports whether s is a known kernel lifecycle state.
func (s KernelState) Valid() bool {
	switch s {
	case KernelStarting, KernelIdle, KernelBusy, KernelRestarting,
		KernelInterrupted, KernelStopped, KernelCrashed:
		return true
	}
	return false
}

// KernelIsolationSpec defines strict process isolation for a native notebook
// kernel. Arbitrary HTML/JS widget execution inside NeoWarp is always disabled.
type KernelIsolationSpec struct {
	KernelID             string        `json:"kernel_id"`
	Language             string        `json:"language"`
	EnvironmentRef       string        `json:"environment_ref"`
	IsolatedProcess      bool          `json:"isolated_process"`
	AllowArbitraryHTMLJS bool          `json:"allow_arbitrary_html_js"`
	MaxMemoryMB          int64         `json:"max_memory_mb"`
	ExecutionTimeout     time.Duration `json:"execution_timeout"`
}

// Validate enforces process isolation and forbids arbitrary HTML/JS widgets.
func (k KernelIsolationSpec) Validate() error {
	if strings.TrimSpace(k.KernelID) == "" {
		return fmt.Errorf("%w: kernel_id is required", ErrInvalidAdapterSpec)
	}
	if strings.TrimSpace(k.Language) == "" {
		return fmt.Errorf("%w: language is required", ErrInvalidAdapterSpec)
	}
	if !k.IsolatedProcess {
		return fmt.Errorf("%w: notebook kernel must run in an isolated process", ErrInvalidAdapterSpec)
	}
	if k.AllowArbitraryHTMLJS {
		return fmt.Errorf("%w: allow_arbitrary_html_js must be false", ErrUnsupportedWidget)
	}
	if k.MaxMemoryMB <= 0 {
		return fmt.Errorf("%w: max_memory_mb must be > 0", ErrInvalidAdapterSpec)
	}
	if k.ExecutionTimeout <= 0 {
		return fmt.Errorf("%w: execution_timeout must be > 0", ErrInvalidAdapterSpec)
	}
	return nil
}

// CellKind identifies a native notebook cell type.
type CellKind string

const (
	CellCode     CellKind = "code"
	CellMarkdown CellKind = "markdown"
	CellRaw      CellKind = "raw"
)

// Valid reports whether k is a supported cell kind.
func (k CellKind) Valid() bool {
	return k == CellCode || k == CellMarkdown || k == CellRaw
}

// CellOutputKind enumerates native cell outputs (zero arbitrary HTML/JS).
type CellOutputKind string

const (
	OutputTextPlain     CellOutputKind = "text_plain"
	OutputStream        CellOutputKind = "stream"
	OutputError         CellOutputKind = "error"
	OutputChartSpec     CellOutputKind = "chart_spec"
	OutputArtifactImage CellOutputKind = "artifact_image"
)

// Valid reports whether k is a permitted native cell output kind.
func (k CellOutputKind) Valid() bool {
	switch k {
	case OutputTextPlain, OutputStream, OutputError, OutputChartSpec, OutputArtifactImage:
		return true
	}
	return false
}

// CellOutput represents one rendered output item of a native notebook cell.
type CellOutput struct {
	Kind     CellOutputKind    `json:"kind"`
	MIMEType string            `json:"mime_type,omitempty"`
	Text     string            `json:"text,omitempty"`
	Chart    *ChartSpec        `json:"chart,omitempty"`
	Image    *ArtifactFallback `json:"image,omitempty"`
}

// Validate rejects HTML/JS MIME types or widgets and validates embedded specs.
func (o CellOutput) Validate() error {
	if isForbiddenWebFormat(string(o.Kind)) || isForbiddenWebFormat(o.MIMEType) {
		return fmt.Errorf("%w: output kind=%q mime=%q", ErrUnsupportedWidget, o.Kind, o.MIMEType)
	}
	if !o.Kind.Valid() {
		return fmt.Errorf("%w: unsupported cell output kind %q", ErrInvalidAdapterSpec, o.Kind)
	}
	switch o.Kind {
	case OutputChartSpec:
		if o.Chart == nil {
			return fmt.Errorf("%w: chart_spec output requires chart", ErrInvalidAdapterSpec)
		}
		return o.Chart.Validate()
	case OutputArtifactImage:
		if o.Image == nil {
			return fmt.Errorf("%w: artifact_image output requires image", ErrInvalidAdapterSpec)
		}
		return o.Image.Validate()
	}
	return nil
}

// NotebookCell is one cell in the native cell notebook adapter.
type NotebookCell struct {
	CellID         string       `json:"cell_id"`
	Kind           CellKind     `json:"kind"`
	Source         string       `json:"source"`
	ExecutionCount int          `json:"execution_count,omitempty"`
	Outputs        []CellOutput `json:"outputs,omitempty"`
}

// Validate checks cell identity, kind, and all outputs.
func (c NotebookCell) Validate() error {
	if strings.TrimSpace(c.CellID) == "" {
		return fmt.Errorf("%w: cell_id is required", ErrInvalidAdapterSpec)
	}
	if !c.Kind.Valid() {
		return fmt.Errorf("%w: invalid cell kind %q", ErrInvalidAdapterSpec, c.Kind)
	}
	if c.ExecutionCount < 0 {
		return fmt.Errorf("%w: execution_count must be >= 0", ErrInvalidAdapterSpec)
	}
	for i, out := range c.Outputs {
		if err := out.Validate(); err != nil {
			return fmt.Errorf("cell %q output[%d]: %w", c.CellID, i, err)
		}
	}
	return nil
}

// ExternalJupyterHandoff requests handing off a notebook that needs arbitrary
// HTML/JS widgets or full JupyterLab extensions to an external Jupyter process
// rather than embedding a WebView.
type ExternalJupyterHandoff struct {
	NotebookPath              string `json:"notebook_path"`
	KernelSpecName            string `json:"kernel_spec_name,omitempty"`
	Reason                    string `json:"reason"`
	RequireExplicitUserAction bool   `json:"require_explicit_user_action"`
}

// Validate checks handoff path safety and explicit user confirmation.
func (h ExternalJupyterHandoff) Validate() error {
	if err := validateSafeArtifactPath(h.NotebookPath); err != nil {
		return fmt.Errorf("%w: jupyter handoff: %v", ErrInvalidAdapterSpec, err)
	}
	if !strings.HasSuffix(strings.ToLower(h.NotebookPath), ".ipynb") {
		return fmt.Errorf("%w: jupyter handoff path %q must end with .ipynb", ErrInvalidAdapterSpec, h.NotebookPath)
	}
	if strings.TrimSpace(h.Reason) == "" {
		return fmt.Errorf("%w: jupyter handoff reason is required", ErrInvalidAdapterSpec)
	}
	if !h.RequireExplicitUserAction {
		return fmt.Errorf("%w: jupyter handoff must require explicit user action", ErrInvalidAdapterSpec)
	}
	return nil
}

// KernelStatusSnapshot reports the live status of an isolated notebook kernel.
type KernelStatusSnapshot struct {
	KernelID    string      `json:"kernel_id"`
	State       KernelState `json:"state"`
	PID         int         `json:"pid,omitempty"`
	MemoryMB    int64       `json:"memory_mb,omitempty"`
	LastUpdated time.Time   `json:"last_updated"`
}

// NotebookAdapter defines the optional native cell notebook contract with
// isolated kernel lifecycle and external Jupyter handoff.
type NotebookAdapter interface {
	StartKernel(ctx context.Context, spec KernelIsolationSpec) (KernelStatusSnapshot, error)
	ExecuteCell(ctx context.Context, kernelID string, cell NotebookCell) (NotebookCell, error)
	InterruptKernel(ctx context.Context, kernelID string) error
	RestartKernel(ctx context.Context, kernelID string) (KernelStatusSnapshot, error)
	ShutdownKernel(ctx context.Context, kernelID string) error
	KernelStatus(ctx context.Context, kernelID string) (KernelStatusSnapshot, error)
	HandoffToJupyter(ctx context.Context, req ExternalJupyterHandoff) error
}

// SyncProvider identifies a supported external experiment/artifact tracker.
type SyncProvider string

const (
	SyncProviderMLflow SyncProvider = "mlflow"
	SyncProviderDVC    SyncProvider = "dvc"
)

// Valid reports whether p is a supported experiment sync provider.
func (p SyncProvider) Valid() bool {
	return p == SyncProviderMLflow || p == SyncProviderDVC
}

// SyncDirection selects push, pull, or bidirectional synchronization.
type SyncDirection string

const (
	SyncPush          SyncDirection = "push"
	SyncPull          SyncDirection = "pull"
	SyncBidirectional SyncDirection = "bidirectional"
)

// Valid reports whether d is a supported sync direction.
func (d SyncDirection) Valid() bool {
	return d == SyncPush || d == SyncPull || d == SyncBidirectional
}

// ExperimentSyncSpec configures an optional MLflow or DVC sync operation.
type ExperimentSyncSpec struct {
	Version              uint8         `json:"version"`
	SchemaVersion        string        `json:"schema_version"`
	Provider             SyncProvider  `json:"provider"`
	Direction            SyncDirection `json:"direction"`
	EndpointURI          string        `json:"endpoint_uri"`
	ExperimentName       string        `json:"experiment_name,omitempty"`
	RunIDs               []string      `json:"run_ids,omitempty"`
	ReadOnlyDatasetGuard bool          `json:"read_only_dataset_guard"`
	DryRun               bool          `json:"dry_run,omitempty"`
}

// Validate checks sync provider, URI scheme, embedded-credential safety, and
// external read-only dataset protection.
func (s ExperimentSyncSpec) Validate() error {
	if s.Version != Version1 {
		return fmt.Errorf("%w: unsupported version %d", ErrInvalidAdapterSpec, s.Version)
	}
	if s.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %q", ErrInvalidAdapterSpec, s.SchemaVersion)
	}
	if !s.Provider.Valid() {
		return fmt.Errorf("%w: unsupported sync provider %q", ErrInvalidAdapterSpec, s.Provider)
	}
	if !s.Direction.Valid() {
		return fmt.Errorf("%w: unsupported sync direction %q", ErrInvalidAdapterSpec, s.Direction)
	}
	if !s.ReadOnlyDatasetGuard {
		return fmt.Errorf("%w: read_only_dataset_guard must be true", ErrInvalidAdapterSpec)
	}
	u, err := url.Parse(strings.TrimSpace(s.EndpointURI))
	if err != nil || u.Scheme == "" {
		return fmt.Errorf("%w: invalid endpoint_uri %q", ErrInvalidAdapterSpec, s.EndpointURI)
	}
	if u.User != nil {
		return fmt.Errorf("%w: endpoint_uri must not embed credentials", ErrInvalidAdapterSpec)
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "file", "ssh", "s3", "gs", "az":
	case "http":
		host := strings.ToLower(u.Hostname())
		if host != "localhost" && host != "127.0.0.1" && host != "::1" {
			return fmt.Errorf("%w: plaintext http endpoint_uri only permitted on loopback", ErrInvalidAdapterSpec)
		}
	default:
		return fmt.Errorf("%w: unsupported endpoint_uri scheme %q", ErrInvalidAdapterSpec, u.Scheme)
	}
	return nil
}

// SyncConflict describes one reconciliation conflict reported by MLflow/DVC sync.
type SyncConflict struct {
	EntityID string `json:"entity_id"`
	Field    string `json:"field"`
	Reason   string `json:"reason"`
}

// ExperimentSyncResult summarizes one MLflow/DVC synchronization run.
type ExperimentSyncResult struct {
	Provider     SyncProvider   `json:"provider"`
	SyncedCount  int            `json:"synced_count"`
	SkippedCount int            `json:"skipped_count"`
	Conflicts    []SyncConflict `json:"conflicts,omitempty"`
	CompletedAt  time.Time      `json:"completed_at"`
}

// ExperimentSyncAdapter defines the optional MLflow/DVC sync contract.
type ExperimentSyncAdapter interface {
	Sync(ctx context.Context, spec ExperimentSyncSpec) (ExperimentSyncResult, error)
}

// PDFMode chooses between on-demand native text/image extraction and handing off
// to the operating system's default PDF reader (zero embedded WebView).
type PDFMode string

const (
	PDFModeOnDemandNative     PDFMode = "on_demand_native"
	PDFModeSystemReaderLaunch PDFMode = "system_reader_handoff"
)

// Valid reports whether m is a supported PDF handling mode.
func (m PDFMode) Valid() bool {
	return m == PDFModeOnDemandNative || m == PDFModeSystemReaderLaunch
}

// PDFReadRequest requests either bounded on-demand page extraction or external
// system PDF reader handoff.
type PDFReadRequest struct {
	Version                   uint8   `json:"version"`
	SchemaVersion             string  `json:"schema_version"`
	Mode                      PDFMode `json:"mode"`
	Path                      string  `json:"path"`
	SHA256                    string  `json:"sha256,omitempty"`
	PageStart                 int     `json:"page_start,omitempty"`
	PageEnd                   int     `json:"page_end,omitempty"`
	RequireExplicitUserAction bool    `json:"require_explicit_user_action,omitempty"`
}

// Validate checks PDF path safety, page range bounds, and handoff rules.
func (r PDFReadRequest) Validate() error {
	if r.Version != Version1 {
		return fmt.Errorf("%w: unsupported version %d", ErrInvalidAdapterSpec, r.Version)
	}
	if r.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %q", ErrInvalidAdapterSpec, r.SchemaVersion)
	}
	if !r.Mode.Valid() {
		return fmt.Errorf("%w: unsupported pdf mode %q", ErrInvalidAdapterSpec, r.Mode)
	}
	if err := validateSafeArtifactPath(r.Path); err != nil {
		return fmt.Errorf("%w: pdf path: %v", ErrInvalidAdapterSpec, err)
	}
	if !strings.HasSuffix(strings.ToLower(r.Path), ".pdf") {
		return fmt.Errorf("%w: pdf path %q must end with .pdf", ErrInvalidAdapterSpec, r.Path)
	}
	if r.SHA256 != "" && !isValidSHA256Hex(r.SHA256) {
		return fmt.Errorf("%w: pdf sha256 must be 64 lowercase hex chars", ErrInvalidAdapterSpec)
	}
	if r.PageStart < 0 || r.PageEnd < 0 || (r.PageEnd > 0 && r.PageStart > r.PageEnd) {
		return fmt.Errorf("%w: invalid pdf page range [%d..%d]", ErrInvalidAdapterSpec, r.PageStart, r.PageEnd)
	}
	if r.Mode == PDFModeSystemReaderLaunch && !r.RequireExplicitUserAction {
		return fmt.Errorf("%w: system reader handoff requires explicit user action", ErrInvalidAdapterSpec)
	}
	return nil
}

// PDFExcerptResult returns extracted text and optional static page images from
// an on-demand native PDF read (zero background daemon, zero WebView).
type PDFExcerptResult struct {
	Path        string             `json:"path"`
	TotalPages  int                `json:"total_pages"`
	PageStart   int                `json:"page_start"`
	PageEnd     int                `json:"page_end"`
	Text        string             `json:"text"`
	PageRenders []ArtifactFallback `json:"page_renders,omitempty"`
}

// PDFAdapter defines the optional on-demand PDF and system reader handoff contract.
type PDFAdapter interface {
	ExtractExcerpt(ctx context.Context, req PDFReadRequest) (PDFExcerptResult, error)
	OpenInSystemReader(ctx context.Context, req PDFReadRequest) error
}
