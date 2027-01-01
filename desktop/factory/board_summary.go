package factory

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

// BoardSummaryInput provides the immutable factory telemetry used to build a read-only OpenUI card.
type BoardSummaryInput struct {
	Factory FactoryItem
	Run     *RunDetail
	Quotas  []QuotaScopeView
	Brake   BrakeView
	PRWatch PRWatchSummary
}

// BuildFactoryBoardSummary generates read-only OpenUI markup for Pin-to-Board and Feishu CardKit sync.
func BuildFactoryBoardSummary(in BoardSummaryInput, tokens kit.Tokens) string {
	t := kit.ResolveTokensOrDefault(tokens)
	title := strings.TrimSpace(in.Factory.Name)
	if title == "" {
		title = strings.TrimSpace(in.Factory.ID)
	}
	if title == "" {
		title = t.T(i18n.KeyFactoryBoardSummaryTitle)
	}
	subtitle := t.T(i18n.KeyFactoryBoardSummarySubtitle)
	if in.Run != nil && strings.TrimSpace(in.Run.RunID) != "" {
		subtitle = fmt.Sprintf("%s · %s", in.Run.BlueprintName, localizedRunStatus(t, in.Run.Status))
	}

	primary := selectPrimaryQuotaScope(in.Quotas)
	tokLabel := formatQuotaShortSummary(t, primary.WeightedTokensUsed+primary.WeightedTokensHeld, primary.WeightedTokensLimit)
	turnLabel := formatQuotaShortSummary(t, primary.TurnsUsed+primary.TurnsHeld, primary.TurnsLimit)
	prLabel := t.Tf(i18n.KeyFactoryBoardPRWatchFmt, in.PRWatch.OpenPRs, in.PRWatch.AttentionCount)

	var lines []string
	var rootItems []string

	lines = append(lines, fmt.Sprintf("hdr = Header(%s, %s)", strconv.Quote(title), strconv.Quote(subtitle)))
	rootItems = append(rootItems, "hdr")

	lines = append(lines, "kpis = Row([")
	lines = append(lines, fmt.Sprintf(
		"  KPI(%s, %s),",
		strconv.Quote(t.T(i18n.KeyFactoryBoardMetricActiveRuns)),
		strconv.Quote(strconv.Itoa(in.Factory.ActiveRuns)),
	))
	lines = append(lines, fmt.Sprintf(
		"  KPI(%s, %s),",
		strconv.Quote(t.T(i18n.KeyFactoryBoardMetricPendingApprovals)),
		strconv.Quote(strconv.Itoa(in.Factory.PendingApprovals)),
	))
	lines = append(lines, fmt.Sprintf(
		"  KPI(%s, %s),",
		strconv.Quote(t.T(i18n.KeyFactoryBoardMetricTokens)),
		strconv.Quote(tokLabel),
	))
	lines = append(lines, fmt.Sprintf(
		"  KPI(%s, %s),",
		strconv.Quote(t.T(i18n.KeyFactoryBoardMetricTurns)),
		strconv.Quote(turnLabel),
	))
	lines = append(lines, fmt.Sprintf(
		"  KPI(%s, %s)",
		strconv.Quote(t.T(i18n.KeyFactoryBoardMetricPRWatch)),
		strconv.Quote(prLabel),
	))
	lines = append(lines, "])")
	rootItems = append(rootItems, "kpis")

	if in.Brake.EmergencyStopped || in.Factory.EmergencyStopped {
		reason := strings.TrimSpace(in.Brake.Reason)
		if reason == "" {
			reason = t.T(i18n.KeyFactoryEmergencyStoppedBanner)
		}
		lines = append(lines, fmt.Sprintf(
			"alert = Alert(%s, %s, \"error\")",
			strconv.Quote(t.T(i18n.KeyFactoryStatusEmergencyStopped)),
			strconv.Quote(reason),
		))
		rootItems = append(rootItems, "alert")
	} else if in.Brake.State == "open" || in.Brake.State == "half_open" {
		heading := t.T(i18n.KeyFactoryBrakeOpen)
		if in.Brake.State == "half_open" {
			heading = t.T(i18n.KeyFactoryBrakeHalfOpen)
		}
		body := strings.TrimSpace(in.Brake.Reason)
		if body == "" {
			body = heading
		}
		lines = append(lines, fmt.Sprintf(
			"alert = Alert(%s, %s, \"warning\")",
			strconv.Quote(heading),
			strconv.Quote(body),
		))
		rootItems = append(rootItems, "alert")
	}

	if in.Run != nil && len(in.Run.Stages) > 0 {
		lines = append(lines, "stages = Steps([")
		for idx, st := range in.Run.Stages {
			stepState := openUIStepState(st.Status)
			dur := formatElapsedMS(st.ElapsedMS)
			if dur == "" {
				dur = "-"
			}
			detail := fmt.Sprintf("%s · %s", localizedStageStatus(t, st.Status), formatCompactInt(st.WeightedTokens)+" tok")
			comma := ","
			if idx == len(in.Run.Stages)-1 {
				comma = ""
			}
			lines = append(lines, fmt.Sprintf(
				"  StepItem(%s, %s, %s, %s)%s",
				strconv.Quote(st.StageKey),
				strconv.Quote(stepState),
				strconv.Quote(dur),
				strconv.Quote(detail),
				comma,
			))
		}
		lines = append(lines, "])")
		rootItems = append(rootItems, "stages")
	}

	if primary.DisplayUSDUsedMicroCents > 0 {
		usdText := fmt.Sprintf(
			"%s (%s)",
			formatDisplayUSD(t, primary.DisplayUSDUsedMicroCents),
			t.T(i18n.KeyFactoryQuotaUSDDisclaimer),
		)
		lines = append(lines, fmt.Sprintf("usdNote = Text(%s, \"muted\")", strconv.Quote(usdText)))
		rootItems = append(rootItems, "usdNote")
	}

	lines = append(lines, fmt.Sprintf("root = Column([%s], \"md\")", strings.Join(rootItems, ", ")))
	return strings.Join(lines, "\n")
}

