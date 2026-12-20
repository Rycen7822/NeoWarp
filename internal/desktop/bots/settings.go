package bots

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type SettingsProps struct {
	Tokens  kit.Tokens
	Module  *Module
	OnClose func()
}

// SettingsView renders the Bot Settings drill-in covering Agent/Model,
// Permissions, CLI home overrides, allow_worker_approvals, Look-Around,
// Memory Upkeep (Tidy-Up & Skill Learning), Soul, Memory + History/Undo,
// Tools (MCP + OAuth), Skills (own + linked), and Pause/Delete.
func SettingsView(props SettingsProps) ui.Element {
	t, mod := bindView(props.Tokens, props.Module)
	p := t.Palette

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

			botsPanelHeader(t, func() {
				if page != "root" {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.L("Back", "返回"),
						Label:    "Back from bot settings",
						Icon:     icons.ChevronLeft,
						IconSize: 15,
						Variant:  kit.ButtonGhost,
						Compact:  true,
						OnClick: func() {
							confirmDelete.Set(false)
							mod.State.SettingsPage.Set("root")
						},
					})
				} else if props.OnClose != nil {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.L("Back", "返回"),
						Label:    "Back to bot home",
						Icon:     icons.ChevronLeft,
						IconSize: 15,
						Variant:  kit.ButtonGhost,
						Compact:  true,
						OnClick: func() {
							confirmDelete.Set(false)
							mod.State.SettingsOpen.Set(false)
						},
					})
				} else {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.L("Done", "完成"),
						Label:   "Back from bot settings",
						Variant: kit.ButtonGhost,
						Compact: true,
						OnClick: func() {
							confirmDelete.Set(false)
							mod.State.SettingsOpen.Set(false)
						},
					})
				}
				ui.Text(func() string {
					if page != "root" {
						return settingsPageTitle(t, page)
					}
					if name := mod.State.Settings.Get().Name; name != "" {
						return t.Lf("%s Settings", "%s 设置", name)
					}
					return t.L("Bot Settings", "Bot 设置")
				}).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
				)
				renderPanelCloseButton(t, props.OnClose)
			})

			body := ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Padding(20, 22),
				s.Gap(16),
				s.Overflow(s.Scroll),
				kit.ContentFadeMotion(),
			)
			body.Children(func() {
				ui.Dynamic(func() {
					data := mod.State.Settings.Get()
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
						renderSettingsSkillsPage(t, data)
					default:
						renderSettingsRootPage(t, mod, rollback, data, confirmDelete)
					}
				})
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
		return strings.HasPrefix(n, "Pause toggle failed:") || strings.HasPrefix(n, "暂停切换失败：")
	case "save":
		return strings.HasPrefix(n, "Save failed:") || strings.HasPrefix(n, "保存失败：")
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
		mod.actions().SaveBotSettings(next)
	})
}

type (
	botToggleTrackMatch string
	botToggleThumbMatch string
)

func settingsToggleRow(
	t kit.Tokens,
	mod *Module,
	rollback *settingsRollbackState,
	initial, grouped, groupedDivider bool,
	a11yLabel, title, desc string,
	apply func(*BotSettingsData, bool),
) {
	p := t.Palette
	r := t.Ruler
	sep := float32(r.PanelSeparatorWidth)
	trackBg := kit.Color(p.Surface3)
	trackBorder := kit.Color(p.TextHint).Alpha(0.75)
	thumbBg := kit.ControlThumb(p)
	thumbBorder := s.Transparent
	if p.Raw.IsLight {
		thumbBorder = kit.Color(p.TextHint).Alpha(0.75)
	}
	thumbAlign := s.Start
	if initial {
		trackBg = kit.AccentFill(p)
		trackBorder = s.Transparent
		thumbBg = kit.AccentOnFill(p)
		thumbBorder = s.Transparent
		thumbAlign = s.End
	}
	padV, padH := float32(8), float32(8)
	if grouped {
		padV, padH = 9, 10
	}
	rowAttrs := []s.Attr{
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(12),
		s.Padding(padV, padH),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
		s.Pressed(s.Scale(0.985)),
		kit.ButtonPressMotion(),
		kit.FocusRingShadow(t),
	}
	row := ui.Row().Role(ui.RoleToggleButton).Label(a11yLabel).Focusable().Style(rowAttrs...)
	row.OnClick(func() {
		nextVal := !initial
		updateBotSettings(mod, rollback, func(next *BotSettingsData) {
			apply(next, nextVal)
		})
	})
	row.Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
			)
			if desc != "" {
				ui.Text(desc).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
					s.TextColor(kit.Color(p.TextSub)),
				)
			}
		})
		trackAttrs := []s.Attr{
			s.Width(40),
			s.Height(22),
			s.NoShrink(true),
			s.Radius(11),
			s.Padding(2),
			s.Align(s.Center),
			s.Justify(thumbAlign),
			s.Background(trackBg),
			s.BorderWidth(sep),
			s.BorderColor(trackBorder),
		}
		thumbAttrs := []s.Attr{
			s.Width(16),
			s.Height(16),
			s.Radius(8),
			s.Background(thumbBg),
			s.BorderWidth(sep),
			s.BorderColor(thumbBorder),
		}
		if a11yLabel != "" {
			trackAttrs = append(trackAttrs, kit.MatchedSlideNoPose(botToggleTrackMatch(a11yLabel)))
			thumbAttrs = append(thumbAttrs, kit.MatchedSlide(botToggleThumbMatch(a11yLabel)))
		}
		ui.Row().Style(trackAttrs...).Children(func() {
			ui.Box().Style(thumbAttrs...)
		})
	})
	if grouped && groupedDivider {
		botsRowDivider(t)
	}
}

