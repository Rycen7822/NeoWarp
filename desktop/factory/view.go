package factory

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// PaneProps configures the top-level PaneFactory view and overlays.
type PaneProps struct {
	Tokens  kit.Tokens
	State   *State
	Actions Actions
}

// RenderPane renders PaneFactory with run selector, quota bar, DAG panel, inspector, and modals.
func RenderPane(props PaneProps) ui.Element {
	t, st := bindState(props.Tokens, props.State)
	p := t.Palette

	root := ui.Column().Role(ui.RoleMain).Label(t.T(i18n.KeyFactoryTitle)).Style(
		s.Position(s.Relative),
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
		s.Background(kit.ChatCanvas(p)),
		s.TextColor(kit.Color(p.TextMain)),
		s.Overflow(s.Clip),
	)

	hasContent := ui.NewMemo(func() bool {
		return st.PluginConnected.Get() || len(st.Factories.Get()) > 0
	})

	hasFactories := ui.NewMemo(func() bool {
		return len(st.Factories.Get()) > 0
	})

	root.Children(func() {
		renderPaneHeader(t, st, props.Actions)
		renderStatusBanners(t, st, props.Actions)

		ui.Show(hasContent, func() {
			ui.Show(hasFactories, func() {
				RenderQuotaBar(QuotaBarProps{Tokens: t, State: st, Actions: props.Actions})
			})

			ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Overflow(s.Clip),
			).Children(func() {
				RenderDAGPanel(DAGPanelProps{Tokens: t, State: st, Actions: props.Actions})
				ui.Show(func() bool {
					return strings.TrimSpace(st.SelectedStageKey.Get()) != ""
				}, func() {
					RenderStageInspector(StageInspectorProps{Tokens: t, State: st, Actions: props.Actions})
				})
			})
		}, func() {
			ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				kit.EmptyState(kit.EmptyStateProps{
					Tokens:      t,
					Icon:        icons.Zap,
					Title:       t.T(i18n.KeyFactoryPluginDisabledTitle),
					Description: t.T(i18n.KeyFactoryPluginDisabledDesc),
					ActionText:  t.T(i18n.KeyFactoryOpenSettings),
					ActionLabel: t.T(i18n.KeyFactoryOpenSettings),
					ActionIcon:  icons.Settings,
					OnAction:    props.Actions.OnOpenSettings,
					Centered:    true,
				})
			})
		})

		RenderOverlays(t, st, props.Actions)
	})

	return root
}

// RenderOverlays mounts Emergency STOP, Setup/Edit Factory, Start Run, and Confirmation modals.
func RenderOverlays(tokens kit.Tokens, st *State, actions Actions) {
	t, st := bindState(tokens, st)
	renderEmergencyStopDialog(t, st, actions)
	renderRegisterFactoryDialog(t, st, actions)
	renderStartRunDialog(t, st, actions)
	renderConfirmDialog(t, st)
}

func selectedFactoryItem(factories []FactoryItem, selFID string) *FactoryItem {
	for idx := range factories {
		if factories[idx].ID == selFID {
			cp := factories[idx]
			return &cp
		}
	}
	return nil
}

func effectiveSafetyPresetFor(item *FactoryItem) factoryv1.SafetyPreset {
	if item == nil {
		return factoryv1.SafetyBalanced
	}
	if item.EffectiveSafetyPreset != "" {
		return item.EffectiveSafetyPreset
	}
	if item.SafetyPreset != "" {
		return item.SafetyPreset
	}
	return factoryv1.SafetyBalanced
}

func effectiveSafetyPresetForRun(run *RunDetail, item *FactoryItem) factoryv1.SafetyPreset {
	if run != nil {
		if run.SafetyPreset != "" {
			return run.SafetyPreset
		}
		if run.Blueprint.SafetyPreset != "" {
			return run.Blueprint.SafetyPreset
		}
	}
	return effectiveSafetyPresetFor(item)
}

func renderPaneHeader(t kit.Tokens, st *State, actions Actions) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	ui.Row().Role(ui.RoleBanner).Label("Factory Header").Style(
		s.Width(s.Fill),
		s.MinHeight(44),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Wrap(true),
		s.Gap(8),
		s.Padding(6, 14),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, sep, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Dynamic(func() {
			factories := st.Factories.Get()
			selFID := st.SelectedFactoryID.Get()
			runs := st.Runs.Get()
			selRunID := st.SelectedRunID.Get()
			activeRun := st.ActiveRun.Get()
			brake := st.Brake.Get()
			nowMS := st.NowTick.Peek()

			selFactory := selectedFactoryItem(factories, selFID)
			title := t.T(i18n.KeyFactoryTitle)
			preset := effectiveSafetyPresetFor(selFactory)
			stopped := brake.EmergencyStopped
			if selFactory != nil {
				title = firstNonEmpty(selFactory.Name, selFactory.ID, title)
				stopped = stopped || selFactory.EmergencyStopped
			}

			ui.Row().Style(s.Align(s.Center), s.Gap(8), s.NoShrink(true)).Children(func() {
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
				)
				renderInfoPopoverButton(
					t,
					t.T(i18n.KeyFactoryInfoButtonLabel),
					t.T(i18n.KeyFactoryDAGPreviewSubtitle),
					t.T(i18n.KeyFactoryBlueprintPreviewHint),
				)
				if selFactory != nil {
					if activeRun != nil {
						runPreset := effectiveSafetyPresetForRun(activeRun, selFactory)
						runModeTone := kit.BadgeNeutral
						if runPreset == factoryv1.SafetyStrict {
							runModeTone = kit.BadgeSuccess
						} else if runPreset == factoryv1.SafetyPermissive {
							runModeTone = kit.BadgeWarning
						}
						ui.Box().Tooltip(localizedSafetyPresetHint(t, runPreset)).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   localizedRunModeBadge(t, runPreset),
								Tone:   runModeTone,
							})
						})
					} else {
						policyTip := t.Tf(i18n.KeyFactorySafetyPolicyClickableTipFmt, localizedSafetyPreset(t, preset))
						policyTone := kit.BadgeSuccess
						if preset == factoryv1.SafetyPermissive {
							policyTone = kit.BadgeWarning
						}
						ui.Box().Tooltip(policyTip).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   localizedSafetyPolicyBadge(t, preset),
								Tone:   policyTone,
							})
						})
					}
				}
				approvalBannerActive := selFactory != nil && selFactory.PendingApprovals > 0 && actions.OnOpenApprovals != nil
				if activeRun != nil && strings.TrimSpace(activeRun.Status) != "" {
					stLower := strings.ToLower(strings.TrimSpace(activeRun.Status))
					if !(approvalBannerActive && (stLower == "waiting_human" || stLower == "waiting_gate")) {
						kit.Badge(kit.BadgeProps{
							Tokens: t,
							Text:   localizedRunStatus(t, activeRun.Status),
							Tone:   runBadgeTone(activeRun.Status),
						})
					}
				}
			})

			if len(runs) > 0 {
				opts := make([]kit.SelectOption, 0, len(runs))
				for _, r := range runs {
					lbl := firstNonEmpty(r.TaskSummary, r.BlueprintName, shortRunID(r.RunID))
					age := formatRelativeAge(t, r.CreatedAtMS, nowMS)
					sub := localizedRunStatus(t, r.Status)
					if age != "" {
						sub = age + " · " + sub
					} else {
						sub = shortRunID(r.RunID) + " · " + sub
					}
					opts = append(opts, kit.SelectOption{ID: r.RunID, Label: lbl, Subtitle: sub})
				}
				kit.SelectField(kit.SelectFieldProps{
					Tokens:      t,
					Label:       t.T(i18n.KeyFactoryRunSelector),
					Placeholder: t.T(i18n.KeyFactoryNoRuns),
					SelectedID:  selRunID,
					Options:     opts,
					MaxWidth:    260,
					PopoverW:    320,
					OnSelect: func(id string) {
						st.SelectedRunID.Set(id)
						if actions.OnSelectRun != nil {
							actions.OnSelectRun(id)
						}
					},
				})
			}

			ui.Spacer()

			ui.Row().Style(s.Align(s.Center), s.Gap(6), s.NoShrink(true)).Children(func() {
				runActive := activeRun != nil && isRunInFlightStatus(activeRun.Status)
				if selFactory != nil {
					fCopy := *selFactory
					canRun := !stopped && !strings.EqualFold(fCopy.Status, "archived")
					if !runActive {
						kit.Button(kit.ButtonProps{
							Tokens:   t,
							Text:     t.T(i18n.KeyFactoryStartRun),
							Label:    t.T(i18n.KeyFactoryStartRun),
							Icon:     icons.Play,
							Variant:  kit.ButtonPrimary,
							Compact:  true,
							Disabled: !canRun,
							OnClick: func() {
								openStartRunModal(t, st, actions, fCopy, "")
							},
						})
					}
				}
				if activeRun != nil {
					renderRunLifecycleButtons(t, st, actions, selFactory, *activeRun)
				}
				if selFactory != nil {
					fCopy := *selFactory
					if stopped {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyFactoryEmergencyResume),
							Label:   t.T(i18n.KeyFactoryEmergencyResume),
							Icon:    icons.Play,
							Variant: kit.ButtonSecondary,
							Compact: true,
							OnClick: func() {
								if actions.OnEmergencyResume != nil {
									actions.OnEmergencyResume(fCopy.ID)
								}
							},
						})
					}
					renderFactoryHeaderOverflowMenu(t, st, actions, fCopy, stopped)
				}
				if actions.OnClosePane != nil {
					ui.Box().Style(
						s.Width(1),
						s.MinWidth(1),
						s.Height(16),
						s.Background(kit.Color(p.Outline)),
						s.Margin(0, 2),
						s.NoShrink(true),
					)
					ui.Box().Tooltip(t.T(i18n.KeyFactoryClosePaneBackgroundTip)).Children(func() {
						kit.CloseButton(t, t.T(i18n.KeyFactoryClosePane), kit.IconButtonCompact, actions.OnClosePane)
					})
				}
			})
		})
	})
}

func isRunInFlightStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "queued", "paused", "waiting_human", "waiting_gate":
		return true
	default:
		return false
	}
}

func renderFactoryHeaderOverflowMenu(
	t kit.Tokens,
	st *State,
	actions Actions,
	fCopy FactoryItem,
	stopped bool,
) {
	p := t.Palette
	buildMenu := func(m *ui.Menu) {
		kit.MenuMotion(m)
		if actions.OnCompileFactory != nil {
			m.Item(t.T(i18n.KeyFactoryCompile)).OnClick(func() {
				actions.OnCompileFactory(fCopy.ID, fCopy.RootDir)
			})
		}
		if actions.OnOpenConfig != nil && strings.TrimSpace(fCopy.RootDir) != "" {
			m.Item(t.T(i18n.KeyFactoryOpenConfig)).OnClick(func() {
				actions.OnOpenConfig(fCopy.ID, fCopy.RootDir)
			})
		}
		m.Item(t.T(i18n.KeyFactoryEditFactory)).OnClick(func() {
			openRegisterModal(st, actions, &fCopy)
		})
		if actions.OnOpenSettings != nil {
			m.Item(t.T(i18n.KeyFactoryMenuSafetySettings)).OnClick(actions.OnOpenSettings)
		}
		m.Item(t.T(i18n.KeyFactoryPinToBoard)).OnClick(func() {
			pinFactorySummaryToBoard(t, st, actions)
		})
		if !stopped {
			m.Separator()
			m.Item(t.T(i18n.KeyFactoryEmergencyStop)).Danger().OnClick(func() {
				st.EmergencyModal.Set(&EmergencyStopModalState{
					FactoryID:   fCopy.ID,
					FactoryName: firstNonEmpty(fCopy.Name, fCopy.ID),
				})
			})
		}
		if actions.OnDeleteFactory != nil {
			m.Separator()
			m.Item(t.T(i18n.KeyFactoryDeleteFactory)).Danger().OnClick(func() {
				st.ConfirmModal.Set(&ConfirmModalState{
					Title:       t.T(i18n.KeyFactoryConfirmDeleteTitle),
					Body:        t.Tf(i18n.KeyFactoryConfirmDeleteBody, firstNonEmpty(fCopy.Name, fCopy.ID)),
					ConfirmText: t.T(i18n.KeyFactoryDeleteFactory),
					Danger:      true,
					OnConfirm: func() {
						actions.OnDeleteFactory(fCopy.ID)
					},
				})
			})
		}
	}
	moreBtn := ui.Row().
		Role(ui.RoleButton).
		Label(t.T(i18n.KeyFactoryMoreActions)).
		Tooltip(t.T(i18n.KeyFactoryMoreActions)).
		Focusable().
		Style(
			s.Size(28, 28),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.TextColor(kit.Color(p.TextSub)),
			s.BorderWidth(0),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
			kit.FocusRingShadow(t),
		).
		PopoverMenuButton(buildMenu, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
	moreBtn.Children(func() {
		icons.Render(icons.MoreHorizontal, 15)
	})
}

func openStartRunModal(t kit.Tokens, st *State, actions Actions, item FactoryItem, defaultTask string) {
	if actions.OnLaunchRun == nil && actions.OnStartRun != nil {
		actions.OnStartRun(item.ID)
		return
	}
	var bp *BlueprintSnapshot
	if cur := st.ActiveRun.Peek(); cur != nil && len(cur.Blueprint.Stages) > 0 {
		cp := cur.Blueprint
		bp = &cp
	} else if prev := st.PreviewBlueprint.Peek(); prev != nil && len(prev.Stages) > 0 {
		bp = prev
	}
	stageLabels, agentSummary := summarizeBlueprintForRunModal(t, bp)
	primaryQuota := selectPrimaryQuotaScope(st.Quotas.Peek())
	st.StartRunModal.Set(&StartRunModalState{
		FactoryID:    item.ID,
		FactoryName:  firstNonEmpty(item.Name, item.ID),
		RootDir:      item.RootDir,
		SafetyPreset: effectiveSafetyPresetFor(&item),
		DefaultTask:  strings.TrimSpace(defaultTask),
		StageLabels:  stageLabels,
		AgentSummary: agentSummary,
		TokensLimit:  primaryQuota.WeightedTokensLimit,
		TurnsLimit:   primaryQuota.TurnsLimit,
	})
}

func summarizeBlueprintForRunModal(t kit.Tokens, bp *BlueprintSnapshot) ([]string, string) {
	if bp == nil || len(bp.Stages) == 0 {
		return nil, ""
	}
	order := bp.StageOrder
	if len(order) == 0 {
		for k := range bp.Stages {
			order = append(order, k)
		}
	}
	labels := make([]string, 0, len(order))
	var agents []string
	seenAgent := make(map[string]bool)
	for _, k := range order {
		meta, ok := bp.Stages[k]
		if !ok {
			continue
		}
		labels = append(labels, localizedStageDisplayName(t, meta, k))
		ag := resolveBlueprintStageAgentLabel(bp, meta)
		if ag != "" && ag != "-" && !seenAgent[ag] {
			seenAgent[ag] = true
			agents = append(agents, ag)
		}
	}
	return labels, strings.Join(agents, ", ")
}

func renderRunLifecycleButtons(t kit.Tokens, st *State, actions Actions, selFactory *FactoryItem, run RunDetail) {
	status := strings.ToLower(strings.TrimSpace(run.Status))
	switch status {
	case "running", "queued", "waiting_human", "waiting_gate":
		if status == "running" || status == "queued" {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryPauseRun),
				Label:   t.T(i18n.KeyFactoryPauseRun),
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					if actions.OnPauseRun != nil {
						actions.OnPauseRun(run.RunID)
					}
				},
			})
		}
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyFactoryCancelRun),
			Label:   t.T(i18n.KeyFactoryCancelRun),
			Icon:    icons.Stop,
			Variant: kit.ButtonDanger,
			Compact: true,
			OnClick: func() {
				st.ConfirmModal.Set(&ConfirmModalState{
					Title:       t.T(i18n.KeyFactoryConfirmCancelTitle),
					Body:        t.T(i18n.KeyFactoryConfirmCancelBody),
					ConfirmText: t.T(i18n.KeyFactoryCancelRun),
					Danger:      true,
					OnConfirm: func() {
						if actions.OnCancelRun != nil {
							actions.OnCancelRun(run.RunID)
						}
					},
				})
			},
		})
	case "paused":
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyFactoryResumeRun),
			Label:   t.T(i18n.KeyFactoryResumeRun),
			Icon:    icons.Play,
			Variant: kit.ButtonPrimary,
			Compact: true,
			OnClick: func() {
				if actions.OnResumeRun != nil {
					actions.OnResumeRun(run.RunID)
				}
			},
		})
	case "succeeded", "failed", "cancelled":
		if selFactory != nil && !selFactory.EmergencyStopped {
			fCopy := *selFactory
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryRerun),
				Label:   t.T(i18n.KeyFactoryRerun),
				Icon:    icons.Refresh,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					openStartRunModal(t, st, actions, fCopy, run.TaskSummary)
				},
			})
		}
	}
}

