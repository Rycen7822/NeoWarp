package research

import (
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Section selects the primary active view inside the Vibe Research Workbench.
type Section string

const (
	SectionOverview    Section = "overview"
	SectionExperiments Section = "experiments"
	SectionCharts      Section = "charts"
	SectionArtifacts   Section = "artifacts"
	SectionProvenance  Section = "provenance"
	SectionKPIs        Section = "kpis"
)

// TeardownStats reports resources released during Deactivate() or Close().
type TeardownStats struct {
	ReleasedViewportRows int
	ReleasedArtifactByte int64
	ReleasedChartBytes   int64
}

// WorkbenchConfig configures a complete Vibe Research WorkbenchState.
type WorkbenchConfig struct {
	Title          string
	Tokens         kit.Tokens
	ArtifactLimits ArtifactLimits
	OnCopy         func(text string) error
	OnClose        func()
}

// WorkbenchState composes all Vibe Research Workbench UI components with
// clean Deactivate()/Close() lifecycle hooks and zero background goroutines.
type WorkbenchState struct {
	mu      sync.Mutex
	title   string
	tokens  kit.Tokens
	section Section
	onClose func()
	active  bool
	closed  bool

	Table      *TableState
	Chart      *chart.ChartState
	Artifacts  *ArtifactViewerState
	Provenance *ProvenanceNavState
	KPIs       *KPIDashboardState

	revision *ui.Signal[uint64]
}

// NewWorkbenchState initializes the Vibe Research Workbench with zero
// background goroutines or timers.
func NewWorkbenchState(cfg WorkbenchConfig) *WorkbenchState {
	toks := kit.ResolveTokensOrDefault(cfg.Tokens)
	title := cfg.Title
	if title == "" {
		title = "Vibe Research Workbench"
	}

	return &WorkbenchState{
		title:      title,
		tokens:     toks,
		section:    SectionOverview,
		onClose:    cfg.OnClose,
		active:     true,
		Table:      NewTableState(TableConfig{Tokens: toks}),
		Chart:      chart.NewChartState(toks),
		Artifacts:  NewArtifactViewerState(ArtifactViewerConfig{Tokens: toks, Limits: cfg.ArtifactLimits, OnCopy: cfg.OnCopy}),
		Provenance: NewProvenanceNavState(toks),
		KPIs:       NewKPIDashboardState(toks),
		revision:   ui.NewSignal[uint64](1),
	}
}

// SetSection switches the active workbench section.
func (wb *WorkbenchState) SetSection(sec Section) {
	wb.mu.Lock()
	if wb.closed {
		wb.mu.Unlock()
		return
	}
	wb.section = sec
	wb.mu.Unlock()
	wb.bump()
}

// Section returns the active workbench section.
func (wb *WorkbenchState) Section() Section {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	return wb.section
}

// SetTokens propagates updated theme tokens to every research workbench subview.
func (wb *WorkbenchState) SetTokens(tokens kit.Tokens) {
	toks := kit.ResolveTokensOrDefault(tokens)
	wb.mu.Lock()
	if wb.closed {
		wb.mu.Unlock()
		return
	}
	wb.tokens = toks
	wb.mu.Unlock()

	wb.Table.SetTokens(toks)
	wb.Chart.SetTokens(toks)
	wb.Artifacts.SetTokens(toks)
	wb.Provenance.SetTokens(toks)
	wb.KPIs.SetTokens(toks)
	wb.bump()
}

// Active reports whether the workbench is currently active (not deactivated/closed).
func (wb *WorkbenchState) Active() bool {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	return wb.active && !wb.closed
}

// Closed reports whether Close() has permanently torn down this workbench.
func (wb *WorkbenchState) Closed() bool {
	wb.mu.Lock()
	defer wb.mu.Unlock()
	return wb.closed
}

// Deactivate releases cached viewport rows, decoded PNG/SVG artifact bitmaps,
// and chart fallback buffers when switching away from the research workbench
// without destroying the underlying catalog/provenance definitions.
func (wb *WorkbenchState) Deactivate() TeardownStats {
	wb.mu.Lock()
	if !wb.active || wb.closed {
		wb.mu.Unlock()
		return TeardownStats{}
	}
	wb.active = false
	wb.mu.Unlock()

	stats := TeardownStats{
		ReleasedViewportRows: wb.Table.Release(false),
		ReleasedArtifactByte: wb.Artifacts.Release(false),
		ReleasedChartBytes:   wb.Chart.Deactivate(),
	}
	wb.Provenance.Release(false)
	wb.KPIs.Release(false)
	return stats
}

// Close permanently tears down the workbench, cancels its context, waits for
// any tracked tasks, and frees all cached viewport/artifact/chart memory.
// It is safe and idempotent to call multiple times.
func (wb *WorkbenchState) Close() TeardownStats {
	wb.mu.Lock()
	if wb.closed {
		wb.mu.Unlock()
		return TeardownStats{}
	}
	wb.closed = true
	wb.active = false
	onClose := wb.onClose
	wb.mu.Unlock()

	stats := TeardownStats{
		ReleasedViewportRows: wb.Table.Release(true),
		ReleasedArtifactByte: wb.Artifacts.Release(true),
		ReleasedChartBytes:   wb.Chart.Close(),
	}
	wb.Provenance.Release(true)
	wb.KPIs.Release(true)

	if onClose != nil {
		onClose()
	}
	return stats
}

func (wb *WorkbenchState) bump() {
	wb.revision.Update(func(v uint64) uint64 { return v + 1 })
}

// PanelProps configures the root Vibe Research Workbench panel.
type PanelProps struct {
	State *WorkbenchState
	Label string
}

// Panel renders the native MyGo Vibe Research Workbench combining the 5 KPIs
// dashboard, virtualized experiment table, native chart engine, artifact viewer
// + reproducible command panel, and bidirectional provenance navigator.
func Panel(props PanelProps) ui.Element {
	state := props.State
	if state == nil {
		state = NewWorkbenchState(WorkbenchConfig{})
	}
	label := props.Label
	if label == "" {
		label = "Vibe Research Workbench"
	}

	root := ui.Column().Label(label).Style(s.Dynamic(func() s.Attr {
		_ = state.revision.Get()
		state.mu.Lock()
		t := state.tokens
		state.mu.Unlock()
		p := t.Palette
		return s.Of(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.MinWidth(0),
			s.MinHeight(0),
			s.Background(kit.Color(p.Raw.Background)),
			s.TextColor(kit.Color(p.TextMain)),
		)
	}))

	root.Children(func() {
		ui.Dynamic(func() {
			_ = state.revision.Get()
			state.mu.Lock()
			t := state.tokens
			title := state.title
			sec := state.section
			state.mu.Unlock()

			r := t.Ruler
			p := t.Palette

			kit.PanelHeader(kit.PanelHeaderProps{
				Tokens: t,
				Label:  "Research Workbench Header",
				Title:  title,
				Actions: func() {
					renderSectionChip(state, t, "Overview", SectionOverview, sec == SectionOverview)
					renderSectionChip(state, t, "Table", SectionExperiments, sec == SectionExperiments)
					renderSectionChip(state, t, "Charts", SectionCharts, sec == SectionCharts)
					renderSectionChip(state, t, "Artifacts", SectionArtifacts, sec == SectionArtifacts)
					renderSectionChip(state, t, "Provenance", SectionProvenance, sec == SectionProvenance)
					renderSectionChip(state, t, "KPIs", SectionKPIs, sec == SectionKPIs)
				},
			})

			ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Gap(float32(r.PanelRadius)),
				s.Padding(float32(r.PanelRadius)),
				s.Background(kit.Color(p.Raw.Background)),
			).Children(func() {
				switch sec {
				case SectionExperiments:
					RenderTable(state.Table)
				case SectionCharts:
					chart.View(chart.Props{State: state.Chart, Label: "Workbench Native Chart"})
				case SectionArtifacts:
					RenderArtifactViewer(state.Artifacts)
				case SectionProvenance:
					RenderProvenanceNavigator(state.Provenance)
				case SectionKPIs:
					RenderKPIDashboard(state.KPIs)
				default:
					RenderKPIDashboard(state.KPIs)
					RenderTable(state.Table)
					chart.View(chart.Props{State: state.Chart, Label: "Workbench Native Chart"})
					RenderArtifactViewer(state.Artifacts)
					RenderProvenanceNavigator(state.Provenance)
				}
			})
		})
	})

	return root
}

func renderSectionChip(
	state *WorkbenchState,
	t kit.Tokens,
	label string,
	target Section,
	active bool,
) {
	tone := kit.BadgeMuted
	if active {
		tone = kit.BadgeAccent
	}
	kit.Badge(kit.BadgeProps{
		Tokens: t,
		Text:   label,
		Tone:   tone,
		Label:  "Section " + label,
	}).OnClick(func() {
		state.SetSection(target)
	})
}

func renderSurfacePanel(
	label string,
	rev *ui.Signal[uint64],
	getTokens func() kit.Tokens,
	tightGap bool,
	body func(),
) ui.Element {
	root := ui.Column().Label(label).Style(s.Dynamic(func() s.Attr {
		_ = rev.Get()
		t := getTokens()
		r := t.Ruler
		p := t.Palette
		gap := float32(r.PanelRadius)
		if tightGap {
			gap = float32(r.ControlRadius)
		}
		return s.Of(
			s.Width(s.Fill),
			s.Gap(gap),
			s.Padding(float32(r.PanelRadius)),
			s.Radius(float32(r.PanelRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		)
	}))
	root.Children(func() {
		ui.Dynamic(body)
	})
	return root
}
