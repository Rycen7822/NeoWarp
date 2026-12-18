package bots

import (
	"fmt"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// WizardProps configures the New Bot creation dialog and 3-step kickoff screen.
type WizardProps struct {
	Tokens    kit.Tokens
	Module    *Module
	Templates []BotTemplate
}

// CreationWizardView renders the New Bot dialog (Blank / Starter Template with
// selectable skills / Import Plan card) and the 3-step first-run kickoff progress
// bar (Create bot -> Start Agent -> First message) with retry support.
func CreationWizardView(props WizardProps) ui.Element {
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
	templates := props.Templates
	if len(templates) == 0 {
		templates = BuiltInTemplates()
	}

	modeSig := ui.NewSignal("blank")
	nameSig := ui.NewSignal("")
	agentSig := ui.NewSignal("codex")
	purposeSig := ui.NewSignal("")
	selectedTpl := ui.NewSignal(templates[0].ID)
	var initSkills []string
	for _, sk := range templates[0].Skills {
		if sk.Enabled {
			initSkills = append(initSkills, sk.Name)
		}
	}
	selectedSkills := ui.NewSet(initSkills...)

	root := ui.Column().Role(ui.RoleDialog).Label("New bot wizard").Style(
		s.Width(s.Fill),
		s.Padding(pad*1.5),
		s.Gap(pad),
		s.Radius(pad),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	)

	root.Children(func() {
		ui.Dynamic(func() {
			kick := mod.State.Kickoff.Get()
			if kick.Active {
				renderKickoffProgress(t, mod, kick)
				return
			}

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				icons.Render(icons.Agent, 15)
				ui.Text("Create New Bot").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontWeight(s.Semibold),
					s.TextColor(kit.Color(p.TextMain)),
				)
				ui.Spacer()
				actionChip(t, "Close", "Close new bot wizard", false, false, func() {
					mod.State.WizardOpen.Set(false)
				})
			})

			curMode := modeSig.Get()
			ui.Row().Style(s.Gap(6)).Children(func() {
				for _, m := range []struct {
					id    string
					label string
				}{
					{"blank", "Blank"},
					{"template", "Starter Template"},
					{"import", "Import Plan"},
				} {
					choice := m
					actionChip(t, choice.label, "Wizard mode "+choice.id, curMode == choice.id, false, func() {
						modeSig.Set(choice.id)
						if choice.id == "template" && strings.TrimSpace(nameSig.Peek()) == "" {
							curID := selectedTpl.Peek()
							for _, tpl := range templates {
								if tpl.ID == curID {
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
									break
								}
							}
						}
					})
				}
			})

			switch curMode {
			case "template":
				renderTemplatePicker(t, templates, selectedTpl, selectedSkills, nameSig, agentSig, purposeSig)
			case "import":
				renderImportPlanCard(t, mod.State.ImportPlan.Get(), nameSig)
			}

			ui.Text("Bot Name").Style(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)), s.TextColor(kit.Color(p.TextSub)))
			ui.TextInput(nameSig).Placeholder("e.g. PR Reviewer").Label("Wizard bot name").Style(
				kit.ApplyUIFont(t.UIFont),
				s.Width(s.Fill),
				s.Padding(5, 8),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Raw.Background)),
				s.TextColor(kit.Color(p.TextMain)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			)

			ui.Text("Agent CLI").Style(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)), s.TextColor(kit.Color(p.TextSub)))
			curAgent := agentSig.Get()
			ui.Row().Style(s.Gap(6)).Children(func() {
				for _, ag := range []string{"codex", "pi", "agy", "claude"} {
					a := ag
					actionChip(t, a, "Wizard agent "+a, curAgent == a, false, func() {
						agentSig.Set(a)
					})
				}
			})

			ui.Text("Purpose / Soul").Style(kit.ApplyUIFont(t.UIFont), s.FontSize(kit.CompactFontSize(t.UIFont)), s.TextColor(kit.Color(p.TextSub)))
			ui.TextArea(purposeSig).Lines(2, 5).Placeholder("What should this bot focus on?").Label("Wizard purpose").Style(
				kit.ApplyUIFont(t.UIFont),
				s.Width(s.Fill),
				s.Padding(5, 8),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Raw.Background)),
				s.TextColor(kit.Color(p.TextMain)),
				s.BorderWidth(float32(r.PanelSeparatorWidth)),
				s.BorderColor(kit.Color(p.Outline)),
			)

			ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(6)).Children(func() {
				actionChip(t, "Create Bot", "Submit new bot", true, false, func() {
					botName := strings.TrimSpace(nameSig.Peek())
					if botName == "" {
						return
					}
					var skills []string
					if modeSig.Peek() == "template" {
						for _, tpl := range templates {
							if tpl.ID == selectedTpl.Peek() {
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
						TemplateID:     selectedTpl.Peek(),
						Purpose:        strings.TrimSpace(purposeSig.Peek()),
						SelectedSkills: skills,
						ImportSource:   importSrc,
					}
					if mod.Actions != nil {
						mod.Actions.CreateBot(req)
					}
				})
			})
		})
	})

	return root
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
	r := t.Ruler
	curID := selectedTpl.Get()

	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(6)).Children(func() {
		for _, tpl := range templates {
			item := tpl
			actionChip(t, item.Name, "Template "+item.ID, curID == item.ID, false, func() {
				selectedTpl.Set(item.ID)
				nameSig.Set(item.Name)
				if item.Agent != "" {
					agentSig.Set(item.Agent)
				}
				purposeSig.Set(item.SoulPrompt)
				selectedSkills.Clear()
				for _, sk := range item.Skills {
					if sk.Enabled {
						selectedSkills.Add(sk.Name)
					}
				}
			})
		}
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
				s.Padding(6),
				s.Gap(4),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface2)),
			).Children(func() {
				ui.Text("Template Skills").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.FontWeight(s.Medium),
					s.TextColor(kit.Color(p.TextMain)),
				)
				for _, sk := range tpl.Skills {
					skill := sk
					sig := ui.NewSignal(selectedSkills.PeekHas(skill.Name))
					ui.Checkbox(sig, skill.Name+" — "+skill.Description).OnChange(func() {
						selectedSkills.Set(skill.Name, sig.Peek())
					})
				}
			})
		}
		break
	}
}

