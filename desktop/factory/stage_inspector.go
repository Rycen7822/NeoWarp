package factory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/review"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// StageInspectorProps configures the split/drawer stage detail inspector.
type StageInspectorProps struct {
	Tokens  kit.Tokens
	State   *State
	Actions Actions
}

// RenderStageInspector renders stage metadata, Chat/Diff/L1/L2/Output tabs, and Fork/Rewind actions.
func RenderStageInspector(props StageInspectorProps) ui.Element {
	t, st := bindState(props.Tokens, props.State)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	root := ui.Column().Role(ui.RoleRegion).Label(t.T(i18n.KeyFactoryInspectorTitle)).Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(220),
		s.Background(kit.ChatCanvas(p)),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
	)

	hasRunSelection := ui.NewMemo(func() bool {
		return st.ActiveRun.Get() != nil && strings.TrimSpace(st.SelectedStageKey.Get()) != ""
	})
	hasPreviewSelection := ui.NewMemo(func() bool {
		return st.ActiveRun.Get() == nil &&
			st.PreviewBlueprint.Get() != nil &&
			strings.TrimSpace(st.SelectedStageKey.Get()) != ""
	})

	headerMemo := stageMemo(st, func(run *RunDetail, stageKey string, stage StageRunView, meta BlueprintStageMeta) inspectorHeaderModel {
		return inspectorHeaderModel{
			runID:        run.RunID,
			stageRunID:   stage.StageRunID,
			displayName:  localizedStageDisplayName(t, meta, firstNonEmpty(stage.StageKey, stageKey)),
			isolation:    firstNonEmpty(stage.WorkspaceIsolation, meta.WorkspaceIsolation, "isolated"),
			status:       stage.Status,
			visitNum:     stage.VisitNum,
			attemptNum:   stage.AttemptNum,
			gitCommitSHA: stage.GitCommitSHA,
			canFork:      stage.CanFork,
			canRewind:    stage.CanRewind,
		}
	})
	metaMemo := stageMemo(st, func(run *RunDetail, _ string, stage StageRunView, meta BlueprintStageMeta) inspectorMetaModel {
		return inspectorMetaModel{
			worker:         localizedWorkerRoleName(t, firstNonEmpty(stage.Worker, meta.Worker)),
			agent:          resolveBlueprintStageAgentLabel(&run.Blueprint, meta),
			gitCommitSHA:   stage.GitCommitSHA,
			weightedTokens: stage.WeightedTokens,
			elapsedMS:      stage.ElapsedMS,
			errorMessage:   stage.ErrorMessage,
		}
	})
	tabCountsMemo := stageMemo(st, func(_ *RunDetail, stageKey string, stage StageRunView, _ BlueprintStageMeta) inspectorTabCounts {
		lowerKey := strings.ToLower(strings.TrimSpace(firstNonEmpty(stage.StageKey, stageKey)))
		return inspectorTabCounts{
			hasDiff:    strings.TrimSpace(stage.DiffPatch) != "",
			hasLogs:    strings.TrimSpace(stage.L1StderrTail) != "",
			findings:   len(stage.L2Findings),
			showReview: stage.L2TotalCount > 0 || len(stage.L2Findings) > 0 || strings.Contains(lowerKey, "review"),
			hasOutput:  strings.TrimSpace(stage.FinalOutputJSON) != "",
		}
	})
	diffTabMemo := stageMemo(st, func(_ *RunDetail, _ string, stage StageRunView, _ BlueprintStageMeta) diffTabModel {
		return diffTabModel{
			stageRunID:    stage.StageRunID,
			stageKey:      stage.StageKey,
			workspacePath: stage.WorkspacePath,
			diffFilePath:  stage.DiffFilePath,
			diffPatch:     stage.DiffPatch,
			gitCommitSHA:  stage.GitCommitSHA,
		}
	})
	chatTabMemo := stageMemo(st, func(run *RunDetail, _ string, stage StageRunView, meta BlueprintStageMeta) chatTabModel {
		return chatTabModel{
			factoryID:      run.FactoryID,
			runID:          run.RunID,
			stageRunID:     stage.StageRunID,
			stageKey:       stage.StageKey,
			status:         stage.Status,
			diffFilePath:   stage.DiffFilePath,
			latestSummary:  firstNonEmpty(stage.LatestSummary, stage.StopReason),
			conversationID: stage.ConversationID,
			lastDurableSeq: stage.LastDurableSeq,
		}
	})
	l1TabMemo := stageMemo(st, func(run *RunDetail, _ string, stage StageRunView, _ BlueprintStageMeta) l1TabModel {
		return l1TabModel{
			factoryID:    run.FactoryID,
			stageRunID:   stage.StageRunID,
			l1StderrTail: stage.L1StderrTail,
		}
	})
	outputTabMemo := stageMemo(st, func(_ *RunDetail, _ string, stage StageRunView, _ BlueprintStageMeta) string {
		return stage.FinalOutputJSON
	})

	type autoLogKey struct {
		tab        InspectorTab
		factoryID  string
		stageRunID string
	}
	var lastRequestedStageLog string
	ui.Watch(func() autoLogKey {
		tab := st.InspectorTab.Get()
		lm := l1TabMemo.Get()
		return autoLogKey{tab: tab, factoryID: lm.factoryID, stageRunID: lm.stageRunID}
	}, func(cur, _ autoLogKey) {
		if cur.tab != TabL1Logs || cur.stageRunID == "" || props.Actions.OnLoadStageLogs == nil {
			return
		}
		if cur.stageRunID == lastRequestedStageLog {
			return
		}
		if strings.TrimSpace(st.StageLogsCache.Peek()[cur.stageRunID]) != "" {
			return
		}
		lastRequestedStageLog = cur.stageRunID
		props.Actions.OnLoadStageLogs(cur.factoryID, cur.stageRunID)
	})

	root.Children(func() {
		ui.Show(hasRunSelection, func() {
			ui.Dynamic(func() {
				renderInspectorHeader(t, st, props.Actions, headerMemo.Get())
			})
			ui.Dynamic(func() {
				renderInspectorMetadataRow(t, metaMemo.Get())
			})
			ui.Dynamic(func() {
				renderInspectorTabs(t, st, st.InspectorTab.Get(), tabCountsMemo.Get())
			})

			ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Padding(10, 14),
				s.Gap(8),
				s.Overflow(s.Scroll),
			).Children(func() {
				ui.Dynamic(func() {
					switch st.InspectorTab.Get() {
					case TabDiff:
						renderStageDiffTab(t, st, props.Actions, diffTabMemo.Get())
					case TabL1Logs:
						renderStageL1LogsTab(t, st, props.Actions, l1TabMemo.Get())
					case TabL2Findings:
						run := st.ActiveRun.Get()
						stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
						if run != nil && stageKey != "" {
							stage, _ := resolveSelectedStage(run, stageKey)
							renderStageL2FindingsTab(t, stage)
						}
					case TabOutput:
						renderStageOutputTab(t, outputTabMemo.Get())
					default:
						renderStageChatTab(t, st, props.Actions, chatTabMemo.Get())
					}
				})
			})
		}, func() {
			ui.Show(hasPreviewSelection, func() {
				ui.Dynamic(func() {
					renderPreviewStageInspector(t, st, props.Actions)
				})
			}, func() {
				ui.Box().Style(s.Width(s.Fill), s.Padding(16, 14)).Children(func() {
					kit.EmptyState(kit.EmptyStateProps{
						Tokens:      t,
						Icon:        icons.Info,
						Title:       t.T(i18n.KeyFactoryInspectorTitle),
						Description: t.T(i18n.KeyFactoryInspectorEmpty),
						Centered:    true,
					})
				})
			})
		})
	})

	return root
}

