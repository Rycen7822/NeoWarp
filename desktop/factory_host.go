package desktop

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	factoryui "github.com/Rycen7822/NeoWarp/desktop/factory"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/review"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const factoryTabID = "factory"

// FactoryEnabled reports whether Settings.FactoryPlugin.Enabled is currently active.
func (sh *Shell) FactoryEnabled() bool {
	if sh == nil || sh.factoryDeactivated.Load() {
		return false
	}
	return sh.Settings().FactoryPlugin.Enabled
}

// FactoryVisible reports whether LeftFactories and PaneFactory should be shown in the shell.
func (sh *Shell) FactoryVisible() bool {
	if sh == nil {
		return false
	}
	return sh.FactoryEnabled() || sh.factoryOnline.Load()
}

// SyncFactoryOnline updates the atomic online mirror and marshals factoryOnlineSig onto the UI thread.
func (sh *Shell) SyncFactoryOnline(online bool) {
	if sh == nil || sh.closed.Load() {
		return
	}
	sh.factoryOnline.Store(online)
	sh.postSurfaceUI(func() {
		if sh.closed.Load() {
			return
		}
		if sh.factoryOnlineSig != nil {
			sh.factoryOnlineSig.Set(sh.factoryOnline.Load())
		}
	})
}

func (sh *Shell) factoryVisibleTracked() bool {
	if sh == nil {
		return false
	}
	if sh.factoryEnabledSig != nil {
		_ = sh.factoryEnabledSig.Get()
	}
	online := sh.factoryOnline.Load()
	if sh.factoryOnlineSig != nil {
		online = sh.factoryOnlineSig.Get() || online
	}
	if sh.factoryDeactivated.Load() {
		return online
	}
	return sh.Settings().FactoryPlugin.Enabled || online
}

// SyncFactoryConfigVisibility reconciles LeftFactories and PaneFactory visibility after settings change.
func (sh *Shell) SyncFactoryConfigVisibility(enabled bool) {
	if sh == nil {
		return
	}
	sh.factoryDeactivated.Store(false)
	if sh.factoryEnabledSig != nil {
		sh.factoryEnabledSig.Set(enabled)
	}
	if !enabled {
		sh.factoryOnline.Store(false)
		if sh.factoryOnlineSig != nil {
			sh.factoryOnlineSig.Set(false)
		}
		sh.dismissFactorySurfaceUI()
		sh.closeFactoryHost()
		sh.bumpChrome()
		return
	}
	sh.ensureFactoryState()
	sh.refreshFactoriesIfConnectedAsync()
	sh.bumpChrome()
}

// SetFactoryPluginEnabled toggles Software Factory visibility cleanly without spawning in basic mode.
func (sh *Shell) SetFactoryPluginEnabled(enabled bool) {
	if sh == nil {
		return
	}
	sh.mutateSettings(func(st *config.Settings) {
		st.FactoryPlugin.Enabled = enabled
	})
	sh.SyncFactoryConfigVisibility(enabled)
}

func (sh *Shell) dismissFactorySurfaceUI() {
	if sh.wb != nil && sh.wb.leftPane != nil && sh.wb.leftPane.Peek() == LeftFactories {
		sh.wb.leftPane.Set(LeftWorkspace)
	}
	sh.CloseFactoryPane()
}

func (sh *Shell) existingFactoryState() *factoryui.State {
	if sh == nil {
		return nil
	}
	sh.factoryMu.Lock()
	st := sh.factoryState
	sh.factoryMu.Unlock()
	return st
}

func (sh *Shell) ensureFactoryState() *factoryui.State {
	if sh == nil {
		return nil
	}
	sh.factoryMu.Lock()
	st := sh.factoryState
	if st == nil {
		st = factoryui.NewState()
		sh.factoryState = st
	}
	sh.factoryMu.Unlock()
	return st
}

// FactoryState returns the Factory UI state when Factory is enabled or already initialized.
func (sh *Shell) FactoryState() *factoryui.State {
	if sh == nil {
		return nil
	}
	if st := sh.existingFactoryState(); st != nil {
		return st
	}
	if !sh.FactoryVisible() {
		return nil
	}
	return sh.ensureFactoryState()
}

func (sh *Shell) closeFactoryHost() {
	if sh == nil {
		return
	}
	sh.factoryLoadedOnce.Store(false)
	sh.factoryMu.Lock()
	st := sh.factoryState
	sh.factoryState = nil
	sh.factoryMu.Unlock()
	if st != nil {
		st.Close()
	}
}

func (sh *Shell) resetFactoryHostState() {
	if sh == nil {
		return
	}
	sh.factoryDeactivated.Store(true)
	sh.factoryOnline.Store(false)
	if sh.factoryEnabledSig != nil {
		sh.factoryEnabledSig.Set(false)
	}
	if sh.factoryOnlineSig != nil {
		sh.factoryOnlineSig.Set(false)
	}
	sh.dismissFactorySurfaceUI()
	sh.closeFactoryHost()
}

// FactoryTabOpen reports whether the Software Factory main page tab is open.
func (sh *Shell) FactoryTabOpen() bool {
	return sh != nil && sh.FactoryVisible() && sh.factoryTabOpen != nil && sh.factoryTabOpen.Peek()
}

// FactoryTabActive reports whether the Software Factory main page is currently focused.
func (sh *Shell) FactoryTabActive() bool {
	return sh.FactoryTabOpen() && sh.factoryTabActive != nil && sh.factoryTabActive.Peek()
}

func (sh *Shell) isFactoryTabVisibleTracked() bool {
	if sh == nil || !sh.factoryVisibleTracked() {
		return false
	}
	open := sh.factoryTabOpen != nil && sh.factoryTabOpen.Get()
	active := sh.factoryTabActive != nil && sh.factoryTabActive.Get()
	return open && active
}

func (sh *Shell) clearFactoryTabActive() {
	if sh != nil && sh.factoryTabActive != nil && sh.factoryTabActive.Peek() {
		sh.factoryTabActive.Set(false)
	}
}

func (sh *Shell) factoryTabTitle() string {
	fallback := sh.T(i18n.KeyFactoryTitle)
	st := sh.existingFactoryState()
	if st == nil {
		return fallback
	}
	selID := strings.TrimSpace(st.SelectedFactoryID.Get())
	if selID == "" {
		return fallback
	}
	for _, it := range st.Factories.Get() {
		if it.ID == selID {
			return firstNonEmptyString(it.Name, fallback)
		}
	}
	return fallback
}

