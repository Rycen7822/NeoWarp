package bots

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type SidebarProps struct {
	Tokens     kit.Tokens
	Module     *Module
	OnCollapse func()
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
			s.Height(28),
			s.NoShrink(true),
			s.Align(s.Center),
			s.Padding(0, 0, 0, 4),
			s.Gap(2),
		).Children(func() {
			if props.OnCollapse != nil {
				ui.ButtonBase().Label("Collapse Bots").OnClick(props.OnCollapse).Style(
					s.Align(s.Center),
					s.Gap(4),
					s.Padding(2, 4),
					s.Radius(4),
					s.Hover(s.Background(kit.Color(p.Surface2))),
					kit.FocusRing(t),
					s.Cursor(s.CursorPointer),
				).Children(func() {
					ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
						icons.Render(icons.ChevronDown, 11)
					})
					ui.Text("Bots").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
			} else {
				ui.Text("Bots").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
			ui.Spacer()
			sidebarIconBtn(t, "Open Chief of Staff", "Digest", icons.Inbox, func() {
				mod.State.ChiefOfStaffOpen.Set(true)
				mod.actions().OpenChiefOfStaff()
			})
			sidebarIconBtn(t, "Create new bot", "New bot", icons.Plus, func() {
				mod.State.WizardOpen.Set(true)
				mod.actions().OpenNewBotWizard()
			})
		})

		ui.Dynamic(func() {
			botsList := mod.State.Bots.Get()
			selectedID := mod.State.SelectedBotID.Get()
			if len(botsList) == 0 {
				ui.Text("No bots yet").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.Padding(2, 8, 4, 8),
				)
				return
			}
			for _, b := range botsList {
				renderBotTreeSection(t, mod, b, b.ID == selectedID)
			}
		})
	})

	return root
}

func sidebarIconBtn(t kit.Tokens, label, tooltip, iconName string, onClick func()) {
	p := t.Palette
	ui.Row().
		Focusable().
		Role(ui.RoleButton).
		Label(label).
		Tooltip(tooltip).
		Style(
			s.Size(22),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(4),
			s.Cursor(s.CursorPointer),
			s.TextColor(kit.Color(p.TextSub)),
			s.Hover(s.Background(kit.Color(p.Surface2)), s.TextColor(kit.Color(p.TextMain))),
			kit.FocusRing(t),
			s.NoShrink(true),
		).
		OnClick(onClick).
		Children(func() {
			icons.Render(iconName, 13)
		})
}