type inspectorHeaderModel struct {
	runID        string
	stageRunID   string
	displayName  string
	isolation    string
	status       string
	visitNum     int
	attemptNum   int
	gitCommitSHA string
	canFork      bool
	canRewind    bool
}

type inspectorMetaModel struct {
	worker         string
	agent          string
	gitCommitSHA   string
	weightedTokens int64
	elapsedMS      int64
	errorMessage   string
}

type inspectorTabCounts struct {
	hasDiff    bool
	hasLogs    bool
	findings   int
	showReview bool
	hasOutput  bool
}

type diffTabModel struct {
	stageRunID    string
	stageKey      string
	workspacePath string
	diffFilePath  string
	diffPatch     string
	gitCommitSHA  string
}

type chatTabModel struct {
	factoryID      string
	runID          string
	stageRunID     string
	stageKey       string
	status         string
	diffFilePath   string
	latestSummary  string
	conversationID string
	lastDurableSeq int64
}

type l1TabModel struct {
	factoryID    string
	stageRunID   string
	l1StderrTail string
}

func stageMemo[T comparable](
	st *State,
	project func(run *RunDetail, stageKey string, stage StageRunView, meta BlueprintStageMeta) T,
) *ui.Memo[T] {
	return ui.NewMemo(func() T {
		run := st.ActiveRun.Get()
		stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
		if run == nil || stageKey == "" {
			var zero T
			return zero
		}
		stage, meta := resolveSelectedStage(run, stageKey)
		return project(run, stageKey, stage, meta)
	})
}

