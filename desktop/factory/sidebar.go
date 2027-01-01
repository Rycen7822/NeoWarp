package factory

import (
	"path/filepath"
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

// RenderSidebar renders the collapsible Software Factory section with status, quick actions, and Emergency STOP.
func RenderSidebar(props SidebarProps) ui.Element {
	t, st := bindState(props.Tokens, props.State)
	p := t.Palette

	root := ui.Column().Role(ui.RoleRegion).Label(t.T(i18n.KeyFactorySidebarLabel)).Style(
		s.Width(s.Fill),
		s.MinHeight(0),
		s.Gap(2),
		s.Padding(2, 6, 6, 6),
		s.Background(kit.Color(p.Surface1)),
		s.Overflow(s.Scroll),
	)

	root.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Height(32),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Padding(0, 0, 0, 2),
			s.Gap(4),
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
			ui.Dynamic(func() {
				if len(st.Factories.Get()) == 0 {
					return
				}
				ui.Row().Style(s.Align(s.Center), s.Gap(2), s.NoShrink(true)).Children(func() {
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
							openRegisterModal(st, props.Actions, nil)
						},
					})
				})
			})
		})

		ui.Dynamic(func() {
			items := st.Factories.Get()
			selectedID := st.SelectedFactoryID.Get()
			errMsg := strings.TrimSpace(st.ErrorBanner.Get())
			surfaceActive := true
			if props.ActiveSurface != nil {
				surfaceActive = props.ActiveSurface()
			}
			if !surfaceActive && errMsg != "" {
				renderSidebarErrorNotice(t, st, errMsg)
			}
			if len(items) == 0 {
				renderSidebarEmptyCTA(t, st, props.Actions)
				return
			}

			for idx := range items {
				it := items[idx]
				renderFactorySidebarRow(t, st, props.Actions, it, surfaceActive && it.ID == selectedID)
			}
		})
	})

	return root
}

func openRegisterModal(st *State, actions Actions, edit *FactoryItem) {
	if actions.OnOpenRegisterModal != nil {
		actions.OnOpenRegisterModal(edit)
		return
	}
	modal := &RegisterModalState{}
	if edit != nil {
		modal.EditFactoryID = edit.ID
		modal.DefaultName = edit.Name
		modal.DefaultRootDir = edit.RootDir
		modal.DefaultIssuePrefix = edit.IssuePrefix
	}
	st.RegisterModal.Set(modal)
}

func renderSidebarEmptyCTA(t kit.Tokens, st *State, actions Actions) {
	p := t.Palette
	ui.Column().Style(
		s.Width(s.Fill),
		s.Padding(4, 8, 6, 8),
		s.Gap(8),
	).Children(func() {
		ui.Text(t.T(i18n.KeyFactoryEmptyDesc)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(p.TextSub)),
		)
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    t.T(i18n.KeyFactorySidebarEmptyAction),
			Label:   t.T(i18n.KeyFactorySidebarEmptyAction),
			Icon:    icons.Plus,
			Variant: kit.ButtonSecondary,
			Compact: true,
			OnClick: func() {
				openRegisterModal(st, actions, nil)
			},
		})
	})
}

