package projects

import (
	"strings"
	"sync/atomic"

	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	coreprojects "github.com/Rycen7822/NeoWarp/internal/projects"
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
	{ID: "", Label: "Blank Terminal"},
}

var workspacePermissionChoices = []harnessChoice{
	{ID: "ask", Label: "Ask"},
	{ID: "auto", Label: "Auto"},
	{ID: "full-access", Label: "Full Access"},
}

func renderNewWorkspaceDialog(t kit.Tokens, props Props) {
	if props.State == nil || props.State.NewWorkspaceOpen == nil {
		return
	}
	st := props.State
	p := t.Palette

	ui.DialogBase(st.NewWorkspaceOpen, func(backdrop, panel ui.Element) {
		dlgStyleBackdropAndPanel(t, backdrop, panel, "New Workspace", 640)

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

		harnessSig := ui.NewSignal("codex").OwnedWrite()
		surfaceSig := ui.NewSignal(LaunchSurfaceChat).OwnedWrite()
		modelsSig := ui.NewSignalFunc([]chatui.ModelChoice(nil), nil).OwnedWrite()
		modelsLoadingSig := ui.NewSignal(false).OwnedWrite()
		modelsErrSig := ui.NewSignal("").OwnedWrite()
		modelIDSig := ui.NewSignal("").OwnedWrite()
		effortSig := ui.NewSignal("").OwnedWrite()
		permSig := ui.NewSignal("ask").OwnedWrite()

		submittingSig := ui.NewSignal(false).OwnedWrite()
		errSig := ui.NewSignal("").OwnedWrite()

		var branchGen atomic.Int64
		var modelGen atomic.Int64
		var closed atomic.Bool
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
				modelsSig.Set(append([]chatui.ModelChoice(nil), choices...))
				chosen := strings.TrimSpace(defaultModel)
				if chosen == "" && len(choices) > 0 {
					chosen = choices[0].ModelID
				}
				modelIDSig.Set(chosen)
				effortSig.Set(defaultEffortForModel(choices, chosen))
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

		dlgHeader(t, icons.Plus, "New Workspace", "Close new workspace dialog", func() {
			st.NewWorkspaceOpen.Set(false)
		})

		ui.Column().Style(s.Width(s.Fill), s.Shrink(1), s.Overflow(s.Scroll), s.Gap(8)).Children(func() {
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

				ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Stretch)).Children(func() {
					ui.Column().Style(dlgCardAttrs(t, s.Grow(1), s.Padding(8), s.Gap(6))...).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
							dlgSectionLabel(t, "Project")
							ui.Spacer()
							dlgChipWithIcon(t, icons.Folder, "Add project", "Add project from workspace composer", dlgChipNeutral, func() {
								st.OpenAddProject(curEnvID, AddModeBrowse, "")
							})
						})
						if len(visibleProjs) == 0 {
							ui.Text("No projects yet. Add a repository or folder to create a workspace.").Style(
								kit.ApplyUIFont(t.UIFont),
								s.FontSize(kit.CompactFontSize(t.UIFont)),
								s.TextColor(kit.Color(p.TextSub)),
							)
						} else {
							ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(5)).Children(func() {
								for _, pr := range visibleProjs {
									item := pr
									dlgChip(t, item.DisplayName, "Select project "+item.DisplayName, dlgChipTone(curProjID == item.ID), func() {
										projSig.Set(item.ID)
										nextEnv := curEnvID
										if _, ok := findHostSetup(st.Catalog.Peek().HostSetups, item.ID, nextEnv); !ok {
											nextEnv = firstReadyEnvForProject(st.Catalog.Peek(), item.ID)
											envSig.Set(nextEnv)
										}
										errSig.Set("")
										loadBranches(item.ID, nextEnv)
										loadModels(nextEnv, harnessSig.Peek(), surfaceSig.Peek())
									})
								}
							})
						}
					})

					ui.Column().Style(dlgCardAttrs(t, s.Grow(1), s.Padding(8), s.Gap(6))...).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
							dlgSectionLabel(t, "Run on")
							ui.Spacer()
							dlgChipWithIcon(t, icons.Plus, "SSH", "Add SSH host from workspace composer", dlgChipNeutral, func() {
								st.OpenSSHHostDialog()
							})
						})
						ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(5)).Children(func() {
							for _, env := range readyEnvs {
								item := env
								dlgChip(t, dlgEnvChipLabel(item), "Select env "+item.ID, dlgChipTone(curEnvID == item.ID), func() {
									envSig.Set(item.ID)
									if item.Kind == coreprojects.EnvKindSSH {
										surfaceSig.Set(LaunchSurfaceTerminal)
									}
									errSig.Set("")
									loadBranches(curProjID, item.ID)
									loadModels(item.ID, harnessSig.Peek(), surfaceSig.Peek())
								})
							}
							for _, env := range unconfiguredEnvs {
								item := env
								lbl := dlgEnvChipLabel(item) + " (setup)"
								dlgChip(t, lbl, "Select unconfigured env "+item.ID, dlgChipTone(curEnvID == item.ID), func() {
									envSig.Set(item.ID)
									if item.Kind == coreprojects.EnvKindSSH {
										surfaceSig.Set(LaunchSurfaceTerminal)
									}
									errSig.Set("")
									loadBranches(curProjID, item.ID)
									loadModels(item.ID, harnessSig.Peek(), surfaceSig.Peek())
								})
							}
						})
					})
				})

				if selProj != nil && !hasSetup {
					ui.Column().Style(dlgCardAttrs(t, s.Padding(10), s.Gap(6))...).Children(func() {
						ui.Text(selProj.DisplayName+" is not configured on "+dlgEnvChipLabel(curEnv)+" yet.").Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextSub)),
						)
						ui.Row().Style(s.Gap(6)).Children(func() {
							dlgChip(t, "Set existing folder", "Bind existing folder on environment", dlgChipActive, func() {
								st.OpenAddProject(curEnvID, AddModeBrowse, selProj.ID)
							})
							dlgChip(t, "Clone to this environment", "Clone project to environment", dlgChipNeutral, func() {
								st.OpenAddProject(curEnvID, AddModeClone, selProj.ID)
							})
						})
					})
				}
			})

			ui.Dynamic(func() {
				snap := st.Catalog.Get()
				selProj, curEnv, setup, hasSetup := resolveWorkspaceSelection(snap, projSig.Get(), envSig.Get())
				_ = curEnv
				if selProj == nil || !hasSetup {
					return
				}
				renderWorkspacePathSection(
					t, *selProj, setup, gitModeSig, nameSig, baseRefSig,
					branchOverrideSig, advancedOpenSig, branchesSig, branchesLoadingSig,
				)
			})

			ui.Dynamic(func() {
				snap := st.Catalog.Get()
				curEnv := dlgEnvByID(dlgEnvList(snap), envSig.Get())
				renderWorkspaceHarnessSection(
					t, curEnv, harnessSig, surfaceSig, modelsSig, modelsLoadingSig,
					modelsErrSig, modelIDSig, effortSig, permSig, loadModels,
				)
			})
		})

		ui.Dynamic(func() {
			if msg := errSig.Get(); msg != "" {
				dlgErrorBanner(t, msg)
			}
		})

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8), s.NoShrink(true)).Children(func() {
			dlgChip(t, "Cancel", "Cancel new workspace", dlgChipNeutral, func() {
				st.NewWorkspaceOpen.Set(false)
			})
			dlgChip(t, "Create workspace", "Submit create workspace", dlgChipPrimary, func() {
				if submittingSig.Peek() || props.Actions.CreateAndLaunchWorkspace == nil {
					return
				}
				snap := st.Catalog.Peek()
				selProj, curEnv, _, hasSetup := resolveWorkspaceSelection(snap, projSig.Peek(), envSig.Peek())
				if selProj == nil {
					errSig.Set("Select or add a project first.")
					return
				}
				if !hasSetup {
					errSig.Set("Configure a project path on the selected environment first.")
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
						errSig.Set("Select or enter an existing branch.")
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
					PermissionMode: strings.TrimSpace(permSig.Peek()),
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
) {
	p := t.Palette
	ui.Column().Style(dlgCardAttrs(t, s.Padding(8), s.Gap(6))...).Children(func() {
		if proj.Kind == coreprojects.ProjectKindFolder {
			dlgSectionLabel(t, "Folder workspace")
			ui.Text(setup.RootPath).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextMain)),
			)
			dlgSectionLabel(t, "Workspace name (optional)")
			ui.TextInput(nameSig).Placeholder(CompactPathTail(setup.RootPath)).Label("Folder workspace name").Style(
				dlgInputAttrs(t)...,
			)
			return
		}

		curMode := gitModeSig.Get()
		ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, "Mode")
			for _, opt := range []harnessChoice{
				{ID: coreprojects.WorkspaceModeUseMain, Label: "Use main"},
				{ID: coreprojects.WorkspaceModeNewWorktree, Label: "New worktree"},
				{ID: coreprojects.WorkspaceModeReuseBranch, Label: "Existing branch"},
			} {
				choice := opt
				dlgChip(t, choice.Label, "Workspace mode "+choice.ID, dlgChipTone(curMode == choice.ID), func() {
					gitModeSig.Set(choice.ID)
				})
			}
		})

		if curMode == coreprojects.WorkspaceModeUseMain {
			ui.Text(setup.RootPath).Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}

		ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
				dlgSectionLabel(t, "Workspace name (optional)")
				ui.TextInput(nameSig).Placeholder("Auto-generated if blank").Label("Workspace name").Style(dlgInputAttrs(t)...)
			})
			ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
				refLabel := "Base ref"
				if curMode == coreprojects.WorkspaceModeReuseBranch {
					refLabel = "Branch"
				}
				dlgSectionLabel(t, refLabel)
				ui.TextInput(baseRefSig).Placeholder("main").Label("Workspace base ref").Style(dlgInputAttrs(t)...)
			})
		})
		ui.Dynamic(func() {
			branches := branchesSig.Get()
			curRef := baseRefSig.Get()
			if branchesLoadingSig.Get() {
				ui.Text("Loading branches...").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
				)
				return
			}
			if len(branches) == 0 {
				return
			}
			limit := len(branches)
			if limit > 12 {
				limit = 12
			}
			ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Gap(4)).Children(func() {
				for _, br := range branches[:limit] {
					branch := br
					dlgChip(t, branch, "Select branch "+branch, dlgChipTone(curRef == branch), func() {
						baseRefSig.Set(branch)
					})
				}
			})
		})

		if curMode == coreprojects.WorkspaceModeNewWorktree {
			ui.Dynamic(func() {
				advOpen := advancedOpenSig.Get()
				toggleLabel := "Show branch override"
				if advOpen {
					toggleLabel = "Hide branch override"
				}
				ui.Row().Style(s.Gap(6)).Children(func() {
					dlgChip(t, toggleLabel, "Toggle branch override", dlgChipNeutral, func() {
						advancedOpenSig.Set(!advancedOpenSig.Peek())
					})
				})
				if advOpen {
					dlgSectionLabel(t, "Branch override (optional)")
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

	ui.Column().Style(dlgCardAttrs(t, s.Padding(8), s.Gap(6))...).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(5)).Children(func() {
			dlgSectionLabel(t, "Harness")
			for _, hc := range workspaceHarnessChoices {
				item := hc
				dlgChip(t, item.Label, "Select harness "+item.Label, dlgChipTone(curHarness == item.ID), func() {
					harnessSig.Set(item.ID)
					nextSurf := surfaceSig.Peek()
					if isSSH {
						nextSurf = LaunchSurfaceTerminal
					}
					loadModels(curEnv.ID, item.ID, nextSurf)
				})
			}
		})

		if curHarness == "" {
			return
		}

		ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, "Launch mode")
			if !isSSH {
				dlgChip(t, "Native Chat", "Launch Native Chat", dlgChipTone(curSurface == LaunchSurfaceChat), func() {
					surfaceSig.Set(LaunchSurfaceChat)
					loadModels(curEnv.ID, harnessSig.Peek(), LaunchSurfaceChat)
				})
			}
			dlgChip(t, "Terminal CLI", "Launch Terminal CLI", dlgChipTone(curSurface == LaunchSurfaceTerminal), func() {
				surfaceSig.Set(LaunchSurfaceTerminal)
			})
			if isSSH {
				ui.Text("SSH runs via Terminal CLI").Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextHint)),
				)
			}
		})

		if curSurface != LaunchSurfaceChat {
			return
		}

		if modelsLoadingSig.Get() {
			ui.Text("Loading models...").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
		} else {
			if mErr := modelsErrSig.Get(); mErr != "" {
				ui.Text("Model probe note: "+mErr).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.StatusWarning)),
				)
			}
			choices := modelsSig.Get()
			curModel := modelIDSig.Get()
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(4)).Children(func() {
				dlgSectionLabel(t, "Model")
				dlgChip(t, "CLI Default", "Model CLI Default", dlgChipTone(curModel == ""), func() {
					modelIDSig.Set("")
					effortSig.Set("")
				})
				limit := len(choices)
				if limit > 12 {
					limit = 12
				}
				for _, ch := range choices[:limit] {
					mc := ch
					lbl := strings.TrimSpace(mc.ModelLabel)
					if lbl == "" {
						lbl = mc.ModelID
					}
					dlgChip(t, lbl, "Select model "+mc.ModelID, dlgChipTone(curModel == mc.ModelID), func() {
						modelIDSig.Set(mc.ModelID)
						effortSig.Set(mc.DefaultEffort)
					})
				}
			})

			if efforts := effortsForModel(choices, curModel); len(efforts) > 0 {
				curEff := effortSig.Get()
				ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(4)).Children(func() {
					dlgSectionLabel(t, "Effort")
					for _, ef := range efforts {
						level := ef
						dlgChip(t, level, "Select effort "+level, dlgChipTone(curEff == level), func() {
							effortSig.Set(level)
						})
					}
				})
			}
		}

		curPerm := permSig.Get()
		ui.Row().Style(s.Align(s.Center), s.Wrap(true), s.Gap(4)).Children(func() {
			dlgSectionLabel(t, "Permissions")
			for _, pc := range workspacePermissionChoices {
				item := pc
				dlgChip(t, item.Label, "Select permission "+item.ID, dlgChipTone(curPerm == item.ID), func() {
					permSig.Set(item.ID)
				})
			}
		})
	})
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