func renderInspectorHeader(t kit.Tokens, st *State, actions Actions, hm inspectorHeaderModel) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	ui.Row().Role(ui.RoleBanner).Label("Stage Inspector Header").Style(
		s.Width(s.Fill),
		s.Height(42),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 10, 0, 14),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Text(hm.displayName).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
		)
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   localizedStageStatus(t, hm.status),
			Tone:   stageBadgeTone(hm.status),
		})
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   localizedIsolation(t, hm.isolation),
			Tone:   kit.BadgeMuted,
		})
		kit.Badge(kit.BadgeProps{
			Tokens:  t,
			Text:    formatVisitRetry(t, hm.visitNum, hm.attemptNum),
			Tone:    kit.BadgeNeutral,
			Tabular: true,
		})
		ui.Spacer()

		hasCommit := strings.TrimSpace(hm.gitCommitSHA) != ""
		if hasCommit && hm.canFork {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryFork),
				Label:   t.T(i18n.KeyFactoryFork),
				Tooltip: t.T(i18n.KeyFactoryForkTooltip),
				Icon:    icons.GitFork,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					if actions.OnForkStage != nil {
						actions.OnForkStage(hm.runID, hm.stageRunID, hm.gitCommitSHA)
					}
				},
			})
		}
		if hasCommit && hm.canRewind {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryRewind),
				Label:   t.T(i18n.KeyFactoryRewind),
				Tooltip: t.T(i18n.KeyFactoryRewindTooltip),
				Icon:    icons.History,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					st.ConfirmModal.Set(&ConfirmModalState{
						Title:       t.T(i18n.KeyFactoryConfirmRewindTitle),
						Body:        t.Tf(i18n.KeyFactoryConfirmRewindBody, hm.displayName, shortCommitSHA(hm.gitCommitSHA)),
						ConfirmText: t.T(i18n.KeyFactoryRewind),
						Danger:      true,
						OnConfirm: func() {
							if actions.OnRewindStage != nil {
								actions.OnRewindStage(hm.runID, hm.stageRunID, hm.gitCommitSHA)
							}
						},
					})
				},
			})
		}
		kit.CloseButton(t, t.T(i18n.KeyCommonClose), kit.IconButtonCompact, func() {
			st.SelectedStageKey.Set("")
		})
	})
}

func renderInspectorMetadataRow(t kit.Tokens, mm inspectorMetaModel) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	sha := shortCommitSHA(mm.gitCommitSHA)
	worker := firstNonEmpty(mm.worker, "-")
	elapsed := formatElapsedMS(mm.elapsedMS)
	tokensText := formatCompactInt(mm.weightedTokens)

	ui.Row().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Wrap(true),
		s.Align(s.Center),
		s.Gap(18),
		s.Padding(6, 14),
		s.Background(kit.ChatCanvas(p)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		renderKVCell(t, t.T(i18n.KeyFactoryWorkerLabel), worker)
		if mm.agent != "" && mm.agent != "-" {
			renderKVCell(t, t.T(i18n.KeyFactoryStageAgentLabel), mm.agent)
		}
		if sha != "" {
			renderKVCell(t, t.T(i18n.KeyFactoryCheckpointSHA), sha)
		} else {
			renderMutedKVCell(t, t.T(i18n.KeyFactoryCheckpointSHA), t.T(i18n.KeyFactoryCheckpointPending))
		}
		renderKVCell(t, t.T(i18n.KeyFactoryTokensLabel), tokensText)
		renderKVCell(t, t.T(i18n.KeyFactoryElapsedLabel), elapsed)
		if strings.TrimSpace(mm.errorMessage) != "" {
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.MinWidth(0)).Children(func() {
				kit.MicroLabel(t, t.T(i18n.KeyFactoryErrorLabel))
				ui.Text(mm.errorMessage).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.UIDangerText(p.UIChatCanvas()))),
					s.SingleLine(true),
					s.Ellipsis("\u2026"),
				)
			})
		}
	})
}