func renderStatusBanners(t kit.Tokens, st *State, actions Actions) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	ui.Dynamic(func() {
		brake := st.Brake.Get()
		errMsg := strings.TrimSpace(st.ErrorBanner.Get())
		notice := strings.TrimSpace(st.Notice.Get())
		selFID := st.SelectedFactoryID.Get()
		selFactory := selectedFactoryItem(st.Factories.Get(), selFID)
		previewOnly := st.ActiveRun.Get() == nil && st.PreviewBlueprint.Get() != nil && len(st.PreviewBlueprint.Get().Stages) > 0

		if brake.EmergencyStopped {
			ui.Row().Role(ui.RoleAlert).Style(
				s.Width(s.Fill),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(8, 14),
				s.Background(kit.Color(p.StatusError).Alpha(0.12)),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.StatusError).Alpha(0.45)),
			).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.UIDangerText(p.UIChatCanvas()))), s.NoShrink(true)).Children(func() {
					icons.Render(icons.AlertTriangle, 15)
				})
				msg := t.T(i18n.KeyFactoryEmergencyStoppedBanner)
				if strings.TrimSpace(brake.Reason) != "" {
					msg += " · " + strings.TrimSpace(brake.Reason)
				}
				ui.Text(msg).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.UIDangerText(p.UIChatCanvas()))),
					s.Grow(1),
					s.MinWidth(0),
				)
				if selFID != "" {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyFactoryEmergencyResume),
						Label:   t.T(i18n.KeyFactoryEmergencyResume),
						Variant: kit.ButtonSecondary,
						Compact: true,
						OnClick: func() {
							if actions.OnEmergencyResume != nil {
								actions.OnEmergencyResume(selFID)
							}
						},
					})
				}
			})
		}

		if selFactory != nil && selFactory.PendingApprovals > 0 && actions.OnOpenApprovals != nil {
			fid := selFactory.ID
			count := selFactory.PendingApprovals
			runID := ""
			if cur := st.ActiveRun.Get(); cur != nil {
				runID = cur.RunID
			}
			bannerText := t.Tf(i18n.KeyFactoryPendingApprovalBannerFmt, count)
			if recs := matchingPendingApprovals(st.PendingApprovals.Get(), fid, runID); len(recs) > 0 {
				summary := formatApprovalHeadline(recs[0])
				if summary != "" {
					bannerText = t.Tf(i18n.KeyFactoryRunApprovalSummaryBannerFmt, count, summary)
				}
			}
			ui.Row().Role(ui.RoleAlert).Style(
				s.Width(s.Fill),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(7, 14),
				s.Background(kit.Color(p.StatusWarning).Alpha(0.14)),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.StatusWarning).Alpha(0.45)),
			).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.StatusWarning)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.AlertTriangle, 15)
				})
				ui.Text(bannerText).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
				)
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.Tf(i18n.KeyFactoryOpenApprovals, count),
					Label:   t.Tf(i18n.KeyFactoryOpenApprovals, count),
					Icon:    icons.ShieldCheck,
					Variant: kit.ButtonPrimary,
					Compact: true,
					OnClick: func() {
						actions.OnOpenApprovals(fid)
					},
				})
			})
		}

		if errMsg != "" {
			ui.Row().Role(ui.RoleAlert).Style(
				s.Width(s.Fill),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(6, 14),
				s.Background(kit.ChatSurface(p)),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(errMsg).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.UIDangerText(p.UIChatSurface()))),
					s.Grow(1),
					s.MinWidth(0),
				)
				kit.CloseButton(t, t.T(i18n.KeyCommonDismiss), kit.IconButtonCompact, func() {
					st.ErrorBanner.Set("")
				})
			})
		} else if notice != "" && !previewOnly {
			ui.Row().Role(ui.RoleStatus).Style(
				s.Width(s.Fill),
				s.NoShrink(true),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(6, 14),
				s.Background(kit.ChatSurface(p)),
				s.BorderWidth(0, 0, sep, 0),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(notice).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.Grow(1),
					s.MinWidth(0),
				)
				kit.CloseButton(t, t.T(i18n.KeyCommonDismiss), kit.IconButtonCompact, func() {
					st.Notice.Set("")
				})
			})
		}
	})
}

func renderEmergencyStopDialog(t kit.Tokens, st *State, actions Actions) {
	p := t.Palette
	openSig := ui.NewSignal(st.EmergencyModal.Peek() != nil).OwnedWrite()
	reasonSig := ui.NewSignal("").OwnedWrite()
	confirmedSig := ui.NewSignal(false).OwnedWrite()

	ui.Watch(st.EmergencyModal.Get, func(cur, _ *EmergencyStopModalState) {
		if cur != nil {
			reasonSig.Set("")
			confirmedSig.Set(false)
			openSig.Set(true)
		} else {
			openSig.Set(false)
		}
	})
	ui.Watch(openSig.Get, func(open, prev bool) {
		if !open && prev && st.EmergencyModal.Peek() != nil {
			st.EmergencyModal.Set(nil)
		}
	})

	closeModal := func() {
		openSig.Set(false)
		st.EmergencyModal.Set(nil)
	}

	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		target := st.EmergencyModal.Peek()
		if target == nil {
			return
		}
		kit.StyleDialog(t, backdrop, panel, t.T(i18n.KeyFactoryEmergencyStopConfirmTitle), 480)
		backdrop.Style(s.ZIndex(70))

		kit.DialogHeader(
			t,
			icons.AlertTriangle,
			t.T(i18n.KeyFactoryEmergencyStopConfirmTitle),
			t.T(i18n.KeyCommonClose),
			closeModal,
		)

		factoryName := firstNonEmpty(target.FactoryName, target.FactoryID)
		ui.Text(t.Tf(i18n.KeyFactoryEmergencyStopConfirmBody, factoryName)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)

		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.T(i18n.KeyFactoryEmergencyStopReasonLabel))
			ui.TextInput(reasonSig).
				Placeholder(t.T(i18n.KeyFactoryEmergencyStopReasonPlaceholder)).
				Label(t.T(i18n.KeyFactoryEmergencyStopReasonLabel) + " input").
				Style(kit.InputAttrs(t)...)
		})

		ui.Dynamic(func() {
			checked := confirmedSig.Get()
			renderModalCheckboxRow(
				t,
				t.T(i18n.KeyFactoryEmergencyStopStep2Check),
				checked,
				true,
				func() {
					confirmedSig.Set(!confirmedSig.Peek())
				},
			)
		})

		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   t.T(i18n.KeyCommonCancel),
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			ui.Dynamic(func() {
				ready := confirmedSig.Get()
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     t.T(i18n.KeyFactoryEmergencyStopExecute),
					Label:    t.T(i18n.KeyFactoryEmergencyStopExecute),
					Icon:     icons.Stop,
					Variant:  kit.ButtonDanger,
					Disabled: !ready,
					OnClick: func() {
						if !confirmedSig.Peek() {
							return
						}
						fid := target.FactoryID
						reason := strings.TrimSpace(reasonSig.Peek())
						closeModal()
						if actions.OnEmergencyStop != nil {
							actions.OnEmergencyStop(fid, reason)
						}
					},
				})
			})
		})
	})
}

