package bots

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// HomePanelProps configures the right-side Bot Home panel (switching cleanly
// to Work Item detail or Bot Settings drill-in when active).
type HomePanelProps struct {
	Tokens kit.Tokens
	Module *Module
}

// HomePanelView renders the active Bot's Needs you (approvals never folded,
// cap 5 + Show N more, incl. SKILL.md proposals), Work Items + detail view,
// Up Next Look-Around suggestions, and Upcoming automations.
func HomePanelView(props HomePanelProps) ui.Element {
	t := kit.ResolveTokensOrDefault(props.Tokens)
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)
	mod := props.Module
	if mod == nil {
		mod = NewModule(nil)
	}
	unbind := mod.BindContext(ui.Current())
	ui.OnCleanup(unbind)

	root := ui.Column().Role(ui.RoleRegion).Label("Bot home panel").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
		s.Overflow(s.Clip),
	)

	root.Children(func() {
		ui.Dynamic(func() {
			if mod.State.ChiefOfStaffOpen.Get() {
				ChiefOfStaffView(ChiefOfStaffProps{Tokens: t, Module: mod})
				return
			}
			if mod.State.SettingsOpen.Get() {
				SettingsView(SettingsProps{Tokens: t, Module: mod})
				return
			}
			if activeItemID := mod.State.ActiveItemID.Get(); activeItemID != "" {
				for _, it := range mod.State.WorkItems.Get() {
					if it.ID == activeItemID {
						renderWorkItemDetail(t, mod, it)
						return
					}
				}
			}
			renderBotHomeOverview(t, mod, pad)
		})
	})

	return root
}

func renderBotHomeOverview(t kit.Tokens, mod *Module, pad float32) {
	p := t.Palette
	r := t.Ruler
	botID := mod.State.SelectedBotID.Get()
	botName := "Bot Home"
	paused := false
	for _, b := range mod.State.Bots.Get() {
		if b.ID == botID {
			botName = b.Name
			paused = b.Paused
			break
		}
	}

	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(kit.HeaderHeight(r)),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, pad*2),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		icons.Render(icons.Agent, 14)
		ui.Text(botName).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)
		if paused {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "Paused", Tone: kit.BadgeWarning})
		}
		ui.Spacer()
		actionChip(t, "Settings", "Open bot settings", false, false, func() {
			mod.State.SettingsPage.Set("root")
			mod.State.SettingsOpen.Set(true)
		})
	})

	scroll := ui.Column().Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.MinHeight(0),
		s.Padding(pad*1.5),
		s.Gap(pad*1.5),
		s.Overflow(s.Scroll),
	)
	scroll.Children(func() {
		renderNeedsYouSection(t, mod, botID)
		renderWorkItemsSection(t, mod, botID)
		renderUpNextSection(t, mod, botID)
		renderUpcomingSection(t, mod, botID)
	})
}

func renderNeedsYouSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	r := t.Ruler
	allRows := filterNeedsForBot(mod.State.NeedsYou.Get(), botID)
	expanded := mod.State.NeedsExpanded.Get()
	fold := ComputeNeedsYouFold(allRows, expanded, "", false)

	ui.Column().Role(ui.RoleGroup).Label("Needs you section").Style(
		s.Width(s.Fill),
		s.Gap(6),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Text("Needs you").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if len(fold.Ordered) > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   fmt.Sprintf("%d", len(fold.Ordered)),
					Tone:   kit.BadgeWarning,
				})
			}
		})

		if len(fold.Visible) == 0 {
			ui.Text("Nothing waiting on you.").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}

		for _, row := range fold.Visible {
			renderNeedCard(t, mod, row)
		}

		if fold.Folds {
			btnText := fmt.Sprintf("Show %d more", fold.Hidden)
			if expanded {
				btnText = "Show less"
			}
			btn := ui.Row().Role(ui.RoleButton).Label(btnText).Focusable().Style(
				s.Padding(4, 8),
				s.Radius(float32(r.ControlRadius)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2))),
			)
			btn.OnClick(func() {
				mod.State.NeedsExpanded.Set(!mod.State.NeedsExpanded.Peek())
			})
			btn.Children(func() {
				ui.Text(btnText).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.Raw.Accent.Solid())),
				)
			})
		}
	})
}