// ActivateFactoryTab focuses the Software Factory main page when its tab is open.
func (sh *Shell) ActivateFactoryTab() bool {
	if !sh.FactoryTabOpen() {
		return false
	}
	return sh.OpenFactoryPane("") != nil
}

// OpenFactoryPane opens the Software Factory as a main workspace page and selects factoryID when non-empty.
func (sh *Shell) OpenFactoryPane(factoryID string) *factoryui.State {
	if sh == nil || !sh.FactoryVisible() {
		return nil
	}
	st := sh.ensureFactoryState()
	if fid := strings.TrimSpace(factoryID); fid != "" {
		st.SelectedFactoryID.Set(fid)
	}
	sh.settingsState.Active.Set(false)
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.activeBlankTab != nil {
		sh.activeBlankTab.Set("")
	}
	sh.clearProjectSidebarSelection()
	if sh.inspector != nil && (sh.inspector.Peek() == PaneFactory || sh.inspector.Peek() == PaneBotHome) {
		sh.inspector.Set(PaneEditor)
		if sh.mode != nil && sh.mode.Peek() == ModeSplit {
			sh.SetMode(ModeTerminal)
		}
	}
	if sh.factoryTabOpen != nil {
		sh.factoryTabOpen.Set(true)
	}
	if sh.factoryTabActive != nil {
		sh.factoryTabActive.Set(true)
	}
	sh.insertTabInOrder(factoryTabID, "")
	if sh.workspace != nil && !sh.isSplitTerminalVisible() {
		sh.workspace.DetachActiveTab()
	}
	sh.syncActiveContextFromCurrentTab(false)
	sh.syncFindActivePane()
	sh.syncBotHomeOpenIndicators()
	sh.bumpTabs()
	sh.refreshFactoriesIfConnectedAsync()
	return st
}

// OpenFactoryPaneWithDir opens the Software Factory main page and stores the preferred split direction.
func (sh *Shell) OpenFactoryPaneWithDir(factoryID string, dir termcontract.SplitDirection) *factoryui.State {
	if sh == nil || !sh.FactoryVisible() {
		return nil
	}
	if sh.splitDir != nil && isValidSplitDir(dir) {
		sh.splitDir.Set(dir)
	}
	return sh.OpenFactoryPane(factoryID)
}

// CloseFactoryPane closes the Software Factory main page tab and focuses an adjacent tab.
func (sh *Shell) CloseFactoryPane() {
	if sh == nil {
		return
	}
	wasOpen := sh.factoryTabOpen != nil && sh.factoryTabOpen.Peek()
	wasActive := sh.factoryTabActive != nil && sh.factoryTabActive.Peek()
	if sh.factoryTabActive != nil {
		sh.factoryTabActive.Set(false)
	}
	if sh.factoryTabOpen != nil {
		sh.factoryTabOpen.Set(false)
	}
	removedIdx := sh.removeTabFromOrder(factoryTabID)
	if sh.inspector != nil && sh.inspector.Peek() == PaneFactory {
		sh.inspector.Set(PaneEditor)
		if sh.mode != nil && sh.mode.Peek() == ModeSplit {
			sh.SetMode(ModeTerminal)
		}
	}
	if wasActive {
		sh.activateAdjacentAfterClose(removedIdx)
		sh.ensureBlankTabIfEmpty()
	}
	if wasOpen || wasActive {
		sh.syncActiveContextFromCurrentTab(false)
		sh.syncBotHomeOpenIndicators()
		sh.bumpTabs()
	}
}

// OpenFactoryStageChat opens a stage's live neowarp-agent session in native desktop/chat alongside PaneFactory.
func (sh *Shell) OpenFactoryStageChat(sessionID, title string) *chatui.SessionState {
	if sh == nil || sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	cleanSess := strings.TrimSpace(sessionID)
	if cleanSess == "" {
		return nil
	}
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = sh.T(i18n.KeyFactoryTitle) + " · " + cleanSess
	}
	tabID := chatTabPrefix + cleanSess
	sess := sh.openConfiguredChatSessionWithOptions(cleanSess, cleanTitle, chatOpenOptions{SkipProbe: true})
	if sess == nil {
		return nil
	}
	if cleanTitle != "" {
		sess.Title.Set(cleanTitle)
	}
	if sh.wb.ade.DaemonConnected() {
		if len(sess.Rows.Peek()) == 0 {
			go sh.hydrateChatHistoryAsync(sess)
		} else {
			sh.subscribeChatSessionAsync(sess)
		}
	}
	entries := sh.chatTabs.Peek()
	if existing, idx, exists := findChatTab(entries, tabID); !exists {
		next := append([]chatTabEntry(nil), entries...)
		next = append(next, chatTabEntry{ID: tabID, SessionID: cleanSess, Title: cleanTitle})
		sh.chatTabs.Set(next)
		sh.insertTabInOrder(tabID, "")
		sh.bumpTabs()
	} else if existing.Title != cleanTitle && cleanTitle != "" {
		next := append([]chatTabEntry(nil), entries...)
		next[idx].Title = cleanTitle
		sh.chatTabs.Set(next)
		sh.bumpTabs()
	}
	sh.ActivateChatTab(tabID)
	return sess
}

// OpenFactoryStageDiff targets worktreeDir and baseRef in desktop/review and opens the Option-C Diff sidebar.
func (sh *Shell) OpenFactoryStageDiff(worktreeDir, baseRef string) {
	if sh == nil || sh.wb == nil || sh.wb.reviewState == nil {
		return
	}
	root := strings.TrimSpace(worktreeDir)
	if root == "" {
		root = sh.activeWorkspaceRoot()
	}
	if root != "" {
		sh.setReviewTarget(workspace.Host{Kind: workspace.HostLocal, ID: "local"}, root)
	}
	if ref := strings.TrimSpace(baseRef); ref != "" {
		sh.wb.reviewState.SetComparisonMode(review.CompareMergeBase, ref)
	}
	sh.settingsState.Active.Set(false)
	sh.OpenRightSidebar(RightDiff)
	if root != "" {
		sh.runGitRefresh(root, "", true)
	}
}

