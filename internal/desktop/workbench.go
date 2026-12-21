package desktop

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/internal/desktop/files"
	"github.com/Rycen7822/NeoWarp/internal/desktop/icons"
	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/preview"
	"github.com/Rycen7822/NeoWarp/internal/desktop/projects"
	"github.com/Rycen7822/NeoWarp/internal/desktop/research"
	"github.com/Rycen7822/NeoWarp/internal/desktop/review"
	"github.com/Rycen7822/NeoWarp/internal/desktop/toolbelt"
	deskws "github.com/Rycen7822/NeoWarp/internal/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	wslrunner "github.com/Rycen7822/NeoWarp/internal/runner/wsl"
	"github.com/Rycen7822/NeoWarp/internal/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/internal/workspace/git"
	wslsp "github.com/Rycen7822/NeoWarp/internal/workspace/lsp"
	wspath "github.com/Rycen7822/NeoWarp/internal/workspace/path"
	wssessions "github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// LeftPane selects which view occupies the shared left ResizableSidebar.
type LeftPane string

const (
	LeftWorkspace LeftPane = "workspace"
	LeftFiles     LeftPane = "files"
	LeftProjects  LeftPane = "projects"
	LeftBots      LeftPane = "bots"
)

const defaultWorkbenchSidebarWidth float32 = 288

const (
	PanePreview     InspectorPane = "preview"
	PaneReview      InspectorPane = "review"
	PaneDeclarative InspectorPane = "declarative"
	PaneApprovals   InspectorPane = "approvals"
	PaneResearch    InspectorPane = "research"
	PaneChat        InspectorPane = "chat"
	PaneBotHome     InspectorPane = "bot_home"
)

type workbench struct {
	host       workspace.Host
	mapper     workspace.PathMapper
	gitService workspace.GitService
	lspMgr     *wslsp.Manager
	wslSup     *wslrunner.Supervisor

	ade *ADEHost

	leftSidebar            *kit.SidebarState
	leftPane               *ui.Signal[LeftPane]
	botsCollapsed          *ui.Signal[bool]
	botsSplitPercent       *ui.Signal[float32]
	projectsLoaded         atomic.Bool
	projectsRefreshPending atomic.Bool
	gitRefreshMu           sync.Mutex
	gitRefreshTimer        *time.Timer

	filesModel    *files.TreeModel
	projectsState *projects.State
	toolbeltState *toolbelt.State
	previewState  *preview.PanelState
	reviewState   *review.PanelState

	onExternalOpen func(preview.ResolvedLink) error
	onCopyText     func(string) error
}

