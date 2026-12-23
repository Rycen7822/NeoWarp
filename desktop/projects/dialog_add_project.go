package projects

import (
	"errors"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"

	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/desktop/icons"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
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
		parentGitRootSig := ui.NewSignal("").OwnedWrite()
		parentGitCheckedPathSig := ui.NewSignal("").OwnedWrite()

		var inspectGen atomic.Int64
		var parentInspectGen atomic.Int64
		var closed atomic.Bool
		lastFocusedMode := ""
		ui.OnCleanup(func() { closed.Store(true) })

		ui.Watch(parentDirSig.Get, func(next, _ string) {
			if strings.TrimSpace(next) != strings.TrimSpace(parentGitCheckedPathSig.Peek()) {
				parentGitRootSig.Set("")
				parentGitCheckedPathSig.Set("")
			}
		})

		inspectCreateParent := func(envID, dirPath string) {
			trimmed := strings.TrimSpace(dirPath)
			if trimmed == "" || props.Actions.InspectProject == nil {
				parentGitRootSig.Set("")
				parentGitCheckedPathSig.Set("")
				return
			}
			gen := parentInspectGen.Add(1)
			props.Actions.InspectProject(envID, trimmed, func(res rpcv1.ProjectInspectResult, err error) {
				if closed.Load() || parentInspectGen.Load() != gen {
					return
				}
				if strings.TrimSpace(parentDirSig.Peek()) != trimmed {
					return
				}
				parentGitCheckedPathSig.Set(trimmed)
				if err != nil || !res.IsGit {
					parentGitRootSig.Set("")
					return
				}
				repoRoot := strings.TrimSpace(res.RepoRoot)
				if repoRoot == "" {
					repoRoot = strings.TrimSpace(res.ResolvedPath)
				}
				if repoRoot == "" {
					repoRoot = trimmed
				}
				parentGitRootSig.Set(repoRoot)
			})
		}

		runInspect := func(envID, dirPath string) {
			trimmed := strings.TrimSpace(dirPath)
			if trimmed == "" {
				errSig.Set(t.T(i18n.KeyProjectsEnterOrPickADirectory))
				return
			}
			if props.Actions.InspectProject == nil {
				errSig.Set(t.T(i18n.KeyProjectsProjectInspectionIsUnavailable))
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
					if params.Mode == coreprojects.AddModeCreate && strings.TrimSpace(params.ParentDir) != "" {
						inspectCreateParent(params.EnvID, params.ParentDir)
					}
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

		title := t.T(i18n.KeyProjectsNewProject)
		if bindID := strings.TrimSpace(st.AddProjectBindID.Peek()); bindID != "" {
			if proj, ok := st.ProjectByID(bindID); ok && strings.TrimSpace(proj.DisplayName) != "" {
				title = t.Tf(i18n.KeyProjectsAddEnvironmentForS, proj.DisplayName)
			}
		}
		dlgHeader(t, icons.FolderOpen, title, "Close add project dialog", func() {
			st.CloseAddProject()
		})

		ui.Column().Style(s.Width(s.Fill), s.Shrink(1), s.Overflow(s.Scroll), s.Gap(14)).Children(func() {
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
						{ID: AddModeBrowse, Label: t.T(i18n.KeyProjectsExistingFolder), A11y: "Add project mode " + AddModeBrowse},
						{ID: AddModeClone, Label: t.T(i18n.KeyProjectsCloneUrl), A11y: "Add project mode " + AddModeClone},
						{ID: AddModeCreate, Label: t.T(i18n.KeyProjectsCreateNew), A11y: "Add project mode " + AddModeCreate},
					},
					OnSelect: func(id string) {
						st.AddProjectMode.Set(id)
						errSig.Set("")
						wslDriveRefusedSig.Set(false)
						sshPickerOpen.Set(false)
						if id == AddModeCreate {
							if curParent := strings.TrimSpace(parentDirSig.Peek()); curParent != "" {
								inspectCreateParent(st.AddProjectEnvID.Peek(), curParent)
							}
						} else {
							parentGitRootSig.Set("")
							parentGitCheckedPathSig.Set("")
						}
					},
				})
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					dlgSectionLabel(t, t.T(i18n.KeyProjectsEnvironment))
					ui.Spacer()
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyProjectsSshHosts2),
						Label:    "Open SSH hosts dialog",
						Icon:     icons.Plus,
						IconSize: kit.IconSizeMicro,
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
							Label: localizedEnvLabel(t, dlgEnvChipLabel(env)),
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
							parentGitRootSig.Set("")
							parentGitCheckedPathSig.Set("")
							errSig.Set("")
							wslDriveRefusedSig.Set(false)
							sshPickerOpen.Set(false)
							if st.AddProjectMode.Peek() == AddModeCreate {
								if curParent := strings.TrimSpace(parentDirSig.Peek()); curParent != "" {
									inspectCreateParent(id, curParent)
								}
							}
						},
					})
				})
			})

			dlgDivider(t)

			ui.Dynamic(func() {
				if wslDriveRefusedSig.Get() {
					warnFg := theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface2, theme.MinContrastText)
					ui.Column().Role(ui.RoleAlert).Style(
						dlgCardAttrs(t, s.Padding(10, 12), s.Gap(6), s.BorderColor(kit.Color(p.StatusWarning).Alpha(0.6)))...,
					).Children(func() {
						ui.Text(t.T(i18n.KeyProjectsWindowsDrivePathsSuchAs)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(warnFg)),
						)
						ui.Row().Style(s.Gap(6)).Children(func() {
							dlgChip(t, t.T(i18n.KeyProjectsSwitchToLocal), "Switch add project to Local", dlgChipPrimary, func() {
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
										if st.AddProjectMode.Peek() == AddModeCreate {
											inspectCreateParent(coreprojects.EnvLocalID, refused)
										}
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
						errSig, wslDriveRefusedSig, refusedPathSig, &closed, &lastFocusedMode,
					)
				case AddModeCreate:
					renderAddProjectCreateForm(
						t, props, curEnv, isSSH, nameSig, createKindSig, parentDirSig, sshPickerOpen,
						errSig, wslDriveRefusedSig, refusedPathSig, parentGitRootSig, &closed, &lastFocusedMode,
						func(picked string) { inspectCreateParent(curEnv.ID, picked) },
						func() {
							target := strings.TrimSpace(parentDirSig.Peek())
							if target == "" {
								return
							}
							parentGitRootSig.Set("")
							parentGitCheckedPathSig.Set("")
							lastSuggestedSig.Set("")
							errSig.Set("")
							st.AddProjectMode.Set(AddModeBrowse)
							pathSig.Set(target)
							runInspect(curEnv.ID, target)
						},
					)
				default:
					renderAddProjectBrowseForm(
						t, props, curEnv, isSSH, pathSig, nameSig, inspectingSig,
						errSig, wslDriveRefusedSig, refusedPathSig, inspectedSig, &closed, &lastFocusedMode, runInspect,
					)
				}
			})
		})

		ui.Dynamic(func() {
			envs := dlgEnvList(st.Catalog.Get())
			curEnv := dlgEnvByID(envs, st.AddProjectEnvID.Get())
			curMode := st.AddProjectMode.Get()
			if curMode == "" {
				curMode = AddModeBrowse
			}

			switch curMode {
			case AddModeClone:
				kit.DialogFooter(t, nil, func() {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyCommonCancel),
						Label:   "Cancel add project",
						Variant: kit.ButtonGhost,
						OnClick: func() { st.CloseAddProject() },
					})
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyProjectsCloneRepository),
						Label:   "Submit clone repository",
						Variant: kit.ButtonPrimary,
						OnClick: func() {
							if submittingSig.Peek() {
								return
							}
							url := strings.TrimSpace(repoURLSig.Peek())
							parent := strings.TrimSpace(parentDirSig.Peek())
							if url == "" {
								errSig.Set(t.T(i18n.KeyProjectsGitRepositoryUrlIsRequired))
								return
							}
							if parent == "" {
								errSig.Set(t.T(i18n.KeyProjectsTargetParentDirectoryIsRequired))
								return
							}
							submitAdd(rpcv1.ProjectAddParams{
								Mode:      coreprojects.AddModeClone,
								EnvID:     curEnv.ID,
								RepoURL:   url,
								ParentDir: parent,
								Name:      strings.TrimSpace(nameSig.Peek()),
							})
						},
					})
				})
			case AddModeCreate:
				parentIsGit := strings.TrimSpace(parentGitRootSig.Get()) != ""
				kit.DialogFooter(t, nil, func() {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyCommonCancel),
						Label:   "Cancel add project",
						Variant: kit.ButtonGhost,
						OnClick: func() { st.CloseAddProject() },
					})
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.T(i18n.KeyProjectsCreateProject),
						Label:    "Submit create project",
						Variant:  kit.ButtonPrimary,
						Disabled: parentIsGit,
						OnClick: func() {
							if submittingSig.Peek() || strings.TrimSpace(parentGitRootSig.Peek()) != "" {
								return
							}
							name := strings.TrimSpace(nameSig.Peek())
							parent := strings.TrimSpace(parentDirSig.Peek())
							if name == "" {
								errSig.Set(t.T(i18n.KeyProjectsProjectNameIsRequired))
								return
							}
							if parent == "" {
								errSig.Set(t.T(i18n.KeyProjectsTargetParentDirectoryIsRequired))
								return
							}
							submitAdd(rpcv1.ProjectAddParams{
								Mode:      coreprojects.AddModeCreate,
								EnvID:     curEnv.ID,
								ParentDir: parent,
								Name:      name,
								Kind:      createKindSig.Peek(),
							})
						},
					})
				})
			default:
				insp := inspectedSig.Get()
				if insp == nil || inspectingSig.Get() {
					kit.DialogFooter(t, nil, func() {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyCommonCancel),
							Label:   "Cancel add project",
							Variant: kit.ButtonGhost,
							OnClick: func() { st.CloseAddProject() },
						})
					})
					return
				}
				submitExisting := func(kind string) {
					if submittingSig.Peek() {
						return
					}
					submitAdd(rpcv1.ProjectAddParams{
						Mode:  coreprojects.AddModeExisting,
						EnvID: curEnv.ID,
						Path:  insp.ResolvedPath,
						Name:  strings.TrimSpace(nameSig.Peek()),
						Kind:  kind,
					})
				}
				kit.DialogFooter(t, func() {
					if !insp.IsGit {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyProjectsInitializeGit),
							Label:   "Initialize Git repository and add project",
							Variant: kit.ButtonSecondary,
							OnClick: func() { submitExisting(coreprojects.ProjectKindGit) },
						})
					}
				}, func() {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyCommonCancel),
						Label:   "Cancel add project",
						Variant: kit.ButtonGhost,
						OnClick: func() { st.CloseAddProject() },
					})
					if insp.IsGit {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.T(i18n.KeyProjectsAddProject),
							Label:   "Confirm add Git project",
							Variant: kit.ButtonPrimary,
							OnClick: func() { submitExisting(coreprojects.ProjectKindGit) },
						})
						return
					}
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.T(i18n.KeyProjectsOpenAsFolder),
						Label:   "Open as plain folder project",
						Variant: kit.ButtonPrimary,
						OnClick: func() { submitExisting(coreprojects.ProjectKindFolder) },
					})
				})
			}
		})
	})
}

