package approvals

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Props configures the native MyGo Approval Panel.
type Props struct {
	Tokens kit.Tokens
	State  *State
	// Engine optionally wires Approve/Deny/Revoke actions directly to a
	// stateful policy.Engine before invoking caller callbacks.
	Engine   *policy.Engine
	Operator string

	// Optional localized labels.
	Title        string
	ApproveLabel string
	DenyLabel    string
	RevokeLabel  string
	EmptyMessage string

	// Callbacks fired when the user clicks Approve, Deny, or Revoke.
	OnApprove func(requestID string)
	OnDeny    func(requestID string)
	OnRevoke  func(grantID string)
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

	title := props.Title
	if title == "" {
		title = "Approvals"
	}
	approveLabel := props.ApproveLabel
	if approveLabel == "" {
		approveLabel = "Approve"
	}
	denyLabel := props.DenyLabel
	if denyLabel == "" {
		denyLabel = "Deny"
	}
	revokeLabel := props.RevokeLabel
	if revokeLabel == "" {
		revokeLabel = "Revoke"
	}
	emptyMsg := props.EmptyMessage
	if emptyMsg == "" {
		emptyMsg = "No pending L2/L3 approvals."
	}
	operator := strings.TrimSpace(props.Operator)
	if operator == "" {
		operator = "operator"
	}

	handleApprove := func(reqID string) {
		if props.Engine != nil {
			grant, err := props.Engine.Approve(reqID, policy.ApproveOptions{
				ApprovedBy: operator,
			})
			if err != nil {
				state.SetNotice("Approve failed: " + err.Error())
			} else {
				state.SetNotice("Approved " + reqID + " (" + grant.GrantID + ")")
				state.SyncFromEngine(props.Engine)
			}
		}
		if props.OnApprove != nil {
			props.OnApprove(reqID)
		}
	}

	handleDeny := func(reqID string) {
		if props.Engine != nil {
			if err := props.Engine.Deny(reqID, operator, "denied in approval panel"); err != nil {
				state.SetNotice("Deny failed: " + err.Error())
			} else {
				state.SetNotice("Denied " + reqID)
				state.SyncFromEngine(props.Engine)
			}
		}
		if props.OnDeny != nil {
			props.OnDeny(reqID)
		}
	}

	handleRevoke := func(grantID string) {
		if props.Engine != nil {
			if err := props.Engine.RevokeGrant(grantID, operator, "revoked in approval panel"); err != nil {
				state.SetNotice("Revoke failed: " + err.Error())
			} else {
				state.SetNotice("Revoked " + grantID)
				state.SyncFromEngine(props.Engine)
			}
		}
		if props.OnRevoke != nil {
			props.OnRevoke(grantID)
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
		// Fixed 34px panel header from internal/desktop/kit.
		kit.PanelHeader(kit.PanelHeaderProps{
			Tokens: t,
			Title:  title,
			Label:  "Approval panel header",
			Actions: func() {
				ui.Dynamic(func() {
					items := state.Pending.Get()
					grants := state.ActiveGrants.Get()
					pendingTone := kit.BadgeMuted
					if len(items) > 0 {
						pendingTone = kit.BadgeWarning
						for _, it := range items {
							if it.Level == policy.LevelL3 {
								pendingTone = kit.BadgeError
								break
							}
						}
					}
					kit.Badge(kit.BadgeProps{
						Tokens:  t,
						Text:    fmt.Sprintf("%d pending", len(items)),
						Tone:    pendingTone,
						Tabular: true,
						Label:   "Pending approvals count",
					})
					grantTone := kit.BadgeMuted
					if len(grants) > 0 {
						grantTone = kit.BadgeSuccess
					}
					kit.Badge(kit.BadgeProps{
						Tokens:  t,
						Text:    fmt.Sprintf("%d grants", len(grants)),
						Tone:    grantTone,
						Tabular: true,
						Label:   "Active grants count",
					})
				})
			},
		})

		// Transient notice banner when present.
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
				).
				Children(func() {
					ui.Text(state.LastNotice.Get).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(compactFont(t)),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				})
		})

		// Scrollable body: pending queue + detail preview + active grants.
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
					if len(items) == 0 {
						renderEmptyState(t, emptyMsg)
					} else {
						selected, _ := state.SelectedRequest()
						renderPendingQueue(t, items, selected.RequestID, func(id string) {
							state.SelectRequest(id)
						})
						renderSelectedDetail(
							t, selected, approveLabel, denyLabel,
							handleApprove, handleDeny,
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
			})
	})

	return root
}

