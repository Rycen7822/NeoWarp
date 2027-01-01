package bots

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	chatIconOnce sync.Once
	chatIconDoc  *ui.SVG
)

const chatBubbleSVGRaw = `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" ` +
	`viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" ` +
	`stroke-linecap="round" stroke-linejoin="round">` +
	`<path d="M2.5 3.75C2.5 3.06 3.06 2.5 3.75 2.5H12.25C12.94 2.5 13.5 3.06 13.5 3.75` +
	`V9.75C13.5 10.44 12.94 11 12.25 11H6L3.25 13.5V11H3.75C3.06 11 2.5 10.44 2.5 9.75Z"/></svg>`

func renderBotChatIcon(size float32) {
	chatIconOnce.Do(func() {
		doc, err := ui.ParseSVG([]byte(chatBubbleSVGRaw))
		if err != nil {
			panic(fmt.Sprintf("bots: invalid chat svg: %v", err))
		}
		chatIconDoc = doc
	})
	ui.Icon(chatIconDoc).Style(s.Width(size), s.Height(size), s.NoShrink(true))
}

type SidebarProps struct {
	Tokens        kit.Tokens
	Module        *Module
	OnCollapse    func()
	ActiveSurface func() bool
	ActiveChatKey func() string
	ActiveBotID   func() string
	ChiefActive   func() bool
}

func botSidebarHoverWash(p theme.DerivedPalette) s.Color {
	return kit.Color(p.TextMain).Alpha(0.05)
}

func botSidebarActiveWash(p theme.DerivedPalette) s.Color {
	if p.Raw.IsLight {
		return kit.Color(p.TextMain).Alpha(0.085)
	}
	return kit.Color(p.TextMain).Alpha(0.10)
}

func SidebarView(props SidebarProps) ui.Element {
	t, mod := bindView(props.Tokens, props.Module)
	p := t.Palette

	root := ui.Column().Role(ui.RoleRegion).Label("Bots sidebar").Style(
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
				ui.ButtonBase().Label("Collapse Bots").Expanded(true).OnClick(props.OnCollapse).Style(
					s.MinHeight(26),
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(4, 6),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Hover(s.Background(botSidebarHoverWash(p))),
					kit.FocusRingShadow(t),
					s.Cursor(s.CursorPointer),
				).Children(func() {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.ChevronDown, kit.IconSizeMicro)
					})
					kit.MicroLabel(t, "Bots", s.SingleLine(true)).Label("Bots")
				})
			} else {
				kit.MicroLabel(t, "Bots", s.SingleLine(true)).Label("Bots")
			}
			ui.Spacer()
			ui.Dynamic(func() {
				chiefOn := mod.State.ChiefOfStaffOpen.Get()
				if props.ChiefActive != nil {
					chiefOn = props.ChiefActive()
				}
				totalNeeds := 0
				for _, b := range mod.State.Bots.Get() {
					totalNeeds += b.NeedsYouCount
				}
				renderChiefHeaderButton(t, mod, chiefOn, totalNeeds)
			})
			sidebarIconBtn(t, "Create new bot", t.T(i18n.KeyBotsNewBot), icons.Plus, func() {
				mod.State.WizardOpen.Set(true)
				mod.actions().OpenNewBotWizard()
			})
		})

		ui.Dynamic(func() {
			botsList := mod.State.Bots.Get()
			selectedID := mod.State.SelectedBotID.Get()
			activeChat := ""
			if props.ActiveChatKey != nil {
				activeChat = props.ActiveChatKey()
			}
			activeChatBot := ""
			if props.ActiveBotID != nil {
				activeChatBot = props.ActiveBotID()
			} else if activeChat != "" {
				activeChatBot = matchBotIDFromChatKey(botsList, activeChat)
			}
			botSurfaceActive := true
			if props.ActiveSurface != nil {
				botSurfaceActive = props.ActiveSurface()
			}
			if len(botsList) == 0 {
				emptyText := t.T(i18n.KeyBotsNoBotsYet)
				if mod.State.BotsLoading != nil && mod.State.BotsLoading.Get() {
					emptyText = t.T(i18n.KeyCommonLoading)
				}
				ui.Text(emptyText).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.Padding(2, 8, 4, 8),
				)
				return
			}
			for _, b := range botsList {
				renderBotTreeSection(t, mod, b, botSurfaceActive, selectedID, activeChat, activeChatBot)
			}
		})
	})

	return root
}

