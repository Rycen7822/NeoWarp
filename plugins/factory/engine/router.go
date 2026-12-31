package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
)

// SemanticChoice is the structured JSON Schema output from a Tier 4 bounded semantic router.
type SemanticChoice struct {
	ChosenEdgeIndex int    `json:"chosenEdgeIndex"`
	Rationale       string `json:"rationale"`
}

// SemanticRouterFunc selects one natural-language `when` edge at temperature=0 without tools.
type SemanticRouterFunc func(
	ctx context.Context,
	modelName string,
	stageKey string,
	outcome string,
	outputJSON string,
	edges []blueprint.CompiledTransition,
) (SemanticChoice, error)

// RouteInput carries all deterministic and semantic facts needed to choose the next stage.
type RouteInput struct {
	Blueprint        *blueprint.FrozenBlueprint
	Stage            *blueprint.CompiledStage
	Outcome          string
	Output           map[string]any
	OutputJSON       string
	Context          map[string]any
	GateResults      map[string]map[string]any
	StageVisits      int
	TotalVisits      int
	ChecksPassed     bool
	PreferredLabel   string
	GoalGateOutcomes map[string]string
	StageVisitCounts map[string]int
	SemanticRouter   SemanticRouterFunc
}

// RouteDecision reports the selected next stage, routing tier (1..6), and audit rationale.
type RouteDecision struct {
	NextStage       string `json:"next_stage,omitempty"`
	Tier            int    `json:"tier"`
	Reason          string `json:"reason"`
	Rationale       string `json:"rationale,omitempty"`
	TerminalOutcome string `json:"terminal_outcome,omitempty"`
	AuditDowngraded bool   `json:"audit_downgraded,omitempty"`
}

// SelectNextStage executes the 6-tier deterministic-first hybrid routing algorithm.
func SelectNextStage(ctx context.Context, in RouteInput) (RouteDecision, error) {
	if in.Blueprint == nil || in.Stage == nil {
		return RouteDecision{}, fmt.Errorf("engine: blueprint and stage are required for routing")
	}

	outcome := strings.ToLower(strings.TrimSpace(in.Outcome))
	if outcome == "" {
		outcome = "succeeded"
	}

	exprEnv := buildRouteExprEnv(in, outcome)
	var decision RouteDecision
	matched := false

	condMatches := make([]indexedTransition, 0)
	for i, tr := range in.Stage.Transitions {
		if strings.TrimSpace(tr.Condition) == "" {
			continue
		}
		ok, err := blueprint.EvalCondition(tr.Condition, exprEnv)
		if err != nil {
			return RouteDecision{}, fmt.Errorf("eval transition condition on stage %q: %w", in.Stage.Key, err)
		}
		if ok {
			condMatches = append(condMatches, indexedTransition{idx: i, tr: tr})
		}
	}
	if len(condMatches) > 0 {
		winner := pickWeightedTransition(condMatches, true)
		decision = RouteDecision{
			NextStage: winner.Stage,
			Tier:      2,
			Reason:    "condition_matched",
		}
		matched = true
	}

	if !matched {
		preferred, suggested := resolveStructuredRouteHints(in)
		if preferred != "" || suggested != "" {
			if tr, ok := matchLabelOrSuggested(in.Stage.Transitions, preferred, suggested); ok {
				decision = RouteDecision{
					NextStage: tr.Stage,
					Tier:      3,
					Reason:    "preferred_label_matched",
				}
				matched = true
			}
		}
	}

	if !matched {
		semanticEdges := collectSemanticTransitions(in.Stage.Transitions)
		if len(semanticEdges) > 0 && in.SemanticRouter != nil {
			modelName := resolveSemanticModel(in.Blueprint, in.Stage)
			outJSON := in.OutputJSON
			if outJSON == "" && len(in.Output) > 0 {
				if b, err := json.Marshal(in.Output); err == nil {
					outJSON = string(b)
				}
			}
			choice, err := in.SemanticRouter(ctx, modelName, in.Stage.Key, outcome, outJSON, semanticEdges)
			if err != nil {
				return RouteDecision{}, fmt.Errorf("semantic router on stage %q: %w", in.Stage.Key, err)
			}
			if choice.ChosenEdgeIndex >= 0 && choice.ChosenEdgeIndex < len(semanticEdges) {
				decision = RouteDecision{
					NextStage: semanticEdges[choice.ChosenEdgeIndex].Stage,
					Tier:      4,
					Reason:    "semantic_when_matched",
					Rationale: strings.TrimSpace(choice.Rationale),
				}
				matched = true
			}
		}
	}

	if !matched && outcome == "failed" {
		onFailure := effectiveOnFailure(in.Blueprint, in.Stage)
		switch onFailure {
		case "route":
		case "succeed":
			decision.AuditDowngraded = true
		default:
			if rt := strings.TrimSpace(in.Stage.RetryTarget); rt != "" && canVisitStage(in.Blueprint, rt, in.StageVisitCounts, in.TotalVisits) {
				return RouteDecision{
					NextStage: rt,
					Tier:      5,
					Reason:    "on_failure_retry_target",
				}, nil
			}
			return RouteDecision{
				NextStage:       "",
				Tier:            5,
				Reason:          "on_failure_exit",
				TerminalOutcome: "failed",
			}, nil
		}
	}

	if !matched {
		uncond := make([]indexedTransition, 0)
		for i, tr := range in.Stage.Transitions {
			if tr.Unconditional || (strings.TrimSpace(tr.Condition) == "" && strings.TrimSpace(tr.When) == "") {
				uncond = append(uncond, indexedTransition{idx: i, tr: tr})
			}
		}
		if len(uncond) > 0 {
			winner := pickWeightedTransition(uncond, false)
			decision.NextStage = winner.Stage
			decision.Tier = 6
			if decision.AuditDowngraded {
				decision.Reason = "on_failure_succeed_fallback"
			} else {
				decision.Reason = "unconditional_fallback"
			}
		} else if len(in.Stage.Transitions) == 0 && outcome != "failed" {
			decision.NextStage = "end"
			decision.Tier = 6
			decision.Reason = "implicit_end"
		} else {
			return RouteDecision{
				NextStage:       "",
				Tier:            5,
				Reason:          "no_matching_transition",
				TerminalOutcome: "failed",
			}, nil
		}
	}

	if decision.NextStage == "end" {
		return enforceGoalGatesAtEnd(in, outcome, decision), nil
	}

	if !canVisitStage(in.Blueprint, decision.NextStage, in.StageVisitCounts, in.TotalVisits) {
		return RouteDecision{
			NextStage:       "",
			Tier:            1,
			Reason:          "visit_limit_exceeded",
			TerminalOutcome: "failed",
		}, nil
	}
	return decision, nil
}

