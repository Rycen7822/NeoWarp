package factory

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// SidebarProps configures the LeftFactories navigation sidebar view.
type SidebarProps struct {
	Tokens        kit.Tokens
	State         *State
	Actions       Actions
	OnCollapse    func()
	ActiveSurface func() bool
}

func sidebarHoverWash(p theme.DerivedPalette) s.Color {
	return kit.Color(p.TextMain).Alpha(0.05)
}

func sidebarActiveWash(p theme.DerivedPalette) s.Color {
	if p.Raw.IsLight {
		return kit.Color(p.TextMain).Alpha(0.085)
	}
	return kit.Color(p.TextMain).Alpha(0.10)
}

// RenderSidebar renders the LeftFactories rail with factory status, quick actions, and Emergency STOP.
func RenderSidebar(props SidebarProps) ui.Element {
	t, st := bindState(props.Tokens, props.State)
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	root := ui.Column().Role(ui.RoleRegion).Label(t.T(i18n.KeyFactorySidebarLabel)).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Background(kit.Color(p.Surface1)),
		s.Overflow(s.Clip),
	)

	root.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(36),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Padding(0, 6, 0, 8),
			s.Gap(4),
			s.BorderWidth(0, 0, sep, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			if props.OnCollapse != nil {
				ui.ButtonBase().Label(t.T(i18n.KeyFactoryCollapseSidebar)).Expanded(true).OnClick(props.OnCollapse).Style(
					s.MinHeight(26),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(4, 6),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Hover(s.Background(sidebarHoverWash(p))),
					kit.FocusRingShadow(t),
					s.Cursor(s.CursorPointer),
				).Children(func() {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.ChevronDown, kit.IconSizeMicro)
					})
					kit.MicroLabel(t, t.T(i18n.KeyFactoryTitle), s.SingleLine(true))
				})
			} else {
				kit.MicroLabel(t, t.T(i18n.KeyFactoryTitle), s.SingleLine(true))
			}
			ui.Spacer()
			kit.IconButton(kit.IconButtonProps{
				Tokens:   t,
				Label:    t.T(i18n.KeyFactoryRefresh),
				Tooltip:  t.T(i18n.KeyFactoryRefresh),
				Size:     kit.IconButtonCompact,
				Icon:     icons.Refresh,
				IconSize: 14,
				OnClick: func() {
					if props.Actions.OnRefresh != nil {
						props.Actions.OnRefresh()
					}
				},
			})
			kit.IconButton(kit.IconButtonProps{
				Tokens:   t,
				Label:    t.T(i18n.KeyFactoryRegister),
				Tooltip:  t.T(i18n.KeyFactoryRegisterTitle),
				Size:     kit.IconButtonCompact,
				Icon:     icons.Plus,
				IconSize: 15,
				OnClick: func() {
					st.RegisterModal.Set(&RegisterModalState{})
				},
			})
		})

		ui.Column().Style(
			s.Width(s.Fill),
			s.Grow(1),
			s.MinHeight(0),
			s.Padding(6, 6),
			s.Gap(2),
			s.Overflow(s.Scroll),
		).Children(func() {
			ui.Dynamic(func() {
				items := st.Factories.Get()
				selectedID := st.SelectedFactoryID.Get()
				surfaceActive := true
				if props.ActiveSurface != nil {
					surfaceActive = props.ActiveSurface()
				}
				if len(items) == 0 {
					kit.EmptyState(kit.EmptyStateProps{
						Tokens:      t,
						Icon:        icons.Zap,
						Title:       t.T(i18n.KeyFactoryEmptyTitle),
						Description: t.T(i18n.KeyFactoryEmptyDesc),
						ActionText:  t.T(i18n.KeyFactoryRegister),
						ActionLabel: t.T(i18n.KeyFactoryRegister),
						ActionIcon:  icons.Plus,
						OnAction: func() {
							st.RegisterModal.Set(&RegisterModalState{})
						},
					})
					return
				}

				var selectedItem *FactoryItem
				for idx := range items {
					it := items[idx]
					isSelected := it.ID == selectedID
					if isSelected {
						cp := it
						selectedItem = &cp
					}
					renderFactorySidebarRow(t, st, props.Actions, it, surfaceActive && isSelected)
				}

				if selectedItem != nil {
					renderSidebarQuickActions(t, props.Actions, *selectedItem)
				}
			})
		})

		ui.Dynamic(func() {
			items := st.Factories.Get()
			selectedID := st.SelectedFactoryID.Get()
			brake := st.Brake.Get()
			var target *FactoryItem
			for idx := range items {
				if items[idx].ID == selectedID {
					cp := items[idx]
					target = &cp
					break
				}
			}
			if target == nil && len(items) > 0 {
				cp := items[0]
				target = &cp
			}
			if target == nil {
				return
			}
			renderSidebarEmergencyFooter(t, st, props.Actions, *target, brake)
		})
	})

	return root
}

