package projects

import (
	"slices"
	"strings"
	"sync/atomic"

	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type harnessChoice struct {
	ID    string
	Label string
}

var workspaceHarnessChoices = []harnessChoice{
	{ID: "codex", Label: "Codex"},
	{ID: "pi", Label: "Pi"},
	{ID: "claude", Label: "Claude"},
	{ID: "antigravity", Label: "Antigravity"},
	{ID: "opencode", Label: "OpenCode"},
	{ID: "", Label: "Terminal"},
}

func harnessIconName(id string) string {
	switch id {
	case "codex":
		return icons.ProviderCodex
	case "pi":
		return icons.ProviderPi
	case "claude":
		return icons.ProviderClaude
	case "antigravity", "agy":
		return icons.ProviderAntigravity
	case "opencode":
		return icons.CodeFile
	case "":
		return icons.Terminal
	default:
		return icons.Agent
	}
}

var workspacePermissionChoices = []harnessChoice{
	{ID: "ask", Label: "Ask"},
	{ID: "auto", Label: "Auto"},
	{ID: "full-access", Label: "Full Access"},
}

func defaultWorkspaceHarness(raw string) string {
	norm := strings.ToLower(strings.TrimSpace(raw))
	if norm == "agy" {
		norm = "antigravity"
	}
	for _, hc := range workspaceHarnessChoices {
		if hc.ID != "" && hc.ID == norm {
			return hc.ID
		}
	}
	return "codex"
}

func workspacePermissionsForHarness(harness string) []harnessChoice {
	supported := chatui.SupportedPermissionModes(harness)
	out := make([]harnessChoice, 0, len(workspacePermissionChoices))
	for _, pc := range workspacePermissionChoices {
		if slices.Contains(supported, chatui.PermissionMode(pc.ID)) {
			out = append(out, pc)
		}
	}
	if len(out) == 0 {
		return workspacePermissionChoices
	}
	return out
}

func normalizeWorkspacePermission(harness, current string) string {
	allowed := workspacePermissionsForHarness(harness)
	for _, pc := range allowed {
		if pc.ID == current {
			return current
		}
	}
	return allowed[0].ID
}

func sortWorkspaceModels(choices []chatui.ModelChoice) []chatui.ModelChoice {
	out := append([]chatui.ModelChoice(nil), choices...)
	slices.SortStableFunc(out, func(a, b chatui.ModelChoice) int {
		if a.Preferred != b.Preferred {
			if a.Preferred {
				return -1
			}
			return 1
		}
		return 0
	})
	return out
}

func renderNewWorkspaceDialog(t kit.Tokens, props Props) {
	if props.State == nil || props.State.NewWorkspaceOpen == nil {
		return
	}
	st := props.State
	p := t.Palette

	ui.DialogBase(st.NewWorkspaceOpen, func(backdrop, panel ui.Element) {
		dlgStyleBackdropAndPanel(t, backdrop, panel, "New Workspace", 700)

		initSnap := st.Catalog.Peek()
		initProjID := strings.TrimSpace(st.NewWorkspaceProjectID.Peek())
		if initProjID == "" {
			for _, proj := range initSnap.Projects {
				if !isProjectHidden(proj) {
					initProjID = proj.ID
					break
				}
			}
		}
		initEnvID := strings.TrimSpace(st.NewWorkspaceEnvID.Peek())
		if initEnvID == "" {
			initEnvID = firstReadyEnvForProject(initSnap, initProjID)
		}

		projSig := ui.NewSignal(initProjID).OwnedWrite()
		envSig := ui.NewSignal(initEnvID).OwnedWrite()
		gitModeSig := ui.NewSignal(coreprojects.WorkspaceModeNewWorktree).OwnedWrite()
		nameSig := ui.NewSignal("").OwnedWrite()
		baseRefSig := ui.NewSignal("").OwnedWrite()
		branchOverrideSig := ui.NewSignal("").OwnedWrite()
		advancedOpenSig := ui.NewSignal(false).OwnedWrite()
		branchesSig := ui.NewSignalFunc([]string(nil), nil).OwnedWrite()
		branchesLoadingSig := ui.NewSignal(false).OwnedWrite()
		branchesLoadingShown := kit.BindDelayedBool(branchesLoadingSig.Get, kit.LoadingRevealDelay)

		defaultAgent := ""
		if st.DefaultAgent != nil {
			defaultAgent = st.DefaultAgent.Peek()
		}
		initHarness := defaultWorkspaceHarness(defaultAgent)
		harnessSig := ui.NewSignal(initHarness).OwnedWrite()
		surfaceSig := ui.NewSignal(LaunchSurfaceChat).OwnedWrite()
		modelsSig := ui.NewSignalFunc([]chatui.ModelChoice(nil), nil).OwnedWrite()
		modelsLoadingSig := ui.NewSignal(false).OwnedWrite()
		modelsLoadingShown := kit.BindDelayedBool(modelsLoadingSig.Get, kit.LoadingRevealDelay)
		modelsErrSig := ui.NewSignal("").OwnedWrite()
		modelIDSig := ui.NewSignal("").OwnedWrite()
		effortSig := ui.NewSignal("").OwnedWrite()
		permSig := ui.NewSignal(normalizeWorkspacePermission(initHarness, "ask")).OwnedWrite()

		submittingSig := ui.NewSignal(false).OwnedWrite()
		errSig := ui.NewSignal("").OwnedWrite()

		var branchGen atomic.Int64
		var modelGen atomic.Int64
		var closed atomic.Bool
		focusedPrimary := false
		ui.OnCleanup(func() { closed.Store(true) })

		loadBranches := func(projectID, envID string) {
			if closed.Load() || projectID == "" || envID == "" {
				return
			}
			proj, ok := st.ProjectByID(projectID)
			if !ok || proj.Kind != coreprojects.ProjectKindGit {
				branchesSig.Set(nil)
				baseRefSig.Set("")
				return
			}
			if _, hasSetup := st.HostSetupFor(projectID, envID); !hasSetup || props.Actions.ListBranches == nil {
				branchesSig.Set(nil)
				return
			}
			gen := branchGen.Add(1)
			branchesLoadingSig.Set(true)
			props.Actions.ListBranches(projectID, envID, func(res rpcv1.WorkspaceBranchesResult, err error) {
				if closed.Load() || branchGen.Load() != gen {
					return
				}
				branchesLoadingSig.Set(false)
				if err != nil {
					branchesSig.Set(nil)
					return
				}
				branchesSig.Set(append([]string(nil), res.Branches...))
				defRef := strings.TrimSpace(res.DefaultBranch)
				if defRef == "" {
					defRef = strings.TrimSpace(res.Current)
				}
				if defRef == "" && len(res.Branches) > 0 {
					defRef = res.Branches[0]
				}
				baseRefSig.Set(defRef)
			})
		}

		loadModels := func(envID, harness, surface string) {
			if closed.Load() {
				return
			}
			env := dlgEnvByID(dlgEnvList(st.Catalog.Peek()), envID)
			if harness == "" || surface != LaunchSurfaceChat || env.Kind == coreprojects.EnvKindSSH {
				modelsLoadingSig.Set(false)
				modelsErrSig.Set("")
				modelsSig.Set(nil)
				return
			}
			if props.Actions.ProbeModels == nil {
				modelsSig.Set(nil)
				return
			}
			gen := modelGen.Add(1)
			modelsLoadingSig.Set(true)
			modelsErrSig.Set("")
			props.Actions.ProbeModels(envID, harness, func(choices []chatui.ModelChoice, defaultModel string, err error) {
				if closed.Load() || modelGen.Load() != gen {
					return
				}
				modelsLoadingSig.Set(false)
				if err != nil {
					modelsErrSig.Set(err.Error())
					modelsSig.Set(nil)
					return
				}
				sorted := sortWorkspaceModels(choices)
				modelsSig.Set(sorted)
				chosen := strings.TrimSpace(defaultModel)
				if chosen == "" && len(sorted) > 0 {
					chosen = sorted[0].ModelID
				}
				modelIDSig.Set(chosen)
				effortSig.Set(defaultEffortForModel(sorted, chosen))
			})
		}

		lastLoadedSetupID := ""
		if initProjID != "" && initEnvID != "" {
			if hs, ok := st.HostSetupFor(initProjID, initEnvID); ok {
				lastLoadedSetupID = hs.ID
			}
			loadBranches(initProjID, initEnvID)
		}
		loadModels(initEnvID, harnessSig.Peek(), surfaceSig.Peek())

		ui.Watch(st.NewWorkspaceProjectID.Get, func(nextID, _ string) {
			if trimmed := strings.TrimSpace(nextID); trimmed != "" && trimmed != projSig.Peek() {
				projSig.Set(trimmed)
				loadBranches(trimmed, envSig.Peek())
			}
		})
		ui.Watch(st.NewWorkspaceEnvID.Get, func(nextEnv, _ string) {
			if trimmed := strings.TrimSpace(nextEnv); trimmed != "" && trimmed != envSig.Peek() {
				envSig.Set(trimmed)
				loadBranches(projSig.Peek(), trimmed)
				loadModels(trimmed, harnessSig.Peek(), surfaceSig.Peek())
			}
		})
		ui.Watch(func() string {
			snap := st.Catalog.Get()
			hs, ok := findHostSetup(snap.HostSetups, projSig.Get(), envSig.Get())
			if !ok {
				return ""
			}
			return hs.ID
		}, func(setupID, _ string) {
			if setupID != "" && setupID != lastLoadedSetupID {
				lastLoadedSetupID = setupID
				loadBranches(projSig.Peek(), envSig.Peek())
			}
		})

		dlgHeader(t, icons.Plus, t.T(i18n.KeyCommonNewWorkspace), "Close new workspace dialog", func() {
			st.NewWorkspaceOpen.Set(false)
		})

		ui.Column().Style(s.Width(s.Fill), s.Shrink(1), s.Overflow(s.Scroll), s.Gap(16)).Children(func() {
			ui.Dynamic(func() {
				snap := st.Catalog.Get()
				envs := dlgEnvList(snap)
				curProjID := projSig.Get()
				curEnvID := envSig.Get()

				visibleProjs := make([]rpcv1.Project, 0, len(snap.Projects))
				var selProj *rpcv1.Project
				for i := range snap.Projects {
					proj := snap.Projects[i]
					if isProjectHidden(proj) && proj.ID != curProjID {
						continue
					}
					visibleProjs = append(visibleProjs, proj)
					if proj.ID == curProjID {
						cp := proj
						selProj = &cp
					}
				}
				if selProj == nil && len(visibleProjs) > 0 {
					cp := visibleProjs[0]
					selProj = &cp
					curProjID = cp.ID
				}

				curEnv := dlgEnvByID(envs, curEnvID)
				curEnvID = curEnv.ID
				_, hasSetup := findHostSetup(snap.HostSetups, curProjID, curEnvID)
				readyEnvs, unconfiguredEnvs := partitionEnvsForProject(envs, snap.HostSetups, curProjID)

				ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Align(s.Start)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
							dlgSectionLabel(t, t.T(i18n.KeyProjectsProject))
							ui.Spacer()
							kit.Button(kit.ButtonProps{
								Tokens:   t,
								Text:     t.T(i18n.KeyCommonAdd),
								Label:    "Add project from workspace composer",
								Icon:     icons.Plus,
								IconSize: kit.IconSizeMicro,
								Variant:  kit.ButtonGhost,
								Compact:  true,
								OnClick:  func() { st.OpenAddProject(curEnvID, AddModeBrowse, "") },
							})
						})
						if len(visibleProjs) == 0 {
							ui.Text(t.T(i18n.KeyProjectsNoProjectsYetAddOne)).Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextSub)),
							)
						} else {
							projOpts := make([]kit.SelectOption, 0, len(visibleProjs))
							for _, pr := range visibleProjs {
								icon := icons.Git
								if pr.Kind == coreprojects.ProjectKindFolder {
									icon = icons.Folder
								}
								projOpts = append(projOpts, kit.SelectOption{
									ID:    pr.ID,
									Label: pr.DisplayName,
									Icon:  icon,
								})
							}
							kit.SelectField(kit.SelectFieldProps{
								Tokens:     t,
								Label:      "Workspace project",
								SelectedID: curProjID,
								Options:    projOpts,
								OnSelect: func(id string) {
									projSig.Set(id)
									nextEnv := curEnvID
									if _, ok := findHostSetup(st.Catalog.Peek().HostSetups, id, nextEnv); !ok {
										nextEnv = firstReadyEnvForProject(st.Catalog.Peek(), id)
										envSig.Set(nextEnv)
									}
									errSig.Set("")
									loadBranches(id, nextEnv)
									loadModels(nextEnv, harnessSig.Peek(), surfaceSig.Peek())
								},
							})
						}
					})

					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
							dlgSectionLabel(t, t.T(i18n.KeyProjectsEnvironment))
							ui.Spacer()
							kit.Button(kit.ButtonProps{
								Tokens:   t,
								Text:     "SSH",
								Label:    "Add SSH host from workspace composer",
								Icon:     icons.Plus,
								IconSize: kit.IconSizeMicro,
								Variant:  kit.ButtonGhost,
								Compact:  true,
								OnClick:  func() { st.OpenSSHHostDialog() },
							})
						})
						envOpts := make([]kit.SelectOption, 0, len(readyEnvs)+len(unconfiguredEnvs))
						for _, env := range readyEnvs {
							envOpts = append(envOpts, kit.SelectOption{
								ID:    env.ID,
								Label: localizedEnvLabel(t, dlgEnvChipLabel(env)),
							})
						}
						for _, env := range unconfiguredEnvs {
							envOpts = append(envOpts, kit.SelectOption{
								ID:       env.ID,
								Label:    localizedEnvLabel(t, dlgEnvChipLabel(env)),
								Subtitle: t.T(i18n.KeyProjectsNeedsFolderSetup),
							})
						}
						kit.SelectField(kit.SelectFieldProps{
							Tokens:     t,
							Label:      "Workspace environment",
							SelectedID: curEnvID,
							Options:    envOpts,
							OnSelect: func(id string) {
								envSig.Set(id)
								if dlgEnvByID(envs, id).Kind == coreprojects.EnvKindSSH {
									surfaceSig.Set(LaunchSurfaceTerminal)
								}
								errSig.Set("")
								loadBranches(curProjID, id)
								loadModels(id, harnessSig.Peek(), surfaceSig.Peek())
							},
						})
					})
				})

				if selProj != nil && !hasSetup {
					envDisp := localizedEnvLabel(t, dlgEnvChipLabel(curEnv))
					ui.Column().Style(dlgCardAttrs(t, s.Padding(10, 12), s.Gap(8))...).Children(func() {
						ui.Text(t.Tf(i18n.KeyProjectsSIsNotConfiguredOn, selProj.DisplayName, envDisp)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
						ui.Row().Style(s.Gap(8)).Children(func() {
							kit.Button(kit.ButtonProps{
								Tokens:  t,
								Text:    t.T(i18n.KeyProjectsBindExistingFolder),
								Label:   "Bind existing folder on environment",
								Variant: kit.ButtonSecondary,
								OnClick: func() { st.OpenAddProject(curEnvID, AddModeBrowse, selProj.ID) },
							})
							kit.Button(kit.ButtonProps{
								Tokens:  t,
								Text:    t.T(i18n.KeyProjectsCloneRepository),
								Label:   "Clone project to environment",
								Variant: kit.ButtonGhost,
								OnClick: func() { st.OpenAddProject(curEnvID, AddModeClone, selProj.ID) },
							})
						})
					})
				}
			})

			ui.Dynamic(func() {
				snap := st.Catalog.Get()
				selProj, _, setup, hasSetup := resolveWorkspaceSelection(snap, projSig.Get(), envSig.Get())
				if selProj == nil || !hasSetup {
					return
				}
				ui.Column().Style(s.Width(s.Fill), s.Gap(16)).Children(func() {
					dlgDivider(t)
					renderWorkspacePathSection(
						t, *selProj, setup, gitModeSig, nameSig, baseRefSig,
						branchOverrideSig, advancedOpenSig, branchesSig, branchesLoadingShown, &focusedPrimary,
					)
				})
			})

			dlgDivider(t)

			ui.Dynamic(func() {
				snap := st.Catalog.Get()
				curEnv := dlgEnvByID(dlgEnvList(snap), envSig.Get())
				renderWorkspaceHarnessSection(
					t, curEnv, harnessSig, surfaceSig, modelsSig, modelsLoadingShown,
					modelsErrSig, modelIDSig, effortSig, permSig, loadModels,
				)
			})
		})

		ui.Dynamic(func() {
			if msg := errSig.Get(); msg != "" {
				dlgErrorBanner(t, msg)
			}
		})

		kit.DialogFooter(t, nil, func() {
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyCommonCancel),
				Label:   "Cancel new workspace",
				Variant: kit.ButtonGhost,
				OnClick: func() { st.NewWorkspaceOpen.Set(false) },
			})
			kit.Button(kit.ButtonProps{
				Tokens:  t,
				Text:    t.T(i18n.KeyProjectsCreateWorkspace),
				Label:   "Submit create workspace",
				Variant: kit.ButtonPrimary,
				OnClick: func() {
					if submittingSig.Peek() || props.Actions.CreateAndLaunchWorkspace == nil {
						return
					}
					snap := st.Catalog.Peek()
					selProj, curEnv, _, hasSetup := resolveWorkspaceSelection(snap, projSig.Peek(), envSig.Peek())
					if selProj == nil {
						errSig.Set(t.T(i18n.KeyProjectsSelectOrAddAProject))
						return
					}
					if !hasSetup {
						errSig.Set(t.T(i18n.KeyProjectsConfigureAProjectPathOn))
						return
					}
					mode := coreprojects.WorkspaceModeFolderInstance
					baseRef := ""
					branchOverride := ""
					if selProj.Kind == coreprojects.ProjectKindGit {
						mode = gitModeSig.Peek()
						baseRef = strings.TrimSpace(baseRefSig.Peek())
						if mode == coreprojects.WorkspaceModeNewWorktree {
							branchOverride = strings.TrimSpace(branchOverrideSig.Peek())
						}
						if mode == coreprojects.WorkspaceModeReuseBranch && baseRef == "" {
							errSig.Set(t.T(i18n.KeyProjectsSelectOrEnterAnExisting))
							return
						}
					}
					harness := harnessSig.Peek()
					surface := surfaceSig.Peek()
					if harness == "" || curEnv.Kind == coreprojects.EnvKindSSH {
						surface = LaunchSurfaceTerminal
					}
					req := CreateAndLaunchRequest{
						Create: rpcv1.WorkspaceCreateParams{
							ProjectID:      selProj.ID,
							EnvID:          curEnv.ID,
							Mode:           mode,
							Name:           strings.TrimSpace(nameSig.Peek()),
							BaseRef:        baseRef,
							BranchOverride: branchOverride,
						},
						Harness:        harness,
						Surface:        surface,
						ModelID:        strings.TrimSpace(modelIDSig.Peek()),
						Effort:         strings.TrimSpace(effortSig.Peek()),
						PermissionMode: normalizeWorkspacePermission(harness, strings.TrimSpace(permSig.Peek())),
					}
					submittingSig.Set(true)
					errSig.Set("")
					props.Actions.CreateAndLaunchWorkspace(req, func(_ rpcv1.Workspace, err error) {
						if closed.Load() {
							return
						}
						submittingSig.Set(false)
						if err != nil {
							errSig.Set(err.Error())
							return
						}
						st.NewWorkspaceOpen.Set(false)
					})
				},
			})
		})
	})
}

