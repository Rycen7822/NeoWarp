package bots

import (
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type WizardProps struct {
	Tokens    kit.Tokens
	Module    *Module
	Templates []BotTemplate
}

// CreationWizardView renders the New Bot dialog (Blank / Starter Template with
// selectable skills / Import Plan card) and the 3-step first-run kickoff progress
// bar (Create bot -> Start Agent -> First message) with retry support.
func CreationWizardView(props WizardProps) ui.Element {
	t, mod := bindView(props.Tokens, props.Module)
	p := t.Palette
	templates := props.Templates
	if len(templates) == 0 {
		templates = BuiltInTemplates()
	}

	draft := mod.State.ensureWizardDraft(templates)
	modeSig := draft.mode
	nameSig := draft.name
	agentSig := draft.agent
	purposeSig := draft.purpose
	errSig := draft.err
	selectedTpl := draft.selectedTpl
	selectedSkills := draft.selectedSkills

	closeWizard := func() {
		mod.State.WizardOpen.Set(false)
		mod.State.ResetWizardDraft()
	}
	focusedName := false

	panelBg := kit.Color(p.Surface1)
	if p.Raw.IsLight {
		panelBg = kit.Color(p.Raw.Background)
	}
	root := ui.Column().Role(ui.RoleDialog).Label("New bot wizard").Style(
		s.Width(s.Fill),
		s.MaxWidth(600),
		s.MaxHeight(680),
		s.Padding(18, 20),
		s.Gap(14),
		s.Radius(kit.RadiusLG),
		s.Background(panelBg),
		s.BorderWidth(float32(t.Ruler.PanelSeparatorWidth)),
		s.BorderColor(kit.PopoverBorder(p)),
		kit.DialogShadow(p),
		s.Overflow(s.Clip),
	)
	root.OnKey(func(ev ui.KeyEvent) bool {
		if ev.Key == ui.KeyEscape && ev.Mods == 0 {
			closeWizard()
			return true
		}
		return false
	})

	kickActive := ui.NewMemo(func() bool { return mod.State.Kickoff.Get().Active })
	root.Children(func() {
		ui.Show(kickActive, func() {
			renderKickoffProgress(t, mod)
		}, func() {
			kit.DialogHeader(t, icons.Agent, t.T(i18n.KeyBotsCreateNewBot), "Close new bot wizard", closeWizard)

			ui.Column().Style(s.Width(s.Fill), s.Shrink(1), s.Overflow(s.Scroll), s.Gap(14)).Children(func() {
				ui.Dynamic(func() {
					curMode := modeSig.Get()
					kit.SegmentedControl(kit.SegmentedProps{
						Tokens:   t,
						Label:    "Bot creation mode",
						Selected: curMode,
						Options: []kit.SegmentedOption{
							{ID: "blank", Label: t.T(i18n.KeyBotsBlank), A11y: "Wizard mode blank"},
							{ID: "template", Label: t.T(i18n.KeyBotsStarterTemplate), A11y: "Wizard mode template"},
							{ID: "import", Label: t.T(i18n.KeyBotsImportPlan), A11y: "Wizard mode import"},
						},
						OnSelect: func(id string) {
							prevMode := modeSig.Peek()
							modeSig.Set(id)
							if id == "template" {
								if prevMode != "template" && strings.TrimSpace(nameSig.Peek()) == "" {
									curID := selectedTpl.Peek()
									for _, tpl := range templates {
										if tpl.ID == curID {
											applyBotTemplate(tpl, nameSig, agentSig, purposeSig, selectedSkills)
											break
										}
									}
								}
							} else if prevMode == "template" {
								clearTemplateDefaults(templates, nameSig, purposeSig)
							}
						},
					})

					switch curMode {
					case "template":
						renderTemplatePicker(t, templates, selectedTpl, selectedSkills, nameSig, agentSig, purposeSig)
					case "import":
						renderImportPlanCard(t, mod.State.ImportPlan.Get(), nameSig)
					}

					ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
						kit.FieldLabel(t, t.T(i18n.KeyBotsBotName))
						nameIn := ui.TextInput(nameSig).Placeholder(t.T(i18n.KeyBotsEGPrReviewer))
						nameIn.Label("Wizard bot name").Style(kit.InputAttrs(t)...)
						nameIn.OnTextKey(func(k ui.TextKey) bool {
							if k.Key == ui.KeyEscape && k.Mods == 0 {
								closeWizard()
								return true
							}
							return false
						})
						if !focusedName {
							focusedName = true
							nameIn.AutoFocus()
						}
					})

					ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
						kit.FieldLabel(t, t.T(i18n.KeyBotsAgentCli))
						curAgent := agentSig.Get()
						opts := make([]kit.SegmentedOption, 0, len(botAgentChoices))
						for _, ag := range botAgentChoices {
							opts = append(opts, kit.SegmentedOption{
								ID:    ag,
								Label: botAgentDisplayName(ag),
								A11y:  "Wizard agent " + ag,
								Icon:  botAgentIconName(ag),
							})
						}
						kit.SegmentedControl(kit.SegmentedProps{
							Tokens:   t,
							Label:    "Wizard agent CLI",
							Selected: curAgent,
							Options:  opts,
							OnSelect: func(id string) { agentSig.Set(id) },
						})
					})

					ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
						kit.FieldLabel(t, t.T(i18n.KeyBotsPurposeInstructions))
						purposeIn := ui.TextArea(purposeSig).Lines(2, 5).Placeholder(t.T(i18n.KeyBotsWhatShouldThisBotFocus))
						purposeIn.Label("Wizard purpose").Style(kit.InputAttrs(t)...)
						purposeIn.OnTextKey(func(k ui.TextKey) bool {
							if k.Key == ui.KeyEscape && k.Mods == 0 {
								closeWizard()
								return true
							}
							return false
						})
					})

					if errMsg := errSig.Get(); errMsg != "" {
						renderWizardErrorBanner(t, errMsg)
					}
				})
			})

			kit.DialogFooter(t, nil, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyCommonCancel),
					Label:   "Cancel new bot",
					Variant: kit.ButtonGhost,
					OnClick: closeWizard,
				})
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyBotsCreateBot),
					Label:   "Submit new bot",
					Variant: kit.ButtonPrimary,
					OnClick: func() {
						botName := strings.TrimSpace(nameSig.Peek())
						if botName == "" {
							errSig.Set(t.T(i18n.KeyBotsPleaseEnterABotName))
							return
						}
						errSig.Set("")
						var skills []string
						templateID := ""
						if modeSig.Peek() == "template" {
							templateID = selectedTpl.Peek()
							for _, tpl := range templates {
								if tpl.ID == templateID {
									for _, sk := range tpl.Skills {
										if selectedSkills.PeekHas(sk.Name) {
											skills = append(skills, sk.Name)
										}
									}
									break
								}
							}
						}
						importSrc := ""
						if plan := mod.State.ImportPlan.Peek(); plan != nil && modeSig.Peek() == "import" {
							importSrc = plan.SourcePath
						}
						req := CreateBotRequest{
							Mode:           modeSig.Peek(),
							Name:           botName,
							Agent:          agentSig.Peek(),
							TemplateID:     templateID,
							Purpose:        strings.TrimSpace(purposeSig.Peek()),
							SelectedSkills: skills,
							ImportSource:   importSrc,
						}
						mod.actions().CreateBot(req)
					},
				})
			})
		})
	})

	return root
}