func renderFactorySidebarRow(t kit.Tokens, st *State, actions Actions, item FactoryItem, active bool) {
	p := t.Palette
	bg := s.Transparent
	fg := p.TextSub
	weight := s.Regular
	if active {
		bg = sidebarActiveWash(p)
		fg = p.TextMain
		weight = s.Medium
	} else if item.ActiveRuns > 0 || item.PendingApprovals > 0 {
		fg = p.TextMain
	}

	name := strings.TrimSpace(item.Name)
	if name == "" {
		name = item.ID
	}

	row := ui.Row().Role(ui.RoleButton).Label("Factory "+name).Focusable().Style(
		s.Width(s.Fill),
		s.MinHeight(32),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(4, 8),
		s.Radius(kit.RadiusSM),
		s.Background(bg),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(sidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
		s.Pressed(s.Scale(0.985)),
		kit.ButtonPressMotion(),
		kit.FocusRingShadow(t),
	)
	row.OnClick(func() {
		st.SelectedFactoryID.Set(item.ID)
		if actions.OnSelectFactory != nil {
			actions.OnSelectFactory(item.ID)
		}
	})
	row.Children(func() {
		ui.Box().Style(
			s.Size(6),
			s.Radius(3),
			s.Background(factoryStatusDotColor(p, item)),
			s.NoShrink(true),
		)
		ui.Text(name).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(weight),
			s.TextColor(kit.Color(fg)),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
			s.Ellipsis("\u2026"),
		)
		if item.ActiveRuns > 0 {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    t.Tf(i18n.KeyFactoryActiveRunsFmt, item.ActiveRuns),
				Tone:    kit.BadgeAccent,
				Tabular: true,
			})
		}
		if item.PendingApprovals > 0 {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    t.Tf(i18n.KeyFactoryPendingApprovalsFmt, item.PendingApprovals),
				Tone:    kit.BadgeWarning,
				Tabular: true,
			})
		}
	})
}

func renderSidebarQuickActions(t kit.Tokens, actions Actions, item FactoryItem) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	preset := item.EffectiveSafetyPreset
	if preset == "" {
		preset = item.SafetyPreset
	}
	if preset == "" {
		preset = factoryv1.SafetyBalanced
	}

	ui.Column().Style(
		s.Width(s.Fill),
		s.Margin(8, 0, 0, 0),
		s.Padding(8, 6, 4, 6),
		s.Gap(8),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeySettingsFactorySafetyPreset), s.Grow(1), s.MinWidth(0))
			kit.Badge(kit.BadgeProps{
				Tokens: t,
				Text:   localizedSafetyPreset(t, preset),
				Tone:   safetyPresetBadgeTone(preset),
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryCompile),
				Label:   t.T(i18n.KeyFactoryCompile),
				Icon:    icons.Refresh,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					if actions.OnCompileFactory != nil {
						actions.OnCompileFactory(item.ID, item.RootDir)
					}
				},
			})
			kit.Button(kit.ButtonProps{
				Tokens:   t,
				Text:     t.T(i18n.KeyFactoryStartRun),
				Label:    t.T(i18n.KeyFactoryStartRun),
				Icon:     icons.Play,
				Variant:  kit.ButtonPrimary,
				Compact:  true,
				Disabled: item.EmergencyStopped || strings.EqualFold(item.Status, "archived"),
				OnClick: func() {
					if actions.OnStartRun != nil {
						actions.OnStartRun(item.ID)
					}
				},
			})
		})
	})
}

func renderSidebarEmergencyFooter(t kit.Tokens, st *State, actions Actions, target FactoryItem, brake BrakeView) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	stopped := target.EmergencyStopped || (brake.EmergencyStopped && (brake.FactoryID == "" || brake.FactoryID == target.ID))

	ui.Column().Style(
		s.Width(s.Fill),
		s.NoShrink(true),
		s.Padding(8, 8, 10, 8),
		s.Gap(6),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		if stopped {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   t.T(i18n.KeyFactoryStatusEmergencyStopped),
					Tone:   kit.BadgeError,
				})
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyFactoryEmergencyResume),
				Label:   t.T(i18n.KeyFactoryEmergencyResume),
				Icon:    icons.Play,
				Variant: kit.ButtonSecondary,
				Compact: true,
				OnClick: func() {
					if actions.OnEmergencyResume != nil {
						actions.OnEmergencyResume(target.ID)
					}
				},
			})
			return
		}

		name := strings.TrimSpace(target.Name)
		if name == "" {
			name = target.ID
		}
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyFactoryEmergencyStop),
			Label:   t.T(i18n.KeyFactoryEmergencyStop),
			Icon:    icons.Stop,
			Variant: kit.ButtonDanger,
			Compact: true,
			OnClick: func() {
				st.EmergencyModal.Set(&EmergencyStopModalState{
					FactoryID:   target.ID,
					FactoryName: name,
				})
			},
		})
	})
}

