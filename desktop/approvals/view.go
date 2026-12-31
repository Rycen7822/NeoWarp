package approvals

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type Props struct {
	Tokens kit.Tokens
	State  *State
	// Engine optionally handles Approve/Deny/Revoke offline before caller callbacks.
	Engine *policy.Engine
	// DaemonClient optionally overrides State.DaemonClient() for live daemon resolution.
	DaemonClient DaemonCaller
	Operator     string

	Title        string
	ApproveLabel string
	DenyLabel    string
	RevokeLabel  string
	EmptyMessage string

	OnApprove       func(requestID string)
	OnDeny          func(requestID string)
	OnFactoryDecide func(requestID string, decision factoryv1.ApprovalDecision, choice string)
	OnRevoke        func(grantID string)
	OnRevokeRule    func(ruleID string)
	OnClose         func()
}

func Panel(props Props) ui.Element {
	t := kit.ResolveTokens(props.Tokens)
	r := t.Ruler
	p := t.Palette
	state := props.State
	if state == nil {
		state = NewState()
	}
	unbind := state.BindContext(ui.Current())
	ui.OnCleanup(unbind)

	title := cmp.Or(props.Title, t.T(i18n.KeyApprovalsApprovals))
	approveLabel := cmp.Or(props.ApproveLabel, t.T(i18n.KeyCommonApprove))
	denyLabel := cmp.Or(props.DenyLabel, t.T(i18n.KeyCommonDeny))
	revokeLabel := cmp.Or(props.RevokeLabel, t.T(i18n.KeyApprovalsRevoke))
	emptyMsg := cmp.Or(props.EmptyMessage, t.T(i18n.KeyApprovalsNoPendingApprovalRequests))
	operator := cmp.Or(strings.TrimSpace(props.Operator), "operator")

	resolveDaemon := func() DaemonCaller {
		if isLiveDaemonCaller(props.DaemonClient) {
			return props.DaemonClient
		}
		if c := state.DaemonClient(); isLiveDaemonCaller(c) {
			return c
		}
		return nil
	}

	postNotice := func(msg string) {
		if !state.Post(func() { state.SetNotice(msg) }) {
			state.SetNotice(msg)
		}
	}

	runAction := func(id, errPrefix string, exec func() (string, error), cb func(string)) {
		if props.Engine != nil {
			notice, err := exec()
			if err != nil {
				state.SetNotice(errPrefix + err.Error())
				state.SyncFromEngine(props.Engine)
				return
			}
			state.SetNotice(notice)
			state.SyncFromEngine(props.Engine)
		}
		if cb != nil {
			cb(id)
		}
	}

	resolveDaemonForItem := func(item RequestItem) DaemonCaller {
		if c := state.ClientForRequest(item); isLiveDaemonCaller(c) {
			return c
		}
		return resolveDaemon()
	}

	handleFactoryDecide := func(item RequestItem, decision factoryv1.ApprovalDecision, choice string) {
		comment := strings.TrimSpace(choice)
		if dc := resolveDaemonForItem(item); dc != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				err := state.ResolveDaemonRequest(ctx, dc, item, string(decision), "", operator, comment)
				if err != nil {
					prefix := t.T(i18n.KeyApprovalsDenyFailed)
					if decision == factoryv1.DecisionApprove {
						prefix = t.T(i18n.KeyApprovalsApproveFailed)
					}
					postNotice(prefix + err.Error())
					return
				}
				if decision == factoryv1.DecisionApprove {
					postNotice(t.Tf(i18n.KeyApprovalsApprovedSS, item.RequestID, cmp.Or(comment, "human_desktop")))
				} else {
					postNotice(t.Tf(i18n.KeyApprovalsDeniedS, item.RequestID))
				}
				fireCallbacks := func() {
					if props.OnFactoryDecide != nil {
						props.OnFactoryDecide(item.RequestID, decision, comment)
					}
					if decision == factoryv1.DecisionApprove && props.OnApprove != nil {
						props.OnApprove(item.RequestID)
					} else if decision != factoryv1.DecisionApprove && props.OnDeny != nil {
						props.OnDeny(item.RequestID)
					}
				}
				if !state.Post(fireCallbacks) {
					fireCallbacks()
				}
			}()
			return
		}
		if decision == factoryv1.DecisionApprove {
			state.SetNotice(t.Tf(i18n.KeyApprovalsApprovedSS, item.RequestID, cmp.Or(comment, "human_desktop")))
		} else {
			state.SetNotice(t.Tf(i18n.KeyApprovalsDeniedS, item.RequestID))
		}
		if props.OnFactoryDecide != nil {
			props.OnFactoryDecide(item.RequestID, decision, comment)
		}
		if decision == factoryv1.DecisionApprove && props.OnApprove != nil {
			props.OnApprove(item.RequestID)
		} else if decision != factoryv1.DecisionApprove && props.OnDeny != nil {
			props.OnDeny(item.RequestID)
		}
	}

	handleApproveScope := func(item RequestItem, scope string) {
		if item.Source == SourceFactoryGate {
			handleFactoryDecide(item, factoryv1.DecisionApprove, state.selectedGateChoicePeek(item))
			return
		}
		if dc := resolveDaemonForItem(item); dc != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := state.ResolveDaemonRequest(ctx, dc, item, "approve", scope, operator, ""); err != nil {
					postNotice(t.T(i18n.KeyApprovalsApproveFailed) + err.Error())
					return
				}
				postNotice(t.Tf(i18n.KeyApprovalsApprovedSS, item.RequestID, cmp.Or(scope, "once")))
				if props.OnApprove != nil {
					if !state.Post(func() { props.OnApprove(item.RequestID) }) {
						props.OnApprove(item.RequestID)
					}
				}
			}()
			return
		}
		runAction(item.RequestID, t.T(i18n.KeyApprovalsApproveFailed), func() (string, error) {
			grant, err := props.Engine.Approve(item.RequestID, policy.ApproveOptions{ApprovedBy: operator})
			if err != nil {
				return "", err
			}
			return t.Tf(i18n.KeyApprovalsApprovedSS, item.RequestID, grant.GrantID), nil
		}, props.OnApprove)
	}

	handleDeny := func(item RequestItem) {
		if item.Source == SourceFactoryGate {
			handleFactoryDecide(item, factoryv1.DecisionReject, state.selectedGateChoicePeek(item))
			return
		}
		if dc := resolveDaemonForItem(item); dc != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := state.ResolveDaemonRequest(ctx, dc, item, "deny", "", operator, ""); err != nil {
					postNotice(t.T(i18n.KeyApprovalsDenyFailed) + err.Error())
					return
				}
				postNotice(t.Tf(i18n.KeyApprovalsDeniedS, item.RequestID))
				if props.OnDeny != nil {
					if !state.Post(func() { props.OnDeny(item.RequestID) }) {
						props.OnDeny(item.RequestID)
					}
				}
			}()
			return
		}
		runAction(item.RequestID, t.T(i18n.KeyApprovalsDenyFailed), func() (string, error) {
			if err := props.Engine.Deny(item.RequestID, operator, "denied in approval panel"); err != nil {
				return "", err
			}
			return t.Tf(i18n.KeyApprovalsDeniedS, item.RequestID), nil
		}, props.OnDeny)
	}

	handleRevoke := func(grantID string) {
		runAction(grantID, t.T(i18n.KeyApprovalsRevokeFailed), func() (string, error) {
			if err := props.Engine.RevokeGrant(grantID, operator, "revoked in approval panel"); err != nil {
				return "", err
			}
			return t.Tf(i18n.KeyApprovalsRevokedS, grantID), nil
		}, props.OnRevoke)
	}

	handleRevokeRule := func(ruleID string) {
		if dc := resolveDaemon(); dc != nil {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := state.RevokeDaemonPermissionRule(ctx, dc, ruleID); err != nil {
					postNotice(t.T(i18n.KeyApprovalsRevokeFailed) + err.Error())
					return
				}
				postNotice(t.Tf(i18n.KeyApprovalsRevokedS, ruleID))
				if props.OnRevokeRule != nil {
					if !state.Post(func() { props.OnRevokeRule(ruleID) }) {
						props.OnRevokeRule(ruleID)
					}
				}
			}()
			return
		}
		if props.OnRevokeRule != nil {
			props.OnRevokeRule(ruleID)
		}
	}

	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)

	root := ui.Column().
		Role(ui.RoleRegion).
		Label("Approval panel").
		Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(kit.Color(p.Raw.Background)),
			s.Overflow(s.Clip),
		)

	root.Children(func() {
		kit.PanelHeader(kit.PanelHeaderProps{
			Tokens: t,
			Title:  title,
			Label:  "Approval panel header",
			Actions: func() {
				ui.Dynamic(func() {
					items := state.Pending.Get()
					grants := state.ActiveGrants.Get()
					renderHeaderCount(t, len(items), t.Tf(i18n.KeyApprovalsDPending, len(items)), "Pending approvals count", pendingBadgeTone(items))
					if len(items) == 0 && len(grants) == 0 {
						ui.Text("\u00b7").Style(
							kit.MonoMicroAttrs(t, "\u00b7"),
							s.TextColor(kit.Color(p.TextHint)),
							s.NoWrap(true),
						)
					}
					grantTone := kit.BadgeMuted
					if len(grants) > 0 {
						grantTone = kit.BadgeSuccess
					}
					renderHeaderCount(t, len(grants), t.Tf(i18n.KeyApprovalsDGrants, len(grants)), "Active grants count", grantTone)
					if props.OnClose != nil {
						kit.CloseButton(t, "Close Approvals", kit.IconButtonStandard, props.OnClose)
					}
				})
			},
		})

		ui.Show(func() bool { return state.LastNotice.Get() != "" }, func() {
			ui.Row().
				Role(ui.RoleStatus).
				Label("Approval notice").
				Style(
					s.Width(s.Fill),
					s.NoShrink(true),
					s.Padding(gapSm, gapMd),
					s.Background(kit.Color(p.Surface2)),
					s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
					s.BorderColor(kit.Color(p.Outline)),
					kit.CollapseMotion(),
				).
				Children(func() {
					ui.Text(state.LastNotice.Get).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				})
		})

		ui.Column().
			Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Padding(gapMd),
				s.Gap(gapMd),
				s.Overflow(s.Scroll),
			).
			Children(func() {
				ui.Dynamic(func() {
					items := state.Pending.Get()
					grants := state.ActiveGrants.Get()
					rules := state.PermissionRules.Get()
					if len(items) == 0 {
						renderEmptyState(t, emptyMsg, len(grants) == 0 && len(rules) == 0)
					} else {
						selected, _ := state.SelectedRequest()
						renderPendingQueue(t, items, selected.RequestID, func(id string) {
							state.SelectRequest(id)
						})
						renderSelectedDetail(
							t, state, selected, approveLabel, denyLabel,
							handleApproveScope, handleDeny, handleFactoryDecide,
						)
					}
				})

				ui.Dynamic(func() {
					grants := state.ActiveGrants.Get()
					if len(grants) == 0 {
						return
					}
					renderActiveGrantsSection(t, grants, revokeLabel, handleRevoke)
				})

				ui.Dynamic(func() {
					rules := state.PermissionRules.Get()
					if len(rules) == 0 {
						return
					}
					renderPermissionRulesSection(t, rules, handleRevokeRule)
				})
			})
	})

	return root
}

