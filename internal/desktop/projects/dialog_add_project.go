package projects

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	coreprojects "github.com/Rycen7822/NeoWarp/internal/projects"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func renderAddProjectDialog(t kit.Tokens, props Props) {
	if props.State == nil || props.State.AddProjectOpen == nil {
		return
	}
	st := props.State
	p := t.Palette

	ui.Watch(st.AddProjectOpen.Get, func(open, prev bool) {
		if open && !prev && len(st.Catalog.Peek().Environments) <= 1 {
			dlgRefreshEnvironments(props, nil)
		}
	})

	ui.DialogBase(st.AddProjectOpen, func(backdrop, panel ui.Element) {
		dlgStyleBackdropAndPanel(t, backdrop, panel, "Add Project", 560)

		pathSig := ui.NewSignal("").OwnedWrite()
		nameSig := ui.NewSignal("").OwnedWrite()
		lastSuggestedSig := ui.NewSignal("").OwnedWrite()
		repoURLSig := ui.NewSignal("").OwnedWrite()
		parentDirSig := ui.NewSignal("").OwnedWrite()
		createKindSig := ui.NewSignal(coreprojects.ProjectKindGit).OwnedWrite()
		sshPickerOpen := ui.NewSignal(false).OwnedWrite()
		inspectingSig := ui.NewSignal(false).OwnedWrite()
		submittingSig := ui.NewSignal(false).OwnedWrite()
		errSig := ui.NewSignal("").OwnedWrite()
		wslDriveRefusedSig := ui.NewSignal(false).OwnedWrite()
		refusedPathSig := ui.NewSignal("").OwnedWrite()
		inspectedSig := ui.NewSignalFunc[*rpcv1.ProjectInspectResult](nil, nil).OwnedWrite()

		var inspectGen atomic.Int64
		var closed atomic.Bool
		ui.OnCleanup(func() { closed.Store(true) })

		runInspect := func(envID, dirPath string) {
			trimmed := strings.TrimSpace(dirPath)
			if trimmed == "" {
				errSig.Set("Enter or pick a directory path first.")
				return
			}
			if props.Actions.InspectProject == nil {
				errSig.Set("Project inspection is unavailable.")
				return
			}
			gen := inspectGen.Add(1)
			inspectingSig.Set(true)
			errSig.Set("")
			wslDriveRefusedSig.Set(false)
			inspectedSig.Set(nil)
			props.Actions.InspectProject(envID, trimmed, func(res rpcv1.ProjectInspectResult, err error) {
				if closed.Load() || inspectGen.Load() != gen {
					return
				}
				inspectingSig.Set(false)
				if err != nil {
					errSig.Set(err.Error())
					return
				}
				cp := res
				inspectedSig.Set(&cp)
				curName := strings.TrimSpace(nameSig.Peek())
				prevSuggested := strings.TrimSpace(lastSuggestedSig.Peek())
				if curName == "" || curName == prevSuggested {
					nameSig.Set(cp.SuggestedName)
				}
				lastSuggestedSig.Set(cp.SuggestedName)
			})
		}

		submitAdd := func(params rpcv1.ProjectAddParams) {
			if submittingSig.Peek() || props.Actions.AddProject == nil {
				return
			}
			if bindID := strings.TrimSpace(st.AddProjectBindID.Peek()); bindID != "" {
				params.ProjectID = bindID
			}
			submittingSig.Set(true)
			errSig.Set("")
			props.Actions.AddProject(params, func(res rpcv1.ProjectAddResult, err error) {
				if closed.Load() {
					return
				}
				submittingSig.Set(false)
				if err != nil {
					errSig.Set(err.Error())
					return
				}
				if st.returnDialog != nil && st.returnDialog.Peek() == "new_workspace" {
					st.NewWorkspaceProjectID.Set(res.Project.ID)
					st.NewWorkspaceEnvID.Set(res.HostSetup.EnvID)
				}
				st.CloseAddProject()
				if props.Actions.RefreshCatalog != nil {
					props.Actions.RefreshCatalog(st.ShowHidden.Peek())
				}
			})
		}

		title := "Add Project"
		if bindID := strings.TrimSpace(st.AddProjectBindID.Peek()); bindID != "" {
			if proj, ok := st.ProjectByID(bindID); ok && strings.TrimSpace(proj.DisplayName) != "" {
				title = "Add Environment for " + proj.DisplayName
			}
		}
		dlgHeader(t, icons.FolderOpen, title, "Close add project dialog", func() {
			st.CloseAddProject()
		})

		ui.Column().Style(s.Width(s.Fill), s.Shrink(1), s.Overflow(s.Scroll), s.Gap(12)).Children(func() {
			ui.Dynamic(func() {
				curMode := st.AddProjectMode.Get()
				if curMode == "" {
					curMode = AddModeBrowse
				}
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "Add project mode",
					Selected: curMode,
					Options: []kit.SegmentedOption{
						{ID: AddModeBrowse, Label: "Existing folder", A11y: "Add project mode " + AddModeBrowse},
						{ID: AddModeClone, Label: "Clone URL", A11y: "Add project mode " + AddModeClone},
						{ID: AddModeCreate, Label: "Create new", A11y: "Add project mode " + AddModeCreate},
					},
					OnSelect: func(id string) {
						st.AddProjectMode.Set(id)
						errSig.Set("")
						wslDriveRefusedSig.Set(false)
						sshPickerOpen.Set(false)
					},
				})
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					dlgSectionLabel(t, "Environment")
					ui.Spacer()
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     "SSH hosts",
						Label:    "Open SSH hosts dialog",
						Icon:     icons.Plus,
						IconSize: 12,
						Variant:  kit.ButtonGhost,
						Compact:  true,
						OnClick:  func() { st.OpenSSHHostDialog() },
					})
				})
				ui.Dynamic(func() {
					envs := dlgEnvList(st.Catalog.Get())
					curEnvID := st.AddProjectEnvID.Get()
					opts := make([]kit.SelectOption, 0, len(envs))
					for _, env := range envs {
						opts = append(opts, kit.SelectOption{
							ID:    env.ID,
							Label: dlgEnvChipLabel(env),
						})
					}
					kit.SelectField(kit.SelectFieldProps{
						Tokens:     t,
						Label:      "Target environment",
						SelectedID: curEnvID,
						Options:    opts,
						OnSelect: func(id string) {
							st.AddProjectEnvID.Set(id)
							inspectedSig.Set(nil)
							errSig.Set("")
							wslDriveRefusedSig.Set(false)
							sshPickerOpen.Set(false)
						},
					})
				})
			})

			ui.Dynamic(func() {
				if wslDriveRefusedSig.Get() {
					ui.Column().Role(ui.RoleAlert).Style(
						dlgCardAttrs(t, s.Padding(8), s.Gap(6), s.BorderColor(kit.Color(p.StatusWarning)))...,
					).Children(func() {
						ui.Text("Windows drive paths (such as C:\\...) cannot be used in a WSL environment.").Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.StatusWarning)),
						)
						ui.Row().Style(s.Gap(6)).Children(func() {
							dlgChip(t, "Switch to Local", "Switch add project to Local", dlgChipPrimary, func() {
								st.AddProjectEnvID.Set(coreprojects.EnvLocalID)
								wslDriveRefusedSig.Set(false)
								errSig.Set("")
								inspectedSig.Set(nil)
								if refused := strings.TrimSpace(refusedPathSig.Peek()); refused != "" {
									refusedPathSig.Set("")
									if st.AddProjectMode.Peek() == AddModeBrowse || st.AddProjectMode.Peek() == "" {
										pathSig.Set(refused)
										nameSig.Set("")
										runInspect(coreprojects.EnvLocalID, refused)
									} else {
										parentDirSig.Set(refused)
									}
								}
							})
						})
					})
					return
				}
				if msg := errSig.Get(); msg != "" {
					dlgErrorBanner(t, msg)
				}
			})

			ui.Dynamic(func() {
				envs := dlgEnvList(st.Catalog.Get())
				curEnv := dlgEnvByID(envs, st.AddProjectEnvID.Get())
				curMode := st.AddProjectMode.Get()
				if curMode == "" {
					curMode = AddModeBrowse
				}
				isSSH := curEnv.Kind == coreprojects.EnvKindSSH

				switch curMode {
				case AddModeClone:
					renderAddProjectCloneForm(
						t, props, curEnv, isSSH, repoURLSig, parentDirSig, nameSig, sshPickerOpen,
						submittingSig, errSig, wslDriveRefusedSig, refusedPathSig, &closed, submitAdd,
					)
				case AddModeCreate:
					renderAddProjectCreateForm(
						t, props, curEnv, isSSH, nameSig, createKindSig, parentDirSig, sshPickerOpen,
						submittingSig, errSig, wslDriveRefusedSig, refusedPathSig, &closed, submitAdd,
					)
				default:
					renderAddProjectBrowseForm(
						t, props, curEnv, isSSH, pathSig, nameSig, inspectingSig, submittingSig,
						errSig, wslDriveRefusedSig, refusedPathSig, inspectedSig, &closed, runInspect, submitAdd,
					)
				}
			})
		})
	})
}

