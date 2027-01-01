package factory

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/declarative/diagram"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// DAGPanelProps configures the native 60 FPS blueprint DAG canvas view.
type DAGPanelProps struct {
	Tokens  kit.Tokens
	State   *State
	Actions Actions
}

// ProjectBlueprintDAG projects a frozen blueprint snapshot and stage runs into a diagram spec and overlay states.
func ProjectBlueprintDAG(detail *RunDetail, tokens kit.Tokens) (diagram.DiagramSpec, map[string]diagram.NodeRunState) {
	t := kit.ResolveTokensOrDefault(tokens)
	if detail == nil {
		return diagram.DiagramSpec{}, nil
	}

	bp := detail.Blueprint
	if len(bp.Stages) == 0 && len(detail.BlueprintSnapshotJSON) > 0 {
		if parsed, err := ParseBlueprintSnapshot(detail.BlueprintSnapshotJSON); err == nil {
			bp = parsed
		}
	}

	stageByKey := latestStageRunsByKey(detail.Stages)
	order := orderedStageKeys(bp, detail.Stages)
	if len(order) == 0 {
		return diagram.DiagramSpec{}, nil
	}

	visited := make(map[string]bool, len(stageByKey))
	for k, sr := range stageByKey {
		if sr.VisitNum > 0 || sr.AttemptNum > 0 || !strings.EqualFold(sr.Status, "pending") {
			visited[k] = true
		}
	}

	nodes := make([]diagram.NodeSpec, 0, len(order))
	nodeStates := make(map[string]diagram.NodeRunState, len(order))
	for _, key := range order {
		meta := bp.Stages[key]
		sr, hasRun := stageByKey[key]
		ns, statusStr := buildStageNodeState(t, detail.CurrentStageKey, key, meta, sr, hasRun)
		nodes = append(nodes, diagram.NodeSpec{
			ID:       key,
			Label:    firstNonEmpty(meta.DisplayName, key),
			Subtitle: ns.Detail,
			Shape:    stageDiagramShape(meta, statusStr),
			Tone:     diagram.StatusTone(ns.Status),
			Badge:    ns.Badge,
		})
		nodeStates[key] = ns
	}

	edges := projectBlueprintEdges(bp, order, visited, detail.CurrentStageKey)
	title := firstNonEmpty(detail.BlueprintName, bp.FactoryName, t.T(i18n.KeyFactoryDAGTitle))
	subtitle := localizedRunStatus(t, detail.Status)
	if sha := shortCommitSHA(detail.BlueprintSHA256); sha != "" {
		subtitle = fmt.Sprintf("%s · %s %s", subtitle, t.T(i18n.KeyFactoryFrozenSnapshot), sha)
	}

	spec := diagram.DiagramSpec{
		ID:        "factory-run-" + firstNonEmpty(detail.RunID, "preview"),
		Title:     title,
		Subtitle:  subtitle,
		Direction: diagram.DirectionLR,
		Nodes:     nodes,
		Edges:     edges,
	}
	return spec, nodeStates
}