func pendingBadgeTone(items []RequestItem) kit.BadgeTone {
	if len(items) == 0 {
		return kit.BadgeMuted
	}
	for _, it := range items {
		if it.Level == policy.LevelL3 {
			return kit.BadgeError
		}
	}
	return kit.BadgeWarning
}

func renderHeaderCount(t kit.Tokens, count int, text, label string, tone kit.BadgeTone) {
	if count > 0 {
		kit.Badge(kit.BadgeProps{
			Tokens:  t,
			Text:    text,
			Tone:    tone,
			Tabular: true,
			Label:   label,
		})
		return
	}
	kit.TabularText(
		text,
		kit.MonoMicroAttrs(t, text),
		s.TextColor(kit.Color(t.Palette.TextSub)),
	).Label(label)
}

func renderEmptyState(t kit.Tokens, msg string, padTop bool) {
	topPad := float32(0)
	if padTop {
		topPad = 32
	}
	ui.Box().Style(s.Width(s.Fill), s.Padding(topPad, 0, 0, 0)).Children(func() {
		kit.EmptyState(kit.EmptyStateProps{
			Tokens:      t,
			Icon:        "check",
			Title:       t.T(i18n.KeyCommonAllCaughtUp),
			Description: msg,
			Centered:    true,
		})
	})
}

