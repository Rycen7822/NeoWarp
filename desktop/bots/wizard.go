package bots

import (
	"net/url"
	"strings"

	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type WizardProps struct {
	Tokens    kit.Tokens
	Module    *Module
	Templates []BotTemplate
}

func CreationWizardView(props WizardProps) ui.Element {
	t, mod := bindView(props.Tokens, props.Module)
	templates := props.Templates
	if len(templates) == 0 {
		templates = BuiltInTemplates()
	}

	draft := mod.State.ensureWizardDraft(templates)
	modeSig := draft.mode
	nameSig := draft.name
	agentSig := draft.agent
	modelSig := draft.model
	effortSig := draft.effort
	envSig := draft.envID
	workingDirSig := draft.workingDir
	runtimeEnvSig := draft.runtimeEnv
	customRuntimeSig := ui.NewSignal(false)
	aguiEndpointSig := draft.aguiEndpoint
	aguiHeaderSig := draft.aguiAuthHeader
	aguiTokenSig := draft.aguiAuthToken
	purposeSig := draft.purpose
	importPathSig := draft.importPath
	errSig := draft.err
	selectedTpl := draft.selectedTpl
	selectedSkills := draft.selectedSkills

	if curAgent := strings.TrimSpace(agentSig.Peek()); curAgent != "" &&
		mod.State.ModelsAgent.Peek() != curAgent && !mod.State.ModelsLoading.Peek() {
		mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
			Agent: curAgent,
			EnvID: strings.TrimSpace(envSig.Peek()),
		})
	}

	closeWizard := func() {
		kick := mod.State.Kickoff.Peek()
		if kick.Active && kick.ErrorText == "" {
			return
		}
		mod.State.Kickoff.Set(KickoffState{})
		mod.State.WizardOpen.Set(false)
		mod.State.ResetWizardDraft()
	}
	submitWizard := func() {
		curMode := modeSig.Peek()
		botName := strings.TrimSpace(nameSig.Peek())
		importSrc := strings.TrimSpace(importPathSig.Peek())
		if curMode == "import" {
			if plan := mod.State.ImportPlan.Peek(); plan != nil {
				if importSrc == "" {
					importSrc = strings.TrimSpace(plan.SourcePath)
				}
				if botName == "" {
					botName = strings.TrimSpace(plan.ProposedName)
				}
			}
			if importSrc == "" {
				errSig.Set(t.T(i18n.KeyBotsImportNoSource))
				return
			}
		}
		if botName == "" {
			errSig.Set(t.T(i18n.KeyBotsPleaseEnterABotName))
			return
		}
		curAgent := strings.TrimSpace(agentSig.Peek())
		aguiEP := strings.TrimSpace(aguiEndpointSig.Peek())
		if strings.EqualFold(curAgent, "agui") && !isValidAGUIEndpointURL(aguiEP) {
			errSig.Set(t.T(i18n.KeyBotsAguiEndpointRequired))
			return
		}
		var curEnv, curWD, curRT string
		if !strings.EqualFold(curAgent, "agui") {
			var verr error
			if curEnv, curWD, curRT, verr = normalizeWorkEnvDraft(
				envSig.Peek(), workingDirSig.Peek(), runtimeEnvSig.Peek(),
			); verr != nil {
				errSig.Set(verr.Error())
				return
			}
		}
		errSig.Set("")
		var skills []string
		templateID := ""
		if curMode == "template" {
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
		req := CreateBotRequest{
			Mode:           curMode,
			Name:           botName,
			Agent:          curAgent,
			Model:          strings.TrimSpace(modelSig.Peek()),
			Effort:         strings.TrimSpace(effortSig.Peek()),
			EnvID:          curEnv,
			WorkingDir:     curWD,
			RuntimeEnv:     curRT,
			AGUIEndpoint:   aguiEP,
			AGUIAuthHeader: strings.TrimSpace(aguiHeaderSig.Peek()),
			AGUIAuthToken:  strings.TrimSpace(aguiTokenSig.Peek()),
			TemplateID:     templateID,
			Purpose:        strings.TrimSpace(purposeSig.Peek()),
			SelectedSkills: skills,
			ImportSource:   importSrc,
		}
		mod.actions().CreateBot(req)
	}

	p := t.Palette
	sep := float32(t.Ruler.PanelSeparatorWidth)
	root := ui.Column().Style(
		s.Width(s.Fill),
		s.Grow(1),
		s.Shrink(1),
		s.MinHeight(0),
		s.Gap(14),
		s.Padding(18, 20),
		s.Radius(kit.RadiusLG),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(sep),
		s.BorderColor(kit.Color(p.Outline)),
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
			renderWizardSubmitting(t, mod, closeWizard)
		}, func() {
			kit.DialogHeader(t, icons.Agent, t.T(i18n.KeyBotsCreateNewBot), "Close new bot wizard", closeWizard)

			ui.Column().Style(
				s.Width(s.Fill),
				s.Grow(1),
				s.Shrink(1),
				s.MinHeight(0),
				s.Overflow(s.Scroll),
				s.Gap(12),
				s.Padding(0, 8, 2, 0),
			).Children(func() {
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
							if id == prevMode {
								return
							}
							errSig.Set("")
							modeSig.Set(id)
							switch id {
							case "template":
								curID := selectedTpl.Peek()
								for _, tpl := range templates {
									if tpl.ID == curID {
										applyBotTemplate(t, draft, tpl)
										mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
											Agent: agentSig.Peek(),
											EnvID: strings.TrimSpace(envSig.Peek()),
										})
										break
									}
								}
							case "import":
								if prevMode == "template" {
									clearTemplateDefaults(t, templates, draft)
								}
								mod.actions().RefreshImportSources(strings.TrimSpace(importPathSig.Peek()))
							default:
								if prevMode == "template" {
									clearTemplateDefaults(t, templates, draft)
								}
							}
						},
					})

					switch curMode {
					case "template":
						renderTemplatePicker(t, templates, draft, func(agent string) {
							modelSig.Set("")
							effortSig.Set("")
							mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
								Agent: agent,
								EnvID: strings.TrimSpace(envSig.Peek()),
							})
						})
					case "import":
						renderImportSection(t, mod, draft)
					}
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
					kit.FieldLabel(t, t.T(i18n.KeyBotsBotName))
					nameIn := ui.TextInput(nameSig).Placeholder(t.T(i18n.KeyBotsEGPrReviewer))
					nameIn.Label("Wizard bot name").Style(kit.InputAttrs(t)...)
					nameIn.AutoFocus()
					nameIn.OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							submitWizard()
							return true
						}
						if k.Key == ui.KeyEscape && k.Mods == 0 {
							closeWizard()
							return true
						}
						draft.nameEdited = true
						return false
					})
				})

				ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
					kit.FieldLabel(t, t.T(i18n.KeyBotsAgentCli))
					ui.Dynamic(func() {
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
							OnSelect: func(id string) {
								if id == agentSig.Peek() {
									return
								}
								agentSig.Set(id)
								modelSig.Set("")
								effortSig.Set("")
								mod.State.ModelsNotice.Set("")
								if id == "agui" {
									if ep := strings.TrimSpace(aguiEndpointSig.Peek()); isValidAGUIEndpointURL(ep) {
										mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
											Agent:      "agui",
											Endpoint:   ep,
											AuthHeader: strings.TrimSpace(aguiHeaderSig.Peek()),
											AuthToken:  strings.TrimSpace(aguiTokenSig.Peek()),
											Force:      true,
										})
									} else {
										mod.State.ModelsAgent.Set("agui")
										mod.State.Models.Set(nil)
									}
								} else {
									mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
										Agent: id,
										EnvID: strings.TrimSpace(envSig.Peek()),
									})
								}
							},
						})
					})
				})

				ui.Dynamic(func() {
					curAg := agentSig.Get()
					if curAg == "agui" {
						renderAGUIConnectionFields(
							t, mod,
							aguiEndpointSig, aguiHeaderSig, aguiTokenSig,
							false, nil,
							func() {
								ep := strings.TrimSpace(aguiEndpointSig.Peek())
								if !isValidAGUIEndpointURL(ep) {
									errSig.Set(t.T(i18n.KeyBotsAguiEndpointRequired))
									return
								}
								errSig.Set("")
								mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
									Agent:      "agui",
									Endpoint:   ep,
									AuthHeader: strings.TrimSpace(aguiHeaderSig.Peek()),
									AuthToken:  strings.TrimSpace(aguiTokenSig.Peek()),
									Force:      true,
								})
							},
							submitWizard,
						)
					}
					renderBotModelEffortFields(t, mod, curAg, modelSig, effortSig, func() {
						if curAg == "agui" {
							ep := strings.TrimSpace(aguiEndpointSig.Peek())
							if !isValidAGUIEndpointURL(ep) {
								errSig.Set(t.T(i18n.KeyBotsAguiEndpointRequired))
								return
							}
							errSig.Set("")
							mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
								Agent:      "agui",
								Endpoint:   ep,
								AuthHeader: strings.TrimSpace(aguiHeaderSig.Peek()),
								AuthToken:  strings.TrimSpace(aguiTokenSig.Peek()),
								Force:      true,
							})
							return
						}
						mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
							Agent: curAg,
							EnvID: strings.TrimSpace(envSig.Peek()),
							Force: true,
						})
					})
					if curAg != "agui" {
						renderBotWorkEnvFields(workEnvFieldsProps{
							Tokens:        t,
							Module:        mod,
							EnvSig:        envSig,
							WorkingDirSig: workingDirSig,
							RuntimeEnvSig: runtimeEnvSig,
							CustomModeSig: customRuntimeSig,
							OnEnvChanged: func(nextEnvID string) {
								modelSig.Set("")
								effortSig.Set("")
								mod.actions().RequestBotModelsWithProbe(BotModelsRequest{
									Agent: agentSig.Peek(),
									EnvID: nextEnvID,
									Force: true,
								})
							},
							ShowDesc: false,
						})
					}
				})

				ui.Show(func() bool { return modeSig.Get() != "import" }, func() {
					ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
						kit.FieldLabel(t, t.T(i18n.KeyBotsPurposeInstructions))
						purposeIn := ui.TextArea(purposeSig).Lines(2, 5).Placeholder(t.T(i18n.KeyBotsWhatShouldThisBotFocus))
						purposeIn.Label("Wizard purpose").Style(kit.InputAttrs(t)...)
						purposeIn.OnTextKey(func(k ui.TextKey) bool {
							if k.Key == ui.KeyEscape && k.Mods == 0 {
								closeWizard()
								return true
							}
							draft.purposeEdited = true
							return false
						})
					})
				})

				ui.Dynamic(func() {
					if msg := errSig.Get(); msg != "" {
						renderWizardErrorBanner(t, msg)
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
				ui.Dynamic(func() {
					curMode := modeSig.Get()
					ctaText := t.T(i18n.KeyBotsCreateBot)
					disabled := false
					if curMode == "import" {
						ctaText = t.T(i18n.KeyBotsImportBot)
						hasPath := strings.TrimSpace(importPathSig.Get()) != "" || mod.State.ImportPlan.Get() != nil
						disabled = !hasPath
					}
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     ctaText,
						Label:    "Submit new bot",
						Variant:  kit.ButtonPrimary,
						Disabled: disabled,
						OnClick:  submitWizard,
					})
				})
			})
		})
	})

	return root
}