func renderEmptyState(t kit.Tokens, msg string) {
	r := t.Ruler
	p := t.Palette
	gapMd := float32(r.PanelRadius)
	ui.Row().
		Role(ui.RoleStatus).
		Label("No pending approvals").
		Style(
			s.Width(s.Fill),
			s.Padding(gapMd),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
		).
		Children(func() {
			ui.Text(msg).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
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
				bg := p.Surface1
				border := p.Outline
				if isSelected {
					bg = p.Surface2
					border = p.Raw.Accent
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
						s.Padding(gapSm, gapMd),
						s.Radius(float32(r.ControlRadius)),
						s.Background(kit.Color(bg)),
						s.BorderWidth(float32(r.PanelSeparatorWidth)),
						s.BorderColor(kit.Color(border)),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.Surface3))),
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
								Text:   RiskBadgeText(it.Level),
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
									kit.ApplyUIFont(t.UIFont),
									s.FontSize(compactFont(t)),
									s.TextColor(kit.Color(p.TextSub)),
									s.SingleLine(true),
								)
							}
						})
						if len(it.InvalidationReasons) > 0 {
							kit.Badge(kit.BadgeProps{
								Tokens: t,
								Text:   "Re-approval",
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
	onApprove, onDeny func(string),
) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)

	ui.Column().
		Role(ui.RoleRegion).
		Label("Approval request details").
		Style(
			s.Width(s.Fill),
			s.Gap(gapMd),
			s.Padding(gapMd),
			s.Radius(float32(r.PanelRadius)),
			s.Background(kit.Color(p.Surface1)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.Outline)),
			s.NoShrink(true),
		).
		Children(func() {
			// Detail header: risk badge + action + tabular cost summary.
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.SpaceBetween),
				s.Gap(gapMd),
			).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(gapSm)).Children(func() {
					kit.Badge(kit.BadgeProps{
						Tokens: t,
						Text:   RiskBadgeText(item.Level),
						Tone:   RiskBadgeTone(item.Level),
					})
					ui.Text(string(item.Action)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
				})
				kit.TabularText(
					FormatCostSummary(item.CumulativeCostUSD, item.EstimatedCostUSD),
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(compactFont(t)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})

			// Metadata: run, worktree path (start-elided), target branch, summary.
			ui.Column().Style(s.Width(s.Fill), s.Gap(gapSm)).Children(func() {
				if item.Summary != "" {
					ui.Text(item.Summary).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
					)
				}
				meta := "Run: " + item.RunID
				if item.WorktreeRoot != "" {
					meta += "  ·  Worktree: " + kit.ElidePathStart(item.WorktreeRoot, 48)
				}
				if item.TargetBranch != "" {
					meta += "  ·  Branch: " + item.TargetBranch
				}
				ui.Text(meta).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(compactFont(t)),
					s.TextColor(kit.Color(p.TextSub)),
				)
				if item.Level == policy.LevelL3 {
					ui.Text("L3 actions require explicit single-use human approval.").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(compactFont(t)),
						s.TextColor(kit.Color(p.StatusError)),
					)
				}
			})

			// Grant-invalidation warnings banner.
			if len(item.InvalidationReasons) > 0 {
				renderInvalidationWarnings(t, item.InvalidationReasons)
			}

			// Command preview.
			if strings.TrimSpace(item.CommandPreview) != "" {
				renderCommandPreview(t, item.CommandPreview)
			}

			// Diff preview with semantic Codex CLI diff palette tokens.
			if strings.TrimSpace(item.DiffPreview) != "" {
				renderDiffPreview(t, item.DiffPreview)
			}

			// Approve / Deny action buttons.
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Justify(s.End),
				s.Gap(gapMd),
			).Children(func() {
				renderButton(t, denyLabel, buttonDanger, func() {
					if onDeny != nil {
						onDeny(item.RequestID)
					}
				})
				renderButton(t, approveLabel, buttonPrimary, func() {
					if onApprove != nil {
						onApprove(item.RequestID)
					}
				})
			})
		})
}

func renderInvalidationWarnings(t kit.Tokens, reasons []policy.InvalidationReason) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)

	ui.Column().
		Role(ui.RoleAlert).
		Label("Grant invalidation warnings").
		Style(
			s.Width(s.Fill),
			s.Gap(gapSm),
			s.Padding(gapMd),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(p.StatusWarning)),
		).
		Children(func() {
			ui.Text("Prior Approval Grant Invalidated").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.StatusWarning)),
			)
			for _, reason := range reasons {
				ui.Text(FormatInvalidationWarning(reason)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(compactFont(t)),
					s.TextColor(kit.Color(p.TextMain)),
				)
			}
		})
}