func botAgentDisplayName(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "codex":
		return "Codex"
	case "pi":
		return "Pi"
	case "agy", "antigravity":
		return "Antigravity"
	case "claude":
		return "Claude"
	default:
		return id
	}
}

func botAgentIconName(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "codex":
		return icons.ProviderCodex
	case "pi":
		return icons.ProviderPi
	case "claude":
		return icons.ProviderClaude
	default:
		return icons.Agent
	}
}

func clearTemplateDefaults(templates []BotTemplate, nameSig, purposeSig *ui.Signal[string]) {
	curName := strings.TrimSpace(nameSig.Peek())
	curPurpose := strings.TrimSpace(purposeSig.Peek())
	for _, tpl := range templates {
		if curName == tpl.Name {
			nameSig.Set("")
		}
		if curPurpose == tpl.SoulPrompt {
			purposeSig.Set("")
		}
	}
}

func applyBotTemplate(
	tpl BotTemplate,
	nameSig, agentSig, purposeSig *ui.Signal[string],
	selectedSkills *ui.Set[string],
) {
	nameSig.Set(tpl.Name)
	if tpl.Agent != "" {
		agentSig.Set(tpl.Agent)
	}
	purposeSig.Set(tpl.SoulPrompt)
	selectedSkills.Clear()
	for _, sk := range tpl.Skills {
		if sk.Enabled {
			selectedSkills.Add(sk.Name)
		}
	}
}