// PinFactoryBoardSummary pins a read-only OpenUI Factory card to desktop/boards (inheriting Feishu CardKit sync).
func (sh *Shell) PinFactoryBoardSummary(factoryID, title, subtitle, openUISource string) {
	if sh == nil || sh.closed.Load() {
		return
	}
	fid := strings.TrimSpace(factoryID)
	src := strings.TrimSpace(openUISource)
	if src == "" {
		if st := sh.existingFactoryState(); st != nil {
			snap := st.CaptureSnapshot()
			item := factoryui.FactoryItem{ID: fid, Name: title}
			if snap.SelectedFactory != nil {
				item = *snap.SelectedFactory
			}
			src = factoryui.BuildFactoryBoardSummary(factoryui.BoardSummaryInput{
				Factory: item,
				Run:     snap.ActiveRun,
				Quotas:  snap.Quotas,
				Brake:   snap.Brake,
				PRWatch: snap.PRWatch,
			}, sh.Tokens())
		}
	}
	if src == "" {
		return
	}
	cleanTitle := firstNonEmptyString(title, fid, sh.T(i18n.KeyFactoryBoardSummaryTitle))
	cleanSub := firstNonEmptyString(subtitle, sh.T(i18n.KeyFactoryBoardSummarySubtitle))
	boardID := "factory-" + firstNonEmptyString(fid, "summary")

	sh.livestreamSuspended.Store(false)
	if sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.DaemonConnected() {
		deactGen := sh.surfaceDeactGen.Load()
		go func() {
			ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
			defer cancel()
			pinned, err := sh.wb.ade.PinBoard(ctx, BoardPinRequest{
				ID:           boardID,
				Title:        cleanTitle,
				Subtitle:     cleanSub,
				OpenUISource: src,
			})
			if sh.surfaceDeactGen.Load() != deactGen {
				return
			}
			if err != nil {
				sh.postSurfaceUIForGen(deactGen, func() {
					sh.upsertBoardRecordUI(bothome.BoardRecord{
						ID:           boardID,
						Title:        cleanTitle,
						Subtitle:     cleanSub,
						OpenUISource: src,
					})
					sh.SetRightBoardOpen(true)
				})
				return
			}
			sh.postSurfaceUIForGen(deactGen, func() {
				sh.upsertBoardRecordUI(pinned)
				sh.SetRightBoardOpen(true)
			})
		}()
		return
	}

	sh.upsertBoardRecordUI(bothome.BoardRecord{
		ID:           boardID,
		Title:        cleanTitle,
		Subtitle:     cleanSub,
		OpenUISource: src,
	})
	sh.SetRightBoardOpen(true)
}

func (sh *Shell) renderFactorySidebarPanel(tokens kit.Tokens, onCollapse func()) {
	st := sh.ensureFactoryState()
	factoryui.RenderSidebar(factoryui.SidebarProps{
		Tokens:     tokens,
		State:      st,
		Actions:    sh.factoryActions(),
		OnCollapse: onCollapse,
		ActiveSurface: func() bool {
			return sh.isFactoryTabVisibleTracked() && !sh.settingsState.IsVisible()
		},
	})
}

func (sh *Shell) renderFactoryPane(tokens kit.Tokens) {
	st := sh.ensureFactoryState()
	factoryui.RenderPane(factoryui.PaneProps{
		Tokens:  tokens,
		State:   st,
		Actions: sh.factoryActions(),
	})
}

func (sh *Shell) renderFactoryOverlays(tokens kit.Tokens) {
	ui.Show(func() bool {
		if !sh.factoryVisibleTracked() {
			return false
		}
		paneMounted := sh.isFactoryTabVisibleTracked() && !sh.settingsState.IsVisible()
		return !paneMounted
	}, func() {
		st := sh.ensureFactoryState()
		if st == nil {
			return
		}
		factoryui.RenderOverlays(tokens, st, sh.factoryActions())
	})
}

func (sh *Shell) factoryLocalProjectOptions() ([]factoryui.ProjectOption, int) {
	if sh == nil || sh.wb == nil || sh.wb.projectsState == nil {
		return nil, 0
	}
	cat := sh.wb.projectsState.Catalog.Peek()
	if len(cat.Projects) == 0 {
		return nil, 0
	}
	localEnvIDs := map[string]bool{"local": true, "": true}
	for _, env := range cat.Environments {
		if strings.EqualFold(env.Kind, "local") {
			localEnvIDs[env.ID] = true
		}
	}
	pathByProj := make(map[string]string, len(cat.Projects))
	for _, hs := range cat.HostSetups {
		if localEnvIDs[hs.EnvID] && strings.TrimSpace(hs.RootPath) != "" && pathByProj[hs.ProjectID] == "" {
			pathByProj[hs.ProjectID] = strings.TrimSpace(hs.RootPath)
		}
	}
	for _, ws := range cat.Workspaces {
		if ws.ArchivedAt != nil || !localEnvIDs[ws.EnvID] || strings.TrimSpace(ws.Path) == "" {
			continue
		}
		if ws.IsMain || pathByProj[ws.ProjectID] == "" {
			pathByProj[ws.ProjectID] = strings.TrimSpace(ws.Path)
		}
	}
	out := make([]factoryui.ProjectOption, 0, len(cat.Projects))
	skippedRemote := 0
	for _, pr := range cat.Projects {
		if pr.HiddenAt != nil {
			continue
		}
		mainPath := pathByProj[pr.ID]
		if mainPath == "" {
			skippedRemote++
			continue
		}
		projName := firstNonEmptyString(pr.DisplayName, filepath.Base(mainPath))
		seenPaths := map[string]bool{strings.ToLower(filepath.Clean(mainPath)): true}
		out = append(out, factoryui.ProjectOption{
			ID:   pr.ID,
			Name: projName,
			Path: mainPath,
		})
		for _, ws := range cat.Workspaces {
			if ws.ProjectID != pr.ID || ws.ArchivedAt != nil || ws.IsMain || !localEnvIDs[ws.EnvID] {
				continue
			}
			wsPath := strings.TrimSpace(ws.Path)
			if wsPath == "" {
				continue
			}
			norm := strings.ToLower(filepath.Clean(wsPath))
			if seenPaths[norm] {
				continue
			}
			seenPaths[norm] = true
			wtLabel := firstNonEmptyString(ws.DisplayName, ws.Branch, filepath.Base(wsPath))
			out = append(out, factoryui.ProjectOption{
				ID:   "ws:" + ws.ID,
				Name: projName + " · " + wtLabel,
				Path: wsPath,
			})
		}
	}
	return out, skippedRemote
}