func renderAddProjectBrowseForm(
	t kit.Tokens,
	props Props,
	curEnv rpcv1.Environment,
	isSSH bool,
	pathSig, nameSig *ui.Signal[string],
	inspectingSig, submittingSig *ui.Signal[bool],
	errSig *ui.Signal[string],
	wslDriveRefusedSig *ui.Signal[bool],
	refusedPathSig *ui.Signal[string],
	inspectedSig *ui.Signal[*rpcv1.ProjectInspectResult],
	closed *atomic.Bool,
	runInspect func(envID, dirPath string),
	submitAdd func(rpcv1.ProjectAddParams),
) {
	p := t.Palette
	if isSSH {
		renderRemoteDirBrowser(t, remoteBrowserProps{
			Tokens:     t,
			EnvID:      props.State.AddProjectEnvID,
			BrowseDir:  props.Actions.BrowseDir,
			ButtonText: "Inspect folder",
			OnSelect: func(selectedPath string) {
				pathSig.Set(selectedPath)
				nameSig.Set("")
				runInspect(curEnv.ID, selectedPath)
			},
		})
	} else {
		ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
			dlgSectionLabel(t, "Directory path")
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
				placeholder := `D:\path\to\project`
				if curEnv.Kind == coreprojects.EnvKindWSL {
					placeholder = "/home/user/project"
				}
				in := ui.TextInput(pathSig).Placeholder(placeholder)
				in.Label("Project directory path")
				in.Style(append(dlgInputAttrs(t), s.Grow(1))...)
				in.OnTextKey(func(k ui.TextKey) bool {
					if k.Mods == 0 && k.Key == ui.KeyEnter {
						runInspect(curEnv.ID, pathSig.Peek())
						return true
					}
					return false
				})
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Label:   "Browse project folder",
					Tooltip: "Choose folder",
					Icon:    icons.FolderOpen,
					Variant: kit.ButtonSecondary,
					Compact: true,
					OnClick: func() {
						if props.Actions.PickFolder == nil {
							errSig.Set("Folder picker is unavailable.")
							return
						}
						errSig.Set("")
						wslDriveRefusedSig.Set(false)
						props.Actions.PickFolder(curEnv.ID, func(picked string, err error) {
							if closed.Load() {
								return
							}
							if err != nil {
								if errors.Is(err, ErrWSLWindowsDriveRefused) {
									refusedPathSig.Set(strings.TrimSpace(picked))
									wslDriveRefusedSig.Set(true)
									errSig.Set("")
									return
								}
								errSig.Set(err.Error())
								return
							}
							if strings.TrimSpace(picked) == "" {
								return
							}
							pathSig.Set(picked)
							nameSig.Set("")
							runInspect(curEnv.ID, picked)
						})
					},
				})
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    "Inspect",
					Label:   "Inspect project directory",
					Variant: kit.ButtonSecondary,
					Compact: true,
					OnClick: func() { runInspect(curEnv.ID, pathSig.Peek()) },
				})
			})
		})
	}

	ui.Dynamic(func() {
		if inspectingSig.Get() {
			ui.Text("Inspecting directory...").Style(
				kit.ApplyUIFont(t.UIFont),
				s.FontSize(kit.CompactFontSize(t.UIFont)),
				s.TextColor(kit.Color(p.TextSub)),
			)
			return
		}

		insp := inspectedSig.Get()
		if insp == nil {
			kit.DialogFooter(t, nil, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    "Cancel",
					Label:   "Cancel add project",
					Variant: kit.ButtonGhost,
					OnClick: func() { props.State.CloseAddProject() },
				})
			})
			return
		}
		dlgDivider(t)
		ui.Column().Role(ui.RoleGroup).Label("Project inspection result").Style(
			s.Width(s.Fill),
			s.Gap(10),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				if insp.IsGit {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Git repository", Tone: kit.BadgeSuccess})
				} else {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Plain folder", Tone: kit.BadgeMuted})
				}
				if insp.AlreadyAdded {
					kit.Badge(kit.BadgeProps{Tokens: t, Text: "Already added", Tone: kit.BadgeWarning})
				}
				ui.Spacer()
				if insp.IsGit && len(insp.Worktrees) > 0 {
					ui.Text(fmt.Sprintf("%d worktree(s)", len(insp.Worktrees))).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				}
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
				ui.Text(insp.ResolvedPath).Style(
					kit.ApplyUIFont(t.UIFont),
					s.FontSize(kit.CompactFontSize(t.UIFont)),
					s.TextColor(kit.Color(p.TextMain)),
					s.SingleLine(true),
				)
				if insp.IsGit && strings.TrimSpace(insp.Branch) != "" {
					ui.Text("Default branch: "+insp.Branch).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				} else if !insp.IsGit {
					ui.Text("No Git repository detected. Open directly as a folder or initialize Git.").Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				}
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(5)).Children(func() {
				dlgSectionLabel(t, "Project name")
				ui.TextInput(nameSig).Placeholder(insp.SuggestedName).Label("Project display name").Style(dlgInputAttrs(t)...)
			})

			kit.DialogFooter(t, func() {
				if !insp.IsGit {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    "Initialize Git",
						Label:   "Initialize Git repository and add project",
						Variant: kit.ButtonSecondary,
						OnClick: func() {
							if submittingSig.Peek() {
								return
							}
							submitAdd(rpcv1.ProjectAddParams{
								Mode:  coreprojects.AddModeExisting,
								EnvID: curEnv.ID,
								Path:  insp.ResolvedPath,
								Name:  strings.TrimSpace(nameSig.Peek()),
								Kind:  coreprojects.ProjectKindGit,
							})
						},
					})
				}
			}, func() {
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    "Cancel",
					Label:   "Cancel add project",
					Variant: kit.ButtonGhost,
					OnClick: func() { props.State.CloseAddProject() },
				})
				if insp.IsGit {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    "Add project",
						Label:   "Confirm add Git project",
						Variant: kit.ButtonPrimary,
						OnClick: func() {
							if submittingSig.Peek() {
								return
							}
							submitAdd(rpcv1.ProjectAddParams{
								Mode:  coreprojects.AddModeExisting,
								EnvID: curEnv.ID,
								Path:  insp.ResolvedPath,
								Name:  strings.TrimSpace(nameSig.Peek()),
								Kind:  coreprojects.ProjectKindGit,
							})
						},
					})
					return
				}
				kit.Button(kit.ButtonProps{
					Tokens:  t,
					Text:    "Open as folder",
					Label:   "Open as plain folder project",
					Variant: kit.ButtonPrimary,
					OnClick: func() {
						if submittingSig.Peek() {
							return
						}
						submitAdd(rpcv1.ProjectAddParams{
							Mode:  coreprojects.AddModeExisting,
							EnvID: curEnv.ID,
							Path:  insp.ResolvedPath,
							Name:  strings.TrimSpace(nameSig.Peek()),
							Kind:  coreprojects.ProjectKindFolder,
						})
					},
				})
			})
		})
	})
}

