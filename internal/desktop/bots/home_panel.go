package bots

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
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

	root := ui.Column().Role(ui.RoleRegion).Label("Bot home panel").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
		s.Overflow(s.Clip),
	)

	type homeRouteKey struct {
		mode   string
		itemID string
	}
	routeKey := ui.NewMemo(func() homeRouteKey {
		if mod.State.ChiefOfStaffOpen.Get() {
			return homeRouteKey{mode: "chief"}
		}
		if mod.State.SettingsOpen.Get() {
			return homeRouteKey{mode: "settings"}
		}
		if activeItemID := mod.State.ActiveItemID.Get(); activeItemID != "" {
			items := filterForBot(
				mod.State.WorkItems.Get(),
				mod.State.SelectedBotID.Get(),
				func(it WorkItemView) string { return it.BotID },
			)
			for _, it := range items {
				if it.ID == activeItemID {
					return homeRouteKey{mode: "item", itemID: activeItemID}
				}
			}
		}
		return homeRouteKey{mode: "overview"}
	})

	root.Children(func() {
		ui.Dynamic(func() {
			rk := routeKey.Get()
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.MinHeight(0),
				kit.ContentFadeMotion(),
			).Children(func() {
				switch rk.mode {
				case "chief":
					ChiefOfStaffView(ChiefOfStaffProps{Tokens: t, Module: mod, OnClose: props.OnClose})
				case "settings":
					SettingsView(SettingsProps{Tokens: t, Module: mod, OnClose: props.OnClose})
				case "item":
					type activeWorkItem struct {
						item WorkItemView
						ok   bool
					}
					activeItem := ui.NewMemoFunc(func() activeWorkItem {
						allItems := mod.State.WorkItems.Get()
						mod.State.pruneWorkItemOpenUIRuntimes(allItems)
						items := filterForBot(
							allItems,
							mod.State.SelectedBotID.Get(),
							func(it WorkItemView) string { return it.BotID },
						)
						for _, it := range items {
							if it.ID == rk.itemID {
								return activeWorkItem{item: it, ok: true}
							}
						}
						return activeWorkItem{}
					}, func(a, b activeWorkItem) bool {
						return a.ok == b.ok && workItemEqual(a.item, b.item)
					})
					ui.Dynamic(func() {
						cur := activeItem.Get()
						if cur.ok {
							renderWorkItemDetail(t, mod, cur.item)
						}
					})
				default:
					renderBotHomeOverview(t, mod, props.OnClose)
				}
			})
		})
	})

	return root
}

func renderPanelCloseButton(t kit.Tokens, onClose func()) {
	if onClose == nil {
		return
	}
	kit.CloseButton(t, "Close panel", kit.IconButtonStandard, onClose)
}

func renderBotNoticeBanner(t kit.Tokens, mod *Module) {
	p := t.Palette
	ui.Show(func() bool { return strings.TrimSpace(mod.State.Notice.Get()) != "" }, func() {
		ui.Row().Role(ui.RoleStatus).Label("Bot status notice").Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(8, 12),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.TextMain).Alpha(0.05)),
			s.BorderWidth(0),
			kit.CollapseMotion(),
		).Children(func() {
			ui.Box().Style(
				s.Size(6),
				s.Radius(kit.RadiusXS),
				s.Background(kit.AccentFill(p)),
				s.NoShrink(true),
			)
			ui.Text(func() string { return strings.TrimSpace(mod.State.Notice.Get()) }).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
			)
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonDismiss2),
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
		s.Padding(0, 14),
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
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	)
	return append(attrs, extra...)
}

func botsSectionDividerAttrs(t kit.Tokens, gap float32) []s.Attr {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	return []s.Attr{
		s.Width(s.Fill),
		s.Gap(gap),
		s.Padding(18, 0, 0, 0),
		s.BorderWidth(sep, 0, 0, 0),
		s.BorderColor(kit.Color(p.Outline)),
	}
}

func botsRowDivider(t kit.Tokens) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	ui.Box().Style(s.Width(s.Fill), s.Padding(0, 10)).Children(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(sep), s.Background(kit.Color(p.Outline).Alpha(0.65)))
	})
}