func (sh *Shell) openFactoryRegisterModal(edit *factoryui.FactoryItem) {
	if sh == nil {
		return
	}
	st := sh.ensureFactoryState()
	projects, skippedRemote := sh.factoryLocalProjectOptions()
	modal := &factoryui.RegisterModalState{
		DefaultRootDir:     sh.activeWorkspaceRoot(),
		DefaultAgent:       sh.Settings().EffectiveChatDefaultAgent(),
		SkippedRemoteCount: skippedRemote,
		Projects:           projects,
	}
	if edit != nil {
		modal.EditFactoryID = edit.ID
		modal.DefaultName = edit.Name
		modal.DefaultRootDir = firstNonEmptyString(edit.RootDir, modal.DefaultRootDir)
		modal.DefaultIssuePrefix = edit.IssuePrefix
	}
	st.RegisterModal.Set(modal)
}

func (sh *Shell) factoryActions() factoryui.Actions {
	return factoryui.Actions{
		OnSelectFactory: func(factoryID string) {
			sh.OpenFactoryPane(factoryID)
			sh.refreshFactoryDetailAsync(factoryID)
		},
		OnOpenRegisterModal: func(edit *factoryui.FactoryItem) {
			sh.openFactoryRegisterModal(edit)
		},
		OnRegisterFactory: func(name, rootDir, issuePrefix string) {
			sh.saveFactoryAsync(factoryui.RegisterRequest{
				Name:        name,
				RootDir:     rootDir,
				IssuePrefix: issuePrefix,
			}, nil)
		},
		OnSaveFactory: func(req factoryui.RegisterRequest, done func(error)) {
			sh.saveFactoryAsync(req, done)
		},
		OnDeleteFactory: func(factoryID string) {
			sh.deleteFactoryAsync(factoryID)
		},
		OnOpenConfig: func(_, rootDir string) {
			sh.openFactoryConfigPreview(rootDir)
		},
		OnBrowseFolder: func(currentDir string, onPicked func(path string)) {
			sh.browseFactoryFolder(currentDir, onPicked)
		},
		OnDetectAgents: detectInstalledStarterAgents,
		OnCompileFactory: func(factoryID, rootDir string) {
			sh.compileFactoryAsync(factoryID, rootDir)
		},
		OnStartRun: func(factoryID string) {
			sh.launchFactoryRunAsync(factoryui.LaunchRunRequest{FactoryID: factoryID}, nil)
		},
		OnLaunchRun: func(req factoryui.LaunchRunRequest, done func(error)) {
			sh.launchFactoryRunAsync(req, done)
		},
		OnSelectRun: func(runID string) {
			sh.loadFactoryRunDetailAsync(runID)
		},
		OnPauseRun: func(runID string) {
			sh.controlFactoryRunAsync("pause", "", runID)
		},
		OnResumeRun: func(runID string) {
			sh.controlFactoryRunAsync("resume", "", runID)
		},
		OnCancelRun: func(runID string) {
			fid := ""
			if st := sh.existingFactoryState(); st != nil {
				fid = st.SelectedFactoryID.Peek()
			}
			sh.controlFactoryRunAsync("cancel", fid, runID)
		},
		OnRefresh: func() {
			sh.refreshFactoriesIfConnectedAsync()
			sh.SyncFactoryApprovalsAsync()
		},
		OnOpenApprovals: func(_ string) {
			sh.OpenApprovalsPane()
		},
		OnEmergencyStop: func(factoryID, reason string) {
			sh.triggerFactoryEmergencyStopAsync(factoryID, reason)
		},
		OnEmergencyResume: func(factoryID string) {
			sh.triggerFactoryEmergencyResumeAsync(factoryID)
		},
		OnResetBrake: func(factoryID string) {
			sh.resetFactoryBrakeAsync(factoryID)
		},
		OnPinToBoard: func(factoryID, title, subtitle, openUISource string) {
			sh.PinFactoryBoardSummary(factoryID, title, subtitle, openUISource)
			if st := sh.existingFactoryState(); st != nil {
				st.Notice.Set(sh.T(i18n.KeyFactoryPinnedNotice))
			}
		},
		OnOpenStageChat: func(stage factoryui.StageRunView) {
			sessID := firstNonEmptyString(stage.ConversationID, "factory-"+stage.StageRunID, "factory-stage-"+stage.StageKey)
			title := firstNonEmptyString(stage.StageKey, stage.StageRunID)
			sh.OpenFactoryStageChat(sessID, title)
		},
		OnOpenStageDiff: func(stage factoryui.StageRunView) {
			worktreeDir := strings.TrimSpace(stage.WorkspacePath)
			if worktreeDir == "" {
				if st := sh.existingFactoryState(); st != nil {
					snap := st.CaptureSnapshot()
					if snap.SelectedFactory != nil {
						worktreeDir = strings.TrimSpace(snap.SelectedFactory.RootDir)
					}
				}
			}
			if worktreeDir == "" {
				worktreeDir = sh.activeWorkspaceRoot()
			}
			sh.OpenFactoryStageDiff(worktreeDir, stage.GitCommitSHA)
		},
		OnLoadStageLogs: func(factoryID, stageRunID string) {
			sh.loadFactoryStageLogsAsync(factoryID, stageRunID)
		},
		OnForkStage: func(runID, stageRunID, _ string) {
			sh.forkOrRewindFactoryRunAsync(false, runID, stageRunID)
		},
		OnRewindStage: func(runID, stageRunID, _ string) {
			sh.forkOrRewindFactoryRunAsync(true, runID, stageRunID)
		},
		OnOpenSettings: func() {
			sh.OpenSettings()
		},
	}
}

func (sh *Shell) hasPersistedFactoryDataOnDisk() bool {
	dir := strings.TrimSpace(sh.cfg.DataDir)
	if dir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, "factory", "control.db"))
	return err == nil && !info.IsDir()
}

func (sh *Shell) maybeLoadFactoriesAsync() {
	if sh == nil || sh.closed.Load() || !sh.FactoryEnabled() || sh.factoryLoadedOnce.Load() {
		return
	}
	if cli := sh.factoryRPCClient(); cli != nil {
		sh.refreshFactoriesWithClientAsync(cli)
		return
	}
	if !sh.hasPersistedFactoryDataOnDisk() {
		return
	}
	if sh.wb != nil && sh.wb.ade != nil && sh.wb.ade.BotsEnabled() {
		return
	}
	if !sh.factoryLoadInFlight.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer sh.factoryLoadInFlight.Store(false)
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		cli, err := sh.ensureFactoryRPCClient(ctx)
		if err != nil {
			return
		}
		sh.refreshFactoriesWithClientAsync(cli)
	}()
}

