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

	root.Children(func() {
		renderPaneHeader(t, st, props.Actions)
		renderStatusBanners(t, st, props.Actions)

		ui.Show(hasContent, func() {
			RenderQuotaBar(QuotaBarProps{Tokens: t, State: st, Actions: props.Actions})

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
			previewBP := st.PreviewBlueprint.Get()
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
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   localizedSafetyPreset(t, preset),
					Tone:   safetyPresetBadgeTone(preset),
				})
				if activeRun != nil && strings.TrimSpace(activeRun.Status) != "" {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   localizedRunStatus(t, activeRun.Status),
						Tone:   runBadgeTone(activeRun.Status),
					})
				} else if previewBP != nil && len(previewBP.Stages) > 0 {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   t.T(i18n.KeyFactoryBlueprintPreviewBadge),
						Tone:   kit.BadgeAccent,
					})
				}
				if selFactory != nil && selFactory.PendingApprovals > 0 && actions.OnOpenApprovals != nil {
					fid := selFactory.ID
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.Tf(i18n.KeyFactoryOpenApprovals, selFactory.PendingApprovals),
						Label:   t.Tf(i18n.KeyFactoryOpenApprovals, selFactory.PendingApprovals),
						Icon:    icons.ShieldCheck,
						Variant: kit.ButtonSecondary,
						Compact: true,
						OnClick: func() {
							actions.OnOpenApprovals(fid)
						},
					})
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

			ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6), s.NoShrink(true)).Children(func() {
				if selFactory != nil {
					fCopy := *selFactory
					canRun := !stopped && !strings.EqualFold(fCopy.Status, "archived")
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyFactoryStartRun),
						Label:    t.T(i18n.KeyFactoryStartRun),
						Icon:     icons.Play,
						Variant:  kit.ButtonPrimary,
						Compact:  true,
						Disabled: !canRun,
						OnClick: func() {
							openStartRunModal(st, actions, fCopy, "")
						},
					})
				}
				if activeRun != nil {
					renderRunLifecycleButtons(t, st, actions, selFactory, *activeRun)
				}
				if selFactory != nil {
					fCopy := *selFactory
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyFactoryCompile),
						Label:   t.T(i18n.KeyFactoryCompile),
						Icon:    icons.Refresh,
						Variant: kit.ButtonSecondary,
						Compact: true,
						OnClick: func() {
							if actions.OnCompileFactory != nil {
								actions.OnCompileFactory(fCopy.ID, fCopy.RootDir)
							}
						},
					})
					if actions.OnOpenConfig != nil && strings.TrimSpace(fCopy.RootDir) != "" {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyFactoryOpenConfig),
							Label:   t.T(i18n.KeyFactoryOpenConfig),
							Icon:    icons.FileCode,
							Variant: kit.ButtonGhost,
							Compact: true,
							OnClick: func() {
								actions.OnOpenConfig(fCopy.ID, fCopy.RootDir)
							},
						})
					}
					kit.IconButton(kit.IconButtonProps{
						Tokens:   t,
						Label:    t.T(i18n.KeyFactoryEditFactory),
						Tooltip:  t.T(i18n.KeyFactoryEditFactory),
						Size:     kit.IconButtonCompact,
						Icon:     icons.Pencil,
						IconSize: 14,
						OnClick: func() {
							openRegisterModal(st, actions, &fCopy)
						},
					})
					if actions.OnDeleteFactory != nil {
						kit.IconButton(kit.IconButtonProps{
							Tokens:   t,
							Label:    t.T(i18n.KeyFactoryDeleteFactory),
							Tooltip:  t.T(i18n.KeyFactoryDeleteFactory),
							Size:     kit.IconButtonCompact,
							Icon:     icons.Trash,
							IconSize: 14,
							OnClick: func() {
								st.ConfirmModal.Set(&ConfirmModalState{
									Title:       t.T(i18n.KeyFactoryConfirmDeleteTitle),
									Body:        t.Tf(i18n.KeyFactoryConfirmDeleteBody, firstNonEmpty(fCopy.Name, fCopy.ID)),
									ConfirmText: t.T(i18n.KeyFactoryDeleteFactory),
									Danger:      true,
									OnConfirm: func() {
										actions.OnDeleteFactory(fCopy.ID)
									},
								})
							},
						})
					}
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
					} else {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyFactoryEmergencyStop),
							Label:   t.T(i18n.KeyFactoryEmergencyStop),
							Icon:    icons.Stop,
							Variant: kit.ButtonDanger,
							Compact: true,
							OnClick: func() {
								st.EmergencyModal.Set(&EmergencyStopModalState{
									FactoryID:   fCopy.ID,
									FactoryName: firstNonEmpty(fCopy.Name, fCopy.ID),
								})
							},
						})
					}
				}
			})
		})
	})
}

func openStartRunModal(st *State, actions Actions, item FactoryItem, defaultTask string) {
	if actions.OnLaunchRun == nil && actions.OnStartRun != nil {
		actions.OnStartRun(item.ID)
		return
	}
	st.StartRunModal.Set(&StartRunModalState{
		FactoryID:    item.ID,
		FactoryName:  firstNonEmpty(item.Name, item.ID),
		RootDir:      item.RootDir,
		SafetyPreset: effectiveSafetyPresetFor(&item),
		DefaultTask:  strings.TrimSpace(defaultTask),
	})
}