func renderBotTreeSection(t kit.Tokens, mod *Module, bot BotSummary, selected bool) {
	p := t.Palette
	collapsed := mod.State.CollapsedBots.Has(bot.ID)
	bg := s.Transparent
	if selected {
		bg = kit.Color(p.Surface2)
	}

	ui.Column().Role(ui.RoleGroup).Label("Bot "+bot.Name).Style(
		s.Width(s.Fill),
		s.Gap(2),
		s.Padding(3, 4),
		s.Radius(6),
		s.Background(bg),
	).Children(func() {
		ui.Row().Group().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(5),
			s.Padding(2, 4),
			s.Radius(5),
			s.Hover(s.Background(kit.Color(p.Surface2))),
		).Children(func() {
			toggleBtn := ui.Row().Role(ui.RoleButton).Label("Toggle bot "+bot.Name).Focusable().Style(
				s.Align(s.Center),
				s.Padding(2),
				s.TextColor(kit.Color(p.TextSub)),
				s.Cursor(s.CursorPointer),
			)
			toggleBtn.OnClick(func() {
				mod.State.CollapsedBots.Toggle(bot.ID)
			})
			toggleBtn.Children(func() {
				if collapsed {
					icons.Render(icons.ChevronRight, 11)
				} else {
					icons.Render(icons.ChevronDown, 11)
				}
			})

			nameBtn := ui.Row().Role(ui.RoleButton).Label("Open bot "+bot.Name).Focusable().Style(
				s.Grow(1),
				s.MinWidth(0),
				s.Align(s.Center),
				s.Gap(6),
				s.Cursor(s.CursorPointer),
			)
			nameBtn.OnClick(func() {
				prevID := mod.State.SelectedBotID.Peek()
				mod.State.SelectedBotID.Set(bot.ID)
				mod.State.ChiefOfStaffOpen.Set(false)
				if prevID != bot.ID {
					mod.State.SettingsOpen.Set(false)
					mod.State.SettingsPage.Set("root")
					mod.State.ActiveItemID.Set("")
				}
				mod.actions().OpenBotHome(bot.ID)
			})
			nameBtn.Children(func() {
				ui.Box().Style(
					s.Size(20),
					s.Radius(5),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Background(kit.Color(p.Surface3)),
					s.TextColor(kit.Color(p.TextMain)),
					s.NoShrink(true),
				).Children(func() {
					icons.Render(icons.Agent, 12)
				})
				ui.Text(bot.Name).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				if bot.Paused {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Paused", Tone: kit.BadgeMuted})
				}
				if bot.UsageLimitStopped {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Usage limit", Tone: kit.BadgeWarning})
				}
			})

			if bot.NeedsYouCount > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   fmt.Sprintf("%d needs you", bot.NeedsYouCount),
					Tone:   kit.BadgeWarning,
				})
			}
			if bot.RunningCount > 0 {
				kit.Badge(kit.BadgeProps{
					Tokens: t,
					Text:   fmt.Sprintf("%d running", bot.RunningCount),
					Tone:   kit.BadgeAccent,
				})
			}

			gearBtn := ui.Row().Role(ui.RoleButton).Label("Settings "+bot.Name).Focusable().Style(
				s.Size(20),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Radius(4),
				s.Cursor(s.CursorPointer),
				s.TextColor(kit.Color(p.TextSub)),
				s.Hover(s.Background(kit.Color(p.Surface3)), s.TextColor(kit.Color(p.TextMain))),
				kit.FocusRing(t),
			)
			gearBtn.OnClick(func() {
				mod.State.SelectedBotID.Set(bot.ID)
				mod.State.ChiefOfStaffOpen.Set(false)
				mod.State.SettingsPage.Set("root")
				mod.State.SettingsOpen.Set(true)
				mod.actions().OpenBotHome(bot.ID)
			})
			gearBtn.Children(func() {
				icons.Render(icons.Settings, 12)
			})
		})

		if collapsed {
			return
		}

		ui.Column().Style(s.Width(s.Fill), s.Padding(2, 0, 0, 14), s.Gap(3)).Children(func() {
			for _, ch := range bot.Chats {
				chatNode := ch
				renderBotBranchRow(
					t, mod, bot.ID, "Chat "+chatNode.Title, "", chatNode.Title,
					chatNode.NeedsYou, chatNode.Running, chatNode.Workers,
					func() {
						mod.actions().OpenChat(bot.ID, chatNode.ID)
					},
				)
			}
			for _, grp := range bot.Groups {
				groupNode := grp
				renderBotBranchRow(
					t, mod, bot.ID, "Group "+groupNode.Name, "Group", groupNode.Name,
					groupNode.NeedsYou, 0, groupNode.Workers,
					func() {
						mod.actions().OpenGroup(bot.ID, groupNode.ID)
					},
				)
			}
		})
	})
}

func renderBotBranchRow(
	t kit.Tokens,
	mod *Module,
	botID, a11yLabel, prefixBadge, title string,
	needsYou, running int,
	workers []BotWorkerNode,
	onClick func(),
) {
	p := t.Palette
	r := t.Ruler
	ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
		row := ui.Row().Role(ui.RoleButton).Label(a11yLabel).Focusable().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(3, 6),
			s.Radius(float32(r.ControlRadius)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
		)
		row.OnClick(onClick)
		row.Children(func() {
			if prefixBadge != "" {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: prefixBadge, Tone: kit.BadgeMuted})
			}
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			if needsYou > 0 {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", needsYou), Tone: kit.BadgeWarning})
			}
			if running > 0 {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", running), Tone: kit.BadgeAccent})
			}
		})

		for _, w := range workers {
			renderWorkerRow(t, mod, botID, w)
		}
	})
}

