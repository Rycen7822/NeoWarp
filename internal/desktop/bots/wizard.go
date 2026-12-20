package bots

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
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
			kit.DialogHeader(t, icons.Agent, "Create New Bot", "Close new bot wizard", closeWizard)

			ui.Column().Style(s.Width(s.Fill), s.Shrink(1), s.Overflow(s.Scroll), s.Gap(14)).Children(func() {
				ui.Dynamic(func() {
					curMode := modeSig.Get()
					kit.SegmentedControl(kit.SegmentedProps{
						Tokens:   t,
						Label:    "Bot creation mode",
						Selected: curMode,
						Options: []kit.SegmentedOption{
							{ID: "blank", Label: "Blank", A11y: "Wizard mode blank"},
							{ID: "template", Label: "Starter Template", A11y: "Wizard mode template"},
							{ID: "import", Label: "Import Plan", A11y: "Wizard mode import"},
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
						kit.FieldLabel(t, "Bot name")
						nameIn := ui.TextInput(nameSig).Placeholder("e.g. PR Reviewer")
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
						kit.FieldLabel(t, "Agent CLI")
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
						kit.FieldLabel(t, "Purpose / instructions")
						purposeIn := ui.TextArea(purposeSig).Lines(2, 5).Placeholder("What should this bot focus on?")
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
					Text:    "Cancel",
					Label:   "Cancel new bot",
					Variant: kit.ButtonGhost,
					OnClick: closeWizard,
				})
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    "Create Bot",
					Label:   "Submit new bot",
					Variant: kit.ButtonPrimary,
					OnClick: func() {
						botName := strings.TrimSpace(nameSig.Peek())
						if botName == "" {
							errSig.Set("Please enter a bot name.")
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
			Label: tpl.Name,
			A11y:  "Template " + tpl.ID,
		})
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
		kit.FieldLabel(t, "Template")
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
		ui.Text(tpl.Description).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		if len(tpl.Skills) > 0 {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Gap(4),
			).Children(func() {
				kit.FieldLabel(t, "Included skills")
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
						ui.Text(skill.Description).Style(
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
				ui.Text("Import an existing bot configuration").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
					s.Grow(1),
					s.MinWidth(0),
				)
			})
			ui.Text("Supports Orca, OpenBot, OpenClaw, and Hermes bot folders. Schedules import disabled and secret files are automatically excluded.").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		})
		return
	}
	summary := fmt.Sprintf("%d skills \u00b7 %d schedules (imported disabled)", plan.SkillsCount, plan.SchedulesCount)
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
			actionButton(t, "Use name", "Use imported bot name", chipNeutral, func() {
				nameSig.Set(plan.ProposedName)
			})
		})
		ui.Text(summary).Style(
			monoSummaryAttrs(t, summary),
			s.TextColor(kit.Color(p.TextSub)),
		)
		if len(plan.RefusedSecrets) > 0 {
			warnFg := theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface1, theme.MinContrastText)
			ui.Text("Refused secret files: "+strings.Join(plan.RefusedSecrets, ", ")).Style(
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
			kit.MicroLabel(t, "Kickoff progress")
			ui.Text(func() string { return "Starting " + mod.State.Kickoff.Get().BotName }).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Semibold),
				s.TextColor(kit.Color(p.TextMain)),
			)
		})
		stepDefs := []struct {
			label  string
			status func() KickoffStepStatus
		}{
			{"1. Create bot", func() KickoffStepStatus { return mod.State.Kickoff.Get().CreateStatus }},
			{"2. Start Agent", func() KickoffStepStatus { return mod.State.Kickoff.Get().StartStatus }},
			{"3. First message", func() KickoffStepStatus { return mod.State.Kickoff.Get().FirstMsg }},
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
					kit.Badge(kit.BadgeProps{Tokens: t, Text: string(st), Tone: tone})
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
						actionButton(t, "Retry", "Retry bot kickoff", chipPrimary, func() {
							mod.actions().RetryKickoff(kick.BotID)
						})
						actionButton(t, "Close", "Dismiss kickoff error", chipNeutral, func() {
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