func renderBotModelEffortFields(
	t kit.Tokens,
	mod *Module,
	agent string,
	modelSig, effortSig *ui.Signal[string],
	onRefresh func(),
) {
	models := mod.State.Models.Get()
	loading := mod.State.ModelsLoading.Get()
	selectedModel := modelSig.Get()
	defaultLabel := strings.TrimPrefix(strings.TrimSpace(t.T(i18n.KeyBotsDefault)), "· ")
	if defaultLabel == "" {
		defaultLabel = "Default"
	}

	opts := make([]kit.SelectOption, 0, len(models)+2)
	opts = append(opts, kit.SelectOption{ID: "", Label: defaultLabel})
	var matchedEfforts []string
	foundSelected := selectedModel == ""
	for _, m := range models {
		lbl := strings.TrimSpace(m.Label)
		if lbl == "" {
			lbl = m.ID
		}
		opts = append(opts, kit.SelectOption{ID: m.ID, Label: lbl, Subtitle: m.Subtitle})
		if m.ID == selectedModel {
			foundSelected = true
			matchedEfforts = m.Efforts
		}
	}
	if !foundSelected && selectedModel != "" {
		opts = append(opts, kit.SelectOption{ID: selectedModel, Label: selectedModel})
	}
	ph := defaultLabel
	if loading && len(models) == 0 {
		ph = defaultLabel + " ..."
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsModel))
				ui.Spacer()
				actionChip(t, t.T(i18n.KeyBotsRefresh), "Refresh bot models", chipNeutral, func() {
					if onRefresh != nil {
						onRefresh()
						return
					}
					mod.actions().RequestBotModels(agent)
				})
			})
			kit.SelectField(kit.SelectFieldProps{
				Tokens:      t,
				Label:       "Select bot model",
				Placeholder: ph,
				SelectedID:  selectedModel,
				Options:     opts,
				Filterable:  len(opts) > 6,
				OnSelect: func(id string) {
					modelSig.Set(id)
					effortSig.Set("")
				},
			})
		})

		if len(matchedEfforts) > 0 {
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsEffort))
				effOpts := make([]kit.SegmentedOption, 0, len(matchedEfforts)+1)
				effOpts = append(effOpts, kit.SegmentedOption{ID: "", Label: defaultLabel, A11y: "Effort default"})
				for _, ef := range matchedEfforts {
					effOpts = append(effOpts, kit.SegmentedOption{ID: ef, Label: ef, A11y: "Effort " + ef})
				}
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "Bot reasoning effort",
					Selected: effortSig.Get(),
					Options:  effOpts,
					OnSelect: func(id string) { effortSig.Set(id) },
				})
			})
		}
	})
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
	case "agui":
		return "AG-UI"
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
	case "agy", "antigravity":
		return icons.ProviderAntigravity
	case "agui":
		return icons.Globe
	default:
		return icons.Agent
	}
}

func isValidAGUIEndpointURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return false
	}
	return u.User == nil
}

func renderAGUIConnectionFields(
	t kit.Tokens,
	mod *Module,
	endpointSig, authHeaderSig, authTokenSig *ui.Signal[string],
	hasSavedToken bool,
	clearTokenSig *ui.Signal[bool],
	onTest, onSubmit func(),
) {
	p := t.Palette
	subSize := max(kit.CompactFontSize(t.UIFont)-1, kit.MicroFontMinSize)
	handleEnter := func(k ui.TextKey) bool {
		if k.Key == ui.KeyEnter && k.Mods == 0 && onSubmit != nil {
			onSubmit()
			return true
		}
		return false
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsAguiEndpoint))
				ui.Spacer()
				if onTest != nil {
					actionChip(t, t.T(i18n.KeyBotsAguiTestModels), "Test AG-UI endpoint", chipNeutral, onTest)
				}
			})
			epIn := ui.TextInput(endpointSig).Placeholder(t.T(i18n.KeyBotsAguiEndpointPlaceholder)).OnTextKey(handleEnter)
			epIn.Label("AG-UI endpoint URL").Style(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...)
			ui.Text(t.T(i18n.KeyBotsAguiEndpointHint)).Style(
				kit.ApplyUIFont(t.UIFont), s.FontSize(subSize), s.TextColor(kit.Color(p.TextSub)),
			)
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			kit.FieldLabel(t, t.T(i18n.KeyBotsAguiAuthHeader))
			hdrIn := ui.TextInput(authHeaderSig).Placeholder("Authorization").OnTextKey(handleEnter)
			hdrIn.Label("AG-UI auth header").Style(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...)
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsAguiAuthToken))
				ui.Spacer()
				if hasSavedToken && clearTokenSig != nil {
					if clearTokenSig.Get() {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsAguiTokenWillClear), Tone: kit.BadgeWarning})
					} else {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyBotsAguiTokenSaved), Tone: kit.BadgeSuccess})
						actionChip(t, t.T(i18n.KeyBotsAguiClearToken), "Clear AG-UI token", chipDanger, func() {
							authTokenSig.Set("")
							clearTokenSig.Set(true)
						})
					}
				}
			})
			tokIn := ui.TextInput(authTokenSig).
				Password(true).
				Placeholder(t.T(i18n.KeyBotsAguiAuthTokenPlaceholder)).
				OnTextKey(func(k ui.TextKey) bool {
					if clearTokenSig != nil && clearTokenSig.Peek() {
						clearTokenSig.Set(false)
					}
					return handleEnter(k)
				})
			tokIn.Label("AG-UI auth token").Style(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont))...)
		})

		if notice := strings.TrimSpace(mod.State.ModelsNotice.Get()); notice != "" {
			ui.Text(notice).Style(
				kit.ApplyUIFont(t.UIFont), s.FontSize(subSize), s.TextColor(kit.Color(p.TextSub)),
			)
		}
	})
}

