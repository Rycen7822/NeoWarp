package bots

import (
	"fmt"
	"slices"
	"strings"

	corebots "github.com/Rycen7822/NeoWarp/core/bots"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type SettingsProps struct {
	Tokens  kit.Tokens
	Module  *Module
	OnClose func()
}

func SettingsView(props SettingsProps) ui.Element {
	t, mod := bindView(props.Tokens, props.Module)
	p := t.Palette

	initData := mod.State.Settings.Peek()
	nameSig := ui.NewSignal(initData.Name)
	agentSig := ui.NewSignal(initData.Agent)
	modelSig := ui.NewSignal(initData.Model)
	effortSig := ui.NewSignal(initData.Effort)
	envSig := ui.NewSignal(initData.EnvID)
	workingDirSig := ui.NewSignal(initData.WorkingDir)
	runtimeEnvSig := ui.NewSignal(initData.RuntimeEnv)
	customRuntimeSig := ui.NewSignal(false)
	aguiEndpointSig := ui.NewSignal(initData.AGUIEndpoint)
	aguiHeaderSig := ui.NewSignal(initData.AGUIAuthHeader)
	aguiTokenSig := ui.NewSignal("")
	aguiClearTokenSig := ui.NewSignal(false)
	codexSig := ui.NewSignal(initData.CodexHome)
	piSig := ui.NewSignal(initData.PiAgentDir)
	claudeSig := ui.NewSignal(initData.ClaudeConfigDir)
	gemSig := ui.NewSignal(initData.GeminiDir)
	soulSig := ui.NewSignal(initData.SoulText)
	lastSynced := initData
	rollback := &settingsRollbackState{}

	resetDrafts := func(data BotSettingsData) {
		nameSig.Set(data.Name)
		agentSig.Set(data.Agent)
		modelSig.Set(data.Model)
		effortSig.Set(data.Effort)
		envSig.Set(data.EnvID)
		workingDirSig.Set(data.WorkingDir)
		runtimeEnvSig.Set(data.RuntimeEnv)
		customRuntimeSig.Set(false)
		aguiEndpointSig.Set(data.AGUIEndpoint)
		aguiHeaderSig.Set(data.AGUIAuthHeader)
		aguiTokenSig.Set("")
		aguiClearTokenSig.Set(false)
		codexSig.Set(data.CodexHome)
		piSig.Set(data.PiAgentDir)
		claudeSig.Set(data.ClaudeConfigDir)
		gemSig.Set(data.GeminiDir)
		soulSig.Set(data.SoulText)
	}

	ui.WatchFunc(mod.State.Settings.Get, func(data, _ BotSettingsData) {
		rollback.onSettingsChanged(data)
		if data.BotID != lastSynced.BotID {
			resetDrafts(data)
			lastSynced = data
			return
		}
		syncDraftField(nameSig, lastSynced.Name, data.Name)
		syncDraftField(agentSig, lastSynced.Agent, data.Agent)
		syncDraftField(modelSig, lastSynced.Model, data.Model)
		syncDraftField(effortSig, lastSynced.Effort, data.Effort)
		syncDraftField(envSig, lastSynced.EnvID, data.EnvID)
		syncDraftField(workingDirSig, lastSynced.WorkingDir, data.WorkingDir)
		syncDraftField(runtimeEnvSig, lastSynced.RuntimeEnv, data.RuntimeEnv)
		syncDraftField(aguiEndpointSig, lastSynced.AGUIEndpoint, data.AGUIEndpoint)
		syncDraftField(aguiHeaderSig, lastSynced.AGUIAuthHeader, data.AGUIAuthHeader)
		if data.AGUIHasAuthToken != lastSynced.AGUIHasAuthToken {
			aguiTokenSig.Set("")
			aguiClearTokenSig.Set(false)
		}
		syncDraftField(codexSig, lastSynced.CodexHome, data.CodexHome)
		syncDraftField(piSig, lastSynced.PiAgentDir, data.PiAgentDir)
		syncDraftField(claudeSig, lastSynced.ClaudeConfigDir, data.ClaudeConfigDir)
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
			selectedID := mod.State.SelectedBotID.Get()
			loading := mod.State.SettingsLoading.Get() || (selectedID != "" && data.BotID != "" && data.BotID != selectedID)

			botsPanelHeader(t, func() {
				if page != "root" {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyCommonBack),
						Label:    "Back from bot settings",
						Icon:     icons.ChevronLeft,
						IconSize: 15,
						Variant:  kit.ButtonGhost,
						Compact:  true,
						OnClick: func() {
							resetDrafts(mod.State.Settings.Peek())
							mod.State.SettingsPage.Set("root")
						},
					})
				} else {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyCommonBack),
						Label:    "Back to bot home",
						Icon:     icons.ChevronLeft,
						IconSize: 15,
						Variant:  kit.ButtonGhost,
						Compact:  true,
						OnClick: func() {
							resetDrafts(mod.State.Settings.Peek())
							mod.State.SettingsOpen.Set(false)
						},
					})
				}
				title := settingsPageTitle(t, page)
				if page == "root" && strings.TrimSpace(data.Name) != "" && !loading {
					title = t.Tf(i18n.KeyBotsSSettings, data.Name)
				}
				ui.Text(title).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
					s.Grow(1),
					s.MinWidth(0),
				)
				if props.OnClose != nil {
					renderPanelCloseButton(t, func() {
						resetDrafts(mod.State.Settings.Peek())
						mod.State.SettingsOpen.Set(false)
						mod.State.SettingsPage.Set("root")
						props.OnClose()
					})
				}
			})

			ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.MinHeight(0),
				s.Padding(18, 20),
				s.Gap(14),
				s.Overflow(s.Scroll),
			).Children(func() {
				renderBotNoticeBanner(t, mod)
				if loading {
					ui.Text(t.T(i18n.KeyCommonLoading)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
					return
				}
				switch page {
				case "agent":
					renderSettingsAgentPage(
						t, mod, rollback, data,
						agentSig, modelSig, effortSig,
						aguiEndpointSig, aguiHeaderSig, aguiTokenSig, aguiClearTokenSig,
					)
				case "environment":
					renderSettingsEnvironmentPage(
						t, mod, rollback, data,
						envSig, workingDirSig, runtimeEnvSig, customRuntimeSig,
					)
				case "permissions":
					renderSettingsPermissionsPage(t, mod, rollback, data)
				case "cli-homes":
					renderSettingsCLIHomesPage(t, mod, rollback, data, codexSig, piSig, claudeSig, gemSig)
				case "soul":
					renderSettingsSoulPage(t, mod, rollback, data, soulSig)
				case "memory":
					renderSettingsMemoryPage(t, mod, data)
				case "tools":
					renderSettingsToolsPage(t, mod, data)
				case "skills":
					renderSettingsSkillsPage(t, data)
				default:
					renderSettingsRootPage(t, mod, rollback, data, nameSig)
				}
			})
		})
	})

	return root
}