// RenderDAGPanel renders the interactive frozen blueprint DAG with click-to-inspect stage selection.
func RenderDAGPanel(props DAGPanelProps) ui.Element {
	t, st := bindState(props.Tokens, props.State)
	p := t.Palette
	diagState := st.ensureDiagramState(t)
	lastSignature := ""
	tokensSynced := false

	ui.Watch(func() *RunDetail {
		return effectiveDAGDetail(st.ActiveRun.Get(), st.PreviewBlueprint.Get(), t)
	}, func(cur, _ *RunDetail) {
		if !tokensSynced {
			tokensSynced = true
			diagState.SetTokens(t)
		}
		if !runHasStages(cur) {
			lastSignature = ""
			return
		}
		sig := runTopologySignature(cur)
		if sig != lastSignature {
			spec, states := ProjectBlueprintDAG(cur, t)
			if len(spec.Nodes) == 0 {
				lastSignature = ""
				return
			}
			lastSignature = sig
			_ = diagState.SetSpec(spec)
			diagState.SetNodeStates(states)
			return
		}
		diagState.SetNodeStates(projectBlueprintNodeStates(cur, t))
	})
	ui.Watch(st.SelectedStageKey.Get, func(cur, _ string) {
		diagState.SetSelectedNodeID(strings.TrimSpace(cur))
	})

	hasRun := ui.NewMemo(func() bool {
		return runHasStages(effectiveDAGDetail(st.ActiveRun.Get(), st.PreviewBlueprint.Get(), t))
	})
	isPreviewOnly := ui.NewMemo(func() bool {
		return !runHasStages(st.ActiveRun.Get()) && st.PreviewBlueprint.Get() != nil && len(st.PreviewBlueprint.Get().Stages) > 0
	})

	root := ui.Column().Role(ui.RoleRegion).Label(t.T(i18n.KeyFactoryDAGTitle)).Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(180),
		s.Padding(10, 14),
		s.Background(kit.ChatCanvas(p)),
		s.Overflow(s.Scroll),
	)

	root.Children(func() {
		ui.Show(hasRun, func() {
			ui.Show(isPreviewOnly, func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(6, 10),
					s.Margin(0, 0, 8, 0),
					s.Radius(kit.RadiusMD),
					s.Background(kit.ChatSurface(p)),
				).Children(func() {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   t.T(i18n.KeyFactoryBlueprintPreviewBadge),
						Tone:   kit.BadgeAccent,
					})
					ui.Text(t.T(i18n.KeyFactoryBlueprintPreviewHint)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
						s.Grow(1),
						s.MinWidth(0),
					)
				})
			})
			diagram.View(diagram.DiagramViewProps{
				State:          diagState,
				Label:          t.T(i18n.KeyFactoryDAGTitle),
				Frameless:      true,
				SelectedNodeID: strings.TrimSpace(st.SelectedStageKey.Peek()),
				Labels: diagram.Labels{
					Title:       t.T(i18n.KeyFactoryDAGTitle),
					DirectionTB: t.T(i18n.KeyDeclarativeDirectionTB),
					DirectionLR: t.T(i18n.KeyDeclarativeDirectionLR),
					Lightbox:    t.T(i18n.KeyDeclarativeZoomLightbox),
					ResetZoom:   t.T(i18n.KeyPreviewResetZoomTo100),
					SummaryFmt:  t.T(i18n.KeyDeclarativeDiagramNodesEdges),
					Empty:       t.T(i18n.KeyFactoryDAGEmpty),
				},
				OnSelectNode: func(nodeID string) {
					clean := strings.TrimSpace(nodeID)
					if clean == "" || st.ActiveRun.Peek() == nil {
						return
					}
					st.SelectedStageKey.Set(clean)
				},
			})
		}, func() {
			ui.Dynamic(func() {
				sel := selectedFactoryItem(st.Factories.Get(), st.SelectedFactoryID.Get())
				actionText := t.T(i18n.KeyFactorySidebarEmptyAction)
				actionIcon := icons.Plus
				onAction := func() {
					openRegisterModal(st, props.Actions, nil)
				}
				if sel != nil {
					actionText = t.T(i18n.KeyFactoryCompile)
					actionIcon = icons.Refresh
					target := *sel
					onAction = func() {
						if props.Actions.OnCompileFactory != nil {
							props.Actions.OnCompileFactory(target.ID, target.RootDir)
						}
					}
				}
				ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					kit.EmptyState(kit.EmptyStateProps{
						Tokens:      t,
						Icon:        icons.Zap,
						Title:       t.T(i18n.KeyFactoryDAGTitle),
						Description: t.T(i18n.KeyFactoryDAGEmpty),
						ActionText:  actionText,
						ActionLabel: actionText,
						ActionIcon:  actionIcon,
						OnAction:    onAction,
						Centered:    true,
					})
				})
			})
		})
	})

	return root
}