func renderPendingQueue(
	t kit.Tokens,
	items []RequestItem,
	selectedID string,
	onSelect func(string),
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)

	ui.Column().
		Role(ui.RoleList).
		Label("Pending approval requests").
		Style(
			s.Width(s.Fill),
			s.Gap(gapSm),
			s.NoShrink(true),
		).
		Children(func() {
			for _, item := range items {
				it := item
				isSelected := it.RequestID == selectedID
				bg := s.Transparent
				if isSelected {
					bg = kit.Color(p.Surface2)
				}
				ui.Row().
					Focusable().
					Role(ui.RoleButton).
					Label("Select approval "+it.RequestID).
					Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(gapMd),
						s.Padding(6, 10),
						s.Radius(kit.RadiusSM),
						s.Background(bg),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.06))),
						kit.FocusRingShadow(t),
					).
					OnClick(func() {
						if onSelect != nil {
							onSelect(it.RequestID)
						}
					}).
					Children(func() {
						ui.Row().Style(
							s.Align(s.Center),
							s.Gap(gapSm),
							s.Grow(1),
							s.MinWidth(0),
						).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   localizedRiskBadge(t, it.Level),
								Tone:   RiskBadgeTone(it.Level),
								Label:  "Risk level " + string(it.Level),
							})
							if it.Source == SourceFactoryGate {
								kit.Badge(kit.BadgeProps{
									Tokens: t,
									Text:   localizedFactoryGateBadge(t, it.FactoryGate),
									Tone:   factoryGateBadgeTone(it.FactoryGate),
									Label:  "Factory gate type",
								})
							}
							ui.Text(string(it.Action)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontWeight(s.Medium),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							if it.StepID != "" && it.StepID != string(it.Action) {
								ui.Text(it.StepID).Style(
									kit.MonoMicroAttrs(t, it.StepID),
									s.TextColor(kit.Color(p.TextSub)),
									s.SingleLine(true),
								)
							}
						})
						if it.Source == SourceFactoryGate && it.FactoryGate != nil && it.FactoryGate.QuorumRequired > 1 {
							qText := t.Tf(i18n.KeyApprovalsQuorumProgress, it.FactoryGate.QuorumApproved, it.FactoryGate.QuorumRequired)
							kit.TabularText(
								qText,
								kit.MonoMicroAttrs(t, qText),
								s.TextColor(kit.Color(p.TextSub)),
							)
						}
						if len(it.InvalidationReasons) > 0 {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   t.T(i18n.KeyApprovalsReApproval),
								Tone:   kit.BadgeError,
								Label:  "Grant invalidated warning",
							})
						}
					})
			}
		})
}