func renderRunLifecycleButtons(t kit.Tokens, st *State, actions Actions, selFactory *FactoryItem, run RunDetail) {
	status := strings.ToLower(strings.TrimSpace(run.Status))
	switch status {
	case "running", "queued", "waiting_human", "waiting_gate":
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
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyFactoryCancelRun),
			Label:   t.T(i18n.KeyFactoryCancelRun),
			Variant: kit.ButtonGhost,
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
					openStartRunModal(st, actions, fCopy, run.TaskSummary)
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
		} else if notice != "" {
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
	initStarterSig := ui.NewSignal(true).OwnedWrite()
	templateSig := ui.NewSignal(StarterTemplateStandard).OwnedWrite()
	advancedOpenSig := ui.NewSignal(false).OwnedWrite()
	busySig := ui.NewSignal(false).OwnedWrite()
	errSig := ui.NewSignal("").OwnedWrite()
	autoName := ""

	inspectFn := actions.OnInspectDir
	if inspectFn == nil {
		inspectFn = InspectFactoryDir
	}

	applyDirChoice := func(dir, suggestedName string) {
		cleanDir := strings.TrimSpace(dir)
		rootDirSig.Set(cleanDir)
		curName := strings.TrimSpace(nameSig.Peek())
		if curName == "" || curName == autoName {
			derived := strings.TrimSpace(suggestedName)
			if derived == "" && cleanDir != "" {
				derived = filepath.Base(cleanDir)
			}
			if derived != "" && derived != "." {
				nameSig.Set(derived)
				autoName = derived
			}
		}
		errSig.Set("")
	}

	ui.Watch(st.RegisterModal.Get, func(cur, _ *RegisterModalState) {
		if cur != nil {
			busySig.Set(false)
			errSig.Set("")
			templateSig.Set(StarterTemplateStandard)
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
			selectedProjSig.Set(matchedProj)
			nameSig.Set(initName)
			rootDirSig.Set(initDir)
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
			req := RegisterRequest{
				FactoryID:   strings.TrimSpace(modal.EditFactoryID),
				Name:        name,
				RootDir:     rootDir,
				IssuePrefix: prefix,
				InitStarter: !insp.HasFactoryYAML && initStarterSig.Peek(),
				TemplateID:  templateSig.Peek(),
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

		kit.StyleDialog(t, backdrop, panel, dialogTitle, 520)
		backdrop.Style(s.ZIndex(68))

		kit.DialogHeader(t, headerIcon, dialogTitle, t.T(i18n.KeyCommonClose), closeModal)

		if !isEdit {
			ui.Text(t.T(i18n.KeyFactorySetupSubtitle)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}

		ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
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
							MaxWidth:    470,
							PopoverW:    470,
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
				})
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
					switch {
					case !insp.Exists || !insp.IsDir:
						renderDirStatusRow(t, icons.AlertTriangle, p.UIDangerText(p.Surface1), t.T(i18n.KeyFactoryDirStatusInvalid))
					case insp.HasFactoryYAML:
						hint := firstNonEmpty(insp.FactoryNameHint, filepath.Base(dir))
						renderDirStatusRow(t, icons.CheckCircle, p.StatusGreen, t.Tf(i18n.KeyFactoryDirStatusFound, hint))
					default:
						renderDirStatusRow(t, icons.Info, p.StatusWarning, t.T(i18n.KeyFactoryDirStatusMissing))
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
						if initChecked {
							ui.Column().Style(s.Width(s.Fill), s.Gap(4), s.Padding(2, 0, 2, 24)).Children(func() {
								kit.MicroLabel(t, t.T(i18n.KeyFactoryTemplateLabel))
								kit.SegmentedControl(kit.SegmentedProps{
									Tokens:   t,
									Label:    t.T(i18n.KeyFactoryTemplateLabel),
									Selected: templateSig.Get(),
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
						}
					}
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
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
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
				submitLabel := t.T(i18n.KeyFactorySubmitCreate)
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
	busySig := ui.NewSignal(false).OwnedWrite()
	errSig := ui.NewSignal("").OwnedWrite()

	ui.Watch(st.StartRunModal.Get, func(cur, _ *StartRunModalState) {
		if cur != nil {
			taskSig.Set(cur.DefaultTask)
			baseRefSig.Set("")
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
				actions.OnLaunchRun(modal.FactoryID, task, baseRef, func(err error) {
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

		kit.StyleDialog(t, backdrop, panel, t.T(i18n.KeyFactoryStartRunTitle), 500)
		backdrop.Style(s.ZIndex(69))

		kit.DialogHeader(t, icons.Play, t.T(i18n.KeyFactoryStartRunTitle), t.T(i18n.KeyCommonClose), closeModal)

		ui.Text(t.T(i18n.KeyFactoryStartRunSubtitle)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)

		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(8)).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: modal.FactoryName, Tone: kit.BadgeNeutral})
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   localizedSafetyPreset(t, modal.SafetyPreset),
				Tone:   safetyPresetBadgeTone(modal.SafetyPreset),
			})
			if strings.TrimSpace(modal.RootDir) != "" {
				ui.Text(modal.RootDir).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextHint)),
					s.SingleLine(true),
					s.Ellipsis("\u2026"),
				)
			}
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldTask))
				taskIn := ui.TextInput(taskSig).
					Placeholder(t.T(i18n.KeyFactoryFieldTaskPlaceholder)).
					OnTextKey(onEnterSubmit)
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

		kit.DialogFooter(t, nil, func() {
			ui.Dynamic(func() {
				busy := busySig.Get()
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
					Disabled: busy,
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
		s.MinHeight(34),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(6, 8),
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

func shortRunID(id string) string {
	clean := strings.TrimSpace(id)
	if len(clean) > 10 {
		return clean[:10]
	}
	return clean
}
