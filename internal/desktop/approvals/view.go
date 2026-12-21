package approvals

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type Props struct {
	Tokens kit.Tokens
	State  *State
	// Engine optionally wires Approve/Deny/Revoke actions directly to a
	// stateful policy.Engine before invoking caller callbacks (offline fallback).
	Engine *policy.Engine
	// DaemonClient optionally overrides State.DaemonClient() for live
	// neowarpd-backed approval/prompt resolution and permission rule revocation.
	DaemonClient DaemonCaller
	Operator     string

	Title        string
	ApproveLabel string
	DenyLabel    string
	RevokeLabel  string
	EmptyMessage string

	OnApprove    func(requestID string)
	OnDeny       func(requestID string)
	OnRevoke     func(grantID string)
	OnRevokeRule func(ruleID string)
	OnClose      func()
}

// Panel renders the native MyGo L2/L3 Approval Panel using strictly
// internal/desktop/theme and internal/desktop/kit tokens and primitives.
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

	handleApproveScope := func(item RequestItem, scope string) {
		if dc := resolveDaemon(); dc != nil {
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
		if dc := resolveDaemon(); dc != nil {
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
							t, selected, approveLabel, denyLabel,
							handleApproveScope, handleDeny,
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
							ui.Text(string(it.Action)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontWeight(s.Medium),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							if it.StepID != "" {
								ui.Text(it.StepID).Style(
									kit.MonoMicroAttrs(t, it.StepID),
									s.TextColor(kit.Color(p.TextSub)),
									s.SingleLine(true),
								)
							}
						})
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
	item RequestItem,
	approveLabel, denyLabel string,
	onApprove func(RequestItem, string),
	onDeny func(RequestItem),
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
					ui.Text(string(item.Action)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
				kit.TabularText(
					costText,
					kit.MonoMicroAttrs(t, costText),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				if item.Summary != "" {
					ui.Text(item.Summary).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
					)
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
		})
}

func renderApprovalMetadataGrid(t kit.Tokens, item RequestItem) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	type kv struct {
		key   string
		value string
		elide bool
	}
	entries := []kv{{key: t.T(i18n.KeyApprovalsRun), value: item.RunID}}
	if item.StepID != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsStep), value: item.StepID})
	}
	if item.TargetBranch != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyCommonBranch), value: item.TargetBranch})
	}
	if item.WorktreeRoot != "" {
		entries = append(entries, kv{key: t.T(i18n.KeyApprovalsWorktree), value: kit.ElidePathStart(item.WorktreeRoot, 48), elide: true})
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