func clearTemplateDefaults(t kit.Tokens, templates []BotTemplate, draft *wizardDraftState) {
	if !draft.nameEdited {
		curName := strings.TrimSpace(draft.name.Peek())
		for _, tpl := range templates {
			if curName == tpl.Name || curName == localizedTemplateName(t, tpl.ID, tpl.Name) {
				draft.name.Set("")
				break
			}
		}
	}
	if !draft.purposeEdited {
		curPurpose := strings.TrimSpace(draft.purpose.Peek())
		for _, tpl := range templates {
			if curPurpose == tpl.SoulPrompt || curPurpose == localizedTemplatePrompt(t, tpl.ID, tpl.SoulPrompt) {
				draft.purpose.Set("")
				break
			}
		}
	}
}

func applyBotTemplate(t kit.Tokens, draft *wizardDraftState, tpl BotTemplate) {
	if !draft.nameEdited {
		draft.name.Set(localizedTemplateName(t, tpl.ID, tpl.Name))
	}
	if tpl.Agent != "" {
		draft.agent.Set(tpl.Agent)
		draft.model.Set("")
		draft.effort.Set("")
	}
	if !draft.purposeEdited {
		draft.purpose.Set(localizedTemplatePrompt(t, tpl.ID, tpl.SoulPrompt))
	}
	draft.selectedSkills.Clear()
	for _, sk := range tpl.Skills {
		if sk.Enabled {
			draft.selectedSkills.Add(sk.Name)
		}
	}
}