func renderWorkspacePathSection(
	t kit.Tokens,
	proj rpcv1.Project,
	setup rpcv1.ProjectHostSetup,
	gitModeSig, nameSig, baseRefSig, branchOverrideSig *ui.Signal[string],
	advancedOpenSig *ui.Signal[bool],
	branchesSig *ui.Signal[[]string],
	branchesLoadingSig *ui.Signal[bool],
	focusedPrimary *bool,
) {
	p := t.Palette
	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		if proj.Kind == coreprojects.ProjectKindFolder {
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				dlgSectionLabel(t, t.T(i18n.KeyProjectsFolderPath))
				ui.Text(setup.RootPath).Style(
					kit.MonoMicroAttrs(t, setup.RootPath),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				dlgSectionLabel(t, t.T(i18n.KeyProjectsWorkspaceNameOptional))
				in := ui.TextInput(nameSig).Placeholder(CompactPathTail(setup.RootPath))
				in.Label("Folder workspace name").Style(dlgInputAttrs(t)...)
				if focusedPrimary != nil && !*focusedPrimary {
					*focusedPrimary = true
					in.AutoFocus()
				}
			})
			return
		}

		curMode := gitModeSig.Get()
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
			dlgSectionLabel(t, t.T(i18n.KeyProjectsBranchStrategy))
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   t,
				Label:    "Workspace git mode",
				Selected: curMode,
				Options: []kit.SegmentedOption{
					{
						ID:    coreprojects.WorkspaceModeNewWorktree,
						Label: t.T(i18n.KeyProjectsNewWorktree),
						A11y:  "Workspace mode " + coreprojects.WorkspaceModeNewWorktree,
					},
					{
						ID:    coreprojects.WorkspaceModeUseMain,
						Label: t.T(i18n.KeyProjectsMainCheckout),
						A11y:  "Workspace mode " + coreprojects.WorkspaceModeUseMain,
					},
					{
						ID:    coreprojects.WorkspaceModeReuseBranch,
						Label: t.T(i18n.KeyProjectsExistingBranch),
						A11y:  "Workspace mode " + coreprojects.WorkspaceModeReuseBranch,
					},
				},
				OnSelect: func(id string) { gitModeSig.Set(id) },
			})
		})

		if curMode == coreprojects.WorkspaceModeUseMain {
			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				kit.MicroLabel(t, t.T(i18n.KeyProjectsCheckoutPath))
				ui.Text(setup.RootPath).Style(
					kit.MonoMicroAttrs(t, setup.RootPath),
					s.TextColor(kit.Color(p.TextSub)),
					s.SingleLine(true),
				)
			})
			return
		}

		ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Align(s.Start)).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
				dlgSectionLabel(t, t.T(i18n.KeyProjectsWorkspaceNameOptional))
				in := ui.TextInput(nameSig).Placeholder(t.T(i18n.KeyProjectsAutoGeneratedIfBlank))
				in.Label("Workspace name").Style(dlgInputAttrs(t)...)
				if focusedPrimary != nil && !*focusedPrimary {
					*focusedPrimary = true
					in.AutoFocus()
				}
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
				refLabel := t.T(i18n.KeyProjectsBaseBranch)
				if curMode == coreprojects.WorkspaceModeReuseBranch {
					refLabel = t.T(i18n.KeyCommonBranch)
				}
				dlgSectionLabel(t, refLabel)
				ui.Dynamic(func() {
					branches := branchesSig.Get()
					curRef := baseRefSig.Get()
					if branchesLoadingSig.Get() {
						renderLoadingFieldShell(t, t.T(i18n.KeyProjectsLoadingBranches))
						return
					}
					if len(branches) > 0 {
						opts := make([]kit.SelectOption, 0, len(branches))
						for _, br := range branches {
							opts = append(opts, kit.SelectOption{ID: br, Label: br, Icon: icons.Git})
						}
						kit.SelectField(kit.SelectFieldProps{
							Tokens:      t,
							Label:       "Workspace base ref",
							Placeholder: "main",
							SelectedID:  curRef,
							Options:     opts,
							OnSelect:    func(id string) { baseRefSig.Set(id) },
						})
						return
					}
					ui.TextInput(baseRefSig).Placeholder("main").Label("Workspace base ref").Style(dlgInputAttrs(t)...)
				})
			})
		})

		if curMode == coreprojects.WorkspaceModeNewWorktree {
			ui.Dynamic(func() {
				advOpen := advancedOpenSig.Get()
				icon := icons.ChevronRight
				if advOpen {
					icon = icons.ChevronDown
				}
				ui.Row().Style(s.Align(s.Center)).Children(func() {
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyProjectsCustomBranchName),
						Label:    "Toggle branch override",
						Icon:     icon,
						IconSize: kit.IconSizeMicro,
						Variant:  kit.ButtonGhost,
						Compact:  true,
						OnClick:  func() { advancedOpenSig.Set(!advancedOpenSig.Peek()) },
					})
				})
				if advOpen {
					ui.TextInput(branchOverrideSig).Placeholder("feat/my-branch").Label("Branch override").Style(
						dlgInputAttrs(t)...,
					)
				}
			})
		}
	})
}

