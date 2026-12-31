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
		s.MinHeight(220),
		s.MaxHeight(420),
		s.Background(kit.ChatCanvas(p)),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.Overflow(s.Clip),
	)

	hasSelection := ui.NewMemo(func() bool {
		return st.ActiveRun.Get() != nil && strings.TrimSpace(st.SelectedStageKey.Get()) != ""
	})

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
	headerMemo := ui.NewMemoFunc(func() inspectorHeaderModel {
		run := st.ActiveRun.Get()
		stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
		if run == nil || stageKey == "" {
			return inspectorHeaderModel{}
		}
		stage, meta := resolveSelectedStage(run, stageKey)
		return inspectorHeaderModel{
			runID:        run.RunID,
			stageRunID:   stage.StageRunID,
			displayName:  firstNonEmpty(meta.DisplayName, stage.StageKey, stageKey),
			isolation:    firstNonEmpty(stage.WorkspaceIsolation, meta.WorkspaceIsolation, "isolated"),
			status:       stage.Status,
			visitNum:     stage.VisitNum,
			attemptNum:   stage.AttemptNum,
			gitCommitSHA: stage.GitCommitSHA,
			canFork:      stage.CanFork,
			canRewind:    stage.CanRewind,
		}
	}, func(a, b inspectorHeaderModel) bool { return a == b })

	type inspectorMetaModel struct {
		worker         string
		gitCommitSHA   string
		weightedTokens int64
		elapsedMS      int64
		errorMessage   string
	}
	metaMemo := ui.NewMemoFunc(func() inspectorMetaModel {
		run := st.ActiveRun.Get()
		stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
		if run == nil || stageKey == "" {
			return inspectorMetaModel{}
		}
		stage, meta := resolveSelectedStage(run, stageKey)
		return inspectorMetaModel{
			worker:         firstNonEmpty(stage.Worker, meta.Worker),
			gitCommitSHA:   stage.GitCommitSHA,
			weightedTokens: stage.WeightedTokens,
			elapsedMS:      stage.ElapsedMS,
			errorMessage:   stage.ErrorMessage,
		}
	}, func(a, b inspectorMetaModel) bool { return a == b })

	type diffTabModel struct {
		stageRunID   string
		stageKey     string
		diffFilePath string
		diffPatch    string
		gitCommitSHA string
	}
	diffTabMemo := ui.NewMemoFunc(func() diffTabModel {
		run := st.ActiveRun.Get()
		stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
		if run == nil || stageKey == "" {
			return diffTabModel{}
		}
		stage, _ := resolveSelectedStage(run, stageKey)
		return diffTabModel{
			stageRunID:   stage.StageRunID,
			stageKey:     stage.StageKey,
			diffFilePath: stage.DiffFilePath,
			diffPatch:    stage.DiffPatch,
			gitCommitSHA: stage.GitCommitSHA,
		}
	}, func(a, b diffTabModel) bool { return a == b })

	type chatTabModel struct {
		stageRunID     string
		stageKey       string
		conversationID string
		lastDurableSeq int64
	}
	chatTabMemo := ui.NewMemoFunc(func() chatTabModel {
		run := st.ActiveRun.Get()
		stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
		if run == nil || stageKey == "" {
			return chatTabModel{}
		}
		stage, _ := resolveSelectedStage(run, stageKey)
		return chatTabModel{
			stageRunID:     stage.StageRunID,
			stageKey:       stage.StageKey,
			conversationID: stage.ConversationID,
			lastDurableSeq: stage.LastDurableSeq,
		}
	}, func(a, b chatTabModel) bool { return a == b })

	type l1TabModel struct {
		factoryID    string
		stageRunID   string
		l1StderrTail string
	}
	l1TabMemo := ui.NewMemoFunc(func() l1TabModel {
		run := st.ActiveRun.Get()
		stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
		if run == nil || stageKey == "" {
			return l1TabModel{}
		}
		stage, _ := resolveSelectedStage(run, stageKey)
		return l1TabModel{
			factoryID:    run.FactoryID,
			stageRunID:   stage.StageRunID,
			l1StderrTail: stage.L1StderrTail,
		}
	}, func(a, b l1TabModel) bool { return a == b })

	type outputTabModel struct {
		finalOutputJSON string
	}
	outputTabMemo := ui.NewMemoFunc(func() outputTabModel {
		run := st.ActiveRun.Get()
		stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
		if run == nil || stageKey == "" {
			return outputTabModel{}
		}
		stage, _ := resolveSelectedStage(run, stageKey)
		return outputTabModel{finalOutputJSON: stage.FinalOutputJSON}
	}, func(a, b outputTabModel) bool { return a == b })

	root.Children(func() {
		ui.Show(hasSelection, func() {
			ui.Dynamic(func() {
				hm := headerMemo.Get()
				renderInspectorHeader(t, st, props.Actions, hm.runID, hm.displayName, hm.isolation, StageRunView{
					StageRunID:   hm.stageRunID,
					Status:       hm.status,
					VisitNum:     hm.visitNum,
					AttemptNum:   hm.attemptNum,
					GitCommitSHA: hm.gitCommitSHA,
					CanFork:      hm.canFork,
					CanRewind:    hm.canRewind,
				})
			})
			ui.Dynamic(func() {
				mm := metaMemo.Get()
				renderInspectorMetadataRow(t, mm.worker, StageRunView{
					GitCommitSHA:   mm.gitCommitSHA,
					WeightedTokens: mm.weightedTokens,
					ElapsedMS:      mm.elapsedMS,
					ErrorMessage:   mm.errorMessage,
				})
			})
			ui.Dynamic(func() {
				renderInspectorTabs(t, st, st.InspectorTab.Get())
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
						dm := diffTabMemo.Get()
						renderStageDiffTab(t, st, props.Actions, StageRunView{
							StageRunID:   dm.stageRunID,
							StageKey:     dm.stageKey,
							DiffFilePath: dm.diffFilePath,
							DiffPatch:    dm.diffPatch,
							GitCommitSHA: dm.gitCommitSHA,
						})
					case TabL1Logs:
						lm := l1TabMemo.Get()
						renderStageL1LogsTab(t, st, props.Actions, lm.factoryID, StageRunView{
							StageRunID:   lm.stageRunID,
							L1StderrTail: lm.l1StderrTail,
						})
					case TabL2Findings:
						run := st.ActiveRun.Get()
						stageKey := strings.TrimSpace(st.SelectedStageKey.Get())
						if run != nil && stageKey != "" {
							stage, _ := resolveSelectedStage(run, stageKey)
							renderStageL2FindingsTab(t, stage)
						}
					case TabOutput:
						om := outputTabMemo.Get()
						renderStageOutputTab(t, StageRunView{FinalOutputJSON: om.finalOutputJSON})
					default:
						cm := chatTabMemo.Get()
						renderStageChatTab(t, props.Actions, StageRunView{
							StageRunID:     cm.stageRunID,
							StageKey:       cm.stageKey,
							ConversationID: cm.conversationID,
							LastDurableSeq: cm.lastDurableSeq,
						})
					}
				})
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

	return root
}

func renderInspectorHeader(
	t kit.Tokens,
	st *State,
	actions Actions,
	runID, displayName, isolation string,
	stage StageRunView,
) {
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
		ui.Text(displayName).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
		)
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   localizedStageStatus(t, stage.Status),
			Tone:   stageBadgeTone(stage.Status),
		})
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   localizedIsolation(t, isolation),
			Tone:   kit.BadgeMuted,
		})
		kit.Badge(kit.BadgeProps{
			Tokens:  t,
			Text:    formatVisitRetry(t, stage.VisitNum, stage.AttemptNum),
			Tone:    kit.BadgeNeutral,
			Tabular: true,
		})
		ui.Spacer()

		hasCommit := strings.TrimSpace(stage.GitCommitSHA) != ""
		canFork := hasCommit && stage.CanFork
		canRewind := hasCommit && stage.CanRewind
		kit.Button(kit.ButtonProps{
			Tokens:   t,
			Text:     t.T(i18n.KeyFactoryFork),
			Label:    t.T(i18n.KeyFactoryFork),
			Tooltip:  t.T(i18n.KeyFactoryForkTooltip),
			Icon:     icons.GitFork,
			Variant:  kit.ButtonSecondary,
			Compact:  true,
			Disabled: !canFork,
			OnClick: func() {
				if actions.OnForkStage != nil {
					actions.OnForkStage(runID, stage.StageRunID, stage.GitCommitSHA)
				}
			},
		})
		kit.Button(kit.ButtonProps{
			Tokens:   t,
			Text:     t.T(i18n.KeyFactoryRewind),
			Label:    t.T(i18n.KeyFactoryRewind),
			Tooltip:  t.T(i18n.KeyFactoryRewindTooltip),
			Icon:     icons.History,
			Variant:  kit.ButtonSecondary,
			Compact:  true,
			Disabled: !canRewind,
			OnClick: func() {
				if actions.OnRewindStage != nil {
					actions.OnRewindStage(runID, stage.StageRunID, stage.GitCommitSHA)
				}
			},
		})
		kit.CloseButton(t, t.T(i18n.KeyCommonClose), kit.IconButtonCompact, func() {
			st.SelectedStageKey.Set("")
		})
	})
}

