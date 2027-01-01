package factory

import (
	"math"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/chart"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// QuotaBarProps configures the Factory top telemetry bar with Token/Turn chart, USD badge, and brake status.
type QuotaBarProps struct {
	Tokens  kit.Tokens
	State   *State
	Actions Actions
}

// BuildQuotaChartSpec constructs a horizontal utilization chart with 80% warn and 100% hard-stop thresholds.
func BuildQuotaChartSpec(scope QuotaScopeView, tokens kit.Tokens) chart.ChartSpec {
	t := kit.ResolveTokensOrDefault(tokens)
	tokCommitted := scope.WeightedTokensUsed + scope.WeightedTokensHeld
	turnCommitted := scope.TurnsUsed + scope.TurnsHeld

	tokPct := utilizationPercent(tokCommitted, scope.WeightedTokensLimit)
	turnPct := utilizationPercent(turnCommitted, scope.TurnsLimit)
	axisMin := 0.0
	axisMax := math.Max(100.0, math.Max(tokPct, turnPct))

	return chart.ChartSpec{
		ID:    "factory-quota-utilization",
		Title: t.T(i18n.KeyFactoryQuotaHeading),
		XAxis: chart.AxisSpec{
			Label:      "%",
			Unit:       "%",
			Scale:      chart.AxisLinear,
			Min:        &axisMin,
			Max:        &axisMax,
			FormatHint: chart.NumberFormatTabular,
		},
		YAxis: chart.AxisSpec{
			Label:      t.T(i18n.KeyFactoryQuotaHeading),
			Scale:      chart.AxisLinear,
			Categories: []string{t.T(i18n.KeyFactoryQuotaTokens), t.T(i18n.KeyFactoryQuotaTurns)},
		},
		HideAxisSummary: true,
		Series: []chart.ChartSeries{
			{
				ID:         "committed",
				Label:      t.T(i18n.KeyFactoryQuotaChartTitle),
				Kind:       chart.SeriesHorizontalBar,
				Unit:       "%",
				ColorToken: "accent",
				Points: []chart.ChartPoint{
					{X: 0, Y: &tokPct, Label: t.T(i18n.KeyFactoryQuotaTokens), ColorToken: quotaBarColorToken(tokPct)},
					{X: 1, Y: &turnPct, Label: t.T(i18n.KeyFactoryQuotaTurns), ColorToken: quotaBarColorToken(turnPct)},
				},
			},
		},
		BaselineMarkers: []chart.BaselineMarker{
			{ID: "warn-80", Label: t.T(i18n.KeyFactoryQuotaWarn80), Axis: chart.MarkerAxisX, Value: 80, Unit: "%"},
			{ID: "stop-100", Label: t.T(i18n.KeyFactoryQuotaHard100), Axis: chart.MarkerAxisX, Value: 100, Unit: "%", IsPrimary: true},
		},
	}
}

// RenderQuotaBar renders Token+Turn utilization, USD display-only badge, brake status, and Pin-to-Board trigger.
func RenderQuotaBar(props QuotaBarProps) ui.Element {
	t, st := bindState(props.Tokens, props.State)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	chartState := st.ensureQuotaChartState(t)
	var tokensSynced bool
	ui.Watch(func() QuotaScopeView {
		return selectPrimaryQuotaScope(st.Quotas.Get())
	}, func(primary, _ QuotaScopeView) {
		if !tokensSynced {
			tokensSynced = true
			chartState.SetTokens(t)
		}
		_ = chartState.SetSpec(BuildQuotaChartSpec(primary, t), chart.LayoutOptions{Width: 460, Height: 108})
	})

	root := ui.Column().Role(ui.RoleRegion).Label(t.T(i18n.KeyFactoryQuotaHeading)).Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Background(kit.ChatSurface(p)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	)

	root.Children(func() {
		ui.Dynamic(func() {
			scopes := st.Quotas.Get()
			brake := st.Brake.Get()
			selFID := st.SelectedFactoryID.Get()
			manualOpen := st.QuotaExpanded.Get()
			primary := selectPrimaryQuotaScope(scopes)

			tokCommitted := primary.WeightedTokensUsed + primary.WeightedTokensHeld
			turnCommitted := primary.TurnsUsed + primary.TurnsHeld
			idleQuiet := isQuotaIdleQuiet(primary, brake)
			if idleQuiet && !manualOpen {
				idleText := t.T(i18n.KeyFactoryQuotaIdleSummary)
				if primary.WeightedTokensLimit > 0 || primary.TurnsLimit > 0 {
					tokCap := t.T(i18n.KeyFactoryQuotaUnlimited)
					if primary.WeightedTokensLimit > 0 {
						tokCap = formatCompactInt(primary.WeightedTokensLimit)
					}
					stepCap := t.T(i18n.KeyFactoryQuotaUnlimited)
					if primary.TurnsLimit > 0 {
						stepCap = formatCompactInt(primary.TurnsLimit)
					}
					idleText = t.Tf(i18n.KeyFactoryQuotaIdleSummaryWithCapsFmt, tokCap, stepCap)
				}
				ui.Row().Style(
					s.Width(s.Fill),
					s.MinHeight(34),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(4, 14),
				).Children(func() {
					ui.Box().Style(
						s.Size(6),
						s.Radius(3),
						s.Background(kit.Color(p.StatusGreen)),
						s.NoShrink(true),
					)
					ui.Text(idleText).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.TextSub)),
						s.Grow(1),
						s.MinWidth(0),
					)
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyFactoryQuotaShowDetails),
						Label:   t.T(i18n.KeyFactoryQuotaShowDetails),
						Icon:    icons.ChevronDown,
						Variant: kit.ButtonGhost,
						Compact: true,
						OnClick: func() {
							st.QuotaExpanded.Set(true)
						},
					})
				})
				return
			}

			chartOpen := shouldExpandQuotaChart(
				manualOpen,
				tokCommitted,
				primary.WeightedTokensLimit,
				turnCommitted,
				primary.TurnsLimit,
				brake,
			)

			ui.Column().Style(s.Width(s.Fill), s.Padding(8, 14), s.Gap(8)).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Wrap(true),
					s.Align(s.Center),
					s.Gap(16),
				).Children(func() {
					renderQuotaMetricColumn(
						t,
						t.T(i18n.KeyFactoryQuotaTokens),
						formatQuotaUsageReadout(t, primary.WeightedTokensUsed, primary.WeightedTokensLimit),
						utilizationPercent(tokCommitted, primary.WeightedTokensLimit),
					)
					renderQuotaMetricColumn(
						t,
						t.T(i18n.KeyFactoryQuotaTurns),
						formatQuotaUsageReadout(t, primary.TurnsUsed, primary.TurnsLimit),
						utilizationPercent(turnCommitted, primary.TurnsLimit),
					)
					renderQuotaMetricColumn(
						t,
						t.T(i18n.KeyFactoryQuotaEstCost),
						formatDisplayUSD(t, primary.DisplayUSDUsedMicroCents),
						0,
					)

					if primary.Paused {
						kit.Badge(kit.BadgeProps{
							Tokens: t,
							Text:   t.T(i18n.KeyFactoryQuotaPausedBadge),
							Tone:   kit.BadgeError,
						})
					}

					ui.Spacer()

					renderBrakeStatusControls(t, st, props.Actions, selFID, brake)

					chartLabel := t.T(i18n.KeyFactoryQuotaShowChart)
					chartIcon := icons.ChevronDown
					if chartOpen {
						chartLabel = t.T(i18n.KeyFactoryQuotaHideChart)
						if idleQuiet {
							chartLabel = t.T(i18n.KeyFactoryQuotaHideDetails)
						}
						chartIcon = icons.ChevronUp
					}
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    chartLabel,
						Label:   chartLabel,
						Icon:    chartIcon,
						Variant: kit.ButtonGhost,
						Compact: true,
						OnClick: func() {
							st.QuotaExpanded.Set(!st.QuotaExpanded.Peek())
						},
					})
				})

				if chartOpen {
					ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.End), s.Gap(12), s.Padding(4, 0, 0, 0)).Children(func() {
						ui.Box().Style(s.Width(s.Fill), s.MaxWidth(480)).Children(func() {
							chart.View(chart.Props{
								State:     chartState,
								Label:     t.T(i18n.KeyFactoryQuotaChartTitle),
								Frameless: true,
							})
						})
						ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6), s.Padding(0, 0, 6, 0), s.NoShrink(true)).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens:  t,
								Text:    t.T(i18n.KeyFactoryQuotaWarn80),
								Tone:    kit.BadgeWarning,
								Tabular: true,
							})
							kit.Badge(kit.BadgeProps{
								Tokens:  t,
								Text:    t.T(i18n.KeyFactoryQuotaHard100),
								Tone:    kit.BadgeError,
								Tabular: true,
							})
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   t.T(i18n.KeyFactoryQuotaUSDDisclaimer),
								Tone:   kit.BadgeMuted,
							})
							kit.Button(kit.ButtonProps{
								Tokens:  t,
								Text:    t.T(i18n.KeyFactoryPinToBoard),
								Label:   t.T(i18n.KeyFactoryPinToBoard),
								Tooltip: t.T(i18n.KeyFactoryBoardSummarySubtitle),
								Icon:    icons.Pin,
								Variant: kit.ButtonSecondary,
								Compact: true,
								OnClick: func() {
									pinFactorySummaryToBoard(t, st, props.Actions)
								},
							})
						})
					})
				}
			})
		})
	})

	return root
}