func renderWorkspaceHarnessSection(
	t kit.Tokens,
	curEnv rpcv1.Environment,
	harnessSig, surfaceSig *ui.Signal[string],
	modelsSig *ui.Signal[[]chatui.ModelChoice],
	modelsLoadingSig *ui.Signal[bool],
	modelsErrSig, modelIDSig, effortSig, permSig *ui.Signal[string],
	loadModels func(envID, harness, surface string),
) {
	p := t.Palette
	isSSH := curEnv.Kind == coreprojects.EnvKindSSH
	curHarness := harnessSig.Get()
	curSurface := surfaceSig.Get()
	if isSSH {
		curSurface = LaunchSurfaceTerminal
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.T(i18n.KeyCommonAgent))
			opts := make([]kit.SegmentedOption, 0, len(workspaceHarnessChoices))
			for _, hc := range workspaceHarnessChoices {
				lbl := hc.Label
				if hc.ID == "" {
					lbl = t.T(i18n.KeyPaletteCategoryTerminal)
				}
				opts = append(opts, kit.SegmentedOption{
					ID:    hc.ID,
					Label: lbl,
					A11y:  "Select harness " + hc.Label,
					Icon:  harnessIconName(hc.ID),
				})
			}
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   t,
				Label:    "Workspace agent",
				Selected: curHarness,
				Options:  opts,
				OnSelect: func(id string) {
					harnessSig.Set(id)
					permSig.Set(normalizeWorkspacePermission(id, permSig.Peek()))
					nextSurf := surfaceSig.Peek()
					if isSSH {
						nextSurf = LaunchSurfaceTerminal
					}
					loadModels(curEnv.ID, id, nextSurf)
				},
			})
		})

		if curHarness == "" {
			return
		}

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
			dlgSectionLabel(t, t.T(i18n.KeyProjectsInterface))
			if isSSH {
				sshLabel := t.T(i18n.KeyProjectsTerminalCliSsh)
				ui.Text(sshLabel).Style(
					kit.MonoMicroAttrs(t, sshLabel),
					s.TextColor(kit.Color(p.TextSub)),
				)
			} else {
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "Launch interface",
					Selected: curSurface,
					Options: []kit.SegmentedOption{
						{ID: LaunchSurfaceChat, Label: t.T(i18n.KeySettingsChatHeading), A11y: "Launch Native Chat"},
						{ID: LaunchSurfaceTerminal, Label: t.T(i18n.KeyProjectsTerminalCli), A11y: "Launch Terminal CLI"},
					},
					OnSelect: func(id string) {
						surfaceSig.Set(id)
						if id == LaunchSurfaceChat {
							loadModels(curEnv.ID, harnessSig.Peek(), LaunchSurfaceChat)
						}
					},
				})
			}
		})

		if curSurface != LaunchSurfaceChat {
			return
		}

		if mErr := modelsErrSig.Get(); mErr != "" {
			base := p.Surface1
			if p.Raw.IsLight {
				base = p.Raw.Background
			}
			warnFg := theme.ForegroundColorWithMinimumContrast(p.StatusWarning, base, theme.MinContrastText)
			ui.Text(mErr).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(warnFg)),
			)
		}

		choices := modelsSig.Get()
		curModel := modelIDSig.Get()
		allowedPerms := workspacePermissionsForHarness(curHarness)
		curPerm := normalizeWorkspacePermission(curHarness, permSig.Get())

		ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Align(s.Start)).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
				dlgSectionLabel(t, t.T(i18n.KeyProjectsModel))
				if modelsLoadingSig.Get() {
					renderLoadingFieldShell(t, t.T(i18n.KeyProjectsLoadingModels))
				} else {
					modelOpts := make([]kit.SelectOption, 0, len(choices)+1)
					modelOpts = append(modelOpts, kit.SelectOption{
						ID:       "",
						Label:    t.T(i18n.KeyCommonDefault),
						Subtitle: t.T(i18n.KeyProjectsUseCliDefaultModel),
					})
					for _, ch := range choices {
						lbl := strings.TrimSpace(ch.ModelLabel)
						if lbl == "" {
							lbl = ch.ModelID
						}
						modelOpts = append(modelOpts, kit.SelectOption{
							ID:       ch.ModelID,
							Label:    lbl,
							Subtitle: ch.ModelID,
						})
					}
					kit.SelectField(kit.SelectFieldProps{
						Tokens:      t,
						Label:       "Workspace model",
						Placeholder: t.T(i18n.KeyCommonDefault),
						SelectedID:  curModel,
						Options:     modelOpts,
						Filterable:  len(choices) > 6,
						OnSelect: func(id string) {
							modelIDSig.Set(id)
							effortSig.Set(defaultEffortForModel(choices, id))
						},
					})
				}
			})

			ui.Column().Style(s.NoShrink(true), s.Gap(6)).Children(func() {
				dlgSectionLabel(t, t.T(i18n.KeyProjectsPermissions))
				permOpts := make([]kit.SegmentedOption, 0, len(allowedPerms))
				for _, pc := range allowedPerms {
					permOpts = append(permOpts, kit.SegmentedOption{
						ID:    pc.ID,
						Label: localizedPermissionChoice(t, pc.ID, pc.Label),
						A11y:  "Select permission " + pc.ID,
					})
				}
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "Workspace permissions",
					Selected: curPerm,
					Options:  permOpts,
					OnSelect: func(id string) { permSig.Set(id) },
				})
			})
		})

		if efforts := effortsForModel(choices, curModel); len(efforts) > 0 {
			curEff := effortSig.Get()
			effOpts := make([]kit.SegmentedOption, 0, len(efforts))
			for _, ef := range efforts {
				effOpts = append(effOpts, kit.SegmentedOption{
					ID:    ef,
					Label: formatEffortLabel(t, ef),
					A11y:  "Select effort " + ef,
				})
			}
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Wrap(true), s.Gap(8)).Children(func() {
				dlgSectionLabel(t, t.T(i18n.KeyProjectsReasoningEffort))
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "Workspace reasoning effort",
					Selected: curEff,
					Options:  effOpts,
					OnSelect: func(id string) { effortSig.Set(id) },
				})
			})
		}
	})
}