func settingsGroupCard(t kit.Tokens, heading string, content func()) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		if heading != "" {
			kit.MicroLabel(t, heading)
		}
		ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(content)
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
	sep := float32(t.Ruler.PanelSeparatorWidth)

	agentSummary := botAgentDisplayName(data.Agent)
	if model := strings.TrimSpace(data.Model); model != "" {
		agentSummary += " \u00b7 " + model
	} else if agentSummary != "" {
		agentSummary += t.L(" \u00b7 Default", " \u00b7 默认")
	}
	permSummary := botPermDisplayName(t, data.PermissionMode)
	if data.AllowWorkerApprovals {
		permSummary += t.L(" \u00b7 worker approvals on", " \u00b7 已开启子代理审批")
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(18)).Children(func() {
		settingsGroupCard(t, t.L("Model & Access", "模型与权限"), func() {
			settingsRow(t, "Agent & Model", t.L("Agent & Model", "智能体与模型"), agentSummary, false, func() {
				mod.State.SettingsPage.Set("agent")
			})
			settingsRow(t, "Permissions & Worker Approvals", t.L("Permissions & Worker Approvals", "权限与子代理审批"), permSummary, false, func() {
				mod.State.SettingsPage.Set("permissions")
			})
			settingsRow(t, "CLI Home Overrides", t.L("CLI Home Overrides", "CLI 主目录覆盖"), cliHomesSummary(t, data), true, func() {
				mod.State.SettingsPage.Set("cli-homes")
			})
		})

		settingsGroupCard(t, t.L("Autonomy & Upkeep", "自治与维护"), func() {
			settingsToggleRow(
				t, mod, rollback, data.AllowWorkerApprovals, true, true,
				"Allow worker approvals (L1/L2 single-use only)",
				t.L("Allow worker approvals", "允许子代理审批"),
				t.L("Permit single-use approval prompts for worker tasks.", "允许对子代理任务触发单次审批提示。"),
				func(d *BotSettingsData, v bool) { d.AllowWorkerApprovals = v },
			)
			settingsToggleRow(
				t, mod, rollback, data.LookAroundEnabled, true, true,
				"Look-Around (read-only periodic scan)",
				t.L("Periodic workspace scan", "定期工作区巡检"),
				t.L("Read-only background check for actionable items.", "在后台只读扫描可执行的待办事项。"),
				func(d *BotSettingsData, v bool) { d.LookAroundEnabled = v },
			)
			settingsToggleRow(
				t, mod, rollback, data.TidyUpEnabled, true, true,
				"Nightly Memory Tidy-Up (tool-free JSON ops)",
				t.L("Nightly memory tidy-up", "夜间记忆整理"),
				t.L("Organize saved notes automatically overnight.", "在夜间自动归档和整理已保存的记忆笔记。"),
				func(d *BotSettingsData, v bool) { d.TidyUpEnabled = v },
			)
			settingsToggleRow(
				t, mod, rollback, data.SkillLearningEnabled, true, false,
				"Auto-draft SKILL.md proposals (Needs you approval)",
				t.L("Suggest reusable skills", "推荐可复用技能"),
				t.L("Draft skill proposals for your review before saving.", "起草技能提案供你审核后再保存。"),
				func(d *BotSettingsData, v bool) { d.SkillLearningEnabled = v },
			)
		})

		settingsGroupCard(t, t.L("Knowledge & Capabilities", "知识与能力"), func() {
			settingsRow(t, "Soul", t.L("Soul", "人设 (Soul)"), t.L("Quick edit SOUL.md", "快捷编辑 SOUL.md"), false, func() {
				mod.State.SettingsPage.Set("soul")
			})
			settingsRow(
				t,
				"Memory & History",
				t.L("Memory & History", "记忆与历史"),
				t.Lf("%d topic files \u00b7 %d history", "%d 个主题文件 \u00b7 %d 条历史", data.MemoryTopicsCount, len(data.MemoryHistory)),
				false,
				func() { mod.State.SettingsPage.Set("memory") },
			)
			toolSummary := pluralCount(len(data.Tools), "tool", "tools")
			if t.IsZH() {
				toolSummary = fmt.Sprintf("%d 个工具", len(data.Tools))
			}
			settingsRow(t, "Tools (MCP & OAuth)", t.L("Tools (MCP & OAuth)", "工具（MCP 与 OAuth）"), toolSummary, false, func() {
				mod.State.SettingsPage.Set("tools")
			})
			settingsRow(
				t,
				"Skills",
				t.L("Skills", "技能"),
				t.Lf("%d own \u00b7 %d linked", "%d 个自有 \u00b7 %d 个关联", len(data.OwnSkills), len(data.LinkedSkills)),
				true,
				func() { mod.State.SettingsPage.Set("skills") },
			)
		})

		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(16, 0, 4, 0),
			s.BorderWidth(sep, 0, 0, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			pauseLbl := t.L("Pause bot", "暂停 Bot")
			if data.Paused {
				pauseLbl = t.L("Resume bot", "恢复 Bot")
			}
			actionButton(t, pauseLbl, "Toggle pause bot", chipNeutral, func() {
				rollback.apply(mod, "pause", func(next *BotSettingsData) {
					next.Paused = !next.Paused
				}, func(next BotSettingsData) {
					mod.actions().ToggleBotPaused(next.BotID, next.Paused)
				})
			})
			ui.Spacer()
			ui.Show(confirmDelete, func() {
				actionButton(t, t.L("Confirm delete", "确认删除"), "Confirm delete bot", chipDanger, func() {
					confirmDelete.Set(false)
					mod.actions().DeleteBot(data.BotID)
				})
				actionButton(t, t.L("Cancel", "取消"), "Cancel delete bot", chipNeutral, func() {
					confirmDelete.Set(false)
				})
			}, func() {
				actionButton(t, t.L("Delete bot", "删除 Bot"), "Delete bot", chipDanger, func() {
					confirmDelete.Set(true)
				})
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

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.L("Agent CLI", "智能体 CLI"))
			opts := make([]kit.SegmentedOption, 0, len(botAgentChoices))
			for _, ag := range botAgentChoices {
				opts = append(opts, kit.SegmentedOption{
					ID:    ag,
					Label: botAgentDisplayName(ag),
					A11y:  "Select agent " + ag,
					Icon:  botAgentIconName(ag),
				})
			}
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   t,
				Label:    "Bot agent CLI",
				Selected: data.Agent,
				Options:  opts,
				OnSelect: func(choice string) {
					updateBotSettings(mod, rollback, func(next *BotSettingsData) {
						next.Agent = choice
					})
				},
			})
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.L("Model override", "覆盖模型"))
			ui.TextInput(modelSig).Placeholder(t.L("Leave blank for CLI default", "留空使用 CLI 默认模型")).Label("Bot model").Style(
				kit.InputAttrs(t, s.Background(kit.Color(p.Surface1)))...,
			)
			ui.Text(t.L("Leave blank to use the selected CLI's default model.", "留空则使用所选 CLI 的默认模型。")).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
			actionButton(t, t.L("Save model", "保存模型"), "Save bot model", chipPrimary, func() {
				updateBotSettings(mod, rollback, func(next *BotSettingsData) {
					next.Model = strings.TrimSpace(modelSig.Peek())
					modelSig.Set(next.Model)
				})
			})
		})
	})
}