func renderSelectedDetail(
	t kit.Tokens,
	state *State,
	item RequestItem,
	approveLabel, denyLabel string,
	onApprove func(RequestItem, string),
	onDeny func(RequestItem),
	onFactoryDecide func(RequestItem, factoryv1.ApprovalDecision, string),
) {
	r := t.Ruler
	p := t.Palette
	sep := float32(r.PanelSeparatorWidth)
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)
	costText := localizedCostSummary(t, item.CumulativeCostUSD, item.EstimatedCostUSD)

	ui.Column().
		Role(ui.RoleRegion).
		Label("Approval request details").
		Style(
			s.Width(s.Fill),
			s.Gap(12),
			s.Padding(14),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
			s.NoShrink(true),
		).
		Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(gapMd),
			).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(gapSm)).Children(func() {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   localizedRiskBadge(t, item.Level),
						Tone:   RiskBadgeTone(item.Level),
					})
					if item.Source == SourceFactoryGate {
						kit.Badge(kit.BadgeProps{
							Tokens: t,
							Text:   localizedFactoryGateBadge(t, item.FactoryGate),
							Tone:   factoryGateBadgeTone(item.FactoryGate),
						})
					}
					ui.Text(string(item.Action)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
				if item.Source == SourceFactoryGate {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   t.T(i18n.KeyApprovalsFactoryGate),
						Tone:   kit.BadgeNeutral,
					})
				} else {
					kit.TabularText(
						costText,
						kit.MonoMicroAttrs(t, costText),
						s.TextColor(kit.Color(p.TextSub)),
					)
				}
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				if item.Summary != "" {
					ui.Text(item.Summary).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
					)
				}
				if item.Source == SourceFactoryGate && item.FactoryGate != nil {
					renderFactoryGateSection(t, state, item, item.FactoryGate)
				}
				renderApprovalMetadataGrid(t, item)
				if item.Level == policy.LevelL3 {
					errFg := theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Surface1, theme.MinContrastText)
					ui.Text(t.T(i18n.KeyApprovalsL3ActionsRequireExplicitSingle)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(errFg)),
					)
				}
			})

			if len(item.InvalidationReasons) > 0 {
				renderInvalidationWarnings(t, item.InvalidationReasons)
			}

			if strings.TrimSpace(item.CommandPreview) != "" {
				renderCommandPreview(t, item.CommandPreview)
			}

			if strings.TrimSpace(item.DiffPreview) != "" {
				renderDiffPreview(t, item.DiffPreview)
			}

			renderDetailActions(t, state, item, approveLabel, denyLabel, onApprove, onDeny, onFactoryDecide)
		})
}

func renderDetailActions(
	t kit.Tokens,
	state *State,
	item RequestItem,
	approveLabel, denyLabel string,
	onApprove func(RequestItem, string),
	onDeny func(RequestItem),
	onFactoryDecide func(RequestItem, factoryv1.ApprovalDecision, string),
) {
	r := t.Ruler
	p := t.Palette
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.End),
		s.Wrap(true),
		s.Gap(8),
		s.Padding(10, 0, 0, 0),
		s.BorderWidth(float32(r.PanelSeparatorWidth), 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		if item.Source == SourceFactoryGate {
			rejectText := t.T(i18n.KeyApprovalsReject)
			okText := approveLabel
			if item.FactoryGate != nil {
				switch item.FactoryGate.GateType {
				case FactoryGateHuman:
					rejectText = t.T(i18n.KeyApprovalsChoiceRejectKey)
					okText = t.T(i18n.KeyApprovalsChoiceApproveKey)
				case FactoryGateBudgetOverride:
					okText = t.T(i18n.KeyApprovalsApproveOverride)
				}
			}
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    rejectText,
				Label:   rejectText,
				Variant: kit.ButtonDanger,
				OnClick: func() {
					if onFactoryDecide != nil {
						onFactoryDecide(item, factoryv1.DecisionReject, state.selectedGateChoicePeek(item))
					}
				},
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    okText,
				Label:   okText,
				Variant: kit.ButtonPrimary,
				OnClick: func() {
					if onFactoryDecide != nil {
						onFactoryDecide(item, factoryv1.DecisionApprove, state.selectedGateChoicePeek(item))
					}
				},
			})
			return
		}

		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    denyLabel,
			Label:   denyLabel,
			Variant: kit.ButtonDanger,
			OnClick: func() {
				if onDeny != nil {
					onDeny(item)
				}
			},
		})
		if item.Source == SourceChatPrompt && item.AllowSession {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyShellApprovalScopeSession),
				Label:   "Approve for session",
				Variant: kit.ButtonSecondary,
				OnClick: func() {
					if onApprove != nil {
						onApprove(item, "session")
					}
				},
			})
		}
		if item.Source == SourceChatPrompt && item.AllowProject {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyShellApprovalScopeProject),
				Label:   "Approve for project",
				Variant: kit.ButtonSecondary,
				OnClick: func() {
					if onApprove != nil {
						onApprove(item, "project")
					}
				},
			})
		}
		kit.Button(kit.ButtonProps{
			Tokens:  t,
			Text:    approveLabel,
			Label:   approveLabel,
			Variant: kit.ButtonPrimary,
			OnClick: func() {
				if onApprove != nil {
					onApprove(item, "once")
				}
			},
		})
	})
}