func renderLoadingFieldShell(t kit.Tokens, text string) {
	p := t.Palette
	bg := kit.Color(p.Raw.Background)
	if p.Raw.IsLight {
		bg = kit.ElevatedSurface(p)
	}
	ui.Row().Style(
		s.Width(s.Fill),
		s.Height(kit.ControlHeight),
		s.Align(s.Center),
		s.Padding(0, 10),
		s.Radius(kit.RadiusMD),
		s.Background(bg),
		s.BorderWidth(1),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.7)),
		s.Opacity(0.75),
	).Children(func() {
		ui.Text(text).Style(
			kit.MonoMicroAttrs(t, text),
			s.TextColor(kit.Color(p.TextSub)),
			s.SingleLine(true),
		)
	})
}

func localizedPermissionChoice(t kit.Tokens, id, fallback string) string {
	switch id {
	case "ask":
		return t.T(i18n.KeyCommonAsk)
	case "auto":
		return t.T(i18n.KeyCommonAuto)
	case "full-access":
		return t.T(i18n.KeyProjectsFullAccess)
	default:
		return fallback
	}
}

func formatEffortLabel(t kit.Tokens, ef string) string {
	switch strings.ToLower(strings.TrimSpace(ef)) {
	case "low":
		return t.T(i18n.KeyCommonLow)
	case "medium":
		return t.T(i18n.KeyCommonMedium)
	case "high":
		return t.T(i18n.KeyCommonHigh)
	case "xhigh":
		return t.T(i18n.KeyCommonXhigh)
	case "max":
		return t.T(i18n.KeyCommonMax)
	default:
		return ef
	}
}