func (sh *Shell) refreshFactoriesIfConnectedAsync() {
	cli := sh.factoryRPCClient()
	if cli == nil {
		return
	}
	sh.refreshFactoriesWithClientAsync(cli)
}

func (sh *Shell) refreshFactoriesWithClientAsync(cli *FactoryRPCClient) {
	if sh == nil || sh.closed.Load() || cli == nil {
		return
	}
	st := sh.ensureFactoryState()
	gen := st.NextFactoryGen()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		statusRes, sErr := cli.Status(ctx)
		if sErr == nil {
			st.PostUpdate(func(s *factoryui.State) {
				s.PluginConnected.Set(statusRes.Running)
				s.PluginState.Set(factoryv1.ConnectionState(firstNonEmptyString(statusRes.State, string(factoryv1.StateDisconnected))))
			})
			sh.SyncFactoryOnline(statusRes.Running)
		}
		items, err := cli.ListFactories(ctx)
		if err != nil {
			sh.factoryLoadedOnce.Store(false)
			if !isFactoryRPCUnavailable(err) {
				st.PostUpdate(func(s *factoryui.State) {
					if s.IsFactoryGenCurrent(gen) {
						s.ErrorBanner.Set(err.Error())
					}
				})
			}
			return
		}
		sh.factoryLoadedOnce.Store(true)
		st.PostUpdate(func(s *factoryui.State) {
			if !s.ApplyFactoriesSnapshot(gen, items) {
				return
			}
			s.ErrorBanner.Set("")
			if fid := s.SelectedFactoryID.Peek(); fid != "" {
				sh.refreshFactoryDetailWithClientAsync(cli, fid, gen)
			}
		})
	}()
}

func (sh *Shell) refreshFactoryDetailAsync(factoryID string) {
	cli := sh.factoryRPCClient()
	if cli == nil || strings.TrimSpace(factoryID) == "" {
		return
	}
	st := sh.ensureFactoryState()
	gen := st.NextFactoryGen()
	sh.refreshFactoryDetailWithClientAsync(cli, factoryID, gen)
}

func (sh *Shell) isFactorySurfaceVisible() bool {
	if sh == nil || sh.closed.Load() {
		return false
	}
	if sh.FactoryTabActive() {
		return true
	}
	if !sh.FactoryVisible() || sh.wb == nil || sh.wb.leftSidebar == nil || !sh.wb.leftSidebar.IsOpen() {
		return false
	}
	if sh.wb.leftPane != nil && sh.wb.leftPane.Peek() == LeftFiles {
		return false
	}
	return sh.wb.factoriesCollapsed == nil || !sh.wb.factoriesCollapsed.Peek()
}

func applyFactoryBrakeSnapshot(s *factoryui.State, gen uint64, fid string, brake factoryui.BrakeView) {
	if !brake.EmergencyStopped {
		for _, item := range s.Factories.Peek() {
			if item.ID == fid && item.EmergencyStopped {
				brake.EmergencyStopped = true
				break
			}
		}
	}
	s.ApplyBrakeSnapshot(gen, brake)
}

func (sh *Shell) postVisibleFactoryEvent(fn func(cli *FactoryRPCClient, s *factoryui.State)) {
	if sh == nil || sh.closed.Load() {
		return
	}
	if sh.windowPausedAtomic.Load() {
		sh.factoryRefreshDirty.Store(true)
		return
	}
	cli := sh.factoryRPCClient()
	st := sh.existingFactoryState()
	if cli == nil || st == nil {
		return
	}
	st.PostUpdate(func(s *factoryui.State) {
		if sh.windowPausedAtomic.Load() {
			sh.factoryRefreshDirty.Store(true)
			return
		}
		if !sh.isFactorySurfaceVisible() {
			return
		}
		fn(cli, s)
	})
}

func (sh *Shell) refreshFactoryDetailWithClientAsync(cli *FactoryRPCClient, factoryID string, gen uint64) {
	fid := strings.TrimSpace(factoryID)
	if sh == nil || sh.closed.Load() || cli == nil || fid == "" {
		return
	}
	st := sh.ensureFactoryState()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		var (
			facItem   factoryui.FactoryItem
			fErr      error
			runs      []factoryui.RunSummary
			rErr      error
			scopes    []factoryv1.QuotaScopeUsage
			qErr      error
			brake     factoryui.BrakeView
			bErr      error
			prSummary factoryui.PRWatchSummary
			pErr      error
			approvals []factoryv1.ApprovalRecord
			aErr      error
		)
		var wg sync.WaitGroup
		wg.Go(func() { facItem, fErr = cli.GetFactory(ctx, fid) })
		wg.Go(func() { runs, rErr = cli.ListRuns(ctx, fid, "", 30) })
		wg.Go(func() { scopes, qErr = cli.QuotaSummary(ctx, factoryv1.QuotaSummaryParams{FactoryID: fid}) })
		wg.Go(func() { brake, bErr = cli.BrakeStatus(ctx, fid) })
		wg.Go(func() { prSummary, pErr = cli.ListPRWatchSummary(ctx, fid) })
		wg.Go(func() {
			approvals, aErr = cli.ListApprovals(ctx, factoryv1.ApprovalListParams{FactoryID: fid, Status: "pending"})
		})
		wg.Wait()
		st.PostUpdate(func(s *factoryui.State) {
			if !s.IsFactoryGenCurrent(gen) {
				return
			}
			if sel := strings.TrimSpace(s.SelectedFactoryID.Peek()); sel != "" && sel != fid {
				return
			}
			if fErr == nil {
				s.ApplyPreviewBlueprint(facItem.LatestBlueprintSnapshot)
			}
			if rErr == nil {
				s.ApplyRunsSnapshot(gen, runs)
				if rid := s.SelectedRunID.Peek(); rid != "" {
					sh.loadFactoryRunDetailWithClientAsync(cli, rid)
				}
			}
			if qErr == nil {
				s.ApplyQuotaSnapshot(gen, scopes)
			}
			if bErr == nil {
				applyFactoryBrakeSnapshot(s, gen, fid, brake)
			}
			if pErr == nil {
				s.PRWatch.Set(prSummary)
			}
			if aErr == nil {
				s.ApplyPendingApprovalsSnapshot(gen, approvals)
			}
		})
	}()
}