func matchBotIDFromChatKey(botsList []BotSummary, activeChatKey string) string {
	best := ""
	for _, b := range botsList {
		prefix := "bot-" + strings.TrimSpace(b.ID) + "-"
		if strings.HasPrefix(activeChatKey, prefix) && len(b.ID) > len(best) {
			best = b.ID
		}
	}
	return best
}

func renderChiefHeaderButton(t kit.Tokens, mod *Module, active bool, totalNeeds int) {
	p := t.Palette
	bg := s.Transparent
	fg := kit.Color(p.TextSub)
	if active {
		bg = botSidebarActiveWash(p)
		fg = kit.Color(p.TextMain)
	}
	btn := ui.Row().
		Role(ui.RoleButton).
		Label("Open Chief of Staff").
		Tooltip(t.T(i18n.KeyBotsDigest)).
		Focusable().
		Style(
			s.MinWidth(26),
			s.Height(26),
			s.Padding(0, 5),
			s.Gap(4),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(kit.RadiusSM),
			s.Background(bg),
			s.BorderWidth(0),
			s.TextColor(fg),
			s.Hover(s.Background(botSidebarHoverWash(p)), s.TextColor(kit.Color(p.TextMain))),
			kit.FocusRingShadow(t),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
		)
	btn.OnClick(func() {
		mod.actions().ToggleChiefOfStaff()
	})
	btn.Children(func() {
		icons.Render(icons.Inbox, 15)
		if totalNeeds > 0 {
			kit.Badge(kit.BadgeProps{
				Tokens:  t,
				Text:    fmt.Sprintf("%d", totalNeeds),
				Tone:    kit.BadgeWarning,
				Tabular: true,
			})
		}
	})
}

func sidebarIconBtn(t kit.Tokens, label, tooltip, iconName string, onClick func()) {
	kit.IconButton(kit.IconButtonProps{
		Tokens:   t,
		Label:    label,
		Tooltip:  tooltip,
		Size:     kit.IconButtonCompact,
		Icon:     iconName,
		IconSize: 15,
		OnClick:  onClick,
	})
}