func resolveWorkspaceSelection(
	snap rpcv1.CatalogSnapshot,
	projID, envID string,
) (*rpcv1.Project, rpcv1.Environment, rpcv1.ProjectHostSetup, bool) {
	var selProj *rpcv1.Project
	var firstVisible *rpcv1.Project
	for i := range snap.Projects {
		proj := snap.Projects[i]
		if isProjectHidden(proj) && proj.ID != projID {
			continue
		}
		if firstVisible == nil {
			cp := proj
			firstVisible = &cp
		}
		if proj.ID == projID {
			cp := proj
			selProj = &cp
			break
		}
	}
	if selProj == nil {
		selProj = firstVisible
	}
	curEnv := dlgEnvByID(dlgEnvList(snap), envID)
	if selProj == nil {
		return nil, curEnv, rpcv1.ProjectHostSetup{}, false
	}
	setup, hasSetup := findHostSetup(snap.HostSetups, selProj.ID, curEnv.ID)
	return selProj, curEnv, setup, hasSetup
}

func firstReadyEnvForProject(snap rpcv1.CatalogSnapshot, projectID string) string {
	for _, hs := range snap.HostSetups {
		if hs.ProjectID == projectID && strings.TrimSpace(hs.EnvID) != "" {
			return hs.EnvID
		}
	}
	return coreprojects.EnvLocalID
}