func renderRegisterFactoryDialog(t kit.Tokens, st *State, actions Actions) {
	p := t.Palette
	openSig := ui.NewSignal(st.RegisterModal.Peek() != nil).OwnedWrite()
	nameSig := ui.NewSignal("").OwnedWrite()
	rootDirSig := ui.NewSignal("").OwnedWrite()
	prefixSig := ui.NewSignal("").OwnedWrite()
	selectedProjSig := ui.NewSignal("").OwnedWrite()
	setupModeSig := ui.NewSignal("dir").OwnedWrite()
	worktreeDirSig := ui.NewSignal("").OwnedWrite()
	worktreeBranchSig := ui.NewSignal("").OwnedWrite()
	worktreeBaseSig := ui.NewSignal("").OwnedWrite()
	initStarterSig := ui.NewSignal(true).OwnedWrite()
	templateSig := ui.NewSignal(StarterTemplateStandard).OwnedWrite()
	agentSig := ui.NewSignal("codex").OwnedWrite()
	detectedAgentsSig := ui.NewSignalFunc[map[string]bool](nil, nil).OwnedWrite()
	advancedOpenSig := ui.NewSignal(false).OwnedWrite()
	busySig := ui.NewSignal(false).OwnedWrite()
	errSig := ui.NewSignal("").OwnedWrite()
	autoName := ""
	autoWTDir := ""
	autoWTBranch := ""

	inspectFn := actions.OnInspectDir
	if inspectFn == nil {
		inspectFn = InspectFactoryDir
	}
	detectAgentsFn := actions.OnDetectAgents

	syncAutoWorktreeDefaults := func(repoDir, displayName string) {
		curDir := strings.TrimSpace(worktreeDirSig.Peek())
		if curDir == "" || curDir == autoWTDir {
			nextDir := DefaultWorktreePath(repoDir, displayName)
			worktreeDirSig.Set(nextDir)
			autoWTDir = nextDir
		}
		curBranch := strings.TrimSpace(worktreeBranchSig.Peek())
		if curBranch == "" || curBranch == autoWTBranch {
			nextBranch := DefaultWorktreeBranch(displayName, repoDir)
			worktreeBranchSig.Set(nextBranch)
			autoWTBranch = nextBranch
		}
	}

	applyDirChoice := func(dir, suggestedName string) {
		cleanDir := strings.TrimSpace(dir)
		rootDirSig.Set(cleanDir)
		curName := strings.TrimSpace(nameSig.Peek())
		effectiveName := curName
		if curName == "" || curName == autoName {
			derived := strings.TrimSpace(suggestedName)
			if derived == "" && cleanDir != "" {
				derived = filepath.Base(cleanDir)
			}
			if derived != "" && derived != "." {
				nameSig.Set(derived)
				autoName = derived
				effectiveName = derived
			}
		}
		syncAutoWorktreeDefaults(cleanDir, effectiveName)
		errSig.Set("")
	}

	ui.Watch(st.RegisterModal.Get, func(cur, _ *RegisterModalState) {
		if cur != nil {
			busySig.Set(false)
			errSig.Set("")
			setupModeSig.Set("dir")
			worktreeBaseSig.Set("")
			templateSig.Set(StarterTemplateStandard)
			agentSig.Set(NormalizeStarterAgent(cur.DefaultAgent))
			if detectAgentsFn != nil {
				detectedAgentsSig.Set(detectAgentsFn())
			} else {
				detectedAgentsSig.Set(nil)
			}
			initStarterSig.Set(cur.EditFactoryID == "")
			advancedOpenSig.Set(strings.TrimSpace(cur.DefaultIssuePrefix) != "")
			prefixSig.Set(strings.TrimSpace(cur.DefaultIssuePrefix))

			initDir := strings.TrimSpace(cur.DefaultRootDir)
			initName := strings.TrimSpace(cur.DefaultName)
			matchedProj := ""
			for _, pr := range cur.Projects {
				if initDir != "" && strings.EqualFold(filepath.Clean(pr.Path), filepath.Clean(initDir)) {
					matchedProj = pr.ID
					if initName == "" {
						initName = pr.Name
					}
					break
				}
			}
			if matchedProj == "" && initDir == "" && len(cur.Projects) > 0 && cur.EditFactoryID == "" {
				matchedProj = cur.Projects[0].ID
				initDir = cur.Projects[0].Path
				if initName == "" {
					initName = cur.Projects[0].Name
				}
			}
			if initName == "" && initDir != "" {
				initName = filepath.Base(initDir)
			}
			autoName = initName
			autoWTDir = DefaultWorktreePath(initDir, initName)
			autoWTBranch = DefaultWorktreeBranch(initName, initDir)
			selectedProjSig.Set(matchedProj)
			nameSig.Set(initName)
			rootDirSig.Set(initDir)
			worktreeDirSig.Set(autoWTDir)
			worktreeBranchSig.Set(autoWTBranch)
			openSig.Set(true)
		} else {
			openSig.Set(false)
		}
	})
	ui.Watch(openSig.Get, func(open, prev bool) {
		if !open && prev && st.RegisterModal.Peek() != nil {
			st.RegisterModal.Set(nil)
		}
	})

	closeModal := func() {
		if busySig.Peek() {
			return
		}
		openSig.Set(false)
		st.RegisterModal.Set(nil)
	}

	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		modal := st.RegisterModal.Peek()
		if modal == nil {
			return
		}
		isEdit := strings.TrimSpace(modal.EditFactoryID) != ""
		dialogTitle := t.T(i18n.KeyFactoryRegisterTitle)
		headerIcon := icons.Plus
		if isEdit {
			dialogTitle = t.T(i18n.KeyFactoryEditTitle)
			headerIcon = icons.Pencil
		}

		submit := func() {
			if busySig.Peek() {
				return
			}
			name := strings.TrimSpace(nameSig.Peek())
			rootDir := strings.TrimSpace(rootDirSig.Peek())
			prefix := strings.TrimSpace(prefixSig.Peek())
			if name == "" || rootDir == "" {
				errSig.Set(t.T(i18n.KeyFactoryRegisterValidationErr))
				return
			}
			insp := inspectFn(rootDir)
			if !insp.Exists || !insp.IsDir {
				errSig.Set(t.T(i18n.KeyFactoryDirStatusInvalid))
				return
			}
			createWT := !isEdit && setupModeSig.Peek() == "new_worktree"
			wtDir := ""
			wtBranch := ""
			wtBase := ""
			if createWT {
				if !insp.IsGitRepo {
					errSig.Set(t.T(i18n.KeyFactoryWorktreeErrNotGit))
					return
				}
				wtDir = strings.TrimSpace(worktreeDirSig.Peek())
				wtStatus := InspectWorktreeTarget(rootDir, wtDir)
				if wtStatus.SameAsRepo {
					errSig.Set(t.T(i18n.KeyFactoryWorktreeErrSameAsRepo))
					return
				}
				if !wtStatus.Valid {
					errSig.Set(t.T(i18n.KeyFactoryWorktreeErrInvalidDir))
					return
				}
				wtBranch = strings.TrimSpace(worktreeBranchSig.Peek())
				if wtBranch == "" {
					errSig.Set(t.T(i18n.KeyFactoryWorktreeErrBranchRequired))
					return
				}
				wtBase = strings.TrimSpace(worktreeBaseSig.Peek())
			}
			initStarter := initStarterSig.Peek()
			if !createWT {
				initStarter = !insp.HasFactoryYAML && initStarter
			}
			req := RegisterRequest{
				FactoryID:      strings.TrimSpace(modal.EditFactoryID),
				Name:           name,
				RootDir:        rootDir,
				IssuePrefix:    prefix,
				InitStarter:    initStarter,
				TemplateID:     templateSig.Peek(),
				AgentID:        agentSig.Peek(),
				CreateWorktree: createWT,
				WorktreeDir:    wtDir,
				WorktreeBranch: wtBranch,
				WorktreeBase:   wtBase,
			}
			if actions.OnSaveFactory != nil {
				errSig.Set("")
				busySig.Set(true)
				actions.OnSaveFactory(req, func(err error) {
					busySig.Set(false)
					if err != nil {
						errSig.Set(err.Error())
						return
					}
					openSig.Set(false)
					st.RegisterModal.Set(nil)
				})
				return
			}
			openSig.Set(false)
			st.RegisterModal.Set(nil)
			if actions.OnRegisterFactory != nil {
				actions.OnRegisterFactory(name, rootDir, prefix)
			}
		}

		onEnterSubmit := func(k ui.TextKey) bool {
			if k.Key == ui.KeyEnter && k.Mods == 0 {
				submit()
				return true
			}
			return false
		}

		kit.StyleDialog(t, backdrop, panel, dialogTitle, 540)
		backdrop.Style(s.ZIndex(68))
		panel.Style(s.MaxHeight(760))

		var infoLines []string
		if !isEdit {
			infoLines = []string{
				t.T(i18n.KeyFactorySetupSubtitle),
				t.T(i18n.KeyFactorySetupSafeGuarantee),
				t.T(i18n.KeyFactorySetupSkipStarterHint),
			}
		}
		renderFactoryDialogHeader(
			t,
			headerIcon,
			dialogTitle,
			t.T(i18n.KeyCommonClose),
			closeModal,
			t.T(i18n.KeyFactoryInfoButtonLabel),
			infoLines...,
		)

		ui.Column().Style(
			s.Width(s.Fill),
			s.Shrink(1),
			s.MinHeight(0),
			s.Overflow(s.Scroll),
			s.Padding(0, 8, 0, 0),
			s.Gap(8),
		).Children(func() {
			if len(modal.Projects) > 0 {
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldProject))
					opts := make([]kit.SelectOption, 0, len(modal.Projects)+1)
					for _, pr := range modal.Projects {
						opts = append(opts, kit.SelectOption{ID: pr.ID, Label: pr.Name, Subtitle: pr.Path})
					}
					opts = append(opts, kit.SelectOption{ID: "__custom__", Label: t.T(i18n.KeyFactoryCustomPathOption)})
					ui.Dynamic(func() {
						kit.SelectField(kit.SelectFieldProps{
							Tokens:      t,
							Label:       t.T(i18n.KeyFactoryFieldProject),
							Placeholder: t.T(i18n.KeyFactoryFieldProjectPlaceholder),
							SelectedID:  selectedProjSig.Get(),
							Options:     opts,
							MaxWidth:    490,
							PopoverW:    490,
							OnSelect: func(id string) {
								selectedProjSig.Set(id)
								if id == "__custom__" {
									return
								}
								for _, pr := range modal.Projects {
									if pr.ID == id {
										applyDirChoice(pr.Path, pr.Name)
										return
									}
								}
							},
						})
					})
					if modal.SkippedRemoteCount > 0 {
						ui.Text(t.Tf(i18n.KeyFactorySkippedRemoteProjectsHintFmt, modal.SkippedRemoteCount)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.MicroFontMinSize),
							s.TextColor(kit.Color(p.TextHint)),
						)
					}
				})
			} else if modal.SkippedRemoteCount > 0 {
				ui.Text(t.Tf(i18n.KeyFactorySkippedRemoteProjectsHintFmt, modal.SkippedRemoteCount)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextHint)),
				)
			}

			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldRootDir))
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					dirIn := ui.TextInput(rootDirSig).
						Placeholder(t.T(i18n.KeyFactoryFieldRootDirPlaceholder)).
						OnTextKey(onEnterSubmit)
					dirIn.Label(t.T(i18n.KeyFactoryFieldRootDir) + " input").
						Style(append(kit.InputAttrs(t), s.Grow(1), s.MinWidth(0))...)
					if actions.OnBrowseFolder != nil {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyFactoryBrowseFolder),
							Label:   t.T(i18n.KeyFactoryBrowseFolder),
							Icon:    icons.Folder,
							Variant: kit.ButtonSecondary,
							Compact: true,
							OnClick: func() {
								actions.OnBrowseFolder(strings.TrimSpace(rootDirSig.Peek()), func(picked string) {
									selectedProjSig.Set("__custom__")
									applyDirChoice(picked, "")
								})
							},
						})
					}
				})

				ui.Dynamic(func() {
					dir := strings.TrimSpace(rootDirSig.Get())
					if dir == "" {
						return
					}
					insp := inspectFn(dir)
					if !insp.Exists || !insp.IsDir {
						renderDirStatusRow(t, icons.AlertTriangle, p.UIDangerText(p.Surface1), t.T(i18n.KeyFactoryDirStatusInvalid))
						return
					}

					mode := "dir"
					if !isEdit && insp.IsGitRepo {
						mode = setupModeSig.Get()
						ui.Column().Style(s.Width(s.Fill), s.Gap(3), s.Padding(4, 0, 2, 0)).Children(func() {
							kit.MicroLabel(t, t.T(i18n.KeyFactorySetupModeLabel))
							kit.SegmentedControl(kit.SegmentedProps{
								Tokens:   t,
								Label:    t.T(i18n.KeyFactorySetupModeLabel),
								Selected: mode,
								Compact:  true,
								Options: []kit.SegmentedOption{
									{
										ID:    "dir",
										Label: t.T(i18n.KeyFactorySetupModeCurrentDir),
										A11y:  t.T(i18n.KeyFactorySetupModeCurrentDir),
									},
									{
										ID:    "new_worktree",
										Label: t.T(i18n.KeyFactorySetupModeNewWorktree),
										A11y:  t.T(i18n.KeyFactorySetupModeNewWorktree),
									},
								},
								OnSelect: func(id string) {
									setupModeSig.Set(id)
									if id == "new_worktree" {
										syncAutoWorktreeDefaults(dir, strings.TrimSpace(nameSig.Peek()))
									}
									errSig.Set("")
								},
							})
						})
					}

					if mode == "new_worktree" {
						ui.Column().Style(s.Width(s.Fill), s.Gap(6), s.Padding(2, 0)).Children(func() {
							ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
								kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldWorktreeDir))
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
									wtIn := ui.TextInput(worktreeDirSig).
										Placeholder(t.T(i18n.KeyFactoryFieldWorktreeDirPlaceholder)).
										OnTextKey(onEnterSubmit)
									wtIn.Label(t.T(i18n.KeyFactoryFieldWorktreeDir) + " input").
										Style(append(kit.InputAttrs(t), s.Grow(1), s.MinWidth(0))...)
									if actions.OnBrowseFolder != nil {
										kit.Button(kit.ButtonProps{
											Tokens:  t,
											Text:    t.T(i18n.KeyFactoryBrowseFolder),
											Label:   t.T(i18n.KeyFactoryFieldWorktreeDir) + " " + t.T(i18n.KeyFactoryBrowseFolder),
											Icon:    icons.Folder,
											Variant: kit.ButtonSecondary,
											Compact: true,
											OnClick: func() {
												curWT := strings.TrimSpace(worktreeDirSig.Peek())
												browseStart := dir
												if curWT != "" {
													browseStart = filepath.Dir(curWT)
												}
												actions.OnBrowseFolder(browseStart, func(picked string) {
													resolved := ResolveBrowsedWorktreeDir(picked, dir, strings.TrimSpace(nameSig.Peek()))
													worktreeDirSig.Set(resolved)
													errSig.Set("")
												})
											},
										})
									}
								})
								ui.Dynamic(func() {
									wtDir := strings.TrimSpace(worktreeDirSig.Get())
									if wtDir == "" {
										return
									}
									wtStatus := InspectWorktreeTarget(dir, wtDir)
									if wtStatus.SameAsRepo {
										renderDirStatusRow(
											t,
											icons.AlertTriangle,
											p.UIDangerText(p.Surface1),
											t.T(i18n.KeyFactoryWorktreeErrSameAsRepo),
										)
									} else if !wtStatus.Valid {
										renderDirStatusRow(
											t,
											icons.AlertTriangle,
											p.UIDangerText(p.Surface1),
											t.T(i18n.KeyFactoryWorktreeErrInvalidDir),
										)
									}
								})
							})

							ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Start)).Children(func() {
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
									kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldWorktreeBranch))
									brIn := ui.TextInput(worktreeBranchSig).
										Placeholder(t.T(i18n.KeyFactoryFieldWorktreeBranchPlaceholder)).
										OnTextKey(onEnterSubmit)
									brIn.Label(t.T(i18n.KeyFactoryFieldWorktreeBranch) + " input").
										Style(kit.InputAttrs(t)...)
								})
								ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
									kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldWorktreeBase))
									baseIn := ui.TextInput(worktreeBaseSig).
										Placeholder(t.T(i18n.KeyFactoryFieldWorktreeBasePlaceholder)).
										OnTextKey(onEnterSubmit)
									baseIn.Label(t.T(i18n.KeyFactoryFieldWorktreeBase) + " input").
										Style(kit.InputAttrs(t)...)
								})
							})

							renderStarterConfigOptions(t, initStarterSig, templateSig, agentSig, detectedAgentsSig)
						})
						return
					}

					if insp.HasFactoryYAML {
						hint := firstNonEmpty(insp.FactoryNameHint, filepath.Base(dir))
						renderDirStatusRow(t, icons.CheckCircle, p.StatusGreen, t.Tf(i18n.KeyFactoryDirStatusFound, hint))
						return
					}
					renderDirStatusRow(
						t,
						icons.Info,
						p.StatusWarning,
						t.Tf(i18n.KeyFactoryDirStatusMissing, firstNonEmpty(filepath.Base(dir), dir)),
					)
					renderStarterConfigOptions(t, initStarterSig, templateSig, agentSig, detectedAgentsSig)
				})
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldName))
				nameIn := ui.TextInput(nameSig).
					Placeholder(t.T(i18n.KeyFactoryFieldNamePlaceholder)).
					OnTextKey(onEnterSubmit)
				nameIn.Label(t.T(i18n.KeyFactoryFieldName) + " input").
					Style(kit.InputAttrs(t)...)
			})

			ui.Dynamic(func() {
				advOpen := advancedOpenSig.Get()
				chev := icons.ChevronRight
				if advOpen {
					chev = icons.ChevronDown
				}
				ui.Column().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(6)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
						ui.ButtonBase().Label(t.T(i18n.KeyFactoryAdvancedOptions)).Expanded(advOpen).OnClick(func() {
							advancedOpenSig.Set(!advancedOpenSig.Peek())
						}).Style(
							s.Align(s.Center),
							s.Gap(4),
							s.Padding(2, 0),
							s.Background(s.Transparent),
							s.BorderWidth(0),
							s.Cursor(s.CursorPointer),
						).Children(func() {
							ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
								icons.Render(chev, kit.IconSizeMicro)
							})
							ui.Text(t.T(i18n.KeyFactoryAdvancedOptions)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.MicroFontMinSize),
								s.TextColor(kit.Color(p.TextSub)),
							)
						})
					})
					if advOpen {
						ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
							kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldIssuePrefix))
							pfxIn := ui.TextInput(prefixSig).
								Placeholder(t.T(i18n.KeyFactoryFieldIssuePrefixPlaceholder)).
								OnTextKey(onEnterSubmit)
							pfxIn.Label(t.T(i18n.KeyFactoryFieldIssuePrefix) + " input").
								Style(kit.InputAttrs(t)...)
							ui.Text(t.T(i18n.KeyFactoryIssuePrefixHint)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.MicroFontMinSize),
								s.TextColor(kit.Color(p.TextHint)),
							)
						})
					}
				})
			})

			ui.Dynamic(func() {
				if msg := errSig.Get(); msg != "" {
					ui.Text(msg).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.UIDangerText(p.Surface1))),
					)
				}
			})
		})

		kit.DialogFooter(t, nil, func() {
			ui.Dynamic(func() {
				busy := busySig.Get()
				dir := strings.TrimSpace(rootDirSig.Get())
				insp := DirInspection{}
				if dir != "" {
					insp = inspectFn(dir)
				}
				createWT := !isEdit && insp.IsGitRepo && setupModeSig.Get() == "new_worktree"
				initChecked := initStarterSig.Get()
				submitLabel := t.T(i18n.KeyFactorySubmitCreate)
				if createWT {
					if initChecked {
						submitLabel = t.T(i18n.KeyFactorySubmitCreateWorktreeStarter)
					} else {
						submitLabel = t.T(i18n.KeyFactorySubmitCreateWorktree)
					}
				} else if !isEdit && dir != "" && initChecked && !insp.HasFactoryYAML {
					submitLabel = t.T(i18n.KeyFactorySubmitCreateStarter)
				}
				if isEdit {
					submitLabel = t.T(i18n.KeyFactorySubmitSave)
				}
				if busy {
					submitLabel = t.T(i18n.KeyFactorySubmitting)
				}
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     t.T(i18n.KeyCommonCancel),
					Label:    t.T(i18n.KeyCommonCancel),
					Variant:  kit.ButtonGhost,
					Disabled: busy,
					OnClick:  closeModal,
				})
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     submitLabel,
					Label:    submitLabel,
					Variant:  kit.ButtonPrimary,
					Disabled: busy,
					OnClick:  submit,
				})
			})
		})
	})
}