func openUIStepState(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "succeeded":
		return "done"
	case "running", "pausing", "waiting_human", "waiting_gate", "scheduled_retry":
		return "active"
	case "failed", "timed_out", "cancelled", "interrupted":
		return "error"
	default:
		return "pending"
	}
}

func selectPrimaryQuotaScope(scopes []QuotaScopeView) QuotaScopeView {
	for _, sc := range scopes {
		if sc.ScopeType == factoryv1.ScopeFactory {
			return sc
		}
	}
	if len(scopes) > 0 {
		return scopes[0]
	}
	return QuotaScopeView{ScopeType: factoryv1.ScopeFactory}
}

func formatQuotaShortSummary(t kit.Tokens, committed, limit int64) string {
	if limit <= 0 {
		return fmt.Sprintf("%s / %s", formatCompactInt(committed), t.T(i18n.KeyFactoryQuotaUnlimited))
	}
	pct := float64(committed) * 100 / float64(limit)
	return fmt.Sprintf("%s / %s (%.0f%%)", formatCompactInt(committed), formatCompactInt(limit), pct)
}

func formatDisplayUSD(t kit.Tokens, microCents int64) string {
	if microCents < 0 {
		microCents = 0
	}
	usd := float64(microCents) / float64(factoryv1.UnitsPerUSD)
	return t.Tf(i18n.KeyFactoryQuotaUSDDisplayFmt, usd)
}

func formatCompactInt(v int64) string {
	if v < 0 {
		v = 0
	}
	formatUnit := func(div float64, suffix string) string {
		s := fmt.Sprintf("%.1f", float64(v)/div)
		s = strings.TrimSuffix(s, ".0")
		return s + suffix
	}
	switch {
	case v >= 1_000_000_000:
		return formatUnit(1_000_000_000, "B")
	case v >= 1_000_000:
		return formatUnit(1_000_000, "M")
	case v >= 1_000:
		return formatUnit(1_000, "k")
	default:
		return strconv.FormatInt(v, 10)
	}
}

func formatElapsedMS(ms int64) string {
	if ms <= 0 {
		return "0s"
	}
	sec := ms / 1000
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	min := sec / 60
	rem := sec % 60
	if min < 60 {
		if rem == 0 {
			return fmt.Sprintf("%dm", min)
		}
		return fmt.Sprintf("%dm %ds", min, rem)
	}
	return fmt.Sprintf("%dh %dm", min/60, min%60)
}