func renderTemplatePicker(
	t kit.Tokens,
	templates []BotTemplate,
	draft *wizardDraftState,
	onAgentChanged func(agent string),
) {
	p := t.Palette
	curID := draft.selectedTpl.Get()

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
				draft.selectedTpl.Set(id)
				for _, tpl := range templates {
					if tpl.ID == id {
						prevAgent := draft.agent.Peek()
						applyBotTemplate(t, draft, tpl)
						if draft.agent.Peek() != prevAgent && onAgentChanged != nil {
							onAgentChanged(draft.agent.Peek())
						}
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
			ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
				kit.FieldLabel(t, t.T(i18n.KeyBotsIncludedSkills))
				for _, sk := range tpl.Skills {
					skill := sk
					checked := draft.selectedSkills.Has(skill.Name)
					row := ui.Row().
						Role(ui.RoleToggleButton).
						Label(skill.Name).
						Checked(checked).
						Focusable().
						Style(
							s.Width(s.Fill),
							s.MinHeight(34),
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
						draft.selectedSkills.Toggle(skill.Name)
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
						ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							ui.Text(skill.Name).Style(
								kit.MonoMicroAttrs(t, skill.Name),
								s.TextColor(kit.Color(p.TextMain)),
								s.SingleLine(true),
							)
							ui.Text(localizedTemplateSkillDesc(t, skill.Name, skill.Description)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextSub)),
							)
						})
					})
				}
			})
		}
		break
	}
}

func renderImportSection(t kit.Tokens, mod *Module, draft *wizardDraftState) {
	p := t.Palette
	sources := mod.State.ImportSources.Get()
	plan := mod.State.ImportPlan.Get()

	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			pathIn := ui.TextInput(draft.importPath).
				Placeholder(t.T(i18n.KeyBotsImportPathPlaceholder)).
				OnTextKey(func(k ui.TextKey) bool {
					if k.Key == ui.KeyEnter && k.Mods == 0 {
						mod.actions().RefreshImportSources(strings.TrimSpace(draft.importPath.Peek()))
						return true
					}
					return false
				})
			pathIn.Label("Import folder path").Style(append(kit.InputAttrs(t, kit.ApplyTerminalFont(t.TerminalFont)), s.Grow(1), s.MinWidth(0))...)
			actionChip(t, t.T(i18n.KeyBotsBrowseFolder), "Browse import folder", chipNeutral, func() {
				mod.actions().BrowseFolder(t.T(i18n.KeyBotsImportAnExistingBotConfiguration), func(picked string) {
					if strings.TrimSpace(picked) != "" {
						draft.importPath.Set(strings.TrimSpace(picked))
						mod.actions().RefreshImportSources(strings.TrimSpace(picked))
					}
				})
			})
		})

		if len(sources) > 1 {
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
				for _, src := range sources {
					opt := src
					selected := plan != nil && strings.EqualFold(plan.SourcePath, opt.RootDir)
					actionChip(t, opt.Label, "Select import source "+opt.Label, chipTone(selected), func() {
						draft.importPath.Set(opt.RootDir)
						mod.actions().RefreshImportSources(opt.RootDir)
					})
				}
			})
		}

		renderImportPlanCard(t, plan, draft.name)
		if plan == nil {
			ui.Text(t.T(i18n.KeyBotsSupportsOrcaOpenbotOpenclawAnd)).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		}
	})
}