func (sh *Shell) initWorkbench(ctx context.Context) error {
	host := workspace.Host{Kind: workspace.HostLocal, ID: "local"}
	mapper, err := wspath.NewMapper(host)
	if err != nil {
		mapper = nil
	}

	gitSvc := sh.cfg.GitService
	if gitSvc == nil {
		gitSvc = wsgit.NewLocalService()
	}

	lspMgr := wslsp.NewManager(wslsp.ManagerConfig{})
	wslSup := wslrunner.NewSupervisor(wslrunner.SupervisorOptions{})

	sh.mu.RLock()
	tokens := sh.tokens
	stCopy := sh.settings
	sh.mu.RUnlock()
	layout := stCopy.Layout

	leftOpen := layout.SidebarOpen
	if sh.cfg.LeftSidebarOpen != nil {
		leftOpen = *sh.cfg.LeftSidebarOpen
	}
	leftWidth := float32(layout.SidebarWidth)
	if leftWidth <= 0 {
		leftWidth = defaultWorkbenchSidebarWidth
	}

	repoRoot := strings.TrimSpace(sh.cfg.TerminalDir)
	if repoRoot == "" && sh.activeCWD != nil {
		repoRoot = strings.TrimSpace(sh.activeCWD.Peek())
	}
	wsMeta := workspace.Workspace{
		ID:   workspace.WorkspaceID("local-default"),
		Host: host,
	}

	wb := &workbench{
		host:             host,
		mapper:           mapper,
		gitService:       gitSvc,
		lspMgr:           lspMgr,
		wslSup:           wslSup,
		leftSidebar:      kit.NewSidebarState(tokens.Ruler, leftOpen, leftWidth),
		leftPane:         ui.NewSignal(LeftWorkspace),
		botsCollapsed:    ui.NewSignal(false),
		botsSplitPercent: ui.NewSignal[float32](38),
		projectsState:    projects.NewState(),
		toolbeltState:    toolbelt.NewState(),
		onExternalOpen:   sh.cfg.ExternalOpener,
		onCopyText:       sh.cfg.ClipboardCopy,
	}

	wb.filesModel = files.NewTreeModel(files.TreeConfig{
		Host:   host,
		Mapper: mapper,
		Reader: files.OSDirReader{},
		OnCopy: wb.onCopyText,
	})
	wb.previewState = preview.NewPanelState(preview.PanelConfig{
		Tokens:         tokens,
		Host:           host,
		Workspace:      wsMeta,
		Mapper:         mapper,
		LSP:            lspMgr,
		OnCopy:         wb.onCopyText,
		OnOpenExternal: wb.onExternalOpen,
		OnClose: func() {
			sh.SetMode(ModeTerminal)
		},
	})
	wb.reviewState = review.NewPanelState(repoRoot, tokens, wsgit.DefaultSizeLimits())
	wb.previewState.SetWordWrap(stCopy.PreviewWordWrap)
	wb.previewState.SetLineNumbers(mapEditorLineNumbers(stCopy.EffectiveEditorLineNumbers()))
	wb.reviewState.SetWrapLines(stCopy.ReviewWordWrap)
	wb.reviewState.SetDiffLayout(mapReviewDiffLayout(stCopy.EffectiveReviewDiffLayout()))
	wb.reviewState.SetAutoCollapseLines(stCopy.EffectiveAutoCollapseDiffLines())
	adeHost, adeErr := NewADEHost(ADEHostConfig{
		DataDir:                sh.cfg.DataDir,
		WorkspaceRoot:          repoRoot,
		Tokens:                 tokens,
		ExtensionHostOptions:   sh.cfg.ExtensionHostOptions,
		PluginDiscoveryRoots:   sh.cfg.PluginDiscoveryRoots,
		DeclarativeCallbacks:   sh.wrapDeclarativeCallbacks(sh.cfg.DeclarativeCallbacks),
		PolicyEngine:           sh.cfg.PolicyEngine,
		ResearchArtifactLimits: sh.cfg.ResearchArtifactLimits,
		PDFLimits:              sh.cfg.PDFLimits,
		PDFNativeViewer:        sh.cfg.PDFNativeViewer,
		PDFSystemLauncher:      sh.cfg.PDFSystemLauncher,
		DaemonDialer:           sh.cfg.DaemonDialer,
		DaemonSpawner:          sh.cfg.DaemonSpawner,
		DaemonClientConfig:     sh.cfg.DaemonClientConfig,
		BotsKeepDaemonAlive:    stCopy.BotsKeepDaemonAlive,
		BotsActions:            sh.cfg.BotsActions,
		ApprovalsPostUI:        sh.uiCtx.Post,
		OnCopy:                 wb.onCopyText,
	})
	if adeErr != nil {
		return adeErr
	}
	wb.ade = adeHost
	adeHost.SetChatLifecycleHook(func(_ string) {
		sh.scheduleProjectsCatalogRefresh()
	})
	if repoRoot != "" {
		_ = wb.filesModel.SetRoot(ctx, repoRoot)
	}
	sh.wb = wb
	sh.bridge = newDesktopBridge(sh)
	if repoRoot != "" && sh.usesLiveLocalWorkspace() {
		sh.refreshGitAsync(repoRoot, "")
	}
	return nil
}

const gitRefreshDebounce = 150 * time.Millisecond

func (sh *Shell) refreshGitAsync(targetDir, paneID string) {
	if sh.closed.Load() || sh.wb == nil || strings.TrimSpace(targetDir) == "" {
		return
	}
	wb := sh.wb
	wb.gitRefreshMu.Lock()
	if wb.gitRefreshTimer != nil {
		wb.gitRefreshTimer.Stop()
	}
	wb.gitRefreshTimer = time.AfterFunc(gitRefreshDebounce, func() {
		sh.runGitRefresh(targetDir, paneID, false)
	})
	wb.gitRefreshMu.Unlock()
}

func (sh *Shell) runGitRefresh(targetDir, paneID string, forceFull bool) {
	if sh.closed.Load() || sh.wb == nil || strings.TrimSpace(targetDir) == "" {
		return
	}
	revState := sh.wb.reviewState
	gitSvc := sh.wb.gitService
	comp := revState.ComparisonMode()
	baseRef := revState.BaseRef()
	fullDiff := forceFull || (sh.mode != nil && sh.inspector != nil &&
		sh.mode.Peek() == ModeSplit && sh.inspector.Peek() == PaneReview)
	ctx := sh.lifeCtx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		if ctx.Err() != nil || sh.closed.Load() {
			return
		}
		var snap review.WorktreeSnapshot
		if fullDiff {
			snap = review.FetchWorktreeSnapshot(ctx, targetDir, comp, baseRef, gitSvc)
		} else {
			snap = review.FetchWorktreeStatusOnly(ctx, targetDir, gitSvc)
		}
		if ctx.Err() != nil || sh.closed.Load() {
			return
		}
		sh.postUI(func() {
			if sh.closed.Load() || sh.wb == nil || sh.wb.reviewState != revState {
				return
			}
			if !revState.ApplyWorktreeSnapshot(snap) {
				return
			}
			sh.syncGitStatusUI(paneID)
		})
	}()
}

func (sh *Shell) syncGitStatusUI(paneID string) {
	sh.wb.toolbeltState.SetGitStatus(sh.wb.reviewState.RepoStatus())
	sh.syncActivePaneGitInfo(paneID)
	if sh.gitDiffRev != nil {
		sh.gitDiffRev.Set(sh.gitDiffRev.Peek() + 1)
	}
}