func renderKVCell(t kit.Tokens, label, val string) {
	p := t.Palette
	ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
		kit.MicroLabel(t, label)
		kit.TabularText(
			val,
			kit.MonoMicroAttrs(t, val),
			s.TextColor(kit.Color(p.TextMain)),
		)
	})
}

func renderMutedKVCell(t kit.Tokens, label, val string) {
	ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
		kit.MicroLabel(t, label)
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   val,
			Tone:   kit.BadgeMuted,
		})
	})
}

func renderInspectorTabs(t kit.Tokens, st *State, active InspectorTab, counts inspectorTabCounts) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	diffCount := 0
	if counts.hasDiff {
		diffCount = 1
	}
	logsCount := 0
	if counts.hasLogs {
		logsCount = 1
	}
	outCount := 0
	if counts.hasOutput {
		outCount = 1
	}
	diffLabel := fmt.Sprintf("%s (%d)", t.T(i18n.KeyFactoryTabDiff), diffCount)
	logsLabel := fmt.Sprintf("%s (%d)", t.T(i18n.KeyFactoryTabL1Logs), logsCount)
	outLabel := fmt.Sprintf("%s (%d)", t.T(i18n.KeyFactoryTabOutput), outCount)

	opts := []kit.SegmentedOption{
		{ID: string(TabChat), Label: t.T(i18n.KeyFactoryTabChat), A11y: t.T(i18n.KeyFactoryTabChat)},
		{ID: string(TabDiff), Label: diffLabel, A11y: t.T(i18n.KeyFactoryTabDiff)},
		{ID: string(TabL1Logs), Label: logsLabel, A11y: t.T(i18n.KeyFactoryTabL1Logs)},
	}
	if counts.showReview || active == TabL2Findings {
		reviewLabel := fmt.Sprintf("%s (%d)", t.T(i18n.KeyFactoryTabL2Findings), counts.findings)
		opts = append(opts, kit.SegmentedOption{
			ID:    string(TabL2Findings),
			Label: reviewLabel,
			A11y:  t.T(i18n.KeyFactoryTabL2Findings),
		})
	}
	opts = append(opts, kit.SegmentedOption{
		ID:    string(TabOutput),
		Label: outLabel,
		A11y:  t.T(i18n.KeyFactoryTabOutput),
	})

	ui.Row().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Padding(6, 14),
		s.Background(kit.ChatCanvas(p)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		kit.SegmentedControl(kit.SegmentedProps{
			Tokens:   t,
			Label:    "Stage inspector tabs",
			Selected: string(active),
			Compact:  true,
			Options:  opts,
			OnSelect: func(id string) {
				st.InspectorTab.Set(InspectorTab(id))
			},
		})
	})
}