func renderTemplatePicker(
	t kit.Tokens,
	templates []BotTemplate,
	selectedTpl *ui.Signal[string],
	selectedSkills *ui.Set[string],
	nameSig *ui.Signal[string],
	agentSig *ui.Signal[string],
	purposeSig *ui.Signal[string],
) {
	p := t.Palette
	curID := selectedTpl.Get()

	tplOpts := make([]kit.SegmentedOption, 0, len(templates))
	for _, tpl := range templates {
		tplOpts = append(tplOpts, kit.SegmentedOption{
			ID:    tpl.ID,
			Label: localizedTemplateName(t, tpl.ID, tpl.Name),
			A11y:  "Template " + tpl.ID,
		})
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
		kit.FieldLabel(t, t.T(i18n.KeyBotsTemplate))
		kit.SegmentedControl(kit.SegmentedProps{
			Tokens:   t,
			Label:    "Starter template",
			Selected: curID,
			Options:  tplOpts,
			OnSelect: func(id string) {
				selectedTpl.Set(id)
				for _, tpl := range templates {
					if tpl.ID == id {
						applyBotTemplate(tpl, nameSig, agentSig, purposeSig, selectedSkills)
						break
					}
				}
			},
		})
	})

	for _, tpl := range templates {
		if tpl.ID != curID {
			continue
		}
		ui.Text(localizedTemplateDesc(t, tpl.ID, tpl.Description)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		if len(tpl.Skills) > 0 {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Gap(4),
			).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsIncludedSkills))
				for _, sk := range tpl.Skills {
					skill := sk
					checked := selectedSkills.Has(skill.Name)
					row := ui.Row().Role(ui.RoleToggleButton).Label(skill.Name).Focusable().Style(
						s.Width(s.Fill),
						s.MinHeight(32),
						s.Align(s.Center),
						s.Gap(8),
						s.Padding(6, 8),
						s.Radius(kit.RadiusSM),
						s.Background(s.Transparent),
						s.BorderWidth(0),
						s.Cursor(s.CursorPointer),
						s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
						kit.FocusRingShadow(t),
					)
					row.OnClick(func() {
						selectedSkills.Toggle(skill.Name)
					})
					row.Children(func() {
						boxBg := s.Transparent
						boxBorder := kit.Color(p.TextSub)
						if checked {
							boxBg = kit.AccentFill(p)
							boxBorder = boxBg
						}
						ui.Box().Style(
							s.Size(18),
							s.Radius(kit.RadiusSM),
							s.Align(s.Center),
							s.Justify(s.Center),
							s.Background(boxBg),
							s.BorderWidth(1.5),
							s.BorderColor(boxBorder),
							s.TextColor(kit.AccentOnFill(p)),
							s.NoShrink(true),
						).Children(func() {
							if checked {
								icons.Render(icons.Check, 13)
							}
						})
						ui.Text(skill.Name).Style(
							kit.MonoMicroAttrs(t, skill.Name),
							s.TextColor(kit.Color(p.TextMain)),
							s.NoWrap(true),
						)
						ui.Text(localizedTemplateSkillDesc(t, skill.Name, skill.Description)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
							s.Grow(1),
							s.MinWidth(0),
						)
					})
				}
			})
		}
		break
	}
}