func (sh *Shell) openInspectorPane(pane InspectorPane) {
	if pane != PaneChat {
		sh.releaseSplitChatSession()
	}
	sh.inspector.Set(pane)
	if sh.mode.Peek() != ModeSplit {
		sh.mode.Set(ModeSplit)
	}
	if pane == PaneReview && sh.wb != nil && sh.wb.reviewState != nil {
		if root := sh.wb.reviewState.RepoRoot(); root != "" {
			sh.runGitRefresh(root, "", true)
		}
	}
}

func (sh *Shell) closeWorkbench() {
	if sh.wb == nil {
		return
	}
	sh.wb.gitRefreshMu.Lock()
	if sh.wb.gitRefreshTimer != nil {
		sh.wb.gitRefreshTimer.Stop()
		sh.wb.gitRefreshTimer = nil
	}
	sh.wb.gitRefreshMu.Unlock()
	if sh.wb.previewState != nil {
		sh.wb.previewState.ClosePreview()
	}
	if sh.wb.filesModel != nil {
		_ = sh.wb.filesModel.Close()
	}
	if sh.wb.lspMgr != nil {
		_ = sh.wb.lspMgr.Close()
	}
	if sh.wb.wslSup != nil {
		_ = sh.wb.wslSup.Close()
	}
	if sh.wb.ade != nil {
		_ = sh.wb.ade.Close(context.Background())
	}
}

func (sh *Shell) PathMapper() workspace.PathMapper { return sh.wb.mapper }

func (sh *Shell) GitService() workspace.GitService { return sh.wb.gitService }

// LSPManager returns the lazy refcounted LSP supervisor (zero startup servers).
func (sh *Shell) LSPManager() *wslsp.Manager { return sh.wb.lspMgr }

// WSLSupervisor returns the lazy per-distro WSL runner supervisor.
func (sh *Shell) WSLSupervisor() *wslrunner.Supervisor { return sh.wb.wslSup }

func (sh *Shell) LeftSidebarState() *kit.SidebarState { return sh.wb.leftSidebar }

func (sh *Shell) LeftPane() LeftPane { return sh.wb.leftPane.Peek() }

func (sh *Shell) selectLeftPane(pane LeftPane) bool {
	switch pane {
	case LeftBots:
		if !sh.BotsEnabled() {
			return false
		}
		if sh.ensureBotsModule() != nil {
			sh.bumpBots()
		}
		if sh.wb.botsCollapsed != nil {
			sh.wb.botsCollapsed.Set(false)
		}
		sh.wb.leftPane.Set(LeftWorkspace)
		sh.maybeLoadProjectsCatalogAsync(false)
		return true
	case LeftProjects, LeftWorkspace:
		if sh.wb.projectsState != nil && sh.wb.projectsState.SectionCollapsed != nil {
			sh.wb.projectsState.SectionCollapsed.Set(false)
		}
		sh.wb.leftPane.Set(LeftWorkspace)
		sh.maybeLoadProjectsCatalogAsync(false)
		return true
	default:
		sh.wb.leftPane.Set(LeftFiles)
		return true
	}
}

// OpenLeftPane expands the shared left sidebar and selects pane without altering width.
func (sh *Shell) OpenLeftPane(pane LeftPane) {
	if sh.selectLeftPane(pane) {
		sh.wb.leftSidebar.SetOpen(true)
	}
}

// ToggleLeftPane switches to pane (opening if closed) or collapses when already showing pane.
func (sh *Shell) ToggleLeftPane(pane LeftPane) {
	if pane == LeftBots && !sh.BotsEnabled() {
		return
	}
	target := pane
	if target == LeftProjects || target == LeftBots {
		target = LeftWorkspace
	}
	if sh.wb.leftSidebar.IsOpen() && sh.wb.leftPane.Peek() == target {
		sh.wb.leftSidebar.SetOpen(false)
		return
	}
	sh.OpenLeftPane(pane)
}

// ToggleSidebar collapses or expands the left sidebar preserving the active pane.
func (sh *Shell) ToggleSidebar() {
	if sh.wb == nil || sh.wb.leftSidebar == nil {
		return
	}
	next := !sh.wb.leftSidebar.IsOpen()
	sh.wb.leftSidebar.SetOpen(next)
	if next {
		if sh.wb.leftPane != nil && sh.wb.leftPane.Peek() != LeftFiles {
			sh.maybeLoadProjectsCatalogAsync(false)
		}
		return
	}
	sh.postUI(sh.focusActiveTerminal)
}

// ToggleGitReview opens the right Git Review drawer (refreshing live diffs
// asynchronously off the UI thread) or closes it back to full-width terminal.
func (sh *Shell) ToggleGitReview() {
	if sh.wb == nil {
		return
	}
	if sh.mode.Peek() == ModeSplit && sh.inspector.Peek() == PaneReview {
		sh.SetMode(ModeTerminal)
		sh.postUI(sh.focusActiveTerminal)
		return
	}
	sh.openInspectorPane(PaneReview)
	if root := sh.activeWorkspaceRoot(); root != "" {
		sh.refreshGitAsync(root, "")
	}
}

