package bots

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// SettingsProps configures the single-column Bot Settings drill-in view.
type SettingsProps struct {
	Tokens kit.Tokens
	Module *Module
}

// SettingsView renders the Bot Settings drill-in covering Agent/Model,
// Permissions, CLI home overrides, allow_worker_approvals, Look-Around,
// Memory Upkeep (Tidy-Up & Skill Learning), Soul, Memory + History/Undo,
// Tools (MCP + OAuth), Skills (own + linked), and Pause/Delete.
func SettingsView(props SettingsProps) ui.Element {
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

	initData := mod.State.Settings.Peek()
	confirmDelete := ui.NewSignal(false)
	modelSig := ui.NewSignal(initData.Model)
	codexSig := ui.NewSignal(initData.CodexHome)
	piSig := ui.NewSignal(initData.PiAgentDir)
	gemSig := ui.NewSignal(initData.GeminiDir)
	soulSig := ui.NewSignal(initData.SoulText)
	lastSynced := initData
	rollback := &settingsRollbackState{}

	ui.WatchFunc(mod.State.Settings.Get, func(data, _ BotSettingsData) {
		rollback.onSettingsChanged(data)
		if data.BotID != lastSynced.BotID {
			modelSig.Set(data.Model)
			codexSig.Set(data.CodexHome)
			piSig.Set(data.PiAgentDir)
			gemSig.Set(data.GeminiDir)
			soulSig.Set(data.SoulText)
			confirmDelete.Set(false)
			lastSynced = data
			return
		}
		syncDraftField(modelSig, lastSynced.Model, data.Model)
		syncDraftField(codexSig, lastSynced.CodexHome, data.CodexHome)
		syncDraftField(piSig, lastSynced.PiAgentDir, data.PiAgentDir)
		syncDraftField(gemSig, lastSynced.GeminiDir, data.GeminiDir)
		syncDraftField(soulSig, lastSynced.SoulText, data.SoulText)
		lastSynced = data
	}, nil)

	ui.Watch(mod.State.Notice.Get, func(notice, _ string) {
		rollback.maybeRollback(mod, notice)
	})

	root := ui.Column().Role(ui.RoleRegion).Label("Bot settings view").Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Background(kit.Color(p.Raw.Background)),
	)

	root.Children(func() {
		ui.Dynamic(func() {
			page := mod.State.SettingsPage.Get()
			data := mod.State.Settings.Get()

			botsPanelHeader(t, func() {
				backLbl := "Back"
				if page == "root" {
					backLbl = "Done"
				}
				actionChip(t, backLbl, "Back from bot settings", false, false, func() {
					confirmDelete.Set(false)
					if page != "root" {
						mod.State.SettingsPage.Set("root")
						return
					}
					mod.State.SettingsOpen.Set(false)
				})
				title := "Bot Settings"
				if page != "root" {
					title = settingsPageTitle(page)
				} else if data.Name != "" {
					title = data.Name + " Settings"
				}
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
			})

			body := ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Padding(pad*1.5),
				s.Gap(pad),
				s.Overflow(s.Scroll),
			)
			body.Children(func() {
				switch page {
				case "agent":
					renderSettingsAgentPage(t, mod, rollback, data, modelSig)
				case "permissions":
					renderSettingsPermissionsPage(t, mod, rollback, data)
				case "cli-homes":
					renderSettingsCLIHomesPage(t, mod, rollback, codexSig, piSig, gemSig)
				case "soul":
					renderSettingsSoulPage(t, mod, rollback, soulSig)
				case "memory":
					renderSettingsMemoryPage(t, mod, data)
				case "tools":
					renderSettingsToolsPage(t, mod, data)
				case "skills":
					renderSettingsSkillsPage(t, mod, data)
				default:
					renderSettingsRootPage(t, mod, rollback, data, confirmDelete)
				}
			})
		})
	})

	return root
}

func syncDraftField(sig *ui.Signal[string], prev, cur string) {
	if sig.Peek() == prev && cur != prev {
		sig.Set(cur)
	}
}

type settingsRollbackState struct {
	active            bool
	expectingOwnFlush bool
	botID             string
	kind              string
	prev              BotSettingsData
	next              BotSettingsData
}

