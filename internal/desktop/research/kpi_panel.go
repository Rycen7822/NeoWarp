package research

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// KPIKey identifies one of the 5 canonical NeoWarp research KPIs.
type KPIKey string

const (
	KPIBaselineReproduction      KPIKey = "baseline_reproduction_rate"
	KPIFullReproducibility       KPIKey = "full_reproducibility_ratio"
	KPIValidConclusionsPerBudget KPIKey = "valid_conclusions_per_budget_unit"
	KPIFaultRecovery             KPIKey = "fault_recovery_ratio"
	KPIHumanInterventions        KPIKey = "human_intervention_count"
)

type KPICard struct {
	Key        KPIKey
	Title      string
	ValueText  string
	DetailText string
	Tone       kit.BadgeTone
}

// KPIDashboardState computes and exposes the 5 canonical Research KPIs from
// auditable ResearchKPICounters.
type KPIDashboardState struct {
	mu       sync.Mutex
	tokens   kit.Tokens
	report   researchv1.ResearchKPIReport
	hasData  bool
	cards    []KPICard
	closed   bool
	revision *ui.Signal[uint64]
}

func NewKPIDashboardState(tokens kit.Tokens) *KPIDashboardState {
	return &KPIDashboardState{
		tokens:   kit.ResolveTokensOrDefault(tokens),
		revision: ui.NewSignal[uint64](1),
	}
}

func (kd *KPIDashboardState) SetTokens(tokens kit.Tokens) {
	kd.mu.Lock()
	if kd.closed {
		kd.mu.Unlock()
		return
	}
	kd.tokens = kit.ResolveTokensOrDefault(tokens)
	kd.mu.Unlock()
	kd.bump()
}

// SetCounters validates counters via researchv1.ComputeResearchKPIs and updates
// all 5 KPI cards.
func (kd *KPIDashboardState) SetCounters(
	counters researchv1.ResearchKPICounters,
	computedAt time.Time,
) (researchv1.ResearchKPIReport, error) {
	report, err := researchv1.ComputeResearchKPIs(counters, computedAt)
	if err != nil {
		return researchv1.ResearchKPIReport{}, err
	}
	if err := kd.SetReport(report); err != nil {
		return researchv1.ResearchKPIReport{}, err
	}
	return report, nil
}

func (kd *KPIDashboardState) SetReport(report researchv1.ResearchKPIReport) error {
	if err := report.Validate(); err != nil {
		return err
	}
	cards := BuildKPICards(report)
	kd.mu.Lock()
	if kd.closed {
		kd.mu.Unlock()
		return nil
	}
	kd.report = report
	kd.hasData = true
	kd.cards = cards
	kd.mu.Unlock()
	kd.bump()
	return nil
}

func (kd *KPIDashboardState) Report() (researchv1.ResearchKPIReport, bool) {
	kd.mu.Lock()
	defer kd.mu.Unlock()
	return kd.report, kd.hasData
}

func (kd *KPIDashboardState) Cards() []KPICard {
	kd.mu.Lock()
	defer kd.mu.Unlock()
	out := make([]KPICard, len(kd.cards))
	copy(out, kd.cards)
	return out
}

// Release clears cached KPI cards on deactivation/close.
func (kd *KPIDashboardState) Release(permanent bool) {
	kd.mu.Lock()
	kd.cards = nil
	if permanent {
		kd.closed = true
		kd.hasData = false
		kd.report = researchv1.ResearchKPIReport{}
	}
	kd.mu.Unlock()
}

func (kd *KPIDashboardState) bump() {
	kd.revision.Update(func(v uint64) uint64 { return v + 1 })
}

// BuildKPICards derives the 5 canonical KPI cards with tabular formatting and
// semantic tones strictly mapped to kit.BadgeTone / theme.DerivedPalette.
func BuildKPICards(r researchv1.ResearchKPIReport) []KPICard {
	c := r.Counters
	return []KPICard{
		{
			Key:        KPIBaselineReproduction,
			Title:      "Baseline Reproduction",
			ValueText:  fmt.Sprintf("%.1f%%", r.BaselineReproductionRate*100),
			DetailText: fmt.Sprintf("%d / %d baselines", c.ReproducedBaselines, c.AttemptedBaselines),
			Tone:       ratioTone(r.BaselineReproductionRate, c.AttemptedBaselines == 0),
		},
		{
			Key:        KPIFullReproducibility,
			Title:      "Full Reproducibility",
			ValueText:  fmt.Sprintf("%.1f%%", r.FullReproducibilityRatio*100),
			DetailText: fmt.Sprintf("%d / %d audited runs", c.FullyReproducedRuns, c.AuditedRuns),
			Tone:       ratioTone(r.FullReproducibilityRatio, c.AuditedRuns == 0),
		},
		{
			Key:        KPIValidConclusionsPerBudget,
			Title:      "Conclusions / Budget",
			ValueText:  fmt.Sprintf("%.2f / %s", r.ValidConclusionsPerBudgetUnit, r.BudgetUnitLabel),
			DetailText: fmt.Sprintf("%d valid | %.2f %s", c.ValidConclusions, c.BudgetUnitsSpent, r.BudgetUnitLabel),
			Tone:       conclusionsTone(r.ValidConclusionsPerBudgetUnit),
		},
		{
			Key:        KPIFaultRecovery,
			Title:      "Fault Recovery",
			ValueText:  fmt.Sprintf("%.1f%%", r.FaultRecoveryRatio*100),
			DetailText: fmt.Sprintf("%d / %d faults", c.RecoveredFaults, c.TotalFaults),
			Tone:       ratioTone(r.FaultRecoveryRatio, c.TotalFaults == 0),
		},
		{
			Key:        KPIHumanInterventions,
			Title:      "Human Interventions",
			ValueText:  fmt.Sprintf("%d", r.HumanInterventionCount),
			DetailText: "manual overrides",
			Tone:       interventionTone(r.HumanInterventionCount),
		},
	}
}