func renderWorkerRow(t kit.Tokens, mod *Module, botID string, w BotWorkerNode) {
	p := t.Palette
	r := t.Ruler
	ui.Row().Role(ui.RoleGroup).Label("Worker "+w.Title).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(6),
		s.Padding(2, 6, 2, 16),
		s.Radius(float32(r.ControlRadius)),
		s.Hover(s.Background(kit.Color(p.Surface3))),
	).Children(func() {
		renderWorkerStateDot(t, w.State)
		openTerm := ui.Row().Role(ui.RoleButton).Label("Open worker "+w.Title).Focusable().Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Align(s.Center),
			s.Gap(6),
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
			meta := workerMetaText(mod, w)
			if meta != "" {
				ui.Text(meta).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(workerMetaColor(t, w.State)),
					s.NoWrap(true),
				)
			}
		})

		if w.HasDiff {
			diffBtn := ui.Row().Role(ui.RoleButton).Label("Diff "+w.Title).Focusable().Style(
				s.Padding(2, 4),
				s.Radius(float32(r.ControlRadius)),
				s.Cursor(s.CursorPointer),
				s.Hover(s.Background(kit.Color(p.Surface2))),
			)
			diffBtn.OnClick(func() {
				mod.actions().OpenWorkerDiff(botID, w.ID)
			})
			diffBtn.Children(func() {
				icons.Render(icons.GitDiff, 12)
			})
		}
	})
}

func renderWorkerStateDot(t kit.Tokens, st WorkerState) {
	p := t.Palette
	attrs := []s.Attr{s.Width(8), s.Height(8), s.Radius(4)}
	switch st {
	case WorkerRunning:
		attrs = append(attrs, s.Background(kit.Color(p.Raw.Accent)))
	case WorkerNeedsYou:
		attrs = append(attrs, s.Background(kit.Color(p.StatusWarning)))
	case WorkerAskingBot:
		attrs = append(attrs, s.BorderWidth(1.5), s.BorderColor(kit.Color(p.Raw.Accent)))
	case WorkerUnreachable:
		attrs = append(attrs, s.Background(kit.Color(p.TextHint)))
	case WorkerDone:
		attrs = append(attrs, s.Background(kit.Color(p.StatusGreen)))
	case WorkerFailed:
		attrs = append(attrs, s.Background(kit.Color(p.StatusError)))
	default:
		attrs = append(attrs, s.Background(kit.Color(p.TextSub)))
	}
	ui.Box().Style(attrs...)
}

func workerMetaText(mod *Module, w BotWorkerNode) string {
	switch w.State {
	case WorkerNeedsYou:
		return "Needs you"
	case WorkerAskingBot:
		return "Asking bot"
	case WorkerUnreachable:
		return "Unreachable"
	case WorkerFailed:
		if strings.TrimSpace(w.Note) != "" {
			return w.Note
		}
		return "Failed"
	case WorkerDone:
		if !w.StartedAt.IsZero() && !w.SettledAt.IsZero() {
			return FormatElapsed(w.StartedAt, w.SettledAt)
		}
		return "Done"
	default:
		if w.UsageLimitStopped {
			return "Usage limit"
		}
		if !w.StartedAt.IsZero() {
			return FormatElapsed(w.StartedAt, mod.State.NowTick.Get())
		}
		return "Running"
	}
}

func workerMetaColor(t kit.Tokens, st WorkerState) s.Color {
	p := t.Palette
	switch st {
	case WorkerNeedsYou:
		return kit.Color(p.StatusWarning)
	case WorkerFailed:
		return kit.Color(p.StatusError)
	case WorkerDone:
		return kit.Color(p.StatusGreen)
	case WorkerRunning, WorkerAskingBot:
		return kit.Color(p.Raw.Accent.Solid())
	default:
		return kit.Color(p.TextHint)
	}
}
