package bots

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// SidebarProps configures the left-sidebar Bots collapsible tree.
type SidebarProps struct {
	Tokens kit.Tokens
	Module *Module
}

// SidebarView renders the nested Bot -> Chats / Local Groups -> Workers tree
// with live counters, usage-limit badges, 6-state worker dots, and elapsed times.
func SidebarView(props SidebarProps) ui.Element {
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

	root := ui.Column().Role(ui.RoleRegion).Label("Bots sidebar").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Gap(6),
		s.Padding(pad),
		s.Background(kit.Color(p.Surface1)),
		s.Overflow(s.Scroll),
	)

	root.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			icons.Render(icons.Agent, 14)
			ui.Text("Bots").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
			ui.Spacer()
			actionChip(t, "Digest", "Open Chief of Staff", false, false, func() {
				mod.State.ChiefOfStaffOpen.Set(true)
				if mod.Actions != nil {
					mod.Actions.OpenChiefOfStaff()
				}
			})
			actionChip(t, "+ New", "Create new bot", true, false, func() {
				mod.State.WizardOpen.Set(true)
				if mod.Actions != nil {
					mod.Actions.OpenNewBotWizard()
				}
			})
		})

		ui.Dynamic(func() {
			botsList := mod.State.Bots.Get()
			selectedID := mod.State.SelectedBotID.Get()
			if len(botsList) == 0 {
				ui.Text("No bots configured yet.").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.Padding(8, 4),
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

func renderBotTreeSection(t kit.Tokens, mod *Module, bot BotSummary, selected bool) {
	p := t.Palette
	r := t.Ruler
	collapsed := mod.State.CollapsedBots.Has(bot.ID)
	bg := p.Raw.Background
	if selected {
		bg = p.Surface2
	}

	ui.Column().Role(ui.RoleGroup).Label("Bot "+bot.Name).Style(
		s.Width(s.Fill),
		s.Gap(4),
		s.Padding(6),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(bg)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			toggleBtn := ui.Row().Role(ui.RoleButton).Label("Toggle bot "+bot.Name).Focusable().Style(
				s.Align(s.Center),
				s.Padding(2),
				s.Cursor(s.CursorPointer),
			)
			toggleBtn.OnClick(func() {
				mod.State.CollapsedBots.Toggle(bot.ID)
			})
			toggleBtn.Children(func() {
				if collapsed {
					icons.Render(icons.ChevronRight, 12)
				} else {
					icons.Render(icons.ChevronDown, 12)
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
				if mod.Actions != nil {
					mod.Actions.OpenBotHome(bot.ID)
				}
			})
			nameBtn.Children(func() {
				ui.Text(bot.Name).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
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
		})

		if collapsed {
			return
		}

		ui.Column().Style(s.Width(s.Fill), s.Padding(2, 0, 0, 14), s.Gap(3)).Children(func() {
			for _, ch := range bot.Chats {
				renderBotChatRow(t, mod, bot.ID, ch)
			}
			for _, grp := range bot.Groups {
				renderBotGroupRow(t, mod, bot.ID, grp)
			}
		})
	})
}

func renderBotChatRow(t kit.Tokens, mod *Module, botID string, ch BotChatNode) {
	p := t.Palette
	r := t.Ruler
	ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
		row := ui.Row().Role(ui.RoleButton).Label("Chat "+ch.Title).Focusable().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(3, 6),
			s.Radius(float32(r.ControlRadius)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
		)
		row.OnClick(func() {
			if mod.Actions != nil {
				mod.Actions.OpenChat(botID, ch.ID)
			}
		})
		row.Children(func() {
			ui.Text(ch.Title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			if ch.NeedsYou > 0 {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", ch.NeedsYou), Tone: kit.BadgeWarning})
			}
			if ch.Running > 0 {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", ch.Running), Tone: kit.BadgeAccent})
			}
		})

		for _, w := range ch.Workers {
			renderWorkerRow(t, mod, botID, w)
		}
	})
}

func renderBotGroupRow(t kit.Tokens, mod *Module, botID string, grp BotGroupNode) {
	p := t.Palette
	r := t.Ruler
	ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
		row := ui.Row().Role(ui.RoleButton).Label("Group "+grp.Name).Focusable().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(6),
			s.Padding(3, 6),
			s.Radius(float32(r.ControlRadius)),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface3))),
		)
		row.OnClick(func() {
			if mod.Actions != nil {
				mod.Actions.OpenGroup(botID, grp.ID)
			}
		})
		row.Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: "Group", Tone: kit.BadgeMuted})
			ui.Text(grp.Name).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			if grp.NeedsYou > 0 {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("%d", grp.NeedsYou), Tone: kit.BadgeWarning})
			}
		})

		for _, w := range grp.Workers {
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
			if mod.Actions != nil {
				mod.Actions.OpenWorkerTerminal(botID, w.ID)
			}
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
				if mod.Actions != nil {
					mod.Actions.OpenWorkerDiff(botID, w.ID)
				}
			})
			diffBtn.Children(func() {
				icons.Render(icons.GitDiff, 12)
			})
		}
	})
}

func renderWorkerStateDot(t kit.Tokens, st WorkerState) {
	p := t.Palette
	switch st {
	case WorkerRunning:
		ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(kit.Color(p.Raw.Accent)))
	case WorkerNeedsYou:
		ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(kit.Color(p.StatusWarning)))
	case WorkerAskingBot:
		ui.Box().Style(
			s.Width(8),
			s.Height(8),
			s.Radius(4),
			s.BorderWidth(1.5),
			s.BorderColor(kit.Color(p.Raw.Accent)),
		)
	case WorkerUnreachable:
		ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(kit.Color(p.TextHint)))
	case WorkerDone:
		ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(kit.Color(p.StatusGreen)))
	case WorkerFailed:
		ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(kit.Color(p.StatusError)))
	default:
		ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(kit.Color(p.TextSub)))
	}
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