func renderFactoryGateSection(t kit.Tokens, state *State, item RequestItem, gate *FactoryGateDetails) {
	if gate == nil {
		return
	}
	switch gate.GateType {
	case FactoryGateHuman:
		renderFactoryHumanGate(t, state, item, gate)
	case FactoryGateBudgetOverride:
		renderFactoryBudgetOverride(t, gate)
	case FactoryGateSafePublish:
		renderFactorySafePublish(t, gate)
	case FactoryGateToolConfirm:
		renderFactoryToolConfirm(t, gate)
	}
}

func renderFactoryHumanGate(t kit.Tokens, state *State, item RequestItem, gate *FactoryGateDetails) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	if gate.Prompt != "" && gate.Prompt != item.Summary {
		ui.Text(gate.Prompt).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
	}

	if gate.QuorumRequired > 0 {
		qText := t.Tf(i18n.KeyApprovalsQuorumProgress, gate.QuorumApproved, gate.QuorumRequired)
		pct := float32(gate.QuorumApproved) / float32(max(gate.QuorumRequired, 1))
		if pct < 0 {
			pct = 0
		}
		if pct > 1 {
			pct = 1
		}
		barCol := kit.Color(p.UIAccentFill())
		if gate.QuorumApproved >= gate.QuorumRequired {
			barCol = kit.Color(p.StatusGreen.Solid())
		}
		ui.Column().Role(ui.RoleRegion).Label("RBAC quorum progress").Style(
			s.Width(s.Fill),
			s.Gap(6),
			s.Padding(8, 0, 0, 0),
			s.BorderWidth(sep, 0, 0, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				kit.TabularText(
					qText,
					kit.MonoMicroAttrs(t, qText),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
			ui.Box().Style(
				s.Width(s.Fill),
				s.Height(4),
				s.Radius(kit.RadiusXS),
				s.Background(kit.Color(p.Surface2)),
				s.Overflow(s.Clip),
			).Children(func() {
				ui.Box().Style(
					s.Width(s.Percent(pct*100)),
					s.Height(4),
					s.Radius(kit.RadiusXS),
					s.Background(barCol),
				)
			})
		})
	}

	if len(gate.Options) > 0 {
		ui.Column().Role(ui.RoleRegion).Label("Factory gate choices").Style(
			s.Width(s.Fill),
			s.Gap(6),
			s.Padding(8, 0, 0, 0),
			s.BorderWidth(sep, 0, 0, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyApprovalsGateChoices))
			ui.Dynamic(func() {
				selected := state.SelectedGateChoice(item)
				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
					for _, opt := range gate.Options {
						o := opt
						optVal := cmp.Or(o.Value, o.Key, o.Label)
						active := optVal == selected
						bg := kit.Color(p.Surface2)
						border := kit.Color(p.Outline)
						fg := kit.Color(p.TextMain)
						if active {
							bg = kit.Color(p.UIChatSurfaceHover())
							border = kit.Color(p.UIAccentFill())
						}
						btnLabel := o.Label
						if o.Key != "" {
							btnLabel = "[" + o.Key + "] " + o.Label
						}
						ui.Row().
							Focusable().
							Role(ui.RoleButton).
							Label("Select gate choice "+btnLabel).
							OnClick(func() {
								state.SelectGateChoice(item.RequestID, optVal)
							}).
							Style(
								s.Align(s.Center),
								s.Gap(6),
								s.MinHeight(kit.ControlHeightCompact),
								s.Padding(4, 10),
								s.Radius(kit.RadiusSM),
								s.Background(bg),
								s.BorderWidth(sep),
								s.BorderColor(border),
								s.Cursor(s.CursorPointer),
								kit.FocusRingShadow(t),
							).
							Children(func() {
								if o.Key != "" {
									keyText := "[" + o.Key + "]"
									ui.Box().Style(
										s.Padding(1, 5),
										s.Radius(kit.RadiusXS),
										s.Background(kit.Color(p.Raw.Background)),
										s.BorderWidth(sep),
										s.BorderColor(kit.Color(p.Outline)),
									).Children(func() {
										kit.TabularText(
											keyText,
											kit.MonoMicroAttrs(t, keyText),
											s.TextColor(fg),
										)
									})
								}
								ui.Text(o.Label).Style(
									kit.ApplyUIFont(t.UIFont),
									s.FontSize(kit.CompactFontSize(t.UIFont)),
									s.FontWeight(s.Medium),
									s.TextColor(fg),
									s.NoWrap(true),
								)
							})
					}
				})
			})
		})
	}
}