func renderAddProjectCloneForm(
	t kit.Tokens,
	props Props,
	curEnv rpcv1.Environment,
	isSSH bool,
	repoURLSig, parentDirSig, nameSig *ui.Signal[string],
	sshPickerOpen, submittingSig *ui.Signal[bool],
	errSig *ui.Signal[string],
	wslDriveRefusedSig *ui.Signal[bool],
	refusedPathSig *ui.Signal[string],
	closed *atomic.Bool,
	submitAdd func(rpcv1.ProjectAddParams),
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		dlgSectionLabel(t, "Git repository URL")
		ui.TextInput(repoURLSig).Placeholder("https://github.com/org/repo.git").Label("Clone Git URL").Style(
			dlgInputAttrs(t)...,
		)

		renderParentDirField(
			t, props, curEnv, isSSH, parentDirSig, sshPickerOpen, errSig, wslDriveRefusedSig, refusedPathSig, closed,
		)

		dlgSectionLabel(t, "Folder name (optional)")
		ui.TextInput(nameSig).Placeholder("Derived from URL if blank").Label("Clone folder name").Style(
			dlgInputAttrs(t)...,
		)

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(6)).Children(func() {
			dlgChip(t, "Clone repository", "Submit clone repository", dlgChipPrimary, func() {
				if submittingSig.Peek() {
					return
				}
				url := strings.TrimSpace(repoURLSig.Peek())
				parent := strings.TrimSpace(parentDirSig.Peek())
				if url == "" {
					errSig.Set("Git repository URL is required.")
					return
				}
				if parent == "" {
					errSig.Set("Target parent directory is required.")
					return
				}
				submitAdd(rpcv1.ProjectAddParams{
					Mode:      coreprojects.AddModeClone,
					EnvID:     curEnv.ID,
					RepoURL:   url,
					ParentDir: parent,
					Name:      strings.TrimSpace(nameSig.Peek()),
				})
			})
		})
	})
}