func (r *settingsRollbackState) apply(
	mod *Module,
	kind string,
	mutate func(*BotSettingsData),
	dispatch func(BotSettingsData),
) {
	prev := mod.State.Settings.Peek()
	next := prev
	mutate(&next)
	r.active = true
	r.expectingOwnFlush = true
	r.botID = prev.BotID
	r.kind = kind
	r.prev = prev
	r.next = next
	if isSettingsFailureNotice(kind, mod.State.Notice.Peek()) {
		mod.State.Notice.Set("")
	}
	mod.State.Settings.Set(next)
	if dispatch != nil {
		dispatch(next)
	}
	r.maybeRollback(mod, mod.State.Notice.Peek())
}

func (r *settingsRollbackState) onSettingsChanged(data BotSettingsData) {
	if !r.active {
		return
	}
	if r.expectingOwnFlush && sameEditableSettings(data, r.next) {
		r.expectingOwnFlush = false
		return
	}
	r.active = false
	r.expectingOwnFlush = false
}

func (r *settingsRollbackState) maybeRollback(mod *Module, notice string) {
	if !r.active || !isSettingsFailureNotice(r.kind, notice) {
		return
	}
	cur := mod.State.Settings.Peek()
	r.active = false
	r.expectingOwnFlush = false
	if cur.BotID != r.botID {
		return
	}
	mod.State.Settings.Set(r.prev)
}

func isSettingsFailureNotice(kind, notice string) bool {
	n := strings.TrimSpace(notice)
	switch kind {
	case "pause":
		return strings.HasPrefix(n, "Pause toggle failed:")
	case "save":
		return strings.HasPrefix(n, "Save failed:")
	default:
		return false
	}
}

func sameEditableSettings(a, b BotSettingsData) bool {
	return a.BotID == b.BotID &&
		a.Name == b.Name &&
		a.Agent == b.Agent &&
		a.Model == b.Model &&
		a.PermissionMode == b.PermissionMode &&
		a.CodexHome == b.CodexHome &&
		a.PiAgentDir == b.PiAgentDir &&
		a.GeminiDir == b.GeminiDir &&
		a.AllowWorkerApprovals == b.AllowWorkerApprovals &&
		a.LookAroundEnabled == b.LookAroundEnabled &&
		a.LookAroundSchedule == b.LookAroundSchedule &&
		a.TidyUpEnabled == b.TidyUpEnabled &&
		a.SkillLearningEnabled == b.SkillLearningEnabled &&
		a.SoulText == b.SoulText &&
		a.Paused == b.Paused
}

func updateBotSettings(mod *Module, rollback *settingsRollbackState, mutate func(*BotSettingsData)) {
	rollback.apply(mod, "save", mutate, func(next BotSettingsData) {
		if mod.Actions != nil {
			mod.Actions.SaveBotSettings(next)
		}
	})
}

func settingsToggle(
	mod *Module,
	rollback *settingsRollbackState,
	initial bool,
	label string,
	apply func(*BotSettingsData, bool),
) {
	sig := ui.NewSignal(initial)
	ui.Toggle(sig, label).OnChange(func() {
		v := sig.Peek()
		updateBotSettings(mod, rollback, func(next *BotSettingsData) {
			apply(next, v)
		})
	})
}