func syncDraftField(sig *ui.Signal[string], prevSynced, nextSynced string) {
	if sig.Peek() == prevSynced {
		sig.Set(nextSynced)
	}
}

type settingsRollbackState struct {
	pending       bool
	kind          string
	prev          BotSettingsData
	expected      BotSettingsData
	expectedSaved bool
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
	r.pending = true
	r.kind = kind
	r.prev = prev
	r.expected = next
	r.expectedSaved = true
	mod.State.Notice.Set("")
	mod.State.Settings.Set(next)
	dispatch(next)
	if notice := mod.State.Notice.Peek(); notice != "" {
		r.maybeRollback(mod, notice)
	}
}

func (r *settingsRollbackState) onSettingsChanged(cur BotSettingsData) {
	if !r.pending {
		return
	}
	if r.expectedSaved {
		r.expectedSaved = false
		return
	}
	if cur.BotID != r.prev.BotID || botSettingsScalarEqual(cur, r.expected) {
		r.pending = false
	}
}

func (r *settingsRollbackState) maybeRollback(mod *Module, notice string) {
	if !r.pending || !isSettingsFailureNotice(r.kind, notice) {
		return
	}
	prev := r.prev
	r.pending = false
	if mod.State.Settings.Peek().BotID == prev.BotID {
		mod.State.Settings.Set(prev)
	}
}

func isSettingsFailureNotice(kind, notice string) bool {
	if notice == "" {
		return false
	}
	key := i18n.KeyShellSaveFailed
	if kind == "pause" {
		key = i18n.KeyShellPauseToggleFailed
	}
	for _, loc := range i18n.SupportedLocales() {
		if pfx := i18n.T(loc, key); pfx != "" && strings.HasPrefix(notice, pfx) {
			return true
		}
	}
	return false
}

func botSettingsScalarEqual(a, b BotSettingsData) bool {
	return a.BotID == b.BotID &&
		a.Folder == b.Folder &&
		a.Name == b.Name &&
		a.Agent == b.Agent &&
		a.Model == b.Model &&
		a.Effort == b.Effort &&
		a.EnvID == b.EnvID &&
		a.WorkingDir == b.WorkingDir &&
		a.RuntimeEnv == b.RuntimeEnv &&
		a.PermissionMode == b.PermissionMode &&
		a.CodexHome == b.CodexHome &&
		a.PiAgentDir == b.PiAgentDir &&
		a.ClaudeConfigDir == b.ClaudeConfigDir &&
		a.GeminiDir == b.GeminiDir &&
		a.AGUIEndpoint == b.AGUIEndpoint &&
		a.AGUIAuthHeader == b.AGUIAuthHeader &&
		a.AGUIHasAuthToken == b.AGUIHasAuthToken &&
		a.AllowWorkerApprovals == b.AllowWorkerApprovals &&
		a.LookAroundEnabled == b.LookAroundEnabled &&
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

func botToggleTrackMatch(label string) string { return "bots-toggle-track:" + label }
func botToggleThumbMatch(label string) string { return "bots-toggle-thumb:" + label }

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
	row := ui.Row().
		Role(ui.RoleToggleButton).
		Label(a11yLabel).
		Checked(initial).
		Focusable().
		Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(12),
			s.Padding(padV, padH),
			s.Radius(kit.RadiusSM),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Cursor(s.CursorPointer),
			s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
			kit.FocusRingShadow(t),
		)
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

func settingsCopyInfoRow(
	t kit.Tokens,
	mod *Module,
	title, value, copyA11y string,
	isLast bool,
) {
	p := t.Palette
	subSize := max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)
	ui.Row().Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(10),
		s.Padding(8, 10),
	).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(title).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(subSize),
				s.TextColor(kit.Color(p.TextSub)),
			)
			ui.Text(value).TruncateStart().Style(
				kit.ApplyTerminalFont(t.TerminalFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
				s.NoWrap(true),
			)
		})
		actionChip(t, t.T(i18n.KeyCommonCopy), copyA11y, chipNeutral, func() {
			mod.actions().CopyText(value, title)
		})
	})
	if !isLast {
		botsRowDivider(t)
	}
}