func renderAddProjectBrowseForm(
	t kit.Tokens,
	props Props,
	curEnv rpcv1.Environment,
	isSSH bool,
	pathSig, nameSig *ui.Signal[string],
	inspectingSig *ui.Signal[bool],
	errSig *ui.Signal[string],
	wslDriveRefusedSig *ui.Signal[bool],
	refusedPathSig *ui.Signal[string],
	inspectedSig *ui.Signal[*rpcv1.ProjectInspectResult],
	closed *atomic.Bool,
	lastFocusedMode *string,
	runInspect func(envID, dirPath string),
) {
	p := t.Palette
	if isSSH {
		*lastFocusedMode = AddModeBrowse
		renderRemoteDirBrowser(t, remoteBrowserProps{
			Tokens:      t,
			EnvID:       props.State.AddProjectEnvID,
			BrowseDir:   props.Actions.BrowseDir,
			ButtonText:  t.T(i18n.KeyProjectsInspectFolder),
			ButtonLabel: "Inspect folder",
			OnSelect: func(selectedPath string) {
				pathSig.Set(selectedPath)
				nameSig.Set("")
				runInspect(curEnv.ID, selectedPath)
			},
		})
	} else {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.T(i18n.KeyCommonDirectoryPath))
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
				if *lastFocusedMode != AddModeBrowse {
					*lastFocusedMode = AddModeBrowse
					in.AutoFocus()
				}
				kit.Button(kit.ButtonProps{
					Tokens:   t,
					Label:    "Browse project folder",
					Tooltip:  t.T(i18n.KeyProjectsChooseFolder),
					Icon:     icons.FolderOpen,
					IconSize: kit.IconSizeControl,
					Variant:  kit.ButtonSecondary,
					OnClick: func() {
						if props.Actions.PickFolder == nil {
							errSig.Set(t.T(i18n.KeyProjectsFolderPickerIsUnavailable))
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
					Text:    t.T(i18n.KeyProjectsInspect),
					Label:   "Inspect project directory",
					Variant: kit.ButtonSecondary,
					OnClick: func() { runInspect(curEnv.ID, pathSig.Peek()) },
				})
			})
		})
	}

	ui.Dynamic(func() {
		if inspectingSig.Get() {
			renderLoadingFieldShell(t, t.T(i18n.KeyProjectsInspectingDirectory))
			return
		}

		insp := inspectedSig.Get()
		if insp == nil {
			return
		}
		greenFg := theme.ForegroundColorWithMinimumContrast(p.StatusGreen, p.Surface2, theme.MinContrastText)
		ui.Column().Role(ui.RoleGroup).Label("Project inspection result").Style(
			s.Width(s.Fill),
			s.Gap(14),
		).Children(func() {
			ui.Column().Style(
				dlgCardAttrs(t, s.Padding(10, 12), s.Gap(6))...,
			).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					dotColor := kit.Color(p.TextSub)
					statusLabel := t.T(i18n.KeyProjectsPlainFolder)
					statusFg := kit.Color(p.TextMain)
					if insp.IsGit {
						dotColor = kit.Color(greenFg)
						statusLabel = t.T(i18n.KeyProjectsGitRepository)
						statusFg = kit.Color(greenFg)
					}
					ui.Box().Style(
						s.Size(6),
						s.Radius(kit.RadiusXS),
						s.Background(dotColor),
						s.NoShrink(true),
					)
					ui.Text(statusLabel).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.FontWeight(s.Medium),
						s.TextColor(statusFg),
						s.NoWrap(true),
					)
					if insp.IsGit && strings.TrimSpace(insp.Branch) != "" {
						branchInfo := t.T(i18n.KeyProjectsDefaultBranch) + insp.Branch
						ui.Text("\u00b7").Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(p.TextHint)),
							s.NoShrink(true),
						)
						ui.Text(branchInfo).Style(
							kit.MonoMicroAttrs(t, branchInfo),
							s.TextColor(kit.Color(p.TextSub)),
							s.SingleLine(true),
						)
					}
					if insp.AlreadyAdded {
						kit.Badge(kit.BadgeProps{Tokens: t, Text: t.T(i18n.KeyProjectsAlreadyAdded), Tone: kit.BadgeWarning})
					}
					ui.Spacer()
					if insp.IsGit && len(insp.Worktrees) > 0 {
						wtLabel := t.T(i18n.KeyProjectsN1Worktree)
						if len(insp.Worktrees) != 1 {
							wtLabel = t.Tf(i18n.KeyProjectsDWorktrees, len(insp.Worktrees))
						}
						ui.Text(wtLabel).Style(
							kit.MonoMicroAttrs(t, wtLabel),
							s.TextColor(kit.Color(p.TextSub)),
							s.NoWrap(true),
						)
					}
				})

				if !strings.EqualFold(strings.TrimSpace(insp.ResolvedPath), strings.TrimSpace(pathSig.Peek())) {
					ui.Text(insp.ResolvedPath).Style(
						kit.MonoMicroAttrs(t, insp.ResolvedPath),
						s.TextColor(kit.Color(p.TextMain)),
						s.SingleLine(true),
					)
				}
				if !insp.IsGit {
					ui.Text(t.T(i18n.KeyProjectsNoGitRepositoryDetectedOpen)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				}
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				dlgSectionLabel(t, t.T(i18n.KeyProjectsProjectName))
				ui.TextInput(nameSig).Placeholder(insp.SuggestedName).Label("Project display name").Style(dlgInputAttrs(t)...)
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
	sshPickerOpen *ui.Signal[bool],
	errSig *ui.Signal[string],
	wslDriveRefusedSig *ui.Signal[bool],
	refusedPathSig *ui.Signal[string],
	closed *atomic.Bool,
	lastFocusedMode *string,
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.T(i18n.KeyProjectsGitRepositoryUrl))
			urlIn := ui.TextInput(repoURLSig).Placeholder("https://github.com/org/repo.git")
			urlIn.Label("Clone Git URL").Style(dlgInputAttrs(t)...)
			if *lastFocusedMode != AddModeClone {
				*lastFocusedMode = AddModeClone
				urlIn.AutoFocus()
			}
		})

		renderParentDirField(
			t, props, curEnv, isSSH, parentDirSig, sshPickerOpen, errSig, wslDriveRefusedSig, refusedPathSig, closed, nil,
		)

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.T(i18n.KeyProjectsFolderNameOptional))
			ui.TextInput(nameSig).Placeholder(t.T(i18n.KeyProjectsDerivedFromUrlIfBlank)).Label("Clone folder name").Style(
				dlgInputAttrs(t)...,
			)
		})

		ui.Dynamic(func() {
			parent := strings.TrimSpace(parentDirSig.Get())
			child := strings.TrimSpace(nameSig.Get())
			if child == "" {
				child = previewCloneDirName(repoURLSig.Get())
			}
			preview := previewChildDirPath(curEnv.Kind, parent, child)
			if preview == "" {
				return
			}
			renderTargetPathPreview(t, t.Tf(i18n.KeyProjectsClonePathPreview, preview))
		})
	})
}

