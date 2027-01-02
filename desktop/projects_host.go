package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	wscontract "github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/files"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/projects"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/egoist/mygo"
)

const (
	persistedProjectsMarker    = "projects.present"
	projectsCatalogMaxAttempts = 3
	projectsCatalogRetryBase   = 150 * time.Millisecond
)

func isTransientDaemonRPCError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ipc.ErrClientClosed) {
		return true
	}
	var rpcErr *rpcv1.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodePluginDraining
}

func waitProjectsCatalogRetry(ctx context.Context, client *ipc.Client, delay time.Duration) bool {
	if client != nil && !client.Closed() {
		timer := time.NewTimer(delay)
		select {
		case <-client.Done():
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return false
		}
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

type tabWorkspaceBinding struct {
	ProjectID    string
	WorkspaceID  string
	EnvID        string
	WorkspaceDir string
}

func (sh *Shell) ProjectsState() *projects.State {
	if sh.wb == nil {
		return nil
	}
	return sh.wb.projectsState
}

func (sh *Shell) OpenNewWorkspaceDialog(projectID, envID string) {
	if sh.wb == nil || sh.wb.projectsState == nil {
		return
	}
	sh.settingsState.Active.Set(false)
	sh.OpenLeftPane(LeftWorkspace)
	if sh.wb.projectsState.DefaultAgent != nil {
		sh.wb.projectsState.DefaultAgent.Set(sh.Settings().EffectiveChatDefaultAgent())
	}
	sh.wb.projectsState.OpenNewWorkspace(projectID, envID)
	sh.RefreshProjectsCatalog(sh.wb.projectsState.ShowHidden.Peek())
}

func (sh *Shell) OpenAddProjectDialog(envID, mode, bindProjectID string) {
	if sh.wb == nil || sh.wb.projectsState == nil {
		return
	}
	sh.settingsState.Active.Set(false)
	sh.OpenLeftPane(LeftWorkspace)
	sh.wb.projectsState.OpenAddProject(envID, mode, bindProjectID)
	sh.RefreshProjectsCatalog(sh.wb.projectsState.ShowHidden.Peek())
}

func (sh *Shell) RefreshProjectsCatalog(includeHidden bool) {
	sh.refreshProjectsCatalog(includeHidden, true)
}

func (sh *Shell) refreshProjectsCatalog(includeHidden, activate bool) {
	if sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil || sh.wb.projectsState == nil {
		return
	}
	seq := sh.wb.projectsCatalogSeq.Add(1)
	needEnvList := !sh.wb.projectsLoaded.Load() ||
		sh.wb.projectsState.AddProjectOpen.Peek() ||
		sh.wb.projectsState.SSHHostDialogOpen.Peek() ||
		sh.wb.projectsState.NewWorkspaceOpen.Peek()
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 15*time.Second)
		defer cancel()
		maxAttempts := 1
		if activate {
			maxAttempts = projectsCatalogMaxAttempts
		}
		var (
			snap    rpcv1.CatalogSnapshot
			envRes  rpcv1.EnvListResult
			dialErr error
			catErr  error
		)
		for attempt := range maxAttempts {
			if sh.wb.projectsCatalogSeq.Load() != seq {
				return
			}
			var client *ipc.Client
			if activate {
				client, dialErr = sh.ensureProjectsDaemon(ctx)
			} else {
				client = sh.wb.ade.DaemonClient()
				if client == nil {
					return
				}
				dialErr = nil
			}
			if dialErr != nil {
				catErr = nil
				break
			}
			snap = rpcv1.CatalogSnapshot{}
			envRes = rpcv1.EnvListResult{}
			catErr = nil
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				catErr = client.Call(ctx, rpcv1.MethodProjectCatalog, rpcv1.ProjectCatalogParams{
					IncludeHidden: includeHidden,
				}, &snap)
			}()
			if needEnvList {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_ = client.Call(ctx, rpcv1.MethodEnvList, nil, &envRes)
				}()
			}
			wg.Wait()
			if sh.wb.projectsCatalogSeq.Load() != seq {
				return
			}
			if catErr == nil {
				break
			}
			if activate && attempt+1 < maxAttempts && isTransientDaemonRPCError(catErr) && ctx.Err() == nil {
				if !waitProjectsCatalogRetry(ctx, client, projectsCatalogRetryBase*time.Duration(attempt+1)) {
					return
				}
				continue
			}
			break
		}
		var failErr error
		var errPrefix string
		if dialErr != nil {
			failErr = dialErr
			errPrefix = sh.T(i18n.KeyShellProjectsDaemonUnavailable)
		} else if catErr != nil {
			if !activate {
				return
			}
			failErr = catErr
		}
		if failErr != nil {
			if sh.wb.projectsCatalogSeq.Load() != seq {
				return
			}
			if isTransientDaemonRPCError(failErr) {
				sh.wb.ade.TriggerReconnectWake()
			}
			msg := errPrefix + failErr.Error()
			sh.postSurfaceUI(func() {
				if sh.wb != nil && sh.wb.projectsState != nil && sh.wb.projectsCatalogSeq.Load() == seq {
					sh.wb.projectsState.Error.Set(msg)
				}
			})
			return
		}
		hasProjects := len(snap.Projects) > 0 || len(snap.Workspaces) > 0
		if !activate && hasProjects {
			sh.wb.ade.ActivateProjects()
		}
		sh.syncPersistedProjectsMarker(hasProjects)
		sh.wb.projectsLoaded.Store(true)
		sh.postSurfaceUI(func() {
			if sh.wb == nil || sh.wb.projectsState == nil || sh.wb.projectsCatalogSeq.Load() != seq {
				return
			}
			sh.wb.projectsLoaded.Store(true)
			sh.wb.projectsState.Error.Set("")
			sh.syncOpenChatsToSidebar()
			sh.wb.projectsState.SetCatalog(snap)
			if sh.syncOpenChatTitlesFromCatalog(snap) {
				sh.syncOpenChatsToSidebar()
			}
			if needEnvList && (len(envRes.SSHConfigCandidates) > 0 || envRes.Environments != nil) {
				sh.wb.projectsState.SetSSHCandidates(envRes.SSHConfigCandidates)
			}
			sh.bumpTabs()
		})
	}()
}

func (sh *Shell) OpenChatTabForWorkspace(
	proj rpcv1.Project,
	ws rpcv1.Workspace,
	env rpcv1.Environment,
	agent, modelID, effort, permMode string,
) string {
	if sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	sessID := newDesktopChatSessionID("chat")
	title := workspaceChatTitle(proj, ws, agent)
	return sh.openBoundChatTab(sessID, title, proj, ws, env, agent, modelID, effort, permMode, false)
}

func (sh *Shell) OpenTerminalTabForWorkspace(
	proj rpcv1.Project,
	ws rpcv1.Workspace,
	env rpcv1.Environment,
	cliCmd string,
) (string, error) {
	if sh.workspace == nil {
		return "", fmt.Errorf("desktop: workspace unavailable")
	}
	spec, err := sh.buildWorkspaceTerminalSpec(ws, env)
	if err != nil {
		return "", err
	}
	sh.settingsState.Active.Set(false)
	sh.clearFactoryTabActive()
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	tab, err := sh.workspace.OpenTab(context.Background(), spec)
	if err != nil {
		return "", err
	}
	binding := tabWorkspaceBinding{
		ProjectID:    proj.ID,
		WorkspaceID:  ws.ID,
		EnvID:        firstNonEmptyString(ws.EnvID, env.ID, coreprojects.EnvLocalID),
		WorkspaceDir: ws.Path,
	}
	sh.setTerminalTabBinding(tab.ID, binding)
	sh.insertTabInOrder(tab.ID, proj.ID)
	sh.syncActiveContextFromCurrentTab(false)
	sh.bumpTabs()
	if cleanCmd := strings.TrimSpace(cliCmd); cleanCmd != "" && tab.ActivePaneID != "" {
		sh.workspace.SubmitCommand(tab.ActivePaneID, cleanCmd)
	}
	sh.postUI(sh.focusActiveTerminal)
	return tab.ID, nil
}

func (sh *Shell) openBoundChatTab(
	sessID, title string,
	proj rpcv1.Project,
	ws rpcv1.Workspace,
	env rpcv1.Environment,
	agent, modelID, effort, permMode string,
	hydrateHistory bool,
) string {
	return sh.openBoundChatTabWithOptions(sessID, title, proj, ws, env, chatOpenOptions{
		AgentID:  agent,
		ModelID:  modelID,
		Effort:   effort,
		PermMode: permMode,
	}, hydrateHistory)
}

func (sh *Shell) openBoundChatTabWithOptions(
	sessID, title string,
	proj rpcv1.Project,
	ws rpcv1.Workspace,
	env rpcv1.Environment,
	opts chatOpenOptions,
	hydrateHistory bool,
) string {
	if sh.wb == nil || sh.wb.ade == nil {
		return ""
	}
	tabID := chatTabPrefix + sessID
	envID := firstNonEmptyString(ws.EnvID, env.ID, coreprojects.EnvLocalID)
	binding := tabWorkspaceBinding{
		ProjectID:    proj.ID,
		WorkspaceID:  ws.ID,
		EnvID:        envID,
		WorkspaceDir: ws.Path,
	}
	sh.setChatSessionBinding(sessID, binding)

	entries := sh.chatTabs.Peek()
	if _, _, exists := findChatTab(entries, tabID); exists {
		sh.ActivateChatTab(tabID)
		return tabID
	}

	opts.Binding = &binding
	sess := sh.openConfiguredChatSessionWithOptions(sessID, title, opts)
	if sess == nil {
		return ""
	}

	next := append([]chatTabEntry(nil), entries...)
	next = append(next, chatTabEntry{
		ID:           tabID,
		SessionID:    sessID,
		Title:        title,
		ProjectID:    proj.ID,
		WorkspaceID:  ws.ID,
		EnvID:        envID,
		WorkspaceDir: ws.Path,
	})
	sh.chatTabs.Set(next)
	sh.syncOpenChatsToSidebar()
	sh.insertTabInOrder(tabID, proj.ID)
	sh.ActivateChatTab(tabID)

	if hydrateHistory {
		tailMsgs := opts.InitialTailMessages
		go func() {
			ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 8*time.Second)
			defer cancel()
			client, err := sh.ensureProjectsDaemon(ctx)
			if err != nil {
				return
			}
			_ = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sessID}, nil)
			sh.hydrateChatHistoryWithTailAsync(sess, tailMsgs)
		}()
	}
	return tabID
}