func renderImportPlanCard(t kit.Tokens, plan *ImportPlanSummary, nameSig *ui.Signal[string]) {
	p := t.Palette
	if plan == nil {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(12, 14),
			s.Gap(5),
			s.Radius(kit.RadiusMD),
			s.Background(kit.Color(p.TextMain).Alpha(0.045)),
			s.BorderWidth(0),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.File, kit.IconSizeControl)
				})
				ui.Text(t.T(i18n.KeyBotsImportAnExistingBotConfiguration)).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
				)
			})
			ui.Text(t.T(i18n.KeyBotsSupportsOrcaOpenbotOpenclawAnd)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})
		return
	}
	summary := t.Tf(i18n.KeyBotsDSkillsDSchedulesImported, plan.SkillsCount,
		plan.SchedulesCount)
	ui.Column().Role(ui.RoleGroup).Label("Import plan preview").Style(
		s.Width(s.Fill),
		s.Padding(12, 14),
		s.Gap(6),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.TextMain).Alpha(0.05)),
		s.BorderWidth(0),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: plan.SourceKind, Tone: kit.BadgeAccent})
			ui.Text(plan.ProposedName).Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
			ui.Spacer()
			actionButton(t, t.T(i18n.KeyBotsUseName), "Use imported bot name", chipNeutral, func() {
				nameSig.Set(plan.ProposedName)
			})
		})
		ui.Text(summary).Style(
			monoSummaryAttrs(t, summary),
			s.TextColor(kit.Color(p.TextSub)),
		)
		if len(plan.RefusedSecrets) > 0 {
			warnFg := theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface1, theme.MinContrastText)
			ui.Text(t.T(i18n.KeyBotsRefusedSecretFiles)+strings.Join(plan.RefusedSecrets, ", ")).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(warnFg)),
			)
		}
	})
}

func renderKickoffProgress(t kit.Tokens, mod *Module) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	ui.Column().Role(ui.RoleStatus).Label("Bot kickoff progress").Style(
		s.Width(s.Fill),
		s.Gap(10),
		kit.ContentFadeMotion(),
	).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			kit.MicroLabel(t, t.T(i18n.KeyBotsKickoffProgress))
			ui.Text(func() string { return t.Tf(i18n.KeyBotsStartingS, mod.State.Kickoff.Get().BotName) }).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
		stepDefs := []struct {
			label  string
			status func() KickoffStepStatus
		}{
			{t.T(i18n.KeyBotsN1CreateBot), func() KickoffStepStatus { return mod.State.Kickoff.Get().CreateStatus }},
			{t.T(i18n.KeyBotsN2StartAgent), func() KickoffStepStatus { return mod.State.Kickoff.Get().StartStatus }},
			{t.T(i18n.KeyBotsN3FirstMessage), func() KickoffStepStatus { return mod.State.Kickoff.Get().FirstMsg }},
		}
		for _, sd := range stepDefs {
			step := sd
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(7, 10),
				s.Radius(kit.RadiusSM),
				s.Background(kit.Color(p.Surface2)),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline)),
			).Children(func() {
				ui.Text(step.label).Style(kit.ApplyUIFont(t.UIFont), s.TextColor(kit.Color(p.TextMain)), s.Grow(1))
				ui.Show(func() bool { return step.status() == KickoffDone }, func() {
					ui.Box().Style(s.TextColor(kit.Color(p.StatusGreen)), s.NoShrink(true), kit.FloatMotion(4)).Children(func() {
						icons.Render(icons.Check, kit.IconSizeMicro)
					})
				})
				ui.Dynamic(func() {
					st := step.status()
					tone := kit.BadgeMuted
					switch st {
					case KickoffRunning:
						tone = kit.BadgeAccent
					case KickoffDone:
						tone = kit.BadgeSuccess
					case KickoffFailed:
						tone = kit.BadgeError
					}
					kit.Badge(kit.BadgeProps{Tokens: t, Text: localizedKickoffStatus(t, st), Tone: tone})
				})
			})
		}
		ui.Show(func() bool { return mod.State.Kickoff.Get().ErrorText != "" }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(8), kit.CollapseMotion()).Children(func() {
				ui.Dynamic(func() {
					kick := mod.State.Kickoff.Get()
					if kick.ErrorText == "" {
						return
					}
					renderWizardErrorBanner(t, kick.ErrorText)
					ui.Row().Style(s.Gap(8)).Children(func() {
						actionButton(t, t.T(i18n.KeyCommonRetry), "Retry bot kickoff", chipPrimary, func() {
							mod.actions().RetryKickoff(kick.BotID)
						})
						actionButton(t, t.T(i18n.KeyCommonClose), "Dismiss kickoff error", chipNeutral, func() {
							mod.State.Kickoff.Set(KickoffState{})
							mod.State.WizardOpen.Set(false)
						})
					})
				})
			})
		})
	})
}