func renderStarterConfigOptions(
	t kit.Tokens,
	initStarterSig *ui.Signal[bool],
	templateSig *ui.Signal[string],
	agentSig *ui.Signal[string],
	detectedAgentsSig *ui.Signal[map[string]bool],
) {
	p := t.Palette
	ui.Dynamic(func() {
		initChecked := initStarterSig.Get()
		renderModalCheckboxRow(
			t,
			t.T(i18n.KeyFactoryInitStarterCheck),
			initChecked,
			false,
			func() {
				initStarterSig.Set(!initStarterSig.Peek())
			},
		)
		if !initChecked {
			return
		}
		curTpl := templateSig.Get()
		detected := detectedAgentsSig.Get()
		curAgent := agentSig.Get()
		agentChoices := StarterAgentChoices()
		agentOpts := make([]kit.SegmentedOption, 0, len(agentChoices))
		for _, ag := range agentChoices {
			baseLbl := StarterAgentDisplayName(ag)
			dispLbl := baseLbl
			missing := len(detected) > 0 && !detected[ag]
			if missing {
				dispLbl = t.Tf(i18n.KeyFactoryAgentNotInstalledFmt, baseLbl)
			}
			agentOpts = append(agentOpts, kit.SegmentedOption{
				ID:       ag,
				Label:    dispLbl,
				A11y:     baseLbl,
				Disabled: missing && ag != curAgent,
			})
		}
		ui.Column().Style(s.Width(s.Fill), s.Gap(6), s.Padding(2, 0, 0, 22)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(3)).Children(func() {
				kit.MicroLabel(t, t.T(i18n.KeyFactoryTemplateLabel))
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    t.T(i18n.KeyFactoryTemplateLabel),
					Selected: curTpl,
					Compact:  true,
					Options: []kit.SegmentedOption{
						{
							ID:    StarterTemplateStandard,
							Label: t.T(i18n.KeyFactoryTemplateStandard),
							A11y:  t.T(i18n.KeyFactoryTemplateStandard),
						},
						{
							ID:    StarterTemplateQuickFix,
							Label: t.T(i18n.KeyFactoryTemplateQuickFix),
							A11y:  t.T(i18n.KeyFactoryTemplateQuickFix),
						},
					},
					OnSelect: func(id string) {
						templateSig.Set(id)
					},
				})
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(3)).Children(func() {
				kit.MicroLabel(t, t.T(i18n.KeyFactoryFieldAgent))
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    t.T(i18n.KeyFactoryFieldAgent),
					Selected: curAgent,
					Compact:  true,
					Options:  agentOpts,
					OnSelect: func(id string) {
						agentSig.Set(id)
					},
				})
				if len(detected) > 0 && !detected[NormalizeStarterAgent(curAgent)] {
					ui.Text(t.Tf(i18n.KeyFactoryAgentMissingWarnFmt, StarterAgentDisplayName(curAgent))).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.MicroFontMinSize),
						s.TextColor(kit.Color(p.StatusWarning)),
					)
				}
			})
		})
	})
}