func renderBotTreeSection(
	t kit.Tokens,
	mod *Module,
	bot BotSummary,
	botSurfaceActive bool,
	selectedID, activeChatKey, activeChatBot string,
) {
	p := t.Palette
	botID := bot.ID
	isRowActive := func() bool {
		if mod.State.CollapsedBots.Has(botID) {
			return activeChatBot == botID || (botSurfaceActive && botID == selectedID && activeChatBot == "")
		}
		return botSurfaceActive && botID == selectedID && activeChatBot == ""
	}
	avatarBg := kit.Color(p.TextMain).Alpha(0.07)
	nameFg := p.TextMain
	if bot.Paused {
		nameFg = p.TextSub
	}

	selectBot := func() {
		if !ui.Untrack(isRowActive) {
			mod.State.MarkPointerNav("bot:" + bot.ID)
		}
		if mod.State.SelectedBotID.Peek() != bot.ID {
			mod.State.SettingsOpen.Set(false)
			mod.State.SettingsPage.Set("root")
			mod.State.ActiveItemID.Set("")
		}
		mod.State.SelectedBotID.Set(bot.ID)
		mod.State.ChiefOfStaffOpen.Set(false)
		mod.actions().SelectBot(bot.ID)
	}
	openBotHome := func() {
		if !ui.Untrack(isRowActive) {
			mod.State.MarkPointerNav("bot:" + bot.ID)
		}
		mod.State.SelectedBotID.Set(bot.ID)
		mod.State.ChiefOfStaffOpen.Set(false)
		mod.State.SettingsOpen.Set(false)
		mod.State.SettingsPage.Set("root")
		mod.State.ActiveItemID.Set("")
		mod.actions().OpenBotHome(bot.ID)
	}
	openBotSettings := func() {
		mod.State.SelectedBotID.Set(bot.ID)
		mod.State.ChiefOfStaffOpen.Set(false)
		mod.State.SettingsPage.Set("root")
		mod.State.SettingsOpen.Set(true)
		mod.actions().OpenBotSettings(bot.ID)
	}
	createNewSession := func() {
		mod.State.CollapsedBots.Set(bot.ID, false)
		mod.actions().CreateChat(bot.ID)
	}
	openMainChat := func() {
		mod.State.CollapsedBots.Set(bot.ID, false)
		openPrimaryBotChat(mod, bot.ID)
	}
	buildBotMenu := func(m *ui.Menu) {
		kit.MenuMotion(m)
		m.Item(t.T(i18n.KeyBotsOpenMainChat)).OnClick(openMainChat)
		m.Item(t.T(i18n.KeyBotsNewSession)).OnClick(createNewSession)
		m.Item(t.T(i18n.KeyBotsRenameBot)).OnClick(func() {
			mod.State.RenameModal.Set(&RenameModalState{
				Kind:        "bot",
				BotID:       bot.ID,
				CurrentName: bot.Name,
			})
		})
		m.Separator()
		m.Item(t.T(i18n.KeyBotsOpenBotHome)).OnClick(openBotHome)
		m.Item(t.T(i18n.KeyBotsBotSettings2)).OnClick(openBotSettings)
		m.Separator()
		pauseLabel := t.T(i18n.KeyBotsPauseBot)
		if bot.Paused {
			pauseLabel = t.T(i18n.KeyBotsResumeBot)
		}
		m.Item(pauseLabel).OnClick(func() {
			mod.actions().ToggleBotPaused(bot.ID, !bot.Paused)
		})
		m.Separator()
		m.Item(t.T(i18n.KeyBotsDeleteBot)).Danger().OnClick(func() {
			mod.State.DeleteBotModal.Set(&DeleteBotModalState{
				BotID:   bot.ID,
				BotName: bot.Name,
			})
		})
	}

	ui.Column().Role(ui.RoleGroup).Label("Bot "+bot.Name).Style(
		s.Width(s.Fill),
		s.Gap(1),
		s.Padding(1, 0),
	).Children(func() {
		headerAttrs := []s.Attr{
			s.Width(s.Fill),
			s.Height(34),
			s.Align(s.Center),
			s.Position(s.Relative),
			s.Gap(4),
			s.Padding(0, 4, 0, 4),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Overflow(s.Clip),
			kit.HoverColorMotion(),
			s.Hover(s.Background(botSidebarHoverWash(p))),
		}
		ui.Row().Group().PopoverMenu(buildBotMenu).Style(headerAttrs...).Children(func() {
			ui.Show(isRowActive, func() {
				ui.Box().IgnoreInput(true).Style(
					s.Position(s.Absolute),
					s.Insets(0),
					s.Radius(kit.RadiusSM),
					s.Background(botSidebarActiveWash(p)),
					kit.BotsActiveSlideFor("bot:"+botID, mod.State.ConsumePointerNav("bot:"+botID)),
				)
			})
			toggleBtn := ui.Row().
				Role(ui.RoleButton).
				Label("Toggle bot "+bot.Name).
				Expanded(func() bool { return !mod.State.CollapsedBots.Has(botID) }).
				Style(
					s.Size(22),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.TextColor(kit.Color(p.TextSub)),
					s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08)), s.TextColor(kit.Color(p.TextMain))),
					s.Pressed(s.Scale(0.95)),
					kit.ButtonPressMotion(),
					s.Cursor(s.CursorPointer),
					s.NoShrink(true),
				)
			toggleBtn.OnClick(func() {
				mod.State.CollapsedBots.Toggle(bot.ID)
			})
			toggleBtn.Children(func() {
				ui.Box().Style(
					kit.ChevronMotion(),
					s.Dynamic(func() s.Attr {
						if mod.State.CollapsedBots.Has(botID) {
							return s.Rotate(0)
						}
						return s.Rotate(90)
					}),
				).Children(func() {
					icons.Render(icons.ChevronRight, kit.IconSizeMicro)
				})
			})

			nameBtn := ui.Row().
				Role(ui.RoleButton).
				Label("Open bot "+bot.Name).
				Tooltip(botStatusTooltip(t, bot)).
				Focusable().
				Style(
					s.Grow(1),
					s.MinWidth(48),
					s.Height(s.Fill),
					s.Align(s.Center),
					s.Gap(6),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
					s.BorderWidth(0),
					s.Overflow(s.Clip),
					s.Pressed(s.Scale(0.985)),
					kit.ButtonPressMotion(),
					kit.FocusRingShadow(t),
					s.Cursor(s.CursorPointer),
				)
			nameBtn.OnClick(selectBot)
			nameBtn.OnKey(func(ev ui.KeyEvent) bool {
				if ev.Key == ui.KeyLeft && ev.Mods == 0 {
					mod.State.CollapsedBots.Set(bot.ID, true)
					return true
				}
				if ev.Key == ui.KeyRight && ev.Mods == 0 {
					mod.State.CollapsedBots.Set(bot.ID, false)
					return true
				}
				return false
			})
			nameBtn.Children(func() {
				ui.Box().Style(
					s.Size(22),
					s.Radius(kit.RadiusSM),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(avatarBg),
					s.BorderWidth(0),
					s.TextColor(kit.Color(nameFg)),
					s.NoShrink(true),
				).Children(func() {
					icons.Render(icons.Agent, kit.IconSizeMicro)
				})
				ui.Text(bot.Name).Style(
					kit.ApplyUIFont(t.UIFont),
					s.Dynamic(func() s.Attr {
						if isRowActive() {
							return s.FontWeight(s.Semibold)
						}
						return s.FontWeight(s.Medium)
					}),
					s.TextColor(kit.Color(nameFg)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
			})

			if bot.RunningCount > 0 {
				ui.Box().Tooltip(t.Tf(i18n.KeyCommonDRunning, bot.RunningCount)).Style(
					s.Size(6),
					s.Radius(3),
					s.Background(kit.AccentFill(p)),
					s.NoShrink(true),
				)
			}
			if bot.NeedsYouCount > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    fmt.Sprintf("%d", bot.NeedsYouCount),
					Tone:    kit.BadgeWarning,
					Tabular: true,
				})
			} else if bot.UsageLimitStopped {
				ui.Box().Tooltip(t.T(i18n.KeyBotsUsageLimit2)).Style(
					s.Size(7),
					s.Radius(4),
					s.Background(kit.Color(p.StatusWarning)),
					s.NoShrink(true),
				)
			} else if bot.Paused {
				ui.Box().Tooltip(t.T(i18n.KeyBotsPaused)).Style(
					s.Size(6),
					s.Radius(3),
					s.Background(kit.Color(p.TextHint)),
					s.NoShrink(true),
				)
			}

			ui.Row().Style(
				s.Align(s.Center),
				s.Gap(1),
				s.NoShrink(true),
				s.Opacity(0),
				s.GroupHover(s.Opacity(1)),
				s.GroupFocusWithin(s.Opacity(1)),
				kit.HoverOpacityMotion(),
			).Children(func() {
				moreBtn := ui.Row().
					Role(ui.RoleButton).
					Label("Bot menu "+bot.Name).
					Tooltip(t.T(i18n.KeyBotsBotSettings2)).
					Style(botRowHoverIconStyle(t)...).
					PopoverMenuButton(buildBotMenu, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
				moreBtn.Children(func() {
					icons.Render(icons.MoreVertical, 14)
				})
				addBtn := ui.Row().
					Role(ui.RoleButton).
					Label("New session " + bot.Name).
					Tooltip(t.T(i18n.KeyBotsNewSession)).
					Style(botRowHoverIconStyle(t)...)
				addBtn.OnClick(createNewSession)
				addBtn.Children(func() {
					icons.Render(icons.Plus, 14)
				})
			})
		})

		ui.Show(func() bool { return !mod.State.CollapsedBots.Has(botID) }, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(1, 2, 2, 16),
				s.Gap(1),
				kit.CollapseMotion(),
			).Children(func() {
				ui.Column().Style(
					s.Width(s.Fill),
					s.Padding(0, 0, 0, 7),
					s.Gap(1),
					s.BorderWidth(0, 0, 0, 1),
					s.BorderColor(kit.Color(p.Outline).Alpha(0.35)),
				).Children(func() {
					for _, ch := range bot.Chats {
						chatNode := ch
						chatID := strings.TrimSpace(chatNode.ID)
						chatKey := "bot-" + bot.ID + "-" + chatID
						if chatID == "" {
							chatKey = "bot-" + bot.ID + "-default"
						}
						chatDisplay := FormatBotSessionTitle(t, chatNode.Title)
						openChat := func() {
							if activeChatKey != chatKey {
								mod.State.MarkPointerNav("chat:" + chatKey)
							}
							mod.actions().OpenChat(bot.ID, chatNode.ID)
						}
						buildChatMenu := func(m *ui.Menu) {
							kit.MenuMotion(m)
							m.Item(t.T(i18n.KeyBotsOpenSession)).OnClick(openChat)
							m.Item(t.T(i18n.KeyBotsRenameSession)).OnClick(func() {
								mod.State.RenameModal.Set(&RenameModalState{
									Kind:        "chat",
									BotID:       bot.ID,
									ChatID:      chatNode.ID,
									CurrentName: chatNode.Title,
								})
							})
							m.Separator()
							m.Item(t.T(i18n.KeyBotsDeleteSession)).Danger().OnClick(func() {
								mod.State.DeleteChatModal.Set(&DeleteChatModalState{
									BotID:  bot.ID,
									ChatID: chatNode.ID,
									Title:  chatNode.Title,
								})
							})
						}
						chatActive := activeChatKey != "" && activeChatKey == chatKey
						renderBotBranchRow(
							t, mod, bot.ID, "Chat "+chatNode.Title, "", chatDisplay,
							"chat:"+chatKey,
							chatActive,
							chatActive && mod.State.ConsumePointerNav("chat:"+chatKey),
							chatNode.NeedsYou, chatNode.Running, chatNode.Workers,
							openChat,
							buildChatMenu,
							true,
						)
					}
					for _, grp := range bot.Groups {
						groupNode := grp
						groupKey := "bot-" + bot.ID + "-group-" + strings.TrimSpace(groupNode.ID)
						openGrp := func() {
							if activeChatKey != groupKey {
								mod.State.MarkPointerNav("chat:" + groupKey)
							}
							mod.actions().OpenGroup(bot.ID, groupNode.ID)
						}
						buildGroupMenu := func(m *ui.Menu) {
							kit.MenuMotion(m)
							m.Item(t.T(i18n.KeyBotsOpenSession)).OnClick(openGrp)
						}
						groupActive := activeChatKey != "" && activeChatKey == groupKey
						renderBotBranchRow(
							t, mod, bot.ID, "Group "+groupNode.Name, t.T(i18n.KeyBotsGroup), groupNode.Name,
							"chat:"+groupKey,
							groupActive,
							groupActive && mod.State.ConsumePointerNav("chat:"+groupKey),
							groupNode.NeedsYou, 0, groupNode.Workers,
							openGrp,
							buildGroupMenu,
							false,
						)
					}
				})
			})
		})
	})
}