func monoSummaryAttrs(t kit.Tokens, text string) s.Attr {
	return kit.MonoMicroAttrs(t, strings.ReplaceAll(text, "\u00b7", "."))
}

func botsInputAttrs(t kit.Tokens, font s.Attr, bg s.Color, padY float32) []s.Attr {
	return kit.InputAttrs(t, font, s.Background(bg), s.Padding(padY, 10))
}

func renderBotHomeOverview(t kit.Tokens, mod *Module, onClose func()) {
	p := t.Palette
	botID := mod.State.SelectedBotID.Get()
	botName := t.T(i18n.KeyBotsBotHome)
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
			icons.Render(icons.Agent, kit.IconSizeChrome)
		})
		ui.Text(botName).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)
		if paused {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsPaused), Tone: kit.BadgeWarning})
		}
		ui.Spacer()
		if botID != "" {
			kit.Button(kit.ButtonProps{
				Tokens:   t,
				Text:     t.T(i18n.KeyBotsNewSession),
				Label:    "New bot session",
				Icon:     icons.Plus,
				IconSize: 15,
				Variant:  kit.ButtonGhost,
				Compact:  true,
				OnClick: func() {
					mod.State.CollapsedBots.Set(botID, false)
					mod.actions().CreateChat(botID)
				},
			})
		}
		kit.Button(kit.ButtonProps{
			Tokens:   t,
			Text:     t.T(i18n.KeyPaletteCategorySettings),
			Label:    "Open bot settings",
			Icon:     icons.Settings,
			IconSize: 15,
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
		s.Padding(20, 22),
		s.Gap(18),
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
	allRows := filterForBot(mod.State.NeedsYou.Get(), botID, func(r NeedRow) string { return r.BotID })
	expanded := mod.State.NeedsExpanded.Get()
	fold := ComputeNeedsYouFold(allRows, expanded, "", false)

	ui.Column().Role(ui.RoleGroup).Label("Needs you section").Style(
		s.Width(s.Fill),
		s.Gap(8),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyBotsNeedsYou))
			if len(fold.Ordered) > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf("%d", len(fold.Ordered)),
					Tone:    kit.BadgeWarning,
					Tabular: true,
				})
			}
		})

		if len(fold.Visible) == 0 {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6), s.Padding(2, 0)).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Check, kit.IconSizeMicro)
				})
				ui.Text(t.T(i18n.KeyBotsNothingWaitingOnYou)).Style(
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
			btnText := t.Tf(i18n.KeyCommonShowDMore, fold.Hidden)
			btnLabel := fmt.Sprintf("Show %d more", fold.Hidden)
			if expanded {
				btnText = t.T(i18n.KeyCommonShowLess)
				btnLabel = "Show less"
			}
			linkFg := theme.ForegroundColorWithMinimumContrast(p.UIAccentFill(), p.Raw.Background, theme.MinContrastText)
			btn := ui.Row().Role(ui.RoleButton).Label(btnLabel).Focusable().Style(
				s.AlignSelf(s.Start),
				s.MinHeight(28),
				s.Align(s.Center),
				s.Padding(5, 8),
				s.Radius(kit.RadiusSM),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
				kit.FocusRingShadow(t),
			)
			btn.OnClick(func() {
				mod.State.NeedsExpanded.Set(!mod.State.NeedsExpanded.Peek())
			})
			btn.Children(func() {
				ui.Text(btnText).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(linkFg)),
				)
			})
		}
	})
}