func renderAddProjectCreateForm(
	t kit.Tokens,
	props Props,
	curEnv rpcv1.Environment,
	isSSH bool,
	nameSig, createKindSig, parentDirSig *ui.Signal[string],
	sshPickerOpen, submittingSig *ui.Signal[bool],
	errSig *ui.Signal[string],
	wslDriveRefusedSig *ui.Signal[bool],
	refusedPathSig *ui.Signal[string],
	closed *atomic.Bool,
	submitAdd func(rpcv1.ProjectAddParams),
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		dlgSectionLabel(t, "Project name")
		ui.TextInput(nameSig).Placeholder("my-project").Label("New project name").Style(dlgInputAttrs(t)...)

		dlgSectionLabel(t, "Project type")
		ui.Dynamic(func() {
			curKind := createKindSig.Get()
			kit.SegmentedControl(kit.SegmentedProps{
				Tokens:   t,
				Label:    "Project type",
				Selected: curKind,
				Options: []kit.SegmentedOption{
					{ID: coreprojects.ProjectKindGit, Label: "Git repository", A11y: "Create Git repository"},
					{ID: coreprojects.ProjectKindFolder, Label: "Plain folder", A11y: "Create plain folder"},
				},
				OnSelect: func(id string) { createKindSig.Set(id) },
			})
		})

		renderParentDirField(
			t, props, curEnv, isSSH, parentDirSig, sshPickerOpen, errSig, wslDriveRefusedSig, refusedPathSig, closed,
		)

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(6)).Children(func() {
			dlgChip(t, "Create project", "Submit create project", dlgChipPrimary, func() {
				if submittingSig.Peek() {
					return
				}
				name := strings.TrimSpace(nameSig.Peek())
				parent := strings.TrimSpace(parentDirSig.Peek())
				if name == "" {
					errSig.Set("Project name is required.")
					return
				}
				if parent == "" {
					errSig.Set("Target parent directory is required.")
					return
				}
				submitAdd(rpcv1.ProjectAddParams{
					Mode:      coreprojects.AddModeCreate,
					EnvID:     curEnv.ID,
					ParentDir: parent,
					Name:      name,
					Kind:      createKindSig.Peek(),
				})
			})
		})
	})
}