func renderInspectorMetadataRow(t kit.Tokens, worker string, stage StageRunView) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	sha := shortCommitSHA(stage.GitCommitSHA)
	if sha == "" {
		sha = "-"
	}
	if worker == "" {
		worker = "-"
	}
	elapsed := formatElapsedMS(stage.ElapsedMS)
	tokensText := formatCompactInt(stage.WeightedTokens)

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
		renderKVCell(t, t.T(i18n.KeyFactoryCheckpointSHA), sha)
		renderKVCell(t, t.T(i18n.KeyFactoryTokensLabel), tokensText)
		renderKVCell(t, t.T(i18n.KeyFactoryElapsedLabel), elapsed)
		if strings.TrimSpace(stage.ErrorMessage) != "" {
			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.MinWidth(0)).Children(func() {
				kit.MicroLabel(t, t.T(i18n.KeyFactoryErrorLabel))
				ui.Text(stage.ErrorMessage).Style(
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

func renderInspectorTabs(t kit.Tokens, st *State, active InspectorTab) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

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
			Options: []kit.SegmentedOption{
				{ID: string(TabChat), Label: t.T(i18n.KeyFactoryTabChat), A11y: t.T(i18n.KeyFactoryTabChat)},
				{ID: string(TabDiff), Label: t.T(i18n.KeyFactoryTabDiff), A11y: t.T(i18n.KeyFactoryTabDiff)},
				{ID: string(TabL1Logs), Label: t.T(i18n.KeyFactoryTabL1Logs), A11y: t.T(i18n.KeyFactoryTabL1Logs)},
				{ID: string(TabL2Findings), Label: t.T(i18n.KeyFactoryTabL2Findings), A11y: t.T(i18n.KeyFactoryTabL2Findings)},
				{ID: string(TabOutput), Label: t.T(i18n.KeyFactoryTabOutput), A11y: t.T(i18n.KeyFactoryTabOutput)},
			},
			OnSelect: func(id string) {
				st.InspectorTab.Set(InspectorTab(id))
			},
		})
	})
}