func (sh *Shell) refreshFactoryListOnlyWithClientAsync(cli *FactoryRPCClient) {
	if sh == nil || sh.closed.Load() || cli == nil {
		return
	}
	st := sh.existingFactoryState()
	if st == nil {
		return
	}
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		items, err := cli.ListFactories(ctx)
		if err != nil {
			return
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.Factories.Set(items)
		})
	}()
}

func (sh *Shell) refreshFactoryRunEventAsync(factoryID, runID string) {
	evFID := strings.TrimSpace(factoryID)
	evRunID := strings.TrimSpace(runID)
	sh.postVisibleFactoryEvent(func(cli *FactoryRPCClient, s *factoryui.State) {
		selFID := strings.TrimSpace(s.SelectedFactoryID.Peek())
		selRunID := strings.TrimSpace(s.SelectedRunID.Peek())
		if evFID != "" && selFID != "" && evFID != selFID {
			sh.refreshFactoryListOnlyWithClientAsync(cli)
			return
		}
		targetFID := firstNonEmptyString(selFID, evFID)
		if targetFID != "" {
			sh.refreshFactoryDetailAsync(targetFID)
		}
		if evRunID != "" && (selRunID == "" || (targetFID == "" && evRunID == selRunID)) {
			sh.loadFactoryRunDetailWithClientAsync(cli, evRunID)
		}
	})
}

func (sh *Shell) refreshFactoryTelemetryAsync(factoryID string) {
	evFID := strings.TrimSpace(factoryID)
	if evFID == "" {
		return
	}
	sh.postVisibleFactoryEvent(func(cli *FactoryRPCClient, s *factoryui.State) {
		selFID := strings.TrimSpace(s.SelectedFactoryID.Peek())
		if selFID != "" && selFID != evFID {
			sh.refreshFactoryListOnlyWithClientAsync(cli)
			return
		}
		st := s
		gen := st.NextFactoryGen()
		go func() {
			ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
			defer cancel()
			var (
				scopes []factoryv1.QuotaScopeUsage
				qErr   error
				brake  factoryui.BrakeView
				bErr   error
			)
			var wg sync.WaitGroup
			wg.Go(func() { scopes, qErr = cli.QuotaSummary(ctx, factoryv1.QuotaSummaryParams{FactoryID: evFID}) })
			wg.Go(func() { brake, bErr = cli.BrakeStatus(ctx, evFID) })
			wg.Wait()
			st.PostUpdate(func(cur *factoryui.State) {
				if curSel := strings.TrimSpace(cur.SelectedFactoryID.Peek()); curSel != "" && curSel != evFID {
					return
				}
				if qErr == nil {
					cur.ApplyQuotaSnapshot(gen, scopes)
				}
				if bErr == nil {
					applyFactoryBrakeSnapshot(cur, gen, evFID, brake)
				}
			})
		}()
	})
}

func (sh *Shell) loadFactoryRunDetailAsync(runID string) {
	cli := sh.factoryRPCClient()
	if cli == nil {
		return
	}
	sh.loadFactoryRunDetailWithClientAsync(cli, runID)
}

func (sh *Shell) loadFactoryRunDetailWithClientAsync(cli *FactoryRPCClient, runID string) {
	rid := strings.TrimSpace(runID)
	if sh == nil || sh.closed.Load() || cli == nil || rid == "" {
		return
	}
	st := sh.ensureFactoryState()
	gen := st.NextRunGen()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(8 * time.Second)
		defer cancel()
		detail, err := cli.GetRun(ctx, rid)
		if err != nil {
			if !isFactoryRPCUnavailable(err) {
				st.PostUpdate(func(s *factoryui.State) {
					if s.IsRunGenCurrent(gen) {
						s.ErrorBanner.Set(err.Error())
					}
				})
			}
			return
		}
		st.PostUpdate(func(s *factoryui.State) {
			if curRun := strings.TrimSpace(s.SelectedRunID.Peek()); curRun != "" && curRun != rid {
				return
			}
			s.ApplyRunDetailSnapshot(gen, &detail)
		})
	}()
}

func (sh *Shell) runFactoryActionAsync(timeout time.Duration, fn func(context.Context, *FactoryRPCClient, *factoryui.State) error) {
	st := sh.ensureFactoryState()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(timeout)
		defer cancel()
		cli, err := sh.ensureFactoryRPCClient(ctx)
		if err == nil {
			err = fn(ctx, cli, st)
		}
		if err != nil {
			st.PostUpdate(func(s *factoryui.State) { s.ErrorBanner.Set(err.Error()) })
		}
	}()
}

func detectInstalledStarterAgents() map[string]bool {
	bins := map[string][]string{
		"antigravity": {"agy", "antigravity"},
		"codex":       {"codex"},
		"claude":      {"claude"},
		"pi":          {"pi"},
	}
	res := make(map[string]bool, len(bins))
	for id, names := range bins {
		for _, bin := range names {
			if _, err := exec.LookPath(bin); err == nil {
				res[id] = true
				break
			}
		}
	}
	return res
}

func (sh *Shell) browseFactoryFolder(currentDir string, onPicked func(path string)) {
	if sh == nil || onPicked == nil {
		return
	}
	win := sh.win
	defaultDir := firstNonEmptyString(currentDir, sh.activeWorkspaceRoot())
	dlgTitle := sh.T(i18n.KeyShellSelectProjectFolder)
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      win,
			Title:       dlgTitle,
			DefaultPath: defaultDir,
			Directory:   true,
		})
		if err != nil || len(paths) == 0 {
			return
		}
		picked := strings.TrimSpace(paths[0])
		if picked == "" {
			return
		}
		sh.postUI(func() {
			onPicked(picked)
		})
	}()
}

func (sh *Shell) openFactoryConfigPreview(rootDir string) {
	clean := strings.TrimSpace(rootDir)
	if sh == nil || clean == "" {
		return
	}
	cfgPath := filepath.Join(clean, "factory.yaml")
	if err := sh.OpenPreviewPath(context.Background(), cfgPath, clean); err != nil {
		if st := sh.existingFactoryState(); st != nil {
			st.ErrorBanner.Set(err.Error())
		}
	}
}

func (sh *Shell) localFactoryGitService() *wsgit.Service {
	if sh != nil && sh.wb != nil {
		if svc, ok := sh.wb.gitService.(*wsgit.Service); ok && svc != nil && svc.Host().Kind == workspace.HostLocal {
			return svc
		}
	}
	return wsgit.NewLocalService()
}