func renderFactoryBudgetOverride(t kit.Tokens, gate *FactoryGateDetails) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	type kv struct {
		key   string
		value string
	}
	var entries []kv
	if gate.QuotaScopeType != "" || gate.QuotaScopeID != "" {
		scopeVal := strings.TrimSpace(gate.QuotaScopeType)
		if gate.QuotaScopeID != "" {
			if scopeVal != "" {
				scopeVal += " · " + gate.QuotaScopeID
			} else {
				scopeVal = gate.QuotaScopeID
			}
		}
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsQuotaScope), value: scopeVal})
	}
	metricLabel := localizedQuotaMetric(t, gate.QuotaMetric)
	entries = append(entries, kv{key: t.T(i18n.KeyApprovalsQuotaMetric), value: metricLabel})
	usageVal := FormatCountWithCommas(gate.QuotaObserved) + " / " + FormatCountWithCommas(gate.QuotaLimit)
	entries = append(entries, kv{key: t.T(i18n.KeyApprovalsQuotaUsage), value: usageVal})
	if gate.IncreaseWeightedTokens > 0 || gate.IncreaseTurns > 0 {
		var parts []string
		if gate.IncreaseWeightedTokens > 0 {
			parts = append(parts, t.Tf(i18n.KeyApprovalsDeltaTokens, FormatCountWithCommas(gate.IncreaseWeightedTokens)))
		}
		if gate.IncreaseTurns > 0 {
			parts = append(parts, t.Tf(i18n.KeyApprovalsDeltaTurns, FormatCountWithCommas(gate.IncreaseTurns)))
		}
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsQuotaOverrideDelta), value: strings.Join(parts, " · ")})
	}

	ui.Column().Role(ui.RoleRegion).Label("Factory quota override details").Style(
		s.Width(s.Fill),
		s.Gap(8),
		s.Padding(8, 0, 0, 0),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(12)).Children(func() {
			for _, e := range entries {
				entry := e
				ui.Column().Style(s.MinWidth(132), s.Grow(1), s.Gap(2)).Children(func() {
					kit.MicroLabel(t, entry.key, s.FontSize(kit.MicroFontMinSize))
					kit.TabularText(
						entry.value,
						kit.MonoMicroAttrs(t, entry.value),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
			}
		})
		usdUsed := MicroCentsToUSD(gate.DisplayUSDUsedMicro)
		usdText := t.Tf(i18n.KeyApprovalsDisplayUSDUsedOnly, usdUsed)
		if gate.DisplayUSDBudgetMicro > 0 {
			usdText = t.Tf(i18n.KeyApprovalsDisplayUSDOnly, usdUsed, MicroCentsToUSD(gate.DisplayUSDBudgetMicro))
		}
		kit.TabularText(
			usdText,
			kit.MonoMicroAttrs(t, usdText),
			s.TextColor(kit.Color(p.TextSub)),
		)
	})
}

func renderFactorySafePublish(t kit.Tokens, gate *FactoryGateDetails) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	type kv struct {
		key   string
		value string
		elide bool
	}
	var entries []kv
	if gate.PublishBranch != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyCommonBranch), value: gate.PublishBranch})
	}
	if prVal := cmp.Or(gate.PublishPRTitle, gate.PublishPRURL); prVal != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsPullRequest), value: prVal})
	}
	if gate.PatchDigest != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsPatchDigest), value: gate.PatchDigest, elide: true})
	}
	if len(entries) == 0 {
		return
	}
	ui.Row().Role(ui.RoleRegion).Label("Safe output publish details").Style(
		s.Width(s.Fill),
		s.Wrap(true),
		s.Gap(12),
		s.Padding(8, 0, 0, 0),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		for _, e := range entries {
			entry := e
			ui.Column().Style(s.MinWidth(132), s.Grow(1), s.Gap(2)).Children(func() {
				kit.MicroLabel(t, entry.key, s.FontSize(kit.MicroFontMinSize))
				if entry.elide {
					ui.Text(entry.value).Style(
						kit.MonoMicroAttrs(t, entry.value),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
						s.Ellipsis("\u2026"),
					)
				} else {
					kit.TabularText(
						entry.value,
						kit.MonoMicroAttrs(t, entry.value),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
					)
				}
			})
		}
	})
}

func renderFactoryToolConfirm(t kit.Tokens, gate *FactoryGateDetails) {
	if gate.TargetSummary == "" {
		return
	}
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	ui.Column().Role(ui.RoleRegion).Label("Factory tool target summary").Style(
		s.Width(s.Fill),
		s.Gap(2),
		s.Padding(8, 0, 0, 0),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		kit.MicroLabel(t, t.T(i18n.KeyApprovalsTargetSummary), s.FontSize(kit.MicroFontMinSize))
		ui.Text(gate.TargetSummary).Style(
			kit.MonoMicroAttrs(t, gate.TargetSummary),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextMain)),
		)
	})
}

func localizedFactoryGateBadge(t kit.Tokens, gate *FactoryGateDetails) string {
	if gate == nil {
		return t.T(i18n.KeyApprovalsFactoryGate)
	}
	switch gate.GateType {
	case FactoryGateHuman:
		return t.T(i18n.KeyApprovalsFactoryHumanGate)
	case FactoryGateBudgetOverride:
		return t.T(i18n.KeyApprovalsFactoryBudgetOverride)
	case FactoryGateSafePublish:
		return t.T(i18n.KeyApprovalsFactorySafePublish)
	case FactoryGateToolConfirm:
		return t.T(i18n.KeyApprovalsFactoryToolConfirm)
	default:
		return t.T(i18n.KeyApprovalsFactoryGate)
	}
}

func factoryGateBadgeTone(gate *FactoryGateDetails) kit.BadgeTone {
	if gate == nil {
		return kit.BadgeNeutral
	}
	switch gate.GateType {
	case FactoryGateHuman:
		return kit.BadgeWarning
	case FactoryGateBudgetOverride:
		return kit.BadgeError
	case FactoryGateSafePublish:
		return kit.BadgeAccent
	default:
		return kit.BadgeNeutral
	}
}

func localizedQuotaMetric(t kit.Tokens, metric string) string {
	if strings.EqualFold(strings.TrimSpace(metric), "turns") {
		return t.T(i18n.KeyApprovalsMetricTurns)
	}
	return t.T(i18n.KeyApprovalsMetricTokens)
}