func renderSidebarErrorNotice(t kit.Tokens, st *State, errMsg string) {
	p := t.Palette
	ui.Row().Role(ui.RoleAlert).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(4),
		s.Padding(4, 6),
		s.Radius(kit.RadiusSM),
		s.Background(kit.Color(p.StatusError).Alpha(0.10)),
	).Children(func() {
		ui.Text(errMsg).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.MicroFontMinSize),
			s.TextColor(kit.Color(p.UIDangerText(p.Surface1))),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
			s.Ellipsis("\u2026"),
		)
		kit.CloseButton(t, t.T(i18n.KeyCommonDismiss), kit.IconButtonCompact, func() {
			st.ErrorBanner.Set("")
		})
	})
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
	dirHint := ""
	if root := strings.TrimSpace(item.RootDir); root != "" {
		base := filepath.Base(root)
		if base != "" && base != "." && !strings.EqualFold(base, name) {
			dirHint = base
		}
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
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(1)).Children(func() {
			ui.Text(name).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(weight),
				s.TextColor(kit.Color(fg)),
				s.SingleLine(true),
				s.Ellipsis("\u2026"),
			)
			if dirHint != "" {
				ui.Text(dirHint).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.MicroFontMinSize),
					s.TextColor(kit.Color(p.TextHint)),
					s.SingleLine(true),
					s.Ellipsis("\u2026"),
				)
			}
		})
		if item.ActiveRuns > 0 {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    t.Tf(i18n.KeyFactoryActiveRunsFmt, item.ActiveRuns),
				Tone:    kit.BadgeAccent,
				Tabular: true,
			})
		}
		if item.PendingApprovals > 0 {
			badgeText := t.Tf(i18n.KeyFactoryPendingApprovalsFmt, item.PendingApprovals)
			if actions.OnOpenApprovals != nil {
				btn := ui.ButtonBase().Label(badgeText).OnClick(func() {
					actions.OnOpenApprovals(item.ID)
				}).Style(
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Padding(0),
					s.Cursor(s.CursorPointer),
					s.NoShrink(true),
				)
				btn.Children(func() {
					kit.Badge(kit.BadgeProps{
						Tokens:  t,
						Text:    badgeText,
						Tone:    kit.BadgeWarning,
						Tabular: true,
					})
				})
			} else {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    badgeText,
					Tone:    kit.BadgeWarning,
					Tabular: true,
				})
			}
		}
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

func localizedSafetyPresetHint(t kit.Tokens, preset factoryv1.SafetyPreset) string {
	switch preset {
	case factoryv1.SafetyStrict:
		return t.T(i18n.KeySettingsFactorySafetyStrictHint)
	case factoryv1.SafetyPermissive:
		return t.T(i18n.KeySettingsFactorySafetyPermissiveHint)
	default:
		return t.T(i18n.KeySettingsFactorySafetyBalancedHint)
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
	if visit < 1 {
		visit = 1
	}
	if attempt <= 1 {
		return t.Tf(i18n.KeyFactoryDAGVisitOnlyFmt, visit)
	}
	return t.Tf(i18n.KeyFactoryDAGVisitsFmt, visit, attempt-1)
}

func localizedSafetyPolicyBadge(t kit.Tokens, preset factoryv1.SafetyPreset) string {
	switch preset {
	case factoryv1.SafetyStrict:
		return t.T(i18n.KeyFactorySafetyGuardStrict)
	case factoryv1.SafetyPermissive:
		return t.T(i18n.KeyFactorySafetyGuardPermissive)
	default:
		return t.T(i18n.KeyFactorySafetyGuardBalanced)
	}
}

func localizedRunModeBadge(t kit.Tokens, preset factoryv1.SafetyPreset) string {
	switch preset {
	case factoryv1.SafetyStrict:
		return t.T(i18n.KeyFactoryRunModeStrictBadge)
	case factoryv1.SafetyPermissive:
		return t.T(i18n.KeyFactoryRunModePermissiveBadge)
	default:
		return t.T(i18n.KeyFactoryRunModeBalancedBadge)
	}
}

func localizedStageDisplayName(t kit.Tokens, meta BlueprintStageMeta, fallbackKey string) string {
	raw := firstNonEmpty(meta.DisplayName, meta.Key, fallbackKey)
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "plan":
		return t.T(i18n.KeyFactoryStageNamePlan)
	case "implement":
		return t.T(i18n.KeyFactoryStageNameImplement)
	case "review":
		return t.T(i18n.KeyFactoryStageNameReview)
	case "verify":
		return t.T(i18n.KeyFactoryStageNameVerify)
	default:
		return raw
	}
}

func localizedWorkerRoleName(t kit.Tokens, worker string) string {
	switch strings.ToLower(strings.TrimSpace(worker)) {
	case "foreman":
		return t.T(i18n.KeyFactoryWorkerRoleForeman)
	case "engineer":
		return t.T(i18n.KeyFactoryWorkerRoleEngineer)
	default:
		return firstNonEmpty(worker, "-")
	}
}