func findHostSetup(setups []rpcv1.ProjectHostSetup, projectID, envID string) (rpcv1.ProjectHostSetup, bool) {
	for _, hs := range setups {
		if hs.ProjectID == projectID && hs.EnvID == envID {
			return hs, true
		}
	}
	return rpcv1.ProjectHostSetup{}, false
}

func partitionEnvsForProject(
	envs []rpcv1.Environment,
	setups []rpcv1.ProjectHostSetup,
	projectID string,
) (ready, unconfigured []rpcv1.Environment) {
	readySet := make(map[string]bool)
	for _, hs := range setups {
		if hs.ProjectID == projectID {
			readySet[hs.EnvID] = true
		}
	}
	for _, env := range envs {
		if readySet[env.ID] {
			ready = append(ready, env)
		} else {
			unconfigured = append(unconfigured, env)
		}
	}
	return ready, unconfigured
}

func effortsForModel(choices []chatui.ModelChoice, modelID string) []string {
	for _, ch := range choices {
		if ch.ModelID == modelID {
			return ch.Efforts
		}
	}
	return nil
}

func defaultEffortForModel(choices []chatui.ModelChoice, modelID string) string {
	for _, ch := range choices {
		if ch.ModelID == modelID {
			return ch.DefaultEffort
		}
	}
	return ""
}