func renderStageChatTab(t kit.Tokens, actions Actions, stage StageRunView) {
	p := t.Palette
	hasSession := strings.TrimSpace(stage.ConversationID) != ""
	if !hasSession {
		ui.Text(t.T(i18n.KeyFactoryNoStageChat)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		return
	}

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(10)).Children(func() {
		sessionText := t.Tf(i18n.KeyFactoryChatSessionFmt, stage.ConversationID, stage.LastDurableSeq)
		kit.TabularText(
			sessionText,
			kit.MonoMicroAttrs(t, sessionText),
			s.TextColor(kit.Color(p.TextMain)),
		)
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyFactoryOpenStageChat),
			Label:   t.T(i18n.KeyFactoryOpenStageChat),
			Icon:    icons.ExternalLink,
			Variant: kit.ButtonPrimary,
			Compact: true,
			OnClick: func() {
				if actions.OnOpenStageChat != nil {
					actions.OnOpenStageChat(stage)
				}
			},
		})
	})
}

func renderStageDiffTab(t kit.Tokens, st *State, actions Actions, stage StageRunView) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	hasPatch := strings.TrimSpace(stage.DiffPatch) != ""
	hasCommit := strings.TrimSpace(stage.GitCommitSHA) != ""

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
		if stage.DiffFilePath != "" {
			kit.TabularText(
				stage.DiffFilePath,
				kit.MonoMicroAttrs(t, stage.DiffFilePath),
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
					actions.OnOpenStageDiff(stage)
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

	diffState := st.getOrBuildStageDiffState(t, stage.StageRunID, stage.DiffFilePath, stage.DiffPatch)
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

func renderStageL1LogsTab(t kit.Tokens, st *State, actions Actions, factoryID string, stage StageRunView) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		kit.Badge(kit.BadgeProps{
			Tokens: t,
			Text:   t.T(i18n.KeyFactoryL1TailBadge),
			Tone:   kit.BadgeMuted,
		})
		ui.Spacer()
		if stage.StageRunID != "" {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryRefreshLogs),
				Label:   t.T(i18n.KeyFactoryRefreshLogs),
				Icon:    icons.Refresh,
				Variant: kit.ButtonGhost,
				Compact: true,
				OnClick: func() {
					if actions.OnLoadStageLogs != nil {
						actions.OnLoadStageLogs(factoryID, stage.StageRunID)
					}
				},
			})
		}
	})

	ui.Dynamic(func() {
		logsCache := st.StageLogsCache.Get()
		logText := strings.TrimSpace(stage.L1StderrTail)
		if cached := strings.TrimSpace(logsCache[stage.StageRunID]); cached != "" {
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

func renderStageOutputTab(t kit.Tokens, stage StageRunView) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	formatted := formatPrettyJSON(stage.FinalOutputJSON)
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