func renderNeedCard(t kit.Tokens, mod *Module, row NeedRow) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	cardAttrs := []s.Attr{s.Padding(12, 14), s.Gap(8)}
	if row.Approval {
		cardAttrs = append(cardAttrs, s.BorderColor(kit.Color(p.StatusWarning)))
	}

	ui.Column().Role(ui.RoleGroup).Label("Need " + row.Key).Style(botsCardAttrs(t, cardAttrs...)...).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			switch row.Kind {
			case NeedApproval:
				kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsApproval), Tone: kit.BadgeWarning})
			case NeedSkillProposal:
				kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsSkillProposal), Tone: kit.BadgeAccent})
			case NeedQuestion:
				kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyCommonQuestion), Tone: kit.BadgeNeutral})
			default:
				kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsItem), Tone: kit.BadgeMuted})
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
				s.Padding(6, 8),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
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

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			if row.Approval && row.ApprovalID != "" {
				actionButton(t, t.T(i18n.KeyBotsAllowOnce), "Allow "+row.Key, chipPrimary, func() {
					mod.actions().ApproveNeed(row.BotID, row.ApprovalID)
				})
				actionButton(t, t.T(i18n.KeyCommonDeny), "Deny "+row.Key, chipDanger, func() {
					mod.actions().DenyNeed(row.BotID, row.ApprovalID)
				})
			}
			actionButton(t, t.T(i18n.KeyCommonOpen), "Open need "+row.Key, chipNeutral, func() {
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
	sep := float32(t.Ruler.PanelSeparatorWidth)
	expanded := mod.State.ExpandedProposals.Has(row.ProposalID)

	if row.ProposalEvidence != "" {
		ui.Text(t.T(i18n.KeyBotsEvidence)+row.ProposalEvidence).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
	}

	if expanded && row.ProposalDiff != "" {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(8, 10),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.Surface2)),
			s.BorderWidth(sep),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			ui.Text(row.ProposalDiff).Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
	}

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		if row.ProposalDiff != "" {
			diffLbl := t.T(i18n.KeyBotsShowDiff)
			if expanded {
				diffLbl = t.T(i18n.KeyBotsHideDiff)
			}
			actionButton(t, diffLbl, "Toggle proposal diff "+row.ProposalID, chipNeutral, func() {
				mod.State.ExpandedProposals.Toggle(row.ProposalID)
			})
		}
		actionButton(t, t.T(i18n.KeyCommonApprove), "Approve skill "+row.ProposalID, chipPrimary, func() {
			mod.actions().ApproveSkillProposal(row.BotID, row.ProposalID)
		})
		actionButton(t, t.T(i18n.KeyBotsReject), "Reject skill "+row.ProposalID, chipDanger, func() {
			mod.actions().RejectSkillProposal(row.BotID, row.ProposalID)
		})
	})
}

func renderWorkItemsSection(t kit.Tokens, mod *Module, botID string) {
	p := t.Palette
	items := filterForBot(mod.State.WorkItems.Get(), botID, func(it WorkItemView) string { return it.BotID })

	groups := []struct {
		status    string
		a11yTitle string
		title     string
	}{
		{"in-progress", "In progress", t.T(i18n.KeyBotsInProgress)},
		{"waiting", "Waiting", t.T(i18n.KeyBotsWaiting)},
		{"planned", "Planned", t.T(i18n.KeyBotsPlanned)},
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
		ui.Column().Role(ui.RoleGroup).Label(g.a11yTitle + " items").Style(botsSectionDividerAttrs(t, 8)...).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				kit.MicroLabel(t, g.title)
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf("%d", len(matched)),
					Tone:    kit.BadgeMuted,
					Tabular: true,
				})
			})
			ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(func() {
				for idx, it := range matched {
					item := it
					row := ui.Row().Role(ui.RoleButton).Label("Item "+item.Title).Focusable().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(8),
						s.Padding(8, 10),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
						kit.FocusRingShadow(t),
					)
					row.OnClick(func() {
						mod.State.ActiveItemID.Set(item.ID)
					})
					row.Children(func() {
						if item.Number > 0 {
							kit.Badge(kit.BadgeProps{
								Tokens:  t,
								Text:    fmt.Sprintf("#%d", item.Number),
								Tone:    kit.BadgeMuted,
								Tabular: true,
							})
						}
						ui.Text(item.Title).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextMain)),
							s.Grow(1),
							s.MinWidth(0),
							s.SingleLine(true),
						)
						if item.SnoozedUntil != "" {
							kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsSnoozed), Tone: kit.BadgeMuted})
						}
					})
					if idx+1 < len(matched) {
						botsRowDivider(t)
					}
				}
			})
		})
	}
}