func renderDirStatusRow(t kit.Tokens, iconName string, fg theme.RGBA, text string) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(2, 0)).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(fg)), s.NoShrink(true)).Children(func() {
			icons.Render(iconName, 14)
		})
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(fg)),
			s.Grow(1),
			s.MinWidth(0),
		)
	})
}

func renderStartRunDialog(t kit.Tokens, st *State, actions Actions) {
	p := t.Palette
	openSig := ui.NewSignal(st.StartRunModal.Peek() != nil).OwnedWrite()
	taskSig := ui.NewSignal("").OwnedWrite()
	baseRefSig := ui.NewSignal("").OwnedWrite()
	localOnlySig := ui.NewSignal(false).OwnedWrite()
	busySig := ui.NewSignal(false).OwnedWrite()
	errSig := ui.NewSignal("").OwnedWrite()

	ui.Watch(st.StartRunModal.Get, func(cur, _ *StartRunModalState) {
		if cur != nil {
			taskSig.Set(cur.DefaultTask)
			baseRefSig.Set("")
			localOnlySig.Set(cur.SafetyPreset != factoryv1.SafetyPermissive)
			busySig.Set(false)
			errSig.Set("")
			openSig.Set(true)
		} else {
			openSig.Set(false)
		}
	})
	ui.Watch(openSig.Get, func(open, prev bool) {
		if !open && prev && st.StartRunModal.Peek() != nil {
			st.StartRunModal.Set(nil)
		}
	})

	closeModal := func() {
		if busySig.Peek() {
			return
		}
		openSig.Set(false)
		st.StartRunModal.Set(nil)
	}

	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		modal := st.StartRunModal.Peek()
		if modal == nil {
			return
		}
		submit := func() {
			if busySig.Peek() {
				return
			}
			task := strings.TrimSpace(taskSig.Peek())
			baseRef := strings.TrimSpace(baseRefSig.Peek())
			if actions.OnLaunchRun != nil {
				errSig.Set("")
				busySig.Set(true)
				actions.OnLaunchRun(LaunchRunRequest{
					FactoryID: modal.FactoryID,
					Task:      task,
					BaseRef:   baseRef,
					LocalOnly: localOnlySig.Peek() || modal.SafetyPreset == factoryv1.SafetyStrict,
				}, func(err error) {
					busySig.Set(false)
					if err != nil {
						errSig.Set(err.Error())
						return
					}
					openSig.Set(false)
					st.StartRunModal.Set(nil)
				})
				return
			}
			openSig.Set(false)
			st.StartRunModal.Set(nil)
			if actions.OnStartRun != nil {
				actions.OnStartRun(modal.FactoryID)
			}
		}
		onEnterSubmit := func(k ui.TextKey) bool {
			if k.Key == ui.KeyEnter && k.Mods == 0 {
				submit()
				return true
			}
			return false
		}
		onTaskKey := func(k ui.TextKey) bool {
			if k.Key == ui.KeyEnter && (k.Mods&(ui.Ctrl|ui.Super)) != 0 {
				submit()
				return true
			}
			return false
		}

		kit.StyleDialog(t, backdrop, panel, t.T(i18n.KeyFactoryStartRunTitle), 520)
		backdrop.Style(s.ZIndex(69))

		renderFactoryDialogHeader(
			t,
			icons.Play,
			t.T(i18n.KeyFactoryStartRunTitle),
			t.T(i18n.KeyCommonClose),
			closeModal,
			t.T(i18n.KeyFactoryInfoButtonLabel),
			t.T(i18n.KeyFactoryStartRunSubtitle),
			t.T(i18n.KeyFactoryRunLocalSafetyGuarantee),
			t.T(i18n.KeyFactoryRunLocalOnlyDesc),
			t.T(i18n.KeyFactoryFieldBaseRefHint),
		)

		ui.Column().Style(s.Width(s.Fill), s.Shrink(1), s.MinHeight(0), s.Overflow(s.Scroll), s.Gap(10)).Children(func() {
			ui.Dynamic(func() {
				lockedStrict := modal.SafetyPreset == factoryv1.SafetyStrict
				localOnly := lockedStrict || localOnlySig.Get()
				ui.Column().Style(
					s.Width(s.Fill),
					s.Gap(7),
					s.Padding(10, 12),
					s.Radius(kit.RadiusMD),
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(8)).Children(func() {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: modal.FactoryName, Tone: kit.BadgeNeutral})
						if strings.TrimSpace(modal.AgentSummary) != "" {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   t.Tf(i18n.KeyFactoryRunPreviewAgentFmt, modal.AgentSummary),
								Tone:   kit.BadgeMuted,
							})
						}
					})
					if len(modal.StageLabels) > 0 {
						ui.Text(t.Tf(i18n.KeyFactoryRunPreviewPipelineFmt, strings.Join(modal.StageLabels, " → "))).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.TextMain)),
						)
					}
					if lockedStrict {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(6)).Children(func() {
							ui.Box().Style(s.TextColor(kit.Color(p.StatusGreen)), s.Padding(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
								icons.Render(icons.ShieldCheck, 13)
							})
							ui.Text(t.T(i18n.KeyFactoryRunStrictLockedRemote)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.MicroFontMinSize),
								s.TextColor(kit.Color(p.TextMain)),
								s.Grow(1),
								s.MinWidth(0),
							)
						})
					} else {
						ui.Column().Style(s.Width(s.Fill), s.Gap(3)).Children(func() {
							renderModalCheckboxRow(
								t,
								t.T(i18n.KeyFactoryRunLocalOnlyCheck),
								localOnly,
								false,
								func() {
									localOnlySig.Set(!localOnlySig.Peek())
								},
							)
							if !localOnly {
								remoteWarn := t.T(i18n.KeyFactoryRunRemoteBalanced)
								if modal.SafetyPreset == factoryv1.SafetyPermissive {
									remoteWarn = localizedSafetyPresetHint(t, modal.SafetyPreset)
								}
								ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(6), s.Padding(0, 0, 0, 30)).Children(func() {
									ui.Box().Style(s.TextColor(kit.Color(p.StatusWarning)), s.Padding(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
										icons.Render(icons.ShieldAlert, 13)
									})
									ui.Text(remoteWarn).Style(
										kit.ApplyUIFont(t.UIFont),
										s.FontSize(kit.MicroFontMinSize),
										s.TextColor(kit.Color(p.StatusWarning)),
										s.Grow(1),
										s.MinWidth(0),
									)
								})
							}
						})
					}
					quotaHint := t.T(i18n.KeyFactoryRunQuotaUnlimitedHint)
					if modal.TokensLimit > 0 || modal.TurnsLimit > 0 {
						tokCap := t.T(i18n.KeyFactoryQuotaUnlimited)
						if modal.TokensLimit > 0 {
							tokCap = formatCompactInt(modal.TokensLimit)
						}
						stepCap := t.T(i18n.KeyFactoryQuotaUnlimited)
						if modal.TurnsLimit > 0 {
							stepCap = formatCompactInt(modal.TurnsLimit)
						}
						quotaHint = t.Tf(i18n.KeyFactoryRunQuotaLimitFmt, tokCap, stepCap)
					}
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Text(quotaHint).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.MicroFontMinSize),
							s.TextColor(kit.Color(p.TextSub)),
							s.Grow(1),
							s.MinWidth(0),
						)
						if actions.OnOpenSettings != nil {
							kit.Button(kit.ButtonProps{
								Tokens:  t,
								Text:    t.T(i18n.KeyFactoryAdjustQuotaSettings),
								Label:   t.T(i18n.KeyFactoryAdjustQuotaSettings),
								Icon:    icons.Settings,
								Variant: kit.ButtonSecondary,
								Compact: true,
								OnClick: func() {
									closeModal()
									actions.OnOpenSettings()
								},
							})
						}
					})
				})
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
						kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldTask))
						ui.Spacer()
						ui.Text(t.T(i18n.KeyFactoryStartRunSubmitHint)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.MicroFontMinSize),
							s.TextColor(kit.Color(p.TextHint)),
						)
					})
					taskIn := ui.TextArea(taskSig).Lines(3, 6).
						Placeholder(t.T(i18n.KeyFactoryFieldTaskPlaceholder)).
						OnTextKey(onTaskKey)
					taskIn.Label(t.T(i18n.KeyFactoryFieldTask) + " input").
						Style(kit.InputAttrs(t)...)
				})
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldBaseRef))
					refIn := ui.TextInput(baseRefSig).
						Placeholder(t.T(i18n.KeyFactoryFieldBaseRefPlaceholder)).
						OnTextKey(onEnterSubmit)
					refIn.Label(t.T(i18n.KeyFactoryFieldBaseRef) + " input").
						Style(kit.InputAttrs(t)...)
				})
				ui.Dynamic(func() {
					if msg := errSig.Get(); msg != "" {
						ui.Text(msg).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.UIDangerText(p.Surface1))),
						)
					}
				})
			})
		})

		kit.DialogFooter(t, nil, func() {
			ui.Dynamic(func() {
				busy := busySig.Get()
				taskReady := strings.TrimSpace(taskSig.Get()) != ""
				lbl := t.T(i18n.KeyFactoryStartRunConfirm)
				if busy {
					lbl = t.T(i18n.KeyFactorySubmitting)
				}
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     t.T(i18n.KeyCommonCancel),
					Label:    t.T(i18n.KeyCommonCancel),
					Variant:  kit.ButtonGhost,
					Disabled: busy,
					OnClick:  closeModal,
				})
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     lbl,
					Label:    lbl,
					Icon:     icons.Play,
					Variant:  kit.ButtonPrimary,
					Disabled: busy || !taskReady,
					OnClick:  submit,
				})
			})
		})
	})
}

