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
	Tokens  kit.Tokens
	Module  *Module
	OnClose func()
}

// HomePanelView renders the active Bot's Needs you (approvals never folded,
// cap 5 + Show N more, incl. SKILL.md proposals), Work Items + detail view,
// Up Next Look-Around suggestions, and Upcoming automations.
func HomePanelView(props HomePanelProps) ui.Element {
	t, mod := bindView(props.Tokens, props.Module)
	p := t.Palette
	pad := float32(t.Ruler.PanelRadius)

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
				ChiefOfStaffView(ChiefOfStaffProps{Tokens: t, Module: mod, OnClose: props.OnClose})
				return
			}
			if mod.State.SettingsOpen.Get() {
				SettingsView(SettingsProps{Tokens: t, Module: mod, OnClose: props.OnClose})
				return
			}
			if activeItemID := mod.State.ActiveItemID.Get(); activeItemID != "" {
				items := filterForBot(
					mod.State.WorkItems.Get(),
					mod.State.SelectedBotID.Get(),
					func(it WorkItemView) string { return it.BotID },
				)
				for _, it := range items {
					if it.ID == activeItemID {
						renderWorkItemDetail(t, mod, it)
						return
					}
				}
			}
			renderBotHomeOverview(t, mod, pad, props.OnClose)
		})
	})

	return root
}

func renderPanelCloseButton(t kit.Tokens, onClose func()) {
	if onClose == nil {
		return
	}
	p := t.Palette
	btn := ui.Row().Role(ui.RoleButton).Label("Close panel").Tooltip("Close panel").Focusable().Style(
		s.Size(26),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(float32(t.Ruler.ControlRadius)),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.TextColor(kit.Color(p.TextSub)),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.06)), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRingShadow(t),
		s.NoShrink(true),
	)
	btn.OnClick(onClose)
	btn.Children(func() {
		icons.Render(icons.Close, 13)
	})
}

func renderBotNoticeBanner(t kit.Tokens, mod *Module) {
	p := t.Palette
	ui.Dynamic(func() {
		msg := strings.TrimSpace(mod.State.Notice.Get())
		if msg == "" {
			return
		}
		ui.Row().Role(ui.RoleStatus).Label("Bot status notice").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(8, 12),
			s.Radius(7),
			s.Background(kit.Color(p.TextMain).Alpha(0.05)),
			s.BorderWidth(0),
		).Children(func() {
			ui.Box().Style(
				s.Size(6),
				s.Radius(3),
				s.Background(kit.AccentFill(p)),
				s.NoShrink(true),
			)
			ui.Text(msg).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
			)
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    "Dismiss",
				Label:   "Dismiss bot notice",
				Variant: kit.ButtonGhost,
				Compact: true,
				OnClick: func() { mod.State.Notice.Set("") },
			})
		})
	})
}

func botsPanelHeader(t kit.Tokens, children func()) {
	p := t.Palette
	r := t.Ruler
	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(kit.HeaderHeight(r)),
		s.NoShrink(true),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(0, 12),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, float32(r.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(children)
}

func botsCardAttrs(t kit.Tokens, extra ...s.Attr) []s.Attr {
	p := t.Palette
	r := t.Ruler
	attrs := make([]s.Attr, 0, 5+len(extra))
	attrs = append(attrs,
		s.Width(s.Fill),
		s.Radius(8),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	)
	return append(attrs, extra...)
}

func botsInputAttrs(t kit.Tokens, font s.Attr, bg s.Color, padY float32) []s.Attr {
	return kit.InputAttrs(t, font, s.Background(bg), s.Padding(padY, 8))
}

func renderBotHomeOverview(t kit.Tokens, mod *Module, pad float32, onClose func()) {
	p := t.Palette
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

	botsPanelHeader(t, func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Agent, 14)
		})
		ui.Text(botName).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)
		if paused {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "Paused", Tone: kit.BadgeWarning})
		}
		ui.Spacer()
		kit.Button(kit.ButtonProps{
			Tokens:   t,
			Text:     "Settings",
			Label:    "Open bot settings",
			Icon:     icons.Settings,
			IconSize: 12,
			Variant:  kit.ButtonGhost,
			Compact:  true,
			OnClick: func() {
				mod.State.SettingsPage.Set("root")
				mod.State.SettingsOpen.Set(true)
			},
		})
		renderPanelCloseButton(t, onClose)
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
		renderBotNoticeBanner(t, mod)
		renderNeedsYouSection(t, mod, botID)
		renderWorkItemsSection(t, mod, botID)
		renderUpNextSection(t, mod, botID)
		renderUpcomingSection(t, mod, botID)
	})
}

func renderNeedsYouSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	r := t.Ruler
	allRows := filterForBot(mod.State.NeedsYou.Get(), botID, func(r NeedRow) string { return r.BotID })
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
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(2, 0)).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Check, 13)
				})
				ui.Text("Nothing waiting on you.").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			})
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
				kit.FocusRing(t),
			)
			btn.OnClick(func() {
				mod.State.NeedsExpanded.Set(!mod.State.NeedsExpanded.Peek())
			})
			btn.Children(func() {
				ui.Text(btnText).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.AccentFill(p)),
				)
			})
		}
	})
}