func renderStageChatTab(t kit.Tokens, st *State, actions Actions, cm chatTabModel) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	lowerSt := strings.ToLower(strings.TrimSpace(cm.status))
	isWaiting := lowerSt == "waiting_human" || lowerSt == "waiting_gate"
	selFactory := selectedFactoryItem(st.Factories.Get(), st.SelectedFactoryID.Get())
	globalBannerShown := selFactory != nil && selFactory.PendingApprovals > 0 && actions.OnOpenApprovals != nil
	approvals := matchingPendingApprovals(st.PendingApprovals.Get(), cm.factoryID, cm.runID)

	if (isWaiting || len(approvals) > 0) && !globalBannerShown {
		cardTitle := t.T(i18n.KeyFactoryStageApprovalCardTitle)
		cardBody := t.T(i18n.KeyFactoryStageApprovalCardFallback)
		if len(approvals) > 0 {
			rec := approvals[0]
			if strings.TrimSpace(rec.Title) != "" {
				cardTitle = strings.TrimSpace(rec.Title)
			}
			if strings.TrimSpace(rec.Summary) != "" {
				cardBody = strings.TrimSpace(rec.Summary)
			}
		}
		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Wrap(true),
			s.Gap(10),
			s.Padding(10, 12),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.StatusWarning).Alpha(0.10)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.StatusWarning).Alpha(0.42)),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(p.StatusWarning)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.AlertTriangle, 15)
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				ui.Text(cardTitle).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
				ui.Text(cardBody).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
			if actions.OnOpenApprovals != nil {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyFactoryStageOpenApprovalDetail),
					Label:   t.T(i18n.KeyFactoryStageOpenApprovalDetail),
					Icon:    icons.ShieldCheck,
					Variant: kit.ButtonSecondary,
					Compact: true,
					OnClick: func() {
						actions.OnOpenApprovals(cm.factoryID)
					},
				})
			}
		})
	}

	if strings.TrimSpace(cm.conversationID) == "" {
		ui.Text(t.T(i18n.KeyFactoryNoStageChat)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		return
	}

	summaryText := t.T(i18n.KeyFactoryChatLiveSummaryRunning)
	if cm.lastDurableSeq > 0 {
		summaryText = t.Tf(i18n.KeyFactoryChatLiveSummaryFmt, cm.lastDurableSeq)
	}
	ui.Column().Style(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(12, 14),
		s.Radius(kit.RadiusMD),
		s.Background(kit.ChatSurface(p)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		if isWaiting && globalBannerShown {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.StatusWarning)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.AlertTriangle, 13)
				})
				ui.Text(t.T(i18n.KeyFactoryStagePausedWaitBannerNote)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.StatusWarning)),
					s.Grow(1),
					s.MinWidth(0),
				)
			})
		}
		if cm.latestSummary != "" {
			ui.Text(cm.latestSummary).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
			)
		}
		if strings.TrimSpace(cm.diffFilePath) != "" {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
				ui.Text(t.Tf(i18n.KeyFactoryStageLatestDiffFmt, cm.diffFilePath)).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextSub)),
					s.Grow(1),
					s.MinWidth(0),
				)
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyFactoryStageViewDiffBtn),
					Label:   t.T(i18n.KeyFactoryStageViewDiffBtn),
					Icon:    icons.GitDiff,
					Variant: kit.ButtonSecondary,
					Compact: true,
					OnClick: func() {
						st.InspectorTab.Set(TabDiff)
					},
				})
			})
		}
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(12)).Children(func() {
			ui.Text(summaryText).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.MicroFontMinSize),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
			)
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryOpenStageChat),
				Label:   t.T(i18n.KeyFactoryOpenStageChat),
				Icon:    icons.ExternalLink,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					if actions.OnOpenStageChat != nil {
						actions.OnOpenStageChat(StageRunView{
							StageRunID:     cm.stageRunID,
							StageKey:       cm.stageKey,
							ConversationID: cm.conversationID,
							LastDurableSeq: cm.lastDurableSeq,
						})
					}
				},
			})
		})
	})
}