func renderAddProjectCreateForm(
	t kit.Tokens,
	props Props,
	curEnv rpcv1.Environment,
	isSSH bool,
	nameSig, createKindSig, parentDirSig *ui.Signal[string],
	sshPickerOpen *ui.Signal[bool],
	errSig *ui.Signal[string],
	wslDriveRefusedSig *ui.Signal[bool],
	refusedPathSig *ui.Signal[string],
	parentGitRootSig *ui.Signal[string],
	closed *atomic.Bool,
	lastFocusedMode *string,
	onParentChosen func(string),
	onImportParentInstead func(),
) {
	p := t.Palette
	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Text(t.T(i18n.KeyProjectsCreateSubfolderHint)).Style(
			kit.ApplyUIFont(t.UIFont),
			s.FontSize(kit.CompactFontSize(t.UIFont)),
			s.TextColor(kit.Color(p.TextSub)),
		)

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.T(i18n.KeyProjectsNewSubfolderName))
			nameIn := ui.TextInput(nameSig).Placeholder("my-project")
			nameIn.Label("New project name").Style(dlgInputAttrs(t)...)
			if *lastFocusedMode != AddModeCreate {
				*lastFocusedMode = AddModeCreate
				nameIn.AutoFocus()
			}
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.T(i18n.KeyProjectsProjectType))
			ui.Dynamic(func() {
				curKind := createKindSig.Get()
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "Project type",
					Selected: curKind,
					Options: []kit.SegmentedOption{
						{ID: coreprojects.ProjectKindGit, Label: t.T(i18n.KeyProjectsGitRepository), A11y: "Create Git repository"},
						{ID: coreprojects.ProjectKindFolder, Label: t.T(i18n.KeyProjectsPlainFolder), A11y: "Create plain folder"},
					},
					OnSelect: func(id string) { createKindSig.Set(id) },
				})
			})
		})

		renderParentDirField(
			t, props, curEnv, isSSH, parentDirSig, sshPickerOpen, errSig, wslDriveRefusedSig, refusedPathSig, closed, onParentChosen,
		)

		ui.Dynamic(func() {
			repoRoot := strings.TrimSpace(parentGitRootSig.Get())
			if repoRoot != "" {
				warnFg := theme.ForegroundColorWithMinimumContrast(p.StatusWarning, p.Surface2, theme.MinContrastText)
				ui.Column().Role(ui.RoleAlert).Label("Parent directory is already a Git repository").Style(
					dlgCardAttrs(t, s.Padding(10, 12), s.Gap(8), s.BorderColor(kit.Color(p.StatusWarning).Alpha(0.6)))...,
				).Children(func() {
					ui.Text(t.Tf(i18n.KeyProjectsParentIsGitWarning, repoRoot)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(warnFg)),
					)
					ui.Row().Style(s.Gap(6)).Children(func() {
						dlgChip(t, t.T(i18n.KeyProjectsImportParentInstead), "Import parent directory instead", dlgChipPrimary, func() {
							if onImportParentInstead != nil {
								onImportParentInstead()
							}
						})
					})
				})
				return
			}
			preview := previewChildDirPath(curEnv.Kind, parentDirSig.Get(), nameSig.Get())
			if preview == "" {
				return
			}
			msg := t.Tf(i18n.KeyProjectsCreatePathPreview, preview)
			if createKindSig.Get() == coreprojects.ProjectKindGit {
				msg = t.Tf(i18n.KeyProjectsCreateGitPathPreview, preview)
			}
			renderTargetPathPreview(t, msg)
		})
	})
}