func renderSettingsRootPage(
	t kit.Tokens,
	mod *Module,
	rollback *settingsRollbackState,
	data BotSettingsData,
	nameSig *ui.Signal[string],
) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	agentSummary := botAgentDisplayName(data.Agent)
	if model := strings.TrimSpace(data.Model); model != "" {
		agentSummary += " \u00b7 " + model
	} else if agentSummary != "" {
		agentSummary += t.T(i18n.KeyBotsDefault)
	}
	permSummary := botPermDisplayName(t, effectiveBotPermissionMode(data.Agent, data.PermissionMode))
	if data.AllowWorkerApprovals {
		permSummary += t.T(i18n.KeyBotsWorkerApprovalsOn)
	}

	saveName := func() {
		clean := strings.TrimSpace(nameSig.Peek())
		if clean == "" || clean == data.Name {
			return
		}
		nameSig.Set(clean)
		updateBotSettings(mod, rollback, func(next *BotSettingsData) {
			next.Name = clean
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(16)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.T(i18n.KeyBotsBotName))
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				in := ui.TextInput(nameSig).OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyEnter && k.Mods == 0 {
						saveName()
						return true
					}
					return false
				})
				in.Label("Bot name input").Style(append(kit.InputAttrs(t), s.Grow(1), s.MinWidth(0))...)
				ui.Dynamic(func() {
					dirty := strings.TrimSpace(nameSig.Get()) != "" && strings.TrimSpace(nameSig.Get()) != data.Name
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyCommonSave),
						Label:    "Save bot name",
						Variant:  kit.ButtonSecondary,
						Compact:  true,
						Disabled: !dirty,
						OnClick:  saveName,
					})
				})
			})
		})

		if cleanID := strings.TrimSpace(data.BotID); cleanID != "" {
			effWD := corebots.EffectiveBotWorkingDir(data.EnvID, data.WorkingDir, cleanID, data.Folder)
			folder := strings.TrimSpace(data.Folder)
			showFolder := folder != "" && !strings.EqualFold(folder, effWD)
			settingsGroupCard(t, t.T(i18n.KeyBotsIdentityAndPaths), func() {
				settingsCopyInfoRow(
					t, mod, t.T(i18n.KeyBotsBotID), cleanID, "Copy Bot ID",
					effWD == "" && !showFolder,
				)
				if effWD != "" {
					settingsCopyInfoRow(
						t, mod, t.T(i18n.KeyBotsEffectiveWorkingDir), effWD, "Copy working directory",
						!showFolder,
					)
				}
				if showFolder {
					settingsCopyInfoRow(
						t, mod, t.T(i18n.KeyBotsDataFolder), folder, "Copy bot data folder",
						true,
					)
				}
			})
		}

		settingsGroupCard(t, t.T(i18n.KeyBotsModelAccess), func() {
			settingsRow(t, "Agent & Model", t.T(i18n.KeyBotsAgentModel), agentSummary, false, func() {
				mod.State.SettingsPage.Set("agent")
				mod.State.ModelsNotice.Set("")
				if strings.EqualFold(data.Agent, "agui") {
					mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
						Agent:    "agui",
						BotID:    data.BotID,
						Endpoint: strings.TrimSpace(data.AGUIEndpoint),
					})
				} else {
					mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
						Agent: data.Agent,
						BotID: data.BotID,
						EnvID: data.EnvID,
					})
				}
			})
			settingsRow(t, "Working Environment", t.T(i18n.KeyBotsWorkEnv), workEnvSummary(t, data), false, func() {
				mod.State.SettingsPage.Set("environment")
				mod.actions().RefreshWorkEnvs()
				mod.actions().DiscoverRuntimeEnvs(data.EnvID, data.WorkingDir)
			})
			settingsRow(t, "Permissions & Worker Approvals", t.T(i18n.KeyBotsPermissionsWorkerApprovals), permSummary, false, func() {
				mod.State.SettingsPage.Set("permissions")
			})
			settingsRow(t, "CLI Home Overrides", t.T(i18n.KeyBotsCliHomeOverrides), cliHomesSummary(t, data), true, func() {
				mod.State.SettingsPage.Set("cli-homes")
			})
		})

		settingsGroupCard(t, t.T(i18n.KeyBotsAutonomyUpkeep), func() {
			settingsToggleRow(
				t, mod, rollback, data.LookAroundEnabled, true, true,
				"Look-Around (read-only periodic scan)",
				t.T(i18n.KeyBotsPeriodicWorkspaceScan),
				t.T(i18n.KeyBotsReadOnlyBackgroundCheckFor),
				func(d *BotSettingsData, v bool) { d.LookAroundEnabled = v },
			)
			settingsToggleRow(
				t, mod, rollback, data.TidyUpEnabled, true, true,
				"Nightly Memory Tidy-Up (tool-free JSON ops)",
				t.T(i18n.KeyBotsNightlyMemoryTidyUp),
				t.T(i18n.KeyBotsOrganizeSavedNotesAutomaticallyOvernight),
				func(d *BotSettingsData, v bool) { d.TidyUpEnabled = v },
			)
			settingsToggleRow(
				t, mod, rollback, data.SkillLearningEnabled, true, false,
				"Auto-draft SKILL.md proposals (Needs you approval)",
				t.T(i18n.KeyBotsSuggestReusableSkills),
				t.T(i18n.KeyBotsDraftSkillProposalsForYour),
				func(d *BotSettingsData, v bool) { d.SkillLearningEnabled = v },
			)
		})

		settingsGroupCard(t, t.T(i18n.KeyBotsKnowledgeCapabilities), func() {
			settingsRow(t, "Soul", t.T(i18n.KeyBotsSoul), t.T(i18n.KeyBotsQuickEditSoulMd), false, func() {
				mod.State.SettingsPage.Set("soul")
			})
			settingsRow(
				t,
				"Memory & History",
				t.T(i18n.KeyBotsMemoryHistory),
				t.Tf(i18n.KeyBotsDTopicFilesDHistory, data.MemoryTopicsCount, len(data.MemoryHistory)),
				false,
				func() { mod.State.SettingsPage.Set("memory") },
			)
			toolSummary := t.Plural(len(data.Tools), i18n.KeyBotsToolCountSingular, i18n.KeyBotsToolCountPlural)
			settingsRow(t, "Tools (MCP & OAuth)", t.T(i18n.KeyBotsToolsMcpOauth), toolSummary, false, func() {
				mod.State.SettingsPage.Set("tools")
			})
			settingsRow(
				t,
				"Skills",
				t.T(i18n.KeyBotsSkills),
				t.Tf(i18n.KeyBotsDOwnDLinked, len(data.OwnSkills), len(data.LinkedSkills)),
				true,
				func() { mod.State.SettingsPage.Set("skills") },
			)
		})

		ui.Row().Style(
			s.Width(s.Fill),
			s.Align(s.Center),
			s.Gap(8),
			s.Padding(14, 0, 4, 0),
			s.BorderWidth(sep, 0, 0, 0),
			s.BorderColor(kit.Color(p.Outline)),
		).Children(func() {
			pauseLbl := t.T(i18n.KeyBotsPauseBot)
			if data.Paused {
				pauseLbl = t.T(i18n.KeyBotsResumeBot)
			}
			actionButton(t, pauseLbl, "Toggle pause bot", chipNeutral, func() {
				rollback.apply(mod, "pause", func(next *BotSettingsData) {
					next.Paused = !next.Paused
				}, func(next BotSettingsData) {
					mod.actions().ToggleBotPaused(next.BotID, next.Paused)
				})
			})
			ui.Spacer()
			actionButton(t, t.T(i18n.KeyBotsDeleteBot), "Delete bot", chipDanger, func() {
				mod.State.DeleteBotModal.Set(&DeleteBotModalState{
					BotID:   data.BotID,
					BotName: data.Name,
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
	agentSig, modelSig, effortSig *ui.Signal[string],
	aguiEndpointSig, aguiHeaderSig, aguiTokenSig *ui.Signal[string],
	aguiClearTokenSig *ui.Signal[bool],
) {
	p := t.Palette
	probeAGUI := func(force bool) {
		ep := strings.TrimSpace(aguiEndpointSig.Peek())
		if !isValidAGUIEndpointURL(ep) {
			mod.State.Notice.Set(t.T(i18n.KeyBotsAguiEndpointRequired))
			return
		}
		mod.State.Notice.Set("")
		mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
			Agent:      "agui",
			BotID:      data.BotID,
			Endpoint:   ep,
			AuthHeader: strings.TrimSpace(aguiHeaderSig.Peek()),
			AuthToken:  strings.TrimSpace(aguiTokenSig.Peek()),
			Force:      force,
		})
	}
	saveAgent := func() {
		nextAgent := strings.TrimSpace(agentSig.Peek())
		if nextAgent == "" {
			nextAgent = data.Agent
		}
		nextModel := strings.TrimSpace(modelSig.Peek())
		nextEffort := strings.TrimSpace(effortSig.Peek())
		nextEP := strings.TrimSpace(aguiEndpointSig.Peek())
		nextHdr := strings.TrimSpace(aguiHeaderSig.Peek())
		nextTok := strings.TrimSpace(aguiTokenSig.Peek())
		clearTok := aguiClearTokenSig.Peek()
		if strings.EqualFold(nextAgent, "agui") && !isValidAGUIEndpointURL(nextEP) {
			mod.State.Notice.Set(t.T(i18n.KeyBotsAguiEndpointRequired))
			return
		}
		mod.State.Notice.Set("")
		modelSig.Set(nextModel)
		effortSig.Set(nextEffort)
		aguiEndpointSig.Set(nextEP)
		aguiHeaderSig.Set(nextHdr)
		aguiTokenSig.Set("")
		aguiClearTokenSig.Set(false)
		updateBotSettings(mod, rollback, func(next *BotSettingsData) {
			next.Agent = nextAgent
			next.Model = nextModel
			next.Effort = nextEffort
			next.PermissionMode = effectiveBotPermissionMode(nextAgent, next.PermissionMode)
			next.AGUIEndpoint = nextEP
			next.AGUIAuthHeader = nextHdr
			next.AGUIAuthToken = nextTok
			next.ClearAGUIAuthToken = clearTok
			if clearTok {
				next.AGUIHasAuthToken = false
			} else if nextTok != "" {
				next.AGUIHasAuthToken = true
			}
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.T(i18n.KeyBotsAgentCli))
			ui.Dynamic(func() {
				curAg := strings.TrimSpace(agentSig.Get())
				if curAg == "" {
					curAg = data.Agent
				}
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
					Selected: curAg,
					Options:  opts,
					OnSelect: func(choice string) {
						if choice == curAg {
							return
						}
						agentSig.Set(choice)
						modelSig.Set("")
						effortSig.Set("")
						mod.State.ModelsNotice.Set("")
						if choice == "agui" {
							if ep := strings.TrimSpace(aguiEndpointSig.Peek()); isValidAGUIEndpointURL(ep) {
								probeAGUI(false)
							} else {
								mod.State.ModelsAgent.Set("agui")
								mod.State.Models.Set(nil)
							}
							return
						}
						updateBotSettings(mod, rollback, func(next *BotSettingsData) {
							next.Agent = choice
							next.Model = ""
							next.Effort = ""
							next.PermissionMode = effectiveBotPermissionMode(choice, next.PermissionMode)
						})
						mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
							Agent: choice,
							BotID: data.BotID,
							EnvID: data.EnvID,
						})
					},
				})
			})
		})

		ui.Dynamic(func() {
			curAg := strings.TrimSpace(agentSig.Get())
			if curAg == "" {
				curAg = data.Agent
			}
			if curAg == "agui" {
				renderAGUIConnectionFields(
					t, mod,
					aguiEndpointSig, aguiHeaderSig, aguiTokenSig,
					data.AGUIHasAuthToken, aguiClearTokenSig,
					func() { probeAGUI(true) },
					saveAgent,
				)
			}
			renderBotModelEffortFields(t, mod, curAg, modelSig, effortSig, func() {
				if curAg == "agui" {
					probeAGUI(true)
					return
				}
				mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
					Agent: curAg,
					BotID: data.BotID,
					EnvID: data.EnvID,
					Force: true,
				})
			})
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.T(i18n.KeyBotsModelOverride))
			in := ui.TextInput(modelSig).Placeholder(t.T(i18n.KeyBotsLeaveBlankForCliDefault)).OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyEnter && k.Mods == 0 {
					saveAgent()
					return true
				}
				return false
			})
			in.Label("Bot model").Style(kit.InputAttrs(t)...)
			ui.Text(t.T(i18n.KeyBotsLeaveBlankToUseThe)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})

		ui.Dynamic(func() {
			curAg := strings.TrimSpace(agentSig.Get())
			if curAg == "" {
				curAg = data.Agent
			}
			dirty := curAg != data.Agent ||
				strings.TrimSpace(modelSig.Get()) != data.Model ||
				strings.TrimSpace(effortSig.Get()) != data.Effort ||
				strings.TrimSpace(aguiEndpointSig.Get()) != data.AGUIEndpoint ||
				strings.TrimSpace(aguiHeaderSig.Get()) != data.AGUIAuthHeader ||
				strings.TrimSpace(aguiTokenSig.Get()) != "" ||
				aguiClearTokenSig.Get()
			saveLabel := t.T(i18n.KeyBotsSaveModel)
			if curAg == "agui" || curAg != data.Agent {
				saveLabel = t.T(i18n.KeyBotsSaveAgent)
			}
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				if dirty {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsUnsavedChanges), Tone: kit.BadgeWarning})
				}
				ui.Spacer()
				if dirty {
					actionChip(t, t.T(i18n.KeyBotsDiscardChanges), "Discard model edits", chipNeutral, func() {
						agentSig.Set(data.Agent)
						modelSig.Set(data.Model)
						effortSig.Set(data.Effort)
						aguiEndpointSig.Set(data.AGUIEndpoint)
						aguiHeaderSig.Set(data.AGUIAuthHeader)
						aguiTokenSig.Set("")
						aguiClearTokenSig.Set(false)
					})
				}
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     saveLabel,
					Label:    "Save bot model",
					Variant:  kit.ButtonPrimary,
					Disabled: !dirty,
					OnClick:  saveAgent,
				})
			})
		})
	})
}