func isQuotaIdleQuiet(primary QuotaScopeView, brake BrakeView) bool {
	if primary.Paused || brake.EmergencyStopped {
		return false
	}
	bs := strings.ToLower(strings.TrimSpace(brake.State))
	if bs != "" && bs != "closed" {
		return false
	}
	return primary.WeightedTokensUsed == 0 &&
		primary.WeightedTokensHeld == 0 &&
		primary.TurnsUsed == 0 &&
		primary.TurnsHeld == 0 &&
		primary.DisplayUSDUsedMicroCents == 0
}

func pinFactorySummaryToBoard(t kit.Tokens, st *State, actions Actions) {
	snap := st.CaptureSnapshot()
	var item FactoryItem
	if snap.SelectedFactory != nil {
		item = *snap.SelectedFactory
	} else {
		item.ID = snap.SelectedFactoryID
	}
	src := BuildFactoryBoardSummary(BoardSummaryInput{
		Factory: item,
		Run:     snap.ActiveRun,
		Quotas:  snap.Quotas,
		Brake:   snap.Brake,
		PRWatch: snap.PRWatch,
	}, t)
	title := strings.TrimSpace(item.Name)
	if title == "" {
		title = t.T(i18n.KeyFactoryBoardSummaryTitle)
	}
	st.Notice.Set(t.T(i18n.KeyFactoryPinnedNotice))
	if actions.OnPinToBoard != nil {
		actions.OnPinToBoard(item.ID, title, t.T(i18n.KeyFactoryBoardSummarySubtitle), src)
	}
}