func renderSettingsRootPage(
	t kit.Tokens,
	mod *Module,
	rollback *settingsRollbackState,
	data BotSettingsData,
	confirmDelete *ui.Signal[bool],
) {
	p := t.Palette
	pad := float32(t.Ruler.PanelRadius)

	settingsRow(t, "Agent & Model", strings.TrimSpace(data.Agent+" / "+data.Model), func() {
		mod.State.SettingsPage.Set("agent")
	})
	permSummary := data.PermissionMode
	if data.AllowWorkerApprovals {
		permSummary += " · worker approvals on"
	}
	settingsRow(t, "Permissions & Worker Approvals", permSummary, func() {
		mod.State.SettingsPage.Set("permissions")
	})
	settingsRow(t, "CLI Home Overrides", cliHomesSummary(data), func() {
		mod.State.SettingsPage.Set("cli-homes")
	})

	ui.Column().Style(botsCardAttrs(t, s.Padding(pad), s.Gap(8))...).Children(func() {
		ui.Text("Autonomy & Upkeep").Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)
		settingsToggle(mod, rollback, data.AllowWorkerApprovals, "Allow worker approvals (L1/L2 single-use only)", func(d *BotSettingsData, v bool) {
			d.AllowWorkerApprovals = v
		})
		settingsToggle(mod, rollback, data.LookAroundEnabled, "Look-Around (read-only periodic scan)", func(d *BotSettingsData, v bool) {
			d.LookAroundEnabled = v
		})
		settingsToggle(mod, rollback, data.TidyUpEnabled, "Nightly Memory Tidy-Up (tool-free JSON ops)", func(d *BotSettingsData, v bool) {
			d.TidyUpEnabled = v
		})
		settingsToggle(mod, rollback, data.SkillLearningEnabled, "Auto-draft SKILL.md proposals (Needs you approval)", func(d *BotSettingsData, v bool) {
			d.SkillLearningEnabled = v
		})
	})

	settingsRow(t, "Soul", "Quick edit SOUL.md", func() {
		mod.State.SettingsPage.Set("soul")
	})
	settingsRow(
		t,
		"Memory & History",
		fmt.Sprintf("%d topic files · %d history", data.MemoryTopicsCount, len(data.MemoryHistory)),
		func() { mod.State.SettingsPage.Set("memory") },
	)
	settingsRow(t, "Tools (MCP & OAuth)", pluralCount(len(data.Tools), "tool", "tools"), func() {
		mod.State.SettingsPage.Set("tools")
	})
	settingsRow(
		t,
		"Skills",
		fmt.Sprintf("%d own · %d linked", len(data.OwnSkills), len(data.LinkedSkills)),
		func() { mod.State.SettingsPage.Set("skills") },
	)

	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Padding(6, 0)).Children(func() {
		pauseLbl := "Pause bot"
		if data.Paused {
			pauseLbl = "Resume bot"
		}
		actionChip(t, pauseLbl, "Toggle pause bot", false, false, func() {
			rollback.apply(mod, "pause", func(next *BotSettingsData) {
				next.Paused = !next.Paused
			}, func(next BotSettingsData) {
				if mod.Actions != nil {
					mod.Actions.ToggleBotPaused(next.BotID, next.Paused)
				}
			})
		})
		ui.Spacer()
		ui.Show(confirmDelete, func() {
			actionChip(t, "Confirm delete", "Confirm delete bot", false, true, func() {
				confirmDelete.Set(false)
				if mod.Actions != nil {
					mod.Actions.DeleteBot(data.BotID)
				}
			})
			actionChip(t, "Cancel", "Cancel delete bot", false, false, func() {
				confirmDelete.Set(false)
			})
		}, func() {
			actionChip(t, "Delete bot", "Delete bot", false, true, func() {
				confirmDelete.Set(true)
			})
		})
	})
}

func renderSettingsAgentPage(
	t kit.Tokens,
	mod *Module,
	rollback *settingsRollbackState,
	data BotSettingsData,
	modelSig *ui.Signal[string],
) {
	p := t.Palette

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("Agent CLI").Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
		ui.Row().Style(s.Wrap(true), s.Gap(6)).Children(func() {
			for _, ag := range []string{"codex", "pi", "agy", "claude"} {
				choice := ag
				actionChip(t, choice, "Select agent "+choice, data.Agent == choice, false, func() {
					updateBotSettings(mod, rollback, func(next *BotSettingsData) {
						next.Agent = choice
					})
				})
			}
		})
		ui.Text("Model override").Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
		ui.TextInput(modelSig).Placeholder("Leave blank for CLI default").Label("Bot model").Style(
			botsInputAttrs(t, kit.ApplyUIFont(t.UIFont), kit.Color(p.Surface1), 5)...,
		)
		actionChip(t, "Save model", "Save bot model", true, false, func() {
			updateBotSettings(mod, rollback, func(next *BotSettingsData) {
				next.Model = strings.TrimSpace(modelSig.Peek())
				modelSig.Set(next.Model)
			})
		})
	})
}