func renderConfirmDialog(t kit.Tokens, st *State) {
	p := t.Palette
	openSig := ui.NewSignal(st.ConfirmModal.Peek() != nil).OwnedWrite()

	ui.Watch(st.ConfirmModal.Get, func(cur, _ *ConfirmModalState) {
		openSig.Set(cur != nil)
	})
	ui.Watch(openSig.Get, func(open, prev bool) {
		if !open && prev && st.ConfirmModal.Peek() != nil {
			st.ConfirmModal.Set(nil)
		}
	})

	closeModal := func() {
		openSig.Set(false)
		st.ConfirmModal.Set(nil)
	}

	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		modal := st.ConfirmModal.Peek()
		if modal == nil {
			return
		}
		kit.StyleDialog(t, backdrop, panel, modal.Title, 440)
		backdrop.Style(s.ZIndex(71))

		icon := icons.Info
		variant := kit.ButtonPrimary
		if modal.Danger {
			icon = icons.AlertTriangle
			variant = kit.ButtonDanger
		}
		kit.DialogHeader(t, icon, modal.Title, t.T(i18n.KeyCommonClose), closeModal)

		ui.Text(modal.Body).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)

		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   t.T(i18n.KeyCommonCancel),
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    firstNonEmpty(modal.ConfirmText, t.T(i18n.KeyCommonOK)),
				Label:   firstNonEmpty(modal.ConfirmText, t.T(i18n.KeyCommonOK)),
				Variant: variant,
				OnClick: func() {
					fn := modal.OnConfirm
					closeModal()
					if fn != nil {
						fn()
					}
				},
			})
		})
	})
}