func botStatusTooltip(t kit.Tokens, bot BotSummary) string {
	parts := []string{bot.Name}
	if bot.Paused {
		parts = append(parts, t.T(i18n.KeyBotsPaused))
	}
	if bot.UsageLimitStopped {
		parts = append(parts, t.T(i18n.KeyBotsUsageLimit2))
	}
	if bot.NeedsYouCount > 0 {
		parts = append(parts, t.Tf(i18n.KeyBotsDNeedsYou, bot.NeedsYouCount))
	}
	if bot.RunningCount > 0 {
		parts = append(parts, t.Tf(i18n.KeyCommonDRunning, bot.RunningCount))
	}
	return strings.Join(parts, " · ")
}

func botRowHoverIconStyle(t kit.Tokens) []s.Attr {
	p := t.Palette
	return []s.Attr{
		s.Size(24),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.TextColor(kit.Color(p.TextSub)),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08)), s.TextColor(kit.Color(p.TextMain))),
		kit.FocusRingShadow(t),
		s.NoShrink(true),
	}
}

func renderBotBranchRow(
	t kit.Tokens,
	mod *Module,
	botID, a11yLabel, prefixBadge, title, itemKey string,
	active, slide bool,
	needsYou, running int,
	workers []BotWorkerNode,
	onClick func(),
	contextMenu func(m *ui.Menu),
	showHoverMenuBtn bool,
) {
	p := t.Palette
	ui.Column().Style(s.Width(s.Fill), s.Gap(1)).Children(func() {
		textFg := p.TextSub
		weight := s.Regular
		rowBg := s.Transparent
		hoverBg := botSidebarHoverWash(p)
		if active {
			textFg = p.TextMain
			weight = s.Medium
			rowBg = botSidebarActiveWash(p)
			hoverBg = s.Transparent
		} else if needsYou > 0 || running > 0 {
			textFg = p.TextMain
		}
		row := ui.Row().Group().Role(ui.RoleButton).Label(a11yLabel).Focusable().Style(
			s.Position(s.Relative),
			s.Width(s.Fill),
			s.MinHeight(30),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, 6),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.TextColor(kit.Color(textFg)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(hoverBg), s.TextColor(kit.Color(p.TextMain))),
			s.Pressed(s.Scale(0.985)),
			kit.ButtonPressMotion(),
			kit.FocusRingShadow(t),
		)
		if contextMenu != nil {
			row.PopoverMenu(contextMenu)
		}
		row.OnClick(onClick)
		row.Children(func() {
			if active {
				ui.Box().IgnoreInput(true).Style(
					s.Position(s.Absolute),
					s.Insets(0),
					s.Radius(kit.RadiusSM),
					s.Background(rowBg),
					kit.BotsActiveSlideFor(itemKey, slide),
				)
			}
			if prefixBadge != "" {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: prefixBadge, Tone: kit.BadgeMuted})
			} else {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					renderBotChatIcon(kit.IconSizeMicro)
				})
			}
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(weight),
				s.TextColor(kit.Color(textFg)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			if needsYou > 0 {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", needsYou), Tone: kit.BadgeWarning, Tabular: true})
			}
			if running > 0 {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", running), Tone: kit.BadgeAccent, Tabular: true})
			}
			if showHoverMenuBtn && contextMenu != nil {
				moreBtn := ui.Row().
					Role(ui.RoleButton).
					Label("Session menu "+title).
					Style(append(botRowHoverIconStyle(t),
						s.Opacity(0),
						s.GroupHover(s.Opacity(1)),
						s.GroupFocusWithin(s.Opacity(1)),
						kit.HoverOpacityMotion(),
					)...).
					PopoverMenuButton(contextMenu, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})
				moreBtn.Children(func() {
					icons.Render(icons.MoreVertical, 14)
				})
			}
		})

		for _, w := range workers {
			renderWorkerRow(t, mod, botID, w)
		}
	})
}