func renderSettingsPermissionsPage(t kit.Tokens, mod *Module, rollback *settingsRollbackState, data BotSettingsData) {
	p := t.Palette

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.L("Execution permission mode", "执行权限模式"))
			permOpts := make([]kit.SegmentedOption, 0, 5)
			for _, m := range []string{"ask", "accept-edits", "auto", "full-access", "own"} {
				permOpts = append(permOpts, kit.SegmentedOption{ID: m, Label: botPermDisplayName(t, m), A11y: "Permission " + m})
			}
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   t,
				Label:    "Bot permission mode",
				Selected: data.PermissionMode,
				Options:  permOpts,
				OnSelect: func(m string) {
					updateBotSettings(mod, rollback, func(next *BotSettingsData) {
						next.PermissionMode = m
					})
				},
			})
		})

		ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(func() {
			settingsToggleRow(
				t,
				mod,
				rollback,
				data.AllowWorkerApprovals,
				true,
				false,
				"Allow bot to approve own workers (L1/L2 allow-once only)",
				t.L("Allow bot to approve own workers", "允许 Bot 批准自身子代理"),
				t.L("Single-use approval for standard worker actions only.", "仅针对常规子代理操作提供单次批准。"),
				func(d *BotSettingsData, v bool) {
					d.AllowWorkerApprovals = v
				},
			)
		})

		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(9, 12),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.TextMain).Alpha(0.045)),
			s.BorderWidth(0),
		).Children(func() {
			ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
				icons.Render(icons.Warning, kit.IconSizeControl)
			})
			ui.Text(t.L(
				"Human questions and Level L3 actions always require explicit owner approval.",
				"人工提问与 L3 高风险操作始终需要你本人明确批准。",
			)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
				s.Grow(1),
				s.MinWidth(0),
			)
		})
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
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, lbl)
			ui.TextInput(sig).Placeholder(ph).Label(access).Style(
				kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont), s.Background(kit.Color(p.Surface1)))...,
			)
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
		ui.Text(t.L(
			"Optional CLI home directory overrides (uses current local CLI login; no account swapping).",
			"可选的 CLI 主目录覆盖（沿用当前本地 CLI 登录态，不切换账号）。",
		)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		field("Codex (CODEX_HOME)", "Codex home override", t.L("Default CLI home", "默认 CLI 主目录"), codexSig)
		field("Pi (PI_CODING_AGENT_DIR)", "Pi agent dir override", t.L("Default Pi dir", "默认 Pi 目录"), piSig)
		field("Antigravity (--gemini-dir)", "Gemini dir override", t.L("Default Antigravity dir", "默认 Antigravity 目录"), gemSig)
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
			actionButton(t, t.L("Save overrides", "保存覆盖"), "Save CLI home overrides", chipPrimary, func() {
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
	})
}