func (sh *Shell) ToolbeltState() *toolbelt.State { return sh.wb.toolbeltState }

func (sh *Shell) PreviewState() *preview.PanelState { return sh.wb.previewState }

func (sh *Shell) ReviewState() *review.PanelState { return sh.wb.reviewState }

// ADE returns the on-demand desktop ADE module host (zero startup overhead).
func (sh *Shell) ADE() *ADEHost {
	if sh.wb == nil {
		return nil
	}
	return sh.wb.ade
}

// ADEDiagnostics returns a live, side-effect-free snapshot of optional ADE
// module processes, runtime refs, timers, and active surfaces.
func (sh *Shell) ADEDiagnostics() ADEDiagnostics {
	if sh.wb == nil || sh.wb.ade == nil {
		return ADEDiagnostics{BasicModeClean: true}
	}
	return sh.wb.ade.Diagnostics()
}

// DeactivateAllOptional tears down all active optional ADE modules and returns
// the desktop shell cleanly to its zero-overhead basic terminal baseline.
func (sh *Shell) DeactivateAllOptional(ctx context.Context) error {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	sh.clearAllTerminalChatCovers()
	wasChat := sh.ActiveChatTabID() != ""
	var removedChatIDs []string
	if sh.chatTabs != nil {
		for _, entry := range sh.chatTabs.Peek() {
			removedChatIDs = append(removedChatIDs, entry.ID)
		}
	}
	if sh.activeChatTab != nil {
		sh.activeChatTab.Set("")
	}
	if sh.chatTabs != nil {
		sh.chatTabs.Set(nil)
	}
	for _, id := range removedChatIDs {
		sh.removeTabFromOrder(id)
	}
	sh.mu.Lock()
	sh.splitChatID = ""
	sh.mu.Unlock()
	if wasChat {
		if sh.workspace != nil && len(sh.workspace.Tabs()) > 0 {
			sh.reattachActiveTerminalTab()
		} else if sh.blankTabs != nil && len(sh.blankTabs.Peek()) > 0 {
			sh.ActivateBlankTab(sh.blankTabs.Peek()[0].ID)
		} else if sh.SettingsOpen() {
			sh.settingsState.Active.Set(true)
		}
	}
	sh.ensureBlankTabIfEmpty()
	if sh.botsEnabledSig != nil {
		sh.botsEnabledSig.Set(false)
	}
	if sh.statusPills != nil {
		sh.statusPills.Clear()
	}
	if sh.toasts != nil {
		sh.toasts.Clear()
	}
	sh.wb.projectsLoaded.Store(false)
	err := sh.wb.ade.DeactivateAllOptional(ctx)
	switch sh.inspector.Peek() {
	case PaneDeclarative, PaneApprovals, PaneResearch, PaneChat, PaneBotHome:
		sh.inspector.Set(PaneEditor)
	}
	sh.bumpBots()
	sh.bumpTabs()
	sh.bumpChrome()
	return err
}

// OpenResearchWorkbench lazily opens the Vibe Research Workbench and selects
// the right-hand Research inspector pane.
func (sh *Shell) OpenResearchWorkbench() *research.WorkbenchState {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	rwb := sh.wb.ade.OpenResearchWorkbench()
	sh.openInspectorPane(PaneResearch)
	return rwb
}

func (sh *Shell) OpenDeclarativePane() *declarative.DeclarativeHost {
	if sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	dh := sh.wb.ade.DeclarativeHost()
	sh.openInspectorPane(PaneDeclarative)
	return dh
}

// ExpandDeclarativeView opens viewID in the wide side inspector only when
// explicitly triggered by the user from an inline Bot chat card.
func (sh *Shell) ExpandDeclarativeView(viewID string) {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	dh := sh.wb.ade.DeclarativeHost()
	if strings.TrimSpace(viewID) != "" {
		dh.SelectInspectorView(viewID)
	}
	sh.openInspectorPane(PaneDeclarative)
}

func (sh *Shell) OpenApprovalsPane() {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	_ = sh.wb.ade.SyncApprovals()
	sh.openInspectorPane(PaneApprovals)
}

// SetWorkspaceRoot updates the workspace root for Files tree, Git Review, and
// LSP capability annotation without remounting the desktop shell chrome.
func (sh *Shell) SetWorkspaceRoot(ctx context.Context, rootDir string) error {
	clean := strings.TrimSpace(rootDir)
	if clean == "" {
		return nil
	}
	sh.wb.lspMgr.AnnotateWorkspace(workspace.WorkspaceID("local-default"), clean)
	if sh.wb.reviewState != nil {
		sh.wb.reviewState.SetRepoRoot(clean)
	}
	if sh.workspace != nil {
		if paneID := sh.workspace.ActivePaneID(); paneID != "" {
			sh.workspace.SetPaneGitInfo(paneID, deskws.PaneGitInfo{})
		}
	}
	if sh.gitDiffRev != nil {
		sh.gitDiffRev.Set(sh.gitDiffRev.Peek() + 1)
	}
	if sh.wb.ade != nil {
		sh.wb.ade.SetWorkspaceRoot(clean)
	}
	return sh.wb.filesModel.SetRoot(ctx, clean)
}