func renderParentDirField(
	t kit.Tokens,
	props Props,
	curEnv rpcv1.Environment,
	isSSH bool,
	parentDirSig *ui.Signal[string],
	sshPickerOpen *ui.Signal[bool],
	errSig *ui.Signal[string],
	wslDriveRefusedSig *ui.Signal[bool],
	refusedPathSig *ui.Signal[string],
	closed *atomic.Bool,
) {
	dlgSectionLabel(t, "Target parent directory")
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
		placeholder := `D:\dev`
		if curEnv.Kind != coreprojects.EnvKindLocal {
			placeholder = "/home/user/dev"
		}
		in := ui.TextInput(parentDirSig).Placeholder(placeholder).Label("Target parent directory")
		in.Style(append(dlgInputAttrs(t), s.Grow(1))...)
		if isSSH {
			dlgChip(t, "Browse remote...", "Toggle remote parent directory browser", dlgChipNeutral, func() {
				sshPickerOpen.Set(!sshPickerOpen.Peek())
			})
		} else {
			dlgChip(t, "Browse...", "Pick target parent directory", dlgChipNeutral, func() {
				if props.Actions.PickFolder == nil {
					errSig.Set("Folder picker is unavailable.")
					return
				}
				errSig.Set("")
				wslDriveRefusedSig.Set(false)
				props.Actions.PickFolder(curEnv.ID, func(picked string, err error) {
					if closed.Load() {
						return
					}
					if err != nil {
						if errors.Is(err, ErrWSLWindowsDriveRefused) {
							refusedPathSig.Set(strings.TrimSpace(picked))
							wslDriveRefusedSig.Set(true)
							errSig.Set("")
							return
						}
						errSig.Set(err.Error())
						return
					}
					if strings.TrimSpace(picked) != "" {
						parentDirSig.Set(picked)
					}
				})
			})
		}
	})
	ui.Dynamic(func() {
		if isSSH && sshPickerOpen.Get() {
			renderRemoteDirBrowser(t, remoteBrowserProps{
				Tokens:     t,
				EnvID:      props.State.AddProjectEnvID,
				BrowseDir:  props.Actions.BrowseDir,
				ButtonText: "Use this parent folder",
				OnSelect: func(selectedPath string) {
					parentDirSig.Set(selectedPath)
					sshPickerOpen.Set(false)
				},
			})
		}
	})
}
