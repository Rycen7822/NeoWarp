package projects

import (
	"errors"
	"strings"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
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
		lastFocusedMode := ""
		ui.OnCleanup(func() { closed.Store(true) })

		runInspect := func(envID, dirPath string) {
			trimmed := strings.TrimSpace(dirPath)
			if trimmed == "" {
				errSig.Set(t.L("Enter or pick a directory path first.", "请先输入或选择目录路径。"))
				return
			}
			if props.Actions.InspectProject == nil {
				errSig.Set(t.L("Project inspection is unavailable.", "项目目录检查暂不可用。"))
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

		title := t.L("Add Project", "添加项目")
		if bindID := strings.TrimSpace(st.AddProjectBindID.Peek()); bindID != "" {
			if proj, ok := st.ProjectByID(bindID); ok && strings.TrimSpace(proj.DisplayName) != "" {
				title = t.Lf("Add Environment for %s", "为 %s 添加环境", proj.DisplayName)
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
						{ID: AddModeBrowse, Label: t.L("Existing folder", "已有文件夹"), A11y: "Add project mode " + AddModeBrowse},
						{ID: AddModeClone, Label: t.L("Clone URL", "克隆地址"), A11y: "Add project mode " + AddModeClone},
						{ID: AddModeCreate, Label: t.L("Create new", "新建项目"), A11y: "Add project mode " + AddModeCreate},
					},
					OnSelect: func(id string) {
						st.AddProjectMode.Set(id)
						errSig.Set("")
						wslDriveRefusedSig.Set(false)
						sshPickerOpen.Set(false)
					},
				})
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
					dlgSectionLabel(t, t.L("Environment", "运行环境"))
					ui.Spacer()
					kit.Button(kit.ButtonProps{
						Tokens:   t,
						Text:     t.L("SSH hosts", "SSH 主机"),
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
							errSig.Set("")
							wslDriveRefusedSig.Set(false)
							sshPickerOpen.Set(false)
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
						ui.Text(t.L(
							"Windows drive paths (such as C:\\...) cannot be used in a WSL environment.",
							"Windows 盘符路径（例如 C:\\...）不能用于 WSL 环境。",
						)).Style(
							kit.ApplyUIFont(t.UIFont),
							s.FontSize(kit.CompactFontSize(t.UIFont)),
							s.TextColor(kit.Color(warnFg)),
						)
						ui.Row().Style(s.Gap(6)).Children(func() {
							dlgChip(t, t.L("Switch to Local", "切换到本地环境"), "Switch add project to Local", dlgChipPrimary, func() {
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
						errSig, wslDriveRefusedSig, refusedPathSig, &closed, &lastFocusedMode,
					)
				case AddModeCreate:
					renderAddProjectCreateForm(
						t, props, curEnv, isSSH, nameSig, createKindSig, parentDirSig, sshPickerOpen,
						errSig, wslDriveRefusedSig, refusedPathSig, &closed, &lastFocusedMode,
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
						Text:    t.L("Cancel", "取消"),
						Label:   "Cancel add project",
						Variant: kit.ButtonGhost,
						OnClick: func() { st.CloseAddProject() },
					})
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.L("Clone repository", "克隆仓库"),
						Label:   "Submit clone repository",
						Variant: kit.ButtonPrimary,
						OnClick: func() {
							if submittingSig.Peek() {
								return
							}
							url := strings.TrimSpace(repoURLSig.Peek())
							parent := strings.TrimSpace(parentDirSig.Peek())
							if url == "" {
								errSig.Set(t.L("Git repository URL is required.", "请输入 Git 仓库地址。"))
								return
							}
							if parent == "" {
								errSig.Set(t.L("Target parent directory is required.", "请输入目标父目录。"))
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
				kit.DialogFooter(t, nil, func() {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.L("Cancel", "取消"),
						Label:   "Cancel add project",
						Variant: kit.ButtonGhost,
						OnClick: func() { st.CloseAddProject() },
					})
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.L("Create project", "创建项目"),
						Label:   "Submit create project",
						Variant: kit.ButtonPrimary,
						OnClick: func() {
							if submittingSig.Peek() {
								return
							}
							name := strings.TrimSpace(nameSig.Peek())
							parent := strings.TrimSpace(parentDirSig.Peek())
							if name == "" {
								errSig.Set(t.L("Project name is required.", "请输入项目名称。"))
								return
							}
							if parent == "" {
								errSig.Set(t.L("Target parent directory is required.", "请输入目标父目录。"))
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
							Text:    t.L("Cancel", "取消"),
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
							Text:    t.L("Initialize Git", "初始化 Git"),
							Label:   "Initialize Git repository and add project",
							Variant: kit.ButtonSecondary,
							OnClick: func() { submitExisting(coreprojects.ProjectKindGit) },
						})
					}
				}, func() {
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.L("Cancel", "取消"),
						Label:   "Cancel add project",
						Variant: kit.ButtonGhost,
						OnClick: func() { st.CloseAddProject() },
					})
					if insp.IsGit {
						kit.Button(kit.ButtonProps{
							Tokens:  t,
							Text:    t.L("Add project", "添加项目"),
							Label:   "Confirm add Git project",
							Variant: kit.ButtonPrimary,
							OnClick: func() { submitExisting(coreprojects.ProjectKindGit) },
						})
						return
					}
					kit.Button(kit.ButtonProps{
						Tokens:  t,
						Text:    t.L("Open as folder", "作为普通文件夹打开"),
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
			ButtonText:  t.L("Inspect folder", "检查文件夹"),
			ButtonLabel: "Inspect folder",
			OnSelect: func(selectedPath string) {
				pathSig.Set(selectedPath)
				nameSig.Set("")
				runInspect(curEnv.ID, selectedPath)
			},
		})
	} else {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.L("Directory path", "目录路径"))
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
					Tooltip:  t.L("Choose folder", "选择文件夹"),
					Icon:     icons.FolderOpen,
					IconSize: kit.IconSizeControl,
					Variant:  kit.ButtonSecondary,
					OnClick: func() {
						if props.Actions.PickFolder == nil {
							errSig.Set(t.L("Folder picker is unavailable.", "文件夹选择器暂不可用。"))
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
					Text:    t.L("Inspect", "检查"),
					Label:   "Inspect project directory",
					Variant: kit.ButtonSecondary,
					OnClick: func() { runInspect(curEnv.ID, pathSig.Peek()) },
				})
			})
		})
	}

	ui.Dynamic(func() {
		if inspectingSig.Get() {
			renderLoadingFieldShell(t, t.L("Inspecting directory...", "正在检查目录..."))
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
					statusLabel := t.L("Plain folder", "普通文件夹")
					statusFg := kit.Color(p.TextMain)
					if insp.IsGit {
						dotColor = kit.Color(greenFg)
						statusLabel = t.L("Git repository", "Git 仓库")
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
						branchInfo := t.L("Default branch: ", "默认分支：") + insp.Branch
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
						kit.Badge(kit.BadgeProps{Tokens: t, Text: t.L("Already added", "已添加"), Tone: kit.BadgeWarning})
					}
					ui.Spacer()
					if insp.IsGit && len(insp.Worktrees) > 0 {
						wtLabel := t.L("1 worktree", "1 个工作树")
						if len(insp.Worktrees) != 1 {
							wtLabel = t.Lf("%d worktrees", "%d 个工作树", len(insp.Worktrees))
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
					ui.Text(t.L(
						"No Git repository detected. Open directly as a folder or initialize Git.",
						"未检测到 Git 仓库。可直接作为文件夹打开，或初始化 Git。",
					)).Style(
						kit.ApplyUIFont(t.UIFont),
						s.FontSize(kit.CompactFontSize(t.UIFont)),
						s.TextColor(kit.Color(p.TextSub)),
					)
				}
			})

			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				dlgSectionLabel(t, t.L("Project name", "项目名称"))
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
			dlgSectionLabel(t, t.L("Git repository URL", "Git 仓库地址"))
			urlIn := ui.TextInput(repoURLSig).Placeholder("https://github.com/org/repo.git")
			urlIn.Label("Clone Git URL").Style(dlgInputAttrs(t)...)
			if *lastFocusedMode != AddModeClone {
				*lastFocusedMode = AddModeClone
				urlIn.AutoFocus()
			}
		})

		renderParentDirField(
			t, props, curEnv, isSSH, parentDirSig, sshPickerOpen, errSig, wslDriveRefusedSig, refusedPathSig, closed,
		)

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.L("Folder name (optional)", "文件夹名称（可选）"))
			ui.TextInput(nameSig).Placeholder(t.L("Derived from URL if blank", "留空则从地址推导")).Label("Clone folder name").Style(
				dlgInputAttrs(t)...,
			)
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
	closed *atomic.Bool,
	lastFocusedMode *string,
) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.L("Project name", "项目名称"))
			nameIn := ui.TextInput(nameSig).Placeholder("my-project")
			nameIn.Label("New project name").Style(dlgInputAttrs(t)...)
			if *lastFocusedMode != AddModeCreate {
				*lastFocusedMode = AddModeCreate
				nameIn.AutoFocus()
			}
		})

		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			dlgSectionLabel(t, t.L("Project type", "项目类型"))
			ui.Dynamic(func() {
				curKind := createKindSig.Get()
				kit.SegmentedControl(kit.SegmentedProps{
					Tokens:   t,
					Label:    "Project type",
					Selected: curKind,
					Options: []kit.SegmentedOption{
						{ID: coreprojects.ProjectKindGit, Label: t.L("Git repository", "Git 仓库"), A11y: "Create Git repository"},
						{ID: coreprojects.ProjectKindFolder, Label: t.L("Plain folder", "普通文件夹"), A11y: "Create plain folder"},
					},
					OnSelect: func(id string) { createKindSig.Set(id) },
				})
			})
		})

		renderParentDirField(
			t, props, curEnv, isSSH, parentDirSig, sshPickerOpen, errSig, wslDriveRefusedSig, refusedPathSig, closed,
		)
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
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		dlgSectionLabel(t, t.L("Target parent directory", "目标父目录"))
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
			placeholder := `D:\dev`
			if curEnv.Kind != coreprojects.EnvKindLocal {
				placeholder = "/home/user/dev"
			}
			in := ui.TextInput(parentDirSig).Placeholder(placeholder).Label("Target parent directory")
			in.Style(append(dlgInputAttrs(t), s.Grow(1))...)
			if isSSH {
				dlgChip(t, t.L("Browse remote...", "浏览远程..."), "Toggle remote parent directory browser", dlgChipNeutral, func() {
					sshPickerOpen.Set(!sshPickerOpen.Peek())
				})
			} else {
				dlgChip(t, t.L("Browse...", "浏览..."), "Pick target parent directory", dlgChipNeutral, func() {
					if props.Actions.PickFolder == nil {
						errSig.Set(t.L("Folder picker is unavailable.", "文件夹选择器暂不可用。"))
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
					Tokens:      t,
					EnvID:       props.State.AddProjectEnvID,
					BrowseDir:   props.Actions.BrowseDir,
					ButtonText:  t.L("Use this parent folder", "使用此父目录"),
					ButtonLabel: "Use this parent folder",
					OnSelect: func(selectedPath string) {
						parentDirSig.Set(selectedPath)
						sshPickerOpen.Set(false)
					},
				})
			}
		})
	})
}