func renderImportPlanCard(t kit.Tokens, plan *ImportPlanSummary, nameSig *ui.Signal[string]) {
	p := t.Palette
	if plan == nil {
		return
	}
	summary := t.Tf(i18n.KeyBotsDSkillsDSchedulesImported, plan.SkillsCount, plan.SchedulesCount)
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
			ui.Text(plan.ProposedName).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontWeight(s.Medium),
				s.TextColor(kit.Color(p.TextMain)),
				s.Grow(1),
				s.MinWidth(0),
				s.SingleLine(true),
			)
			actionChip(t, t.T(i18n.KeyBotsUseName), "Use imported bot name", chipNeutral, func() {
				nameSig.Set(plan.ProposedName)
			})
		})
		ui.Text(summary).Style(monoSummaryAttrs(t, summary), s.TextColor(kit.Color(p.TextSub)))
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

func renderWizardSubmitting(t kit.Tokens, mod *Module, closeWizard func()) {
	p := t.Palette
	ui.Column().Role(ui.RoleStatus).Label("Bot creation status").Style(
		s.Width(s.Fill),
		s.Gap(14),
		kit.ContentFadeMotion(),
	).Children(func() {
		ui.Dynamic(func() {
			kick := mod.State.Kickoff.Get()
			if kick.ErrorText == "" {
				ui.Column().Style(s.Width(s.Fill), s.Padding(20, 8), s.Align(s.Center), s.Gap(8)).Children(func() {
					ui.Box().Style(s.TextColor(kit.AccentFill(p))).Children(func() {
						icons.Render(icons.Agent, 24)
					})
					ui.Text(t.Tf(i18n.KeyBotsStartingS, kick.BotName)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontWeight(s.Semibold),
						s.TextColor(kit.Color(p.TextMain)),
					)
					ui.Text(t.T(i18n.KeyBotsCreatingBot)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				})
				return
			}
			kit.DialogHeader(t, icons.Warning, t.T(i18n.KeyBotsCreateNewBot), "Close failed wizard", closeWizard)
			renderWizardErrorBanner(t, kick.ErrorText)
			kit.DialogFooter(t, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyBotsBackToForm),
					Label:   "Back to wizard form",
					Variant: kit.ButtonGhost,
					OnClick: func() {
						mod.State.Kickoff.Set(KickoffState{})
					},
				})
			}, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyCommonClose),
					Label:   "Dismiss kickoff error",
					Variant: kit.ButtonSecondary,
					OnClick: closeWizard,
				})
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    t.T(i18n.KeyCommonRetry),
					Label:   "Retry bot kickoff",
					Variant: kit.ButtonPrimary,
					OnClick: func() {
						mod.actions().RetryKickoff(kick.BotID)
					},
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
			s.MinWidth(0),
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
	templatePromptKeys = map[string]i18n.Key{
		"code-reviewer":      i18n.KeyBotsTemplateCodeReviewerAsk,
		"repo-maintainer":    i18n.KeyBotsTemplateRepoMaintAsk,
		"research-assistant": i18n.KeyBotsTemplateResearchAsk,
	}
	templateSkillDescKeys = map[string]i18n.Key{
		"pr-review":          i18n.KeyBotsSkillPrReviewDesc,
		"test-triage":        i18n.KeyBotsSkillTestTriageDesc,
		"work-items":         i18n.KeyBotsSkillIssueTriageDesc,
		"issue-triage":       i18n.KeyBotsSkillIssueTriageDesc,
		"release-notes":      i18n.KeyBotsSkillReleaseNotesDesc,
		"code-audit":         i18n.KeyBotsSkillArchTraceDesc,
		"architecture-trace": i18n.KeyBotsSkillArchTraceDesc,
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

func localizedTemplatePrompt(t kit.Tokens, id, fallback string) string {
	if key, ok := templatePromptKeys[id]; ok {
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