func renderSettingsEnvironmentPage(
	t kit.Tokens,
	mod *Module,
	rollback *settingsRollbackState,
	data BotSettingsData,
	envSig, workingDirSig, runtimeEnvSig *ui.Signal[string],
	customRuntimeSig *ui.Signal[bool],
) {
	p := t.Palette
	saveWorkEnv := func() {
		nextEnv, nextWD, nextRT, err := normalizeWorkEnvDraft(
			envSig.Peek(), workingDirSig.Peek(), runtimeEnvSig.Peek(),
		)
		if err != nil {
			mod.State.Notice.Set(err.Error())
			return
		}
		mod.State.Notice.Set("")
		envSig.Set(nextEnv)
		workingDirSig.Set(nextWD)
		runtimeEnvSig.Set(nextRT)
		updateBotSettings(mod, rollback, func(next *BotSettingsData) {
			next.EnvID = nextEnv
			next.WorkingDir = nextWD
			next.RuntimeEnv = nextRT
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		renderBotWorkEnvFields(workEnvFieldsProps{
			Tokens:        t,
			Module:        mod,
			BotID:         data.BotID,
			BotFolder:     data.Folder,
			EnvSig:        envSig,
			WorkingDirSig: workingDirSig,
			RuntimeEnvSig: runtimeEnvSig,
			CustomModeSig: customRuntimeSig,
			OnSubmit:      saveWorkEnv,
			ShowDesc:      true,
		})

		ui.Text(t.T(i18n.KeyBotsWorkEnvRestartNote)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
			s.TextColor(kit.Color(p.TextSub)),
		)

		ui.Dynamic(func() {
			dirty := strings.TrimSpace(envSig.Get()) != data.EnvID ||
				strings.TrimSpace(workingDirSig.Get()) != data.WorkingDir ||
				strings.TrimSpace(runtimeEnvSig.Get()) != data.RuntimeEnv
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				if dirty {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsUnsavedChanges), Tone: kit.BadgeWarning})
				}
				ui.Spacer()
				if dirty {
					actionChip(t, t.T(i18n.KeyBotsDiscardChanges), "Discard work env edits", chipNeutral, func() {
						envSig.Set(data.EnvID)
						workingDirSig.Set(data.WorkingDir)
						runtimeEnvSig.Set(data.RuntimeEnv)
						customRuntimeSig.Set(false)
						mod.actions().DiscoverRuntimeEnvs(data.EnvID, data.WorkingDir)
					})
				}
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     t.T(i18n.KeyBotsSaveWorkEnv),
					Label:    "Save bot working environment",
					Variant:  kit.ButtonPrimary,
					Disabled: !dirty,
					OnClick:  saveWorkEnv,
				})
			})
		})
	})
}