func ratioTone(ratio float64, zeroDenom bool) kit.BadgeTone {
	if zeroDenom {
		return kit.BadgeMuted
	}
	if ratio >= 0.85 {
		return kit.BadgeSuccess
	}
	if ratio >= 0.60 {
		return kit.BadgeWarning
	}
	return kit.BadgeError
}

func conclusionsTone(rate float64) kit.BadgeTone {
	if rate > 0 {
		return kit.BadgeAccent
	}
	return kit.BadgeMuted
}

func interventionTone(count int) kit.BadgeTone {
	if count == 0 {
		return kit.BadgeSuccess
	}
	if count <= 3 {
		return kit.BadgeWarning
	}
	return kit.BadgeError
}

// RenderKPIDashboard renders all 5 Research KPIs with OpenType "tnum" tabular
// numerals and theme-derived surfaces.
func RenderKPIDashboard(state *KPIDashboardState) ui.Element {
	if state == nil {
		state = NewKPIDashboardState(kit.Tokens{})
	}

	return renderSurfacePanel("Research KPIs Dashboard", state.revision, func() kit.Tokens {
		state.mu.Lock()
		defer state.mu.Unlock()
		return state.tokens
	}, false, func() {
		_ = state.revision.Get()
		state.mu.Lock()
		t := state.tokens
		hasData := state.hasData
		cards := append([]KPICard(nil), state.cards...)
		state.mu.Unlock()

		r := t.Ruler
		p := t.Palette
		sep := float32(r.PanelSeparatorWidth)

		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Justify(s.SpaceBetween),
			s.Gap(8),
			s.Padding(0, 0, 8, 0),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(t.T(i18n.KeyResearchResearchKpis)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if hasData && len(cards) > 0 {
				kit.MicroLabel(t, t.Tf(i18n.KeyResearchDMetrics, len(cards)))
			}
		})

		if !hasData || len(cards) == 0 {
			ui.Text(t.T(i18n.KeyResearchNoKpiTelemetryRecordedYet)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}

		ui.Row().Style(
			s.Width(s.Fill),
			s.Wrap(true),
			s.Gap(8),
		).Children(func() {
			for _, card := range cards {
				c := card
				valFg := kpiValueColor(p, c.Tone)
				ui.Column().Label("KPI "+string(c.Key)).Style(
					s.MinWidth(180),
					s.Grow(1),
					s.Gap(4),
					s.Padding(10, 12),
					s.Radius(kit.RadiusMD),
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(sep),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					title := localizedKPITitle(t, c.Key, c.Title)
					detail := localizedKPIDetail(t, c.DetailText)
					ui.Text(title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextSub)),
					)
					kit.TabularText(
						c.ValueText,
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(t.UIFont.Size+4),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(valFg)),
					)
					kit.TabularText(
						detail,
						kit.MonoMicroAttrs(t, detail),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
			}
		})
	})
}

func localizedKPITitle(t kit.Tokens, key KPIKey, fallback string) string {
	switch key {
	case KPIBaselineReproduction:
		return t.T(i18n.KeyResearchBaselineReproduction)
	case KPIFullReproducibility:
		return t.T(i18n.KeyResearchFullReproducibility)
	case KPIValidConclusionsPerBudget:
		return t.T(i18n.KeyResearchConclusionsBudget)
	case KPIFaultRecovery:
		return t.T(i18n.KeyResearchFaultRecovery)
	case KPIHumanInterventions:
		return t.T(i18n.KeyResearchHumanInterventions)
	default:
		return fallback
	}
}

func localizedKPIDetail(t kit.Tokens, detail string) string {
	if detail == "manual overrides" {
		return t.T(i18n.KeyResearchKpiManualOverrides)
	}
	detail = strings.Replace(detail, " baselines", t.T(i18n.KeyResearchKpiBaselines), 1)
	detail = strings.Replace(detail, " audited runs", t.T(i18n.KeyResearchKpiAuditedRuns), 1)
	detail = strings.Replace(detail, " valid | ", t.T(i18n.KeyResearchKpiValidSep), 1)
	detail = strings.Replace(detail, " faults", t.T(i18n.KeyResearchKpiFaults), 1)
	return detail
}

func kpiValueColor(p theme.DerivedPalette, tone kit.BadgeTone) theme.RGBA {
	switch tone {
	case kit.BadgeSuccess:
		return theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface2, theme.MinContrastText)
	case kit.BadgeWarning:
		return theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface2, theme.MinContrastText)
	case kit.BadgeError:
		return theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Surface2, theme.MinContrastText)
	case kit.BadgeAccent:
		return theme.ForegroundColorWithMinimumContrast(p.UIAccentFill(), p.Surface2, theme.MinContrastText)
	default:
		return p.TextMain
	}
}
