package factory

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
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

// RenderOverlays mounts the Emergency STOP 2-step confirmation and Register Factory dialogs.
func RenderOverlays(tokens kit.Tokens, st *State, actions Actions) {
	t, st := bindState(tokens, st)
	renderEmergencyStopDialog(t, st, actions)
	renderRegisterFactoryDialog(t, st, actions)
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

			var selFactory *FactoryItem
			for idx := range factories {
				if factories[idx].ID == selFID {
					cp := factories[idx]
					selFactory = &cp
					break
				}
			}

			title := t.T(i18n.KeyFactoryTitle)
			preset := factoryv1.SafetyBalanced
			stopped := brake.EmergencyStopped
			if selFactory != nil {
				title = firstNonEmpty(selFactory.Name, selFactory.ID, title)
				if selFactory.EffectiveSafetyPreset != "" {
					preset = selFactory.EffectiveSafetyPreset
				} else if selFactory.SafetyPreset != "" {
					preset = selFactory.SafetyPreset
				}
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
				}
			})

			if len(runs) > 0 {
				opts := make([]kit.SelectOption, 0, len(runs))
				for _, r := range runs {
					lbl := firstNonEmpty(r.BlueprintName, r.RunID)
					sub := fmt.Sprintf("%s · %s", shortRunID(r.RunID), localizedRunStatus(t, r.Status))
					opts = append(opts, kit.SelectOption{ID: r.RunID, Label: lbl, Subtitle: sub})
				}
				kit.SelectField(kit.SelectFieldProps{
					Tokens:      t,
					Label:       t.T(i18n.KeyFactoryRunSelector),
					Placeholder: t.T(i18n.KeyFactoryNoRuns),
					SelectedID:  selRunID,
					Options:     opts,
					MaxWidth:    240,
					PopoverW:    280,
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
				if activeRun != nil {
					renderRunLifecycleButtons(t, actions, *activeRun)
				}
				if selFactory != nil {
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
									actions.OnEmergencyResume(selFactory.ID)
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
									FactoryID:   selFactory.ID,
									FactoryName: firstNonEmpty(selFactory.Name, selFactory.ID),
								})
							},
						})
					}
				}
			})
		})
	})
}

func renderRunLifecycleButtons(t kit.Tokens, actions Actions, run RunDetail) {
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
				if actions.OnCancelRun != nil {
					actions.OnCancelRun(run.RunID)
				}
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
	errSig := ui.NewSignal("").OwnedWrite()

	ui.Watch(st.RegisterModal.Get, func(cur, _ *RegisterModalState) {
		if cur != nil {
			nameSig.Set("")
			rootDirSig.Set(cur.DefaultRootDir)
			prefixSig.Set("")
			errSig.Set("")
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
		openSig.Set(false)
		st.RegisterModal.Set(nil)
	}

	ui.DialogBase(openSig, func(backdrop, panel ui.Element) {
		if st.RegisterModal.Peek() == nil {
			return
		}
		kit.StyleDialog(t, backdrop, panel, t.T(i18n.KeyFactoryRegisterTitle), 480)
		backdrop.Style(s.ZIndex(68))

		kit.DialogHeader(t, icons.Plus, t.T(i18n.KeyFactoryRegisterTitle), t.T(i18n.KeyCommonClose), closeModal)

		ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldName))
				ui.TextInput(nameSig).
					Placeholder(t.T(i18n.KeyFactoryFieldNamePlaceholder)).
					Label(t.T(i18n.KeyFactoryFieldName) + " input").
					Style(kit.InputAttrs(t)...)
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldRootDir))
				ui.TextInput(rootDirSig).
					Placeholder(t.T(i18n.KeyFactoryFieldRootDirPlaceholder)).
					Label(t.T(i18n.KeyFactoryFieldRootDir) + " input").
					Style(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...)
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyFactoryFieldIssuePrefix))
				ui.TextInput(prefixSig).
					Placeholder(t.T(i18n.KeyFactoryFieldIssuePrefixPlaceholder)).
					Label(t.T(i18n.KeyFactoryFieldIssuePrefix) + " input").
					Style(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...)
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
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   t.T(i18n.KeyCommonCancel),
				Variant: kit.ButtonGhost,
				OnClick: closeModal,
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryRegister),
				Label:   t.T(i18n.KeyFactoryRegister),
				Variant: kit.ButtonPrimary,
				OnClick: func() {
					name := strings.TrimSpace(nameSig.Peek())
					rootDir := strings.TrimSpace(rootDirSig.Peek())
					prefix := strings.TrimSpace(prefixSig.Peek())
					if name == "" || rootDir == "" {
						errSig.Set(t.T(i18n.KeyFactoryRegisterValidationErr))
						return
					}
					closeModal()
					if actions.OnRegisterFactory != nil {
						actions.OnRegisterFactory(name, rootDir, prefix)
					}
				},
			})
		})
	})
}

func renderModalCheckboxRow(t kit.Tokens, text string, checked bool, onToggle func()) {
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
		if checked {
			boxBg = kit.Color(p.StatusError)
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
			s.TextColor(kit.Color(p.UIOnDangerFill())),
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

func shortRunID(id string) string {
	clean := strings.TrimSpace(id)
	if len(clean) > 10 {
		return clean[:10]
	}
	return clean
}