func renderNeedCard(t kit.Tokens, mod *Module, row NeedRow) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)
	cardAttrs := []s.Attr{s.Padding(pad), s.Gap(6)}
	if row.Approval {
		cardAttrs = append(cardAttrs, s.BorderColor(kit.Color(p.StatusWarning)))
	}

	ui.Column().Role(ui.RoleGroup).Label("Need " + row.Key).Style(botsCardAttrs(t, cardAttrs...)...).Children(func() {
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
					actionChip(t, choice.Label, "Quick reply "+choice.Label, chipTone(choice.Recommended), func() {
						mod.actions().ReplyWorkItem(row.BotID, row.ItemID, choice.Label)
					})
				}
			})
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			if row.Approval && row.ApprovalID != "" {
				actionChip(t, "Allow once", "Allow "+row.Key, chipPrimary, func() {
					mod.actions().ApproveNeed(row.BotID, row.ApprovalID)
				})
				actionChip(t, "Deny", "Deny "+row.Key, chipDanger, func() {
					mod.actions().DenyNeed(row.BotID, row.ApprovalID)
				})
			}
			actionChip(t, "Open", "Open need "+row.Key, chipNeutral, func() {
				if row.ItemID != "" {
					mod.State.ActiveItemID.Set(row.ItemID)
				}
				mod.actions().OpenNeed(row)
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
			actionChip(t, diffLbl, "Toggle proposal diff "+row.ProposalID, chipNeutral, func() {
				mod.State.ExpandedProposals.Toggle(row.ProposalID)
			})
		}
		actionChip(t, "Approve", "Approve skill "+row.ProposalID, chipPrimary, func() {
			mod.actions().ApproveSkillProposal(row.BotID, row.ProposalID)
		})
		actionChip(t, "Reject", "Reject skill "+row.ProposalID, chipDanger, func() {
			mod.actions().RejectSkillProposal(row.BotID, row.ProposalID)
		})
	})
}

func renderWorkItemsSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	items := filterForBot(mod.State.WorkItems.Get(), botID, func(it WorkItemView) string { return it.BotID })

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
				row := ui.Row().Role(ui.RoleButton).Label("Item " + item.Title).Focusable().Style(
					botsCardAttrs(
						t,
						s.Align(s.Center),
						s.Gap(6),
						s.Padding(8, 10),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.Surface2))),
						kit.FocusRing(t),
					)...,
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

	botsPanelHeader(t, func() {
		actionChip(t, "Back", "Back to bot home", chipNeutral, func() {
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
					actionChip(t, chip.Kind+": "+chip.Label, "Open link "+chip.Label, chipNeutral, func() {
						mod.actions().OpenLinkChip(item.BotID, chip)
					})
				}
			})
		}

		for _, ask := range item.Asks {
			q := ask
			ui.Column().Style(botsCardAttrs(t, s.Padding(pad), s.Gap(6))...).Children(func() {
				ui.Text(q.Question).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
					for _, opt := range q.Options {
						choice := opt
						actionChip(t, choice.Label, "Reply "+choice.Label, chipTone(choice.Recommended), func() {
							mod.actions().ReplyWorkItem(item.BotID, item.ID, choice.Label)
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
				actionChip(t, d, "Snooze "+d, chipNeutral, func() {
					mod.actions().SnoozeWorkItem(item.BotID, item.ID, d)
				})
			}
		})
	})
}

func renderUpNextSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	r := t.Ruler
	pad := float32(r.PanelRadius)
	all := filterForBot(mod.State.UpNext.Get(), botID, func(sg UpNextSuggestion) string { return sg.BotID })

	ui.Column().Role(ui.RoleGroup).Label("Up Next section").Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			ui.Text("Up Next").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			ui.Spacer()
			actionChip(t, "Look now", "Trigger look around", chipNeutral, func() {
				mod.State.Notice.Set("Running look-around scan...")
				mod.actions().TriggerLookNow(botID)
			})
		})

		if len(all) == 0 {
			ui.Text("No suggestions yet. Click Look now to scan.").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.Padding(2, 0),
			)
			return
		}

		for _, sg := range all {
			sug := sg
			ui.Column().Style(botsCardAttrs(t, s.Padding(pad), s.Gap(4))...).Children(func() {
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
					actionChip(t, "Start", "Start suggestion "+sug.ID, chipPrimary, func() {
						mod.actions().StartUpNext(botID, sug.ID)
					})
					actionChip(t, "Dismiss", "Dismiss suggestion "+sug.ID, chipNeutral, func() {
						mod.actions().DismissUpNext(botID, sug.ID)
					})
				})
			})
		}
	})
}

func renderUpcomingSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	all := filterForBot(mod.State.Upcoming.Get(), botID, func(a UpcomingAutomation) string { return a.BotID })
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
			ui.Row().Style(botsCardAttrs(t, s.Align(s.Center), s.Gap(6), s.Padding(6, 8))...).Children(func() {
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
				actionChip(t, "Run now", "Run automation "+au.ID, chipNeutral, func() {
					mod.actions().RunAutomationNow(botID, au.ID)
				})
			})
		}
	})
}

func filterForBot[T any](items []T, botID string, itemBotID func(T) string) []T {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil
	}
	out := make([]T, 0, len(items))
	for _, it := range items {
		if id := itemBotID(it); id == "" || id == botID {
			out = append(out, it)
		}
	}
	return out
}