func effectiveDAGDetail(active *RunDetail, preview *BlueprintSnapshot, t kit.Tokens) *RunDetail {
	if runHasStages(active) {
		return active
	}
	if preview == nil || (len(preview.Stages) == 0 && len(preview.StageOrder) == 0) {
		return nil
	}
	return &RunDetail{
		RunSummary: RunSummary{
			RunID:         "preview",
			BlueprintName: firstNonEmpty(preview.FactoryName, t.T(i18n.KeyFactoryBlueprintPreviewBadge)),
			Status:        "queued",
		},
		Blueprint: *preview,
	}
}

func runHasStages(detail *RunDetail) bool {
	if detail == nil {
		return false
	}
	if len(detail.Blueprint.StageOrder) > 0 || len(detail.Blueprint.Stages) > 0 || len(detail.Stages) > 0 {
		return true
	}
	if len(detail.BlueprintSnapshotJSON) > 0 {
		if parsed, err := ParseBlueprintSnapshot(detail.BlueprintSnapshotJSON); err == nil {
			return len(parsed.StageOrder) > 0 || len(parsed.Stages) > 0
		}
	}
	return false
}

func buildStageNodeState(
	t kit.Tokens,
	currentStageKey, key string,
	meta BlueprintStageMeta,
	sr StageRunView,
	hasRun bool,
) (diagram.NodeRunState, string) {
	isolation := firstNonEmpty(sr.WorkspaceIsolation, meta.WorkspaceIsolation, "isolated")
	statusStr := "pending"
	if hasRun && strings.TrimSpace(sr.Status) != "" {
		statusStr = sr.Status
	}
	nodeStatus := mapStageToDiagramStatus(statusStr)
	var subtitle string
	if hasRun {
		visitStr := formatVisitRetry(t, sr.VisitNum, sr.AttemptNum)
		if sr.WeightedTokens > 0 || sr.ElapsedMS > 0 {
			subtitle = visitStr + " · " + t.Tf(
				i18n.KeyFactoryDAGStageStatsFmt,
				formatCompactInt(sr.WeightedTokens),
				formatElapsedMS(sr.ElapsedMS),
			)
		} else {
			subtitle = visitStr
		}
	} else if meta.Worker != "" {
		subtitle = meta.Worker
	}
	visited := hasRun && (sr.VisitNum > 0 || sr.AttemptNum > 0 || !strings.EqualFold(sr.Status, "pending"))
	isActive := key == currentStageKey || nodeStatus == diagram.NodeStatusRunning || nodeStatus == diagram.NodeStatusWaitingHuman
	return diagram.NodeRunState{
		Status:     nodeStatus,
		Badge:      localizedIsolation(t, isolation),
		Detail:     subtitle,
		Active:     isActive,
		ActiveEdge: visited || isActive,
	}, statusStr
}

func projectBlueprintNodeStates(detail *RunDetail, tokens kit.Tokens) map[string]diagram.NodeRunState {
	t := kit.ResolveTokensOrDefault(tokens)
	if detail == nil {
		return nil
	}
	bp := detail.Blueprint
	stageByKey := latestStageRunsByKey(detail.Stages)
	order := orderedStageKeys(bp, detail.Stages)
	if len(order) == 0 {
		return nil
	}
	nodeStates := make(map[string]diagram.NodeRunState, len(order))
	for _, key := range order {
		sr, hasRun := stageByKey[key]
		nodeStates[key], _ = buildStageNodeState(t, detail.CurrentStageKey, key, bp.Stages[key], sr, hasRun)
	}
	return nodeStates
}