// OpenPreviewPath resolves path relative to baseDir and opens it in the right
// Preview pane (switching to ModeSplit + PanePreview).
func (sh *Shell) OpenPreviewPath(ctx context.Context, rawPath, baseDir string) error {
	link, err := preview.ResolveLink(rawPath, baseDir, sh.wb.host, sh.wb.mapper)
	if err != nil {
		return err
	}
	if err := sh.wb.previewState.OpenLink(ctx, link); err != nil {
		return err
	}
	sh.openInspectorPane(PanePreview)
	return nil
}

// HandleTerminalLink resolves and dispatches a clicked terminal file link:
// plain left-click opens right Preview (text/Markdown/image), while Ctrl/Cmd+Click
// opens via the OS default app safely without shell interpolation.
func (sh *Shell) HandleTerminalLink(
	ctx context.Context,
	rawLink, cwd string,
	mods ui.Modifiers,
) (preview.ClickAction, error) {
	link, err := preview.ResolveLink(rawLink, cwd, sh.wb.host, sh.wb.mapper)
	if err != nil {
		return preview.ActionNone, err
	}
	openInPreview := func(target preview.ResolvedLink) error {
		if openErr := sh.wb.previewState.OpenLink(ctx, target); openErr != nil {
			return openErr
		}
		sh.openInspectorPane(PanePreview)
		return nil
	}
	opts := []preview.ClickOption{
		preview.WithPreviewOpener(openInPreview),
		preview.WithImageOpener(openInPreview),
	}
	if sh.wb.onExternalOpen != nil {
		opts = append(opts, preview.WithExternalOpener(sh.wb.onExternalOpen))
	}
	return preview.HandleClick(link, mods, opts...)
}

// RefreshGitReview loads WorktreeTruth status and diffs via GitService and
// synchronizes the compact Git status badge on the titlebar and Warp prompt chips.
func (sh *Shell) RefreshGitReview(ctx context.Context) error {
	err := sh.wb.reviewState.LoadWorktree(ctx, sh.wb.gitService)
	sh.syncGitStatusUI("")
	return err
}

// Import020Sessions performs a read-only one-way import of a Rust NeoWarp 0.2.0
// project_sessions.json into NeoWarp ADE's isolated data directory and updates
// the Projects sidebar catalog without touching the source file.
func (sh *Shell) Import020Sessions(sourcePath string) (wssessions.ImportResult, error) {
	dataDir := strings.TrimSpace(sh.cfg.DataDir)
	if dataDir == "" {
		return wssessions.ImportResult{}, fmt.Errorf("desktop: isolated data directory required for 0.2.0 import")
	}
	res, err := wssessions.Import020(sourcePath, dataDir, wssessions.ImportOptions{})
	if err != nil {
		return res, err
	}
	if sh.wb.ade != nil && sh.wb.ade.DaemonConnected() {
		sh.postUI(sh.refreshProjectsCatalogCurrent)
	}
	return res, nil
}

func (sh *Shell) renderLeftSidebar(tokens kit.Tokens) {
	p := tokens.Palette
	r := tokens.Ruler
	sep := float32(r.PanelSeparatorWidth)
	kit.ResizableSidebar(kit.ResizableSidebarProps{
		Tokens:      tokens,
		State:       sh.wb.leftSidebar,
		Side:        kit.SidebarLeft,
		MinWidth:    kit.SidebarCompactMinWidth,
		Label:       "Workbench sidebar",
		HandleLabel: "Resize workbench sidebar",
		Content: func() {
			if sh.wb.leftPane != nil && sh.wb.leftPane.Peek() != LeftFiles {
				sh.maybeLoadProjectsCatalogAsync(false)
			}
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.MinWidth(0),
				s.MinHeight(0),
				s.Background(kit.Color(p.Surface1)),
			).Children(func() {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(kit.HeaderHeight(r)),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Gap(6),
					s.Padding(0, 8),
					s.Background(kit.Color(p.Surface1)),
					s.BorderWidth(0, 0, sep, 0),
					s.BorderColor(kit.Color(p.Outline)),
				).Children(func() {
					ui.Row().Role(ui.RoleTabList).Label("Sidebar views").Style(
						s.Height(s.Fill),
						s.Align(s.Center),
						s.Gap(4),
						s.NoShrink(true),
					).Children(func() {
						sh.leftPaneSegTab(
							tokens,
							"Sidebar Workspace",
							sh.T(i18n.KeyShellWorkspace2),
							icons.Project,
							LeftWorkspace,
						)
						sh.leftPaneSegTab(
							tokens,
							"Sidebar Files",
							sh.tr.T(i18n.KeyFilesTitle),
							icons.FileCopy,
							LeftFiles,
						)
					})
					ui.Spacer()
					kit.CloseButton(tokens, "Close sidebar", kit.IconButtonStandard, func() {
						sh.wb.leftSidebar.SetOpen(false)
					})
				})

				ui.Box().Style(
					s.Grow(1),
					s.Width(s.Fill),
					s.MinHeight(0),
				).Children(func() {
					ui.Dynamic(func() {
						pane := sh.wb.leftPane.Get()
						botsOn := sh.botsEnabledSig != nil && sh.botsEnabledSig.Get()
						ui.Untrack(func() struct{} {
							if pane == LeftFiles {
								sh.renderFilesPanel(tokens)
							} else {
								sh.renderWorkspaceSidebarPanel(tokens, botsOn)
							}
							return struct{}{}
						})
					})
				})
				if sh.statusPills != nil {
					kit.StatusPillStrip(kit.StatusPillStripProps{
						Tokens:  tokens,
						Store:   sh.statusPills,
						Compact: true,
					})
				}
			})
		},
	})
}