func renderModalCheckboxRow(t kit.Tokens, text string, checked, danger bool, onToggle func()) {
	p := t.Palette
	row := ui.Row().Role(ui.RoleToggleButton).Label(text).Checked(checked).Focusable().Style(
		s.Width(s.Fill),
		s.MinHeight(26),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(3, 6),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(sidebarHoverWash(p))),
		kit.FocusRingShadow(t),
	)
	row.OnClick(onToggle)
	row.Children(func() {
		boxBg := s.Transparent
		boxBorder := kit.Color(p.TextSub)
		checkFg := kit.Color(p.AccentText)
		if checked {
			if danger {
				boxBg = kit.Color(p.StatusError)
				checkFg = kit.Color(p.UIOnDangerFill())
			} else {
				boxBg = kit.AccentFill(p)
			}
			boxBorder = boxBg
		}
		ui.Box().Style(
			s.Size(18),
			s.Radius(kit.RadiusSM),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(boxBg),
			s.BorderWidth(1.5),
			s.BorderColor(boxBorder),
			s.TextColor(checkFg),
			s.NoShrink(true),
		).Children(func() {
			if checked {
				icons.Render(icons.Check, 13)
			}
		})
		ui.Text(text).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
		)
	})
}

func formatRelativeAge(t kit.Tokens, createdAtMS, nowMS int64) string {
	if createdAtMS <= 0 {
		return ""
	}
	if nowMS <= 0 {
		nowMS = time.Now().UnixMilli()
	}
	diffSec := (nowMS - createdAtMS) / 1000
	if diffSec < 60 {
		return t.T(i18n.KeyFactoryJustNow)
	}
	if diffSec < 3600 {
		return t.Tf(i18n.KeyFactoryMinutesAgoFmt, int(diffSec/60))
	}
	if diffSec < 86400 {
		return t.Tf(i18n.KeyFactoryHoursAgoFmt, int(diffSec/3600))
	}
	return t.Tf(i18n.KeyFactoryDaysAgoFmt, int(diffSec/86400))
}

func matchingPendingApprovals(
	all []factoryv1.ApprovalRecord,
	factoryID, runID string,
) []factoryv1.ApprovalRecord {
	if len(all) == 0 {
		return nil
	}
	var out []factoryv1.ApprovalRecord
	for _, rec := range all {
		if rec.Status != "" && !strings.EqualFold(rec.Status, "pending") {
			continue
		}
		if factoryID != "" && rec.FactoryID != "" && rec.FactoryID != factoryID {
			continue
		}
		if runID != "" && rec.RunID != "" && rec.RunID != runID {
			continue
		}
		out = append(out, rec)
	}
	return out
}

func formatApprovalHeadline(rec factoryv1.ApprovalRecord) string {
	title := strings.TrimSpace(rec.Title)
	summary := strings.TrimSpace(rec.Summary)
	if title != "" && summary != "" {
		return title + " — " + summary
	}
	return firstNonEmpty(title, summary)
}

func renderInfoPopoverButton(t kit.Tokens, label string, lines ...string) {
	var cleanLines []string
	for _, line := range lines {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			cleanLines = append(cleanLines, trimmed)
		}
	}
	if len(cleanLines) == 0 {
		return
	}
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	openSig := ui.NewSignal(false).OwnedWrite()

	trigger := ui.Row().
		Role(ui.RoleButton).
		Label(label).
		Tooltip(label).
		Focusable().
		Style(
			s.Size(22, 22),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.TextColor(kit.Color(p.TextHint)),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
			s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
			kit.FocusRingShadow(t),
		)
	trigger.OnClick(func() {
		openSig.Set(!openSig.Peek())
	})
	trigger.Children(func() {
		icons.Render(icons.Info, 13)
	})

	placement := ui.Placement{
		Side:   ui.SideBottom,
		Align:  s.Start,
		Offset: 6,
	}
	ui.PopoverBase(trigger, openSig, func(panel ui.Element) {
		panel.Role(ui.RoleRegion).Label(label).Style(
			s.MaxWidth(320),
			s.Padding(10, 12),
			s.Gap(6),
			s.Radius(kit.RadiusMD),
			s.Background(kit.ElevatedSurface(p)),
			s.BorderWidth(sep),
			s.BorderColor(kit.PopoverBorder(p)),
			kit.PopoverShadow(p),
			s.ZIndex(90),
			kit.PopoverMotion(ui.SideBottom, s.Start),
		)
		for _, text := range cleanLines {
			ui.Text(text).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.MicroFontMinSize),
				s.TextColor(kit.Color(p.TextMain)),
			)
		}
	}, placement)
}

func renderFactoryDialogHeader(
	t kit.Tokens,
	iconName, title, closeLabel string,
	onClose func(),
	infoLabel string,
	infoLines ...string,
) {
	p := t.Palette
	r := t.Ruler
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 0, 10, 0),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline)),
		s.NoShrink(true),
	).Children(func() {
		if iconName != "" {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(iconName, kit.IconSizeChrome)
			})
		}
		ui.Text(title).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(t.UIFont.Size+3),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
		)
		renderInfoPopoverButton(t, infoLabel, infoLines...)
		ui.Spacer()
		kit.CloseButton(t, closeLabel, kit.IconButtonDialog, onClose)
	})
}

func shortRunID(id string) string {
	clean := strings.TrimSpace(id)
	if len(clean) > 10 {
		return clean[:10]
	}
	return clean
}