func renderWorkerRow(t kit.Tokens, mod *Module, botID string, w BotWorkerNode) {
	p := t.Palette
	ui.Row().Role(ui.RoleGroup).Label("Worker "+w.Title).Style(
		s.Width(s.Fill),
		s.MinHeight(28),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(0, 4, 0, 14),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.Hover(s.Background(botSidebarHoverWash(p))),
	).Children(func() {
		renderWorkerStateDot(p, w.State)
		openBtn := ui.Row().Role(ui.RoleButton).Label("Open worker "+w.Title).Focusable().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.MinHeight(28),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(4, 2),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Cursor(s.CursorPointer),
			kit.FocusRingShadow(t),
		)
		openBtn.OnClick(func() {
			mod.actions().OpenWorkerTerminal(botID, w.ID)
		})
		openBtn.Children(func() {
			ui.Text(w.Title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			ui.Dynamic(func() {
				now := mod.State.NowTick.Get()
				statusText, tone := workerMetaLabel(t, w, now)
				if statusText == "" {
					return
				}
				fg := workerMetaColor(p, tone)
				ui.Text(statusText).Style(
					monoSummaryAttrs(t, statusText),
					s.TextColor(kit.Color(fg)),
					s.NoWrap(true),
				)
			})
		})
		if w.HasDiff {
			kit.IconButton(kit.IconButtonProps{
				Tokens:   t,
				Label:    "Diff " + w.Title,
				Tooltip:  t.T(i18n.KeyBotsOpenDiff),
				Size:     kit.IconButtonCompact,
				Icon:     icons.GitDiff,
				IconSize: 13,
				OnClick: func() {
					mod.actions().OpenWorkerDiff(botID, w.ID)
				},
			})
		}
	})
}