func (sh *Shell) ensureProjectsDaemon(ctx context.Context) (*ipc.Client, error) {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil, fmt.Errorf("desktop: ade host unavailable")
	}
	sh.wb.ade.ActivateProjects()
	return sh.wb.ade.EnsureDaemonRunning(ctx, nil)
}

func (sh *Shell) maybeLoadProjectsCatalogAsync(force bool) {
	if sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil || sh.wb.projectsState == nil {
		return
	}
	if !force {
		if sh.wb.projectsLoaded.Load() {
			return
		}
		if sh.wb.ade.DaemonConnected() {
			sh.refreshProjectsCatalog(sh.wb.projectsState.ShowHidden.Peek(), false)
			return
		}
		if !sh.hasPersistedProjectsDataOnDisk() {
			return
		}
		if sh.wb.ade.BotsEnabled() {
			return
		}
	}
	sh.refreshProjectsCatalog(sh.wb.projectsState.ShowHidden.Peek(), true)
}

func (sh *Shell) hasPersistedProjectsDataOnDisk() bool {
	dir := strings.TrimSpace(sh.cfg.DataDir)
	if dir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, persistedProjectsMarker))
	return err == nil && !info.IsDir()
}

func (sh *Shell) syncPersistedProjectsMarker(hasProjects bool) {
	dir := strings.TrimSpace(sh.cfg.DataDir)
	if dir == "" {
		return
	}
	markerPath := filepath.Join(dir, persistedProjectsMarker)
	if hasProjects {
		_ = os.WriteFile(markerPath, []byte("1\n"), 0o600)
		return
	}
	_ = os.Remove(markerPath)
}

func (sh *Shell) refreshProjectsCatalogCurrent() {
	if sh.closed.Load() || sh.wb == nil || sh.wb.projectsState == nil {
		return
	}
	sh.RefreshProjectsCatalog(sh.wb.projectsState.ShowHidden.Peek())
}

func (sh *Shell) scheduleProjectsCatalogRefresh() {
	if sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil || !sh.wb.ade.DaemonConnected() {
		return
	}
	if !sh.wb.projectsRefreshPending.CompareAndSwap(false, true) {
		return
	}
	go func() {
		timer := time.NewTimer(150 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-sh.lifecycleCtx().Done():
			sh.wb.projectsRefreshPending.Store(false)
			return
		}
		sh.wb.projectsRefreshPending.Store(false)
		sh.postUI(sh.refreshProjectsCatalogCurrent)
	}()
}

func (sh *Shell) lifecycleCtx() context.Context {
	if sh.lifeCtx != nil {
		return sh.lifeCtx
	}
	return context.Background()
}

func callProjectsRPC[Res any](
	sh *Shell,
	timeout time.Duration,
	method string,
	params any,
	onOK func(Res),
	cb func(Res, error),
) {
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), timeout)
		defer cancel()
		client, err := sh.ensureProjectsDaemon(ctx)
		if err != nil || client == nil {
			sh.postUI(func() {
				if cb != nil {
					var zero Res
					cb(zero, errors.New(sh.T(i18n.KeyShellNeowarpdUnavailable)))
				}
			})
			return
		}
		var res Res
		err = client.Call(ctx, method, params, &res)
		sh.postUI(func() {
			if err == nil && onOK != nil {
				onOK(res)
			}
			if cb != nil {
				cb(res, err)
			}
		})
	}()
}

func callProjectsVoidRPC(
	sh *Shell,
	timeout time.Duration,
	method string,
	params any,
	onOK func(),
	cb func(error),
) {
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), timeout)
		defer cancel()
		client, err := sh.ensureProjectsDaemon(ctx)
		if err != nil || client == nil {
			sh.postUI(func() {
				if cb != nil {
					cb(errors.New(sh.T(i18n.KeyShellNeowarpdUnavailable)))
				}
			})
			return
		}
		err = client.Call(ctx, method, params, nil)
		sh.postUI(func() {
			if err == nil && onOK != nil {
				onOK()
			}
			if cb != nil {
				cb(err)
			}
		})
	}()
}

func (sh *Shell) projectsActions() projects.Actions {
	refresh := sh.refreshProjectsCatalogCurrent
	return projects.Actions{
		RefreshCatalog: func(includeHidden bool) {
			sh.RefreshProjectsCatalog(includeHidden)
		},
		ListEnvironments: func(cb func(rpcv1.EnvListResult, error)) {
			callProjectsRPC(sh, 15*time.Second, rpcv1.MethodEnvList, nil, func(res rpcv1.EnvListResult) {
				if sh.wb != nil && sh.wb.projectsState != nil {
					sh.wb.projectsState.SetSSHCandidates(res.SSHConfigCandidates)
				}
			}, cb)
		},
		BrowseDir: func(envID, dirPath string, cb func(rpcv1.EnvBrowseDirResult, error)) {
			callProjectsRPC(sh, 20*time.Second, rpcv1.MethodEnvBrowseDir, rpcv1.EnvBrowseDirParams{
				EnvID: envID,
				Path:  dirPath,
			}, nil, cb)
		},
		PickFolder: func(envID string, cb func(string, error)) {
			sh.pickProjectFolderAsync(envID, cb)
		},
		UpsertSSHHost: func(params rpcv1.EnvSSHUpsertParams, cb func(rpcv1.Environment, error)) {
			callProjectsRPC(sh, 15*time.Second, rpcv1.MethodEnvSSHUpsert, params, func(rpcv1.Environment) { refresh() }, cb)
		},
		DeleteSSHHost: func(envID string, cb func(error)) {
			callProjectsVoidRPC(sh, 15*time.Second, rpcv1.MethodEnvSSHDelete, rpcv1.EnvSSHDeleteParams{EnvID: envID}, refresh, cb)
		},
		ImportSSHConfig: func(params rpcv1.EnvSSHImportConfigParams, cb func(rpcv1.EnvSSHImportConfigResult, error)) {
			callProjectsRPC(sh, 15*time.Second, rpcv1.MethodEnvSSHImportConfig, params, func(rpcv1.EnvSSHImportConfigResult) { refresh() }, cb)
		},
		InspectProject: func(envID, dirPath string, cb func(rpcv1.ProjectInspectResult, error)) {
			callProjectsRPC(sh, 20*time.Second, rpcv1.MethodProjectInspect, rpcv1.ProjectInspectParams{
				EnvID: envID,
				Path:  dirPath,
			}, nil, cb)
		},
		AddProject: func(params rpcv1.ProjectAddParams, cb func(rpcv1.ProjectAddResult, error)) {
			callProjectsRPC(sh, 2*time.Minute, rpcv1.MethodProjectAdd, params, func(res rpcv1.ProjectAddResult) {
				if sh.wb != nil && sh.wb.projectsState != nil {
					sh.wb.projectsState.SetActiveWorkspace(res.MainWorkspace.ID)
					env, _ := sh.wb.projectsState.EnvironmentByID(res.MainWorkspace.EnvID)
					sh.syncWorkspaceContext(res.MainWorkspace, env)
					refresh()
				}
			}, cb)
		},
		UpdateProject: func(params rpcv1.ProjectUpdateParams, cb func(rpcv1.Project, error)) {
			callProjectsRPC(sh, 20*time.Second, rpcv1.MethodProjectUpdate, params, func(rpcv1.Project) { refresh() }, cb)
		},
		RemoveProject: func(projectID string, cb func(error)) {
			callProjectsVoidRPC(sh, 15*time.Second, rpcv1.MethodProjectRemove, rpcv1.ProjectRemoveParams{ProjectID: projectID}, refresh, cb)
		},
		ListBranches: func(projectID, envID string, cb func(rpcv1.WorkspaceBranchesResult, error)) {
			callProjectsRPC(sh, 20*time.Second, rpcv1.MethodWorkspaceBranches, rpcv1.WorkspaceBranchesParams{
				ProjectID: projectID,
				EnvID:     envID,
			}, nil, cb)
		},
		CreateAndLaunchWorkspace: func(req projects.CreateAndLaunchRequest, cb func(rpcv1.Workspace, error)) {
			callProjectsRPC(sh, 60*time.Second, rpcv1.MethodWorkspaceCreate, req.Create, func(ws rpcv1.Workspace) {
				sh.launchWorkspaceAfterCreate(ws, req)
				refresh()
			}, cb)
		},
		UpdateWorkspace: func(params rpcv1.WorkspaceUpdateParams, cb func(rpcv1.Workspace, error)) {
			callProjectsRPC(sh, 15*time.Second, rpcv1.MethodWorkspaceUpdate, params, func(rpcv1.Workspace) { refresh() }, cb)
		},
		RemoveWorkspace: func(params rpcv1.WorkspaceRemoveParams, cb func(error)) {
			callProjectsVoidRPC(sh, 30*time.Second, rpcv1.MethodWorkspaceRemove, params, refresh, cb)
		},
		ProbeModels: func(envID, agent string, cb func([]chatui.ModelChoice, string, error)) {
			sh.probeWorkspaceModelsAsync(envID, agent, cb)
		},
		SelectProject: func(projectID string) {
			sh.selectProject(projectID)
		},
		ActivateWorkspace: func(projectID, workspaceID string) {
			sh.activateProjectWorkspace(projectID, workspaceID)
		},
		ActivateChatSession: func(projectID, workspaceID, sessionID string) {
			sh.activateWorkspaceChatSession(projectID, workspaceID, sessionID)
		},
		OpenNewChat: func(projectID, workspaceID string) {
			sh.openNewChatForWorkspaceID(projectID, workspaceID)
		},
		ListHarnessSessions: func(projectID, workspaceID string, cb func([]rpcv1.HarnessSessionSummary, error)) {
			sh.listHarnessSessionsForWorkspaceAsync(projectID, workspaceID, cb)
		},
		ResumeHarnessSession: func(projectID, workspaceID string, item rpcv1.HarnessSessionSummary, cb func(error)) {
			sh.resumeHarnessSessionForWorkspaceAsync(projectID, workspaceID, item, cb)
		},
		OpenNewTerminal: func(projectID, workspaceID string) {
			sh.openNewTerminalForWorkspaceID(projectID, workspaceID, "")
		},
		OpenInFiles: func(projectID, workspaceID string) {
			if ws, env, ok := sh.lookupWorkspaceEnv(workspaceID); ok {
				sh.syncWorkspaceContext(ws, env)
				sh.OpenLeftPane(LeftFiles)
			}
		},
		OpenInGitReview: func(projectID, workspaceID string) {
			if ws, env, ok := sh.lookupWorkspaceEnv(workspaceID); ok {
				sh.syncWorkspaceContext(ws, env)
				sh.openInspectorPane(PaneReview)
			}
		},
		RenameChatSession: func(projectID, workspaceID, sessionID, title string, cb func(error)) {
			sh.renameWorkspaceChatSession(projectID, workspaceID, sessionID, title, cb)
		},
		CloseChatSession: func(projectID, workspaceID, sessionID string) {
			sh.closeWorkspaceChatSession(sessionID)
		},
		ContinueInTerminal: func(projectID, workspaceID, sessionID string) {
			agent := ""
			if ws, ok := sh.wb.projectsState.WorkspaceByID(workspaceID); ok {
				for _, s := range ws.ChatSessions {
					if s.SessionID == sessionID {
						agent = s.Agent
						break
					}
				}
			}
			sh.openNewTerminalForWorkspaceID(projectID, workspaceID, harnessCLICommand(agent))
		},
	}
}

