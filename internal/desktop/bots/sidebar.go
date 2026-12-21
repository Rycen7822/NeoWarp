package bots

import (
	"fmt"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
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

// SidebarView renders the nested Bot -> Chats / Local Groups -> Workers tree
// with live counters, usage-limit badges, 6-state worker dots, and elapsed times.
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
			s.Height(34),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Padding(0, 0, 0, 2),
			s.Gap(4),
		).Children(func() {
			if props.OnCollapse != nil {
				ui.ButtonBase().Label("Collapse Bots").OnClick(props.OnCollapse).Style(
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
			sidebarIconBtn(t, "Open Chief of Staff", t.T(i18n.KeyBotsDigest), icons.Inbox, func() {
				mod.State.ChiefOfStaffOpen.Set(true)
				mod.actions().OpenChiefOfStaff()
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
			botSurfaceActive := true
			if props.ActiveSurface != nil {
				botSurfaceActive = props.ActiveSurface()
			}
			if len(botsList) == 0 {
				ui.Text(t.T(i18n.KeyBotsNoBotsYet)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.Padding(2, 8, 4, 8),
				)
				return
			}
			for _, b := range botsList {
				botActive := botSurfaceActive && b.ID == selectedID && !strings.HasPrefix(activeChat, "bot-"+b.ID+"-")
				renderBotTreeSection(t, mod, b, botActive, activeChat)
			}
		})
	})

	return root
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

func renderBotTreeSection(t kit.Tokens, mod *Module, bot BotSummary, selected bool, activeChatKey string) {
	p := t.Palette
	botID := bot.ID
	rowBg := s.Transparent
	avatarBg := kit.Color(p.TextMain).Alpha(0.07)
	nameWeight := s.Medium
	if selected {
		nameWeight = s.Semibold
		rowBg = botSidebarActiveWash(p)
		avatarBg = kit.Color(p.TextMain).Alpha(0.11)
	}

	openBotHome := func() {
		mod.State.MarkPointerNav("bot:" + bot.ID)
		prevID := mod.State.SelectedBotID.Peek()
		mod.State.SelectedBotID.Set(bot.ID)
		mod.State.ChiefOfStaffOpen.Set(false)
		if prevID != bot.ID {
			mod.State.SettingsOpen.Set(false)
			mod.State.SettingsPage.Set("root")
			mod.State.ActiveItemID.Set("")
		}
		mod.actions().OpenBotHome(bot.ID)
	}
	openBotSettings := func(armDelete bool) {
		mod.State.SelectedBotID.Set(bot.ID)
		mod.State.ChiefOfStaffOpen.Set(false)
		mod.State.SettingsPage.Set("root")
		if armDelete {
			mod.State.PendingDeleteBotID.Set(bot.ID)
		} else {
			mod.State.PendingDeleteBotID.Set("")
		}
		mod.State.SettingsOpen.Set(true)
		mod.actions().OpenBotHome(bot.ID)
	}
	createNewSession := func() {
		mod.State.CollapsedBots.Set(bot.ID, false)
		mod.actions().CreateChat(bot.ID)
	}
	buildBotMenu := func(m *ui.Menu) {
		kit.MenuMotion(m)
		m.Item(t.T(i18n.KeyBotsNewSession)).OnClick(createNewSession)
		m.Item(t.T(i18n.KeyBotsOpenBotHome)).OnClick(openBotHome)
		m.Item(t.T(i18n.KeyBotsBotSettings2)).OnClick(func() { openBotSettings(false) })
		m.Separator()
		pauseLabel := t.T(i18n.KeyBotsPauseBot)
		if bot.Paused {
			pauseLabel = t.T(i18n.KeyBotsResumeBot)
		}
		m.Item(pauseLabel).OnClick(func() {
			mod.actions().ToggleBotPaused(bot.ID, !bot.Paused)
		})
		m.Separator()
		m.Item(t.T(i18n.KeyBotsDeleteBot)).Danger().OnClick(func() { openBotSettings(true) })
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
			s.Gap(5),
			s.Padding(0, 6),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			kit.HoverColorMotion(),
		}
		if !selected {
			headerAttrs = append(headerAttrs, s.Hover(s.Background(botSidebarHoverWash(p))))
		}
		ui.Row().Group().PopoverMenu(buildBotMenu).Style(headerAttrs...).Children(func() {
			if selected {
				ui.Box().IgnoreInput(true).Style(
					s.Position(s.Absolute),
					s.Insets(0),
					s.Radius(kit.RadiusSM),
					s.Background(rowBg),
					kit.BotsActiveSlideIf(mod.State.IsPointerNav("bot:"+botID)),
				)
			}
			toggleBtn := ui.Row().Role(ui.RoleButton).Label("Toggle bot "+bot.Name).Focusable().Style(
				s.Size(26),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(kit.RadiusSM),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.TextColor(kit.Color(p.TextSub)),
				s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08)), s.TextColor(kit.Color(p.TextMain))),
				s.Pressed(s.Scale(0.95)),
				kit.ButtonPressMotion(),
				kit.FocusRingShadow(t),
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

			nameBtn := ui.Row().Role(ui.RoleButton).Label("Open bot "+bot.Name).Focusable().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Height(s.Fill),
				s.Align(s.Center),
				s.Gap(7),
				s.Radius(kit.RadiusSM),
				s.Background(s.Transparent),
				s.BorderWidth(0),
				s.Pressed(s.Scale(0.985)),
				kit.ButtonPressMotion(),
				kit.FocusRingShadow(t),
				s.Cursor(s.CursorPointer),
			)
			nameBtn.OnClick(openBotHome)
			nameBtn.Children(func() {
				ui.Box().Style(
					s.Size(24),
					s.Radius(kit.RadiusSM),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(avatarBg),
					s.BorderWidth(0),
					s.TextColor(kit.Color(p.TextMain)),
					s.NoShrink(true),
				).Children(func() {
					icons.Render(icons.Agent, kit.IconSizeMicro)
				})
				ui.Text(bot.Name).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(nameWeight),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				if bot.Paused {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsPaused), Tone: kit.BadgeMuted})
				}
				if bot.UsageLimitStopped {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsUsageLimit2), Tone: kit.BadgeWarning})
				}
			})

			if bot.NeedsYouCount > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    t.Tf(i18n.KeyBotsDNeedsYou, bot.NeedsYouCount),
					Tone:    kit.BadgeWarning,
					Tabular: true,
				})
			}
			if bot.RunningCount > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens:  t,
					Text:    t.Tf(i18n.KeyCommonDRunning, bot.RunningCount),
					Tone:    kit.BadgeAccent,
					Tabular: true,
				})
			}

			botHeaderActionBtn(t, "New session "+bot.Name, t.T(i18n.KeyBotsNewSession), icons.Plus, createNewSession)
			botHeaderActionBtn(t, "Settings "+bot.Name, t.T(i18n.KeyBotsBotSettings2), icons.Settings, func() {
				openBotSettings(false)
			})
		})

		ui.Show(func() bool { return !mod.State.CollapsedBots.Has(botID) }, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Padding(1, 2, 2, 20),
				s.Gap(1),
				kit.CollapseMotion(),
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
						mod.State.MarkPointerNav("chat:" + chatKey)
						mod.actions().OpenChat(bot.ID, chatNode.ID)
					}
					isHomeChat := chatNode.IsDefault || chatID == "" || strings.EqualFold(chatID, "default")
					buildChatMenu := func(m *ui.Menu) {
						kit.MenuMotion(m)
						m.Item(t.T(i18n.KeyBotsOpenSession)).OnClick(openChat)
						if !isHomeChat {
							m.Separator()
							m.Item(t.T(i18n.KeyBotsDeleteSession)).Danger().OnClick(func() {
								mod.actions().DeleteChat(bot.ID, chatNode.ID)
							})
						}
					}
					renderBotBranchRow(
						t, mod, bot.ID, "Chat "+chatNode.Title, "", chatDisplay,
						activeChatKey != "" && activeChatKey == chatKey,
						mod.State.IsPointerNav("chat:"+chatKey),
						chatNode.NeedsYou, chatNode.Running, chatNode.Workers,
						openChat,
						buildChatMenu,
					)
				}
				for _, grp := range bot.Groups {
					groupNode := grp
					groupKey := "bot-" + bot.ID + "-group-" + strings.TrimSpace(groupNode.ID)
					renderBotBranchRow(
						t, mod, bot.ID, "Group "+groupNode.Name, t.T(i18n.KeyBotsGroup), groupNode.Name,
						activeChatKey != "" && activeChatKey == groupKey,
						mod.State.IsPointerNav("chat:"+groupKey),
						groupNode.NeedsYou, 0, groupNode.Workers,
						func() {
							mod.State.MarkPointerNav("chat:" + groupKey)
							mod.actions().OpenGroup(bot.ID, groupNode.ID)
						},
						nil,
					)
				}
			})
		})
	})
}