func enforceGoalGatesAtEnd(in RouteInput, currentOutcome string, candidate RouteDecision) RouteDecision {
	outcomes := make(map[string]string, len(in.GoalGateOutcomes)+1)
	for k, v := range in.GoalGateOutcomes {
		outcomes[k] = v
	}
	if in.Stage.GoalGate {
		effOutcome := currentOutcome
		if candidate.AuditDowngraded {
			effOutcome = "succeeded"
		}
		outcomes[in.Stage.Key] = effOutcome
	}

	keys := make([]string, 0, len(outcomes))
	for k := range outcomes {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, key := range keys {
		stOutcome := strings.ToLower(strings.TrimSpace(outcomes[key]))
		if stOutcome == "succeeded" || stOutcome == "partial_success" {
			continue
		}
		retryTarget := ""
		if st, ok := in.Blueprint.Stage(key); ok && st.RetryTarget != "" {
			retryTarget = st.RetryTarget
		} else if in.Stage.RetryTarget != "" {
			retryTarget = in.Stage.RetryTarget
		}
		if retryTarget != "" && canVisitStage(in.Blueprint, retryTarget, in.StageVisitCounts, in.TotalVisits) {
			return RouteDecision{
				NextStage: retryTarget,
				Tier:      1,
				Reason:    "goal_gate_redirect:" + key,
			}
		}
		return RouteDecision{
			NextStage:       "",
			Tier:            1,
			Reason:          "goal_gate_unsatisfied:" + key,
			TerminalOutcome: "failed",
		}
	}

	candidate.TerminalOutcome = "succeeded"
	return candidate
}

type indexedTransition struct {
	idx int
	tr  blueprint.CompiledTransition
}

func pickWeightedTransition(items []indexedTransition, preserveOrderOnTie bool) blueprint.CompiledTransition {
	best := items[0]
	for _, cur := range items[1:] {
		if cur.tr.Weight > best.tr.Weight {
			best = cur
			continue
		}
		if cur.tr.Weight == best.tr.Weight && !preserveOrderOnTie {
			if cur.tr.Stage < best.tr.Stage {
				best = cur
			}
		}
	}
	return best.tr
}

func buildRouteExprEnv(in RouteInput, outcome string) map[string]any {
	outMap := in.Output
	if outMap == nil {
		outMap = map[string]any{}
	}
	ctxMap := in.Context
	if ctxMap == nil {
		ctxMap = map[string]any{}
	}
	gateMap := make(map[string]any, len(in.GateResults))
	for k, v := range in.GateResults {
		gateMap[k] = v
	}
	return map[string]any{
		"outcome": outcome,
		"output":  outMap,
		"context": ctxMap,
		"gate":    gateMap,
		"stage": map[string]any{
			"key":    in.Stage.Key,
			"visits": in.StageVisits,
		},
		"checks": map[string]any{
			"passed": in.ChecksPassed,
		},
	}
}

func resolveStructuredRouteHints(in RouteInput) (string, string) {
	preferred := strings.TrimSpace(in.PreferredLabel)
	var suggested string
	if in.Output != nil {
		if preferred == "" {
			if v, ok := in.Output["preferredLabel"].(string); ok {
				preferred = strings.TrimSpace(v)
			} else if v, ok := in.Output["preferred_label"].(string); ok {
				preferred = strings.TrimSpace(v)
			}
		}
		if v, ok := in.Output["suggestedNextStage"].(string); ok {
			suggested = strings.TrimSpace(v)
		} else if v, ok := in.Output["suggested_next_stage"].(string); ok {
			suggested = strings.TrimSpace(v)
		}
	}
	return preferred, suggested
}

func matchLabelOrSuggested(
	transitions []blueprint.CompiledTransition,
	preferred, suggested string,
) (blueprint.CompiledTransition, bool) {
	if suggested != "" {
		for _, tr := range transitions {
			if strings.EqualFold(strings.TrimSpace(tr.Stage), suggested) {
				return tr, true
			}
		}
	}
	if preferred != "" {
		normPref := normalizeAcceleratorLabel(preferred)
		for _, tr := range transitions {
			if tr.Label != "" && normalizeAcceleratorLabel(tr.Label) == normPref {
				return tr, true
			}
			if normalizeAcceleratorLabel(tr.Stage) == normPref {
				return tr, true
			}
		}
	}
	return blueprint.CompiledTransition{}, false
}

func normalizeAcceleratorLabel(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 3 && s[0] == '[' {
		if closeIdx := strings.IndexByte(s, ']'); closeIdx > 1 {
			inner := strings.TrimSpace(s[1:closeIdx])
			rest := strings.TrimSpace(s[closeIdx+1:])
			if rest != "" {
				s = rest
			} else {
				s = inner
			}
		}
	}
	return strings.ToLower(strings.TrimSpace(s))
}

func collectSemanticTransitions(transitions []blueprint.CompiledTransition) []blueprint.CompiledTransition {
	out := make([]blueprint.CompiledTransition, 0)
	for _, tr := range transitions {
		if strings.TrimSpace(tr.When) != "" {
			out = append(out, tr)
		}
	}
	return out
}

func resolveSemanticModel(bp *blueprint.FrozenBlueprint, stage *blueprint.CompiledStage) string {
	if bp != nil {
		for _, sc := range bp.Scorers {
			if sc != nil && strings.TrimSpace(sc.Model) != "" {
				return strings.TrimSpace(sc.Model)
			}
		}
	}
	if stage != nil {
		if stage.Harness != nil && strings.TrimSpace(stage.Harness.Model) != "" {
			return strings.TrimSpace(stage.Harness.Model)
		}
		if strings.TrimSpace(stage.Model) != "" {
			return strings.TrimSpace(stage.Model)
		}
	}
	return ""
}

func effectiveOnFailure(bp *blueprint.FrozenBlueprint, stage *blueprint.CompiledStage) string {
	if stage != nil && strings.TrimSpace(stage.OnFailure) != "" {
		return strings.ToLower(strings.TrimSpace(stage.OnFailure))
	}
	if bp != nil && strings.TrimSpace(bp.OnFailure) != "" {
		return strings.ToLower(strings.TrimSpace(bp.OnFailure))
	}
	return "exit"
}

func canVisitStage(
	bp *blueprint.FrozenBlueprint,
	target string,
	visitCounts map[string]int,
	totalVisits int,
) bool {
	if target == "" || target == "end" {
		return true
	}
	if bp.MaxTotalVisits > 0 && totalVisits >= bp.MaxTotalVisits {
		return false
	}
	st, ok := bp.Stage(target)
	if !ok {
		return false
	}
	if st.MaxVisits > 0 && visitCounts[target] >= st.MaxVisits {
		return false
	}
	return true
}