func (sh *Shell) provisionFactoryWorktree(
	ctx context.Context,
	req factoryui.RegisterRequest,
) (repoRoot, wtDir, branch string, err error) {
	gitSvc := sh.localFactoryGitService()
	sourceDir := strings.TrimSpace(req.RootDir)
	repoRoot, err = gitSvc.ResolveRepoRoot(ctx, sourceDir)
	if err != nil {
		return "", "", "", fmt.Errorf("%s: %w", sh.T(i18n.KeyFactoryWorktreeErrNotGit), err)
	}
	targetDir := strings.TrimSpace(req.WorktreeDir)
	wtStatus := factoryui.InspectWorktreeTarget(repoRoot, targetDir)
	if wtStatus.SameAsRepo {
		return "", "", "", fmt.Errorf("%s", sh.T(i18n.KeyFactoryWorktreeErrSameAsRepo))
	}
	if !wtStatus.Valid {
		return "", "", "", fmt.Errorf("%s", sh.T(i18n.KeyFactoryWorktreeErrInvalidDir))
	}
	branch = strings.TrimSpace(req.WorktreeBranch)
	if branch == "" {
		return "", "", "", fmt.Errorf("%s", sh.T(i18n.KeyFactoryWorktreeErrBranchRequired))
	}
	if err := wsgit.ValidateRef(branch); err != nil {
		return "", "", "", err
	}
	baseRef := strings.TrimSpace(req.WorktreeBase)
	if baseRef != "" {
		if err := wsgit.ValidateRef(baseRef); err != nil {
			return "", "", "", err
		}
	}
	cleanTarget := filepath.Clean(targetDir)
	if err := os.MkdirAll(filepath.Dir(cleanTarget), 0o755); err != nil {
		return "", "", "", fmt.Errorf("create worktree parent directory: %w", err)
	}
	info, err := gitSvc.AddWorktree(ctx, repoRoot, wsgit.AddWorktreeOptions{
		Path:         cleanTarget,
		Branch:       branch,
		BaseRef:      baseRef,
		CreateBranch: true,
	})
	if err != nil {
		return "", "", "", err
	}
	return repoRoot, firstNonEmptyString(info.Path, cleanTarget), branch, nil
}

func (sh *Shell) rollbackFactoryWorktree(repoRoot, wtDir, branch string) {
	if repoRoot == "" || wtDir == "" {
		return
	}
	rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	gitSvc := sh.localFactoryGitService()
	if err := gitSvc.RemoveWorktree(rbCtx, repoRoot, wtDir, true); err != nil {
		_ = os.RemoveAll(wtDir)
	}
	if strings.TrimSpace(branch) != "" {
		_ = gitSvc.DeleteBranch(rbCtx, repoRoot, branch, true)
	}
}

func (sh *Shell) saveFactoryAsync(req factoryui.RegisterRequest, done func(error)) {
	st := sh.ensureFactoryState()
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(25 * time.Second)
		defer cancel()

		rootDir := strings.TrimSpace(req.RootDir)
		name := strings.TrimSpace(req.Name)
		createdWT := false
		wtRepoRoot := ""
		wtBranch := ""
		if req.CreateWorktree && strings.TrimSpace(req.FactoryID) == "" {
			var wtErr error
			wtRepoRoot, rootDir, wtBranch, wtErr = sh.provisionFactoryWorktree(ctx, req)
			if wtErr != nil {
				sh.finishFactoryModalCall(st, done, wtErr)
				return
			}
			createdWT = true
		}

		failWithRollback := func(err error) {
			if createdWT {
				sh.rollbackFactoryWorktree(wtRepoRoot, rootDir, wtBranch)
			}
			sh.finishFactoryModalCall(st, done, err)
		}

		if req.InitStarter {
			if _, err := factoryui.WriteStarterFactoryFilesWithOptions(
				rootDir,
				name,
				req.TemplateID,
				req.AgentID,
				i18n.NormalizeLocale(string(sh.Settings().Locale)),
			); err != nil {
				failWithRollback(err)
				return
			}
		}

		cli, err := sh.ensureFactoryRPCClient(ctx)
		if err != nil {
			failWithRollback(err)
			return
		}

		item, err := cli.Register(ctx, FactoryRegisterRequest{
			FactoryID:   strings.TrimSpace(req.FactoryID),
			Name:        name,
			RootDir:     rootDir,
			IssuePrefix: strings.TrimSpace(req.IssuePrefix),
		})
		if err != nil {
			failWithRollback(err)
			return
		}

		var (
			compileRes FactoryCompileResult
			compileErr error
		)
		if rootDir != "" && factoryui.InspectFactoryDir(rootDir).HasFactoryYAML {
			compileRes, compileErr = cli.Compile(ctx, item.ID, rootDir)
		}

		if createdWT {
			sh.maybeLoadProjectsCatalogAsync(true)
		}

		st.PostUpdate(func(s *factoryui.State) {
			s.SelectedFactoryID.Set(item.ID)
			if compileErr == nil && len(compileRes.BlueprintSnapshotJSON) > 0 {
				s.ApplyPreviewBlueprint(compileRes.BlueprintSnapshotJSON)
				s.ErrorBanner.Set("")
				s.Notice.Set(sh.Tf(
					i18n.KeyFactorySetupReadyNoticeFmt,
					firstNonEmptyString(compileRes.BlueprintName, item.Name),
					len(compileRes.Stages),
				))
			} else if compileErr != nil {
				s.ErrorBanner.Set(compileErr.Error())
			} else {
				s.ErrorBanner.Set("")
			}
			if done != nil {
				done(nil)
			}
			sh.OpenFactoryPane(item.ID)
		})
		sh.refreshFactoriesWithClientAsync(cli)
	}()
}

func (sh *Shell) finishFactoryModalCall(st *factoryui.State, done func(error), err error) {
	st.PostUpdate(func(s *factoryui.State) {
		if done != nil {
			done(err)
			return
		}
		if err != nil {
			s.ErrorBanner.Set(err.Error())
		}
	})
}

func (sh *Shell) deleteFactoryAsync(factoryID string) {
	fid := strings.TrimSpace(factoryID)
	if fid == "" {
		return
	}
	sh.runFactoryActionAsync(8*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		if err := cli.Delete(ctx, fid); err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			if s.SelectedFactoryID.Peek() == fid {
				s.SelectedFactoryID.Set("")
				s.Runs.Set(nil)
				s.SelectedRunID.Set("")
				s.ActiveRun.Set(nil)
				s.PreviewBlueprint.Set(nil)
				s.SelectedStageKey.Set("")
			}
			s.ErrorBanner.Set("")
			s.Notice.Set(sh.T(i18n.KeyFactoryDeletedNotice))
		})
		sh.refreshFactoriesWithClientAsync(cli)
		return nil
	})
}