func renderSettingsSoulPage(t kit.Tokens, mod *Module, rollback *settingsRollbackState, soulSig *ui.Signal[string]) {
	p := t.Palette

	ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.L("SOUL.md quick edit", "快捷编辑 SOUL.md"))
			ui.Text(t.L("Defines this bot's persona, priorities, and working style.", "定义该 Bot 的角色定位、优先级与工作风格。")).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			ui.TextArea(soulSig).Lines(6, 14).Label("Soul editor").Style(
				botsInputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont), kit.Color(p.Surface1), 7)...,
			)
		})
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
			actionButton(t, t.L("Save Soul", "保存 Soul"), "Save soul text", chipPrimary, func() {
				updateBotSettings(mod, rollback, func(next *BotSettingsData) {
					next.SoulText = soulSig.Peek()
				})
			})
		})
	})
}

func renderSettingsMemoryPage(t kit.Tokens, mod *Module, data BotSettingsData) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	ui.Column().Style(s.Width(s.Fill), s.Gap(18)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			kit.MicroLabel(t, "MEMORY.md")
			ui.Box().Style(
				s.Width(s.Fill),
				s.MaxHeight(250),
				s.Overflow(s.Scroll),
				s.Padding(12, 14),
				s.Radius(kit.RadiusMD),
				s.Background(kit.Color(p.Surface1)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				txt := data.MemoryText
				if strings.TrimSpace(txt) == "" {
					txt = t.L("(Empty MEMORY.md)", "（MEMORY.md 为空）")
				}
				ui.Text(txt).Style(kit.ApplyTerminalFont(t.TerminalFont), s.TextColor(kit.Color(p.TextMain)))
			})
		})

		ui.Column().Style(botsSectionDividerAttrs(t, 8)...).Children(func() {
			kit.MicroLabel(t, t.L("Memory History", "记忆历史"))
			if len(data.MemoryHistory) == 0 {
				kit.EmptyState(kit.EmptyStateProps{
					Tokens:      t,
					Icon:        icons.History,
					Title:       t.L("No memory history yet", "暂无记忆历史"),
					Description: t.L("Memory edits and tidy-ups appear here with one-click undo.", "记忆编辑与整理记录会显示在此，并支持一键撤销。"),
					Centered:    true,
				})
				return
			}
			ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(func() {
				for idx, ent := range data.MemoryHistory {
					e := ent
					meta := strings.TrimSpace(e.AuthorKind)
					if ts := strings.TrimSpace(e.CreatedAt); ts != "" {
						if meta != "" {
							meta += " \u00b7 " + ts
						} else {
							meta = ts
						}
					}
					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(8),
						s.Padding(8, 10),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
					).Children(func() {
						kit.Badge(kit.BadgeProps{
							Tokens:  t,
							Text:    fmt.Sprintf("v%d", e.Version),
							Tone:    kit.BadgeMuted,
							Tabular: true,
						})
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							ui.Text(e.Summary).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							if meta != "" {
								ui.Text(meta).Style(
									monoSummaryAttrs(t, meta),
									s.TextColor(kit.Color(p.TextSub)),
									s.SingleLine(true),
								)
							}
						})
						if e.CanUndo {
							actionChip(t, t.L("Undo", "撤销"), "Undo memory "+e.ID, chipNeutral, func() {
								mod.actions().UndoMemoryEntry(data.BotID, e.ID)
							})
						}
					})
					if idx+1 < len(data.MemoryHistory) {
						botsRowDivider(t)
					}
				}
			})
		})
	})
}