func renderNeedCard(t kit.Tokens, mod *Module, row NeedRow) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)
	border := p.Outline
	if row.Approval {
		border = p.StatusWarning
	}

	ui.Column().Role(ui.RoleGroup).Label("Need "+row.Key).Style(
		s.Width(s.Fill),
		s.Padding(pad),
		s.Gap(6),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(border)),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			switch row.Kind {
			case NeedApproval:
				kit.Badge(kit.BadgeProps{Tokens: t, Text: "Approval", Tone: kit.BadgeWarning})
			case NeedSkillProposal:
				kit.Badge(kit.BadgeProps{Tokens: t, Text: "Skill proposal", Tone: kit.BadgeAccent})
			case NeedQuestion:
				kit.Badge(kit.BadgeProps{Tokens: t, Text: "Question", Tone: kit.BadgeNeutral})
			default:
				kit.Badge(kit.BadgeProps{Tokens: t, Text: "Item", Tone: kit.BadgeMuted})
			}
			ui.Text(row.Title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
			)
		})

		if strings.TrimSpace(row.Detail) != "" {
			ui.Text(row.Detail).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}

		if row.CommandChip != "" {
			ui.Text(row.CommandChip).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextMain)),
				s.Padding(4, 6),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface2)),
			)
		}

		if row.Kind == NeedSkillProposal {
			renderSkillProposalDetail(t, mod, row)
			return
		}

		if len(row.QuickOptions) > 0 && row.ItemID != "" {
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
				for _, opt := range row.QuickOptions {
					choice := opt
					actionChip(t, choice.Label, "Quick reply "+choice.Label, choice.Recommended, false, func() {
						if mod.Actions != nil {
							mod.Actions.ReplyWorkItem(row.BotID, row.ItemID, choice.Label)
						}
					})
				}
			})
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			if row.Approval && row.ApprovalID != "" {
				actionChip(t, "Allow once", "Allow "+row.Key, true, false, func() {
					if mod.Actions != nil {
						mod.Actions.ApproveNeed(row.BotID, row.ApprovalID)
					}
				})
				actionChip(t, "Deny", "Deny "+row.Key, false, true, func() {
					if mod.Actions != nil {
						mod.Actions.DenyNeed(row.BotID, row.ApprovalID)
					}
				})
			}
			actionChip(t, "Open", "Open need "+row.Key, false, false, func() {
				if row.ItemID != "" {
					mod.State.ActiveItemID.Set(row.ItemID)
				}
				if mod.Actions != nil {
					mod.Actions.OpenNeed(row)
				}
			})
		})
	})
}

func renderSkillProposalDetail(t kit.Tokens, mod *Module, row NeedRow) {
	p := t.Palette
	r := t.Ruler
	expanded := mod.State.ExpandedProposals.Has(row.ProposalID)

	if row.ProposalEvidence != "" {
		ui.Text("Evidence: "+row.ProposalEvidence).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
	}

	if expanded && row.ProposalDiff != "" {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(6),
			s.Radius(float32(r.ControlRadius)),
			s.Background(kit.Color(p.Surface2)),
		).Children(func() {
			ui.Text(row.ProposalDiff).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
	}

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
		if row.ProposalDiff != "" {
			diffLbl := "Show diff"
			if expanded {
				diffLbl = "Hide diff"
			}
			actionChip(t, diffLbl, "Toggle proposal diff "+row.ProposalID, false, false, func() {
				mod.State.ExpandedProposals.Toggle(row.ProposalID)
			})
		}
		actionChip(t, "Approve", "Approve skill "+row.ProposalID, true, false, func() {
			if mod.Actions != nil {
				mod.Actions.ApproveSkillProposal(row.BotID, row.ProposalID)
			}
		})
		actionChip(t, "Reject", "Reject skill "+row.ProposalID, false, true, func() {
			if mod.Actions != nil {
				mod.Actions.RejectSkillProposal(row.BotID, row.ProposalID)
			}
		})
	})
}

func renderWorkItemsSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	r := t.Ruler
	items := filterItemsForBot(mod.State.WorkItems.Get(), botID)

	groups := []struct {
		status string
		title  string
	}{
		{"in-progress", "In progress"},
		{"waiting", "Waiting"},
		{"planned", "Planned"},
	}

	for _, g := range groups {
		var matched []WorkItemView
		for _, it := range items {
			if strings.EqualFold(it.Status, g.status) {
				matched = append(matched, it)
			}
		}
		if len(matched) == 0 {
			continue
		}
		ui.Column().Role(ui.RoleGroup).Label(g.title+" items").Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			ui.Text(fmt.Sprintf("%s (%d)", g.title, len(matched))).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			for _, it := range matched {
				item := it
				row := ui.Row().Role(ui.RoleButton).Label("Item "+item.Title).Focusable().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(6, 8),
					s.Radius(float32(r.ControlRadius)),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(float32(r.PanelSeparatorWidth)),
					s.BorderColor(kit.Color(p.Outline)),
					s.Cursor(s.CursorPointer),
					s.Hover(s.Background(kit.Color(p.Surface2))),
				)
				row.OnClick(func() {
					mod.State.ActiveItemID.Set(item.ID)
				})
				row.Children(func() {
					if item.Number > 0 {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("#%d", item.Number), Tone: kit.BadgeMuted})
					}
					ui.Text(item.Title).Style(
						kit.ApplyUIFont(t.UIFont),
						s.TextColor(kit.Color(p.TextMain)),
						s.Grow(1),
						s.MinWidth(0),
						s.SingleLine(true),
					)
					if item.SnoozedUntil != "" {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: "Snoozed", Tone: kit.BadgeMuted})
					}
				})
			}
		})
	}
}