func renderStageDiffTab(t kit.Tokens, st *State, actions Actions, dm diffTabModel) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	hasPatch := strings.TrimSpace(dm.diffPatch) != ""
	hasCommit := strings.TrimSpace(dm.gitCommitSHA) != ""

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
		if dm.diffFilePath != "" {
			kit.TabularText(
				dm.diffFilePath,
				kit.MonoMicroAttrs(t, dm.diffFilePath),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}
		ui.Spacer()
		kit.Button(kit.ButtonProps{
			Tokens:   t,
			Text:     t.T(i18n.KeyFactoryOpenStageDiff),
			Label:    t.T(i18n.KeyFactoryOpenStageDiff),
			Icon:     icons.GitDiff,
			Variant:  kit.ButtonSecondary,
			Compact:  true,
			Disabled: !hasPatch && !hasCommit,
			OnClick: func() {
				if actions.OnOpenStageDiff != nil {
					actions.OnOpenStageDiff(StageRunView{
						StageRunID:    dm.stageRunID,
						StageKey:      dm.stageKey,
						WorkspacePath: dm.workspacePath,
						DiffFilePath:  dm.diffFilePath,
						DiffPatch:     dm.diffPatch,
						GitCommitSHA:  dm.gitCommitSHA,
					})
				}
			},
		})
	})

	if !hasPatch {
		ui.Text(t.T(i18n.KeyFactoryNoStageDiff)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		return
	}

	diffState := st.getOrBuildStageDiffState(t, dm.stageRunID, dm.diffFilePath, dm.diffPatch)
	ui.Box().Label("Stage diff preview").Style(
		s.Width(s.Fill),
		s.MaxHeight(260),
		s.Overflow(s.Scroll),
		s.BorderWidth(sep, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		editor.DiffView(diffState).Style(
			s.Width(s.Fill),
			s.MinWidth(0),
		)
	})
}

func buildFlatStageDiffState(t kit.Tokens, filePath, patch string) *editor.DiffState {
	uiTheme := theme.ToUIThemeWithRuler(t.Palette, t.Ruler)
	kit.ApplyUIFontTheme(uiTheme, t.UIFont)
	normTerm := kit.NormalizeTerminalFont(t.TerminalFont)
	ds := &editor.DiffState{
		Layout:         editor.DiffUnified,
		Editable:       false,
		Inline:         editor.DiffInlineWordAlt,
		Indicators:     editor.DiffSolidBars,
		Wrap:           false,
		FitContent:     true,
		KeepScrollbars: false,
		Font: editor.Font{
			Family: normTerm.Family,
			Size:   max(normTerm.Size-1, 12),
		},
		LineHeight: normTerm.LineHeight,
		Theme:      theme.ToDiffEditorTheme(t.Palette, uiTheme),
	}
	declarative.ApplyFlatDiffSeparator(ds, t)
	if files, err := editor.ParsePatch(patch); err == nil && len(files) > 0 {
		fp := files[0]
		if fp.NewName == "" {
			fp.NewName = filePath
		}
		if fp.OldName == "" {
			fp.OldName = filePath
		}
		ds.SetPatch(fp)
		return ds
	}
	ds.SetPatch(review.BuildToolFilePatch(filePath, patch))
	return ds
}

func renderStageL1LogsTab(t kit.Tokens, st *State, actions Actions, lm l1TabModel) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   t.T(i18n.KeyFactoryL1TailBadge),
			Tone:   kit.BadgeMuted,
		})
		ui.Spacer()
		if lm.stageRunID != "" {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryRefreshLogs),
				Label:   t.T(i18n.KeyFactoryRefreshLogs),
				Icon:    icons.Refresh,
				Variant: kit.ButtonGhost,
				Compact: true,
				OnClick: func() {
					if actions.OnLoadStageLogs != nil {
						actions.OnLoadStageLogs(lm.factoryID, lm.stageRunID)
					}
				},
			})
		}
	})

	ui.Dynamic(func() {
		logsCache := st.StageLogsCache.Get()
		logText := strings.TrimSpace(lm.l1StderrTail)
		if cached := strings.TrimSpace(logsCache[lm.stageRunID]); cached != "" {
			logText = cached
		}
		if logText == "" {
			ui.Text(t.T(i18n.KeyFactoryNoL1Logs)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}

		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Radius(kit.RadiusMD),
			s.Background(kit.ChatSurface(p)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(logText).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
	})
}

func renderStageL2FindingsTab(t kit.Tokens, stage StageRunView) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	if stage.L2TotalCount > 0 {
		verdict := firstNonEmpty(stage.L2Verdict, localizedStageStatus(t, stage.Status))
		tone := kit.BadgeNeutral
		if strings.EqualFold(verdict, "pass") || strings.EqualFold(verdict, "approved") {
			tone = kit.BadgeSuccess
		} else if strings.EqualFold(verdict, "fail") || strings.EqualFold(verdict, "blocked") {
			tone = kit.BadgeError
		}
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    t.Tf(i18n.KeyFactoryL2QuorumFmt, stage.L2PassedCount, stage.L2TotalCount, verdict),
				Tone:    tone,
				Tabular: true,
			})
		})
	}

	if len(stage.L2Findings) == 0 {
		ui.Text(t.T(i18n.KeyFactoryNoL2Findings)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		return
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(0)).Children(func() {
		for _, finding := range stage.L2Findings {
			loc := finding.File
			if finding.Line > 0 {
				loc = fmt.Sprintf("%s:%d", finding.File, finding.Line)
			}
			sevLabel, sevTone := localizedFindingSeverity(t, finding.Severity)
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(8, 0),
				s.Gap(4),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: sevLabel, Tone: sevTone})
					if loc != "" {
						kit.TabularText(
							loc,
							kit.MonoMicroAttrs(t, loc),
							s.TextColor(kit.Color(p.TextMain)),
						)
					}
					reviewer := firstNonEmpty(finding.Model, finding.Reviewer)
					if reviewer != "" {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: reviewer, Tone: kit.BadgeMuted})
					}
				})
				ui.Text(finding.Message).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
		}
	})
}