type leftPaneIndicatorMatch struct{}

func (sh *Shell) leftPaneSegTab(tokens kit.Tokens, a11yLabel, title, iconName string, target LeftPane) {
	p := tokens.Palette
	ui.ButtonBase().Role(ui.RoleTab).Label(a11yLabel).OnClick(func() {
		sh.selectLeftPane(target)
	}).Style(s.Dynamic(func() s.Attr {
		active := sh.wb.leftPane.Get() == target
		fg := kit.Color(p.TextSub)
		if active {
			fg = kit.Color(p.TextMain)
		}
		attrs := []s.Attr{
			s.Position(s.Relative),
			s.Height(s.Fill),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Gap(5),
			s.Padding(0, 8),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.TextColor(fg),
			kit.HoverColorMotion(),
			kit.FocusRingShadow(tokens),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
		}
		if !active {
			attrs = append(attrs, s.Hover(s.TextColor(kit.Color(p.TextMain))))
		}
		return s.Of(attrs...)
	})).Children(func() {
		icons.Render(iconName, 15)
		ui.Text(title).Style(s.Dynamic(func() s.Attr {
			active := sh.wb.leftPane.Get() == target
			weight := s.Regular
			if active {
				weight = s.Medium
			}
			return s.Of(
				kit.ApplyUIFont(tokens.UIFont),
				s.FontSize(kit.CompactFontSize(tokens.UIFont)),
				s.FontWeight(weight),
				s.NoWrap(true),
			)
		}))
		ui.Show(func() bool { return sh.wb.leftPane.Get() == target }, func() {
			ui.Box().IgnoreInput(true).Style(
				s.Position(s.Absolute),
				s.Left(0),
				s.Right(0),
				s.Bottom(0),
				s.Height(2),
				s.Radius(0),
				s.Background(kit.AccentFill(p)),
				kit.MatchedSlide(leftPaneIndicatorMatch{}),
			)
		})
	})
}

func (sh *Shell) renderFilesPanel(tokens kit.Tokens) {
	files.Panel(files.PanelProps{
		Tokens:     tokens,
		Model:      sh.wb.filesModel,
		Title:      sh.tr.T(i18n.KeyFilesTitle),
		HideHeader: true,
		OnOpenFile: func(row files.VisibleRow) {
			if row.IsDir {
				return
			}
			sh.mu.RLock()
			openExt := sh.settings.OpenFilesExternally
			sh.mu.RUnlock()
			if openExt {
				link, err := preview.ResolveLink(row.FullPath, sh.wb.reviewState.RepoRoot(), sh.wb.host, sh.wb.mapper)
				if err == nil {
					if sh.wb.onExternalOpen != nil {
						_ = sh.wb.onExternalOpen(link)
						return
					}
					_ = preview.OpenWithOSDefault(link.HostPath)
					return
				}
			}
			_ = sh.OpenPreviewPath(context.Background(), row.FullPath, sh.wb.reviewState.RepoRoot())
		},
		OnCopyPath: func(formatted string) {
			if sh.wb.onCopyText != nil {
				_ = sh.wb.onCopyText(formatted)
			}
		},
	})
}