func botHeaderActionBtn(t kit.Tokens, label, tooltip, iconName string, onClick func()) {
	p := t.Palette
	btn := ui.Row().Role(ui.RoleButton).Label(label).Tooltip(tooltip).Focusable().Style(
		s.Size(26),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.TextColor(kit.Color(p.TextSub)),
		s.Opacity(0.75),
		s.GroupHover(s.Opacity(1)),
		s.GroupFocusWithin(s.Opacity(1)),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.08)), s.TextColor(kit.Color(p.TextMain)), s.Opacity(1)),
		kit.HoverOpacityMotion(),
		kit.FocusRingShadow(t),
		s.NoShrink(true),
	)
	btn.OnClick(onClick)
	btn.Children(func() {
		icons.Render(iconName, 15)
	})
}

func renderBotBranchRow(
	t kit.Tokens,
	mod *Module,
	botID, a11yLabel, prefixBadge, title string,
	active, slide bool,
	needsYou, running int,
	workers []BotWorkerNode,
	onClick func(),
	contextMenu func(m *ui.Menu),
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
		row := ui.Row().Role(ui.RoleButton).Label(a11yLabel).Focusable().Style(
			s.Position(s.Relative),
			s.Width(s.Fill),
			s.MinHeight(30),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(5, 6),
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
					kit.BotsActiveSlideIf(slide),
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
		s.Padding(3, 6, 3, 16),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Hover(s.Background(botSidebarHoverWash(p))),
	).Children(func() {
		renderWorkerStateDot(t, w.State)
		openTerm := ui.Row().Role(ui.RoleButton).Label("Open worker "+w.Title).Focusable().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Align(s.Center),
			s.Gap(6),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			kit.FocusRingShadow(t),
			s.Cursor(s.CursorPointer),
		)
		openTerm.OnClick(func() {
			mod.actions().OpenWorkerTerminal(botID, w.ID)
		})
		openTerm.Children(func() {
			ui.Text(w.Title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			worker := w
			ui.Show(func() bool { return workerMetaText(t, mod, worker) != "" }, func() {
				ui.Text(func() string { return workerMetaText(t, mod, worker) }).Style(
					s.Dynamic(func() s.Attr {
						return kit.MonoMicroAttrs(t, workerMetaText(t, mod, worker))
					}),
					s.TextColor(workerMetaColor(t, worker.State)),
					s.NoWrap(true),
				)
			})
		})

		if w.HasDiff {
			kit.IconButton(kit.IconButtonProps{
				Tokens:   t,
				Label:    "Diff " + w.Title,
				Tooltip:  t.T(i18n.KeyBotsOpenDiff),
				Size:     26,
				Icon:     icons.GitDiff,
				IconSize: kit.IconSizeMicro,
				OnClick: func() {
					mod.actions().OpenWorkerDiff(botID, w.ID)
				},
			})
		}
	})
}