func shouldExpandQuotaChart(
	manualOpen bool,
	tokCommitted, tokLimit, turnCommitted, turnLimit int64,
	brake BrakeView,
) bool {
	if manualOpen {
		return true
	}
	if brake.EmergencyStopped {
		return true
	}
	bs := strings.ToLower(strings.TrimSpace(brake.State))
	if bs == "open" || bs == "half_open" {
		return true
	}
	return utilizationPercent(tokCommitted, tokLimit) >= 80 || utilizationPercent(turnCommitted, turnLimit) >= 80
}

func renderQuotaMetricColumn(t kit.Tokens, label, readout string, pct float64) {
	p := t.Palette
	valColor := p.TextMain
	if pct >= 100 {
		valColor = p.UIDangerText(p.UIChatSurface())
	} else if pct >= 80 {
		valColor = p.StatusWarning
	}
	ui.Column().Style(s.Gap(2), s.NoShrink(true)).Children(func() {
		kit.MicroLabel(t, label)
		kit.TabularText(
			readout,
			kit.MonoMicroAttrs(t, readout),
			s.TextColor(kit.Color(valColor)),
		)
	})
}

func renderBrakeStatusControls(t kit.Tokens, st *State, actions Actions, factoryID string, brake BrakeView) {
	state := strings.ToLower(strings.TrimSpace(brake.State))
	if state == "" {
		state = "closed"
	}

	ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
		switch {
		case brake.EmergencyStopped:
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   t.T(i18n.KeyFactoryStatusEmergencyStopped),
				Tone:   kit.BadgeError,
			})
		case state == "open":
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   t.T(i18n.KeyFactoryBrakeOpen),
				Tone:   kit.BadgeError,
			})
			ui.Dynamic(func() {
				probeLabel := formatProbeCountdown(t, brake.NextProbeAtMS, st.NowTick.Get())
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    probeLabel,
					Tone:    kit.BadgeWarning,
					Tabular: true,
				})
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryBrakeReset),
				Label:   t.T(i18n.KeyFactoryBrakeReset),
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					fid := firstNonEmpty(brake.FactoryID, factoryID)
					if actions.OnResetBrake != nil && fid != "" {
						actions.OnResetBrake(fid)
					}
				},
			})
		case state == "half_open":
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   t.T(i18n.KeyFactoryBrakeHalfOpen),
				Tone:   kit.BadgeWarning,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryBrakeReset),
				Label:   t.T(i18n.KeyFactoryBrakeReset),
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					fid := firstNonEmpty(brake.FactoryID, factoryID)
					if actions.OnResetBrake != nil && fid != "" {
						actions.OnResetBrake(fid)
					}
				},
			})
		default:
			p := t.Palette
			ui.Row().Tooltip(t.T(i18n.KeyFactoryBrakeTooltip)).Style(
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(2, 6),
				s.NoShrink(true),
			).Children(func() {
				ui.Box().Style(
					s.Size(6),
					s.Radius(3),
					s.Background(kit.Color(p.StatusGreen)),
					s.NoShrink(true),
				)
				ui.Text(t.T(i18n.KeyFactoryBrakeClosed)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			})
		}
	})
}