func (sh *Shell) renderWorkspaceSidebarPanel(tokens kit.Tokens, botsOn bool) {
	p := tokens.Palette
	sep := float32(tokens.Ruler.PanelSeparatorWidth)
	searchBg := kit.Color(p.Raw.Background)
	if p.Raw.IsLight {
		searchBg = kit.ElevatedSurface(p)
	}
	ui.Column().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinWidth(0),
		s.MinHeight(0),
	).Children(func() {
		ui.Box().Style(
			s.Width(s.Fill),
			s.Padding(10, 10, 8, 10),
			s.NoShrink(true),
		).Children(func() {
			ui.ButtonBase().Label(sh.T(i18n.KeyShellSearchWorkspace)).OnClick(func() {
				sh.OpenCommandPalette()
			}).Style(
				s.Width(s.Fill),
				s.Height(kit.ControlHeight),
				s.Padding(0, 8, 0, 10),
				s.Align(s.Center),
				s.Gap(6),
				s.Radius(kit.RadiusMD),
				s.Background(searchBg),
				s.BorderWidth(sep),
				s.BorderColor(kit.Color(p.Outline).Alpha(0.75)),
				s.Hover(s.Background(kit.Color(p.Surface2)), s.BorderColor(kit.Color(p.Outline))),
				kit.FocusRingShadow(tokens),
				s.Cursor(s.CursorPointer),
			).Children(func() {
				ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
					icons.Render(icons.Search, 15)
				})
				ui.Text(sh.T(i18n.KeyShellSearch)).Style(
					kit.ApplyUIFont(tokens.UIFont),
					s.FontSize(kit.CompactFontSize(tokens.UIFont)),
					s.TextColor(kit.Color(p.TextSub)),
					s.NoWrap(true),
				)
				ui.Spacer()
				ui.Row().Style(
					s.Padding(2, 6),
					s.Radius(kit.RadiusXS),
					s.Background(kit.Color(p.TextMain).Alpha(0.055)),
					s.BorderWidth(sep),
					s.BorderColor(kit.Color(p.Outline).Alpha(0.5)),
					s.Align(s.Center),
					s.NoShrink(true),
				).Children(func() {
					ui.Text("Ctrl+Shift+P").Style(
						kit.MonoMicroAttrs(tokens, "Ctrl+Shift+P"),
						s.TextColor(kit.Color(p.TextSub)),
						s.NoWrap(true),
					)
				})
			})
		})

		if !botsOn {
			ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
				sh.renderProjectsPanel(tokens, false)
			})
			return
		}

		ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
			ui.Dynamic(func() {
				botsCollapsed := sh.wb.botsCollapsed.Get()
				projCollapsed := sh.wb.projectsState.SectionCollapsed.Get()
				botCount := 0
				if sh.wb.ade != nil {
					if mod := sh.wb.ade.BotsModule(); mod != nil {
						botCount = len(mod.State.Bots.Get())
					}
				}
				ui.Untrack(func() struct{} {
					switch {
					case botsCollapsed && !projCollapsed:
						ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
							sh.renderCollapsedBotsBar(tokens)
							ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0), s.Padding(14, 0, 0, 0)).Children(func() {
								sh.renderProjectsPanel(tokens, true)
							})
						})
					case !botsCollapsed && projCollapsed:
						ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
							ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
								sh.renderCollapsibleBotsPane(tokens)
							})
							ui.Box().Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(14, 0, 0, 0)).Children(func() {
								sh.renderProjectsPanel(tokens, true)
							})
						})
					case botsCollapsed && projCollapsed:
						ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
							sh.renderCollapsedBotsBar(tokens)
							ui.Box().Style(s.Width(s.Fill), s.NoShrink(true), s.Padding(10, 0, 0, 0)).Children(func() {
								sh.renderProjectsPanel(tokens, true)
							})
						})
					case botCount <= 3:
						ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0)).Children(func() {
							ui.Box().Style(
								s.Width(s.Fill),
								s.NoShrink(true),
								s.MaxHeight(s.Percent(38)),
								s.Overflow(s.Scroll),
								s.Padding(0, 0, 6, 0),
								s.BorderWidth(0, 0, sep, 0),
								s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
							).Children(func() {
								sh.renderBotsSidebarPanel(tokens, func() {
									sh.wb.botsCollapsed.Set(true)
								})
							})
							ui.Box().Style(s.Grow(1), s.Width(s.Fill), s.MinHeight(0), s.Padding(14, 0, 0, 0)).Children(func() {
								sh.renderProjectsPanel(tokens, true)
							})
						})
					default:
						ui.SplitVerticalPercent(
							sh.wb.botsSplitPercent,
							func() { sh.renderCollapsibleBotsPane(tokens) },
							func() {
								ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0), s.Padding(14, 0, 0, 0)).Children(func() {
									sh.renderProjectsPanel(tokens, true)
								})
							},
						).Reset(30).Limits(ui.SplitLimits{
							FirstMin:  88,
							SecondMin: 140,
						}).Style(
							s.Width(s.Fill),
							s.Height(s.Fill),
							s.MinHeight(0),
						)
					}
					return struct{}{}
				})
			})
		})
	})
}