func effectiveBotPermissionMode(agent, mode string) string {
	norm := strings.ToLower(strings.TrimSpace(mode))
	supported := chatui.SupportedPermissionModes(agent)
	if len(supported) > 0 && !slices.Contains(supported, chatui.PermissionMode(norm)) {
		return string(supported[0])
	}
	if norm == "" {
		return string(chatui.PermissionAsk)
	}
	return norm
}

func renderSettingsPermissionsPage(t kit.Tokens, mod *Module, rollback *settingsRollbackState, data BotSettingsData) {
	p := t.Palette
	supported := chatui.SupportedPermissionModes(data.Agent)
	allModes := []struct {
		id   string
		desc i18n.Key
	}{
		{"ask", i18n.KeyBotsPermAskDesc},
		{"accept-edits", i18n.KeyBotsPermAcceptEditsDesc},
		{"auto", i18n.KeyBotsPermAutoDesc},
		{"full-access", i18n.KeyBotsPermFullAccessDesc},
		{"own", i18n.KeyBotsPermOwnDesc},
	}
	modes := make([]struct {
		id   string
		desc i18n.Key
	}, 0, len(allModes))
	for _, m := range allModes {
		if slices.Contains(supported, chatui.PermissionMode(m.id)) {
			modes = append(modes, m)
		}
	}
	effectiveMode := effectiveBotPermissionMode(data.Agent, data.PermissionMode)

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		settingsGroupCard(t, t.T(i18n.KeyBotsExecutionPermissionMode), func() {
			for idx, m := range modes {
				modeID := m.id
				selected := strings.EqualFold(effectiveMode, modeID)
				row := ui.Row().
					Role(ui.RoleToggleButton).
					Label("Permission "+modeID).
					Checked(selected).
					Focusable().
					Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Gap(10),
						s.Padding(9, 10),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
						kit.FocusRingShadow(t),
					)
				row.OnClick(func() {
					updateBotSettings(mod, rollback, func(next *BotSettingsData) {
						next.PermissionMode = modeID
					})
				})
				row.Children(func() {
					ringBorder := kit.Color(p.TextSub)
					if selected {
						ringBorder = kit.AccentFill(p)
					}
					ui.Box().Style(
						s.Size(16),
						s.Radius(8),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.BorderWidth(1.5),
						s.BorderColor(ringBorder),
						s.NoShrink(true),
					).Children(func() {
						if selected {
							ui.Box().Style(s.Size(8), s.Radius(4), s.Background(kit.AccentFill(p)))
						}
					})
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text(botPermDisplayName(t, modeID)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.TextMain)),
						)
						ui.Text(t.T(m.desc)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)),
							s.TextColor(kit.Color(p.TextSub)),
						)
					})
				})
				if idx+1 < len(modes) {
					botsRowDivider(t)
				}
			}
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
				t.T(i18n.KeyBotsAllowBotToApproveOwn),
				t.T(i18n.KeyBotsSingleUseApprovalForStandard),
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
			ui.Text(t.T(i18n.KeyBotsHumanQuestionsAndLevelL3)).Style(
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
	data BotSettingsData,
	codexSig, piSig, claudeSig, gemSig *ui.Signal[string],
) {
	p := t.Palette
	saveOverrides := func() {
		updateBotSettings(mod, rollback, func(next *BotSettingsData) {
			next.CodexHome = strings.TrimSpace(codexSig.Peek())
			next.PiAgentDir = strings.TrimSpace(piSig.Peek())
			next.ClaudeConfigDir = strings.TrimSpace(claudeSig.Peek())
			next.GeminiDir = strings.TrimSpace(gemSig.Peek())
			codexSig.Set(next.CodexHome)
			piSig.Set(next.PiAgentDir)
			claudeSig.Set(next.ClaudeConfigDir)
			gemSig.Set(next.GeminiDir)
		})
	}
	field := func(lbl, access, ph string, sig *ui.Signal[string]) {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, lbl)
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				in := ui.TextInput(sig).Placeholder(ph).OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyEnter && k.Mods == 0 {
						saveOverrides()
						return true
					}
					return false
				})
				in.Label(access).Style(append(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont)), s.Grow(1), s.MinWidth(0))...)
				actionChip(t, t.T(i18n.KeyBotsBrowseFolder), "Browse "+access, chipNeutral, func() {
					mod.actions().BrowseFolder(lbl, func(picked string) {
						if strings.TrimSpace(picked) != "" {
							sig.Set(strings.TrimSpace(picked))
						}
					})
				})
			})
		})
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
		ui.Text(t.T(i18n.KeyBotsOptionalCliHomeDirectoryOverrides)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		field("Codex (CODEX_HOME)", "Codex home override", t.T(i18n.KeyBotsDefaultCliHome), codexSig)
		field("Pi (PI_CODING_AGENT_DIR)", "Pi agent dir override", t.T(i18n.KeyBotsDefaultPiDir), piSig)
		field("Claude (CLAUDE_CONFIG_DIR)", "Claude config dir override", t.T(i18n.KeyBotsDefaultClaudeDir), claudeSig)
		field("Antigravity (--gemini-dir)", "Gemini dir override", t.T(i18n.KeyBotsDefaultAntigravityDir), gemSig)

		ui.Dynamic(func() {
			dirty := strings.TrimSpace(codexSig.Get()) != data.CodexHome ||
				strings.TrimSpace(piSig.Get()) != data.PiAgentDir ||
				strings.TrimSpace(claudeSig.Get()) != data.ClaudeConfigDir ||
				strings.TrimSpace(gemSig.Get()) != data.GeminiDir
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				if dirty {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsUnsavedChanges), Tone: kit.BadgeWarning})
				}
				ui.Spacer()
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     t.T(i18n.KeyBotsSaveOverrides),
					Label:    "Save CLI home overrides",
					Variant:  kit.ButtonPrimary,
					Disabled: !dirty,
					OnClick:  saveOverrides,
				})
			})
		})
	})
}