func (sh *Shell) pickProjectFolderAsync(envID string, cb func(string, error)) {
	win := sh.win
	cleanEnv := strings.TrimSpace(envID)
	localTitle := sh.T(i18n.KeyShellSelectProjectFolder)
	defaultLocalDir := sh.activeWorkspaceRoot()
	go func() {
		if distro, isWSL := coreprojects.ParseWSLEnvID(cleanEnv); isWSL {
			defaultUNC := `\\wsl.localhost\` + distro + `\`
			ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 10*time.Second)
			client, err := sh.ensureProjectsDaemon(ctx)
			if err == nil {
				var browse rpcv1.EnvBrowseDirResult
				if bErr := client.Call(ctx, rpcv1.MethodEnvBrowseDir, rpcv1.EnvBrowseDirParams{
					EnvID: cleanEnv,
					Path:  "~",
				}, &browse); bErr == nil && strings.HasPrefix(browse.Path, "/") {
					if mapped, mErr := mapWSLPathToUNC(distro, browse.Path); mErr == nil {
						defaultUNC = mapped
					}
				}
			}
			cancel()

			paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent:      win,
				Title:       sh.Tf(i18n.KeyShellSelectWslFolderS, distro),
				DefaultPath: defaultUNC,
				Directory:   true,
			})
			if err != nil {
				sh.postUI(func() {
					if cb != nil {
						cb("", err)
					}
				})
				return
			}
			if len(paths) == 0 {
				sh.postUI(func() {
					if cb != nil {
						cb("", nil)
					}
				})
				return
			}
			linuxPath, vErr := validatePickedWSLFolder(distro, paths[0])
			sh.postUI(func() {
				if cb != nil {
					cb(linuxPath, vErr)
				}
			})
			return
		}

		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      win,
			Title:       localTitle,
			DefaultPath: defaultLocalDir,
			Directory:   true,
		})
		if err != nil || len(paths) == 0 {
			sh.postUI(func() {
				if cb != nil {
					cb("", err)
				}
			})
			return
		}
		picked := strings.TrimSpace(paths[0])
		if wspath.IsWSLUNC(picked) {
			sh.postUI(func() {
				if cb != nil {
					cb("", errors.New(sh.T(i18n.KeyShellSelectedPathIsInsideWsl)))
				}
			})
			return
		}
		sh.postUI(func() {
			if cb != nil {
				cb(picked, nil)
			}
		})
	}()
}

func mapWSLPathToUNC(distro, linuxPath string) (string, error) {
	mapper, err := wspath.NewMapperForOS(wscontract.Host{
		Kind:   wscontract.HostWSL,
		ID:     wscontract.HostID(distro),
		Distro: distro,
	}, "windows")
	if err != nil {
		return "", err
	}
	return mapper.ToNative(linuxPath)
}

func validatePickedWSLFolder(distro, picked string) (string, error) {
	clean := strings.TrimSpace(picked)
	if clean == "" {
		return "", nil
	}
	if wscontract.ClassifyPath(clean) == wscontract.PathWindowsNative {
		return clean, fmt.Errorf("%w: %s", projects.ErrWSLWindowsDriveRefused, clean)
	}
	mapper, err := wspath.NewMapperForOS(wscontract.Host{
		Kind:   wscontract.HostWSL,
		ID:     wscontract.HostID(distro),
		Distro: distro,
	}, "windows")
	if err != nil {
		return "", err
	}
	linuxPath, err := mapper.ToLinux(clean)
	if err != nil {
		return "", fmt.Errorf("folder must reside inside WSL distro %s: %w", distro, err)
	}
	return linuxPath, nil
}

func (sh *Shell) probeWorkspaceModelsAsync(
	envID, agentID string,
	cb func([]chatui.ModelChoice, string, error),
) {
	agent := normalizeChatAgentID(agentID)
	if agent == "" {
		agent = "codex"
	}
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 25*time.Second)
		defer cancel()
		client, err := sh.ensureProjectsDaemon(ctx)
		if err != nil {
			sh.postUI(func() {
				if cb != nil {
					cb(nil, "", err)
				}
			})
			return
		}
		params := map[string]any{
			"scope_key":  agent,
			"agent_kind": agent,
		}
		if cleanEnv := strings.TrimSpace(envID); cleanEnv != "" {
			params["env_id"] = cleanEnv
			if distro, ok := coreprojects.ParseWSLEnvID(cleanEnv); ok {
				params["wsl_distro"] = distro
			}
		}
		var entry catalog.Entry
		callErr := client.Call(ctx, rpcv1.MethodChatModelsList, params, &entry)
		choices := modelChoicesFromCatalogEntry(agent, entry)
		sh.postUI(func() {
			if cb != nil {
				cb(choices, entry.DefaultModel, callErr)
			}
		})
	}()
}

func modelChoicesFromCatalogEntry(agent string, entry catalog.Entry) []chatui.ModelChoice {
	choices := make([]chatui.ModelChoice, 0, len(entry.Models))
	agentLbl := chatui.AgentDisplayName(agent)
	for _, m := range entry.Models {
		if strings.TrimSpace(m.ID) == "" {
			continue
		}
		disp := strings.TrimSpace(m.DisplayName)
		if disp == "" {
			disp = m.ID
		}
		choices = append(choices, chatui.ModelChoice{
			AgentID:       agent,
			AgentLabel:    agentLbl,
			ModelID:       m.ID,
			ModelLabel:    disp,
			Efforts:       append([]string(nil), m.Efforts...),
			DefaultEffort: m.DefaultEffort,
			SupportsFast:  m.SupportsFast,
			Preferred:     m.Preferred,
			ContextWindow: m.ContextWindow,
		})
	}
	return choices
}

func (sh *Shell) launchWorkspaceAfterCreate(ws rpcv1.Workspace, req projects.CreateAndLaunchRequest) {
	if sh.wb == nil || sh.wb.projectsState == nil {
		return
	}
	proj, _ := sh.wb.projectsState.ProjectByID(ws.ProjectID)
	if proj.ID == "" {
		proj = rpcv1.Project{ID: ws.ProjectID, DisplayName: projects.CompactPathTail(ws.Path)}
	}
	env, ok := sh.wb.projectsState.EnvironmentByID(ws.EnvID)
	if !ok {
		env = rpcv1.Environment{ID: ws.EnvID, Kind: coreprojects.EnvKindLocal}
	}

	harness := strings.ToLower(strings.TrimSpace(req.Harness))
	surface := strings.ToLower(strings.TrimSpace(req.Surface))
	useTerminal := harness == "" || harness == "terminal" || harness == "blank" ||
		surface == projects.LaunchSurfaceTerminal || env.Kind == coreprojects.EnvKindSSH

	if useTerminal {
		_, _ = sh.OpenTerminalTabForWorkspace(proj, ws, env, harnessCLICommand(harness))
		return
	}
	sh.OpenChatTabForWorkspace(proj, ws, env, normalizeChatAgentID(harness), req.ModelID, req.Effort, req.PermissionMode)
}

func (sh *Shell) activateProjectWorkspace(projectID, workspaceID string) {
	if sh.wb == nil || sh.wb.projectsState == nil {
		return
	}
	ws, env, ok := sh.lookupWorkspaceEnv(workspaceID)
	if !ok {
		return
	}
	proj, _ := sh.wb.projectsState.ProjectByID(firstNonEmptyString(projectID, ws.ProjectID))

	if ws.Unread {
		unreadFalse := false
		sh.projectsActions().UpdateWorkspace(rpcv1.WorkspaceUpdateParams{
			WorkspaceID:   ws.ID,
			Unread:        &unreadFalse,
			TouchActivity: true,
		}, nil)
	}

	if tabID, found := sh.findTerminalTabForWorkspace(ws.ID); found {
		sh.settingsState.Active.Set(false)
		_ = sh.SelectTab(tabID)
		return
	}
	if chatTabID, found := sh.findChatTabForWorkspace(ws.ID); found {
		sh.ActivateChatTab(chatTabID)
		return
	}
	_, _ = sh.OpenTerminalTabForWorkspace(proj, ws, env, "")
}

func (sh *Shell) activateWorkspaceChatSession(projectID, workspaceID, sessionID string) {
	if sh.wb == nil || sh.wb.projectsState == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	ws, env, ok := sh.lookupWorkspaceEnv(workspaceID)
	if !ok {
		return
	}
	proj, _ := sh.wb.projectsState.ProjectByID(firstNonEmptyString(projectID, ws.ProjectID))

	if ws.Unread {
		unreadFalse := false
		sh.projectsActions().UpdateWorkspace(rpcv1.WorkspaceUpdateParams{
			WorkspaceID: ws.ID,
			Unread:      &unreadFalse,
		}, nil)
	}

	var summary rpcv1.ChatSessionSummary
	for _, s := range ws.ChatSessions {
		if s.SessionID == sessionID {
			summary = s
			break
		}
	}
	title := firstNonEmptyString(summary.Title, workspaceChatTitle(proj, ws, summary.Agent))
	sh.openBoundChatTab(sessionID, title, proj, ws, env, summary.Agent, "", "", "", true)
}

func (sh *Shell) openNewChatForWorkspaceID(projectID, workspaceID string) {
	ws, env, ok := sh.lookupWorkspaceEnv(workspaceID)
	if !ok {
		return
	}
	proj, _ := sh.wb.projectsState.ProjectByID(firstNonEmptyString(projectID, ws.ProjectID))
	if env.Kind == coreprojects.EnvKindSSH {
		sh.wb.projectsState.Notice.Set(sh.T(i18n.KeyShellSshWorkspacesUseTerminalCli))
		_, _ = sh.OpenTerminalTabForWorkspace(proj, ws, env, "")
		return
	}
	agent := sh.Settings().EffectiveChatDefaultAgent()
	sh.OpenChatTabForWorkspace(proj, ws, env, agent, "", "", "")
}

func (sh *Shell) listHarnessSessionsForWorkspaceAsync(
	_, workspaceID string,
	cb func([]rpcv1.HarnessSessionSummary, error),
) {
	ws, env, ok := sh.lookupWorkspaceEnv(workspaceID)
	if !ok {
		if cb != nil {
			cb(nil, nil)
		}
		return
	}
	if env.Kind == coreprojects.EnvKindSSH {
		if cb != nil {
			cb(nil, errors.New(sh.T(i18n.KeyShellSshWorkspacesUseTerminalCli)))
		}
		return
	}
	envID := firstNonEmptyString(ws.EnvID, env.ID, coreprojects.EnvLocalID)
	wslDistro := ""
	if distro, isWSL := coreprojects.ParseWSLEnvID(envID); isWSL {
		wslDistro = distro
	} else if env.Kind == coreprojects.EnvKindWSL {
		wslDistro = strings.TrimSpace(env.WSLDistro)
	}
	params := rpcv1.HarnessSessionsListParams{
		WorkspaceID:  ws.ID,
		WorkspaceDir: ws.Path,
		EnvID:        envID,
		WSLDistro:    wslDistro,
		Limit:        80,
	}
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 15*time.Second)
		defer cancel()
		client, err := sh.ensureProjectsDaemon(ctx)
		if err != nil {
			sh.postUI(func() {
				if cb != nil {
					cb(nil, errors.New(sh.T(i18n.KeyShellNeowarpdUnavailable)))
				}
			})
			return
		}
		var res rpcv1.HarnessSessionsListResult
		callErr := client.Call(ctx, rpcv1.MethodChatHarnessSessionsList, params, &res)
		sh.postUI(func() {
			if cb != nil {
				cb(res.Sessions, callErr)
			}
		})
	}()
}

const resumedHarnessInitialTailMessages = 5

func (sh *Shell) resumeHarnessSessionForWorkspaceAsync(
	projectID, workspaceID string,
	item rpcv1.HarnessSessionSummary,
	cb func(error),
) {
	if existing := strings.TrimSpace(item.ExistingSessionID); existing != "" {
		sh.activateWorkspaceChatSession(projectID, workspaceID, existing)
		if cb != nil {
			cb(nil)
		}
		return
	}
	ws, env, ok := sh.lookupWorkspaceEnv(workspaceID)
	if !ok {
		if cb != nil {
			cb(errors.New("workspace not found"))
		}
		return
	}
	proj, _ := sh.wb.projectsState.ProjectByID(firstNonEmptyString(projectID, ws.ProjectID))
	if env.Kind == coreprojects.EnvKindSSH {
		err := errors.New(sh.T(i18n.KeyShellSshWorkspacesUseTerminalCli))
		if cb != nil {
			cb(err)
		}
		return
	}
	envID := firstNonEmptyString(ws.EnvID, env.ID, coreprojects.EnvLocalID)
	agent := normalizeChatAgentID(item.Agent)
	if agent == "" {
		agent = sh.Settings().EffectiveChatDefaultAgent()
	}
	sessID := newDesktopChatSessionID("chat")
	title := firstNonEmptyString(strings.TrimSpace(item.Title), workspaceChatTitle(proj, ws, agent))
	createParams := map[string]any{
		"id":                    sessID,
		"workspace_id":          ws.ID,
		"env_id":                envID,
		"workspace_dir":         ws.Path,
		"provider_kind":         agent,
		"provider_session_id":   strings.TrimSpace(item.ProviderSessionID),
		"title":                 title,
		"sync_external_history": true,
	}
	if ah := strings.TrimSpace(item.AccountHome); ah != "" {
		createParams["account_home"] = ah
	}
	if distro, isWSL := coreprojects.ParseWSLEnvID(envID); isWSL {
		createParams["wsl_distro"] = distro
	} else if env.Kind == coreprojects.EnvKindWSL && strings.TrimSpace(env.WSLDistro) != "" {
		createParams["wsl_distro"] = strings.TrimSpace(env.WSLDistro)
	}
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 25*time.Second)
		defer cancel()
		client, err := sh.ensureProjectsDaemon(ctx)
		if err != nil {
			sh.postUI(func() {
				if cb != nil {
					cb(errors.New(sh.T(i18n.KeyShellNeowarpdUnavailable)))
				}
			})
			return
		}
		if err := client.Call(ctx, rpcv1.MethodChatSessionCreate, createParams, nil); err != nil {
			sh.postUI(func() {
				if cb != nil {
					cb(err)
				}
			})
			return
		}
		sh.postUI(func() {
			sh.openBoundChatTabWithOptions(sessID, title, proj, ws, env, chatOpenOptions{
				AgentID:             agent,
				InitialTailMessages: resumedHarnessInitialTailMessages,
			}, true)
			sh.refreshProjectsCatalogCurrent()
			if cb != nil {
				cb(nil)
			}
		})
	}()
}

func (sh *Shell) openNewTerminalForWorkspaceID(projectID, workspaceID, cliCmd string) {
	ws, env, ok := sh.lookupWorkspaceEnv(workspaceID)
	if !ok {
		return
	}
	proj, _ := sh.wb.projectsState.ProjectByID(firstNonEmptyString(projectID, ws.ProjectID))
	_, _ = sh.OpenTerminalTabForWorkspace(proj, ws, env, cliCmd)
}

func (sh *Shell) closeWorkspaceChatSession(sessionID string) {
	cleanID := strings.TrimSpace(sessionID)
	if cleanID == "" {
		return
	}
	sh.CloseChatTab(chatTabPrefix + cleanID)
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 10*time.Second)
		defer cancel()
		client, err := sh.ensureProjectsDaemon(ctx)
		if err != nil {
			return
		}
		_ = client.Call(ctx, rpcv1.MethodChatSessionClose, map[string]any{"session_id": cleanID}, nil)
		sh.postUI(sh.refreshProjectsCatalogCurrent)
	}()
}

func (sh *Shell) renameWorkspaceChatSession(_, _, sessionID, title string, cb func(error)) {
	cleanID := strings.TrimSpace(sessionID)
	trimmedTitle := strings.TrimSpace(title)
	if cleanID == "" || trimmedTitle == "" {
		if cb != nil {
			cb(errors.New(sh.T(i18n.KeyProjectsSessionTitleRequired)))
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 10*time.Second)
		defer cancel()
		var client *ipc.Client
		if sh.wb != nil && sh.wb.ade != nil {
			client = sh.wb.ade.DaemonClientForSession(cleanID)
		}
		if client == nil {
			var err error
			client, err = sh.ensureProjectsDaemon(ctx)
			if err != nil {
				sh.postUI(func() {
					if cb != nil {
						cb(errors.New(sh.T(i18n.KeyShellNeowarpdUnavailable)))
					}
				})
				return
			}
		}
		err := client.Call(ctx, rpcv1.MethodChatSessionUpdate, map[string]any{
			"session_id": cleanID,
			"title":      trimmedTitle,
		}, nil)
		sh.postUI(func() {
			if err == nil {
				sh.applyChatSessionTitleUI(cleanID, trimmedTitle)
				showHidden := false
				if sh.wb != nil && sh.wb.projectsState != nil && sh.wb.projectsState.ShowHidden != nil {
					showHidden = sh.wb.projectsState.ShowHidden.Peek()
				}
				sh.refreshProjectsCatalog(showHidden, false)
			}
			if cb != nil {
				cb(err)
			}
		})
	}()
}

func (sh *Shell) applyChatSessionTitleUI(sessionID, title string) {
	cleanID := strings.TrimSpace(sessionID)
	cleanTitle := strings.TrimSpace(title)
	if cleanID == "" || cleanTitle == "" {
		return
	}
	if sh.wb != nil && sh.wb.ade != nil {
		if sess := sh.wb.ade.ChatSession(cleanID); sess != nil && sess.Title != nil {
			if sess.Title.Peek() != cleanTitle {
				sess.Title.Set(cleanTitle)
			}
		}
	}
	tabChanged := false
	if !isBotChatSessionID(cleanID) && sh.chatTabs != nil {
		tabID := chatTabPrefix + cleanID
		entries := sh.chatTabs.Peek()
		if existing, idx, ok := findChatTab(entries, tabID); ok && existing.Title != cleanTitle {
			next := append([]chatTabEntry(nil), entries...)
			next[idx].Title = cleanTitle
			sh.chatTabs.Set(next)
			tabChanged = true
		}
	}
	if sh.wb != nil && sh.wb.projectsState != nil {
		sh.wb.projectsState.UpdateChatSessionTitle(cleanID, cleanTitle)
	}
	sh.syncOpenChatsToSidebar()
	if tabChanged {
		sh.bumpTabs()
	}
}

func isPlaceholderChatTitle(title string, proj rpcv1.Project, ws rpcv1.Workspace, agent string) bool {
	clean := strings.TrimSpace(title)
	if projects.IsGenericChatTitle(clean) {
		return true
	}
	if proj.ID != "" || ws.ID != "" {
		if projects.IsRedundantWorkspaceChatTitle(proj, ws, clean) {
			return true
		}
		if fb := strings.TrimSpace(workspaceChatTitle(proj, ws, agent)); fb != "" && strings.EqualFold(clean, fb) {
			return true
		}
	}
	if agName := strings.TrimSpace(chatui.AgentDisplayName(agent)); agName != "" {
		if strings.EqualFold(clean, agName+" chat") || clean == agName+" 对话" {
			return true
		}
	}
	return false
}

func (sh *Shell) persistedCreateChatTitle(sess *chatui.SessionState, provider string) string {
	if sess == nil || sess.Title == nil {
		return ""
	}
	title := strings.TrimSpace(sess.Title.Peek())
	if title == "" || isBotChatSessionID(sess.SessionID) {
		return title
	}
	if sh.tr != nil && strings.EqualFold(title, strings.TrimSpace(sh.tr.T(i18n.KeyChatTitle))) {
		return ""
	}
	var (
		proj rpcv1.Project
		ws   rpcv1.Workspace
	)
	if binding, ok := sh.chatSessionBinding(sess.SessionID); ok && binding.WorkspaceID != "" {
		if sh.wb != nil && sh.wb.projectsState != nil {
			ws, _ = sh.wb.projectsState.WorkspaceByID(binding.WorkspaceID)
			proj, _ = sh.wb.projectsState.ProjectByID(firstNonEmptyString(binding.ProjectID, ws.ProjectID))
		}
	}
	if isPlaceholderChatTitle(title, proj, ws, provider) {
		return ""
	}
	return title
}

type persistedChatTitleEntry struct {
	proj  rpcv1.Project
	ws    rpcv1.Workspace
	title string
	agent string
}

func indexPersistedChatTitles(snap rpcv1.CatalogSnapshot) map[string]persistedChatTitleEntry {
	projByID := make(map[string]rpcv1.Project, len(snap.Projects))
	for _, p := range snap.Projects {
		projByID[p.ID] = p
	}
	bySess := make(map[string]persistedChatTitleEntry)
	for _, ws := range snap.Workspaces {
		proj := projByID[ws.ProjectID]
		for _, cs := range ws.ChatSessions {
			sid := strings.TrimSpace(cs.SessionID)
			if sid == "" {
				continue
			}
			bySess[sid] = persistedChatTitleEntry{
				proj:  proj,
				ws:    ws,
				title: strings.TrimSpace(cs.Title),
				agent: cs.Agent,
			}
		}
	}
	return bySess
}

func (sh *Shell) syncOpenChatTitlesFromCatalog(snap rpcv1.CatalogSnapshot) bool {
	if sh.chatTabs == nil {
		return false
	}
	entries := sh.chatTabs.Peek()
	if len(entries) == 0 {
		return false
	}
	bySess := indexPersistedChatTitles(snap)
	if len(bySess) == 0 {
		return false
	}
	next := append([]chatTabEntry(nil), entries...)
	changed := false
	for i, entry := range next {
		if isBotChatSessionID(entry.SessionID) {
			continue
		}
		pe, ok := bySess[entry.SessionID]
		if !ok || isPlaceholderChatTitle(pe.title, pe.proj, pe.ws, pe.agent) {
			continue
		}
		agent := pe.agent
		curTitle := strings.TrimSpace(entry.Title)
		var sess *chatui.SessionState
		if sh.wb != nil && sh.wb.ade != nil {
			sess = sh.wb.ade.ChatSession(entry.SessionID)
			if sess != nil {
				if ag := chatui.CanonicalAgentID(sess.AgentID.Peek()); ag != "" {
					agent = ag
				}
				if st := strings.TrimSpace(sess.Title.Peek()); st != "" {
					curTitle = st
				}
			}
		}
		if !isPlaceholderChatTitle(curTitle, pe.proj, pe.ws, agent) {
			continue
		}
		next[i].Title = pe.title
		if sess != nil && sess.Title != nil {
			sess.Title.Set(pe.title)
		}
		changed = true
	}
	if changed {
		sh.chatTabs.Set(next)
		sh.bumpTabs()
	}
	return changed
}

func (sh *Shell) lookupWorkspaceEnv(workspaceID string) (rpcv1.Workspace, rpcv1.Environment, bool) {
	if sh.wb == nil || sh.wb.projectsState == nil {
		return rpcv1.Workspace{}, rpcv1.Environment{}, false
	}
	ws, ok := sh.wb.projectsState.WorkspaceByID(workspaceID)
	if !ok {
		return rpcv1.Workspace{}, rpcv1.Environment{}, false
	}
	env, envOK := sh.wb.projectsState.EnvironmentByID(ws.EnvID)
	if !envOK {
		env = rpcv1.Environment{ID: firstNonEmptyString(ws.EnvID, coreprojects.EnvLocalID), Kind: coreprojects.EnvKindLocal}
		if distro, isWSL := coreprojects.ParseWSLEnvID(env.ID); isWSL {
			env.Kind = coreprojects.EnvKindWSL
			env.WSLDistro = distro
		}
	}
	return ws, env, true
}

func (sh *Shell) resolveProjectTargetWorkspace(projectID string) (rpcv1.Workspace, rpcv1.Environment, bool) {
	if sh.wb == nil || sh.wb.projectsState == nil || strings.TrimSpace(projectID) == "" {
		return rpcv1.Workspace{}, rpcv1.Environment{}, false
	}
	st := sh.wb.projectsState
	if activeWS := strings.TrimSpace(st.ActiveWorkspaceID.Peek()); activeWS != "" {
		if ws, env, ok := sh.lookupWorkspaceEnv(activeWS); ok && ws.ProjectID == projectID && strings.TrimSpace(ws.Path) != "" {
			return ws, env, true
		}
	}
	snap := st.Catalog.Peek()
	var fallbackWS rpcv1.Workspace
	for _, ws := range snap.Workspaces {
		if ws.ProjectID != projectID || strings.TrimSpace(ws.Path) == "" {
			continue
		}
		if ws.IsMain {
			if resolved, env, ok := sh.lookupWorkspaceEnv(ws.ID); ok {
				return resolved, env, true
			}
		}
		if fallbackWS.ID == "" {
			fallbackWS = ws
		}
	}
	if fallbackWS.ID != "" {
		if resolved, env, ok := sh.lookupWorkspaceEnv(fallbackWS.ID); ok {
			return resolved, env, true
		}
	}
	for _, hs := range snap.HostSetups {
		if hs.ProjectID != projectID || strings.TrimSpace(hs.RootPath) == "" {
			continue
		}
		envID := firstNonEmptyString(hs.EnvID, coreprojects.EnvLocalID)
		ws := rpcv1.Workspace{ProjectID: projectID, EnvID: envID, Path: hs.RootPath}
		return ws, sh.resolveEnvironmentByID(envID, hs.RootPath), true
	}
	return rpcv1.Workspace{}, rpcv1.Environment{}, false
}

func (sh *Shell) resolveEnvironmentByID(envID, rawPath string) rpcv1.Environment {
	cleanEnv := firstNonEmptyString(strings.TrimSpace(envID), coreprojects.EnvLocalID)
	if sh.wb != nil && sh.wb.projectsState != nil {
		if env, ok := sh.wb.projectsState.EnvironmentByID(cleanEnv); ok {
			return env
		}
	}
	env := rpcv1.Environment{ID: cleanEnv, Kind: coreprojects.EnvKindLocal}
	if distro, isWSL := coreprojects.ParseWSLEnvID(cleanEnv); isWSL {
		env.Kind = coreprojects.EnvKindWSL
		env.WSLDistro = distro
	} else if wspath.IsWSLUNC(rawPath) {
		env.Kind = coreprojects.EnvKindWSL
	}
	return env
}

func (sh *Shell) selectProject(projectID string) {
	cleanID := strings.TrimSpace(projectID)
	if sh.wb == nil || sh.wb.projectsState == nil || cleanID == "" {
		return
	}
	prevWS := strings.TrimSpace(sh.wb.projectsState.ActiveWorkspaceID.Peek())
	sh.wb.projectsState.SetActiveProject(cleanID)
	ws, env, ok := sh.resolveProjectTargetWorkspace(cleanID)
	if !ok {
		if prevWS != "" {
			if curWS, found := sh.wb.projectsState.WorkspaceByID(prevWS); !found || curWS.ProjectID != cleanID {
				sh.wb.projectsState.SetActiveChatSession("")
			}
		}
		return
	}
	if prevWS != ws.ID {
		sh.wb.projectsState.SetActiveChatSession("")
	}
	sh.wb.projectsState.SetActiveWorkspace(ws.ID)
	sh.syncWorkspaceContext(ws, env)
}

func (sh *Shell) resolveBindingTarget(b tabWorkspaceBinding) (rpcv1.Project, rpcv1.Workspace, rpcv1.Environment) {
	proj := rpcv1.Project{ID: b.ProjectID}
	ws := rpcv1.Workspace{
		ID:        b.WorkspaceID,
		ProjectID: b.ProjectID,
		EnvID:     firstNonEmptyString(b.EnvID, coreprojects.EnvLocalID),
		Path:      b.WorkspaceDir,
	}
	env := sh.resolveEnvironmentByID(ws.EnvID, ws.Path)
	if sh.wb != nil && sh.wb.projectsState != nil {
		if b.WorkspaceID != "" {
			if foundWS, foundEnv, ok := sh.lookupWorkspaceEnv(b.WorkspaceID); ok {
				ws = foundWS
				env = foundEnv
			}
		}
		if p, ok := sh.wb.projectsState.ProjectByID(firstNonEmptyString(b.ProjectID, ws.ProjectID)); ok {
			proj = p
		}
	}
	return proj, ws, env
}

func (sh *Shell) envBrowseDirReader(envID string) files.DirReader {
	cleanEnv := strings.TrimSpace(envID)
	return files.DirReaderFunc(func(ctx context.Context, hostDir string) ([]files.DirEntry, error) {
		if ctx == nil {
			ctx = sh.lifecycleCtx()
		}
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		client, err := sh.ensureProjectsDaemon(callCtx)
		if err != nil {
			return nil, err
		}
		var res rpcv1.EnvBrowseDirResult
		if err := client.Call(callCtx, rpcv1.MethodEnvBrowseDir, rpcv1.EnvBrowseDirParams{
			EnvID: cleanEnv,
			Path:  hostDir,
		}, &res); err != nil {
			return nil, err
		}
		out := make([]files.DirEntry, 0, len(res.Entries))
		for _, ent := range res.Entries {
			out = append(out, files.DirEntry{
				Name:  ent.Name,
				IsDir: ent.IsDir,
			})
		}
		return out, nil
	})
}

type daemonEnvFileOperator struct {
	sh       *Shell
	envID    string
	rootPath string
}

func (o daemonEnvFileOperator) call(ctx context.Context, op, targetPath, newPath string, recursive bool) error {
	if ctx == nil {
		ctx = o.sh.lifecycleCtx()
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client, err := o.sh.ensureProjectsDaemon(callCtx)
	if err != nil {
		return err
	}
	var res rpcv1.EnvFileOpResult
	return client.Call(callCtx, rpcv1.MethodEnvFileOp, rpcv1.EnvFileOpParams{
		EnvID:     o.envID,
		RootPath:  o.rootPath,
		Op:        op,
		Path:      targetPath,
		NewPath:   newPath,
		Recursive: recursive,
	}, &res)
}

func (o daemonEnvFileOperator) CreateFile(ctx context.Context, hostPath string) error {
	return o.call(ctx, coreprojects.FileOpCreateFile, hostPath, "", false)
}

func (o daemonEnvFileOperator) CreateDir(ctx context.Context, hostPath string) error {
	return o.call(ctx, coreprojects.FileOpCreateDir, hostPath, "", false)
}

func (o daemonEnvFileOperator) Rename(ctx context.Context, oldHostPath, newHostPath string) error {
	return o.call(ctx, coreprojects.FileOpRename, oldHostPath, newHostPath, false)
}

func (o daemonEnvFileOperator) Delete(ctx context.Context, hostPath string, isDir bool) error {
	return o.call(ctx, coreprojects.FileOpDelete, hostPath, "", isDir)
}

type workspaceFilesTarget struct {
	host     wscontract.Host
	mapper   wscontract.PathMapper
	reader   files.DirReader
	operator files.FileOperator
	rootPath string
}

func (sh *Shell) resolveWorkspaceFilesTarget(
	ws rpcv1.Workspace,
	env rpcv1.Environment,
) (workspaceFilesTarget, bool) {
	rawPath := strings.TrimSpace(ws.Path)
	if rawPath == "" {
		return workspaceFilesTarget{}, false
	}
	switch env.Kind {
	case coreprojects.EnvKindWSL:
		distro := env.WSLDistro
		if distro == "" {
			distro, _ = coreprojects.ParseWSLEnvID(ws.EnvID)
		}
		if distro == "" {
			if u, ok := wspath.ParseWSLUNC(rawPath); ok {
				distro = u.Distro
			}
		}
		if distro == "" {
			return workspaceFilesTarget{}, false
		}
		envID := firstNonEmptyString(env.ID, ws.EnvID, coreprojects.WSLEnvID(distro))
		host := wscontract.Host{Kind: wscontract.HostWSL, ID: wscontract.HostID(distro), Distro: distro}
		var mapper wscontract.PathMapper
		if m, err := wspath.NewMapperForOS(host, runtime.GOOS); err == nil {
			mapper = m
		} else {
			mapper = wspath.DefaultPathMapper(host)
		}
		linuxPath := rawPath
		if mapped, mErr := mapper.ToLinux(rawPath); mErr == nil {
			linuxPath = mapped
		}
		if wscontract.ClassifyPath(linuxPath) != wscontract.PathLinux {
			return workspaceFilesTarget{}, false
		}
		return workspaceFilesTarget{
			host:     host,
			mapper:   mapper,
			reader:   sh.envBrowseDirReader(envID),
			operator: daemonEnvFileOperator{sh: sh, envID: envID, rootPath: linuxPath},
			rootPath: linuxPath,
		}, true
	case coreprojects.EnvKindSSH:
		envID := firstNonEmptyString(env.ID, ws.EnvID)
		if envID == "" {
			return workspaceFilesTarget{}, false
		}
		host := wscontract.Host{Kind: wscontract.HostRemote, ID: wscontract.HostID(envID)}
		return workspaceFilesTarget{
			host:     host,
			mapper:   wspath.DefaultPathMapper(host),
			reader:   sh.envBrowseDirReader(envID),
			operator: daemonEnvFileOperator{sh: sh, envID: envID, rootPath: rawPath},
			rootPath: rawPath,
		}, true
	default:
		return workspaceFilesTarget{
			host:     sh.wb.host,
			mapper:   sh.wb.mapper,
			reader:   files.OSDirReader{},
			operator: files.OSFileOperator{},
			rootPath: rawPath,
		}, true
	}
}

func (sh *Shell) syncRemoteFilesRootAsync(target workspaceFilesTarget) {
	if sh.wb == nil || sh.wb.filesModel == nil {
		return
	}
	seq := sh.wb.filesSyncSeq.Add(1)
	sh.nudgeFilesPoller()
	sh.wb.filesModel.SetHost(target.host, target.mapper, target.reader)
	sh.wb.filesModel.SetOperator(target.operator)
	_ = sh.wb.filesModel.ApplyRootEntries(target.rootPath, nil)
	normRoot, err := sh.wb.filesModel.NormalizeRoot(target.rootPath)
	if err != nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 10*time.Second)
		defer cancel()
		entries, readErr := target.reader.ReadDir(ctx, normRoot)
		if readErr != nil || sh.closed.Load() || sh.wb == nil || sh.wb.filesSyncSeq.Load() != seq {
			return
		}
		sh.postUI(func() {
			if sh.closed.Load() || sh.wb == nil || sh.wb.filesModel == nil || sh.wb.filesSyncSeq.Load() != seq {
				return
			}
			_ = sh.wb.filesModel.ApplyRootEntries(normRoot, entries)
		})
	}()
}

func sameFilesTarget(curHost wscontract.Host, curRoot string, targetHost wscontract.Host, targetDir string) bool {
	if curHost.Kind != targetHost.Kind || curHost.ID != targetHost.ID {
		return false
	}
	if strings.TrimSpace(curRoot) == "" || strings.TrimSpace(targetDir) == "" {
		return false
	}
	if targetHost.Kind == wscontract.HostLocal {
		return strings.EqualFold(filepath.Clean(curRoot), filepath.Clean(targetDir))
	}
	return strings.TrimRight(curRoot, "/") == strings.TrimRight(targetDir, "/")
}

func (sh *Shell) activeTabWorkspaceBinding() (tabWorkspaceBinding, string, bool) {
	if sh.SettingsActive() || sh.FactoryTabActive() {
		return tabWorkspaceBinding{}, "", false
	}
	if blankID := sh.ActiveBlankTabID(); blankID != "" {
		if sh.blankTabs != nil {
			if entry, _, ok := findBlankTab(sh.blankTabs.Peek(), blankID); ok &&
				(entry.WorkspaceID != "" || entry.ProjectID != "") {
				return entry.binding(), "", true
			}
		}
		return tabWorkspaceBinding{}, "", false
	}
	if chatID := sh.ActiveChatTabID(); chatID != "" {
		if sh.chatTabs != nil {
			if entry, _, ok := findChatTab(sh.chatTabs.Peek(), chatID); ok && !isBotChatSessionID(entry.SessionID) {
				b := tabWorkspaceBinding{
					ProjectID:    entry.ProjectID,
					WorkspaceID:  entry.WorkspaceID,
					EnvID:        entry.EnvID,
					WorkspaceDir: entry.WorkspaceDir,
				}
				if b.WorkspaceID == "" && b.ProjectID == "" {
					if sb, found := sh.chatSessionBinding(entry.SessionID); found {
						b = sb
					}
				}
				if b.WorkspaceID != "" || b.ProjectID != "" {
					return b, entry.SessionID, true
				}
			}
		}
		return tabWorkspaceBinding{}, "", false
	}
	if sh.workspace != nil {
		if activeID := sh.workspace.ActiveTabID(); activeID != "" {
			if b, ok := sh.terminalTabBinding(activeID); ok && (b.WorkspaceID != "" || b.ProjectID != "") {
				return b, "", true
			}
		}
	}
	return tabWorkspaceBinding{}, "", false
}

func (sh *Shell) syncActiveContextFromCurrentTab(byPointer bool) {
	sh.syncFindActivePane()
	if sh.wb == nil {
		return
	}
	if b, sessID, bound := sh.activeTabWorkspaceBinding(); bound {
		if sh.wb.projectsState != nil {
			if strings.TrimSpace(b.ProjectID) != "" {
				sh.wb.projectsState.SetActiveProject(b.ProjectID)
			}
			if byPointer {
				sh.wb.projectsState.SelectByPointer(b.WorkspaceID, sessID)
			} else {
				sh.wb.projectsState.SyncActiveBinding(b.WorkspaceID, sessID)
			}
		}
		sh.syncFilesForBinding(b)
		return
	}
	if sh.wb.projectsState != nil {
		sh.wb.projectsState.ClearActiveSelection()
	}
	if !sh.SettingsActive() && !sh.FactoryTabActive() && sh.ActiveBlankTabID() == "" && sh.ActiveChatTabID() == "" && sh.workspace != nil {
		if activeID := sh.workspace.ActiveTabID(); activeID != "" {
			sh.syncUnboundActiveTerminalFiles(activeID)
		}
	}
}

func (sh *Shell) syncUnboundActiveTerminalFiles(activeID string) {
	if sh.wb == nil || sh.wb.filesModel == nil || sh.workspace == nil {
		return
	}
	spec, _ := sh.workspace.ActivePaneLaunchSpec()
	cwd := strings.TrimSpace(sh.workspace.ActivePaneCWD())
	if cwd == "" {
		if tab, ok := sh.workspace.Manager().Tab(activeID); ok {
			cwd = strings.TrimSpace(tab.CWD)
		}
	}
	if cwd == "" && spec.Host != termcontract.HostWSL && sh.activeCWD != nil {
		cwd = strings.TrimSpace(sh.activeCWD.Peek())
	}
	if hostDir, ok := resolvePaneGitDir(spec, cwd); ok {
		curHost := sh.wb.filesModel.Host()
		filesSynced := curHost.Kind == wscontract.HostLocal &&
			sameFilesTarget(curHost, sh.wb.filesModel.Root(), sh.wb.host, hostDir)
		reviewSynced := true
		if sh.wb.reviewState != nil {
			revHost, _ := sh.activeReviewGitService()
			reviewSynced = sameFilesTarget(revHost, sh.wb.reviewState.RepoRoot(), sh.wb.host, hostDir)
		}
		if !filesSynced || !reviewSynced {
			_ = sh.SetWorkspaceRoot(context.Background(), hostDir)
			if sh.usesLiveLocalWorkspace() {
				sh.refreshGitAsync(hostDir, sh.workspace.ActivePaneID())
			}
		}
		return
	}
	if distro, linuxDir, ok := resolvePaneWSLDir(spec, cwd, sh.workspace.PaneLiveEnv(sh.workspace.ActivePaneID())); ok {
		sh.syncWSLPaneWorkspace(distro, linuxDir, sh.workspace.ActivePaneID(), false)
		return
	}
	if spec.Host == termcontract.HostWSL && strings.TrimSpace(spec.WSLDistro) != "" {
		sh.resetEmptyWSLContext(spec.WSLDistro)
		return
	}
	if spec.SSH != nil {
		sh.resetEmptySSHContext(spec.SSH.Host)
	}
}

var errUnboundRemoteFileOp = errors.New("desktop: remote file operations unavailable for unbound session")

type noopRemoteFileOperator struct{}

func (noopRemoteFileOperator) CreateFile(context.Context, string) error {
	return errUnboundRemoteFileOp
}

func (noopRemoteFileOperator) CreateDir(context.Context, string) error {
	return errUnboundRemoteFileOp
}

func (noopRemoteFileOperator) Rename(context.Context, string, string) error {
	return errUnboundRemoteFileOp
}

func (noopRemoteFileOperator) Delete(context.Context, string, bool) error {
	return errUnboundRemoteFileOp
}

func (sh *Shell) resetEmptySSHContext(sshHost string) {
	host := wscontract.Host{
		Kind: wscontract.HostRemote,
		ID:   wscontract.HostID("ssh:" + strings.TrimSpace(sshHost)),
	}
	sh.resetEmptyRemoteContext(host)
}

func (sh *Shell) resetEmptyRemoteContext(host wscontract.Host) {
	if host.Kind == "" {
		host.Kind = wscontract.HostRemote
	}
	reader := files.DirReaderFunc(func(context.Context, string) ([]files.DirEntry, error) {
		return nil, errUnboundRemoteFileOp
	})
	sh.resetEmptyFilesHost(host, wspath.DefaultPathMapper(host), reader, noopRemoteFileOperator{})
}

func (sh *Shell) resetEmptyWSLContext(distro string) {
	cleanDistro := strings.TrimSpace(distro)
	if cleanDistro == "" {
		return
	}
	envID := coreprojects.WSLEnvID(cleanDistro)
	host := wscontract.Host{Kind: wscontract.HostWSL, ID: wscontract.HostID(cleanDistro), Distro: cleanDistro}
	var mapper wscontract.PathMapper
	if m, err := wspath.NewMapperForOS(host, runtime.GOOS); err == nil {
		mapper = m
	} else {
		mapper = wspath.DefaultPathMapper(host)
	}
	sh.resetEmptyFilesHost(host, mapper, sh.envBrowseDirReader(envID), daemonEnvFileOperator{sh: sh, envID: envID})
}

func (sh *Shell) resetEmptyFilesHost(
	host wscontract.Host,
	mapper wscontract.PathMapper,
	reader files.DirReader,
	op files.FileOperator,
) {
	if sh.wb == nil {
		return
	}
	sh.clearReviewTarget(host)
	if sh.wb.filesModel == nil {
		return
	}
	if sh.wb.filesModel.Host() == host && strings.TrimSpace(sh.wb.filesModel.Root()) == "" {
		return
	}
	sh.wb.filesSyncSeq.Add(1)
	sh.nudgeFilesPoller()
	sh.wb.filesModel.Clear(host, mapper, reader)
	sh.wb.filesModel.SetOperator(op)
}

func (sh *Shell) syncWSLPaneWorkspace(distro, linuxDir, paneID string, refreshIfUnchanged bool) {
	if sh.wb == nil || strings.TrimSpace(distro) == "" || strings.TrimSpace(linuxDir) == "" {
		return
	}
	envID := coreprojects.WSLEnvID(distro)
	ws := rpcv1.Workspace{EnvID: envID, Path: linuxDir}
	env := sh.resolveEnvironmentByID(envID, linuxDir)
	target, ok := sh.resolveWorkspaceFilesTarget(ws, env)
	if !ok {
		return
	}
	if sh.isWorkspaceContextSynced(target, env) {
		if refreshIfUnchanged {
			sh.refreshGitAsync(target.rootPath, paneID)
		}
		return
	}
	sh.syncWorkspaceContext(ws, env)
}

func (sh *Shell) isWorkspaceContextSynced(target workspaceFilesTarget, env rpcv1.Environment) bool {
	if sh.wb == nil || sh.wb.filesModel == nil {
		return false
	}
	if !sameFilesTarget(sh.wb.filesModel.Host(), sh.wb.filesModel.Root(), target.host, target.rootPath) {
		return false
	}
	if sh.wb.reviewState != nil {
		revHost, _ := sh.activeReviewGitService()
		if env.Kind == coreprojects.EnvKindSSH {
			return revHost.Kind == wscontract.HostRemote && strings.TrimSpace(sh.wb.reviewState.RepoRoot()) == ""
		}
		return sameFilesTarget(revHost, sh.wb.reviewState.RepoRoot(), target.host, target.rootPath)
	}
	return true
}

func (sh *Shell) syncFilesForBinding(b tabWorkspaceBinding) {
	if ws, env, ok := sh.lookupWorkspaceEnv(b.WorkspaceID); ok {
		sh.syncWorkspaceContextIfChanged(ws, env)
		return
	}
	if dir := strings.TrimSpace(b.WorkspaceDir); dir != "" {
		ws := rpcv1.Workspace{
			ID:        b.WorkspaceID,
			ProjectID: b.ProjectID,
			EnvID:     b.EnvID,
			Path:      dir,
		}
		sh.syncWorkspaceContextIfChanged(ws, sh.resolveEnvironmentByID(b.EnvID, dir))
	}
}

func (sh *Shell) syncWorkspaceContextIfChanged(ws rpcv1.Workspace, env rpcv1.Environment) {
	if sh.wb == nil || sh.wb.filesModel == nil {
		sh.syncWorkspaceContext(ws, env)
		return
	}
	target, ok := sh.resolveWorkspaceFilesTarget(ws, env)
	if ok && sh.isWorkspaceContextSynced(target, env) {
		return
	}
	sh.syncWorkspaceContext(ws, env)
}

func (sh *Shell) syncOpenChatsToSidebar() {
	if sh.wb == nil || sh.wb.projectsState == nil || sh.chatTabs == nil {
		return
	}
	entries := sh.chatTabs.Peek()
	bySess := indexPersistedChatTitles(sh.wb.projectsState.Catalog.Peek())
	items := make([]rpcv1.ChatSessionSummary, 0, len(entries))
	for _, entry := range entries {
		if isBotChatSessionID(entry.SessionID) {
			continue
		}
		wsID := strings.TrimSpace(entry.WorkspaceID)
		envID := strings.TrimSpace(entry.EnvID)
		if wsID == "" {
			if b, ok := sh.chatSessionBinding(entry.SessionID); ok {
				wsID = strings.TrimSpace(b.WorkspaceID)
				if envID == "" {
					envID = strings.TrimSpace(b.EnvID)
				}
			}
		}
		if wsID == "" {
			continue
		}
		agent := ""
		title := strings.TrimSpace(entry.Title)
		status := "idle"
		if sh.wb.ade != nil {
			if sess := sh.wb.ade.ChatSession(entry.SessionID); sess != nil {
				agent = chatui.CanonicalAgentID(sess.AgentID.Peek())
				if st := strings.TrimSpace(sess.Title.Peek()); st != "" {
					title = st
				}
				if sess.Busy.Peek() {
					status = "running"
				}
			}
		}
		if pe, ok := bySess[entry.SessionID]; ok && pe.ws.ID == wsID {
			if isPlaceholderChatTitle(title, pe.proj, pe.ws, agent) &&
				!isPlaceholderChatTitle(pe.title, pe.proj, pe.ws, firstNonEmptyString(agent, pe.agent)) {
				title = pe.title
			}
		}
		items = append(items, rpcv1.ChatSessionSummary{
			SessionID:   entry.SessionID,
			WorkspaceID: wsID,
			EnvID:       firstNonEmptyString(envID, coreprojects.EnvLocalID),
			Agent:       agent,
			Title:       title,
			Status:      status,
		})
	}
	sh.wb.projectsState.SetOpenChats(items)
}

func (sh *Shell) syncFilesRootToActiveContext() {
	if sh.wb == nil || sh.wb.filesModel == nil {
		return
	}
	if b, _, bound := sh.activeTabWorkspaceBinding(); bound {
		sh.syncFilesForBinding(b)
		return
	}
	if sh.wb.projectsState != nil {
		if wsID := strings.TrimSpace(sh.wb.projectsState.ActiveWorkspaceID.Peek()); wsID != "" {
			if ws, env, ok := sh.lookupWorkspaceEnv(wsID); ok {
				sh.syncWorkspaceContextIfChanged(ws, env)
				return
			}
		}
		if projID := strings.TrimSpace(sh.wb.projectsState.ActiveProjectID.Peek()); projID != "" {
			if ws, env, ok := sh.resolveProjectTargetWorkspace(projID); ok {
				sh.syncWorkspaceContextIfChanged(ws, env)
				return
			}
		}
	}
	if !sh.SettingsActive() && sh.ActiveBlankTabID() == "" && sh.ActiveChatTabID() == "" && sh.workspace != nil {
		if activeID := sh.workspace.ActiveTabID(); activeID != "" {
			sh.syncUnboundActiveTerminalFiles(activeID)
		}
	}
}

func (sh *Shell) syncActiveWorkspaceFromBinding(b tabWorkspaceBinding, sessionID string) {
	if sh.wb == nil || sh.wb.projectsState == nil {
		return
	}
	if strings.TrimSpace(b.ProjectID) != "" {
		sh.wb.projectsState.SetActiveProject(b.ProjectID)
	}
	sh.wb.projectsState.SyncActiveBinding(b.WorkspaceID, sessionID)
	sh.syncFilesForBinding(b)
}

func (sh *Shell) syncWorkspaceContext(ws rpcv1.Workspace, env rpcv1.Environment) {
	if sh.wb == nil || strings.TrimSpace(ws.Path) == "" {
		return
	}
	switch env.Kind {
	case coreprojects.EnvKindSSH:
		if target, ok := sh.resolveWorkspaceFilesTarget(ws, env); ok {
			sh.syncRemoteFilesRootAsync(target)
			sh.clearReviewTarget(target.host)
		} else {
			envID := firstNonEmptyString(env.ID, ws.EnvID)
			sh.resetEmptyRemoteContext(wscontract.Host{Kind: wscontract.HostRemote, ID: wscontract.HostID(envID)})
		}
		if sh.wb.projectsState != nil {
			sh.wb.projectsState.Notice.Set(
				sh.Tf(i18n.KeyShellSshWorkspaceSS, projects.EnvBadgeLabel(env), ws.Path),
			)
		}
	case coreprojects.EnvKindWSL:
		if target, ok := sh.resolveWorkspaceFilesTarget(ws, env); ok {
			sh.syncRemoteFilesRootAsync(target)
			sh.setReviewTarget(target.host, target.rootPath)
		} else {
			distro := env.WSLDistro
			if distro == "" {
				distro, _ = coreprojects.ParseWSLEnvID(ws.EnvID)
			}
			sh.resetEmptyWSLContext(distro)
		}
	default:
		_ = sh.SetWorkspaceRoot(context.Background(), ws.Path)
		if sh.usesLiveLocalWorkspace() {
			sh.refreshGitAsync(ws.Path, "")
		}
	}
}

func (sh *Shell) buildWorkspaceTerminalSpec(
	ws rpcv1.Workspace,
	env rpcv1.Environment,
) (termcontract.SessionLaunchSpec, error) {
	switch env.Kind {
	case coreprojects.EnvKindWSL:
		distro := env.WSLDistro
		if distro == "" {
			distro, _ = coreprojects.ParseWSLEnvID(ws.EnvID)
		}
		return termcontract.SessionLaunchSpec{
			Host:      termcontract.HostWSL,
			WSLDistro: distro,
			CWD:       ws.Path,
		}, nil
	case coreprojects.EnvKindSSH:
		if env.SSHConfig == nil {
			return termcontract.SessionLaunchSpec{}, fmt.Errorf("desktop: ssh environment %q missing ssh_config", env.ID)
		}
		cfg := *env.SSHConfig
		var extra []string
		if strings.TrimSpace(cfg.ProxyJump) != "" {
			extra = append(extra, "-J", strings.TrimSpace(cfg.ProxyJump))
		}
		if strings.TrimSpace(cfg.ConfigFile) != "" {
			extra = append(extra, "-F", strings.TrimSpace(cfg.ConfigFile))
		}
		for _, opt := range cfg.SSHOptions {
			if trimmed := strings.TrimSpace(opt); trimmed != "" {
				extra = append(extra, "-o", trimmed)
			}
		}
		return termcontract.SessionLaunchSpec{
			Host: termcontract.HostLocal,
			SSH: &termcontract.SSHSpec{
				Host:         cfg.Host,
				User:         cfg.User,
				Port:         cfg.Port,
				IdentityFile: cfg.IdentityFile,
				RemoteDir:    ws.Path,
				ExtraArgs:    extra,
			},
		}, nil
	default:
		spec := sh.defaultLaunchSpec()
		if clean := strings.TrimSpace(ws.Path); clean != "" {
			spec.CWD = clean
		}
		return spec, nil
	}
}

func (sh *Shell) setTerminalTabBinding(tabID string, b tabWorkspaceBinding) {
	cleanID := strings.TrimSpace(tabID)
	if cleanID == "" {
		return
	}
	sh.mu.Lock()
	if sh.tabWorkspace == nil {
		sh.tabWorkspace = make(map[string]tabWorkspaceBinding)
	}
	sh.tabWorkspace[cleanID] = b
	sh.mu.Unlock()
}

func (sh *Shell) terminalTabBinding(tabID string) (tabWorkspaceBinding, bool) {
	sh.mu.RLock()
	b, ok := sh.tabWorkspace[strings.TrimSpace(tabID)]
	sh.mu.RUnlock()
	return b, ok
}

func (sh *Shell) deleteTerminalTabBinding(tabID string) {
	sh.mu.Lock()
	delete(sh.tabWorkspace, strings.TrimSpace(tabID))
	sh.mu.Unlock()
}

func (sh *Shell) syncChatSessionEnvSignal(sessionID, envID string) {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sess := sh.wb.ade.ChatSession(sessionID)
	if sess == nil || sess.EnvID == nil {
		return
	}
	nextEnv := firstNonEmptyString(envID, coreprojects.EnvLocalID)
	if !sess.HasMountedContext() && sh.uiCtx.Live() == nil {
		if sess.EnvID.Peek() != nextEnv {
			sess.EnvID.Set(nextEnv)
		}
		return
	}
	sh.postChatUI(sess, func() {
		if sess.EnvID.Peek() != nextEnv {
			sess.EnvID.Set(nextEnv)
		}
	})
}

func (sh *Shell) setChatSessionBinding(sessionID string, b tabWorkspaceBinding) {
	cleanID := strings.TrimSpace(sessionID)
	if cleanID == "" {
		return
	}
	sh.mu.Lock()
	if sh.chatBindings == nil {
		sh.chatBindings = make(map[string]tabWorkspaceBinding)
	}
	sh.chatBindings[cleanID] = b
	sh.mu.Unlock()
	sh.syncChatSessionEnvSignal(cleanID, b.EnvID)
}

func (sh *Shell) chatSessionBinding(sessionID string) (tabWorkspaceBinding, bool) {
	sh.mu.RLock()
	b, ok := sh.chatBindings[strings.TrimSpace(sessionID)]
	sh.mu.RUnlock()
	return b, ok
}

func (sh *Shell) deleteChatSessionBinding(sessionID string) {
	cleanID := strings.TrimSpace(sessionID)
	sh.mu.Lock()
	delete(sh.chatBindings, cleanID)
	sh.mu.Unlock()
	if cleanID != "" {
		sh.syncChatSessionEnvSignal(cleanID, coreprojects.EnvLocalID)
	}
}

func (sh *Shell) findTerminalTabForWorkspace(workspaceID string) (string, bool) {
	if sh.workspace == nil || strings.TrimSpace(workspaceID) == "" {
		return "", false
	}
	tabs := sh.workspace.Tabs()
	sh.mu.RLock()
	defer sh.mu.RUnlock()
	for _, tab := range tabs {
		if b, ok := sh.tabWorkspace[tab.ID]; ok && b.WorkspaceID == workspaceID {
			return tab.ID, true
		}
	}
	return "", false
}

func (sh *Shell) findChatTabForWorkspace(workspaceID string) (string, bool) {
	if sh.chatTabs == nil || strings.TrimSpace(workspaceID) == "" {
		return "", false
	}
	for _, entry := range sh.chatTabs.Peek() {
		if entry.WorkspaceID == workspaceID {
			return entry.ID, true
		}
	}
	return "", false
}

func clusterTabsByProject(tabs []kit.TabItem) []kit.TabItem {
	if len(tabs) <= 1 {
		return tabs
	}
	ungrouped := make([]kit.TabItem, 0, len(tabs))
	groupOrder := make([]string, 0, 4)
	byGroup := make(map[string][]kit.TabItem)
	for _, tab := range tabs {
		if strings.TrimSpace(tab.GroupID) == "" {
			ungrouped = append(ungrouped, tab)
			continue
		}
		if _, seen := byGroup[tab.GroupID]; !seen {
			groupOrder = append(groupOrder, tab.GroupID)
		}
		byGroup[tab.GroupID] = append(byGroup[tab.GroupID], tab)
	}
	if len(groupOrder) == 0 {
		return tabs
	}
	out := make([]kit.TabItem, 0, len(tabs))
	out = append(out, ungrouped...)
	for _, gid := range groupOrder {
		out = append(out, byGroup[gid]...)
	}
	return out
}

func workspaceChatTitle(proj rpcv1.Project, ws rpcv1.Workspace, agent string) string {
	wsName := strings.TrimSpace(ws.DisplayName)
	if wsName == "" {
		wsName = strings.TrimSpace(ws.Branch)
	}
	if wsName == "" {
		wsName = projects.CompactPathTail(ws.Path)
	}
	prefix := strings.TrimSpace(proj.DisplayName)
	if prefix != "" && wsName != "" && !strings.EqualFold(prefix, wsName) {
		return prefix + " · " + wsName
	}
	if wsName != "" {
		return wsName
	}
	if prefix != "" {
		return prefix
	}
	return chatui.AgentDisplayName(agent)
}

func normalizeChatAgentID(harness string) string {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "antigravity":
		return "agy"
	default:
		return strings.ToLower(strings.TrimSpace(harness))
	}
}

func harnessCLICommand(harness string) string {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "codex":
		return "codex"
	case "pi":
		return "pi"
	case "claude":
		return "claude"
	case "agy", "antigravity":
		return "agy"
	case "opencode":
		return "opencode"
	case "gemini":
		return "gemini"
	default:
		return ""
	}
}