func runTopologySignature(detail *RunDetail) string {
	if detail == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(detail.RunID)
	b.WriteByte('|')
	b.WriteString(detail.BlueprintSHA256)
	b.WriteByte('|')
	b.WriteString(detail.Status)
	for _, key := range orderedStageKeys(detail.Blueprint, detail.Stages) {
		b.WriteByte(';')
		b.WriteString(key)
	}
	return b.String()
}

func latestStageRunsByKey(stages []StageRunView) map[string]StageRunView {
	out := make(map[string]StageRunView, len(stages))
	for _, sr := range stages {
		if strings.TrimSpace(sr.StageKey) == "" {
			continue
		}
		out[sr.StageKey] = sr
	}
	return out
}

func orderedStageKeys(bp BlueprintSnapshot, stages []StageRunView) []string {
	seen := make(map[string]bool)
	var order []string
	for _, k := range bp.StageOrder {
		if k != "" && !seen[k] {
			seen[k] = true
			order = append(order, k)
		}
	}
	var extra []string
	for k := range bp.Stages {
		if k != "" && !seen[k] {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	for _, k := range extra {
		seen[k] = true
		order = append(order, k)
	}
	for _, sr := range stages {
		if sr.StageKey != "" && !seen[sr.StageKey] {
			seen[sr.StageKey] = true
			order = append(order, sr.StageKey)
		}
	}
	return order
}

func projectBlueprintEdges(
	bp BlueprintSnapshot,
	order []string,
	visited map[string]bool,
	currentStage string,
) []diagram.EdgeSpec {
	var edges []diagram.EdgeSpec
	seen := make(map[string]bool)
	addEdge := func(from, to, label string, dashed bool, tone diagram.NodeTone) {
		if from == "" || to == "" || from == to {
			return
		}
		key := from + "->" + to + ":" + label
		if seen[key] {
			return
		}
		seen[key] = true
		style := diagram.EdgeSolid
		if dashed {
			style = diagram.EdgeDashed
		}
		active := visited[from] && (visited[to] || to == currentStage)
		edges = append(edges, diagram.EdgeSpec{
			From:   from,
			To:     to,
			Label:  label,
			Style:  style,
			Tone:   tone,
			Active: active,
		})
	}

	for _, key := range order {
		meta, ok := bp.Stages[key]
		if !ok {
			continue
		}
		for _, tr := range meta.Transitions {
			lbl := firstNonEmpty(tr.Label, tr.Condition, tr.When)
			tone := diagram.ToneNeutral
			if tr.OnFailure {
				tone = diagram.ToneError
			}
			addEdge(key, tr.To, lbl, tr.OnFailure || tr.Condition != "" || tr.When != "", tone)
		}
	}

	if len(edges) == 0 && len(order) > 1 {
		for i := 0; i < len(order)-1; i++ {
			addEdge(order[i], order[i+1], "", false, diagram.ToneNeutral)
		}
	}
	return edges
}

func mapStageToDiagramStatus(raw string) diagram.NodeStatus {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running", "pausing":
		return diagram.NodeStatusRunning
	case "waiting_human", "waiting_gate", "scheduled_retry":
		return diagram.NodeStatusWaitingHuman
	case "succeeded":
		return diagram.NodeStatusSucceeded
	case "failed", "timed_out", "interrupted":
		return diagram.NodeStatusFailed
	case "cancelled":
		return diagram.NodeStatusCancelled
	default:
		return diagram.ParseNodeStatus(raw)
	}
}

func stageDiagramShape(meta BlueprintStageMeta, status string) diagram.NodeShape {
	lowerKind := strings.ToLower(strings.TrimSpace(meta.Kind))
	lowerStatus := strings.ToLower(strings.TrimSpace(status))
	if meta.GoalGate || lowerKind == "gate" || lowerKind == "human_gate" ||
		lowerStatus == "waiting_human" || lowerStatus == "waiting_gate" {
		return diagram.ShapeDiamond
	}
	if lowerKind == "script" || lowerKind == "check" {
		return diagram.ShapeBox
	}
	return diagram.ShapeRounded
}
