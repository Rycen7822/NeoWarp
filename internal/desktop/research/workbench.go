package research

import (
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type Section string

const (
	SectionOverview    Section = "overview"
	SectionExperiments Section = "experiments"
	SectionCharts      Section = "charts"
	SectionArtifacts   Section = "artifacts"
	SectionProvenance  Section = "provenance"
	SectionKPIs        Section = "kpis"
)

type TeardownStats struct {
	ReleasedViewportRows int
	ReleasedArtifactByte int64
	ReleasedChartBytes   int64
}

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

// Close permanently tears down the workbench and frees all cached
// viewport/artifact/chart memory. It is safe and idempotent to call multiple times.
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

type PanelProps struct {
	State   *WorkbenchState
	Label   string
	OnClose func()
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

			closeFn := props.OnClose
			if closeFn == nil {
				closeFn = state.onClose
			}
			kit.PanelHeader(kit.PanelHeaderProps{
				Tokens: t,
				Label:  "Research Workbench Header",
				Title:  localizedResearchTitle(t, title),
				Actions: func() {
					if closeFn != nil {
						kit.CloseButton(t, "Close Vibe Research", kit.IconButtonStandard, closeFn)
					}
				},
			})

			renderSectionTabs(t, sec, func(next Section) { state.SetSection(next) })

			ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Gap(float32(r.PanelRadius)),
				s.Padding(12),
				s.Overflow(s.Scroll),
				s.Background(kit.Color(p.Raw.Background)),
			).Children(func() {
				switch sec {
				case SectionExperiments:
					if state.Table == nil || state.Table.TotalRows() == 0 {
						renderSectionEmptyState(
							t, icons.History, t.T(i18n.KeyResearchNoRunsRecorded),
							t.T(i18n.KeyResearchExperimentRunsAndParameterComparisons),
						)
						return
					}
					RenderTable(state.Table)
				case SectionCharts:
					if state.Chart == nil {
						return
					}
					_, err := state.Chart.Layout()
					if !state.Chart.HasSpec() && err == nil {
						renderSectionEmptyState(
							t, icons.Agent, t.T(i18n.KeyResearchNoChartsYet),
							t.T(i18n.KeyResearchMetricChartsRenderHereOnce),
						)
						return
					}
					chart.View(chart.Props{State: state.Chart, Label: "Workbench Native Chart"})
				case SectionArtifacts:
					_, hasArt := state.Artifacts.ActiveArtifact()
					_, hasRepro := state.Artifacts.ReproBundle()
					if !hasArt && !hasRepro {
						renderSectionEmptyState(
							t, icons.File, t.T(i18n.KeyResearchNoArtifactsSelected),
							t.T(i18n.KeyResearchSelectARunToInspect),
						)
						return
					}
					RenderArtifactViewer(state.Artifacts)
				case SectionProvenance:
					if _, ok := state.Provenance.Selection(); !ok {
						renderSectionEmptyState(
							t, icons.Git, t.T(i18n.KeyResearchNoProvenanceSelected),
							t.T(i18n.KeyResearchSelectAQuestionHypothesisRun),
						)
						return
					}
					RenderProvenanceNavigator(state.Provenance)
				case SectionKPIs:
					if _, ok := state.KPIs.Report(); !ok {
						renderSectionEmptyState(
							t, icons.Check, t.T(i18n.KeyResearchNoKpisRecorded),
							t.T(i18n.KeyResearchSummaryKpiMetricsAppearAfter),
						)
						return
					}
					RenderKPIDashboard(state.KPIs)
				default:
					if state.isOverviewEmpty() {
						renderSectionEmptyState(
							t, icons.Agent, t.T(i18n.KeyResearchNoExperimentsYet),
							t.T(i18n.KeyResearchRunAnExperimentOrLoad),
						)
						return
					}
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

func (wb *WorkbenchState) isOverviewEmpty() bool {
	if wb == nil {
		return true
	}
	if wb.Table != nil && wb.Table.TotalRows() > 0 {
		return false
	}
	if wb.KPIs != nil {
		if _, ok := wb.KPIs.Report(); ok {
			return false
		}
	}
	return true
}

func renderSectionTabs(t kit.Tokens, selected Section, onSelect func(Section)) {
	p := t.Palette
	r := t.Ruler
	sep := float32(r.PanelSeparatorWidth)
	tabs := []struct {
		id    Section
		label string
		a11y  string
	}{
		{SectionOverview, t.T(i18n.KeyResearchOverview), "Section Overview"},
		{SectionExperiments, t.T(i18n.KeyResearchRuns), "Section Table"},
		{SectionCharts, t.T(i18n.KeyResearchCharts), "Section Charts"},
		{SectionArtifacts, t.T(i18n.KeyResearchArtifacts), "Section Artifacts"},
		{SectionProvenance, t.T(i18n.KeyResearchTrace), "Section Provenance"},
		{SectionKPIs, "KPIs", "Section KPIs"},
	}

	ui.Row().Role(ui.RoleTabList).Label("Research sections").Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(0, 10),
		s.Overflow(s.ScrollX),
		s.Background(kit.Color(p.Raw.Background)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		for _, item := range tabs {
			tab := item
			active := tab.id == selected
			fg := kit.Color(p.TextSub)
			weight := s.Regular
			if active {
				fg = kit.Color(p.TextMain)
				weight = s.Medium
			}
			attrs := []s.Attr{
				s.Position(s.Relative),
				s.Height(36),
				s.MinWidth(48),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Padding(0, 10),
				s.Radius(kit.RadiusSM),
				s.Background(s.Transparent),
				s.TextColor(fg),
				s.Cursor(s.CursorPointer),
				s.NoShrink(true),
				s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
				kit.HoverColorMotion(),
				kit.FocusRingShadow(t),
			}
			ui.Column().
				Focusable().
				Role(ui.RoleTab).
				Label(tab.a11y).
				AccessSelected(active).
				Style(attrs...).
				OnClick(func() {
					if onSelect != nil {
						onSelect(tab.id)
					}
				}).
				Children(func() {
					ui.Row().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
						ui.Text(tab.label).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(weight),
							s.NoWrap(true),
						)
					})
					if active {
						ui.Box().IgnoreInput(true).Style(
							s.Position(s.Absolute),
							s.Left(0),
							s.Right(0),
							s.Bottom(0),
							s.Height(2),
							s.Radius(0),
							s.Background(kit.AccentFill(p)),
							kit.MatchedSlide(researchTabMatch{}),
						)
					}
				})
		}
	})
}

type researchTabMatch struct{}

func renderSectionEmptyState(t kit.Tokens, iconName, title, desc string) {
	ui.Box().Style(s.Width(s.Fill), s.Padding(20, 0, 0, 0)).Children(func() {
		kit.EmptyState(kit.EmptyStateProps{
			Tokens:      t,
			Icon:        iconName,
			Title:       title,
			Description: desc,
			Centered:    true,
		})
	})
}

func localizedResearchTitle(t kit.Tokens, title string) string {
	if title == "Vibe Research Workbench" {
		return t.T(i18n.KeyResearchWorkbenchTitle)
	}
	return title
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
			s.Padding(14),
			s.Radius(kit.RadiusMD),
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