func renderSettingsToolsPage(t kit.Tokens, mod *Module, data BotSettingsData) {
	p := t.Palette
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		if len(data.Tools) == 0 {
			kit.EmptyState(kit.EmptyStateProps{
				Tokens:      t,
				Icon:        icons.Settings,
				Title:       t.L("No tools connected", "暂未连接工具"),
				Description: t.L("No MCP tools configured for this bot yet.", "尚未为此 Bot 配置任何 MCP 工具。"),
				Centered:    true,
			})
			return
		}
		kit.MicroLabel(t, t.L("Connected tools", "已连接工具"))
		ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(func() {
			for idx, tl := range data.Tools {
				tool := tl
				ui.Row().Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Gap(8),
					s.Padding(8, 10),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
				).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text(tool.Name).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.TextMain)),
						)
						ui.Text(tool.URL).Style(
							kit.MonoMicroAttrs(t, tool.URL),
							s.TextColor(kit.Color(p.TextSub)),
							s.SingleLine(true),
						)
					})
					tone := kit.BadgeMuted
					lbl := tool.StatusLabel
					if tool.Connected {
						tone = kit.BadgeSuccess
						if lbl == "" {
							lbl = t.L("Connected", "已连接")
						}
					} else if lbl == "" {
						lbl = t.L("Disconnected", "未连接")
					}
					kit.Badge(kit.BadgeProps{Tokens: t, Text: lbl, Tone: tone})
					if strings.EqualFold(tool.AuthKind, "oauth") {
						actionButton(t, t.L("Connect", "连接"), "Connect OAuth "+tool.ID, chipPrimary, func() {
							mod.actions().ConnectToolOAuth(data.BotID, tool.ID)
						})
					}
					actionButton(t, t.L("Remove", "移除"), "Remove tool "+tool.ID, chipDanger, func() {
						mod.actions().RemoveTool(data.BotID, tool.ID)
					})
				})
				if idx+1 < len(data.Tools) {
					botsRowDivider(t)
				}
			}
		})
	})
}