func renderWorkItemDetail(t kit.Tokens, mod *Module, item WorkItemView) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	botsPanelHeader(t, func() {
		kit.Button(kit.ButtonProps{
			Tokens:   t,
			Text:     t.T(i18n.KeyCommonBack),
			Label:    "Back to bot home",
			Icon:     icons.ChevronLeft,
			IconSize: 15,
			Variant:  kit.ButtonGhost,
			Compact:  true,
			OnClick: func() {
				mod.State.ActiveItemID.Set("")
			},
		})
		ui.Text(fmt.Sprintf("#%d %s", item.Number, item.Title)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
			s.SingleLine(true),
		)
		kit.Badge(kit.BadgeProps{Tokens: t, Text: localizedWorkItemStatus(t, item.Status), Tone: kit.BadgeAccent})
	})

	ui.Column().Role(ui.RoleGroup).Label("Work item detail").Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.Padding(20, 22),
		s.Gap(16),
		s.Overflow(s.Scroll),
	).Children(func() {
		if item.Note != "" {
			renderWorkItemNote(t, mod, item)
		}

		if len(item.Links) > 0 {
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
				for _, lk := range item.Links {
					chip := lk
					actionChip(t, localizedLinkKind(t, chip.Kind)+": "+chip.Label, "Open link "+chip.Label, chipNeutral, func() {
						mod.actions().OpenLinkChip(item.BotID, chip)
					})
				}
			})
		}

		for _, ask := range item.Asks {
			q := ask
			ui.Column().Style(botsCardAttrs(t, s.Padding(12, 14), s.Gap(8))...).Children(func() {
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

		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(14, 0, 0, 0),
			s.BorderWidth(sep, 0, 0, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyBotsSnooze))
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
	all := filterForBot(mod.State.UpNext.Get(), botID, func(sg UpNextSuggestion) string { return sg.BotID })

	ui.Column().Role(ui.RoleGroup).Label("Up Next section").Style(botsSectionDividerAttrs(t, 8)...).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyBotsUpNext))
			ui.Spacer()
			actionButton(t, t.T(i18n.KeyBotsLookNow), "Trigger look around", chipNeutral, func() {
				mod.State.Notice.Set(t.T(i18n.KeyBotsRunningLookAroundScan))
				mod.actions().TriggerLookNow(botID)
			})
		})

		if len(all) == 0 {
			ui.Text(t.T(i18n.KeyBotsNoSuggestionsYetClickLook)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.Padding(2, 0),
			)
			return
		}

		for _, sg := range all {
			sug := sg
			ui.Column().Style(botsCardAttrs(t, s.Padding(12, 14), s.Gap(6))...).Children(func() {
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
				ui.Row().Style(s.Gap(8)).Children(func() {
					actionButton(t, t.T(i18n.KeyBotsStart), "Start suggestion "+sug.ID, chipPrimary, func() {
						mod.actions().StartUpNext(botID, sug.ID)
					})
					actionButton(t, t.T(i18n.KeyCommonDismiss), "Dismiss suggestion "+sug.ID, chipNeutral, func() {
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

	ui.Column().Role(ui.RoleGroup).Label("Upcoming automations").Style(botsSectionDividerAttrs(t, 8)...).Children(func() {
		kit.MicroLabel(t, t.T(i18n.KeyBotsUpcoming))
		ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(func() {
			for idx, auto := range all {
				au := auto
				nextHint := strings.ReplaceAll(au.NextRunHint, "(auto-disabled)", t.T(i18n.KeyBotsAutoDisabledParen))
				if nextHint == "auto-disabled" {
					nextHint = t.T(i18n.KeyBotsAutoDisabled)
				}
				sched := strings.TrimSpace(au.Schedule + " " + nextHint)
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(8, 10),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
				).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text(au.Name).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.TextMain)),
							s.SingleLine(true),
						)
						if sched != "" {
							ui.Text(sched).Style(
								monoSummaryAttrs(t, sched),
								s.TextColor(kit.Color(p.TextSub)),
								s.SingleLine(true),
							)
						}
					})
					if au.Paused {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsPaused), Tone: kit.BadgeMuted})
					}
					actionButton(t, t.T(i18n.KeyBotsRunNow), "Run automation "+au.ID, chipNeutral, func() {
						mod.actions().RunAutomationNow(botID, au.ID)
					})
				})
				if idx+1 < len(all) {
					botsRowDivider(t)
				}
			}
		})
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

var botOpenUILib = sync.OnceValue(openui.DefaultNeoWarpLibrary)