func renderStageOutputTab(t kit.Tokens, finalOutputJSON string) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	formatted := formatPrettyJSON(finalOutputJSON)
	if formatted == "" {
		ui.Text(t.T(i18n.KeyFactoryNoFinalOutput)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		return
	}

	ui.Box().Style(
		s.Width(s.Fill),
		s.Padding(10, 12),
		s.Radius(kit.RadiusMD),
		s.Background(kit.ChatSurface(p)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Text(formatted).Style(
			kit.ApplyTerminalFont(t.TerminalFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
		)
	})
}

func resolveSelectedStage(run *RunDetail, stageKey string) (StageRunView, BlueprintStageMeta) {
	var meta BlueprintStageMeta
	if run != nil && run.Blueprint.Stages != nil {
		if m, ok := run.Blueprint.Stages[stageKey]; ok {
			meta = m
		}
	}
	var best StageRunView
	found := false
	if run != nil {
		for _, sr := range run.Stages {
			if sr.StageKey == stageKey {
				best = sr
				found = true
			}
		}
	}
	if !found {
		best = StageRunView{
			StageKey:           stageKey,
			Status:             "pending",
			Worker:             meta.Worker,
			WorkspaceIsolation: meta.WorkspaceIsolation,
		}
	}
	return best, meta
}

func localizedFindingSeverity(t kit.Tokens, raw string) (string, kit.BadgeTone) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "critical":
		return t.T(i18n.KeyFactoryL2SeverityCritical), kit.BadgeError
	case "high":
		return t.T(i18n.KeyFactoryL2SeverityHigh), kit.BadgeError
	case "medium":
		return t.T(i18n.KeyFactoryL2SeverityMedium), kit.BadgeWarning
	default:
		return t.T(i18n.KeyFactoryL2SeverityLow), kit.BadgeMuted
	}
}

func formatPrettyJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var out bytes.Buffer
	if err := json.Indent(&out, []byte(trimmed), "", "  "); err == nil {
		return out.String()
	}
	return trimmed
}

func shortCommitSHA(sha string) string {
	clean := strings.TrimSpace(sha)
	if len(clean) > 8 {
		return clean[:8]
	}
	return clean
}

func resolveBlueprintStageAgentLabel(bp *BlueprintSnapshot, meta BlueprintStageMeta) string {
	var hType, modelName string
	if bp != nil && meta.Worker != "" {
		if wk, ok := bp.Workers[meta.Worker]; ok {
			if wk.Harness != nil {
				hType = strings.TrimSpace(wk.Harness.Type)
				modelName = strings.TrimSpace(wk.Harness.Model)
			}
			if modelName == "" {
				modelName = strings.TrimSpace(wk.Model)
			}
		}
	}
	if meta.Harness != nil {
		if strings.TrimSpace(meta.Harness.Type) != "" {
			hType = strings.TrimSpace(meta.Harness.Type)
		}
		if strings.TrimSpace(meta.Harness.Model) != "" {
			modelName = strings.TrimSpace(meta.Harness.Model)
		}
	}
	if strings.TrimSpace(meta.Model) != "" {
		modelName = strings.TrimSpace(meta.Model)
	}
	if strings.EqualFold(modelName, "default") {
		modelName = ""
	}
	if hType != "" {
		label := StarterAgentDisplayName(hType)
		if modelName != "" {
			return label + " (" + modelName + ")"
		}
		return label
	}
	if modelName != "" {
		return modelName
	}
	return "-"
}