func (sh *Shell) compileFactoryAsync(factoryID, rootDir string) {
	root := firstNonEmptyString(rootDir, sh.activeWorkspaceRoot())
	sh.runFactoryActionAsync(15*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		res, err := cli.Compile(ctx, factoryID, root)
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.ErrorBanner.Set("")
			s.ApplyPreviewBlueprint(res.BlueprintSnapshotJSON)
			s.Notice.Set(sh.Tf(
				i18n.KeyFactoryCompiledNoticeFmt,
				firstNonEmptyString(res.BlueprintName, factoryID),
				len(res.Stages),
			))
		})
		sh.refreshFactoryDetailAsync(factoryID)
		return nil
	})
}

func (sh *Shell) launchFactoryRunAsync(req factoryui.LaunchRunRequest, done func(error)) {
	st := sh.ensureFactoryState()
	snap := st.CaptureSnapshot()
	rootDir := sh.activeWorkspaceRoot()
	if snap.SelectedFactory != nil && strings.TrimSpace(snap.SelectedFactory.RootDir) != "" {
		rootDir = strings.TrimSpace(snap.SelectedFactory.RootDir)
	}
	go func() {
		ctx, cancel := sh.surfaceRPCCtx(15 * time.Second)
		defer cancel()
		cli, err := sh.ensureFactoryRPCClient(ctx)
		if err != nil {
			sh.finishFactoryModalCall(st, done, err)
			return
		}
		var initCtx map[string]any
		if cleanTask := strings.TrimSpace(req.Task); cleanTask != "" {
			initCtx = map[string]any{"task": cleanTask}
		}
		var safetyOverride factoryv1.SafetyPreset
		if req.LocalOnly {
			safetyOverride = factoryv1.SafetyStrict
		}
		res, err := cli.StartRun(ctx, FactoryRunStartRequest{
			FactoryID:             strings.TrimSpace(req.FactoryID),
			RootDir:               rootDir,
			WorkDir:               rootDir,
			BaseRef:               strings.TrimSpace(req.BaseRef),
			FactorySafetyOverride: safetyOverride,
			InitialContext:        initCtx,
		})
		if err != nil {
			sh.finishFactoryModalCall(st, done, err)
			return
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.SelectedRunID.Set(res.RunID)
			s.ErrorBanner.Set("")
			if done != nil {
				done(nil)
			}
		})
		sh.refreshFactoryDetailAsync(req.FactoryID)
	}()
}

func (sh *Shell) controlFactoryRunAsync(action, factoryID, runID string) {
	sh.runFactoryActionAsync(8*time.Second, func(ctx context.Context, cli *FactoryRPCClient, _ *factoryui.State) error {
		var err error
		switch action {
		case "pause":
			err = cli.PauseRun(ctx, runID, "paused by operator")
		case "resume":
			err = cli.ResumeRun(ctx, runID)
		default:
			err = cli.CancelRun(ctx, factoryID, runID, "cancelled by operator")
		}
		if err != nil {
			return err
		}
		sh.loadFactoryRunDetailWithClientAsync(cli, runID)
		return nil
	})
}

func (sh *Shell) triggerFactoryEmergencyStopAsync(factoryID, reason string) {
	fid := strings.TrimSpace(factoryID)
	sh.runFactoryActionAsync(10*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		res, err := cli.EmergencyStop(ctx, fid, "operator", reason)
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			cur := s.Brake.Peek()
			cur.FactoryID = firstNonEmptyString(res.FactoryID, fid)
			cur.EmergencyStopped = true
			cur.Reason = strings.TrimSpace(reason)
			s.Brake.Set(cur)
			s.ErrorBanner.Set("")
		})
		sh.refreshFactoriesWithClientAsync(cli)
		return nil
	})
}

func (sh *Shell) triggerFactoryEmergencyResumeAsync(factoryID string) {
	fid := strings.TrimSpace(factoryID)
	sh.runFactoryActionAsync(10*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		if _, err := cli.EmergencyResume(ctx, fid, "operator", "resumed by operator"); err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			cur := s.Brake.Peek()
			cur.FactoryID = fid
			cur.EmergencyStopped = false
			cur.Reason = ""
			s.Brake.Set(cur)
			s.ErrorBanner.Set("")
		})
		sh.refreshFactoriesWithClientAsync(cli)
		return nil
	})
}

func (sh *Shell) resetFactoryBrakeAsync(factoryID string) {
	fid := strings.TrimSpace(factoryID)
	gen := sh.ensureFactoryState().NextFactoryGen()
	sh.runFactoryActionAsync(8*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		brake, err := cli.ResetBrake(ctx, fid, "operator")
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.ApplyBrakeSnapshot(gen, brake)
			s.ErrorBanner.Set("")
		})
		return nil
	})
}

func (sh *Shell) loadFactoryStageLogsAsync(factoryID, stageRunID string) {
	gen := sh.ensureFactoryState().NextStageGen()
	sh.runFactoryActionAsync(8*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		chunk, err := cli.TailStageLogs(ctx, factoryID, stageRunID, 0, 8192, true)
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.ApplyStageLogs(gen, stageRunID, chunk.Data)
		})
		return nil
	})
}

func (sh *Shell) forkOrRewindFactoryRunAsync(rewind bool, runID, stageRunID string) {
	sh.runFactoryActionAsync(15*time.Second, func(ctx context.Context, cli *FactoryRPCClient, st *factoryui.State) error {
		req := FactoryForkRewindRequest{
			SourceRunID: strings.TrimSpace(runID),
			StageRunID:  strings.TrimSpace(stageRunID),
			Actor:       "operator",
		}
		var (
			res FactoryForkRewindResult
			err error
		)
		if rewind {
			res, err = cli.RewindRun(ctx, req)
		} else {
			res, err = cli.ForkRun(ctx, req)
		}
		if err != nil {
			return err
		}
		st.PostUpdate(func(s *factoryui.State) {
			s.SelectedRunID.Set(res.NewRunID)
			s.ErrorBanner.Set("")
		})
		sh.loadFactoryRunDetailWithClientAsync(cli, res.NewRunID)
		return nil
	})
}