func renderSettingsPermissionsPage(t kit.Tokens, mod *Module, rollback *settingsRollbackState, data BotSettingsData) {
	p := t.Palette

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("Execution Permission Mode").Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
		ui.Row().Style(s.Wrap(true), s.Gap(6)).Children(func() {
			for _, mode := range []string{"ask", "accept-edits", "auto", "full-access", "own"} {
				m := mode
				actionChip(t, m, "Permission "+m, data.PermissionMode == m, false, func() {
					updateBotSettings(mod, rollback, func(next *BotSettingsData) {
						next.PermissionMode = m
					})
				})
			}
		})
		settingsToggle(
			mod,
			rollback,
			data.AllowWorkerApprovals,
			"Allow bot to approve own workers (L1/L2 allow-once only)",
			func(d *BotSettingsData, v bool) {
				d.AllowWorkerApprovals = v
			},
		)
		ui.Text("Human questions and Level L3 actions always require explicit owner approval.").Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
	})
}

func renderSettingsCLIHomesPage(
	t kit.Tokens,
	mod *Module,
	rollback *settingsRollbackState,
	codexSig, piSig, gemSig *ui.Signal[string],
) {
	p := t.Palette

	field := func(lbl, access, ph string, sig *ui.Signal[string]) {
		ui.Text(lbl).Style(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)), s.TextColor(kit.Color(p.TextSub)))
		ui.TextInput(sig).Placeholder(ph).Label(access).Style(
			botsInputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont), kit.Color(p.Surface1), 5)...,
		)
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("Optional CLI home directory overrides (uses current local CLI login; no account swapping).").Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		field("CODEX_HOME", "Codex home override", "Default CLI home", codexSig)
		field("PI_CODING_AGENT_DIR", "Pi agent dir override", "Default Pi dir", piSig)
		field("Antigravity --gemini-dir", "Gemini dir override", "Default Antigravity dir", gemSig)
		actionChip(t, "Save overrides", "Save CLI home overrides", true, false, func() {
			updateBotSettings(mod, rollback, func(next *BotSettingsData) {
				next.CodexHome = strings.TrimSpace(codexSig.Peek())
				next.PiAgentDir = strings.TrimSpace(piSig.Peek())
				next.GeminiDir = strings.TrimSpace(gemSig.Peek())
				codexSig.Set(next.CodexHome)
				piSig.Set(next.PiAgentDir)
				gemSig.Set(next.GeminiDir)
			})
		})
	})
}

func renderSettingsSoulPage(t kit.Tokens, mod *Module, rollback *settingsRollbackState, soulSig *ui.Signal[string]) {
	p := t.Palette

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("SOUL.md quick edit").Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
		ui.TextArea(soulSig).Lines(6, 14).Label("Soul editor").Style(
			botsInputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont), kit.Color(p.Surface1), 6)...,
		)
		actionChip(t, "Save Soul", "Save soul text", true, false, func() {
			updateBotSettings(mod, rollback, func(next *BotSettingsData) {
				next.SoulText = soulSig.Peek()
			})
		})
	})
}

func renderSettingsMemoryPage(t kit.Tokens, mod *Module, data BotSettingsData) {
	p := t.Palette
	pad := float32(t.Ruler.PanelRadius)

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("MEMORY.md").Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Semibold), s.TextColor(kit.Color(p.TextMain)))
		ui.Box().Style(botsCardAttrs(t, s.MaxHeight(160), s.Overflow(s.Scroll), s.Padding(pad))...).Children(func() {
			txt := data.MemoryText
			if strings.TrimSpace(txt) == "" {
				txt = "(Empty MEMORY.md)"
			}
			ui.Text(txt).Style(kit.ApplyTerminalFont(t.TerminalFont), s.TextColor(kit.Color(p.TextMain)))
		})

		ui.Text("Memory History").Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Semibold), s.TextColor(kit.Color(p.TextMain)))
		for _, ent := range data.MemoryHistory {
			e := ent
			ui.Row().Style(botsCardAttrs(t, s.Align(s.Center), s.Gap(6), s.Padding(5, 8))...).Children(func() {
				kit.Badge(kit.BadgeProps{Tokens: t, Text: fmt.Sprintf("v%d", e.Version), Tone: kit.BadgeMuted})
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(e.Summary).Style(kit.ApplyUIFont(t.UIFont), s.TextColor(kit.Color(p.TextMain)), s.SingleLine(true))
					ui.Text(e.AuthorKind+" · "+e.CreatedAt).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
				if e.CanUndo {
					actionChip(t, "Undo", "Undo memory "+e.ID, false, false, func() {
						if mod.Actions != nil {
							mod.Actions.UndoMemoryEntry(data.BotID, e.ID)
						}
					})
				}
			})
		}
	})
}