func renderWorkerStateDot(p theme.DerivedPalette, state WorkerState) {
	fill := kit.Color(p.TextHint)
	border := s.Transparent
	borderW := float32(0)
	switch state {
	case WorkerRunning:
		fill = kit.AccentFill(p)
	case WorkerNeedsYou:
		fill = kit.Color(p.StatusWarning)
	case WorkerAskingBot:
		fill = s.Transparent
		border = kit.AccentFill(p)
		borderW = 1.5
	case WorkerUnreachable:
		fill = kit.Color(p.TextHint)
	case WorkerDone:
		fill = kit.Color(p.StatusGreen)
	case WorkerFailed:
		fill = kit.Color(p.StatusError)
	}
	ui.Box().Style(
		s.Size(7),
		s.Radius(kit.RadiusXS),
		s.Background(fill),
		s.BorderWidth(borderW),
		s.BorderColor(border),
		s.NoShrink(true),
	)
}

func workerMetaLabel(t kit.Tokens, w BotWorkerNode, now time.Time) (string, string) {
	switch w.State {
	case WorkerRunning:
		if !w.StartedAt.IsZero() {
			return formatElapsed(w.StartedAt, time.Time{}, now), "accent"
		}
		return t.T(i18n.KeyTabsRunning), "accent"
	case WorkerNeedsYou:
		return t.T(i18n.KeyBotsNeedsYou), "warn"
	case WorkerAskingBot:
		return t.T(i18n.KeyBotsAskingBot), "accent"
	case WorkerUnreachable:
		return t.T(i18n.KeyBotsUnreachable), "muted"
	case WorkerDone:
		if !w.StartedAt.IsZero() && !w.SettledAt.IsZero() {
			return formatElapsed(w.StartedAt, w.SettledAt, now), "green"
		}
		return t.T(i18n.KeyCommonDone2), "green"
	case WorkerFailed:
		if w.Note != "" {
			return w.Note, "error"
		}
		return t.T(i18n.KeyCommonFailed), "error"
	default:
		return "", "muted"
	}
}