func renderSettingsSoulPage(
	t kit.Tokens,
	mod *Module,
	rollback *settingsRollbackState,
	data BotSettingsData,
	soulSig *ui.Signal[string],
) {
	p := t.Palette
	ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			kit.FieldLabel(t, t.T(i18n.KeyBotsSoulMdQuickEdit))
			ui.Text(t.T(i18n.KeyBotsDefinesThisBotSPersona)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			ui.TextArea(soulSig).Lines(6, 14).Label("Soul editor").Style(
				kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont), s.Padding(7, 10))...,
			)
		})
		ui.Dynamic(func() {
			dirty := soulSig.Get() != data.SoulText
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				if dirty {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsUnsavedChanges), Tone: kit.BadgeWarning})
				}
				ui.Spacer()
				if dirty {
					actionChip(t, t.T(i18n.KeyBotsDiscardChanges), "Discard soul edits", chipNeutral, func() {
						soulSig.Set(data.SoulText)
					})
				}
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Text:     t.T(i18n.KeyBotsSaveSoul),
					Label:    "Save soul text",
					Variant:  kit.ButtonPrimary,
					Disabled: !dirty,
					OnClick: func() {
						updateBotSettings(mod, rollback, func(next *BotSettingsData) {
							next.SoulText = soulSig.Peek()
						})
					},
				})
			})
		})
	})
}