func renderWizardErrorBanner(t kit.Tokens, msg string) {
	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	errFg := theme.ForegroundColorWithMinimumContrast(p.StatusError, p.Surface1, theme.MinContrastText)
	ui.Row().Role(ui.RoleAlert).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(8),
		s.Padding(9, 12),
		s.Radius(kit.RadiusMD),
		s.Background(kit.Color(p.StatusError).Alpha(0.12)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.StatusError).Alpha(0.45)),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(errFg)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.Error, kit.IconSizeControl)
		})
		ui.Text(msg).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(errFg)),
			s.Grow(1),
		)
	})
}

var (
	templateNameKeys = map[string]i18n.Key{
		"code-reviewer":      i18n.KeyBotsTemplateCodeReviewer,
		"repo-maintainer":    i18n.KeyBotsTemplateRepoMaint,
		"research-assistant": i18n.KeyBotsTemplateResearch,
	}
	templateDescKeys = map[string]i18n.Key{
		"code-reviewer":      i18n.KeyBotsTemplateCodeReviewerDesc,
		"repo-maintainer":    i18n.KeyBotsTemplateRepoMaintDesc,
		"research-assistant": i18n.KeyBotsTemplateResearchDesc,
	}
	templateSkillDescKeys = map[string]i18n.Key{
		"pr-review":          i18n.KeyBotsSkillPrReviewDesc,
		"test-triage":        i18n.KeyBotsSkillTestTriageDesc,
		"issue-triage":       i18n.KeyBotsSkillIssueTriageDesc,
		"release-notes":      i18n.KeyBotsSkillReleaseNotesDesc,
		"architecture-trace": i18n.KeyBotsSkillArchTraceDesc,
	}
	kickoffStatusKeys = map[KickoffStepStatus]i18n.Key{
		KickoffPending: i18n.KeyBotsKickoffPending,
		KickoffRunning: i18n.KeyBotsKickoffRunning,
		KickoffDone:    i18n.KeyBotsKickoffDone,
		KickoffFailed:  i18n.KeyBotsKickoffFailed,
	}
)

func localizedTemplateName(t kit.Tokens, id, fallback string) string {
	if key, ok := templateNameKeys[id]; ok {
		return t.T(key)
	}
	return fallback
}

func localizedTemplateDesc(t kit.Tokens, id, fallback string) string {
	if key, ok := templateDescKeys[id]; ok {
		return t.T(key)
	}
	return fallback
}

func localizedTemplateSkillDesc(t kit.Tokens, name, fallback string) string {
	if key, ok := templateSkillDescKeys[name]; ok {
		return t.T(key)
	}
	return fallback
}

func localizedKickoffStatus(t kit.Tokens, st KickoffStepStatus) string {
	if key, ok := kickoffStatusKeys[st]; ok {
		return t.T(key)
	}
	return string(st)
}