func workerMetaColor(p theme.DerivedPalette, tone string) theme.RGBA {
	switch tone {
	case "accent":
		return theme.ForegroundColorWithMinimumContrast(p.UIAccentFill(), p.Surface1, theme.MinContrastText)
	case "warn":
		return theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface1, theme.MinContrastText)
	case "green":
		return theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface1, theme.MinContrastText)
	case "error":
		return theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Surface1, theme.MinContrastText)
	default:
		return p.TextSub
	}
}

func openPrimaryBotChat(mod *Module, botID string) {
	if mod == nil {
		return
	}
	cleanBot := strings.TrimSpace(botID)
	if cleanBot == "" {
		return
	}
	for _, b := range mod.State.Bots.Peek() {
		if b.ID == cleanBot {
			if len(b.Chats) > 0 {
				cid := strings.TrimSpace(b.Chats[0].ID)
				if cid == "" {
					cid = "default"
				}
				mod.State.MarkPointerNav("chat:bot-" + cleanBot + "-" + cid)
				mod.actions().OpenChat(cleanBot, cid)
				return
			}
			mod.actions().CreateChat(cleanBot)
			return
		}
	}
	mod.State.MarkPointerNav("chat:bot-" + cleanBot + "-default")
	mod.actions().OpenChat(cleanBot, "default")
}