func (sh *Shell) renderCollapsedBotsBar(tokens kit.Tokens) {
	p := tokens.Palette
	ui.ButtonBase().Label("Expand Bots").OnClick(func() {
		sh.wb.botsCollapsed.Set(false)
	}).Style(
		s.Width(s.Fill),
		s.Height(36),
		s.NoShrink(true),
		s.Padding(2, 6, 0, 14),
		s.Align(s.Center),
		s.Justify(s.Start),
		s.Gap(4),
		s.Background(kit.Color(p.Surface1)),
		s.BorderWidth(0, 0, float32(tokens.Ruler.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
		s.Hover(s.Background(kit.Color(p.TextMain).Alpha(0.05))),
		kit.FocusRingShadow(tokens),
		s.Cursor(s.CursorPointer),
	).Children(func() {
		ui.Box().Style(s.TextColor(kit.Color(p.TextSub)), s.NoShrink(true)).Children(func() {
			icons.Render(icons.ChevronRight, kit.IconSizeMicro)
		})
		kit.MicroLabel(tokens, sh.tr.T(i18n.KeyBotsTitle), s.SingleLine(true)).Label("Bots")
	})
}

func (sh *Shell) renderCollapsibleBotsPane(tokens kit.Tokens) {
	p := tokens.Palette
	ui.Box().Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.MinHeight(0),
		s.Padding(0, 0, 6, 0),
		s.BorderWidth(0, 0, float32(tokens.Ruler.PanelSeparatorWidth), 0),
		s.BorderColor(kit.Color(p.Outline).Alpha(0.55)),
	).Children(func() {
		sh.renderBotsSidebarPanel(tokens, func() {
			sh.wb.botsCollapsed.Set(true)
		})
	})
}

func (sh *Shell) renderProjectsPanel(tokens kit.Tokens, collapsible bool) {
	projects.Panel(projects.Props{
		Tokens:      tokens,
		State:       sh.wb.projectsState,
		Actions:     sh.projectsActions(),
		Title:       sh.tr.T(i18n.KeyProjectsTitle),
		Collapsible: collapsible,
	})
}

func (sh *Shell) renderToolbelt(tokens kit.Tokens) {
	toolbelt.Toolbelt(toolbelt.Props{
		Tokens:         tokens,
		State:          sh.wb.toolbeltState,
		BindShortcut:   true,
		RichInputLabel: sh.tr.T(i18n.KeyToolbeltRichInputTitle),
		Placeholder:    sh.tr.T(i18n.KeyToolbeltRichInputPlaceholder),
		SendLabel:      sh.tr.T(i18n.KeyToolbeltSend),
		ClearLabel:     sh.tr.T(i18n.KeyToolbeltClear),
		OnSend: func(text string) {
			if term := sh.Terminal(); term != nil {
				term.Send([]byte(text))
			}
		},
		OnOpenGitReview: func() {
			sh.openInspectorPane(PaneReview)
		},
		OnFocusTerminal: func() {
			sh.focusActiveTerminal()
		},
	})
}

func (sh *Shell) renderPreviewPane(tokens kit.Tokens) {
	preview.Panel(preview.PanelProps{
		Tokens: tokens,
		State:  sh.wb.previewState,
		Title:  sh.tr.T(i18n.KeyFilesPreviewTitle),
	})
}

func (sh *Shell) renderReviewPane() {
	review.Panel(review.PanelProps{
		State: sh.wb.reviewState,
		Label: sh.tr.T(i18n.KeyGitReviewTitle),
		OnRefresh: func(mode review.ViewMode) {
			if mode == review.ViewWorktreeTruth {
				_ = sh.RefreshGitReview(context.Background())
			}
		},
		OnCopyPath: func(relPath string) {
			if sh.wb.onCopyText != nil {
				_ = sh.wb.onCopyText(relPath)
			}
		},
		OnOpenFile: func(relPath string) {
			_ = sh.OpenPreviewPath(context.Background(), relPath, sh.wb.reviewState.RepoRoot())
		},
		OnClose: func() {
			sh.SetMode(ModeTerminal)
		},
	})
}

func (sh *Shell) renderDeclarativePane() {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.wb.ade.DeclarativeHost().View(func() {
		sh.SetMode(ModeTerminal)
	})
}

func (sh *Shell) renderApprovalsPane(tokens kit.Tokens) {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.wb.ade.RenderApprovalsPanelWithClose(tokens, "operator", func() {
		sh.SetMode(ModeTerminal)
	})
}

func (sh *Shell) renderResearchPane() {
	if sh.wb == nil || sh.wb.ade == nil {
		return
	}
	rwb := sh.wb.ade.OpenResearchWorkbench()
	research.Panel(research.PanelProps{
		State:   rwb,
		Label:   "Vibe Research Workbench",
		OnClose: func() { sh.SetMode(ModeTerminal) },
	})
}

func (sh *Shell) gitDiffSummary() (branch string, filesCount, added, deleted int) {
	if sh.wb == nil || sh.wb.reviewState == nil {
		return "", 0, 0, 0
	}
	st := sh.wb.reviewState.RepoStatus()
	branch = st.Branch
	cards := sh.wb.reviewState.WorktreeCards()
	filesCount = len(cards)
	if len(st.Entries) > filesCount {
		filesCount = len(st.Entries)
	}
	for _, card := range cards {
		added += card.Additions
		deleted += card.Deletions
	}
	return branch, filesCount, added, deleted
}