func factoryStatusDotColor(p theme.DerivedPalette, item FactoryItem) s.Color {
	if item.EmergencyStopped {
		return kit.Color(p.StatusError)
	}
	if item.PendingApprovals > 0 {
		return kit.Color(p.StatusWarning)
	}
	if item.ActiveRuns > 0 {
		return kit.AccentFill(p)
	}
	switch strings.ToLower(strings.TrimSpace(item.Status)) {
	case "paused", "archived":
		return kit.Color(p.TextHint)
	default:
		return kit.Color(p.StatusGreen)
	}
}

func localizedSafetyPreset(t kit.Tokens, preset factoryv1.SafetyPreset) string {
	switch preset {
	case factoryv1.SafetyStrict:
		return t.T(i18n.KeySettingsFactorySafetyStrict)
	case factoryv1.SafetyPermissive:
		return t.T(i18n.KeySettingsFactorySafetyPermissive)
	default:
		return t.T(i18n.KeySettingsFactorySafetyBalanced)
	}
}

func safetyPresetBadgeTone(preset factoryv1.SafetyPreset) kit.BadgeTone {
	switch preset {
	case factoryv1.SafetyStrict:
		return kit.BadgeAccent
	case factoryv1.SafetyPermissive:
		return kit.BadgeWarning
	default:
		return kit.BadgeNeutral
	}
}

func localizedRunStatus(t kit.Tokens, status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued":
		return t.T(i18n.KeyFactoryRunStatusQueued)
	case "running":
		return t.T(i18n.KeyFactoryRunStatusRunning)
	case "paused":
		return t.T(i18n.KeyFactoryRunStatusPaused)
	case "waiting_human":
		return t.T(i18n.KeyFactoryRunStatusWaitingHuman)
	case "waiting_gate":
		return t.T(i18n.KeyFactoryRunStatusWaitingGate)
	case "succeeded":
		return t.T(i18n.KeyFactoryRunStatusSucceeded)
	case "failed":
		return t.T(i18n.KeyFactoryRunStatusFailed)
	case "cancelled":
		return t.T(i18n.KeyFactoryRunStatusCancelled)
	default:
		return t.T(i18n.KeyFactoryRunStatusQueued)
	}
}

func runBadgeTone(status string) kit.BadgeTone {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running":
		return kit.BadgeAccent
	case "succeeded":
		return kit.BadgeSuccess
	case "waiting_human", "waiting_gate", "paused":
		return kit.BadgeWarning
	case "failed":
		return kit.BadgeError
	default:
		return kit.BadgeMuted
	}
}

func localizedStageStatus(t kit.Tokens, status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued":
		return t.T(i18n.KeyFactoryStageStatusQueued)
	case "scheduled_retry":
		return t.T(i18n.KeyFactoryStageStatusScheduledRetry)
	case "running":
		return t.T(i18n.KeyFactoryStageStatusRunning)
	case "pausing":
		return t.T(i18n.KeyFactoryStageStatusPausing)
	case "waiting_gate":
		return t.T(i18n.KeyFactoryStageStatusWaitingGate)
	case "waiting_human":
		return t.T(i18n.KeyFactoryStageStatusWaitingHuman)
	case "succeeded":
		return t.T(i18n.KeyFactoryStageStatusSucceeded)
	case "failed":
		return t.T(i18n.KeyFactoryStageStatusFailed)
	case "timed_out":
		return t.T(i18n.KeyFactoryStageStatusTimedOut)
	case "cancelled":
		return t.T(i18n.KeyFactoryStageStatusCancelled)
	case "interrupted":
		return t.T(i18n.KeyFactoryStageStatusInterrupted)
	default:
		return t.T(i18n.KeyFactoryStageStatusPending)
	}
}

func stageBadgeTone(status string) kit.BadgeTone {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "pausing":
		return kit.BadgeAccent
	case "succeeded":
		return kit.BadgeSuccess
	case "waiting_human", "waiting_gate", "scheduled_retry":
		return kit.BadgeWarning
	case "failed", "timed_out", "interrupted":
		return kit.BadgeError
	default:
		return kit.BadgeMuted
	}
}

func localizedIsolation(t kit.Tokens, isolation string) string {
	switch strings.ToLower(strings.TrimSpace(isolation)) {
	case "shared":
		return t.T(i18n.KeyFactoryIsolationShared)
	case "readonly_shared", "read_only_shared", "readonly":
		return t.T(i18n.KeyFactoryIsolationReadOnlyShared)
	case "container", "docker":
		return t.T(i18n.KeyFactoryIsolationContainer)
	case "sandbox", "openhands", "microvm":
		return t.T(i18n.KeyFactoryIsolationSandbox)
	default:
		return t.T(i18n.KeyFactoryIsolationIsolated)
	}
}

func formatVisitRetry(t kit.Tokens, visit, attempt int) string {
	if visit < 0 {
		visit = 0
	}
	retries := 0
	if attempt > 1 {
		retries = attempt - 1
	}
	return fmt.Sprintf(t.T(i18n.KeyFactoryDAGVisitsFmt), visit, retries)
}