func formatProbeCountdown(t kit.Tokens, nextProbeAtMS, nowMS int64) string {
	if nextProbeAtMS <= 0 || nowMS <= 0 || nextProbeAtMS <= nowMS {
		return t.T(i18n.KeyFactoryBrakeProbeReady)
	}
	remSec := int((nextProbeAtMS - nowMS + 999) / 1000)
	if remSec <= 0 {
		return t.T(i18n.KeyFactoryBrakeProbeReady)
	}
	return t.Tf(i18n.KeyFactoryBrakeProbeFmt, remSec)
}

func formatQuotaUsageReadout(t kit.Tokens, used, limit int64) string {
	if limit <= 0 {
		return t.Tf(
			i18n.KeyFactoryQuotaCommittedFmt,
			formatCompactInt(used),
			t.T(i18n.KeyFactoryQuotaUnlimited),
		)
	}
	return t.Tf(
		i18n.KeyFactoryQuotaCommittedFmt,
		formatCompactInt(used),
		formatCompactInt(limit),
	)
}

func utilizationPercent(committed, limit int64) float64 {
	if limit <= 0 || committed <= 0 {
		return 0
	}
	return float64(committed) * 100.0 / float64(limit)
}

func quotaBarColorToken(pct float64) string {
	switch {
	case pct >= 100:
		return "error"
	case pct >= 80:
		return "warning"
	default:
		return "accent"
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if clean := strings.TrimSpace(v); clean != "" {
			return clean
		}
	}
	return ""
}