func renderSettingsSkillsPage(t kit.Tokens, data BotSettingsData) {
	p := t.Palette
	renderGroup := func(title string, skills []BotSkillEntry, divider bool) {
		colAttrs := []s.Attr{s.Width(s.Fill), s.Gap(8)}
		if divider {
			colAttrs = botsSectionDividerAttrs(t, 8)
		}
		ui.Column().Style(colAttrs...).Children(func() {
			kit.MicroLabel(t, title)
			if len(skills) == 0 {
				ui.Text(t.L("None", "无")).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
				return
			}
			ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(func() {
				for idx, sk := range skills {
					ui.Row().Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(8),
						s.Padding(8, 10),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
					).Children(func() {
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							ui.Text(sk.Name).Style(
								kit.MonoMicroAttrs(t, sk.Name),
								s.TextColor(kit.Color(p.TextMain)),
							)
							if sk.Description != "" {
								ui.Text(sk.Description).Style(
									kit.ApplyUIFont(t.UIFont),
									s.FontSize(kit.CompactFontSize(t.UIFont)),
									s.TextColor(kit.Color(p.TextSub)),
								)
							}
						})
						if sk.Linked {
							kit.Badge(kit.BadgeProps{Tokens: t, Text: t.L("Linked", "已关联"), Tone: kit.BadgeMuted})
						} else {
							kit.Badge(kit.BadgeProps{Tokens: t, Text: t.L("Own", "自有"), Tone: kit.BadgeAccent})
						}
					})
					if idx+1 < len(skills) {
						botsRowDivider(t)
					}
				}
			})
		})
	}
	if len(data.OwnSkills) == 0 && len(data.LinkedSkills) == 0 {
		kit.EmptyState(kit.EmptyStateProps{
			Tokens:      t,
			Icon:        icons.Agent,
			Title:       t.L("No skills installed", "暂未安装技能"),
			Description: t.L("Skills added or approved for this bot appear here.", "为此 Bot 添加或批准的技能将显示在此处。"),
			Centered:    true,
		})
		return
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(18)).Children(func() {
		renderGroup(t.L("Own Skills", "自有技能"), data.OwnSkills, false)
		renderGroup(t.L("Linked Skills", "关联技能"), data.LinkedSkills, true)
	})
}

func settingsRow(t kit.Tokens, a11yTitle, title, value string, isLast bool, onClick func()) {
	p := t.Palette
	row := ui.Row().Role(ui.RoleButton).Label("Settings "+a11yTitle).Focusable().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(9, 10),
		s.Radius(kit.RadiusSM),
		s.Background(s.Transparent),
		s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
		s.Pressed(s.Scale(0.985)),
		kit.ButtonPressMotion(),
		kit.FocusRingShadow(t),
	)
	row.OnClick(onClick)
	row.Children(func() {
		ui.Text(title).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.TextMain)),
			s.Grow(1),
			s.MinWidth(0),
		)
		if value != "" {
			ui.Text(value).Style(
				monoSummaryAttrs(t, value),
				s.TextColor(kit.Color(p.TextSub)),
				s.NoWrap(true),
			)
		}
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.ChevronRight, 15)
		})
	})
	if !isLast {
		botsRowDivider(t)
	}
}

func botPermDisplayName(t kit.Tokens, mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "ask":
		return t.L("Ask", "询问")
	case "accept-edits":
		return t.L("Accept edits", "自动接受编辑")
	case "auto":
		return t.L("Auto", "自动")
	case "full-access":
		return t.L("Full access", "完全权限")
	case "own":
		return t.L("Own", "仅限当前工作区")
	default:
		return mode
	}
}

func settingsPageTitle(t kit.Tokens, page string) string {
	switch page {
	case "agent":
		return t.L("Agent & Model", "智能体与模型")
	case "permissions":
		return t.L("Permissions", "权限")
	case "cli-homes":
		return t.L("CLI Home Overrides", "CLI 主目录覆盖")
	case "soul":
		return t.L("Soul", "人设 (Soul)")
	case "memory":
		return t.L("Memory & History", "记忆与历史")
	case "tools":
		return t.L("Tools (MCP & OAuth)", "工具（MCP 与 OAuth）")
	case "skills":
		return t.L("Skills", "技能")
	default:
		return t.L("Bot Settings", "Bot 设置")
	}
}

func cliHomesSummary(t kit.Tokens, d BotSettingsData) string {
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
		return t.L("Defaults", "默认")
	}
	return t.Lf("%d custom", "%d 项自定义", n)
}