func renderWorkItemDetail(t kit.Tokens, mod *Module, item WorkItemView) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)

	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(kit.HeaderHeight(r)),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, pad*2),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		actionChip(t, "Back", "Back to bot home", false, false, func() {
			mod.State.ActiveItemID.Set("")
		})
		ui.Text(fmt.Sprintf("#%d %s", item.Number, item.Title)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.SingleLine(true),
		)
		kit.Badge(kit.BadgeProps{Tokens: t, Text: item.Status, Tone: kit.BadgeAccent})
	})

	ui.Column().Role(ui.RoleGroup).Label("Work item detail").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.Padding(pad*1.5),
		s.Gap(pad),
		s.Overflow(s.Scroll),
	).Children(func() {
		if item.Note != "" {
			ui.Text(item.Note).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}

		if len(item.Links) > 0 {
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
				for _, lk := range item.Links {
					chip := lk
					actionChip(t, chip.Kind+": "+chip.Label, "Open link "+chip.Label, false, false, func() {
						if mod.Actions != nil {
							mod.Actions.OpenLinkChip(item.BotID, chip)
						}
					})
				}
			})
		}

		for _, ask := range item.Asks {
			q := ask
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(pad),
				s.Gap(6),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(q.Question).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
					for _, opt := range q.Options {
						choice := opt
						actionChip(t, choice.Label, "Reply "+choice.Label, choice.Recommended, false, func() {
							if mod.Actions != nil {
								mod.Actions.ReplyWorkItem(item.BotID, item.ID, choice.Label)
							}
						})
					}
				})
			})
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Text("Snooze:").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			for _, dur := range []string{"1h", "1d", "3d"} {
				d := dur
				actionChip(t, d, "Snooze "+d, false, false, func() {
					if mod.Actions != nil {
						mod.Actions.SnoozeWorkItem(item.BotID, item.ID, d)
					}
				})
			}
		})
	})
}

func renderUpNextSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)
	all := filterUpNextForBot(mod.State.UpNext.Get(), botID)

	ui.Column().Role(ui.RoleGroup).Label("Up Next section").Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Text("Up Next").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			ui.Spacer()
			actionChip(t, "Look now", "Trigger look around", false, false, func() {
				if mod.Actions != nil {
					mod.Actions.TriggerLookNow(botID)
				}
			})
		})

		for _, sg := range all {
			sug := sg
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(pad),
				s.Gap(4),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(sug.Title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				if sug.Summary != "" {
					ui.Text(sug.Summary).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				}
				ui.Row().Style(s.Gap(6)).Children(func() {
					actionChip(t, "Start", "Start suggestion "+sug.ID, true, false, func() {
						if mod.Actions != nil {
							mod.Actions.StartUpNext(botID, sug.ID)
						}
					})
					actionChip(t, "Dismiss", "Dismiss suggestion "+sug.ID, false, false, func() {
						if mod.Actions != nil {
							mod.Actions.DismissUpNext(botID, sug.ID)
						}
					})
				})
			})
		}
	})
}

func renderUpcomingSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	r := t.Ruler
	all := filterUpcomingForBot(mod.State.Upcoming.Get(), botID)
	if len(all) == 0 {
		return
	}

	ui.Column().Role(ui.RoleGroup).Label("Upcoming automations").Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Text("Upcoming").Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)
		for _, auto := range all {
			au := auto
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(6),
				s.Padding(6, 8),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(au.Name).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Medium),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
					ui.Text(strings.TrimSpace(au.Schedule+" "+au.NextRunHint)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				})
				if au.Paused {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Paused", Tone: kit.BadgeMuted})
				}
				actionChip(t, "Run now", "Run automation "+au.ID, false, false, func() {
					if mod.Actions != nil {
						mod.Actions.RunAutomationNow(botID, au.ID)
					}
				})
			})
		}
	})
}

func filterNeedsForBot(rows []NeedRow, botID string) []NeedRow {
	if botID == "" {
		return rows
	}
	out := make([]NeedRow, 0, len(rows))
	for _, r := range rows {
		if r.BotID == "" || r.BotID == botID {
			out = append(out, r)
		}
	}
	return out
}

func filterItemsForBot(items []WorkItemView, botID string) []WorkItemView {
	if botID == "" {
		return items
	}
	out := make([]WorkItemView, 0, len(items))
	for _, it := range items {
		if it.BotID == "" || it.BotID == botID {
			out = append(out, it)
		}
	}
	return out
}

func filterUpNextForBot(list []UpNextSuggestion, botID string) []UpNextSuggestion {
	if botID == "" {
		return list
	}
	out := make([]UpNextSuggestion, 0, len(list))
	for _, sg := range list {
		if sg.BotID == "" || sg.BotID == botID {
			out = append(out, sg)
		}
	}
	return out
}

func filterUpcomingForBot(list []UpcomingAutomation, botID string) []UpcomingAutomation {
	if botID == "" {
		return list
	}
	out := make([]UpcomingAutomation, 0, len(list))
	for _, a := range list {
		if a.BotID == "" || a.BotID == botID {
			out = append(out, a)
		}
	}
	return out
}