func renderSettingsMemoryPage(t kit.Tokens, mod *Module, data BotSettingsData) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)

	ui.Column().Style(s.Width(s.Fill), s.Gap(16)).Children(func() {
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
					txt = t.T(i18n.KeyBotsEmptyMemoryMd)
				}
				ui.Text(txt).Style(kit.ApplyTerminalFont(t.TerminalFont), s.TextColor(kit.Color(p.TextMain)))
			})
		})

		ui.Column().Style(botsSectionDividerAttrs(t, 8)...).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyBotsMemoryHistory2))
			if len(data.MemoryHistory) == 0 {
				kit.EmptyState(kit.EmptyStateProps{
					Tokens:      t,
					Icon:        icons.History,
					Title:       t.T(i18n.KeyBotsNoMemoryHistoryYet),
					Description: t.T(i18n.KeyBotsMemoryEditsAndTidyUps),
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
							actionChip(t, t.T(i18n.KeyBotsUndo), "Undo memory "+e.ID, chipNeutral, func() {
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
	ui.Column().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyBotsConnectedTools))
			ui.Spacer()
			kit.Button(kit.ButtonProps{
				Tokens:   t,
				Text:     t.T(i18n.KeyBotsAddTool),
				Label:    "Add MCP tool",
				Icon:     icons.Plus,
				IconSize: 13,
				Variant:  kit.ButtonSecondary,
				Compact:  true,
				OnClick: func() {
					mod.State.ToolModal.Set(&ToolModalState{BotID: data.BotID})
				},
			})
		})
		if len(data.Tools) == 0 {
			kit.EmptyState(kit.EmptyStateProps{
				Tokens:      t,
				Icon:        icons.Settings,
				Title:       t.T(i18n.KeyBotsNoToolsConnected),
				Description: t.T(i18n.KeyBotsNoMcpToolsConfiguredFor),
				ActionText:  t.T(i18n.KeyBotsAddTool),
				ActionLabel: "Add first MCP tool",
				ActionIcon:  icons.Plus,
				Centered:    true,
				OnAction: func() {
					mod.State.ToolModal.Set(&ToolModalState{BotID: data.BotID})
				},
			})
			return
		}
		ui.Column().Style(botsCardAttrs(t, s.Padding(2), s.Overflow(s.Clip))...).Children(func() {
			for idx, tl := range data.Tools {
				tool := tl
				endpoint := tool.URL
				if endpoint == "" && tool.Command != "" {
					endpoint = strings.TrimSpace(tool.Command + " " + strings.Join(tool.Args, " "))
				}
				ui.Column().Style(
					s.Width(s.Fill),
					s.Gap(6),
					s.Padding(9, 10),
					s.Radius(kit.RadiusSM),
					s.Background(s.Transparent),
				).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Text(tool.Name).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.FontWeight(s.Medium),
							s.TextColor(kit.Color(p.TextMain)),
							s.SingleLine(true),
							s.Grow(1),
							s.MinWidth(0),
						)
						tone := kit.BadgeMuted
						lbl := tool.StatusLabel
						if tool.Connected {
							tone = kit.BadgeSuccess
							if lbl == "" {
								lbl = t.T(i18n.KeyBotsConnected)
							}
						} else if lbl == "" {
							lbl = t.T(i18n.KeyBotsDisconnected)
						}
						kit.Badge(kit.BadgeProps{Tokens: t, Text: lbl, Tone: tone})
					})
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
						if endpoint != "" {
							ui.Text(endpoint).Style(
								kit.MonoMicroAttrs(t, endpoint),
								s.TextColor(kit.Color(p.TextSub)),
								s.SingleLine(true),
								s.Grow(1),
								s.MinWidth(0),
							)
						} else {
							ui.Spacer()
						}
						if strings.EqualFold(tool.AuthKind, "oauth") {
							if !tool.Connected {
								actionChip(t, t.T(i18n.KeyBotsConnect), "Connect OAuth "+tool.ID, chipPrimary, func() {
									mod.actions().ConnectToolOAuth(data.BotID, tool.ID)
								})
							} else {
								actionChip(t, t.T(i18n.KeyBotsReconnect), "Reconnect OAuth "+tool.ID, chipNeutral, func() {
									mod.actions().ConnectToolOAuth(data.BotID, tool.ID)
								})
							}
						}
						actionChip(t, t.T(i18n.KeyCommonRemove), "Remove tool "+tool.ID, chipDanger, func() {
							mod.actions().RemoveTool(data.BotID, tool.ID)
						})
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
				ui.Text(t.T(i18n.KeyBotsNone)).Style(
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
							kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsLinked), Tone: kit.BadgeMuted})
						} else {
							kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsOwn2), Tone: kit.BadgeAccent})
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
			Title:       t.T(i18n.KeyBotsNoSkillsInstalled),
			Description: t.T(i18n.KeyBotsSkillsAddedOrApprovedFor),
			Centered:    true,
		})
		return
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(16)).Children(func() {
		renderGroup(t.T(i18n.KeyBotsOwnSkills), data.OwnSkills, false)
		renderGroup(t.T(i18n.KeyBotsLinkedSkills), data.LinkedSkills, true)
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
		kit.FocusRingShadow(t),
	)
	row.OnClick(onClick)
	row.Children(func() {
		ui.Text(title).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.FontWeight(s.Medium),
			s.TextColor(kit.Color(p.TextMain)),
			s.SingleLine(true),
			s.NoShrink(true),
		)
		ui.Spacer()
		if value != "" {
			ui.Text(value).Style(
				monoSummaryAttrs(t, value),
				s.TextColor(kit.Color(p.TextSub)),
				s.SingleLine(true),
				s.Shrink(1),
				s.MinWidth(0),
				s.MaxWidth(180),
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
		return t.T(i18n.KeyCommonAsk)
	case "accept-edits":
		return t.T(i18n.KeyCommonAcceptEdits)
	case "auto":
		return t.T(i18n.KeyCommonAuto)
	case "full-access":
		return t.T(i18n.KeyCommonFullAccess)
	case "own":
		return t.T(i18n.KeyBotsOwn)
	default:
		return mode
	}
}

func settingsPageTitle(t kit.Tokens, page string) string {
	switch page {
	case "agent":
		return t.T(i18n.KeyBotsAgentModel)
	case "environment":
		return t.T(i18n.KeyBotsWorkEnv)
	case "permissions":
		return t.T(i18n.KeyBotsPermissions)
	case "cli-homes":
		return t.T(i18n.KeyBotsCliHomeOverrides)
	case "soul":
		return t.T(i18n.KeyBotsSoul)
	case "memory":
		return t.T(i18n.KeyBotsMemoryHistory)
	case "tools":
		return t.T(i18n.KeyBotsToolsMcpOauth)
	case "skills":
		return t.T(i18n.KeyBotsSkills)
	default:
		return t.T(i18n.KeyBotsBotSettings)
	}
}

func cliHomesSummary(t kit.Tokens, d BotSettingsData) string {
	n := 0
	if strings.TrimSpace(d.CodexHome) != "" {
		n++
	}
	if strings.TrimSpace(d.PiAgentDir) != "" {
		n++
	}
	if strings.TrimSpace(d.ClaudeConfigDir) != "" {
		n++
	}
	if strings.TrimSpace(d.GeminiDir) != "" {
		n++
	}
	if n == 0 {
		return t.T(i18n.KeyBotsDefaults)
	}
	return t.Tf(i18n.KeyBotsDCustom, n)
}