func renderApprovalMetadataGrid(t kit.Tokens, item RequestItem) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	type kv struct {
		key   string
		value string
		elide bool
	}
	var entries []kv
	if item.Source == SourceFactoryGate && item.FactoryGate != nil && item.FactoryGate.FactoryID != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsFactory), value: item.FactoryGate.FactoryID})
	}
	if item.RunID != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsRun), value: item.RunID})
	}
	if item.StepID != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsStep), value: item.StepID})
	}
	if item.TargetBranch != "" && (item.FactoryGate == nil || item.FactoryGate.GateType != FactoryGateSafePublish) {
		entries = append(entries, kv{key: t.T(i18n.KeyCommonBranch), value: item.TargetBranch})
	}
	if item.WorktreeRoot != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsWorktree), value: kit.ElidePathStart(item.WorktreeRoot, 48), elide: true})
	}
	if len(entries) == 0 {
		return
	}

	ui.Row().Style(
		s.Width(s.Fill),
		s.Wrap(true),
		s.Gap(12),
		s.Padding(8, 0, 0, 0),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		for _, entry := range entries {
			e := entry
			ui.Column().Style(s.MinWidth(116), s.Grow(1), s.Gap(2)).Children(func() {
				kit.MicroLabel(t, e.key, s.FontSize(kit.MicroFontMinSize))
				if e.elide {
					ui.Text(e.value).TruncateStart().Style(
						kit.MonoMicroAttrs(t, e.value),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
				} else {
					kit.TabularText(
						e.value,
						kit.MonoMicroAttrs(t, e.value),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextMain)),
					)
				}
			})
		}
	})
}

func renderInvalidationWarnings(t kit.Tokens, reasons []policy.InvalidationReason) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)

	warnFg := theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface2, theme.MinContrastText)
	ui.Column().
		Role(ui.RoleAlert).
		Label("Grant invalidation warnings").
		Style(
			s.Width(s.Fill),
			s.Gap(gapSm),
			s.Padding(10, 12),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.StatusWarning).Alpha(0.45)),
		).
		Children(func() {
			ui.Text(t.T(i18n.KeyApprovalsPriorApprovalGrantInvalidated)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(warnFg)),
			)
			for _, reason := range reasons {
				ui.Text(localizedInvalidationWarning(t, reason)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextMain)),
				)
			}
		})
}

func renderCommandPreview(t kit.Tokens, cmdText string) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)

	ui.Column().
		Role(ui.RoleRegion).
		Label("Command preview").
		Style(s.Width(s.Fill), s.Gap(gapSm)).
		Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyApprovalsCommandPreview))
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(10, 12),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(cmdText).Style(
					kit.ApplyTerminalFont(t.TerminalFont),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})
		})
}

func renderDiffPreview(t kit.Tokens, diffText string) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)

	lines := strings.Split(strings.ReplaceAll(diffText, "\r\n", "\n"), "\n")

	ui.Column().
		Role(ui.RoleRegion).
		Label("Diff preview").
		Style(s.Width(s.Fill), s.Gap(gapSm)).
		Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyApprovalsDiffPreview))
			ui.Column().Style(
				s.Width(s.Fill),
				s.MaxHeight(220),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
				s.Overflow(s.Scroll),
			).Children(func() {
				for _, line := range lines {
					bg, fg := diffLineColors(p, line)
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(2, 10),
						s.Background(kit.Color(bg)),
					).Children(func() {
						ui.Text(line).Style(
							kit.ApplyTerminalFont(t.TerminalFont),
							s.TextColor(kit.Color(fg)),
							s.NoWrap(true),
						)
					})
				}
			})
		})
}

func diffLineColors(p theme.DerivedPalette, line string) (bg, fg theme.RGBA) {
	switch {
	case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
		bg = p.Diff.AddedLine
		return bg, theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Green, bg, theme.MinContrastText)
	case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
		bg = p.Diff.RemovedLine
		return bg, theme.ForegroundColorWithMinimumContrast(p.Raw.ANSI.Normal.Red, bg, theme.MinContrastText)
	case strings.HasPrefix(line, "@@"):
		bg = p.Surface1
		return bg, theme.ForegroundColorWithMinimumContrast(p.UIAccentFill(), bg, theme.MinContrastText)
	default:
		return p.Raw.Background, p.TextSub
	}
}