func renderSettingsToolsPage(t kit.Tokens, mod *Module, data BotSettingsData) {
	p := t.Palette
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		if len(data.Tools) == 0 {
			ui.Text("No MCP tools configured.").Style(kit.ApplyUIFont(t.UIFont), s.TextColor(kit.Color(p.TextSub)))
			return
		}
		for _, tl := range data.Tools {
			tool := tl
			ui.Row().Style(botsCardAttrs(t, s.Align(s.Center), s.Gap(6), s.Padding(6, 8))...).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(tool.Name).Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
					ui.Text(tool.URL).Style(
						kit.ApplyTerminalFont(t.TerminalFont),
						s.TextColor(kit.Color(p.TextSub)),
						s.SingleLine(true),
					)
				})
				tone := kit.BadgeMuted
				lbl := tool.StatusLabel
				if tool.Connected {
					tone = kit.BadgeSuccess
					if lbl == "" {
						lbl = "Connected"
					}
				} else if lbl == "" {
					lbl = "Disconnected"
				}
				kit.Badge(kit.BadgeProps{Tokens: t, Text: lbl, Tone: tone})
				if strings.EqualFold(tool.AuthKind, "oauth") {
					actionChip(t, "Connect", "Connect OAuth "+tool.ID, true, false, func() {
						if mod.Actions != nil {
							mod.Actions.ConnectToolOAuth(data.BotID, tool.ID)
						}
					})
				}
				actionChip(t, "Remove", "Remove tool "+tool.ID, false, true, func() {
					if mod.Actions != nil {
						mod.Actions.RemoveTool(data.BotID, tool.ID)
					}
				})
			})
		}
	})
}

func renderSettingsSkillsPage(t kit.Tokens, mod *Module, data BotSettingsData) {
	p := t.Palette
	renderGroup := func(title string, skills []BotSkillEntry) {
		ui.Text(title).Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Semibold), s.TextColor(kit.Color(p.TextMain)))
		if len(skills) == 0 {
			ui.Text("None").Style(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)), s.TextColor(kit.Color(p.TextSub)))
			return
		}
		for _, sk := range skills {
			ui.Row().Style(botsCardAttrs(t, s.Align(s.Center), s.Gap(6), s.Padding(5, 8))...).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(sk.Name).Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
					if sk.Description != "" {
						ui.Text(sk.Description).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					}
				})
				if sk.Linked {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Linked", Tone: kit.BadgeMuted})
				} else {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Own", Tone: kit.BadgeAccent})
				}
			})
		}
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		renderGroup("Own Skills", data.OwnSkills)
		renderGroup("Linked Skills", data.LinkedSkills)
	})
}

func settingsRow(t kit.Tokens, title, value string, onClick func()) {
	p := t.Palette
	row := ui.Row().Role(ui.RoleButton).Label("Settings " + title).Focusable().Style(
		botsCardAttrs(
			t,
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(7, 10),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.Surface2))),
		)...,
	)
	row.OnClick(onClick)
	row.Children(func() {
		ui.Text(title).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
		)
		if value != "" {
			ui.Text(value).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}
	})
}

func settingsPageTitle(page string) string {
	switch page {
	case "agent":
		return "Agent & Model"
	case "permissions":
		return "Permissions"
	case "cli-homes":
		return "CLI Home Overrides"
	case "soul":
		return "Soul"
	case "memory":
		return "Memory & History"
	case "tools":
		return "Tools (MCP & OAuth)"
	case "skills":
		return "Skills"
	default:
		return "Bot Settings"
	}
}

func cliHomesSummary(d BotSettingsData) string {
	n := 0
	if d.CodexHome != "" {
		n++
	}
	if d.PiAgentDir != "" {
		n++
	}
	if d.GeminiDir != "" {
		n++
	}
	if n == 0 {
		return "Defaults"
	}
	return fmt.Sprintf("%d custom", n)
}