func renderPreviewStageInspector(t kit.Tokens, st *State, actions Actions) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	bp := st.PreviewBlueprint.Get()
	stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
	if bp == nil || stageKey == "" {
		return
	}
	meta, ok := bp.Stages[stageKey]
	if !ok {
		return
	}
	selFactory := selectedFactoryItem(st.Factories.Get(), st.SelectedFactoryID.Get())
	displayName := localizedStageDisplayName(t, meta, stageKey)
	iso := firstNonEmpty(meta.WorkspaceIsolation, "isolated")
	agentText := resolveBlueprintStageAgentLabel(bp, meta)

	ui.Row().Role(ui.RoleBanner).Label("Stage Preview Header").Style(
		s.Width(s.Fill),
		s.Height(42),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 10, 0, 14),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Text(displayName).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
		)
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   localizedIsolation(t, iso),
			Tone:   kit.BadgeNeutral,
		})
		ui.Spacer()
		if selFactory != nil && actions.OnOpenConfig != nil && strings.TrimSpace(selFactory.RootDir) != "" {
			fCopy := *selFactory
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryOpenConfig),
				Label:   t.T(i18n.KeyFactoryOpenConfig),
				Icon:    icons.FileCode,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					actions.OnOpenConfig(fCopy.ID, fCopy.RootDir)
				},
			})
		}
		kit.CloseButton(t, t.T(i18n.KeyCommonClose), kit.IconButtonCompact, func() {
			st.SelectedStageKey.Set("")
		})
	})

	ui.Row().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Wrap(true),
		s.Align(s.Center),
		s.Gap(18),
		s.Padding(6, 14),
		s.Background(kit.ChatCanvas(p)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		renderKVCell(t, t.T(i18n.KeyFactoryWorkerLabel), localizedWorkerRoleName(t, meta.Worker))
		renderKVCell(t, t.T(i18n.KeyFactoryStageAgentLabel), agentText)
		if meta.MaxVisits == 1 {
			renderKVCell(t, t.T(i18n.KeyFactoryStageMaxVisitsLabel), t.T(i18n.KeyFactoryStageSingleRun))
		} else if meta.MaxVisits > 1 {
			renderKVCell(t, t.T(i18n.KeyFactoryStageMaxVisitsLabel), t.Tf(i18n.KeyFactoryStageMaxAttemptsFmt, meta.MaxVisits))
		}
		if meta.Checks != nil && len(meta.Checks.Commands) > 0 {
			names := make([]string, 0, len(meta.Checks.Commands))
			for _, c := range meta.Checks.Commands {
				if n := firstNonEmpty(c.Name, c.Run); n != "" {
					names = append(names, n)
				}
			}
			if len(names) > 0 {
				renderKVCell(t, t.T(i18n.KeyFactoryStageChecksLabel), strings.Join(names, ", "))
			}
		}
		if len(meta.Gates) > 0 {
			renderKVCell(t, t.T(i18n.KeyFactoryStageGatesLabel), fmt.Sprintf("%d", len(meta.Gates)))
		}
	})

	ui.Column().Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(0),
		s.Padding(10, 14),
		s.Gap(6),
		s.Overflow(s.Scroll),
	).Children(func() {
		kit.MicroLabel(t, t.T(i18n.KeyFactoryStagePromptLabel))
		promptText := strings.TrimSpace(meta.Prompt)
		if promptText == "" {
			promptText = strings.TrimSpace(meta.Description)
		}
		if promptText == "" {
			ui.Text(t.T(i18n.KeyFactoryStagePromptEmpty)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(10, 12),
			s.Radius(0, kit.RadiusSM, kit.RadiusSM, 0),
			s.Background(kit.ChatSurface(p)),
			s.BorderWidth(0, 0, 0, 2),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(promptText).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
	})
}