func renderActiveGrantsSection(
	t kit.Tokens,
	grants []GrantItem,
	revokeLabel string,
	onRevoke func(string),
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)

	ui.Column().
		Role(ui.RoleRegion).
		Label("Active approval grants").
		Style(
			s.Width(s.Fill),
			s.Gap(gapSm),
			s.NoShrink(true),
		).
		Children(func() {
			ui.Text(t.T(i18n.KeyApprovalsActiveApprovalGrants)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextSub)),
			)
			for _, grant := range grants {
				g := grant
				usesText := t.Tf(i18n.KeyApprovalsUsesD, g.UsedCount)
				ui.Row().
					Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(gapMd),
						s.Padding(7, 10),
						s.Radius(kit.RadiusSM),
						s.Background(kit.Color(p.Surface1)),
						s.BorderWidth(float32(r.PanelSeparatorWidth)),
						s.BorderColor(kit.Color(p.Outline)),
					).
					Children(func() {
						ui.Row().Style(
							s.Align(s.Center),
							s.Gap(gapSm),
							s.Grow(1),
							s.MinWidth(0),
						).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   string(g.GrantedLevel),
								Tone:   RiskBadgeTone(g.GrantedLevel),
							})
							ui.Text(g.GrantID+" · "+g.ApprovedBy).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							if g.SingleUse {
								kit.Badge(kit.BadgeProps{
									Tokens: t,
									Text:   t.T(i18n.KeyApprovalsSingleUse),
									Tone:   kit.BadgeMuted,
								})
							}
							kit.TabularText(
								usesText,
								kit.MonoMicroAttrs(t, usesText),
								s.TextColor(kit.Color(p.TextSub)),
							)
						})
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    revokeLabel,
							Label:   revokeLabel + " " + g.GrantID,
							Variant: kit.ButtonDanger,
							OnClick: func() {
								if onRevoke != nil {
									onRevoke(g.GrantID)
								}
							},
						})
					})
			}
		})
}

func renderPermissionRulesSection(
	t kit.Tokens,
	rules []PermissionRuleItem,
	onRevokeRule func(string),
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)
	revokeText := t.T(i18n.KeyShellApprovalScopeRevoke)

	ui.Column().
		Role(ui.RoleRegion).
		Label("Saved permission rules").
		Style(
			s.Width(s.Fill),
			s.Gap(gapSm),
			s.NoShrink(true),
		).
		Children(func() {
			ui.Text(t.T(i18n.KeyShellApprovalScopeProject)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextSub)),
			)
			for _, rule := range rules {
				rl := rule
				scopeText := t.T(i18n.KeyShellApprovalScopeProject)
				if strings.EqualFold(strings.TrimSpace(rl.Scope), "session") {
					scopeText = t.T(i18n.KeyShellApprovalScopeSession)
				}
				labelText := rl.ToolName
				if pat := strings.TrimSpace(rl.ActionPattern); pat != "" {
					labelText = labelText + " · " + pat
				}
				ui.Row().
					Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(gapMd),
						s.Padding(7, 10),
						s.Radius(kit.RadiusSM),
						s.Background(kit.Color(p.Surface1)),
						s.BorderWidth(float32(r.PanelSeparatorWidth)),
						s.BorderColor(kit.Color(p.Outline)),
					).
					Children(func() {
						ui.Row().Style(
							s.Align(s.Center),
							s.Gap(gapSm),
							s.Grow(1),
							s.MinWidth(0),
						).Children(func() {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   scopeText,
								Tone:   kit.BadgeAccent,
							})
							ui.Text(labelText).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							if rl.ProjectKey != "" {
								ui.Text(kit.ElidePathStart(rl.ProjectKey, 36)).TruncateStart().Style(
									kit.MonoMicroAttrs(t, rl.ProjectKey),
									s.TextColor(kit.Color(p.TextSub)),
									s.SingleLine(true),
								)
							}
						})
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    revokeText,
							Label:   "Revoke rule " + rl.RuleID,
							Variant: kit.ButtonDanger,
							OnClick: func() {
								if onRevokeRule != nil {
									onRevokeRule(rl.RuleID)
								}
							},
						})
					})
			}
		})
}

func localizedRiskBadge(t kit.Tokens, level policy.Level) string {
	switch level {
	case policy.LevelL3:
		return t.T(i18n.KeyApprovalsRiskL3)
	case policy.LevelL2:
		return t.T(i18n.KeyApprovalsRiskL2)
	case policy.LevelL1:
		return t.T(i18n.KeyApprovalsRiskL1)
	case policy.LevelL0:
		return t.T(i18n.KeyApprovalsRiskL0)
	default:
		return t.T(i18n.KeyApprovalsRiskUnknown)
	}
}

func localizedInvalidationWarning(t kit.Tokens, reason policy.InvalidationReason) string {
	switch reason {
	case policy.InvalidatePlanEscalation:
		return t.T(i18n.KeyApprovalsInvalidPlanEscalated)
	case policy.InvalidatePathEscapesWorktree:
		return t.T(i18n.KeyApprovalsInvalidPathEscape)
	case policy.InvalidateBudgetExceeded:
		return t.T(i18n.KeyApprovalsInvalidBudget)
	case policy.InvalidateGrantRevoked:
		return t.T(i18n.KeyApprovalsInvalidRevoked)
	case policy.InvalidateGrantExpired:
		return t.T(i18n.KeyApprovalsInvalidExpired)
	case policy.InvalidateGrantRunMismatch:
		return t.T(i18n.KeyApprovalsInvalidRunMismatch)
	case policy.InvalidateGrantActionNotAllowed:
		return t.T(i18n.KeyApprovalsInvalidActionScope)
	case policy.InvalidateGrantSingleUseExhausted:
		return t.T(i18n.KeyApprovalsInvalidSingleUse)
	default:
		return t.Tf(i18n.KeyApprovalsInvalidOther, string(reason))
	}
}

func localizedCostSummary(t kit.Tokens, spent, est float64) string {
	return t.Tf(i18n.KeyApprovalsCostSummary, spent, est)
}