func renderWorkerStateDot(t kit.Tokens, st WorkerState) {
	p := t.Palette
	attrs := []s.Attr{s.Size(8), s.Radius(kit.RadiusXS), s.NoShrink(true)}
	switch st {
	case WorkerRunning:
		attrs = append(attrs, s.Background(kit.AccentFill(p)))
	case WorkerNeedsYou:
		attrs = append(attrs, s.Background(kit.Color(p.StatusWarning)))
	case WorkerAskingBot:
		attrs = append(attrs, s.BorderWidth(1.5), s.BorderColor(kit.AccentFill(p)))
	case WorkerUnreachable:
		attrs = append(attrs, s.Background(kit.Color(p.TextSub)))
	case WorkerDone:
		attrs = append(attrs, s.Background(kit.Color(p.StatusGreen)))
	case WorkerFailed:
		attrs = append(attrs, s.Background(kit.Color(p.StatusError)))
	default:
		attrs = append(attrs, s.Background(kit.Color(p.TextSub)))
	}
	ui.Box().Style(attrs...)
}

func workerMetaText(t kit.Tokens, mod *Module, w BotWorkerNode) string {
	switch w.State {
	case WorkerNeedsYou:
		return t.T(i18n.KeyCommonNeedsYou)
	case WorkerAskingBot:
		return t.T(i18n.KeyBotsAskingBot)
	case WorkerUnreachable:
		return t.T(i18n.KeyBotsUnreachable)
	case WorkerFailed:
		if strings.TrimSpace(w.Note) != "" {
			return w.Note
		}
		return t.T(i18n.KeyCommonFailed)
	case WorkerDone:
		if !w.StartedAt.IsZero() && !w.SettledAt.IsZero() {
			return FormatElapsed(w.StartedAt, w.SettledAt)
		}
		return t.T(i18n.KeyCommonDone)
	default:
		if w.UsageLimitStopped {
			return t.T(i18n.KeyBotsUsageLimit)
		}
		if !w.StartedAt.IsZero() {
			return FormatElapsed(w.StartedAt, mod.State.NowTick.Get())
		}
		return t.T(i18n.KeyTabsRunning)
	}
}

func workerMetaColor(t kit.Tokens, st WorkerState) s.Color {
	p := t.Palette
	switch st {
	case WorkerNeedsYou:
		return kit.Color(theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface1, theme.MinContrastText))
	case WorkerFailed:
		return kit.Color(theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Surface1, theme.MinContrastText))
	case WorkerDone:
		return kit.Color(theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface1, theme.MinContrastText))
	case WorkerRunning, WorkerAskingBot:
		return kit.Color(theme.ForegroundColorWithMinimumContrast(p.UIAccentFill(), p.Surface1, theme.MinContrastText))
	default:
		return kit.Color(p.TextSub)
	}
}