func renderCommandPreview(t kit.Tokens, cmdText string) {
	r := t.Ruler
	p := t.Palette
	gapSm := float32(r.ControlRadius)
	gapMd := float32(r.PanelRadius)

	ui.Column().
		Role(ui.RoleRegion).
		Label("Command preview").
		Style(s.Width(s.Fill), s.Gap(gapSm)).
		Children(func() {
			ui.Text("Command Preview").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextSub)),
			)
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(gapMd),
				s.Radius(float32(r.ControlRadius)),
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
			ui.Text("Diff Preview").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextSub)),
			)
			ui.Column().Style(
				s.Width(s.Fill),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Raw.Background)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
				s.Overflow(s.Clip),
			).Children(func() {
				for _, line := range lines {
					bg, fg := diffLineColors(p, line)
					ui.Row().Style(
						s.Width(s.Fill),
						s.Padding(1, gapSm),
						s.Background(kit.Color(bg)),
					).Children(func() {
						ui.Text(line).Style(
							kit.ApplyTerminalFont(t.TerminalFont),
							s.TextColor(kit.Color(fg)),
						)
					})
				}
			})
		})
}

func diffLineColors(p theme.DerivedPalette, line string) (bg, fg theme.RGBA) {
	switch {
	case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
		return p.Diff.AddedLine, p.Raw.ANSI.Normal.Green
	case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
		return p.Diff.RemovedLine, p.Raw.ANSI.Normal.Red
	case strings.HasPrefix(line, "@@"):
		return p.AccentOverlay, p.Raw.Accent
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
			ui.Text("Active Approval Grants").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextSub)),
			)
			for _, grant := range grants {
				g := grant
				ui.Row().
					Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(s.SpaceBetween),
						s.Gap(gapMd),
						s.Padding(gapSm, gapMd),
						s.Radius(float32(r.ControlRadius)),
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
								s.FontSize(compactFont(t)),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							if g.SingleUse {
								kit.Badge(kit.BadgeProps{
									Tokens: t,
									Text:   "Single-use",
									Tone:   kit.BadgeMuted,
								})
							}
							kit.TabularText(
								fmt.Sprintf("uses:%d", g.UsedCount),
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(compactFont(t)),
								s.TextColor(kit.Color(p.TextHint)),
							)
						})
						renderButtonWithAria(
							t, revokeLabel, revokeLabel+" "+g.GrantID, buttonDanger,
							func() {
								if onRevoke != nil {
									onRevoke(g.GrantID)
								}
							},
						)
					})
			}
		})
}

type buttonVariant uint8

const (
	buttonPrimary buttonVariant = iota
	buttonDanger
)

func renderButton(t kit.Tokens, text string, variant buttonVariant, onClick func()) {
	renderButtonWithAria(t, text, text, variant, onClick)
}

func renderButtonWithAria(
	t kit.Tokens, text, ariaLabel string, variant buttonVariant, onClick func(),
) {
	r := t.Ruler
	p := t.Palette
	gapMd := float32(r.PanelRadius)

	bg := p.Raw.Accent
	hoverBg := p.AccentHover
	fg := p.AccentText
	border := p.Raw.Accent
	if variant == buttonDanger {
		bg = p.Surface2
		hoverBg = p.Surface3
		fg = p.StatusError
		border = p.StatusError
	}

	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(ariaLabel).
		Style(
			s.Height(float32(r.IconButtonSize)),
			s.Align(s.Center),
			s.Padding(0, gapMd),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(bg)),
			s.BorderWidth(float32(r.PanelSeparatorWidth)),
			s.BorderColor(kit.Color(border)),
			s.TextColor(kit.Color(fg)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(hoverBg))),
			s.NoShrink(true),
		).
		OnClick(onClick).
		Children(func() {
			ui.Text(text).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(compactFont(t)),
				s.FontWeight(s.Medium),
				s.NoWrap(true),
			)
		})
}

func compactFont(t kit.Tokens) float32 {
	sz := kit.NormalizeUIFont(t.UIFont).Size - 1
	if sz < kit.UIFontMinSize {
		return kit.UIFontMinSize
	}
	return sz
}