func renderImportPlanCard(t kit.Tokens, plan *ImportPlanSummary, nameSig *ui.Signal[string]) {
	p := t.Palette
	r := t.Ruler
	if plan == nil {
		ui.Text("No external import source selected.").Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		return
	}
	ui.Column().Role(ui.RoleGroup).Label("Import plan preview").Style(
		s.Width(s.Fill),
		s.Padding(8),
		s.Gap(4),
		s.Radius(float32(r.ControlRadius)),
		s.Background(kit.Color(p.Surface2)),
		s.BorderWidth(float32(r.PanelSeparatorWidth)),
		s.BorderColor(kit.Color(p.Outline)),
	).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
			kit.Badge(kit.BadgeProps{Tokens: t, Text: plan.SourceKind, Tone: kit.BadgeAccent})
			ui.Text(plan.ProposedName).Style(kit.ApplyUIFont(t.UIFont), s.FontWeight(s.Medium), s.TextColor(kit.Color(p.TextMain)))
			ui.Spacer()
			actionChip(t, "Use name", "Use imported bot name", false, false, func() {
				nameSig.Set(plan.ProposedName)
			})
		})
		ui.Text(fmt.Sprintf("%d skills · %d schedules (imported disabled)", plan.SkillsCount, plan.SchedulesCount)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)
		if len(plan.RefusedSecrets) > 0 {
			ui.Text("Refused secret files: "+strings.Join(plan.RefusedSecrets, ", ")).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.StatusWarning)),
			)
		}
	})
}

func renderKickoffProgress(t kit.Tokens, mod *Module, kick KickoffState) {
	p := t.Palette
	r := t.Ruler
	ui.Column().Role(ui.RoleStatus).Label("Bot kickoff progress").Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("Starting "+kick.BotName).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontWeight(s.Semibold),
			s.TextColor(kit.Color(p.TextMain)),
		)
		steps := []struct {
			label  string
			status KickoffStepStatus
		}{
			{"1. Create bot", kick.CreateStatus},
			{"2. Start Agent", kick.StartStatus},
			{"3. First message", kick.FirstMsg},
		}
		for _, st := range steps {
			tone := kit.BadgeMuted
			switch st.status {
			case KickoffRunning:
				tone = kit.BadgeAccent
			case KickoffDone:
				tone = kit.BadgeSuccess
			case KickoffFailed:
				tone = kit.BadgeError
			}
			ui.Row().Style(
				s.Width(s.Fill),
				s.Align(s.Center),
				s.Gap(8),
				s.Padding(6, 8),
				s.Radius(float32(r.ControlRadius)),
				s.Background(kit.Color(p.Surface2)),
			).Children(func() {
				ui.Text(st.label).Style(kit.ApplyUIFont(t.UIFont), s.TextColor(kit.Color(p.TextMain)), s.Grow(1))
				kit.Badge(kit.BadgeProps{Tokens: t, Text: string(st.status), Tone: tone})
			})
		}
		if kick.ErrorText != "" {
			ui.Text(kick.ErrorText).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.StatusError)),
			)
			actionChip(t, "Retry", "Retry bot kickoff", true, false, func() {
				if mod.Actions != nil {
					mod.Actions.RetryKickoff(kick.BotID)
				}
			})
		}
	})
}