func workItemEqual(a, b WorkItemView) bool {
	if a.ID != b.ID || a.BotID != b.BotID || a.Number != b.Number ||
		a.Title != b.Title || a.Status != b.Status || a.Urgency != b.Urgency ||
		a.Note != b.Note || a.SnoozedUntil != b.SnoozedUntil ||
		!slices.Equal(a.Links, b.Links) || len(a.Asks) != len(b.Asks) {
		return false
	}
	for i := range a.Asks {
		qa, qb := a.Asks[i], b.Asks[i]
		if qa.ID != qb.ID || qa.Question != qb.Question || qa.Multi != qb.Multi ||
			!slices.Equal(qa.Options, qb.Options) {
			return false
		}
	}
	return true
}

func renderWorkItemNote(t kit.Tokens, mod *Module, item WorkItemView) {
	p := t.Palette
	segs := chatui.SplitOpenUISegments(item.Note)
	onAction := func(ev openui.ActionEvent) {
		switch ev.Type {
		case "continue_conversation":
			if msg := openui.FormatActionMessage(ev); msg != "" {
				mod.actions().ReplyWorkItem(item.BotID, item.ID, msg)
			}
		case "ReplyItem":
			targetID, _ := ev.Params["itemId"].(string)
			if strings.TrimSpace(targetID) == "" {
				targetID = item.ID
			}
			answer, _ := ev.Params["answer"].(string)
			if strings.TrimSpace(answer) != "" {
				mod.actions().ReplyWorkItem(item.BotID, strings.TrimSpace(targetID), strings.TrimSpace(answer))
			}
		case "OpenFile":
			path, _ := ev.Params["path"].(string)
			if clean := strings.TrimSpace(path); clean != "" {
				mod.actions().OpenLinkChip(item.BotID, ItemLinkChip{Kind: "file", Target: clean, Label: clean})
			}
		case "OpenDiff":
			path, _ := ev.Params["path"].(string)
			clean := strings.TrimSpace(path)
			lbl := clean
			if lbl == "" {
				lbl = "Git diff"
			}
			mod.actions().OpenLinkChip(item.BotID, ItemLinkChip{Kind: "diff", Target: clean, Label: lbl})
		case "open_url":
			rawURL, _ := ev.Params["url"].(string)
			if safeURL, ok := openui.SafeOpenURL(rawURL); ok {
				if c := ui.Current(); c != nil {
					c.OpenURL(safeURL)
				}
			}
		}
	}
	ouiSlot := 0
	for _, seg := range segs {
		if seg.Kind != chatui.BodySegmentOpenUI {
			ui.Text(seg.Text).Style(
				kit.ApplyUIFont(t.UIFont),
				s.TextColor(kit.Color(p.TextSub)),
			)
			continue
		}
		doc := openui.ParseBatch(botOpenUILib(), seg.Text)
		rt := mod.State.workItemOpenUIRuntime(item.ID, ouiSlot)
		ouiSlot++
		openui.RenderDocument(openui.RenderProps{
			Tokens:   t,
			Doc:      doc,
			Runtime:  rt,
			OnAction: onAction,
		})
	}
}

var (
	workItemStatusKeys = map[string]i18n.Key{
		"in-progress": i18n.KeyBotsStatusInProgress,
		"waiting":     i18n.KeyBotsStatusWaiting,
		"planned":     i18n.KeyBotsStatusPlanned,
		"needs-you":   i18n.KeyBotsStatusNeedsYou,
		"done":        i18n.KeyBotsStatusDone,
	}
	linkKindKeys = map[string]i18n.Key{
		"file": i18n.KeyBotsLinkKindFile,
		"url":  i18n.KeyBotsLinkKindUrl,
	}
)

func localizedWorkItemStatus(t kit.Tokens, status string) string {
	if key, ok := workItemStatusKeys[strings.ToLower(strings.TrimSpace(status))]; ok {
		return t.T(key)
	}
	return status
}

func localizedLinkKind(t kit.Tokens, kind string) string {
	if key, ok := linkKindKeys[strings.ToLower(strings.TrimSpace(kind))]; ok {
		return t.T(key)
	}
	return kind
}