func renderTargetPathPreview(t kit.Tokens, text string) {
	p := t.Palette
	ui.Column().Role(ui.RoleStatus).Label("Target directory preview").Style(
		dlgCardAttrs(t, s.Padding(8, 10), s.Gap(2))...,
	).Children(func() {
		ui.Text(text).Style(
			kit.MonoMicroAttrs(t, text),
			s.TextColor(kit.Color(p.TextSub)),
		)
	})
}

func previewChildDirPath(envKind, parentDir, childName string) string {
	parent := strings.TrimSpace(parentDir)
	child := strings.TrimSpace(childName)
	if parent == "" || child == "" {
		return ""
	}
	if envKind == coreprojects.EnvKindLocal {
		return filepath.Join(parent, child)
	}
	return path.Join(parent, child)
}

func previewCloneDirName(repoURL string) string {
	u := strings.TrimRight(strings.TrimSpace(repoURL), `/\`)
	if u == "" {
		return ""
	}
	if idx := strings.LastIndexAny(u, `/\:`); idx >= 0 && idx+1 < len(u) {
		u = u[idx+1:]
	}
	return strings.TrimSpace(strings.TrimSuffix(u, ".git"))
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
	onParentChosen func(string),
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		dlgSectionLabel(t, t.T(i18n.KeyProjectsTargetParentDirectory))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			placeholder := `D:\dev`
			if curEnv.Kind != coreprojects.EnvKindLocal {
				placeholder = "/home/user/dev"
			}
			in := ui.TextInput(parentDirSig).Placeholder(placeholder)
			in.Label("Target parent directory")
			in.Style(append(dlgInputAttrs(t), s.Grow(1))...)
			if onParentChosen != nil {
				in.OnTextKey(func(k ui.TextKey) bool {
					if k.Mods == 0 && k.Key == ui.KeyEnter {
						onParentChosen(parentDirSig.Peek())
						return true
					}
					return false
				})
			}
			if isSSH {
				dlgChip(t, t.T(i18n.KeyProjectsBrowseRemote), "Toggle remote parent directory browser", dlgChipNeutral, func() {
					sshPickerOpen.Set(!sshPickerOpen.Peek())
				})
			} else {
				dlgChip(t, t.T(i18n.KeyProjectsBrowse), "Pick target parent directory", dlgChipNeutral, func() {
					if props.Actions.PickFolder == nil {
						errSig.Set(t.T(i18n.KeyProjectsFolderPickerIsUnavailable))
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
							if onParentChosen != nil {
								onParentChosen(picked)
							}
						}
					})
				})
			}
		})
		ui.Dynamic(func() {
			if isSSH && sshPickerOpen.Get() {
				renderRemoteDirBrowser(t, remoteBrowserProps{
					Tokens:      t,
					EnvID:       props.State.AddProjectEnvID,
					BrowseDir:   props.Actions.BrowseDir,
					ButtonText:  t.T(i18n.KeyProjectsUseThisParentFolder),
					ButtonLabel: "Use this parent folder",
					OnSelect: func(selectedPath string) {
						parentDirSig.Set(selectedPath)
						sshPickerOpen.Set(false)
						if onParentChosen != nil {
							onParentChosen(selectedPath)
						}
					},
				})
			}
		})
	})
}
